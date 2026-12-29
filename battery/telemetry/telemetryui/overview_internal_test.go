package telemetryui

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

// A share never rounds a real count to nothing, and gets a decimal
// where the decimal is the news.
func TestShareKeepsSmallCountsVisible(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		part, whole int64
		want        string
	}{
		{0, 0, "0%"}, {0, 500, "0%"}, {5, 0, "0%"},
		{3, 6509, "0.05%"},      // not "0%"
		{1, 5_000_000, "0.01%"}, // the least it says for one
		{67, 23398, "0.3%"}, {57, 2605, "2.2%"}, {99, 1000, "9.9%"},
		{1, 10, "10%"}, {3, 10, "30%"}, {10, 10, "100%"},
	} {
		if got := share(ctx, c.part, c.whole); got != c.want {
			t.Errorf("%d of %d: %q, want %q", c.part, c.whole, got, c.want)
		}
	}
}

// A percentile is shown to two digits, which is as much as the buckets
// it is read from can say, and one at the ceiling says "or more".
func TestPercentilesAreShownAsRoughAsTheyAre(t *testing.T) {
	ms := time.Millisecond
	for in, want := range map[time.Duration]time.Duration{
		0: 0, 7: 7, 99: 99, 100: 100, 104: 100, 105: 110, 995: 1000,
		683500 * time.Microsecond: 680 * ms, 59700 * time.Microsecond: 60 * ms,
		4300 * time.Microsecond: 4300 * time.Microsecond, 10 * time.Second: 10 * time.Second,
	} {
		if got := itel.RoundDuration(in); got != want {
			t.Errorf("RoundDuration(%v) = %v, want %v", in, got, want)
		}
	}
	ctx := context.Background()
	if got := within(ctx, 683500*time.Microsecond); got != "680 ms" {
		t.Errorf("within(683.5ms) = %q", got)
	}
	if got := within(ctx, itel.StatsCeiling); got != "10 s or more" {
		t.Errorf("at the ceiling: %q", got)
	}
	if got := within(ctx, itel.StatsCeiling-ms); got == "10 s or more" {
		t.Errorf("just under the ceiling reads as the ceiling: %q", got)
	}
}

// Every range's bars are whole minutes and few enough to draw.
func TestSpansFitAChart(t *testing.T) {
	for _, sp := range spans {
		if sp.span == 0 || sp.step < time.Minute || sp.step%time.Minute != 0 {
			t.Errorf("%s: span %v, step %v", sp.key, sp.span, sp.step)
		}
		if bars := sp.span / sp.step; bars < 40 || bars > 120 {
			t.Errorf("%s: %d bars", sp.key, bars)
		}
	}
	if got := pickSpan(url.Values{"window": {"all"}}); got.key != defaultWindow {
		t.Errorf("a range with no width picked %q", got.key)
	}
}

// The table lists the busiest routes and says how many it left out.
// The row that stands for many routes at once leads nowhere: there is
// no one route to list the requests of.
func TestRouteTableStopsAtItsLimit(t *testing.T) {
	s := &Screens{base: "/t"}
	var routes []itel.RouteStats
	for i := range routesShown + 10 {
		routes = append(routes, itel.RouteStats{Route: fmt.Sprintf("GET /r%03d", i), StatsCount: itel.StatsCount{N: int64(1000 - i)}})
	}
	routes[3].Route = itel.OtherRoute
	out := string(s.routeTable(context.Background(), routes, url.Values{}, ""))
	if n := strings.Count(out, "<tr") - 1; n != routesShown {
		t.Fatalf("%d rows, want %d", n, routesShown)
	}
	if !strings.Contains(out, "10 more routes not listed.") {
		t.Error("the table does not say what it left out")
	}
	if !strings.Contains(out, fmt.Sprintf("GET /r%03d", routesShown-1)) || strings.Contains(out, fmt.Sprintf("GET /r%03d", routesShown)) {
		t.Errorf("the rows are not the first %d", routesShown)
	}
	if !strings.Contains(out, itel.OtherRoute) || strings.Contains(out, "route=%28other%29") {
		t.Error("the row for the routes counted together is missing or is a link")
	}
	if all := string(s.routeTable(context.Background(), routes[:routesShown], url.Values{}, "")); strings.Contains(all, "more routes not listed") {
		t.Error("a table that lists every route says it left some out")
	}
}

