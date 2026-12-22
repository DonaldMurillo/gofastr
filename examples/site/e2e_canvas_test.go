package main

import (
	"bytes"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestE2E_CanvasDemo(t *testing.T) {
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
		chromedp.Click(chromedp.CSS(`button[data-cui-rpc="/__site/canvas/latency/select"]`)),
		waitFor(`!document.querySelector('#latency-rows')`),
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
	for _, query := range []string{"?now=x&x0=1&y0=1&x1=2&y1=2", "?now=1", "?now=1&x0=NaN&y0=1&x1=2&y1=2", "?now=1&x0=0&y0=-1e9&x1=2&y1=2", "?now=1&x0=0&y0=0&x1=2&y1=1e9"} {
		get(t, http.HandlerFunc(serveLatencySelect), "/"+query, http.StatusBadRequest)
	}
	for _, query := range []string{"?from=1", "?from=1&to=2&fastest=0&slowest=1", "?from=1&to=2&fastest=1&slowest=Inf", "?from=1&to=2&fastest=NaN&slowest=1"} {
		get(t, http.HandlerFunc(serveLatency), "/"+query, http.StatusBadRequest)
	}
}

func TestCanvasDemoKeepsSlowRequestsOnTheChart(t *testing.T) {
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

func TestCanvasDemoPNG(t *testing.T) {
	for _, query := range []string{"", "?order=name", "?scheme=dark", "?order=name&scheme=dark"} {
		img, err := png.Decode(bytes.NewReader([]byte(get(t, http.HandlerFunc(serveDocsPNG), "/"+query, http.StatusOK))))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if size := img.Bounds().Size(); size.X != 1040 || size.Y != 896 {
			t.Errorf("%s: the picture is %v", query, size)
		}
	}
	get(t, http.HandlerFunc(serveDocsPNG), "/?order=size", http.StatusNotFound)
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
