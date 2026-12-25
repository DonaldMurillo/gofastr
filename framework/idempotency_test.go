package framework

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// The default idempotency store is per process: beside a fanout (several
// replicas) the app warns that a retry on another replica runs again.
func TestIdempotencyMemoryStoreWarnsWithFanout(t *testing.T) {
	for name, tc := range map[string]struct {
		opts []AppOption
		warn bool
	}{
		"memory + fanout": {[]AppOption{WithIdempotency(middleware.IdempotencyConfig{}), WithFanout(fanout.NewInProcess())}, true},
		"memory alone":    {[]AppOption{WithIdempotency(middleware.IdempotencyConfig{})}, false},
		"own store":       {[]AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: middleware.NewMemoryIdempotencyStore(0)}), WithFanout(fanout.NewInProcess())}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			NewApp(append([]AppOption{WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))}, tc.opts...)...)
			checkEq(t, strings.Contains(logs.String(), "IdempotencyConfig.Store"), tc.warn, logs.String())
		})
	}
}

func idemPrincipal(*http.Request) string { return "user-1" }

// opaqueClaimStore implements IdempotencyStore only: no InFlightTTL.
type opaqueClaimStore struct{}

func (opaqueClaimStore) Begin(context.Context, string, string) (*middleware.IdempotentResponse, bool, error) {
	return nil, false, nil
}
func (opaqueClaimStore) Finish(context.Context, string, string, *middleware.IdempotentResponse) error {
	return nil
}

// shortClaimStore reports an in-flight TTL shorter than the budget.
type shortClaimStore struct{ opaqueClaimStore }

func (shortClaimStore) InFlightTTL() time.Duration { return 30 * time.Second }

func idemTTL(app *App) time.Duration {
	return app.idempotency.Store.(middleware.InFlightTTLStore).InFlightTTL()
}

func mountSlowExportRoute(app *App, budget time.Duration) {
	app.Router().Post("/exports", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	app.Router().SetRouteTimeout(http.MethodPost, "/exports", budget)
}

func TestAppSizesDefaultIdempotencyInFlightTTL(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: 90 * time.Second}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	ts, ok := app.idempotency.Store.(middleware.InFlightTTLStore)
	wantTrue(t, ok, "the App's default store does not report its in-flight TTL")
	wantEq(t, ts.InFlightTTL(), 90*time.Second+idempotencyInFlightSlack, "90s budget + slack")
	// An unset RequestTimeout still enforces the 30s default in the
	// default chain, so the claim is sized past THAT; only a disabled
	// deadline leaves the store's own default in place.
	app = NewApp(WithConfig(AppConfig{}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	wantEq(t, idemTTL(app), defaultRequestTimeout+idempotencyInFlightSlack, "default budget + slack")
	app = NewApp(WithConfig(AppConfig{DisableRequestTimeout: true}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	wantEq(t, idemTTL(app), 30*time.Second)
}

func TestIdempotencyOptionBuildsPerAppStore(t *testing.T) {
	option := WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal})
	first := NewApp(option, WithConfig(AppConfig{RequestTimeout: time.Minute}))
	second := NewApp(option, WithConfig(AppConfig{RequestTimeout: 2 * time.Minute}))
	wantFalse(t, first.idempotency == second.idempotency || first.idempotency.Store == second.idempotency.Store, "reusing an AppOption shares the default idempotency store between apps")
	wantEq(t, idemTTL(second), 2*time.Minute+idempotencyInFlightSlack)
}

func TestAppChecksIdempotencyTTLEdgeCases(t *testing.T) {
	for _, ttl := range []time.Duration{29 * time.Second, 30 * time.Second, 31 * time.Second} {
		app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: middleware.NewMemoryIdempotencyStore(time.Hour, middleware.WithMemoryIdempotencyInFlightTTL(ttl))}))
		err := app.checkIdempotencyInFlightTTL()
		wantTruef(t, (err != nil) == (ttl <= defaultRequestTimeout), "TTL=%v budget=%v: err=%v", ttl, defaultRequestTimeout, err)
	}
}

