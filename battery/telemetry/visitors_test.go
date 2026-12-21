package telemetry_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

type humanPrincipal struct{ id string }

func (h humanPrincipal) GetID() string { return h.id }

type svcPrincipal struct{ id string }

func (s svcPrincipal) GetID() string          { return s.id }
func (s svcPrincipal) IsServiceAccount() bool { return true }

func TestVisitorMiddlewareCountsUniqueNewAndAffectedWithoutStoringIDs(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	dir := t.TempDir()
	a := start(t, telemetry.Config{Dir: dir, EnableMCP: true, SampleRate: 1, Release: "rev-deadbeef"})

	// Route that sets an authenticated user downstream (the exact pattern auth middleware uses).
	a.app.Router().Get("/me/{who}", visitorTestHandler())
	simulateVisitorTraffic(t, a.app.Router())

	now := time.Now()
	vis, _, err := a.store.Visitors(now.Add(-time.Hour), now.Add(time.Minute), 5*time.Minute, a.tel.Visitors())
	if err != nil {
		t.Fatalf("Store.Visitors: %v", err)
	}
	if vis.Unique < 3 {
		t.Errorf("vis.Unique = %d, want >= 3 (alice, bob, anon)", vis.Unique)
	}
	if vis.NewUsers < 3 {
		t.Errorf("vis.NewUsers = %d, want >= 3", vis.NewUsers)
	}
	if vis.Affected < 1 {
		t.Errorf("vis.Affected = %d, want >= 1 (bob 500)", vis.Affected)
	}
	if vis.Arrivals < 1 {
		t.Errorf("vis.Arrivals = %d, want >= 1 (cross-site nav)", vis.Arrivals)
	}

	assertVisitorMCPResponses(t, a)

	// Shut down to flush all files, then verify ZERO raw user IDs exist on disk.
	_ = a.app.Shutdown(context.Background())
	assertNoSecretsInDir(t, dir, "user-secret-alice-991", "user-secret-bob-882", "svc-token-773")
}

func visitorTestHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("who") {
		case "alice":
			_ = handler.SetUser(r.Context(), humanPrincipal{id: "user-secret-alice-991"})
		case "bob-fail":
			_ = handler.SetUser(r.Context(), humanPrincipal{id: "user-secret-bob-882"})
			w.WriteHeader(http.StatusInternalServerError)
			return
		case "bot-svc":
			_ = handler.SetUser(r.Context(), svcPrincipal{id: "svc-token-773"})
		}
		w.WriteHeader(http.StatusOK)
	})
}

func simulateVisitorTraffic(t *testing.T, h http.Handler) {
	t.Helper()
	// Alice visits twice: 1 unique, 1 new.
	for range 2 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/me/alice", nil))
	}
	// Bob hits a 500: +1 unique, +1 new, +1 affected.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/me/bob-fail", nil))
	// Service account is excluded from human unique users.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/me/bot-svc", nil))
	// Anonymous browser without gf_seen cookie gets a stateless 1-bit gf_seen=1 cookie.
	assertAnonBrowserGetsSeenCookie(t, h)
	// Polls and bots must not inflate unique/active users.
	poll := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	poll.Header.Set("X-Gofastr-Poll", "1")
	h.ServeHTTP(httptest.NewRecorder(), poll)

	bot := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	bot.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1)")
	h.ServeHTTP(httptest.NewRecorder(), bot)
}

func assertAnonBrowserGetsSeenCookie(t *testing.T, h http.Handler) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gf_seen" && c.Value == "1" {
			return
		}
	}
	t.Errorf("anonymous browser navigation did not receive stateless gf_seen=1 cookie; cookies=%v", rec.Result().Cookies())
}

