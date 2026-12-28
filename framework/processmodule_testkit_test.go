package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

var pmBgCtx = context.Background()

// --- Digests & descriptors ---

// hex256 mints a 64-char hex string for tests (deterministic prefix + pad).
func hex256(seed string) string {
	if len(seed) >= 64 {
		return seed[:64]
	}
	return seed + strings.Repeat("0", 64-len(seed))
}

func pmWithSurface(tb testing.TB, d ProcessModuleDescriptor) ProcessModuleDescriptor {
	tb.Helper()
	surf, err := ComputeSurfaceSHA256(d)
	mustf(tb, err, "compute surface")
	d.SurfaceSHA256 = surf
	return d
}

// validDescriptor builds a minimal descriptor that passes
// [ValidateProcessModuleDescriptor] for the "demo" module.
func validDescriptor() ProcessModuleDescriptor {
	return ProcessModuleDescriptor{
		Name: "demo", Version: "1.0.0", ArtifactPath: "/dev/null", ArtifactSHA256: hex256("a1"), SurfaceSHA256: hex256("b2"),
		Routes:          []RouteDeclaration{{ID: "list", Method: "GET", Path: "/items"}, {ID: "get", Method: "GET", Path: "/items/:id"}},
		RequestedGrants: []access.Permission{"articles:read", "articles:write"}, TrustTier: TrustTrusted,
	}
}

func validToolDescriptor(t *testing.T, name string, tools []ToolDigest) ProcessModuleDescriptor {
	t.Helper()
	return pmWithSurface(t, ProcessModuleDescriptor{
		Name: name, Version: "1.0.0", ArtifactPath: "/nonexistent/child", ArtifactSHA256: hex256("0123456789abcdef"),
		Routes: []RouteDeclaration{{ID: "r1", Method: "GET", Path: "/r"}}, Tools: tools,
		RequestedGrants: []access.Permission{"articles:read"}, TrustTier: TrustTrusted,
	})
}

func descriptorForChild(t *testing.T) ProcessModuleDescriptor {
	t.Helper()
	path, sha := pmtestkit.ChildArtifact(t)
	return pmWithSurface(t, ProcessModuleDescriptor{
		Name: "demo", Version: "1.0.0", ArtifactPath: path, ArtifactSHA256: sha,
		Routes: []RouteDeclaration{{ID: "echo", Method: "GET", Path: "/echo"}}, RequestedGrants: []access.Permission{"articles:read"}, TrustTier: TrustTrusted,
	})
}

// demoPingTool mirrors internal/testapps/processmodule-demo/surface.PingTool EXACTLY.
func demoPingTool() moduleproto.Tool {
	return moduleproto.Tool{ID: "ping", Name: "module.demo.ping", Description: "Reverse-queries the granted host entity and reports the row count.", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)}
}

func demoDescriptor(tb testing.TB, grants []access.Permission, migrationGroup string, tier TrustTier) ProcessModuleDescriptor {
	tb.Helper()
	path, sha := pmtestkit.DemoBinary(tb)
	return pmWithSurface(tb, ProcessModuleDescriptor{
		Name: "demo", Version: "1.0.0", ArtifactPath: path, ArtifactSHA256: sha,
		Routes:          []RouteDeclaration{{ID: "hello", Method: "GET", Path: "/demo/hello"}, {ID: "tree", Method: "GET", Path: "/demo/tree"}, {ID: "items", Method: "GET", Path: "/demo/items"}, {ID: "refresh", Method: "POST", Path: "/demo/refresh"}},
		Tools:           []ToolDigest{{ID: "ping", SHA256: ModuleToolDigest(demoPingTool())}},
		RequestedGrants: grants, TrustTier: tier, MigrationGroup: migrationGroup,
	})
}

func demoToolDigest(id, name, desc string, schema json.RawMessage) ToolDigest {
	return ToolDigest{ID: id, SHA256: ModuleToolDigest(moduleproto.Tool{ID: id, Name: name, Description: desc, InputSchema: schema})}
}

// --- Stores, SQLite DB & App ---

var storeDBCounter atomic.Uint64

func pmNewStoreDBTB(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:pmstore%d?mode=memory&cache=shared", storeDBCounter.Add(1)))
	if err != nil {
		tb.Skipf("sqlite3 driver not available: %v", err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func newStoreDB(t *testing.T) *sql.DB { t.Helper(); return pmNewStoreDBTB(t) }

func pmNewTestStoreTB(tb testing.TB) *SQLProcessModuleStore {
	tb.Helper()
	db := pmNewStoreDBTB(tb)
	store, err := NewSQLProcessModuleStore(db)
	mustf(tb, err, "new store")
	mustf(tb, store.EnsureSchema(pmBgCtx), "ensure schema")
	tb.Cleanup(func() { _ = db.Close() })
	return store
}

func newTestStore(t *testing.T) *SQLProcessModuleStore { t.Helper(); return pmNewTestStoreTB(t) }

func bootRow(t *testing.T, store *SQLProcessModuleStore, grants ...access.Permission) InstallResult {
	t.Helper()
	res, err := store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: grants})
	must(t, err)
	return res
}

type fakeSQLResult struct {
	rows int64
	err  error
}

func (f fakeSQLResult) LastInsertId() (int64, error) { return 0, nil }
func (f fakeSQLResult) RowsAffected() (int64, error) { return f.rows, f.err }

func newPMApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	db := newStoreDB(t)
	t.Cleanup(func() { _ = db.Close() })
	return NewApp(append([]AppOption{WithDB(db)}, opts...)...)
}

// --- Composable Runner & RunningChild stubs ---

type runnerFunc func(context.Context, ChildSpec) (RunningChild, error)

func (f runnerFunc) Start(ctx context.Context, spec ChildSpec) (RunningChild, error) {
	return f(ctx, spec)
}

func envRunnerOf(inner Runner, env ...string) Runner {
	return runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		spec.ExtraEnv = append(slices.Clone(spec.ExtraEnv), env...)
		return inner.Start(ctx, spec)
	})
}

func modeChildRunner(mode pmtestkit.Mode) Runner {
	return envRunnerOf(&TrustedProcessRunner{}, pmtestkit.Env(mode, nil)...)
}

func demoEnvRunner(env map[string]string) Runner {
	extra := make([]string, 0, len(env))
	for k, v := range env {
		extra = append(extra, k+"="+v)
	}
	return envRunnerOf(&TrustedProcessRunner{}, extra...)
}

type pmNopChild struct{}

func (pmNopChild) Codec() *moduleproto.Codec     { return nil }
func (pmNopChild) Stderr() *moduleproto.RingSink { return nil }
func (pmNopChild) Pid() int                      { return -1 }
func (pmNopChild) ProcessGroup() int             { return 0 }
func (pmNopChild) CloseStdin() error             { return nil }
func (pmNopChild) Kill() error                   { return nil }
func (pmNopChild) Wait() error                   { return nil }

