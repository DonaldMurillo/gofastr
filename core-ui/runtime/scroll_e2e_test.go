package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scrollAnchorSite serves two same-chain pages.
func scrollAnchorSite(t *testing.T, delayMs int, padPx int) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/css/cold.css", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(time.Duration(delayMs) * time.Millisecond)
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprintf(w, `[data-cui-comp="cold"] { display: block; block-size: %dpx; }`, padPx)
	})
	page := func(id, href string, comp bool) string {
		compSpan := ""
		if comp {
			compSpan = `<span data-cui-comp="cold">cold</span>`
		}
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>` +
			`<script>window.__gofastr_catalog={"cold":{stylePath:"/css/cold.css"}};</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` +
			`<h1 id="` + id + `">` + id + `</h1>` +
			`<a id="to-b" style="position:fixed;top:4px;right:4px" href="` + href + `">to b</a>` +
			compSpan +
			`<div style="height:600px"></div><h2 id="deep">deep target</h2>` +
			`<div style="height:4000px"></div>` +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	// screenHandler serves one same-chain screen: a partial fragment on
	// X-Gofastr-Navigate requests, the full page otherwise.
	screenHandler := func(title, partialBody, fullBody string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", title)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				fmt.Fprint(w, partialBody)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, fullBody)
		}
	}
	mux.HandleFunc("/a", screenHandler("a",
		`<h1 id="screen-a">a</h1><a id="to-b" style="position:fixed;top:4px;right:4px" href="/b#deep">to b</a><div style="height:4000px"></div>`,
		page("screen-a", "/b#deep", false)))
	mux.HandleFunc("/b", screenHandler("b",
		`<h1 id="screen-b">b</h1><span data-cui-comp="cold">cold</span><div style="height:600px"></div><h2 id="deep">deep target</h2><div style="height:4000px"></div>`,
		page("screen-b", "/a", true)))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestScrollAnchoringDriftDoesNotCancelHashScroll pins the scroll settle's cancel test.
func TestScrollAnchoringDriftDoesNotCancelHashScroll(t *testing.T) {
	t.Parallel()
	srv := scrollAnchorSite(t, 1200, 1500)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second))
	var yDuringWait, deepEarly, yFinal, deepFinal float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200)`), chromedp.Evaluate[chromedp.Void](`window.__gofastr._cssReady = () => Promise.resolve()`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedptest.EvalInto(`window.scrollY`, &yDuringWait), chromedptest.EvalInto(`document.getElementById('deep').offsetTop`, &deepEarly), chromedp.Sleep(2500*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &yFinal), chromedptest.EvalInto(`document.getElementById('deep').offsetTop`, &deepFinal))
	if yDuringWait != 1200 {
		t.Fatalf("scrollY during the stylesheet wait = %v, want 1200 — the wait did not hold the write back, so the test does not exercise the settle window", yDuringWait)
	}
	// The cold stylesheet must actually have moved the target by the end
	// (pre-CSS offset ~718 → ~2200), or the anchoring scenario is vacuous.
	if deepEarly > 800 || deepFinal < 2000 {
		t.Fatalf("deep target offset early=%v final=%v, want ≈718 → ≈2200 — the late stylesheet never grew the content above the viewport", deepEarly, deepFinal)
	}
	if diff := yFinal - deepFinal; diff < -25 || diff > 25 {
		t.Errorf("final scrollY = %v, want ≈%v (the hash target): scroll-anchoring drift during the stylesheet wait cancelled the hash write", yFinal, deepFinal)
	}
}

// TestHashNavLandsWithSheetWait: with the navigation's own sheet wait in place, the destination enters the DOM.
func TestHashNavLandsWithSheetWait(t *testing.T) {
	t.Parallel()
	srv := scrollAnchorSite(t, 1200, 1500)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second))
	var deepAtSwap, yFinal, deepFinal float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200);
			new MutationObserver(() => { const d = document.getElementById('screen-b') && document.getElementById('deep');
				if (d && window.__deepAtSwap === undefined) window.__deepAtSwap = d.offsetTop; })
				.observe(document.body, { childList: true, subtree: true }); true`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__deepAtSwap`, &deepAtSwap), chromedptest.EvalInto(`window.scrollY`, &yFinal), chromedptest.EvalInto(`document.getElementById('deep').offsetTop`, &deepFinal))
	if deepAtSwap < 2000 {
		t.Fatalf("the hash target sat at %v when the page entered the DOM, want ≈2200: the swap ran before its cold sheet", deepAtSwap)
	}
	if diff := yFinal - deepFinal; diff < -25 || diff > 25 {
		t.Errorf("final scrollY = %v, want ≈%v (the hash target)", yFinal, deepFinal)
	}
}

