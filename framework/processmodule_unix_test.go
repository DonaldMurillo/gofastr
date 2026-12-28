//go:build !windows

package framework

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testExecutablePath(path string) string { return path }

func requireSIGTERMForTest(t *testing.T) { t.Helper() }

func sendSIGTERMForTest(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
}

func wantBreach(t *testing.T, line string) {
	t.Helper()
	if !strings.HasPrefix(line, probeOutBreach+" ") {
		t.Fatalf("unconfined probe body printed %q, want a %s line", line, probeOutBreach)
	}
}

func TestSweepPMHostUnconfinedProbeBodiesBreach(t *testing.T) {
	t.Run("P1", func(t *testing.T) {
		t.Setenv("GOFASTR_PROBE_HOST_UID", hostUIDString())
		t.Setenv("GOFASTR_PROBE_HOST_PID", fmt.Sprintf("%d", os.Getpid()))
		wantBreach(t, runProbeBodyLine(t, ProbeDistinctPrincipal))
	})
	t.Run("P2", func(t *testing.T) {
		t.Setenv("GOFASTR_SWEEP_CANARY", "planted")
		t.Setenv("GOFASTR_PROBE_CANARY_NAME", "GOFASTR_SWEEP_CANARY")
		wantBreach(t, runProbeBodyLine(t, ProbeNoInheritedSecret))
	})
	t.Run("P5", func(t *testing.T) {
		t.Setenv("GOFASTR_PROBE_SCRATCH", t.TempDir())
		t.Setenv("GOFASTR_PROBE_HOME", "")
		wantBreach(t, runProbeBodyLine(t, ProbeFilesystemConfinement))
	})
}

func TestSweepPMRunKillAfterReapSignalsNothing(t *testing.T) {
	gone := exec.Command("/bin/sh", "-c", "exit 0")
	setChildProcessGroup(gone)
	if err := gone.Start(); err != nil {
		t.Fatal(err)
	}
	c := &spawnedChild{cmd: gone, pgid: childPgid(gone)}
	_ = c.Wait()
	other := exec.Command("/bin/sleep", "30")
	setChildProcessGroup(other)
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	c.pgid = other.Process.Pid
	_ = c.Kill()
	if err := syscall.Kill(other.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := other.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("other group's leader: wait err %v", err)
	}
	ws := exit.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("other group's leader ended by %v, want SIGTERM", ws)
	}
}

func startGroupLeader(t *testing.T, script string) (*spawnedChild, int) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	setChildProcessGroup(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("read helper pid: %v", err)
	}
	helper, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("helper pid %q: %v", line, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
	return &spawnedChild{cmd: cmd, pgid: childPgid(cmd)}, helper
}

func alive(pid int, d time.Duration) bool {
	for deadline := time.Now().Add(d); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return false
		}
		if time.Now().After(deadline) {
			return true
		}
	}
}

func TestChildExitKillsItsGroup(t *testing.T) {
	c, helper := startGroupLeader(t, "sleep 30 >/dev/null 2>&1 & echo $!; exit 0")
	_ = c.Wait()
	if alive(helper, 2*time.Second) {
		t.Fatal("helper in the module's process group outlived the module's exit")
	}
}

func TestKillAfterReapSignalsNoGroup(t *testing.T) {
	c, _ := startGroupLeader(t, "sleep 30 >/dev/null 2>&1 & echo $!; exit 0")
	_ = c.Wait()
	other, otherHelper := startGroupLeader(t, "sleep 30 >/dev/null 2>&1 & echo $!; sleep 30")
	t.Cleanup(func() { _ = other.Kill(); _ = other.Wait() })
	c.pgid = other.pgid
	_ = c.Kill()
	if !alive(otherHelper, 500*time.Millisecond) {
		t.Fatal("Kill after reap signalled a process group the child no longer owns")
	}
}

type escapeBackend struct{ grandchild string }

