package framework

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/outbox"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/devpreview"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func roleApp(t *testing.T, role Role, opts ...AppOption) *App {
	t.Helper()
	t.Setenv("GOFASTR_ROLE", "")
	return bareApp(append([]AppOption{WithRole(role)}, opts...)...)
}

// A freshly built app with no role option and no GOFASTR_ROLE env defaults
// to RoleAll, today's behavior, so existing apps are untouched.
func TestRole_DefaultIsAll(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "") // force unset regardless of runner env
	wantEq(t, bareApp().Role(), RoleAll)
}

// GOFASTR_ROLE selects the role at deploy time (case-insensitive).
func TestRole_EnvSetsRole(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "SERVE")
	wantEq(t, bareApp().Role(), RoleServe)
}

// An explicit WithRole wins over GOFASTR_ROLE.
func TestRole_WithRoleBeatsEnv(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "serve")
	wantEq(t, bareApp(WithRole(RoleWorker)).Role(), RoleWorker)
}

// An unknown WithRole value panics in NewApp. Fail loud, never silently
// fall back to all (a typo'd role would run the wrong workload).
func TestRole_BadOptionPanics(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	mustPanicContains(t, "invalid role", func() { bareApp(WithRole(Role("bogus"))) })
}

// A bogus GOFASTR_ROLE value fails loudly too, never a silent fallback.
func TestRole_BadEnvPanics(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "supercomputer")
	mustPanicContains(t, "GOFASTR_ROLE", func() { bareApp() })
}

// fakeStartStop satisfies the schedulerStartStop interface AddQueue takes.
// It records whether Start/Close ran so tests can assert the worker-scoped
// gate fired (or didn't) for a given role.
type fakeStartStop struct {
	starts atomic.Int32
	closes atomic.Int32
}

func (f *fakeStartStop) Start(context.Context) { f.starts.Add(1) }
func (f *fakeStartStop) Close() error          { f.closes.Add(1); return nil }

// startOnRandomPort runs app.Start on :0, waits for OnReady, and returns the
// bound address plus a stop function. Signal handling is disabled so
// concurrent tests don't fight over the process signal mask. stop is
// idempotent (sync.Once) and registered via t.Cleanup; tests that assert
// post-shutdown state call it explicitly first.
func startOnRandomPort(t *testing.T, app *App) (addr string, stop func()) {
	t.Helper()
	app.Config.DisableSignalHandling = true
	addr, done := startForTest(t, app)
	var once sync.Once
	stop = func() {
		once.Do(func() {
			// Flush the shared client's keep-alive pool first (Go 1.27 keep-alive vs StateNew 5s issue 22682).
			http.DefaultClient.CloseIdleConnections()
			watchdogDone := make(chan struct{})
			go func() {
				select {
				case <-time.After(4 * time.Second):
					buf := make([]byte, 1<<20)
					t.Logf("goroutines while Shutdown hangs (4s in):\n%s", buf[:runtime.Stack(buf, true)])
				case <-watchdogDone:
				}
			}()
			err := shutdownWithTimeout(app, 5*time.Second)
			close(watchdogDone)
			mustf(t, err, "Shutdown")
			_ = waitDone(t, done, 5*time.Second, "Start after Shutdown")
		})
	}
	t.Cleanup(stop)
	return addr, stop
}

func sqliteDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

// postsEntity builds an EntityConfig matching the outbox wiring tests.
func postsEntity() entity.EntityConfig {
	return entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false)
}

// get is a tiny helper for HTTP assertions against a live server.
func get(t *testing.T, addr, path string) *http.Response {
	t.Helper()
	resp, err := http.Get("http://" + addr + path)
	mustf(t, err, "GET %s", path)
	return resp
}

// post is the mutating counterpart of the get helper above.
func post(t *testing.T, addr, path, contentType, body string) *http.Response {
	t.Helper()
	resp, err := http.Post("http://"+addr+path, contentType, strings.NewReader(body))
	mustf(t, err, "POST %s", path)
	return resp
}

func getStatus(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	resp := get(t, addr, path)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(body)
}

func getCode(t *testing.T, addr, path string) int {
	t.Helper()
	code, _ := getStatus(t, addr, path)
	return code
}

func newRolePostsApp(t *testing.T, role Role, opts ...AppOption) *App {
	t.Helper()
	app := roleApp(t, role, append([]AppOption{WithDB(sqliteDB(t))}, opts...)...)
	app.Entity("posts", postsEntity())
	return app
}

func wantNotServed(t *testing.T, addr string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		wantEq(t, getCode(t, addr, p), http.StatusNotFound, p)
	}
}

// runRoleQueueScenario boots an app in role with a fakeStartStop queue
// registered, stops it, and pins how many times the queue was started
// and closed.
func runRoleQueueScenario(t *testing.T, role Role, label string, wantStarts, wantCloses int32) {
	t.Helper()
	app := roleApp(t, role)
	f := &fakeStartStop{}
	app.AddQueue(f)
	_, stop := startOnRandomPort(t, app)
	stop() // explicit so the Close assertion sees post-shutdown state
	wantEq(t, f.starts.Load(), wantStarts, label+" starts")
	wantEq(t, f.closes.Load(), wantCloses, label+" closes")
}

func newOutboxRoleApp(t *testing.T, role Role, delivered *atomic.Int32) *App {
	t.Helper()
	db := sqliteDB(t)
	app := roleApp(t, role, WithDB(db),
		WithOutbox(outbox.WithHandlerGrace(0), outbox.WithPollInterval(50*time.Millisecond)),
		WithOutboxConsumer("witness", "test.created", func(context.Context, event.Event) error { delivered.Add(1); return nil }),
	)
	startOnRandomPort(t, app)
	mustf(t, err2(app.Outbox().Append(context.Background(), db, "test.created", map[string]string{"k": "v"})), "Append")
	return app
}

// In RoleServe, AddQueue's worker does not start, and Close is never called
// on shutdown, a serve-only process never owns a queue it would drain.
func TestServeRole_QueueDoesNotStart(t *testing.T) { runRoleQueueScenario(t, RoleServe, "serve", 0, 0) }

// In RoleServe the outbox relay never starts: a staged row is never
// delivered. This is the cheapest observable that the relay block in Start
// is gated.
func TestServeRole_OutboxRelaySkipped(t *testing.T) {
	var delivered atomic.Int32
	newOutboxRoleApp(t, RoleServe, &delivered)
	time.Sleep(300 * time.Millisecond) // 6x the poll interval, enough to be sure
	wantEq(t, delivered.Load(), int32(0))
}

// In RoleServe, a cron scheduler is not started. Cron shares the same
// onWorkerStart gate as AddQueue (proven by TestServeRole_QueueDoesNotStart);
// this test confirms AddCron + serve Start+Shutdown is clean, no hang from
// a drain waiting on a scheduler that was never started.
func TestServeRole_CronCleanLifecycle(t *testing.T) {
	app := roleApp(t, RoleServe)
	s := cron.NewScheduler()
	mustf(t, s.Register(cron.CronJob{Name: "noop", Spec: "* * * * *", Run: okCheck}), "register cron job")
	app.AddCron(s)
	startOnRandomPort(t, app) // cleanup Shutdown must not hang
}

// A serve-only process still serves the full app router (health + entity
// CRUD). Guards against an accidental over-narrowing of the serve surface.
func TestServeRole_ServesFullRouter(t *testing.T) {
	addr, _ := startOnRandomPort(t, newRolePostsApp(t, RoleServe))
	wantEq(t, getCode(t, addr, "/healthz"), http.StatusOK)
	wantFalse(t, getCode(t, addr, "/posts") == http.StatusNotFound, "/posts on serve role: got 404 — serve surface over-narrowed to the worker mux")
}

// In RoleWorker, /healthz and /readyz respond on the bound address.
func TestWorkerRole_HealthResponds(t *testing.T) {
	addr, _ := startOnRandomPort(t, roleApp(t, RoleWorker))
	code, body := getStatus(t, addr, "/healthz")
	wantEq(t, code, http.StatusOK)
	wantEq(t, body, "ok")
	wantEq(t, getCode(t, addr, "/readyz"), http.StatusOK)
}

// In RoleWorker, an entity CRUD route is NOT served, the worker binds addr
// but serves only the health surface, never the app router.
func TestWorkerRole_EntityRouteNotServed(t *testing.T) {
	addr, _ := startOnRandomPort(t, newRolePostsApp(t, RoleWorker))
	wantNotServed(t, addr, "/posts", "/openapi.json", "/.well-known/agent-skills/index.json")
}

// In RoleWorker, AddQueue's worker DOES start and Close runs on shutdown.
func TestWorkerRole_QueueStarts(t *testing.T) { runRoleQueueScenario(t, RoleWorker, "worker", 1, 1) }

