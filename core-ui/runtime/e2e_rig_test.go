package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// handleRuntimeModules exposes the same split-module route production uses.
// Browser tests that render marker attributes must call it; serving only
// runtime.js would turn a demand-loaded interaction into a false no-op.
func handleRuntimeModules(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
}

func mountCoreJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
}

func mountRuntimeJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	mountCoreJS(t, mux)
	handleRuntimeModules(t, mux)
}

func mountStaticJS(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	js, err := StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/__gofastr/runtime-static.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
}

type siteRoute struct {
	pattern string
	h       http.HandlerFunc
}

func route(pattern string, h http.HandlerFunc) siteRoute { return siteRoute{pattern, h} }

func htmlRoute(pattern, doc string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeHTML(w, doc) })
}

func pageRoute(pattern, body string) siteRoute { return htmlRoute(pattern, htmlPage(body)) }

func jsonRoute(pattern, body string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, body) })
}

func cssRoute(pattern, css string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeCSS(w, css) })
}

func jsRoute(pattern, js string) siteRoute {
	return route(pattern, func(w http.ResponseWriter, _ *http.Request) { writeJS(w, js) })
}

// newRuntimeSite mounts /__gofastr/runtime.js and all demand modules on an
// httptest.Server unless overridden by routes, cleans up with t.Cleanup, and returns the base URL.
func newRuntimeSite(t *testing.T, routes ...siteRoute) string {
	t.Helper()
	return newTestServer(t, func(mux *http.ServeMux) {
		over := make(map[string]bool, len(routes))
		for _, r := range routes {
			over[r.pattern] = true
			mux.HandleFunc(r.pattern, r.h)
		}
		if !over["/__gofastr/runtime.js"] {
			js, err := RuntimeJS()
			if err != nil {
				t.Fatal(err)
			}
			mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) { writeJS(w, js) })
		}
		if !over["/__gofastr/runtime/"] {
			handleRuntimeModules(t, mux)
		}
	})
}

func newTestServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	mux := http.NewServeMux()
	if setup != nil {
		setup(mux)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newRuntimeServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	return newTestServer(t, func(mux *http.ServeMux) {
		mountRuntimeJS(t, mux)
		if setup != nil {
			setup(mux)
		}
	})
}

func newStaticServer(t *testing.T, setup func(*http.ServeMux)) string {
	t.Helper()
	mux := http.NewServeMux()
	mountStaticJS(t, mux)
	if setup != nil {
		setup(mux)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func htmlDoc(head, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` + head +
		`</head><body>` + body + `<script src="/__gofastr/runtime.js"></script></body></html>`
}

func htmlPage(body string) string { return htmlDoc("", body) }

func staticDoc(head, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` + head +
		`</head><body>` + body + `<script src="/__gofastr/runtime-static.js"></script></body></html>`
}

// partialPage serves a full document on initial requests and the bare mainHTML
// fragment with X-Gofastr-Title (plus optional k, v header pairs) on X-Gofastr-Partial: 1.
func partialPage(title, mainHTML string, headerPairs ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Partial") == "1" {
			if title != "" {
				w.Header().Set("X-Gofastr-Title", title)
			}
			for i := 0; i+1 < len(headerPairs); i += 2 {
				w.Header().Set(headerPairs[i], headerPairs[i+1])
			}
			writeHTML(w, mainHTML)
			return
		}
		writeHTML(w, htmlDoc("<title>"+title+"</title>", `<main id="main" role="main" tabindex="-1">`+mainHTML+`</main>`))
	}
}

func writeHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, body)
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, body)
}

func writeJS(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/javascript")
	_, _ = w.Write([]byte(body))
}

func writeCSS(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	fmt.Fprint(w, body)
}

type e2eTab struct {
	t   *testing.T
	ctx context.Context
}

func openTab(t *testing.T, url string, opts ...chromedptest.Option) *e2eTab {
	t.Helper()
	tab := &e2eTab{t: t, ctx: chromedptest.Context(t, opts...)}
	if url != "" {
		tab.navigate(url)
	}
	return tab
}

func wrapTab(t *testing.T, ctx context.Context) *e2eTab {
	t.Helper()
	return &e2eTab{t: t, ctx: ctx}
}

func (tab *e2eTab) do(actions ...chromedp.Action[chromedp.Void]) {
	tab.t.Helper()
	chromedptest.MustDo(tab.t, tab.ctx, actions...)
}

func (tab *e2eTab) navigate(url string) {
	tab.t.Helper()
	tab.do(chromedp.Navigate(url))
}

func (tab *e2eTab) eval(js string) {
	tab.t.Helper()
	tab.do(chromedp.Evaluate[chromedp.Void](js))
}

func (tab *e2eTab) evalStr(js string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalBool(js string) bool {
	tab.t.Helper()
	var out bool
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalInt(js string) int {
	tab.t.Helper()
	var out int
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalFloat(js string) float64 {
	tab.t.Helper()
	var out float64
	tab.do(chromedptest.EvalInto(js, &out))
	return out
}

func (tab *e2eTab) evalJSON(js string, dst any) {
	tab.t.Helper()
	var raw string
	tab.do(chromedptest.EvalInto("JSON.stringify("+js+")", &raw))
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		tab.t.Fatalf("evalJSON %q: %v (raw=%s)", js, err, raw)
	}
}

func (tab *e2eTab) waitJS(js string, opts ...chromedp.PollOption) {
	tab.t.Helper()
	var ok bool
	tab.do(chromedptest.PollInto("Boolean("+js+")", &ok, opts...))
}

func (tab *e2eTab) waitReady(sel string) {
	tab.t.Helper()
	tab.do(chromedp.WaitReady(chromedp.CSS(sel)))
}

func (tab *e2eTab) waitVisible(sel string) {
	tab.t.Helper()
	tab.do(chromedp.WaitVisible(chromedp.CSS(sel)))
}

func (tab *e2eTab) click(sel string) {
	tab.t.Helper()
	tab.do(chromedp.Click(chromedp.CSS(sel)))
}

func (tab *e2eTab) text(sel string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.Into(&out, chromedp.Text(chromedp.CSS(sel))))
	return out
}

func (tab *e2eTab) attr(sel, name string) string {
	tab.t.Helper()
	var out string
	tab.do(chromedptest.AttrInto(&out, chromedp.AttributeValue(chromedp.CSS(sel), name)))
	return out
}
