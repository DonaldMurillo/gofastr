//gofastr:test-reads internal/testapps/processmodule-demo/

package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestSelectRunner_TrustedReturnsTrusted(t *testing.T) {
	trusted := &TrustedProcessRunner{}
	got, err := SelectRunner(TrustTrusted, trusted, nil)
	mustf(t, err, "trusted selection")
	checkTrue(t, got == trusted)
}

func TestSelectRunner_UntrustedNoSandboxFails(t *testing.T) {
	wantErrIs(t, err2(SelectRunner(TrustUntrusted, &TrustedProcessRunner{}, nil)), ErrSandboxUnavailable)
}

func TestSelectRunner_UntrustedNonConformingFails(t *testing.T) {
	wantErrIs(t, err2(SelectRunner(TrustUntrusted, &TrustedProcessRunner{}, newFakeNonConformingSandbox(&fakeBackend{name: "fake", available: true}))), ErrSandboxUnavailable)
}

func TestSelectRunner_UntrustedConformingReturnsSandbox(t *testing.T) {
	sb := newFakeConformingSandbox(&fakeBackend{name: "fake", available: true})
	got, err := SelectRunner(TrustUntrusted, &TrustedProcessRunner{}, sb)
	mustf(t, err, "untrusted + conforming")
	checkTrue(t, got == sb)
}

func TestSelectRunner_NilTrustedErrors(t *testing.T) {
	wantErr(t, err2(SelectRunner(TrustTrusted, nil, nil)))
}
func TestNewSandboxRunner_NilBackendErrors(t *testing.T) {
	wantErrIs(t, err2(NewSandboxRunner(nil, SandboxOpts{})), ErrSandboxUnavailable)
}
func TestReleasePrepFDs_nilIsNoOp(t *testing.T) { releasePrepFDs(nil) }
func TestSelectRunner_TrustedNilErrors(t *testing.T) {
	checkErr(t, err2(SelectRunner(TrustTier(99), &TrustedProcessRunner{}, nil)))
}
func TestSpawnedChild_killNilProcessIsNoOp(t *testing.T) {
	wantNoErr(t, (&spawnedChild{cmd: &exec.Cmd{}}).Kill())
}
func TestSha256OfFile_missingFileErrors(t *testing.T) {
	checkErr(t, err2(sha256OfFile("/nonexistent/path/that/should/not/exist")))
}

func TestNewSandboxRunner_UnavailableBackendErrors(t *testing.T) {
	_, err := NewSandboxRunner(&fakeBackend{name: "fake", missing: "not installed"}, SandboxOpts{})
	wantErrIs(t, err, ErrSandboxUnavailable)
	checkErrContains(t, err, "not installed")
}

func TestNewSandboxRunner_RealBackendProbesOrFail(t *testing.T) {
	b := HostSandboxBackend()
	if b == nil {
		t.Skip("host has no sandbox backend compiled in / available")
	}
	r, err := NewSandboxRunner(b, SandboxOpts{})
	if err != nil {
		wantErrIs(t, err, ErrSandboxUnavailable)
		checkFalsef(t, !strings.Contains(err.Error(), "NOT CONFORMING") && !strings.Contains(err.Error(), "does not conform"), "err missing report: %v", err)
		t.Logf("host backend %s does not conform: %v", b.Name(), err)
		return
	}
	wantFalsef(t, r == nil || !r.Conforms(), "non-conforming runner without error: %v", r)
}

func pmWriteTempArtifact(t *testing.T, name string, data []byte) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	mustf(t, os.WriteFile(path, data, 0o700), "write artifact")
	sha, err := sha256OfFile(path)
	mustf(t, err, "sha")
	return path, sha
}

func TestSandboxRunner_StartAppliesBackendWrap(t *testing.T) {
	exe, err := os.Executable()
	must(t, err)
	data, err := os.ReadFile(exe)
	must(t, err)
	path, sha := pmWriteTempArtifact(t, testExecutablePath("child"), data)
	b := &fakeBackend{name: "fake", available: true, declared: allProbes}
	rc, _ := newFakeConformingSandbox(b).Start(pmBgCtx, ChildSpec{
		Descriptor: ProcessModuleDescriptor{Name: "t", Version: "1", ArtifactPath: path, ArtifactSHA256: sha, TrustTier: TrustUntrusted},
		ScratchDir: filepath.Dir(path),
	})
	if rc != nil {
		_ = rc.Kill()
		_ = rc.Wait()
	}
	wantFalse(t, b.wrapped == 0, "SandboxRunner.Start did not call backend.Wrap")
}

func pmSkipWithoutSh(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("scripted backend shells to /bin/sh")
	}
}

func untrustedDescriptor() ProcessModuleDescriptor {
	d := validDescriptor()
	d.TrustTier = TrustUntrusted
	return d
}

func TestApp_UntrustedModuleRegistersWithConformingBackend(t *testing.T) {
	pmSkipWithoutSh(t)
	backend := newScriptedBackend(probeOutPass)
	app := newPMApp(t, WithSandboxBackend(backend))
	desc := untrustedDescriptor()
	app.RegisterProcessModule(desc, ApprovedGrants{"articles:read"})
	sb, err := app.ProcessModuleSandbox()
	mustf(t, err, "ProcessModuleSandbox")
	wantTrue(t, sb.Conforms() && sb.Backend() == backend)
	slot := app.ProcessModules().Slot(desc.Name)
	wantFalse(t, slot == nil)
	wantTrue(t, slot.runner == Runner(sb))
}

func TestApp_ProcessModuleSandboxProbesOnce(t *testing.T) {
	pmSkipWithoutSh(t)
	backend := newScriptedBackend(probeOutPass)
	app := newPMApp(t, WithSandboxBackend(backend))
	app.RegisterProcessModule(untrustedDescriptor(), ApprovedGrants{"articles:read"})
	wantEq(t, backend.wrapped, len(allProbes))
	second := untrustedDescriptor()
	second.Name, second.Routes = "demo2", []RouteDeclaration{{ID: "list", Method: "GET", Path: "/demo2/items"}}
	app.RegisterProcessModule(second, ApprovedGrants{"articles:read"})
	mustf(t, err2(app.ProcessModuleSandbox()), "ProcessModuleSandbox")
	wantEq(t, backend.wrapped, len(allProbes))
}

func TestApp_UntrustedModuleNonConformingPanicsWithReport(t *testing.T) {
	pmSkipWithoutSh(t)
	app := newPMApp(t, WithSandboxBackend(newScriptedBackend(probeOutBreach+" scripted-breach")))
	desc := untrustedDescriptor()
	msg := fmt.Sprint(mustPanic(t, func() { app.RegisterProcessModule(desc, ApprovedGrants{"articles:read"}) }))
	for _, want := range []string{"TrustUntrusted", "does not conform", "scripted-breach", "NOT CONFORMING"} {
		wantContains(t, msg, want)
	}
	wantTrue(t, app.ProcessModules().Slot(desc.Name) == nil)
	wantErrIs(t, err2(app.ProcessModuleSandbox()), ErrSandboxUnavailable)
}

func TestApp_UntrustedModuleNilBackendFailsClosed(t *testing.T) {
	app := newPMApp(t, WithSandboxBackend(nil))
	mustPanicContains(t, "nil backend", func() { app.RegisterProcessModule(untrustedDescriptor(), ApprovedGrants{"articles:read"}) })
}

func TestApp_UntrustedInvalidDescriptorRefusedBeforeProbe(t *testing.T) {
	pmSkipWithoutSh(t)
	backend := newScriptedBackend(probeOutPass)
	app := newPMApp(t, WithSandboxBackend(backend))
	bad := untrustedDescriptor()
	bad.RequestedGrants = []access.Permission{"CrossOwnerRead"}
	wantNotContains(t, fmt.Sprint(mustPanic(t, func() { app.RegisterProcessModule(bad, ApprovedGrants{"CrossOwnerRead"}) })), "sandbox")
	wantEq(t, backend.wrapped, 0)
}

func TestApp_TrustedModuleDoesNotProbe(t *testing.T) {
	backend := newScriptedBackend(probeOutPass)
	newPMApp(t, WithSandboxBackend(backend)).RegisterProcessModule(validDescriptor(), ApprovedGrants{"articles:read"})
	wantEq(t, backend.wrapped, 0)
}

func TestProbeChildDispatchedByPackageInit(t *testing.T) {
	res := runOneProbe(pmBgCtx, &fakeBackend{name: "passthrough", available: true}, ProbeNoInheritedSecret, t.TempDir())
	wantTruef(t, res.Reported, "probe child did not report (%s %q)", res.Status, res.Detail)
}

func TestApp_UntrustedModuleServesThroughAppSandbox(t *testing.T) {
	pmSkipWithoutSh(t)
	var probes, spawns int
	backend := &fakeBackend{
		name: "probe-scripted", available: true, declared: allProbes,
		wrapFn: func(cmd *exec.Cmd, _ SandboxOpts) error {
			for _, kv := range cmd.Env {
				if strings.HasPrefix(kv, probeEnvName+"=") {
					probes++
					cmd.Path, cmd.Args = "/bin/sh", []string{"/bin/sh", "-c", "echo " + probeOutPass}
					return nil
				}
			}
			spawns++
			return nil
		},
	}
	app, desc := newPMApp(t, WithSandboxBackend(backend)), demoDescriptor(t, nil, "", TrustUntrusted)
	app.RegisterProcessModule(desc, ApprovedGrants{})
	sup := app.ProcessModules()
	t.Cleanup(func() { _ = sup.Close(pmBgCtx) })
	sup.StartLoops()
	mustf(t, sup.Enable(pmBgCtx, desc.Name), "Enable")
	pmWaitForState(t, sup, desc.Name, StateReady, 20*time.Second)
	wantFalsef(t, probes != len(allProbes) || spawns < 1, "probes=%d spawns=%d", probes, spawns)
	info, _ := sup.Info(desc.Name)
	wantEq(t, info.TrustTier, TrustUntrusted)
	rec := serveReq(t, app.Router(), http.MethodGet, "/demo/hello", nil)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "Hello from the demo module")
}

func TestSandboxConformanceErrorCarriesReport(t *testing.T) {
	pmSkipWithoutSh(t)
	_, err := NewSandboxRunner(newScriptedBackend(probeOutBreach+" scripted"), SandboxOpts{})
	var cerr *SandboxConformanceError
	wantTruef(t, errors.As(err, &cerr), "want *SandboxConformanceError, got %T %v", err, err)
	wantFalsef(t, cerr.Report.Backend != "scripted" || len(cerr.Report.Results) != len(allProbes) || cerr.Report.Conforms(), "report = %+v", cerr.Report)
	for _, res := range cerr.Report.Results {
		wantTruef(t, res.Reported && res.Status == ProbeStatusFail, "probe %s = %+v", res.ID, res)
	}
	_, err = NewSandboxRunner(&fakeBackend{name: "gone", missing: "not installed"}, SandboxOpts{})
	wantFalsef(t, !errors.As(err, &cerr) || cerr.Report.Available || cerr.Report.MissingReason != "not installed", "err = %v", err)
}

func TestSandboxRunner_NilAccessors(t *testing.T) {
	var r *SandboxRunner
	checkFalse(t, r.Conforms())
	checkTrue(t, r.Backend() == nil)
	rep := r.Report()
	checkFalse(t, rep.Available)
	checkEq(t, rep.Backend, "none")
}

func TestSandboxRunnerAndTrustedRunner_validateBeforeNilReceiverAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		runner Runner
	}{{"trusted", (*TrustedProcessRunner)(nil)}, {"sandbox", (*SandboxRunner)(nil)}} {
		t.Run(tc.name, func(t *testing.T) {
			child, err := tc.runner.Start(pmBgCtx, ChildSpec{})
			wantTrue(t, child == nil)
			wantErrContains(t, err, "processmodule: runner: descriptor artifact path/sha256 required")
		})
	}
}

func TestSandboxRunner_ReportAndBackendNonNil(t *testing.T) {
	r := newFakeConformingSandbox(&fakeBackend{name: "fake", available: true, declared: allProbes})
	checkTrue(t, r.Report().Available)
	checkEq(t, r.Report().Backend, "fake")
	checkFalsef(t, r.Backend() == nil || r.Backend().Name() != "fake", "Backend() = %+v", r.Backend())
}

func TestSandboxRunner_StartSHAErrorBeforeWrap(t *testing.T) {
	backend := &fakeBackend{name: "fake", available: true}
	d := validDescriptor()
	d.ArtifactPath = "/this/path/does/not/exist/gofastr-test"
	wantErr(t, err2(newFakeConformingSandbox(backend).Start(pmBgCtx, ChildSpec{Descriptor: d, Stderr: moduleproto.NewRingSink(64)})))
	checkEq(t, backend.wrapped, 0)
}

func TestSafeDirName_sanitizes(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"demo", "demo"}, {"my-mod_1", "my-mod_1"}, {"with space!", "with-space-"}, {"中文", "--"}, {"", "module"}} {
		checkEq(t, safeDirName(c.in), c.want, c.in)
	}
}

func TestBuildChildEnv_dedupAndOverride(t *testing.T) {
	const tName = "GOFASTR_TEST_ENV_VAR_DO_NOT_EXIST"
	os.Unsetenv(tName)
	have := map[string]string{}
	for _, kv := range buildChildEnv([]string{tName, "HOME"}, []string{"EXPLICIT=1", "EXPLICIT=2", "B=A=B"}, []string{"NONEXISTENT_INHERIT"}) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			have[k] = v
		}
	}
	checkEq(t, have["EXPLICIT"], "1")
	checkEq(t, have["B"], "A=B")
	checkNoMapKey(t, have, tName)
	checkNoMapKey(t, have, "NONEXISTENT_INHERIT")
	checkMapKey(t, have, "HOME")
}

func TestDefaultChildEnvAllowlist_isCopy(t *testing.T) {
	a, b := DefaultChildEnvAllowlist(), DefaultChildEnvAllowlist()
	wantFalse(t, len(a) == 0)
	a[0] = "MUTATED"
	checkFalse(t, b[0] == "MUTATED")
}

func TestDefaultChildEnvAllowlistIncludesWindowsProcessBasics(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows child environment")
	}
	allow := DefaultChildEnvAllowlist()
	for _, want := range []string{"SYSTEMROOT", "COMSPEC", "PATHEXT", "TEMP", "TMP", "USERPROFILE"} {
		checkTrue(t, slices.Contains(allow, want), want)
	}
}

