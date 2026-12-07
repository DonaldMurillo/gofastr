//go:build !windows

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

// Against a mutant the fixture's test records its pid, renaming it into
// place so the reader never sees an empty file, and sleeps far past the
// interrupt, so only a run that stops its go test child ends it.
const sleeperGuardTest = "package guards\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"testing\"\n\t\"time\"\n)\n\n" +
	"func TestChoose(t *testing.T) {\n\tif choose(1) != 1 || choose(-1) != 0 {\n" +
	"\t\t_ = os.WriteFile(\"testpid.tmp\", []byte(strconv.Itoa(os.Getpid())), 0o600)\n\t\t_ = os.Rename(\"testpid.tmp\", \"testpid\")\n\t\ttime.Sleep(2 * time.Minute)\n\t\tt.Fatal(\"wrong branch\")\n\t}\n}\n"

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

func startMutateIn(t *testing.T, fixture, test, env string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^"+test+"$")
	command.Dir = fixture
	command.Env = append(os.Environ(), "GOWORK=off", env+"=1")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	return command, &output
}

func TestInterruptStopsTheRunningGoTest(t *testing.T) {
	if os.Getenv("GOFASTR_MUTATE_TEST_SLEEPER") != "" {
		flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
		os.Args = []string{"mutate", "."}
		os.Exit(run())
	}
	fixture := writeGuardFixture(t, sleeperGuardTest)
	pidFile := filepath.Join(fixture, "testpid")
	command, output := startMutateIn(t, fixture, "TestInterruptStopsTheRunningGoTest", "GOFASTR_MUTATE_TEST_SLEEPER")
	waitForFile(t, command, output, pidFile)
	raw, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatalf("pid file %q: %v", raw, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = waitExited(t, command, output, 30*time.Second)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("interrupted run ended with %v, want exit 130\n%s", err, output.String())
	}
	for end := time.Now().Add(10 * time.Second); processAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the mutant's test binary (pid %d) is still running after mutate exited\n%s", pid, output.String())
		}
	}
	if b, _ := os.ReadFile(filepath.Join(fixture, "guard.go")); string(b) != interruptGuard {
		t.Errorf("the interrupt left the mutant on disk:\n%s", b)
	}
	if strings.Contains(output.String(), "harness problem") {
		t.Errorf("the killed run was reported as a harness problem:\n%s", output.String())
	}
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
	command, output := startMutateIn(t, fixture, "TestSignalRightAfterTheLockLeavesNoLock", "GOFASTR_MUTATE_TEST_LOCKSIG")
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

// hangingGo puts a go on PATH that marks the given file and sleeps when
// its arguments contain hang, and runs the real go otherwise; the sleep is
// a child, started before the marker is written, so it holds the output
// pipe whenever the test cancels and after the script is killed.
func hangingGo(t *testing.T, hang, marker string) {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *'" + hang + "'*) ;; *) exec '" + real + "' \"$@\" ;; esac\n" +
		"sleep 60 &\necho \"$!\" > '" + marker + "'\nwait\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestASignalStopsARunningGoList(t *testing.T) {
	calls := map[string]func(context.Context) error{
		"packageFiles": func(ctx context.Context) error { _, _, err := packageFiles(ctx, "."); return err },
		"moduleDir":    func(ctx context.Context) error { _, err := moduleDir(ctx); return err },
	}
	for name, call := range calls {
		marker := filepath.Join(t.TempDir(), "started")
		hangingGo(t, "list", marker)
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
	marker := filepath.Join(t.TempDir(), "started")
	hangingGo(t, "list -m", marker)
	command, output := startMutateIn(t, fixture, "TestASignalDuringModuleDirLeavesNoLock", "GOFASTR_MUTATE_TEST_LISTSIG")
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
