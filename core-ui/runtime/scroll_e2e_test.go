package runtime

import (
	"context"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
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
	chromedptest.Parallel(t)
	srv := scrollAnchorSite(t, 1200, 1500)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	srv := scrollAnchorSite(t, 1200, 1500)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.CSS(link)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`scrollY`, &y), chromedptest.EvalInto(fmt.Sprintf(`document.getElementById(%q).getBoundingClientRect().top + scrollY`, target), &want))
	return y, want
}

// A percent-encoded fragment lands on its decoded id, through the core navigator and through the envelope module; a.
func TestEncodedHashScrollsToTarget(t *testing.T) {
	chromedptest.Parallel(t)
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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	t.Run("core", func(t *testing.T) { queryNavKeepsScroll(t, false) })
	t.Run("envelope", func(t *testing.T) { queryNavKeepsScroll(t, true) })
}

func queryNavKeepsScroll(t *testing.T, envelope bool) {
	srv := querySite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	snap := `JSON.stringify({st: history.state, ss: sessionStorage.getItem('gofastr:scroll'), y: scrollY, path: location.pathname})`
	var after string
	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 800)`), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate[chromedp.Void](`addEventListener('popstate', () => setTimeout(() => history.forward(), 30), { once: true }); history.back()`))
	pollTrue(ctx, `location.pathname === '/tall-b' && !!document.getElementById('screen-b') && !document.documentElement.hasAttribute('aria-busy') && scrollY > 0`)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(snap, &after), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 600 || y > 1000 {
		t.Errorf("scrollY after rapid back+forward = %v, want ≈800 — a superseded nav's settle write clobbered the restore\n  final: %s", y, after)
	}
}

func TestReloadRestoresScrollViaSessionStorage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var y float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/tall-a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 900)`), chromedp.Sleep(300*time.Millisecond), chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &y))
	if y < 700 || y > 1100 {
		t.Errorf("reload scrollY = %v, want ≈900 — manual scrollRestoration needs the sessionStorage path", y)
	}
}

// TestScrollPersistsOncePerGesture: where the browser has scrollend, a smooth scroll writes the stored position.
func TestScrollPersistsOncePerGesture(t *testing.T) {
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := scrollSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)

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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	srv := restoreSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var got bootRestore
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs#intro"), chromedp.Poll[chromedp.Void](`window.__dcl !== null`, chromedp.WithPollingInterval(50*time.Millisecond)), chromedptest.EvalInto(`window.__dcl`, &got))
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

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
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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

	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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

func TestOverlayRollsSessionAndCache(t *testing.T) {
	chromedptest.Parallel(t)
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testOverlaySession(t, status)
		})
	}
}

func testOverlaySession(t *testing.T, status int) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var pages atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(writer, js)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(writer http.ResponseWriter, request *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/__gofastr/runtime/"), ".js")
		writer.Header().Set("Content-Type", "application/javascript")
		module, _ := Module(name)
		fmt.Fprint(writer, module)
	})
	mux.HandleFunc("/", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/html")
		if request.Header.Get("X-Gofastr-Intercept") == "1" {
			writer.Header().Set("X-Gofastr-Overlay", "drawer")
			writer.Header().Set("X-Gofastr-Session", "new-token")
			writer.WriteHeader(status)
			fmt.Fprint(writer, `<button id="pane">Pane</button>`)
			return
		}
		if request.URL.Path == "/plain" {
			pages.Add(1)
		}
		fmt.Fprintf(writer, `<!doctype html><html><head><title>Session</title>
			<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/plain"},{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}}]</script>
			</head><body><main tabindex="-1"><span id="path">%s</span><a id="open" href="/rec/a">Open</a></main>
			<script src="/__gofastr/runtime.js"></script></body></html>`, request.URL.Path)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	settled := `document.getElementById('pane') !== null`
	if status >= http.StatusBadRequest {
		settled = `document.getElementById('path').textContent === '/rec/a'`
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/list"), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/plain'`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/list')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/list'`), chromedp.Evaluate[chromedp.Void](`(() => {
			const meta = document.createElement('meta');
			meta.name = 'gofastr-sse'; meta.content = '/__gofastr/sse?session=dead-token&lane=events';
			document.head.appendChild(meta);
		})()`), chromedp.Click(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](settled))
	var session string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &session))
	if !strings.Contains(session, "session=new-token&lane=events") {
		t.Errorf("overlay retained stale session: %s", session)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/plain'`))
	if got := pages.Load(); got != 2 {
		t.Errorf("canonical screen fetched %d times, want 2 after session rollover", got)
	}
}

// An overlay answer names the viewer it was rendered for. One that a newer
// move overtook may be for the viewer before, so the page keeps its own.
func TestInterceptLateAnswerNamesNoViewer(t *testing.T) {
	chromedptest.Parallel(t)
	for name, late := range map[string]string{
		"a navigation": `window.__gofastr.navigate('/other')`,
		"another pane": `document.getElementById('pg-2').click()`,
		"none":         ``,
	} {
		t.Run(name, func(t *testing.T) {
			s := startInterceptStackServer(t)
			site := s.srv.Config.Handler
			s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery == "page=slow" {
					w.Header().Set("X-Gofastr-Tab", "alice")
				}
				site.ServeHTTP(w, r)
			})
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Evaluate[chromedp.Void](`document.head.appendChild(Object.assign(document.createElement('meta'), {name: 'gofastr-sse', content: '/__gofastr/sse?session=s&tab=bob'}))`))
			stackStep(t, ctx, 0)
			if !interceptWait(ctx, `!!document.getElementById('pg-slow')`) {
				t.Fatalf("the drawer never opened: %+v", readStack(ctx))
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('pg-slow').click()`))
			time.Sleep(200 * time.Millisecond)
			want := "/__gofastr/sse?session=s&tab=bob"
			if late == "" {
				want = "/__gofastr/sse?session=s&tab=alice"
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](late))
			time.Sleep(1200 * time.Millisecond)
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &got))
			if got != want {
				t.Errorf("SECURITY: stream address = %q, want %q", got, want)
			}
		})
	}
}

// fedNote is the value a channel writer put in the fed slice app.note.
const fedNote = `<img id="evil" src="x">`

// fedFeed is the template live.Feed renders for slice app.note.
const fedFeed = `<template data-cui-live-feed='{"a":"doc/1","k":"note","s":"app.note","v":"1"}' data-cui-live-ch="doc/1"></template>`

// fedBinds binds app.note as html and the computed app.preview, which
// reads it, as html.
const fedBinds = `<div id="raw" data-cui-signal="app.note" data-cui-signal-mode="html"></div>` +
	`<div id="out" data-cui-signal="app.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="app.note"></div>`

// fedMux serves the runtime, its modules and /reducers.js, which
// registers the reducer echo the computed app.preview runs.
func fedMux(t *testing.T) *http.ServeMux {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/reducers.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, "window.__gofastr = window.__gofastr || {};\n(window.__gofastr._reducers = window.__gofastr._reducers || {}).echo = (v) => v['app.note'] == null ? '' : String(v['app.note']);")
	})
	return mux
}

func fedServer(t *testing.T) string {
	t.Helper()
	mux := fedMux(t)
	seed := func(v string) string {
		return fmt.Sprintf(`<script type="application/json" id="gofastr-signals">{"app.note":%q}</script>`+
			`<script type="application/json" id="gofastr-signals-page">["app.note"]</script>`, v)
	}
	page := func(head, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-routes">[{"path":"/ssr"},{"path":"/a"},{"path":"/b"},{"path":"/c"},{"path":"/d"},{"path":"/e"},{"path":"/f"},{"path":"/h"}]</script>
  %s
</head><body><main role="main" tabindex="-1">%s</main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
  <script src="/reducers.js"></script>
</body></html>`, head, body)
		}
	}
	partial := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
		}
	}
	navSeed := fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"p":{"app.note":%q}}</script>`, fedNote)
	// The boot seed of a page that feeds app.note.
	mux.HandleFunc("/ssr", page(seed(fedNote), fedFeed+fedBinds))
	// A page with no feed navigates to one that feeds app.note.
	mux.HandleFunc("/a", page("", `<a id="go" href="/b">b</a>`))
	mux.HandleFunc("/b", partial(navSeed+`<h1 id="dest">B</h1>`+fedFeed+fedBinds))
	// Two pages feed app.note from the same address.
	mux.HandleFunc("/c", page(seed("hello"), fedFeed+fedBinds+`<a id="go" href="/d">d</a>`))
	mux.HandleFunc("/d", partial(navSeed+`<h1 id="dest">D</h1>`+fedFeed+fedBinds))
	// A navigation's seed carries the fed slice as a global, which lands
	// in the store without a setSignal.
	mux.HandleFunc("/e", page("", `<a id="go" href="/f">f</a>`))
	mux.HandleFunc("/f", partial(fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"g":{"app.note":%q}}</script>`, fedNote)+
		`<h1 id="dest">F</h1>`+fedFeed+fedBinds+`<a id="go2" href="/h">h</a>`))
	// The next page feeds nothing but binds the kept global as html.
	mux.HandleFunc("/h", partial(`<h1 id="dest2">H</h1>`+fedBinds))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// A slice a live feed fills holds a value other people wrote, and the page learns that from the feed's template: the.
func TestFedSignalIsUntrustedOnEverySeedPath(t *testing.T) {
	chromedptest.Parallel(t)
	base := fedServer(t)
	// The computed ran once its node shows the value, as text or markup.
	computed := chromedp.Poll[chromedp.Void](`(() => { const o = document.getElementById('out'); return !!o && (o.textContent !== '' || o.childElementCount > 0); })()`, chromedp.WithPollingTimeout(10*time.Second))
	for name, steps := range map[string][]chromedp.Action[chromedp.Void]{
		"ssr seed":          {chromedp.Navigate(base + "/ssr"), chromedp.WaitVisible(chromedp.ID(`ready`)), computed},
		"spa nav seed":      {chromedp.Navigate(base + "/a"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"same-address nav":  {chromedp.Navigate(base + "/c"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"global nav seed":   {chromedp.Navigate(base + "/e"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"left behind":       {chromedp.Navigate(base + "/e"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed, chromedp.Click(chromedp.ID(`go2`)), chromedp.WaitVisible(chromedp.ID(`dest2`)), computed},
		"client write, ssr": {chromedp.Navigate(base + "/ssr"), chromedp.WaitVisible(chromedp.ID(`ready`)), computed, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('app.note', '<img id="evil" src="y">'); true`)},
	} {
		t.Run(name, func(t *testing.T) { fedStepsShowText(t, steps) })
	}
}