func TestAppRefusesIdempotencyClaimOutlivedByRequestTimeout(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: time.Minute}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: shortClaimStore{}}))
	err := app.Start("127.0.0.1:0")
	if err == nil {
		app.Shutdown(context.Background())
		t.Fatal("Start accepted an in-flight TTL the request budget outlives")
	}
	for _, want := range []string{"30s", "1m0s", "in-flight TTL"} {
		wantErrContains(t, err, want)
	}
}

// The default chain still enforces its 30s deadline when
// RequestTimeout is unset, so a 30s claim is refused there too — the
// check must read the enforced budget, not the configured field.
func TestAppRefusesShortClaimAgainstDefaultBudget(t *testing.T) {
	app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: shortClaimStore{}}))
	if err := app.Start("127.0.0.1:0"); err == nil {
		app.Shutdown(context.Background())
		t.Fatal("Start accepted a 30s in-flight TTL against the enforced 30s default deadline")
	}
}

func TestAppWarnsOnUncheckedIdempotencyInFlightTTL(t *testing.T) {
	run := func(cfg AppConfig, store middleware.IdempotencyStore) string {
		var logs strings.Builder
		app := NewApp(WithConfig(cfg), WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: store}))
		_, stop := startOnRandomPort(t, app)
		stop()
		return logs.String()
	}
	wantContains(t, run(AppConfig{RequestTimeout: time.Minute}, opaqueClaimStore{}), "does not report")
	wantContains(t, run(AppConfig{DisableRequestTimeout: true}, shortClaimStore{}), "DisableRequestTimeout")
	wantContains(t, run(AppConfig{DisableRequestTimeout: true}, opaqueClaimStore{}), "does not report")
}

type principalTestKey struct{}

// The idempotency principal keys cache entries per user. An
// unauthenticated request shares the "anon" namespace deliberately: an
// anonymous response carries no per-user data, and refusing to cache it
// would drop retry protection exactly where duplicate submits happen.
func TestOwnerPrincipalKeysPerUser(t *testing.T) {
	// The extractor is process-global. Restoring the PREVIOUS one, not
	// nil, is the difference between a self-contained test and one that
	// silently unauthenticates whatever runs after it, the same trap
	// framework/crud's installSecurityOwnerExtractor documents.
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		v, ok := ctx.Value(principalTestKey{}).(string)
		return v, ok
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	checkEq(t, ownerPrincipal(req), "anon")
	checkEq(t, ownerPrincipal(req.WithContext(context.WithValue(req.Context(), principalTestKey{}, "u-42"))), "u-42")
}

// A route or group budget longer than RequestTimeout (Router.SetTimeout,
// SetRouteTimeout) is the deadline its handler is enforced under, so the
// in-flight claim must outlive that too: the check Start runs refuses the
// pair, naming both values, rather than let a retry run the handler a second
// time while the first is still inside its budget.
func TestIdempotencyClaimOutlivesRouteBudget(t *testing.T) {
	const routeBudget = 30 * time.Second
	app := NewApp(WithConfig(AppConfig{RequestTimeout: time.Second}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	mountSlowExportRoute(app, routeBudget)
	ttl := idemTTL(app)
	err := app.checkIdempotencyInFlightTTL()
	wantFalsef(t, ttl <= routeBudget && err == nil,
		"SECURITY: the in-flight TTL (%v) does not outlive the %v route budget and the startup check accepted it", ttl, routeBudget)
	for _, want := range []string{routeBudget.String(), "in-flight TTL"} {
		wantErrContains(t, err, want)
	}
}

// A claim that outlives every budget, the app-wide one and the longest route
// one, is accepted; an inert key (no route has it) is not a budget.
func TestIdempotencyClaimOutlivesEveryBudget(t *testing.T) {
	app := NewApp(
		WithConfig(AppConfig{RequestTimeout: time.Second}),
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: middleware.NewMemoryIdempotencyStore(time.Hour, middleware.WithMemoryIdempotencyInFlightTTL(time.Minute))}),
	)
	mountSlowExportRoute(app, 30*time.Second)
	app.Router().SetRouteTimeout(http.MethodGet, "/never-registered", time.Hour)
	mustf(t, app.checkIdempotencyInFlightTTL(), "a claim longer than every enforced budget was refused")
}