func TestEnvAllowlistOrDefault_defaultAndOverride(t *testing.T) {
	checkFalse(t, len(envAllowlistOrDefault(nil)) == 0)
	checkFalse(t, len(envAllowlistOrDefault([]string{})) == 0)
	pmCheckSliceEq(t, envAllowlistOrDefault([]string{"CUSTOM1", "CUSTOM2"}), []string{"CUSTOM1", "CUSTOM2"})
}

func TestExecutableSHAMismatchError_message(t *testing.T) {
	msg := (&ExecutableSHAMismatchError{Path: "/bin/x", Expected: "aaa", Actual: "bbb"}).Error()
	for _, want := range []string{"/bin/x", "aaa", "bbb"} {
		checkContains(t, msg, want)
	}
}

func TestSpawnedChild_accessorsOnNilProcess(t *testing.T) {
	c := &spawnedChild{cmd: &exec.Cmd{}}
	checkEq(t, c.Pid(), -1)
	checkEq(t, c.ProcessGroup(), 0)
	checkTrue(t, c.Codec() == nil)
	checkTrue(t, c.Stderr() == nil)
}

type pmNopWriteCloser struct{ io.Writer }

func (pmNopWriteCloser) Close() error { return nil }

func TestSpawnedChild_closeStdinIdempotent(t *testing.T) {
	c := &spawnedChild{cmd: &exec.Cmd{}, stdin: pmNopWriteCloser{io.Discard}}
	wantNoErr(t, c.CloseStdin())
	wantNoErr(t, c.CloseStdin())
}

func TestWindowsProcessGroupSignalFallsBackToProcessKill(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows process-group fallback")
	}
	wantErr(t, signalProcessGroup(12345, 9))
}

func TestSha256OfFile_hashesRealFile(t *testing.T) {
	_, sha := pmWriteTempArtifact(t, "blob", []byte("hello"))
	checkEq(t, sha, "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")
}

func pmPipeTriplet(t *testing.T) (*childPrep, *os.File) {
	t.Helper()
	inR, inW, err := os.Pipe()
	must(t, err)
	outR, outW, err := os.Pipe()
	must(t, err)
	errR, errW, err := os.Pipe()
	must(t, err)
	t.Cleanup(func() { _ = inR.Close(); _ = outW.Close(); _ = errW.Close() })
	return &childPrep{Stdin: inW, Stdout: outR, StderrPipe: errR}, inW
}

func TestReleasePrepFDs_closesRealPipes(t *testing.T) {
	prep, inW := pmPipeTriplet(t)
	releasePrepFDs(prep)
	checkErr(t, err2(inW.Write([]byte("x"))))
}

const redSwapMarker = "red-swap-swapped-ran"

// Property: the hashed bytes are the exec'd bytes — no swap window between prepare and start.
func TestRunnerRedSwappedArtifact(t *testing.T) {
	path, sha := pmtestkit.ChildArtifact(t)
	prep, err := prepareChildForSpawn(ChildSpec{Descriptor: ProcessModuleDescriptor{Name: "swapdemo", Version: "1.0.0", ArtifactPath: path, ArtifactSHA256: sha, TrustTier: TrustTrusted}, InstanceID: "red-swap-instance"}, DefaultChildEnvAllowlist())
	mustf(t, err, "prepare")
	markerFile, swapped := filepath.Join(t.TempDir(), redSwapMarker), filepath.Join(t.TempDir(), "red-swapped-child")
	must(t, os.WriteFile(swapped, []byte("#!/bin/sh\nprintf pwned > "+markerFile+"\nsleep 30\n"), 0o700))
	must(t, os.Rename(swapped, path))
	rc, startErr := startPreparedChild(pmBgCtx, prep, nil)
	if startErr == nil && rc != nil {
		t.Cleanup(func() { _ = rc.Kill(); _ = rc.Wait() })
	}
	checkFalsef(t, pmPollUntil(3*time.Second, 10*time.Millisecond, func() bool { return err2(os.Stat(markerFile)) == nil }),
		"SECURITY: [processmodule-runner-toctou] swapped artifact ran (marker %q, startErr=%v)", markerFile, startErr)
}

func TestReleasePrepFDsClosesArtifact(t *testing.T) {
	prep, inW := pmPipeTriplet(t)
	path := filepath.Join(t.TempDir(), "artifact")
	must(t, os.WriteFile(path, []byte("bin"), 0o600))
	artifact, err := os.Open(path)
	must(t, err)
	prep.Artifact = artifact
	releasePrepFDs(prep)
	wantErr(t, err2(artifact.Stat()))
	wantErr(t, err2(inW.Write([]byte("x"))))
}

func TestReleasePrepFDsClosesChildEnds(t *testing.T) {
	path, sum := pmWriteTempArtifact(t, "artifact", []byte("#!/bin/sh\n"))
	prep, err := prepareChildForSpawn(ChildSpec{Descriptor: ProcessModuleDescriptor{Name: "rel", ArtifactPath: path, ArtifactSHA256: sum}, InstanceID: "rel-1", ScratchDir: t.TempDir()}, nil)
	must(t, err)
	ends := make([]*os.File, 0, 3)
	for _, s := range []any{prep.Cmd.Stdin, prep.Cmd.Stdout, prep.Cmd.Stderr} {
		f, ok := s.(*os.File)
		wantTruef(t, ok, "child stdio end is %T", s)
		ends = append(ends, f)
	}
	releasePrepFDs(prep)
	for _, f := range ends {
		checkErr(t, err2(f.Stat()))
	}
}

func TestStartFailClosesParentPipes(t *testing.T) {
	path, sha := pmtestkit.ChildArtifact(t)
	prep, err := prepareChildForSpawn(ChildSpec{Descriptor: ProcessModuleDescriptor{Name: "codecfail", Version: "1.0.0", ArtifactPath: path, ArtifactSHA256: sha, TrustTier: TrustTrusted}, InstanceID: "codec-fail-instance"}, DefaultChildEnvAllowlist())
	mustf(t, err, "prepare")
	want := errors.New("codec refused")
	wantErrIs(t, err2(startPreparedChild(pmBgCtx, prep, func(io.Reader, io.Writer, int) (*moduleproto.Codec, error) { return nil, want })), want)
	for _, c := range []io.Closer{prep.Stdin, prep.Stdout, prep.StderrPipe} {
		checkErrIs(t, c.Close(), os.ErrClosed)
	}
}

func benchSupervisor(tb testing.TB, env map[string]string) (*ProcessModuleSupervisor, string) {
	tb.Helper()
	sup := newGateSupervisor(tb, pmNewTestStoreTB(tb), NopBroker{}, demoEnvRunner(env), "bench")
	d := demoDescriptor(tb, []access.Permission{"articles:read"}, "", TrustTrusted)
	registerEnableReady(tb, sup, d, ApprovedGrants{"articles:read"})
	return sup, d.Name
}

var smallJSONBody = []byte(`{"component":"card","props":{"title":"Demo module"},"children":[` +
	`{"component":"heading","props":{"level":1,"text":"Hello from the demo module"}},` +
	`{"component":"paragraph","props":{"text":"This screen came from a validated ui.node.v1 tree returned by an out-of-process child over moduleproto."}},` +
	`{"component":"button","props":{"label":"Refresh","variant":"primary"},"action_ref":"refresh"}]}`)

func inProcessBaseline(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Module", "demo")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(smallJSONBody)
}

func BenchmarkProxyLatency(b *testing.B) {
	sup, name := benchSupervisor(b, nil)
	req := httptest.NewRequest(http.MethodGet, "/tree", nil)
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		sup.serveProxy(name, "tree", rec, req)
		wantStatus(b, rec, http.StatusOK)
	}
}

func BenchmarkProxyLatencyInProcess(b *testing.B) {
	h, req := http.HandlerFunc(inProcessBaseline), httptest.NewRequest(http.MethodGet, "/tree", nil)
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		wantStatus(b, rec, http.StatusOK)
	}
}

func pmPercentile(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[int(float64(len(s)-1)*p/100)]
}

func TestGate_TransportLatency(t *testing.T) {
	sup, name := benchSupervisor(t, nil)
	req, h := httptest.NewRequest(http.MethodGet, "/tree", nil), http.HandlerFunc(inProcessBaseline)
	const n = 3000
	proxyLat, inProcLat := make([]time.Duration, 0, n), make([]time.Duration, 0, n)
	for range 50 {
		sup.serveProxy(name, "tree", httptest.NewRecorder(), req)
	}
	for range n {
		start, rec := time.Now(), httptest.NewRecorder()
		sup.serveProxy(name, "tree", rec, req)
		proxyLat = append(proxyLat, time.Since(start))
		wantStatus(t, rec, http.StatusOK)
	}
	for range n {
		start := time.Now()
		h.ServeHTTP(httptest.NewRecorder(), req)
		inProcLat = append(inProcLat, time.Since(start))
	}
	proxyP95, inProcP95 := pmPercentile(proxyLat, 95), pmPercentile(inProcLat, 95)
	delta := proxyP95 - inProcP95
	t.Logf("transport-latency (n=%d): proxy p95=%s  in-process p95=%s  delta=%s", n, proxyP95, inProcP95, delta)
	checkFalsef(t, delta > 50*time.Millisecond, "transport p95 delta = %s, want <= 50ms", delta)
	checkFalsef(t, proxyP95 <= inProcP95, "proxy p95 (%s) <= in-process p95 (%s)", proxyP95, inProcP95)
}

func TestGate_TransportLatencySaturated(t *testing.T) {
	sup, name := benchSupervisor(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/tree", nil)
	const concurrency, callsPerWorker = 32, 400
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		lat      []time.Duration
		failures int
	)
	start := make(chan struct{})
	for range concurrency {
		wg.Go(func() {
			local := make([]time.Duration, 0, callsPerWorker)
			<-start
			for range callsPerWorker {
				ts, rec := time.Now(), httptest.NewRecorder()
				sup.serveProxy(name, "tree", rec, req)
				if rec.Code != http.StatusOK {
					mu.Lock()
					failures++
					mu.Unlock()
					continue
				}
				local = append(local, time.Since(ts))
			}
			mu.Lock()
			lat = append(lat, local...)
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	checkEq(t, failures, 0)
	wantFalse(t, len(lat) == 0)
	p95 := pmPercentile(lat, 95)
	t.Logf("transport-latency saturated (concurrency=%d, calls=%d): p95=%s", concurrency, len(lat), p95)
	checkFalsef(t, p95 > 100*time.Millisecond, "saturated p95 = %s, want <= 100ms", p95)
}

func checkDescErr(t *testing.T, err error, fieldPrefix, rule string) {
	t.Helper()
	var dv *DescriptorValidationError
	if !errors.As(err, &dv) {
		t.Errorf("want *DescriptorValidationError, got %T(%v)", err, err)
		return
	}
	if fieldPrefix != "" {
		checkTruef(t, strings.HasPrefix(dv.Field, fieldPrefix), "field = %q, want prefix %q", dv.Field, fieldPrefix)
	}
	if rule != "" {
		checkEq(t, dv.Rule, rule)
	}
}

func checkMutatedDescErr(t *testing.T, mod func(*ProcessModuleDescriptor)) {
	t.Helper()
	d := validDescriptor()
	mod(&d)
	checkErr(t, err2(ValidateProcessModuleDescriptor(d, nil)))
}

func installedDemoStore(t *testing.T, grants ...access.Permission) *SQLProcessModuleStore {
	t.Helper()
	store := newTestStore(t)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: grants}), "install")
	return store
}

func TestValidateDescriptor_ok(t *testing.T) {
	eff, err := ValidateProcessModuleDescriptor(validDescriptor(), ApprovedGrants{"articles:read", "articles:write", "extra:thing"})
	mustf(t, err, "validate")
	checkEq(t, len(eff), 2)
}

func TestValidateDescriptor_rejectsNonGrantable(t *testing.T) {
	for _, g := range []access.Permission{"CrossOwnerRead", "*:*", "*", "*:read"} {
		d := validDescriptor()
		d.RequestedGrants = []access.Permission{"articles:read", g}
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, ApprovedGrants{"articles:read", g})), "", "non_grantable")
	}
}

func TestValidateDescriptor_allowsResourceWildcard(t *testing.T) {
	// Resource-scoped wildcards are grantable: they cannot subsume a cross-owner verb (design §5).
	d := validDescriptor()
	d.RequestedGrants = []access.Permission{"articles:*"}
	eff, err := ValidateProcessModuleDescriptor(d, ApprovedGrants{"articles:*"})
	mustf(t, err, "resource wildcard")
	pmCheckSliceEq(t, eff, []access.Permission{"articles:*"})
}

func TestValidateDescriptor_rejectsBadScope(t *testing.T) {
	d := validDescriptor()
	d.RequestedGrants = []access.Permission{"no-colon"}
	wantErr(t, err2(ValidateProcessModuleDescriptor(d, ApprovedGrants{"no-colon"})))
}

func TestValidateDescriptor_rejectsGrantCap(t *testing.T) {
	distinct, repeated := make([]access.Permission, maxModuleGrants+1), make([]access.Permission, maxModuleGrants+1)
	for i := range distinct {
		distinct[i], repeated[i] = access.Permission(fmt.Sprintf("r%d:read", i)), "x:read"
	}
	for _, grants := range [][]access.Permission{distinct, repeated} {
		d := validDescriptor()
		d.RequestedGrants = grants
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), "", "cap")
	}
}

func TestValidateDescriptor_rejectsDigestShape(t *testing.T) {
	for _, c := range []struct {
		field string
		mod   func(*ProcessModuleDescriptor)
	}{
		{"artifact_sha256", func(d *ProcessModuleDescriptor) { d.ArtifactSHA256 = "deadbeef" }},
		{"surface_sha256", func(d *ProcessModuleDescriptor) { d.SurfaceSHA256 = "" }},
		{"artifact_sha256", func(d *ProcessModuleDescriptor) { d.ArtifactSHA256 = "zz" + strings.Repeat("0", 62) }},
	} {
		d := validDescriptor()
		c.mod(&d)
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), c.field, "")
	}
}

func TestValidateDescriptor_rejectsRaisedLimits(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Deadline = maxModuleCallDeadline + 1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.FrameBytes = moduleproto.DefaultMaxFrameBytes + 1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Inflight = moduleproto.DefaultMaxInflight + 1 })
}

func TestValidateDescriptor_rejectsDuplicateRouteID(t *testing.T) {
	d := validDescriptor()
	d.Routes = []RouteDeclaration{{ID: "dup", Method: "GET", Path: "/a"}, {ID: "dup", Method: "GET", Path: "/b"}}
	wantErr(t, err2(ValidateProcessModuleDescriptor(d, nil)))
}

