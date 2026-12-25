package ui_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func allKitCSS(th style.Theme) string {
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteByte('\n')
	}
	return css.String()
}

func kitHead(t *testing.T, anchorPositioning bool) string {
	t.Helper()
	th := theme.Default()
	sheet := allKitCSS(th)
	if !anchorPositioning {
		sheet = withoutBlock(t, sheet, "@supports (anchor-scope: --x) and (position-area: top) {")
	}
	return "<style>" + th.CSSCustomProperties() + "\n" + sheet + "</style>"
}

func matchingCloseBrace(s string, from int) int {
	depth := 0
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func withoutBlock(t *testing.T, css, head string) string {
	t.Helper()
	if !strings.Contains(css, head) {
		t.Fatalf("the sheet has no %q block", head)
	}
	for {
		at := strings.Index(css, head)
		if at < 0 {
			return css
		}
		end := matchingCloseBrace(css, at)
		if end < 0 {
			t.Fatalf("the %q block never closes", head)
		}
		css = css[:at] + css[end+1:]
	}
}

func themeToggleTestPage(t *testing.T, body string, extra ...func(mux *http.ServeMux)) *httptest.Server {
	t.Helper()
	return themeTestPageWithHead(t, "", body, extra...)
}

func themeTestPageWithHead(t *testing.T, head, body string, extra ...func(mux *http.ServeMux)) *httptest.Server {
	t.Helper()
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	block := runtime.BehaviorsJSON()
	if block == nil {
		t.Fatal("runtime.BehaviorsJSON returned nil")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	for _, add := range extra {
		add(mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head>%s`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
			`<main role="main"><span id="ready">ready</span>%s</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`, head, block, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func moduleTestCtx(t *testing.T, body string, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return moduleTestCtxMux(t, body, nil, pre...)
}

func moduleTestCtxMux(t *testing.T, body string, extra func(mux *http.ServeMux), pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	var adds []func(mux *http.ServeMux)
	if extra != nil {
		adds = append(adds, extra)
	}
	srv := themeToggleTestPage(t, body, adds...)
	return moduleTestCtxURL(t, srv.URL, pre...)
}

func moduleTestCtxURL(t *testing.T, url string, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t)
	actions := append(append([]chromedp.Action[chromedp.Void]{}, pre...),
		chromedp.Navigate(url),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	chromedptest.MustDo(t, ctx, actions...)
	return ctx
}

func kitStyleTag(extraCSS string) string {
	th := theme.Default()
	return "<style>" + th.CSSCustomProperties() + "\n" + allKitCSS(th) + "\n" + extraCSS + "</style>"
}

func openKitPage(t *testing.T, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return openKitPageWithHead(t, "", body, w, h, pre...)
}

func openKitPageCSS(t *testing.T, extraCSS, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return openKitPageWithHead(t, "<style>"+extraCSS+"</style>", body, w, h, pre...)
}

func openKitPageWithHead(t *testing.T, extraHead, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := themeTestPageWithHead(t, kitHead(t, true)+extraHead, body)
	acts := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(w, h)}, pre...)
	return moduleTestCtxURL(t, srv.URL, acts...)
}

func mustExecJS(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js))
}

func prefersScheme(scheme string) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{
		{Name: "prefers-color-scheme", Value: scheme},
	}})
}

func emulateFocus() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	})
}

func pollJS(ctx context.Context, js string) bool {
	for range 40 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func mustPollJS(t *testing.T, ctx context.Context, js, msg string) {
	t.Helper()
	if !pollJS(ctx, js) {
		t.Fatal(msg)
	}
}

func evalString(ctx context.Context, js string) string {
	var s string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(js, &s))
	return s
}

func evalJS(t *testing.T, ctx context.Context, js string, out any) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, out))
}

func evalInto[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var out T
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, &out))
	return out
}

func evalStr(t *testing.T, ctx context.Context, js string) string {
	t.Helper()
	return evalInto[string](t, ctx, js)
}

func evalBool(t *testing.T, ctx context.Context, js string) bool {
	t.Helper()
	return evalInto[bool](t, ctx, js)
}

func evalBox(t *testing.T, ctx context.Context, js string) map[string]float64 {
	t.Helper()
	return evalInto[map[string]float64](t, ctx, js)
}

func moduleLoaded(name string) string {
	return `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['` + name + `'])`
}