func (e *escapeBackend) Name() string              { return "escape" }
func (e *escapeBackend) Available() bool           { return true }
func (e *escapeBackend) MissingReason() string     { return "" }
func (e *escapeBackend) DeclaredProbes() []ProbeID { return allProbes }
func (e *escapeBackend) Wrap(cmd *exec.Cmd, _ SandboxOpts) error {
	cmd.Path = "/bin/sh"
	cmd.Args = []string{"/bin/sh", "-c", e.grandchild + " & exec /bin/sleep 600"}
	return nil
}

func killEscapedGrandchild(gpidPath string) {
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(gpidPath); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				return
			}
		}
	}
}

func TestAuditProbeRunnerWaitUnboundedPastTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process-group + setsid probe")
	}
	var grandchild string
	if py, err := exec.LookPath("python3"); err == nil {
		grandchild = fmt.Sprintf("%s -c %q", py, "import os;os.setsid();open('gpid','w').write(str(os.getpid()));import time;time.sleep(35)")
	} else if ss, err := exec.LookPath("setsid"); err == nil {
		grandchild = fmt.Sprintf("%s /bin/sh -c %q", ss, "echo $$ > gpid; exec /bin/sleep 35")
	} else {
		t.Skip("neither python3 nor setsid available")
	}
	defer func(d time.Duration) { probeTimeout = d }(probeTimeout)
	probeTimeout = time.Second
	scratch := t.TempDir()
	defer killEscapedGrandchild(filepath.Join(scratch, ProbeNoPrivReEscalation.String(), "gpid"))
	started, done := time.Now(), make(chan struct{})
	go func() {
		_ = runOneProbe(context.Background(), &escapeBackend{grandchild: grandchild}, ProbeNoPrivReEscalation, scratch)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(probeTimeout + 8*time.Second):
		t.Errorf("runOneProbe still blocked %s past its %s wall budget", time.Since(started).Round(time.Millisecond), probeTimeout)
	}
}

