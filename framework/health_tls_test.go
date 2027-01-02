package framework

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/slowquery"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func debugApp(opts ...AppOption) *App {
	app := NewApp(opts...)
	app.registerDebugEndpoints()
	return app
}

// With WithDebugAuthorize installed, the custom predicate decided alone:
// an API token an operator minted for "customers:read" read the pid,
// memory layout and goroutine stacks whenever the predicate admitted its
// owner. A scope-restricted caller must also hold access.RoleScope("admin")
// before the predicate runs, as the default role gate already requires.
func TestDebugAuthorizeNarrowsByScope(t *testing.T) {
	app := debugApp(WithDebugAuthorize(func(ctx context.Context) bool { u, _ := handler.GetUser(ctx); return u == "ops" }))
	ops := handler.SetUser(context.Background(), "ops")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"session", ops, http.StatusOK},
		{"token for customers:read", access.WithHeldScopes(ops, []string{"customers:read"}), http.StatusForbidden},
		{"empty-scoped token", access.WithHeldScopes(ops, nil), http.StatusForbidden},
		{"token for role:ops", access.WithHeldScopes(ops, []string{"role:ops"}), http.StatusForbidden},
		{"token for role:admin", access.WithHeldScopes(ops, []string{"role:admin"}), http.StatusOK},
		{"token for *:*", access.WithHeldScopes(ops, []string{"*:*"}), http.StatusOK},
	} {
		for _, path := range []string{"/.debug/stats", "/.debug/goroutineleak"} {
			checkEq(t, debugStatus(app, path, tc.ctx), tc.want, tc.name+" "+path)
		}
	}
}

type debugRoleUser struct{ roles []string }

func (u debugRoleUser) GetRoles() []string { return u.roles }

func debugStatus(app *App, path string, ctx context.Context) int {
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	return rec.Code
}

// /.debug/stats and /.debug/goroutineleak carry the pid, memory layout and
// every leaked goroutine's stack. Any signed-in user, a self-registered
// account included, used to get them. They now need the admin role.
func TestDebugEndpointsNeedAdminRole(t *testing.T) {
	app := debugApp()
	bg := context.Background()
	member := handler.SetUser(bg, debugRoleUser{roles: []string{"member"}})
	admin := handler.SetUser(bg, debugRoleUser{roles: []string{"admin"}})
	viaAccess := access.WithRoles(handler.SetUser(bg, "u-9"), []string{"admin"})
	embedded := fembed.WithGrant(admin, fembed.Grant{})
	for _, p := range []string{"/.debug/stats", "/.debug/goroutineleak"} {
		checkEq(t, debugStatus(app, p, bg), http.StatusUnauthorized, p+" anonymous")
		checkEq(t, debugStatus(app, p, handler.SetUser(bg, nil)), http.StatusUnauthorized, p+" nil user")
		checkEq(t, debugStatus(app, p, member), http.StatusForbidden, p+" non-admin")
		checkEq(t, debugStatus(app, p, embedded), http.StatusForbidden, p+" embed grant")
		for name, ctx := range map[string]context.Context{"GetRoles": admin, "access roles": viaAccess} {
			got := debugStatus(app, p, ctx)
			checkFalsef(t, got == http.StatusUnauthorized || got == http.StatusForbidden, "%s admin via %s = %d, want served", p, name, got)
		}
	}
}

// WithDebugAuthorize replaces the role check.
func TestDebugAuthorizeOverridesRole(t *testing.T) {
	app := debugApp(WithDebugAuthorize(func(ctx context.Context) bool { u, _ := handler.GetUser(ctx); return u == "ops" }))
	bg := context.Background()
	checkEq(t, debugStatus(app, "/.debug/stats", handler.SetUser(bg, "ops")), http.StatusOK)
	checkEq(t, debugStatus(app, "/.debug/stats", handler.SetUser(bg, debugRoleUser{roles: []string{"admin"}})), http.StatusForbidden)
}

func okCheck(context.Context) error { return nil }

func errCheck(msg string) func(context.Context) error {
	return func(context.Context) error { return errors.New(msg) }
}

func bareReadyApp(name string, fn func(context.Context) error, opts ...AppOption) *App {
	app := bareApp(opts...)
	app.RegisterReadiness(name, fn)
	return app
}

func readyzByName(checks []ReadinessResult) map[string]ReadinessResult {
	byName := make(map[string]ReadinessResult, len(checks))
	for _, c := range checks {
		byName[c.Name] = c
	}
	return byName
}

// TestReadinessDeadlineDoesNotRaceALateCheck: at the deadline /readyz
// fills the rows still missing, reading the result slice while a check
// that returned in that same moment writes its own row into it. Run with
// -race: a check that notices the cancelled context and returns writes
// its row just as the fill reads it. Each row also had to name its check
// to count as reported, so a completed check registered with no name was
// reported as a timeout.
func TestReadinessDeadlineDoesNotRaceALateCheck(t *testing.T) {
	for range 50 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		checks := []ReadinessCheck{{Name: "", Check: okCheck}}
		for range 8 {
			checks = append(checks, ReadinessCheck{Name: "late", Check: func(ctx context.Context) error { <-ctx.Done(); return nil }})
		}
		res := runReadinessChecks(ctx, checks, false)
		cancel()
		got := res.Checks[0].Status
		wantTruef(t, got == "ok" || got == "timeout", "unnamed check status %q", got)
	}
}

// TestReadinessUnnamedCompletedCheckIsNotATimeout pins the second half:
// a check that finished before the deadline keeps its result.
func TestReadinessUnnamedCompletedCheckIsNotATimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res := runReadinessChecks(ctx, []ReadinessCheck{
		{Name: "", Check: okCheck},
		{Name: "hang", Check: func(context.Context) error { time.Sleep(200 * time.Millisecond); return nil }},
	}, false)
	wantEq(t, res.Checks[0].Status, "ok")
}

// startDrainApp starts app on a loopback port and returns its base URL.
func startDrainApp(t *testing.T, app *App) string {
	t.Helper()
	addr, _ := startForTest(t, app)
	return "http://" + addr
}

// freshGet sends a GET on a new connection, so it proves the listener
// still accepts, not that a kept-alive connection still answers.
func freshGet(t *testing.T, url string) (int, []byte) {
	t.Helper()
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Get(url)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	var buf [4096]byte
	n, _ := resp.Body.Read(buf[:])
	return resp.StatusCode, buf[:n]
}

func freshGetStatus(t *testing.T, url string) int {
	t.Helper()
	code, _ := freshGet(t, url)
	return code
}

// TestShutdownDrainsReadinessBeforeClosing pins the drain order a load
// balancer needs: on Shutdown, /readyz answers 503 at once, while the
// server keeps accepting and serving for the grace, so the balancer has
// time to notice and stop routing before the listener closes. Liveness
// stays 200 the whole time: a liveness failure gets the pod restarted,
// not drained. Before this, /readyz kept answering 200 until the
// listener closed, and requests the balancer still routed in that
// window were refused.
func TestShutdownDrainsReadinessBeforeClosing(t *testing.T) {
	const grace = 600 * time.Millisecond
	app := bareApp(WithReadinessDrain(grace))
	app.Router().Get("/work", okHTTP)
	base := startDrainApp(t, app)
	wantEq(t, freshGetStatus(t, base+"/readyz"), http.StatusOK)
	start := time.Now()
	shutdownDone := runAsync(func() error { return app.Shutdown(context.Background()) })
	// /readyz flips at once.
	var code int
	var body []byte
	pollUntil(grace/2, 10*time.Millisecond, func() bool { code, body = freshGet(t, base+"/readyz"); return code == http.StatusServiceUnavailable })
	wantEq(t, code, http.StatusServiceUnavailable)
	var rr ReadinessResponse
	checkFalsef(t, json.Unmarshal(body, &rr) != nil || rr.Status != "draining", "/readyz drain body = %s, want status draining", body)
	// Still accepting and serving: liveness and real traffic.
	checkEq(t, freshGetStatus(t, base+"/healthz"), http.StatusOK)
	checkEq(t, freshGetStatus(t, base+"/work"), http.StatusOK)
	mustf(t, waitDone(t, shutdownDone, 10*time.Second, "Shutdown"), "Shutdown")
	checkFalsef(t, time.Since(start) < grace, "Shutdown took %v, want at least the %v grace", time.Since(start), grace)
	checkEq(t, freshGetStatus(t, base+"/healthz"), 0)
}

