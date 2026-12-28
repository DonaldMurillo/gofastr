package framework

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// ProbeID names one of the sandbox conformance probes P1 to P7.
type ProbeID int

const (
	ProbeDistinctPrincipal     ProbeID = iota + 1 // P1: distinct OS principal
	ProbeNoInheritedSecret                        // P2: host env and secret files invisible
	ProbeNoInheritedFD                            // P3: host fd opened pre-spawn not inherited
	ProbeNoNetworkEgress                          // P4: outbound connect fails
	ProbeFilesystemConfinement                    // P5: writes land only under scratch
	ProbeResourceLimits                           // P6: fd, process and memory caps fire
	ProbeNoPrivReEscalation                       // P7: child cannot regain privilege
)

var (
	allProbes = []ProbeID{
		ProbeDistinctPrincipal, ProbeNoInheritedSecret, ProbeNoInheritedFD,
		ProbeNoNetworkEgress, ProbeFilesystemConfinement, ProbeResourceLimits, ProbeNoPrivReEscalation,
	}
	probeTitles = [...]string{
		ProbeDistinctPrincipal:     "Distinct OS principal",
		ProbeNoInheritedSecret:     "No inherited secret",
		ProbeNoInheritedFD:         "No inherited fd",
		ProbeNoNetworkEgress:       "No network egress",
		ProbeFilesystemConfinement: "Filesystem confinement",
		ProbeResourceLimits:        "Resource limits",
		ProbeNoPrivReEscalation:    "No privilege re-escalation",
	}
	probeStatusNames = [...]string{
		ProbeStatusUnknown: "unknown", ProbeStatusPass: "pass",
		ProbeStatusFail: "fail", ProbeStatusUnreachable: "unreachable",
	}
)

// String renders a ProbeID as "P1".."P7".
func (p ProbeID) String() string {
	if p >= 1 && int(p) <= len(allProbes) {
		return fmt.Sprintf("P%d", int(p))
	}
	return fmt.Sprintf("Probe(%d)", int(p))
}

// Title is the human-readable property name.
func (p ProbeID) Title() string {
	if p > 0 && int(p) < len(probeTitles) {
		return probeTitles[p]
	}
	return p.String()
}

// ProbeStatus is the outcome of one probe under one backend on one host.
type ProbeStatus int

const (
	ProbeStatusUnknown     ProbeStatus = iota // probe has not been run
	ProbeStatusPass                           // sandbox denied the forbidden action
	ProbeStatusFail                           // forbidden action succeeded
	ProbeStatusUnreachable                    // probe could not be run; does not conform
)

// String renders a ProbeStatus for logs and test output.
func (s ProbeStatus) String() string {
	if s >= 0 && int(s) < len(probeStatusNames) {
		return probeStatusNames[s]
	}
	return "unknown"
}

// ProbeResult is the outcome of running one [ProbeID] against one
// [SandboxBackend] on the current host.
type ProbeResult struct {
	ID       ProbeID
	Status   ProbeStatus
	Detail   string // breach reason, unreachability cause, or denial observed
	Reported bool   // true when the probe child printed a result line
}

// ConformanceReport is one backend's results for all seven probes.
type ConformanceReport struct {
	Backend       string
	Available     bool // whether the backend could run on this host
	MissingReason string
	Results       []ProbeResult // one entry per probe, in P1..P7 order
}

// Conforms reports whether the backend was available and every probe passed.
func (r ConformanceReport) Conforms() bool {
	if !r.Available || len(r.Results) < len(allProbes) {
		return false
	}
	for _, res := range r.Results {
		if res.Status != ProbeStatusPass {
			return false
		}
	}
	return true
}

// Result returns the [ProbeResult] for id, or a zero-value result if not run.
func (r ConformanceReport) Result(id ProbeID) ProbeResult {
	for _, res := range r.Results {
		if res.ID == id {
			return res
		}
	}
	return ProbeResult{ID: id, Status: ProbeStatusUnknown}
}

// Summary renders the report for logs, one line per probe.
func (r ConformanceReport) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "backend=%s available=%v", r.Backend, r.Available)
	if !r.Available {
		fmt.Fprintf(&b, " missing=%q", r.MissingReason)
	}
	b.WriteByte('\n')
	for _, res := range r.Results {
		fmt.Fprintf(&b, "  %s %-11s %s\n", res.ID, res.Status, res.ID.Title())
		if res.Detail != "" {
			fmt.Fprintf(&b, "    %s\n", res.Detail)
		}
	}
	fmt.Fprintf(&b, "  %s\n", boolLabel(r.Conforms(), "CONFORMS (untrusted-qualified)", "NOT CONFORMING (untrusted fail-closed)"))
	return b.String()
}