// hashDecodeSite serves /a linking to /b#caf%C3%A9 and /b holding id="café" far down the page; location.hash keeps.
func hashDecodeSite(t *testing.T, regions string) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	screens := map[string]string{
		"/a": `<h1 id="screen-a">a</h1><a id="to-cafe" href="/b#caf%C3%A9">cafe</a> <a id="to-pct" href="/b#100%">pct</a> <a id="to-bad" href="/b#bad%E0%A4">bad</a>`,
		"/b": `<h1 id="screen-b">b</h1><div style="height:1500px"></div><h2 id="café">café</h2>` +
			`<div style="height:1500px"></div><h2 id="100%">100%</h2><div style="height:3000px"></div>`,
	}
	for path, body := range screens {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
				`<script>window.__errs=[];addEventListener('error',(e)=>__errs.push(String(e.message)));addEventListener('unhandledrejection',(e)=>__errs.push(String(e.reason)));</script>`+
				`<script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>`+
				`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+regions+
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+body+`</main>`+
				`</div><script src="/__gofastr/runtime.js"></script></body></html>`)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// runHashNav clicks link on /a and reports the final scrollY and the
// target's document offset.
func runHashNav(t *testing.T, srv *httptest.Server, link, target string) (y, want float64) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.CSS(link)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`scrollY`, &y), chromedptest.EvalInto(fmt.Sprintf(`document.getElementById(%q).getBoundingClientRect().top + scrollY`, target), &want))
	return y, want
}

// A percent-encoded fragment lands on its decoded id, through the core navigator and through the envelope module; a.
func TestEncodedHashScrollsToTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, regions string }{
		{"core", ""},
		{"envelope", `<aside data-cui-area="side"></aside>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := hashDecodeSite(t, tc.regions)
			for _, nav := range []struct{ link, target string }{
				{"#to-cafe", "café"},
				{"#to-pct", "100%"},
			} {
				y, want := runHashNav(t, srv, nav.link, nav.target)
				if want < 1000 || math.Abs(y-want) > 2 {
					t.Errorf("%s: scrollY = %v, want ≈%v (the #%s target)", nav.link, y, want, nav.target)
				}
			}
			// No target and no decoded form: the top of the page, and
			// no URIError thrown out of the scroll callback.
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var y float64
			var errs []string
			chromedptest.MustDof(t, ctx, "chromedp",
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`screen-a`)),
				chromedp.Click(chromedp.ID(`to-bad`)),
				chromedp.WaitVisible(chromedp.ID(`screen-b`)),
				chromedp.Sleep(800*time.Millisecond),
				chromedptest.EvalInto(`scrollY`, &y),
				chromedptest.EvalInto(`window.__errs`, &errs),
			)
			if y != 0 || len(errs) != 0 {
				t.Errorf("#to-bad: scrollY = %v, errors %q, want 0 and none", y, errs)
			}
		})
	}
}

// querySite serves one tall list page whose fixed links change only its query (a sort) or go to another path.
func querySite(t *testing.T, envelope bool) *httptest.Server {
	t.Helper()

	body := func(r *http.Request) string {
		return `<h1 id="list">list ` + r.URL.RawQuery + `</h1>` +
			`<a id="sort" style="position:fixed;top:4px;right:4px" href="/list?sort=amount">sort</a>` +
			`<a id="away" style="position:fixed;top:40px;right:4px" href="/other">away</a>` +
			`<div style="height:4000px"></div>`
	}
	outlet := ""
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side">SIDE</div>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "t")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if envelope {
				w.Header().Set("X-Gofastr-Envelope", "2")
				fmt.Fprint(w, `<template data-cui-fill="l:site">`+body(r)+`</template>`)
				return
			}
			fmt.Fprint(w, body(r))
			return
		}
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">`+
			`[{"path":"/list","layouts":["l:site"]},{"path":"/other","layouts":["l:site"]}]</script>`+
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+body(r)+
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
	}
	mux.HandleFunc("/list", serve)
	mux.HandleFunc("/other", serve)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A sort link changes only the query: the page swaps and the reader stays where they were.