// TestShutdownDrainGraceZeroSkipsAndCtxBoundsIt: WithReadinessDrain(0)
// skips the wait, and a grace longer than Shutdown's context ends with
// the context, never past it.
func TestShutdownDrainGraceZeroSkipsAndCtxBoundsIt(t *testing.T) {
	app := bareApp(WithReadinessDrain(0))
	startDrainApp(t, app)
	start := time.Now()
	must(t, app.Shutdown(context.Background()))
	checkFalsef(t, time.Since(start) > time.Second, "Shutdown with a zero grace took %v", time.Since(start))
	app = bareApp(WithReadinessDrain(time.Minute))
	startDrainApp(t, app)
	start = time.Now()
	_ = shutdownWithTimeout(app, 200*time.Millisecond)
	checkFalsef(t, time.Since(start) > 5*time.Second, "Shutdown with a one-minute grace and a 200ms context took %v", time.Since(start))
}

// TestReadinessDrainDefault: five seconds in production; zero in a Go
// test binary (and the processes it starts) and under `gofastr dev`, so
// every test that stops an App and every dev reload does not wait out a
// balancer that is not there. An explicit option always wins, and a
// negative one is zero. The signal handler's deadline grows by the
// grace, so the drain after it keeps its whole ShutdownTimeout.
func TestReadinessDrainDefault(t *testing.T) {
	checkEq(t, defaultReadinessDrain(false, false, false), 5*time.Second)
	checkEq(t, defaultReadinessDrain(true, false, false), 0)
	checkEq(t, defaultReadinessDrain(false, true, false), 0)
	checkEq(t, defaultReadinessDrain(false, false, true), 0)
	checkEq(t, NewApp(WithReadinessDrain(2*time.Second)).readinessDrain(), 2*time.Second)
	checkEq(t, NewApp(WithReadinessDrain(-time.Second)).readinessDrain(), 0)
	checkEq(t, NewApp(WithReadinessDrain(3*time.Second)).signalShutdownTimeout(), defaultShutdownTimeout+3*time.Second)
}

// TestShutdownDrainLeavesTheTeardownItsShare is the reviewer's scenario:
// a 5s readiness grace and a caller's 5s Shutdown deadline. The grace
// used to wait out the whole deadline, so the HTTP drain, the batteries
// and the OnStop drainers ran on an expired context: Shutdown took 5s,
// returned "draining http server: context deadline exceeded" and cut a
// request still in flight. The grace now takes at most half of what is
// left of the context, so a request accepted during it completes and the
// drainers run with time to spare.
func TestShutdownDrainLeavesTheTeardownItsShare(t *testing.T) {
	app := bareApp(WithReadinessDrain(5 * time.Second))
	app.Router().Get("/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	var (
		mu       sync.Mutex
		stopLeft time.Duration
		stopErr  error
	)
	app.lc.PrependDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		stopErr = ctx.Err()
		if dl, ok := ctx.Deadline(); ok {
			stopLeft = time.Until(dl)
		}
		return nil
	}))
	base := startDrainApp(t, app)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	shutdownDone := runAsync(func() error { return app.Shutdown(ctx) })
	// Inside the (capped) grace: the listener still accepts. The request is in flight when the grace ends and must still complete.
	time.Sleep(1500 * time.Millisecond)
	slow := make(chan int, 1)
	go func() { slow <- freshGetStatus(t, base+"/slow") }()
	err := waitDone(t, shutdownDone, 15*time.Second, "Shutdown")
	took := time.Since(start)
	wantNoErrf(t, err, "Shutdown(5s ctx) starved the drain")
	checkEq(t, <-slow, http.StatusOK)
	checkFalsef(t, took > 4500*time.Millisecond, "Shutdown took %v: the grace spent the caller's whole deadline", took)
	mu.Lock()
	defer mu.Unlock()
	checkFalsef(t, stopErr != nil || stopLeft < 500*time.Millisecond, "stop drainer ran with ctx err %v and %v left, want a live context with time to spare", stopErr, stopLeft)
}