func TestByteText(t *testing.T) {
	ctx := context.Background()
	for n, want := range map[int64]string{
		0: "0 MB", 1 << 20: "1 MB", 83886080: "80 MB", (1 << 30) - 1: "1,024 MB", 1 << 30: "1 GB",
		2254857830: "2.1 GB", 25 << 30: "25 GB", 252 << 30: "252 GB",
	} {
		if got := byteText(ctx, n); got != want {
			t.Errorf("byteText(%d) = %q, want %q", n, got, want)
		}
	}
}

// A count table sorts by the column asked for, most first unless "asc",
// and falls back to the busiest first for a column it does not have.
// Its header links keep the time range and the other table's sort.
func TestCountTableSorts(t *testing.T) {
	s := &Screens{base: "/t"}
	routes := []itel.RouteStats{
		{Route: "GET /busy", StatsCount: itel.StatsCount{N: 50, Failed: 1, Slow: 0, P95: 10 * time.Millisecond}},
		{Route: "GET /failing", StatsCount: itel.StatsCount{N: 30, Failed: 9, Slow: 2, P95: 40 * time.Millisecond}},
		{Route: "GET /slow", StatsCount: itel.StatsCount{N: 10, Failed: 0, Slow: 7, P95: 2 * time.Second}},
	}
	order := func(out string) string {
		type at struct {
			name string
			i    int
		}
		var seen []at
		for _, n := range []string{"busy", "failing", "slow"} {
			seen = append(seen, at{n, strings.Index(out, ">GET /"+n+"<")})
		}
		slices.SortFunc(seen, func(a, b at) int { return a.i - b.i })
		return seen[0].name + "," + seen[1].name + "," + seen[2].name
	}
	for query, want := range map[string]string{
		"":                     "busy,failing,slow",
		"sort=failed":          "failing,busy,slow",
		"sort=slow":            "slow,failing,busy",
		"sort=p95&dir=asc":     "busy,failing,slow",
		"sort=p95":             "slow,failing,busy",
		"sort=route&dir=asc":   "busy,failing,slow",
		"sort=n&dir=asc":       "slow,failing,busy",
		"sort=nonsense":        "busy,failing,slow",
		"sort=failed&dir=ASC":  "failing,busy,slow",
		"jsort=failed":         "busy,failing,slow", // the other table's sort
		"sort=failed&dir=desc": "failing,busy,slow",
	} {
		q, _ := url.ParseQuery(query)
		if got := order(string(s.routeTable(context.Background(), slices.Clone(routes), q, ""))); got != want {
			t.Errorf("?%s: rows %s, want %s", query, got, want)
		}
	}
	// Jobs has no "slow" column: asked to sort by it, it
	// stays busiest first rather than sorting by a figure it hides.
	q, _ := url.ParseQuery("jsort=slow")
	if got := order(string(s.jobTable(context.Background(), slices.Clone(routes), q, ""))); got != "busy,failing,slow" {
		t.Errorf("the work table sorted by a column it does not show: %s", got)
	}
	q, _ = url.ParseQuery("jsort=failed")
	if got := order(string(s.jobTable(context.Background(), slices.Clone(routes), q, ""))); got != "failing,busy,slow" {
		t.Errorf("the work table ignored its own sort: %s", got)
	}

	q, _ = url.ParseQuery("jsort=failed&jdir=asc&sort=p95")
	out := string(s.routeTable(context.Background(), slices.Clone(routes), q, "7d"))
	for _, want := range []string{"jsort=failed", "jdir=asc", "window=7d", "sort=failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("a header link drops %q:\n%s", want, out[:min(len(out), 1500)])
		}
	}
	// Row ids are plain: a route has spaces and braces an id cannot.
	if strings.Contains(out, `id="GET `) || regexp.MustCompile(`id="[^"]* [^"]*"`).MatchString(out) {
		t.Error("a row or cell id holds a space")
	}
}