func pmCallOr(fn, fb func() error) error {
	if fn != nil {
		return fn()
	}
	return fb()
}

// stubChild is a composable RunningChild stub. Its value receiver lets
// stubChild{} act as an uncomparable value RunningChild (because of its func
// fields) while &stubChild{} gives distinct comparable pointers.
type stubChild struct {
	RunningChild
	codec                        *moduleproto.Codec
	pid                          int
	closeStdinFn, killFn, waitFn func() error
}

func (c stubChild) inner() RunningChild {
	if c.RunningChild != nil {
		return c.RunningChild
	}
	return pmNopChild{}
}

func (c stubChild) Codec() *moduleproto.Codec {
	if c.codec != nil {
		return c.codec
	}
	return c.inner().Codec()
}

func (c stubChild) Stderr() *moduleproto.RingSink { return c.inner().Stderr() }
func (c stubChild) ProcessGroup() int             { return c.inner().ProcessGroup() }
func (c stubChild) CloseStdin() error             { return pmCallOr(c.closeStdinFn, c.inner().CloseStdin) }
func (c stubChild) Kill() error                   { return pmCallOr(c.killFn, c.inner().Kill) }
func (c stubChild) Wait() error                   { return pmCallOr(c.waitFn, c.inner().Wait) }
func (c stubChild) Pid() int {
	if c.pid != 0 {
		return c.pid
	}
	return c.inner().Pid()
}

type pmPipeChild struct {
	child     *stubChild
	stdinR    *io.PipeReader
	stdoutW   *io.PipeWriter
	killed    chan struct{}
	closeExit func()
}

// newStalledChild creates a RunningChild over in-memory pipes that never reads stdin.
func newStalledChild(t *testing.T) *pmPipeChild {
	t.Helper()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	codec, err := moduleproto.NewCodec(stdoutR, stdinW, 0)
	must(t, err)
	exited, killed := make(chan struct{}), make(chan struct{})
	var killOnce, closeOnce sync.Once
	closeExit := func() { closeOnce.Do(func() { close(exited) }) }
	c := &stubChild{
		codec: codec, pid: 1,
		killFn: func() error {
			killOnce.Do(func() { close(killed); _ = stdinR.CloseWithError(io.ErrClosedPipe); closeExit() })
			return nil
		},
		waitFn: func() error { <-exited; return nil },
	}
	t.Cleanup(func() { _ = c.Kill(); _ = stdoutW.Close() })
	return &pmPipeChild{child: c, stdinR: stdinR, stdoutW: stdoutW, killed: killed, closeExit: closeExit}
}

func newEOFChild(t *testing.T) *pmPipeChild {
	t.Helper()
	p := newStalledChild(t)
	p.child.closeStdinFn = func() error { p.closeExit(); return nil }
	return p
}

func (p *pmPipeChild) drainStdin() { go func() { _, _ = io.Copy(io.Discard, p.stdinR) }() }

func (p *pmPipeChild) startHostPeer(t *testing.T) *moduleproto.Peer {
	t.Helper()
	peer := moduleproto.NewPeer(p.child.Codec(), moduleproto.RoleHost)
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

// --- Logging, polling & assertions ---

func pmSafeLogfTB(tb testing.TB) func(string, ...any) {
	var done atomic.Bool
	tb.Cleanup(func() { done.Store(true) })
	return func(format string, args ...any) {
		if !done.Load() {
			tb.Logf(format, args...)
		}
	}
}

func safeLogf(t *testing.T) func(string, ...any) { return pmSafeLogfTB(t) }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func pmTestCtx(tb testing.TB, d time.Duration) context.Context {
	tb.Helper()
	ctx, cancel := context.WithTimeout(pmBgCtx, d)
	tb.Cleanup(cancel)
	return ctx
}

func pmPollUntil(timeout, step time.Duration, pred func() bool) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(step) {
		if pred() {
			return true
		}
	}
	return pred()
}

func pmWaitForState(tb testing.TB, sup *ProcessModuleSupervisor, name string, want ProcessState, timeout time.Duration) {
	tb.Helper()
	if !pmPollUntil(timeout, 10*time.Millisecond, func() bool { info, err := sup.Info(name); return err == nil && info.State == want }) {
		info, _ := sup.Info(name)
		tb.Fatalf("pmWaitForState %p %q: want %s, last=%s", sup, name, want, info.State)
	}
}

func pmSlotPID(sup *ProcessModuleSupervisor, name string) int {
	sl := sup.Slot(name)
	if sl == nil {
		return -1
	}
	sl.mu.RLock()
	child := sl.child
	sl.mu.RUnlock()
	if child == nil {
		return -1
	}
	return child.Pid()
}

func pmAwaitClosed(tb testing.TB, ch <-chan struct{}, timeout time.Duration, msg string) {
	tb.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		tb.Fatal(msg)
	}
}

func pmWantClosed(tb testing.TB, ch <-chan struct{}, msg string) {
	tb.Helper()
	select {
	case <-ch:
	default:
		tb.Fatal(msg)
	}
}

func pmWantOpen(tb testing.TB, ch <-chan struct{}, msg string) {
	tb.Helper()
	select {
	case <-ch:
		tb.Fatal(msg)
	default:
	}
}

func pmCheckSliceEq[T comparable](t testing.TB, got, want []T, label ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		if len(label) > 0 {
			t.Errorf("%s: got %v, want %v", label[0], got, want)
			return
		}
		t.Errorf("got %v, want %v", got, want)
	}
}

func pmCheckFieldRuleError(t *testing.T, mk func(field, rule, msg string) error, nilErr error) {
	t.Helper()
	e := mk("name", "rule-x", "boom")
	checkEq(t, e.Error(), "boom")
	checkTrue(t, errors.Is(e, mk("name", "rule-x", "other")), "Is must match same Field+Rule")
	checkFalse(t, errors.Is(e, mk("name", "rule-y", "boom")), "Is must not match different Rule")
	checkFalse(t, errors.Is(e, errors.New("plain")), "Is must not match plain error")
	checkEq(t, nilErr.Error(), "<nil>")
}

func pmCheckDesiredUnchanged(t *testing.T, before, after DesiredState, err error) {
	t.Helper()
	checkFalsef(t, err != nil || after.DesiredGeneration != before.DesiredGeneration ||
		!slices.Equal(after.EffectiveGrants, before.EffectiveGrants) || !slices.Equal(after.RevokedGrants, before.RevokedGrants),
		"refused revoke changed state: before=%+v after=%+v err=%v", before, after, err)
}