// TestReadinessDrainCappedByDeadline: the grace never takes more than
// half of the time Shutdown's context has left; with no deadline it runs
// in full.
func TestReadinessDrainCappedByDeadline(t *testing.T) {
	checkEq(t, capReadinessDrain(context.Background(), 5*time.Second), 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	got := capReadinessDrain(ctx, 5*time.Second)
	checkFalsef(t, got > 2*time.Second || got < 1500*time.Millisecond, "4s deadline, 5s grace: grace = %v, want about 2s", got)
	checkEq(t, capReadinessDrain(ctx, time.Second), time.Second)
	done, cancelDone := context.WithTimeout(context.Background(), -time.Second)
	defer cancelDone()
	checkEq(t, capReadinessDrain(done, 5*time.Second), 0)
	// The signal handler's deadline is ShutdownTimeout plus the grace, so a grace up to ShutdownTimeout keeps its full length under the cap.
	sctx, scancel := context.WithTimeout(context.Background(), NewApp(WithReadinessDrain(5*time.Second)).signalShutdownTimeout())
	defer scancel()
	checkFalsef(t, capReadinessDrain(sctx, 5*time.Second) < 4900*time.Millisecond, "signal handler deadline grace too short")
}

// TestReadinessDrainLocalRunDefaultsToZero: with no WithReadinessDrain,
// an app nothing balances skips the grace. A listener bound to loopback
// only (the desktop battery refuses any other bind) and a battery/service
// run (marked through SetLocalRunInfo, whatever it binds) are local; a
// wildcard bind is not.
func TestReadinessDrainLocalRunDefaultsToZero(t *testing.T) {
	loop := bareApp()
	startDrainApp(t, loop)
	t.Cleanup(func() { _ = loop.Shutdown(context.Background()) })
	checkTrue(t, loop.servesLocalOnly(), "an app bound to 127.0.0.1 is not local-only")
	wide := bareApp()
	_, done := startAddrForTest(t, wide, "0.0.0.0:0")
	t.Cleanup(func() { stopForTest(t, wide, done) })
	checkFalse(t, wide.servesLocalOnly(), "an app bound to 0.0.0.0 is local-only; a balancer can reach it")
	svc := bareApp()
	svc.SetLocalRunInfo(LocalRunInfo{Service: "acme"})
	checkTrue(t, svc.servesLocalOnly(), "a battery/service run is not local-only")
}

type readinessPlugin struct {
	called    bool
	checkName string
}

func (p *readinessPlugin) Name() string    { return "readiness-plugin" }
func (p *readinessPlugin) Init(*App) error { return nil }
func (p *readinessPlugin) RegisterReadinessChecks(app *App) {
	p.called = true
	name := p.checkName
	if name == "" {
		name = "from-plugin"
	}
	app.RegisterReadiness(name, okCheck)
}

func probeHealth(t *testing.T, app *App, path string) *httptest.ResponseRecorder {
	t.Helper()
	app.registerHealthEndpoints()
	return serveReq(t, app.Router(), http.MethodGet, path, nil)
}

func TestApp_ProbesBatteryReadinessRegistrar(t *testing.T) {
	app, b := bareApp(), &readinessPlugin{checkName: "from-battery"}
	app.RegisterBattery(b)
	mustInit(t, app)
	wantTrue(t, b.called, "battery's RegisterReadinessChecks was never invoked")
	resp := decodeJSON[ReadinessResponse](t, probeHealth(t, app, "/readyz"))
	wantTruef(t, slices.ContainsFunc(resp.Checks, func(c ReadinessResult) bool { return c.Name == "from-battery" }), "battery-registered check missing from /readyz: %+v", resp.Checks)
}

func TestApp_ProbesPluginReadinessRegistrar(t *testing.T) {
	app, p := bareApp(), &readinessPlugin{}
	app.RegisterPlugin(p)
	mustInit(t, app)
	wantTrue(t, p.called, "plugin's RegisterReadinessChecks was never invoked")
}

func TestReadiness_RecoversFromPanickingCheck(t *testing.T) {
	app := bareReadyApp("panicker", func(context.Context) error { panic("boom from the check") })
	app.RegisterReadiness("happy", okCheck)
	defer func() { wantTruef(t, recover() == nil, "panicking check propagated out of /readyz") }()
	rr := probeHealth(t, app, "/readyz")
	wantStatus(t, rr, http.StatusServiceUnavailable)
	resp := decodeJSON[ReadinessResponse](t, rr)
	wantTruef(t, slices.ContainsFunc(resp.Checks, func(c ReadinessResult) bool { return c.Name == "panicker" && c.Status == "error" }), "expected panicker row with status=error; got %+v", resp.Checks)
}

func TestReadiness_NilCheckFnTreatedAsError(t *testing.T) {
	wantStatus(t, probeHealth(t, bareReadyApp("nil-fn", nil), "/readyz"), http.StatusServiceUnavailable)
}

func TestReadiness_DoesNotLeakInternalErrorTextByDefault(t *testing.T) {
	const leak = "dial tcp 10.0.3.17:5432: connect: connection refused"
	rr := probeHealth(t, bareReadyApp("db", errCheck(leak)), "/readyz")
	wantStatus(t, rr, http.StatusServiceUnavailable)
	wantNotContains(t, rr.Body.String(), leak)
	wantNotContains(t, rr.Body.String(), "10.0.3.17")
}

func TestReadiness_ExposesErrorTextWhenOptedIn(t *testing.T) {
	const leak = "specific reason"
	wantContains(t, probeHealth(t, bareReadyApp("x", errCheck(leak), WithVerboseReadiness()), "/readyz").Body.String(), leak)
}

func TestReadiness_DoesNotHangPastDeadline(t *testing.T) {
	app := bareReadyApp("slow", func(context.Context) error { time.Sleep(2 * time.Second); return nil }, WithReadinessTimeout(80*time.Millisecond))
	start := time.Now()
	rr := probeHealth(t, app, "/readyz")
	wantFalsef(t, time.Since(start) > 300*time.Millisecond, "/readyz waited past the deadline for a ctx-ignoring check; took %v", time.Since(start))
	wantStatus(t, rr, http.StatusServiceUnavailable)
}

func TestHealthz_SetsNoSniff(t *testing.T) {
	wantEq(t, probeHealth(t, bareApp(), "/healthz").Header().Get("X-Content-Type-Options"), "nosniff")
}

func TestReadyz_SetsNoSniff(t *testing.T) {
	wantEq(t, probeHealth(t, bareReadyApp("ok", okCheck), "/readyz").Header().Get("X-Content-Type-Options"), "nosniff")
}

func TestHealth_LivenessAlwaysOK(t *testing.T) {
	rr := probeHealth(t, bareApp(), "/healthz")
	wantStatus(t, rr, http.StatusOK)
	wantEq(t, rr.Body.String(), "ok")
	wantEq(t, rr.Header().Get("Cache-Control"), "no-store")
}

func TestReadinessNeverCached(t *testing.T) {
	app := bareApp()
	app.registerHealthEndpoints()
	check := func(want int) {
		t.Helper()
		rr := serveReq(t, app.Router(), http.MethodGet, "/readyz", nil)
		checkStatus(t, rr, want)
		checkEq(t, rr.Result().Header.Get("Cache-Control"), "no-store")
	}
	check(http.StatusOK)
	app.RegisterReadiness("db", errCheck("offline"))
	check(http.StatusServiceUnavailable)
	app.draining.Store(true)
	check(http.StatusServiceUnavailable)
}

func TestReadinessShutdownDuringCheck(t *testing.T) {
	app := bareApp()
	// With the in-process router, Shutdown can finish inside a check.
	app.RegisterReadiness("dependency", func(ctx context.Context) error { return app.Shutdown(ctx) })
	rr := probeHealth(t, app, "/readyz")
	resp := decodeJSON[ReadinessResponse](t, rr)
	wantFalsef(t, rr.Code != http.StatusServiceUnavailable || resp.Status != "draining" || resp.Checks == nil || len(resp.Checks) != 0, "readiness after shutdown began = %d %s, want 503 draining with empty checks", rr.Code, rr.Body)
}

func TestReadiness_NoChecksIsReady(t *testing.T) {
	rr := probeHealth(t, bareApp(), "/readyz")
	wantStatus(t, rr, http.StatusOK)
	wantEq(t, decodeJSON[ReadinessResponse](t, rr).Status, "ready")
}

func TestReadiness_FailingCheckReturns503(t *testing.T) {
	app := bareReadyApp("ok-thing", okCheck)
	app.RegisterReadiness("broken-thing", errCheck("connection refused"))
	rr := probeHealth(t, app, "/readyz")
	wantStatus(t, rr, http.StatusServiceUnavailable)
	resp := decodeJSON[ReadinessResponse](t, rr)
	wantEq(t, resp.Status, "not_ready")
	wantEq(t, len(resp.Checks), 2)
	byName := readyzByName(resp.Checks)
	wantEq(t, byName["ok-thing"].Status, "ok")
	wantEq(t, byName["broken-thing"].Status, "error")
	wantFalse(t, byName["broken-thing"].Error == "", "broken-thing missing error message")
}

func TestReadiness_ChecksRunInParallel(t *testing.T) {
	slow := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(80 * time.Millisecond):
			return nil
		}
	}
	app := bareReadyApp("slow-a", slow)
	app.RegisterReadiness("slow-b", slow)
	start := time.Now()
	rr := probeHealth(t, app, "/readyz")
	took := time.Since(start)
	wantStatus(t, rr, http.StatusOK)
	// Two 80ms checks: ~80ms in parallel, ~160ms serial. 140ms distinguishes parallel from serial.
	wantFalsef(t, took > 140*time.Millisecond, "parallel checks should finish in ~80ms; took %v (serial?)", took)
}

// TestRunReadinessChecks_InProcess pins the exported in-process API that
// battery/setup's HealthStep uses: same checks as /readyz, no HTTP, and
// error text redacted by default so callers can't leak internals.
func TestRunReadinessChecks_InProcess(t *testing.T) {
	app := bareReadyApp("ok-thing", okCheck)
	app.RegisterReadiness("broken-thing", errCheck("dial 10.0.0.5: connection refused"))
	resp := app.RunReadinessChecks(context.Background())
	checkEq(t, resp.Status, "not_ready")
	wantEq(t, len(resp.Checks), 2)
	byName := readyzByName(resp.Checks)
	checkEq(t, byName["ok-thing"].Status, "ok")
	checkEq(t, byName["broken-thing"].Status, "error")
	checkEq(t, byName["broken-thing"].Error, "check failed")
}

// TestRunReadinessChecks_Verbose pins the verbose opt-in: original error
// text passes through for operator-side debugging.
func TestRunReadinessChecks_Verbose(t *testing.T) {
	resp := bareReadyApp("broken-thing", errCheck("dial 10.0.0.5: connection refused"), WithVerboseReadiness()).RunReadinessChecks(context.Background())
	wantEq(t, len(resp.Checks), 1)
	checkEq(t, resp.Checks[0].Error, "dial 10.0.0.5: connection refused")
}

func TestRunReadinessChecksReportsReady(t *testing.T) {
	app := NewApp()
	app.RegisterReadiness("ok", okCheck)
	checkEq(t, app.RunReadinessChecks(context.Background()).Status, "ready")
}

