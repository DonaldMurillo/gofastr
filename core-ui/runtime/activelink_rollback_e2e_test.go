package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// activelinkRollbackServer serves /orders and /settings in one layout
// whose nav is a section menu. The activelink module's response waits
// on hold. The page's transport holds a navigation fetch of /settings
// until window.__failNav() rejects it. With envelope set the layout
// holds an outlet, so the envelope module's navigator runs the
// navigation. With eager set its module loads with the page; without,
// the click demand-loads it, queued behind the held activelink module.
func activelinkRollbackServer(t *testing.T, hold chan struct{}, envelope, eager bool) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	outlet, script := "", ""
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
	}
	if eager {
		// The loader runs modules in insertion order, so an envelope
		// module requested after the held activelink one waits on it.
		script = `<script src="/__gofastr/runtime/envelope.js"></script>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
		src, _ := Module("activelink")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		orders, settings := "", ""
		if r.URL.Path == "/settings" {
			settings = ` aria-current="page"`
		} else {
			orders = ` aria-current="page"`
		}
		fmt.Fprintf(w, `<!doctype html><html><head><title>rollback</title>
<script type="application/json" id="gofastr-routes">[{"path":"/orders","layouts":["l:site"]},{"path":"/settings","layouts":["l:site"]}]</script>
<script>
window.__gofastr_transport = (input, init) => {
  const u = String((input && input.url) || input);
  if (!u.endsWith('/settings')) return fetch(input, init);
  return new Promise((_, reject) => { window.__failNav = () => reject(new TypeError('offline')); });
};
</script></head><body><div data-cui-layout="site" data-cui-layout-key="l:site">%s
<nav aria-label="Sections" data-cui-comp="cui-section-menu">
  <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
  <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
</nav>
<main role="main" tabindex="-1" data-cui-layout-slot="l:site"><a id="to-settings" href="/settings">to settings</a></main></div>
<script src="/__gofastr/runtime.js"></script>%s</body></html>`, outlet, orders, settings, script)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A navigation that fails leaves the reader on the page they were on,
// and the nav marks that page. The idle activelink module is held on
// /orders; a navigation to /settings pushes its URL; the module loads
// while that fetch is pending, and then the fetch fails and the URL
// rolls back to /orders. Before the fix the module's first sweep read
// the pushed /settings, marked Settings and cleared Orders, and nothing
// swept again after the rollback: /orders showed with Settings current.
// A cold envelope module loads after activelink (the loader keeps
// order), and core marked neither the page shown nor the busy root
// before requesting it, so activelink swept the pushed /settings.
func TestFailedNavigationKeepsTheShownPageCurrent(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name            string
		envelope, eager bool
	}{
		{"plain navigator", false, false},
		{"envelope navigator", true, true},
		{"cold envelope navigator", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) { runFailedNavigationActiveLink(t, tc.envelope, tc.eager) })
	}
}

func runFailedNavigationActiveLink(t *testing.T, envelope, eager bool) {
	hold := make(chan struct{})
	srv := activelinkRollbackServer(t, hold, envelope, eager)
	// A cold envelope module starts its fetch only after the held
	// activelink module ran, so the pending navigation is its pushed URL.
	pending := `!!window.__failNav && location.pathname === '/settings'`
	if envelope && !eager {
		pending = `location.pathname === '/settings'`
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, loaded, envelopeRan bool
	var orders, settings, path string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders"),
		chromedp.WaitVisible(chromedp.ID(`to-settings`)),
		chromedp.Poll[chromedp.Void](`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1`),
		chromedp.Click(chromedp.ID(`to-settings`)),
		// The navigation is pending: its URL is pushed, its fetch held.
		chromedp.Poll[chromedp.Void](pending, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(activelinkLoaded, &loaded),
	); err != nil {
		t.Fatalf("start navigation: %v", err)
	}
	if loaded {
		t.Fatal("fixture: the activelink module loaded before its held response was released")
	}
	close(hold)
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](activelinkLoaded+` && !!window.__failNav`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__failNav()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/orders' && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(ariaCurrent("orders"), &orders),
		chromedptest.EvalInto(ariaCurrent("settings"), &settings),
	); err != nil {
		t.Fatalf("fail navigation: %v", err)
	}
	if !soft || envelopeRan != envelope || path != "/orders" {
		t.Fatalf("fixture: client navigation %v, envelope navigator %v (want %v), path %q (want /orders)", soft, envelopeRan, envelope, path)
	}
	if orders != "page" || settings != "" {
		t.Errorf("after the failed navigation /orders shows with Orders aria-current=%q, Settings aria-current=%q; want Orders current only", orders, settings)
	}
}
