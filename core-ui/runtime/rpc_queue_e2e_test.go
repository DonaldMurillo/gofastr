package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// dcRig is a gated two-destination outlet site: every navigate answer for /a and /b is held until its gate closes,.
type dcRig struct {
	srv *httptest.Server

	mu    sync.Mutex
	gates map[string]chan struct{}
	plain bool
	hits  map[string]int // navigate requests, by path
}

func (r *dcRig) release(path string) {
	r.mu.Lock()
	g := r.gates[path]
	delete(r.gates, path)
	r.mu.Unlock()
	if g != nil {
		close(g)
	}
}

func (r *dcRig) serveRoute(w http.ResponseWriter, req *http.Request, shell func(string) string) {
	if req.URL.Path != "/" && req.Header.Get("X-Gofastr-Navigate") != "1" {
		name := strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/"))
		writeHTML(w, shell(`<p>MAIN-`+name+`</p>`))
		return
	}
	if req.Header.Get("X-Gofastr-Navigate") == "1" {
		r.mu.Lock()
		if r.hits == nil {
			r.hits = map[string]int{}
		}
		r.hits[req.URL.Path]++
		g, held := r.gates[req.URL.Path]
		r.mu.Unlock()
		if held {
			<-g
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", strings.ToUpper(req.URL.Path))
		w.Header().Set("X-Gofastr-Swap", "l:site")
		name := strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/"))
		if r.plain {
			fmt.Fprintf(w, `MAIN-%s`, name)
			return
		}
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprintf(w, `<template data-cui-fill="l:site">MAIN-%s</template><template data-cui-fill="l:site#aside">ASIDE-%s</template>`, name, name)
		return
	}
	writeHTML(w, shell(`<p id="home">HOME</p>`))
}

// plain drops the outlet, so the core navigator runs the navigations instead of the envelope module.
func newDoubleClickRig(t *testing.T, vt bool, plain ...bool) *dcRig {
	t.Helper()
	r := &dcRig{gates: map[string]chan struct{}{}, plain: len(plain) > 0 && plain[0]}
	vtKinds := ""
	if vt {
		vtKinds = ` data-cui-vt-kinds="fade"`
	}
	outlet := `<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE</div>`
	if r.plain {
		outlet = ""
	}
	shell := func(main string) string {
		return `<!doctype html><html lang="en"` + vtKinds + `><head><title>dc</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script></head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site"><nav><a id="goA" href="/a">A</a><a id="goB" href="/b">B</a></nav>` +
			outlet + `<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + main + `</main></div>` +
			`<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) { r.serveRoute(w, req, shell) })
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

// hold arms a gate so the next navigate answer for path waits.
func (r *dcRig) hold(path string) {
	r.mu.Lock()
	r.gates[path] = make(chan struct{})
	r.mu.Unlock()
}

// TestDoubleClickAppliesWinnerOutlets: two rapid clicks start two navigations; the FIRST click's response is released LAST.
func TestDoubleClickAppliesWinnerOutlets(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))

	// Hold both answers, click A then B (B supersedes A), then apply
	// the WINNER first and let the loser's response arrive last.
	r.hold("/a")
	r.hold("/b")
	chromedptest.MustDof(t, ctx, "double click", chromedp.Click(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goB`)))
	r.release("/b")
	chromedptest.MustDof(t, ctx, "winner never applied", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	// The loser's response arrives now — one full second to settle,
	// far past any commit deferral.
	r.release("/a")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(time.Second))

	var main, aside, url, live string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main), chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside), chromedptest.EvalInto(`location.pathname`, &url), chromedptest.EvalInto(`String(window.__gofastr.currentPath)`, &live))
	if !strings.Contains(main, "MAIN-B") {
		t.Errorf("main = %q after the superseded navigation's response landed last — the loser applied over the winner", main)
	}
	if aside != "ASIDE-B" {
		t.Errorf("outlet = %q, want the winner's ASIDE-B (the loser's fill must never apply)", aside)
	}
	if url != "/b" || live != "/b" {
		t.Errorf("url = %q currentPath = %q, want /b: a superseded navigation must not touch history", url, live)
	}
}

// TestDoubleClickCacheHoldsWinner: the same double click, asserted through the CACHE: after the loser's late.
func TestDoubleClickCacheHoldsWinner(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate/warm", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goB`)), chromedptest.PollInto(`window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"] && document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/', {force: true})`), chromedptest.PollInto(`location.pathname === '/' && document.getElementById('main').textContent.includes('HOME')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.hold("/a")
	r.hold("/b")
	chromedptest.MustDof(t, ctx, "double click", chromedp.Click(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goB`)))
	r.release("/b")
	chromedptest.MustDof(t, ctx, "winner never applied", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.release("/a")
	// Back to the loser's entry: whatever the cache holds for /a, the DOM after Back is the loser's page (replayed or.
	chromedptest.MustDof(t, ctx, "Back to the loser", chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	var aside string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside))
	if aside != "ASIDE-A" {
		t.Errorf("outlet after Back = %q, want ASIDE-A (a replayed entry carries its own fills, never the winner's)", aside)
	}
}

// TestDoubleClickWithTransitionCommit: the same double click on a page that declares a transition vocabulary, so the.
func TestDoubleClickWithTransitionCommit(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate (transition module)", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["transition"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.hold("/a")
	r.hold("/b")
	chromedptest.MustDof(t, ctx, "double click", chromedp.Click(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goB`)))
	r.release("/b")
	chromedptest.MustDof(t, ctx, "winner never applied", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.release("/a")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(time.Second))
	var main string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-B") {
		t.Errorf("main = %q after the loser's commit inside a view transition — the transition module's guard let a superseded swap run", main)
	}
}

// TestHandoffFirstNavNotPoisoned pins the served-page keying of the module's evaluation-time capture: the hand-off's.
func TestHandoffFirstNavNotPoisoned(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	r.hold("/a")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`goA`)))
	r.release("/a")
	chromedptest.MustDof(t, ctx, "the first hand-off navigation never fetched", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	var main string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-A") {
		t.Errorf("main = %q after the first hand-off navigation, want MAIN-A (never the served page's bytes)", main)
	}
}

// TestReturnToPendingPathWins: A, then B, then A again while both answers are held.
func TestReturnToPendingPathWins(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := map[bool]string{true: "core", false: "envelope"}[plain]
		t.Run(name, func(t *testing.T) {
			r := newDoubleClickRig(t, false, plain)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
			r.hold("/a")
			r.hold("/b")
			chromedptest.MustDof(t, ctx, "clicks", chromedp.Click(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goB`)), chromedp.Click(chromedp.ID(`goA`)))
			r.release("/b")
			r.release("/a")
			var main, url string
			chromedptest.MustDo(t, ctx, chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(time.Second), chromedptest.EvalInto(`document.getElementById('main').textContent`, &main), chromedptest.EvalInto(`location.pathname`, &url))
			if url != "/a" || !strings.Contains(main, "MAIN-A") {
				t.Errorf("url = %q, main = %q; want /a showing MAIN-A: the last click lost to the navigation it superseded", url, main)
			}
		})
	}
}