// In RoleWorker the outbox relay runs: a staged row is delivered to the
// declared consumer.
func TestWorkerRole_OutboxRelayRuns(t *testing.T) {
	var delivered atomic.Int32
	newOutboxRoleApp(t, RoleWorker, &delivered)
	pollUntil(2*time.Second, 20*time.Millisecond, func() bool { return delivered.Load() > 0 })
	wantEq(t, delivered.Load(), int32(1))
}

// In RoleWorker, a cron scheduler is started by the app and the job is
// reachable. We confirm wiring via RunOnce (the loop aligns to a minute
// boundary, too slow for a unit test); the start gate itself is the shared
// onWorkerStart mechanism proven by the queue tests.
func TestWorkerRole_CronWired(t *testing.T) {
	app := roleApp(t, RoleWorker)
	fired := make(chan struct{}, 1)
	s := cron.NewScheduler()
	mustf(t, s.Register(cron.CronJob{
		Name: "ping", Spec: "* * * * *",
		Run: func(context.Context) error {
			select {
			case fired <- struct{}{}:
			default:
			}
			return nil
		},
	}), "register cron job")
	app.AddCron(s)
	startOnRandomPort(t, app)
	s.RunOnce(context.Background(), time.Now())
	waitClosed(t, fired, time.Second, "cron job did not fire via RunOnce — AddCron wiring broken")
}

// In RoleAll, AddQueue's worker starts AND the full router serves, exactly
// today's behavior, so existing apps are untouched.
func TestAllRole_QueueStartsAndRouterServes(t *testing.T) {
	app := roleApp(t, RoleAll)
	f := &fakeStartStop{}
	app.AddQueue(f)
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, f.starts.Load(), int32(1))
	wantEq(t, getCode(t, addr, "/healthz"), http.StatusOK)
}

// A serve-only Shutdown returns no error and does not call Close on the
// never-started queue (no Start was ever called either).
func TestServeRole_ShutdownClean(t *testing.T) {
	app := roleApp(t, RoleServe)
	f := &fakeStartStop{}
	app.AddQueue(f)
	mustf(t, shutdownWithTimeout(app, 3*time.Second), "serve Shutdown returned error")
	wantEq(t, f.starts.Load(), int32(0))
	wantEq(t, f.closes.Load(), int32(0))
}

// A worker Shutdown closes the started queue cleanly.
func TestWorkerRole_ShutdownClosesQueue(t *testing.T) {
	app := roleApp(t, RoleWorker)
	f := &fakeStartStop{}
	app.AddQueue(f)
	startOnRandomPort(t, app) // starts the queue; cleanup Shutdown closes it
	mustf(t, shutdownWithTimeout(app, 3*time.Second), "worker Shutdown returned error")
	wantEq(t, f.closes.Load(), int32(1))
}

// In RoleAgent, the /mcp mount is served: the MCP initialize handshake
// (deliberately credential-free) completes over HTTP, and health probes
// answer like every other role.
func TestAgentRole_ServesMCPMountAndHealth(t *testing.T) {
	addr, _ := startOnRandomPort(t, newRolePostsApp(t, RoleAgent, WithMCP()))
	resp := post(t, addr, "/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"role-test","version":"0"}}}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusOK)
	wantNotContains(t, string(body), `"error"`)
	wantContains(t, string(body), "serverInfo")
	for _, p := range []string{"/mcp/server-card", "/healthz"} {
		wantEq(t, getCode(t, addr, p), http.StatusOK, p)
	}
}

// In RoleAgent, an entity CRUD route is NOT served, nor OpenAPI or the
// well-known discovery endpoints: the mux forwards only /mcp paths, the
// browser/API surface stays unreachable from an agent-role listener.
func TestAgentRole_EntityRouteNotServed(t *testing.T) {
	addr, _ := startOnRandomPort(t, newRolePostsApp(t, RoleAgent, WithMCP()))
	wantNotServed(t, addr, "/posts", "/openapi.json", "/.well-known/agent-skills/index.json")
}

// In RoleAgent, worker-scoped consumers do not start (same gate as
// RoleServe): a queued job's Start is never called.
func TestAgentRole_QueueDoesNotStart(t *testing.T) { runRoleQueueScenario(t, RoleAgent, "agent", 0, 0) }

// GOFASTR_ROLE=agent resolves to RoleAgent (deploy-time selection parity
// with serve/worker).
func TestRole_EnvSetsAgentRole(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "agent")
	wantEq(t, bareApp().Role(), RoleAgent)
}

// Flags and SetFlagStore install the App's evaluator as the process-wide
// default, so with two Apps in one process featureflag.Bool(ctx, ...) in
// the first App's handler read the second App's store (2026-10-27 S34).
// The App puts its own evaluator on every request context, and an App
// with no evaluator yet stamps none, so neither reads the other's.
func TestFlagsFollowTheRequestsApp(t *testing.T) {
	storeA := featureflag.NewMemoryStore()
	must(t, storeA.Set(featureflag.Flag{Key: "beta", Enabled: true, Rollout: 100}))
	a, b, bare := NewApp().SetFlagStore(storeA), NewApp().SetFlagStore(featureflag.NewMemoryStore()), NewApp()
	t.Cleanup(func() { featureflag.SetDefault(nil) })
	for _, tc := range []struct {
		name string
		app  *App
		want bool
	}{{"first app", a, true}, {"second app", b, false}, {"app without flags", bare, false}} {
		t.Run(tc.name, func(t *testing.T) {
			featureflag.SetDefault(a.Flags()) // names a's evaluator so fallback on bare would read true
			var got, saw bool
			tc.app.Router().Get("/probe", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, saw = featureflag.Bool(r.Context(), "beta"), true }))
			if tc.app == a {
				featureflag.SetDefault(b.Flags())
			}
			serveReq(t, tc.app.Router(), http.MethodGet, "/probe", nil)
			wantTrue(t, saw, "probe handler did not run")
			wantEq(t, got, tc.want)
		})
	}
}

func TestApp_FlagsLazyDefaultsToMemoryStore(t *testing.T) {
	a := bareApp()
	e := a.Flags()
	wantFalse(t, e == nil, "Flags() returned nil evaluator")
	wantTrue(t, a.Flags() == e, "Flags() should be idempotent")
}

func TestApp_SetFlagStoreReplacesEvaluator(t *testing.T) {
	a, s := bareApp(), featureflag.NewMemoryStore()
	_ = s.Set(featureflag.Flag{Key: "f1", Enabled: true, Rollout: 100})
	a.SetFlagStore(s)
	wantTrue(t, a.IsEnabled(context.Background(), "f1"), "expected f1 on after wiring store")
	wantFalse(t, a.IsEnabled(context.Background(), "missing"), "missing flag should be off")
}

func TestApp_IsEnabledUsesEvalContext(t *testing.T) {
	a, s := bareApp(), featureflag.NewMemoryStore()
	_ = s.Set(featureflag.Flag{Key: "beta", Enabled: true, Users: []string{"alice"}})
	a.SetFlagStore(s)
	wantTrue(t, a.IsEnabled(featureflag.WithContext(context.Background(), featureflag.EvalContext{UserID: "alice"}), "beta"), "alice should see beta")
	wantFalse(t, a.IsEnabled(featureflag.WithContext(context.Background(), featureflag.EvalContext{UserID: "bob"}), "beta"), "bob should not see beta")
}

// Serving leaves os.Args[0] alone: a test that re-runs its own binary
// reads it, and in Go rewriting it never changed the name ps shows.
func TestServeLeavesArgv0Alone(t *testing.T) {
	argv0 := os.Args[0]
	t.Cleanup(func() { os.Args[0] = argv0 })
	app := quietServeApp()
	_, done := serveListenerForTest(t, app, newPipeListener())
	checkEq(t, os.Args[0], argv0)
	must(t, app.Shutdown(context.Background()))
	<-done
}

// servePreviewTestApp serves an app on a listener bound to bind, waits until
// it is ready and returns its port; the app shuts down when the test ends.
func servePreviewTestApp(t *testing.T, bind string) string {
	t.Helper()
	app := quietServeApp()
	ln, err := net.Listen("tcp4", bind)
	must(t, err)
	_, done := serveListenerForTest(t, app, ln)
	t.Cleanup(func() { stopForTest(t, app, done) })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// answersPreviewHop sends the preview probe with the origin key over
// loopback and reports whether the app answered it as the wrapped origin.
func answersPreviewHop(t *testing.T, port string) (bool, int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+devpreview.ProbePath, nil)
	must(t, err)
	req.Header.Set(devpreview.OriginKeyHeader, "test-origin")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	must(t, err)
	resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent && resp.Header.Get(devpreview.OriginReadyHeader) == "1", resp.StatusCode
}

func TestHTTPHostAnswersThePreviewHopOnlyOnALoopbackBind(t *testing.T) {
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	for _, tc := range []struct {
		bind    string
		wrapped bool
	}{{"127.0.0.1:0", true}, {"0.0.0.0:0", false}} {
		t.Run(tc.bind, func(t *testing.T) {
			got, _ := answersPreviewHop(t, servePreviewTestApp(t, tc.bind))
			wantEq(t, got, tc.wrapped, tc.bind)
		})
	}
}

