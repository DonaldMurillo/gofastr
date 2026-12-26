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

// commitSite serves /a and /b in one layout, with form beside main in
// the layout (it stays connected across a navigation) or inside /a's
// main. Its transport holds the form's 422 until window.__release(),
// holds the navigation to /b until window.__releaseNav() while
// window.__holdNav is set, and fails every fetch of /fail. With
// envelope set the layout holds an outlet, so the envelope module's
// navigator runs the navigations.
func commitSite(t *testing.T, form string, inLayout, envelope bool) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	content := func(path string) string {
		inner := `<h1 id="page">` + path + `</h1><a id="to-b" href="/b">to b</a> <a id="to-fail" href="/fail">to fail</a>`
		if path == "/a" && !inLayout {
			inner += form
		}
		return inner
	}
	layoutForm, outlet := "", ""
	if inLayout {
		layoutForm = form
	}
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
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
			if envelope {
				w.Header().Set("X-Gofastr-Envelope", "2")
				fmt.Fprint(w, `<template data-cui-fill="l:site">`+content(r.URL.Path)+`</template>`+
					`<template data-cui-fill="l:site#side">SIDE</template>`)
				return
			}
			fmt.Fprint(w, content(r.URL.Path))
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>commit</title>
<script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]},{"path":"/fail","layouts":["l:site"]}]</script>
<script>
window.__gofastr_transport = (input, init) => {
  const u = String((input && input.url) || input);
  if (u.endsWith('/fail')) return Promise.reject(new TypeError('offline'));
  const p = fetch(input, init);
  if (window.__holdNav && u.endsWith('/b')) return new Promise((r) => { window.__releaseNav = () => r(p); });
  if (!u.includes('/rpc/refuse')) return p;
  return new Promise((r) => { window.__release = () => r(p); });
};
</script></head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+layoutForm+`
<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+content(r.URL.Path)+`</main></div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	}
	mux.HandleFunc("/a", page)
	mux.HandleFunc("/b", page)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

var commitForms = map[string]string{
	"rpc":   `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">`,
	"plain": `<form id="f" action="/rpc/refuse" method="POST" data-cui-spa>`,
}

func commitForm(kind string) string {
	return commitForms[kind] + `<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div>
<button type="submit" id="save">Save</button></form>`
}

// A refusal belongs to the page that was showing when its submit went
// out, and a page changes when a navigation commits its swap, not when
// it starts. A layout form submitted while /a still shows, during a
// navigation to /b that commits before the 422 answers, is /a's: it is
// dropped on /b. Before the fix the epoch moved when the navigation
// started, so the submit took /b's epoch and its refusal read on /b.
func TestRefusalSentDuringNavigationIsDroppedAfterCommit(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, envelope := range []bool{false, true} {
			name := kind + " plain navigator"
			if envelope {
				name = kind + " envelope navigator"
			}
			t.Run(name, func(t *testing.T) { runSentDuringNavigation(t, kind, envelope) })
		}
	}
}

func runSentDuringNavigation(t *testing.T, kind string, envelope bool) {
	srv := commitSite(t, commitForm(kind), true, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, envelopeRan bool
	var region string
	var invalid int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; window.__holdNav = true`),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`!!window.__releaseNav`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__releaseNav()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__release()`),
		chromedp.Sleep(600*time.Millisecond), // the refusal, the formerrors load and its 50ms beat
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
		chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &invalid),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft || envelopeRan != envelope {
		t.Fatalf("fixture: client navigation %v, envelope navigator %v (want %v)", soft, envelopeRan, envelope)
	}
	if region != "" || invalid != 0 {
		t.Errorf("/a's refusal, sent before /b committed, reported on /b: region %q, %d controls marked invalid", region, invalid)
	}
}

// A navigation that fails leaves the reader on the page they were on, so
// a refusal that answers after it is still that page's and is reported.
// Before the fix the failed navigation moved the epoch and the refusal
// was dropped: Save did nothing the reader could see.
func TestRefusalAfterFailedNavigationIsReported(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, inLayout := range []bool{false, true} {
			name := kind + " in main"
			if inLayout {
				name = kind + " in layout"
			}
			t.Run(name, func(t *testing.T) { runAfterFailedNavigation(t, kind, inLayout) })
		}
	}
}