func assertVisitorMCPResponses(t *testing.T, a appUnderTest) {
	t.Helper()
	// Verify MCP telemetry_stats exposes live p99, visitors, release, storage_bytes.
	stats := call(t, a, admin(), "telemetry_stats", nil)
	if stats["release"] != "rev-deadbeef" {
		t.Errorf("telemetry_stats release = %v, want rev-deadbeef", stats["release"])
	}
	vmap, _ := stats["visitors"].(map[string]any)
	if vmap == nil || vmap["unique"].(float64) < 3 || vmap["new"].(float64) < 3 {
		t.Errorf("telemetry_stats visitors = %v", vmap)
	}
	total, _ := stats["total"].(map[string]any)
	if _, ok := total["p99_us"]; !ok {
		t.Errorf("telemetry_stats total missing p99_us: %v", total)
	}
	// Verify MCP telemetry_issues exposes triage status and users_affected.
	issues := call(t, a, admin(), "telemetry_issues", nil)
	list, _ := issues["issues"].([]any)
	if len(list) == 0 {
		t.Fatalf("expected at least 1 issue from bob-fail")
	}
	first := list[0].(map[string]any)
	if first["triage_status"] != "open" {
		t.Errorf("issue triage_status = %v, want open", first["triage_status"])
	}
	if _, ok := first["users_affected"]; !ok {
		t.Errorf("issue missing users_affected: %v", first)
	}
	// Verify strict MCP validation on status_class.
	if _, err := a.app.MCP.CallTool(admin(), "telemetry_requests", map[string]any{"status_class": "9xx"}); err == nil {
		t.Error("telemetry_requests accepted invalid status_class 9xx")
	}
}

func assertNoSecretsInDir(t *testing.T, dir string, secrets ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		text := string(b)
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Fatalf("PRIVACY VIOLATION: raw identity %q found in %s", secret, e.Name())
			}
		}
	}
}

func TestNoVisitorCookieSuppressesSeenCookie(t *testing.T) {
	a := start(t, telemetry.Config{NoVisitorCookie: true})
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	rec := httptest.NewRecorder()
	a.app.Router().ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gf_seen" {
			t.Fatalf("NoVisitorCookie=true still emitted gf_seen cookie")
		}
	}
}

func TestVisitorMiddlewarePreservesFlusher(t *testing.T) {
	a := start(t, telemetry.Config{})
	var flushed bool
	a.app.Router().Get("/stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Errorf("ResponseWriter %T does not implement http.Flusher", w)
			return
		}
		f.Flush()
		flushed = true
	}))
	rec := httptest.NewRecorder()
	a.app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if !flushed || !rec.Flushed {
		t.Fatalf("flushed=%v rec.Flushed=%v, want both true", flushed, rec.Flushed)
	}
}

type hijack103Recorder struct {
	*httptest.ResponseRecorder
	hijacked bool
	codes    []int
}

func (r *hijack103Recorder) WriteHeader(code int) {
	r.codes = append(r.codes, code)
	if code == http.StatusEarlyHints {
		return
	}
	r.ResponseRecorder.WriteHeader(code)
}

func (r *hijack103Recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	r.hijacked = true
	return nil, nil, nil
}

func TestVisitorMiddlewarePreservesHijackerAnd103(t *testing.T) {
	a := start(t, telemetry.Config{})
	a.app.Router().Get("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("ResponseWriter %T does not implement http.Hijacker", w)
			return
		}
		if _, _, err := hj.Hijack(); err != nil {
			t.Errorf("Hijack: %v", err)
		}
	}))
	a.app.Router().Get("/hints", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		type plainReader struct{ io.Reader }
		_, _ = io.Copy(w, plainReader{strings.NewReader("")})
		w.WriteHeader(http.StatusInternalServerError)
	}))
	wsRec := &hijack103Recorder{ResponseRecorder: httptest.NewRecorder()}
	a.app.Router().ServeHTTP(wsRec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if !wsRec.hijacked {
		t.Fatal("Hijack did not reach underlying ResponseWriter")
	}
	hRec := &hijack103Recorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/hints", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	a.app.Router().ServeHTTP(hRec, req)
	if hRec.Code != http.StatusInternalServerError {
		t.Fatalf("hints final status = %d, want 500", hRec.Code)
	}
	vis, _, err := a.tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, a.tel.Visitors())
	if err != nil {
		t.Fatal(err)
	}
	if vis.Affected != 1 {
		t.Fatalf("Affected after 103+empty ReadFrom+500 = %d, want 1", vis.Affected)
	}
}