// TestRepeatNavFetchesOnce: repeated forced navigations to the path already in flight join it: one request, however many calls.
func TestRepeatNavFetchesOnce(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := map[bool]string{true: "core", false: "envelope"}[plain]
		t.Run(name, func(t *testing.T) {
			r := newDoubleClickRig(t, false, plain)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
			r.hold("/a")
			chromedptest.MustDof(t, ctx, "navigate", chromedp.Evaluate[chromedp.Void](`for (let i = 0; i < 4; i++) window.__gofastr.navigate('/a', { force: true }); true`))
			time.Sleep(300 * time.Millisecond)
			r.release("/a")
			chromedptest.MustDo(t, ctx, chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
			r.mu.Lock()
			n := r.hits["/a"]
			r.mu.Unlock()
			if n != 1 {
				t.Errorf("four navigations sent %d requests for /a, want 1", n)
			}
		})
	}
}

// TestStaleNavKeepsDedup: after A, B, A, the first A's late answer is stale.
func TestStaleNavKeepsDedup(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := map[bool]string{true: "core", false: "envelope"}[plain]
		t.Run(name, func(t *testing.T) { staleNavKeepsDedup(t, plain) })
	}
}

func staleNavKeepsDedup(t *testing.T, plain bool) {
	r := newDoubleClickRig(t, false, plain)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	r.hold("/a")
	r.hold("/b")
	r.mu.Lock()
	first := r.gates["/a"]
	r.mu.Unlock()
	var once sync.Once
	freeFirst := func() { once.Do(func() { close(first) }) }
	t.Cleanup(func() { freeFirst(); r.release("/a"); r.release("/b") })
	chromedptest.MustDof(t, ctx, "navigations",
		chromedp.Click(chromedp.ID(`goA`)),
		r.awaitHits("/a", 1),
		chromedp.Click(chromedp.ID(`goB`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error { r.hold("/a"); return nil }),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error { freeFirst(); return nil }),
		r.awaitHits("/a", 2),
		// The first A's answer is in and stale; its cleanup has run.
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/a', { force: true }); true`),
		chromedp.Sleep(300*time.Millisecond),
	)
	r.release("/a")
	r.release("/b")
	chromedptest.MustDo(t, ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
	)
	if n := r.count("/a"); n != 2 {
		t.Errorf("sent %d requests for /a, want 2: the stale navigation's cleanup dropped the live one's dedup entry", n)
	}
}

// count reports the navigate requests the rig has seen for path.
func (r *dcRig) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits[path]
}

// awaitHits waits, as a step of chromedp.Do, until the rig has seen n
// navigate requests for path.
func (r *dcRig) awaitHits(path string, n int) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(context.Context, *chromedp.Target) error {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if r.count(path) >= n {
				return nil
			}
		}
		return fmt.Errorf("never saw %d requests for %s", n, path)
	})
}

// postQueueRig serves page under a /rpc that records every body.
type postQueueRig struct {
	mu      sync.Mutex
	bodies  []string
	release chan struct{}
	settled bool // dropFirst: stop dropping once the test has read got
}

func (g *postQueueRig) got() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settled = true
	return append([]string(nil), g.bodies...)
}

// await waits up to 10 s for n bodies and returns what arrived.
func (g *postQueueRig) await(n int) []string {
	deadline := time.Now().Add(10 * time.Second)
	for len(g.got()) < n && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	return g.got()
}

func (g *postQueueRig) serveRPC(t *testing.T, w http.ResponseWriter, r *http.Request, dropFirst bool) {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	g.mu.Lock()
	g.bodies = append(g.bodies, string(b))
	first := len(g.bodies) == 1
	drop := dropFirst && !g.settled
	g.mu.Unlock()
	if drop {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer cannot hijack")
			return
		}
		if conn, _, err := hj.Hijack(); err == nil {
			conn.Close()
		}
		return
	}
	if first {
		select {
		case <-g.release:
		case <-r.Context().Done():
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func newPostQueueRig(t *testing.T, page string, dropFirst bool) (*httptest.Server, *postQueueRig) {
	t.Helper()
	g := &postQueueRig{release: make(chan struct{})}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) { g.serveRPC(t, w, r, dropFirst) })
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { writeHTML(w, htmlPage(page)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-g.release:
		default:
			close(g.release)
		}
	})
	return srv, g
}

const postQueueForm = `<form id="f" data-cui-rpc="/rpc"><input id="t" name="title" value="A"><button type="submit">Save</button></form>`

// submitAs sets the title and submits the form.
func submitAs(v string) string {
	return `(() => { document.getElementById('t').value = ` + fmt.Sprintf("%q", v) + `; document.getElementById('f').requestSubmit(); })()`
}