func runAfterFailedNavigation(t *testing.T, kind string, inLayout bool) {
	srv := commitSite(t, commitForm(kind), inLayout, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft bool
	var region, path string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-fail`)),
		// The navigation failed: its toast shows and the URL is back on /a.
		chromedp.Poll[chromedp.Void](`!!document.querySelector('.cui-nav-toast.is-visible') && location.pathname === '/a'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__release()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond), // past the 50ms beat
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
		chromedptest.EvalInto(`document.getElementById('page').textContent`, &path),
	); err != nil {
		t.Fatalf("chromedp: %v (the refusal on /a after a failed navigation was likely dropped)", err)
	}
	if !soft || path != "/a" {
		t.Fatalf("fixture: client navigation %v, page shown %q; want the failed navigation to stay on /a", soft, path)
	}
	if !strings.Contains(region, "Email: is required") {
		t.Errorf("the region reads %q after the refusal on /a, want Email's sentence", region)
	}
}

// Only the newest submit owns a plain form, its success as much as its
// refusal. The newer PUT's 422 answers first and the older PUT's 204
// after it: the newer refusal stays in place and read, and the form is
// never reported clean (a leave guard would drop its dirt). Before the
// fix the older success cleared the newer refusal and reported ok.
func TestPlainFormOlderSuccessKeepsNewerRefusal(t *testing.T) {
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
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.FormValue("email") == "old@example.com" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is taken"]}}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>put</title><script>
window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/save')) return p;
  return new Promise((r) => { (window.__held ||= {})[String(init.body)] = () => r(p); });
};
addEventListener('gofastr:formresult', (e) => (window.__results ||= []).push(e.detail.ok));
</script></head><body>
<form id="f" action="/save" method="PUT" data-cui-spa>
  <div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="old@example.com"></div>
  <button type="submit" id="save">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	const older, newer = `email=old%40example.com`, `email=new%40example.com`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var invalid, region string
	var results []bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('formerrors')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__held?.['`+older+`']`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('email').value = 'new@example.com'`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__held?.['`+newer+`']`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held['`+newer+`']()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__held['`+older+`']()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-invalid') || ''`, &invalid),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
		chromedptest.EvalInto(`window.__results || []`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("fixture: the server answered %d submits, want 2", hits.Load())
	}
	if invalid != "true" || !strings.Contains(region, "Email: is taken") {
		t.Errorf("the older success erased the newer refusal: aria-invalid %q, region %q", invalid, region)
	}
	for _, ok := range results {
		if ok {
			t.Errorf("formresult reported the form clean after its newer submit was refused (results %v)", results)
			break
		}
	}
}

// A form's success takes back only its own sentence from the polite
// region. Two forms refuse in one beat and both sentences show; the
// first then saves, and the region still reads the second's, which is
// still refused, until it saves too. Before the fix the first save
// emptied the whole region.
func TestOneFormSuccessKeepsTheOthersRefusal(t *testing.T) {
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
	// Each form's first submit is refused, every later one saves.
	refuseOnce := func(field string) http.HandlerFunc {
		var n atomic.Int32
		return func(w http.ResponseWriter, _ *http.Request) {
			if n.Add(1) > 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":"validation failed","fields":{%q:["is required"]}}`, field)
		}
	}
	mux.HandleFunc("/rpc/a", refuseOnce("first"))
	mux.HandleFunc("/rpc/b", refuseOnce("second"))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>two</title><script>
window.__hold = true;
window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!window.__hold || !String((input && input.url) || input).includes('/rpc/')) return p;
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

	const regionText = `document.getElementById('cui-form-errors')?.textContent || ''`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var both, afterA, afterB string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`b`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('formerrors')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('a').requestSubmit(); document.getElementById('b').requestSubmit()`),
		chromedp.Poll[chromedp.Void](`(window.__held || []).length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__hold = false; window.__held.forEach((go) => go())`),
		chromedp.Poll[chromedp.Void](regionText+`.includes('First') && `+regionText+`.includes('Second')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(regionText, &both),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('a').requestSubmit()`),
		chromedp.Poll[chromedp.Void](`!document.getElementById('first').hasAttribute('aria-invalid')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(regionText, &afterA),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b').requestSubmit()`),
		chromedp.Poll[chromedp.Void](`!document.getElementById('second').hasAttribute('aria-invalid')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(regionText, &afterB),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(both, "First: is required") || !strings.Contains(both, "Second: is required") {
		t.Fatalf("fixture: the region read %q, want both refusals", both)
	}
	if strings.Contains(afterA, "First") || !strings.Contains(afterA, "Second: is required") {
		t.Errorf("after First saved the region reads %q, want only Second's refusal", afterA)
	}
	if afterB != "" {
		t.Errorf("after both saved the region reads %q, want it empty", afterB)
	}
}