func expectBatteryBudgetRefusal(t *testing.T, app *App, run func() error, label string) {
	t.Helper()
	app.RegisterBattery(&stubBattery{name: "budget", initFn: func(a *App) error { mountSlowExportRoute(a, 11*time.Minute); return nil }})
	stopped := make(chan error, 1)
	go func() { stopped <- run() }()
	select {
	case err := <-stopped:
		wantErrContains(t, err, "11m0s")
	case <-time.After(10 * time.Second):
		_ = app.Shutdown(context.Background())
		t.Fatalf("SECURITY: %s served a route with an 11-minute battery budget behind the default idempotency claim", label)
	}
}

// The check runs after the batteries' Init registered their routes, so a
// budget set there is refused and not served behind the default claim.
func TestIdempotencyCheckSeesBatteryBudgets(t *testing.T) {
	app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	expectBatteryBudgetRefusal(t, app, func() error { return app.Start("127.0.0.1:0") }, "Start")
}

// The check is the host's whatever serves: a services host that opens no
// listener is refused the same pair.
func TestIdempotencyCheckRunsForServicesHost(t *testing.T) {
	app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}), WithConfig(AppConfig{DisableSignalHandling: true}))
	expectBatteryBudgetRefusal(t, app, func() error { return app.Run(context.Background(), ServicesHost()) }, "Run on a services host")
}

// The start hooks register routes too. Under interactive setup they run
// after the listener is up, so the check runs again before the app is
// ready: a route a hook gives a long budget keeps it from going ready.
func TestIdempotencyCheckSeesDeferredStartRoutes(t *testing.T) {
	app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}), WithConfig(AppConfig{DisableSignalHandling: true}))
	app.OnStart(func(context.Context) error { mountSlowExportRoute(app, 11*time.Minute); return nil })
	app.shutdownMu.Lock()
	app.startDeferred()
	app.shutdownMu.Unlock()
	select {
	case <-app.ServicesReady():
		t.Fatal("SECURITY: the app went ready with a start hook's 11-minute route behind the default idempotency claim")
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = app.Shutdown(ctx)
}

// With the request timeout disabled no deadline is enforced, so a route
// budget is not checked against the claim, as before.
func TestIdempotencyTimeoutDisabledSkipsCheck(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{DisableRequestTimeout: true}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	mountSlowExportRoute(app, time.Hour)
	mustf(t, app.checkIdempotencyInFlightTTL(), "a route budget was enforced as a deadline with the request timeout disabled")
}

type idemUserKey struct{}

func scopedIdemMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), idemUserKey{}, "u1")
		if s, ok := r.Header["X-Test-Scopes"]; ok {
			var held []string
			if s[0] != "" {
				held = strings.Split(s[0], ",")
			}
			ctx = access.WithHeldScopes(ctx, held)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func assertIdemReply(t *testing.T, label string, rr *httptest.ResponseRecorder, wantReplay bool, wantBody string) {
	t.Helper()
	gotReplay := rr.Header().Get("Idempotent-Replay") == "true"
	wantEq(t, gotReplay, wantReplay, label+" replay")
	if wantBody != "" {
		wantEq(t, rr.Body.String(), wantBody, label+" body")
	}
}

// A session and a narrower API token of the same user send one
// Idempotency-Key, path and body. The token must not get the session's
// stored response: that would hand it what its scopes do not allow. A
// retry under the same scopes still replays, in any scope order.
func TestIdemReplayKeyedOnHeldScopes(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		id, ok := ctx.Value(idemUserKey{}).(string)
		return id, ok && id != ""
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Use(scopedIdemMiddleware)
	var calls int32
	a.Router().Post("/a2a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = io.Copy(io.Discard, r.Body)
		held, scoped := access.HeldScopes(r.Context())
		body := "session-artifacts"
		if scoped {
			body = "scoped-" + strings.Repeat("x", len(held))
		}
		_, _ = w.Write([]byte(body))
	}))
	send := func(scopes *string) *httptest.ResponseRecorder {
		opts := []reqOpt{withJSON(), withHeader("Idempotency-Key", "list-1")}
		if scopes != nil {
			opts = append(opts, withHeader("X-Test-Scopes", *scopes))
		}
		return serveReq(t, a.Router(), http.MethodPost, "/a2a", `{"method":"ListTasks"}`, opts...)
	}
	send(nil)
	assertIdemReply(t, "narrow token", send(new("tasks:read")), false, "scoped-x")
	assertIdemReply(t, "empty-scope token", send(new("")), false, "")
	assertIdemReply(t, "two-scope token", send(new("b,a")), false, "")
	assertIdemReply(t, "reordered scopes", send(new("a,b")), true, "scoped-xx")
	assertIdemReply(t, "session retry", send(nil), true, "session-artifacts")
	wantEq(t, calls, 4, "handler calls")
}

// TestIdempotencyDefaultStoreBounded: with MaxStoreEntries set through the
// app wiring, a flood of unique keys evicts the oldest cached response — the
// evicted key re-executes instead of replaying — while a still-resident key
// keeps replaying. Without the bound, every unique attacker-minted key would
// stay resident for the 24h TTL.
func TestIdempotencyDefaultStoreBounded(t *testing.T) {
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{MaxStoreEntries: 2}))
	var calls int32
	withTestRoute(a, &calls, http.StatusCreated, "ok")
	send := func(key string) *httptest.ResponseRecorder {
		return serveReq(t, a.Router(), http.MethodPost, "/r", `{"q":1}`, withJSON(), withHeader("Idempotency-Key", key))
	}
	for _, k := range []string{"k1", "k2", "k3", "k4"} {
		wantStatus(t, send(k), http.StatusCreated)
	}
	assertIdemReply(t, "evicted k1", send("k1"), false, "")
	wantEq(t, calls, 5, "calls after evicted k1")
	assertIdemReply(t, "resident k4", send("k4"), true, "")
	wantEq(t, calls, 5, "calls after resident k4")
}

// A streaming handler may flush from a ticker goroutine while it writes.
// The request timeout serializes both for the wrappers outside it, and
// Idempotency mounts inside it, so its recorder needs a lock of its own:
// without one the flush drops the recorded body under a write. Only the
// race detector sees that reliably, and CI races this package.
func TestIdempotencyFlushWhileWriting(t *testing.T) {
	const line = "0123456789"
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Router().Post("/stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(line))
		flushed := make(chan struct{})
		go func() {
			defer close(flushed)
			for range 50 {
				_ = http.NewResponseController(w).Flush()
			}
		}()
		for range 200 {
			_, _ = w.Write([]byte(line))
		}
		<-flushed
	}))
	want := strings.Repeat(line, 201)
	for range 20 {
		rec := serveReq(t, a.Router(), http.MethodPost, "/stream", nil, withHeader("Idempotency-Key", "k"))
		wantEq(t, rec.Body.String(), want)
	}
}