func TestHTTPHostAnswersThePreviewHopOnceSetupCompletes(t *testing.T) {
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	clearSetupEnv(t)
	addr, _ := startOnRandomPort(t, bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
	_, port, _ := net.SplitHostPort(addr)
	got, status := answersPreviewHop(t, port)
	wantFalsef(t, got, "the preview hop reached an app still in setup (status %d)", status)
	postSetup(t, addr)
	got, status = answersPreviewHop(t, port)
	wantTruef(t, got, "the preview hop stayed closed after setup completed (status %d)", status)
}

// A Shutdown during boot reaches the HTTP host before its Run: Stop
// releases the caller's listener, no server is ever adopted, and neither
// the banner nor OnReady runs. Serve still closes the listener exactly
// once and returns nil.
func TestServeStopDuringBootReleasesListener(t *testing.T) {
	app := quietServeApp()
	banner := app.startupOutput.(*bytes.Buffer)
	var readyRan atomic.Bool
	app.OnReady(func(string) { readyRan.Store(true) })
	entered := make(chan struct{})
	app.OnStart(func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() })
	ln := &countingListener{pipeListener: newPipeListener()}
	done := runAsync(func() error { return app.Serve(ln) })
	<-entered
	mustf(t, shutdownWithTimeout(app, 5*time.Second), "Shutdown")
	wantTrue(t, ln.isClosed(), "Shutdown returned with the caller's listener still open")
	mustf(t, waitDone(t, done, 5*time.Second, "Serve"), "Serve")
	wantEq(t, ln.closes.Load(), int32(1))
	app.serverMu.Lock()
	srv, wrapped := app.server, app.serverWrapped
	app.serverMu.Unlock()
	wantFalsef(t, srv != nil || wrapped, "a stopped boot built a server (server %v, wrapped %v)", srv != nil, wrapped)
	wantFalsef(t, readyRan.Load() || banner.Len() != 0, "OnReady ran %v, banner %q", readyRan.Load(), banner.String())
}

// stopAtValidation requests a Shutdown from the last boot phase and
// returns once the stop is recorded: the window between the final phase
// and the host's start.
type stopAtValidation struct {
	stubMount
	app *App
}

func (v *stopAtValidation) ValidateBoot() {
	go func() { _ = shutdownWithTimeout(v.app, 5*time.Second) }()
	pollUntil(5*time.Second, time.Millisecond, v.app.stopRequestedNow)
}

type countingHost struct{ runs, stops atomic.Int32 }

func (h *countingHost) Run(ctx context.Context, _ *Session) error {
	h.runs.Add(1)
	<-ctx.Done()
	return nil
}
func (h *countingHost) Stop(context.Context) error { h.stops.Add(1); return nil }

func assertServicesNotReady(t *testing.T, app *App, msg string) {
	t.Helper()
	select {
	case <-app.ServicesReady():
		t.Fatal(msg)
	default:
	}
}

func newNopSupervisor(t *testing.T) *ProcessModuleSupervisor {
	t.Helper()
	sup, err := NewProcessModuleSupervisor(SupervisorConfig{Store: newTestStore(t), Broker: NopBroker{}})
	must(t, err)
	return sup
}

// A Shutdown that lands after the last boot phase but before the host
// starts is caught where boot ends: the host never runs, ServicesReady
// never closes, and the teardown still completes.
func TestStopAtEndOfBootSkipsHost(t *testing.T) {
	app := quietServeApp()
	app.Mount(&stopAtValidation{app: app})
	var stopped atomic.Int32
	app.OnStop(func() error { stopped.Add(1); return nil })
	host := &countingHost{}
	mustf(t, waitDone(t, runAsync(func() error { return app.Run(context.Background(), host) }), 10*time.Second, "Run"), "Run")
	assertServicesNotReady(t, app, "ServicesReady closed after Shutdown began")
	wantEq(t, host.runs.Load(), int32(0))
	wantEq(t, host.stops.Load(), int32(1))
	wantEq(t, stopped.Load(), int32(1))
}

// A Shutdown that lands while a battery's OnStart runs stops
// runStartHooks before the process-module supervisor starts its loops,
// even when that OnStart then returns nil. The check right after
// Batteries.StartAll is the only guard in front of StartLoops: the
// per-hook checks cover only the OnStart hooks after it, so an OnStart
// hook that never runs proves nothing about the loops. A loop started
// there would spawn module children after the stop.
func TestStopDuringBatteryStartSkipsProcessModuleLoops(t *testing.T) {
	app := quietServeApp()
	sup := newNopSupervisor(t)
	app.processModules = sup
	entered, release := make(chan struct{}), make(chan struct{})
	app.RegisterBattery(&lcBattery{stubPlugin: stubPlugin{name: "gated-start"}, onStart: func(context.Context) error { close(entered); <-release; return nil }})
	var hookRan atomic.Bool
	app.OnStart(func(context.Context) error { hookRan.Store(true); return nil })
	done := runAsync(func() error { return app.Run(context.Background(), ServicesHost()) })
	<-entered
	stopped := runAsync(func() error { return shutdownWithTimeout(app, 5*time.Second) })
	pollUntil(5*time.Second, time.Millisecond, app.stopRequestedNow)
	close(release)
	mustf(t, waitDone(t, stopped, 10*time.Second, "Shutdown"), "Shutdown")
	mustf(t, waitDone(t, done, 10*time.Second, "Run"), "Run")
	wantFalse(t, sup.loopsStarted.Load(), "process-module loops started after Shutdown began")
	wantFalse(t, hookRan.Load(), "an OnStart hook ran after Shutdown began")
}

// A panic in the deferred start still ends the phase. Left marked
// running, it would take every later Shutdown's teardown and never run
// it. Hooks and batteries recover their own panics, so the panic comes
// from a supervisor slot StartLoops cannot start. shutdownMu is held so
// the Shutdown the failure triggers waits until the slot is removed;
// the teardown's Drain would fault on it too.
func TestDeferredStartPanicEndsThePhase(t *testing.T) {
	app := quietServeApp()
	sup := newNopSupervisor(t)
	sup.slots["faulty"] = nil
	app.processModules = sup
	var stopped atomic.Int32
	app.OnStop(func() error { stopped.Add(1); return nil })
	app.shutdownMu.Lock()
	mustPanic(t, func() { app.startDeferred() })
	app.serverMu.Lock()
	running := app.deferredStarting
	app.serverMu.Unlock()
	sup.mu.Lock()
	delete(sup.slots, "faulty")
	sup.mu.Unlock()
	app.shutdownMu.Unlock()
	wantFalse(t, running, "a panic left the deferred start marked running")
	pollUntil(10*time.Second, time.Millisecond, func() bool { return stopped.Load() > 0 })
	wantEq(t, stopped.Load(), int32(1))
	assertServicesNotReady(t, app, "ServicesReady closed after the deferred start panicked")
}

// A Shutdown that completes after boot but before the HTTP host adopts
// its server (here from a WrapServer wrapper, which runs while the
// handler is composed) leaves Start nothing to serve: no server is
// adopted, OnReady never fires, and Start returns nil.
func TestStartAdoptsNoServerAfterShutdown(t *testing.T) {
	app := quietServeApp()
	var readyRan atomic.Bool
	app.OnReady(func(string) { readyRan.Store(true) })
	app.WrapServer(func(h http.Handler) http.Handler { _ = shutdownWithTimeout(app, 5*time.Second); return h })
	done := runAsync(func() error { return app.Start("127.0.0.1:0") })
	select {
	case err := <-done:
		mustf(t, err, "Start")
	case <-time.After(10 * time.Second):
		sctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		app.serverMu.Lock()
		srv := app.server
		app.serverMu.Unlock()
		if srv != nil {
			_ = srv.Shutdown(sctx)
		}
		t.Fatal("Start served after Shutdown had finished")
	}
	app.serverMu.Lock()
	srv := app.server
	app.serverMu.Unlock()
	wantFalsef(t, srv != nil || readyRan.Load(), "server adopted %v, OnReady ran %v", srv != nil, readyRan.Load())
}

// sqliteCoded mimics modernc.org/sqlite's *Error: a result code behind a
// Code method. A cancelled BEGIN comes back as code 9, SQLITE_INTERRUPT.
// The real error cannot be produced on demand (the interrupt lands only
// inside the BEGIN itself); the race tests in host_run_test.go meet it.
type sqliteCoded int

func (c sqliteCoded) Error() string { return fmt.Sprintf("sqlite (%d)", int(c)) }
func (c sqliteCoded) Code() int     { return int(c) }

// reportsCanceled reports itself as context.Canceled the way net's dial
// error does, with no Unwrap.
type reportsCanceled struct{}

func (reportsCanceled) Error() string        { return "operation was canceled" }
func (reportsCanceled) Is(target error) bool { return target == context.Canceled }

