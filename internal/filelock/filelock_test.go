//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows

package filelock

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// A second open file cannot take the lock until the first is closed.
func TestSecondHolderRefusedUntilClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a := open(t, path)
	if held, err := TryLock(a); !held || err != nil {
		t.Fatalf("first TryLock = %v, %v", held, err)
	}
	b := open(t, path)
	if held, err := TryLock(b); held || err != nil {
		t.Fatalf("second TryLock = %v, %v; want refused", held, err)
	}
	a.Close()
	if held, err := TryLock(b); !held || err != nil {
		t.Fatalf("TryLock after close = %v, %v", held, err)
	}
}

// Lock waits for the holder to let go, then takes the lock.
func TestLockWaitsForTheHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a := open(t, path)
	if held, err := TryLock(a); !held || err != nil {
		t.Fatalf("first TryLock = %v, %v", held, err)
	}
	b := open(t, path)
	done := make(chan error, 1)
	go func() { done <- Lock(b) }()
	select {
	case err := <-done:
		t.Fatalf("Lock returned %v while another file held the lock", err)
	case <-time.After(150 * time.Millisecond):
	}
	a.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Lock = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Lock still waiting after the holder closed")
	}
	if held, err := TryLock(open(t, path)); held || err != nil {
		t.Fatalf("TryLock after Lock = %v, %v; want refused", held, err)
	}
}

// A lock another process holds refuses TryLock here until that process lets go.
func TestHolderInAnotherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHolderProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), "FILELOCK_HOLD="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("holder process said %q, %v", line, err)
	}
	f := open(t, path)
	if held, err := TryLock(f); held || err != nil {
		t.Fatalf("TryLock while another process holds the lock = %v, %v; want refused", held, err)
	}
	stdin.Close()
	go func() { _, _ = io.Copy(io.Discard, stdout) }()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("holder process: %v", err)
	}
	if held, err := TryLock(f); !held || err != nil {
		t.Fatalf("TryLock after the holder exited = %v, %v", held, err)
	}
}

func TestHolderProcess(t *testing.T) {
	path := os.Getenv("FILELOCK_HOLD")
	if path == "" {
		t.Skip("run by TestHolderInAnotherProcess")
	}
	f := open(t, path)
	if held, err := TryLock(f); !held || err != nil {
		t.Fatalf("holder TryLock = %v, %v", held, err)
	}
	os.Stdout.WriteString("held\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}
