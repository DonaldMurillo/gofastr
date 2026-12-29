package telemetryui_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/battery/telemetry/telemetryui"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
	"github.com/DonaldMurillo/gofastr/internal/telemetry/telemetrytest"
)

func TestCockpitRequestsSearchHeatmapAndSpanInspector(t *testing.T) {
	h := newApp(t)

	// 4xx and 5xx segments filter accurately.
	_, only4xx := get(t, h, "/telemetry/requests?show=4xx", true)
	has(t, "4xx", only4xx, []string{"trace=" + evilID}, []string{"trace=" + failedID, "trace=" + okID})
	_, only5xx := get(t, h, "/telemetry/requests?show=5xx", true)
	has(t, "5xx", only5xx, []string{"trace=" + failedID}, []string{"trace=" + evilID, "trace=" + okID})

	// Unified ?q= search matches route/error substring and opens a pasted 32-hex trace ID.
	_, byQ := get(t, h, "/telemetry/requests?q=reports", true)
	has(t, "q=reports", byQ, []string{"trace=" + slowID, "Search: reports"}, []string{"trace=" + failedID})
	_, byPastedID := get(t, h, "/telemetry/requests?q="+okID, true)
	has(t, "q=traceID", byPastedID, []string{"fui-waterfall", "GET /orders/{id}"}, nil)

	// Latency heatmap renders clickable cells and min_ms/max_ms filters work.
	_, list := get(t, h, "/telemetry/requests", true)
	has(t, "requests heatmap", list, []string{"telemetry-heatmap", "Latency distribution"}, nil)
	_, fast := get(t, h, "/telemetry/requests?max_ms=50", true)
	has(t, "max_ms=50", fast, []string{"trace=" + okID, "Latency:"}, []string{"trace=" + slowID})

	// Interactive span inspector opens when ?span= is selected and shows SQL + breakdown.
	_, inspected := get(t, h, "/telemetry/requests?trace="+okID+"&span=02", true)
	has(t, "span inspector", inspected,
		[]string{"Span inspector: SELECT", "SELECT * FROM orders WHERE id = ?", "Time breakdown", "Database", "fui-waterfall__row--selected"},
		nil)
}

func TestNPlusOneDetectionBanner(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	const n1ID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb1"
	spans := []itel.Span{{SpanID: "01", Name: "GET /invoices", Dur: 80 * time.Millisecond}}
	for i := range 6 {
		spans = append(spans, itel.Span{
			SpanID: "q" + string(rune('1'+i)), ParentID: "01", Name: "SELECT",
			Offset: time.Duration(i+1) * 5 * time.Millisecond, Dur: 5 * time.Millisecond,
			Attrs: []itel.Attr{{Key: "db.query.text", Value: "SELECT * FROM items WHERE invoice_id = ?"}},
		})
	}
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-time.Minute),
		itel.AppendTrace(nil, itel.Trace{Time: now.Add(-time.Minute), TraceID: n1ID, Route: "GET /invoices", Status: 200, Dur: 80 * time.Millisecond, Spans: spans}))

	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	_, body := get(t, app.Router(), "/telemetry/requests?trace="+n1ID, true)
	has(t, "n+1", body, []string{"Possible N+1 query", "SELECT * FROM items WHERE invoice_id = ?", "6 times"}, nil)
}