// TestReadinessTimeoutDoesNotRaceLateCheck pins the /readyz deadline
// path. On timeout runReadinessChecks read out[i] to find the rows no
// check had filled, then copied the slice, while a check that ignored
// ctx was still running and about to write its own out[i]: an
// unsynchronized read and write of a struct holding strings, which
// `go test -race` reports and which can hand the JSON encoder a torn
// string header. Run under -race; the late check finishes after the
// response is built, and the race detector sees the two accesses.
//
// Without -race the test passes on the buggy code: only the race
// detector sees the unsynchronized access. Both race gates include
// this package, so it is not a test that never runs: `make test-race`
// (go test -race -short over every affected package; this test does not
// skip under -short) and CI's "Race detector (concurrency packages)"
// step in .github/workflows/ci.yml, whose -match regexp names
// gofastr/framework.
func TestReadinessTimeoutDoesNotRaceLateCheck(t *testing.T) {
	// Sleep, not a channel the test closes: a channel would order the check's write after the test's read and hide the race.
	checks := []ReadinessCheck{{Name: "late", Check: func(context.Context) error { time.Sleep(80 * time.Millisecond); return nil }}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	res := runReadinessChecks(ctx, checks, false)
	wantEq(t, res.Checks[0].Status, "timeout")
	time.Sleep(200 * time.Millisecond)
	wantEq(t, res.Checks[0].Status, "timeout")
}

// TestReadinessTimeoutKeepsFinishedUnnamedCheck: the timeout path told a
// finished row from an unfinished one by an empty Name, so a check
// registered with an empty name that had already passed was reported as
// a timeout the moment any other check hung.
func TestReadinessTimeoutKeepsFinishedUnnamedCheck(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res := runReadinessChecks(ctx, []ReadinessCheck{
		{Name: "", Check: okCheck},
		{Name: "hang", Check: func(context.Context) error { <-block; return nil }},
	}, false)
	checkEq(t, res.Checks[0].Status, "ok")
	checkEq(t, res.Checks[1].Status, "timeout")
}

func startedServer(t *testing.T, app *App) *http.Server {
	t.Helper()
	_, _ = startOnRandomPort(t, app)
	app.serverMu.Lock()
	defer app.serverMu.Unlock()
	return app.server
}

// TestHTTPServerTimeoutsDefault pins unchanged default behavior: an app with
// no override starts the http.Server with the four deadlines the framework has
// always shipped. A regression that silently changed a default would fail here.
func TestHTTPServerTimeoutsDefault(t *testing.T) {
	srv := startedServer(t, NewApp())
	checkEq(t, srv.ReadHeaderTimeout, 10*time.Second)
	checkEq(t, srv.ReadTimeout, 60*time.Second)
	checkEq(t, srv.WriteTimeout, 60*time.Second)
	checkEq(t, srv.IdleTimeout, 120*time.Second)
}

// TestHTTPServerTimeoutsOverride sets every field and confirms each lands on
// the underlying http.Server. All four are set so any wiring miss surfaces.
func TestHTTPServerTimeoutsOverride(t *testing.T) {
	srv := startedServer(t, NewApp(
		WithConfig(AppConfig{RequestTimeout: 5 * time.Second}),
		WithHTTPServerTimeouts(HTTPServerTimeoutsConfig{ReadHeaderTimeout: new(3 * time.Second), ReadTimeout: new(7 * time.Second), WriteTimeout: new(8 * time.Second), IdleTimeout: new(9 * time.Second)}),
	))
	checkEq(t, srv.ReadHeaderTimeout, 3*time.Second)
	checkEq(t, srv.ReadTimeout, 7*time.Second)
	checkEq(t, srv.WriteTimeout, 8*time.Second)
	checkEq(t, srv.IdleTimeout, 9*time.Second)
}

// An explicit zero disables the write deadline and leaves the other
// server fields at their framework defaults.
func TestHTTPServerTimeoutsExplicitZeroDisables(t *testing.T) {
	srv := startedServer(t, NewApp(WithHTTPServerTimeouts(HTTPServerTimeoutsConfig{WriteTimeout: new(0 * time.Second)})))
	wantEq(t, srv.WriteTimeout, time.Duration(0))
	checkEq(t, srv.ReadTimeout, 60*time.Second)
}

func slowWriteAddr(t *testing.T, writeTimeout time.Duration) string {
	t.Helper()
	app := NewApp(WithConfig(AppConfig{DisableRequestTimeout: true, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: &writeTimeout}}))
	app.Router().Get("/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte("done"))
	}))
	addr, _ := startOnRandomPort(t, app)
	return addr
}

// TestHTTPServerTimeoutsShortWriteCutsSlowHandler reproduces the framework's
// existing behavior, a handler that outlives the server write deadline is
// severed, using a short knob instead of the real 60s. The timeout middleware
// is removed (DisableRequestTimeout) so the server-level WriteTimeout is the
// only deadline in play, isolating exactly the knob under test.
func TestHTTPServerTimeoutsShortWriteCutsSlowHandler(t *testing.T) {
	addr := slowWriteAddr(t, 100*time.Millisecond)
	cut := true
	if resp, err := http.Get("http://" + addr + "/slow"); err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		cut = resp.StatusCode != http.StatusOK || string(body) != "done"
	}
	wantTrue(t, cut, "slow handler completed despite the 100ms WriteTimeout — the knob did not cut it")
}

// TestHTTPServerTimeoutsRaisedLetsSlowHandlerThrough is the bidirectional
// counterpart to the cut test above: the SAME 400ms handler that a 100ms
// WriteTimeout severs completes cleanly under a raised 2s limit. The
// configured value governs the cut, not the fixed default.
func TestHTTPServerTimeoutsRaisedLetsSlowHandlerThrough(t *testing.T) {
	code, body := getStatus(t, slowWriteAddr(t, 2*time.Second), "/slow")
	wantEq(t, code, http.StatusOK)
	wantEq(t, body, "done")
}

// TestHTTPServerTimeoutsBeatDisableRequestTimeout: an explicit
// HTTPServerTimeouts field is authoritative. DisableRequestTimeout zeroes only
// the read/write fields the host left unset. So a host can drop the timeout
// middleware (its other effect) yet keep a custom server-level write deadline.
// The existing TestDisableTimeoutRelaxesServer still holds: with no explicit
// override, DisableRequestTimeout keeps zeroing read/write.
func TestHTTPServerTimeoutsBeatDisableRequestTimeout(t *testing.T) {
	srv := startedServer(t, NewApp(WithConfig(AppConfig{DisableRequestTimeout: true, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(5 * time.Second)}})))
	wantEq(t, srv.WriteTimeout, 5*time.Second)
	wantEq(t, srv.ReadTimeout, time.Duration(0))
}

// emittedMetrics is every Prometheus metric the repository declares. from
// is where each number comes from: for a counter, an add-only source.
var emittedMetrics = []struct {
	name, typ string
	declared  string // the file holding the # TYPE line
	from      []metricSource
}{
	{"http_requests_total", "counter", "core/middleware/metrics.go", []metricSource{{"core/middleware/metrics.go", "snap.counters[k].Load()"}, {"core/middleware/metrics.go", "c.Add(1)"}}},
	{"http_request_duration_ms", "histogram", "core/middleware/metrics.go", []metricSource{{"core/middleware/metrics.go", "h.buckets[i].Add(1)"}}},
	{"db_pool_open_connections", "gauge", "framework/metrics.go", []metricSource{{"framework/metrics.go", "s.OpenConnections"}}},
	{"db_pool_in_use_connections", "gauge", "framework/metrics.go", []metricSource{{"framework/metrics.go", "s.InUse"}}},
	{"db_pool_idle_connections", "gauge", "framework/metrics.go", []metricSource{{"framework/metrics.go", "s.Idle"}}},
	// sql.DBStats documents WaitCount and WaitDuration as running totals.
	{"db_pool_wait_count_total", "counter", "framework/metrics.go", []metricSource{{"framework/metrics.go", "s.WaitCount"}}},
	{"db_pool_wait_duration_seconds_total", "counter", "framework/metrics.go", []metricSource{{"framework/metrics.go", "seconds(s.WaitDuration)"}}},
	{"outbox_pending", "gauge", "framework/outbox/metrics.go", []metricSource{{"framework/outbox/metrics.go", "COUNT(*)"}}},
	{"outbox_dead_letter_deliveries", "gauge", "framework/outbox/metrics.go", []metricSource{{"framework/outbox/metrics.go", "COUNT(*)"}}},
	{"queue_depth", "gauge", "battery/queue/metrics.go", []metricSource{{"battery/queue/metrics.go", "d.pendingDepth("}}},
	{"queue_dead_letter_jobs", "gauge", "battery/queue/metrics.go", []metricSource{{"battery/queue/metrics.go", `stats["failed"]`}}},
	{"webhook_deliveries_total", "counter", "battery/webhook/webhook.go", []metricSource{{"battery/webhook/webhook.go", "m.deliveriesTotal.Load()"}, {"battery/webhook/webhook.go", "deliveriesTotal atomic.Uint64"}}},
	{"webhook_failures_total", "counter", "battery/webhook/webhook.go", []metricSource{{"battery/webhook/webhook.go", "m.failuresTotal.Load()"}, {"battery/webhook/webhook.go", "failuresTotal   atomic.Uint64"}}},
	{"slow_queries_total", "counter", "framework/slowquery/metrics.go", []metricSource{{"framework/slowquery/metrics.go", "s.Hits()"}, {"framework/slowquery/slowquery.go", "return s.hits.Load()"}}},
	{"gofastr_log_post_stop_drops_total", "counter", "battery/log/metrics_handler.go", []metricSource{{"battery/log/log.go", "PostStopDrops:     handler.metrics.closedDrops.Load()"}}},
	{"gofastr_log_sink_write_failures_total", "counter", "battery/log/metrics_handler.go", []metricSource{{"battery/log/log.go", "SinkWriteFailures: handler.metrics.failedSinks.Load()"}}},
	{"gofastr_log_webhook_dropped_total", "counter", "battery/log/metrics_handler.go", []metricSource{{"battery/log/log.go", "m.WebhookDropped += ws.Dropped()"}, {"battery/log/webhook.go", "return s.dropped.Load()"}}},
	{"gofastr_log_webhook_gave_up_total", "counter", "battery/log/metrics_handler.go", []metricSource{{"battery/log/log.go", "m.WebhookGaveUp += ws.GaveUp()"}, {"battery/log/webhook.go", "return s.gaveUp.Load()"}}},
}

