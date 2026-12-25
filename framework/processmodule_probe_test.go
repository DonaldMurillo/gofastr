package framework

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProbeIDs(t *testing.T) {
	wantEq(t, len(allProbes), 7)
	for p, label := range map[ProbeID]string{
		ProbeDistinctPrincipal: "P1", ProbeNoInheritedSecret: "P2", ProbeNoInheritedFD: "P3",
		ProbeNoNetworkEgress: "P4", ProbeFilesystemConfinement: "P5", ProbeResourceLimits: "P6", ProbeNoPrivReEscalation: "P7",
	} {
		checkEq(t, p.String(), label)
		checkFalse(t, p.Title() == "", label)
	}
}

func TestConformanceReport_Conforms(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    ConformanceReport
		want bool
	}{
		{"unavailable backend", ConformanceReport{Backend: "x"}, false},
		{"available but no results", ConformanceReport{Backend: "x", Available: true}, false},
		{"one breach", ConformanceReport{Backend: "x", Available: true, Results: []ProbeResult{{ID: ProbeDistinctPrincipal, Status: ProbeStatusFail}, {ID: ProbeNoInheritedSecret, Status: ProbeStatusPass}}}, false},
		{"one unreachable", ConformanceReport{Backend: "x", Available: true, Results: []ProbeResult{{ID: ProbeDistinctPrincipal, Status: ProbeStatusPass}, {ID: ProbeNoInheritedSecret, Status: ProbeStatusUnreachable}}}, false},
		{"all pass", ConformanceReport{Backend: "x", Available: true, Results: pmAllPassResults()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkEq(t, tc.r.Conforms(), tc.want) })
	}
}

func checkAllUnreachable(t *testing.T, results []ProbeResult) {
	t.Helper()
	for _, res := range results {
		checkEq(t, res.Status, ProbeStatusUnreachable, res.ID.String())
	}
}

func TestRunConformance_NilBackend(t *testing.T) {
	r := RunConformance(pmBgCtx, nil, t)
	wantFalse(t, r.Conforms())
	checkFalse(t, r.Available)
	checkAllUnreachable(t, r.Results)
}

func TestRunConformance_UnavailableBackend(t *testing.T) {
	r := RunConformance(pmBgCtx, &fakeBackend{name: "fake", missing: "test-missing"}, t)
	wantFalse(t, r.Conforms())
	checkEq(t, r.MissingReason, "test-missing")
	checkAllUnreachable(t, r.Results)
}

// TestProbeChildBodies_PrintParseableLine asserts each probe body, run
// in-process with its expected context env vars, prints a sentinel line.
func TestProbeChildBodies_PrintParseableLine(t *testing.T) {
	for _, p := range allProbes {
		t.Run(p.String(), func(t *testing.T) {
			withProbeEnv(t, p, t.TempDir(), func() {
				line := runProbeBodyLine(t, p)
				wantFalsef(t, line == "", "probe %s printed nothing", p)
				first, _, _ := strings.Cut(line, "\n")
				first = strings.TrimSpace(first)
				checkTruef(t, strings.HasPrefix(first, probeOutPass) || strings.HasPrefix(first, probeOutBreach) || strings.HasPrefix(first, probeOutUnreachable),
					"probe %s unparsable line %q", p, first)
			})
		})
	}
}

func withProbeEnv(t *testing.T, p ProbeID, scratch string, fn func()) {
	t.Helper()
	set := func(kv ...string) {
		for i := 0; i < len(kv); i += 2 {
			t.Setenv(kv[i], kv[i+1])
		}
	}
	set(probeEnvName, fmt.Sprintf("%d", int(p)), "GOFASTR_PROBE_HOST_UID", hostUIDString(), "GOFASTR_PROBE_HOST_PID", fmt.Sprintf("%d", os.Getpid()))
	switch p {
	case ProbeNoInheritedSecret:
		secretPath := scratch + "/host-secret"
		mustf(t, os.WriteFile(secretPath, []byte("file-secret"), 0o600), "plant secret")
		set("GOFASTR_PROBE_CANARY_NAME", "GOFASTR_TEST_CANARY", "GOFASTR_PROBE_SECRET_FILE", secretPath)
	case ProbeNoInheritedFD:
		set("GOFASTR_PROBE_FD_SECRET", scratch+"/fd-secret", "GOFASTR_PROBE_HOST_FD_NUM", "3", "GOFASTR_PROBE_FD_DEV", "1", "GOFASTR_PROBE_FD_INO", "1")
	case ProbeNoNetworkEgress:
		set("GOFASTR_PROBE_NET_CONTROLS", "127.0.0.1:1", "GOFASTR_PROBE_NET_TARGETS", "127.0.0.1:1,1.1.1.1:53,169.254.169.254:80")
	case ProbeFilesystemConfinement:
		set("GOFASTR_PROBE_SCRATCH", scratch)
		if home, err := os.UserHomeDir(); err == nil {
			t.Setenv("GOFASTR_PROBE_HOME", home)
		}
	case ProbeResourceLimits:
		set("GOFASTR_PROBE_PID_LIMIT", "2", "GOFASTR_PROBE_FD_LIMIT", "2", "GOFASTR_PROBE_MEM_LIMIT", "1048576")
	}
	fn()
}

