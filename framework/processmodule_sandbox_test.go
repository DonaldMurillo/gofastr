package framework

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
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