// A chart says its highest bar in words; of equal bars the latest; and
// nothing when every bar is empty or unknown.
func TestPeakSaysTheHighestBar(t *testing.T) {
	ctx := context.Background()
	whole := func(ctx context.Context, v float64) string { return i18n.Number(ctx, int(v)) }
	bars := []ui.BarChartBar{{Label: "1:00", Value: 3}, {Label: "1:15", Value: 1200}, {Label: "1:30", Value: math.NaN()}, {Label: "1:45", Value: 1200}, {Label: "2:00", Value: 7}}
	first := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)
	if got := peak(ctx, spans[1], bars, first, whole); got != "Peak 1,200 at 1:45 UTC." {
		t.Errorf("peak = %q", got)
	}
	elsewhere := browserzone.With(ctx, browserzone.Display{Zone: time.FixedZone("Tokyo", 9*3600)})
	if got := peak(elsewhere, spans[1], bars, first, whole); got != "Peak 1,200 at 1:45 GMT+9." {
		t.Errorf("peak in another zone = %q", got)
	}
	for name, empty := range map[string][]ui.BarChartBar{
		"none": nil, "zeros": {{Label: "a"}, {Label: "b"}}, "unknown": {{Label: "a", Value: math.NaN()}},
	} {
		if got := peak(ctx, spans[1], empty, first, whole); got != "" {
			t.Errorf("%s: peak = %q, want nothing", name, got)
		}
	}
	if got := percentOf100(ctx, 37.5); got != "37.5%" && got != "38%" {
		t.Errorf("percentOf100(37.5) = %q", got)
	}
}

func TestRequestsChartCardRendersComparisonForUnalignedWindow(t *testing.T) {
	s := &Screens{base: "/t"}
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 12, 5, 30, 0, time.UTC)
	first := now.Add(-24 * time.Hour).Truncate(15 * time.Minute)
	// Current window has 97 buckets (including partial 12:00 bucket), while the
	// non-overlapping previous 24h window has 96 buckets.
	d := chartSeriesData{
		reqVals: make([]float64, 97),
		reqBars: make([]ui.BarChartBar, 97),
	}
	for i := range d.reqVals {
		d.reqVals[i] = float64(i + 1)
		d.reqBars[i] = ui.BarChartBar{Label: fmt.Sprintf("%d", i), Value: float64(i + 1)}
	}
	prev := make([]itel.StatsPoint, 96)
	for i := range prev {
		prev[i] = itel.StatsPoint{N: int64(i + 2)}
	}
	out := string(s.requestsChartCard(ctx, spans[1], d, prev, nil, first, now))
	if !strings.Contains(out, "<title>Previous</title>") || !strings.Contains(out, "fui-line-chart__line--dashed") {
		t.Fatalf("unaligned 97 vs 96 window suppressed comparison curve:\n%s", out)
	}
}

// Clocks went back in New York at 06:00 UTC on 1 November 2026: each time names the zone it was in, and a
// range that spans the change names both.
func TestTimesAcrossAClockChange(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	ctx := browserzone.With(context.Background(), browserzone.Display{Zone: ny, Hours: i18n.Hour24})
	before, after := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)
	bars := []ui.BarChartBar{{Label: barTime(ctx, before, after), Value: 5}, {Label: "2:00", Value: 1}}
	if got := peak(ctx, spans[1], bars, before, wholeCount); got != "Peak 5 at 01:30 EDT." {
		t.Errorf("peak = %q", got)
	}
	bars = []ui.BarChartBar{{Label: "0:30", Value: 1}, {Label: barTime(ctx, before, after), Value: 5}}
	if got := peak(ctx, span{step: time.Hour}, bars, before, wholeCount); got != "Peak 5 at 01:30 EST." {
		t.Errorf("peak after the change = %q", got)
	}
	if got := string((&Screens{}).chartTimeRange(ctx, before, after)); !strings.Contains(got, "01:30 EDT") || !strings.Contains(got, "01:30 EST") {
		t.Errorf("chart range = %s", got)
	}
	if got := pagerSummary(ctx, cursor{}, 2, time.Time{}, before, after, before); !strings.Contains(got, "01:30 EDT") || !strings.Contains(got, "01:30 EST") {
		t.Errorf("pager = %q", got)
	}
}