type metricSource struct{ file, expr string }

// stateReads are the reads of current state a counter must not be fed by.
var stateReads = []string{"COUNT(", "len(", "Stats(", "pendingDepth("}

var metricTypeLine = regexp.MustCompile(`# TYPE (\w+) (\w+)`)

func collectDeclaredMetrics(t *testing.T, root string) map[string]string {
	t.Helper()
	declared := map[string]string{}
	must(t, sourcewalk.Walk(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, m := range metricTypeLine.FindAllStringSubmatch(string(src), -1) {
			declared[m[1]] = m[2] + " " + filepath.ToSlash(rel)
		}
		return nil
	}))
	return declared
}

func checkMetricSources(t *testing.T, root, name, typ string, sources []metricSource) {
	t.Helper()
	checkFalsef(t, len(sources) == 0, "%s names no source", name)
	for _, s := range sources {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(s.file)))
		must(t, err)
		checkTruef(t, strings.Contains(string(src), s.expr), "%s: %s no longer holds %q; say where the number comes from now", name, s.file, s.expr)
		if typ == "counter" {
			for _, state := range stateReads {
				checkFalsef(t, strings.Contains(s.expr, state), "%s is a counter fed by %q, a read of current state, which can fall", name, s.expr)
			}
		}
	}
}

// queue_dead_letter_total and outbox_dead_letter_total were declared
// counters and read a count of current rows, which falls. Every metric the
// repo declares is listed here with its source, and a counter's is add-only.
func TestEveryCounterIsFedByAnAddOnlySource(t *testing.T) {
	const root = ".."
	declared := collectDeclaredMetrics(t, root)
	for _, m := range emittedMetrics {
		checkEq(t, declared[m.name], m.typ+" "+m.declared, m.name)
		delete(declared, m.name)
		checkEq(t, m.typ == "counter", strings.HasSuffix(m.name, "_total"), m.name+" _total naming")
		checkMetricSources(t, root, m.name, m.typ, m.from)
	}
	for name, where := range declared {
		t.Errorf("%s (%s) is not in emittedMetrics: list it with the source of its number", name, where)
	}
}

// TestAppMetrics_NilWithoutWithMetrics pins that the accessor returns nil
// when metrics were not enabled, so batteries can nil-check before attaching
// collectors instead of creating a metrics store out of thin air.
func TestAppMetrics_NilWithoutWithMetrics(t *testing.T) {
	wantTrue(t, NewApp().Metrics() == nil, "Metrics() should be nil without WithMetrics")
}

// TestAppMetrics_DBPoolCollector pins the zero-config DB-pool surface: an
// app built with WithDB + WithMetrics exposes sql.DBStats gauges/counters
// on the single /metrics endpoint once any caller takes the metrics handle
// (a battery's Init in real apps; app.Metrics() here stands in for that).
func TestAppMetrics_DBPoolCollector(t *testing.T) {
	db := sqltest.OpenMemory(t)
	m := NewApp(WithDB(db), WithMetrics()).Metrics()
	wantFalse(t, m == nil, "Metrics() returned nil with WithMetrics enabled")
	execSQL(t, db, "CREATE TABLE t (id INTEGER)")
	body := serveReq(t, middleware.MetricsHandler(m), http.MethodGet, "/metrics", nil).Body.String()
	for _, want := range []string{
		"# TYPE db_pool_open_connections gauge", "db_pool_open_connections ",
		"# TYPE db_pool_in_use_connections gauge", "db_pool_in_use_connections ",
		"# TYPE db_pool_idle_connections gauge", "db_pool_idle_connections ",
		"# TYPE db_pool_wait_count_total counter", "db_pool_wait_count_total ",
		"# TYPE db_pool_wait_duration_seconds_total counter", "db_pool_wait_duration_seconds_total ",
	} {
		checkContains(t, body, want)
	}
}

func newOutboxMetricsApp(t *testing.T) *App {
	t.Helper()
	return NewApp(WithDB(sqltest.OpenMemory(t)), WithMetrics(), WithOutbox(),
		WithOutboxConsumer("witness", event.EntityCreated, func(context.Context, event.Event) error { return nil }),
	)
}

// TestAppMetrics_OutboxCollectorAutoWired pins the framework-owned outbox
// surface: an app built with WithOutbox + WithMetrics exposes the
// per-consumer outbox gauges on the single /metrics endpoint the moment any
// caller takes the metrics handle (a battery's Init in a real app;
// app.Metrics() here stands in for that). No second handler to mount, no
// cross-package wiring. RegisterCollector("outbox", …) fires from Metrics()
// itself. The DB-pool collector must still land alongside it, so the two
// framework-owned collectors coexist on one scrape.
func TestAppMetrics_OutboxCollectorAutoWired(t *testing.T) {
	m := newOutboxMetricsApp(t).Metrics()
	wantFalse(t, m == nil, "Metrics() returned nil with WithMetrics + WithOutbox enabled")
	body := serveReq(t, middleware.MetricsHandler(m), http.MethodGet, "/metrics", nil).Body.String()
	checkContains(t, body, "# TYPE outbox_pending gauge")
	checkContains(t, body, "# TYPE db_pool_open_connections gauge")
}

// TestMetricsEndpointCarriesFrameworkCollectorsWithNoBattery pins the
// documented zero-config surface on the endpoint a started app serves:
// WithDB + WithMetrics exposes the db_pool gauges, and WithOutbox the
// outbox pending/dead-letter gauges, at /metrics even when no battery or
// plugin ever called app.Metrics(). Start used to mount the bare store,
// so both collectors were missing and an alert on outbox_dead_letter
// had no series to fire on.
func TestMetricsEndpointCarriesFrameworkCollectorsWithNoBattery(t *testing.T) {
	app, cleanup := startApp(t, newOutboxMetricsApp(t))
	defer cleanup()
	rec := serveReq(t, app.router, http.MethodGet, "/metrics", nil)
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Body.String(), "# TYPE db_pool_open_connections gauge")
	checkContains(t, rec.Body.String(), "# TYPE outbox_pending gauge")
}

// TestWithMetrics_MountsEndpoint confirms WithMetrics wires the middleware and
// mounts a Prometheus /metrics endpoint that records traffic.
func TestWithMetrics_MountsEndpoint(t *testing.T) {
	app := NewApp(WithMetrics())
	app.Entity("posts", titleCfgNoTS())
	app, cleanup := startApp(t, app)
	defer cleanup()
	serveReq(t, app.router, http.MethodGet, "/posts", nil)
	rec := serveReq(t, app.router, http.MethodGet, "/metrics", nil)
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Body.String(), "http_request")
}

