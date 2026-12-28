package main

import (
	"context"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// ── Live dashboard ───────────────────────────────────────────────────────

func countIslandSwaps(ids ...string) chromedp.Action[chromedp.Void] {
	js := `window.__ldSwaps={};`
	for _, id := range ids {
		q := strconv.Quote(id)
		js += `window.__ldSwaps[` + q + `]=0;new MutationObserver(()=>window.__ldSwaps[` + q + `]++).observe(document.querySelector('[data-island=` + q + `]'),{childList:true});`
	}
	return evalVoid(js + `true`)
}

func waitIslandSwaps(n int) chromedp.Action[chromedp.Void] {
	return waitFor(`!!window.__ldSwaps&&Object.values(window.__ldSwaps).every(c=>c>=` + strconv.Itoa(n) + `)`)
}

func liveDashConnected() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(waitMod("sse"), waitFor(`window.__gofastr?.sseStatus?.connected === true`))
}

func TestE2E_LiveDashboard_NoConsoleErrors(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	mustDo(t, ctx, chromedptest.Send(runtime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/live-dashboard"), pageReady(), liveDashConnected(),
		countIslandSwaps(liveDashStatsID), waitIslandSwaps(2))
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("live-dashboard console/CSP errors: %v", errs)
	}
}

func TestE2E_LiveDashboard_IslandUpdatesViaSSE(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", liveDashConnected())
	initial := evalStr(t, ctx, `window.__ldInitial=document.querySelector('[data-island="`+liveDashStatsID+`"]').innerHTML`)
	mustDo(t, ctx, waitFor(`document.querySelector('[data-island="`+liveDashStatsID+`"]').innerHTML!==window.__ldInitial`))
	later := evalStr(t, ctx, `document.querySelector('[data-island="`+liveDashStatsID+`"]').innerHTML`)
	if initial == "" || later == "" || initial == later || !strings.Contains(initial, "Throughput") || !strings.Contains(later, "Throughput") {
		t.Fatalf("stats island did not update cleanly: initial=%q later=%q", initial, later)
	}
}

func TestE2E_LiveDashboard_FeedIslandRenders(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard")
	html := evalStr(t, ctx, `document.querySelector('[data-island="`+liveDashFeedID+`"]').innerHTML`)
	role := evalStr(t, ctx, `document.querySelector('[data-island="`+liveDashFeedID+`"]').getAttribute('role') || ''`)
	if !strings.Contains(html, "ui-timeline") || role != "status" {
		t.Fatalf("feed island: role=%q html=%q", role, firstN(html, 200))
	}
}

func TestE2E_LiveDashboard_ComputedStatusPill(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", waitFor(`typeof window.__gofastr?._reducers?.['dash.status'] === 'function'`))
	for open := 0; open <= 3; open++ {
		if got, want := evalStr(t, ctx, `window.__gofastr._reducers['dash.status']({'dash.incidentsOpen': `+strconv.Itoa(open)+`})`), dashStatusLabel(open, 0); got != want {
			t.Errorf("dash.status(%d) = %q, want %q", open, got, want)
		}
	}
}

func TestE2E_LiveDashboard_StatusPillFollowsTheSignal(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const labelSel = `[data-cui-comp="ui-status-pill"] > [data-cui-signal="dash.status"]`
	want := dashStatusLabel(1, 0)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", waitFor(`typeof window.__gofastr?._reducers?.['dash.status'] === 'function'`))
	if before := evalStr(t, ctx, `document.querySelector('`+labelSel+`').textContent`); before != dashStatusLabel(0, 0) {
		t.Errorf("before = %q, want %q", before, dashStatusLabel(0, 0))
	}
	mustDo(t, ctx, clickCSS(`button[data-cui-signal-inc="dash.incidentsOpen:1"]`),
		waitFor(`document.querySelector('`+labelSel+`')?.textContent === `+strconv.Quote(want)))
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-status-pill"]').getAttribute('aria-live')`) != "polite" ||
		evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-status-pill"]').getAttribute('aria-atomic')`) != "true" {
		t.Error("status pill lost aria-live=polite / aria-atomic=true")
	}
}