// A POST form saved as A, edited to B and saved again while A is still out sends B once A answers: the newest value.
func TestFormPOSTResubmitChangedIsQueued(t *testing.T) {
	chromedptest.Parallel(t)
	srv, g := newPostQueueRig(t, postQueueForm, false)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](submitAs("B")), chromedp.Evaluate[chromedp.Void](submitAs("C")), chromedp.Sleep(300*time.Millisecond))
	if b := g.got(); len(b) != 1 {
		t.Fatalf("while A is out the form sent %q, want A alone", b)
	}
	var busy bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('f').getAttribute('aria-busy') === 'true'`, &busy))
	if !busy {
		t.Fatal("a form with a POST out and a save queued is not aria-busy")
	}
	close(g.release)
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(200*time.Millisecond))
	b := g.got()
	if len(b) != 2 || b[0] != `{"title":"A"}` || b[1] != `{"title":"C"}` {
		t.Fatalf("A then B then C sent %q, want A then the latest (C) once", b)
	}
}

// The double click: a re-submit carrying the payload already in flight is dropped, and one that returns to it.
func TestFormPOSTResubmitSamePayloadDropped(t *testing.T) {
	chromedptest.Parallel(t)
	srv, g := newPostQueueRig(t, postQueueForm, false)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Evaluate[chromedp.Void](submitAs("B")), chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Sleep(300*time.Millisecond))
	close(g.release)
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(300*time.Millisecond))
	if b := g.got(); len(b) != 1 || b[0] != `{"title":"A"}` {
		t.Fatalf("A, A, B, A while A was out sent %q, want A once", b)
	}
}

// A hung POST unlocks the form after the runtime's 30 s request window: the test page ends that window by hand.
func TestFormPOSTHungRequestUnlocks(t *testing.T) {
	chromedptest.Parallel(t)
	hold := `<script>(() => { const st = window.setTimeout; window.setTimeout = (f, ms, ...a) => st(...(ms === 30000 ? [() => {}, 0, window.__endWindow = f] : [f, ms, ...a])); })()</script>`
	srv, g := newPostQueueRig(t, hold+postQueueForm, false)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](submitAs("A")))
	g.await(1)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](submitAs("B")), chromedp.Sleep(300*time.Millisecond))
	if b := g.got(); len(b) != 1 {
		t.Fatalf("before the window closed the form sent %q, want A alone", b)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__endWindow()`))
	if b := g.await(2); len(b) != 2 || b[1] != `{"title":"B"}` {
		t.Fatalf("after A hung past the window the form sent %q, want A then B", b)
	}
}

// A POST whose fetch rejects (the connection dropped) releases the form:
// the next submit of the same payload goes out.
func TestFormPOSTFailedFetchUnlocks(t *testing.T) {
	chromedptest.Parallel(t)
	srv, g := newPostQueueRig(t, postQueueForm, true)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)))
	before := len(g.got())
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](submitAs("A")), chromedp.Sleep(300*time.Millisecond))
	if b := g.got(); len(b) != before+1 {
		t.Fatalf("a submit after a failed fetch sent %d requests, want 1", len(b)-before)
	}
}

// TestSaveSuccessKeepsNewerEdits: the reader saves, then types on without saving while that save is in flight (in.
func TestSaveSuccessKeepsNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	forms := map[string]string{
		"rpc":   strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-rpc-reset`, 1),
		"plain": commitForm("plain"),
	}
	for kind, form := range forms {
		for _, tc := range []struct{ name, flow, results, value string }{
			{"in flight", `setEmail('one'); save(); await held(1); setEmail('three'); window.__held[0]();`, `[]`, "three"},
			{"queued", `setEmail('one'); save(); await held(1); setEmail('two'); save(); await tick(); setEmail('three'); window.__held[0](); await held(2); window.__held[1]();`, `[]`, "three"},
			{"untouched", `setEmail('one'); save(); await held(1); window.__held[0]();`, `[true]`, map[bool]string{true: "", false: "one"}[kind == "rpc"]},
		} {
			t.Run(kind+" "+tc.name, func(t *testing.T) { saveKeepsEdits(t, form, tc.flow, tc.results, tc.value) })
		}
	}
}

// editFlow defines the helpers a flow script uses: setEmail, save (a click on Save), tick (a beat for the submit.
const editFlow = `const setEmail = (v) => { document.getElementById('email').value = v; };
const save = () => document.getElementById('save').click();
const tick = () => new Promise((r) => setTimeout(r, 100));
const held = async (n) => { for (let i = 0; i < 200 && window.__held.length < n; i++) await new Promise((r) => setTimeout(r, 25)); };`

func runHeldSaveFlow(t *testing.T, srvURL, setupJS, flow string, settle time.Duration, tail ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer) + `; ` + setupJS),
		chromedp.Evaluate[chromedp.Void](`(async () => { `+editFlow+` `+flow+` })()`, chromedp.EvalAwaitPromise),
		chromedp.Sleep(settle),
	}
	chromedptest.MustDof(t, ctx, "chromedp", append(actions, tail...)...)
}

func saveKeepsEdits(t *testing.T, form, flow, wantResults, wantValue string) {
	srv := commitSite(t, form, true, false)
	var results, value string
	runHeldSaveFlow(t, srv.URL, recordResults, flow, 500*time.Millisecond,
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
		chromedptest.EvalInto(`document.getElementById('email').value`, &value),
	)
	if results != wantResults || value != wantValue {
		t.Errorf("after the save answered: results %s, field %q; want %s, %q", results, value, wantResults, wantValue)
	}
}

// pairForm is a form whose bool field renders the hidden + checkbox
// pair, as kind sends it: a data-cui-rpc form or a plain JSON form.
func pairForm(kind string) string {
	open := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">`
	if kind == "plain" {
		open = `<form id="f" action="/rpc/refuse" method="POST" enctype="application/json">`
	}
	return open + `<input type="hidden" name="x" value="false"><input type="checkbox" id="x" name="x" value="true" checked>` +
		`<input id="email" name="email" value=""><button type="submit" id="save">Save</button></form>`
}

// TestQueuedJSONSendsTheConfirmedPair: a JSON save queued behind the one in flight, then the pair's checkbox leaves.
func TestQueuedJSONSendsTheConfirmedPair(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { queuedPairSent(t, kind) })
	}
}

func queuedPairSent(t *testing.T, kind string) {
	srv := commitSite(t, pairForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var second string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), setEmail("one"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Click(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('x').remove(); window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__bodies.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__bodies[1]`, &second))
	if !strings.Contains(second, `"x":"true"`) || !strings.Contains(second, `"email":"two"`) {
		t.Errorf("queued save sent %s, want the pair as \"x\":\"true\" with \"email\":\"two\"", second)
	}
}

// A form refusal belongs to the page its submit went out on.
func TestLateRefusalKeepsTheNextPagesSignal(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		for _, inLayout := range []bool{false, true} {
			name := "plain navigator"
			if envelope {
				name = "envelope navigator"
			}
			if inLayout {
				name += ", layout form"
			} else {
				name += ", form in main"
			}
			t.Run(name, func(t *testing.T) { runLateRefusalSignal(t, envelope, inLayout) })
		}
	}
}

func runLateRefusalSignal(t *testing.T, envelope, inLayout bool) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-signal="save-result"`, 1)
	srv := commitSite(t, form, inLayout, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, envelopeRan, connected bool
	var signal string
	var invalid int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; window.__form = document.getElementById('f')`), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('save-result', 'b-text')`), chromedp.Evaluate[chromedp.Void](`window.__release()`), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`window.__soft === 1`, &soft), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan), chromedptest.EvalInto(`window.__form.isConnected`, &connected), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal), chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &invalid))
	if !soft || envelopeRan != envelope || connected != inLayout {
		t.Fatalf("fixture: client navigation %v, envelope navigator %v (want %v), form connected %v (want %v)",
			soft, envelopeRan, envelope, connected, inLayout)
	}
	if signal != `"b-text"` {
		t.Errorf("/a's late refusal replaced /b's save-result signal: got %s, want \"b-text\"", signal)
	}
	if invalid != 0 {
		t.Errorf("/a's late refusal marked %d controls invalid on /b", invalid)
	}
}

