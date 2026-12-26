package main

import (
	"cmp"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// request is one answered request: when, how long, and which kind of thing it
// asked for. It holds nothing about the visitor or the address.
type request struct {
	At   time.Time
	Took time.Duration
	Kind string
}

const (
	latencyWindow = 10 * time.Minute
	latencyKept   = 4096
	latencyRows   = 8
)

// requestLog keeps the last requests this process answered.
type requestLog struct {
	mu   sync.Mutex
	ring []request
	next int
}

var siteRequests requestLog

func (l *requestLog) add(r request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ring) < latencyKept {
		l.ring = append(l.ring, r)
		return
	}
	l.ring[l.next] = r
	l.next = (l.next + 1) % latencyKept
}

func (l *requestLog) between(from, to time.Time) []request {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []request
	for _, r := range l.ring {
		if !r.At.Before(from) && !r.At.After(to) {
			out = append(out, r)
		}
	}
	return out
}

// middleware times every request but event streams, which stay open.
func (l *requestLog) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		defer func() {
			if answer := w.Header().Get("Content-Type"); !strings.HasPrefix(answer, "text/event-stream") {
				l.add(request{At: start, Took: time.Since(start), Kind: requestKind(r.URL.Path, answer)})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// requestKind names what a path and its answer's content type are.
func requestKind(path, answer string) string {
	switch {
	case strings.HasPrefix(path, "/__site/"):
		return "Part of a page"
	case strings.HasPrefix(path, "/__gofastr/"):
		return "Script or style"
	case strings.HasPrefix(answer, "text/html"):
		return "Page"
	}
	return "Other"
}

// latencyArea is what the reader boxed, in times and milliseconds, so it holds
// while the chart moves on. The zero area is none.
type latencyArea struct {
	From, To         time.Time
	Fastest, Slowest float64
}

func (a latencyArea) query() string {
	if a.From.IsZero() {
		return ""
	}
	return "?" + url.Values{
		"from": {strconv.FormatInt(a.From.UnixMilli(), 10)}, "to": {strconv.FormatInt(a.To.UnixMilli(), 10)},
		"fastest": {strconv.FormatFloat(a.Fastest, 'g', -1, 64)}, "slowest": {strconv.FormatFloat(a.Slowest, 'g', -1, 64)},
	}.Encode()
}

func readLatencyArea(q url.Values) (latencyArea, bool) {
	if !q.Has("from") {
		return latencyArea{}, true
	}
	from, err1 := strconv.ParseInt(q.Get("from"), 10, 64)
	to, err2 := strconv.ParseInt(q.Get("to"), 10, 64)
	fastest, err3 := strconv.ParseFloat(q.Get("fastest"), 64)
	slowest, err4 := strconv.ParseFloat(q.Get("slowest"), 64)
	area := latencyArea{time.UnixMilli(from), time.UnixMilli(to), fastest, slowest}
	return area, err1 == nil && err2 == nil && err3 == nil && err4 == nil && area.onChart()
}

// onChart reports whether the area ends after it starts, both ways, and its
// durations have a logarithm.
func (a latencyArea) onChart() bool {
	return a.Fastest > 0 && a.Fastest <= a.Slowest && a.Slowest < math.MaxFloat64 && !a.To.Before(a.From)
}

func (a latencyArea) holds(r request) bool {
	ms, at := charted(r), r.At.UnixMilli()
	return at >= a.From.UnixMilli() && at <= a.To.UnixMilli() && ms >= a.Fastest && ms <= a.Slowest
}

const latencyWidth, latencyHeight = 720, 300

// latencyScales place a request: its age across, and its time up, a line for
// each power of ten.
func latencyScales(now time.Time) (across, up canvas.Scale) {
	return canvas.Scale{Min: float64(now.Add(-latencyWindow).UnixMilli()), Max: float64(now.UnixMilli()), From: 0, To: latencyWidth},
		canvas.Scale{Min: -2, Max: 3.5, From: latencyHeight - 28, To: 0}
}

func milliseconds(r request) float64 {
	return max(float64(r.Took)/float64(time.Millisecond), 0.01)
}

// charted is where a request goes on the chart: one that took longer than the
// chart is high goes at its top.
func charted(r request) float64 { return min(milliseconds(r), 2500) }

func drawLatency(requests []request, now time.Time) func(*canvas.Context) {
	across, up := latencyScales(now)
	xs, ys := make([]float64, len(requests)), make([]float64, len(requests))
	for i, r := range requests {
		xs[i], ys[i] = across.At(float64(r.At.UnixMilli())), up.At(math.Log10(charted(r)))
	}
	return func(c *canvas.Context) {
		c.SetFillStyle(canvas.Border)
		for i, name := range []string{"0.1 ms", "1 ms", "10 ms", "100 ms", "1 s"} {
			y := math.Round(up.At(float64(i - 1)))
			c.FillRect(0, y, c.Width(), 1)
			c.Label(name, 0, y, canvas.AlignLeft, canvas.BottomBaseline)
		}
		c.SetFillStyle(canvas.Accent.Alpha(0.55))
		c.FillCircles(xs, ys, 4)
		c.Label("10 minutes ago", 0, c.Height()-24, canvas.AlignLeft, canvas.TopBaseline)
		c.Label("now", c.Width(), c.Height()-24, canvas.AlignRight, canvas.TopBaseline)
	}
}

// latencyChart is the chart and the requests in the box. It is all a poll
// replaces.
func latencyChart(area latencyArea, now time.Time) render.HTML {
	requests := siteRequests.between(now.Add(-latencyWindow), now)
	across, up := latencyScales(now)
	sel := &canvas.Select{
		Label:  "Choose the requests to list",
		Action: interactive.Get("/__site/canvas/latency/select?now=" + strconv.FormatInt(now.UnixMilli(), 10)).OnSuccess(interactive.SetSignal("canvas-latency")),
	}
	var chosen []request
	if !area.From.IsZero() {
		x0, x1 := across.At(float64(area.From.UnixMilli())), across.At(float64(area.To.UnixMilli()))
		y0, y1 := up.At(math.Log10(area.Slowest)), up.At(math.Log10(area.Fastest))
		sel.Area = canvas.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
		for _, r := range requests {
			if area.holds(r) {
				chosen = append(chosen, r)
			}
		}
	}
	return ui.Stack(ui.StackConfig{},
		canvas.Render(canvas.Config{
			ID: "latency", Width: latencyWidth, Height: latencyHeight,
			Label:       "How long each request of the last 10 minutes took",
			DescribedBy: "latency-summary",
			Select:      sel,
			Draw:        drawLatency(requests, now),
		}),
		html.Paragraph(html.TextConfig{ID: "latency-summary"}, ui.Muted(render.Text(latencySummary(requests)))),
		latencyTable(area, chosen),
	)
}

func latencySummary(requests []request) string {
	if len(requests) == 0 {
		return "No requests in the last 10 minutes."
	}
	took := make([]float64, len(requests))
	for i, r := range requests {
		took[i] = milliseconds(r)
	}
	slices.Sort(took)
	which := strconv.Itoa(len(took)) + " requests in the last 10 minutes."
	if len(took) == latencyKept {
		which = "The last " + strconv.Itoa(latencyKept) + " requests."
	}
	return which + " Half took under " + inMilliseconds(took[len(took)/2]) +
		"; the slowest took " + inMilliseconds(took[len(took)-1]) + "."
}

func inMilliseconds(ms float64) string {
	digits := 0
	if ms < 10 {
		digits = 2
	}
	return strconv.FormatFloat(ms, 'f', digits, 64) + " ms"
}

func latencyTable(area latencyArea, chosen []request) render.HTML {
	if area.From.IsZero() {
		return html.Paragraph(html.TextConfig{}, render.Text("Drag a box over the dots. The server lists the requests inside it."))
	}
	sort.Slice(chosen, func(i, j int) bool {
		return (func(a, b request) int { return cmp.Compare(b.Took, a.Took) })(chosen[i], chosen[j]) < 0
	})
	rows := make([]ui.Row, 0, latencyRows)
	for _, r := range chosen[:min(len(chosen), latencyRows)] {
		rows = append(rows, ui.Row{Cells: map[string]render.HTML{
			"at": render.Text(r.At.UTC().Format("15:04:05")), "kind": render.Text(r.Kind), "took": render.Text(inMilliseconds(milliseconds(r))),
		}})
	}
	summary := strconv.Itoa(len(chosen)) + " in the box"
	if len(chosen) > latencyRows {
		summary += ", the slowest " + strconv.Itoa(latencyRows) + " shown"
	}
	return ui.DataTableRows(ui.DataTableConfig{
		ID: "latency-rows", Caption: "Requests in the box", Summary: summary, Flush: true,
		Empty: ui.EmptyStateConfig{Title: "No requests in the box", Compact: true},
	}, []ui.Column{{Key: "at", Header: "Time (UTC)", RowHeader: true}, {Key: "kind", Header: "Asked for"}, {Key: "took", Header: "Took", Align: "end"}}, rows)
}

// clearLatency is the button that takes the box away. It stands outside the
// region it replaces, so it keeps the keyboard focus.
func clearLatency() render.HTML {
	return ui.Cluster(ui.ClusterConfig{}, ui.Button(ui.ButtonConfig{
		Label: "Clear the box", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall,
		ExtraAttrs: interactive.Get("/__site/canvas/latency/select").OnSuccess(interactive.SetSignal("canvas-latency")).Attrs(),
	}))
}

// latencyRegion polls for the chart. The box travels in the address it polls,
// so the server keeps nothing about the reader.
func latencyRegion(area latencyArea) render.HTML {
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{
		"data-cui-poll": "5s", "data-cui-poll-src": "/__site/canvas/latency" + area.query(),
	}}, latencyChart(area, time.Now()))
}

