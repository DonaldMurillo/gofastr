package runtime

// The activelink load-time sweep and the data-cui-activelink handover.
// headless.Sidebar marks every leaf data-cui-activelink so the module
// can clear a first-paint aria-current a client navigation left behind.
// The handover covers navigations only: with no navigation the server's
// mark is the truth, even where the href is not exactly the URL
// (Active:true on /orders served at /orders?page=2, or on a detail page).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func activelinkSweepPage(path string) string {
	orders, settings := "", ""
	switch path {
	case "/orders":
		orders = ` aria-current="page"`
	case "/settings":
		settings = ` aria-current="page"`
	}
	return fmt.Sprintf(`<!doctype html><html><head><title>%s</title></head><body>
  <nav aria-label="Sidebar">
    <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
    <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
  </nav>
  <main id="main"><a id="go-settings" href="/settings">Go to settings</a> %s</main>
  <script>window.__gofastr_routes = [{path: "/orders"}, {path: "/settings"}];</script>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, path, orders, settings, path)
}

// activelinkSweepServer serves the sidebar page and its partials. When
// hold is non-nil the activelink module's response waits on it, so a
// test can land a client navigation before the module loads.
func activelinkSweepServer(t *testing.T, hold chan struct{}) *httptest.Server {
	t.Helper()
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
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, r *http.Request) {
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		src, _ := Module("activelink")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			fmt.Fprint(w, r.URL.Path)
			if r.URL.Path == "/settings" {
				// The new page's own nav, marked by the server by section:
				// its href is not the URL, so only the handover rule keeps it.
				fmt.Fprint(w, `<nav aria-label="Settings"><a id="fresh" href="/settings/profile" data-cui-activelink aria-current="page">Profile</a></nav>`)
			}
			return
		}
		// The server settles the current entry by section, the way an
		// app sets SidebarItem.Active: /orders?page=2 is still Orders.
		fmt.Fprint(w, activelinkSweepPage(r.URL.Path))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// navLanded waits for the swap, not the URL: the click handler pushes
// /settings before the partial is fetched, and gofastr:navigate (which
// sets _navigated) fires only once it is applied. Polling the pathname
// alone let a loaded machine release the held module between the two,
// so its load-time sweep saw no navigation and rightly kept the mark.
const navLanded = `location.pathname === '/settings' && !!(window.__gofastr && window.__gofastr._navigated)`

const activelinkLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.activelink)`

func ariaCurrent(id string) string {
	return fmt.Sprintf(`document.getElementById(%q).getAttribute('aria-current') || ''`, id)
}

// TestActiveLeafKeepsMarkOnQueryLoad: a server-marked sidebar leaf at
// /orders?page=2 keeps aria-current once the module loads (no
// navigation happened), and loses it after a client navigation to
// /settings. Before the fix the load-time sweep cleared it at once.
func TestActiveLeafKeepsMarkOnQueryLoad(t *testing.T) {
	chromedptest.Parallel(t)
	srv := activelinkSweepServer(t, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var loaded bool
	var orders string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders?page=2"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedptest.PollInto(activelinkLoaded, &loaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(ariaCurrent("orders"), &orders),
	); err != nil {
		t.Fatalf("load: %v", err)
	}
	if orders != "page" {
		t.Fatalf("the server's mark on /orders was cleared at load with no navigation (aria-current=%q)", orders)
	}

	var path, settings string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
		chromedp.Click(chromedp.ID(`go-settings`)),
		chromedp.Poll[chromedp.Void](navLanded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__softNav === 1 ? location.pathname : 'full load'`, &path),
		chromedptest.EvalInto(ariaCurrent("orders"), &orders),
		chromedptest.EvalInto(ariaCurrent("settings"), &settings),
	); err != nil {
		t.Fatalf("client nav: %v", err)
	}
	if path != "/settings" {
		t.Fatalf("the click did not end in a client navigation to /settings (got %q)", path)
	}
	if orders != "" {
		t.Errorf("the stale mark on /orders survived a client navigation to %s (aria-current=%q)", path, orders)
	}
	if settings != "page" {
		t.Errorf("/settings is not marked after the navigation (aria-current=%q)", settings)
	}
}

// TestLeafMarkClearedIfNavBeforeLoad: the race the handover exists for.
// A client navigation lands before the idle module loads; when it does
// load, its sweep clears the first-paint mark the navigation left on
// the old leaf. Holding the module's response makes the order certain.
func TestLeafMarkClearedIfNavBeforeLoad(t *testing.T) {
	chromedptest.Parallel(t)
	hold := make(chan struct{})
	srv := activelinkSweepServer(t, hold)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var loaded, soft bool
	var orders, settings string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
		chromedp.Click(chromedp.ID(`go-settings`)),
		chromedp.Poll[chromedp.Void](navLanded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__softNav === 1`, &soft),
		chromedptest.EvalInto(activelinkLoaded, &loaded),
		chromedptest.EvalInto(ariaCurrent("orders"), &orders),
	); err != nil {
		t.Fatalf("navigate before load: %v", err)
	}
	if !soft {
		t.Fatal("the click was a full document load, not a client navigation")
	}
	if loaded {
		t.Fatal("the activelink module loaded before the held response was released")
	}
	if orders != "page" {
		t.Fatalf("the navigation itself moved the mark (aria-current=%q): the fixture no longer isolates the module's sweep", orders)
	}
	close(hold)
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(activelinkLoaded, &loaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(ariaCurrent("orders"), &orders),
		chromedptest.EvalInto(ariaCurrent("settings"), &settings),
	); err != nil {
		t.Fatalf("module load: %v", err)
	}
	if orders != "" {
		t.Errorf("the first-paint mark on /orders survived a navigation that landed before load (aria-current=%q): two lit entries", orders)
	}
	if settings != "page" {
		t.Errorf("/settings is not marked after the module loaded (aria-current=%q)", settings)
	}
	// The navigation's own swapped markup carries its server's marks:
	// boot kept the swapped root for the late module, which keeps them
	// and then lets go of the root.
	var fresh string
	var held bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(ariaCurrent("fresh"), &fresh),
		chromedptest.EvalInto(`window.__gofastr._navRoot != null`, &held),
	); err != nil {
		t.Fatalf("read fresh mark: %v", err)
	}
	if fresh != "page" {
		t.Errorf("the server's mark in the swapped-in nav was cleared by the late load (aria-current=%q)", fresh)
	}
	if held {
		t.Error("the module left boot's swapped root on the namespace after taking it")
	}
}