// TestNamedButtonInputDisabledInFlight: a named <input type="button"> inside a form still disables itself while its.
func TestNamedButtonInputDisabledInFlight(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="act" type="button" name="save" value="Run" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var disabledInFlight, disabledAfter bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`act`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), chromedp.Evaluate[chromedp.Void](`document.getElementById('act').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`document.getElementById('act').disabled`, &disabledInFlight), chromedp.Evaluate[chromedp.Void](`document.getElementById('act').click()`), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`window.__held.length`, &hits), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(250*time.Millisecond), chromedptest.EvalInto(`document.getElementById('act').disabled`, &disabledAfter))
	if hits != 1 || !disabledInFlight || disabledAfter {
		t.Errorf("named button input: hits=%d disabledInFlight=%v disabledAfter=%v; want 1, true, false", hits, disabledInFlight, disabledAfter)
	}
}

func assertSignalNonEditableDoesNotCountAsEdit(t *testing.T, markup string) {
	t.Helper()
	form := strings.Replace(withAttrs(`data-cui-rpc-signal="box" data-cui-rpc-reset data-cui-rpc-navigate="/b"`),
		`<button type="submit" id="save">`,
		`<div data-cui-signal="box" data-cui-signal-mode="html"></div><button type="submit" id="save">`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var val, did string
	htmlResp := `new Response('` + markup + `', { status: 200, headers: { 'Content-Type': 'text/html' } })`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(htmlResp)+`; `+spyEffects), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('email').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if val != "" || did != `["/b"]` {
		t.Errorf("signal %s insert: email=%q, navigations=%s; want \"\", [\"/b\"]", markup, val, did)
	}
}

func TestSignalInsertingButtonDoesNotCountAsEdit(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalNonEditableDoesNotCountAsEdit(t, `<button type="button">Done</button>`)
}

// TestQueuedUploadKeepsFileContentsAfterInputRemoved: queueing a changed file upload and removing the <input.
func TestQueuedUploadKeepsFileContentsAfterInputRemoved(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var secondInfo string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__sent = []; window.__held = [];
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			const b = init && init.body;
			const info = b instanceof FormData
				? 'fd:' + (b.get('photo') && b.get('photo').name) + ':' + (b.get('photo') && b.get('photo').size)
				: 'other:' + String(b);
			window.__sent.push(info);
			return new Promise((res) => window.__held.push(() => res(` + okAnswer + `)));
		};
		window.__setFile = (name, bytes) => {
			const dt = new DataTransfer();
			dt.items.add(new File([bytes], name, { lastModified: 1 }));
			document.getElementById('photo').files = dt.files;
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Evaluate[chromedp.Void](`window.__setFile('one.txt', 'a'); document.getElementById('save').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__setFile('two.txt', 'bc'); document.getElementById('save').click(); document.getElementById('photo').remove(); window.__held[0]();`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__sent[1] || ''`, &secondInfo))
	if secondInfo != "fd:two.txt:2" {
		t.Errorf("queued upload after input removal = %q, want fd:two.txt:2", secondInfo)
	}
}

// TestDistinctFilesWithSameMetadataCompareDistinct: replacing a selected File with a distinct File having identical.
func TestDistinctFilesWithSameMetadataCompareDistinct(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-reset data-cui-rpc-navigate="/b"`), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const setFile = `window.__setFile = (bytes) => {
		const dt = new DataTransfer();
		dt.items.add(new File([bytes], 'same.txt', { lastModified: 1 }));
		document.getElementById('photo').files = dt.files;
	};`
	var keptBytes, did string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyEffects+`; `+setFile), chromedp.Evaluate[chromedp.Void](`window.__setFile('a'); document.getElementById('save').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__setFile('b'); window.__held[0]();`), chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`(async () => { const f = document.getElementById('photo').files[0]; window.__kept = f ? await f.text() : ''; })()`, chromedp.EvalAwaitPromise), chromedptest.EvalInto(`window.__kept`, &keptBytes), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if keptBytes != "b" || did != `[]` {
		t.Errorf("distinct same-metadata file edit: kept=%q, navigations=%s; want \"b\", []", keptBytes, did)
	}
}

// TestFormSubmitCancelsPendingChildDebounce: submitting a form before a child input's debounce timer expires cancels.
func TestFormSubmitCancelsPendingChildDebounce(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-reset data-cui-rpc-navigate="/b"`), `<div data-hui-field="">`,
		`<input id="q" name="q" value="alpha" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="80"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var did string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyEffects), chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'beta'; q.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('save').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(180*time.Millisecond), chromedptest.EvalInto(`window.__held.length`, &hits), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if hits != 1 || did != `["/b"]` {
		t.Errorf("child debounce cancel: hits=%d, navigations=%s; want 1, [\"/b\"]", hits, did)
	}
}

// TestColdSubmitSendsConfirmedPayloadAndKeepsLaterEdits: submitting a plain SPA form while rpc.js is still.
func TestColdSubmitSendsConfirmedPayloadAndKeepsLaterEdits(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sentBody, val, results string
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+listenRes), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("not submitted"), chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`window.__bodies[0] || ''`, &sentBody), chromedptest.EvalInto(`document.getElementById('email').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results))
	if sentBody != "email=one" || val != "not submitted" || results != `[]` {
		t.Errorf("cold submit: body=%q, field=%q, formresult=%s; want email=one, \"not submitted\", []", sentBody, val, results)
	}
}

// TestQueuedFixedBodyKeepsConfirmedAttribute: mutating data-cui-rpc-body after queueing a second fixed-body save.
func TestQueuedFixedBodyKeepsConfirmedAttribute(t *testing.T) {
	chromedptest.Parallel(t)
	form := withAttrs(`data-cui-rpc-body='{"v":1}'`)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`(async () => {
			const f = document.getElementById('f');
			f.setAttribute('data-cui-rpc-body', '{"v":2}');
			document.getElementById('save').click();
			await new Promise((r) => setTimeout(r, 30));
			f.setAttribute('data-cui-rpc-body', '{"v":3}');
			window.__held[0]();
		})()`, chromedp.EvalAwaitPromise), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies))
	if bodies != `["{\"v\":1}","{\"v\":2}"]` {
		t.Errorf("queued fixed bodies = %s, want [\"{\\\"v\\\":1}\",\"{\\\"v\\\":2}\"]", bodies)
	}
}