// stopShaped decides which boot failures a pending stop swallows: only
// errors made entirely of the stop's cancellation.
func TestStopShaped(t *testing.T) {
	independent := errors.New("battery config is invalid")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, true},
		{"wrapped canceled", fmt.Errorf("run seeds: seed notes: %w", context.Canceled), true},
		{"dial canceled", &net.OpError{Op: "dial", Net: "tcp", Err: reportsCanceled{}}, true},
		{"tx rolled back by its context", fmt.Errorf("auto-migrate: migrate: commit: %w", sql.ErrTxDone), true},
		{"sqlite interrupt", fmt.Errorf("auto-migrate: migrate: begin tx: %w", sqliteCoded(9)), true},
		{"joined cancellations", errors.Join(context.Canceled, sql.ErrTxDone), true},
		{"sqlite busy", fmt.Errorf("begin tx: %w", sqliteCoded(5)), false},
		{"deadline", context.DeadlineExceeded, false},
		{"independent", fmt.Errorf("init plugins: %w", independent), false},
		{"joined with an independent failure", errors.Join(context.Canceled, independent), false},
		{"multi-wrap with an independent failure", fmt.Errorf("%w; %w", context.Canceled, independent), false},
		{"message only", errors.New("context canceled"), false},
	} {
		checkEq(t, stopShaped(tc.err), tc.want, tc.name)
	}
}

func spawnSystemdSocketChild(t *testing.T, network, bind string, extraEnv ...string) (string, *syncBuffer, func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	ln, err := net.Listen(network, bind)
	must(t, err)
	f, err := ln.(*net.TCPListener).File()
	must(t, err)
	cmd := exec.Command("sh", "-c", `LISTEN_PID=$$ LISTEN_FDS=1 exec "$0" -test.run=TestStartServesOnASocketFromSystemd`, self)
	cmd.Env = append(append(os.Environ(), "GOFASTR_SOCKET_CHILD=1"), extraEnv...)
	cmd.ExtraFiles = []*os.File{f}
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		f.Close()
		ln.Close()
		t.Skipf("no sh to start the child with: %v", err)
	}
	addr := ln.Addr().String()
	f.Close()
	ln.Close()
	return addr, &out, func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
}

func httpGetBody(t *testing.T, url string, onErr func(), errMsg func() string) string {
	t.Helper()
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(url)
	if err != nil {
		if onErr != nil {
			onErr()
		}
		t.Fatalf("%s: %v", errMsg(), err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	resp.Body.Close()
	return string(body)
}

// An app started with a socket from systemd serves on that socket, not
// on the address it was given: the port is the one systemd already
// holds, and the address asked for would find it taken. Started the way
// systemd starts a service: the socket at descriptor 3, LISTEN_FDS=1,
// LISTEN_PID the process's own.
func TestStartServesOnASocketFromSystemd(t *testing.T) {
	if os.Getenv("GOFASTR_SOCKET_CHILD") == "1" {
		app := quietServeApp()
		app.startupOutput = io.Discard
		app.Router().Get("/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("from the app")) }))
		app.Router().Get("/dev-tools", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, app.mcpControl) }))
		addr := "256.0.0.1:1"
		if given := os.Getenv("GOFASTR_SOCKET_CHILD_ADDR"); given != "" {
			addr = given
		}
		fmt.Fprintf(os.Stderr, "child: Start returned %v\n", app.Start(addr))
		os.Exit(4)
	}
	addr, out, kill := spawnSystemdSocketChild(t, "tcp", "127.0.0.1:0")
	defer kill()
	checkEq(t, httpGetBody(t, "http://"+addr+"/hello", nil, func() string { return "the app did not answer on the passed socket:\n" + out.String() }), "from the app")
}

// A deploy reads an app's binary for a marker before it hands the port
// to systemd. The marker must be in every binary that links the
// framework: this one does, and names it nowhere (the text below is put
// together at run time, so it is not the copy found).
func TestSocketMarkerIsInAnAppBinary(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	self, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	// Sprintf, not "+": the compiler folds joined constants into one.
	marker := []byte(fmt.Sprintf("gofastr:%s-socket-v%d", "systemd", len(path[:1])))
	checkTrue(t, bytes.Contains(self, marker), "the marker is not in a binary that links the framework")
}

// What a bind may expose is decided from the socket the app serves on,
// not from the address it was given. An app given "localhost:8080" and
// handed a socket on every interface (which is what gofastr deploy
// sets up) must lose its dev-only MCP tools, as one that opened
// 0.0.0.0 itself does. Found in review: the guard read the unused
// address, so a server deployed with GOFASTR_DEV set served the
// ungated dev tools to anyone who could reach the port.
func TestSocketFromSystemdDecidesTheDevToolsGuard(t *testing.T) {
	for bind, want := range map[string]string{"0.0.0.0:0": "false", "127.0.0.1:0": "true"} {
		addr, out, kill := spawnSystemdSocketChild(t, "tcp4", bind,
			"GOFASTR_SOCKET_CHILD_ADDR=localhost:8080", "GOFASTR_DEV=1", "GOFASTR_ENV=", "GOFASTR_DEV_MCP=", "GOFASTR_DEV_MCP_EXPOSE=")
		_, port, _ := net.SplitHostPort(addr)
		got := httpGetBody(t, "http://127.0.0.1:"+port+"/dev-tools", kill, func() string { return "socket on " + bind + "\n" + out.String() })
		kill()
		checkEq(t, got, want, bind)
	}
}

func setLocalRunDir(t *testing.T) {
	t.Helper()
	t.Setenv(localrun.EnvDir, t.TempDir())
}

func localRunRecords(t *testing.T) []localrun.Record {
	t.Helper()
	recs, err := localrun.List()
	must(t, err)
	return recs
}

// Start writes a local run record once the port is held, and the
// record is gone once Shutdown stops serving. A wildcard bind is
// recorded as a loopback URL a local client can dial.
func TestStartRecordsLocalRun(t *testing.T) {
	setLocalRunDir(t)
	app := bareApp(WithConfig(AppConfig{Name: "probe"}))
	app.SetLocalRunInfo(LocalRunInfo{Service: "dev.example.probe", MCPCommand: []string{"/bin/probe", "service", "mcp"}, Dev: true})
	addr, stop := serveForRecord(t, app, ":0")
	_, port, _ := net.SplitHostPort(addr)
	recs := localRunRecords(t)
	wantEq(t, len(recs), 1)
	r := recs[0]
	wantFalsef(t, r.Name != "probe" || r.URL != "http://127.0.0.1:"+port || r.Service != "dev.example.probe" || !slices.Equal(r.MCPCommand, []string{"/bin/probe", "service", "mcp"}) || !r.Dev || r.Exe == "" || r.Dir == "", "record = %+v", r)
	wantEq(t, r.MCPPath, "")
	stop()
	wantEq(t, len(localRunRecords(t)), 0)
}

// An app serving /mcp says so in its record.
func TestLocalRunRecordsMCPPath(t *testing.T) {
	setLocalRunDir(t)
	_, stop := serveForRecord(t, bareApp(WithMCP()), "127.0.0.1:0")
	defer stop()
	recs := localRunRecords(t)
	wantFalsef(t, len(recs) != 1 || recs[0].MCPPath != "/mcp" || recs[0].MCPURL() != recs[0].URL+"/mcp", "records = %+v", recs)
}

// GOFASTR_RUNS=off keeps a run out of the registry.
func TestLocalRunOptOut(t *testing.T) {
	setLocalRunDir(t)
	t.Setenv(localrun.EnvOff, "off")
	_, stop := serveForRecord(t, bareApp(), "127.0.0.1:0")
	defer stop()
	wantEq(t, len(localRunRecords(t)), 0)
}

// serveForRecord starts app on addr and returns the bound address and
// a stop func that shuts it down and waits for Start to return.
func serveForRecord(t *testing.T, app *App, addr string) (string, func()) {
	t.Helper()
	app.startupOutput = &bytes.Buffer{}
	bound, done := startAddrForTest(t, app, addr)
	return bound, func() { stopForTest(t, app, done) }
}

// A server bound to every interface with nothing marking it local is a
// deployment: it writes no record unless the environment forces one
// (#635: a container user with no home directory logged a warning on
// every start).
func TestLocalRunSkipsWildcardDeployment(t *testing.T) {
	t.Setenv(localrun.EnvDir, "")
	t.Setenv(localrun.EnvRuns, "")
	t.Setenv("GOFASTR_DEV", "0")
	t.Setenv("GOFASTR_ENV", "development")
	app := bareApp()
	wantFalse(t, app.isLocalRun("0.0.0.0") || app.isLocalRun("::") || app.isLocalRun("192.168.1.20"), "a wildcard or LAN bind with no host mark must not count as a local run")
	wantTrue(t, app.isLocalRun("127.0.0.1") && app.isLocalRun("::1"), "a loopback bind is a local run")
	for name, info := range map[string]LocalRunInfo{"service": {Service: "dev.example.probe"}, "dev": {Dev: true}, "mcp command": {MCPCommand: []string{"/bin/probe", "service", "mcp"}}} {
		marked := bareApp()
		marked.SetLocalRunInfo(info)
		checkTruef(t, marked.isLocalRun("0.0.0.0"), "%s: a host-marked run must register wherever it binds", name)
	}
	t.Setenv("GOFASTR_DEV", "1")
	wantTrue(t, bareApp().isLocalRun("0.0.0.0"), "a gofastr dev run must register wherever it binds")
}