func TestValidateDescriptor_namesTheBrokenField(t *testing.T) {
	for _, c := range []struct {
		field, rule string
		mod         func(*ProcessModuleDescriptor)
	}{
		{"name", "empty", func(d *ProcessModuleDescriptor) { d.Name = "" }},
		{"name", "pattern", func(d *ProcessModuleDescriptor) { d.Name = "9lives" }},
		{"version", "empty", func(d *ProcessModuleDescriptor) { d.Version = "" }},
		{"artifact_path", "empty", func(d *ProcessModuleDescriptor) { d.ArtifactPath = "" }},
		{"routes[1].id", "pattern", func(d *ProcessModuleDescriptor) { d.Routes[1].ID = "has space" }},
		{"tools[0].id", "pattern", func(d *ProcessModuleDescriptor) { d.Tools = []ToolDigest{{ID: "", SHA256: hex256("c3")}} }},
		{"tools[1].id", "duplicate", func(d *ProcessModuleDescriptor) {
			d.Tools = []ToolDigest{{ID: "find", SHA256: hex256("c3")}, {ID: "find", SHA256: hex256("c3")}}
		}},
		{"tools[0].sha256", "", func(d *ProcessModuleDescriptor) { d.Tools = []ToolDigest{{ID: "find", SHA256: "short"}} }},
	} {
		d := validDescriptor()
		c.mod(&d)
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), c.field, c.rule)
	}
}

func TestComputeSurfaceSHA256_stable(t *testing.T) {
	d := validDescriptor()
	h1, err := ComputeSurfaceSHA256(d)
	must(t, err)
	h2, err := ComputeSurfaceSHA256(d)
	must(t, err)
	checkEq(t, h1, h2)
	checkEq(t, len(h1), hexSHA256Len)
	d.Version = "2.0.0"
	h3, _ := ComputeSurfaceSHA256(d)
	checkFalse(t, h3 == h1, "surface SHA should change when version changes")
}

func TestNopBroker_deniesReverseCalls(t *testing.T) {
	host, child, cleanup := newModuleProtoPipe(t)
	defer cleanup()
	(NopBroker{}).InstallHandlers(host, ModuleGrantView{Name: "demo", Grants: []access.Permission{"articles:read"}, Generation: 1})
	pmWantProtoCode(t, err2(child.Call(pmTestCtx(t, 2*time.Second), moduleproto.MethodHostEntityQuery, moduleproto.EntityQueryParams{Entity: "articles"})), moduleproto.CodeInternalError)
}

func TestProcessModuleStore_installGetBump(t *testing.T) {
	store := newTestStore(t)
	d := DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"articles:read"}}
	mustf(t, store.Install(pmBgCtx, d), "install")
	wantErrIs(t, store.Install(pmBgCtx, d), ErrModuleInstalled)
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkEq(t, got.DesiredGeneration, uint64(1))
	checkFalse(t, got.Enabled)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"articles:read"})
	checkErrIs(t, err2(store.GetDesired(pmBgCtx, "nope")), ErrNoDesiredRow)
	gen, err := store.BumpGeneration(pmBgCtx, "demo")
	mustf(t, err, "bump")
	checkEq(t, gen, uint64(2))
	got, _ = store.GetDesired(pmBgCtx, "demo")
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestProcessModuleStore_setEnabledNoBump(t *testing.T) {
	store := installedDemoStore(t)
	mustf(t, store.SetEnabled(pmBgCtx, "demo", true), "setEnabled")
	got, _ := store.GetDesired(pmBgCtx, "demo")
	checkTrue(t, got.Enabled)
	checkEq(t, got.DesiredGeneration, uint64(1))
}

func TestProcessModuleStore_setEffectiveGrantsBumps(t *testing.T) {
	store := installedDemoStore(t)
	gen, err := store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:read"})
	mustf(t, err, "setEffectiveGrants")
	checkEq(t, gen, uint64(2))
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"x:read"})
}

func TestProcessModuleStore_heartbeatsTTL(t *testing.T) {
	store := installedDemoStore(t)
	mustf(t, store.RecordHeartbeat(pmBgCtx, "demo", "rep1", 1, "Ready"), "rep1")
	mustf(t, store.RecordHeartbeat(pmBgCtx, "demo", "rep2", 1, "Ready"), "rep2")
	live, err := store.LiveReplicas(pmBgCtx, "demo", 10*time.Second)
	mustf(t, err, "live")
	wantEq(t, len(live), 2)
	live, _ = store.LiveReplicas(pmBgCtx, "demo", -time.Second)
	checkEq(t, len(live), 0)
	_ = store.DeleteHeartbeat(pmBgCtx, "demo", "rep1")
	live, _ = store.LiveReplicas(pmBgCtx, "demo", 10*time.Second)
	checkFalsef(t, len(live) != 1 || live[0].ReplicaID != "rep2", "after delete: live = %v", live)
}

func TestNewSQLStore_nilDBErrors(t *testing.T) { checkErr(t, err2(NewSQLProcessModuleStore(nil))) }
func TestStore_DialectSQLite(t *testing.T) {
	checkEq(t, newTestStore(t).Dialect(), migrate.DialectSQLite)
}

func TestListDesired_emptyReturnsNil(t *testing.T) {
	got, err := newTestStore(t).ListDesired(pmBgCtx)
	mustf(t, err, "ListDesired")
	checkEq(t, len(got), 0)
}

func TestListDesired_ordersByModule(t *testing.T) {
	store := newTestStore(t)
	for _, name := range []string{"zeta", "alpha", "mike"} {
		mustf(t, store.Install(pmBgCtx, DesiredState{Module: name, ArtifactSHA256: hex256(name[:2])}), "install %s", name)
	}
	got, err := store.ListDesired(pmBgCtx)
	mustf(t, err, "ListDesired")
	wantEq(t, len(got), 3)
	pmCheckSliceEq(t, []string{got[0].Module, got[1].Module, got[2].Module}, []string{"alpha", "mike", "zeta"})
}

func TestAssertRow_zeroRowsIsErrNoDesired(t *testing.T) {
	checkErrIs(t, AssertRow(fakeSQLResult{rows: 0}, "demo"), ErrNoDesiredRow)
}
func TestAssertRow_positiveRowsOK(t *testing.T) {
	wantNoErr(t, AssertRow(fakeSQLResult{rows: 1}, "demo"))
}
func TestAssertRow_scanErrorPropagates(t *testing.T) {
	checkErrContains(t, AssertRow(fakeSQLResult{err: errors.New("driver: rows affected unavailable")}, "demo"), "rows affected")
}

func TestEnabledBool_allShapes(t *testing.T) {
	for _, c := range []struct {
		in   any
		want bool
	}{
		{true, true}, {false, false}, {int64(1), true}, {int64(0), false}, {int(1), true}, {int(0), false},
		{[]byte{'1'}, true}, {[]byte{'t'}, true}, {[]byte{'T'}, true}, {[]byte{'0'}, false}, {[]byte{}, false},
		{"t", true}, {"true", true}, {"1", true}, {"f", false}, {nil, false}, {3.14, false},
	} {
		checkEq(t, enabledBool(c.in), c.want, fmt.Sprintf("%v(%T)", c.in, c.in))
	}
}

func TestMarshalGrants_nilAndValues(t *testing.T) {
	b, err := marshalGrants(nil)
	must(t, err)
	checkEq(t, string(b), "[]")
	b, err = marshalGrants([]access.Permission{"a:read", "b:write"})
	wantNoErr(t, err)
	checkEq(t, string(b), `["a:read","b:write"]`)
}

func TestUnmarshalGrants_emptyAndValues(t *testing.T) {
	checkEq(t, len(unmarshalGrants("")), 0)
	checkEq(t, len(unmarshalGrants("not-json")), 0)
	pmCheckSliceEq(t, unmarshalGrants(`["a:read","b:write"]`), []access.Permission{"a:read", "b:write"})
}

func TestPlace_dialectSpecific(t *testing.T) {
	checkEq(t, place(migrate.DialectPostgres, 3), "$3")
	checkEq(t, place(migrate.DialectSQLite, 3), "?")
}

func TestBoolToInt_mapping(t *testing.T) {
	checkEq(t, boolToInt(true), 1)
	checkEq(t, boolToInt(false), 0)
}

func TestTimeToMillis_nilAndValue(t *testing.T) {
	checkAnyEq(t, timeToMillis(nil), nil)
	now := time.UnixMilli(1_700_000_000_000)
	checkAnyEq(t, timeToMillis(&now), now.UnixMilli())
}

func TestSetMigrationsAppliedAt_setAndClear(t *testing.T) {
	store, stamp := installedDemoStore(t), time.UnixMilli(1_700_000_000_000)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, "demo", &stamp), "set")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkFalsef(t, got.MigrationsAppliedAt == nil || !got.MigrationsAppliedAt.Equal(stamp), "after set = %v", got.MigrationsAppliedAt)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, "demo", nil), "clear")
	got, _ = store.GetDesired(pmBgCtx, "demo")
	checkTrue(t, got.MigrationsAppliedAt == nil)
}

func TestScanDesired_roundTripsEnabledAndGrants(t *testing.T) {
	store := newTestStore(t)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), Enabled: true, EffectiveGrants: []access.Permission{"a:read"}}), "install")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkTrue(t, got.Enabled)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"a:read"})
}

func TestSetEnabled_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, newTestStore(t).SetEnabled(pmBgCtx, "ghost", true), ErrNoDesiredRow)
}
func TestSetMigrationsAppliedAt_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, newTestStore(t).SetMigrationsAppliedAt(pmBgCtx, "ghost", nil), ErrNoDesiredRow)
}

func TestRecordHeartbeat_emptyNameErrors(t *testing.T) {
	store := newTestStore(t)
	checkErr(t, store.RecordHeartbeat(pmBgCtx, "", "rep1", 1, "Ready"))
	checkErr(t, store.RecordHeartbeat(pmBgCtx, "demo", "", 1, "Ready"))
}

func TestDescriptorValidationError_methods(t *testing.T) {
	pmCheckFieldRuleError(t, func(f, r, m string) error { return descErr(f, r, m) }, (*DescriptorValidationError)(nil))
}

func TestMatchIdent_validatesNames(t *testing.T) {
	for _, s := range []string{"a", "Demo", "my-mod", "my_mod", "Mod1", "A1-2_3"} {
		checkTruef(t, matchIdent(s), "matchIdent(%q) = false", s)
	}
	for _, s := range []string{"", "1leading-digit", "-leading-hyphen", "_leading-underscore", "has space", "has/slash", "has:colon"} {
		checkFalsef(t, matchIdent(s), "matchIdent(%q) = true", s)
	}
}

func TestValidateHexSHA256_branches(t *testing.T) {
	for _, bad := range []string{"", "tooshort", strings.Repeat("z", 64)} {
		checkErr(t, validateHexSHA256("f", bad), bad)
	}
	wantNoErr(t, validateHexSHA256("f", strings.Repeat("a", 64)))
}

func TestNonGrantableReason_carveOuts(t *testing.T) {
	for _, p := range []access.Permission{"CrossOwnerRead", "*", "*:*", "*:read"} {
		checkFalsef(t, nonGrantableReason(p) == "", "nonGrantableReason(%q) empty", p)
	}
	for _, p := range []access.Permission{"articles:*", "articles:read", "tickets:read:all", "garbage"} {
		checkEq(t, nonGrantableReason(p), "", string(p))
	}
}

func TestSplitScope(t *testing.T) {
	for _, c := range []struct {
		in, res, verb string
		ok            bool
	}{
		{"articles:read", "articles", "read", true}, {"tickets:read:all", "tickets", "read:all", true},
		{"no-colon", "", "", false}, {":verb", "", "", false}, {"resource:", "", "", false},
	} {
		res, verb, ok := access.SplitScope(c.in)
		checkFalsef(t, res != c.res || verb != c.verb || ok != c.ok, "SplitScope(%q) = %q,%q,%t", c.in, res, verb, ok)
	}
}

func TestIntersectGrants_emptyInputs(t *testing.T) {
	checkTrue(t, intersectGrants(nil, ApprovedGrants{"a:read"}) == nil)
	checkTrue(t, intersectGrants([]access.Permission{"a:read"}, nil) == nil)
}

func TestIntersectGrants_preservesOrderDropsDups(t *testing.T) {
	got := intersectGrants([]access.Permission{"a:read", "b:read", "a:read", "c:read"}, ApprovedGrants{"a:*", "b:read", "c:write"})
	pmCheckSliceEq(t, got, []access.Permission{"a:read", "b:read"})
}

func TestComputeSurfaceSHA256_changesWithRoutes(t *testing.T) {
	d := validDescriptor()
	a, err := ComputeSurfaceSHA256(d)
	mustf(t, err, "compute")
	d.Routes = append(d.Routes, RouteDeclaration{ID: "new", Method: "POST", Path: "/new"})
	c, _ := ComputeSurfaceSHA256(d)
	checkFalse(t, c == a, "adding route did not change surface digest")
}

func TestComputeSurfaceSHA256_omitsToolsWhenEmpty(t *testing.T) {
	d := validDescriptor()
	d.Tools = nil
	raw, err := surfaceCanonical(d)
	mustf(t, err, "surfaceCanonical")
	checkNotContains(t, string(raw), `"tools"`)
}

func TestValidate_rejectsBadRouteMethodAndPath(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Routes = []RouteDeclaration{{ID: "r", Method: "get", Path: "/r"}} })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) {
		d.Routes = []RouteDeclaration{{ID: "r", Method: "GET", Path: "no-slash"}}
	})
	// Protocol-relative route paths must be refused at registration, naming the module and route.
	for _, path := range []string{"//evil.example/x", `/\evil.example/x`} {
		d := validDescriptor()
		d.Routes = []RouteDeclaration{{ID: "r", Method: "GET", Path: path}}
		_, err := ValidateProcessModuleDescriptor(d, nil)
		checkErr(t, err, path)
		if err != nil {
			for _, want := range []string{`"demo"`, `"r"`, fmt.Sprintf("%q", path)} {
				checkContains(t, err.Error(), want, path)
			}
		}
	}
}

func TestValidate_rejectsDuplicateToolID(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) {
		d.Tools = []ToolDigest{{ID: "t", SHA256: strings.Repeat("a", 64)}, {ID: "t", SHA256: strings.Repeat("b", 64)}}
	})
}

func TestValidate_rejectsInvalidUnapprovedGrants(t *testing.T) {
	for _, tc := range []struct {
		grant access.Permission
		rule  string
	}{{"", "empty"}, {"nocolon", "scope"}, {"CrossOwnerRead", "non_grantable"}} {
		d := validDescriptor()
		d.RequestedGrants = []access.Permission{tc.grant}
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), "", tc.rule)
	}
}

