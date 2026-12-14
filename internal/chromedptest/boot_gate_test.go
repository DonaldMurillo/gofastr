package chromedptest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHandBootedChromeKeepsLaunchAllowance: code that boots Chrome itself
// instead of through Context must still raise chromedp's 20s DevTools
// websocket-URL read, which a websocket start waits on. Under parallel
// package load a cold Chrome on a CI runner misses it: the test fails with
// "websocket url timeout reached" (core-ui/ownstyle, PR #482) while
// asserting nothing. It reads every .go file, not only tests: the axe gate, the eval
// runner and the PDF battery boot Chrome from library code. This
// package's own launcher is left out; its tests cover it directly.
//
//gofastr:test-reads *_test.go importers:github.com/chromedp/chromedp
func TestHandBootedChromeKeepsLaunchAllowance(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipUnscannedDir(root, path, d.Name())
		}
		lacks, err := goFileLacksLaunchAllowance(path)
		if lacks {
			bad = append(bad, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Errorf("%s boots Chrome on chromedp's short start waits: use chromedptest.Context, or pass chromedp.WSURLReadTimeout and chromedp.StartTimeout to the allocator that starts Chrome", p)
	}
}

// TestLibraryChromeStartIsBounded: library code that boots Chrome bounds
// the start with StartWithin, or is listed in startUnderDeadline. Over the pipe transport chromedp waits for Chrome's first answer with
// no limit, so a Chrome that starts and never answers would hang the a11y
// audit or the eval runner forever.
//
//gofastr:test-reads importers:github.com/chromedp/chromedp
func TestLibraryChromeStartIsBounded(t *testing.T) {
	bad, err := libraryFilesWithUnboundedStart(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Errorf("%s starts Chrome with no limit on the wait: start it with chromedptest.StartWithin", p)
	}
	for p := range startUnderDeadline {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("startUnderDeadline lists %s, which is gone: %v", p, err)
		}
	}
}

// libraryFilesWithUnboundedStart walks root for non-test Go files, outside
// startUnderDeadline, that boot Chrome without StartWithin.
func libraryFilesWithUnboundedStart(root string) ([]string, error) {
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipUnscannedDir(root, path, d.Name())
		}
		lacks, err := libraryFileLacksStartBound(path)
		if lacks {
			bad = append(bad, path)
		}
		return err
	})
	return bad, err
}

// libraryFileLacksStartBound reports whether path is a non-test Go file,
// not listed in startUnderDeadline, that boots Chrome without StartWithin.
func libraryFileLacksStartBound(path string) (bool, error) {
	if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
		return false, nil
	}
	if _, ok := startUnderDeadline[filepath.ToSlash(path)]; ok {
		return false, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return lacksStartBound(string(src)), nil
}

// startUnderDeadline lists library files whose Chrome lives entirely
// under a context deadline, which kills Chrome with it, so a hung start
// ends there. Keys are paths from this package's directory.
var startUnderDeadline = map[string]string{
	"../../battery/print/chromepdf/chromepdf.go": "each render, start included, runs under opts.Timeout and Chrome exits with it",
}

// lacksStartBound reports whether a file boots Chrome more times than it
// starts one through StartWithin.
func lacksStartBound(src string) bool {
	return strings.Count(src, "chromedp.NewExecAllocator(") > strings.Count(src, "StartWithin(")
}

// skipUnscannedDir answers filepath.SkipDir for a directory the gate
// does not read, and nil for one it walks into.
func skipUnscannedDir(root, path, name string) error {
	// Hidden and "_" directories are tooling state and scratch
	// packages; Go skips the same ones.
	if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
		return filepath.SkipDir
	}
	switch name {
	case "node_modules", "dist", "testdata":
		return filepath.SkipDir
	}
	if path == filepath.Join(root, "internal", "chromedptest") {
		return filepath.SkipDir
	}
	return nil
}

// goFileLacksLaunchAllowance reports whether path is a .go file that
// boots Chrome more times than it raises the start wait.
func goFileLacksLaunchAllowance(path string) (bool, error) {
	if !strings.HasSuffix(path, ".go") {
		return false, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return lacksLaunchAllowance(string(src)), nil
}

// lacksLaunchAllowance reports whether a file boots Chrome more times
// than it raises either start wait: the websocket-URL read, and the pipe
// transport's first-answer wait, which chromedp caps at 30s since
// v0.24.8 unless chromedp.StartTimeout raises it. Counting per call, not
// per file: a file with two allocators and one allowance still has a
// call on the default.
func lacksLaunchAllowance(src string) bool {
	boots := strings.Count(src, "chromedp.NewExecAllocator(")
	return boots > strings.Count(src, "chromedp.WSURLReadTimeout(") ||
		boots > strings.Count(src, "chromedp.StartTimeout(")
}

func TestLaunchAllowanceCountsEachAllocator(t *testing.T) {
	const boot = "chromedp.NewExecAllocator(ctx, opts...)\n"
	const ws = "chromedp.WSURLReadTimeout(90*time.Second),\n"
	const start = "chromedp.StartTimeout(90*time.Second),\n"
	const allow = ws + start
	for _, tc := range []struct {
		name string
		src  string
		want bool
	}{
		{"no browser", "package x\n", false},
		{"one boot, no allowance", boot, true},
		{"one boot, allowance", allow + boot, false},
		{"two boots, one allowance", allow + boot + boot, true},
		{"two boots, two allowances", allow + boot + allow + boot, false},
		{"one boot, websocket read only", ws + boot, true},
		{"one boot, start wait only", start + boot, true},
	} {
		if got := lacksLaunchAllowance(tc.src); got != tc.want {
			t.Errorf("%s: lacksLaunchAllowance = %v, want %v", tc.name, got, tc.want)
		}
	}
}