func TestVisitorAffectedAttributedToFinalizedIssue(t *testing.T) {
	a := start(t, telemetry.Config{})
	a.app.Router().Get("/checkout", middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(handler.SetUser(r.Context(), "u-checkout"))
		_, child := otel.Tracer("test").Start(r.Context(), "db.query")
		child.SetAttributes(attribute.String("error.type", "db_timeout"))
		child.SetStatus(codes.Error, "")
		child.End()
		w.WriteHeader(http.StatusInternalServerError)
	})))
	rec := httptest.NewRecorder()
	a.app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/checkout", nil))
	wantID := itel.IssueID(itel.TraceSummary{Route: "GET /checkout", Status: http.StatusInternalServerError, Err: "db_timeout"})
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Minute)
	got, err := a.tel.Reader().IssueAffected(from, to, wantID, a.tel.Visitors())
	if err != nil {
		t.Fatalf("IssueAffected: %v", err)
	}
	if got != 1 {
		t.Fatalf("IssueAffected(%s) = %d, want 1", wantID, got)
	}
}

func TestVisitorSuccessfulTraceDoesNotContaminateExcludedFailedPoll(t *testing.T) {
	a := start(t, telemetry.Config{})
	sharedTrace := "0123456789abcdef0123456789abcdef"
	a.app.Router().Get("/poll-fail", middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})))

	// Simulate an active overlapping visitor binding for another root span on the same trace ID.
	a.tel.Visitors().BindTrace(sharedTrace, "1111111111111111", itel.VisitorAccount, uint64(42)<<54|1)
	req := httptest.NewRequest(http.MethodGet, "/poll-fail", nil)
	req.Header.Set("X-Gofastr-Poll", "1")
	req.Header.Set("Traceparent", "00-"+sharedTrace+"-2222222222222222-01")
	a.app.Router().ServeHTTP(httptest.NewRecorder(), req)

	failID := itel.IssueID(itel.TraceSummary{Route: "GET /poll-fail", Status: http.StatusInternalServerError, Err: http.StatusText(http.StatusInternalServerError)})
	got, err := a.tel.Reader().IssueAffected(time.Time{}, time.Time{}, failID, a.tel.Visitors())
	if err != nil {
		t.Fatalf("IssueAffected: %v", err)
	}
	if got != 0 {
		t.Fatalf("excluded failed poll inherited active visitor binding from sibling span: got %d, want 0", got)
	}
}

func TestVisitorSiblingChildErrorIsolatedByRootSpan(t *testing.T) {
	a := start(t, telemetry.Config{})
	sharedTrace := "fedcba9876543210fedcba9876543210"
	pollChildDone := make(chan struct{})
	releasePoll := make(chan struct{})
	a.app.Router().Get("/poll-db", middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, child := otel.Tracer("test").Start(r.Context(), "db.query")
		child.SetAttributes(attribute.String("error.type", "db_timeout"))
		child.SetStatus(codes.Error, "")
		child.End()
		close(pollChildDone)
		<-releasePoll
		w.WriteHeader(http.StatusOK)
	})))
	a.app.Router().Get("/checkout-500", middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(handler.SetUser(r.Context(), "u-buyer"))
		w.WriteHeader(http.StatusInternalServerError)
	})))

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/poll-db", nil)
		req.Header.Set("X-Gofastr-Poll", "1")
		req.Header.Set("Traceparent", "00-"+sharedTrace+"-aaaa111111111111-01")
		a.app.Router().ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-pollChildDone
	req := httptest.NewRequest(http.MethodGet, "/checkout-500", nil)
	req.Header.Set("Traceparent", "00-"+sharedTrace+"-bbbb222222222222-01")
	a.app.Router().ServeHTTP(httptest.NewRecorder(), req)
	close(releasePoll)
	<-done

	want500 := itel.IssueID(itel.TraceSummary{Route: "GET /checkout-500", Status: http.StatusInternalServerError, Err: http.StatusText(http.StatusInternalServerError)})
	wrongDB := itel.IssueID(itel.TraceSummary{Route: "GET /checkout-500", Status: http.StatusInternalServerError, Err: "db_timeout"})
	counts, err := a.tel.Reader().IssuesAffected(time.Time{}, time.Time{}, []string{want500, wrongDB}, a.tel.Visitors())
	if err != nil {
		t.Fatalf("IssuesAffected: %v", err)
	}
	if counts[want500] != 1 || counts[wrongDB] != 0 {
		t.Fatalf("sibling child error contaminated checkout: got 500=%d db_timeout=%d, want 1 and 0", counts[want500], counts[wrongDB])
	}
}