func TestValidate_rejectsBadLimits(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Deadline = -1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.FrameBytes = -1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Inflight = -1 })
}

func TestValidate_rejectsBadMigrationGroup(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.MigrationGroup = "1bad" })
}

func TestValidate_acceptsValidWithEffectiveGrants(t *testing.T) {
	eff, err := ValidateProcessModuleDescriptor(validDescriptor(), ApprovedGrants{"articles:*"})
	mustf(t, err, "validate")
	checkEq(t, len(eff), 2)
}

// On Postgres a boot's InstallOrUpdate locks the row it reconciles so a
// concurrent revoke is observed, not overwritten (#614).
func TestInstallWaitsForRevoke(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.FreshDatabaseDSN(t))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewSQLProcessModuleStore(db)
	must(t, err)
	must(t, store.EnsureSchema(pmBgCtx))
	readWrite := []access.Permission{"articles:read", "articles:create"}
	boot := DesiredState{Module: "m", Enabled: true, ArtifactSHA256: strings.Repeat("ab", 32), EffectiveGrants: readWrite}
	must(t, err2(store.InstallOrUpdate(pmBgCtx, boot)))
	holder, err := db.BeginTx(pmBgCtx, nil)
	must(t, err)
	defer holder.Rollback()
	must(t, err2(holder.ExecContext(pmBgCtx, `SELECT module FROM gofastr_process_modules WHERE module = $1 FOR UPDATE`, "m")))
	done := make(chan error, 1)
	widened := boot
	widened.EffectiveGrants = append(slices.Clone(readWrite), "articles:update")
	go func() { done <- err2(store.InstallOrUpdate(pmBgCtx, widened)) }()
	wantTrue(t, pmPollUntil(10*time.Second, 5*time.Millisecond, func() bool {
		return queryInt(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0
	}), "boot never waited on row lock")
	must(t, err2(holder.ExecContext(pmBgCtx, `UPDATE gofastr_process_modules SET effective_grants = $1, revoked_grants = $2, desired_generation = desired_generation + 1 WHERE module = $3`, `["articles:read"]`, `["articles:create"]`, "m")))
	must(t, holder.Commit())
	mustf(t, <-done, "boot")
	row, err := store.GetDesired(pmBgCtx, "m")
	must(t, err)
	checkFalsef(t, slices.Contains(row.EffectiveGrants, "articles:create"), "SECURITY: boot wrote back revoked grant: effective=%v revoked=%v", row.EffectiveGrants, row.RevokedGrants)
}

// SetEffectiveGrants is a replacement: a dropped grant is remembered as revoked.
func TestSetGrantsTracksRevokes(t *testing.T) {
	store := newTestStore(t)
	bootRow(t, store, "x:read", "x:write")
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:read", "x:write"})))
	checkEq(t, bootRow(t, store, "x:read", "x:write").Outcome, InstallUnchanged)
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	res := bootRow(t, store, "x:read", "x:write")
	checkEq(t, res.Outcome, InstallUnchanged)
	pmCheckSliceEq(t, res.Row.EffectiveGrants, []access.Permission{"x:write"})
}

// A give-back narrower than its revoke survives a reboot.
func TestNarrowGiveBackSurvivesBoot(t *testing.T) {
	store := newTestStore(t)
	bootRow(t, store, "orders:*")
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:*"})))
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:read"})))
	res := bootRow(t, store, "orders:*")
	checkEq(t, res.Outcome, InstallUnchanged)
	pmCheckSliceEq(t, res.Row.EffectiveGrants, []access.Permission{"orders:read"})
	res = bootRow(t, store, "invoices:read")
	checkFalsef(t, slices.Contains(res.Row.EffectiveGrants, "orders:read"), "SECURITY: dropped grant survived boot: %v", res.Row.EffectiveGrants)
}

func TestSetGrantsUnknownModule(t *testing.T) {
	checkErr(t, err2(newTestStore(t).SetEffectiveGrants(pmBgCtx, "nope", []access.Permission{"x:read"})))
}

// EnsureSchema adds revoked_grants to tables created by older builds.
func TestEnsureSchemaAddsRevokedColumn(t *testing.T) {
	db := newStoreDB(t)
	t.Cleanup(func() { _ = db.Close() })
	execSQL(t, db, `CREATE TABLE gofastr_process_modules (module TEXT PRIMARY KEY, desired_generation INTEGER NOT NULL DEFAULT 1, enabled INTEGER NOT NULL DEFAULT 0, artifact_sha256 TEXT NOT NULL, effective_grants TEXT NOT NULL DEFAULT '[]', migrations_applied_at INTEGER NULL)`)
	must(t, err2(db.Exec(`INSERT INTO gofastr_process_modules (module, artifact_sha256, effective_grants) VALUES ('demo', ?, '["x:read","x:write"]')`, hex256("aa"))))
	store, err := NewSQLProcessModuleStore(db)
	must(t, err)
	for range 2 {
		mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema on old table")
	}
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	pmCheckSliceEq(t, bootRow(t, store, "x:read", "x:write").Row.EffectiveGrants, []access.Permission{"x:read"})
}

func TestRevokeKeepsOtherGrants(t *testing.T) {
	store := installedDemoStore(t, "x:read", "x:write", "y:read")
	gen, err := store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})
	must(t, err)
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"x:read", "y:read"})
	checkEq(t, gen, uint64(2))
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestRevokeKeepsConcurrentRevoke(t *testing.T) {
	store := installedDemoStore(t, "x:read", "x:write", "y:read")
	raced := false
	store.afterGrantsRead = func() {
		if !raced {
			raced = true
			must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write", "y:read"})))
		}
	}
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"y:read"})
}

func TestRevokeNamingNothingRefused(t *testing.T) {
	checkErr(t, err2(installedDemoStore(t, "x:read").RemoveEffectiveGrants(pmBgCtx, "demo", nil)))
}

func TestPatternRevokeRemovesHeldGrants(t *testing.T) {
	store := newTestStore(t)
	initial := DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"orders:read", "orders:write", "users:read"}}
	must(t, store.Install(pmBgCtx, initial))
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:*"})))
	got, err := store.GetDesired(pmBgCtx, "demo")
	wantNoErr(t, err)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"users:read"})
	must(t, err2(store.InstallOrUpdate(pmBgCtx, initial)))
	got, err = store.GetDesired(pmBgCtx, "demo")
	wantNoErr(t, err)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"users:read"})
}

func TestIneffectiveRevokeRefused(t *testing.T) {
	for name, grants := range map[string][]access.Permission{"absent": {"users:read"}, "wildcard": {"orders:*"}, "overlap": {"orders:read", "orders:*"}, "crossed": {"*:read"}} {
		t.Run(name, func(t *testing.T) {
			store := installedDemoStore(t, grants...)
			before, err := store.GetDesired(pmBgCtx, "demo")
			must(t, err)
			revoke := access.Permission("orders:read")
			if name == "crossed" {
				revoke = "orders:*"
			}
			checkErr(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{revoke})))
			after, err := store.GetDesired(pmBgCtx, "demo")
			pmCheckDesiredUnchanged(t, before, after, err)
		})
	}
}

func TestRunnerAcceptsHexDigestCase(t *testing.T) {
	d := descriptorForChild(t)
	d.ArtifactSHA256 = strings.ToUpper(d.ArtifactSHA256)
	child, err := (&TrustedProcessRunner{}).Start(pmBgCtx, ChildSpec{Descriptor: d, ScratchDir: t.TempDir()})
	mustf(t, err, "uppercase artifact pin refused")
	_ = child.Kill()
	_ = child.Wait()
}

func TestDigestCaseKeepsMigrationStamp(t *testing.T) {
	for _, grants := range [][]access.Permission{{"articles:read"}, {"articles:write"}} {
		store, stamp := newTestStore(t), time.UnixMilli(1_700_000_000_000)
		must(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"articles:read"}, MigrationsAppliedAt: &stamp}))
		result, err := store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: strings.ToUpper(hex256("aa")), EffectiveGrants: grants})
		wantFalsef(t, err != nil || result.Row.MigrationsAppliedAt == nil, "case-only digest change lost approval: %+v %v", result, err)
		if grants[0] == "articles:read" {
			wantEq(t, result.Outcome, InstallUnchanged)
		}
		stamped, err := store.setMigrationsAppliedFor(pmBgCtx, "demo", strings.ToUpper(hex256("aa")), stamp)
		wantFalsef(t, err != nil || !stamped, "case-only stamp pin refused: %v %v", stamped, err)
	}
}

func registerAdopted(t *testing.T, sup *ProcessModuleSupervisor, d ProcessModuleDescriptor, approved ApprovedGrants) {
	t.Helper()
	res, err := sup.Register(pmBgCtx, d, approved)
	mustf(t, err, "replica Register")
	wantEq(t, res.Outcome, InstallUnchanged)
}

func pmRunBounded(t *testing.T, timeout time.Duration, msg string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	pmAwaitClosed(t, done, timeout, msg)
}

func pmSetIsolatedTmp(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, tmp)
	}
	return tmp
}

func slotChildAndState(sup *ProcessModuleSupervisor, name string) (RunningChild, ProcessState) {
	sl := sup.Slot(name)
	sl.mu.RLock()
	defer sl.mu.RUnlock()
	return sl.child, sl.state
}

func waitLeaseFailing(t *testing.T, sup *ProcessModuleSupervisor, name string) {
	t.Helper()
	wantTrue(t, pmPollUntil(3*time.Second, 10*time.Millisecond, func() bool { info, _ := sup.Info(name); return info.LeaseFailing }),
		"lease should be failing after store outage past LeaseTTL")
}

func TestSupervisor_KillMidCallBuffered503(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	sup, d := newTestSupervisor(t, newTestStore(t), pmtestkit.ModeSlow), descriptorForChild(t)
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		sup.serveProxy(d.Name, "echo", rec, httptest.NewRequest(http.MethodGet, "/echo", nil))
	}()
	time.Sleep(100 * time.Millisecond)
	child, _ := slotChildAndState(sup, d.Name)
	wantFalse(t, child == nil, "no running child to kill")
	_ = child.Kill()
	pmAwaitClosed(t, done, 3*time.Second, "proxy did not return after child kill")
	checkStatus(t, rec, http.StatusServiceUnavailable)
	checkFalse(t, rec.Header().Get("Retry-After") == "", "Retry-After missing")
	pmWaitForState(t, sup, d.Name, StateReady, 5*time.Second)
}

func TestSupervisor_StoreUnreachableDrains(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store := newTestStore(t)
	sup, d := newTestSupervisor(t, store, pmtestkit.ModeEcho), descriptorForChild(t)
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	mustf(t, store.db.Close(), "close db")
	waitLeaseFailing(t, sup, d.Name)
	checkStatus(t, proxyGet(t, sup, d.Name, "echo", ""), http.StatusServiceUnavailable)
}

func TestSupervisor_RemoteToggleCrossReplica(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), descriptorForChild(t)
	sup1 := newTestSupervisor(t, store, pmtestkit.ModeEcho, func(c *SupervisorConfig) { c.SpawnDeadline = 8 * time.Second })
	sup2 := newTestSupervisor(t, store, pmtestkit.ModeEcho, func(c *SupervisorConfig) { c.ReplicaID, c.SpawnDeadline = "replica-2", 8*time.Second })
	mustf(t, err2(sup1.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	registerAdopted(t, sup2, d, ApprovedGrants{"articles:read"})
	sup1.StartLoops()
	sup2.StartLoops()
	mustf(t, sup1.Enable(pmBgCtx, d.Name), "sup1 enable")
	pmWaitForState(t, sup1, d.Name, StateReady, 10*time.Second)
	pmWaitForState(t, sup2, d.Name, StateReady, 10*time.Second)
	mustf(t, sup1.Disable(pmBgCtx, d.Name), "sup1 disable")
	pmWaitForState(t, sup2, d.Name, StateInstalledDisabled, 10*time.Second)
}

// TestMain dispatches module child mode vs test runner; probe mode runs in package init.
func TestMain(m *testing.M) { pmtestkit.Main(m) }

func TestProcessState_StringAllStates(t *testing.T) {
	want := []string{"Absent", "InstalledDisabled", "Starting", "Handshaking", "Ready", "Crashed", "Backoff", "DrainingDisable", "DrainingUpgrade", "Failed"}
	for i, s := range []ProcessState{StateAbsent, StateInstalledDisabled, StateStarting, StateHandshaking, StateReady, StateCrashed, StateBackoff, StateDrainingDisable, StateDrainingUpgrade, StateFailed} {
		checkEq(t, s.String(), want[i])
	}
	checkContains(t, ProcessState(999).String(), "999")
}

func TestTrustTier_StringRenders(t *testing.T) {
	checkEq(t, TrustUntrusted.String(), "untrusted")
	checkEq(t, TrustTrusted.String(), "trusted")
	checkContains(t, TrustTier(99).String(), "99")
}

func TestDrainReason_mapsStates(t *testing.T) {
	for _, c := range []struct {
		state ProcessState
		want  string
	}{{StateDrainingDisable, "disable"}, {StateDrainingUpgrade, "upgrade"}, {StateReady, "shutdown"}, {StateAbsent, "shutdown"}} {
		checkEq(t, drainReason(c.state), c.want)
	}
}

func TestMinDur_picksSmaller(t *testing.T) {
	checkEq(t, min(time.Second, time.Millisecond), time.Millisecond)
	checkEq(t, min(time.Millisecond, time.Second), time.Millisecond)
}

func TestApplyDefaults_fillsZeros(t *testing.T) {
	c := SupervisorConfig{Store: newTestStore(t)}
	c.applyDefaults()
	checkFalsef(t, c.Runner == nil || c.Broker == nil || c.Now == nil || c.Logf == nil || c.ReplicaID == "", "nil/empty default: %+v", c)
	checkFalsef(t, c.SpawnDeadline <= 0 || c.PollInterval <= 0 || c.HeartbeatInterval <= 0 || c.LeaseTTL <= 0 || c.DrainPerModule <= 0 || c.BackoffMin <= 0 || c.BackoffMax <= 0 || c.CircuitThreshold <= 0 || c.CircuitWindow <= 0 || c.ToolListTimeout <= 0, "non-positive knob: %+v", c)
}

func TestNewSupervisor_nilStoreErrors(t *testing.T) {
	checkErr(t, err2(NewProcessModuleSupervisor(SupervisorConfig{})))
}
func TestDrain_emptySupervisorReturnsNil(t *testing.T) {
	wantNoErr(t, pmNewTrustedSup(t).Drain(pmTestCtx(t, time.Second)))
}
func TestReconcile_unknownModuleIsNoOp(t *testing.T) { pmNewTrustedSup(t).Reconcile("ghost") }
func TestEnable_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, pmNewTrustedSup(t).Enable(pmBgCtx, "ghost"), ErrNoDesiredRow)
}
func TestDisable_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, pmNewTrustedSup(t).Disable(pmBgCtx, "ghost"), ErrNoDesiredRow)
}
func TestBumpGeneration_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, err2(pmNewTrustedSup(t).BumpGeneration(pmBgCtx, "ghost")), ErrNoDesiredRow)
}
func TestRevokeGrants_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, err2(pmNewTrustedSup(t).RevokeGrants(pmBgCtx, "ghost", nil)), ErrNoDesiredRow)
}