func TestQueryNavKeepsScroll(t *testing.T) {
	t.Parallel()
	t.Run("core", func(t *testing.T) { queryNavKeepsScroll(t, false) })
	t.Run("envelope", func(t *testing.T) { queryNavKeepsScroll(t, true) })
}

func queryNavKeepsScroll(t *testing.T, envelope bool) {
	srv := querySite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var heading string
	var loaded bool
	var sortY, awayY float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`list`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200)`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`sort`)), chromedp.WaitVisible(chromedp.ID(`list`)), chromedp.Sleep(400*time.Millisecond), chromedptest.Into(&heading, chromedp.Text(chromedp.ID(`list`))), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &loaded), chromedptest.EvalInto(`window.scrollY`, &sortY), chromedp.Click(chromedp.ID(`away`)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &awayY))
	if loaded != envelope {
		t.Fatalf("envelope module loaded = %v, want %v", loaded, envelope)
	}
	if heading != "list sort=amount" {
		t.Fatalf("the sort link did not swap the page: heading %q", heading)
	}
	if sortY < 1000 || sortY > 1400 {
		t.Errorf("after the sort scrollY = %v, want ≈1200", sortY)
	}
	if awayY > 100 {
		t.Errorf("a new path kept scrollY = %v, want the top", awayY)
	}
}

// scrollSite serves two tall same-chain pages so back/forward/reload can
// prove per-history-entry scroll restoration.
func scrollSite(t *testing.T) *httptest.Server {
	t.Helper()

	// The nav link is position:fixed so chromedp's click never scrolls it into view, a pre-click scroll would.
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
	mountCoreJS(t, mux)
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
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var backY, forwardTopY float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200)`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &backY), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &forwardTopY))
	if backY < 1000 || backY > 1400 {
		t.Errorf("back scrollY = %v, want ≈1200 (per-entry restore)", backY)
	}
	// B was left at the top; forward must restore that, not A's offset.
	if forwardTopY > 100 {
		t.Errorf("forward scrollY = %v, want ≈0 (B's own position)", forwardTopY)
	}
}

func TestForwardRestoresScrollOffset(t *testing.T) {
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	// Trace the observable internals at every step: CI Chrome fails this flow in ways local Chrome doesn't, and the.
	snap := `JSON.stringify({st: history.state, ss: sessionStorage.getItem('gofastr:scroll'), y: scrollY, path: location.pathname})`
	var onB, afterBack, afterForward string
	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`), chromedp.Sleep(250*time.Millisecond), chromedptest.EvalInto(snap, &onB), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(snap, &afterBack), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(snap, &afterForward), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 600 || y > 1000 {
		t.Errorf("forward scrollY = %v, want ≈800 — Forward restore is the previously-untested half\n  on B:          %s\n  after back:    %s\n  after forward: %s",
			y, onB, afterBack, afterForward)
	}
}

// Rapid back-then-forward: the back navigation's delayed settle write (scroll to top) must not land after, and.
func TestRapidBackForwardKeepsForwardScroll(t *testing.T) {
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	snap := `JSON.stringify({st: history.state, ss: sessionStorage.getItem('gofastr:scroll'), y: scrollY, path: location.pathname})`
	var after string
	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back(); setTimeout(() => history.forward(), 30)`), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(snap, &after), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 600 || y > 1000 {
		t.Errorf("scrollY after rapid back+forward = %v, want ≈800 — a superseded nav's settle write clobbered the restore\n  final: %s", y, after)
	}
}

