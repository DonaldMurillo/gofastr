//go:build unix

package semantic

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func runNonBlockingOnFIFO(t *testing.T, pipe string, fn func() error, blockedMsg string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		if f, err := os.OpenFile(pipe, os.O_WRONLY, 0); err == nil {
			_ = f.Close()
		}
		<-done
		t.Fatal(blockedMsg)
		return nil
	}
}

func TestReadCappedSkipsSwappedFIFO(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe.md")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	r := mustOpenRoot(t, dir)
	w := NewWatcher(nil, WatchOptions{PollInterval: -1})
	var skip bool
	err := runNonBlockingOnFIFO(t, pipe, func() error {
		_, s, err := w.readCapped(r, "pipe.md")
		skip = s
		return err
	}, "the open blocked on a FIFO until a writer appeared")
	mustIf(t, err != nil || !skip, "skip %v err %v; want the pipe skipped", skip, err)
}

func TestOpenDirRootRefusesFIFO(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "root")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	err := runNonBlockingOnFIFO(t, pipe, func() error {
		r, err := openDirRoot(pipe)
		if r != nil {
			_ = r.Close()
		}
		return err
	}, "opening the root blocked on a FIFO until a writer appeared")
	mustFail(t, err, "openDirRoot accepted a FIFO as a root")
}
