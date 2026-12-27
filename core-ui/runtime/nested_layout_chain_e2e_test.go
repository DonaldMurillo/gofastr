package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// chainSite builds a two-chain test app entirely from hand-rolled HTML:
//
//	/docs/a, /docs/b   → chain ["l:site", "g:/docs/:docs"]
//	/account           → chain ["l:site"]
//	/items/:id         → chain ["l:site"]
//	/app               → chain ["l:app"] (disjoint root)
//
// It records every request (path + X-Gofastr-From + full/partial) so tests
// can assert exactly which wire shape each navigation used.
type chainReq struct {
	Path    string
	From    string
	Partial bool
}

type chainSite struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []chainReq
}

func (c *chainSite) record(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, chainReq{
		Path:    r.URL.Path,
		From:    r.Header.Get("X-Gofastr-From"),
		Partial: r.Header.Get("X-Gofastr-Navigate") == "1",
	})
}

func (c *chainSite) requests() []chainReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]chainReq(nil), c.reqs...)
}

const chainRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/docs/a","layouts":["l:site","g:/docs/:docs"]},` +
	`{"path":"/docs/b","layouts":["l:site","g:/docs/:docs"]},` +
	`{"path":"/account","layouts":["l:site"]},` +
	`{"path":"/items/:id","layouts":["l:site"]},` +
	`{"path":"/app","layouts":["l:app"]},` +
	`{"path":"/legal","layouts":[]}` +
	`]</script>`

// docsLayer renders the docs group layer (sidebar + slot) around content.
func docsLayer(content string) string {
	return `<div class="cui-screen-group" data-cui-screen-group="/docs/">` +
		`<div data-cui-layout="docs" data-cui-layout-key="g:/docs/:docs" class="layout-docs">` +
		`<nav id="docs-sidebar" aria-label="Sidebar"><a id="to-a" href="/docs/a">A</a><a id="to-b" href="/docs/b">B</a></nav>` +
		`<div class="layout-content" tabindex="-1" data-cui-layout-slot="g:/docs/:docs">` + content + `</div>` +
		`</div></div>`
}

// sitePage renders the full document: site shell (layer 0) around inner.
func sitePage(inner string) string {
	return `<!doctype html><html><head><title>t</title>` + chainRoutes + `</head><body>` +
		`<div data-cui-layout="site" data-cui-layout-key="l:site" class="layout-site">` +
		`<header id="site-header"><a id="to-account" href="/account">Account</a>` +
		`<a id="to-item" href="/items/42">Item</a><a id="to-app" href="/app">App</a>` +
		`<a id="to-legal" href="/legal">Legal</a></header>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main>` +
		`</div><script src="/__gofastr/runtime.js"></script></body></html>`
}

func appPage() string {
	return `<!doctype html><html><head><title>app</title>` + chainRoutes + `</head><body>` +
		`<div data-cui-layout="app" data-cui-layout-key="l:app" class="layout-app">` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:app"><h1 id="app-screen">App</h1></main>` +
		`</div><script src="/__gofastr/runtime.js"></script></body></html>`
}

// newChainSite wires the fixture server. Partial responses follow the
// X-Gofastr-From/X-Gofastr-Swap contract exactly as uihost emits it.
// openDocsA opens /docs/a and waits for its screen.
func (s *chainSite) openDocsA() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Navigate(s.srv.URL+"/docs/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
	)
}