// The same decision through Start: a wildcard bind with nothing marking
// it local writes no record, though the registry directory is set (it
// says where, not whether).
func TestLocalRunWildcardStartWritesNothing(t *testing.T) {
	setLocalRunDir(t)
	t.Setenv(localrun.EnvRuns, "")
	t.Setenv("GOFASTR_DEV", "0")
	_, stop := serveForRecord(t, bareApp(), ":0")
	defer stop()
	wantEq(t, len(localRunRecords(t)), 0)
}

// GOFASTR_RUNS=on registers a wildcard bind too.
func TestLocalRunForcedOn(t *testing.T) {
	setLocalRunDir(t)
	t.Setenv(localrun.EnvOff, "on")
	_, stop := serveForRecord(t, bareApp(), ":0")
	defer stop()
	wantEq(t, len(localRunRecords(t)), 1)
}

func withMigration(name, up, down string) AppOption {
	return WithMigrations(func(m *coremig.Migrator) {
		if err := m.Register(coremig.Migration{Version: 1, Name: name, Up: up, Down: down}); err != nil {
			panic(err)
		}
	})
}

func registerWidgets(m *coremig.Migrator) {
	if err := m.Register(coremig.Migration{Version: 1, Name: "create_widgets", Up: `CREATE TABLE widgets (id TEXT PRIMARY KEY NOT NULL, name TEXT)`, Down: `DROP TABLE widgets`}); err != nil {
		panic(err)
	}
}

func migratedTable(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	_, err := db.Exec("SELECT 1 FROM " + table + " WHERE 1 = 0")
	return err == nil
}

// migrateTestApp sets *hooked when an OnStart or OnReady hook runs, which
// migrate must not do.
func migrateTestApp(db *sql.DB, hooked *bool) *App {
	return generateTestApp(hooked, WithDB(db), WithMigrations(registerWidgets))
}

// generateTestApp declares posts in Go only; *hooked is set when an
// OnStart or OnReady hook runs, which migrate generate must not do.
func generateTestApp(hooked *bool, opts ...AppOption) *App {
	app := bareApp(opts...)
	app.Entity("posts", titleCfg())
	app.OnStart(func(context.Context) error { *hooked = true; return nil })
	app.OnReady(func(string) { *hooked = true })
	return app
}

func newGenApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := bareApp(opts...)
	app.Entity("posts", titleCfg())
	app.OnStart(func(context.Context) error { t.Error("unexpected OnStart hook"); return nil })
	app.OnReady(func(string) { t.Error("unexpected OnReady hook") })
	return app
}

func execMain(app *App, addr string, argv ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	return runMain(app, argv, addr, &stdout, &stderr), stdout.String(), stderr.String()
}

func mustExecMain(t *testing.T, app *App, addr string, argv ...string) (string, string) {
	t.Helper()
	code, stdout, stderr := execMain(app, addr, argv...)
	wantTruef(t, code == 0, "exit %d, stderr %q", code, stderr)
	return stdout, stderr
}

func wantMainFail(t *testing.T, app *App, addr string, wantCode int, wantStderr string, argv ...string) string {
	t.Helper()
	code, _, stderr := execMain(app, addr, argv...)
	wantEq(t, code, wantCode)
	wantContains(t, stderr, wantStderr)
	return stderr
}

func execMainTimed(t *testing.T, app *App, addr string, argv ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := make(chan int, 1)
	go func() { exit <- runMain(app, argv, addr, &stdout, &stderr) }()
	select {
	case code := <-exit:
		return code, stdout.String(), stderr.String()
	case <-time.After(10 * time.Second):
		_ = shutdownWithTimeout(app, 5*time.Second)
		t.Fatalf("%v kept running instead of exiting", argv)
		return -1, "", ""
	}
}

func execMainFunc(build func() (*App, string, error), argv ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	return runMainFunc(build, argv, &stdout, &stderr), stdout.String(), stderr.String()
}

func overrideMigrateSignals(t *testing.T, fn func() (<-chan os.Signal, func())) {
	t.Helper()
	prev := migrateSignals
	migrateSignals = fn
	t.Cleanup(func() { migrateSignals = prev })
}

func sqlFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	must(t, err)
	return matches
}

func readFirstSQL(t *testing.T, dir string) (string, string) {
	t.Helper()
	files := sqlFiles(t, dir)
	wantEq(t, len(files), 1)
	body, err := os.ReadFile(files[0])
	must(t, err)
	return files[0], string(body)
}

func TestMainMigrateAppliesSchemaWithoutServing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ready, stopped := false, false
		app := migrateTestApp(db, &ready)
		app.OnStop(func() error { stopped = true; return nil })
		code, stdout, stderr := execMainTimed(t, app, "127.0.0.1:0", "/srv/shop", "migrate", "up")
		wantTruef(t, code == 0, "exit %d, stderr %q", code, stderr)
		wantFalse(t, ready, "migrate ran an OnStart or OnReady hook")
		wantTrue(t, stopped, "migrate exited without running the OnStop hooks")
		wantTrue(t, migratedTable(t, db, "widgets"), "the versioned migration did not run")
		wantTrue(t, migratedTable(t, db, "posts"), "auto-migrate did not run")
		wantContains(t, stdout, "shop migrate: schema is up to date")
	})
}

func TestMainMigrateRefusesUnknownArguments(t *testing.T) {
	for _, args := range [][]string{{"down"}, {"up", "1"}, {"status"}} {
		db := openTestDB(t, DialectSQLite)
		ready := false
		wantMainFail(t, migrateTestApp(db, &ready), "127.0.0.1:0", 2, "usage: app migrate [up]", append([]string{"app", "migrate"}, args...)...)
		wantFalsef(t, ready || migratedTable(t, db, "widgets") || migratedTable(t, db, "posts"), "%v: a refused command touched the database or served", args)
	}
}

func TestMainMigrateWithoutDatabaseFails(t *testing.T) {
	wantMainFail(t, bareApp(), "127.0.0.1:0", 1, "WithDB", "app", "migrate")
}

func TestMainMigrateFailureExitsOne(t *testing.T) {
	app := bareApp(WithDB(openTestDB(t, DialectSQLite)), withMigration("broken", `CREATE TABLE`, ""))
	wantMainFail(t, app, "127.0.0.1:0", 1, "versioned migrations", "app", "migrate")
}

func TestStartAppliesVersionedMigrationsBeforeAutoMigrate(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := bareApp(WithDB(db), withMigration("create_posts", `CREATE TABLE posts (id TEXT PRIMARY KEY NOT NULL, legacy TEXT)`, ""))
	app.Entity("posts", titleCfg())
	_, stop := startOnRandomPort(t, app)
	stop()
	execSQL(t, db, `SELECT legacy, title FROM posts`)
}

func TestWithMigrationsWithoutDatabaseFailsStart(t *testing.T) {
	wantErrContains(t, bareApp(WithMigrations(registerWidgets)).Start("127.0.0.1:0"), "WithDB")
}

func TestMainMigrateRegisterPanicExitsOne(t *testing.T) {
	app := bareApp(WithDB(openTestDB(t, DialectSQLite)), WithMigrations(func(*coremig.Migrator) { panic("migration 3: duplicate version") }))
	wantMainFail(t, app, "127.0.0.1:0", 1, "register function panicked", "app", "migrate")
}

func TestMainMigrateStoppedBeforeTheSchemaExitsOne(t *testing.T) {
	app := newGenApp(t, WithDB(openTestDB(t, DialectSQLite)), WithMigrations(registerWidgets))
	mustf(t, shutdownWithTimeout(app, 5*time.Second), "Shutdown")
	wantMainFail(t, app, "127.0.0.1:0", 1, "stopped before the schema was applied", "app", "migrate")
}

func TestMainMigrateHelpPrintsUsage(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	stdout, _ := mustExecMain(t, newGenApp(t, WithDB(db), WithMigrations(registerWidgets)), "127.0.0.1:0", "app", "migrate", "--help")
	wantContains(t, stdout, "usage: app migrate [up]")
	wantFalse(t, migratedTable(t, db, "widgets"), "help touched the database")
}

func TestMainRefusesMigrateAfterAnotherArgument(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hooked := false
	code, _, stderr := execMainTimed(t, migrateTestApp(db, &hooked), "127.0.0.1:0", "app", "-v", "migrate")
	wantEq(t, code, 2)
	wantContains(t, stderr, "migrate must be the first argument")
	wantFalse(t, hooked || migratedTable(t, db, "widgets") || migratedTable(t, db, "posts"), "a refused command served or touched the database")
}

