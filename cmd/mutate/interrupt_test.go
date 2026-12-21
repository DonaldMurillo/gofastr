//go:build unix

package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const interruptGuard = "package guards\n\nfunc choose(value int) int {\n\tif value > 0 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n"

// The fixture's test holds the run while a mutant is on disk, so the
// interrupt lands with one written.
const interruptGuardTest = "package guards\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\n" +
	"func TestChoose(t *testing.T) {\n\tfor i := 0; i < 600; i++ {\n\t\tif b, _ := os.ReadFile(\"guard.go\"); string(b) == " +
	"\"package guards\\n\\nfunc choose(value int) int {\\n\\tif value > 0 {\\n\\t\\treturn 1\\n\\t}\\n\\treturn 0\\n}\\n\" {\n\t\t\tbreak\n\t\t}\n\t\ttime.Sleep(100 * time.Millisecond)\n\t}\n" +
	"\tif choose(1) != 1 || choose(-1) != 0 {\n\t\tt.Fatal(\"wrong branch\")\n\t}\n}\n"

func TestInterruptMidRunRestoresTheSourceAndExits130(t *testing.T) {
	if os.Getenv("GOFASTR_MUTATE_TEST_INTERRUPT") != "" {
		flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
		os.Args = []string{"mutate", "."}
		os.Exit(run())
	}
	fixture := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":        "module example.com/guards\n\ngo 1.27\n",
		"guard.go":      interruptGuard,
		"guard_test.go": interruptGuardTest,
	} {
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guardPath := filepath.Join(fixture, "guard.go")
	t.Cleanup(func() { _ = os.WriteFile(guardPath, []byte(interruptGuard), 0o600) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestInterruptMidRunRestoresTheSourceAndExits130$")
	command.Dir = fixture
	command.Env = append(os.Environ(), "GOWORK=off", "GOFASTR_MUTATE_TEST_INTERRUPT=1")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if b, _ := os.ReadFile(guardPath); string(b) != interruptGuard {
			break
		}
		if time.Now().After(deadline) {
			_ = command.Process.Kill()
			_ = command.Wait()
			t.Fatalf("no mutant was ever written\n%s", output.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err = command.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("interrupted run ended with %v, want exit 130\n%s", err, output.String())
	}
	if b, _ := os.ReadFile(guardPath); string(b) != interruptGuard {
		t.Errorf("the interrupt left the mutant on disk:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(fixture, ".mutate.lock")); err == nil {
		t.Error("the interrupt left the package lock behind")
	}
}

func TestInterruptStopsBeforeItRestores(t *testing.T) {
	dir := t.TempDir()
	original := []byte("package p\n")
	for round := 0; round < 1000; round++ {
		rs := newRestoreSet()
		path := filepath.Join(dir, "late.go")
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		writing := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				if rs.addAndWrite(path, original, []byte("package p // mutant\n")) != nil {
					return
				}
				if i == 0 {
					close(writing)
				}
			}
		}()
		<-writing
		rs.interrupt()
		wg.Wait()
		if b, _ := os.ReadFile(path); string(b) != string(original) {
			t.Fatalf("round %d: a mutant written while the interrupt ran stayed on disk", round)
		}
	}
}

// sleeperFixture is a test for the guard fixture that, when condition
// holds, runs first, records its pid, renaming it into place so the reader
// never sees an empty file, and sleeps far past the interrupt, so only a
// run that stops its go test ends it; imports are added for first.
func sleeperFixture(condition, imports, first string) string {
	return "package guards\n\nimport (\n\t\"os\"\n" + imports + "\t\"strconv\"\n\t\"testing\"\n\t\"time\"\n)\n\n" +
		"func TestChoose(t *testing.T) {\n\tif " + condition + " {\n" + first +
		"\t\t_ = os.WriteFile(\"testpid.tmp\", []byte(strconv.Itoa(os.Getpid())), 0o600)\n" +
		"\t\t_ = os.Rename(\"testpid.tmp\", \"testpid\")\n\t\ttime.Sleep(2 * time.Minute)\n\t}\n}\n"
}

// ignoreSIGINT makes the fixture's sleeping test ignore SIGINT, as a test
// of signal handling might; startAChild makes it start a shell running
// script, record that shell's pid in childpid, and wait until the shell
// writes childready, which childTrapsINT does once it ignores SIGINT, so
// the interrupt never lands before the trap. Both run only in the run
// that sleeps, so a run that passes leaves nothing behind.
const (
	ignoreSIGINTImports = "\t\"os/signal\"\n"
	ignoreSIGINT        = "\t\tsignal.Ignore(os.Interrupt)\n"
	startAChildImports  = "\t\"os/exec\"\n"
	childTrapsINT       = "trap '' INT; : > childready; exec sleep 120"
)

func startAChild(script string) string {
	return "\t\tchild := exec.Command(\"sh\", \"-c\", \"" + script + "\")\n" +
		"\t\tif child.Start() == nil {\n\t\t\t_ = os.WriteFile(\"childpid\", []byte(strconv.Itoa(child.Process.Pid)), 0o600)\n\t\t}\n" +
		"\t\tfor i := 0; ; i++ {\n\t\t\tif _, err := os.Stat(\"childready\"); err == nil {\n\t\t\t\tbreak\n\t\t\t}\n" +
		"\t\t\tif i == 500 {\n\t\t\t\t_ = os.WriteFile(\"testpid.tmp\", []byte(\"" + childNotReady + "\"), 0o600)\n" +
		"\t\t\t\t_ = os.Rename(\"testpid.tmp\", \"testpid\")\n\t\t\t\tt.Fatal(\"" + childNotReady + "\")\n\t\t\t}\n" +
		"\t\t\ttime.Sleep(10 * time.Millisecond)\n\t\t}\n"
}

// childNotReady is what the fixture writes in place of its pid when the
// child never sets its trap, so the harness fails rather than interrupting
// a child that SIGINT alone would end.
const childNotReady = "the child shell never set its INT trap"

func TestTheChildFixtureFailsWhenTheChildNeverSetsItsTrap(t *testing.T) {
	fixture := writeGuardFixture(t, sleeperFixture("true", startAChildImports, startAChild("exec sleep 120")))
	killTheChildAtCleanup(t, fixture)
	command := exec.Command("go", "test", "-count=1", "-timeout=60s", ".")
	command.Dir = fixture
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.CombinedOutput()
	raw, _ := os.ReadFile(filepath.Join(fixture, "testpid"))
	if err == nil || string(raw) != childNotReady {
		t.Errorf("a child that never set its trap left testpid %q and go test %v, want %q and a failure\n%s", raw, err, childNotReady, output)
	}
}

// killTheChildAtCleanup kills the fixture's child, if it recorded one,
// when the test ends, so a run that fails early leaves no sleep behind.
func killTheChildAtCleanup(t *testing.T, fixture string) {
	t.Cleanup(func() {
		raw, _ := os.ReadFile(filepath.Join(fixture, "childpid"))
		if child, err := strconv.Atoi(string(raw)); err == nil {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
}

const (
	onAMutant     = "choose(1) != 1 || choose(-1) != 0"
	onTheBaseline = "choose(1) == 1"
	sleeperEnv    = "GOFASTR_MUTATE_TEST_SLEEPER"
)

func writeGuardFixture(t *testing.T, test string) string {
	t.Helper()
	fixture := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":        "module example.com/guards\n\ngo 1.27\n",
		"guard.go":      interruptGuard,
		"guard_test.go": test,
	} {
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guardPath := filepath.Join(fixture, "guard.go")
	t.Cleanup(func() { _ = os.WriteFile(guardPath, []byte(interruptGuard), 0o600) })
	return fixture
}

func startMutateIn(t *testing.T, fixture, test string, env ...string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^"+test+"$")
	command.Dir = fixture
	command.Env = append(append(os.Environ(), "GOWORK=off"), env...)
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	return command, &output
}

// runMutateOnTheFixture is the subprocess side of the interrupt tests.
func runMutateOnTheFixture() {
	flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
	os.Args = []string{"mutate", "."}
	os.Exit(run())
}

func TestInterruptStopsTheRunningGoTest(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		runMutateOnTheFixture()
	}
	run := interruptTheRunningTest(t, sleeperFixture(onAMutant, "", ""), "TestInterruptStopsTheRunningGoTest", syscall.SIGTERM)
	noWorkDirLeft(t, run.gotmp)
}

func TestInterruptStopsTheBaselineGoTest(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		runMutateOnTheFixture()
	}
	run := interruptTheRunningTest(t, sleeperFixture(onTheBaseline, "", ""), "TestInterruptStopsTheBaselineGoTest", syscall.SIGTERM)
	noWorkDirLeft(t, run.gotmp)
}

func TestHangupAndQuitEndTheRunLikeAnInterrupt(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		runMutateOnTheFixture()
	}
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			interruptTheRunningTest(t, sleeperFixture(onAMutant, "", ""), "TestHangupAndQuitEndTheRunLikeAnInterrupt", sig)
		})
	}
}