func newChainSite(t *testing.T) *chainSite {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	c := &chainSite{}

	docsScreen := func(id, label string) string {
		return `<h1 id="` + id + `">` + label + `</h1>`
	}
	partial := func(w http.ResponseWriter, swap, title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", title)
		if swap != "" {
			w.Header().Set("X-Gofastr-Swap", swap)
		}
		fmt.Fprint(w, body)
	}

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	for _, p := range []struct{ path, id, label string }{
		{"/docs/a", "screen-a", "A"}, {"/docs/b", "screen-b", "B"},
	} {
		mux.HandleFunc(p.path, func(w http.ResponseWriter, r *http.Request) {
			c.record(r)
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				from := r.Header.Get("X-Gofastr-From")
				switch {
				case from == "/docs/a" || from == "/docs/b":
					// Whole chain shared → bare content below the docs layer.
					partial(w, "g:/docs/:docs", p.label, docsScreen(p.id, p.label))
				case from != "":
					// Shares the site root only → re-render the docs layer.
					partial(w, "l:site", p.label, docsLayer(docsScreen(p.id, p.label)))
				default:
					partial(w, "", p.label, docsScreen(p.id, p.label))
				}
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, sitePage(docsLayer(docsScreen(p.id, p.label))))
		})
	}
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			if r.Header.Get("X-Gofastr-From") != "" {
				partial(w, "l:site", "Account", `<h1 id="account-screen">Account</h1>`)
				return
			}
			partial(w, "", "Account", `<h1 id="account-screen">Account</h1>`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, sitePage(`<h1 id="account-screen">Account</h1>`))
	})
	mux.HandleFunc("/items/42", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			partial(w, "l:site", "Item", `<h1 id="item-screen">Item 42</h1>`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, sitePage(`<h1 id="item-screen">Item 42</h1>`))
	})
	mux.HandleFunc("/app", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, appPage())
	})
	mux.HandleFunc("/legal", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		// A layout-less page: bare <main>, no layer markers at all.
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>legal</title>`+chainRoutes+`</head><body>`+
			`<main role="main" tabindex="-1"><h1 id="legal-screen">Legal</h1></main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})

	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

// Sibling nav inside the docs group must swap only the innermost slot:
// site header AND docs sidebar keep DOM identity, and the request carries
// the origin path.
func TestSiblingNavSwapsInnermostLayer(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept, sidebarKept bool
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept';
			document.getElementById('docs-sidebar').dataset.stamp = 'kept'`),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept),
		chromedptest.EvalInto(`document.getElementById('docs-sidebar').dataset.stamp === 'kept'`, &sidebarKept),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !headerKept || !sidebarKept {
		t.Errorf("shared layers rebuilt on sibling nav (header kept=%v sidebar kept=%v)", headerKept, sidebarKept)
	}
	for _, rq := range site.requests() {
		if rq.Path == "/docs/b" && rq.Partial && rq.From != "/docs/a" {
			t.Errorf("partial to /docs/b carried From=%q, want /docs/a", rq.From)
		}
	}
}

// Navigating from a docs page to /account (shares only the site root)
// must keep the site header, drop the docs layer, and swap at l:site.
func TestMidChainNavRendersDelta(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept bool
	var sidebarCount int
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept'`),
		chromedp.Click(chromedp.ID(`to-account`)),
		chromedp.WaitVisible(chromedp.ID(`account-screen`)),
		chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept),
		chromedptest.EvalInto(`document.querySelectorAll('#docs-sidebar').length`, &sidebarCount),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !headerKept {
		t.Error("site header rebuilt although the root layer is shared")
	}
	if sidebarCount != 0 {
		t.Errorf("docs layer must be gone after leaving the group, found %d sidebars", sidebarCount)
	}
}

// Chains with no shared root swap the whole shell via a full fetch.
func TestCrossChainNavSwapsShell(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var appVisible bool
	var siteHeaderCount int
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Click(chromedp.ID(`to-app`)),
		chromedp.WaitVisible(chromedp.ID(`app-screen`)),
		chromedptest.EvalInto(`!!document.getElementById('app-screen')`, &appVisible),
		chromedptest.EvalInto(`document.querySelectorAll('#site-header').length`, &siteHeaderCount),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !appVisible {
		t.Fatal("app screen did not render")
	}
	if siteHeaderCount != 0 {
		t.Errorf("old shell chrome survived a cross-chain swap (%d site headers)", siteHeaderCount)
	}
	// The nav to /app must have been a FULL fetch (no navigate header).
	for _, rq := range site.requests() {
		if rq.Path == "/app" && rq.Partial {
			t.Error("cross-chain nav used a partial fetch; must full-fetch the new shell")
		}
	}
}