// fedStepsShowText runs steps in a new tab, then fails when an html binding of app.note, or of the computed over it,.
func fedStepsShowText(t *testing.T, steps []chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var evil bool
	var raw, out string
	steps = append(steps,
		chromedptest.EvalInto(`!!document.getElementById('evil')`, &evil),
		chromedptest.EvalInto(`document.getElementById('raw').textContent`, &raw),
		chromedptest.EvalInto(`document.getElementById('out').textContent`, &out),
	)
	chromedptest.MustDof(t, ctx, "chromedp", steps...)
	if evil {
		t.Fatalf("a fed value reached an html binding as markup: raw=%q out=%q", raw, out)
	}
	if out == "" {
		t.Fatal("the computed over the fed slice showed nothing")
	}
}

// fedLayoutServer serves a shell with an outlet, l:site#aside, beside its main slot.
func fedLayoutServer(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	mux := fedMux(t)
	parts := &atomic.Int32{}
	routes := `[{"path":"/"},{"path":"/fill","layouts":["l:site"]},{"path":"/fill-bare","layouts":["l:site"]}`
	for _, p := range []string{"/part", "/part-early", "/part-bare"} {
		routes += fmt.Sprintf(`,{"path":%q,"layouts":["l:site"],"deferred":["l:site#aside"]}`, p)
	}
	shell := `<!doctype html><html><head><title>fed</title><script type="application/json" id="gofastr-routes">` + routes + `]</script>` +
		`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
		`<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE</div>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">HOME</main>` +
		`</div><span id="ready">ready</span><script src="/__gofastr/runtime.js"></script><script src="/reducers.js"></script></body></html>`
	navSeed := fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"p":{"app.note":%q}}</script>`, fedNote)
	aside := func(body string) string { return `<template data-cui-fill="l:site#aside">` + body + `</template>` }
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seed := navSeed
		if strings.HasSuffix(r.URL.Path, "-bare") {
			seed = ""
		}
		if r.Header.Get("X-Gofastr-Navigate") != "1" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, shell)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Part") != "" {
			parts.Add(1)
			if r.URL.Path == "/part" {
				time.Sleep(600 * time.Millisecond)
			}
			fmt.Fprint(w, aside(fedFeed)+seed)
			return
		}
		if r.URL.Path == "/part-early" {
			time.Sleep(600 * time.Millisecond)
		}
		fill := aside(fedFeed) + seed
		if r.Header.Get("X-Gofastr-Defer") == "1" {
			fill = aside("LOADING")
		}
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "Fed")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprint(w, `<template data-cui-fill="l:site"><h1 id="dest">D</h1>`+fedBinds+`</template>`+fill)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, parts
}

// A feed template that reaches the page in a navigation envelope's secondary fill, or in a deferred part (landing.
func TestFedTemplateInAFillOrPartIsText(t *testing.T) {
	chromedptest.Parallel(t)
	base, parts := fedLayoutServer(t)
	computed := chromedp.Poll[chromedp.Void](`(() => { const o = document.getElementById('out'); return !!o && (o.textContent !== '' || o.childElementCount > 0); })()`, chromedp.WithPollingTimeout(10*time.Second))
	landed := chromedp.Poll[chromedp.Void](`!!document.querySelector('#aside template[data-cui-live-feed]')`, chromedp.WithPollingTimeout(10*time.Second))
	write := chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('app.note', '<img id="evil" src="y">'); true`)
	visit := func(path string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{
			chromedp.Navigate(base + "/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('` + path + `'); true`),
			chromedp.WaitVisible(chromedp.ID(`dest`)), landed,
		}
	}
	for name, steps := range map[string][]chromedp.Action[chromedp.Void]{
		"secondary fill":           append(visit("/fill"), computed),
		"secondary fill, no seed":  append(visit("/fill-bare"), write, computed),
		"part after the commit":    append(visit("/part"), computed),
		"part before the commit":   append(visit("/part-early"), computed),
		"part with no seed, write": append(visit("/part-bare"), write, computed),
	} {
		t.Run(name, func(t *testing.T) {
			before := parts.Load()
			fedStepsShowText(t, steps)
			if strings.HasPrefix(name, "part") && parts.Load() == before {
				t.Fatal("the feed arrived without a part request: the deferred path never ran")
			}
		})
	}
}

func TestNavigationRefreshesCSRFToken(t *testing.T) {
	chromedptest.Parallel(t)
	for _, options := range []csrfNavOptions{
		{}, {partial: true}, {missing: true}, {partial: true, missing: true},
		{marked: true}, {partial: true, marked: true},
		{marked: true, envelope: true}, {partial: true, marked: true, envelope: true},
		{cached: true}, {partial: true, cached: true},
		{cached: true, envelope: true}, {partial: true, cached: true, envelope: true},
	} {
		t.Run(fmt.Sprint(options), func(t *testing.T) { navigationRefreshesCSRF(t, options) })
	}
}

type csrfNavOptions struct{ partial, missing, marked, cached, envelope bool }

// navigationRefreshesCSRF rotates the CSRF key after the first page and
// checks a form write succeeds after each navigation the options pick.
func navigationRefreshesCSRF(t *testing.T, options csrfNavOptions) {
	var rotated atomic.Bool
	base := csrfNavPage(t, options, &rotated)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.WaitVisible(`#go`),
		chromedp.Evaluate[chromedp.Void](`window.stamp=1;window.naved='';
window.addEventListener('gofastr:navigate',event=>{
  window.naved=location.pathname;
  window.wasCached=event.detail.cached;
  document.querySelector('#f').requestSubmit();
});
document.addEventListener('gofastr:formresult',event=>window.writeOK=event.detail.ok)`))
	rotated.Store(true)
	csrfCheckBackgroundIsolated(t, ctx)
	steps := []string{"#next", "#without"}
	if options.cached {
		steps = []string{"#next", "back", "forward", "#without"}
	}
	for _, link := range steps {
		csrfNavStep(t, ctx, link)
	}
}

// csrfNavPage serves the form page, /next and /without through a CSRF
// middleware whose key changes once rotated is set.
func csrfNavPage(t *testing.T, options csrfNavOptions, rotated *atomic.Bool) string {
	t.Helper()
	body := `<form id="f" action="/submit" method="POST" enctype="application/json"><button id="go">Write</button></form><a id="next" href="/next">Next</a><a id="without" href="/without">Without token</a>`
	head := `<meta name="csrf-token" content="{{tok}}">`
	if options.envelope {
		body += `<aside data-cui-outlet="l:shell#aside"></aside>`
	}
	if options.marked {
		head = `<meta data-cui-page-meta name="csrf-token" content="{{tok}}">`
	}
	if options.missing {
		head = ""
	}
	return plainFormPage(t, head+`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"},{"path":"/without"}]</script>`, `<main role="main">`+body+`</main>`,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		func(next http.Handler) http.Handler {
			return csrfRotating(csrfNavPageHandler(options, body, next), rotated)
		})
}

// csrfNavPageHandler answers navigations with the current token in the head: a whole document for a missing-token.
func csrfNavPageHandler(options csrfNavOptions, body string, next http.Handler) http.Handler {
	partial := options.partial
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := `<meta name="csrf-token" content="` + middleware.MaskCSRFToken(middleware.TokenFromContext(r.Context())) + `">`
		if options.marked {
			meta = strings.Replace(meta, `<meta `, `<meta data-cui-page-meta `, 1)
		}
		if options.missing && !partial && r.URL.Path == "/next" {
			writeHTML(w, `<html><head>`+meta+`</head><body><main role="main">`+body+`</main></body></html>`)
			return
		}
		if r.URL.Path != "/submit" && ((partial && r.Header.Get("X-Gofastr-Navigate") == "1") || r.URL.Path == "/without") {
			if r.URL.Path == "/without" {
				meta = ""
			}
			head := `<template data-cui-page-head="` + html.EscapeString(meta) + `"></template>`
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, head+body)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfRotating serves page through a CSRF middleware keyed by the first
// key, and by the second once rotated is set.
func csrfRotating(page http.Handler, rotated *atomic.Bool) http.Handler {
	first := middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("first-test-key")})(page)
	second := middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("second-test-key")})(page)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the fixture's own routes pass the rotating CSRF middleware.
		switch r.URL.Path {
		case "/", "/next", "/without", "/submit":
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if rotated.Load() {
			second.ServeHTTP(w, r)
		} else {
			first.ServeHTTP(w, r)
		}
	})
}

