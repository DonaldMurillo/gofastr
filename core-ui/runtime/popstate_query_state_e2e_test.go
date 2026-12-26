package runtime

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// stateSite serves one route whose page declares a pane deep-link param,
// counting every request so tests can assert zero-fetch history moves.
func stateSite(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int64
	// The screen shows every tag value it was asked for, so a history
	// move that keeps the wrong content is visible.
	screen := func(r *http.Request) string {
		return `<h1 id="list-screen">List</h1>` +
			`<p id="tags">` + html.EscapeString(fmt.Sprintf("%q", r.URL.Query()["tag"])) + `</p>` +
			`<div id="host" data-hui-pane-deeplink="pane"></div>`
	}
	page := func(r *http.Request) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/list","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + screen(r) +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "List")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			fmt.Fprint(w, screen(r))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(r))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &count
}

// Back across a deep-link push (only a stateful param differs) must not
// refetch the screen, refetching is what discarded the mounted widget
// and made Forward unusable (the v0.44.0 known issue).
func TestStatefulQueryBackForwardZeroFetch(t *testing.T) {
	chromedptest.Parallel(t)
	srv, count := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var stampKept bool
	var afterBack, afterForward string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list"),
		chromedp.WaitVisible(chromedp.ID(`list-screen`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('list-screen').dataset.stamp = 'kept'`),
		// The pane/widget modules record in-page state via the router's
		// choke point; drive it the way they do.
		chromedp.Evaluate[chromedp.Void](`__gofastr._pushURL('/list?pane=secondary:41')`),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.search`, &afterBack),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.search`, &afterForward),
		chromedptest.EvalInto(`document.getElementById('list-screen').dataset.stamp === 'kept'`, &stampKept),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if afterBack != "" {
		t.Errorf("back did not strip the stateful param: %q", afterBack)
	}
	if afterForward != "?pane=secondary:41" {
		t.Errorf("forward did not restore the stateful param: %q", afterForward)
	}
	if !stampKept {
		t.Error("screen content was rebuilt on a stateful-only history move")
	}
	if got := count.Load(); got != 1 {
		t.Errorf("stateful back/forward fetched the screen (%d requests, want 1)", got)
	}
}

// A non-stateful query diff (?p=2, pagination pushed via push-state) IS
// screen identity: back must refetch (or cache-replay) as before.
func TestIdentityQueryBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, count := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var stamp bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list"),
		chromedp.WaitVisible(chromedp.ID(`list-screen`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('list-screen').dataset.stamp = 'kept'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr._pushURL('/list?p=2')`),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('list-screen').dataset.stamp === 'kept'`, &stamp),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	// The back over an identity param must reload the screen, from the
	// LRU cache here (the boot entry for /list), so no second network
	// request, but never a silent skip: the content is re-swapped and
	// the stamp is gone.
	if stamp {
		t.Error("identity-query back did not re-render the screen")
	}
	if got := count.Load(); got != 1 {
		t.Errorf("identity back should replay the cached screen (%d requests, want 1)", got)
	}
}

// A repeated query key is screen identity value by value: Back from
// ?tag=a&tag=c to ?tag=a&tag=b compared only the first value of each
// key, called the move stateful-only, and left the a,c screen under the
// a,b URL.
func TestRepeatedQueryBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var tags string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list?tag=a&tag=b"),
		chromedp.WaitVisible(chromedp.ID(`list-screen`)),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/list?tag=a&tag=c')`),
		chromedp.WaitVisible(`//p[@id="tags"][text()='["a" "c"]']`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.Into(&tags, chromedp.Text(chromedp.ID(`tags`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if tags != `["a" "b"]` {
		t.Errorf("back to ?tag=a&tag=b shows tags %s, want [\"a\" \"b\"]", tags)
	}
}

// A key present with an empty value is not the key absent, in either
// direction: Back from ?tag= to the bare path, and Forward again, each
// read both sides as "" and kept the screen they left.
func TestEmptyQueryValueBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var afterBack, afterForward string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list"),
		chromedp.WaitVisible(chromedp.ID(`list-screen`)),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/list?tag=')`),
		chromedp.WaitVisible(`//p[@id="tags"][text()='[""]']`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.Into(&afterBack, chromedp.Text(chromedp.ID(`tags`))),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.Into(&afterForward, chromedp.Text(chromedp.ID(`tags`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if afterBack != "[]" {
		t.Errorf("back to the bare path shows tags %s, want []", afterBack)
	}
	if afterForward != `[""]` {
		t.Errorf("forward to ?tag= shows tags %s, want [\"\"]", afterForward)
	}
}