// The group's policy refuses an unadmitted caller before a screen
// renders. The screen asks again on its own, so its data never depends
// on that policy being in front of it.
func TestScreenDrawsNothingForAnUnadmittedCaller(t *testing.T) {
	drew := false
	s := &screen{
		allowed: func(context.Context) bool { return false },
		draw:    func(context.Context) render.HTML { drew = true; return "secret" },
	}
	if got := s.RenderCtx(context.Background()); got != "" || drew {
		t.Fatalf("an unadmitted caller got %q (drew=%v)", got, drew)
	}
	s.allowed = func(context.Context) bool { return true }
	if got := s.RenderCtx(context.Background()); got != "secret" {
		t.Fatalf("an admitted caller got %q", got)
	}
}

func TestPeriodDeltaAndNewUsersShare(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		cur, prev int64
		want      string
	}{{120, 100, "+20% vs prev"}, {50, 100, "−50% vs prev"}, {100, 100, "+0% vs prev"}, {5, 0, ""}, {5, -1, ""}} {
		if got := pctDelta(ctx, c.cur, c.prev); got != c.want {
			t.Errorf("pctDelta(%d, %d) = %q, want %q", c.cur, c.prev, got, c.want)
		}
	}
	for name, vis := range map[string]itel.VisitorSummary{"no users": {NewUsers: 2}, "no new users": {Unique: 8}} {
		if got := newUsersProgress(ctx, vis); got != "" {
			t.Errorf("%s: drew %q", name, got)
		}
	}
	bar := string(newUsersProgress(ctx, itel.VisitorSummary{Unique: 8, NewUsers: 2}))
	withArrivals := string(newUsersProgress(ctx, itel.VisitorSummary{Unique: 8, NewUsers: 2, Arrivals: 3}))
	if !strings.Contains(bar, `value="25"`) || !strings.Contains(bar, "25% New · 6 Returning<") || strings.Contains(bar, "Arrivals") {
		t.Errorf("2 new of 8: %s", bar)
	}
	if !strings.Contains(withArrivals, "25% New · 6 Returning · 3 Arrivals<") {
		t.Errorf("with arrivals: %s", withArrivals)
	}
}

func TestReleaseMarkersLandOnTheirStepInsideTheChart(t *testing.T) {
	first := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return first.Add(time.Duration(min) * time.Minute) }
	got := buildChartMarkers([]itel.ReleaseMarker{
		{Time: at(-1), Release: "before the window"}, {Time: at(2), Release: "in the first step"},
		{Time: at(12), Release: "v2"}, {Time: at(29), Release: "v3"}, {Time: at(30), Release: "at now"}, {Time: at(26), Release: "past the last step"},
	}, first, at(30), 5*time.Minute, 5)
	want := []ui.ChartMarker{{Index: 2, Label: "v2", Color: "warning"}}
	if !slices.Equal(got, want) {
		t.Fatalf("markers = %+v, want %+v", got, want)
	}
}

func TestSpanKindToneAndSelfTime(t *testing.T) {
	attr := func(keys ...string) itel.Span {
		var sp itel.Span
		for _, k := range keys {
			sp.Attrs = append(sp.Attrs, itel.Attr{Key: k, Value: "x"})
		}
		return sp
	}
	for _, c := range []struct {
		span itel.Span
		kind string
		tone ui.WaterfallTone
	}{
		{attr("db.system"), "db", ui.WaterfallInfo},
		{attr("messaging.system"), "queue", ui.WaterfallSuccess},
		{attr("gofastr.queue.name"), "queue", ui.WaterfallSuccess},
		{attr("http.route", "url.full"), "external", ui.WaterfallWarning},
		{attr("server.address"), "external", ui.WaterfallWarning},
		{attr("http.route"), "app", ""},
	} {
		if kind, tone := spanKind(c.span), waterfallToneForSpan(c.span); kind != c.kind || tone != c.tone {
			t.Errorf("%v: kind %q tone %q, want %q %q", c.span.Attrs, kind, tone, c.kind, c.tone)
		}
	}
	ms := time.Millisecond
	parent := itel.Span{SpanID: "p", Offset: 10 * ms, Dur: 100 * ms}
	spans := []itel.Span{parent,
		{SpanID: "a", ParentID: "p", Offset: 20 * ms, Dur: 30 * ms},
		{SpanID: "b", ParentID: "p", Offset: 20 * ms, Dur: 10 * ms},
		{SpanID: "c", ParentID: "p", Offset: 40 * ms, Dur: 20 * ms},
		{SpanID: "d", ParentID: "p", Offset: 90 * ms, Dur: 50 * ms},
		{SpanID: "e", ParentID: "other", Offset: 60 * ms, Dur: 30 * ms},
		{SpanID: "f", ParentID: "p", Offset: 70 * ms},
	}
	if got := spanSelfDuration(spans, parent); got != 40*ms {
		t.Errorf("self time = %v, want 40ms: overlapping children counted once, the overrun clipped", got)
	}
	if got := spanSelfDuration(spans, itel.Span{SpanID: "p", Offset: 10 * ms}); got != 0 {
		t.Errorf("self time of a span with no duration = %v", got)
	}
	if got := childCoverage(spans, "", 0, time.Second); got != 0 {
		t.Errorf("coverage with no parent id = %v", got)
	}
}

