package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	moduleLoadedExpr = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.headless)`
	bootSettledExpr  = `(document.readyState === 'interactive' || document.readyState === 'complete') && !!window.__gofastr`
	awayRoutes       = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script>`
)

type behaviorServer struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func behaviorBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	chromedptest.Parallel(t)
	return chromedptest.Context(t, chromedptest.Reusable(), chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
}

func freshBehaviorBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	chromedptest.Parallel(t)
	return chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
}

func startBehaviorServer(t *testing.T, body string, extra ...func(mux *http.ServeMux)) *behaviorServer {
	t.Helper()
	chromedptest.Parallel(t)
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := runtime.Module(BehaviorName)
	if !ok {
		t.Fatalf("%s is not served by runtime.Module", BehaviorName)
	}
	block := runtime.BehaviorsJSON()
	if block == nil {
		t.Fatal("runtime.BehaviorsJSON returned nil")
	}
	b := &behaviorServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__hui/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/__hui/fail", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnprocessableEntity) })
	mux.HandleFunc("/__gofastr/runtime/headless.js", func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(mod))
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
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { chromeShellPage(w, "", body) })
	b.srv = httptest.NewServer(mux)
	t.Cleanup(b.srv.Close)
	return b
}

func behaviorPage(t *testing.T, b *behaviorServer) context.Context {
	t.Helper()
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDof(t, ctx, "navigating to behavior page",
		chromedp.Navigate(b.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	return ctx
}

func modLoadedExpr(modules ...string) string {
	if len(modules) == 0 {
		return bootSettledExpr
	}
	parts := make([]string, len(modules))
	for i, m := range modules {
		parts[i] = fmt.Sprintf(`window.__gofastr.loadedModules[%q]`, m)
	}
	return `!!(window.__gofastr && window.__gofastr.loadedModules && ` + strings.Join(parts, ` && `) + `)`
}

func openBehavior(t *testing.T, body string, modules ...string) context.Context {
	t.Helper()
	_, ctx := openBehaviorMux(t, body, nil, modules...)
	return ctx
}

func openBehaviorMux(t *testing.T, body string, extra func(*http.ServeMux), modules ...string) (*behaviorServer, context.Context) {
	t.Helper()
	var opts []func(*http.ServeMux)
	if extra != nil {
		opts = []func(*http.ServeMux){extra}
	}
	b := startBehaviorServer(t, body, opts...)
	ctx := behaviorPage(t, b)
	mustPoll(t, ctx, modLoadedExpr(modules...), "modules never loaded: "+strings.Join(modules, ","))
	return b, ctx
}

func pollTrue(ctx context.Context, js string) bool {
	for range 40 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func mustPoll(t *testing.T, ctx context.Context, js, msg string) {
	t.Helper()
	if !pollTrue(ctx, js) {
		t.Fatal(msg)
	}
}

func mustPollf(t *testing.T, ctx context.Context, js, format string, args ...any) {
	t.Helper()
	if !pollTrue(ctx, js) {
		t.Fatalf(format, args...)
	}
}

func mustEval(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js))
}

func evalString(t *testing.T, ctx context.Context, js string) string {
	t.Helper()
	var s string
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &s))
	return s
}

func evalBool(t *testing.T, ctx context.Context, js string) bool {
	t.Helper()
	var v bool
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &v))
	return v
}

func evalInt(t *testing.T, ctx context.Context, js string) int {
	t.Helper()
	var n int
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &n))
	return n
}

func evalInto[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var v T
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &v))
	return v
}

func pressKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](fmt.Sprintf(
		`document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {key: %q, bubbles: true, cancelable: true}))`, key))
}

func dispatchKey(t *testing.T, ctx context.Context, selector, key string) {
	t.Helper()
	target := `document.activeElement`
	if selector != "" {
		target = fmt.Sprintf(`document.querySelector(%q)`, selector)
	}
	mustEval(t, ctx, fmt.Sprintf(`%s.dispatchEvent(new KeyboardEvent('keydown', {key: %q, bubbles: true, cancelable: true}))`, target, key))
}

func mustClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(selector)))
}

func mustFocus(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(selector)))
}

func mustSendKeys(t *testing.T, ctx context.Context, selector, text string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(selector), text))
}

func readMenuRadioStates(t *testing.T, ctx context.Context, selector string) map[string]string {
	t.Helper()
	state := evalString(t, ctx, `JSON.stringify(Array.from(document.querySelectorAll('`+selector+`')).map(r => [r.textContent.trim(), r.getAttribute('aria-checked')]))`)
	var pairs [][2]string
	if err := json.Unmarshal([]byte(state), &pairs); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range pairs {
		out[p[0]] = p[1]
	}
	return out
}

func shellPage(w http.ResponseWriter, body string) { chromeShellPage(w, "", body) }

func chromeShellPage(w http.ResponseWriter, chrome, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	header := ""
	if chrome != "" {
		header = "<header>" + chrome + "</header>"
	}
	fmt.Fprintf(w, `<!doctype html><html><head><title>headless</title>`+
		`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
		`%s<main role="main"><span id="ready">ready</span>%s</main>`+
		`<script src="/__gofastr/runtime.js"></script></body></html>`, runtime.BehaviorsJSON(), header, body)
}

func awaitRelease(request *http.Request, release <-chan struct{}) bool {
	select {
	case <-release:
		return true
	case <-request.Context().Done():
		return false
	}
}

func waitSignal(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}