func TestInterruptKillsATestThatIgnoresSIGINT(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		killGrace = 200 * time.Millisecond
		runMutateOnTheFixture()
	}
	run := interruptTheRunningTest(t, sleeperFixture(onTheBaseline, ignoreSIGINTImports, ignoreSIGINT), "TestInterruptKillsATestThatIgnoresSIGINT", syscall.SIGTERM)
	// The run sets killGrace to 200ms; without the delayed kill the stop
	// waits for the WaitDelay, killGrace+3s, before the sweep.
	if run.took > 2*time.Second {
		t.Errorf("mutate took %s to stop a test that ignores SIGINT, want about killGrace (200ms)", run.took)
	}
}

func TestInterruptKillsWhatTheTestStarted(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		runMutateOnTheFixture()
	}
	for run, condition := range map[string]string{"baseline": onTheBaseline, "mutant": onAMutant} {
		t.Run(run, func(t *testing.T) {
			fixture := writeGuardFixture(t, sleeperFixture(condition, startAChildImports, startAChild(childTrapsINT)))
			killTheChildAtCleanup(t, fixture)
			interruptTheFixture(t, fixture, "TestInterruptKillsWhatTheTestStarted", syscall.SIGTERM)
			childIsGone(t, fixture)
		})
	}
}

func childIsGone(t *testing.T, fixture string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "childpid"))
	child, convErr := strconv.Atoi(string(raw))
	if err != nil || convErr != nil {
		t.Fatalf("the fixture's child recorded no pid: %v %v", err, convErr)
	}
	for end := time.Now().Add(10 * time.Second); processAlive(child); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatalf("a process the test started, which ignores SIGINT, (pid %d) still runs after mutate exited", child)
		}
	}
}