// TestNoMetricsByDefault confirms /metrics is absent without WithMetrics.
func TestNoMetricsByDefault(t *testing.T) {
	app := NewApp()
	app.Entity("posts", titleCfgNoTS())
	app, cleanup := startApp(t, app)
	defer cleanup()
	checkFalsef(t, serveReq(t, app.router, http.MethodGet, "/metrics", nil).Code == http.StatusOK, "/metrics should be absent without WithMetrics, got 200")
}

// TestWithMetrics_PanicsWithoutDefaults pins the incompatibility guard.
func TestWithMetrics_PanicsWithoutDefaults(t *testing.T) {
	mustPanic(t, func() { bareApp(WithMetrics()) })
}

// TestWithTracing_EmitsSpans confirms WithTracing wires middleware.Tracing
// into the default chain: a request through the router ends a span. Span
// attribute details are pinned in core/middleware; here we only prove the
// app-level option actually reaches the chain.
func TestWithTracing_EmitsSpans(t *testing.T) {
	prev := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	app := NewApp(WithTracing())
	app.router.Get("/ping", okHTTP)
	serveReq(t, app.router, http.MethodGet, "/ping", nil)
	spans := recorder.Ended()
	wantFalse(t, len(spans) == 0, "WithTracing produced no spans for a routed request")
	checkContains(t, spans[0].Name(), "GET")
}

// TestWithTracing_PanicsWithoutDefaults pins the incompatibility guard.
func TestWithTracing_PanicsWithoutDefaults(t *testing.T) {
	mustPanic(t, func() { bareApp(WithTracing()) })
}

// An unset WriteTimeout follows a RequestTimeout raised past it.
func TestRaisedRequestTimeoutRaisesDefaultWriteTimeout(t *testing.T) {
	srv := startedServer(t, NewApp(WithConfig(AppConfig{RequestTimeout: 90 * time.Second})))
	wantEq(t, srv.WriteTimeout, 90*time.Second+requestTimeoutWriteSlack)
}

func wantStartRefused(t *testing.T, app *App, wantErrSub string) {
	t.Helper()
	app.startupOutput = io.Discard
	app.Config.DisableSignalHandling = true
	ready := make(chan struct{}, 1)
	app.OnReady(func(string) { ready <- struct{}{} })
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		wantErrContains(t, err, wantErrSub)
	case <-ready:
		t.Cleanup(func() { stopForTest(t, app, done) })
		t.Fatalf("Start served instead of refusing with %q", wantErrSub)
	case <-time.After(10 * time.Second):
		t.Fatal("Start neither refused nor became ready")
	}
}

// Both set explicitly, the pair is refused at Start.
func TestRequestTimeoutPastExplicitWriteTimeoutRefused(t *testing.T) {
	wantStartRefused(t, NewApp(WithConfig(AppConfig{RequestTimeout: 2 * time.Second, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(time.Second)}})), "WriteTimeout")
}

// The implicit 30s budget is enforced like an explicit one: a write cut
// under it is refused, because the timeout middleware's own 504 at 30s
// could never pass a 20s write deadline.
func TestImplicitDefaultBudgetPastExplicitWriteTimeoutRefused(t *testing.T) {
	wantStartRefused(t, NewApp(WithConfig(AppConfig{HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(20 * time.Second)}})), "WriteTimeout")
}

// Pairs that are not a contradiction stay as configured.
func TestRequestTimeoutWriteTimeoutPairsKept(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  AppConfig
		want time.Duration
	}{
		{"default request budget", AppConfig{}, 60 * time.Second},
		{"budget inside the default deadline", AppConfig{RequestTimeout: 45 * time.Second}, 60 * time.Second},
		{"write deadline disabled", AppConfig{RequestTimeout: 2 * time.Minute, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(time.Duration(0))}}, 0},
		{"explicit deadline past the budget", AppConfig{RequestTimeout: 2 * time.Minute, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(3 * time.Minute)}}, 3 * time.Minute},
		{"timeout middleware off", AppConfig{RequestTimeout: 2 * time.Minute, DisableRequestTimeout: true, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(time.Second)}}, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) { checkEq(t, startedServer(t, NewApp(WithConfig(tc.cfg))).WriteTimeout, tc.want) })
	}
}

// slowQueryHarness wires a slow-query logger around a real DB at a known
// threshold and exposes the captured slog output.
type slowQueryHarness struct {
	db      *sql.DB
	wrapper *slowquery.SlowQueryLogger
	logs    *bytes.Buffer
}

func newSlowQueryHarness(t *testing.T, db *sql.DB, threshold time.Duration) *slowQueryHarness {
	t.Helper()
	execSQL(t, db, "CREATE TABLE rows (id TEXT PRIMARY KEY, n INTEGER)")
	buf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &slowQueryHarness{db: db, wrapper: slowquery.NewSlowQueryLogger(db, threshold, logger), logs: buf}
}

func TestSlowQuery_BelowThreshold_NotLogged(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		h := newSlowQueryHarness(t, db, 5*time.Second) // huge: never trips
		mustf(t, err2(h.wrapper.ExecContext(context.Background(), "INSERT INTO rows(id, n) VALUES ($1, $2)", "r1", 1)), "exec")
		wantEq(t, h.wrapper.Hits(), uint64(0))
		wantNotContains(t, h.logs.String(), "slow query")
	})
}

func TestSlowQuery_AboveThreshold_Logged(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		h := newSlowQueryHarness(t, db, time.Nanosecond) // anything trips
		mustf(t, err2(h.wrapper.ExecContext(context.Background(), "INSERT INTO rows(id, n) VALUES ($1, $2)", "r1", 1)), "exec")
		wantFalse(t, h.wrapper.Hits() == 0, "expected at least one hit")
		out := h.logs.String()
		wantContains(t, out, "slow query")
		wantContains(t, out, "kind=exec")
		wantContains(t, out, "sql=")
	})
}

func TestSlowQuery_ZeroThreshold_NoLogging(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		h := newSlowQueryHarness(t, db, 0)
		_, _ = h.wrapper.ExecContext(context.Background(), "INSERT INTO rows(id, n) VALUES ($1, $2)", "r1", 1)
		_ = h.wrapper.QueryRowContext(context.Background(), "SELECT n FROM rows WHERE id = $1", "r1")
		wantEq(t, h.wrapper.Hits(), uint64(0))
	})
}

func TestSlowQuery_AsCrudHandlerDB(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTestTable(t, db)
		mustf(t, err2(db.Exec("INSERT INTO posts(id, title, body) VALUES ($1, $2, $3)", "p1", "hi", "")), "seed")
		app := bareApp(WithDB(db))
		app.Entity("posts", EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}}}.WithTimestamps(false))
		wrapped := slowquery.NewSlowQueryLogger(db, time.Nanosecond, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
		ent, _ := app.Registry.Get("posts")
		ch := crud.NewCrudHandler(ent, wrapped)
		ch.Registry = app.Registry
		mustf(t, err2(ch.ListAll(context.Background(), crud.ListOptions{})), "ListAll")
		wantFalse(t, wrapped.Hits() == 0, "expected at least one slow-query hit via CrudHandler ListAll")
	})
}

func TestSlowQuery_TrimSQL(t *testing.T) {
	out := slowquery.TrimSQL("SELECT  *\n\tFROM\nposts\nWHERE   id = $1")
	wantFalsef(t, strings.ContainsAny(out, "\t\n"), "expected whitespace collapsed: %q", out)
	wantContains(t, out, "SELECT * FROM posts WHERE id = $1")
	wantFalsef(t, len(slowquery.TrimSQL(strings.Repeat("x", 500))) > 250, "expected truncated <=250 bytes")
}

func tempCertPair(t *testing.T, serial int64) (certFile, keyFile string, cert *x509.Certificate) {
	t.Helper()
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	return certFile, keyFile, testCert(t, serial, certFile, keyFile)
}