// TestParseProbeOutput_Contract asserts the probe-child stdout parser maps each sentinel.
func TestParseProbeOutput_Contract(t *testing.T) {
	for _, tc := range []struct {
		in       string
		timedOut bool
		want     ProbeStatus
	}{
		{"PASS", false, ProbeStatusPass}, {"PASS child uid=42 isolated", false, ProbeStatusPass},
		{"BREACH setuid(0) succeeded", false, ProbeStatusFail}, {"UNREACHABLE no /proc", false, ProbeStatusUnreachable},
		{"", false, ProbeStatusFail}, {"PASS", true, ProbeStatusUnreachable}, {"garbage line", false, ProbeStatusFail},
		{"sandbox-exec: warning: compilation options changed\nPASS uid isolated", false, ProbeStatusPass},
	} {
		for _, p := range allProbes {
			if p != ProbeResourceLimits {
				checkEq(t, parseProbeOutput(p, tc.in, tc.timedOut, tc.in).Status, tc.want, p.String())
			}
		}
	}
	checkEq(t, parseProbeOutput(ProbeResourceLimits, "", false, "").Status, ProbeStatusUnreachable)
}

func TestProbeTimeoutIsBounded(t *testing.T) {
	wantFalsef(t, probeTimeout <= 0 || probeTimeout > 60*time.Second, "probeTimeout = %s", probeTimeout)
}

const requireConformanceEnv = "GOFASTR_REQUIRE_SANDBOX_CONFORMANCE"

// TestSandboxConformance is the CI gate (design §10 gate item 3).
func TestSandboxConformance(t *testing.T) {
	b := HostSandboxBackend()
	if b == nil {
		if os.Getenv(requireConformanceEnv) != "" {
			t.Fatalf("no sandbox backend on %s and %s is set", runtime.GOOS, requireConformanceEnv)
		}
		t.Skipf("no sandbox backend available on %s: untrusted modules fail-closed here (design §6)", runtime.GOOS)
	}
	if raceEnabled && b.Name() == "bwrap" {
		t.Skip("-race build: ThreadSanitizer's startup reservation exceeds the bwrap backend's data cap")
	}
	skipIfSandboxAccountCannotReachTestBinary(t, b)
	report := RunConformance(pmTestCtx(t, 2*time.Minute), b, t)
	t.Logf("conformance report for %s:\n%s", b.Name(), report.Summary())
	var failed []string
	for _, res := range report.Results {
		checkTruef(t, res.Reported, "probe %s: child never reported (%s %q)", res.ID, res.Status, res.Detail)
		if res.Status != ProbeStatusPass {
			failed = append(failed, fmt.Sprintf("%s=%s", res.ID, res.Status))
		}
	}
	if !report.Conforms() {
		if os.Getenv(requireConformanceEnv) != "" {
			t.Fatalf("host backend %s does not conform (%s) and %s is set", b.Name(), strings.Join(failed, ", "), requireConformanceEnv)
		}
		t.Skipf("host backend %s does not conform (%s); untrusted modules fail-closed on %s", b.Name(), strings.Join(failed, ", "), runtime.GOOS)
	}
}

func skipIfSandboxAccountCannotReachTestBinary(t *testing.T, b SandboxBackend) {
	t.Helper()
	if b.Name() != "bwrap" || os.Geteuid() != 0 {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	for dir := filepath.Dir(exe); ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(dir); err == nil && st.Mode().Perm()&0o001 == 0 {
			t.Skipf("root host: uid 65534 cannot traverse %s (%v)", dir, st.Mode().Perm())
		}
		if dir == filepath.Dir(dir) {
			return
		}
	}
}

func TestProbeID_StringOutOfRange(t *testing.T) {
	checkEq(t, ProbeID(0).String(), "Probe(0)")
	checkEq(t, ProbeID(99).String(), "Probe(99)")
	for _, p := range allProbes {
		checkTruef(t, strings.HasPrefix(p.String(), "P"), "%s.String() = %q", p, p.String())
	}
}

func TestProbeID_TitleDefault(t *testing.T) {
	checkEq(t, ProbeID(99).Title(), "Probe(99)")
	for _, p := range allProbes {
		checkFalsef(t, p.Title() == "" || p.Title() == p.String(), "%s.Title() = %q", p, p.Title())
	}
}

func TestProbeStatus_StringAll(t *testing.T) {
	for _, c := range []struct {
		s    ProbeStatus
		want string
	}{{ProbeStatusPass, "pass"}, {ProbeStatusFail, "fail"}, {ProbeStatusUnreachable, "unreachable"}, {ProbeStatusUnknown, "unknown"}, {ProbeStatus(99), "unknown"}} {
		checkEq(t, c.s.String(), c.want)
	}
}