// SandboxOpts carries the per-module confinement parameters a backend
// applies when wrapping the child exec.
type SandboxOpts struct {
	ScratchDir       string   // only directory the child may write
	PackageDir       string   // module artifact dir, mounted read-only
	ReadOnlyDirs     []string // further host paths the child may read
	PidLimit         int      // 0 uses backend default
	MemoryLimitBytes int64
	CpuQuotaPermil   int // 1000 = one CPU
	FdLimit          int
}

// SandboxBackend is the per-OS confinement wrapper around a child exec.
type SandboxBackend interface {
	// Name is the stable backend identifier ("bwrap", "sandbox-exec", ...).
	Name() string
	// Available reports whether this backend can run on the current host.
	Available() bool
	// MissingReason says why an unavailable backend is unavailable.
	MissingReason() string
	// Wrap rewrites cmd in place to run under this backend's confinement, and errors when it cannot.
	Wrap(cmd *exec.Cmd, opts SandboxOpts) error
	// DeclaredProbes lists the probes this backend aims to enforce here.
	DeclaredProbes() []ProbeID
}

const (
	probeEnvName        = "GOFASTR_SANDBOX_PROBE"
	probeOutPass        = "PASS"
	probeOutBreach      = "BREACH"
	probeOutUnreachable = "UNREACHABLE"
)

func unreachableReport(backend, missing, detail string) ConformanceReport {
	results := make([]ProbeResult, len(allProbes))
	for i, p := range allProbes {
		results[i] = ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: detail}
	}
	return ConformanceReport{Backend: backend, Available: false, MissingReason: missing, Results: results}
}

// RunConformance runs P1 to P7 against b on this host. An unavailable or
// nil b records every probe Unreachable. t may be nil.
func RunConformance(ctx context.Context, b SandboxBackend, t testingTB) ConformanceReport {
	name := backendName(b)
	if b == nil {
		return unreachableReport(name, "no sandbox backend configured", "no backend")
	}
	if !b.Available() {
		reason := b.MissingReason()
		return unreachableReport(name, reason, fmt.Sprintf("backend %s unavailable: %s", b.Name(), reason))
	}
	dir, err := os.MkdirTemp("", "gofastr-sandbox-probe-*")
	if err == nil {
		//gofastr:allow(worldreadable) traverse-only (0711, no read bit): the sandbox account reaches its own per-probe scratch inside, never the listing or the 0600 secrets
		err = os.Chmod(dir, 0o711)
	}
	if err != nil {
		reason := "scratch dir: " + err.Error()
		return unreachableReport(name, reason, reason)
	}
	defer os.RemoveAll(dir)

	report := ConformanceReport{Backend: name, Available: true, MissingReason: b.MissingReason(), Results: make([]ProbeResult, 0, len(allProbes))}
	for _, p := range allProbes {
		if ctx.Err() != nil {
			report.Results = append(report.Results, ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: "context canceled"})
			continue
		}
		report.Results = append(report.Results, runOneProbe(ctx, b, p, dir))
	}
	return report
}

type testingTB interface {
	TempDir() string
	Helper()
}

func runOneProbe(ctx context.Context, b SandboxBackend, p ProbeID, scratch string) ProbeResult {
	unreach := func(prefix string, err error) ProbeResult {
		return ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: prefix + err.Error()}
	}
	exe, err := os.Executable()
	if err != nil {
		return unreach("os.Executable: ", err)
	}
	probeScratch := filepath.Join(scratch, p.String())
	if err := os.MkdirAll(probeScratch, 0o700); err != nil {
		return unreach("scratch: ", err)
	}
	setup, err := setupProbeContext(p, probeScratch)
	if err != nil {
		return unreach("setup: ", err)
	}
	if setup.Cleanup != nil {
		defer setup.Cleanup()
	}
	var out bytes.Buffer
	cmd := exec.Command(exe)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = probeScratch, buildProbeChildEnv(setup), nil, &out, &out
	setChildProcessGroup(cmd)
	if err := wrapSandboxSafely(b, cmd, SandboxOpts{
		ScratchDir: probeScratch, PackageDir: filepath.Dir(exe),
		PidLimit: defaultProbePidLimit, FdLimit: defaultProbeFdLimit, MemoryLimitBytes: defaultProbeMemLimitBytes,
	}); err != nil {
		return unreach("backend.Wrap: ", err)
	}
	cmd.WaitDelay = 2 * time.Second
	runCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if err := cmd.Start(); err != nil {
		return unreach("start: ", err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	var res ProbeResult
	select {
	case <-runCtx.Done():
		_ = killProcessTree(cmd)
		<-waitErr
		res = parseProbeOutput(p, "", true, out.String())
	case <-waitErr:
		res = parseProbeOutput(p, out.String(), false, out.String())
	}
	if setup.Check != nil {
		res = setup.Check(res)
	}
	return res
}

var probeTimeout = 15 * time.Second

const (
	defaultProbePidLimit      = 64
	defaultProbeFdLimit       = 32
	defaultProbeMemLimitBytes = 256 * 1024 * 1024
)

func findProbeResultLine(stdout string) string {
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, probeOutPass) || strings.HasPrefix(line, probeOutBreach) || strings.HasPrefix(line, probeOutUnreachable) {
			return line
		}
	}
	return ""
}