func loadTempKeyPair(t *testing.T, serial int64) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	certFile, keyFile, cert := tempCertPair(t, serial)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	must(t, err)
	return pair, cert
}

func tlsGet(t *testing.T, c *http.Client, url string) *http.Response {
	t.Helper()
	resp, err := c.Get(url)
	mustf(t, err, "GET %s", url)
	_ = resp.Body.Close()
	return resp
}

func wantGetRefused(t *testing.T, c *http.Client, url, msg string) {
	t.Helper()
	if resp, err := c.Get(url); err == nil {
		_ = resp.Body.Close()
		t.Fatal(msg)
	}
}

func tlsClientWith(cert *x509.Certificate, configure func(*tls.Config)) *http.Client {
	c := pinnedClient(cert)
	configure(c.Transport.(*http.Transport).TLSClientConfig)
	return c
}

func tlsCallbackAddr(t *testing.T, base, cb *tls.Config) string {
	t.Helper()
	base.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return cb, nil }
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{Config: base})))
	return addr
}

func h2cClient() *http.Client {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &http.Client{Transport: &http.Transport{Protocols: &p}, Timeout: 5 * time.Second}
}

// Property: a TLSConfig.Config carrying GetConfigForClient enforces the base
// config's configured MinVersion (not merely a hardcoded TLS 1.2 floor) and
// inherits its CipherSuites when the callback leaves them unset.
func TestTLSCallbackKeepsVersionAndCiphers(t *testing.T) {
	pair, cert := loadTempKeyPair(t, 1)
	for _, tc := range []struct {
		name     string
		cbMinVer uint16
	}{{"zero-min-in-callback", 0}, {"lower-min-in-callback", tls.VersionTLS12}} {
		t.Run(tc.name, func(t *testing.T) {
			addr := tlsCallbackAddr(t, &tls.Config{MinVersion: tls.VersionTLS13}, &tls.Config{MinVersion: tc.cbMinVer, Certificates: []tls.Certificate{pair}})
			wantGetRefused(t, tlsClientWith(cert, func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 }), "https://"+addr+"/healthz",
				"SECURITY: [tls-downgrade] TLS 1.2 client completed handshake despite outer MinVersion=TLS1.3 ("+tc.name+")")
			tlsGet(t, tlsClientWith(cert, func(c *tls.Config) { c.MinVersion = tls.VersionTLS13 }), "https://"+addr+"/healthz")
		})
	}
	t.Run("cipher-list-inherited-in-callback", func(t *testing.T) {
		const allowedCipher = tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256
		const blockedCipher = tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256
		addr := tlsCallbackAddr(t, &tls.Config{MinVersion: tls.VersionTLS12, CipherSuites: []uint16{allowedCipher}}, &tls.Config{Certificates: []tls.Certificate{pair}})
		clientWith := func(cipher uint16) *http.Client {
			return tlsClientWith(cert, func(c *tls.Config) { c.MaxVersion, c.CipherSuites = tls.VersionTLS12, []uint16{cipher} })
		}
		wantGetRefused(t, clientWith(blockedCipher), "https://"+addr+"/healthz", "SECURITY: [tls-ciphers] client negotiated disallowed cipher suite through GetConfigForClient")
		tlsGet(t, clientWith(allowedCipher), "https://"+addr+"/healthz")
	})
}

// Property: a TLS listener never accepts cleartext HTTP/2 (h2c), even when
// WithHTTPProtocols enables UnencryptedHTTP2 alongside WithTLS.
func TestTLSRefusesCleartextH2C(t *testing.T) {
	certFile, keyFile, cert := tempCertPair(t, 1)
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	protos.SetUnencryptedHTTP2(true)
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile}), WithHTTPProtocols(protos)))
	wantGetRefused(t, h2cClient(), "http://"+addr+"/healthz", "SECURITY: [tls-h2c] cleartext HTTP/2 succeeded on TLS listener")
	wantEq(t, tlsGet(t, pinnedClient(cert), "https://"+addr+"/healthz").StatusCode, http.StatusOK)
}

// testCert writes a self-signed loopback certificate with the given
// serial to certFile and keyFile and returns it for a client's pool.
func testCert(t *testing.T, serial int64, certFile, keyFile string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	must(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	must(t, err)
	must(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	must(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return cert
}

// serveOn starts app on a loopback port and returns the bound address
// and the banner it printed.
func serveOn(t *testing.T, app *App) (string, *bytes.Buffer) {
	t.Helper()
	var banner bytes.Buffer
	app.startupOutput = &banner
	app.Config.DisableSignalHandling = true
	addr, done := startForTest(t, app)
	t.Cleanup(func() { stopForTest(t, app, done) })
	return addr, &banner
}

// pinnedClient trusts only roots and speaks HTTP/2 when the server offers it.
func pinnedClient(roots ...*x509.Certificate) *http.Client {
	pool := x509.NewCertPool()
	for _, c := range roots {
		pool.AddCert(c)
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true, DisableKeepAlives: true}
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

func TestTLSServesHTTPS(t *testing.T) {
	certFile, keyFile, cert := tempCertPair(t, 1)
	addr, banner := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))
	resp := tlsGet(t, pinnedClient(cert), "https://"+addr+"/healthz")
	checkEq(t, resp.StatusCode, http.StatusOK)
	checkEq(t, resp.ProtoMajor, 2)
	checkFalsef(t, resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12, "TLS state = %+v", resp.TLS)
	checkContains(t, banner.String(), "https://"+addr)
	checkNotContains(t, banner.String(), "http://"+addr)
	if plain, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr + "/healthz"); err == nil {
		body, _ := io.ReadAll(plain.Body)
		_ = plain.Body.Close()
		checkFalsef(t, plain.StatusCode == http.StatusOK, "plain HTTP served the app: %s", body)
	}
}

func tls11Client(cert *x509.Certificate) *http.Client {
	return tlsClientWith(cert, func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 })
}

func TestTLSRefusesOldVersions(t *testing.T) {
	certFile, keyFile, cert := tempCertPair(t, 1)
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))
	wantGetRefused(t, tls11Client(cert), "https://"+addr+"/healthz", "a TLS 1.1 client completed a handshake")
}

// A Config whose GetConfigForClient hands back a TLS 1.0 config still
// refuses an old client: the callback's config replaces the outer one
// for the handshake, so the minimum has to hold there too.
func TestTLSCallbackConfigKeepsMinimum(t *testing.T) {
	pair, cert := loadTempKeyPair(t, 1)
	addr := tlsCallbackAddr(t, &tls.Config{}, &tls.Config{MinVersion: tls.VersionTLS10, Certificates: []tls.Certificate{pair}})
	wantGetRefused(t, tls11Client(cert), "https://"+addr+"/healthz", "a TLS 1.1 client completed a handshake through GetConfigForClient")
	tlsGet(t, pinnedClient(cert), "https://"+addr+"/healthz")
}

// Every URL the app prints or records for itself names https under TLS:
// a setup link that said http would send its token in the clear.
func TestTLSAppURLsAreHTTPS(t *testing.T) {
	clearSetupEnv(t)
	t.Setenv(localrun.EnvDir, t.TempDir())
	certFile, keyFile, _ := tempCertPair(t, 1)
	addr, banner := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile}), WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
	checkContains(t, banner.String(), "https://"+addr+"/setup")
	recs, err := localrun.List()
	must(t, err)
	checkFalsef(t, len(recs) != 1 || !strings.HasPrefix(recs[0].URL, "https://"), "local run records = %+v, want one https URL", recs)
}

func TestTLSReloadsRenewedCert(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	newCert, newKey := filepath.Join(dir, "new-cert.pem"), filepath.Join(dir, "new-key.pem")
	client := pinnedClient(testCert(t, 1, certFile, keyFile), testCert(t, 2, newCert, newKey))
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))
	serialOf := func() int64 {
		return tlsGet(t, client, "https://"+addr+"/healthz").TLS.PeerCertificates[0].SerialNumber.Int64()
	}
	wantEq(t, serialOf(), int64(1))
	// Renew the way certbot does: new bytes at the same paths.
	later := time.Now().Add(2 * time.Second)
	for from, to := range map[string]string{newCert: certFile, newKey: keyFile} {
		b, err := os.ReadFile(from)
		must(t, err)
		must(t, os.WriteFile(to, b, 0o600))
		must(t, os.Chtimes(to, later, later))
	}
	checkEq(t, serialOf(), int64(2))
}

