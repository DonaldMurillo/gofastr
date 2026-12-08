package service

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// `logs -f` follows the log path, not the file it first opened: after
// uninstall --purge removes the log and a reinstall writes a new one, it
// prints the new file's lines, not the deleted one's again.
func TestFollowReopensRecreatedLog(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "service.log")
	if err := os.WriteFile(path, []byte("old one\nold two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out lockedBuf
	go func() { _ = tailFile(&out, path, 10, true) }() // follows until the test binary exits
	time.Sleep(700 * time.Millisecond)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if err := os.WriteFile(path, []byte("new line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "new line") {
		if time.Now().After(deadline) {
			t.Fatalf("follow never printed the recreated log; got:\n%s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := strings.Count(out.String(), "old one"); n != 1 {
		t.Fatalf("the deleted log's lines printed %d times, want once:\n%s", n, out.String())
	}
}

type countedLog struct {
	logFile
	open *atomic.Int32
	once sync.Once
}

func (c *countedLog) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.logFile.Close()
}

// `logs -f` closes the log after each read, so between polls it holds no
// handle that would stop uninstall --purge deleting the log on Windows.
func TestFollowClosesTheLogBetweenReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	if err := os.WriteFile(path, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var open atomic.Int32
	counted := func(p string) (logFile, error) {
		f, err := openLog(p)
		if err != nil {
			return nil, err
		}
		open.Add(1)
		return &countedLog{logFile: f, open: &open}, nil
	}
	var out lockedBuf
	go func() { _ = followLog(&out, path, fi, counted) }() // follows until the test binary exits

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("second\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "second") {
		if time.Now().After(deadline) {
			t.Fatalf("follow never printed the appended line; got:\n%s", out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	deadline = time.Now().Add(2 * time.Second)
	for open.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("follow still holds %d handle(s) on the log between reads", open.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
