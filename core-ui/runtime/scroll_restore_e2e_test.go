package runtime

import (
	"context"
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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
// restore synchronously at runtime boot, before DOMContentLoaded, on
// reload, and that a subgroup containing the active page stays open even
// when sessionStorage recorded it closed.
func TestReloadRestoresDisclosuresAndElementScrollBeforePaint(t *testing.T) {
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
			`<details id="g-active" data-hui-disclosure-persist="docs:active"><summary>Active</summary><a href="/docs" data-cui-activelink aria-current="page">Current</a><div style="height:400px">G2</div></details>`+
			`</div>`+
			`<nav data-hui-toc><a id="t1" href="#intro">Intro</a><a id="t2" href="#details">Details</a></nav>`+
			`<div style="height:3000px"></div>`+
			`</main></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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

// restoreSite serves /docs (any query) as a page with a keyed scroll
// container, a persistent disclosure, a TOC and a tall body, and
// records at DOMContentLoaded what the runtime's boot pass restored
// into window.__dcl. /blank is a page on the same origin without the
// runtime. no-store keeps a Back off the back/forward cache, so it
// loads the document again and the boot pass runs.
func restoreSite(t *testing.T) *httptest.Server {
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
	mux.HandleFunc("/blank", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>blank</title><p id="blank">blank</p>`)
	})
	mux.HandleFunc("/docs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, `<!doctype html><html><head><title>docs</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/docs"}]</script>`+
			`<script>window.__dcl = null; document.addEventListener('DOMContentLoaded', () => {`+
			`const sb = document.getElementById('sb');`+
			`window.__dcl = {`+
			`  sbTop: sb.scrollTop,`+
			`  sbFlag: !!sb._cuiScrollRestored,`+
			`  winY: window.scrollY,`+
			`  tocHref: document.querySelector('[data-hui-toc] a.is-active[aria-current="true"]')?.getAttribute('href') || ''`+
			`};});</script>`+
			`<script defer src="/__gofastr/runtime.js"></script>`+
			`</head><body><main role="main">`+
			`<div id="sb" data-cui-scroll-persist="docs-rail" style="height:160px;overflow-y:auto">`+
			`<div style="height:1200px">rail</div>`+
			`</div>`+
			`<nav data-hui-toc><a id="t1" href="#intro">Intro</a><a id="t2" href="#details">Details</a></nav>`+
			`<div style="height:3000px"></div>`+
			`</main></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type bootRestore struct {
	SbTop   float64 `json:"sbTop"`
	SbFlag  bool    `json:"sbFlag"`
	WinY    float64 `json:"winY"`
	TocHref string  `json:"tocHref"`
}