func TestE2E_LiveDashboard_RegionHeadingsSurviveSSEPush(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", liveDashConnected(), countIslandSwaps(liveDashFeedID, liveDashJobsID), waitIslandSwaps(1))
	heading := func(id string) string {
		return evalStr(t, ctx, `(() => { const el = document.querySelector('[data-island="`+id+`"]'), w = el?.closest('[data-cui-comp="ui-card"]'), h = w?.querySelector('h2'); return h && !el.contains(h) ? h.textContent.trim() : ''; })()`)
	}
	if heading(liveDashFeedID) != "Activity feed" || heading(liveDashJobsID) != "Jobs" {
		t.Errorf("headings after SSE: feed=%q jobs=%q", heading(liveDashFeedID), heading(liveDashJobsID))
	}
}

func TestE2E_LiveDashboard_AcknowledgeButtonBumpsCount(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const btn, cnt = `button[data-cui-signal-inc="dash.incidentsAckd:1"]`, `[data-cui-signal="dash.incidentsAckd"]`
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", waitFor(`typeof window.__gofastr?.setSignal === 'function'`))
	if got := evalStr(t, ctx, `document.querySelector('`+btn+`').getAttribute('aria-label')`); got != "Acknowledge one incident" {
		t.Errorf("aria-label = %q", got)
	}
	if before := evalStr(t, ctx, `document.querySelector('`+cnt+`').textContent`); before != "0" {
		t.Fatalf("before = %q, want 0", before)
	}
	mustDo(t, ctx, clickCSS(btn), waitFor(`document.querySelector('`+cnt+`')?.textContent === '1'`))
}

func TestE2E_LiveDashboard_ReconcileEndpointAnswersIslands(t *testing.T) {
	t.Parallel()
	skipShort(t)
	app := newTestApp(t)
	for _, island := range []string{"stats", "feed", "jobs"} {
		if rec := appServe(app, http.MethodGet, "/__site/livedash/refresh?island="+island); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("refresh %s: %d len=%d", island, rec.Code, rec.Body.Len())
		}
	}
	if rec := appServe(app, http.MethodGet, "/__site/livedash/refresh?island=nope"); rec.Code != http.StatusNotFound {
		t.Errorf("refresh nope: %d, want 404", rec.Code)
	}
}

func TestIncidentCountsStayLive(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/live-dashboard", waitFor(`typeof window.__gofastr?.setSignal === 'function'`))
	if !evalBool(t, ctx, `!!document.querySelector('[data-cui-signal="dash.incidentsOpen"]')`) {
		t.Fatal("open incident count has no live signal binding")
	}
	for _, s := range []struct{ btn, open, ackd string }{
		{"dash.incidentsOpen:1", "1", "0"}, {"dash.incidentsOpen:1", "2", "0"}, {"dash.incidentsOpen:-1", "1", "0"}, {"dash.incidentsAckd:1", "1", "1"},
	} {
		mustDo(t, ctx, clickCSS(`button[data-cui-signal-inc="`+s.btn+`"]`),
			waitFor(`document.querySelector('[data-cui-signal="dash.incidentsOpen"]').textContent === '`+s.open+`' && document.querySelector('[data-cui-signal="dash.incidentsAckd"]').textContent === '`+s.ackd+`'`))
	}
}

// ── Canvas demo ──────────────────────────────────────────────────────────

