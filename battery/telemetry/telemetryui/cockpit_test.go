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