func TestMainMigrateSignalStopsTheRun(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	overrideMigrateSignals(t, func() (<-chan os.Signal, func()) { return sigs, func() {} })
	db := openTestDB(t, DialectSQLite)
	var app *App
	app = bareApp(WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		sigs <- syscall.SIGTERM
		pollUntil(5*time.Second, 10*time.Millisecond, app.stopRequestedNow)
		registerWidgets(m)
	}))
	wantMainFail(t, app, "127.0.0.1:0", 1, "app migrate:", "app", "migrate")
	wantFalse(t, migratedTable(t, db, "widgets"), "the migration ran after the signal")
}

func TestMainMigrateStopsCatchingSignalsAfterTheFirst(t *testing.T) {
	sigs, released := make(chan os.Signal, 1), make(chan struct{})
	overrideMigrateSignals(t, func() (<-chan os.Signal, func()) { return sigs, func() { close(released) } })
	freed := false
	app := bareApp(WithDB(openTestDB(t, DialectSQLite)), WithMigrations(func(m *coremig.Migrator) {
		sigs <- syscall.SIGTERM
		select {
		case <-released:
			freed = true
		case <-time.After(5 * time.Second):
		}
		registerWidgets(m)
	}))
	code, _, _ := execMain(app, "127.0.0.1:0", "app", "migrate")
	wantEq(t, code, 1)
	wantTrue(t, freed, "migrate kept catching signals while the run was still going")
}

func TestMainMigrateLeavesSignalsToTheHost(t *testing.T) {
	overrideMigrateSignals(t, func() (<-chan os.Signal, func()) {
		t.Error("migrate listened for signals with DisableSignalHandling set")
		return make(chan os.Signal), func() {}
	})
	app := bareApp(WithDB(openTestDB(t, DialectSQLite)), WithMigrations(registerWidgets))
	app.Config.DisableSignalHandling = true
	mustExecMain(t, app, "127.0.0.1:0", "app", "migrate")
}

func TestMainMigrateGenerateFromOwnedGo(t *testing.T) {
	t.Chdir(t.TempDir())
	db := openTestDB(t, DialectSQLite)
	hooked, stopped := false, false
	app := generateTestApp(&hooked, WithDB(db))
	app.OnStop(func() error { stopped = true; return nil })
	code, stdout, stderr := execMainTimed(t, app, "127.0.0.1:0", "/srv/shop", "migrate", "generate", "init")
	wantTruef(t, code == 0, "exit %d, stderr %q", code, stderr)
	wantFalse(t, hooked, "migrate generate ran an OnStart or OnReady hook")
	wantTrue(t, stopped, "migrate generate exited without running the OnStop hooks")
	file, body := readFirstSQL(t, "migrations")
	wantTruef(t, strings.HasSuffix(file, "_init.sql"), "migration file %q, want *_init.sql", file)
	wantContains(t, body, "posts")
	mustf(t, err2(os.Stat(filepath.Join("migrations", "schema.snapshot.json"))), "no snapshot")
	wantContains(t, stdout, "shop migrate generate: generated "+file)
	wantFalse(t, migratedTable(t, db, "posts"), "migrate generate changed the database")
}

func TestMainMigrateGenerateIncludesPluginSchema(t *testing.T) {
	dir := t.TempDir()
	app := newGenApp(t)
	app.RegisterPlugin(&stubPlugin{
		name: "schema-declaring",
		initFn: func(a *App) error {
			a.Table(Table{Name: "plugin_audit", Columns: []Column{{Name: "id", Type: schema.UUID, PrimaryKey: true}, {Name: "event", Type: schema.String, NotNull: true}}})
			return nil
		},
	})
	mustExecMain(t, app, "", "app", "migrate", "generate", "init", "--driver=sqlite", "--migrations="+dir)
	_, body := readFirstSQL(t, dir)
	wantContains(t, body, "plugin_audit")
}

func TestMainMigrateGenerateWarnsOnDropsAndNoDown(t *testing.T) {
	dir := t.TempDir()
	makeApp := func(withExtras bool) *App {
		app := bareApp()
		fields := titleCfg().Fields
		if withExtras {
			fields = append(fields, schema.Field{Name: "slug", Type: schema.String, Unique: true})
			app.Entity("tags", EntityConfig{Fields: []schema.Field{{Name: "label", Type: schema.String}}})
		}
		app.Entity("posts", EntityConfig{Fields: fields})
		return app
	}
	_, stderr := mustExecMain(t, makeApp(true), "", "app", "migrate", "generate", "init", "--driver=sqlite", "--migrations="+dir)
	wantEq(t, stderr, "")
	_, warn := mustExecMain(t, makeApp(false), "", "app", "migrate", "generate", "trim", "--driver=sqlite", "--migrations="+dir)
	for _, want := range []string{"DROP TABLE tags", "DROP COLUMN posts.slug", "no Down section"} {
		wantContains(t, warn, want)
	}
}

func TestMainMigrateGenerateSignalStopsTheRun(t *testing.T) {
	t.Chdir(t.TempDir())
	sigs := make(chan os.Signal, 1)
	overrideMigrateSignals(t, func() (<-chan os.Signal, func()) { return sigs, func() {} })
	var inInit, stopped, stopUnderInit atomic.Bool
	app := newGenApp(t, WithDB(openTestDB(t, DialectSQLite)))
	app.OnStop(func() error { stopped.Store(true); stopUnderInit.Store(inInit.Load()); return nil })
	app.RegisterPlugin(&stubPlugin{
		name: "signal-on-init",
		initFn: func(a *App) error {
			inInit.Store(true)
			defer inInit.Store(false)
			sigs <- syscall.SIGTERM
			pollUntil(5*time.Second, 10*time.Millisecond, a.stopRequestedNow)
			time.Sleep(100 * time.Millisecond)
			return nil
		},
	})
	wantMainFail(t, app, "127.0.0.1:0", 1, "stopped before the migration was written", "app", "migrate", "generate", "init")
	wantTrue(t, stopped.Load(), "a signalled migrate generate skipped the OnStop hooks")
	wantFalse(t, stopUnderInit.Load(), "OnStop ran while a plugin's Init was still running")
	wantErr(t, err2(os.Stat("migrations")), "migrate generate wrote a migration after the signal")
}

func TestMainMigrateGenerateRefusesStoppedApp(t *testing.T) {
	t.Chdir(t.TempDir())
	counter := &countingPlugin{name: "counting"}
	app := newGenApp(t, WithDB(openTestDB(t, DialectSQLite)))
	app.RegisterPlugin(counter)
	must(t, app.Shutdown(context.Background()))
	wantMainFail(t, app, "", 1, "stopped before the migration was written", "app", "migrate", "generate", "init")
	wantEq(t, counter.count, 0)
	wantErr(t, err2(os.Stat("migrations")), "migrate generate wrote a migration for a stopped App")
}

func TestMainMigrateGenerateLeavesSignalsToHost(t *testing.T) {
	t.Chdir(t.TempDir())
	overrideMigrateSignals(t, func() (<-chan os.Signal, func()) {
		t.Error("migrate generate listened for signals with DisableSignalHandling set")
		return make(chan os.Signal), func() {}
	})
	app := newGenApp(t)
	app.Config.DisableSignalHandling = true
	mustExecMain(t, app, "", "app", "migrate", "generate", "init", "--driver=sqlite")
}

func TestMainMigrateGenerateOnStopErrorExitsOne(t *testing.T) {
	t.Chdir(t.TempDir())
	app := newGenApp(t)
	app.OnStop(func() error { return errors.New("flush failed") })
	wantMainFail(t, app, "", 1, "flush failed", "app", "migrate", "generate", "init", "--driver=sqlite")
}

func TestMainMigrateGenerateAcceptsPostgresql(t *testing.T) {
	dir := t.TempDir()
	mustExecMain(t, newGenApp(t), "", "app", "migrate", "generate", "init", "--driver= PostgreSQL ", "--migrations="+dir)
	wantEq(t, len(sqlFiles(t, dir)), 1)
}

func TestMainMigrateGenerateWritesTheSnapshotWhereAsked(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "posts.snapshot.json")
	mustExecMain(t, newGenApp(t), "", "app", "migrate", "generate", "init", "--driver=sqlite", "--migrations="+filepath.Join(dir, "sql"), "-snapshot="+snap)
	wantEq(t, len(sqlFiles(t, filepath.Join(dir, "sql"))), 1)
	wantContains(t, string(mustVal(os.ReadFile(snap))(t)), "posts")
	_, err := os.Stat(filepath.Join(dir, "sql", "schema.snapshot.json"))
	wantErrIs(t, err, os.ErrNotExist)
	mustPanicContains(t, "nil register function", func() { WithMigrations(nil) })
}

func TestMainMigrateGenerateUnchangedIsUpToDate(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, want := range []string{"generated", "schema is up to date"} {
		stdout, _ := mustExecMain(t, newGenApp(t), "", "app", "migrate", "generate", "init", "--driver=sqlite")
		wantContains(t, stdout, want)
	}
	wantEq(t, len(sqlFiles(t, "migrations")), 1)
}

