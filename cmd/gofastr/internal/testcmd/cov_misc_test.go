package testcmd

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// ── test_cmd.go ───────────────────────────────────────────────────────

func TestColorizeTestLineAllBranches(t *testing.T) {
	var p, f int
	clitest.CovT_withTTY(func() {
		lines := []string{
			"=== RUN   TestX",
			"--- PASS: TestX (0.00s)",
			"--- FAIL: TestY (0.00s)",
			"ok  pkg 0.1s",
			"FAIL pkg",
			"PASS",
			"random line",
		}
		for _, l := range lines {
			_ = colorizeTestLine(l, &p, &f)
		}
	})
	if p != 1 || f != 1 {
		t.Fatalf("pass=%d fail=%d", p, f)
	}
}

// go test -v writes one space after "--- PASS:"; the mark replaces the prefix.
func TestColorizeTestLineDropsTheResultPrefix(t *testing.T) {
	var p, f int
	for line, want := range map[string]string{
		"--- PASS: TestX (0.00s)": "  ✓ TestX (0.00s)",
		"--- FAIL: TestY (0.01s)": "  ✗ TestY (0.01s)",
	} {
		if got := colorizeTestLine(line, &p, &f); got != want {
			t.Errorf("colorizeTestLine(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestRunTestScrubsChildStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake Go command uses a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
printf '%s\n' '--- PASS: TestX (0.00s)'
printf 'log \033]52;c;cHduZWQ=\007 \033[2J line\n'
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunTest(nil) })
	})
	if code != -1 {
		t.Fatalf("exit %d, want none: %q", code, out)
	}
	if strings.ContainsAny(out, "\x1b\a") {
		t.Errorf("a control byte from the child's stdout reached the terminal: %q", out)
	}
	if !strings.Contains(out, "line") {
		t.Errorf("the scrubbed line lost its text: %q", out)
	}
}

func TestRunTestUnknownFlagExitsTwo(t *testing.T) {
	var code int
	clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunTest([]string{"--count=1"}) })
	})
	if code != 2 {
		t.Errorf("exit %d, want 2 for a usage error", code)
	}
}

// gofastr test read only --run=, --bench=, --timeout= and three bare
// flags, dropped everything else and always ran ./..., so
// `gofastr test --run TestFoo` or `gofastr test ./pkg` ran the whole
// suite (2026-10-27 G7).
func TestTestArgsKeepPackagesAndRefuseUnknown(t *testing.T) {
	for _, tc := range []struct {
		in      []string
		want    []string
		wantErr string
	}{
		{nil, []string{"test", "./...", "-v"}, ""},
		{[]string{"./pkg", "./other/..."}, []string{"test", "./pkg", "./other/...", "-v"}, ""},
		{[]string{"--run", "TestFoo", "./pkg"}, []string{"test", "./pkg", "-v", "-run", "TestFoo"}, ""},
		{[]string{"--run=TestFoo", "--race", "--timeout", "5m"}, []string{"test", "./...", "-v", "-run", "TestFoo", "-race", "-timeout", "5m"}, ""},
		{[]string{"--bench=.", "--cover", "--short"}, []string{"test", "./...", "-v", "-bench", ".", "-cover", "-short"}, ""},
		{[]string{"--count=1"}, nil, "unknown flag --count"},
		{[]string{"-run", "X"}, nil, "unknown flag -run"},
		{[]string{"--run"}, nil, "--run needs a value"},
		{[]string{"--run", "--race"}, nil, "--run needs a value"},
	} {
		got, err := goTestArgs(tc.in)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%q: err = %v, want %q", tc.in, err, tc.wantErr)
			}
			continue
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