// csrfCheckBackgroundIsolated checks background fetches outside the
// fixture's routes leave the CSRF cookie alone.
func csrfCheckBackgroundIsolated(t *testing.T, ctx context.Context) {
	t.Helper()
	var backgroundIsolated bool
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.backgroundCheck=null;
const before=document.cookie;
Promise.all(['/favicon.ico','/__gofastr/widgets'].map(path=>fetch(path).then(response=>response.status)))
  .then(statuses=>{window.backgroundCheck=statuses.every(status=>status===404)&&document.cookie===before})`),
		chromedp.Poll[chromedp.Void](`window.backgroundCheck!==null`),
		chromedptest.EvalInto(`window.backgroundCheck`, &backgroundIsolated)); err != nil || !backgroundIsolated {
		t.Fatalf("background requests changed CSRF state: isolated=%v, err=%v", backgroundIsolated, err)
	}
}

// csrfNavStep follows link, or Back or Forward, and checks the form write the navigation fires succeeds, from the.
func csrfNavStep(t *testing.T, ctx context.Context, link string) {
	t.Helper()
	var navigate chromedp.Action[chromedp.Void] = chromedp.Click(link)
	path := "/" + strings.TrimPrefix(link, "#")
	if link == "back" || link == "forward" {
		navigate = chromedp.Evaluate[chromedp.Void](`history.` + link + `()`)
		path = "/"
		if link == "forward" {
			path = "/next"
		}
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.writeOK=null`), navigate,
		chromedp.Poll[chromedp.Void](`window.naved===`+fmt.Sprintf("%q", path)),
		chromedp.Poll[chromedp.Void](`window.writeOK===true && window.stamp===1`, chromedp.WithPollingTimeout(3*time.Second))); err != nil {
		var state string
		chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav:window.naved,ok:window.writeOK,stamp:window.stamp})`, &state))
		t.Fatalf("%s: %v (%s)", link, err, state)
	}
	if link == "back" || link == "forward" {
		var cached bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.wasCached`, &cached)); err != nil || !cached {
			t.Fatalf("%s did not replay the page cache: cached=%v, err=%v", link, cached, err)
		}
	}
}

func TestPrefetchReplayKeepsRotatedCSRFToken(t *testing.T) {
	chromedptest.Parallel(t)
	for _, navigator := range []string{"frag", "envelope"} {
		t.Run(navigator, func(t *testing.T) { prefetchReplayKeepsCSRF(t, navigator) })
	}
}

// prefetchReplayKeepsCSRF hovers /next to prefetch it, rotates the page's token, then follows the link and checks.
func prefetchReplayKeepsCSRF(t *testing.T, navigator string) {
	var requests, prefetches atomic.Int32
	body := `<div data-cui-layout="shell" data-cui-layout-key="l:shell"><main role="main" data-cui-layout-slot="l:shell"><a id="next" href="/next">Next</a></main>`
	if navigator == "envelope" {
		body += `<aside data-cui-outlet="l:shell#aside"></aside>`
	}
	body += `</div>`
	head := `<meta data-cui-page-meta name="csrf-token" content="prefetched-token"><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:shell"]},{"path":"/next","layouts":["l:shell"],"preload":"hover"}]</script>`
	base := plainFormPage(t, head, body, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), prefetchCSRFAnswer(navigator, &requests, &prefetches))
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(base), chromedp.WaitVisible(`#next`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-outlet]') && window.__gofastr.loadModule('envelope')`),
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__gofastr.loadedModules?.preload && Boolean(window.__gofastr._navHooks?.envelope) === %t`, navigator == "envelope")),
		chromedp.Evaluate[chromedp.Void](`(() => {
const runtime = window.__gofastr;
const scan = runtime.scanAndLoadCSS;
runtime.scanAndLoadCSS = root => {
  if (root.querySelector('#prefetched-screen')) window.prefetchReady = true;
  return scan(root);
};
window.addEventListener('gofastr:navigate', event => {
  window.prefetchNavigation = {cached:event.detail.cached, token:document.querySelector('meta[name="csrf-token"]').content};
});
document.querySelector('#next').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));
})()`),
		chromedp.Poll[chromedp.Void](`window.prefetchReady === true`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('meta[name="csrf-token"]').content = 'rotated-token'`),
		chromedp.Click(`#next`), chromedp.WaitVisible(`#prefetched-screen`),
		chromedp.Poll[chromedp.Void](`window.prefetchNavigation !== undefined`))
	var state struct {
		Token       string `json:"token"`
		AtNavigate  string `json:"atNavigate"`
		Description string `json:"description"`
		Cached      bool   `json:"cached"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({token:document.querySelector('meta[name="csrf-token"]').content, atNavigate:window.prefetchNavigation.token, cached:window.prefetchNavigation.cached, description:document.querySelector('meta[name="description"]')?.content})`, &state))
	if state.Token != "rotated-token" || state.AtNavigate != "rotated-token" {
		t.Errorf("prefetch replay restored stale CSRF state: meta=%q, navigate=%q", state.Token, state.AtNavigate)
	}
	if state.Cached || state.Description != "prefetched page" {
		t.Errorf("prefetch replay changed navigation metadata: %+v", state)
	}
	if requests.Load() != 1 || prefetches.Load() != 1 {
		t.Errorf("/next requests=%d, prefetches=%d; want one prefetch and no click fetch", requests.Load(), prefetches.Load())
	}
}

// prefetchCSRFAnswer answers /next with a partial carrying the token
// the page was rendered with, counting its requests and prefetches.
func prefetchCSRFAnswer(navigator string, requests, prefetches *atomic.Int32) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/next" {
				next.ServeHTTP(w, r)
				return
			}
			requests.Add(1)
			if r.Header.Get("X-Gofastr-Prefetch") == "1" {
				prefetches.Add(1)
			}
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:shell")
			meta := `<meta data-cui-page-meta name="csrf-token" content="prefetched-token"><meta data-cui-page-meta name="description" content="prefetched page">`
			partial := `<template data-cui-page-head="` + html.EscapeString(meta) + `"></template><h1 id="prefetched-screen">Prefetched page</h1>`
			if navigator == "envelope" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				partial = `<template data-cui-fill="l:shell">` + partial + `</template><template data-cui-fill="l:shell#aside">Prefetched aside</template>`
			}
			fmt.Fprint(w, partial)
		})
	}
}

func TestFullNavSessionClearsCache(t *testing.T) {
	chromedptest.Parallel(t)
	for name, marker := range map[string]string{"plain": "", "envelope": `<div data-cui-outlet="side"></div>`} {
		for _, changed := range []bool{false, true} {
			suffix, session := "same", "old-id"
			if changed {
				suffix, session = "changed", "rotated%2Bidentity"
			}
			t.Run(name+"/"+suffix, func(t *testing.T) { fullNavSessionClearsCache(t, marker, session, changed) })
		}
	}
}

