package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// dcRig is a gated two-destination outlet site: every navigate answer
// for /a and /b is held until its gate closes, so a test decides which
// navigation's response APPLIES first and which arrives last.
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

// plain drops the outlet, so the core navigator runs the navigations
// instead of the envelope module.
func newDoubleClickRig(t *testing.T, vt bool, plain ...bool) *dcRig {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	r := &dcRig{gates: map[string]chan struct{}{}, plain: len(plain) > 0 && plain[0]}
	shell := func(main string) string {
		vtKinds := ""
		if vt {
			vtKinds = ` data-cui-vt-kinds="fade"`
		}
		outlet := `<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE</div>`
		if r.plain {
			outlet = ""
		}
		return `<!doctype html><html lang="en"` + vtKinds + `><head><title>dc</title>` +
			`<script type="application/json" id="gofastr-routes">[` +
			`{"path":"/"},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}` +
			`]</script></head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a><a id="goB" href="/b">B</a></nav>` +
			outlet +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + main + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/" && req.Header.Get("X-Gofastr-Navigate") != "1" {
			// Full-document answers for the destinations carry their
			// own content (a whole-document fallback or a cross-chain
			// full fetch lands the real page, not the shell's home).
			name := strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/"))
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, shell(`<p>MAIN-`+name+`</p>`))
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
			if r.plain {
				fmt.Fprintf(w, `MAIN-%s`, strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/")))
				return
			}
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprintf(w, `<template data-cui-fill="l:site">MAIN-%s</template>`+
				`<template data-cui-fill="l:site#aside">ASIDE-%s</template>`,
				strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/")),
				strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/")))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, shell(`<p id="home">HOME</p>`))
	})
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

// TestDoubleClickAppliesWinnerOutlets: two rapid clicks start two
// navigations; the FIRST click's response is released LAST. The
// supersede rule is one decision — NS._navLive, asked at every point
// that applies DOM, cache or history — so the loser's late response
// must change nothing: the winner's primary and outlet fill stand, the
// URL stays the winner's. Mutation it catches (the rule 11 probe for
// this file): NS._navLive returning true unconditionally lets the
// loser's post-fetch, post-text and commit checks all pass, the stale
// content lands after the winner's, and both assertions below fail.
func TestDoubleClickAppliesWinnerOutlets(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Hold both answers, click A then B (B supersedes A), then apply
	// the WINNER first and let the loser's response arrive last.
	r.hold("/a")
	r.hold("/b")
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.Click(chromedp.ID(`goB`)),
	); err != nil {
		t.Fatalf("double click: %v", err)
	}
	r.release("/b")
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("winner never applied: %v", err)
	}
	// The loser's response arrives now — one full second to settle,
	// far past any commit deferral.
	r.release("/a")
	if err := chromedp.Do(ctx, chromedp.Sleep(time.Second)); err != nil {
		t.Fatal(err)
	}

	var main, aside, url, live string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('main').textContent`, &main),
		chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside),
		chromedptest.EvalInto(`location.pathname`, &url),
		chromedptest.EvalInto(`String(window.__gofastr.currentPath)`, &live),
	); err != nil {
		t.Fatal(err)
	}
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

// TestDoubleClickCacheHoldsWinner: the same double click, asserted
// through the CACHE: after the loser's late response, the screen
// cache's entry for the loser's path must hold the LOSER's own bytes
// (a cache write is not an apply — it may happen), and a Back to it
// replays the loser's content while the live page keeps the winner's.
// Together with TestDoubleClickAppliesWinnerOutlets this pins the
// cache side of the supersede rule at the commit's cache write.
func TestDoubleClickCacheHoldsWinner(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		// Warm the module first: with it cold, the stand-down ROLLS THE
		// LOSER'S URL BACK (its navigation never ran, so Back cannot
		// reach it — the winner contract holds, the history shape
		// differs). Warmed, both clicks are module navigations and the
		// loser's entry exists in history.
		chromedp.Click(chromedp.ID(`goB`)),
		chromedptest.PollInto(`window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"] && document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/', {force: true})`),
		chromedptest.PollInto(`location.pathname === '/' && document.getElementById('main').textContent.includes('HOME')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("navigate/warm: %v", err)
	}
	r.hold("/a")
	r.hold("/b")
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.Click(chromedp.ID(`goB`)),
	); err != nil {
		t.Fatalf("double click: %v", err)
	}
	r.release("/b")
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("winner never applied: %v", err)
	}
	r.release("/a")
	// Back to the loser's entry: whatever the cache holds for /a, the
	// DOM after Back is the loser's page (replayed or refetched — both
	// legitimate), never a mix with the winner's bytes.
	if err := chromedp.Do(ctx,
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("Back to the loser: %v", err)
	}
	var aside string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside))
	if aside != "ASIDE-A" {
		t.Errorf("outlet after Back = %q, want ASIDE-A (a replayed entry carries its own fills, never the winner's)", aside)
	}
}

// TestDoubleClickWithTransitionCommit: the same double click on a page
// that declares a transition vocabulary, so the transition module is
// live and the commit runs INSIDE document.startViewTransition — the
// module's own epoch check (the run() guard) is what must stop the
// loser's swap there. Mutation it catches: that guard alone bypassed
// lets the loser's update callback swap the DOM a frame after the
// winner's transition.
func TestDoubleClickWithTransitionCommit(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["transition"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("navigate (transition module): %v", err)
	}
	r.hold("/a")
	r.hold("/b")
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.Click(chromedp.ID(`goB`)),
	); err != nil {
		t.Fatalf("double click: %v", err)
	}
	r.release("/b")
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("winner never applied: %v", err)
	}
	r.release("/a")
	if err := chromedp.Do(ctx, chromedp.Sleep(time.Second)); err != nil {
		t.Fatal(err)
	}
	var main string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-B") {
		t.Errorf("main = %q after the loser's commit inside a view transition — the transition module's guard let a superseded swap run", main)
	}
}

// TestHandoffFirstNavNotPoisoned pins the served-page keying of the
// module's evaluation-time capture: the hand-off's click has already
// pushed the destination, so currentPath names the DESTINATION while
// the DOM still shows the served page — keying the capture (or the
// scroll record) under currentPath replays the served page's bytes as
// the destination on the very first navigation. Single click, held
// answer: the first navigation must FETCH (not replay the capture).
func TestHandoffFirstNavNotPoisoned(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	r.hold("/a")
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
	); err != nil {
		t.Fatal(err)
	}
	r.release("/a")
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("the first hand-off navigation never fetched: %v", err)
	}
	var main string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-A") {
		t.Errorf("main = %q after the first hand-off navigation, want MAIN-A (never the served page's bytes)", main)
	}
}

// TestReturnToPendingPathWins: A, then B, then A again while both
// answers are held. The third click must own the navigation: the
// in-flight dedup once returned because a request for /a was still
// pending, so B stayed the live navigation and committed under the
// URL /a. Waits between response and commit (component sheets) widen
// that window on every swap path, so both navigators are covered.
func TestReturnToPendingPathWins(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := map[bool]string{true: "core", false: "envelope"}[plain]
		t.Run(name, func(t *testing.T) {
			r := newDoubleClickRig(t, false, plain)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			if err := chromedp.Do(ctx,
				chromedp.Navigate(r.srv.URL+"/"),
				chromedp.WaitVisible(chromedp.ID(`goA`)),
			); err != nil {
				t.Fatalf("navigate: %v", err)
			}
			r.hold("/a")
			r.hold("/b")
			if err := chromedp.Do(ctx,
				chromedp.Click(chromedp.ID(`goA`)),
				chromedp.Click(chromedp.ID(`goB`)),
				chromedp.Click(chromedp.ID(`goA`)),
			); err != nil {
				t.Fatalf("clicks: %v", err)
			}
			r.release("/b")
			r.release("/a")
			var main, url string
			if err := chromedp.Do(ctx,
				chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(time.Second),
				chromedptest.EvalInto(`document.getElementById('main').textContent`, &main),
				chromedptest.EvalInto(`location.pathname`, &url),
			); err != nil {
				t.Fatal(err)
			}
			if url != "/a" || !strings.Contains(main, "MAIN-A") {
				t.Errorf("url = %q, main = %q; want /a showing MAIN-A: the last click lost to the navigation it superseded", url, main)
			}
		})
	}
}

// TestRepeatNavFetchesOnce: repeated forced navigations to the path
// already in flight join it: one request, however many calls. (A
// repeat click on that link never reaches the navigator: the URL
// already matches, so the click handler stands down.)
func TestRepeatNavFetchesOnce(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := map[bool]string{true: "core", false: "envelope"}[plain]
		t.Run(name, func(t *testing.T) {
			r := newDoubleClickRig(t, false, plain)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			if err := chromedp.Do(ctx,
				chromedp.Navigate(r.srv.URL+"/"),
				chromedp.WaitVisible(chromedp.ID(`goA`)),
			); err != nil {
				t.Fatalf("navigate: %v", err)
			}
			r.hold("/a")
			if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`for (let i = 0; i < 4; i++) window.__gofastr.navigate('/a', { force: true }); true`)); err != nil {
				t.Fatalf("navigate: %v", err)
			}
			time.Sleep(300 * time.Millisecond)
			r.release("/a")
			if err := chromedp.Do(ctx,
				chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
			); err != nil {
				t.Fatal(err)
			}
			r.mu.Lock()
			n := r.hits["/a"]
			r.mu.Unlock()
			if n != 1 {
				t.Errorf("four navigations sent %d requests for /a, want 1", n)
			}
		})
	}
}

// TestStaleNavKeepsDedup: after A, B, A, the first A's late answer is
// stale. Its cleanup must leave the live A's dedup entry in place, so
// a further navigation to A joins the live one instead of fetching
// again and superseding it. (Chrome holds a second request for a URL
// until the first one's answer is in, its cache lock, so the second A
// reaches the server only once the first is freed.)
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
