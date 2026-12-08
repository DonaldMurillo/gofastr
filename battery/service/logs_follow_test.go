package service

import (
	"bytes"
	"errors"
	"io"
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

type fakeLog struct {
	fi      os.FileInfo
	statErr error
	readErr error
	data    []byte
	closed  bool
}

func (f *fakeLog) ReadAt(p []byte, off int64) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	return copy(p, f.data[off:]), io.EOF
}

func (f *fakeLog) Stat() (os.FileInfo, error) { return f.fi, f.statErr }
func (f *fakeLog) Close() error               { f.closed = true; return nil }

// statNew writes a ten-byte file named name in dir and returns its info.
func statNew(t *testing.T, dir, name string) os.FileInfo {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// opens returns an opener that gives log, or fails with err when set.
func opens(log *fakeLog, err error) func(string) (logFile, error) {
	return func(string) (logFile, error) {
		if err != nil {
			return nil, err
		}
		return log, nil
	}
}

// readFrom reads only the file cur describes: a log replaced between the
// follow's Stat and its open, an open or Stat that fails, gives no data,
// and a failed read is an error. Whatever it opened, it closes.
func TestReadFromRejectsAnotherFile(t *testing.T) {
	dir := t.TempDir()
	a, b := statNew(t, dir, "a.log"), statNew(t, dir, "b.log")
	readFails := errors.New("read failed")
	cases := []struct {
		name    string
		log     *fakeLog
		openErr error
		wantErr error
	}{
		{name: "replaced log", log: &fakeLog{fi: b, data: []byte("0123456789")}},
		{name: "open fails", openErr: os.ErrNotExist},
		{name: "stat fails", log: &fakeLog{fi: a, statErr: errors.New("stat failed")}},
		{name: "read fails", log: &fakeLog{fi: a, readErr: readFails}, wantErr: readFails},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readFrom(opens(c.log, c.openErr), "service.log", a, 4, 10)
			if !errors.Is(err, c.wantErr) || len(got) != 0 {
				t.Fatalf("readFrom = %q, %v; want nothing, %v", got, err, c.wantErr)
			}
			if c.log != nil && !c.log.closed {
				t.Fatal("readFrom left the file it opened open")
			}
		})
	}
	// The same file reads from the offset to the size.
	same := &fakeLog{fi: a, data: []byte("0123456789")}
	got, err := readFrom(opens(same, nil), "service.log", a, 4, 10)
	if err != nil || string(got) != "456789" || !same.closed {
		t.Fatalf("readFrom = %q, %v, closed %v; want \"456789\", nil, true", got, err, same.closed)
	}
}