// fullNavSessionClearsCache crosses a full navigation that brings the session id session, an outlet page when marker.
func fullNavSessionClearsCache(t *testing.T, marker, session string, changed bool) {
	routes := `[{"path":"/"},{"path":"/a"},{"path":"/bridge","layouts":["l:site"]},{"path":"/b"}]`
	oldStream := "/__gofastr/sse?session=old-id&locale=en"
	newStream := "/__gofastr/sse?locale=fr&session=" + session
	site := newNavGapSite(t, routes, map[string]navGapPage{
		"/":       {stream: oldStream, inner: okPage(`<a id="to-a" href="/a">A</a>` + marker)},
		"/a":      {stream: oldStream, inner: okPage(`<a id="to-bridge" href="/bridge">Bridge</a>` + marker)},
		"/bridge": {shell: true, stream: oldStream, inner: okPage(`<a id="to-b" href="/b">B</a>`)},
		"/b":      {stream: newStream, inner: okPage(`<p id="new-page">New identity</p>`)},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(site.srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
	)
	if marker != "" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('envelope')`),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.envelope`),
		)
	}
	var stream string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-a').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-bridge').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click()`),
		chromedp.WaitVisible(chromedp.ID(`new-page`)),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &stream),
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)),
	)
	if stream != newStream {
		t.Errorf("stream metadata = %q, want %q", stream, newStream)
	}
	want := 1
	if changed {
		want = 2
	}
	if got := site.count("/a"); got != want {
		t.Errorf("Back fetched the old page %d times, want %d for session changed=%v", got, want, changed)
	}
}

func TestPageHeadRejectsUnsafeMetadata(t *testing.T) {
	chromedptest.Parallel(t)
	base := widgetHelpersServer(t, `<meta name="csrf-token" content="old">`)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var safe bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`!!window.__gofastr?._applyDocShell`), chromedptest.EvalInto(`(()=>{
const carrier=document.createElement('template');
carrier.setAttribute('data-cui-page-head', '<meta data-cui-page-meta name="description" content="new" onclick="bad()"><meta data-cui-page-meta property="og:title" content="safe"><meta data-cui-page-meta content="unnamed"><meta data-cui-page-meta name="refresh" http-equiv="refresh" content="0;url=/bad"><link data-cui-page-meta rel="alternate" href="javascript:bad()"><link data-cui-page-meta rel="invalid" href="http://["><link data-cui-page-meta rel="canonical" href="/safe" onload="bad()"><meta name="csrf-token" content="new" onclick="bad()">');
window.__gofastr._applyDocShell(carrier);
return document.head.querySelector('meta[name="description"]')?.content==='new' && document.head.querySelector('meta[property="og:title"]')?.content==='safe' && !document.head.querySelector('meta[content="unnamed"],meta[http-equiv],link[rel="alternate"],link[rel="invalid"],[data-cui-page-meta][onclick],[data-cui-page-meta][onload],meta[name="csrf-token"][onclick]') && document.head.querySelector('link[rel="canonical"]')?.getAttribute('href')==='/safe' && document.head.querySelector('meta[name="csrf-token"]')?.content==='new' && document.head.querySelectorAll('meta[name="csrf-token"]').length===1;
})()`, &safe))
	if !safe {
		t.Fatal("navigation copied unsafe head metadata or lost safe metadata")
	}
}

// Pins the attribute-borne storage-key namespace, found by the 2026-09-04 red-probe round; fixed in sidebar.js.

// The sidebar storage-key encoding contract moved with the module: framework/headless.
func TestPersistStorageKeyIsEncoded(t *testing.T) {
	chromedptest.Parallel(t)
	g := startGadgetServer(t, `[]`, `<div id="host"></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var foreign, namespaced string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'); true`), chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.widgethelpers)`,
		chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML =
			'<div id="wrap"><textarea id="draft" data-cui-persist-storage="kiln-input-draft"></textarea></div>'; true`), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('draft').value = 'planted draft';`+
		`document.getElementById('draft').dispatchEvent(new Event('input', { bubbles: true })); true`), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`String(localStorage.getItem('kiln-input-draft'))`, &foreign), chromedptest.EvalInto(`String(localStorage.getItem('gofastr.persist.' + encodeURIComponent('kiln-input-draft')))`, &namespaced))
	if foreign != "null" && foreign != "" {
		t.Errorf("SECURITY: an attribute-borne data-cui-persist-storage value wrote "+
			"localStorage['kiln-input-draft']=%q — the key must be namespaced and encoded "+
			"so injected markup cannot clobber any localStorage key on the origin", foreign)
	}
	if namespaced != "planted draft" {
		t.Errorf("the draft must still persist inside the persist namespace: "+
			"localStorage['gofastr.persist.kiln-input-draft']=%q, want \"planted draft\"", namespaced)
	}
}

func computedServer(t *testing.T, head, body, reducers string) string {
	t.Helper()
	base := newRuntimeSite(t,
		jsRoute("/reducers.js", "window.__gofastr = window.__gofastr || {};\nconst R = (window.__gofastr._reducers = window.__gofastr._reducers || {});\n"+reducers),
		htmlRoute("/", `<!doctype html><html><head>`+head+`</head><body>`+body+`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script><script src="/reducers.js"></script></body></html>`),
	)
	return base + "/"
}

func TestComputedModule_NoEval(t *testing.T) {
	chromedptest.Parallel(t)
	src, err := os.ReadFile("src/computed.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*regexp.Regexp{regexp.MustCompile(`\beval\s*\(`), regexp.MustCompile(`new\s+Function\b`)} {
		if bad.Match(src) {
			t.Errorf("computed.js uses dynamic-code sink matching %s", bad)
		}
	}
}

func TestComputed_RecomputesOnDepChange(t *testing.T) {
	chromedptest.Parallel(t)
	url := computedServer(t, `<script type="application/json" id="gofastr-signals">{"org.company":"Acme"}</script>`,
		`<span id="company" data-cui-signal="org.company">Acme</span><h1 id="greeting" data-cui-signal="org.greeting" data-cui-computed="greet" data-cui-computed-deps="org.company"></h1><button id="rename" data-cui-signal-set="org.company:Globex">rename</button>`,
		`R.greet = (v) => 'Hello ' + v['org.company'];`)
	tab := openTab(t, url, chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.getElementById('greeting').textContent === 'Hello Acme'`)
	tab.click("#rename")
	tab.waitJS(`document.getElementById('greeting').textContent === 'Hello Globex'`)
}

func TestComputed_CycleStops(t *testing.T) {
	chromedptest.Parallel(t)
	url := computedServer(t, `<script type="application/json" id="gofastr-signals">{"c.x":0}</script>`,
		`<span id="a" data-cui-signal="c.a" data-cui-computed="ra" data-cui-computed-deps="c.x,c.b"></span><span id="b" data-cui-signal="c.b" data-cui-computed="rb" data-cui-computed-deps="c.a"></span><button id="bump" data-cui-signal-set="c.x:1">bump</button>`,
		`window.__raCalls = 0; R.ra = (v) => { window.__raCalls++; return String(v['c.x']) + 'a'; }; R.rb = (v) => String(v['c.a']) + 'b';`)
	tab := openTab(t, url, chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.getElementById('b').textContent === '0ab'`)
	before := tab.evalInt(`window.__raCalls`)
	tab.click("#bump")
	tab.waitJS(`document.getElementById('b').textContent === '1ab'`)
	if after := tab.evalInt(`window.__raCalls`); after-before != 1 {
		t.Errorf("one write ran reducer ra %d times, want 1", after-before)
	}
	if a, b := tab.text("#a"), tab.text("#b"); a != "1a" || b != "1ab" {
		t.Errorf("a, b = %q, %q, want 1a, 1ab", a, b)
	}
}

func TestComputedKeepsUntrustedFromDeps(t *testing.T) {
	chromedptest.Parallel(t)
	url := computedServer(t, ``,
		`<div id="out" data-cui-signal="page.out" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="page.q"></div>`,
		`R.echo = (v) => v['page.q'] == null ? '' : String(v['page.q']);`)
	tab := openTab(t, url, chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`!!(window.__gofastr.loadedModules || {}).computed && !!window.__gofastr._reducers.echo`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr.setSignal('page.q', '<img id="evil" src="x">', {untrusted: true}); true`)
	if tab.evalBool(`!!document.getElementById('evil')`) || tab.evalStr(`document.getElementById('out').textContent`) != `<img id="evil" src="x">` {
		t.Fatal("untrusted dep rendered as markup")
	}
	if !tab.evalBool(`window.__gofastr.setSignal('page.q', '<b id="fine">ok</b>'); !!document.getElementById('fine')`) {
		t.Fatal("trusted dep write must render markup")
	}
}

func TestBackRestoresFirstPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t,
		route("/b", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Partial", "true")
			writeHTML(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script><h1 id="pageB">Page B</h1><span id="bqty" data-cui-signal="quantity">10</span><a id="toa" href="/">to A</a>`)
		}),
		htmlRoute("/", htmlDoc(
			`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"}]</script><script type="application/json" id="gofastr-signals">{"quantity":1,"cart":0,"note":"\u003c/script\u003e\u003cb id=pwn\u003ex\u003c/b\u003e"}</script><script type="application/json" id="gofastr-signals-page">["quantity","note"]</script>`,
			`<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span id="qty" data-cui-signal="quantity">1</span><button id="inc" data-cui-signal-inc="quantity">+</button><button id="cart" data-cui-signal-inc="cart">add</button><a id="tob" href="/b">to B</a></main><span id="ready">ready</span>`,
		)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.click("#cart")
	tab.click("#tob")
	tab.waitVisible("#pageB")
	tab.eval(`history.back()`)
	tab.waitVisible("#pageA")
	time.Sleep(200 * time.Millisecond)
	if tab.evalStr(`String(__gofastr.getSignal('quantity'))`) != "1" {
		t.Errorf("after Back quantity != 1")
	}
	if tab.evalBool(`!!document.getElementById('pwn')`) || tab.evalStr(`String(__gofastr.getSignal('note'))`) != `</script><b id=pwn>x</b>` {
		t.Errorf("replayed seed island broke out of script tag")
	}
	tab.click("#inc")
	if tab.text("#qty") != "2" || tab.evalStr(`String(__gofastr.getSignal('cart'))`) != "1" {
		t.Errorf("post-Back qty=%q cart=%q", tab.text("#qty"), tab.evalStr(`String(__gofastr.getSignal('cart'))`))
	}
}

func TestFullDocNavAppliesPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	doc := func(seed, body string) string {
		return htmlDoc(
			`<title>t</title><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/c","layouts":["l:site"]},{"path":"/d"}]</script><script type="application/json" id="gofastr-signals">`+seed+`</script><script type="application/json" id="gofastr-signals-page">["quantity"]</script>`,
			body+`<span id="ready">ready</span>`,
		)
	}
	base := newRuntimeSite(t,
		htmlRoute("/c", doc(`{"quantity":7,"cart":0}`, `<div data-cui-layout="site" data-cui-layout-key="l:site"><main role="main" tabindex="-1" data-cui-layout-slot="l:site"><h1 id="pageC">Page C</h1><span data-cui-signal="quantity">7</span></main></div>`)),
		htmlRoute("/d", doc(`{"quantity":5,"cart":0}`, `<main role="main" tabindex="-1"><h1 id="pageD">Page D</h1><span data-cui-signal="quantity">5</span></main>`)),
		htmlRoute("/", doc(`{"quantity":1,"cart":0}`, `<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span data-cui-signal="quantity">1</span><button id="cart" data-cui-signal-inc="cart">add</button><a id="toc" href="/c">to C</a><a id="tod" href="/d">to D</a></main>`)),
	)
	for _, tc := range []struct{ link, page, want string }{{"#toc", "#pageC", "7"}, {"#tod", "#pageD", "5"}} {
		t.Run(tc.page, func(t *testing.T) {
			tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
			tab.waitVisible("#ready")
			tab.eval(`window.__softMark = 1`)
			tab.click("#cart")
			tab.click(tc.link)
			tab.waitVisible(tc.page)
			time.Sleep(200 * time.Millisecond)
			if !tab.evalBool(`window.__softMark === 1`) {
				t.Fatal("navigation reloaded document")
			}
			if q, c := tab.evalStr(`String(__gofastr.getSignal('quantity'))`), tab.evalStr(`String(__gofastr.getSignal('cart'))`); q != tc.want || c != "1" {
				t.Errorf("quantity=%s cart=%s, want %s / 1", q, c, tc.want)
			}
		})
	}
}

func TestFallbackToastUsesRoleOnly(t *testing.T) {
	chromedptest.Parallel(t)
	feedback, ok := Module("headless-feedback")
	if !ok {
		t.Fatal("headless-feedback module is not registered")
	}
	for _, blocked := range []bool{true, false} {
		name := "missing-stack"
		if blocked {
			name = "missing-module"
		}
		t.Run(name, func(t *testing.T) { fallbackToastCase(t, feedback, blocked) })
	}
}

func fallbackToastCase(t *testing.T, feedback string, blocked bool) {
	var reqs atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/runtime/headless-feedback.js", func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			if blocked {
				http.NotFound(w, r)
				return
			}
			writeJS(w, feedback)
		}),
		route("/notify", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Toast", `[{"title":"Default"},{"title":"Info","variant":"info"},{"title":"Success","variant":"success"},{"title":"Warning","variant":"warning"},{"title":"Danger","variant":"danger"},{"title":"Custom","variant":"brand"}]`)
			writeJSON(w, `{"success":true}`)
		}),
		htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`, `<main tabindex="-1"><button id="notify" data-cui-rpc="/notify" data-cui-rpc-method="POST">Notify</button></main>`)),
	)
	tab := openTab(t, base)
	tab.click("#notify")
	tab.waitJS(`document.querySelector('[data-cui-toast-fallback]')?.children.length === 6`)
	var rows []struct {
		Title   string `json:"title"`
		Role    string `json:"role"`
		HasLive bool   `json:"hasLive"`
	}
	tab.evalJSON(`Array.from(document.querySelector('[data-cui-toast-fallback]').children, row => ({title: row.querySelector('strong').textContent, role: row.getAttribute('role'), hasLive: row.hasAttribute('aria-live')}))`, &rows)
	if reqs.Load() == 0 || tab.evalBool(`!!window.__gofastr.loadedModules['headless-feedback']`) == blocked {
		t.Fatalf("feedback path not exercised: reqs=%d blocked=%t", reqs.Load(), blocked)
	}
	for _, row := range rows {
		want := "status"
		if row.Title == "Warning" || row.Title == "Danger" {
			want = "alert"
		}
		if row.Role != want || row.HasLive {
			t.Errorf("%s: role=%q hasLive=%t, want %q only", row.Title, row.Role, row.HasLive, want)
		}
	}
}

type signalNode struct {
	ID     string  `json:"id"`
	Role   string  `json:"role"`
	Live   *string `json:"live"`
	Atomic *string `json:"atomic"`
}

func signalNodeWant(id string) (wantRole, wantLive string) {
	wantRole = "status"
	switch id {
	case "alert":
		wantRole = "alert"
	case "group":
		wantRole, wantLive = "group", "polite"
	case "padded":
		wantRole = " alert "
	case "tokens":
		wantRole = "alert group"
	case "fallback":
		wantRole = "unsupported alert"
	case "dialog":
		wantRole, wantLive = "alertdialog", "polite"
	case "off":
		wantRole, wantLive = "group", "off"
	case "override":
		wantLive = "off"
	case "attr", "html":
		wantRole = ""
	}
	return wantRole, wantLive
}

func checkSignalNode(t *testing.T, path string, node signalNode) {
	t.Helper()
	wantRole, wantLive := signalNodeWant(node.ID)
	if node.Role != wantRole || (node.Live != nil) != (wantLive != "") || node.Live != nil && *node.Live != wantLive {
		t.Errorf("%s %s: role=%q live=%v, want %q / %q", path, node.ID, node.Role, node.Live, wantRole, wantLive)
	}
	if node.ID == "attr" || node.ID == "html" {
		if node.Atomic != nil {
			t.Errorf("%s %s: non-text binding gained aria-atomic", path, node.ID)
		}
	} else if node.Atomic == nil || *node.Atomic != "true" {
		t.Errorf("%s %s: text binding lost aria-atomic", path, node.ID)
	}
}

func TestSignalRolesAvoidDuplicateLive(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script>`,
		`<main tabindex="-1">
		<span id="plain" data-cui-signal="plain">0</span><span id="status" role="status" data-cui-signal="status">0</span>
		<span id="alert" role="alert" data-cui-signal="alert">0</span><span id="group" role="group" data-cui-signal="group">0</span>
		<span id="padded" role=" alert " data-cui-signal="padded">0</span><span id="tokens" role="alert group" data-cui-signal="tokens">0</span>
		<span id="fallback" role="unsupported alert" data-cui-signal="fallback">0</span><span id="dialog" role="alertdialog" data-cui-signal="dialog">0</span>
		<span id="off" role="group" aria-live="off" data-cui-signal="off">0</span><span id="override" role="status" aria-live="off" data-cui-signal="override">0</span>
		<span id="attr" data-cui-signal="attr" data-cui-signal-mode="attr" data-cui-signal-attr="title">0</span><span id="html" data-cui-signal="html" data-cui-signal-mode="html">0</span></main>`,
	)))
	tab := openTab(t, base)
	for _, path := range []string{"/", "/next"} {
		if path != "/" {
			tab.eval(`window.__signalBeforeNav = document.getElementById('plain'); window.__gofastr.navigate('/next')`)
			tab.waitJS(`location.pathname === '/next' && document.getElementById('plain') !== window.__signalBeforeNav`)
		}
		tab.waitJS(`document.getElementById('plain')?.getAttribute('aria-atomic') === 'true'`)
		var nodes []signalNode
		tab.evalJSON(`Array.from(document.querySelectorAll('[data-cui-signal]'), n => ({id:n.id, role:n.getAttribute('role')||'', live:n.getAttribute('aria-live'), atomic:n.getAttribute('aria-atomic')}))`, &nodes)
		if len(nodes) != 12 {
			t.Fatalf("%s: got %d signal nodes, want 12", path, len(nodes))
		}
		for _, n := range nodes {
			checkSignalNode(t, path, n)
		}
	}
}