func TestIssueStateFilterToneAndScalarText(t *testing.T) {
	all := []itel.IssueStatus{itel.IssueOpen, itel.IssueRegressed, itel.IssueResolved, itel.IssueMuted}
	for filter, want := range map[string][]itel.IssueStatus{
		"": all, "all": all, "anything else": all,
		"open": {itel.IssueOpen, itel.IssueRegressed}, "resolved": {itel.IssueResolved}, "muted": {itel.IssueMuted},
	} {
		if got := slices.DeleteFunc(slices.Clone(all), func(st itel.IssueStatus) bool { return !matchesIssueState(st, filter) }); !slices.Equal(got, want) {
			t.Errorf("state %q keeps %v, want %v", filter, got, want)
		}
	}
	for _, c := range []struct {
		st     itel.IssueStatus
		status int
		want   ui.RecordSummaryTone
	}{
		{itel.IssueResolved, 500, ui.RecordSummaryToneSuccess}, {itel.IssueMuted, 500, ui.RecordSummaryToneNeutral},
		{itel.IssueOpen, 500, ui.RecordSummaryToneDanger}, {itel.IssueRegressed, 404, ui.RecordSummaryToneDanger},
		{itel.IssueOpen, 404, ui.RecordSummaryToneWarning},
	} {
		if got := issueTone(c.st, c.status); got != c.want {
			t.Errorf("issueTone(%s, %d) = %q, want %q", c.st, c.status, got, c.want)
		}
	}
	for _, c := range []struct {
		in   any
		want string
	}{{nil, ""}, {"text", "text"}, {3.5, "3.5"}, {true, "true"}, {map[string]any{"a": 1.0}, `{"a":1}`}, {[]any{"x", 2.0}, `["x",2]`}, {[]any{math.NaN()}, "?"}} {
		if got := scalar(c.in); got != c.want {
			t.Errorf("scalar(%#v) = %q, want %q", c.in, got, c.want)
		}
	}
	early, late := time.Unix(100, 0), time.Unix(200, 0)
	if !minTime(early, late).Equal(early) || !minTime(late, early).Equal(early) {
		t.Error("minTime did not return the earlier time")
	}
}

func TestScreensSayTelemetryIsNotReadyBeforeThePluginStarts(t *testing.T) {
	s := NewScreens(telemetry.New(telemetry.Config{}), "/t", true)
	r := httptest.NewRequest("GET", "/t/x", nil)
	ctx := appui.WithRequest(r.Context(), r)
	notReady := i18nui.TelemetryNotReady.Text(ctx)
	for name, draw := range map[string]func(context.Context) render.HTML{
		"overview": s.Overview, "requests": s.Requests, "issues": s.Issues, "logs": s.Logs, "health card": s.HealthCard,
		"one request": func(ctx context.Context) render.HTML { return s.request(ctx, strings.Repeat("a", 32), url.Values{}) },
	} {
		if body := string(draw(ctx)); strings.Count(body, notReady) != 1 {
			t.Errorf("%s: want %q said once, got %s", name, notReady, body)
		}
	}
	if rows := s.OverviewRows(ctx); rows != "" {
		t.Errorf("the overview's timer fragment before start = %q, want nothing to swap in", rows)
	}
}

