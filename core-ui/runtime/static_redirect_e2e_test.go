package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestStaticMode_ClientRedirectRewritesWithoutFetchingStub verifies that
// navigating to an entry.redirect route on a static export (via click or
// __gofastr.navigate) follows chained redirects client-side, preserves query
// and hash, renders the destination <main>, and never fetches the meta-refresh
// redirect stub HTML (which has no <main>).
func TestStaticMode_ClientRedirectRewritesWithoutFetchingStub(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	js, err := StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	var stubHits int32
	routes := `[{"path":"/"},{"path":"/about"},{"path":"/old","redirect":"/about/"},{"path":"/older","redirect":"/old"},{"path":"/promo","redirect":"/about/?plan=team"}]`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	})
	stub := func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&stubHits, 1)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><meta http-equiv="refresh" content="0; url=/about/"></head><body><a href="/about/">Moved</a></body></html>`)
	}
	mux.HandleFunc("/old", stub)
	mux.HandleFunc("/older", stub)
	mux.HandleFunc("/promo", stub)
	mux.HandleFunc("/about/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html data-cui-static><head><title>About</title>`+
			`<script type="application/json" id="gofastr-routes">%s</script></head>`+
			`<body><main><h1 id="about-heading">About Us</h1><a id="goHome" href="/">Home</a></main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`, routes)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html data-cui-static><head><title>Home</title>`+
			`<script type="application/json" id="gofastr-routes">%s</script></head>`+
			`<body><main><h1 id="home-heading">Home</h1>`+
			`<a id="oldLink" href="/old?tab=2#team">Old</a>`+
			`<a id="promoLink" href="/promo?plan=pro&amp;utm_source=x&amp;tag=a&amp;tag=b#pricing">Promo</a>`+
			`<a id="chainLink" href="/older">Older</a>`+
			`</main><script src="/__gofastr/runtime.js"></script></body></html>`, routes)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var hrefAfterClick, headingAfterClick, hrefAfterPromo, hrefAfterNav, pathAfterBack string
	var stayed bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`home-heading`)),
		chromedp.Evaluate[chromedp.Void](`window.__redirMark = 1`),
		// 1. Click a redirect link carrying query + hash.
		chromedp.Click(chromedp.ID(`oldLink`)),
		chromedp.WaitVisible(chromedp.ID(`about-heading`)),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &hrefAfterClick),
		chromedptest.EvalInto(`document.getElementById('about-heading').textContent`, &headingAfterClick),
		// 2. Return home, then click a redirect whose target carries its own query:
		//    target's key wins while nonconflicting source pairs are preserved.
		chromedp.Click(chromedp.ID(`goHome`)),
		chromedp.WaitVisible(chromedp.ID(`home-heading`)),
		chromedp.Click(chromedp.ID(`promoLink`)),
		chromedp.WaitVisible(chromedp.ID(`about-heading`)),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &hrefAfterPromo),
		// 3. Return home, then programmatically navigate (default push) to a chained
		//    redirect and confirm history.back() returns to the originating page.
		chromedp.Click(chromedp.ID(`goHome`)),
		chromedp.WaitVisible(chromedp.ID(`home-heading`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/older?src=api#sec')`),
		chromedp.WaitVisible(chromedp.ID(`about-heading`)),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &hrefAfterNav),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`home-heading`)),
		chromedptest.EvalInto(`location.pathname`, &pathAfterBack),
		chromedptest.EvalInto(`window.__redirMark === 1`, &stayed),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !stayed {
		t.Fatal("redirect navigation reloaded the document instead of staying soft")
	}
	if got := atomic.LoadInt32(&stubHits); got != 0 {
		t.Errorf("client-side redirect fetched the stub HTML %d time(s), want 0", got)
	}
	if hrefAfterClick != "/about/?tab=2#team" {
		t.Errorf("URL after clicking /old?tab=2#team = %q, want /about/?tab=2#team", hrefAfterClick)
	}
	if headingAfterClick != "About Us" {
		t.Errorf("<main> heading after redirect = %q, want About Us", headingAfterClick)
	}
	if hrefAfterPromo != "/about/?plan=team&utm_source=x&tag=a&tag=b#pricing" {
		t.Errorf("URL after clicking /promo = %q, want /about/?plan=team&utm_source=x&tag=a&tag=b#pricing", hrefAfterPromo)
	}
	if hrefAfterNav != "/about/?src=api#sec" {
		t.Errorf("URL after navigate('/older?src=api#sec') = %q, want /about/?src=api#sec", hrefAfterNav)
	}
	if pathAfterBack != "/" {
		t.Errorf("path after history.back() from navigate('/older') = %q, want / (caller push mode must preserve origin)", pathAfterBack)
	}
}