// Two goroutines may both make the first write, with no WriteHeader
// before them. One of them sends the status, and both are recorded.
func TestIdempotencyFirstWritesAtOnce(t *testing.T) {
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Router().Post("/pair", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var both sync.WaitGroup
		for _, part := range []string{"a", "b"} {
			both.Go(func() { _, _ = w.Write([]byte(part)) })
		}
		both.Wait()
	}))
	for i := range 20 {
		send := func() string {
			return serveReq(t, a.Router(), http.MethodPost, "/pair", nil, withHeader("Idempotency-Key", strconv.Itoa(i))).Body.String()
		}
		sent, replayed := send(), send()
		wantFalsef(t, len(sent) != 2 || sent != replayed, "the client got %q and the retry %q", sent, replayed)
	}
}

type hijackableRecorder struct{ *httptest.ResponseRecorder }

func (hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

// Every method reads or sets what a write on another goroutine does, so
// each takes the recorder's lock. Only the race detector sees one that
// does not, and CI races this package but not core/middleware.
func TestIdempotencyWriteDuringEachCall(t *testing.T) {
	for name, call := range map[string]func(http.ResponseWriter){
		"WriteHeader": func(w http.ResponseWriter) { w.WriteHeader(http.StatusCreated) },
		"Write":       func(w http.ResponseWriter) { _, _ = w.Write([]byte("x")) },
		"Flush":       func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() },
		"Hijack":      func(w http.ResponseWriter) { _, _, _ = http.NewResponseController(w).Hijack() },
	} {
		t.Run(name, func(t *testing.T) {
			h := middleware.Idempotency(middleware.IdempotencyConfig{
				Store:     middleware.NewMemoryIdempotencyStore(time.Hour),
				Principal: func(*http.Request) string { return "u" },
			})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				written := make(chan struct{})
				go func() {
					defer close(written)
					_, _ = w.Write([]byte("x"))
				}()
				call(w)
				<-written
			}))
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Header.Set("Idempotency-Key", "k")
			h.ServeHTTP(hijackableRecorder{httptest.NewRecorder()}, req)
		})
	}
}

// One credential whose server-side active tenant switches from A to B
// resends the same Idempotency-Key, path and body. Tenant B's write must
// run and answer for B; a retry inside B replays B's response, and a
// request with no tenant still caches on its own.
func TestIdempotencyKeyCarriesTenant(t *testing.T) {
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	a.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id := r.Header.Get("X-Test-Active-Tenant"); id != "" {
				r = r.WithContext(tenant.SetTenantID(r.Context(), id))
			}
			next.ServeHTTP(w, r)
		})
	})
	var calls int32
	a.Router().Post("/orders", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("tenant=" + tenant.GetTenantID(r.Context())))
	}))
	send := func(tenantID string) *httptest.ResponseRecorder {
		opts := []reqOpt{withJSON(), withHeader("Authorization", "Bearer same-credential"), withHeader("Idempotency-Key", "order-1")}
		if tenantID != "" {
			opts = append(opts, withHeader("X-Test-Active-Tenant", tenantID))
		}
		return serveReq(t, a.Router(), http.MethodPost, "/orders", `{"sku":1}`, opts...)
	}
	rrA := send("A")
	wantStatus(t, rrA, http.StatusCreated)
	wantEq(t, rrA.Body.String(), "tenant=A")
	assertIdemReply(t, "tenant B", send("B"), false, "tenant=B")
	assertIdemReply(t, "tenant B retry", send("B"), true, "tenant=B")
	wantEq(t, calls, 2, "calls after A+B")
	send("")
	assertIdemReply(t, "no-tenant retry", send(""), true, "tenant=")
	wantEq(t, calls, 3, "calls after no-tenant")
}