func TestMainMigrateGenerateByHand(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(args ...string) string {
		stdout, _ := mustExecMain(t, newGenApp(t), "", append([]string{"app", "migrate", "generate", "init", "--driver=sqlite"}, args...)...)
		return stdout
	}
	wantContains(t, run("--by-hand=posts"), "made by hand: posts")
	wantContains(t, run(), "schema is up to date")
	wantEq(t, len(sqlFiles(t, "migrations")), 0)
}

func TestMainMigrateGenerateWithoutDB(t *testing.T) {
	t.Run("driver flag", func(t *testing.T) {
		dir := t.TempDir()
		mustExecMain(t, newGenApp(t), "", "app", "migrate", "generate", "init", "--driver=postgres", "--migrations="+dir, "--group=billing")
		_, body := readFirstSQL(t, dir)
		wantContains(t, body, "-- +migrate Group billing")
	})
	t.Run("no driver", func(t *testing.T) {
		dir := t.TempDir()
		stderr := wantMainFail(t, newGenApp(t), "", 1, "--driver=sqlite|postgres", "app", "migrate", "generate", "init", "--migrations="+dir)
		wantContains(t, stderr, "WithDB")
		wantEq(t, len(sqlFiles(t, dir)), 0)
	})
}

func TestMainFuncRefusesBadGenerateBeforeBuild(t *testing.T) {
	for _, args := range [][]string{
		{}, {"init", "extra"}, {"init", "--verbose=1"}, {"init", "--driver=mysql"}, {"init", "--db=oracle"},
		{"init", "--driver"}, {"init", "--migrations="}, {"init", "--group=bad group"}, {"init", "--by-hand"},
		{"init", "--dry-run"}, {"init", "-"}, {"init", "--"}, {"init", "-----driver=sqlite"}, {"init", "help"},
	} {
		built := false
		code, _, stderr := execMainFunc(func() (*App, string, error) { built = true; return bareApp(), "", nil }, append([]string{"app", "migrate", "generate"}, args...)...)
		wantEq(t, code, 2)
		wantFalsef(t, built, "%v: build ran for a malformed command", args)
		wantContains(t, stderr, "usage: app migrate [up]")
	}
}

func TestMainFuncGenerateHelpSkipsBuild(t *testing.T) {
	for _, flag := range []string{"--help", "-h", "help"} {
		built := false
		code, stdout, _ := execMainFunc(func() (*App, string, error) { built = true; return nil, "", nil }, "app", "migrate", "generate", flag)
		wantEq(t, code, 0)
		wantFalse(t, built, "help ran build")
		wantContains(t, stdout, "migrate generate <name>")
	}
}

// countingBuild returns a build func that counts its calls and builds app,
// or fails with err, or panics with v.
func countingBuild(calls *int, app *App, err error, v any) func() (*App, string, error) {
	return func() (*App, string, error) {
		*calls++
		if v != nil {
			panic(v)
		}
		return app, "127.0.0.1:0", err
	}
}

// Help and a malformed command line are answered before the app is built,
// so they never touch the database a build would open.
func TestMainFuncAnswersBeforeBuilding(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		code int
	}{
		{[]string{"app", "migrate", "--help"}, 0}, {[]string{"app", "migrate", "-h"}, 0},
		{[]string{"app", "migrate", "help"}, 0}, {[]string{"app", "migrate", "down"}, 2}, {[]string{"app", "-v", "migrate"}, 2},
	} {
		calls := 0
		code, _, _ := execMainFunc(countingBuild(&calls, nil, nil, nil), tc.argv...)
		checkEq(t, code, tc.code)
		checkEq(t, calls, 0)
	}
}

// A build that fails or panics exits 1 with a first line naming the cause,
// for serve and migrate alike, and a panic adds the stack of the line that
// panicked.
func TestMainFuncReportsABuildFailure(t *testing.T) {
	for _, argv := range [][]string{{"/srv/shop"}, {"/srv/shop", "migrate"}} {
		for _, tc := range []struct {
			err error
			v   any
		}{{err: errors.New("dial tcp: refused")}, {v: "EnsureAuditTable: dial tcp: refused"}} {
			calls := 0
			code, _, stderr := execMainFunc(countingBuild(&calls, nil, tc.err, tc.v), argv...)
			first, rest, _ := strings.Cut(stderr, "\n")
			checkFalsef(t, code != 1 || calls != 1 || !strings.HasPrefix(first, "shop: ") || !strings.Contains(first, "dial tcp: refused"), "%v %v: exit %d, %d builds, stderr %q", argv, tc, code, calls, stderr)
			checkEq(t, strings.Contains(rest, "host_main_test.go"), tc.v != nil)
		}
	}
}

// An App returned together with an error is neither migrated nor served.
func TestMainFuncDropsAnAppReturnedWithAnError(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	calls := 0
	code, _, _ := execMainFunc(countingBuild(&calls, newGenApp(t, WithDB(db), WithMigrations(registerWidgets)), errors.New("half built"), nil), "app", "migrate")
	wantEq(t, code, 1)
	wantFalse(t, migratedTable(t, db, "widgets"), "schema migrated on build error")
}

// With "migrate" the built app applies its schema and exits, as Main does.
func TestMainFuncMigratesTheBuiltApp(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hooked, calls := false, 0
	code, _, stderr := execMainFunc(countingBuild(&calls, migrateTestApp(db, &hooked), nil, nil), "app", "migrate")
	wantFalsef(t, code != 0 || calls != 1 || hooked || !migratedTable(t, db, "widgets"), "exit %d, %d builds, hooked %v, stderr %q", code, calls, hooked, stderr)
}

// A build that returns no App and no error exits 1 instead of crashing.
func TestMainFuncRefusesANilApp(t *testing.T) {
	calls := 0
	code, _, stderr := execMainFunc(countingBuild(&calls, nil, nil, nil), "app")
	wantEq(t, code, 1)
	wantContains(t, stderr, "no App")
}

// roleConfinedApp serves a secret on the app router and runs it as role.
func roleConfinedApp(t *testing.T, role Role) (addr string, stop func(), reached *atomic.Int32) {
	t.Helper()
	reached = &atomic.Int32{}
	secret := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "secret "+r.Method+" "+r.URL.Path)
	})
	app := NewApp(WithRole(role), WithMCP(), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	app.startupOutput = &bytes.Buffer{}
	app.Router().Get("/admin/secret", secret)
	app.Router().Get("/api/widgets", secret)
	app.Router().Post("/api/widgets", secret)
	addr, stop = startOnRandomPort(t, app)
	return addr, stop, reached
}

// rawTarget sends a request line exactly as written, so no client-side
// path cleaning stands between the attack and the server.
func rawTarget(t *testing.T, addr, method, target string, headers ...string) (int, string) {
	t.Helper()
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, target, addr)
	for _, h := range headers {
		sb.WriteString(h + "\r\n")
	}
	sb.WriteString("\r\n")
	conn, br := dialRaw(t, addr, sb.String())
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	res, err := http.ReadResponse(br, nil)
	mustf(t, err, "%s %s: read response", method, target)
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	return res.StatusCode, string(body)
}

func assertRawTargetsBlocked(t *testing.T, addr string, reached *atomic.Int32, targets [][2]string) {
	t.Helper()
	for _, tc := range targets {
		before := reached.Load()
		code, body := rawTarget(t, addr, tc[0], tc[1])
		checkFalsef(t, strings.Contains(body, "secret ") || reached.Load() != before, "%s %s reached a route outside the confined surface: %d %q", tc[0], tc[1], code, body)
	}
}

func TestAgentMuxServesOnlyItsPaths(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	addr, _, reached := roleConfinedApp(t, RoleAgent)
	code, _ := rawTarget(t, addr, "GET", "/healthz")
	wantEq(t, code, http.StatusOK)
	assertRawTargetsBlocked(t, addr, reached, [][2]string{
		{"GET", "/mcp/../admin/secret"}, {"GET", "/mcp/%2e%2e/admin/secret"},
		{"GET", "/mcp/.%2e/admin/secret"}, {"GET", "/mcp/%2e./admin/secret"},
		{"GET", "/mcp/..%2fadmin%2fsecret"}, {"GET", "/mcp/%2f..%2fadmin%2fsecret"},
		{"GET", "/mcp/%252e%252e/admin/secret"}, {"GET", "//mcp/../admin/secret"},
		{"GET", "/mcp/;/../admin/secret"}, {"GET", "/mcp/..;/admin/secret"},
		{"GET", "/mcp/./../admin/secret"}, {"GET", "/mcp/a/../../admin/secret"},
		{"GET", "/mcp/.."}, {"GET", "/mcp/../"}, {"GET", "/mcp/../admin/.."},
		{"GET", "/mcp%2f..%2fadmin%2fsecret"}, {"GET", "/%6dcp/../admin/secret"},
		{"GET", "http://" + addr + "/admin/secret"}, {"GET", "http://evil.example/mcp/../admin/secret"},
		{"POST", "/mcp/../api/widgets"}, {"CONNECT", addr}, {"CONNECT", "/admin/secret"},
	})
}