func TestIssueDetailTriageAndSecurity(t *testing.T) {
	h := newApp(t)
	_, issuesBody := get(t, h, "/telemetry/issues", true)
	m := regexp.MustCompile(`sel=([0-9a-f]{16})`).FindStringSubmatch(issuesBody)
	if m == nil {
		t.Fatalf("issues page missing detail selection links")
	}
	issueID := m[1]

	// Selecting an issue renders the inline detail card with Resolve / Mute 1h buttons.
	_, detail := get(t, h, "/telemetry/issues?sel="+issueID, true)
	has(t, "issue detail", detail, []string{"Resolve", "Mute 1h", `action="/telemetry/_triage"`}, nil)

	// Unadmitted caller gets 403 on triage POST.
	{
		form := url.Values{"issue": {issueID}, "action": {"resolve"}}.Encode()
		req := httptest.NewRequest(http.MethodPost, "/telemetry/_triage", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("SECURITY: unadmitted triage POST returned %d, want 403", rec.Code)
		}
	}

	// Cross-site forged POST is refused by RefuseCrossSite even when authorized.
	{
		form := url.Values{"issue": {issueID}, "action": {"resolve"}}.Encode()
		req := httptest.NewRequest(http.MethodPost, "/telemetry/_triage", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Allow", "yes")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("SECURITY: cross-site triage POST returned %d, want 403", rec.Code)
		}
	}

	// Authorized same-site resolve persists state and refuses open-redirect return URLs.
	{
		form := url.Values{"issue": {issueID}, "action": {"resolve"}, "return": {"https://evil.example/phish"}}.Encode()
		req := httptest.NewRequest(http.MethodPost, "/telemetry/_triage", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Allow", "yes")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/telemetry/issues" {
			t.Fatalf("triage resolve redirect = %d %q, want 303 /telemetry/issues", rec.Code, rec.Header().Get("Location"))
		}
	}

	// Resolved issue now appears under ?state=resolved and offers Reopen.
	_, resolved := get(t, h, "/telemetry/issues?state=resolved&sel="+issueID, true)
	has(t, "resolved issue", resolved, []string{"Resolved", "Reopen"}, nil)
}

func TestLogsHistogramExclusionAndContext(t *testing.T) {
	h := newApp(t)
	_, body := get(t, h, "/telemetry/logs", true)
	has(t, "logs workbench", body, []string{"telemetry-log-volume", "Log volume", "JSON", "±30s context"}, nil)

	// -word excludes matching log lines.
	_, excluded := get(t, h, "/telemetry/logs?q=-declined", true)
	has(t, "logs -declined", excluded, []string{"cache cold"}, []string{"payment declined"})

	// ±30s context link must carry both lower (since) and upper (until) bounds.
	has(t, "logs context bounds", body, []string{"since=", "until="}, nil)
}

func TestTriageFormCarriesCSRFUnderMiddleware(t *testing.T) {
	h := middleware.CSRF(middleware.CSRFConfig{})(newApp(t))
	req := httptest.NewRequest(http.MethodGet, "/telemetry/issues", nil)
	req.Header.Set("X-Allow", "yes")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /telemetry/issues under CSRF = %d", rec.Code)
	}
	body := rec.Body.String()
	mCSRF := regexp.MustCompile(`name="_csrf" value="([^"]+)"`).FindStringSubmatch(body)
	if mCSRF == nil {
		t.Fatalf("triage form missing _csrf hidden input:\n%s", body)
	}
	mIssue := regexp.MustCompile(`<input[^>]*name="issue"[^>]*value="([0-9a-f]{16})"`).FindStringSubmatch(body)
	if mIssue == nil {
		t.Fatalf("triage form missing issue hidden input")
	}
	form := url.Values{"_csrf": {mCSRF[1]}, "issue": {mIssue[1]}, "action": {"resolve"}}.Encode()
	post := httptest.NewRequest(http.MethodPost, "/telemetry/_triage", strings.NewReader(form))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("X-Allow", "yes")
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range rec.Result().Cookies() {
		post.AddCookie(c)
	}
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, post)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /telemetry/_triage with rendered _csrf = %d, want 303: %s", postRec.Code, postRec.Body.String())
	}
}

func TestStandaloneMountMarksScreensNoCache(t *testing.T) {
	dir := t.TempDir()
	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	uiApp := appui.NewApp("test")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(uiApp))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	byPath := map[string]bool{}
	for _, r := range uiApp.Routes() {
		byPath[strings.TrimRight(r.Path, "/")] = r.NoScreenCache
	}
	for _, path := range []string{"/telemetry/overview", "/telemetry/requests", "/telemetry/issues", "/telemetry/logs"} {
		if !byPath[path] {
			t.Fatalf("standalone telemetry route %q missing NoScreenCache=true (routes=%v)", path, byPath)
		}
	}
}

