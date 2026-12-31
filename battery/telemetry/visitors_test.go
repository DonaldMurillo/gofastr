package telemetry_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/cache"
	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

func TestTelemetryDeployShapeWarnings(t *testing.T) {
	cases := []struct {
		name  string
		cfg   telemetry.Config
		shape deploy.Shape
		says  []string
	}{
		{name: "one persistent replica", cfg: telemetry.Config{Heartbeat: "https://hc.example.com/ping"}, shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}},
		{name: "ephemeral disk", shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, says: []string{"ephemeral disk loses"}},
		{name: "replicas with alerts", shape: deploy.Shape{Replicas: 3}, says: []string{"Each of the 3 replicas checks telemetry alerts"}},
		{name: "replicas without alerts", cfg: telemetry.Config{NoAlerts: true}, shape: deploy.Shape{Replicas: 3}},
		{name: "scaled to zero without a heartbeat", shape: deploy.Shape{Replicas: 1, ScaleToZero: true}},
		{name: "replicas on a shared disk", cfg: telemetry.Config{NoAlerts: true}, shape: deploy.Shape{Replicas: 2, Disk: deploy.Shared}, says: []string{"is on the shared disk"}},
		{name: "heartbeat scaled to zero", cfg: telemetry.Config{Heartbeat: "https://hc.example.com/ping"}, shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, says: []string{"heartbeat stops"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := start(t, tc.cfg)
			got := app.tel.CheckDeployShape(tc.shape)
			if len(got) != len(tc.says) {
				t.Fatalf("%+v, want %d findings", got, len(tc.says))
			}
			for i, f := range got {
				if f.Refuse || !strings.Contains(f.Problem, tc.says[i]) {
					t.Fatalf("finding %d: %+v, want a warning saying %q", i, f, tc.says[i])
				}
			}
		})
	}
}