func TestVisitorPanicFinalizesAccountingAndNoCookieArrivalFallback(t *testing.T) {
	a := start(t, telemetry.Config{NoVisitorCookie: true})
	a.app.Router().Get("/boom", middleware.Tracing()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = handler.SetUser(r.Context(), "u-panic")
		panic("boom")
	})))
	a.app.Router().Get("/arrive", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Outer recovery catches the panic unwinding through visitorMiddleware.
	panicReq := httptest.NewRequest(http.MethodGet, "/boom", nil)
	func() {
		defer func() { _ = recover() }()
		a.app.Router().ServeHTTP(httptest.NewRecorder(), panicReq)
	}()

	// With NoVisitorCookie: true, Sec-Fetch-Site arrival counts as a new anonymous visitor without setting a cookie.
	arrReq := httptest.NewRequest(http.MethodGet, "/arrive", nil)
	arrReq.Header.Set("Accept", "text/html")
	arrReq.Header.Set("User-Agent", "Mozilla/5.0 Visitor")
	arrReq.Header.Set("Sec-Fetch-Mode", "navigate")
	arrReq.Header.Set("Sec-Fetch-Site", "none")
	arrRec := httptest.NewRecorder()
	a.app.Router().ServeHTTP(arrRec, arrReq)
	if len(arrRec.Result().Cookies()) != 0 {
		t.Fatalf("NoVisitorCookie set cookie(s): %v", arrRec.Result().Cookies())
	}

	vis, _, err := a.tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, a.tel.Visitors())
	if err != nil {
		t.Fatal(err)
	}
	if vis.Affected != 1 {
		t.Fatalf("Affected after handler panic = %d, want 1", vis.Affected)
	}
	if vis.NewVisitors != 1 {
		t.Fatalf("NewVisitors with NoVisitorCookie arrival fallback = %d, want 1", vis.NewVisitors)
	}
}

func TestVisitorAnonymousResolvesTrustedProxyIP(t *testing.T) {
	trusted := clientip.ParseProxies([]string{"10.0.0.1"})

	// Untrusted peer spoofing X-Forwarded-For collapses to 1 unique anonymous visitor deterministically.
	untrustedApp := start(t, telemetry.Config{})
	untrustedApp.app.Router().Get("/landing", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for i := range 5 {
		req := httptest.NewRequest(http.MethodGet, "/landing", nil)
		req = req.WithContext(clientip.WithTrusted(req.Context(), trusted))
		req.RemoteAddr = "198.51.100.5:50001"
		req.Header.Set("User-Agent", "Mozilla/5.0 SameUA")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		untrustedApp.app.Router().ServeHTTP(httptest.NewRecorder(), req)
	}
	uVis, _, err := untrustedApp.tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, untrustedApp.tel.Visitors())
	if err != nil {
		t.Fatal(err)
	}
	if uVis.Anonymous != 1 {
		t.Fatalf("untrusted spoofed XFF Anonymous = %d, want 1", uVis.Anonymous)
	}

	// 20 distinct browsers behind the trusted proxy produce distinct fingerprints (vs 1 if RemoteAddr were used).
	trustedApp := start(t, telemetry.Config{})
	trustedApp.app.Router().Get("/landing", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for i := range 20 {
		req := httptest.NewRequest(http.MethodGet, "/landing", nil)
		req = req.WithContext(clientip.WithTrusted(req.Context(), trusted))
		req.RemoteAddr = "10.0.0.1:40001"
		req.Header.Set("User-Agent", "Mozilla/5.0 SameUA")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+10))
		trustedApp.app.Router().ServeHTTP(httptest.NewRecorder(), req)
	}
	tVis, _, err := trustedApp.tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, trustedApp.tel.Visitors())
	if err != nil {
		t.Fatal(err)
	}
	if tVis.Anonymous < 15 {
		t.Fatalf("trusted proxy XFF Anonymous = %d, want >= 15 (20 distinct clients)", tVis.Anonymous)
	}
}