// tabStripServer serves /orders with a tab strip over its query states
// (All, Open) whose server marked the query-less "All" on every state,
// the mark the activelink sweep must not leave beside the exact tab.
func tabStripServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	strip := `<nav aria-label="Tabs"><a id="all" href="/orders" data-cui-activelink aria-current="page">All</a>` +
		`<a id="open" href="/orders?status=open" data-cui-activelink>Open</a></nav>`
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			fmt.Fprint(w, `<span id="landed">`+r.URL.String()+`</span>`+strip)
			return
		}
		fmt.Fprintf(w, `<!doctype html><html><head><title>orders</title></head><body>
  <main id="main"><a id="go-open" href="/orders?status=open">Open orders</a>%s</main>
  <script>window.__gofastr_routes = [{path: "/orders"}, {path: "/home"}];</script>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, strip)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestTabStripKeepsOneCurrentTab: in a nav that links one screen with
// and without a query, the sweep clears a server mark on the query-less
// tab when another tab matched the URL exactly, at load and inside a
// navigation's freshly swapped markup alike.
func TestTabStripKeepsOneCurrentTab(t *testing.T) {
	chromedptest.Parallel(t)
	srv := tabStripServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var loaded, soft bool
	var all, open string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders?status=open"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedptest.PollInto(activelinkLoaded, &loaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(ariaCurrent("all"), &all),
		chromedptest.EvalInto(ariaCurrent("open"), &open),
	); err != nil {
		t.Fatalf("load: %v", err)
	}
	if all != "" || open != "page" {
		t.Errorf("at load: All aria-current=%q, Open aria-current=%q; want only Open current", all, open)
	}

	// The same strip arriving inside a navigation's swapped root.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/home"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedptest.PollInto(activelinkLoaded, &loaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
		chromedp.Click(chromedp.ID(`go-open`)),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('landed')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__softNav === 1`, &soft),
	); err != nil {
		t.Fatalf("client nav: %v", err)
	}
	if !soft {
		t.Fatal("the click was a full document load, not a client navigation")
	}
	var marked []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`[...document.querySelectorAll('[aria-current="page"]')].map((a) => a.id)`, &marked)); err != nil {
		t.Fatalf("read marks: %v", err)
	}
	if len(marked) != 1 || marked[0] != "open" {
		t.Errorf("after a client navigation to /orders?status=open the current tabs are %v, want [open]", marked)
	}
}