func TestMCPToolsCarryListingHints(t *testing.T) {
	const read = `{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	for name, setup := range map[string]struct {
		dev string
		cfg telemetry.Config
	}{
		"opted in":    {"", telemetry.Config{EnableMCP: true}},
		"dev implied": {"1", telemetry.Config{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", setup.dev)
			t.Setenv("GOFASTR_ENV", "")
			seen := 0
			for _, tool := range start(t, setup.cfg).app.MCP.ListTools() {
				if !strings.HasPrefix(tool.Name, "telemetry_") {
					continue
				}
				seen++
				if raw, _ := json.Marshal(tool.Annotations); string(raw) != read {
					t.Errorf("%s: annotations %s, want %s", tool.Name, raw, read)
				}
			}
			if seen != 5 {
				t.Fatalf("saw %d telemetry tools, want 5", seen)
			}
		})
	}
}

type humanPrincipal struct{ id string }

func (h humanPrincipal) GetID() string { return h.id }

type svcPrincipal struct{ id string }

func (s svcPrincipal) GetID() string          { return s.id }
func (s svcPrincipal) IsServiceAccount() bool { return true }

func TestVisitorMiddlewareCountsUniqueNewAndAffectedWithoutStoringIDs(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	dir := t.TempDir()
	// Seed a deterministic 32-byte visitor key so Alice and Bob always land in
	// distinct HLL registers instead of randomly colliding across runs.
	fixedKey := make([]byte, 32)
	for i := range fixedKey {
		fixedKey[i] = byte(i + 1)
	}
	if err := os.WriteFile(filepath.Join(dir, "telemetry.key"), fixedKey, 0o600); err != nil {
		t.Fatal(err)
	}
	a := start(t, telemetry.Config{Dir: dir, EnableMCP: true, SampleRate: 1, Release: "rev-deadbeef"})

	// Route that sets an authenticated user downstream (the exact pattern auth middleware uses).
	a.app.Router().Get("/me/{who}", visitorTestHandler())
	simulateVisitorTraffic(t, a.app.Router())

	now := time.Now()
	vis, _, err := a.store.Visitors(now.Add(-time.Hour), now.Add(time.Minute), 5*time.Minute, a.tel.Visitors())
	if err != nil {
		t.Fatalf("Store.Visitors: %v", err)
	}
	// Exact counts prove deduplication (Alice twice) and exclusion (service, poll, bot).
	if vis.Accounts != 2 || vis.Anonymous != 1 || vis.Unique != 3 {
		t.Errorf("vis counts = (acct=%d, anon=%d, unique=%d), want (2, 1, 3)", vis.Accounts, vis.Anonymous, vis.Unique)
	}
	if vis.Services != 1 {
		t.Errorf("vis.Services = %d, want 1", vis.Services)
	}
	if vis.NewAccounts != 2 || vis.NewVisitors != 1 || vis.NewUsers != 3 {
		t.Errorf("vis new = (acct=%d, anon=%d, total=%d), want (2, 1, 3)", vis.NewAccounts, vis.NewVisitors, vis.NewUsers)
	}
	if vis.Affected != 1 {
		t.Errorf("vis.Affected = %d, want 1 (bob 500)", vis.Affected)
	}
	if vis.Arrivals != 1 {
		t.Errorf("vis.Arrivals = %d, want 1 (cross-site nav)", vis.Arrivals)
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
	// Anonymous browser navigation counts as arrival + new visitor without emitting a cookie by default.
	assertAnonBrowserArrivalNoDefaultCookie(t, h)
	// Polls and bots must not inflate unique/active users.
	poll := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	poll.Header.Set("X-Gofastr-Poll", "1")
	h.ServeHTTP(httptest.NewRecorder(), poll)

	bot := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	bot.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1)")
	h.ServeHTTP(httptest.NewRecorder(), bot)
}

func assertAnonBrowserArrivalNoDefaultCookie(t *testing.T, h http.Handler) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("default cookieless telemetry emitted unexpected cookie(s): %v", rec.Result().Cookies())
	}
}

func assertVisitorMCPResponses(t *testing.T, a appUnderTest) {
	t.Helper()
	// Verify MCP telemetry_stats exposes live p99, visitors, release, storage_bytes.
	stats := call(t, a, admin(), "telemetry_stats", nil)
	if stats["release"] != "rev-deadbeef" {
		t.Errorf("telemetry_stats release = %v, want rev-deadbeef", stats["release"])
	}
	vmap, _ := stats["visitors"].(map[string]any)
	if vmap == nil || vmap["unique"].(float64) != 3 || vmap["new"].(float64) != 3 ||
		vmap["affected"].(float64) != 1 || vmap["arrivals"].(float64) != 1 {
		t.Errorf("telemetry_stats visitors = %v, want unique=3 new=3 affected=1 arrivals=1", vmap)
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

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func assertDefaultTelemetryPreservesCache(t *testing.T) {
	t.Helper()
	a := start(t, telemetry.Config{})
	mem := cache.NewMemoryCache(cache.WithTTL(time.Minute))
	t.Cleanup(mem.Close)
	a.app.Router().Get("/cached-page", cache.CacheMiddleware(mem, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<h1>cached</h1>"))
	})))
	for i, want := range []string{"MISS", "HIT", "HIT"} {
		req := httptest.NewRequest(http.MethodGet, "/cached-page", nil)
		req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		rec := httptest.NewRecorder()
		a.app.Router().ServeHTTP(rec, req)
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("default telemetry emitted cookie on cached route: %v", rec.Result().Cookies())
		}
		if got := rec.Header().Get("X-Cache"); got != want {
			t.Fatalf("request %d X-Cache = %q, want %q", i, got, want)
		}
	}
}

func TestVisitorCookieOptInFlagsAndDefaultPreservesCache(t *testing.T) {
	assertDefaultTelemetryPreservesCache(t)

	opt := start(t, telemetry.Config{VisitorCookie: true})
	trusted := clientip.ParseProxies([]string{"10.0.0.1"})
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req = req.WithContext(clientip.WithTrusted(req.Context(), trusted))
	req.RemoteAddr = "10.0.0.1:44321"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	opt.app.Router().ServeHTTP(rec, req)
	seen := findCookie(rec.Result().Cookies(), "gf_seen")
	if seen == nil || seen.Value != "1" || !seen.HttpOnly || seen.SameSite != http.SameSiteLaxMode || !seen.Secure {
		t.Fatalf("proxied HTTPS gf_seen = %+v, want Value=1 HttpOnly SameSite=Lax Secure", seen)
	}

	plainReq := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	plainReq.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	plainReq.Header.Set("Accept", "text/html")
	plainRec := httptest.NewRecorder()
	opt.app.Router().ServeHTTP(plainRec, plainReq)
	if c := findCookie(plainRec.Result().Cookies(), "gf_seen"); c == nil || c.Secure {
		t.Fatalf("plain HTTP gf_seen = %+v, want Secure=false", c)
	}

	tlsReq := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	tlsReq.Header.Set("Accept", "text/html")
	tlsRec := httptest.NewRecorder()
	opt.app.Router().ServeHTTP(tlsRec, tlsReq)
	if c := findCookie(tlsRec.Result().Cookies(), "gf_seen"); c == nil || !c.Secure {
		t.Fatalf("direct TLS gf_seen = %+v, want Secure=true", c)
	}
}

func TestNoVisitorTrackingDisablesFilesAndCookie(t *testing.T) {
	dir := t.TempDir()
	a := start(t, telemetry.Config{Dir: dir, NoVisitorTracking: true, VisitorCookie: true})
	if a.tel.Visitors() != nil {
		t.Fatal("NoVisitorTracking=true still initialized VisitorTracker")
	}
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	a.app.Router().ServeHTTP(rec, req)
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("NoVisitorTracking=true emitted cookie: %v", rec.Result().Cookies())
	}
	_ = a.app.Shutdown(context.Background())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == "telemetry.key" || name == "visitors.bloom" || strings.HasPrefix(name, "visitors-") {
			t.Fatalf("NoVisitorTracking=true created visitor file %q", name)
		}
	}
}

func assertCorruptTriageQuarantined(t *testing.T, name string, content []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "triage.json"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	app := framework.NewApp()
	app.SetLogger(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	tel := telemetry.New(telemetry.Config{Dir: dir, NoAlerts: true})
	app.RegisterPlugin(tel)
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("plugin Init failed on %s triage.json: %v", name, err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	if !strings.Contains(logBuf.String(), "quarantined") {
		t.Fatalf("expected warning log about quarantined triage.json, got %q", logBuf.String())
	}
	if err := tel.Triage().Set("0123456789abcdef", itel.IssueResolved, "v1", 0, time.Now()); err != nil {
		t.Fatalf("Triage.Set after recovery failed: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "triage.json.corrupt.") {
			return
		}
	}
	t.Fatalf("bad triage.json was not quarantined in %s", dir)
}

func TestPluginStartsWhenTriageFileIsCorruptOrEmpty(t *testing.T) {
	for name, content := range map[string][]byte{
		"zero-byte": nil,
		"corrupt":   []byte(`{not-json`),
		"null":      []byte(`null`),
	} {
		t.Run(name, func(t *testing.T) {
			assertCorruptTriageQuarantined(t, name, content)
		})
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
	// Do NOT wrap routes with a second middleware.Tracing(); start() already installs it.
	a.app.Router().Get("/poll-db", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, child := otel.Tracer("test").Start(r.Context(), "db.query")
		child.SetAttributes(attribute.String("error.type", "db_timeout"))
		child.SetStatus(codes.Error, "")
		child.End()
		close(pollChildDone)
		<-releasePoll
		w.WriteHeader(http.StatusOK)
	}))
	a.app.Router().Get("/poll-log", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.app.Logger().ErrorContext(r.Context(), "poll failed", "error_code", "poll_log_timeout")
		close(pollChildDone)
		<-releasePoll
		w.WriteHeader(http.StatusOK)
	}))
	a.app.Router().Get("/checkout-500", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = handler.SetUser(r.Context(), "u-buyer")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	a.app.Router().Get("/checkout-overflow", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = handler.SetUser(r.Context(), "u-overflow")
		// 512 successful spans fill the collector buffer, then a dropped successful
		// parent wraps a failed nested child span.
		for range 512 {
			_, sp := otel.Tracer("test").Start(r.Context(), "ok.step")
			sp.End()
		}
		pctx, parent := otel.Tracer("test").Start(r.Context(), "dropped.parent")
		_, nested := otel.Tracer("test").Start(pctx, "nested.db")
		nested.SetAttributes(attribute.String("error.type", "nested_db_timeout"))
		nested.SetStatus(codes.Error, "")
		nested.End()
		parent.End()
		w.WriteHeader(http.StatusInternalServerError)
	}))

	// 1. Sibling child span on shared trace ID must not contaminate /checkout-500.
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

	// 2. Sibling log-only error (no child span) on shared trace ID must not contaminate /checkout-500.
	logTrace := "11112222333344445555666677778888"
	pollChildDone = make(chan struct{})
	releasePoll = make(chan struct{})
	done = make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/poll-log", nil)
		req.Header.Set("X-Gofastr-Poll", "1")
		req.Header.Set("Traceparent", "00-"+logTrace+"-cccc111111111111-01")
		a.app.Router().ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-pollChildDone
	reqLog := httptest.NewRequest(http.MethodGet, "/checkout-500", nil)
	reqLog.Header.Set("Traceparent", "00-"+logTrace+"-dddd222222222222-01")
	a.app.Router().ServeHTTP(httptest.NewRecorder(), reqLog)
	close(releasePoll)
	<-done

	wrongLog := itel.IssueID(itel.TraceSummary{Route: "GET /checkout-500", Status: http.StatusInternalServerError, Err: "poll_log_timeout"})
	logCounts, err := a.tel.Reader().IssuesAffected(time.Time{}, time.Time{}, []string{wrongLog}, a.tel.Visitors())
	if err != nil {
		t.Fatalf("IssuesAffected log: %v", err)
	}
	if logCounts[wrongLog] != 0 {
		t.Fatalf("sibling log error contaminated checkout: got %d, want 0", logCounts[wrongLog])
	}

	// 3. Nested overflow error whose successful parent was dropped stays attributed to /checkout-overflow.
	a.app.Router().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/checkout-overflow", nil))
	wantOverflow := itel.IssueID(itel.TraceSummary{Route: "GET /checkout-overflow", Status: http.StatusInternalServerError, Err: "nested_db_timeout"})
	ovCounts, err := a.tel.Reader().IssuesAffected(time.Time{}, time.Time{}, []string{wantOverflow}, a.tel.Visitors())
	if err != nil {
		t.Fatalf("IssuesAffected overflow: %v", err)
	}
	if ovCounts[wantOverflow] != 1 {
		t.Fatalf("nested overflow error lost attribution: got %d, want 1", ovCounts[wantOverflow])
	}
}

func TestVisitorPanicFinalizesAccountingAndNoCookieArrivalFallback(t *testing.T) {
	// App WITHOUT battery/log so panics genuinely unwind past visitorMiddleware.
	dir := t.TempDir()
	tel := telemetry.New(telemetry.Config{Dir: dir, NoAlerts: true, SampleRate: 1})
	app := framework.NewApp()
	app.Use(middleware.Tracing())
	app.RegisterPlugin(tel)
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })

	app.Router().Get("/boom", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = handler.SetUser(r.Context(), "u-panic")
		panic("boom")
	}))
	app.Router().Get("/arrive", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// framework.NewApp() installs Recover outside Tracing and visitorMiddleware
	// (no battery/log inner recovery), so the panic genuinely unwinds past
	// serveVisitor's defer before outer Recover converts it to 500.
	boomRec := httptest.NewRecorder()
	app.Router().ServeHTTP(boomRec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if boomRec.Code != http.StatusInternalServerError {
		t.Fatalf("/boom status = %d, want 500 from outer recovery", boomRec.Code)
	}

	// By default (VisitorCookie: false), Sec-Fetch-Site arrival counts as a new anonymous visitor without setting a cookie.
	arrReq := httptest.NewRequest(http.MethodGet, "/arrive", nil)
	arrReq.Header.Set("Accept", "text/html")
	arrReq.Header.Set("User-Agent", "Mozilla/5.0 Visitor")
	arrReq.Header.Set("Sec-Fetch-Mode", "navigate")
	arrReq.Header.Set("Sec-Fetch-Site", "none")
	arrRec := httptest.NewRecorder()
	app.Router().ServeHTTP(arrRec, arrReq)
	if len(arrRec.Result().Cookies()) != 0 {
		t.Fatalf("default cookieless mode set cookie(s): %v", arrRec.Result().Cookies())
	}

	vis, _, err := tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, tel.Visitors())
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

	countXFFVisitors := func(remoteAddr string, n, baseOctet int) int64 {
		h := start(t, telemetry.Config{})
		h.app.Router().Get("/landing", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		for i := range n {
			req := httptest.NewRequest(http.MethodGet, "/landing", nil)
			req = req.WithContext(clientip.WithTrusted(req.Context(), trusted))
			req.RemoteAddr = remoteAddr
			req.Header.Set("User-Agent", "Mozilla/5.0 SameUA")
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+baseOctet))
			h.app.Router().ServeHTTP(httptest.NewRecorder(), req)
		}
		vis, _, err := h.tel.Reader().Visitors(time.Now().Add(-time.Hour), time.Now().Add(time.Minute), time.Minute, h.tel.Visitors())
		if err != nil {
			t.Fatal(err)
		}
		return vis.Anonymous
	}

	// Untrusted peer spoofing X-Forwarded-For collapses to 1 unique anonymous visitor deterministically.
	if got := countXFFVisitors("198.51.100.5:50001", 5, 1); got != 1 {
		t.Fatalf("untrusted spoofed XFF Anonymous = %d, want 1", got)
	}

	// 20 distinct browsers behind the trusted proxy produce distinct fingerprints (vs 1 if RemoteAddr were used).
	if got := countXFFVisitors("10.0.0.1:40001", 20, 10); got < 15 {
		t.Fatalf("trusted proxy XFF Anonymous = %d, want >= 15 (20 distinct clients)", got)
	}
}

func browserRequest(method, path string, headers ...string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

func TestVisitorCookieIsSetOnlyOnAFirstHTMLGet(t *testing.T) {
	a := start(t, telemetry.Config{VisitorCookie: true})
	for name, c := range map[string]struct {
		req  *http.Request
		want bool
	}{
		"a form post":               {browserRequest(http.MethodPost, "/orders/42", "Accept", "text/html"), false},
		"a fetch for JSON":          {browserRequest(http.MethodGet, "/orders/42", "Accept", "application/json"), false},
		"a browser seen before":     {browserRequest(http.MethodGet, "/orders/42", "Accept", "text/html", "Cookie", "gf_seen=1"), false},
		"a cookie of another value": {browserRequest(http.MethodGet, "/orders/42", "Accept", "text/html", "Cookie", "gf_seen=0"), true},
		"a document with no Accept": {browserRequest(http.MethodGet, "/orders/42", "Sec-Fetch-Dest", "document"), true},
	} {
		rec := httptest.NewRecorder()
		a.app.Router().ServeHTTP(rec, c.req)
		if got := findCookie(rec.Result().Cookies(), "gf_seen") != nil; got != c.want {
			t.Errorf("%s: gf_seen set = %v, want %v", name, got, c.want)
		}
	}
}

func TestQuietPathsAndPostsAreNotArrivals(t *testing.T) {
	a := start(t, telemetry.Config{QuietPaths: []string{"/quiet/"}})
	a.app.Router().Get("/quiet/{page}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	counts := func() [2]int64 {
		now := time.Now()
		vis, _, err := a.store.Visitors(now.Add(-time.Hour), now.Add(time.Minute), 5*time.Minute, a.tel.Visitors())
		if err != nil {
			t.Fatalf("Store.Visitors: %v", err)
		}
		return [2]int64{vis.Unique, vis.Arrivals}
	}
	for _, step := range []struct {
		method, path string
		want         [2]int64
	}{
		{http.MethodGet, "/quiet/page", [2]int64{0, 0}},
		{http.MethodPost, "/orders/42", [2]int64{1, 0}},
		{http.MethodGet, "/orders/42", [2]int64{1, 1}},
	} {
		a.app.Router().ServeHTTP(httptest.NewRecorder(), browserRequest(step.method, step.path, "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Site", "cross-site"))
		if got := counts(); got != step.want {
			t.Fatalf("after %s %s: unique and arrivals = %v, want %v", step.method, step.path, got, step.want)
		}
	}
}