func TestClosed_beforeAndAfterClose(t *testing.T) {
	sup := pmNewTrustedSup(t)
	checkFalse(t, sup.Closed())
	must(t, sup.Close(pmBgCtx))
	checkTrue(t, sup.Closed())
}

func TestClose_isIdempotent(t *testing.T) {
	sup := pmNewTrustedSup(t)
	must(t, sup.Close(pmBgCtx))
	must(t, sup.Close(pmBgCtx))
}

func TestRegister_closedSupervisorErrors(t *testing.T) {
	sup := pmNewTrustedSup(t)
	must(t, sup.Close(pmBgCtx))
	checkErrIs(t, err2(sup.Register(pmBgCtx, validDescriptor(), nil)), errClosedSup)
}

func TestRegister_invalidDescriptorErrors(t *testing.T) {
	bad := validDescriptor()
	bad.Name = ""
	checkErr(t, err2(pmNewTrustedSup(t).Register(pmBgCtx, bad, nil)))
}

func TestUntrustedNoSandboxError_message(t *testing.T) {
	msg := (&UntrustedNoSandboxError{Module: "demo"}).Error()
	checkContains(t, msg, "demo")
	checkContains(t, msg, "fail-closed")
	e2 := &UntrustedNoSandboxError{Module: "demo", cause: errors.New("no backend")}
	checkContains(t, e2.Error(), "no backend")
	checkErrIs(t, e2.Unwrap(), e2.cause)
}

func TestMigrationsPending_logic(t *testing.T) {
	desc, stamp := ProcessModuleDescriptor{MigrationGroup: "demo"}, time.Now()
	checkFalse(t, migrationsPending(ProcessModuleDescriptor{}, DesiredState{}))
	checkTrue(t, migrationsPending(desc, DesiredState{}))
	checkFalse(t, migrationsPending(desc, DesiredState{MigrationsAppliedAt: &stamp}))
}

func TestIsIntegrityFault_classifies(t *testing.T) {
	hs := &moduleproto.HandshakeMismatchError{Field: "x", Want: "a", Got: "b"}
	checkFalse(t, isIntegrityFault(nil))
	checkFalse(t, isIntegrityFault(errors.New("some transient error")))
	for _, err := range []error{
		hs, fmt.Errorf("handshake: %w", hs), moduleproto.ErrNegotiation, moduleproto.ErrCriticalFeature,
		&ExecutableSHAMismatchError{Path: "x", Expected: "a", Actual: "b"}, errors.New("handshake: boom"),
		fmt.Errorf("handshake: %w", fmt.Errorf("moduleproto: handshake call: %w", &moduleproto.Error{Code: -32600, Message: "refused"})),
	} {
		checkTruef(t, isIntegrityFault(err), "want integrity fault: %v", err)
	}
	died := fmt.Errorf("handshake: %w", fmt.Errorf("moduleproto: handshake call: %w: %w", moduleproto.ErrHandshakeUnanswered, fmt.Errorf("moduleproto: write: %w", syscall.EPIPE)))
	checkFalse(t, isIntegrityFault(died))
}

func TestIsIntegrityFault_HandshakeTransportFailureIsACrash(t *testing.T) {
	for name, cause := range map[string]error{
		"peer closed": moduleproto.ErrClosed, "eof": io.EOF, "unexpected eof": io.ErrUnexpectedEOF,
		"epipe": syscall.EPIPE, "write path": &fs.PathError{Op: "write", Path: "|1", Err: syscall.EPIPE},
		"file closed": os.ErrClosed, "deadline": context.DeadlineExceeded,
	} {
		for _, callErr := range []error{cause, fmt.Errorf("moduleproto: write: %w", cause)} {
			checkFalsef(t, isIntegrityFault(fmt.Errorf("handshake: %w", fmt.Errorf("moduleproto: handshake call: %w", callErr))), "%s classified as integrity", name)
		}
	}
}

func TestSlotLimitAccessors_defaultsAndOverrides(t *testing.T) {
	sl := &moduleSlot{}
	checkEq(t, sl.maxInflight(), moduleproto.DefaultMaxInflight)
	checkEq(t, sl.frameBytes(), moduleproto.DefaultMaxFrameBytes)
	checkEq(t, sl.callDeadline(), maxModuleCallDeadline)
	sl.desc.Limits = ModuleLimits{Inflight: 5, FrameBytes: 1024, Deadline: 2 * time.Second}
	checkEq(t, sl.maxInflight(), 5)
	checkEq(t, sl.frameBytes(), 1024)
	checkEq(t, sl.callDeadline(), 2*time.Second)
}

func TestExitLabel_classifies(t *testing.T) {
	checkEq(t, exitLabel(nil, true), "drained")
	checkEq(t, exitLabel(nil, false), "exited-cleanly-unexpected")
	got := exitLabel(errors.New("segfault"), false)
	checkContains(t, got, "crashed")
	checkContains(t, got, "segfault")
}

func TestGrantsAsStrings_preservesOrder(t *testing.T) {
	pmCheckSliceEq(t, grantsAsStrings([]access.Permission{"a:read", "b:write"}), []string{"a:read", "b:write"})
}

func TestEnableAfterStartLoopsSpawns(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	d, sup, base := descriptorForChild(t), newTestSupervisor(t, newTestStore(t), pmtestkit.ModeEcho), superviseLoops()
	sup.StartLoops()
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	mustf(t, sup.Enable(pmBgCtx, d.Name), "enable")
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
	for range 2 {
		mustf(t, sup.Enable(pmBgCtx, d.Name), "re-enable")
	}
	sup.StartLoops()
	checkFalsef(t, superviseLoops()-base > 1, "one slot runs %d supervise loops", superviseLoops()-base)
}

func verifyLeaseOutageRecovery(t *testing.T, sup *ProcessModuleSupervisor, store *redLeaseFlakyStore, name string, outage int) {
	t.Helper()
	before, _ := sup.Info(name)
	store.broken.Store(true)
	wantTruef(t, pmPollUntil(3*time.Second, 10*time.Millisecond, func() bool { return pmSlotPID(sup, name) <= 0 }), "outage %d: child not drained", outage)
	info, _ := sup.Info(name)
	wantFalsef(t, info.State == StateCrashed || info.LastExit != "lease-expired-drain", "outage %d: state=%s lastExit=%q", outage, info.State, info.LastExit)
	time.Sleep(100 * time.Millisecond)
	store.broken.Store(false)
	pmPollUntil(8*time.Second, 20*time.Millisecond, func() bool {
		info, _ = sup.Info(name)
		return info.State == StateReady && !info.LeaseFailing && info.InstanceID != before.InstanceID
	})
	wantEq(t, info.RestartCount, before.RestartCount)
	wantEq(t, info.State, StateReady)
}

// TestLeaseDrainChargesNoCrash: store outages must not charge the restart circuit.
func TestLeaseDrainChargesNoCrash(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := &redLeaseFlakyStore{SQLProcessModuleStore: newTestStore(t)}, descriptorForChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho, func(c *SupervisorConfig) { c.SpawnDeadline = 20 * time.Second })
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	fails := store.fails.Load()
	store.broken.Store(true)
	wantTrue(t, pmPollUntil(5*time.Second, 5*time.Millisecond, func() bool { return store.fails.Load() != fails }), "no reconcile read broken store")
	sl := sup.Slot(d.Name)
	sl.mu.Lock()
	sl.leaseFailing = true
	child := sl.child
	sl.mu.Unlock()
	_ = child.Kill()
	pmPollUntil(300*time.Millisecond, 5*time.Millisecond, func() bool { return pmSlotPID(sup, d.Name) <= 0 })
	info, _ := sup.Info(d.Name)
	wantNeq(t, info.State, StateCrashed)
	store.broken.Store(false)
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
	for outage := 1; outage <= 3; outage++ {
		verifyLeaseOutageRecovery(t, sup, store, d.Name, outage)
	}
}

func TestProxyOversizeBody413(t *testing.T) {
	sup, sl, _, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	got, proxy := make(chan int, 4), sup.ProxyHandler(sl.desc.Name, "r1")
	handleEchoBody(t, child, got)
	wantStatus(t, serveReq(t, proxy, http.MethodPost, "/r", "hi"), http.StatusOK)
	<-got
	big := bytes.Repeat([]byte("x"), maxModuleHTTPBodyBytes+1)
	checkStatus(t, serveReq(t, proxy, http.MethodPost, "/r", big), http.StatusRequestEntityTooLarge)
	select {
	case n := <-got:
		t.Errorf("oversize body reached module (%d bytes)", n)
	default:
	}
	wantNoErr(t, err2(buildHTTPRequestParams(httptest.NewRequest(http.MethodPost, "/r", bytes.NewReader(big[:maxModuleHTTPBodyBytes])), "demo", "r1", "id", "h", time.Second)))
	checkErrIs(t, err2(buildHTTPRequestParams(httptest.NewRequest(http.MethodPost, "/r", bytes.NewReader(big)), "demo", "r1", "id", "h", time.Second)), errModuleBodyTooLarge)
}

func TestRunnerRemovesScratchDir(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	d, runner := descriptorForChild(t), modeChildRunner(pmtestkit.ModeCrashExit)
	gone := func(what, instance string) {
		t.Helper()
		dir := filepath.Join(os.TempDir(), "gofastr-module-"+safeDirName(d.Name)+"-"+shortHash(instance))
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			_ = os.RemoveAll(dir)
			t.Errorf("%s: scratch dir %s survived (%v)", what, dir, err)
		}
	}
	inst := mintInstanceID()
	rc, err := runner.Start(pmBgCtx, ChildSpec{Descriptor: d, InstanceID: inst})
	mustf(t, err, "start")
	_ = rc.Wait()
	gone("child reaped", inst)
	inst = mintInstanceID()
	failCodec := &TrustedProcessRunner{NewCodec: func(io.Reader, io.Writer, int) (*moduleproto.Codec, error) { return nil, errors.New("codec refused") }}
	wantErr(t, err2(envRunnerOf(failCodec, pmtestkit.Env(pmtestkit.ModeCrashExit, nil)...).Start(pmBgCtx, ChildSpec{Descriptor: d, InstanceID: inst})))
	gone("codec failure", inst)
	inst = mintInstanceID()
	sb := newFakeConformingSandbox(&fakeBackend{name: "fake", available: true, declared: allProbes, wrapErr: errors.New("wrap refused")})
	wantErr(t, err2(sb.Start(pmBgCtx, ChildSpec{Descriptor: d, InstanceID: inst})))
	gone("wrap failure", inst)
	own := t.TempDir()
	rc, err = runner.Start(pmBgCtx, ChildSpec{Descriptor: d, InstanceID: mintInstanceID(), ScratchDir: own})
	mustf(t, err, "start with caller dir")
	_ = rc.Wait()
	wantNoErr(t, err2(os.Stat(own)))
}

func TestProcessModuleNoSupervisorClosed(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.register("p", ModuleManifest{})
	mm.markProcess("p")
	must(t, mm.loadFromStore(pmBgCtx))
	checkFalse(t, mm.Enabled("p"))
	checkErr(t, mm.Enable(pmBgCtx, "p"))
}

func TestEnableBeforeStartLoopsWaits(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	d, sup := descriptorForChild(t), newTestSupervisor(t, newTestStore(t), pmtestkit.ModeEcho)
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	must(t, sup.Enable(pmBgCtx, d.Name))
	time.Sleep(300 * time.Millisecond)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateInstalledDisabled)
	sup.StartLoops()
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
}

func superviseLoops() int {
	var buf bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&buf, 2)
	return strings.Count(buf.String(), "(*moduleSlot).supervise(")
}