// TestColdQueuedSavesKeepLaterEdits: submitting two different values while rpc.js is still downloading and then.
func TestColdQueuedSavesKeepLaterEdits(t *testing.T) {
	chromedptest.Parallel(t)
	// Start without data-cui-rpc so the boot scanner keeps rpc.js cold, then
	// attach the RPC attributes after installing holdRPCModule.
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-rpc-method="POST" data-cui-rpc-reset data-cui-rpc-navigate="/b"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies, val, results, did string
	const listenRes = `window.__res = []; const f = document.getElementById('f'); f.setAttribute('data-cui-rpc', '/rpc/refuse'); f.addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+spyEffects+`; `+listenRes), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), setEmail("unsent"), chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[1]()`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies), chromedptest.EvalInto(`document.getElementById('email').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if bodies != `["{\"email\":\"one\"}","{\"email\":\"two\"}"]` || val != "unsent" || results != `[]` || did != `[]` {
		t.Errorf("cold queued saves: bodies=%s val=%q res=%s nav=%s; want [one,two], \"unsent\", [], []", bodies, val, results, did)
	}
}

// TestNamedTagNameControlDeduplicatesPlainPOST: a plain SPA form holding an
// <input name="tagName"> still deduplicates double-clicks and emits formresult.
func TestNamedTagNameControlDeduplicatesPlainPOST(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `<div data-hui-field="">`,
		`<input type="hidden" name="tagName" value="shadow"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var results string
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+listenRes), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click(); document.getElementById('save').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`window.__held.length`, &hits), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(250*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results))
	if hits != 1 || results != `[true]` {
		t.Errorf("tagName shadowed plain POST: hits=%d res=%s; want 1, [true]", hits, results)
	}
}

// TestPlainFormWithRPCSignalAttrDoesNotCorruptCtls: a plain SPA form carrying data-cui-rpc-signal must not store.
func TestPlainFormWithRPCSignalAttrDoesNotCorruptCtls(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-spa data-cui-rpc-signal="shared"`, 1) +
		`<button type="button" id="ping" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-signal="shared">Ping</button>` +
		`<span id="out" data-cui-signal="shared">initial</span>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var out string
	var errs int
	const setup = `window.__unhandled = 0; window.addEventListener('unhandledrejection', () => window.__unhandled++);`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ping`)), chromedp.Evaluate[chromedp.Void](setup+`; `+holdSaves(okAnswer)), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('ping').click();`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0](); window.__held[1]();`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('out').textContent`, &out), chromedptest.EvalInto(`window.__unhandled`, &errs))
	if errs != 0 || out != `ok` {
		t.Errorf("plain form + rpc signal: unhandled=%d out=%q; want 0, \"ok\"", errs, out)
	}
}

// TestSiblingDebouncedInputsStayIndependent: typing in two sibling debounced
// inputs inside the same form within their debounce window sends both RPCs.
func TestSiblingDebouncedInputsStayIndependent(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="city" name="city" data-cui-rpc="/rpc/city" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="50">`+
			`<input id="country" name="country" data-cui-rpc="/rpc/country" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="50">`+
			`<div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var urls string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__urls = [];
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/')) return base(u, init);
			window.__urls.push(s);
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`city`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Evaluate[chromedp.Void](`
			const c1 = document.getElementById('city'), c2 = document.getElementById('country');
			c1.value = 'Austin'; c1.dispatchEvent(new Event('input', { bubbles: true }));
			c2.value = 'US'; c2.dispatchEvent(new Event('input', { bubbles: true }));
		`), chromedp.Poll[chromedp.Void](`window.__urls.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`JSON.stringify(window.__urls.slice().sort())`, &urls))
	if urls != `["/rpc/city","/rpc/country"]` {
		t.Errorf("sibling debounced inputs = %s, want [\"/rpc/city\",\"/rpc/country\"]", urls)
	}
}

// TestQueuedPOSTKeepsConfirmedMethodAndAction: mutating form.method to GET and form.action to /changed after.
func TestQueuedPOSTKeepsConfirmedMethodAndAction(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sent, did string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__sent = []; window.__held = [];
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/') && !s.includes('/changed')) return base(u, init);
			window.__sent.push((init?.method || 'GET') + ' ' + s + ' ' + String(init?.body || ''));
			return new Promise((res) => window.__held.push(() => res(` + okAnswer + `)));
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup+`; `+spyEffects), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Evaluate[chromedp.Void](`
			document.getElementById('save').click();
			const f = document.getElementById('f');
			f.setAttribute('method', 'GET');
			f.setAttribute('action', '/changed');
			window.__held[0]();
		`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[1]()`), chromedp.Sleep(250*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__sent)`, &sent), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if sent != `["POST /rpc/refuse email=one","POST /rpc/refuse email=two"]` || did != `[]` {
		t.Errorf("queued POST snapshot: sent=%s nav=%s; want two POST /rpc/refuse and no nav", sent, did)
	}
}

// TestFailedColdLoadSkipsReplayWhenEdited: submitting a plain SPA form while rpc.js is held, typing an unsubmitted.
func TestFailedColdLoadSkipsReplayWhenEdited(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var replays, results, toastText string
	const spy = `
		window.__replays = [];
		window.__res = [];
		HTMLFormElement.prototype.requestSubmit = function () { window.__replays.push(new FormData(this).get('email')); };
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
	`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spy), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("unsent"), chromedp.Evaluate[chromedp.Void](`window.__failScript()`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`document.querySelector('[data-cui-toast-fallback],[data-hui-toast]')?.textContent || ''`, &toastText))
	if replays != `[]` || results != `[false]` || !strings.Contains(toastText, "Could not complete that submission.") {
		t.Errorf("failed cold load with edit: replays=%s res=%s toast=%q; want [], [false], submit_failed toast", replays, results, toastText)
	}
}

// TestPlainTransportAbortSurfacesFailure: a plain SPA form whose host
// transport rejects with AbortError emits formresult(false) and a toast.
func TestPlainTransportAbortSurfacesFailure(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results, toasts string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__res = []; window.__toasts = [];
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
		window.__gofastr.toast = (cfg) => { window.__toasts.push((cfg?.title || '') + ' ' + (cfg?.body || '') + ' ' + cfg?.ttl + ' ' + cfg?.lost); return {}; };
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			return Promise.reject(new DOMException('timed out', 'AbortError'));
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`JSON.stringify(window.__toasts)`, &toasts))
	if results != `[false]` || !strings.Contains(toasts, "Could not complete that submission.") {
		t.Errorf("plain AbortError: res=%s toasts=%s; want [false] and submit_failed toast", results, toasts)
	}
	// It may have gone through, so the reader is told to look, and the words stay.
	if !strings.Contains(toasts, "whether it went through") || !strings.Contains(toasts, ` 6000 true"`) {
		t.Errorf("a submit with no answer toasts %s; want submit_lost and lost", toasts)
	}
}

