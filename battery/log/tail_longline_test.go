package log

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLineCappedAppliesLimitAtEOF(t *testing.T) {
	for _, terminator := range []string{"", "\n"} {
		for _, size := range []int{5, 6} {
			line, err := readLineCapped(bufio.NewReader(strings.NewReader(strings.Repeat("x", size)+terminator)), 5)
			if err != nil && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if (line == nil) != (size > 5) {
				t.Errorf("size=%d terminator=%q: line=%q, want skipped=%v", size, terminator, line, size > 5)
			}
		}
	}
}

// TestTailFileSkipsOverlongLine pins that one log line past the reader's
// 1 MiB cap is skipped, not fatal. The fanout does not cap an entry's
// size (an app can log a large attr), and bufio.Scanner stops the whole
// scan with ErrTooLong on such a line, so log_filter's historical=true
// read returned nothing at all, the error swallowed, for as long as that
// line sat inside the tail window.
func TestTailFileSkipsOverlongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	huge := `{"msg":"huge","blob":"` + strings.Repeat("x", 2<<20) + `"}`
	content := `{"msg":"before"}` + "\n" + huge + "\n" + `{"msg":"after1"}` + "\n" + `{"msg":"after2"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _, err := tailFileWithWindow(t.Context(), path, 10, int64(len(content)), keepAll)
	if err != nil {
		t.Fatalf("tail: %v", err)
	}
	var msgs []string
	for _, e := range entries {
		m, _ := e["msg"].(string)
		msgs = append(msgs, m)
	}
	if got := strings.Join(msgs, ","); got != "before,after1,after2" {
		t.Errorf("entries = %q, want before,after1,after2 (the overlong line skipped)", got)
	}
}

// A caller that hung up stops a search of the whole file.
func TestTailFileStopsWhenTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, content := range map[string]string{
		"whole line":          `{"msg":"a"}` + "\n",
		"one unfinished line": strings.Repeat("x", 3<<20),
	} {
		path := filepath.Join(t.TempDir(), "server.log")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := tailFile(ctx, path, 1, 2<<20, keepAll); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: tail = %v, want context.Canceled", name, err)
		}
	}
}

func keepAll(map[string]any) bool { return true }
