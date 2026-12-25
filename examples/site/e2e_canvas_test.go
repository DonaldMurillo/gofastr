package main

import (
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestE2E_CanvasDemo(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	const firstLink = `[...document.querySelectorAll('#docs-pages a')].sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)[0].getAttribute('href')`
	var longest string
	if err := chromedp.Do(ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/canvas"),
		pageReady(),
		waitFor(`!!window.__gofastr._moduleScanners['canvas-select'] && document.querySelectorAll('#docs-pages [data-fui-canvas-box][style]').length === 24`),
		chromedptest.EvalInto(firstLink, &longest),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc="/__site/canvas/pages?order=name"]`)),
		waitFor(firstLink+` !== '`+longestDocs()[0].Href+`'`),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc="/__site/canvas/points"]`)),
		waitFor(`!!document.querySelector('#points canvas')?.style.width`),
		chromedp.Focus(chromedp.CSS("#latency-select")),
		chromedp.KeyEvent(kb.ArrowUp),
		chromedp.KeyEvent(kb.Enter),
		waitFor(`!!document.querySelector('#latency-rows') && document.activeElement.id === 'latency-select'`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('#latency-rows') && document.activeElement.id === 'latency-select'`),
		chromedp.KeyEvent(kb.ArrowUp),
		chromedp.KeyEvent(kb.Enter),
		waitFor(`!!document.querySelector('#latency-rows')`),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc="/__site/canvas/latency/select"]`)),
		waitFor(`!document.querySelector('#latency-rows') && document.activeElement.textContent === 'Clear the box'`),
		// A box that was not sent goes too.
		chromedp.Focus(chromedp.CSS("#latency-select")),
		chromedp.KeyEvent(kb.ArrowUp),
		waitFor(`!document.querySelector('#latency-select > span').hidden`),
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc="/__site/canvas/latency/select"]`)),
		waitFor(`document.querySelector('#latency-select > span').hidden`),
	); err != nil {
		t.Fatal(err)
	}
	if want := longestDocs()[0].Href; longest != want {
		t.Errorf("the top bar links to %s, want %s", longest, want)
	}
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console: %s", strings.Join(errs, "\n"))
	}
}

// A box in the drawing of one moment still marks the same requests when the
// chart has moved on.
func TestCanvasDemoListsWhatIsInTheBox(t *testing.T) {
	t.Parallel()
	now := time.Now()
	inside := request{At: now.Add(-5 * time.Minute), Took: 100 * time.Millisecond, Kind: "In the box"}
	siteRequests.add(inside)
	siteRequests.add(request{At: now.Add(-5 * time.Minute), Took: time.Microsecond, Kind: "Below the box"})
	siteRequests.add(request{At: now.Add(-9 * time.Minute), Took: 100 * time.Millisecond, Kind: "Before the box"})
	page := get(t, http.HandlerFunc(serveLatencySelect), "/?now="+strconv.FormatInt(now.UnixMilli(), 10)+"&x0=300&y0=30&x1=420&y1=200", http.StatusOK)
	if !strings.Contains(page, "In the box") || strings.Contains(page, "Below the box") || strings.Contains(page, "Before the box") {
		t.Errorf("the table holds the wrong requests: %s", page)
	}
	area := latencyArea{From: now.Add(-6 * time.Minute), To: now.Add(-4 * time.Minute), Fastest: 50, Slowest: 200}
	if later := string(latencyChart(area, now.Add(3*time.Minute))); !strings.Contains(later, "In the box") {
		t.Errorf("three minutes later the box lost its request: %s", later)
	}
	// The box moves left with its requests and off the chart.
	for minutes, left := range map[time.Duration]string{0: "288", 5: "0", 20: ""} {
		want := `name="x0" type="hidden" value="` + left + `"`
		if chart := string(latencyChart(area, now.Add(minutes*time.Minute))); !strings.Contains(chart, want) {
			t.Errorf("%d minutes later the chart has no %s", minutes, want)
		}
	}
	for _, query := range []string{"?now=x&x0=1&y0=1&x1=2&y1=2", "?now=1", "?now=1&x0=NaN&y0=1&x1=2&y1=2", "?now=1&x0=0&y0=-1e9&x1=2&y1=2", "?now=1&x0=0&y0=0&x1=2&y1=1e9"} {
		get(t, http.HandlerFunc(serveLatencySelect), "/"+query, http.StatusBadRequest)
	}
	for _, query := range []string{"?from=1", "?from=1&to=2&fastest=0&slowest=1", "?from=1&to=2&fastest=1&slowest=0", "?from=1&to=2&fastest=3&slowest=2", "?from=2&to=1&fastest=1&slowest=2", "?from=1&to=2&fastest=1&slowest=Inf", "?from=1&to=2&fastest=NaN&slowest=1"} {
		get(t, http.HandlerFunc(serveLatency), "/"+query, http.StatusBadRequest)
	}
}

func TestCanvasDemoClearsTheBox(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"", "?now=1&x0=&y0=&x1=&y1="} {
		if page := get(t, http.HandlerFunc(serveLatencySelect), "/"+query, http.StatusOK); !strings.Contains(page, "Drag a box") || strings.Contains(page, "from=") {
			t.Errorf("%q leaves a box: %s", query, page)
		}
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
	answer("/docs", "text/html; charset=utf-8")
	answer("/mcp", "text/event-stream")
	answer("/__gofastr/sse", "text/event-stream")
	answer("/__gofastr/runtime.js", "text/javascript")
	answer("/__site/canvas/pages", "text/html")
	answer("/robots.txt", "text/plain")
	answer("/broken", "")
	var kinds []string
	now := time.Now()
	for _, r := range log.between(now.Add(-time.Minute), now) {
		kinds = append(kinds, r.Kind)
	}
	if want := []string{"Page", "Script or style", "Part of a page", "Other", "Other"}; !slices.Equal(kinds, want) {
		t.Errorf("the log has %q, want %q", kinds, want)
	}
	old := now.Add(-time.Hour)
	for range latencyKept {
		log.add(request{At: old})
	}
	if left := len(log.between(now.Add(-time.Minute), now)); left != 0 {
		t.Errorf("%d of the first requests are left after %d more", left, latencyKept)
	}
	log.add(request{At: now})
	if all := log.between(old, now); len(all) != latencyKept || len(log.between(now.Add(-time.Minute), now)) != 1 {
		t.Errorf("the log holds %d requests, want the last %d", len(all), latencyKept)
	}
}

func TestCanvasDemoSaysWhatItCounted(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "No requests in the last 10 minutes.", 2: "2 requests in the last 10 minutes. ", latencyKept: "The last 4096 requests. "} {
		if got := latencySummary(make([]request, n)); !strings.HasPrefix(got, want) {
			t.Errorf("%d requests: %q, want %q", n, got, want)
		}
	}
	rows := make([]request, 20)
	for i := range rows {
		rows[i].Took = time.Duration(i) * time.Second
	}
	table := string(latencyTable(latencyArea{From: time.Now()}, rows))
	if first, next := strings.Index(table, "19000 ms"), strings.Index(table, "18000 ms"); first < 0 || next < first || strings.Contains(table, "11000 ms") {
		t.Errorf("the table does not start with the slowest eight: %s", table)
	}
}

func TestCanvasDemoRoutes(t *testing.T) {
	t.Parallel()
	r := router.New()
	mountCanvasDemo(r)
	for path, want := range map[string]string{
		"/__site/canvas/latency":        "requests in the last 10 minutes",
		"/__site/canvas/latency/select": "Drag a box",
		"/__site/canvas/pages":          `id="docs-pages"`,
		"/__site/canvas/pages.png":      "\x89PNG",
		"/__site/canvas/points":         `id="points"`,
	} {
		if body := get(t, r, path, http.StatusOK); !strings.Contains(body, want) {
			t.Errorf("%s has no %q: %.200s", path, want, body)
		}
	}
}

func TestCanvasDemoIsNotCached(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]http.HandlerFunc{"chart": serveLatency, "box": serveLatencySelect, "pages": serveDocsRegion} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control is %q", name, got)
		}
	}
}

func TestCanvasDemoKeepsSlowRequestsOnTheChart(t *testing.T) {
	t.Parallel()
	now := time.Now()
	slow := request{At: now.Add(-time.Minute), Took: time.Minute}
	draw := drawLatency([]request{slow, {At: now, Took: 1}}, now)
	for _, call := range canvas.Record(canvas.Config{Width: latencyWidth, Height: latencyHeight, Label: "x", Draw: draw}) {
		if call.Name != "fillCircles" {
			continue
		}
		if ys := call.Args[1].([]float64); ys[0] < 4 || ys[1] > latencyHeight-28 {
			t.Errorf("the dots are at %v", ys)
		}
	}
	_, up := latencyScales(now)
	if box := (latencyArea{From: now.Add(-2 * time.Minute), To: now, Fastest: 1000, Slowest: math.Pow(10, up.Value(0))}); !box.holds(slow) {
		t.Error("a box to the top of the chart leaves out the slowest request")
	}
}

// The chart and the poll's address place a request by the millisecond and by
// its exact time, so a box keeps what it was drawn around.
func TestCanvasDemoKeepsRequestsOnTheEdge(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_700_000_000_000)
	edge := request{At: now.Add(500 * time.Microsecond), Took: 30_056_692 * time.Nanosecond}
	box := latencyArea{From: now.Add(-time.Minute), To: now, Fastest: 30.0566916864, Slowest: 100}
	if !box.holds(edge) {
		t.Error("a box to the right edge leaves out a request drawn there")
	}
	sent, err := url.ParseQuery(strings.TrimPrefix(box.query(), "?"))
	if err != nil {
		t.Fatal(err)
	}
	if again, ok := readLatencyArea(sent); !ok || !again.holds(edge) {
		t.Errorf("the next poll asks for %v and leaves out the request", sent)
	}
}

func TestCanvasDemoPNG(t *testing.T) {
	t.Parallel()
	r := router.New()
	mountCanvasDemo(r)
	links := regexp.MustCompile(`href="([^"]+\.png)"`).FindAllStringSubmatch(string(docsControls()), -1)
	if len(links) != 2 || links[0][1] == links[1][1] {
		t.Fatalf("the page links to %v, want a light and a dark picture", links)
	}
	files, exported := docsPictures(), slices.Contains(newTestApp(t).Batteries.Names(), "site-canvas-pictures")
	for _, link := range links {
		body := get(t, r, link[1], http.StatusOK)
		if img, err := png.Decode(strings.NewReader(body)); err != nil {
			t.Errorf("%s: %v", link[1], err)
		} else if size := img.Bounds().Size(); size.X != 1040 || size.Y != 896 {
			t.Errorf("%s: the picture is %v", link[1], size)
		}
		if !exported || string(files[link[1]]) != body {
			t.Errorf("%s is not in the static export", link[1])
		}
	}
}

func get(t *testing.T, h http.Handler, target string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != status {
		t.Errorf("GET %s: %d, want %d: %s", target, w.Code, status, w.Body)
	}
	return w.Body.String()
}