func TestReloadRestoresScrollViaSessionStorage(t *testing.T) {
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 900)`), chromedp.Sleep(300*time.Millisecond), chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 700 || y > 1100 {
		t.Errorf("reload scrollY = %v, want ≈900 — manual scrollRestoration needs the sessionStorage path", y)
	}
}

// TestScrollPersistsOncePerGesture: where the browser has scrollend, a smooth scroll writes the stored position.
func TestScrollPersistsOncePerGesture(t *testing.T) {
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var got struct {
		Writes int     `json:"writes"`
		Y      float64 `json:"y"`
		Stored float64 `json:"stored"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`(() => {
			window.__writes = 0;
			const set = Storage.prototype.setItem;
			Storage.prototype.setItem = function (k, v) {
				if (k === 'gofastr:scroll') window.__writes++;
				return set.call(this, k, v);
			};
			window.scrollTo({ top: 3000, behavior: 'smooth' });
		})()`), chromedp.Poll[chromedp.Void](`window.scrollY >= 2990`, chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`(() => {
			const st = JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {};
			return { writes: window.__writes, y: scrollY, stored: (st[history.state.__fui] || [0, 0])[1] };
		})()`, &got))
	if got.Writes != 1 {
		t.Errorf("a smooth scroll persisted %d times, want 1 (on scrollend)", got.Writes)
	}
	if got.Stored != got.Y {
		t.Errorf("stored scrollY = %v, want the final %v", got.Stored, got.Y)
	}
}

// TestReloadRestoresScrollWithoutScrollEnd: a browser that never fires scrollend still keeps a reloaded page's.
func TestReloadRestoresScrollWithoutScrollEnd(t *testing.T) {
	t.Parallel()
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`addEventListener('scrollend', (e) => e.stopImmediatePropagation(), { capture: true }); window.scrollTo(0, 900)`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`(JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {})[history.state.__fui] ? 1 : 0`, &y))
	if y != 0 {
		t.Fatalf("the position was stored before the page went hidden; scrollend was not blocked")
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 700 || y > 1100 {
		t.Errorf("reload scrollY = %v, want ≈900 from the write when the page went hidden", y)
	}
}

// TestReloadRestoresDisclosuresAndElementScrollBeforePaint proves that persistent disclosures, keyed scroll.
func TestReloadRestoresDisclosuresAndElementScrollBeforePaint(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/docs", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>docs</title>`+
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var dcl struct {
		G1      bool    `json:"g1"`
		GActive bool    `json:"gActive"`
		SbTop   float64 `json:"sbTop"`
		SbFlag  bool    `json:"sbFlag"`
		WinY    float64 `json:"winY"`
		TocHref string  `json:"tocHref"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs"), chromedp.WaitVisible(chromedp.ID(`sb`)), chromedp.Evaluate[chromedp.Void](`(() => {
			document.getElementById('g1').open = true;
			sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('docs:g1'), '1');
			sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('docs:active'), '0');
			document.getElementById('t2').classList.add('is-active');
			document.getElementById('sb').scrollTop = 240;
			window.scrollTo(0, 650);
		})()`), chromedp.Sleep(250*time.Millisecond), chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`sb`)), chromedptest.EvalInto(`window.__dcl`, &dcl))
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

// restoreSite serves /docs (any query) as a page with a keyed scroll container, a persistent disclosure, a TOC and a.
func restoreSite(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/blank", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><title>blank</title><p id="blank">blank</p>`)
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

// A fresh load of a page (a link, a typed URL, location.assign) starts a new history entry: it restores none of the.
func TestFreshLoadRestoresNoStaleRailOrTOC(t *testing.T) {
	t.Parallel()
	srv := restoreSite(t)
	// Without the back/forward cache, Back loads the document again and
	// the boot pass is what restores it.
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second),
		chromedptest.AllocatorOptions(chromedp.Flag("disable-back-forward-cache", true)))

	var fresh, back bootRestore
	var navType string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs"), leaveDocsScrolled, chromedp.Navigate(srv.URL+"/docs?fresh=1"), chromedp.WaitVisible(chromedp.ID(`sb`)), chromedptest.EvalInto(`window.__dcl`, &fresh), chromedp.Evaluate[chromedp.Void](`setTimeout(() => history.back(), 0)`), chromedp.Sleep(800*time.Millisecond))
	if err := chromedptest.Poll(ctx, `location.search === '' && window.__dcl !== null`, 10*time.Second); err != nil {
		t.Fatalf("Back never landed on /docs: %v", err)
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`window.__dcl`, &back), chromedptest.EvalInto(`performance.getEntriesByType('navigation')[0].type`, &navType))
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
	t.Parallel()
	srv := restoreSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var got bootRestore
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs#intro"), chromedp.Poll[chromedp.Void](`window.__dcl !== null`, chromedp.WithPollingInterval(50*time.Millisecond)), chromedptest.EvalInto(`window.__dcl`, &got))
	if got.TocHref != "#intro" {
		t.Errorf("fresh load of /docs#intro marked %q, want #intro", got.TocHref)
	}
}