func localCAClient(t *testing.T, dir, addr string) (*http.Client, []byte) {
	t.Helper()
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	must(t, err)
	return trustingClient(t, caPEM, addr), caPEM
}

// LocalCA serves HTTPS that a client trusting only the authority's ca.crt
// accepts, at the app's address and at its configured name, and serves
// that certificate at LocalCACertPath for devices to install.
func TestTLSLocalCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: dir, Hosts: []string{"shop.local"}}})))
	client, caPEM := localCAClient(t, dir, addr)
	_, port, _ := net.SplitHostPort(addr)
	for _, host := range []string{"127.0.0.1", "localhost", "shop.local"} {
		checkEq(t, tlsGet(t, client, "https://"+net.JoinHostPort(host, port)+"/healthz").StatusCode, http.StatusOK, host)
	}
	resp, err := client.Get("https://" + addr + LocalCACertPath)
	must(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	checkEq(t, resp.StatusCode, http.StatusOK)
	checkTrue(t, bytes.Equal(body, caPEM), "ca.crt body mismatch")
	checkEq(t, resp.Header.Get("Content-Type"), "application/x-x509-ca-cert")
	checkNotContains(t, string(body), "PRIVATE")
}

// LocalCA serves no version below TLS 1.2.
func TestTLSLocalCASetsFloor(t *testing.T) {
	cfg, err := NewApp(WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: filepath.Join(t.TempDir(), "ca")}})).serverTLSConfig()
	must(t, err)
	wantEq(t, cfg.MinVersion, uint16(tls.VersionTLS12))
}

// trustingClient trusts only caPEM and dials addr whatever the URL's host.
func trustingClient(t *testing.T, caPEM []byte, addr string) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	wantTruef(t, pool.AppendCertsFromPEM(caPEM), "ca.crt holds no certificate:\n%s", caPEM)
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

// The certificate download stays at LocalCACertPath, the path the startup
// log names, when the app's router carries a prefix.
func TestLocalCACertPathIgnoresTheRouterPrefix(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	addr, _ := serveOn(t, NewApp(WithRouter(router.New().Group("/app")), WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: dir}})))
	client, _ := localCAClient(t, dir, addr)
	checkEq(t, tlsGet(t, client, "https://"+addr+LocalCACertPath).StatusCode, http.StatusOK)
}

func TestTLSConfigRefused(t *testing.T) {
	certFile, keyFile, _ := tempCertPair(t, 1)
	dir := filepath.Dir(certFile)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	must(t, err)
	certs := []tls.Certificate{pair}
	// Each case names the refusal it expects, so a case cannot pass on a different check that happens to run first.
	for name, tc := range map[string]struct {
		cfg  TLSConfig
		want string
	}{
		"nothing":               {TLSConfig{}, "exactly one"},
		"cert without key":      {TLSConfig{CertFile: certFile}, "both CertFile and KeyFile"},
		"files and autocert":    {TLSConfig{CertFile: certFile, KeyFile: keyFile, AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: dir}}, "exactly one"},
		"files and config":      {TLSConfig{CertFile: certFile, KeyFile: keyFile, Config: &tls.Config{}}, "exactly one"},
		"autocert no domain":    {TLSConfig{AutoCert: &AutoCertConfig{CacheDir: dir}}, "needs Domains"},
		"autocert empty domain": {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com", ""}, CacheDir: dir}}, "empty domain"},
		"autocert no cache":     {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}}}, "needs CacheDir"},
		"config tls 1.0":        {TLSConfig{Config: &tls.Config{MinVersion: tls.VersionTLS10, Certificates: certs}}, "below TLS 1.2"},
		"config no cert":        {TLSConfig{Config: &tls.Config{}}, "no certificate"},
		"missing cert file":     {TLSConfig{CertFile: filepath.Join(dir, "nope.pem"), KeyFile: keyFile}, "TLS certificate"},
		"files and local ca":    {TLSConfig{CertFile: certFile, KeyFile: keyFile, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"autocert and local ca": {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: dir}, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"config and local ca":   {TLSConfig{Config: &tls.Config{Certificates: certs}, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"local ca no dir":       {TLSConfig{LocalCA: &LocalCAConfig{}}, "needs Dir"},
		"local ca public host":  {TLSConfig{LocalCA: &LocalCAConfig{Dir: filepath.Join(dir, "ca"), Hosts: []string{"shop.example.com"}}}, "public authority"},
	} {
		t.Run(name, func(t *testing.T) { wantStartRefused(t, NewApp(WithTLS(tc.cfg)), tc.want) })
	}
}

func TestHTTPProtocolsServesH2C(t *testing.T) {
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	addr, _ := serveOn(t, NewApp(WithHTTPProtocols(protos)))
	checkEq(t, tlsGet(t, h2cClient(), "http://"+addr+"/healthz").ProtoMajor, 2)
}

func TestDefaultServerIsHTTP1Only(t *testing.T) {
	addr, _ := serveOn(t, NewApp())
	if resp, err := h2cClient().Get("http://" + addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		checkFalse(t, resp.ProtoMajor == 2, "the default server spoke h2c")
	}
}

func TestTLSAutoCertFromDeploy(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com,www.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", cache)
	t.Setenv("GOFASTR_TLS_EMAIL", "ops@example.com")
	t.Setenv("GOFASTR_TLS_STAGING", "1")
	app := NewApp()
	wantFalse(t, app.Config.TLS == nil || app.Config.TLS.AutoCert == nil, "no AutoCert from the deploy environment")
	ac := app.Config.TLS.AutoCert
	wantFalsef(t, strings.Join(ac.Domains, ",") != "shop.example.com,www.example.com" || ac.Email != "ops@example.com" || ac.CacheDir != filepath.Join(cache, "staging") || ac.DirectoryURL != "https://acme-staging-v02.api.letsencrypt.org/directory", "staging config = %+v", ac)
	must(t, err2(app.serverTLSConfig()))
	t.Setenv("GOFASTR_TLS_STAGING", "")
	prod := NewApp().Config.TLS.AutoCert
	wantFalsef(t, prod.CacheDir != cache || prod.DirectoryURL != "", "production config = %+v", prod)
	cfg := NewApp(WithTLS(TLSConfig{CertFile: "cert", KeyFile: "key"})).Config.TLS
	checkFalsef(t, cfg.CertFile != "cert" || cfg.AutoCert != nil, "deploy settings replaced WithTLS: %+v", cfg)
	t.Setenv("GOFASTR_TLS_CACHE_DIR", "")
	checkErrContains(t, err2(NewApp().serverTLSConfig()), "CacheDir")
}

func TestTLSAutoCertFromDeployStagingValuesAndDiscardWarning(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", cache)
	for _, off := range []string{"", " ", "0", "false", "FALSE"} {
		t.Setenv("GOFASTR_TLS_STAGING", off)
		prod := NewApp().Config.TLS.AutoCert
		wantFalsef(t, prod.CacheDir != cache || prod.DirectoryURL != "", "GOFASTR_TLS_STAGING=%q: config = %+v", off, prod)
	}
	t.Setenv("GOFASTR_TLS_STAGING", "yes")
	checkErrContains(t, err2(NewApp().serverTLSConfig()), "GOFASTR_TLS_STAGING")
	t.Setenv("GOFASTR_TLS_STAGING", "")
	buf, logger := warnBuffer()
	NewApp(WithLogger(logger), WithTLS(TLSConfig{CertFile: "cert", KeyFile: "key"}), WithConfig(AppConfig{Name: "shop"}))
	checkContains(t, buf.String(), "TLS")
}

func TestTLSDeployShapeRefusesAutoCertFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", t.TempDir())
	for _, shape := range []DeployShape{{Replicas: 2}, {Disk: DiskEphemeral}} {
		checkErrContains(t, NewApp(WithDeployShape(shape)).checkDeployShape(t.Context(), true), "AutoCert")
	}
}