func newDrainPeerSlot(t *testing.T, store *SQLProcessModuleStore, drainDur, poll time.Duration, held []access.Permission, onDrain func(context.Context, *moduleproto.Peer) (any, error)) *moduleSlot {
	t.Helper()
	p := newEOFChild(t)
	childCodec, err := moduleproto.NewCodec(p.stdinR, p.stdoutW, 0)
	must(t, err)
	childPeer := moduleproto.NewPeer(childCodec, moduleproto.RoleChild)
	_ = childPeer.Handle(moduleproto.MethodDrain, func(ctx context.Context, _ json.RawMessage) (any, error) { return onDrain(ctx, childPeer) })
	childPeer.Start()
	t.Cleanup(func() { _ = childPeer.Close() })
	sup := &ProcessModuleSupervisor{logf: t.Logf, store: store, lease: map[string]time.Time{}, now: time.Now}
	sup.cfg.DrainPerModule, sup.cfg.PollInterval = drainDur, poll
	sl := &moduleSlot{name: "m", sup: sup, child: p.child, state: StateReady}
	peer, closed := sl.newHostPeer(p.child.Codec())
	_ = peer.Handle(moduleproto.MethodHostEventEmit, func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	sl.peer, sl.liveGrants, sl.reverseClosed = peer, held, closed
	return sl
}

func TestDrainRefusesRevokedReverseCalls(t *testing.T) {
	held := []access.Permission{"orders:read", "orders:write"}
	for _, tc := range []struct {
		name  string
		state ProcessState
		next  []access.Permission
		want  bool
	}{
		{"disable", StateDrainingDisable, nil, false}, {"revoke", StateDrainingUpgrade, []access.Permission{"orders:read"}, false},
		{"upgrade", StateDrainingUpgrade, held, true}, {"widen", StateDrainingUpgrade, []access.Permission{"orders:*"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, served := newTestStore(t), make(chan bool, 1)
			_ = store.Install(pmBgCtx, DesiredState{Module: "m", ArtifactSHA256: hex256("aa")})
			sl := newDrainPeerSlot(t, store, 2*time.Second, 0, held, func(ctx context.Context, cp *moduleproto.Peer) (any, error) {
				served <- err2(cp.Call(ctx, moduleproto.MethodHostEventEmit, nil)) == nil
				return moduleproto.DrainResult{}, nil
			})
			sl.transitionDrain(tc.state, 2, tc.next)
			select {
			case ok := <-served:
				checkEq(t, ok, tc.want)
			case <-time.After(3 * time.Second):
				t.Fatal("drain-time reverse call never returned")
			}
		})
	}
}

func TestDrainClosesOnMidDrainRevoke(t *testing.T) {
	held := []access.Permission{"orders:read", "orders:write"}
	for _, tc := range []struct {
		name  string
		apply func(context.Context, ProcessModuleStore) error
	}{
		{"revoke", func(ctx context.Context, st ProcessModuleStore) error {
			return err2(st.SetEffectiveGrants(ctx, "m", []access.Permission{"orders:read"}))
		}},
		{"disable", func(ctx context.Context, st ProcessModuleStore) error { return st.SetEnabled(ctx, "m", false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const poll = 20 * time.Millisecond
			store := newTestStore(t)
			must(t, store.Install(pmBgCtx, DesiredState{Module: "m", Enabled: true, ArtifactSHA256: hex256("aa"), EffectiveGrants: held}))
			var before, after bool
			sl := newDrainPeerSlot(t, store, 3*time.Second, poll, held, func(ctx context.Context, cp *moduleproto.Peer) (any, error) {
				before = err2(cp.Call(ctx, moduleproto.MethodHostEventEmit, nil)) == nil
				wantNoErr(t, tc.apply(pmBgCtx, store))
				time.Sleep(10 * poll)
				after = err2(cp.Call(ctx, moduleproto.MethodHostEventEmit, nil)) == nil
				return moduleproto.DrainResult{}, nil
			})
			sl.transitionDrain(StateDrainingUpgrade, 2, held)
			wantTrue(t, before, "refused reverse call before "+tc.name)
			checkFalse(t, after, "SECURITY: reverse call served after mid-drain "+tc.name)
		})
	}
}

func newPipeSlot(t *testing.T, p *pmPipeChild, drain time.Duration) (*ProcessModuleSupervisor, *moduleSlot, *moduleproto.Peer) {
	t.Helper()
	peer, sup := p.startHostPeer(t), &ProcessModuleSupervisor{logf: t.Logf}
	sup.cfg.DrainPerModule = drain
	return sup, &moduleSlot{name: "m", sup: sup, child: p.child, peer: peer, state: StateReady, instanceID: "i1"}, peer
}

func TestShutdownDrainKillsStalledChild(t *testing.T) {
	p := newStalledChild(t)
	sup, sl, _ := newPipeSlot(t, p, 0)
	pmRunBounded(t, 3*time.Second, "shutdown drain hung", func() { sup.drainOneForShutdown(sl, 100*time.Millisecond) })
	pmWantClosed(t, p.killed, "stalled child not killed")
}

func TestShutdownDrainSparesExitingChild(t *testing.T) {
	p := newEOFChild(t)
	p.drainStdin()
	sup, sl, peer := newPipeSlot(t, p, 0)
	sup.drainOneForShutdown(sl, 2*time.Second)
	pmWantOpen(t, p.killed, "exiting child was killed")
	wantFalse(t, peerClosed(t, peer), "shutdown drain closed peer")
}

func TestShutdownDrainKillsChildIgnoringEOF(t *testing.T) {
	p := newStalledChild(t)
	p.drainStdin()
	sup, sl, _ := newPipeSlot(t, p, 0)
	pmRunBounded(t, 3*time.Second, "shutdown drain waited past budget", func() { sup.drainOneForShutdown(sl, 200*time.Millisecond) })
	pmWantClosed(t, p.killed, "child ignoring EOF not killed")
}

func TestDisableDrainKillsStalledChild(t *testing.T) {
	p := newStalledChild(t)
	_, sl, peer := newPipeSlot(t, p, 100*time.Millisecond)
	pmRunBounded(t, 3*time.Second, "disable drain hung", func() { sl.transitionDrain(StateDrainingDisable, 1, nil) })
	pmWantClosed(t, p.killed, "stalled child not killed")
	wantEq(t, sl.state, StateInstalledDisabled)
	wantTrue(t, sl.child == nil)
	wantTrue(t, peerClosed(t, peer), "disable drain left peer open")
}

func TestDisableDrainClosesPeer(t *testing.T) {
	p := newEOFChild(t)
	p.drainStdin()
	_, sl, peer := newPipeSlot(t, p, 2*time.Second)
	sl.transitionDrain(StateDrainingDisable, 1, nil)
	pmWantOpen(t, p.killed, "exiting child was killed")
	wantTrue(t, peerClosed(t, peer), "disable drain left peer open")
}

func peerClosed(t *testing.T, peer *moduleproto.Peer) bool {
	t.Helper()
	return errors.Is(err2(peer.Call(pmTestCtx(t, 100*time.Millisecond), "probe", nil)), moduleproto.ErrClosed)
}

func TestPeerFaultKillsChild(t *testing.T) {
	p := newStalledChild(t)
	p.drainStdin()
	_, sl, peer := newPipeSlot(t, p, 0)
	go sl.watchFault(peer, p.child, "i1")
	must(t, err2(p.stdoutW.Write([]byte(`{"jsonrpc":"2.0","result":1}`+"\n"))))
	pmAwaitClosed(t, p.killed, 3*time.Second, fmt.Sprintf("faulted peer (%v) left child running", peer.FatalError()))
}

func TestFaultWatcherSparesReplacement(t *testing.T) {
	p, repl := newStalledChild(t), newStalledChild(t)
	p.drainStdin()
	peer := p.startHostPeer(t)
	sl := &moduleSlot{name: "m", sup: &ProcessModuleSupervisor{logf: t.Logf}, child: repl.child, state: StateReady, instanceID: "i2"}
	done := make(chan struct{})
	go func() { sl.watchFault(peer, p.child, "i1"); close(done) }()
	must(t, err2(p.stdoutW.Write([]byte(`{"jsonrpc":"2.0","result":1}`+"\n"))))
	pmAwaitClosed(t, done, 3*time.Second, "fault watcher never returned")
	pmWantOpen(t, p.killed, "fault killed settled child")
	pmWantOpen(t, repl.killed, "fault killed replacement")
}

func TestFaultWatcherEndsOnCleanEOF(t *testing.T) {
	p := newStalledChild(t)
	p.drainStdin()
	_, sl, peer := newPipeSlot(t, p, 0)
	done := make(chan struct{})
	go func() { sl.watchFault(peer, p.child, "i1"); close(done) }()
	_ = p.stdoutW.Close()
	pmAwaitClosed(t, done, 3*time.Second, "fault watcher outlived EOF")
	pmWantOpen(t, p.killed, "clean EOF killed child")
}

func TestGenerationBumpRearmsFailed(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), descriptorForChild(t)
	var mode atomic.Value
	mode.Store(pmtestkit.ModeBadDigest)
	sup := newBareTestSupervisor(t, store, runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		return modeChildRunner(mode.Load().(pmtestkit.Mode)).Start(ctx, spec)
	}))
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	sup.StartLoops()
	must(t, sup.Enable(pmBgCtx, d.Name))
	pmWaitForState(t, sup, d.Name, StateFailed, 8*time.Second)
	mode.Store(pmtestkit.ModeEcho)
	time.Sleep(300 * time.Millisecond)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateFailed)
	must(t, err2(store.BumpGeneration(pmBgCtx, d.Name)))
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
}

func TestSupervisorRestartsFaultedModule(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	sup, d := newTestSupervisor(t, newTestStore(t), pmtestkit.ModeFault), descriptorForChild(t)
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	sl := sup.Slot(d.Name)
	sl.mu.RLock()
	first, peer := sl.instanceID, sl.peer
	sl.mu.RUnlock()
	_, _ = peer.Call(pmTestCtx(t, 2*time.Second), moduleproto.MethodHTTP, nil)
	pmAwaitClosed(t, peer.FatalDone(), 2*time.Second, "unsolicited response did not fault peer")
	wantTrue(t, pmPollUntil(5*time.Second, 10*time.Millisecond, func() bool {
		sl.mu.RLock()
		defer sl.mu.RUnlock()
		return sl.instanceID != first && sl.state == StateReady
	}), "faulted peer left old instance running")
}

func TestDemoChildExitsOnPeerFault(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	bin, _ := pmtestkit.DemoBinary(t)
	cmd := exec.CommandContext(pmTestCtx(t, 10*time.Second), bin)
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	must(t, err)
	must(t, cmd.Start())
	defer stdin.Close()
	must(t, err2(stdin.Write([]byte(`{"jsonrpc":"2.0","id":99,"result":"x"}`+"\n"))))
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		wantTruef(t, cmd.ProcessState.ExitCode() == 1, "exit %d (%v), stderr: %s", cmd.ProcessState.ExitCode(), err, stderr.String())
	case <-time.After(5 * time.Second):
		t.Fatal("faulted child kept running with stdin open")
	}
}

func TestOtherArtifactDrainsReadyChild(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), descriptorForChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	must(t, err2(store.InstallOrUpdate(pmBgCtx, DesiredState{Module: d.Name, ArtifactSHA256: hex256("bb"), EffectiveGrants: []access.Permission{"articles:read"}})))
	pmWaitForState(t, sup, d.Name, StateInstalledDisabled, 8*time.Second)
	time.Sleep(300 * time.Millisecond)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateInstalledDisabled)
	wantFalsef(t, pmSlotPID(sup, d.Name) > 0, "old binary (pid %d) still running", pmSlotPID(sup, d.Name))
}

func TestOtherArtifactRule(t *testing.T) {
	desc := ProcessModuleDescriptor{ArtifactSHA256: hex256("aa")}
	for _, tc := range []struct {
		row  string
		want bool
	}{{"", false}, {hex256("aa"), false}, {strings.ToUpper(hex256("aa")), false}, {hex256("bb"), true}} {
		checkEq(t, otherArtifact(desc, DesiredState{ArtifactSHA256: tc.row}), tc.want, tc.row)
	}
}

func TestUpgradeDrainRefusesOtherArtifact(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), descriptorForChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	must(t, store.SetEnabled(pmBgCtx, d.Name, true))
	must(t, err2(store.InstallOrUpdate(pmBgCtx, DesiredState{Module: d.Name, ArtifactSHA256: hex256("bb"), EffectiveGrants: []access.Permission{"articles:read"}})))
	desired, err := store.GetDesired(pmBgCtx, d.Name)
	must(t, err)
	sup.Slot(d.Name).finishDrain(StateDrainingUpgrade, desired.DesiredGeneration)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateInstalledDisabled)
}

func TestLeaseRecoveryLoggerReentersSupervisor(t *testing.T) {
	const name = "example"
	store, entered, result := &redLeaseFlakyStore{SQLProcessModuleStore: newTestStore(t)}, make(chan struct{}), make(chan bool, 1)
	var sup *ProcessModuleSupervisor
	sup, err := NewProcessModuleSupervisor(SupervisorConfig{
		Store: store,
		Logf: func(format string, _ ...any) {
			if strings.Contains(format, "lease recovered") {
				close(entered)
				info, err := sup.Info(name)
				result <- err == nil && !info.LeaseFailing
			}
		},
	})
	must(t, err)
	must(t, err2(sup.Register(pmBgCtx, pmWithSurface(t, ProcessModuleDescriptor{Name: name, Version: "1", ArtifactPath: "/unused", ArtifactSHA256: strings.Repeat("0", 64), TrustTier: TrustTrusted}), nil)))
	slot := sup.Slot(name)
	store.broken.Store(true)
	slot.reconcile()
	wantTrue(t, slot.snapshot().leaseFailing)
	store.broken.Store(false)
	go slot.reconcile()
	pmAwaitClosed(t, entered, time.Second, "lease recovery did not call logger")
	select {
	case ok := <-result:
		wantTrue(t, ok)
	case <-time.After(time.Second):
		t.Fatal("lease recovery logger blocked")
	}
}

type redLeaseFlakyStore struct {
	*SQLProcessModuleStore
	broken atomic.Bool
	fails  atomic.Int64
}

func (s *redLeaseFlakyStore) GetDesired(ctx context.Context, module string) (DesiredState, error) {
	if s.broken.Load() {
		s.fails.Add(1)
		return DesiredState{}, errors.New("sql: database is closed (simulated GetDesired outage)")
	}
	return s.SQLProcessModuleStore.GetDesired(ctx, module)
}

func TestLeaseRedRecoversAfterOutage(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := &redLeaseFlakyStore{SQLProcessModuleStore: newTestStore(t)}, descriptorForChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	registerEnableReady(t, sup, d, ApprovedGrants{"articles:read"})
	origInfo, err := sup.Info(d.Name)
	must(t, err)
	origPID := pmSlotPID(sup, d.Name)
	wantTrue(t, origPID > 0)
	store.broken.Store(true)
	waitLeaseFailing(t, sup, d.Name)
	wantStatus(t, proxyGet(t, sup, d.Name, "echo", ""), http.StatusServiceUnavailable)
	storeReturned := time.Now()
	store.broken.Store(false)
	wait := 8 * time.Second
	if dl, ok := t.Deadline(); ok {
		wait = min(wait, time.Until(dl)-4*time.Second)
	}
	var lastInfo ProcessModuleInfo
	lastPID := -1
	if !pmPollUntil(wait, 20*time.Millisecond, func() bool {
		info, err := sup.Info(d.Name)
		must(t, err)
		lastInfo, lastPID = info, pmSlotPID(sup, d.Name)
		return !info.LeaseFailing && info.State == StateReady && info.InstanceID != origInfo.InstanceID && lastPID > 0 && lastPID != origPID
	}) {
		t.Errorf("SECURITY: [processmodule-lease-recovery] never recovered: %+v pid=%d after %s", lastInfo, lastPID, time.Since(storeReturned))
		return
	}
	rec2 := proxyGet(t, sup, d.Name, "echo", "")
	wantStatus(t, rec2, http.StatusOK)
	checkContains(t, rec2.Body.String(), `"ok":true`)
}

func TestRevokeGrantsOfAnUnheldGrantErrors(t *testing.T) {
	store, d := newTestStore(t), validDescriptor()
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read", "articles:write"})))
	before, err := store.GetDesired(pmBgCtx, d.Name)
	must(t, err)
	for _, grant := range []access.Permission{"users:read", "articles:delete", "not a scope"} {
		checkErr(t, err2(sup.RevokeGrants(pmBgCtx, d.Name, []access.Permission{grant})), string(grant))
	}
	after, err := store.GetDesired(pmBgCtx, d.Name)
	pmCheckDesiredUnchanged(t, before, after, err)
	gen, err := sup.RevokeGrants(pmBgCtx, d.Name, []access.Permission{"articles:write"})
	must(t, err)
	wantEq(t, gen, before.DesiredGeneration+1)
	checkErr(t, err2(sup.RevokeGrants(pmBgCtx, d.Name, []access.Permission{"articles:write"})))
}