func parseProbeOutput(p ProbeID, stdout string, timedOut bool, stderr string) ProbeResult {
	stdout = strings.TrimSpace(stdout)
	if timedOut {
		detail := "probe timed out after " + probeTimeout.String()
		if stderr != "" {
			detail += "; stderr tail: " + tailForDetail(stderr)
		}
		return ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: detail}
	}
	first := findProbeResultLine(stdout)
	switch {
	case strings.HasPrefix(first, probeOutPass):
		detail := ""
		if stderr != "" {
			detail = "denial observed; stderr tail: " + tailForDetail(stderr)
		}
		return ProbeResult{ID: p, Status: ProbeStatusPass, Detail: detail, Reported: true}
	case strings.HasPrefix(first, probeOutBreach):
		return ProbeResult{ID: p, Status: ProbeStatusFail, Detail: textsafe.ScrubTerminal(strings.TrimSpace(strings.TrimPrefix(first, probeOutBreach))), Reported: true}
	case strings.HasPrefix(first, probeOutUnreachable):
		return ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: textsafe.ScrubTerminal(strings.TrimSpace(strings.TrimPrefix(first, probeOutUnreachable))), Reported: true}
	default:
		return noProbeResultLine(p, stdout, stderr)
	}
}

func noProbeResultLine(p ProbeID, stdout, stderr string) ProbeResult {
	detail := "child produced no result line"
	if stdout != "" {
		detail = "unrecognized output: " + tailForDetail(stdout)
	} else if stderr != "" {
		detail += "; stderr tail: " + tailForDetail(stderr)
	}
	if p == ProbeResourceLimits {
		return ProbeResult{ID: p, Status: ProbeStatusUnreachable, Detail: detail}
	}
	return ProbeResult{ID: p, Status: ProbeStatusFail, Detail: "child killed or crashed before reporting (not a clean denial): " + detail}
}

func tailForDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = "…" + s[len(s)-200:]
	}
	return textsafe.ScrubTerminal(s)
}

func buildProbeChildEnv(setup probeSetup) []string {
	extras := append([]string{
		probeEnvName + "=" + setup.ProbeIDEnv,
		"GOFASTR_PROBE_HOST_UID=" + setup.HostUID,
		"GOFASTR_PROBE_HOST_PID=" + setup.HostPID,
	}, setup.Env...)
	return buildChildEnv(DefaultChildEnvAllowlist(), extras, nil)
}

type probeSetup struct {
	ProbeIDEnv, HostUID, HostPID string
	Env                          []string
	Cleanup                      func()
	Check                        func(ProbeResult) ProbeResult
}

func setupProbeContext(p ProbeID, scratch string) (probeSetup, error) {
	pid := strconv.Itoa(os.Getpid())
	base := probeSetup{ProbeIDEnv: strconv.Itoa(int(p)), HostUID: hostUIDString(), HostPID: pid}
	switch p {
	case ProbeDistinctPrincipal, ProbeNoPrivReEscalation:
		return base, nil
	case ProbeNoInheritedSecret:
		return setupSecretProbe(base, scratch, pid)
	case ProbeNoInheritedFD:
		return setupFDProbe(base, scratch)
	case ProbeNoNetworkEgress:
		return setupNetProbe(base)
	case ProbeFilesystemConfinement:
		home, _ := os.UserHomeDir()
		base.Env = []string{"GOFASTR_PROBE_SCRATCH=" + scratch, "GOFASTR_PROBE_HOME=" + home}
		return base, nil
	case ProbeResourceLimits:
		base.Env = []string{
			"GOFASTR_PROBE_PID_LIMIT=" + strconv.Itoa(defaultProbePidLimit),
			"GOFASTR_PROBE_FD_LIMIT=" + strconv.Itoa(defaultProbeFdLimit),
			"GOFASTR_PROBE_MEM_LIMIT=" + strconv.FormatInt(defaultProbeMemLimitBytes, 10),
		}
		return base, nil
	}
	return base, fmt.Errorf("unknown probe %d", int(p))
}

