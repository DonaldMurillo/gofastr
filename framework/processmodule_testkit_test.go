package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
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
