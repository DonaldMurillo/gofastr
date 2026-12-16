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

// scrollSite serves two tall same-chain pages so back/forward/reload can
// prove per-history-entry scroll restoration.
func scrollSite(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	// The nav link is position:fixed so chromedp's click never scrolls it
	// into view, a pre-click scroll would (correctly!) be captured as
	// the entry's final position and defeat what the test measures.
	link := func(other string) string {
		return `<a id="to-other" style="position:fixed;top:4px;right:4px" href="` + other + `">other</a>`
	}
	page := func(id, other string) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/tall-a","layouts":["l:site"]},{"path":"/tall-b","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` +
			`<h1 id="` + id + `">` + id + `</h1>` +
			link(other) +
			`<div style="height:4000px"></div>` +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	serve := func(id, other string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", id)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				fmt.Fprint(w, `<h1 id="`+id+`">`+id+`</h1><a id="to-other" style="position:fixed;top:4px;right:4px" href="`+other+`">other</a><div style="height:4000px"></div>`)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, page(id, other))
		}
	}
	mux.HandleFunc("/tall-a", serve("screen-a", "/tall-b"))
	mux.HandleFunc("/tall-b", serve("screen-b", "/tall-a"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestBackRestoresScrollOffset(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var backY, forwardTopY float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200)`),
		chromedp.Sleep(250*time.Millisecond), // capture + persist throttle
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(300*time.Millisecond), // double-rAF settle
		chromedptest.EvalInto(`window.scrollY`, &backY),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.scrollY`, &forwardTopY),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if backY < 1000 || backY > 1400 {
		t.Errorf("back scrollY = %v, want ≈1200 (per-entry restore)", backY)
	}
	// B was left at the top; forward must restore that, not A's offset.
	if forwardTopY > 100 {
		t.Errorf("forward scrollY = %v, want ≈0 (B's own position)", forwardTopY)
	}
}

func TestForwardRestoresScrollOffset(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	// Trace the observable internals at every step: CI Chrome fails this
	// flow in ways local Chrome doesn't, and the failure message must say
	// which link broke (entry ids, stored positions, popstate firing).
	snap := `JSON.stringify({st: history.state, ss: sessionStorage.getItem('gofastr:scroll'), y: scrollY, path: location.pathname})`
	var onB, afterBack, afterForward string
	var y float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`),
		chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(snap, &onB),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(snap, &afterBack),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(snap, &afterForward),
		chromedptest.EvalInto(`window.scrollY`, &y),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if y < 600 || y > 1000 {
		t.Errorf("forward scrollY = %v, want ≈800 — Forward restore is the previously-untested half\n  on B:          %s\n  after back:    %s\n  after forward: %s",
			y, onB, afterBack, afterForward)
	}
}

// Rapid back-then-forward: the back navigation's delayed settle write
// (scroll to top) must not land after, and clobber, the forward
// navigation's restored position. Regression for the _scrollSeq guard.
func TestRapidBackForwardKeepsForwardScroll(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	snap := `JSON.stringify({st: history.state, ss: sessionStorage.getItem('gofastr:scroll'), y: scrollY, path: location.pathname})`
	var after string
	var y float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`),
		chromedp.Sleep(250*time.Millisecond),
		// No settling time between the two moves, the back nav's
		// double-rAF settle pass is still queued when forward lands.
		chromedp.Evaluate[chromedp.Void](`history.back(); setTimeout(() => history.forward(), 30)`),
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.EvalInto(snap, &after),
		chromedptest.EvalInto(`window.scrollY`, &y),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if y < 600 || y > 1000 {
		t.Errorf("scrollY after rapid back+forward = %v, want ≈800 — a superseded nav's settle write clobbered the restore\n  final: %s", y, after)
	}
}

func TestReloadRestoresScrollViaSessionStorage(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var y float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 900)`),
		chromedp.Sleep(300*time.Millisecond), // persist throttle (150ms)
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.scrollY`, &y),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if y < 700 || y > 1100 {
		t.Errorf("reload scrollY = %v, want ≈900 — manual scrollRestoration needs the sessionStorage path", y)
	}
}

// TestScrollPersistsOncePerGesture: where the browser has scrollend, a
// smooth scroll writes the stored position once, when it ends, instead
// of every 150 ms while it runs, and the write holds where it ended.
func TestScrollPersistsOncePerGesture(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var got struct {
		Writes int     `json:"writes"`
		Y      float64 `json:"y"`
		Stored float64 `json:"stored"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__writes = 0;
			const set = Storage.prototype.setItem;
			Storage.prototype.setItem = function (k, v) {
				if (k === 'gofastr:scroll') window.__writes++;
				return set.call(this, k, v);
			};
			window.scrollTo({ top: 3000, behavior: 'smooth' });
		})()`),
		chromedp.Poll[chromedp.Void](`window.scrollY >= 2990`, chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const st = JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {};
			return { writes: window.__writes, y: scrollY, stored: (st[history.state.__fui] || [0, 0])[1] };
		})()`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got.Writes != 1 {
		t.Errorf("a smooth scroll persisted %d times, want 1 (on scrollend)", got.Writes)
	}
	if got.Stored != got.Y {
		t.Errorf("stored scrollY = %v, want the final %v", got.Stored, got.Y)
	}
}