// TestPlainRedirectPreservesInFlightEdits: editing a plain SPA form while its submit is in flight prevents a.
func TestPlainRedirectPreservesInFlightEdits(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, val, results string
	const redirAnswer = `Object.defineProperties(new Response('', { status: 200 }), { redirected: { value: true }, url: { value: location.origin + '/b' } })`
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(redirAnswer)+`; `+listenRes), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("unsent"), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('email').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results))
	if path != "/a" || val != "unsent" || results != `[]` {
		t.Errorf("plain redirect with edits: path=%q val=%q res=%s; want /a, \"unsent\", []", path, val, results)
	}
}

// TestDisabledFileInputKeepsMultipartEncoding: an RPC form carrying a disabled
// <input type="file"> still encodes its POST as multipart FormData, not JSON.
func TestDisabledFileInputKeepsMultipartEncoding(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo" disabled><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var isFD bool
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__isFD = null;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__isFD = init?.body instanceof FormData;
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__isFD !== null`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__isFD`, &isFD))
	if !isFD {
		t.Error("disabled file input encoded RPC POST as non-FormData; want multipart FormData")
	}
}

func TestSignalInsertingButtonInputDoesNotCountAsEdit(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalNonEditableDoesNotCountAsEdit(t, `<input type="button" value="Done">`)
}

// TestColdUnnamedEditStaysDirty: editing an unnamed input while rpc.js is
// downloading withholds formresult(true) and preserves the unnamed value.
func TestColdUnnamedEditStaysDirty(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(
		strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-rpc-method="POST" data-cui-rpc-reset data-cui-rpc-navigate="/b"`, 1),
		`<div data-hui-field="">`, `<input id="note" value="before"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var noteVal, results, did string
	const listenRes = `window.__res = []; const f = document.getElementById('f'); f.setAttribute('data-cui-rpc', '/rpc/refuse'); f.addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+spyEffects+`; `+listenRes), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'after'; window.__releaseRpc();`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`document.getElementById('note').value`, &noteVal), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if noteVal != "after" || results != `[]` || did != `[]` {
		t.Errorf("cold unnamed edit: note=%q res=%s nav=%s; want \"after\", [], []", noteVal, results, did)
	}
}

// TestWidgetFormTagNameControlClickDoesNotSubmit: clicking inside an input named "tagName" inside a mounted widget.
func TestWidgetFormTagNameControlClickDoesNotSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-reset>` +
		`<input id="tn" name="tagName" value="orig">` +
		`<button id="save" type="submit" data-cui-confirm="Confirm?">Save</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var val, results string
	const setup = `(() => {
		window.__hits = 0; window.__res = [];
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__hits++;
			return Promise.resolve(` + okAnswer + `);
		};
		document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__mounted = true;
		});
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`tn`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Poll[chromedp.Void](`window.__mounted === true`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`const tn = document.getElementById('tn'); tn.value = 'edited'; tn.click();`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`window.__hits`, &hits), chromedptest.EvalInto(`document.getElementById('tn').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results))
	if hits != 0 || val != "edited" || results != `[]` {
		t.Errorf("widget tagName input click: hits=%d val=%q res=%s; want 0, \"edited\", []", hits, val, results)
	}
}