// A concrete URL of a dynamic route must resolve to the route's chain,
// previously the literal-path manifest lookup returned nothing, so the
// nav was treated as cross-layout and rebuilt the shell.
func TestDynamicRouteResolvesChain(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept bool
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept'`),
		chromedp.Click(chromedp.ID(`to-item`)),
		chromedp.WaitVisible(chromedp.ID(`item-screen`)),
		chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !headerKept {
		t.Error("dynamic-route nav rebuilt the shared shell — chain lookup missed the pattern")
	}
	for _, rq := range site.requests() {
		if rq.Path == "/items/42" && !rq.Partial {
			t.Error("dynamic-route nav full-fetched; shared root should partial-swap")
		}
	}
}

// Back-nav replay: a cached sibling entry swaps at its recorded layer
// with no refetch and no duplicated chrome.
func TestCachedRevisitReplaysAtLayer(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var sidebarCount, mainCount int
	var aVisible bool
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Click(chromedp.ID(`to-a`)),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedptest.EvalInto(`!!document.getElementById('screen-a')`, &aVisible),
		chromedptest.EvalInto(`document.querySelectorAll('#docs-sidebar').length`, &sidebarCount),
		chromedptest.EvalInto(`document.querySelectorAll('main').length`, &mainCount),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !aVisible {
		t.Fatal("cached revisit did not render")
	}
	if sidebarCount != 1 || mainCount != 1 {
		t.Errorf("duplicated chrome after cached replay: %d sidebars, %d mains", sidebarCount, mainCount)
	}
	// /docs/a was boot-loaded once; the cached revisit must not refetch it.
	count := 0
	for _, rq := range site.requests() {
		if rq.Path == "/docs/a" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("cached revisit refetched /docs/a (%d requests, want 1)", count)
	}
}

// Leaving a layout chain for a layout-less page must drop the old shell,
// a partial swap into <main> would keep the site chrome around the
// plain page's content.
func TestChainToPlainPageDropsShell(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerCount, keyCount int
	if err := chromedp.Do(ctx,
		site.openDocsA(),
		chromedp.Click(chromedp.ID(`to-legal`)),
		chromedp.WaitVisible(chromedp.ID(`legal-screen`)),
		chromedptest.EvalInto(`document.querySelectorAll('#site-header').length`, &headerCount),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-layout-key]').length`, &keyCount),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if headerCount != 0 || keyCount != 0 {
		t.Errorf("old shell survived nav to a layout-less page (%d headers, %d layer keys)", headerCount, keyCount)
	}
	for _, rq := range site.requests() {
		if rq.Path == "/legal" && rq.Partial {
			t.Error("chain→plain nav used a partial fetch; must full-fetch and replace the shell")
		}
	}
}

// A server echoing a swap boundary the DOM does not have (deploy skew)
// must trigger a full-page recovery, never a wrong-cell swap.
func TestSwapEchoMismatchRecovers(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	page := func(inner string) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/x","layouts":["l:site"]},{"path":"/y","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux.HandleFunc("/x", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(`<h1 id="x-screen">X</h1><a id="to-y" href="/y">Y</a>`))
	})
	fullYs := 0
	mux.HandleFunc("/y", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			// Echo a boundary that does not exist client-side.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:renamed-in-new-deploy")
			fmt.Fprint(w, `<h1 id="y-screen">Y</h1>`)
			return
		}
		fullYs++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(`<h1 id="y-screen">Y</h1>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/x"),
		chromedp.WaitVisible(chromedp.ID(`x-screen`)),
		chromedp.Click(chromedp.ID(`to-y`)),
		chromedp.WaitVisible(chromedp.ID(`y-screen`)),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if fullYs == 0 {
		t.Error("mismatched swap echo did not trigger the full-page recovery")
	}
}