// postTimedOut sends attempts with one Idempotency-Key through app's
// default chain: the first must be answered 504 by the timeout
// middleware; the retry is repeated while the abandoned first attempt
// still holds its claim (409) and returned once it is settled.
func postTimedOut(t *testing.T, app *App) (retry *http.Response, body string) {
	t.Helper()
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	post := func() (*http.Response, string) {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/charge", strings.NewReader(`{"amount":100}`))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(middleware.IdempotencyKeyHeader, "charge-1")
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	first, _ := post()
	wantEq(t, first.StatusCode, http.StatusGatewayTimeout, "first attempt status")
	deadline := time.Now().Add(5 * time.Second)
	for {
		retry, body = post()
		if retry.StatusCode != http.StatusConflict || time.Now().After(deadline) {
			return retry, body
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestIdempotencyDoesNotCacheUnwrittenResponseAfterTimeout(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: 100 * time.Millisecond}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	var runs, charged atomic.Int32
	app.Router().Post("/charge", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if runs.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		charged.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"charged":true}`))
	}))
	retry, body := postTimedOut(t, app)
	wantFalsef(t, retry.Header.Get("Idempotent-Replay") == "true" || retry.StatusCode != http.StatusCreated || charged.Load() != 1,
		"retry = %d %q replay=%q runs=%d charged=%d", retry.StatusCode, body, retry.Header.Get("Idempotent-Replay"), runs.Load(), charged.Load())
}

func TestIdempotencyReplaysLateWritten2xxAfterTimeout(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: 100 * time.Millisecond}), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}))
	var charged atomic.Int32
	app.Router().Post("/charge", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		charged.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"charged":true}`))
	}))
	retry, body := postTimedOut(t, app)
	wantFalsef(t, retry.StatusCode != http.StatusCreated || retry.Header.Get("Idempotent-Replay") != "true" || body != `{"charged":true}`,
		"retry = %d %q, Idempotent-Replay=%q; want the first attempt's 201 replayed", retry.StatusCode, body, retry.Header.Get("Idempotent-Replay"))
	wantEq(t, charged.Load(), 1)
}

// withTestRoute mounts a single POST handler that increments a counter
// and returns the supplied response so a test can probe replay vs.
// re-execution.
func withTestRoute(a *App, counter *int32, status int, body string) {
	a.Router().Post("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(counter, 1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestWithIdempotency_OmittedMeansNoExtraMiddleware(t *testing.T) {
	a := NewApp()
	var calls int32
	withTestRoute(a, &calls, http.StatusCreated, "ok")
	for range 2 {
		serveReq(t, a.Router(), http.MethodPost, "/r", "{}", withHeader("Idempotency-Key", "x"))
	}
	wantEq(t, calls, 2)
}

func TestWithIdempotency_RepliesCachedResponse(t *testing.T) {
	a := NewApp(WithIdempotency(middleware.IdempotencyConfig{}))
	var calls int32
	withTestRoute(a, &calls, http.StatusCreated, `{"id":99}`)
	send := func() *httptest.ResponseRecorder {
		return serveReq(t, a.Router(), http.MethodPost, "/r", `{"q":1}`, withJSON(), withHeader("Idempotency-Key", "stable-key"))
	}
	wantStatus(t, send(), http.StatusCreated)
	second := send()
	wantStatus(t, second, http.StatusCreated)
	assertIdemReply(t, "replay", second, true, "")
	wantEq(t, calls, 1)
}

// WithIdempotency mounts innermost (router.UseInner), outside the default
// chain, so it keeps working when the defaults are switched off.
func TestIdempotencyWorksWithoutDefaults(t *testing.T) {
	a := NewApp(WithoutDefaultMiddleware(), WithIdempotency(middleware.IdempotencyConfig{}))
	var calls int32
	withTestRoute(a, &calls, http.StatusCreated, "ok")
	for range 2 {
		serveReq(t, a.Router(), http.MethodPost, "/r", "{}", withHeader("Idempotency-Key", "k"))
	}
	wantEq(t, calls, 1)
}

// Compile-time assertion that router.Middleware is the adapter shape
// the wiring uses, guards against accidental refactor.
var _ router.Middleware = router.Middleware(middleware.Idempotency(middleware.IdempotencyConfig{}))