func serveLatency(w http.ResponseWriter, r *http.Request) {
	area, ok := readLatencyArea(r.URL.Query())
	if !ok {
		http.Error(w, "bad area", http.StatusBadRequest)
		return
	}
	writeFragment(w, latencyChart(area, time.Now()))
}

// serveLatencySelect turns the box from pixels of the drawing made at "now"
// into times. With no box, or an empty one, it clears the last.
func serveLatencySelect(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("now") {
		writeFragment(w, latencyRegion(latencyArea{}))
		return
	}
	now, err := strconv.ParseInt(r.URL.Query().Get("now"), 10, 64)
	box, boxErr := canvas.SelectedArea(r)
	if err != nil || boxErr != nil {
		http.Error(w, "bad area", http.StatusBadRequest)
		return
	}
	if box == (canvas.Rect{}) {
		writeFragment(w, latencyRegion(latencyArea{}))
		return
	}
	across, up := latencyScales(time.UnixMilli(now))
	area := latencyArea{
		From: time.UnixMilli(int64(across.Value(box.X))), To: time.UnixMilli(int64(across.Value(box.X + box.W))),
		Fastest: math.Pow(10, up.Value(box.Y+box.H)), Slowest: math.Pow(10, up.Value(box.Y)),
	}
	if !area.onChart() {
		http.Error(w, "bad area", http.StatusBadRequest)
		return
	}
	writeFragment(w, latencyRegion(area))
}

func writeFragment(w http.ResponseWriter, h render.HTML) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(h))
}