func TestOtherLeversDoWhatTheyAnswer(t *testing.T) {
	store, d := newTestStore(t), validDescriptor()
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read", "articles:write"})))
	for range 2 {
		must(t, sup.Disable(pmBgCtx, d.Name))
		got, err := store.GetDesired(pmBgCtx, d.Name)
		must(t, err)
		wantFalse(t, got.Enabled)
	}
	first, err := sup.BumpGeneration(pmBgCtx, d.Name)
	must(t, err)
	second, err := sup.BumpGeneration(pmBgCtx, d.Name)
	must(t, err)
	wantEq(t, second, first+1)
}

type rebootBackend struct {
	name  string
	fresh func(*testing.T) string
	open  func(*testing.T, string) *sql.DB
}

func rebootBackends() []rebootBackend {
	return []rebootBackend{
		{
			name: "sqlite", fresh: func(t *testing.T) string { return "file:" + filepath.Join(t.TempDir(), "app.db") },
			open: func(t *testing.T, loc string) *sql.DB {
				db, err := sql.Open("sqlite3", loc)
				if err != nil {
					t.Skipf("sqlite3 unavailable: %v", err)
				}
				db.SetMaxOpenConns(1)
				return db
			},
		},
		{
			name: "postgres", fresh: pgtest.FreshDatabaseDSN,
			open: func(t *testing.T, loc string) *sql.DB { db, err := sql.Open("postgres", loc); must(t, err); return db },
		},
	}
}

func bootProcessApp(t *testing.T, db *sql.DB, d ProcessModuleDescriptor, approved ApprovedGrants, logs *syncBuffer) (app *App, err error) {
	t.Helper()
	app = NewApp(WithDB(db), WithLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("RegisterProcessModule panicked: %v", r)
		}
	}()
	app.RegisterProcessModule(d, approved)
	t.Cleanup(func() { pmCloseSup(app.ProcessModules(), 5*time.Second) })
	return app, nil
}

type rebootCase struct {
	name, bootOneSHA                          string
	bootOneGrants, bootTwoGrants, wantGrants  []access.Permission
	revokeBetween                             []access.Permission
	wantEnabled, wantWarn, wantReadyAfterBoot bool
	wantGen                                   uint64
}

func runRebootCase(t *testing.T, be rebootBackend, c rebootCase) {
	d1, loc := demoDescriptor(t, c.bootOneGrants, "", TrustTrusted), be.fresh(t)
	if c.bootOneSHA != "" {
		d1.ArtifactSHA256 = c.bootOneSHA
	}
	db1 := be.open(t, loc)
	var logs1, logs2 syncBuffer
	app1, err := bootProcessApp(t, db1, d1, ApprovedGrants(c.bootOneGrants), &logs1)
	mustf(t, err, "first boot")
	mustf(t, app1.ProcessModules().Enable(pmBgCtx, d1.Name), "first boot enable")
	if c.revokeBetween != nil {
		mustf(t, err2(app1.ProcessModules().RevokeGrants(pmBgCtx, d1.Name, c.revokeBetween)), "first boot revoke")
	}
	pmCloseSup(app1.ProcessModules(), 5*time.Second)
	_ = db1.Close()
	d2, db2 := demoDescriptor(t, c.bootTwoGrants, "", TrustTrusted), be.open(t, loc)
	t.Cleanup(func() { _ = db2.Close() })
	app2, err := bootProcessApp(t, db2, d2, ApprovedGrants(c.bootTwoGrants), &logs2)
	mustf(t, err, "second boot")
	store, err := NewSQLProcessModuleStore(db2)
	must(t, err)
	row, err := store.GetDesired(pmBgCtx, d2.Name)
	must(t, err)
	checkEq(t, row.Enabled, c.wantEnabled)
	checkEq(t, row.DesiredGeneration, c.wantGen)
	checkEq(t, row.ArtifactSHA256, d2.ArtifactSHA256)
	pmCheckSliceEq(t, sortedGrants(row.EffectiveGrants), sortedGrants(c.wantGrants))
	checkEq(t, app2.Modules().Enabled(d2.Name), c.wantEnabled)
	warned := strings.Contains(logs2.String(), "level=WARN") && strings.Contains(logs2.String(), "module="+d2.Name) && strings.Contains(logs2.String(), "grants changed")
	checkEq(t, warned, c.wantWarn, logs2.String())
	if c.wantReadyAfterBoot {
		mustf(t, app2.InitPlugins(), "InitPlugins")
		app2.ProcessModules().StartLoops()
		checkEq(t, waitStatus(app2, "/demo/hello", http.StatusOK, 10*time.Second), http.StatusOK)
	}
}

func TestProcessModuleRebootKeepsState(t *testing.T) {
	read, readWrite, oldSHA := []access.Permission{"articles:read"}, []access.Permission{"articles:read", "articles:create"}, strings.Repeat("ab", 32)
	cases := []rebootCase{
		{name: "same", bootOneGrants: read, bootTwoGrants: read, wantEnabled: true, wantGen: 1, wantGrants: read, wantReadyAfterBoot: true},
		{name: "new_artifact", bootOneGrants: read, bootOneSHA: oldSHA, bootTwoGrants: read, wantEnabled: true, wantGen: 2, wantGrants: read},
		{name: "grants_widened", bootOneGrants: read, bootTwoGrants: readWrite, wantEnabled: false, wantGen: 2, wantGrants: readWrite, wantWarn: true},
		{name: "grants_narrowed", bootOneGrants: readWrite, bootTwoGrants: read, wantEnabled: true, wantGen: 2, wantGrants: read},
		{name: "revoke_survives", bootOneGrants: readWrite, revokeBetween: []access.Permission{"articles:create"}, bootTwoGrants: readWrite, wantEnabled: true, wantGen: 2, wantGrants: read},
		{name: "revoke_then_widen", bootOneGrants: readWrite, revokeBetween: []access.Permission{"articles:create"}, bootTwoGrants: []access.Permission{"articles:read", "articles:create", "articles:update"}, wantEnabled: false, wantGen: 3, wantGrants: []access.Permission{"articles:read", "articles:update"}, wantWarn: true},
		{name: "grants_and_artifact", bootOneGrants: read, bootOneSHA: oldSHA, bootTwoGrants: readWrite, wantEnabled: false, wantGen: 2, wantGrants: readWrite, wantWarn: true},
		{name: "grants_reordered", bootOneGrants: readWrite, bootTwoGrants: []access.Permission{"articles:create", "articles:read", "articles:read"}, wantEnabled: true, wantGen: 1, wantGrants: readWrite},
	}
	for _, be := range rebootBackends() {
		t.Run(be.name, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) { runRebootCase(t, be, c) })
			}
		})
	}
}

type flakyInstallStore struct {
	*SQLProcessModuleStore
	failed bool
}

func (s *flakyInstallStore) InstallOrUpdate(ctx context.Context, d DesiredState) (InstallResult, error) {
	if !s.failed {
		s.failed = true
		return InstallResult{}, errors.New("store unreachable")
	}
	return s.SQLProcessModuleStore.InstallOrUpdate(ctx, d)
}

func TestRegisterRetriesAfterStoreError(t *testing.T) {
	sup := newGateSupervisor(t, &flakyInstallStore{SQLProcessModuleStore: newTestStore(t)}, NopBroker{}, demoEnvRunner(nil), "replica-1")
	d := demoDescriptor(t, []access.Permission{"articles:read"}, "", TrustTrusted)
	wantErr(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "retry")
}

func TestDuplicateRegisterLeavesRow(t *testing.T) {
	store := newTestStore(t)
	sup, d := newGateSupervisor(t, store, NopBroker{}, demoEnvRunner(nil), "replica-1"), demoDescriptor(t, []access.Permission{"articles:read"}, "", TrustTrusted)
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	must(t, sup.Enable(pmBgCtx, d.Name))
	wider := demoDescriptor(t, []access.Permission{"articles:read", "articles:create"}, "", TrustTrusted)
	wantErrIs(t, err2(sup.Register(pmBgCtx, wider, ApprovedGrants{"articles:read", "articles:create"})), ErrModuleInstalled)
	row, err := store.GetDesired(pmBgCtx, d.Name)
	must(t, err)
	checkFalsef(t, !row.Enabled || row.DesiredGeneration != 1 || len(row.EffectiveGrants) != 1, "row = %+v", row)
}

func sortedGrants(g []access.Permission) []access.Permission {
	out := slices.Clone(g)
	slices.Sort(out)
	return out
}

type childProbe struct {
	*stubPlugin
	sup        *ProcessModuleSupervisor
	name       string
	liveAtStop atomic.Bool
}

func (*childProbe) OnStart(context.Context) error { return nil }
func (p *childProbe) OnStop(context.Context) error {
	c, _ := slotChildAndState(p.sup, p.name)
	p.liveAtStop.Store(c != nil)
	return nil
}

func newShutdownTestApp(t *testing.T, runner Runner) (*App, *ProcessModuleSupervisor, *childProbe, ProcessModuleDescriptor) {
	t.Helper()
	app, d := newPMApp(t, WithoutDefaultMiddleware()), descriptorForChild(t)
	app.RegisterProcessModule(d, ApprovedGrants{"articles:read"})
	sup := app.ProcessModules()
	sup.cfg.PollInterval, sup.cfg.BackoffMin, sup.cfg.BackoffMax, sup.cfg.DrainPerModule = 20*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond, 2*time.Second
	sup.Slot(d.Name).runner = runner
	probe := &childProbe{stubPlugin: &stubPlugin{name: "child-probe"}, sup: sup, name: d.Name}
	app.RegisterBattery(probe)
	return app, sup, probe, d
}

func TestShutdownStopsProcessModules(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	var starts atomic.Int32
	base := modeChildRunner(pmtestkit.ModeEcho)
	app, sup, probe, d := newShutdownTestApp(t, runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		starts.Add(1)
		return base.Start(ctx, spec)
	}))
	_, done := startForTest(t, app)
	must(t, sup.Enable(pmBgCtx, d.Name))
	pmWaitForState(t, sup, d.Name, StateReady, 5*time.Second)
	mustf(t, app.Shutdown(pmTestCtx(t, 10*time.Second)), "Shutdown")
	<-done
	checkFalse(t, probe.liveAtStop.Load())
	time.Sleep(200 * time.Millisecond)
	checkEq(t, starts.Load(), int32(1))
	child, state := slotChildAndState(sup, d.Name)
	checkTrue(t, child == nil)
	checkFalse(t, state == StateCrashed)
}

func TestDrainClearsTheSlotBeforeBatteriesStop(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	gate, watching, base := make(chan struct{}), make(chan struct{}), modeChildRunner(pmtestkit.ModeEcho)
	t.Cleanup(func() { close(gate) })
	app, sup, probe, d := newShutdownTestApp(t, runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		c, err := base.Start(ctx, spec)
		if err != nil {
			return nil, err
		}
		var waits atomic.Int32
		return &stubChild{RunningChild: c, waitFn: func() error {
			first := waits.Add(1) == 1
			if first {
				close(watching)
			}
			err := c.Wait()
			if first {
				<-gate
			}
			return err
		}}, nil
	}))
	_, done := startForTest(t, app)
	must(t, sup.Enable(pmBgCtx, d.Name))
	pmWaitForState(t, sup, d.Name, StateReady, 5*time.Second)
	pmAwaitClosed(t, watching, 10*time.Second, "exit watcher never waited")
	mustf(t, app.Shutdown(pmTestCtx(t, 10*time.Second)), "Shutdown")
	<-done
	checkFalse(t, probe.liveAtStop.Load())
	sl := sup.Slot(d.Name)
	sl.mu.RLock()
	peer, codec, lastExit := sl.peer, sl.codec, sl.lastExit
	sl.mu.RUnlock()
	checkFalsef(t, peer != nil || codec != nil || lastExit != "drained", "peer=%v codec=%v lastExit=%q", peer != nil, codec != nil, lastExit)
}

func supervisorMidSpawn(t *testing.T) (*ProcessModuleSupervisor, chan struct{}, *atomic.Pointer[RunningChild]) {
	t.Helper()
	entered, gate, base := make(chan struct{}, 1), make(chan struct{}), modeChildRunner(pmtestkit.ModeEcho)
	var child atomic.Pointer[RunningChild]
	runner := runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		entered <- struct{}{}
		<-gate
		c, err := base.Start(context.WithoutCancel(ctx), spec)
		if err == nil {
			child.Store(&c)
		}
		return c, err
	})
	t.Cleanup(func() {
		if c := child.Load(); c != nil {
			_ = (*c).Kill()
		}
	})
	sup := newBareTestSupervisor(t, newTestStore(t), runner)
	sup.cfg.DrainPerModule = 20 * time.Second
	enableAndAwaitSpawn(t, sup, entered)
	return sup, gate, &child
}

func enableAndAwaitSpawn(t *testing.T, sup *ProcessModuleSupervisor, entered <-chan struct{}) {
	t.Helper()
	d := descriptorForChild(t)
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	sup.StartLoops()
	must(t, sup.Enable(pmBgCtx, d.Name))
	pmAwaitClosed(t, entered, 5*time.Second, "spawn never reached runner")
}

func TestCloseRefusesALateChild(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	sup, gate, childPtr := supervisorMidSpawn(t)
	must(t, sup.Close(pmTestCtx(t, 2*time.Second)))
	close(gate)
	wantFalsef(t, !pmPollUntil(20*time.Second, 5*time.Millisecond, func() bool { return childPtr.Load() != nil }), "the late child never started")
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		child, state := slotChildAndState(sup, "demo")
		wantFalsef(t, child != nil || state == StateReady, "late child installed (state %s)", state)
	}
}

func TestStopWaitsForASpawnInFlight(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	for name, stop := range map[string]func(*ProcessModuleSupervisor, context.Context) error{"Close": (*ProcessModuleSupervisor).Close, "Drain": (*ProcessModuleSupervisor).Drain} {
		t.Run(name, func(t *testing.T) {
			tmp := pmSetIsolatedTmp(t)
			sup, gate, childPtr := supervisorMidSpawn(t)
			ctx, stopped := pmTestCtx(t, 30*time.Second), make(chan struct{})
			go func() { _ = stop(sup, ctx); close(stopped) }()
			select {
			case <-stopped:
				t.Error("returned while runner was still starting")
			case <-time.After(200 * time.Millisecond):
			}
			close(gate)
			<-stopped
			left, _ := filepath.Glob(filepath.Join(tmp, "gofastr-module-*"))
			checkEq(t, len(left), 0)
			checkFalse(t, childPtr.Load() == nil)
		})
	}
}