// The rail state rides the scroll store, so it shares its cap: past 50
// entries the oldest go, and no separate, unbounded map is written.
func TestScrollStoreCapsRailStateAt50(t *testing.T) {
	t.Parallel()
	srv := restoreSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var got struct {
		Count   int     `json:"count"`
		Oldest  int     `json:"oldest"`
		Current []any   `json:"current"`
		Rail    float64 `json:"rail"`
		Legacy  bool    `json:"legacy"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/blank"), chromedp.WaitVisible(chromedp.ID(`blank`)), chromedp.Evaluate[chromedp.Void](`(() => {
			const st = {};
			for (let i = 1; i <= 60; i++) st[i] = [0, 10 * i, {'docs-rail': i}, '#intro'];
			sessionStorage.setItem('gofastr:scroll', JSON.stringify(st));
		})()`), chromedp.Navigate(srv.URL+"/docs"), leaveDocsScrolled, chromedptest.EvalInto(`(() => {
			const st = JSON.parse(sessionStorage.getItem('gofastr:scroll')) || {};
			const ids = Object.keys(st).map(Number).sort((a, b) => a - b);
			const cur = st[history.state.__fui] || [];
			return {count: ids.length, oldest: ids[0], current: cur, rail: (cur[2] || {})['docs-rail'] || 0,
				legacy: sessionStorage.getItem('gofastr:el-scroll') !== null};
		})()`, &got))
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

// railSite serves two same-chain pages whose swapped content carries a keyed scroll container, so a plain SPA.
func railSite(t *testing.T, envelope bool) *httptest.Server {
	t.Helper()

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
	mountCoreJS(t, mux)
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
			writeHTML(w, `<!doctype html><html><head><title>t</title>`+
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
		writeCSS(w, `[data-cui-comp="slow"]{display:block}`)
	})
	mux.HandleFunc("/rail-a", serve("rail-a", "/rail-b"))
	mux.HandleFunc("/rail-b", serve("rail-b", "/rail-a"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestBackForwardRestoresKeyedRail: a plain SPA Back or Forward that swaps in a fresh keyed container puts it back.
func TestBackForwardRestoresKeyedRail(t *testing.T) {
	t.Parallel()
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			// The envelope navigator's per-path pane record holds no rail left at 0, so before the fix the rail kept what the.
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { backForwardRestoresKeyedRail(t, envelope) })
	}
}

func backForwardRestoresKeyedRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var backTop, forwardTop float64
	var restoredMark, envelopeRan bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', () => {`+
		`const r = document.getElementById('rail'); window.__marked = !!r._cuiScrollRestored; r.scrollTop = 500; })`), chromedp.Sleep(150*time.Millisecond), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &backTop), chromedptest.EvalInto(`window.__marked`, &restoredMark), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &forwardTop), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan))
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

// TestFragmentBackRestoresKeyedRail: Back across an in-page #anchor jump stays on the page, and puts the keyed rail.
func TestFragmentBackRestoresKeyedRail(t *testing.T) {
	t.Parallel()
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var backTop, forwardTop float64
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.getElementById('rail').scrollTop = 50`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-frag`)), chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &backTop), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('rail').scrollTop`, &forwardTop), chromedptest.EvalInto(`window.__soft === 1`, &soft))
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

// TestRapidFragmentBackForwardKeepsRail: Back and then Forward across an in-page #anchor jump while a component.
func TestRapidFragmentBackForwardKeepsRail(t *testing.T) {
	t.Parallel()
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const top = `document.getElementById('rail').scrollTop`
	var forwardTop, backTop, forwardY, backY float64
	var soft, pending bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.querySelector('main').insertAdjacentHTML('beforeend', '<div style="height:3000px"></div>')`), chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 50; window.scrollTo(0, 120)`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-frag`)), chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('rail').scrollTop = 250; window.scrollTo(0, 400)`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', '<span data-cui-comp="slow"></span>')`), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`!document.querySelector('link[data-cui-style="slow"]')?.sheet`, &pending), chromedp.Poll[chromedp.Void](`!!document.querySelector('link[data-cui-style="slow"]')?.sheet`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(top, &forwardTop), chromedptest.EvalInto(`window.scrollY`, &forwardY), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(top, &backTop), chromedptest.EvalInto(`window.scrollY`, &backY), chromedptest.EvalInto(`window.__soft === 1`, &soft))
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