func startSeedSite(t *testing.T, seedJSON string) string {
	t.Helper()
	return newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<script type="application/json" id="gofastr-signals">`+seedJSON+`</script>`,
		`<span id="consumer" data-cui-signal="greeting">PLACEHOLDER</span><span id="ready">ready</span>`,
	)))
}

func TestSeed_GetSignalReturnsSeededValueBeforeInteraction(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, startSeedSite(t, `{"greeting":"hello","count":5,"open":true}`)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if tab.evalStr(`window.__gofastr.getSignal('greeting')`) != "hello" || tab.evalInt(`window.__gofastr.getSignal('count')`) != 5 || !tab.evalBool(`window.__gofastr.getSignal('open')`) {
		t.Error("boot signal seed not applied")
	}
}

func TestSeed_NoBlockLeavesSignalsEmpty(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t, pageRoute("/", `<span id="ready">ready</span>`))
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if typ := tab.evalStr(`typeof window.__gofastr.getSignal('nope')`); typ != "undefined" {
		t.Errorf("unset signal type = %q, want undefined", typ)
	}
}

func TestSeed_MalformedBlockIsIgnored(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, startSeedSite(t, `{not valid json`)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if tab.evalStr(`document.getElementById('ready').textContent`) != "ready" {
		t.Error("boot broke on malformed seed island")
	}
}

func TestSignalAttrFalseRemovesBoolean(t *testing.T) {
	chromedptest.Parallel(t)
	bind := func(sig, attr string) string {
		return fmt.Sprintf(`data-cui-signal="%s" data-cui-signal-mode="attr" data-cui-signal-attr="%s"`, sig, attr)
	}
	base := newRuntimeSite(t, pageRoute("/",
		`<button id="btn" `+bind("busy", "disabled")+` disabled>save</button>`+
			`<p id="note" `+bind("gone", "hidden")+` hidden>note</p>`+
			`<details id="more" `+bind("expanded", "open")+` open><summary>s</summary>body</details>`+
			`<select id="sel"><option>a</option><option id="opt" `+bind("pick", "selected")+`>b</option></select>`+
			`<input id="box" type="checkbox" `+bind("agree", "checked")+`>`+
			`<input id="name" `+bind("name", "value")+` value="first">`+
			`<button id="tog" `+bind("exp", "aria-expanded")+` aria-expanded="true">t</button><span id="ready">ready</span>`))
	const read = `(() => { const $ = (id) => document.getElementById(id); return {btnAttr:$('btn').hasAttribute('disabled'),btnProp:$('btn').disabled,noteAttr:$('note').hasAttribute('hidden'),noteProp:$('note').hidden,moreAttr:$('more').hasAttribute('open'),moreProp:$('more').open,optProp:$('opt').selected,boxAttr:$('box').hasAttribute('checked'),boxProp:$('box').checked,name:$('name').value,aria:$('tog').getAttribute('aria-expanded')}; })()`
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.do(chromedp.Click(chromedp.ID(`box`)), chromedp.SetValue(chromedp.ID(`sel`), "b"), chromedp.SetValue(chromedp.ID(`sel`), "a"), chromedp.Click(chromedp.ID(`name`)), chromedp.SendKeys(chromedp.ID(`name`), "typed"))
	tab.eval(`(() => { const G = window.__gofastr; for (const n of ['busy','gone','expanded','pick','agree','exp']) G.setSignal(n, false); G.setSignal('name', 'second'); })()`)
	var off, on map[string]any
	tab.evalJSON(read, &off)
	tab.eval(`(() => { const G = window.__gofastr; for (const n of ['busy','gone','expanded','pick','agree','exp']) G.setSignal(n, true); })()`)
	tab.evalJSON(read, &on)
	assertMapEq(t, "false", off, map[string]any{"btnAttr": false, "btnProp": false, "noteAttr": false, "noteProp": false, "moreAttr": false, "moreProp": false, "optProp": false, "boxAttr": false, "boxProp": false, "name": "second", "aria": "false"})
	assertMapEq(t, "true", on, map[string]any{"btnAttr": true, "btnProp": true, "noteAttr": true, "noteProp": true, "moreAttr": true, "moreProp": true, "optProp": true, "boxAttr": true, "boxProp": true, "name": "second", "aria": "true"})
}

func assertMapEq(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %s = %v, want %v", label, k, got[k], w)
		}
	}
}

func TestSignalSetBareNameSetsEmptyString(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _, _ := busyRig(t, `<span id="out" data-cui-signal="draft">typed</span><button id="fill" data-cui-signal-set="draft:kept">fill</button><button id="clear" data-cui-signal-set="draft">clear</button><button id="colon" data-cui-signal-set="draft:">colon</button><button id="noname" data-cui-signal-set=":x">noname</button>`)
	tab := openTab(t, srv.URL)
	tab.waitReady("#clear")
	tab.waitJS(`!!(window.__gofastr && window.__gofastr.getSignal)`)
	check := func(id, want string) {
		t.Helper()
		tab.click("#" + id)
		time.Sleep(100 * time.Millisecond)
		if txt, val := tab.text("#out"), tab.evalStr(`String(window.__gofastr.getSignal('draft'))`); txt != want || val != want {
			t.Errorf("after %s: text=%q val=%q, want %q", id, txt, val, want)
		}
	}
	check("fill", "kept")
	check("noname", "kept")
	check("clear", "")
	check("fill", "kept")
	check("colon", "")
}

func TestSetSignal_EscapesSpecialCharName(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t, pageRoute("/", `<span id="t" data-cui-signal='a"]b'>old</span><span id="ready">ready</span>`))
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if threw := tab.evalStr(`(function(){try{window.__gofastr.setSignal('a"]b','hello');return '';}catch(e){return String(e);}})()`); threw != "" {
		t.Errorf("setSignal threw on metachar name: %s", threw)
	}
	if txt := tab.text("#t"); txt != "hello" {
		t.Errorf("signal node text=%q, want hello", txt)
	}
}

func TestBootSeedCreatesPrototypeNamedSignals(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-signals">{"toString":"seeded","valueOf":"v"}</script>`, `<span id="ready">ready</span>`)))
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	var got map[string]any
	tab.evalJSON(`(() => { const G = window.__gofastr; return {ts:G.getSignal('toString')??null, vo:G.getSignal('valueOf')??null, own:Object.prototype.hasOwnProperty.call(G._signals,'toString'), leaked:Object.prototype.toString.value!==undefined||Object.prototype.valueOf.value!==undefined}; })()`, &got)
	if got["ts"] != "seeded" || got["vo"] != "v" || got["own"] != true || got["leaked"] != false {
		t.Fatalf("prototype-named seed keys: %v", got)
	}
}

func TestSwappedGlobalBindingShowsStore(t *testing.T) {
	chromedptest.Parallel(t)
	for _, arm := range []struct{ name, head string }{
		{"page list", `<script type="application/json" id="gofastr-signals">{"quantity":1,"cart":0}</script><script type="application/json" id="gofastr-signals-page">["quantity"]</script>`},
		{"globals only", `<script type="application/json" id="gofastr-signals">{"cart":0}</script>`},
	} {
		t.Run(arm.name, func(t *testing.T) {
			base := newRuntimeSite(t,
				route("/b", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Gofastr-Partial", "true")
					writeHTML(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script><h1 id="pageB">Page B</h1><span id="bcart" data-cui-signal="cart">0</span><button id="badd" data-cui-signal-inc="cart">add</button>`)
				}),
				route("/c", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Gofastr-Partial", "true")
					writeHTML(w, `<h1 id="pageC">Page C</h1><button id="cadd" data-cui-signal-inc="cart">add</button>`)
				}),
				htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"},{"path":"/c"}]</script>`+arm.head,
					`<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span id="acart" data-cui-signal="cart">0</span><button id="aadd" data-cui-signal-inc="cart">add</button><a id="tob" href="/b">to B</a><a id="toc" href="/c">to C</a></main><span id="ready">ready</span>`)),
			)
			tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
			tab.waitVisible("#ready")
			tab.click("#toc")
			tab.waitVisible("#pageC")
			tab.click("#cadd")
			tab.eval(`history.back()`)
			tab.waitVisible("#pageA")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#acart"); v != "1" {
				t.Errorf("back from unseeded page = %q, want 1", v)
			}
			tab.click("#tob")
			tab.waitVisible("#pageB")
			if v := tab.text("#bcart"); v != "1" {
				t.Errorf("fresh badge on B = %q, want 1", v)
			}
			tab.click("#badd")
			tab.eval(`history.back()`)
			tab.waitVisible("#pageA")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#acart"); v != "2" {
				t.Errorf("back on A = %q, want 2", v)
			}
			tab.click("#aadd")
			tab.eval(`history.forward()`)
			tab.waitVisible("#pageB")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#bcart"); v != "3" {
				t.Errorf("forward on B = %q, want 3", v)
			}
		})
	}
}

func startSSEStream(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	fmt.Fprint(w, ": connected\n\n")
	if fl != nil {
		fl.Flush()
	}
	return fl
}