// leaveDocsScrolled scrolls the docs page's rail and window and marks
// a deep TOC anchor, then waits for the store to persist.
func leaveDocsScrolled(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
	return chromedp.Void{}, chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.ID(`sb`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			document.getElementById('t2').classList.add('is-active');
			document.getElementById('sb').scrollTop = 240;
			window.scrollTo(0, 650);
		})()`),
		chromedp.Sleep(300*time.Millisecond),
	)
}

// A fresh load of a page (a link, a typed URL, location.assign) starts
// a new history entry: it restores none of the last visit's rail
// offset, TOC mark or window offset, even on the same pathname, while
// Back into the entry that left them still restores them all, which
// also proves the state the fresh load skipped was stored.
func TestFreshLoadRestoresNoStaleRailOrTOC(t *testing.T) {
	chromedptest.Parallel(t)
	srv := restoreSite(t)
	// Without the back/forward cache, Back loads the document again and
	// the boot pass is what restores it.
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second),
		chromedptest.AllocatorOptions(chromedp.Flag("disable-back-forward-cache", true)))

	var fresh, back bootRestore
	var navType string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs"),
		leaveDocsScrolled,
		// A typed URL on the same pathname: a new entry.
		chromedp.Navigate(srv.URL+"/docs?fresh=1"),
		chromedp.WaitVisible(chromedp.ID(`sb`)),
		chromedptest.EvalInto(`window.__dcl`, &fresh),
		chromedp.Evaluate[chromedp.Void](`setTimeout(() => history.back(), 0)`),
		chromedp.Sleep(800*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedptest.Poll(ctx, `location.search === '' && window.__dcl !== null`, 10*time.Second); err != nil {
		t.Fatalf("Back never landed on /docs: %v", err)
	}
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`window.__dcl`, &back),
		chromedptest.EvalInto(`performance.getEntriesByType('navigation')[0].type`, &navType),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if navType != "back_forward" {
		t.Fatalf("Back was a %q load, want back_forward: the boot pass did not run for it", navType)
	}
	if fresh.SbTop != 0 || fresh.SbFlag {
		t.Errorf("fresh load restored the rail: scrollTop %v, restored flag %v; want 0 and unset", fresh.SbTop, fresh.SbFlag)
	}
	if fresh.TocHref != "" {
		t.Errorf("fresh load at the top marked TOC anchor %q; want none", fresh.TocHref)
	}
	if fresh.WinY != 0 {
		t.Errorf("fresh load scrollY = %v, want 0", fresh.WinY)
	}
	if back.SbTop < 220 || back.SbTop > 260 || !back.SbFlag {
		t.Errorf("Back restored rail scrollTop %v (flag %v), want ≈240 and set", back.SbTop, back.SbFlag)
	}
	if back.TocHref != "#details" {
		t.Errorf("Back marked TOC anchor %q, want #details", back.TocHref)
	}
	if back.WinY < 550 || back.WinY > 750 {
		t.Errorf("Back scrollY = %v, want ≈650", back.WinY)
	}
}

// A URL fragment names the TOC anchor on any load, a fresh one too.
func TestFreshLoadMarksTheFragmentAnchor(t *testing.T) {
	chromedptest.Parallel(t)
	srv := restoreSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var got bootRestore
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs#intro"),
		chromedp.Poll[chromedp.Void](`window.__dcl !== null`, chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedptest.EvalInto(`window.__dcl`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got.TocHref != "#intro" {
		t.Errorf("fresh load of /docs#intro marked %q, want #intro", got.TocHref)
	}
}

// The rail state rides the scroll store, so it shares its cap: past 50
// entries the oldest go, and no separate, unbounded map is written.
func TestScrollStoreCapsRailStateAt50(t *testing.T) {
	chromedptest.Parallel(t)
	srv := restoreSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var got struct {
		Count   int     `json:"count"`
		Oldest  int     `json:"oldest"`
		Current []any   `json:"current"`
		Rail    float64 `json:"rail"`
		Legacy  bool    `json:"legacy"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/blank"),
		chromedp.WaitVisible(chromedp.ID(`blank`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const st = {};
			for (let i = 1; i <= 60; i++) st[i] = [0, 10 * i, {'docs-rail': i}, '#intro'];
			sessionStorage.setItem('gofastr:scroll', JSON.stringify(st));
		})()`),
		chromedp.Navigate(srv.URL+"/docs"),
		leaveDocsScrolled,
		chromedptest.EvalInto(`(() => {
			const st = JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {};
			const ids = Object.keys(st).map(Number).sort((a, b) => a - b);
			const cur = st[history.state.__fui] || [];
			return {count: ids.length, oldest: ids[0], current: cur, rail: (cur[2] || {})['docs-rail'] || 0,
				legacy: sessionStorage.getItem('gofastr:el-scroll') !== null};
		})()`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got.Count != 50 {
		t.Errorf("the scroll store holds %d entries, want the cap of 50", got.Count)
	}
	if got.Oldest != 12 {
		t.Errorf("oldest kept entry = %d, want 12 (ids 1-11 dropped for 61 entries)", got.Oldest)
	}
	if got.Rail != 240 {
		t.Errorf("the current entry stored rail offset %v, want 240 (entry %v)", got.Rail, got.Current)
	}
	if got.Legacy {
		t.Error("a separate gofastr:el-scroll map was written")
	}
}

// railSite serves two same-chain pages whose swapped content carries a
// keyed scroll container, so a plain SPA Back/Forward replaces it. With
// envelope set the layout holds an outlet, so the envelope module's
// navigator runs them. Each page also links #frag, an in-page anchor.
// The catalog names a "slow" component whose sheet answers after 1.5s;
// no page renders it until a test inserts its marker.
func railSite(t *testing.T, envelope bool) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	content := func(id, other string) string {
		items := ""
		for i := range 60 {
			items += fmt.Sprintf(`<p style="margin:0;height:30px">%s item %d</p>`, id, i)
		}
		return `<h1 id="` + id + `">` + id + `</h1>` +
			`<a id="to-other" style="position:fixed;top:4px;right:4px" href="` + other + `">other</a>` +
			`<a id="to-frag" style="position:fixed;top:24px;right:4px" href="#frag">frag</a>` +
			`<div id="rail" data-cui-scroll-persist="rail" style="height:200px;overflow:auto">` + items + `</div>` +
			`<p id="frag">frag</p>`
	}
	outlet := ""
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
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
				if envelope {
					w.Header().Set("X-Gofastr-Envelope", "2")
					fmt.Fprint(w, `<template data-cui-fill="l:site">`+content(id, other)+`</template>`+
						`<template data-cui-fill="l:site#side">SIDE</template>`)
					return
				}
				fmt.Fprint(w, content(id, other))
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
				`<script type="application/json" id="gofastr-routes">`+
				`[{"path":"/rail-a","layouts":["l:site"]},{"path":"/rail-b","layouts":["l:site"]}]</script>`+
				`<script>window.__gofastr_catalog={"slow":{stylePath:"/css/slow.css"}};</script>`+
				`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+content(id, other)+
				`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
		}
	}
	mux.HandleFunc("/css/slow.css", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, `[data-cui-comp="slow"]{display:block}`)
	})
	mux.HandleFunc("/rail-a", serve("rail-a", "/rail-b"))
	mux.HandleFunc("/rail-b", serve("rail-b", "/rail-a"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestBackForwardRestoresKeyedRail: a plain SPA Back or Forward that
// swaps in a fresh keyed container puts it back at the offset the entry
// recorded, 0 included, over a navigate listener that moved it (the way
// a rail reveals its current link). Before the fix only the window
// offset came back: the rail kept whatever the swap or listener left.
func TestBackForwardRestoresKeyedRail(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			// The envelope navigator's per-path pane record holds no rail
			// left at 0, so before the fix the rail kept what the listener
			// left on Back.
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { backForwardRestoresKeyedRail(t, envelope) })
	}
}

func backForwardRestoresKeyedRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var backTop, forwardTop float64
	var restoredMark, envelopeRan bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		// Stand-in for a rail module: every navigation moves the fresh
		// rail to its own idea of where to be, and notes whether the
		// runtime had already marked it restored when it looked.
		chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', () => {`+
			`const r = document.getElementById('rail'); window.__marked = !!r._cuiScrollRestored; r.scrollTop = 500; })`),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Sleep(400*time.Millisecond), // stylesheet wait + double-rAF settle
		chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &backTop),
		chromedptest.EvalInto(`window.__marked`, &restoredMark),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &forwardTop),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if envelopeRan != envelope {
		t.Fatalf("envelope navigator loaded = %v, want %v", envelopeRan, envelope)
	}
	if backTop != 0 {
		t.Errorf("Back: rail scrollTop = %v, want the 0 the entry recorded", backTop)
	}
	if !restoredMark {
		t.Error("Back: the fresh rail was not marked restored before the navigate listeners ran")
	}
	if forwardTop < 240 || forwardTop > 260 {
		t.Errorf("Forward: rail scrollTop = %v, want ≈250 (the entry's own offset)", forwardTop)
	}
}