func TestHealthCardSumsTheLastHourAndLinksToTheOverview(t *testing.T) {
	tel := telemetry.New(telemetry.Config{Dir: t.TempDir(), ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(tel)
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	s := NewScreens(tel, "/t", true)
	at := s.now().Add(-10 * time.Minute)
	for i := range 4 {
		tel.LiveRollup().Observe(at, "GET /orders/{id}", 20*time.Millisecond, i == 0, false)
	}
	tel.LiveRollup().Observe(s.now().Add(-2*time.Hour), "GET /orders/{id}", time.Second, true, true)
	card := string(s.HealthCard(context.Background()))
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(card, "|")
	if !strings.Contains(text, "Requests||4|") || !strings.Contains(text, "Failed||1||25%|") || !strings.Contains(card, `href="/t/overview"`) {
		t.Fatalf("want 4 requests, 1 failed (25%%) and a link to /t/overview, got %s", card)
	}
}

func TestLogLineIsReadIntoAMessageAndDetails(t *testing.T) {
	for name, c := range map[string]struct{ line, msg, details string }{
		"not JSON":                           {"plain text line", "plain text line", ""},
		"an access line":                     {`{"msg":"http.access","method":"GET","path":"/x","status":200,"dur_ms":3}`, "GET /x → 200", "dur_ms=3"},
		"an access line with no path":        {`{"msg":"http.access","method":"GET","status":200}`, "http.access", "status=200 method=GET"},
		"null and empty values are left out": {`{"msg":"m","a":null,"b":"","c":"kept"}`, "m", "c=kept"},
	} {
		if f := readLine([]byte(c.line)); f.msg != c.msg || f.details != c.details {
			t.Errorf("%s: msg %q details %q, want %q %q", name, f.msg, f.details, c.msg, c.details)
		}
	}
	long := readLine([]byte(`{"msg":"m","blob":"` + strings.Repeat("é", 400) + `"}`))
	if !strings.HasSuffix(long.details, "é…") || len(long.details) > maxDetails+len("…") || long.raw["blob"] != strings.Repeat("é", 400) {
		t.Errorf("long details are not cut at a rune within %d bytes with the whole value kept aside: %d bytes ending %q", maxDetails, len(long.details), long.details[len(long.details)-8:])
	}
	if raw := readLine([]byte(strings.Repeat("x", 1000))); raw.msg != strings.Repeat("x", maxDetails) {
		t.Errorf("an unreadable line is shown as %d bytes, want its first %d", len(raw.msg), maxDetails)
	}
}

func TestTraceBreakdownSplitsExternalAndQueueTime(t *testing.T) {
	ctx := context.Background()
	ms := time.Millisecond
	span := func(key string, off, dur time.Duration) itel.Span {
		return itel.Span{SpanID: key, ParentID: "root", Offset: off, Dur: dur, Attrs: []itel.Attr{{Key: key, Value: "x"}}}
	}
	root := itel.Span{SpanID: "root", Dur: 100 * ms}
	tr := itel.Trace{Dur: 100 * ms, Spans: []itel.Span{root, span("url.full", 0, 25*ms), span("messaging.system", 50*ms, 10*ms), span("db.system", 200*ms, 5*ms)}}
	text := regexp.MustCompile(`(<[^>]*>)+`).ReplaceAllString(string(traceBreakdown(ctx, tr)), "|")
	for _, want := range []string{
		i18nui.TelemetryKindApp.Text(ctx) + "|65 ms (65%)", i18nui.TelemetryKindExternal.Text(ctx) + "|25 ms (25%)", i18nui.TelemetryKindQueue.Text(ctx) + "|10 ms (10%)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, i18nui.TelemetryKindDB.Text(ctx)) {
		t.Errorf("a span past the end of the request is drawn: %s", text)
	}
	if got := traceBreakdown(ctx, itel.Trace{Dur: 100 * ms, Spans: []itel.Span{root, span("http.route", 0, 25*ms)}}); got != "" {
		t.Errorf("a request with only app time drew a breakdown: %s", got)
	}
	steps := waterfallSteps(itel.Trace{Dur: 100 * ms, Route: "GET /x", Spans: []itel.Span{root, {SpanID: "child", ParentID: "root", Dur: 5 * ms, Error: true}}}, "failed")
	if len(steps) != 2 || steps[0].Label != "GET /x" || steps[1].Label != "child" || steps[1].Tone != ui.WaterfallDanger || steps[1].Note != "failed" || steps[0].Note != "" {
		t.Errorf("steps = %+v", steps)
	}
}
