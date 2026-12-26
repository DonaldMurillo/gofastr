package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Screen-cache invalidation contract: X-Gofastr-Invalidate on an RPC
// response evicts the named screens from the per-tab cache so the next
// visit re-fetches; __gofastr.invalidate/refresh are the JS mirrors.
//
// Every screen renders "name N" where N is that URI's server fetch
// count, a repeat of the same N proves a cache hit, a bump proves a
// re-fetch.

// invalidationSrv serves a home page (links + mutation buttons), three
// item screens (partial renders with per-URI fetch counters), and an
// /entry page that renders full-document or partial depending on the
// nav header (the initial-page-cache case).
func invalidationSrv(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	// toggleaction left the embedded modules for the behaviour seam:
	// framework/ui registers it beside the Go that renders its markup,
	// and this package's test binary cannot link framework/ui (an
	// import cycle), so the adapter is registered from its real
	// source on disk, in an isolated registry, and the page carries
	// the inline behaviours block the kernel reads. The bytes are the
	// ones the host serves; only the registration's origin differs.
	registry.IsolateForTest(t)
	// The retired framework/ui/toggleaction adapter is gone; the
	// action lifecycle is the headless module's now. The fixture
	// registers that module exactly as its owner package does, so the
	// invalidation scenarios run against the real binder.
	headlessJS, err := os.ReadFile("../../framework/headless/behavior.js")
	if err != nil {
		t.Fatalf("reading framework/headless/behavior.js: %v", err)
	}
	registry.RegisterBehavior("headless", string(headlessJS),
		registry.Markers("[data-hui-reveal]", "[data-hui-color]",
			"[data-hui-form-errors]", "[data-hui-action]", "[data-hui-drop]",
			"[data-hui-system]", "[data-hui-table]"), registry.Requires("action"))
	behaviorsBlock := string(BehaviorsJSON())

	var mu sync.Mutex
	counts := map[string]int{}
	bump := func(uri string) int {
		mu.Lock()
		defer mu.Unlock()
		counts[uri]++
		return counts[uri]
	}

	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/items"},{"path":"/items/42"},{"path":"/entry"},{"path":"/redir"}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	// Demand modules (the toggle step loads toggleaction).
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
	partial := func(w http.ResponseWriter, name string, n int) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprintf(w, `<h1 id="v">%s %d</h1><a id="home" href="/">home</a>`, name, n)
	}
	mux.HandleFunc("/items", func(w http.ResponseWriter, r *http.Request) {
		partial(w, "items-"+r.URL.Query().Get("view"), bump(r.URL.RequestURI()))
	})
	mux.HandleFunc("/items/42", func(w http.ResponseWriter, r *http.Request) {
		partial(w, "detail", bump(r.URL.RequestURI()))
	})
	mux.HandleFunc("/entry", func(w http.ResponseWriter, r *http.Request) {
		n := bump(r.URL.RequestURI())
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			partial(w, "entry", n)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>entry</title>%s</head><body>
  <main role="main" tabindex="-1"><h1 id="v">entry %d</h1><a id="home" href="/">home</a></main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, routesJSON, n)
	})
	// Mutation endpoints, one per header shape under test. Each returns
	// a distinct body; the buttons carry data-cui-rpc-signal="mut", so
	// the body lands in the #mutsig span AFTER the runtime processed
	// the response headers, waiting for that text is a deterministic
	// "eviction already happened" barrier (no sleeps).
	mut := func(header, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set("X-Gofastr-Invalidate", header)
			}
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/mut-items", mut(`["/items"]`, "did-items"))
	mux.HandleFunc("/mut-exact", mut(`["/items?view=open"]`, "did-exact"))
	mux.HandleFunc("/mut-all", mut(`["*"]`, "did-all"))
	mux.HandleFunc("/mut-bad", mut(`not-json`, "did-bad"))
	// Failed mutation: the header on a non-2xx must be ignored. The
	// error path writes {ok:false,…} into the signal, so #mutsig's text
	// changing away from the previous marker is the barrier.
	mux.HandleFunc("/mut-fail", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Invalidate", `["*"]`)
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	// Policy redirect that also invalidates: eviction must be applied
	// BEFORE the X-Gofastr-Location chase so the redirect target is
	// fetched fresh even though a plain nav does not bypass the cache.
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Invalidate", `["/items"]`)
		w.Header().Set("X-Gofastr-Location", "/items?view=open")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>inval</title>%s<script type="application/json" id="gofastr-behaviors">%s</script></head><body>
  <main role="main" tabindex="-1">
    <a id="open" href="/items?view=open">open</a>
    <a id="closed" href="/items?view=closed">closed</a>
    <a id="detail" href="/items/42">detail</a>
    <a id="toentry" href="/entry?x=1">entry</a>
    <a id="redir" href="/redir">redir</a>
    <button id="mut-items" data-cui-rpc="/mut-items" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">a</button>
    <button id="mut-fail" data-cui-rpc="/mut-fail" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">e</button>
    <button id="tog" data-hui-action="" data-hui-action-endpoint="/mut-items" data-state="idle">
      <span data-hui-action-idle>t</span><span data-hui-action-done hidden>c</span>
    </button>
    <button id="mut-exact" data-cui-rpc="/mut-exact" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">b</button>
    <button id="mut-all" data-cui-rpc="/mut-all" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">c</button>
    <button id="mut-bad" data-cui-rpc="/mut-bad" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">d</button>
    <span id="mutsig" data-cui-signal="mut"></span>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, routesJSON, behaviorsBlock)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// waitText polls until sel's textContent equals want, tolerating
