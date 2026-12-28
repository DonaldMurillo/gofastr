//go:build linux

package framework

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestResourceLimitProbeReservesItsThreads(t *testing.T) {
	for name, env := range map[string][]string{
		"allocating child": {probeMemHogEnv + "=" + strconv.Itoa(64<<20)},
		"probe body":       {"GOFASTR_PROBE_FD_LIMIT=20000", "GOFASTR_PROBE_PID_LIMIT=1", "GOFASTR_PROBE_MEM_LIMIT=1"},
	} {
		t.Run(name, func(t *testing.T) {
			env = append(env, "GOMAXPROCS=1", probeEnvName+"="+strconv.Itoa(int(ProbeResourceLimits)))
			if most, want := mostThreadsOfChild(t, env), 2+probeSpareThreads; most < want {
				t.Errorf("ran on %d threads, want at least %d: at a full limit Go cannot start the ones it lacks, and aborts", most, want)
			}
		})
	}
}

func mostThreadsOfChild(t *testing.T, env []string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	most := 0
	for {
		tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", cmd.Process.Pid))
		most = max(most, len(tasks))
		select {
		case err := <-exited:
			if err != nil {
				t.Fatal(err)
			}
			return most
		default:
		}
	}
}

func TestSpareThreadsAreEnoughAtAFullLimit(t *testing.T) {
	if raceEnabled {
		t.Skip("-race build: ThreadSanitizer needs data mappings of its own")
	}
	const child = "GOFASTR_TEST_FULL_LIMIT"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("with no thread left to create: %v\n%s", err, out)
		}
		return
	}
	// The probe has one goroutine in a system call at a time.
	var pipes [3][2]int
	for i := range pipes {
		if err := syscall.Pipe(pipes[i][:]); err != nil {
			t.Fatal(err)
		}
	}
	keepSpareThreads()
	time.Sleep(100 * time.Millisecond)
	if tasks, err := os.ReadDir("/proc/self/task"); err != nil || len(tasks) < 2+probeSpareThreads {
		t.Fatalf("%d threads once the reserving goroutines ended (%v), want at least %d kept", len(tasks), err, 2+probeSpareThreads)
	}
	var before syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &before); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Max: before.Max}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, p := range pipes {
		wg.Go(func() { _, _ = syscall.Read(p[0], make([]byte, 1)) })
	}
	time.Sleep(100 * time.Millisecond)
	for _, p := range pipes {
		_ = syscall.Close(p[1])
	}
	wg.Wait()
	// A -cover run allocates its report after the test returns.
	if err := syscall.Setrlimit(syscall.RLIMIT_DATA, &before); err != nil {
		t.Fatal(err)
	}
}