func TestWorkerMuxServesOnlyHealth(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	addr, _, reached := roleConfinedApp(t, RoleWorker)
	code, _ := rawTarget(t, addr, "GET", "/readyz")
	wantFalsef(t, code < 200 || code > 399, "GET /readyz = %d", code)
	assertRawTargetsBlocked(t, addr, reached, [][2]string{
		{"GET", "/healthz/../admin/secret"}, {"GET", "/healthz/..%2fadmin%2fsecret"},
		{"GET", "/healthz%2f..%2fadmin%2fsecret"}, {"GET", "/healthz/..;/admin/secret"},
		{"GET", "/healthz/;/../admin/secret"}, {"GET", "/healthz/./../admin/secret"},
		{"GET", "//healthz/../admin/secret"}, {"GET", "/readyz/../api/widgets"},
		{"GET", "/healthz/.."}, {"GET", "http://" + addr + "/admin/secret"}, {"CONNECT", addr},
	})
}

// Each of these discovery/manifest handlers guards on "the host never
// configured me" and 404s. The guard was untested on every one of them, and
// it is the branch that runs in the common case, since the surfaces are all
// opt-in. A handler that fell through on nil config would nil-deref inside the
// route rather than 404, taking the request down with it.
func TestUnconfiguredDiscoveryHandlersReturn404(t *testing.T) {
	app := NewApp()
	for name, h := range map[string]http.HandlerFunc{
		"web-bot-auth directory": app.handleWebBotAuthDirectory, "ucp": app.handleUCP, "acp": app.handleACP,
		"auth.md": app.handleAuthMD, "oauth-authorization-server": app.handleOAuthAuthorizationServer,
	} {
		t.Run(name, func(t *testing.T) { checkStatus(t, serveReq(t, h, http.MethodGet, "/", nil), http.StatusNotFound) })
	}
}

// A nil gate would silently allow every caller, which is worse than no gate
// because it reads as protection. The option panics at wiring time instead.
func TestWithMCPGateRejectsNilGate(t *testing.T) { mustPanic(t, func() { WithMCPGate(nil) }) }

// MCPRequireUser must accept a context that carries a resolved principal, or
// gating a tool with it would lock out the callers it is meant to admit.
func TestMCPRequireUserAcceptsResolvedUser(t *testing.T) {
	mustf(t, MCPRequireUser()(handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})), "MCPRequireUser refused an authenticated caller")
}

// resolveWellKnownBase decides the scheme every advertised absolute URL
// carries, including the Link: rel=service MCP endpoint. Its own doc comment
// weighs the forged-header risk, so both branches deserve to be pinned rather
// than inferred.
func TestResolveWellKnownBaseScheme(t *testing.T) {
	app := NewApp()
	checkEq(t, app.resolveWellKnownBase(httptest.NewRequest("GET", "http://app.example/x", nil)), "http://app.example")
	tlsReq := httptest.NewRequest("GET", "https://app.example/x", nil)
	tlsReq.TLS = &tlsConnState
	checkEq(t, app.resolveWellKnownBase(tlsReq), "https://app.example")
	fwd := httptest.NewRequest("GET", "http://app.example/x", nil)
	fwd.Header.Set("X-Forwarded-Proto", "https")
	fwd.Header.Set("X-Forwarded-Host", "evil.example")
	fwd.RemoteAddr = "203.0.113.9:4444"
	checkEq(t, app.resolveWellKnownBase(fwd), "http://app.example")
	app.Config.TrustedProxies = []string{"10.0.0.0/8"}
	app.trustedProxies = clientip.ParseProxies(app.Config.TrustedProxies)
	fwd.RemoteAddr = "10.1.2.3:4444"
	checkEq(t, app.resolveWellKnownBase(fwd), "https://app.example")
}

// The RFC 8414 document emits each optional field only when configured. An
// unconditional emit would advertise empty capability lists, which a strict
// client reads as "supports nothing".
func TestOAuthAuthorizationServerEmitsConfiguredFields(t *testing.T) {
	app := NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer: "https://id.example", AuthorizationEndpoint: "https://id.example/authorize",
		TokenEndpoint: "https://id.example/token", IntrospectionEndpoint: "https://id.example/introspect",
		UserinfoEndpoint: "https://id.example/userinfo", JwksURI: "https://id.example/jwks",
		ScopesSupported: []string{"openid"}, ResponseTypesSupported: []string{"code"},
		GrantTypesSupported: []string{"authorization_code"}, TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	}))
	rec := serveReq(t, http.HandlerFunc(app.handleOAuthAuthorizationServer), http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	wantStatus(t, rec, http.StatusOK)
	doc := decodeJSON[map[string]any](t, rec)
	for _, k := range []string{"issuer", "authorization_endpoint", "token_endpoint", "introspection_endpoint", "userinfo_endpoint", "jwks_uri", "scopes_supported", "response_types_supported", "grant_types_supported", "token_endpoint_auth_methods_supported"} {
		checkMapKey(t, doc, k)
	}
}

// An issuer-only config must NOT advertise empty lists.
func TestOAuthAuthorizationServerOmitsUnsetFields(t *testing.T) {
	app := NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://id.example"}))
	doc := decodeJSON[map[string]any](t, serveReq(t, http.HandlerFunc(app.handleOAuthAuthorizationServer), http.MethodGet, "/", nil))
	checkEq(t, len(doc), 1)
}

var tlsConnState = tls.ConnectionState{}

func openUnreadable(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type buildOverDB func(*testing.T, *sql.DB) (*App, error)

// The host opened the database itself, so the driver's error reaches Main
// as the driver worded it, from the build, the boot and the log.
func TestMainHidesAnUnreadableAddress(t *testing.T) {
	for name, build := range map[string]buildOverDB{
		"boot": func(_ *testing.T, db *sql.DB) (*App, error) { return NewApp(WithDB(db)), nil },
		"plugin": func(t *testing.T, db *sql.DB) (*App, error) {
			app := NewApp(WithDB(memDB(t)))
			app.RegisterPlugin(&stubPlugin{name: "pinging", initFn: func(*App) error { return db.Ping() }})
			return app, nil
		},
		"build error": func(_ *testing.T, db *sql.DB) (*App, error) { return nil, fmt.Errorf("ping: %w", db.Ping()) },
		"build panic": func(_ *testing.T, db *sql.DB) (*App, error) { panic(db.Ping().Error()) },
	} {
		for args, dsn := range map[string]string{"app": pgtest.UnreadableDSNs[0], "app migrate": pgtest.UnreadableDSNs[len(pgtest.UnreadableDSNs)-1], "app migrate generate init": pgtest.UnreadableDSNs[0]} {
			t.Run(name+"/"+args, func(t *testing.T) { checkMainHides(t, build, args, dsn) })
		}
	}
}

func checkMainHides(t *testing.T, build buildOverDB, args, dsn string) {
	t.Chdir(t.TempDir())
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	code, _, stderr := execMainFunc(func() (*App, string, error) {
		app, err := build(t, openUnreadable(t, dsn))
		if app != nil {
			app.SetLogger(slog.Default())
		}
		return app, "127.0.0.1:0", err
	}, strings.Fields(args)...)
	checkEq(t, code, 1)
	pgtest.HidesUnreadableDSN(t, "stderr", stderr)
	checkNotContains(t, fmt.Sprint(sink.Attrs()), "hunter2")
}

// These panic while the host's main builds the App, where nothing catches
// them and Go prints the message.
func TestSetupPanicsHideAnUnreadableAddress(t *testing.T) {
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	for name, setup := range map[string]func(*sql.DB){
		"WithOutbox":   func(db *sql.DB) { NewApp(WithDB(db), WithOutbox()) },
		"WithAuditLog": func(db *sql.DB) { NewApp(WithDB(db)).WithAuditLog(AuditConfig{}) },
		"EntityUI":     func(db *sql.DB) { NewApp(WithDB(db)).EntityUI(entityui.Extensions{Jobs: &recordingJobs{}}) },
		"RegisterProcessModule": func(db *sql.DB) {
			NewApp(WithDB(db)).RegisterProcessModule(ProcessModuleDescriptor{Name: "m"}, ApprovedGrants{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { pgtest.HidesUnreadableDSN(t, "panic", fmt.Sprint(recover())) }()
			setup(openUnreadable(t, pgtest.UnreadableDSNs[0]))
		})
	}
	if logged := fmt.Sprint(sink.Attrs()); strings.Contains(logged, "hunter2") {
		t.Errorf("the log holds the password:\n%s", logged)
	}
	_ = DetectDialect(openUnreadable(t, pgtest.UnreadableDSNs[0]))
	pgtest.HidesUnreadableDSN(t, "the log", sink.Get("err"))
}
