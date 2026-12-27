package ui_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func lightboxPanelTestServer(t *testing.T, noModule bool) *httptest.Server {
	t.Helper()
	lb := ui.Lightbox(ui.LightboxConfig{
		Name:          "lb",
		NavArrows:     true,
		ShowCaption:   true,
		AllowDownload: true,
	})
	r := router.New()
	widget.MountBuilder(r, lb)
	widget.MountRuntime(r)
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		switch {
		case noModule && req.URL.Path == "/__gofastr/runtime/lightbox.js":
			http.NotFound(w, req)
		case req.URL.Path == "/img-square.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="300" height="300" viewBox="0 0 300 300"><rect width="300" height="300" fill="#2563eb"/></svg>`)
		case req.URL.Path == "/img-wide.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="700" height="120" viewBox="0 0 700 120"><rect width="700" height="120" fill="#16a34a"/></svg>`)
		case strings.HasPrefix(req.URL.Path, "/__gofastr/comp/"):
			name := strings.TrimSuffix(path.Base(req.URL.Path), ".css")
			e, ok := registry.Lookup(name)
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			fmt.Fprint(w, e.CSSFor(th))
		case req.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><meta charset=utf-8>
<meta name=viewport content="width=device-width, initial-scale=1">
<style>`+th.CSSCustomProperties()+"\n"+css.String()+`body{margin:0}</style>
<button id="open-sq" type="button" data-cui-open="lb" data-fui-lightbox-group="g" data-cui-deeplink="src=/img-square.svg&alt=Square&caption=Square+shot&group=g">Open square</button>
<button id="open-wide" type="button" data-cui-open="lb" data-fui-lightbox-group="g" data-cui-deeplink="src=/img-wide.svg&alt=Wide&caption=Wide+shot&group=g">Open wide</button>
<div id="ready">ready</div>
`+widget.RuntimeTag())
		default:
			r.ServeHTTP(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func lightboxOpenTrigger(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(id))); err != nil {
		t.Fatalf("click %s: %v", id, err)
	}
	if !pollJS(ctx, `(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const img = m && m.querySelector('[data-fui-lightbox-image]');
		return !!(m && m.matches(':modal') && img && img.complete && img.getBoundingClientRect().width > 50);
	})()`) {
		t.Fatalf("lightbox did not open with loaded image for %s", id)
	}
}

func lightboxWaitClosed(t *testing.T, ctx context.Context, why string) {
	t.Helper()
	if !pollJS(ctx, `!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatalf("%s did not close lightbox", why)
	}
}

func lightboxAssertFocus(t *testing.T, ctx context.Context, want, why string) {
	t.Helper()
	var focused string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.activeElement?.id || ''`, &focused)); err != nil {
		t.Fatal(err)
	}
	if focused != want {
		t.Errorf("%s focus = %q, want %s", why, focused, want)
	}
}

func TestE2E_LightboxPanelAndClose(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := lightboxPanelTestServer(t, false)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	if !pollJS(ctx, `!!window.__gofastr`) {
		t.Fatal("runtime did not boot")
	}

	lightboxOpenTrigger(t, ctx, "open-sq")
	var sq struct {
		PanelW     float64 `json:"panelW"`
		ImgW       float64 `json:"imgW"`
		CloseLast  bool    `json:"closeLast"`
		CloseLabel string  `json:"closeLabel"`
		BackdropX  float64 `json:"backdropX"`
		BackdropY  float64 `json:"backdropY"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const panel = m.querySelector('.cui-panel').getBoundingClientRect();
		const img = m.querySelector('[data-fui-lightbox-image]').getBoundingClientRect();
		const tb = m.querySelector('.fui-lightbox__toolbar');
		const close = m.querySelector('[data-cui-action="close"]');
		return {
			panelW: panel.width,
			imgW: img.width,
			closeLast: !!(tb && close && tb.lastElementChild === close),
			closeLabel: close ? (close.getAttribute('aria-label') || '') : '',
			backdropX: Math.max(10, img.left - 80),
			backdropY: img.top + img.height / 2,
		};
	})()`, &sq))
	if sq.PanelW > sq.ImgW+40 {
		t.Errorf("panel width %.1f is much wider than image %.1f", sq.PanelW, sq.ImgW)
	}
	if !sq.CloseLast || sq.CloseLabel == "" {
		t.Fatalf("close button missing, not last in toolbar, or unnamed: %+v", sq)
	}

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-cui-widget="lb"] [data-cui-action="close"]`)))
	lightboxWaitClosed(t, ctx, "close button")
	lightboxAssertFocus(t, ctx, "open-sq", "close button")

	lightboxOpenTrigger(t, ctx, "open-sq")
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(sq.BackdropX, sq.BackdropY))
	lightboxWaitClosed(t, ctx, "backdrop click outside image")

	lightboxOpenTrigger(t, ctx, "open-wide")
	lightboxClickBesideToolbar(t, ctx)
	lightboxWaitClosed(t, ctx, "click beside toolbar")

	lightboxOpenTrigger(t, ctx, "open-wide")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	lightboxWaitClosed(t, ctx, "Escape")
	lightboxAssertFocus(t, ctx, "open-wide", "Escape")
}

func lightboxClickBesideToolbar(t *testing.T, ctx context.Context) {
	t.Helper()
	var at struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const panel = m.querySelector('.cui-panel').getBoundingClientRect();
		const tb = m.querySelector('.fui-lightbox__toolbar').getBoundingClientRect();
		return {x: panel.left + 20, y: tb.top + tb.height / 2};
	})()`, &at))
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(at.X, at.Y))
}

// The viewer shows before its own module arrives, and a click beside the
// image must close it then too.
func TestE2E_LightboxClosesBeforeItsModuleLoads(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := lightboxPanelTestServer(t, true)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	if !pollJS(ctx, `!!window.__gofastr`) {
		t.Fatal("runtime did not boot")
	}
	lightboxOpenTrigger(t, ctx, "open-wide")
	var open bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`[data-cui-widget="lb"] figcaption`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules.lightbox && document.querySelector('[data-cui-widget="lb"]').matches(':modal')`, &open))
	if !open {
		t.Fatal("a click on the caption closed the lightbox, or its module loaded")
	}
	lightboxClickBesideToolbar(t, ctx)
	lightboxWaitClosed(t, ctx, "click beside toolbar without the module")
}