// TestInterruptedBackKeepsEachEntrysRail: a Back whose page is still loading leaves the page shown on screen, so a.
func TestInterruptedBackKeepsEachEntrysRail(t *testing.T) {
	t.Parallel()
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { interruptedBackKeepsRail(t, envelope) })
	}
}

// holdRailA makes the page's transport hold every fetch of /rail-a until window.__releaseA() lets it go, and drops.
const holdRailA = `window.__gofastr.invalidate('*');
window.__gofastr_transport = (input, init) => {
  const u = String((input && input.url) || input);
  if (!u.includes('/rail-a')) return fetch(input, init);
  return new Promise((res) => { window.__releaseA = () => res(fetch(input, init)); });
};`

func interruptedBackKeepsRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	var heldTop, backTop float64
	var soft, envelopeRan bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; document.getElementById('rail').scrollTop = 50`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](top+` = 250`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](holdRailA), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(top, &heldTop), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Poll[chromedp.Void](`location.pathname === '/rail-b' && `+settled, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(top, &backTop), chromedptest.EvalInto(`window.__soft === 1`, &soft), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan))
	if !soft || envelopeRan != envelope || heldTop != 250 {
		t.Fatalf("fixture: client document kept %v, envelope navigator %v (want %v), /rail-b's rail at %v while Back was held (want 250)", soft, envelopeRan, envelope, heldTop)
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("Back again: /rail-a's rail scrollTop = %v, want ≈50 (its own entry's offset)", backTop)
	}
}

// TestTwoBacksAcrossAPendingFragment: Back from /rail-b to /rail-a#frag is still loading when a second Back reaches /rail-a.
func TestTwoBacksAcrossAPendingFragment(t *testing.T) {
	t.Parallel()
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	var outgoingTop, backTop float64
	var soft, envelopeRan bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+top+` = 50`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-frag`)), chromedp.Poll[chromedp.Void](`location.hash === '#frag'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](top+` = 150`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](top+` = 250`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](holdRailA), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.hash === '#frag' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.hash === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`document.getElementById('rail-b') ? `+top+` : -1`, &outgoingTop), chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(top, &backTop), chromedptest.EvalInto(`window.__soft === 1`, &soft), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan))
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

// TestStatefulBackKeepsThePendingRail: history /rail-a, /rail-a?pane=1 (a stateful pane param), /rail-b.
func TestStatefulBackKeepsThePendingRail(t *testing.T) {
	t.Parallel()
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { statefulBackKeepsRail(t, envelope) })
	}
}

func statefulBackKeepsRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	// The pane param is stateful: a marker outside main declares it.
	const pane = `document.body.insertAdjacentHTML('beforeend', '<div data-hui-pane-deeplink="pane" hidden></div>')`
	var backTop float64
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+pane+`; `+top+` = 50`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/rail-a?pane=1')`), chromedp.Evaluate[chromedp.Void](top+` = 120`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](top+` = 250`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](holdRailA), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.search === '?pane=1' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.search === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](top+` = 310`), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(top, &backTop), chromedptest.EvalInto(`window.__soft === 1`, &soft))
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("commit: /rail-a's rail scrollTop = %v, want ≈50 (its own entry, not /rail-b's 310)", backTop)
	}
}