func TestE2E_CanvasDemo(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	const firstLink = `[...document.querySelectorAll('#docs-pages a')].sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)[0].getAttribute('href')`
	mustDo(t, ctx, chromedptest.Send(runtime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/canvas"), pageReady(),
		waitFor(`!!window.__gofastr._moduleScanners['canvas-select'] && document.querySelectorAll('#docs-pages [data-fui-canvas-box][style]').length === 24`))
	if longest, want := evalStr(t, ctx, firstLink), longestDocs()[0].Href; longest != want {
		t.Errorf("top bar links to %s, want %s", longest, want)
	}
	mustDo(t, ctx,
		clickCSS(`button[data-cui-rpc="/__site/canvas/pages?order=name"]`), waitFor(firstLink+` !== '`+longestDocs()[0].Href+`'`),
		clickCSS(`button[data-cui-rpc="/__site/canvas/points"]`), waitFor(`!!document.querySelector('#points canvas')?.style.width`),
		focusCSS("#latency-select"), chromedp.KeyEvent(kb.ArrowUp), chromedp.KeyEvent(kb.Enter),
		waitFor(`!!document.querySelector('#latency-rows') && document.activeElement.id === 'latency-select'`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('#latency-rows') && document.activeElement.id === 'latency-select'`),
		chromedp.KeyEvent(kb.ArrowUp), chromedp.KeyEvent(kb.Enter), waitFor(`!!document.querySelector('#latency-rows')`),
		clickCSS(`button[data-cui-rpc="/__site/canvas/latency/select"]`), waitFor(`!document.querySelector('#latency-rows') && document.activeElement.textContent === 'Clear the box'`),
		focusCSS("#latency-select"), chromedp.KeyEvent(kb.ArrowUp), waitFor(`!document.querySelector('#latency-select > span').hidden`),
		clickCSS(`button[data-cui-rpc="/__site/canvas/latency/select"]`), waitFor(`document.querySelector('#latency-select > span').hidden`),
	)
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console: %v", errs)
	}
}

func getStatus(t *testing.T, h http.Handler, target string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != status {
		t.Errorf("GET %s: %d, want %d: %s", target, w.Code, status, w.Body)
	}
	return w.Body.String()
}

func TestCanvasDemoListsWhatIsInTheBox(t *testing.T) {
	t.Parallel()
	now := time.Now()
	siteRequests.add(request{At: now.Add(-5 * time.Minute), Took: 100 * time.Millisecond, Kind: "In the box"})
	siteRequests.add(request{At: now.Add(-5 * time.Minute), Took: time.Microsecond, Kind: "Below the box"})
	siteRequests.add(request{At: now.Add(-9 * time.Minute), Took: 100 * time.Millisecond, Kind: "Before the box"})
	page := getStatus(t, http.HandlerFunc(serveLatencySelect), "/?now="+strconv.FormatInt(now.UnixMilli(), 10)+"&x0=300&y0=30&x1=420&y1=200", http.StatusOK)
	mustContain(t, "in box", page, "In the box")
	mustNotContain(t, "in box", page, "Below the box", "Before the box")
	area := latencyArea{From: now.Add(-6 * time.Minute), To: now.Add(-4 * time.Minute), Fastest: 50, Slowest: 200}
	mustContain(t, "3m later", string(latencyChart(area, now.Add(3*time.Minute))), "In the box")
	for mins, left := range map[time.Duration]string{0: "288", 5: "0", 20: ""} {
		mustContain(t, "moved box", string(latencyChart(area, now.Add(mins*time.Minute))), `name="x0" type="hidden" value="`+left+`"`)
	}
	for _, q := range []string{"?now=x&x0=1&y0=1&x1=2&y1=2", "?now=1", "?now=1&x0=NaN&y0=1&x1=2&y1=2", "?now=1&x0=0&y0=-1e9&x1=2&y1=2", "?now=1&x0=0&y0=0&x1=2&y1=1e9"} {
		getStatus(t, http.HandlerFunc(serveLatencySelect), "/"+q, http.StatusBadRequest)
	}
	for _, q := range []string{"?from=1", "?from=1&to=2&fastest=0&slowest=1", "?from=1&to=2&fastest=1&slowest=0", "?from=1&to=2&fastest=3&slowest=2", "?from=2&to=1&fastest=1&slowest=2", "?from=1&to=2&fastest=1&slowest=Inf", "?from=1&to=2&fastest=NaN&slowest=1"} {
		getStatus(t, http.HandlerFunc(serveLatency), "/"+q, http.StatusBadRequest)
	}
}

func TestCanvasDemoClearsTheBox(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"", "?now=1&x0=&y0=&x1=&y1="} {
		page := getStatus(t, http.HandlerFunc(serveLatencySelect), "/"+q, http.StatusOK)
		mustContain(t, q, page, "Drag a box")
		mustNotContain(t, q, page, "from=")
	}
}

func TestCanvasDemoLogsRequests(t *testing.T) {
	t.Parallel()
	var log requestLog
	answer := func(path, mime string) {
		h := log.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if mime == "" {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Content-Type", mime)
		}))
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	for _, p := range [][2]string{{"/docs", "text/html; charset=utf-8"}, {"/mcp", "text/event-stream"}, {"/__gofastr/sse", "text/event-stream"}, {"/__gofastr/runtime.js", "text/javascript"}, {"/__site/canvas/pages", "text/html"}, {"/robots.txt", "text/plain"}, {"/broken", ""}} {
		answer(p[0], p[1])
	}
	var kinds []string
	now := time.Now()
	for _, r := range log.between(now.Add(-time.Minute), now) {
		kinds = append(kinds, r.Kind)
	}
	if want := []string{"Page", "Script or style", "Part of a page", "Other", "Other"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds = %q, want %q", kinds, want)
	}
	old := now.Add(-time.Hour)
	for range latencyKept {
		log.add(request{At: old})
	}
	if len(log.between(now.Add(-time.Minute), now)) != 0 {
		t.Error("old requests did not evict earlier entries")
	}
	log.add(request{At: now})
	if len(log.between(old, now)) != latencyKept || len(log.between(now.Add(-time.Minute), now)) != 1 {
		t.Error("ring cap mismatch")
	}
}

func TestCanvasDemoSaysWhatItCounted(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "No requests in the last 10 minutes.", 2: "2 requests in the last 10 minutes. ", latencyKept: "The last 4096 requests. "} {
		if got := latencySummary(make([]request, n)); !strings.HasPrefix(got, want) {
			t.Errorf("%d: %q", n, got)
		}
	}
	rows := make([]request, 20)
	for i := range rows {
		rows[i].Took = time.Duration(i) * time.Second
	}
	table := string(latencyTable(latencyArea{From: time.Now()}, rows))
	if f, n := strings.Index(table, "19000 ms"), strings.Index(table, "18000 ms"); f < 0 || n < f || strings.Contains(table, "11000 ms") {
		t.Errorf("table not slowest 8: %s", table)
	}
}

func TestCanvasDemoRoutes(t *testing.T) {
	r := router.New()
	mountCanvasDemo(r)
	for path, want := range map[string]string{
		"/__site/canvas/latency": "requests in the last 10 minutes", "/__site/canvas/latency/select": "Drag a box",
		"/__site/canvas/pages": `id="docs-pages"`, "/__site/canvas/pages.png": "\x89PNG", "/__site/canvas/points": `id="points"`,
	} {
		mustContain(t, path, getStatus(t, r, path, http.StatusOK), want)
	}
}

func TestCanvasDemoIsNotCached(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]http.HandlerFunc{"chart": serveLatency, "box": serveLatencySelect, "pages": serveDocsRegion} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s Cache-Control = %q", name, w.Header().Get("Cache-Control"))
		}
	}
}

func TestCanvasDemoKeepsSlowRequestsOnTheChart(t *testing.T) {
	t.Parallel()
	now := time.Now()
	slow := request{At: now.Add(-time.Minute), Took: time.Minute}
	for _, call := range canvas.Record(canvas.Config{Width: latencyWidth, Height: latencyHeight, Label: "x", Draw: drawLatency([]request{slow, {At: now, Took: 1}}, now)}) {
		if call.Name == "fillCircles" {
			if ys := call.Args[1].([]float64); ys[0] < 4 || ys[1] > latencyHeight-28 {
				t.Errorf("dots at %v", ys)
			}
		}
	}
	_, up := latencyScales(now)
	if box := (latencyArea{From: now.Add(-2 * time.Minute), To: now, Fastest: 1000, Slowest: math.Pow(10, up.Value(0))}); !box.holds(slow) {
		t.Error("top box leaves out slow request")
	}
}

func TestCanvasDemoKeepsRequestsOnTheEdge(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_700_000_000_000)
	edge := request{At: now.Add(500 * time.Microsecond), Took: 30_056_692 * time.Nanosecond}
	box := latencyArea{From: now.Add(-time.Minute), To: now, Fastest: 30.0566916864, Slowest: 100}
	if !box.holds(edge) {
		t.Error("box leaves out edge request")
	}
	sent, err := url.ParseQuery(strings.TrimPrefix(box.query(), "?"))
	if err != nil {
		t.Fatal(err)
	}
	if again, ok := readLatencyArea(sent); !ok || !again.holds(edge) {
		t.Errorf("round-trip leaves out edge request: %v", sent)
	}
}

func TestCanvasDemoPNG(t *testing.T) {
	t.Parallel()
	r := router.New()
	mountCanvasDemo(r)
	links := regexp.MustCompile(`href="([^"]+\.png)"`).FindAllStringSubmatch(string(docsControls()), -1)
	if len(links) != 2 || links[0][1] == links[1][1] {
		t.Fatalf("links = %v", links)
	}
	files, exported := docsPictures(), slices.Contains(newTestApp(t).Batteries.Names(), "site-canvas-pictures")
	for _, link := range links {
		raw := getStatus(t, r, link[1], http.StatusOK)
		if img, err := png.Decode(strings.NewReader(raw)); err != nil || img.Bounds().Size().X != 1040 || img.Bounds().Size().Y != 896 {
			t.Errorf("%s: bad png err=%v", link[1], err)
		}
		if !exported || string(files[link[1]]) != raw {
			t.Errorf("%s not in static export", link[1])
		}
	}
}

// ── Radio ────────────────────────────────────────────────────────────────

func TestSiteRadioCtoBAndPersistenceAcrossSPA(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/", chromedp.WaitVisible(chromedp.CSS("[data-site-radio]")), waitMod("site-radio"))
	if evalBool(t, ctx, `document.querySelector('[data-site-radio]')?.getAttribute('aria-pressed') === 'true' || !!document.querySelector('link[data-cui-style="docsite-radio"]')`) {
		t.Error("initial radio state should be idle with deferred CSS")
	}
	mustDo(t, ctx,
		clickCSS("[data-site-radio]"),
		waitFor(`(() => { const p = document.querySelector('[data-site-radio-player]'); return !!(p && !p.hidden && p.getAttribute('data-mode') === 'bar'); })()`),
		waitFor(`!!document.querySelector('link[data-cui-style="docsite-radio"]') && !!document.querySelector('[data-radio-action="toggle"] svg')`),
		clickCSS(`[data-radio-action="queue"]`), waitFor(`document.querySelector('[data-site-radio-player]')?.getAttribute('data-queue') === 'open'`),
		clickCSS(`[data-radio-track="hydrate-in-place"]`),
		clickCSS(`[data-radio-action="minimize"]`), waitFor(`document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') === 'pill'`),
		evalVoid(`document.querySelector('[data-cui-scope="docsite-footer"] a[href="/philosophy"]').click()`),
		waitFor(`location.pathname === '/philosophy' && document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') === 'pill' && document.querySelector('[data-site-radio-player] .pill .title')?.textContent === 'Hydrate In Place'`),
		clickCSS(`[data-radio-action="expand"]`), waitFor(`document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') === 'bar'`),
		clickCSS(`[data-radio-action="close"]`), waitFor(`document.querySelector('[data-site-radio-player]')?.hidden === true`),
	)
}

func TestSiteRadioStaticExportIncludesTracksAndBasePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	for _, rel := range []string{"__gofastr/runtime/site-radio.js", "__gofastr/comp/docsite-radio.css", "radio/manifest.json", "radio/" + siteradio.Catalog()[0].File} {
		if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || info.Size() == 0 {
			t.Errorf("exported %s missing/empty: %v", rel, err)
		}
	}
	idx, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "index.html", string(idx), "/gofastr/radio/manifest.json")
}
