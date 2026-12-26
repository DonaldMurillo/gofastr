package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// lateRefusalSite serves /a and /b in one layout. form is the form under
// test, rendered inside /a's main (inLayout false: the navigation detaches
// it) or in the layout beside main (inLayout true: it stays connected).
// The host transport holds the form's 422 until window.__release().
func lateRefusalSite(t *testing.T, form string, inLayout bool) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	content := func(path string) string {
		inner := `<h1 id="page">` + path + `</h1><a id="to-b" href="/b">to b</a>`
		if path == "/a" && !inLayout {
			inner += form
		}
		return inner
	}
	layoutForm := ""
	if inLayout {
		layoutForm = form
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/rpc/refuse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
	})
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			w.Header().Set("X-Gofastr-Swap", "l:site")
			fmt.Fprint(w, content(r.URL.Path))
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>late</title>
<script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>
<script>
window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/rpc/refuse')) return p;
  return new Promise((r) => { window.__release = () => r(p); });
};
</script></head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+layoutForm+`
<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+content(r.URL.Path)+`</main></div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	}
	mux.HandleFunc("/a", page)
	mux.HandleFunc("/b", page)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A refusal that answers after the reader moved to another page is the
// left page's: it marks no control and the polite region stays silent,
// whether the navigation detached the form or left it on screen in the
// layout. Before the fix the held 422 read "Email: is required" on the
// new page.
func TestRefusalHeldAcrossNavigationIsDropped(t *testing.T) {
	chromedptest.Parallel(t)
	forms := map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/refuse" method="POST" data-cui-spa>`,
	}
	for _, kind := range []string{"rpc", "plain"} {
		for _, inLayout := range []bool{false, true} {
			name := kind + " detached"
			if inLayout {
				name = kind + " in layout"
			}
			t.Run(name, func(t *testing.T) {
				runHeldRefusalCase(t, forms[kind], inLayout)
			})
		}
	}
}

func runHeldRefusalCase(t *testing.T, formOpen string, inLayout bool) {
	t.Helper()
	form := formOpen + `<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div>
<button type="submit" id="save">Save</button></form>`
	srv := lateRefusalSite(t, form, inLayout)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, loaded bool
	var region string
	var invalid int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__release()`),
		// Long enough for the refusal, the formerrors load and its
		// 50ms announcement beat; a dropped refusal may never load it.
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules?.formerrors`, &loaded),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
		chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &invalid),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("the navigation to /b was a document load, not a client navigation")
	}
	if region != "" || invalid != 0 {
		t.Errorf("a refusal held across the navigation reported on /b: region %q, %d controls marked invalid (formerrors loaded: %v)", region, invalid, loaded)
	}
}

// A plain form's refusal hands its errors to formerrors, which loads on
// that first refusal. A second submit that succeeds while the load is
// still out owns the form: the first refusal must not land after it and
// mark the form invalid again. Before the fix the plain path had no
// supersede guard and the obsolete refusal restored aria-invalid and
// announced it.
func TestPlainFormSuccessBeatsHeldErrorsModule(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name == "formerrors" {
			time.Sleep(800 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/save", func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>plain</title></head><body>
<form id="f" action="/save" method="POST" data-cui-spa>
  <div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div>
  <button type="submit" id="save">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sent int
	var loaded bool
	var invalid, region string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`save`)),
		// The refusal has answered and released the form; formerrors is
		// still on its way.
		chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy') && performance.getEntriesByType('resource').some((e) => e.name.includes('/save'))`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`performance.getEntriesByType('resource').filter((e) => e.name.includes('/save')).length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`performance.getEntriesByType('resource').filter((e) => e.name.includes('/save')).length`, &sent),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules?.formerrors`, &loaded),
		chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-invalid') || ''`, &invalid),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if sent != 2 || !loaded || hits.Load() != 2 {
		t.Fatalf("fixture: %d submits sent, %d answered, formerrors loaded %v; want 2, 2, true", sent, hits.Load(), loaded)
	}
	if invalid != "" || region != "" {
		t.Errorf("the superseded refusal landed after the newer success: aria-invalid %q, region %q", invalid, region)
	}
}

// Two forms refusing inside one announcement beat are both read: the
// region holds each form's sentence. Before the fix the second refusal
// replaced the first's pending text, so only "Second: is required"
// reached assistive tech.
func TestTwoRefusalsInOneBeatAreBothRead(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	refuse := func(field string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":"validation failed","fields":{%q:["is required"]}}`, field)
		}
	}
	mux.HandleFunc("/rpc/a", refuse("first"))
	mux.HandleFunc("/rpc/b", refuse("second"))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>two</title><script>
window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/rpc/')) return p;
  return new Promise((r) => { (window.__held ||= []).push(() => r(p)); });
};
</script></head><body>
<form id="a" data-cui-rpc="/rpc/a" data-cui-rpc-method="POST">
  <div data-hui-field=""><label for="first">First</label><input id="first" name="first" value=""></div>
</form>
<form id="b" data-cui-rpc="/rpc/b" data-cui-rpc-method="POST">
  <div data-hui-field=""><label for="second">Second</label><input id="second" name="second" value=""></div>
</form>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var region string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`b`)),
		// Load formerrors first, so both reports land in the same beat.
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('formerrors')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('a').requestSubmit(); document.getElementById('b').requestSubmit()`),
		chromedp.Poll[chromedp.Void](`(window.__held || []).length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held.forEach((go) => go())`),
		chromedp.Poll[chromedp.Void](`document.getElementById('second').getAttribute('aria-invalid') === 'true' && document.getElementById('first').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond), // past the 50ms beat
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(region, "First: is required") || !strings.Contains(region, "Second: is required") {
		t.Errorf("the region reads %q, want both First's and Second's refusals", region)
	}
}