func TestIssuesFiltersBeforeTruncatingList(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	var buf []byte
	for i := range 105 {
		traceID := strings.Repeat("a", 28) + string([]byte{'0' + byte(i/1000%10), '0' + byte(i/100%10), '0' + byte(i/10%10), '0' + byte(i%10)})
		route := "/items/" + string([]byte{'a' + byte(i/26), 'a' + byte(i%26)})
		errText := "err_" + route
		// First 101 issues get 2 hits each so they rank ahead of the 4 older/single-hit issues at indices 101..104.
		hits := 2
		if i >= 101 {
			hits = 1
		}
		for range hits {
			buf = itel.AppendTrace(buf, itel.Trace{
				Time: now.Add(-time.Duration(i+1) * time.Second), TraceID: traceID,
				Route: "GET " + route, Status: 500, Error: true, Err: errText, Dur: 5 * time.Millisecond,
			})
		}
	}
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-time.Minute), buf)

	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	// Resolve the 4 lowest-ranked issues (indices 101..104, past issuesShown=100).
	all, _, err := tel.Reader().Issues(now.Add(-time.Hour), time.Time{}, itel.MaxIssues)
	if err != nil || len(all) < 105 {
		t.Fatalf("Issues len=%d err=%v, want >=105", len(all), err)
	}
	for _, is := range all[101:105] {
		if err := tel.Triage().Set(is.ID, itel.IssueResolved, "", 0, now); err != nil {
			t.Fatal(err)
		}
	}

	_, resolved := get(t, app.Router(), "/telemetry/issues?state=resolved", true)
	for _, is := range all[101:105] {
		if !strings.Contains(resolved, is.Err) {
			t.Fatalf("filtered resolved issue %s (%s) missing (truncated before filtering)", is.ID, is.Err)
		}
	}

	// Direct-linked open issue ranked past issuesShown (100) still renders full detail with Resolve.
	if err := tel.Triage().Set(all[102].ID, itel.IssueOpen, "", 0, now); err != nil {
		t.Fatal(err)
	}
	_, unlistedOpen := get(t, app.Router(), "/telemetry/issues?state=open&sel="+all[102].ID, true)
	has(t, "unlisted open issue detail", unlistedOpen, []string{all[102].Err, "Resolve", "Mute 1h"}, []string{"no longer in the current filter"})
}

func TestIssuesResolveDoesNotSubstituteNextIssue(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	var buf []byte
	buf = itel.AppendTrace(buf, itel.Trace{
		Time: now.Add(-time.Minute), TraceID: "11111111111111111111111111111111",
		Route: "POST /pay", Status: 500, Error: true, Err: "stripe_timeout", Dur: 20 * time.Millisecond,
	})
	buf = itel.AppendTrace(buf, itel.Trace{
		Time: now.Add(-2 * time.Minute), TraceID: "22222222222222222222222222222222",
		Route: "POST /refund", Status: 500, Error: true, Err: "refund_declined", Dur: 20 * time.Millisecond,
	})
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-time.Minute), buf)

	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	all, _, err := tel.Reader().Issues(now.Add(-time.Hour), time.Time{}, itel.MaxIssues)
	if err != nil || len(all) != 2 {
		t.Fatalf("Issues len=%d err=%v, want 2", len(all), err)
	}
	firstID, secondID := all[0].ID, all[1].ID
	if err := tel.Triage().Set(firstID, itel.IssueResolved, "", 0, now); err != nil {
		t.Fatal(err)
	}

	// After resolving firstID under ?state=open, the redirected URL keeps sel=firstID.
	// The detail pane must show firstID's resolved confirmation + Reopen, NOT silently substitute secondID with Resolve.
	_, body := get(t, app.Router(), "/telemetry/issues?state=open&sel="+firstID, true)
	has(t, "resolved confirmation", body,
		[]string{"This issue is no longer in the current filter.", "Reopen", "Resolved"},
		[]string{`name="issue" value="` + secondID + `"`, `action="resolve"`})
	if strings.Contains(body, `id="issue-`+secondID+`" aria-current="page"`) {
		t.Fatalf("second issue must not be highlighted as active while sel=%s is resolved", firstID)
	}

	// Resolving the final remaining open issue (empty filtered list) also renders the confirmation card with Reopen.
	if err := tel.Triage().Set(secondID, itel.IssueResolved, "", 0, now); err != nil {
		t.Fatal(err)
	}
	_, emptyFiltered := get(t, app.Router(), "/telemetry/issues?state=open&sel="+secondID, true)
	has(t, "empty filtered list resolved card", emptyFiltered,
		[]string{"This issue is no longer in the current filter.", "Reopen", "Resolved"},
		[]string{"Nothing failed"})
}