// swap latency without fixed sleeps.
func waitText(sel, want string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](
		fmt.Sprintf(`document.querySelector(%q)?.textContent === %q`, sel, want), chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
}

// visit clicks the home-page link `id` and asserts the screen shows
// `want`, then returns home.
func visit(id, want string) []chromedp.Action[chromedp.Void] {
	return []chromedp.Action[chromedp.Void]{
		chromedp.Click(chromedp.ID("#" + id)),
		waitText("#v", want),
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("mut-items")),
	}
}

func TestInvalidateHeaderEviction(t *testing.T) {
	srv := invalidationSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	// mutate clicks a mutation button and waits for the response body
	// to land in the signal-bound #mutsig span. The runtime writes the
	// signal AFTER processing response headers, so once the marker
	// shows, X-Gofastr-Invalidate has been applied, a deterministic
	// barrier where a fixed sleep flaked on slow CI runners.
	mutate := func(id, marker string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{
			chromedp.Click(chromedp.ID("#" + id)),
			waitText("#mutsig", marker),
		}
	}

	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// #ready proves the DOM, not the runtime, on a slow runner the
		// first click can beat hydration and fall back to a hard load,
		// desyncing the fetch counters. Wait for the router to exist.
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	}
	// Seed the cache with three screens.
	steps = append(steps, visit("open", "items-open 1")...)
	steps = append(steps, visit("closed", "items-closed 1")...)
	steps = append(steps, visit("detail", "detail 1")...)
	// Malformed header: mutation succeeds, cache untouched.
	steps = append(steps, mutate("mut-bad", "did-bad")...)
	steps = append(steps, visit("open", "items-open 1")...)
	// Exact-query selector: only that variant re-fetches.
	steps = append(steps, mutate("mut-exact", "did-exact")...)
	steps = append(steps, visit("open", "items-open 2")...)
	steps = append(steps, visit("closed", "items-closed 1")...)
	// Queryless selector: every query variant re-fetches, the detail
	// page (different pathname) survives.
	steps = append(steps, mutate("mut-items", "did-items")...)
	steps = append(steps, visit("open", "items-open 3")...)
	steps = append(steps, visit("closed", "items-closed 2")...)
	steps = append(steps, visit("detail", "detail 1")...)
	// Wildcard clears everything.
	steps = append(steps, mutate("mut-all", "did-all")...)
	steps = append(steps, visit("detail", "detail 2")...)
	// Non-2xx: the header on a failed mutation is ignored, detail
	// still serves from cache. The error path writes {ok:false,…} into
	// the signal, so waiting for the marker to leave "did-all" is the
	// barrier.
	steps = append(steps,
		chromedp.Click(chromedp.ID("mut-fail")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#mutsig')?.textContent !== 'did-all'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	)
	steps = append(steps, visit("detail", "detail 2")...)
	// Redirect + invalidate on one response: eviction happens before
	// the X-Gofastr-Location chase, so the redirect target re-fetches
	// (a plain nav would otherwise serve the cached copy).
	steps = append(steps,
		chromedp.Click(chromedp.ID("redir")),
		waitText("#v", "items-open 4"),
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("tog")),
	)
	// ToggleAction is a mutation surface too, its commit consumes the
	// header before setState('committed'), so data-state flipping is
	// the barrier.
	steps = append(steps,
		chromedp.Click(chromedp.ID("tog")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#tog')?.getAttribute('data-state') === 'committed'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	)
	steps = append(steps, visit("open", "items-open 5")...)

	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
}

func TestInvalidateJSAndRefresh(t *testing.T) {
	srv := invalidationSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var n int
	var search string
	if err := chromedp.Do(ctx,
		// Land directly on a query-bearing URL, the initial screen must
		// be cached under pathname+search.
		chromedp.Navigate(srv.URL+"/entry?x=1"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
		waitText("#v", "entry 1"),
		// Away and back: cache hit proves the initial-page keying.
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("toentry")),
		chromedp.Click(chromedp.ID("toentry")),
		waitText("#v", "entry 1"),
		// Exact-selector JS eviction, then back and forth: re-fetch.
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("toentry")),
		chromedptest.EvalInto(`(window.__gofastr.invalidate('/entry?x=1'), 1)`, &n),
		chromedp.Click(chromedp.ID("toentry")),
		waitText("#v", "entry 2"),
		// refresh(): re-render the current screen in place, the URL,
		// including a #fragment, must survive untouched.
		chromedptest.EvalInto(`(location.hash = '#keep', window.__gofastr.refresh(), 1)`, &n),
		waitText("#v", "entry 3"),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &search),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if search != "/entry?x=1#keep" {
		t.Fatalf("URL after refresh = %q, want /entry?x=1#keep", search)
	}
}