// TestImplicitPOSTMethodSurvivesMutationDuringColdLoad: omitting data-cui-rpc-method snapshots implicit POST at.
func TestImplicitPOSTMethodSurvivesMutationDuringColdLoad(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("plain"), `data-cui-spa`, ``, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var method string
	const setup = `(() => {
		window.__method = '';
		const f = document.getElementById('f');
		f.setAttribute('data-cui-rpc', '/rpc/refuse');
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__method = init?.method || '';
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+setup), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').setAttribute('data-cui-rpc-method', 'GET'); window.__releaseRpc();`), chromedp.Poll[chromedp.Void](`window.__method !== ''`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__method`, &method))
	if method != "POST" {
		t.Errorf("implicit POST mutated to %q during cold load; want POST", method)
	}
}

// TestFailedColdLoadSkipsReplayWhenSubmitterValueChanges: mutating a submitter's value or disabling a submitted.
func TestFailedColdLoadSkipsReplayWhenSubmitterValueChanges(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name   string
		mutate string
	}{
		{name: "submitter_value", mutate: `document.getElementById('save').value = 'publish';`},
		{name: "field_disabled", mutate: `document.getElementById('email').disabled = true;`},
		{name: "unnamed_edit", mutate: `const n = document.getElementById('note'); n.value = 'draft'; n.dispatchEvent(new Event('input', { bubbles: true }));`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := strings.Replace(commitForm("plain"),
				`<button type="submit" id="save">Save</button>`,
				`<input id="note" type="text" value=""><button type="submit" id="save" name="intent" value="draft">Save</button>`, 1)
			srv := commitSite(t, form, true, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var replays, results, toastText string
			const spy = `
				window.__replays = [];
				window.__res = [];
				HTMLFormElement.prototype.requestSubmit = function (sub) { window.__replays.push(new FormData(this, sub).get('intent')); };
				document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));
			`
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spy), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](tc.mutate+` window.__failScript();`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`document.querySelector('[data-cui-toast-fallback],[data-hui-toast]')?.textContent || ''`, &toastText))
			if replays != `[]` || results != `[false]` || !strings.Contains(toastText, "Could not complete that submission.") {
				t.Errorf("%s: replays=%s res=%s toast=%q; want [], [false], submit_failed toast", tc.name, replays, results, toastText)
			}
		})
	}
}

// TestControlNamedClosestDoesNotBreakFormSubmitInterception: a control named "closest" must not break submit.
func TestControlNamedClosestDoesNotBreakFormSubmitInterception(t *testing.T) {
	chromedptest.Parallel(t)
	for _, inWidget := range []bool{false, true} {
		name := "document"
		form := `<form id="f" action="/b" method="post" data-cui-rpc="/rpc/refuse">` +
			`<input id="cl" name="closest" value="v"><button id="save" type="submit">Save</button></form>`
		if inWidget {
			name = "widget"
			form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		}
		t.Run(name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			var hits int
			var path string
			setup := `(() => {
				window.__hits = 0; window.__ready = false;
				const base = window.__gofastr_transport;
				window.__gofastr_transport = (u, init) => {
					if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
					window.__hits++;
					return Promise.resolve(` + okAnswer + `);
				};`
			if inWidget {
				setup += `window.__gofastr.loadModule('widgets').then(() => {
					window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
					window.__ready = true;
				});`
			} else {
				setup += `window.__ready = true;`
			}
			setup += `})()`
			runReadySaveClick(t, srv.URL, setup, `window.__hits === 1`,
				chromedptest.EvalInto(`window.__hits`, &hits),
				chromedptest.EvalInto(`location.pathname`, &path),
			)
			if hits != 1 || path != "/a" {
				t.Errorf("%s closest control: hits=%d path=%q; want 1, /a", name, hits, path)
			}
		})
	}
}

func runReadySaveClick(t *testing.T, srvURL, setup, doneExpr string, tail ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](doneExpr, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(250 * time.Millisecond),
	}
	chromedptest.MustDof(t, ctx, "chromedp", append(actions, tail...)...)
}

// TestControlNamedOkCannotBypassConfirmation: a control named "_ok" must not shadow confirmation state and bypass.
func TestControlNamedOkCannotBypassConfirmation(t *testing.T) {
	chromedptest.Parallel(t)
	for _, inWidget := range []bool{false, true} {
		name := "document"
		form := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-confirm="Delete item?">` +
			`<input name="_ok" value="1"><button id="save" type="submit">Delete</button></form>`
		if inWidget {
			name = "widget"
			form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		}
		t.Run(name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var declineHits, acceptHits int
			var asked string
			setup := `(() => {
				window.__hits = 0; window.__asked = []; window.__ans = false; window.__ready = false;
				window.confirm = (m) => { window.__asked.push(m); return window.__ans; };
				const base = window.__gofastr_transport;
				window.__gofastr_transport = (u, init) => {
					if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
					window.__hits++;
					return Promise.resolve(` + okAnswer + `);
				};`
			if inWidget {
				setup += `window.__gofastr.loadModule('widgets').then(() => {
					window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
					window.__ready = true;
				});`
			} else {
				setup += `window.__ready = true;`
			}
			setup += `})()`
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__asked.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.__hits`, &declineHits), chromedp.Evaluate[chromedp.Void](`window.__ans = true; document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__hits === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__hits`, &acceptHits), chromedptest.EvalInto(`JSON.stringify(window.__asked)`, &asked))
			if declineHits != 0 || acceptHits != 1 || asked != `["Delete item?","Delete item?"]` {
				t.Errorf("%s _ok control: declineHits=%d acceptHits=%d asked=%s; want 0, 1, [\"Delete item?\",\"Delete item?\"]", name, declineHits, acceptHits, asked)
			}
		})
	}
}

// TestControlNamedGetAttributeAllowsConfirmedSubmit: a control named "getAttribute" inside a form with.
func TestControlNamedGetAttributeAllowsConfirmedSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><form id="f" data-cui-rpc="/rpc/refuse" data-cui-confirm="Proceed?">` +
		`<input name="getAttribute" value="1"><button id="save" type="submit">Go</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var asked string
	const setup = `(() => {
		window.__hits = 0; window.__asked = []; window.__ready = false;
		window.confirm = (m) => { window.__asked.push(m); return true; };
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			window.__hits++;
			return Promise.resolve(` + okAnswer + `);
		};
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__ready = true;
		});
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__hits === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__hits`, &hits), chromedptest.EvalInto(`JSON.stringify(window.__asked)`, &asked))
	if hits != 1 || asked != `["Proceed?"]` {
		t.Errorf("getAttribute control confirm: hits=%d asked=%s; want 1, [\"Proceed?\"]", hits, asked)
	}
}

// TestNonElementEventTargetsDoNotThrowInRuntime: dispatching events on document
// or a Text node inside a mounted widget must not throw inside _E.
func TestNonElementEventTargetsDoNotThrowInRuntime(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div id="w" data-cui-widget="w"><span id="txt">hello</span></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var errs string
	const setup = `(() => {
		window.__errs = []; window.__ready = false;
		window.addEventListener('error', (e) => window.__errs.push(String(e.message || e.error)));
		window.addEventListener('unhandledrejection', (e) => window.__errs.push(String(e.reason)));
		window.__gofastr.loadModule('widgets').then(() => {
			window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w'));
			window.__ready = true;
		});
	})()`
	const fire = `(() => {
		document.dispatchEvent(new MouseEvent('click'));
		document.dispatchEvent(new Event('input'));
		document.dispatchEvent(new Event('change'));
		document.dispatchEvent(new Event('submit'));
		document.getElementById('txt').firstChild.dispatchEvent(new MouseEvent('click', { bubbles: true }));
		window.__gofastr._E('closest', null, 'form');
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`txt`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Poll[chromedp.Void](`window.__ready === true`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](fire), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__errs)`, &errs))
	if errs != `[]` {
		t.Errorf("non-Element event targets threw: %s; want []", errs)
	}
}

// TestActionSubmitFormWithClosestAndAttributesControls: a data-action-submit form with controls named "closest" and.
func TestActionSubmitFormWithClosestAndAttributesControls(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div data-component="locator"><form id="f" data-action-submit="find" data-param-kind="shop" action="/b" method="post">` +
		`<input name="closest" value="1"><input name="attributes" value="2"><button id="save" type="submit">Find</button></form></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var triggered, path, errs string
	const setup = `(() => {
		window.__triggered = []; window.__errs = [];
		window.addEventListener('error', (e) => window.__errs.push(String(e.message || e.error)));
		const orig = window.__gofastr.trigger;
		window.__gofastr.trigger = (name, action, params) => {
			window.__triggered.push({ name, action, kind: params?.kind, eventType: params?.eventType });
			return orig?.(name, action, params);
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](setup), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__triggered.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__triggered)`, &triggered), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`JSON.stringify(window.__errs)`, &errs))
	if triggered != `[{"name":"locator","action":"find","kind":"shop","eventType":"submit"}]` || path != "/a" || errs != `[]` {
		t.Errorf("data-action-submit closest/attributes: triggered=%s path=%q errs=%s", triggered, path, errs)
	}
}

// TestActionSubmitHonorsConfirmGate: a data-action-submit or html.OnSubmit (data-action + data-action-type="submit").
func TestActionSubmitHonorsConfirmGate(t *testing.T) {
	chromedptest.Parallel(t)
	for _, formAttr := range []struct {
		name string
		attr string
	}{
		{name: "action_submit", attr: `data-action-submit="remove"`},
		{name: "on_submit", attr: `data-action="remove" data-action-type="submit"`},
	} {
		for _, tc := range []struct {
			name     string
			inWidget bool
			accept   bool
			want     string
		}{
			{name: "document_decline", inWidget: false, accept: false, want: `["asked"]`},
			{name: "document_accept", inWidget: false, accept: true, want: `["asked","removed"]`},
			{name: "widget_decline", inWidget: true, accept: false, want: `["asked"]`},
			{name: "widget_accept", inWidget: true, accept: true, want: `["asked","removed"]`},
		} {
			t.Run(formAttr.name+"/"+tc.name, func(t *testing.T) {
				runActionSubmitConfirmCase(t, formAttr.attr, tc.inWidget, tc.accept, tc.want)
			})
		}
	}
}

func runActionSubmitConfirmCase(t *testing.T, formAttr string, inWidget, accept bool, want string) {
	t.Helper()
	form := `<div data-component="locator"><form id="f" ` + formAttr + ` data-cui-confirm="Delete item?" action="/b" method="post">` +
		`<input name="closest" value="1"><input name="attributes" value="2"><button id="save" type="submit">Delete</button></form></div>`
	readyJS := `window.__ready = true;`
	if inWidget {
		form = `<div id="w" data-cui-widget="w">` + form + `</div>`
		readyJS = `window.__gofastr.loadModule('widgets').then(() => { window.__gofastr.mountWidget({ name: 'w' }, null, document.getElementById('w')); window.__ready = true; });`
	}
	ans := "false"
	if accept {
		ans = "true"
	}
	setup := `(() => {
		window.__ev = []; window.__ready = false;
		window.confirm = () => { window.__ev.push('asked'); return ` + ans + `; };
		window.__gofastr.trigger = (name, action) => { if (name === 'locator' && action === 'remove') window.__ev.push('removed'); };` +
		readyJS + `})()`
	srv := commitSite(t, form, false, false)
	var events, path string
	runReadySaveClick(t, srv.URL, setup, `window.__ev.includes('asked')`,
		chromedptest.EvalInto(`JSON.stringify(window.__ev)`, &events),
		chromedptest.EvalInto(`location.pathname`, &path),
	)
	if events != want || path != "/a" {
		t.Errorf("events=%s path=%q; want %s, /a", events, path, want)
	}
}

func TestEmbedAllowsActionSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatalf("EmbedJS: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/embed.js" {
			writeJS(w, embedJS)
			return
		}
		writeHTML(w, `<!doctype html><html><head><meta name="gofastr-embed" content='{"surface":"s","content":"/c","exchange":"/e"}'></head><body>
<div id="gofastr-embed-root"></div>
<div data-component="locator">
  <form id="f1" data-action="find" data-action-type="submit" action="/nav" method="post"><button id="b1" type="submit">Go1</button></form>
  <form id="f2" data-action-submit="find2" action="/nav" method="post"><button id="b2" type="submit">Go2</button></form>
  <div data-action="outer" data-action-type="submit"><form id="f3" action="/nav" method="post"><button id="b3" type="submit">Go3</button></form></div>
  <form id="f4" data-action-submit="" action="/nav" method="post"><button id="b4" type="submit">Go4</button></form>
  <form id="f5" action="/nav" method="post"><button id="b5" type="submit">Go5</button></form>
</div>
<form id="f6" data-action="orphan" data-action-type="submit" action="/nav" method="post"><button id="b6" type="submit">Go6</button></form>
<script src="/embed.js"></script></body></html>`)
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var fired, path string
	var alerts int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`b1`)), chromedp.Evaluate[chromedp.Void](`window.__fired = []; window.__gofastr.trigger = (n, a) => window.__fired.push(n + ':' + a);`), chromedp.Evaluate[chromedp.Void](`document.getElementById('b1').click(); document.getElementById('b2').click(); document.getElementById('b3').click();`), chromedptest.EvalInto(`JSON.stringify(window.__fired)`, &fired), chromedptest.EvalInto(`document.querySelectorAll('[role="alert"]').length`, &alerts))
	if fired != `["locator:find","locator:find2","locator:outer"]` || alerts != 0 {
		t.Errorf("embed action submits: fired=%s alerts=%d; want [\"locator:find\",\"locator:find2\",\"locator:outer\"], 0", fired, alerts)
	}
	for _, id := range []string{"b4", "b5", "b6"} {
		if err := chromedp.Do(ctx,
			chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[role="alert"]').forEach(n => n.remove()); document.getElementById('`+id+`').click();`),
			chromedp.Sleep(50*time.Millisecond),
			chromedptest.EvalInto(`location.pathname`, &path),
			chromedptest.EvalInto(`document.querySelectorAll('[role="alert"]').length`, &alerts),
		); err != nil {
			t.Fatalf("chromedp blocked %s: %v", id, err)
		}
		if path != "/" || alerts != 1 {
			t.Errorf("embed blocked %s: path=%q alerts=%d; want \"/\", 1", id, path, alerts)
		}
	}
}

func TestNonControlDebounceCarrierCancelledOnFormSubmit(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-reset method="post">` +
		`<div id="wrap" data-cui-rpc="/rpc/draft" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="150">` +
		`<input id="email" name="email" value=""></div>` +
		`<button id="save" type="submit">Save</button></form>`
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var urls, val string
	const spyTransport = `(() => {
		window.__urls = [];
		const base = window.__gofastr_transport;
		window.__gofastr_transport = (u, init) => {
			const s = String((u && u.url) || u);
			if (!s.includes('/rpc/')) return base(u, init);
			window.__urls.push(new URL(s, location.origin).pathname);
			return Promise.resolve(` + okAnswer + `);
		};
	})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr._csrf === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](spyTransport), chromedp.Evaluate[chromedp.Void](`const el = document.getElementById('email'); el.value = 'one'; el.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('save').click();`), chromedp.Sleep(350*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__urls)`, &urls), chromedptest.EvalInto(`document.getElementById('email').value`, &val))
	if urls != `["/rpc/refuse"]` || val != "" {
		t.Errorf("non-control debounce carrier: urls=%s email=%q; want [\"/rpc/refuse\"], \"\"", urls, val)
	}
}