func TestRequestsHeatmapLinksCarryTimeBoundsAndLogsToolbarLayout(t *testing.T) {
	h := newApp(t)
	_, list := get(t, h, "/telemetry/requests", true)
	hmIdx := strings.Index(list, `id="telemetry-heatmap"`)
	if hmIdx < 0 {
		t.Fatalf("requests page missing heatmap")
	}
	hmSection := list[hmIdx:]
	m := regexp.MustCompile(`<a href="([^"]+)" class="fui-heatmap__link"`).FindStringSubmatch(hmSection)
	if m == nil {
		t.Fatalf("heatmap missing clickable cell link:\n%s", hmSection)
	}
	cellHref := strings.ReplaceAll(m[1], "&amp;", "&")
	if !strings.Contains(cellHref, "since=") || !strings.Contains(cellHref, "until=") {
		t.Fatalf("heatmap cell link missing column time bounds (since/until): %s", cellHref)
	}
	// Following the cell link renders the time-slice chip, carries window=all, and pauses live polling.
	if !strings.Contains(cellHref, "window=all") {
		t.Fatalf("heatmap cell link missing window=all (1h window would expire slice): %s", cellHref)
	}
	_, sliced := get(t, h, cellHref, true)
	has(t, "heatmap slice", sliced, []string{"Time:"}, []string{"data-cui-poll"})

	// Verify since/until genuinely filters requests AND distinct heatmap columns emit distinct column start times.
	dir := t.TempDir()
	now := time.Now().UTC()
	const earlyID = "ddddddddddddddddddddddddddddddd1"
	const lateID = "ddddddddddddddddddddddddddddddd2"
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-10*time.Hour),
		itel.AppendTrace(nil, itel.Trace{Time: now.Add(-10 * time.Hour), TraceID: earlyID, Route: "GET /early", Status: 200, Dur: 10 * time.Millisecond}))
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-10*time.Minute),
		itel.AppendTrace(nil, itel.Trace{Time: now.Add(-10 * time.Minute), TraceID: lateID, Route: "GET /late", Status: 200, Dur: 10 * time.Millisecond}))
	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	sinceStr := url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339Nano))
	untilStr := url.QueryEscape(now.Format(time.RFC3339Nano))
	_, filteredReqs := get(t, app.Router(), "/telemetry/requests?window=all&since="+sinceStr+"&until="+untilStr, true)
	has(t, "requests since/until filter", filteredReqs, []string{lateID}, []string{earlyID})

	_, twoColList := get(t, app.Router(), "/telemetry/requests", true)
	hm2 := twoColList[strings.Index(twoColList, `id="telemetry-heatmap"`):]
	matches := regexp.MustCompile(`<a href="([^"]+)" class="fui-heatmap__link"`).FindAllStringSubmatch(hm2, -1)
	seenSince := map[string]bool{}
	for _, mm := range matches {
		u, err := url.Parse(strings.ReplaceAll(mm[1], "&amp;", "&"))
		if err == nil && u.Query().Get("since") != "" {
			seenSince[u.Query().Get("since")] = true
		}
	}
	if len(seenSince) < 2 {
		t.Fatalf("heatmap cells across two distinct time columns emitted %d distinct since values, want >= 2: %v", len(seenSince), seenSince)
	}

	// Logs toolbar must keep the quiet-requests toggle outside FilterToolbar so 390px search keeps full width.
	_, logs := get(t, h, "/telemetry/logs", true)
	tbStart := strings.Index(logs, `data-cui-comp="ui-filter-toolbar"`)
	if tbStart < 0 {
		t.Fatalf("logs page missing FilterToolbar")
	}
	tbEnd := strings.Index(logs[tbStart:], `</form>`)
	if tbEnd < 0 {
		t.Fatalf("logs FilterToolbar missing closing form")
	}
	if strings.Contains(logs[tbStart:tbStart+tbEnd], "Asset requests hidden") {
		t.Fatalf("quiet-requests toggle must sit outside FilterToolbar so mobile search is not crushed")
	}
	has(t, "logs quiet toggle below toolbar", logs, []string{"Asset requests hidden"}, nil)
}