func checkStreams(t *testing.T, body, script string) {
	t.Helper()
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<title>Streams</title><meta name="gofastr-sse" content="/__gofastr/sse?session=dead">`,
		body+`<script>window.__streams=[];window.EventSource=class{constructor(){window.__streams.push(this)}addEventListener(){}close(){this.shut=true}};</script>`,
	)))
	tab := openTab(t, base, chromedptest.Timeout(45*time.Second))
	tab.waitJS(`window.__streams.length && window.__gofastr?.loadedModules?.sse`)
	var failures []string
	tab.evalJSON(script, &failures)
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestSSERetriesBackOffWithJitter(t *testing.T) {
	chromedptest.Parallel(t)
	checkStreams(t, `<div data-island="live" data-cui-push>Live</div>`, `(() => {
		const failures = [], G = window.__gofastr;
		const timeout = window.setTimeout, random = Math.random;
		function fail(draw) {
			let retry;
			window.setTimeout = (callback, delay) => { retry = {callback, delay}; return timeout(() => {}, 10000000); };
			Math.random = () => draw;
			try { window.__streams.at(-1).onerror(); } finally { window.setTimeout = timeout; Math.random = random; }
			if (!retry) throw Error('missing retry timer');
			const count = window.__streams.length;
			G._moduleScanners.sse(document);
			if (window.__streams.length !== count) failures.push('DOM scan bypassed retry '+G.sseStatus.retryCount);
			return retry;
		}
		for (let attempt = 0; attempt < 12; attempt++) {
			const draw = attempt % 2 ? 0.999999 : 0;
			const retry = fail(draw);
			const ceiling = Math.min(60000, 3000 * 2 ** attempt);
			const expected = Math.round(ceiling * (0.5 + draw / 2));
			if (retry.delay !== expected) failures.push('attempt '+attempt+' delay '+retry.delay+', want '+expected);
			retry.callback();
		}
		window.__streams.at(-1).onopen();
		if (G.sseStatus.retryCount !== 0) failures.push('open did not reset retries');
		if (fail(0).delay !== 1500) failures.push('retry after open did not reset its delay');
		const beforeRestore = window.__streams.length;
		window.dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true}));
		G._moduleScanners.sse(document);
		G.sseRejoin();
		if (window.__streams.length !== beforeRestore) failures.push('scan or rejoin reopened hidden stream');
		window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted: true}));
		if (window.__streams.length !== beforeRestore + 1) failures.push('bfcache restore kept a cancelled retry pending');
		window.__streams.at(-1).onopen();
		return failures;
	})()`)
}

func waitAtomicInt32(v *atomic.Int32, want int32, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if v.Load() == want {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func TestSSEClosesStreamOnHardNav(t *testing.T) {
	chromedptest.Parallel(t)
	var active atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			startSSEStream(w)
			active.Add(1)
			defer active.Add(-1)
			<-r.Context().Done()
		}),
		htmlRoute("/a", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1">`, `<div data-island="a" data-cui-push></div><span id="ready-a">a</span>`)),
		pageRoute("/b", `<span id="ready-b">b</span>`),
	)
	tab := openTab(t, base+"/a", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready-a")
	if !waitAtomicInt32(&active, 1, 15*time.Second) {
		t.Fatalf("page A never opened SSE stream (active=%d)", active.Load())
	}
	tab.navigate(base + "/b")
	tab.waitVisible("#ready-b")
	if !waitAtomicInt32(&active, 0, 10*time.Second) {
		t.Fatalf("page A's SSE stream survived hard nav (active=%d)", active.Load())
	}
}

func TestSSE_IslandSwapLoadsComponentCSS(t *testing.T) {
	chromedptest.Parallel(t)
	var cssHits atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			fl := startSSEStream(w)
			fmt.Fprint(w, "event: island\ndata: {\"island\":\"rpc\",\"html\":\"unwanted\"}\n\n")
			fmt.Fprint(w, "event: island\ndata: {\"island\":\"live\",\"html\":\"<span data-cui-comp=\\\"sse-probe\\\">arrived</span>\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done()
		}),
		route("/css/sse-probe.css", func(w http.ResponseWriter, _ *http.Request) { cssHits.Add(1); writeCSS(w, `body{}`) }),
		htmlRoute("/", htmlDoc(
			`<meta name="gofastr-sse" content="/__gofastr/sse"><script>window.__gofastr_catalog={"sse-probe":{stylePath:"/css/sse-probe.css"}};</script>`,
			`<div id="rpc" data-island="rpc">original</div><div id="live" data-island="live" data-cui-push><span id="before">before</span></div><span id="ready">ready</span>`,
		)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.querySelector('#live')?.textContent.includes('arrived')`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(150*time.Millisecond))
	if tab.evalStr(`document.querySelector('#rpc').textContent`) != "original" {
		t.Errorf("SSE changed RPC-only island")
	}
	if !tab.evalBool(`!!document.querySelector('link[data-cui-style="sse-probe"]')`) || cssHits.Load() == 0 {
		t.Error("SSE island swap did not load component CSS")
	}
}

func TestSSEIdleSessionRecovery(t *testing.T) {
	chromedptest.Parallel(t)
	var minted atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("session") == "sess-DEAD" {
				http.Error(w, "unknown session", http.StatusUnauthorized)
				return
			}
			startSSEStream(w)
			<-r.Context().Done()
		}),
		route("/__gofastr/session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			writeJSON(w, fmt.Sprintf(`{"sessionId":"sess-FRESH-%d"}`, minted.Add(1)))
		}),
		htmlRoute("/", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-DEAD">`, `<div data-island="recover" data-cui-push></div><span id="ready">ready</span>`)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.querySelector('meta[name="gofastr-sse"]')?.getAttribute('content')?.indexOf('sess-DEAD') === -1`, chromedp.WithPollingTimeout(20*time.Second), chromedp.WithPollingInterval(250*time.Millisecond))
	meta := tab.evalStr(`document.querySelector('meta[name="gofastr-sse"]')?.getAttribute('content') || ''`)
	if minted.Load() == 0 || meta == "/__gofastr/sse?session=sess-DEAD" || meta == "" {
		t.Errorf("SSE idle session recovery failed: minted=%d meta=%q", minted.Load(), meta)
	}
}

type sseNetLog struct {
	mu       sync.Mutex
	opened   []string
	reqURL   map[string]string
	finished map[string]string
}

func newSSENetLog() *sseNetLog {
	return &sseNetLog{reqURL: map[string]string{}, finished: map[string]string{}}
}

func (l *sseNetLog) listen(ctx context.Context) {
	chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if strings.Contains(e.Request.URL, "/__gofastr/sse") {
				l.mu.Lock()
				l.opened = append(l.opened, e.Request.URL)
				l.reqURL[string(e.RequestID)] = e.Request.URL
				l.mu.Unlock()
			}
		case *network.EventLoadingFinished:
			l.mark(string(e.RequestID))
		case *network.EventLoadingFailed:
			l.mark(string(e.RequestID))
		}
	})
}

func (l *sseNetLog) mark(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if u, ok := l.reqURL[id]; ok {
		l.finished[id] = u
	}
}

func (l *sseNetLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.opened)
}

func (l *sseNetLog) finishedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.finished)
}

func (l *sseNetLog) waitFinished(t *testing.T, tab *e2eTab, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for l.finishedCount() < want && time.Now().Before(deadline) {
		tab.do(chromedp.Sleep(100 * time.Millisecond))
	}
}

func openSSETab(t *testing.T, url string, opts ...chromedptest.Option) (*e2eTab, *sseNetLog) {
	t.Helper()
	tab := openTab(t, "", opts...)
	log := newSSENetLog()
	log.listen(tab.ctx)
	tab.do(chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	return tab, log
}

func TestSSERescanDuringRetryOpensOneStream(t *testing.T) {
	chromedptest.Parallel(t)
	var n atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			startSSEStream(w)
			<-r.Context().Done()
		}),
		htmlRoute("/", htmlDoc(
			`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1"><script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`,
			`<main role="main" tabindex="-1"><div data-island="live" data-cui-push><span id="home">Home</span></div></main>`,
		)),
	)
	tab, log := openSSETab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.retryCount >= 1`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	tab.eval(`document.body.appendChild(document.createElement('p')); true`)
	time.Sleep(4500 * time.Millisecond)
	if live := log.count() - log.finishedCount(); live != 1 {
		t.Fatalf("%d live SSE streams after rescan (opened %d, finished %d), want 1", live, log.count(), log.finishedCount())
	}
}

func sseDemandURL(t *testing.T) string {
	t.Helper()
	const routesHead = `<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1"><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/plain"},{"path":"/rpc"},{"path":"/presence"},{"path":"/banner"},{"path":"/subscriber"}]</script>`
	page := func(body string) string {
		return htmlDoc(routesHead, `<main role="main" tabindex="-1">`+body+`</main>`)
	}
	serve := func(body string, roll bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				if roll {
					w.Header().Set("X-Gofastr-Session", "sess-2")
				}
				writeHTML(w, body)
				return
			}
			writeHTML(w, page(body))
		}
	}
	return newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) { startSSEStream(w); <-r.Context().Done() }),
		route("/rpc-action", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		route("/", serve(`<div data-island="live" data-cui-push><span id="home">Home</span></div><a id="to-plain" href="/plain">plain</a><a id="to-rpc" href="/rpc">RPC</a>`, true)),
		route("/rpc", serve(`<div data-island="rpc-only"><button id="rpc" data-cui-rpc="/rpc-action" data-cui-rpc-after-text="Done">Run</button></div><a id="to-home" href="/">home</a>`, false)),
		route("/plain", serve(`<h1 id="plain">Plain</h1><a id="to-home" href="/">home</a>`, true)),
		route("/presence", serve(`<div data-island="presence-roster" data-cui-push>Roster</div><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
		route("/banner", serve(`<div data-hui-system-offline hidden>Offline</div><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
		route("/subscriber", serve(`<span data-cui-push>Subscriber</span><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
	)
}

func TestSSEClosedOnPageWithoutPushTargets(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/plain", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#plain")
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 0 {
		t.Fatalf("page without push targets made %d SSE requests (%v)", log.count(), log.opened)
	}
}

func TestSSEOpensForIsland(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 || !strings.Contains(log.opened[0], "session=sess-1") {
		t.Fatalf("island page SSE requests = %v, want 1 with sess-1", log.opened)
	}
}

func TestSSEClosesAndReopensAcrossNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	if log.count() != 1 {
		t.Fatalf("island page opened %d streams, want 1", log.count())
	}
	tab.click("#to-plain")
	tab.waitVisible("#plain")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === false`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	log.waitFinished(t, tab, 1, 10*time.Second)
	if log.finishedCount() < 1 {
		t.Fatalf("SSE request never finished after leaving push targets")
	}
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 {
		t.Fatalf("plain page opened another stream: %v", log.opened)
	}
	tab.click("#to-home")
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	if log.count() != 2 || !strings.Contains(log.opened[1], "session=sess-2") {
		t.Fatalf("reopened stream = %v, want 2 with sess-2", log.opened)
	}
}

func TestSSEClosesWhenLastIslandRemoved(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	tab.eval(`document.querySelector('[data-island]').remove(); true`)
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`, chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	log.waitFinished(t, tab, 1, 5*time.Second)
	if log.finishedCount() != 1 || log.count() != 1 {
		t.Fatalf("opened %d finished %d, want 1 and 1", log.count(), log.finishedCount())
	}
}

func TestRPCOnlyIslandNeverDemandsSSE(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/rpc")
	tab.click("#rpc")
	tab.waitJS(`document.getElementById('rpc').textContent === 'Done'`)
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 0 {
		t.Fatalf("RPC-only island opened %d SSE requests", log.count())
	}
	tab.click("#to-home")
	tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
	tab.click("#to-rpc")
	tab.waitVisible("#rpc")
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
	tab.click("#rpc")
	tab.waitJS(`document.getElementById('rpc').textContent === 'Done'`)
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 {
		t.Fatalf("RPC-only navigation reopened SSE: %d requests", log.count())
	}
}

func TestSSEFollowsMarkerChangesInPlace(t *testing.T) {
	chromedptest.Parallel(t)
	tab, log := openSSETab(t, sseDemandURL(t)+"/rpc")
	tab.waitVisible("#rpc")
	for _, marker := range []string{"data-cui-push", "data-hui-system-offline"} {
		tab.eval(fmt.Sprintf(`window.__gofastr.setAttr('[data-island]', %q, ''); true`, marker))
		tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
		tab.eval(fmt.Sprintf(`document.querySelector('[data-island]').removeAttribute(%q); true`, marker))
		tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
	}
	if log.count() != 2 {
		t.Fatalf("marker toggles opened %d streams, want 2", log.count())
	}
}

func TestPushSubscribersReconnectAcrossNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	base := sseDemandURL(t)
	for _, r := range []string{"/presence", "/banner", "/subscriber"} {
		t.Run(r, func(t *testing.T) {
			tab, log := openSSETab(t, base+r)
			tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
			tab.click("#to-plain")
			tab.waitVisible("#plain")
			tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
			tab.eval(`history.back()`)
			tab.waitVisible("#subscriber")
			tab.waitJS(`window.__gofastr.sseStatus.connected === true`)
			if log.count() != 2 || !strings.Contains(log.opened[1], "session=sess-2") {
				t.Fatalf("subscriber must reopen with sess-2: %v", log.opened)
			}
		})
	}
}

type liveStreams struct {
	mu    sync.Mutex
	js    []string
	outs  []chan string
	opens chan int
}

func (l *liveStreams) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.js)
}

func (l *liveStreams) send(i int, frame string) {
	l.mu.Lock()
	out := l.outs[i]
	l.mu.Unlock()
	out <- frame
}

func liveHookSite(t *testing.T, body string) (string, *liveStreams) {
	t.Helper()
	ls := &liveStreams{opens: make(chan int, 16)}
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			out := make(chan string, 16)
			ls.mu.Lock()
			ls.js = append(ls.js, r.URL.Query().Get("j"))
			ls.outs = append(ls.outs, out)
			i := len(ls.js) - 1
			ls.mu.Unlock()
			ls.opens <- i
			fl := startSSEStream(w)
			for {
				select {
				case f := <-out:
					if f == "" {
						return
					}
					fmt.Fprint(w, f)
					if fl != nil {
						fl.Flush()
					}
				case <-r.Context().Done():
					return
				}
			}
		}),
		htmlRoute("/", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=s1">`, body+`<span id="ready">ready</span>`)),
	)
	return base, ls
}

func waitOpen(t *testing.T, ls *liveStreams) int {
	t.Helper()
	select {
	case i := <-ls.opens:
		return i
	case <-time.After(15 * time.Second):
		t.Fatal("no stream opened")
		return -1
	}
}

const liveStub = `window.__got = []; window.__j = 'J1'; window.__es = new Map();
window.__gofastr._liveJ = (r) => (window.__rejoin = !!r, window.__j);
window.__gofastr._live = (e, es) => { if (!window.__es.has(es)) window.__es.set(es, window.__es.size); window.__got.push(window.__es.get(es) + ':' + e.type + ':' + e.lastEventId); };`

func openLiveStream(t *testing.T, withErrTrap bool) (*e2eTab, *liveStreams, int) {
	t.Helper()
	base, ls := liveHookSite(t, `<div data-island="i" data-cui-push></div>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	waitOpen(t, ls)
	prefix := ""
	if withErrTrap {
		prefix = `window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`
	}
	tab.eval(prefix + liveStub + `window.__gofastr.sseRejoin()`)
	a := waitOpen(t, ls)
	ls.send(a, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1'`, chromedp.WithPollingTimeout(15*time.Second))
	return tab, ls, a
}

func TestLiveGetsFramesWithTheirStream(t *testing.T) {
	chromedptest.Parallel(t)
	base, ls := liveHookSite(t, `<div data-island="i" data-cui-push></div>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	i := waitOpen(t, ls)
	tab.eval(liveStub + `window.__gofastr.sseRejoin()`)
	k := waitOpen(t, ls)
	if ls.js[i] != "" || ls.js[k] != "J1" {
		t.Fatalf("streams joined %q then %q, want '' then J1", ls.js[i], ls.js[k])
	}
	ls.send(k, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	ls.send(k, "id: 2\nevent: island\ndata: {\"island\":\"i\",\"html\":\"x\"}\n\n")
	tab.waitJS(`document.querySelector('[data-island="i"]').textContent === 'x'`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(k, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:island:2,0:live:3'`, chromedp.WithPollingTimeout(15*time.Second))
}

func TestLiveSetChangeIsMakeBeforeBreak(t *testing.T) {
	chromedptest.Parallel(t)
	tab, ls, a := openLiveStream(t, false)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	if ls.js[b] != "J2" || !tab.evalBool(`window.__rejoin`) {
		t.Fatalf("rejoin asked for %q, want J2", ls.js[b])
	}
	ls.send(a, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2,1:live:1'`, chromedp.WithPollingTimeout(15*time.Second))
	go func() { defer func() { _ = recover() }(); ls.send(a, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n") }()
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2,1:live:1,1:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
	if ls.count() != 3 {
		t.Errorf("%d streams opened, want 3", ls.count())
	}
}

func TestLiveRejoinTakesOverWhenTheOldStreamFails(t *testing.T) {
	chromedptest.Parallel(t)
	tab, ls, a := openLiveStream(t, true)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	ls.send(a, "")
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,1:live:1' && window.__gofastr.sseStatus.connected`, chromedp.WithPollingTimeout(15*time.Second))
	time.Sleep(4 * time.Second)
	if errs := tab.evalStr(`window.__errs.join()`); errs != "" {
		t.Errorf("handoff threw: %s", errs)
	}
	if ls.count() != 3 {
		t.Errorf("%d streams opened, want 3", ls.count())
	}
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,1:live:1,1:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
}

func TestLiveChannelsArePushTargetsOnceLiveCanJoin(t *testing.T) {
	chromedptest.Parallel(t)
	base, ls := liveHookSite(t, `<div id="r" data-cui-live="d" data-cui-live-ch="a/1"></div><template id="f" data-cui-live-ch="b/2"></template>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.eval(`window.__gofastr.loadModule('sse')`)
	time.Sleep(500 * time.Millisecond)
	if ls.count() != 0 {
		t.Fatalf("%d streams opened before live could join, want 0", ls.count())
	}
	tab.eval(liveStub + `window.__gofastr._moduleScanners.sse()`)
	tab.waitJS(`!!window.__gofastr.sseStatus?.connected`, chromedp.WithPollingTimeout(15*time.Second))
	tab.eval(`document.getElementById('r').remove()`)
	time.Sleep(300 * time.Millisecond)
	if !tab.evalBool(`window.__gofastr.sseStatus.connected`) {
		t.Fatal("stream closed while feed still followed a channel")
	}
	tab.eval(`document.getElementById('f').remove()`)
	tab.waitJS(`!window.__gofastr.sseStatus.connected`, chromedp.WithPollingTimeout(15*time.Second))
	if ls.count() != 1 {
		t.Errorf("%d stream connections, want 1", ls.count())
	}
}

func TestLiveFailedRejoinTriesTheRejoinAgain(t *testing.T) {
	chromedptest.Parallel(t)
	tab, ls, _ := openLiveStream(t, true)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	ls.send(b, "")
	c := waitOpen(t, ls)
	if ls.js[c] != "J2" {
		t.Fatalf("retry asked to join %q, want J2", ls.js[c])
	}
	if errs := tab.evalStr(`window.__errs.join()`); errs != "" {
		t.Errorf("retry threw: %s", errs)
	}
}