// --- Supervisors, pipes & slots ---

func pmCloseSup(sup *ProcessModuleSupervisor, d time.Duration) {
	ctx, cancel := context.WithTimeout(pmBgCtx, d)
	_ = sup.Close(ctx)
	cancel()
}

func pmNewSupervisorTB(tb testing.TB, store ProcessModuleStore, runner Runner, opts ...func(*SupervisorConfig)) *ProcessModuleSupervisor {
	tb.Helper()
	cfg := SupervisorConfig{
		Store: store, Runner: runner, Broker: NopBroker{},
		SpawnDeadline: 3 * time.Second, PollInterval: 50 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond,
		LeaseTTL: 500 * time.Millisecond, DrainPerModule: 500 * time.Millisecond,
		BackoffMin: 5 * time.Millisecond, BackoffMax: 50 * time.Millisecond,
		CircuitThreshold: 5, CircuitWindow: 10 * time.Second, Logf: pmSafeLogfTB(tb),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	sup, err := NewProcessModuleSupervisor(cfg)
	mustf(tb, err, "new supervisor")
	tb.Cleanup(func() { pmCloseSup(sup, 2*time.Second) })
	return sup
}

func newBareTestSupervisor(t *testing.T, store ProcessModuleStore, runner Runner) *ProcessModuleSupervisor {
	t.Helper()
	return pmNewSupervisorTB(t, store, runner)
}
func pmNewTrustedSup(t *testing.T) *ProcessModuleSupervisor {
	t.Helper()
	return newBareTestSupervisor(t, newTestStore(t), &TrustedProcessRunner{})
}
func newTestSupervisor(t *testing.T, store ProcessModuleStore, mode pmtestkit.Mode, opts ...func(*SupervisorConfig)) *ProcessModuleSupervisor {
	t.Helper()
	return pmNewSupervisorTB(t, store, modeChildRunner(mode), opts...)
}
func newGateSupervisor(tb testing.TB, store ProcessModuleStore, broker ReverseBroker, runner Runner, replicaID string) *ProcessModuleSupervisor {
	tb.Helper()
	return pmNewSupervisorTB(tb, store, runner, func(c *SupervisorConfig) { c.Broker, c.ReplicaID, c.SpawnDeadline = broker, replicaID, 5*time.Second })
}

func registerEnableReady(tb testing.TB, sup *ProcessModuleSupervisor, d ProcessModuleDescriptor, approved ApprovedGrants) {
	tb.Helper()
	mustf(tb, err2(sup.Register(pmBgCtx, d, approved)), "register")
	sup.StartLoops()
	mustf(tb, sup.Enable(pmBgCtx, d.Name), "enable")
	pmWaitForState(tb, sup, d.Name, StateReady, 8*time.Second)
}

func proxyGet(tb testing.TB, sup *ProcessModuleSupervisor, name, routeID, cookie string) *httptest.ResponseRecorder {
	tb.Helper()
	rec, req := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/"+routeID, nil)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	sup.serveProxy(name, routeID, rec, req)
	return rec
}

func newModuleProtoPipe(t *testing.T) (host, child *moduleproto.Peer, _ func()) {
	t.Helper()
	connA, connB := net.Pipe()
	codecA, err := moduleproto.NewCodec(connA, connA, 0)
	mustf(t, err, "codecA")
	codecB, err := moduleproto.NewCodec(connB, connB, 0)
	mustf(t, err, "codecB")
	host, child = moduleproto.NewPeer(codecA, moduleproto.RoleHost), moduleproto.NewPeer(codecB, moduleproto.RoleChild)
	host.Start()
	child.Start()
	return host, child, func() {
		_ = host.Close()
		_ = child.Close()
		_ = connA.Close()
		_ = connB.Close()
		<-host.Done()
		<-child.Done()
	}
}

func toolTestSlot(t *testing.T, tools []ToolDigest) (sup *ProcessModuleSupervisor, sl *moduleSlot, host, child *moduleproto.Peer, cleanup func()) {
	t.Helper()
	sup = pmNewTrustedSup(t)
	mustf(t, err2(sup.Register(pmBgCtx, validToolDescriptor(t, "demo", tools), ApprovedGrants{"articles:read"})), "register")
	sl = sup.Slot("demo")
	host, child, pipeClose := newModuleProtoPipe(t)
	sl.mu.Lock()
	sl.peer, sl.enabled, sl.state = host, true, StateReady
	sl.mu.Unlock()
	cleanup = func() { pipeClose(); pmCloseSup(sup, time.Second) }
	return
}

// --- Sandbox & probes ---

func pmAllPassResults() []ProbeResult {
	results := make([]ProbeResult, 0, len(allProbes))
	for _, p := range allProbes {
		results = append(results, ProbeResult{ID: p, Status: ProbeStatusPass})
	}
	return results
}

// fakeBackend is a test double for SandboxBackend.
type fakeBackend struct {
	name      string
	available bool
	missing   string
	declared  []ProbeID
	wrapErr   error
	wrapped   int
	wrapFn    func(*exec.Cmd, SandboxOpts) error
}

func (f *fakeBackend) Name() string              { return f.name }
func (f *fakeBackend) Available() bool           { return f.available }
func (f *fakeBackend) MissingReason() string     { return f.missing }
func (f *fakeBackend) DeclaredProbes() []ProbeID { return f.declared }
func (f *fakeBackend) Wrap(cmd *exec.Cmd, opts SandboxOpts) error {
	f.wrapped++
	if f.wrapFn != nil {
		return f.wrapFn(cmd, opts)
	}
	return f.wrapErr
}

func newFakeConformingSandbox(b SandboxBackend) *SandboxRunner {
	return &SandboxRunner{backend: b, report: ConformanceReport{Backend: backendName(b), Available: true, Results: pmAllPassResults()}}
}

func newFakeNonConformingSandbox(b SandboxBackend) *SandboxRunner {
	results := pmAllPassResults()
	results[0].Status = ProbeStatusFail
	return &SandboxRunner{backend: b, report: ConformanceReport{Backend: backendName(b), Available: true, Results: results}}
}

func newScriptedBackend(line string) *fakeBackend {
	return &fakeBackend{
		name: "scripted", available: true, declared: allProbes,
		wrapFn: func(cmd *exec.Cmd, _ SandboxOpts) error {
			cmd.Path, cmd.Args = "/bin/sh", []string{"/bin/sh", "-c", "echo " + line}
			return nil
		},
	}
}

func captureStdout(w *bytes.Buffer) (restore func()) {
	r, wPipe, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	orig := os.Stdout
	os.Stdout = wPipe
	done := make(chan struct{})
	go func() { _, _ = io.Copy(w, r); _ = r.Close(); close(done) }()
	return func() { os.Stdout = orig; _ = wPipe.Close(); <-done }
}

func runProbeBodyLine(t *testing.T, p ProbeID) string {
	t.Helper()
	var out bytes.Buffer
	restore := captureStdout(&out)
	_ = runProbeChildBody(p)
	restore()
	return strings.TrimSpace(out.String())
}

// --- Broker & protocol assertions ---

func brokerRegistry(ents ...*entity.Entity) *Registry {
	r := NewRegistry()
	for _, e := range ents {
		if err := r.Register(e); err != nil {
			panic(err)
		}
	}
	return r
}

func fakeSuccessRouter(hit *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"LEAKED"}],"total":1}`))
	})
}

func callReverse(t *testing.T, h moduleproto.Handler, params any) (any, error) {
	t.Helper()
	return h(pmBgCtx, mustMarshalJSON(t, params))
}

func pmWantProtoCode(t *testing.T, err error, code int) *moduleproto.Error {
	t.Helper()
	wantErrf(t, err, "expected *moduleproto.Error (code %d), got nil", code)
	we := moduleproto.AsError(err)
	wantFalsef(t, we == nil, "expected *moduleproto.Error, got %T: %v", err, err)
	checkEq(t, we.Code, code)
	return we
}

func wantDenied(t *testing.T, err error) {
	t.Helper()
	pmWantProtoCode(t, err, moduleproto.CodeCapabilityDenied)
}
func wantNotHit(t *testing.T, hit *atomic.Bool) {
	t.Helper()
	wantFalse(t, hit.Load(), "gate leaked call to router")
}
func wantOK(t *testing.T, err error) { t.Helper(); mustf(t, err, "expected success, got denial") }

func sec32(s string) string { return strings.Repeat(s, 32) }

func policyCtx(p *access.RolePolicy, roles ...string) context.Context {
	ctx := access.WithPolicy(context.Background(), p)
	if len(roles) > 0 {
		ctx = access.WithRoles(ctx, roles)
	}
	return ctx
}

func TestRolePolicyGrantAndCheck(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read", "posts:write")
	p.Grant("viewer", "posts:read")
	admin := policyCtx(p, "admin")
	checkTrue(t, p.Can(admin, "posts:read"), "admin read")
	checkTrue(t, p.Can(admin, "posts:write"), "admin write")
	viewer := policyCtx(p, "viewer")
	checkTrue(t, p.Can(viewer, "posts:read"), "viewer read")
	checkFalse(t, p.Can(viewer, "posts:write"), "viewer write")
}

func TestRolePolicyMultipleRolesUnion(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("editor", "posts:read", "posts:write")
	p.Grant("moderator", "posts:delete", "posts:moderate")
	ctx := policyCtx(p, "editor", "moderator")
	for _, perm := range []access.Permission{"posts:read", "posts:write", "posts:delete", "posts:moderate"} {
		checkTrue(t, p.Can(ctx, perm), perm)
	}
}

func TestRolePolicyRevoke(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read", "posts:write", "posts:delete")
	ctx := policyCtx(p, "admin")
	wantTrue(t, p.Can(ctx, "posts:read") && p.Can(ctx, "posts:write") && p.Can(ctx, "posts:delete"), "all granted initially")
	p.Revoke("admin", "posts:write")
	checkTrue(t, p.Can(ctx, "posts:read"), "posts:read")
	checkFalse(t, p.Can(ctx, "posts:write"), "posts:write revoked")
	checkTrue(t, p.Can(ctx, "posts:delete"), "posts:delete")
}

func TestRolePolicyNoRoles(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read")
	checkFalse(t, p.Can(policyCtx(p), "posts:read"), "deny with no roles")
}

func TestEventSubscribeAndEmit(t *testing.T) {
	bus := event.NewEventBus()
	var received event.Event
	bus.On("user.created", func(_ context.Context, e event.Event) error { received = e; return nil })
	mustf(t, bus.Emit(context.Background(), event.Event{Type: "user.created", Data: map[string]any{"id": 42}}), "Emit")
	checkEq(t, received.Type, "user.created")
	checkFalse(t, received.Timestamp.IsZero(), "timestamp set")
}

func TestEventEmitCallsAllHandlersInOrder(t *testing.T) {
	bus := event.NewEventBus()
	var order []int
	for _, id := range []int{1, 2, 3} {
		bus.On("test.order", func(context.Context, event.Event) error { order = append(order, id); return nil })
	}
	mustf(t, bus.Emit(context.Background(), event.Event{Type: "test.order"}), "Emit")
	wantTruef(t, slices.Equal(order, []int{1, 2, 3}), "order = %v", order)
}

func TestEventEmitStopsOnError(t *testing.T) {
	bus := event.NewEventBus()
	var called bool
	bus.On("test.err", func(context.Context, event.Event) error { return errors.New("boom") })
	bus.On("test.err", func(context.Context, event.Event) error { called = true; return nil })
	wantErr(t, bus.Emit(context.Background(), event.Event{Type: "test.err"}), "expected error from Emit")
	checkFalse(t, called, "second handler called after error")
}

func TestCursorEncodeDecodeRoundTrip(t *testing.T) {
	f, v, err := pagination.DecodeCursor(pagination.EncodeCursor("id", "abc123"))
	mustf(t, err, "DecodeCursor")
	checkEq(t, f, "id")
	checkEq(t, v, "abc123")
}

func TestCursorEncodeDecodeIntValue(t *testing.T) {
	f, v, err := pagination.DecodeCursor(pagination.EncodeCursor("created_at", 12345))
	mustf(t, err, "DecodeCursor")
	checkEq(t, f, "created_at")
	checkEq(t, v, "12345")
}

func TestCursorPageWithMore(t *testing.T) {
	data := []map[string]any{{"id": 1, "name": "a"}, {"id": 2, "name": "b"}, {"id": 3, "name": "c"}, {"id": 4, "name": "d"}}
	page, err := pagination.NewCursorPage(data, "id", 3)
	must(t, err)
	checkTrue(t, page.HasMore, "HasMore")
	checkEq(t, len(page.Data), 3)
	checkFalse(t, page.Cursor == "", "next cursor")
	field, val, _ := pagination.DecodeCursor(page.Cursor)
	checkEq(t, field, "id")
	checkEq(t, val, "3")
}

func TestCursorPageNoMore(t *testing.T) {
	page, err := pagination.NewCursorPage([]map[string]any{{"id": 1}, {"id": 2}}, "id", 3)
	must(t, err)
	checkFalse(t, page.HasMore, "HasMore")
	checkEq(t, page.Cursor, "")
}

func TestOffsetPageCalculation(t *testing.T) {
	page := pagination.NewOffsetPage([]map[string]any{{"id": 1}, {"id": 2}}, 2, 10, 55)
	checkEq(t, page.Page, 2)
	checkEq(t, page.PageSize, 10)
	checkEq(t, page.Total, 55)
	checkEq(t, page.TotalPages, 6)
}

func TestOffsetPageExactFit(t *testing.T) {
	checkEq(t, pagination.NewOffsetPage([]map[string]any{{"id": 1}}, 1, 10, 20).TotalPages, 2)
}

func TestOffsetPageZeroTotal(t *testing.T) {
	checkEq(t, pagination.NewOffsetPage(nil, 1, 10, 0).TotalPages, 0)
}

func TestFrameworkSitesReadTheCredentialCanon(t *testing.T) {
	wantEq(t, embed.GrantHeader, credheader.Embed)
	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	anon.Header.Set("X-Other", "v")
	wantFalse(t, credentialFingerprint(anon) != "" || len(credentialSnapshot(anon)) != 0, "uncredentialed request fingerprinted")
	for _, name := range credheader.Names() {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Add(name, "")
		r.Header.Add(name, "secret")
		checkFalsef(t, credentialFingerprint(r) == "", "%s ignored by credentialFingerprint", name)
		checkTruef(t, slices.Equal(credentialSnapshot(r).Values(name), []string{"secret"}), "%s snapshot mismatch", name)
		checkTruef(t, isInProcessCredentialHeader(strings.ToLower(name)), "%s not refused by InProcessHandler", name)
	}
}

func postCSPReport(t *testing.T, app *App) int {
	t.Helper()
	const body = `[{"type":"csp-violation","body":{"documentURL":"https://app.example/","blockedURL":"inline","effectiveDirective":"script-src-elem","disposition":"enforce"}}]`
	return serveReq(t, app.router, http.MethodPost, middleware.CSPReportPath, body, withHeader("Content-Type", "application/reports+json")).Code
}

func TestWithCSPReportsMountsSinkAndPointsPolicyAtIt(t *testing.T) {
	var got []handler.CSPReport
	app, cleanup := startApp(t, NewApp(WithCSPReports(func(_ *http.Request, r handler.CSPReport) { got = append(got, r) })))
	defer cleanup()
	checkContains(t, serveReq(t, app.router, http.MethodGet, "/", nil).Header().Get("Content-Security-Policy"), "report-uri "+middleware.CSPReportPath)
	wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	wantFalsef(t, len(got) != 1 || got[0].EffectiveDirective != "script-src-elem", "callback got %+v", got)
}

func TestWithCSPReportsLogsByDefault(t *testing.T) {
	var buf bytes.Buffer
	app, cleanup := startApp(t, NewApp(WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), WithCSPReports(nil)))
	defer cleanup()
	wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	wantContains(t, buf.String(), "content security policy violation")
	wantContains(t, buf.String(), "directive=script-src-elem")
}

func TestWithCSPReportsKeepsAConfiguredReportURI(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithSecurityHeaders(middleware.SecurityHeadersConfig{CSPReportURI: "https://reports.example/csp"}), WithCSPReports(nil)))
	defer cleanup()
	checkContains(t, serveReq(t, app.router, http.MethodGet, "/", nil).Header().Get("Content-Security-Policy"), "report-uri https://reports.example/csp")
}

func TestNoCSPReportSinkByDefault(t *testing.T) {
	app, cleanup := startApp(t, NewApp())
	defer cleanup()
	wantNeq(t, postCSPReport(t, app), http.StatusNoContent, "sink mounted without WithCSPReports")
}

// Anyone can post to the sink, so the default log takes at most
// cspLogPerWindow reports a minute and then says how many it dropped.
func TestCSPReportLogIsRateLimited(t *testing.T) {
	var buf bytes.Buffer
	app, cleanup := startApp(t, NewApp(WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), WithCSPReports(nil)))
	defer cleanup()
	for range cspLogPerWindow + 15 {
		wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	}
	wantEq(t, strings.Count(buf.String(), `msg="content security policy violation"`), cspLogPerWindow)
	ok, dropped := app.cspLog.take(time.Now().Add(cspLogWindow))
	wantFalsef(t, !ok || dropped != 15, "next window: ok=%v dropped=%d, want true and 15", ok, dropped)
}

// Cookie arrives as SEVERAL header fields in ordinary deployments; every
// Cookie field must contribute to the namespace fingerprint.
func TestCredentialFingerprintReadsEveryCookieField(t *testing.T) {
	mk := func(sid string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		r.Header.Add("Cookie", "edge=blue")
		r.Header.Add("Cookie", "session_id="+sid)
		return r
	}
	wantNeq(t, credentialFingerprint(mk("alice")), credentialFingerprint(mk("bob")), "shared cookie namespace")
}

// The same request must always land in the same namespace.
func TestCredentialFingerprintIsStable(t *testing.T) {
	mk := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		r.Header.Add("Cookie", "edge=blue")
		r.Header.Add("Cookie", "session_id=alice")
		r.Header.Set("Authorization", "Bearer t")
		return r
	}
	wantEq(t, credentialFingerprint(mk()), credentialFingerprint(mk()))
}

// Distinct credential kinds are distinct namespaces, and no credential at all
// is distinguishable from every real one.
func TestCredentialFingerprintSeparatesCredentialKinds(t *testing.T) {
	seen := map[string]string{}
	for name, hdr := range map[string][2]string{
		"none": {}, "cookie": {"Cookie", "session_id=a"}, "bearer": {"Authorization", "Bearer a"},
		"apikey": {"X-API-Key", "a"}, "grant": {embed.GrantHeader, "a"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		if hdr[0] != "" {
			r.Header.Set(hdr[0], hdr[1])
		}
		got := credentialFingerprint(r)
		wantNoMapKey(t, seen, got)
		seen[got] = name
	}
}

// embedMountable is the shape App.Mount duck-types on to hand an embed host its
// signing keys, the same seam SetFanout and SetSessionKey use.
type embedMountable struct{ host *embed.Host }

func (m *embedMountable) Mount(*router.Router)   {}
func (m *embedMountable) EmbedHost() *embed.Host { return m.host }

type fwTestScreen struct{ path string }

func (s fwTestScreen) RoutePath() string { return s.path }

func hostWithSurface(t *testing.T, path string) *embed.Host {
	t.Helper()
	h, err := embed.New(embed.Config{Surfaces: []embed.Surface{{Name: "reports", Screen: fwTestScreen{path}, Origins: []string{"https://acme.com"}}}, BurnStore: embed.NewMemoryBurnStore()})
	mustf(t, err, "embed.New(%q)", path)
	return h
}

func newTestEmbedHost(t *testing.T) *embed.Host { return hostWithSurface(t, "/reports") }

func newReservedEmbedApp(t *testing.T, surface string) (*App, *embed.Host) {
	t.Helper()
	host := hostWithSurface(t, surface)
	app := NewApp(WithSecret("reserve-test-secret-reserve-test-"))
	app.Mount(&embedMountable{host: host})
	return app, host
}

func TestMountDerivesEmbedKeysFromTheAppSecret(t *testing.T) {
	host := newTestEmbedHost(t)
	wantFalse(t, host.Ready(), "freshly constructed host already has keys")
	app := NewApp(WithSecret("mount-test-secret-mount-test-sec"))
	app.Mount(&embedMountable{host: host})
	wantTrue(t, host.Ready(), "Mount did not hand the embed host its signing keys")
	mustf(t, err2(host.MintNonce(context.Background(), "reports", "u-1", "https://acme.com", nil)), "MintNonce")
}

// An embed host with no app secret is a boot failure, not a warning.
func TestMountPanicsOnAnEmbedHostWithoutASecret(t *testing.T) {
	host := newTestEmbedHost(t)
	mustPanicContains(t, "secret", func() { NewApp().Mount(&embedMountable{host: host}) })
}

// A Mountable that exposes the seam but carries no host must not be treated as
// an embed app.
func TestMountIgnoresANilEmbedHost(t *testing.T) {
	NewApp().Mount(&embedMountable{host: nil})
}

// Two embed grant holders sending the same Idempotency-Key must not share a namespace.
func TestIdempotencyNamespaceSeparatesEmbedSubjects(t *testing.T) {
	principalFor := func(grant string) string {
		req := httptest.NewRequest(http.MethodPost, "/reports/save", nil)
		if grant != "" {
			req.Header.Set("X-Gofastr-Embed", grant)
		}
		return ownerPrincipal(req)
	}
	alice, bob := principalFor("emg_alice-grant"), principalFor("emg_bob-grant")
	wantNeq(t, alice, bob, "different grants share idempotency namespace")
	checkFalse(t, alice == "anon" || bob == "anon", "grant-bearing request namespaced as anon")
	checkEq(t, principalFor(""), "anon")
	checkEq(t, principalFor("emg_alice-grant"), alice)
}

// Ordinary authenticated callers must also land in distinct namespaces.
func TestIdempotencyNamespaceSeparatesOrdinaryCallers(t *testing.T) {
	with := func(mutate func(*http.Request)) string {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		mutate(req)
		return ownerPrincipal(req)
	}
	alice := with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "alice-session"}) })
	bob := with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "bob-session"}) })
	bearer := with(func(r *http.Request) { r.Header.Set("Authorization", "Bearer alice-jwt") })
	anon := with(func(*http.Request) {})
	checkTrue(t, alice != bob, "two sessions share namespace")
	checkTrue(t, bearer != alice && bearer != anon, "bearer shares namespace")
	checkEq(t, anon, "anon")
	checkEq(t, with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "alice-session"}) }), alice)
}

// A prefix reported by a PLUGIN is enforced, not just one from a mountable.
func TestInitPluginsReadsReservationsFromPlugins(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.RegisterPlugin(&stubPlugin{name: "reserving-plugin", reserved: []string{"/back-office"}})
	mustPanic(t, func() { _ = app.InitPlugins() })
}

// And one reported by a BATTERY.
func TestInitPluginsReadsReservationsFromBatteries(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.Batteries.Register(&stubBattery{name: "reserving-battery", reserved: []string{"/back-office"}})
	mustPanic(t, func() { _ = app.InitPlugins() })
}

// A battery that relocated its prefix takes its protection with it.
func TestInitPluginsRefusesASurfaceOverAMountedBatteryPrefix(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.Mount(&stubMount{reserved: []string{"/back-office"}})
	mustPanicContains(t, "/back-office", func() { _ = app.InitPlugins() })
}

// An unrelated prefix must not break an app that was fine.
func TestInitPluginsAcceptsUnrelatedBatteryPrefixes(t *testing.T) {
	app, host := newReservedEmbedApp(t, "/reports")
	app.Mount(&stubMount{reserved: []string{"/back-office", "/telemetry"}})
	mustInit(t, app)
	mustf(t, host.AddReservedPrefixes("/telemetry"), "re-registering reserved prefix")
}

// An app with no embed host ignores reservations cleanly.
func TestInitPluginsIgnoresReservationsWithoutAnEmbedHost(t *testing.T) {
	app := NewApp(WithSecret("reserve-test-secret-reserve-test-"))
	app.Mount(&stubMount{reserved: []string{"/back-office"}})
	mustInit(t, app)
}

// A mountable that does not implement the seam is simply skipped.
func TestInitPluginsSkipsMountablesWithoutTheSeam(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/reports")
	app.Mount(&embedMountable{})
	mustInit(t, app)
}

// TestSecretRotationKeepsAWhitespaceCarryingSecret: GOFASTR_SECRET_PREVIOUS
// must preserve whitespace so rotated file-mounted secrets keep verifying.
func TestSecretRotationKeepsAWhitespaceCarryingSecret(t *testing.T) {
	const base = "0123456789abcdef0123456789abcdef-old"
	for _, old := range []string{base + "\n", base + "\r\n", base + " ", base + "\t", " " + base, "\t" + base + " "} {
		t.Run(strconv.Quote(old), func(t *testing.T) {
			t.Setenv("GOFASTR_SECRET", old)
			t.Setenv("GOFASTR_SECRET_PREVIOUS", "")
			before := NewApp()
			signed, _, err := sessionKeysForMount(before.secret, before.previousSecrets, false)
			must(t, err)
			t.Setenv("GOFASTR_SECRET", "0123456789abcdef0123456789abcdef-new")
			t.Setenv("GOFASTR_SECRET_PREVIOUS", old)
			after := NewApp()
			_, previous, err := sessionKeysForMount(after.secret, after.previousSecrets, false)
			must(t, err)
			wantTruef(t, slices.ContainsFunc(previous, func(k []byte) bool { return bytes.Equal(k, signed) }),
				"no previous key verifies what %q signed", old)
		})
	}
}

func TestWithSecretRejectsShort(t *testing.T) {
	mustPanic(t, func() { WithSecret("too-short") })
}

func TestNewAppRefusesAShortSecretFromTheEnvironment(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "too-short")
	mustPanicContains(t, "at least 32 characters", func() { NewApp(WithoutDefaultMiddleware()) })
}

func TestSecretEnvFallback(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("e"))
	wantEq(t, string(NewApp(WithoutDefaultMiddleware()).secret), sec32("e"))
	wantEq(t, string(NewApp(WithoutDefaultMiddleware(), WithSecret(sec32("w"))).secret), sec32("w"))
}

func TestDeriveKeyDeterministic(t *testing.T) {
	a, b := deriveKey([]byte(sec32("s")), "purpose-a"), deriveKey([]byte(sec32("s")), "purpose-a")
	wantTrue(t, bytes.Equal(a, b), "same secret+purpose derived different keys")
	wantEq(t, len(a), 32)
}

func TestDeriveKeySeparatesPurposes(t *testing.T) {
	secret := []byte(sec32("s"))
	wantFalse(t, bytes.Equal(deriveKey(secret, "purpose-a"), deriveKey(secret, "purpose-b")), "different purposes derived same key")
}

func TestSessionKeySingleReplicaNoSecret(t *testing.T) {
	key, previous, err := sessionKeysForMount(nil, nil, false)
	wantFalsef(t, err != nil || key != nil || previous != nil, "= %v, %v, %v", key, previous, err)
}

func TestSessionKeyFanoutNoSecretFails(t *testing.T) {
	wantErr(t, err3(sessionKeysForMount(nil, nil, true)), "fanout without secret did not fail closed")
}

func TestSessionKeyDerivedWhenSecretSet(t *testing.T) {
	secret := []byte(sec32("s"))
	key, previous, err := sessionKeysForMount(secret, nil, true)
	wantFalsef(t, err != nil || len(key) != 32 || previous != nil, "= %v, %v, %v", key, previous, err)
	wantFalse(t, bytes.Equal(key, secret[:32]), "session key is the raw secret")
}

func TestWithSecretRotationRejectsShortCurrent(t *testing.T) {
	mustPanic(t, func() { WithSecretRotation("too-short", sec32("p")) })
}

func TestWithSecretRotationRejectsShortPrevious(t *testing.T) {
	mustPanic(t, func() { WithSecretRotation(sec32("c"), "too-short-prev") })
}

func TestWithSecretRotationSetsCurrentAndPrevious(t *testing.T) {
	cur, prev := sec32("c"), sec32("p")
	a := NewApp(WithoutDefaultMiddleware(), WithSecretRotation(cur, prev))
	wantEq(t, string(a.secret), cur)
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != prev, "previousSecrets = %v", a.previousSecrets)
}

// WithSecret (the no-rotation path) must leave previousSecrets empty.
func TestWithSecretLeavesPreviousEmpty(t *testing.T) {
	wantEq(t, len(NewApp(WithoutDefaultMiddleware(), WithSecret(sec32("c"))).previousSecrets), 0)
}

func TestSessionKeysForMountDerivesPrevious(t *testing.T) {
	cur, prev := []byte(sec32("c")), []byte(sec32("p"))
	current, prevKeys, err := sessionKeysForMount(cur, [][]byte{prev}, false)
	mustf(t, err, "sessionKeysForMount")
	wantEq(t, len(current), 32)
	wantFalsef(t, len(prevKeys) != 1 || len(prevKeys[0]) != 32, "previous keys = %v", prevKeys)
	wantTrue(t, bytes.Equal(prevKeys[0], deriveKey(prev, uihostSessionPurpose)), "previous key derivation mismatch")
	wantFalse(t, bytes.Equal(current, prevKeys[0]), "current and previous derived keys identical")
}

func TestSessionKeysForMountFanoutNoSecretFails(t *testing.T) {
	wantErr(t, err3(sessionKeysForMount(nil, [][]byte{[]byte(sec32("p"))}, true)), "fanout without current secret")
}

func TestSessionKeysForMountNoSecretReturnsNil(t *testing.T) {
	current, prevKeys, err := sessionKeysForMount(nil, [][]byte{[]byte(sec32("p"))}, false)
	wantFalsef(t, err != nil || current != nil || prevKeys != nil, "= %v, %v, %v", current, prevKeys, err)
}

func TestSecretPreviousEnvFallback(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("c"))
	t.Setenv("GOFASTR_SECRET_PREVIOUS", sec32("p"))
	a := NewApp(WithoutDefaultMiddleware())
	wantEq(t, string(a.secret), sec32("c"))
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != sec32("p"), "previousSecrets = %v", a.previousSecrets)
}

// GOFASTR_SECRET_PREVIOUS is comma-separated and trims whitespace; empty fields are skipped.
func TestSecretPreviousEnvCommaSeparated(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("c"))
	t.Setenv("GOFASTR_SECRET_PREVIOUS", "  "+sec32("a")+" , "+sec32("b")+"  ")
	wantEq(t, len(NewApp(WithoutDefaultMiddleware()).previousSecrets), 2)
}

// An explicit WithSecretRotation option wins over the GOFASTR_SECRET_PREVIOUS env.
func TestSecretRotationExplicitOptionWinsOverEnv(t *testing.T) {
	t.Setenv("GOFASTR_SECRET_PREVIOUS", strings.Repeat("env-prev", 8))
	opt := strings.Repeat("opt-prev", 8)
	a := NewApp(WithoutDefaultMiddleware(), WithSecretRotation(sec32("c"), opt))
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != opt, "explicit option did not win: %v", a.previousSecrets)
}

// An embed host gets no per-boot fallback key, and nonce/grant/session keys are distinct and deterministic.
func TestEmbedKeysRequireASecret(t *testing.T) {
	wantErr(t, err3(embedKeysForMount(nil)), "embed keys derived without secret")
	secret := []byte("test-secret-test-secret-test-sec")
	nonceKey, grantKey, err := embedKeysForMount(secret)
	mustf(t, err, "embedKeysForMount")
	wantFalsef(t, len(nonceKey) != 32 || len(grantKey) != 32, "key lengths = %d / %d", len(nonceKey), len(grantKey))
	sessionKey, _, err := sessionKeysForMount(secret, nil, false)
	mustf(t, err, "sessionKeysForMount")
	seen := map[string]string{}
	for name, k := range map[string]string{"nonce": string(nonceKey), "grant": string(grantKey), "session": string(sessionKey)} {
		wantNoMapKey(t, seen, k)
		seen[k] = name
	}
	n2, g2, err := embedKeysForMount(secret)
	mustf(t, err, "embedKeysForMount")
	wantFalse(t, string(n2) != string(nonceKey) || string(g2) != string(grantKey), "non-deterministic key derivation")
}

// Explicit secret options refuse to inherit GOFASTR_SECRET_PREVIOUS from the environment.
func TestExplicitSecretOptionIgnoresEnvPrevious(t *testing.T) {
	const cur, stale = "current-secret-aaaaaaaaaaaaaaaaaaaaaaaa", "stale-previous-secret-bbbbbbbbbbbbbbbbbb"
	t.Setenv("GOFASTR_SECRET_PREVIOUS", stale)
	for _, tc := range []struct {
		name string
		opt  AppOption
	}{{"WithSecret", WithSecret(cur)}, {"WithSecretRotation no previous", WithSecretRotation(cur)}} {
		t.Run(tc.name, func(t *testing.T) {
			wantEq(t, len(NewApp(WithoutDefaultMiddleware(), tc.opt).previousSecrets), 0)
		})
	}
	t.Setenv("GOFASTR_SECRET", cur)
	wantEq(t, len(NewApp(WithoutDefaultMiddleware()).previousSecrets), 1)
}

// Every retired secret must be run through the SAME HKDF derivation as the current one.
func TestEmbedPreviousKeysForMount(t *testing.T) {
	a, b := []byte("previous-secret-a-aaaaaaaaaaaaaaaaaaaa"), []byte("previous-secret-b-bbbbbbbbbbbbbbbbbbbb")
	nonceKeys, grantKeys := embedPreviousKeysForMount([][]byte{a, nil, b})
	wantFalsef(t, len(nonceKeys) != 2 || len(grantKeys) != 2, "got %d/%d keys", len(nonceKeys), len(grantKeys))
	for i, want := range [][]byte{a, b} {
		checkTruef(t, bytes.Equal(nonceKeys[i], deriveKey(want, embedNoncePurpose)), "nonce key %d", i)
		checkTruef(t, bytes.Equal(grantKeys[i], deriveKey(want, embedGrantPurpose)), "grant key %d", i)
		checkFalsef(t, bytes.Equal(nonceKeys[i], want) || bytes.Equal(grantKeys[i], want), "raw secret %d", i)
	}
	checkFalse(t, bytes.Equal(nonceKeys[0], grantKeys[0]), "purpose separation lost")
	n, g := embedPreviousKeysForMount(nil)
	checkTrue(t, n == nil && g == nil, "no previous secrets should derive no keys")
}

// TestTenantField_InvalidPanicsAtDefine: an invalid TenantField fails loud at define time.
func TestTenantField_InvalidPanicsAtDefine(t *testing.T) {
	mustPanicContains(t, "TenantField", func() {
		entity.Define("bad", entity.EntityConfig{
			Scope:      &entity.ScopeConfig{MultiTenant: true, TenantField: "org id"},
			Pagination: &entity.PaginationConfig{},
			Fields:     []schema.Field{{Name: "x", Type: schema.String}},
		})
	})
}

// TestWithMultiTenant_HonorsConfigField: tenant.WithMultiTenant flows TenantConfig.Field into TenantField.
func TestWithMultiTenant_HonorsConfigField(t *testing.T) {
	ent := entity.Define("acct", entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false))
	tenant.WithMultiTenant(ent, tenant.TenantConfig{Field: "org_id"})
	wantFalsef(t, !ent.Config.Scope.MultiTenant || ent.Config.Scope.TenantField != "org_id", "got %+v", ent.Config)
	wantEq(t, ent.Config.TenantColumn(), "org_id")
}

// TestTenantField_CustomColumnEndToEnd proves a custom MultiTenant column name
// is honored consistently across Define, AutoMigrate, and CRUD reads/writes.
func TestTenantField_CustomColumnEndToEnd(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ent := entity.Define("docs", entity.EntityConfig{
			Table:  "docs",
			Scope:  &entity.ScopeConfig{MultiTenant: true, TenantField: "org_id"},
			Fields: []schema.Field{{Name: "title", Type: schema.String}},
		}.WithTimestamps(false))
		hasField := func(name string) bool {
			return slices.ContainsFunc(ent.GetFields(), func(f schema.Field) bool { return f.Name == name })
		}
		wantTrue(t, hasField("org_id") && !hasField("tenant_id"), "expected org_id injected, not tenant_id")
		reg := NewRegistry()
		reg.Register(ent)
		mustf(t, AutoMigrate(db, reg), "AutoMigrate")
		cols := liveColumns(t, db, "docs")
		wantMapKey(t, cols, "org_id")
		wantNoMapKey(t, cols, "tenant_id")
		ch := crud.NewCrudHandler(ent, db)
		ch.Registry = reg
		ctxA, ctxB := tenant.SetTenantID(context.Background(), "org-A"), tenant.SetTenantID(context.Background(), "org-B")
		mustf(t, err2(ch.CreateOne(ctxA, map[string]any{"title": "alpha"})), "create A")
		mustf(t, err2(ch.CreateOne(ctxB, map[string]any{"title": "beta"})), "create B")
		var org string
		mustf(t, db.QueryRow("SELECT org_id FROM docs WHERE title = $1", "alpha").Scan(&org), "read org_id")
		wantEq(t, org, "org-A")
		aRows, err := ch.ListAll(ctxA, crud.ListOptions{})
		mustf(t, err, "ListAll A")
		wantFalsef(t, len(aRows) != 1 || aRows[0]["title"] != "alpha", "tenant A rows: %+v", aRows)
		bRows, _ := ch.ListAll(ctxB, crud.ListOptions{})
		wantFalsef(t, len(bRows) != 1 || bRows[0]["title"] != "beta", "tenant B rows: %+v", bRows)
	})
}

// tenant.WithMultiTenant must inject or rename the tenant column on an already-defined entity.
func TestWithMultiTenantAddsTheTenantColumn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		atDefine   bool
		field, col string
	}{
		{"default column on a plain entity", false, "", "tenant_id"},
		{"custom column on a plain entity", false, "org_id", "org_id"},
		{"custom column over the injected default", true, "org_id", "org_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				ent := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{MultiTenant: tc.atDefine}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
				tenant.WithMultiTenant(ent, tenant.TenantConfig{Field: tc.field})
				reg := NewRegistry()
				must(t, reg.Register(ent))
				mustf(t, AutoMigrate(db, reg), "AutoMigrate")
				cols := liveColumns(t, db, "notes")
				wantMapKey(t, cols, tc.col)
				if tc.col != "tenant_id" {
					wantNoMapKey(t, cols, "tenant_id")
				}
				ch := crud.NewCrudHandler(ent, db)
				ch.Registry = reg
				mustf(t, err2(ch.CreateOne(tenant.SetTenantID(context.Background(), "org-A"), map[string]any{"title": "alpha"})), "create")
				var got string
				must(t, db.QueryRow("SELECT "+tc.col+" FROM notes").Scan(&got))
				wantEq(t, got, "org-A")
				rows, err := ch.ListAll(tenant.SetTenantID(context.Background(), "org-B"), crud.ListOptions{})
				wantFalsef(t, err != nil || len(rows) != 0, "tenant B listed %v (%v)", rows, err)
			})
		})
	}
}