func TestNPlusOneUTF8SafeTruncationAndOverviewBuiltinLegends(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	const utf8ID = "ccccccccccccccccccccccccccccccc1"
	longQuery := "SELECT " + strings.Repeat("é", 100) + " FROM orders"
	spans := []itel.Span{{SpanID: "01", Name: "GET /unicode", Dur: 80 * time.Millisecond}}
	for i := range 5 {
		spans = append(spans, itel.Span{
			SpanID: "u" + string(rune('1'+i)), ParentID: "01", Name: "SELECT",
			Offset: time.Duration(i+1) * 5 * time.Millisecond, Dur: 5 * time.Millisecond,
			Attrs: []itel.Attr{{Key: "db.query.text", Value: longQuery}},
		})
	}
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-time.Minute),
		itel.AppendTrace(nil, itel.Trace{Time: now.Add(-time.Minute), TraceID: utf8ID, Route: "GET /unicode", Status: 200, Dur: 80 * time.Millisecond, Spans: spans}))
	// Append 30 log lines (1 error, 29 info = 3.3% errors) so logHistogram keeps bar primary, not danger or warning.
	var lbuf []byte
	for i := range 29 {
		lbuf = append(lbuf, `{"time":"`+now.Add(-time.Duration(i+1)*time.Second).Format(time.RFC3339Nano)+`","level":"INFO","msg":"ok"}`+"\n"...)
	}
	lbuf = append(lbuf, `{"time":"`+now.Add(-15*time.Second).Format(time.RFC3339Nano)+`","level":"ERROR","msg":"one err"}`+"\n"...)
	telemetrytest.Append(t, dir, itel.KindLogs, now.Add(-time.Minute), lbuf)

	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	_, traceBody := get(t, app.Router(), "/telemetry/requests?trace="+utf8ID, true)
	if strings.Contains(traceBody, "\ufffd") {
		t.Fatalf("N+1 query truncation split a UTF-8 rune")
	}
	has(t, "n+1 utf8", traceBody, []string{"Possible N+1 query", "…"}, nil)

	_, logBody := get(t, app.Router(), "/telemetry/logs", true)
	svgIdx := strings.Index(logBody, `id="telemetry-log-volume"`)
	if svgIdx < 0 {
		t.Fatalf("logs page missing telemetry-log-volume card")
	}
	histHTML := logBody[svgIdx:]
	if strings.Contains(histHTML, "fui-bar-chart__bar--danger") || strings.Contains(histHTML, "fui-bar-chart__bar--warning") {
		t.Fatalf("1/30 error log bucket should stay primary, not danger/warning:\n%s", histHTML)
	}
	has(t, "log histogram primary", histHTML, []string{"fui-bar-chart__bar--primary"}, nil)

	// Overview multi-series charts must emit built-in LineChart legends.
	h := newApp(t)
	_, ovBody := get(t, h, "/telemetry/overview", true)
	has(t, "overview built-in legends", ovBody, []string{"fui-line-chart__legend"}, nil)
}