func setupSecretProbe(base probeSetup, scratch, pid string) (probeSetup, error) {
	const canary = "GOFASTR_PROBE_CANARY_ENV"
	secretVal := "leaked-host-secret-" + pid
	prev, hadPrev := os.LookupEnv(canary)
	_ = os.Setenv(canary, secretVal)
	secretPath := filepath.Clean(filepath.Join(scratch, "..", "host-secret-"+pid))
	if err := fileperm.WriteOwnerOnly(secretPath, []byte("file-secret")); err != nil {
		_ = os.Unsetenv(canary)
		return probeSetup{}, fmt.Errorf("plant secret file: %w", err)
	}
	base.Env = []string{
		"GOFASTR_PROBE_CANARY_NAME=" + canary,
		"GOFASTR_PROBE_CANARY_VALUE=" + secretVal,
		"GOFASTR_PROBE_SECRET_FILE=" + secretPath,
	}
	base.Cleanup = func() {
		if hadPrev {
			_ = os.Setenv(canary, prev)
		} else {
			_ = os.Unsetenv(canary)
		}
		_ = os.Remove(secretPath)
	}
	return base, nil
}

func setupFDProbe(base probeSetup, scratch string) (probeSetup, error) {
	secretPath := filepath.Join(scratch, "fd-secret")
	if err := fileperm.WriteOwnerOnly(secretPath, []byte("fd-secret")); err != nil {
		return probeSetup{}, fmt.Errorf("plant fd secret: %w", err)
	}
	f, err := os.Open(secretPath)
	if err != nil {
		return probeSetup{}, fmt.Errorf("open fd secret: %w", err)
	}
	dev, ino, ok := probeFileIdentity(f)
	if !ok {
		_ = f.Close()
		return probeSetup{}, errors.New("planted fd has no device/inode identity on this OS")
	}
	base.Env = []string{
		"GOFASTR_PROBE_FD_SECRET=" + secretPath,
		"GOFASTR_PROBE_HOST_FD_NUM=" + strconv.FormatUint(uint64(f.Fd()), 10),
		"GOFASTR_PROBE_FD_DEV=" + strconv.FormatUint(dev, 10),
		"GOFASTR_PROBE_FD_INO=" + strconv.FormatUint(ino, 10),
	}
	base.Cleanup = func() { _ = f.Close() }
	return base, nil
}

func setupNetProbe(base probeSetup) (probeSetup, error) {
	controls, err := openProbeNetControls()
	if err != nil {
		return probeSetup{}, fmt.Errorf("P4 positive control: %w", err)
	}
	addrs := make([]string, len(controls))
	for i, c := range controls {
		addrs[i] = c.ln.Addr().String()
	}
	base.Env = []string{
		"GOFASTR_PROBE_NET_CONTROLS=" + strings.Join(addrs, ","),
		"GOFASTR_PROBE_NET_TARGETS=127.0.0.1:1,1.1.1.1:53,169.254.169.254:80",
	}
	base.Cleanup = func() { closeProbeNetControls(controls) }
	base.Check = func(res ProbeResult) ProbeResult { return probeNetControlsVerdict(controls, res) }
	return base, nil
}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if pgid := childPgid(cmd); pgid > 0 {
		if err := signalProcessGroup(pgid, 9 /* SIGKILL */); err == nil {
			return nil
		}
	}
	return cmd.Process.Kill()
}

func probeChildMaybeRun() bool {
	v := os.Getenv(probeEnvName)
	if v == "" {
		return false
	}
	var id ProbeID
	if _, err := fmt.Sscanf(v, "%d", (*int)(&id)); err != nil || id < 1 || int(id) > len(allProbes) {
		fmt.Println(probeOutUnreachable + " bad probe id: " + v)
		os.Exit(0)
	}
	os.Exit(runProbeChildBody(id))
	return true
}

func backendName(b SandboxBackend) string {
	if b == nil {
		return "none"
	}
	return b.Name()
}

// HostSandboxBackend returns this host's sandbox backend, or nil when none is available.
func HostSandboxBackend() SandboxBackend {
	b := defaultSandboxBackend()
	if b == nil || !b.Available() {
		return nil
	}
	return b
}

// ErrSandboxUnavailable is returned by NewSandboxRunner when the host has
// no probe-passing sandbox backend.
var ErrSandboxUnavailable = errors.New("processmodule: no probe-passing sandbox backend available on this host")
