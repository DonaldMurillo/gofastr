package testcmd

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestRunTestStopsOnTruncatedOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake Go command uses a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
printf '%s\n' '--- PASS: TestChild (0.00s)'
exec /bin/sleep 30
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	original := readLines
	t.Cleanup(func() { readLines = original })
	readLines = func(r io.Reader, onLine func(string)) error {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			return err
		}
		onLine(strings.TrimSuffix(line, "\n"))
		return io.ErrUnexpectedEOF
	}

	start := time.Now()
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunTest(nil) })
	})
	if elapsed := time.Since(start); elapsed >= 15*time.Second {
		t.Errorf("truncation waited %s for the child to exit", elapsed)
	}
	if code != 1 || !strings.Contains(out, "test output truncated after 1 passed / 0 failed: unexpected EOF") {
		t.Errorf("exit %d, output %q: want a truncation failure", code, out)
	}
}

func TestReadTestLinesReturnsReadErrors(t *testing.T) {
	err := readTestLines(iotest.ErrReader(io.ErrUnexpectedEOF), func(line string) {
		t.Errorf("read a line from an empty stream: %q", line)
	})
	if err != io.ErrUnexpectedEOF {
		t.Errorf("readTestLines error = %v, want %v", err, io.ErrUnexpectedEOF)
	}
}

func TestRunTestBoundsWaitForInheritedStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake Go command uses a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
/bin/sleep 30 >/dev/null &
exit 7
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	start := time.Now()
	var code int
	clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunTest(nil) })
	})
	if elapsed := time.Since(start); elapsed >= 15*time.Second {
		t.Errorf("waited %s for a descendant to close stderr", elapsed)
	}
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
}

func TestRunTestBoundsWaitForInheritedStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake Go command uses a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
printf '%s\n' '--- PASS: TestChild (0.00s)'
printf '%s' 'final stdout'
/bin/sleep 30 2>/dev/null &
exit 7
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	start := time.Now()
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunTest(nil) })
	})
	if elapsed := time.Since(start); elapsed >= 15*time.Second {
		t.Errorf("waited %s for a descendant to close stdout", elapsed)
	}
	if code != 1 || !strings.Contains(out, "1 test(s) passed, 0 test(s) failed") || !strings.Contains(out, "final stdout") {
		t.Errorf("exit %d, output %q: want failure with the child's stdout and tally", code, out)
	}
}

// A malformed import path spells an ESC byte into `go test`'s build
// diagnostics, which arrive on the child's stderr. That copy must pass
// through the terminal scrub: the control byte never reaches the
// terminal, the message text does.
func TestRunTestScrubsChildStderr(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module stderrmod\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := "package x\n\nimport (\n\t\"testing\"\n\t\"\\x1bbad\"\n)\n\nfunc TestStderr(t *testing.T) {}\n"
	if err := os.WriteFile(filepath.Join(dir, "x_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	code := -1
	stderr := clitest.CovT_capStderr(t, func() {
		clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() { RunTest(nil) })
		})
	})
	if code != 1 {
		t.Fatalf("failing tests should exit 1, got %d: %s", code, stderr)
	}
	if strings.Contains(stderr, "\x1b") {
		t.Fatalf("raw ESC from child stderr reached the terminal: %q", stderr)
	}
	if !strings.Contains(stderr, "bad") {
		t.Fatalf("scrubbed stderr lost the diagnostic text: %q", stderr)
	}
}

func TestRunTestFlushesUnterminatedChildStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake Go command uses a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
printf 'partial\033 diagnostic' >&2
exit "$GOFASTR_TEST_CHILD_STATUS"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name      string
		childCode string
		wantExit  int
	}{
		{"success", "0", -1},
		{"failure", "7", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_TEST_CHILD_STATUS", tc.childCode)
			var code int
			stderr := clitest.CovT_capStderr(t, func() {
				clitest.CovT_capStdout(t, func() {
					code = clitest.CovT_capExit(t, func() { RunTest(nil) })
				})
			})
			if code != tc.wantExit {
				t.Errorf("exit = %d, want %d", code, tc.wantExit)
			}
			if !strings.HasPrefix(stderr, "partial diagnostic") {
				t.Errorf("stderr = %q, want scrubbed unterminated diagnostic", stderr)
			}
		})
	}
}