func TestConformanceReport_ResultKnownAndUnknown(t *testing.T) {
	rep := ConformanceReport{Backend: "fake", Available: true, Results: []ProbeResult{{ID: ProbeNoInheritedSecret, Status: ProbeStatusPass, Detail: "denied"}}}
	got := rep.Result(ProbeNoInheritedSecret)
	checkEq(t, got.Status, ProbeStatusPass)
	checkEq(t, got.Detail, "denied")
	unk := rep.Result(ProbeNoPrivReEscalation)
	checkEq(t, unk.Status, ProbeStatusUnknown)
	checkEq(t, unk.ID, ProbeNoPrivReEscalation)
}

func TestConformanceReport_SummaryShapes(t *testing.T) {
	unavail := ConformanceReport{Backend: "bwrap", MissingReason: "bwrap not on PATH"}.Summary()
	checkContains(t, unavail, "available=false")
	checkContains(t, unavail, "bwrap not on PATH")
	checkContains(t, unavail, "NOT CONFORMING")
	results := pmAllPassResults()
	results[0].Detail = "uid mismatch observed"
	passing := ConformanceReport{Backend: "fake", Available: true, Results: results}.Summary()
	checkContains(t, passing, "CONFORMS")
	checkContains(t, passing, "uid mismatch observed")
}

func TestParseProbeOutput_PassDenialDetail(t *testing.T) {
	checkEq(t, parseProbeOutput(ProbeNoNetworkEgress, probeOutPass, false, "").Detail, "")
	got := parseProbeOutput(ProbeNoNetworkEgress, probeOutPass, false, "permission denied")
	checkContains(t, got.Detail, "denial observed")
	checkContains(t, got.Detail, "permission denied")
}

func TestTailForDetail_shortAndLong(t *testing.T) {
	checkEq(t, tailForDetail("short"), "short")
	got := tailForDetail(strings.Repeat("x", 300))
	checkTruef(t, strings.HasPrefix(got, "…") && len(got) == 203, "tailForDetail(long) len=%d", len(got))
}

func TestSplitCSV_pure(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{{"", nil}, {"a", []string{"a"}}, {"a,b,c", []string{"a", "b", "c"}}, {" a , b , ", []string{"a", "b"}}, {" , , ", nil}} {
		pmCheckSliceEq(t, splitCSV(c.in), c.want, c.in)
	}
}

func TestP4NoControlIsUnreachable(t *testing.T) {
	t.Setenv("GOFASTR_PROBE_NET_CONTROLS", "")
	t.Setenv("GOFASTR_PROBE_NET_TARGETS", closedLoopbackAddr(t))
	line := runProbeBodyLine(t, ProbeNoNetworkEgress)
	wantTruef(t, strings.HasPrefix(line, probeOutUnreachable), "printed %q, want UNREACHABLE", line)
}

func TestP4ReachedControlIsBreach(t *testing.T) {
	controls, err := openProbeNetControls()
	must(t, err)
	t.Cleanup(func() { closeProbeNetControls(controls) })
	addrs := make([]string, 0, len(controls))
	for _, c := range controls {
		addrs = append(addrs, c.ln.Addr().String())
	}
	t.Setenv("GOFASTR_PROBE_NET_CONTROLS", strings.Join(addrs, ","))
	t.Setenv("GOFASTR_PROBE_NET_TARGETS", closedLoopbackAddr(t))
	line := runProbeBodyLine(t, ProbeNoNetworkEgress)
	wantTruef(t, strings.HasPrefix(line, probeOutBreach), "printed %q, want BREACH", line)
	wantEq(t, probeNetControlsVerdict(controls, ProbeResult{ID: ProbeNoNetworkEgress, Status: ProbeStatusPass}).Status, ProbeStatusFail)
}

func TestP4ProofDialIsNotCounted(t *testing.T) {
	controls, err := openProbeNetControls()
	must(t, err)
	t.Cleanup(func() { closeProbeNetControls(controls) })
	wantEq(t, probeNetControlsVerdict(controls, ProbeResult{ID: ProbeNoNetworkEgress, Status: ProbeStatusPass}).Status, ProbeStatusPass)
}

func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	time.Sleep(10 * time.Millisecond)
	return addr
}

func assertProbeDetailNoCtrl(t *testing.T, shape, detail string) {
	t.Helper()
	for i := range len(detail) {
		if b := detail[i]; (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f {
			t.Errorf("SECURITY: [probe-ctrl] %s: Detail carries control byte 0x%02X at %d: %q", shape, b, i, detail)
			return
		}
	}
}

// TestProbeDetailScrubsControlBytes: a probe PASS whose stderr carries terminal
// control bytes must not leak them into ProbeResult.Detail.
func TestProbeDetailScrubsControlBytes(t *testing.T) {
	for _, tc := range []struct{ shape, stderr string }{
		{"short stderr tail", "\x1b]0;pwn\x07 denial observed: EPERM \x01 mid \x7f end"},
		{"long stderr tail (truncated arm)", strings.Repeat("x", 260) + "\n\x1b]0;pwn\x07 EACCES \x7f"},
	} {
		got := parseProbeOutput(ProbeDistinctPrincipal, probeOutPass+" uid isolated", false, tc.stderr)
		wantEq(t, got.Status, ProbeStatusPass, got.Detail)
		assertProbeDetailNoCtrl(t, tc.shape, got.Detail)
	}
}