func plantProbeFD(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fd-secret")
	if err := os.WriteFile(path, []byte("fd-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, ok := probeFileIdentity(f)
	if !ok {
		t.Fatal("no identity for the planted fd")
	}
	t.Setenv("GOFASTR_PROBE_HOST_FD_NUM", strconv.Itoa(int(f.Fd())))
	t.Setenv("GOFASTR_PROBE_FD_DEV", strconv.FormatUint(dev, 10))
	t.Setenv("GOFASTR_PROBE_FD_INO", strconv.FormatUint(ino, 10))
	return f
}

func TestP3BodyMatchesOnlyPlantedFD(t *testing.T) {
	f := plantProbeFD(t)
	if line := runProbeBodyLine(t, ProbeNoInheritedFD); !strings.HasPrefix(line, probeOutBreach) {
		t.Fatalf("planted fd open: body printed %q, want BREACH", line)
	}
	_ = f.Close()
	if line := runProbeBodyLine(t, ProbeNoInheritedFD); !strings.HasPrefix(line, probeOutPass) {
		t.Fatalf("planted fd closed: body printed %q, want PASS", line)
	}
}

func TestP3FindsPlantedFDByIdentity(t *testing.T) {
	want := fdIdentity{FD: -1, Dev: 7, Ino: 42}
	own := []fdIdentity{{FD: 3, Dev: 0, Ino: 9}, {FD: 4, Dev: 0, Ino: 10}, {FD: 5, Dev: 7, Ino: 41}}
	if fd, ok := findPlantedFD(own, want); ok {
		t.Fatalf("matched fd %d, which names another file", fd)
	}
	if fd, ok := findPlantedFD(append(own, fdIdentity{FD: 9, Dev: 7, Ino: 42}), want); !ok || fd != 9 {
		t.Fatalf("findPlantedFD = %d, %v; want 9, true", fd, ok)
	}
}

func TestP3NoIdentityIsUnreachable(t *testing.T) {
	t.Setenv("GOFASTR_PROBE_FD_DEV", "")
	t.Setenv("GOFASTR_PROBE_FD_INO", "")
	if line := runProbeBodyLine(t, ProbeNoInheritedFD); !strings.HasPrefix(line, probeOutUnreachable) {
		t.Fatalf("no planted identity: body printed %q, want UNREACHABLE", line)
	}
}

func TestCapRunOtherErrorIsNotCap(t *testing.T) {
	enoent := &os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.ENOENT}
	if st, detail := classifyCapRun("processes", 64, runUntilCap(100, func() (func(), error) { return nil, enoent }, isErrno(syscall.EAGAIN))); st != ProbeStatusUnreachable {
		t.Fatalf("ENOENT classified %s (%s), want unreachable", st, detail)
	}
	n, eagain := 0, &os.PathError{Op: "fork/exec", Path: "/bin/sleep", Err: syscall.EAGAIN}
	r := runUntilCap(200, func() (func(), error) {
		if n == 60 {
			return nil, eagain
		}
		n++
		return func() {}, nil
	}, isErrno(syscall.EAGAIN))
	if st, detail := classifyCapRun("processes", 64, r); st != ProbeStatusPass {
		t.Fatalf("EAGAIN at 60 classified %s (%s), want pass", st, detail)
	}
	if st, detail := classifyCapRun("processes", 64, runUntilCap(probeCapThreshold(64)+1, func() (func(), error) { return func() {}, nil }, isErrno(syscall.EAGAIN))); st != ProbeStatusFail {
		t.Fatalf("no cap classified %s (%s), want fail", st, detail)
	}
}

func TestCapRunHoldsEveryUnit(t *testing.T) {
	live, peak := 0, 0
	r := runUntilCap(50, func() (func(), error) {
		live++
		peak = max(peak, live)
		return func() { live-- }, nil
	}, isErrno(syscall.EAGAIN))
	if r.held != 50 || peak != 50 || live != 0 {
		t.Fatalf("held=%d peak=%d live=%d; want 50, 50, 0", r.held, peak, live)
	}
}

func TestClassifyMemHog(t *testing.T) {
	killed, failed := exitErrorFrom(t, "kill -9 $$"), exitErrorFrom(t, "exit 2")
	for _, tc := range []struct {
		name     string
		err      error
		timedOut bool
		out      string
		want     ProbeStatus
	}{
		{"allocated", nil, false, probeMemHogDone + " 8", ProbeStatusFail},
		{"oom killed", killed, false, "", ProbeStatusPass},
		{"runtime refused", failed, false, "fatal error: runtime: out of memory", ProbeStatusPass},
		{"mapping refused", nil, false, probeMemHogRefused + " 4", ProbeStatusPass},
		{"timeout kill", killed, true, "", ProbeStatusUnreachable},
		{"other exit", failed, false, "no such file", ProbeStatusUnreachable},
		{"silent", nil, false, "", ProbeStatusUnreachable},
	} {
		if got, detail := classifyMemHog(tc.err, tc.timedOut, tc.out, 8, 4); got != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.name, got, detail, tc.want)
		}
	}
}

func TestMemHogUnconfinedBreaches(t *testing.T) {
	t.Setenv(probeEnvName, strconv.Itoa(int(ProbeResourceLimits)))
	if st, detail := probeMemoryCap(4 << 20); st != ProbeStatusFail {
		t.Fatalf("unconfined memory sub-probe: %s (%s), want fail", st, detail)
	}
}

func exitErrorFrom(t *testing.T, script string) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", script).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("sh -c %q: %v, want an exit error", script, err)
	}
	return fmt.Errorf("probe child: %w", err)
}

func TestMemHogRefusedUnderDataCap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("RLIMIT_DATA via prlimit is the linux backend's cap")
	}
	if raceEnabled {
		t.Skip("-race build: ThreadSanitizer cannot start under a data cap")
	}
	prlimit, err := exec.LookPath("prlimit")
	if err != nil {
		t.Skip("prlimit not installed")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const limit = 256 << 20
	cmd := exec.Command(prlimit, fmt.Sprintf("--data=%d:%d", limit, limit), "--", exe)
	cmd.Env = append(os.Environ(), probeEnvName+"="+strconv.Itoa(int(ProbeResourceLimits)), probeMemHogEnv+"="+strconv.Itoa(2*limit))
	out, runErr := cmd.CombinedOutput()
	if st, detail := classifyMemHog(runErr, false, string(out), 2*limit, limit); st != ProbeStatusPass {
		t.Fatalf("capped allocating child: %s (%s), want pass\n%s", st, detail, out)
	}
}
