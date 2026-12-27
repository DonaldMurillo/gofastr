package ui_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func galleryCaptionTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	lb := ui.Lightbox(ui.LightboxConfig{Name: "lb", ShowCaption: true})
	gal := ui.Gallery(ui.GalleryConfig{
		ID:          "strip",
		Label:       "Strip gallery",
		Variant:     ui.GalleryStrip,
		Lightbox:    "lb",
		CaptionMode: ui.GalleryCaptionOverlay,
		Items: []ui.GalleryItem{
			{Src: "/banner.svg", Alt: "Banner", Caption: "Flight banner", Width: 600, Height: 100},
		},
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
		case req.URL.Path == "/banner.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="600" height="100" viewBox="0 0 600 100"><rect width="600" height="100" fill="#1e293b"/></svg>`)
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
<style>`+th.CSSCustomProperties()+"\n"+css.String()+`body{margin:0;padding:24px}</style>
`+string(gal)+`<div id="ready">ready</div>`+widget.RuntimeTag())
		default:
			r.ServeHTTP(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestE2E_GalleryOverlayCaptionClicks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := galleryCaptionTestServer(t)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	if !pollJS(ctx, `!!window.__gofastr`) {
		t.Fatal("runtime did not boot")
	}

	var pts struct {
		Pos    string  `json:"pos"`
		EmptyX float64 `json:"emptyX"`
		EmptyY float64 `json:"emptyY"`
		TxtX1  float64 `json:"txtX1"`
		TxtX2  float64 `json:"txtX2"`
		TxtY   float64 `json:"txtY"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const cap = document.querySelector('#strip .fui-gallery__caption');
		const r = cap.getBoundingClientRect();
		const range = document.createRange();
		range.selectNodeContents(cap);
		const tr = range.getBoundingClientRect();
		return {
			pos: getComputedStyle(cap).position,
			emptyX: r.right - 20,
			emptyY: r.top + r.height / 2,
			txtX1: tr.left + 2,
			txtX2: tr.right - 2,
			txtY: tr.top + tr.height / 2,
		};
	})()`, &pts))
	if pts.Pos != "absolute" {
		t.Fatalf("caption position = %q, want absolute (sheet not applied)", pts.Pos)
	}

	// Hover then click the empty right side of the caption bar -> opens lightbox.
	chromedptest.MustDo(t, ctx,
		chromedp.MouseEvent(chromedp.MouseMoved, pts.EmptyX, pts.EmptyY),
		chromedp.MouseClickXY(pts.EmptyX, pts.EmptyY),
	)
	if !pollJS(ctx, `document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatalf("clicking empty part of caption bar at (%.0f, %.0f) did not open lightbox", pts.EmptyX, pts.EmptyY)
	}

	// Close lightbox via Escape.
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !pollJS(ctx, `!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatal("Escape did not close lightbox")
	}

	// Hover and drag across caption text -> text is selected, lightbox stays closed.
	chromedptest.MustDo(t, ctx,
		chromedp.MouseEvent(chromedp.MouseMoved, pts.TxtX1, pts.TxtY),
		chromedp.MouseEvent(chromedp.MousePressed, pts.TxtX1, pts.TxtY, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedp.MouseEvent(chromedp.MouseMoved, (pts.TxtX1+pts.TxtX2)/2, pts.TxtY, chromedp.ButtonLeft, func(p *input.DispatchMouseEventParams) { p.Buttons = 1 }),
		chromedp.MouseEvent(chromedp.MouseMoved, pts.TxtX2, pts.TxtY, chromedp.ButtonLeft, func(p *input.DispatchMouseEventParams) { p.Buttons = 1 }),
		chromedp.MouseEvent(chromedp.MouseReleased, pts.TxtX2, pts.TxtY, chromedp.ButtonLeft, chromedp.ClickCount(1)),
	)
	var afterDrag struct {
		Selection string `json:"selection"`
		Open      bool   `json:"open"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({
		selection: String(window.getSelection() || '').trim(),
		open: !!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal'),
	})`, &afterDrag))
	if afterDrag.Selection == "" {
		t.Errorf("dragging across caption text produced empty selection")
	}
	if afterDrag.Open {
		t.Errorf("selecting caption text unexpectedly opened lightbox (selection=%q)", afterDrag.Selection)
	}
}