func TestASecondSignalKillsTheGoTestAtOnce(t *testing.T) {
	if os.Getenv(sleeperEnv) != "" {
		killGrace = time.Minute
		runMutateOnTheFixture()
	}
	interruptTheRunningTest(t, sleeperFixture(onTheBaseline, ignoreSIGINTImports, ignoreSIGINT), "TestASecondSignalKillsTheGoTestAtOnce", syscall.SIGTERM, syscall.SIGTERM)
}

// interrupted is what interruptTheFixture saw: the GOTMPDIR the go test
// ran under, and how long mutate took to exit after the last signal.
type interrupted struct {
	gotmp string
	took  time.Duration
}

// interruptTheRunningTest writes the fixture, sends mutate each signal,
// 300ms apart, once the fixture's test binary is running, and checks the
// run ended as an interrupt and nothing else.
func interruptTheRunningTest(t *testing.T, fixtureTest, name string, sigs ...syscall.Signal) interrupted {
	t.Helper()
	return interruptTheFixture(t, writeGuardFixture(t, fixtureTest), name, sigs...)
}

func interruptTheFixture(t *testing.T, fixture, name string, sigs ...syscall.Signal) interrupted {
	t.Helper()
	gotmp := t.TempDir()
	command, output := startMutateIn(t, fixture, name, sleeperEnv+"=1", "GOTMPDIR="+gotmp)
	pid := testBinaryPid(t, command, output, fixture)
	for i, sig := range sigs {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}
		if err := command.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
	}
	signalled := time.Now()
	err := waitExited(t, command, output, 30*time.Second)
	took := time.Since(signalled)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("interrupted run ended with %v, want exit 130\n%s", err, output.String())
	}
	for end := time.Now().Add(10 * time.Second); processAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the test binary (pid %d) is still running after mutate exited\n%s", pid, output.String())
		}
	}
	interruptedCleanly(t, fixture, output.String())
	return interrupted{gotmp: gotmp, took: took}
}

func interruptedCleanly(t *testing.T, fixture, output string) {
	t.Helper()
	if b, _ := os.ReadFile(filepath.Join(fixture, "guard.go")); string(b) != interruptGuard {
		t.Errorf("the interrupt left the mutant on disk:\n%s", b)
	}
	for _, wrong := range []string{"harness problem", "did not finish", "not green", "context canceled", "signal: "} {
		if strings.Contains(output, wrong) {
			t.Errorf("the interrupted run printed %q:\n%s", wrong, output)
		}
	}
}

// noWorkDirLeft checks go test removed its work directory, which it does
// only when it is stopped with SIGINT rather than killed.
func noWorkDirLeft(t *testing.T, gotmp string) {
	t.Helper()
	if left, _ := os.ReadDir(gotmp); len(left) > 0 {
		t.Errorf("go test left %d entries in its GOTMPDIR, e.g. %s", len(left), left[0].Name())
	}
}