func assertHeatmapBounds(t *testing.T, router http.Handler, path, wantMin, wantMax string) {
	t.Helper()
	_, body := get(t, router, path, true)
	hm := body[strings.Index(body, `id="telemetry-heatmap"`):]
	m := regexp.MustCompile(`<a href="([^"]+)" class="fui-heatmap__link"`).FindStringSubmatch(hm)
	if m == nil {
		t.Fatalf("missing heatmap link for %s:\n%s", path, hm)
	}
	u, err := url.Parse(strings.ReplaceAll(m[1], "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("min_ms") != wantMin || u.Query().Get("max_ms") != wantMax {
		t.Fatalf("heatmap cell link for %s = %q, want min_ms=%s&max_ms=%s", path, m[1], wantMin, wantMax)
	}
}

func TestHeatmapIntersectsDurationAndTracePreservesBoundsAndPhoneLogDetails(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	const traceID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeee1"
	telemetrytest.Append(t, dir, itel.KindTraces, now.Add(-5*time.Minute),
		itel.AppendTrace(nil, itel.Trace{
			Time: now.Add(-5 * time.Minute), TraceID: traceID, Route: "GET /pay", Status: 200, Dur: 120 * time.Millisecond,
			Spans: []itel.Span{
				{SpanID: "01", Name: "GET /pay", Dur: 120 * time.Millisecond},
				{SpanID: "02", ParentID: "01", Name: "SELECT", Offset: 5 * time.Millisecond, Dur: 30 * time.Millisecond},
			},
		}))
	telemetrytest.Append(t, dir, itel.KindLogs, now.Add(-4*time.Minute),
		[]byte(`{"time":"`+now.Add(-4*time.Minute).Format(time.RFC3339Nano)+`","level":"ERROR","msg":"payment declined","err":"card_declined"}`+"\n"))

	tel := telemetry.New(telemetry.Config{Dir: dir, ExternalTracerProvider: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.Mount(uihost.New(appui.NewApp("test")))
	app.RegisterPlugin(tel)
	app.RegisterPlugin(telemetryui.New(tel, telemetryui.Config{Authorize: func(context.Context) bool { return true }}))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	// 1. Intersect both lower (min_ms=100) and upper (max_ms=150) duration filters with the 50-200ms band.
	assertHeatmapBounds(t, app.Router(), "/telemetry/requests?min_ms=100", "100", "200")
	assertHeatmapBounds(t, app.Router(), "/telemetry/requests?max_ms=150", "50", "150")

	// 2. Trace Back link and span links must preserve since and until.
	since := url.QueryEscape(now.Add(-10 * time.Minute).Format(time.RFC3339Nano))
	until := url.QueryEscape(now.Format(time.RFC3339Nano))
	_, traceHTML := get(t, app.Router(), "/telemetry/requests?window=all&since="+since+"&until="+until+"&trace="+traceID, true)
	if !strings.Contains(traceHTML, "since=") || !strings.Contains(traceHTML, "until=") {
		t.Fatalf("trace page dropped since/until from navigation links")
	}
	if !strings.Contains(traceHTML, "span=02") {
		t.Fatalf("trace page missing span link")
	}
	for _, hrefMatch := range regexp.MustCompile(`href="([^"]*telemetry/requests[^"]*)"`).FindAllStringSubmatch(traceHTML, -1) {
		raw := strings.ReplaceAll(hrefMatch[1], "&amp;", "&")
		if strings.Contains(raw, "span=02") && (!strings.Contains(raw, "since=") || !strings.Contains(raw, "until=")) {
			t.Fatalf("span link dropped since/until: %q", raw)
		}
	}

	// 3. Logs table must keep details in a phone-visible slot (is-phone-subtitle) so mobile shows err & Inspect.
	_, logsHTML := get(t, app.Router(), "/telemetry/logs", true)
	if !regexp.MustCompile(`class="[^"]*is-phone-subtitle[^"]*"[^>]*>[^<]*.*card_declined`).MatchString(logsHTML) {
		t.Fatalf("logs details cell is not in a phone-visible slot (is-phone-subtitle)")
	}
}

func postTriage(h http.Handler, form string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/telemetry/_triage", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Allow", "yes")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTriageRefusesWhatItCannotApplyThenMutesAndReopens(t *testing.T) {
	h := newApp(t)
	_, issuesBody := get(t, h, "/telemetry/issues", true)
	m := regexp.MustCompile(`sel=([0-9a-f]{16})`).FindStringSubmatch(issuesBody)
	if m == nil {
		t.Fatal("issues page missing detail selection links")
	}
	id := m[1]
	for name, c := range map[string]struct {
		form string
		want int
	}{
		"an id that is not 16 hex digits": {"issue=zz&action=resolve", http.StatusBadRequest},
		"an action it does not know":      {"issue=" + id + "&action=delete", http.StatusBadRequest},
		"a form that does not parse":      {"issue=%zz", http.StatusBadRequest},
		"a form past its size cap":        {"issue=" + id + "&action=resolve&return=" + strings.Repeat("a", 5<<10), http.StatusRequestEntityTooLarge},
	} {
		if rec := postTriage(h, c.form); rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", name, rec.Code, c.want)
		}
	}
	_, untouched := get(t, h, "/telemetry/issues?state=open&sel="+id, true)
	has(t, "after the refused posts", untouched, []string{"Resolve", "Mute 1h"}, []string{"Reopen"})

	back := "/telemetry/issues?state=muted"
	rec := postTriage(h, url.Values{"issue": {strings.ToUpper(id)}, "action": {" Mute "}, "return": {back}}.Encode())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != back {
		t.Fatalf("mute redirect = %d %q, want 303 %q", rec.Code, rec.Header().Get("Location"), back)
	}
	_, muted := get(t, h, back+"&sel="+id, true)
	has(t, "muted issue", muted, []string{"Muted", "Reopen"}, []string{"Mute 1h"})

	rec = postTriage(h, url.Values{"issue": {id}, "action": {"reopen"}}.Encode())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/telemetry/issues" {
		t.Fatalf("reopen redirect = %d %q, want 303 /telemetry/issues", rec.Code, rec.Header().Get("Location"))
	}
	_, reopened := get(t, h, "/telemetry/issues?state=open&sel="+id, true)
	has(t, "reopened issue", reopened, []string{"Resolve", "Mute 1h"}, []string{"Reopen"})
}