// TestFragmentBackRestoresKeyedRail: Back across an in-page #anchor jump
// stays on the page, and puts the keyed rail back at the offset the
// earlier entry recorded along with the window. Before the fix only the
// window offset came back: the rail kept the 250 the later entry left.
func TestFragmentBackRestoresKeyedRail(t *testing.T) {
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var backTop, forwardTop float64
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.getElementById('rail').scrollTop = 50`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-frag`)),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &backTop),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &forwardTop),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("the fragment moves reloaded the document")
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("Back: rail scrollTop = %v, want ≈50 (the earlier entry's offset)", backTop)
	}
	if forwardTop < 240 || forwardTop > 260 {
		t.Errorf("Forward: rail scrollTop = %v, want ≈250 (the fragment entry's offset)", forwardTop)
	}
}

// TestRapidFragmentBackForwardKeepsRail: Back and then Forward across an
// in-page #anchor jump while a component sheet is still loading leave
// each entry's rail offset and window scroll as they were. Each move
// puts the rail and the window back at once, so the next move records
// the entry it leaves correctly, and a settle pass queued behind the
// sheet runs only while its entry is the one shown. Before the fix the
// restore waited for the sheet, so Forward recorded the fragment entry's
// 250 under the earlier entry, and the next Back restored 250 instead of
// 50; once the rail went back at once, the window still waited, so
// Forward recorded the fragment entry's scrollY 400 under the earlier
// entry and the next Back restored 400 instead of 120.
func TestRapidFragmentBackForwardKeepsRail(t *testing.T) {
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const top = `document.getElementById('rail').scrollTop`
	var forwardTop, backTop, forwardY, backY float64
	var soft, pending bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		// A page tall enough for the window to scroll as well as the rail.
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.querySelector('main').insertAdjacentHTML('beforeend', '<div style="height:3000px"></div>')`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 50; window.scrollTo(0, 120)`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-frag`)),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250; window.scrollTo(0, 400)`),
		chromedp.Sleep(250*time.Millisecond),
		// The page now renders a component whose sheet takes 1.5s, so
		// each traversal's settle pass waits for it.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', '<span data-cui-comp="slow"></span>')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`!document.querySelector('link[data-cui-style="slow"]')?.sheet`, &pending),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('link[data-cui-style="slow"]')?.sheet`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond), // the settle pass and its double-rAF
		chromedptest.EvalInto(top, &forwardTop),
		chromedptest.EvalInto(`window.scrollY`, &forwardY),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(top, &backTop),
		chromedptest.EvalInto(`window.scrollY`, &backY),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft || !pending {
		t.Fatalf("fixture: client document kept %v, sheet still loading after the two moves %v; want both", soft, pending)
	}
	if forwardTop < 240 || forwardTop > 260 {
		t.Errorf("Forward: rail scrollTop = %v after the sheet loaded, want ≈250 (the fragment entry's offset)", forwardTop)
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("Back again: rail scrollTop = %v, want ≈50 (the earlier entry's offset)", backTop)
	}
	if forwardY < 395 || forwardY > 405 {
		t.Errorf("Forward: window.scrollY = %v after the sheet loaded, want ≈400 (the fragment entry's scroll)", forwardY)
	}
	if backY < 115 || backY > 125 {
		t.Errorf("Back again: window.scrollY = %v, want ≈120 (the earlier entry's scroll)", backY)
	}
}