// testBinaryPid waits for the fixture's test binary to write its pid; a
// failed test kills it if it still runs, a passing one has seen it exit.
func testBinaryPid(t *testing.T, command *exec.Cmd, output *strings.Builder, fixture string) int {
	t.Helper()
	pidFile := filepath.Join(fixture, "testpid")
	waitForFile(t, command, output, pidFile)
	raw, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatalf("pid file %q: %v\n%s", raw, err, output.String())
	}
	t.Cleanup(func() {
		if t.Failed() && processAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid
}

func waitForFile(t *testing.T, command *exec.Cmd, output *strings.Builder, path string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			_ = command.Process.Kill()
			_ = command.Wait()
			t.Fatalf("the mutant's test never started\n%s", output.String())
		}
	}
}

func waitExited(t *testing.T, command *exec.Cmd, output *strings.Builder, limit time.Duration) error {
	t.Helper()
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	select {
	case err := <-exited:
		return err
	case <-time.After(limit):
		_ = command.Process.Kill()
		<-exited
		t.Fatalf("mutate was still running %s after SIGTERM: it waited for its go test instead of stopping it\n%s", limit, output.String())
		return nil
	}
}

// processAlive treats a zombie as gone: once killed, a test binary whose
// parent died waits for whoever adopts it to reap it.
func processAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) == 0 || fields[0] != "Z"
}

func TestSignalRightAfterTheLockLeavesNoLock(t *testing.T) {
	if os.Getenv("GOFASTR_MUTATE_TEST_LOCKSIG") != "" {
		lockTaken = func() {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			time.Sleep(time.Second)
		}
		flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
		os.Args = []string{"mutate", "."}
		os.Exit(run())
	}
	fixture := writeGuardFixture(t, interruptGuardTest)
	command, output := startMutateIn(t, fixture, "TestSignalRightAfterTheLockLeavesNoLock", "GOFASTR_MUTATE_TEST_LOCKSIG=1")
	err := command.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("run signalled right after locking ended with %v, want exit 130\n%s", err, output.String())
	}
	if _, err := os.Stat(filepath.Join(fixture, ".mutate.lock")); err == nil {
		t.Errorf("a signal right after the lock was taken left it behind\n%s", output.String())
	}
	if strings.Contains(output.String(), "did not finish") {
		t.Errorf("the cancelled baseline was reported as one that ran too long:\n%s", output.String())
	}
}

// hangingGo puts a go on PATH that, when its arguments start with hang,
// starts a sleep child, writes the sleep's pid to the returned marker and
// waits, and runs the real go otherwise; the child holds the output pipe
// whenever the test cancels, and is killed when the test ends.
func hangingGo(t *testing.T, hang string) string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	script := "#!/bin/sh\ncase \"$*\" in '" + hang + "'*) ;; *) exec '" + real + "' \"$@\" ;; esac\n" +
		"sleep 60 &\necho \"$!\" > '" + marker + "'\nwait\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() { killMarked(marker) })
	return marker
}

// killMarked kills the sleep whose pid the fake go wrote and removes the
// marker, so the next call waits for a fresh one.
func killMarked(marker string) {
	if raw, err := os.ReadFile(marker); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	_ = os.Remove(marker)
}

func TestASignalStopsARunningGoList(t *testing.T) {
	calls := map[string]func(context.Context) error{
		"packageFiles": func(ctx context.Context) error { _, _, err := packageFiles(ctx, "."); return err },
		"moduleDir":    func(ctx context.Context) error { _, err := moduleDir(ctx, "."); return err },
	}
	marker := hangingGo(t, "list")
	for name, call := range calls {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- call(ctx) }()
		waitForMarker(t, marker)
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s cancelled mid go list returned no error", name)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not return within 20s of a signal while go list ran", name)
		}
		killMarked(marker)
	}
}

func waitForMarker(t *testing.T, marker string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
	}
	t.Fatalf("the fake go list never started (%s)", marker)
}

func TestASignalDuringModuleDirLeavesNoLock(t *testing.T) {
	if os.Getenv("GOFASTR_MUTATE_TEST_LISTSIG") != "" {
		flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
		os.Args = []string{"mutate", "."}
		os.Exit(run())
	}
	fixture := writeGuardFixture(t, interruptGuardTest)
	marker := hangingGo(t, "list -m")
	command, output := startMutateIn(t, fixture, "TestASignalDuringModuleDirLeavesNoLock", "GOFASTR_MUTATE_TEST_LISTSIG=1")
	waitForMarker(t, marker)
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := waitExited(t, command, output, 20*time.Second)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("run signalled during go list -m ended with %v, want exit 130\n%s", err, output.String())
	}
	if _, err := os.Stat(filepath.Join(fixture, ".mutate.lock")); err == nil {
		t.Errorf("a signal during go list -m left the lock behind\n%s", output.String())
	}
}