// TestStalledComponentCSSDoesNotBlockHashScroll pins the bound on the stylesheet wait.
func TestStalledComponentCSSDoesNotBlockHashScroll(t *testing.T) {
	t.Parallel()
	var cssHits atomic.Int32

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// The stalled stylesheet: accept the request, never answer it.
	mux.HandleFunc("/css/stalled.css", func(w http.ResponseWriter, r *http.Request) {
		cssHits.Add(1)
		<-r.Context().Done()
	})
	serve := func(id string, comp bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", id)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				body := `<h1 id="` + id + `">` + id + `</h1><a id="to-other" style="position:fixed;top:4px;right:4px" href="/tall-a">other</a><div style="height:4000px"></div>`
				if comp {
					body = `<span data-cui-comp="stalled">styled</span>` + body
				}
				fmt.Fprint(w, body)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			page := `<!doctype html><html><head><title>t</title>` +
				`<script type="application/json" id="gofastr-routes">` +
				`[{"path":"/tall-a","layouts":["l:site"]},{"path":"/tall-b","layouts":["l:site"]}]</script>` +
				`<script>window.__gofastr_catalog={"stalled":{stylePath:"/css/stalled.css"}};</script>` +
				`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` +
				`<h1 id="` + id + `">` + id + `</h1>` +
				`<a id="to-other" style="position:fixed;top:4px;right:4px" href="/tall-b#deep">other</a>` +
				`<div style="height:4000px"></div>` +
				`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
			fmt.Fprint(w, page)
		}
	}
	mux.HandleFunc("/tall-a", serve("screen-a", false))
	mux.HandleFunc("/tall-b", func(w http.ResponseWriter, r *http.Request) {
		// The full document carries the deep target; the partial above
		// reuses the same shape plus the stalled component marker.
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+
			`<script>window.__gofastr_catalog={"stalled":{stylePath:"/css/stalled.css"}};</script>`+
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+
			`<span data-cui-comp="stalled">styled</span>`+
			`<h1 id="screen-b">screen-b</h1>`+
			`<div style="height:600px"></div><h2 id="deep">deep target</h2><div style="height:4000px"></div>`+
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var reached bool
	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedptest.PollInto(`window.scrollY > 400`, &reached,
		chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.EvalInto(`window.scrollY`, &y))
	if cssHits.Load() == 0 {
		t.Error("the stalled stylesheet was never requested — test is vacuous")
	}
	if !reached || y <= 400 {
		t.Fatalf("hash scroll never reached the deep target (reached=%v scrollY=%v): the stalled stylesheet froze the scroll settle", reached, y)
	}
}

// TestEnvelopeBackRestoresEarlierVisitScroll: the envelope navigator's scroll anchors are recorded per PATH and win.
func TestEnvelopeBackRestoresEarlierVisitScroll(t *testing.T) {
	t.Parallel()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var rows strings.Builder
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&rows, `<p id="r%d" style="height:100px;margin:0">row %d</p>`, i, i)
	}
	link := `<a id="nav" style="position:fixed;top:4px;right:4px" href="%s">go</a>`
	list := `<h1 id="list">list</h1>` + fmt.Sprintf(link, "/item") + rows.String()
	item := `<h1 id="item">item</h1>` + fmt.Sprintf(link, "/list") + `<div style="height:5000px"></div>`
	page := func(inner string) string {
		return `<!doctype html><html lang="en"><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/list","layouts":["l:site"]},{"path":"/item","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	serve := func(inner string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				w.Header().Set("X-Gofastr-Envelope", "2")
				fmt.Fprint(w, `<template data-cui-fill="l:site">`+inner+`</template>`+
					`<template data-cui-fill="l:site#side">SIDE</template>`)
				return
			}
			fmt.Fprint(w, page(inner))
		}
	}
	mux.HandleFunc("/list", serve(list))
	mux.HandleFunc("/item", serve(item))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second))
	settle := chromedp.Sleep(400 * time.Millisecond)
	var second, first float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`list`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 2000)`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`nav`)), chromedp.WaitVisible(chromedp.ID(`item`)), settle, chromedp.Click(chromedp.ID(`nav`)), chromedp.WaitVisible(chromedp.ID(`list`)), settle, chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 500)`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`item`)), settle, chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.WaitVisible(chromedp.ID(`list`)), settle, chromedptest.EvalInto(`window.scrollY`, &second), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`item`)), settle, chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`list`)), settle, chromedptest.EvalInto(`window.scrollY`, &first))
	if second < 450 || second > 550 {
		t.Errorf("second /list entry scrollY = %v, want ~500", second)
	}
	if first < 1950 || first > 2050 {
		t.Errorf("first /list entry scrollY = %v, want ~2000: the later visit's anchor overrode this entry's position", first)
	}
}