// TestReloadRestoresScrollWithoutScrollEnd: a browser that never fires
// scrollend still keeps a reloaded page's position, because the page
// going hidden persists the store.
func TestReloadRestoresScrollWithoutScrollEnd(t *testing.T) {
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var y float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/tall-a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		// Capture listeners at the target run first: the runtime never
		// hears scrollend.
		chromedp.Evaluate[chromedp.Void](`addEventListener('scrollend', (e) => e.stopImmediatePropagation(), { capture: true }); window.scrollTo(0, 900)`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {})[history.state.__fui] ? 1 : 0`, &y),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if y != 0 {
		t.Fatalf("the position was stored before the page went hidden; scrollend was not blocked")
	}
	if err := chromedp.Do(ctx,
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.scrollY`, &y),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if y < 700 || y > 1100 {
		t.Errorf("reload scrollY = %v, want ≈900 from the write when the page went hidden", y)
	}
}

// TestReloadRestoresDisclosuresAndElementScrollBeforePaint proves that
// persistent disclosures, keyed scroll containers, and window scroll all
// restore synchronously before DOMContentLoaded / first paint on reload,
// and that a subgroup containing the active page stays open even when
// sessionStorage recorded it closed.
func TestReloadRestoresDisclosuresAndElementScrollBeforePaint(t *testing.T) {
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
	mux.HandleFunc("/docs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>docs</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/docs"}]</script>`+
			`<script>window.__dcl = null; document.addEventListener('DOMContentLoaded', () => {`+
			`const sb = document.getElementById('sb');`+
			`window.__dcl = {`+
			`  g1: document.getElementById('g1').open,`+
			`  gActive: document.getElementById('g-active').open,`+
			`  sbTop: sb.scrollTop,`+
			`  sbFlag: !!sb._cuiScrollRestored,`+
			`  winY: window.scrollY,`+
			`  tocHref: document.querySelector('[data-hui-toc] a.is-active[aria-current="true"]')?.getAttribute('href') || ''`+
			`};});</script>`+
			`<script defer src="/__gofastr/runtime.js"></script>`+
			`</head><body><main role="main">`+
			`<div id="sb" data-cui-scroll-persist="docs-rail" style="height:160px;overflow-y:auto">`+
			`<details id="g1" data-hui-disclosure-persist="docs:g1"><summary>Group 1</summary><div style="height:400px">G1</div></details>`+
			`<details id="g-active" data-hui-disclosure-persist="docs:active"><summary>Active</summary><a href="/docs" aria-current="page">Current</a><div style="height:400px">G2</div></details>`+
			`</div>`+
			`<nav data-hui-toc><a id="t1" href="#intro">Intro</a><a id="t2" href="#details">Details</a></nav>`+
			`<div style="height:3000px"></div>`+
			`</main></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var dcl struct {
		G1      bool    `json:"g1"`
		GActive bool    `json:"gActive"`
		SbTop   float64 `json:"sbTop"`
		SbFlag  bool    `json:"sbFlag"`
		WinY    float64 `json:"winY"`
		TocHref string  `json:"tocHref"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs"),
		chromedp.WaitVisible(chromedp.ID(`sb`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			document.getElementById('g1').open = true;
			sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('docs:g1'), '1');
			sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('docs:active'), '0');
			document.getElementById('t2').classList.add('is-active');
			document.getElementById('sb').scrollTop = 240;
			window.scrollTo(0, 650);
		})()`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`sb`)),
		chromedptest.EvalInto(`window.__dcl`, &dcl),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !dcl.G1 {
		t.Error("persisted disclosure g1 was not open before DOMContentLoaded")
	}
	if !dcl.GActive {
		t.Error("disclosure holding aria-current=page was not forced open before DOMContentLoaded")
	}
	if dcl.SbTop < 220 || dcl.SbTop > 260 {
		t.Errorf("sidebar scrollTop at DOMContentLoaded = %v, want ≈240", dcl.SbTop)
	}
	if !dcl.SbFlag {
		t.Error("restored sidebar missing _cuiScrollRestored marker")
	}
	if dcl.WinY < 550 || dcl.WinY > 750 {
		t.Errorf("window scrollY at DOMContentLoaded = %v, want ≈650", dcl.WinY)
	}
	if dcl.TocHref != "#details" {
		t.Errorf("TOC active href at DOMContentLoaded = %q, want #details", dcl.TocHref)
	}
}