// TestInterruptedBackKeepsEachEntrysRail: a Back whose page is still
// loading leaves the page shown on screen, so a Forward taken before it
// commits records that page under its own entry, not under the entry
// Back was heading to. Before the fix the popstate adopted the
// destination's entry at once, Forward wrote /rail-b's 250 into
// /rail-a's slot, and the next Back put /rail-a's rail at 250, not 50.
func TestInterruptedBackKeepsEachEntrysRail(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { interruptedBackKeepsRail(t, envelope) })
	}
}

// holdRailA makes the page's transport hold every fetch of /rail-a
// until window.__releaseA() lets it go, and drops the screen cache so
// Back to /rail-a has to fetch.
const holdRailA = `window.__gofastr.invalidate('*');
window.__gofastr_transport = (input, init) => {
  const u = String((input && input.url) || input);
  if (!u.includes('/rail-a')) return fetch(input, init);
  return new Promise((res) => { window.__releaseA = () => res(fetch(input, init)); });
};`

func interruptedBackKeepsRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	var heldTop, backTop float64
	var soft, envelopeRan bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.getElementById('rail').scrollTop = 50`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](top+` = 250`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](holdRailA),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(top, &heldTop),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/rail-b' && `+settled, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(top, &backTop),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft || envelopeRan != envelope || heldTop != 250 {
		t.Fatalf("fixture: client document kept %v, envelope navigator %v (want %v), /rail-b's rail at %v while Back was held (want 250)", soft, envelopeRan, envelope, heldTop)
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("Back again: /rail-a's rail scrollTop = %v, want ≈50 (its own entry's offset)", backTop)
	}
}

// TestTwoBacksAcrossAPendingFragment: Back from /rail-b to
// /rail-a#frag is still loading when a second Back reaches /rail-a.
// The second move stays inside the page still loading, so /rail-b,
// which still shows, keeps its rail, and the commit restores the entry
// the reader ended on (50), not the one the first Back aimed at (150).
// Before the fix the second popstate read the move as in-page: it put
// 50 on /rail-b's rail, and the commit restored 150.
func TestTwoBacksAcrossAPendingFragment(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { twoBacksAcrossPendingFragment(t, envelope) })
	}
}

func twoBacksAcrossPendingFragment(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	var outgoingTop, backTop float64
	var soft, envelopeRan bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+top+` = 50`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-frag`)),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](top+` = 150`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](top+` = 250`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](holdRailA),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.hash === '#frag' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('rail-b') ? `+top+` : -1`, &outgoingTop),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(top, &backTop),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft || envelopeRan != envelope {
		t.Fatalf("fixture: client document kept %v, envelope navigator %v (want %v)", soft, envelopeRan, envelope)
	}
	if outgoingTop != 250 {
		t.Errorf("second Back: /rail-b's rail (still shown) = %v, want 250 untouched", outgoingTop)
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("commit: /rail-a's rail scrollTop = %v, want ≈50 (the entry the reader ended on)", backTop)
	}
}