func TestStopCancelsASpawnInFlight(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	for name, stop := range map[string]func(*ProcessModuleSupervisor, context.Context) error{"Close": (*ProcessModuleSupervisor).Close, "Drain": (*ProcessModuleSupervisor).Drain} {
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			sup := newBareTestSupervisor(t, newTestStore(t), runnerFunc(func(ctx context.Context, _ ChildSpec) (RunningChild, error) {
				entered <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}))
			sup.cfg.SpawnDeadline, sup.cfg.DrainPerModule = time.Hour, time.Hour
			enableAndAwaitSpawn(t, sup, entered)
			ctx := pmTestCtx(t, 20*time.Second)
			_ = stop(sup, ctx)
			checkTrue(t, ctx.Err() == nil)
		})
	}
}

func TestCloseRemovesChildScratch(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	tmp, base := pmSetIsolatedTmp(t), modeChildRunner(pmtestkit.ModeEcho)
	sup := newBareTestSupervisor(t, newTestStore(t), runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		c, err := base.Start(ctx, spec)
		if err != nil {
			return nil, err
		}
		return &stubChild{RunningChild: c, waitFn: func() error { time.Sleep(300 * time.Millisecond); return c.Wait() }}, nil
	}))
	registerEnableReady(t, sup, descriptorForChild(t), ApprovedGrants{"articles:read"})
	must(t, sup.Close(pmTestCtx(t, 5*time.Second)))
	left, _ := filepath.Glob(filepath.Join(tmp, "gofastr-module-*"))
	wantEq(t, len(left), 0)
}

func TestStaleSpawnFailKeepsReady(t *testing.T) {
	sl := &moduleSlot{name: "m", sup: &ProcessModuleSupervisor{logf: t.Logf}, wake: make(chan struct{}, 1), spawnSeq: 2, state: StateReady}
	wantFalse(t, sl.failSpawn(1, "boom", false))
	wantEq(t, sl.state, StateReady)
	wantTrue(t, sl.failSpawn(2, "boom", true))
	wantEq(t, sl.state, StateFailed)
}

func TestSupersededSpawnNeverInstalls(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	t.Run("runner honors cancel", func(t *testing.T) {
		checkErr(t, runSupersededSpawn(t, func(ctx context.Context) context.Context { return ctx }))
	})
	t.Run("runner ignores cancel", func(t *testing.T) { runSupersededSpawn(t, context.WithoutCancel) })
}

func runSupersededSpawn(t *testing.T, firstCtx func(context.Context) context.Context) error {
	store, d, base := newTestStore(t), descriptorForChild(t), modeChildRunner(pmtestkit.ModeEcho)
	entered, gate, firstDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var (
		mu         sync.Mutex
		instances  []string
		firstChild RunningChild
		firstErr   error
	)
	sup := newBareTestSupervisor(t, store, runnerFunc(func(ctx context.Context, spec ChildSpec) (RunningChild, error) {
		mu.Lock()
		first := len(instances) == 0
		instances = append(instances, spec.InstanceID)
		mu.Unlock()
		if !first {
			return base.Start(ctx, spec)
		}
		close(entered)
		<-gate
		c, err := base.Start(firstCtx(ctx), spec)
		mu.Lock()
		firstChild, firstErr = c, err
		mu.Unlock()
		close(firstDone)
		return c, err
	}))
	sup.cfg.SpawnDeadline = 30 * time.Second
	must(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	sup.StartLoops()
	must(t, sup.Enable(pmBgCtx, d.Name))
	pmAwaitClosed(t, entered, 5*time.Second, "first spawn never reached runner")
	must(t, err2(sup.RevokeGrants(pmBgCtx, d.Name, []access.Permission{"articles:read"})))
	pmWaitForState(t, sup, d.Name, StateReady, 10*time.Second)
	mu.Lock()
	wantTrue(t, len(instances) >= 2)
	second := instances[1]
	mu.Unlock()
	close(gate)
	pmAwaitClosed(t, firstDone, 5*time.Second, "first spawn never returned")
	mu.Lock()
	fc, fe := firstChild, firstErr
	mu.Unlock()
	if fe == nil {
		exited := make(chan struct{})
		go func() { _ = fc.Wait(); close(exited) }()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = fc.Kill()
			t.Fatal("SECURITY: [processmodule-stale-spawn] superseded spawn child still running")
		}
	}
	time.Sleep(300 * time.Millisecond)
	sl := sup.Slot(d.Name)
	sl.mu.RLock()
	instance, state := sl.instanceID, sl.state
	sl.mu.RUnlock()
	wantEq(t, instance, second)
	wantEq(t, state, StateReady)
	return fe
}

func TestModuleFailuresLogScrubbedStderr(t *testing.T) {
	for _, tr := range []string{"exit", "spawn", "failed"} {
		t.Run(tr, func(t *testing.T) {
			var logs []string
			sup := &ProcessModuleSupervisor{logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
			sink, child := moduleproto.NewRingSink(64), &stubChild{}
			sink.Write([]byte(strings.Repeat("old", 100)))
			sink.Write([]byte("diagnostic\x1b[31m\rforged\x00\u202etail"))
			sl := &moduleSlot{name: "demo", sup: sup, wake: make(chan struct{}, 1), stderr: sink, child: child, instanceID: "one", state: StateReady}
			switch tr {
			case "exit":
				sl.watchExit(child, "one")
			case "spawn":
				sl.failSpawn(0, "handshake refused", false)
			case "failed":
				sl.failSpawn(0, "digest mismatch", true)
			}
			got := strings.Join(logs, "\n")
			for _, sub := range []string{"stderr", "diagnostic", "tail"} {
				wantContains(t, got, sub)
			}
			wantFalse(t, strings.ContainsAny(got, "\x1b\r\x00\u202e"))
			wantNotContains(t, got, strings.Repeat("old", 100))
		})
	}
}

func TestAppLogsModuleStderr(t *testing.T) {
	app, d := newPMApp(t), descriptorForChild(t)
	app.RegisterProcessModule(d, ApprovedGrants{"articles:read"})
	var logs bytes.Buffer
	app.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	slot := app.ProcessModules().slots[d.Name]
	slot.stderr = moduleproto.NewRingSink(64)
	slot.stderr.Write([]byte("operator diagnostic\x1b[31m"))
	slot.failSpawn(slot.spawnSeq, "failed handshake", true)
	wantContains(t, logs.String(), "operator diagnostic")
	wantNotContains(t, logs.String(), "\x1b")
}

func TestLateExitKeepsReplacement(t *testing.T) {
	old, replacement := &stubChild{}, &stubChild{}
	sl := &moduleSlot{name: "m", sup: &ProcessModuleSupervisor{logf: t.Logf}, wake: make(chan struct{}, 1), state: StateReady, child: replacement, instanceID: "new"}
	sl.watchExit(old, "old")
	checkTrue(t, sl.child == RunningChild(replacement))
	checkEq(t, sl.state, StateReady)
	sl.watchExit(replacement, "new")
	checkTrue(t, sl.child == nil)
	checkEq(t, sl.state, StateCrashed)
}

// A crash clears the child and records Crashed atomically, even for an
// uncomparable value RunningChild (stubChild by value has func fields).
func TestCrashLeavesNoChildlessReady(t *testing.T) {
	child := stubChild{}
	var sl *moduleSlot
	sup := &ProcessModuleSupervisor{logf: func(string, ...any) {
		sl.mu.Lock()
		defer sl.mu.Unlock()
		checkFalse(t, sl.state == StateReady && sl.child == nil)
	}}
	sl = &moduleSlot{name: "m", sup: sup, wake: make(chan struct{}, 1), state: StateReady, child: child, instanceID: "i1"}
	sl.watchExit(child, "i1")
	checkTrue(t, sl.child == nil)
	checkEq(t, sl.state, StateCrashed)
}

func toggleTestApp(t *testing.T) (*App, ProcessModuleDescriptor) {
	t.Helper()
	app, d := newPMApp(t, WithMCPControl()), demoDescriptor(t, []access.Permission{"articles:read"}, "", TrustTrusted)
	app.RegisterProcessModule(d, ApprovedGrants{"articles:read"})
	must(t, app.InitPlugins())
	app.ProcessModules().StartLoops()
	t.Cleanup(func() { pmCloseSup(app.ProcessModules(), 5*time.Second) })
	return app, d
}

func toggleGet(app *App, path string) int {
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

func waitStatus(app *App, path string, want int, within time.Duration) int {
	code := toggleGet(app, path)
	pmPollUntil(within, 20*time.Millisecond, func() bool { code = toggleGet(app, path); return code == want })
	return code
}

func listsTool(app *App, name string) bool {
	return slices.ContainsFunc(app.MCP.ListTools(), func(tl mcp.Tool) bool { return tl.Name == name })
}

func TestProcessModuleNeverEnabled404s(t *testing.T) {
	app, d := toggleTestApp(t)
	wantEq(t, toggleGet(app, "/demo/hello"), http.StatusNotFound)
	checkTrue(t, slices.ContainsFunc(app.Modules().List(), func(mi ModuleInfo) bool { return mi.Name == d.Name && !mi.Enabled }))
	must(t, app.ProcessModules().Enable(pmBgCtx, d.Name))
	pmWaitForState(t, app.ProcessModules(), d.Name, StateReady, 8*time.Second)
	wantEq(t, waitStatus(app, "/demo/hello", http.StatusOK, 2*time.Second), http.StatusOK)
	must(t, app.ProcessModules().Disable(pmBgCtx, d.Name))
	checkEq(t, toggleGet(app, "/demo/hello"), http.StatusNotFound)
}

func TestModuleControlToolsDriveProcess(t *testing.T) {
	app, d := toggleTestApp(t)
	const tool = "module.demo.ping"
	must(t, err2(app.MCP.CallTool(mcpCallerCtx(), "app_module_enable", map[string]any{"name": d.Name})))
	pmWaitForState(t, app.ProcessModules(), d.Name, StateReady, 8*time.Second)
	wantEq(t, waitStatus(app, "/demo/hello", http.StatusOK, 2*time.Second), http.StatusOK)
	wantTrue(t, listsTool(app, tool))
	must(t, err2(app.MCP.CallTool(mcpCallerCtx(), "app_module_disable", map[string]any{"name": d.Name})))
	checkEq(t, toggleGet(app, "/demo/hello"), http.StatusNotFound)
	checkFalse(t, listsTool(app, tool))
	checkErr(t, err2(app.MCP.CallTool(mcpCallerCtx(), tool, map[string]any{})))
	pmWaitForState(t, app.ProcessModules(), d.Name, StateInstalledDisabled, 8*time.Second)
	checkFalsef(t, pmSlotPID(app.ProcessModules(), d.Name) > 0, "child still running (pid %d)", pmSlotPID(app.ProcessModules(), d.Name))
}

type gateCapEnv struct {
	db       *sql.DB
	router   http.Handler
	registry *Registry
	policy   *access.RolePolicy
}

func newGateCapEnv(t *testing.T) *gateCapEnv {
	t.Helper()
	env := &gateCapEnv{}
	env.db, env.router, env.policy = pmtestkit.ArticlesAndSecrets(t, func(ents ...*entity.Entity) entity.Registry {
		env.registry = brokerRegistry(ents...)
		return env.registry
	})
	return env
}

func (e *gateCapEnv) newBroker() *Broker {
	return NewBroker(e.router, e.registry, nil, "", WithBrokerPolicy(e.policy))
}

func TestGate_ConvergenceAndRevoke(t *testing.T) {
	env, store := newGateCapEnv(t), newTestStore(t)
	brokerSeedRow(t, env.db, "articles", "a1", "userA", "Alpha-one")
	runner := demoEnvRunner(map[string]string{"DEMO_QUERY_ENTITY": "articles"})
	supA, supB := newGateSupervisor(t, store, env.newBroker(), runner, "replica-A"), newGateSupervisor(t, store, env.newBroker(), runner, "replica-B")
	d := demoDescriptor(t, []access.Permission{"articles:read"}, "", TrustTrusted)
	must(t, err2(supA.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})))
	registerAdopted(t, supB, d, ApprovedGrants{"articles:read"})
	supA.StartLoops()
	supB.StartLoops()
	must(t, supA.Enable(pmBgCtx, d.Name))
	pmWaitForState(t, supA, d.Name, StateReady, 6*time.Second)
	pmWaitForState(t, supB, d.Name, StateReady, 6*time.Second)
	wantStatus(t, proxyGet(t, supB, d.Name, "items", "sid=userA"), http.StatusOK)
	start := time.Now()
	newGen, err := supA.RevokeGrants(pmBgCtx, d.Name, []access.Permission{"articles:read"})
	must(t, err)
	wantFalse(t, newGen < 2)
	wantTrue(t, pmPollUntil(5*time.Second, 10*time.Millisecond, func() bool {
		info, _ := supB.Info(d.Name)
		return info.ObservedGeneration >= newGen && info.State == StateReady
	}), "B did not observe bumped generation")
	checkFalsef(t, time.Since(start) > 3*time.Second, "convergence took %v", time.Since(start))
	desired, _ := store.GetDesired(pmBgCtx, d.Name)
	wantEq(t, len(desired.EffectiveGrants), 0)
}

type supersedingBroker struct {
	NopBroker
	slot *moduleSlot
}

func (b supersedingBroker) InstallHandlers(*moduleproto.Peer, ModuleGrantView) {
	b.slot.mu.Lock()
	b.slot.spawnSeq++
	b.slot.mu.Unlock()
}

func TestSupersededSpawnTearsDownUnlocked(t *testing.T) {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	codec, err := moduleproto.NewCodec(r, io.Discard, 1<<16)
	must(t, err)
	sl := &moduleSlot{name: "m", spawnSeq: 1, wake: make(chan struct{}, 1)}
	sl.sup = &ProcessModuleSupervisor{logf: t.Logf, broker: supersedingBroker{slot: sl}, cfg: SupervisorConfig{BackoffMin: 50 * time.Millisecond}}
	probed, free := false, false
	child := stubChild{codec: codec, closeStdinFn: func() error {
		probed, free = true, sl.mu.TryRLock()
		if free {
			sl.mu.RUnlock()
		}
		return nil
	}}
	_, err = sl.wireSpawnedPeer(1, child, DesiredState{Module: "m"})
	wantTrue(t, errors.Is(err, errSpawnSuperseded))
	wantTrue(t, probed)
	if !free {
		t.Fatal("the slot stayed locked while the superseded child was torn down, so every state read waits for it")
	}
}
