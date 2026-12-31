//gofastr:test-reads examples/

package devcmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

const cleanMain = "package main\n\nfunc main() {}\n"

func devReport(t *testing.T, n int) *contracts.Report {
	t.Helper()
	rule, ok := contracts.LookupRule(contracts.RuleUnguardedMutation)
	if !ok {
		t.Fatal("rule missing from catalog")
	}
	r := &contracts.Report{FailOn: contracts.SeverityWarn}
	for i := range n {
		r.Diagnostics = append(r.Diagnostics, contracts.Diagnostic{
			RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability,
			Severity: contracts.SeverityWarn, File: "main.go", Line: i + 1, Message: "unguarded mutation",
		})
	}
	return r
}

func waitWatchIdle(t *testing.T, w *devContractWatch) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		w.mu.Lock()
		running := w.running
		w.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("contract analysis never finished")
		}
	}
}

func captureWatch(t *testing.T, w *devContractWatch) string {
	t.Helper()
	return clitest.CovT_capStdout(t, w.analyse)
}

func writeWatchTree(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.26\n",
		"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/framework\"\n\nfunc main() {\n\tapp := framework.NewApp()\n\tapp.Router().Get(\"/users/:id\", nil)\n}\n",
	}
	for name, body := range extra {
		files[name] = body
	}
	for name, body := range files {
		writeDevFile(t, filepath.Join(dir, name), body)
	}
	return dir
}

func TestDevSummaryIsCompactAndActionable(t *testing.T) {
	out := NewDevContractWatch(".").Summarise(devReport(t, 2))
	rule, _ := contracts.LookupRule(contracts.RuleUnguardedMutation)
	for _, want := range []string{contracts.RuleUnguardedMutation, "main.go:1", "--explain"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, rule.Why) {
		t.Errorf("dev summary inlined full Why:\n%s", out)
	}
}

func TestDevSummaryCapsTheWall(t *testing.T) {
	out := NewDevContractWatch(".").Summarise(devReport(t, devContractMaxLines+5))
	lines := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, contracts.RuleUnguardedMutation) {
			lines++
		}
	}
	if lines != devContractMaxLines || !strings.Contains(out, "5 more") {
		t.Errorf("printed %d findings, want %d with truncation notice:\n%s", lines, devContractMaxLines, out)
	}
}

func TestDevWatchDoesNotOverlapRuns(t *testing.T) {
	w := NewDevContractWatch(t.TempDir())
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
	w.Run()
	w.mu.Lock()
	still := w.running
	w.mu.Unlock()
	if !still {
		t.Error("in-flight run cleared by concurrent Run")
	}
}

func TestDevWatchIsConcurrencySafe(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module example.com/dev\n\ngo 1.26\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), cleanMain)
	w := NewDevContractWatch(dir)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); w.Run() }()
	}
	wg.Wait()
	waitWatchIdle(t, w)
}

func TestWatcherReportsAnUnreadableTree(t *testing.T) {
	w := NewDevContractWatch(filepath.Join(t.TempDir(), "does-not-exist"))
	if out := captureWatch(t, w); !strings.Contains(out, "contracts") || !strings.Contains(out, "does-not-exist") {
		t.Errorf("unreadable tree swallowed:\n%s", out)
	}
	if again := captureWatch(t, w); again != "" {
		t.Errorf("failure reprinted:\n%s", again)
	}
}

func TestWatcherReportsACorruptBaseline(t *testing.T) {
	dir := writeWatchTree(t, map[string]string{contracts.BaselineFileName: "{ not json"})
	rel := "./" + filepath.Base(dir)
	for _, tc := range []struct{ name, cwd, root, path string }{
		{"current directory", dir, ".", contracts.BaselineFileName},
		{"absolute root", "", dir, filepath.Join(dir, contracts.BaselineFileName)},
		{"trailing slash", "", dir + "/", filepath.Join(dir, contracts.BaselineFileName)},
		{"explicit relative root", filepath.Dir(dir), rel, rel + "/" + contracts.BaselineFileName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cwd != "" {
				t.Chdir(tc.cwd)
			}
			out := captureWatch(t, NewDevContractWatch(tc.root))
			if !strings.Contains(filepath.ToSlash(out), "parse baseline "+filepath.ToSlash(tc.path)) || strings.Contains(out, "GOFASTR1002") {
				t.Errorf("unexpected baseline output for %s:\n%s", tc.path, out)
			}
		})
	}
}

func TestWatcherSaysWhenTheChangedSetIsUnavailable(t *testing.T) {
	dir := writeWatchTree(t, nil)
	for _, args := range [][]string{{"init"}, {"add", "."}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v unavailable: %v\n%s", args, err, msg)
		}
	}
	if out := captureWatch(t, NewDevContractWatch(dir)); !strings.Contains(out, "GOFASTR1002") || !strings.Contains(out, "whole tree") {
		t.Errorf("unexpected fallback output:\n%s", out)
	}
}

func TestDevSummaryOffersTheFixOnlyWhenOneExists(t *testing.T) {
	w := NewDevContractWatch(".")
	if strings.Contains(w.Summarise(devReport(t, 1)), "--fix") {
		t.Error("offered fix for unfixable rule")
	}
	r := devReport(t, 1)
	r.Diagnostics = append(r.Diagnostics, contracts.Diagnostic{
		RuleID: contracts.RuleNonUppercaseVerb, Severity: contracts.SeverityError, File: "main.go", Line: 9,
		Message: "lowercase method", Fix: &contracts.SuggestedFix{Edits: []contracts.TextEdit{{File: "main.go", Start: 0, End: 1, New: `"POST"`}}},
	})
	if out := w.Summarise(r); !strings.Contains(out, "--rule "+contracts.RuleNonUppercaseVerb+" --fix") {
		t.Errorf("missing rule-scoped fix:\n%s", out)
	}
}

func TestWatcherPrintsAReportOnceAndAnnouncesClean(t *testing.T) {
	dir := writeWatchTree(t, nil)
	w := NewDevContractWatch(dir)
	if out := captureWatch(t, w); !strings.Contains(out, "GOFASTR1002") {
		t.Fatalf("no finding:\n%s", out)
	}
	if again := captureWatch(t, w); again != "" {
		t.Errorf("unchanged report printed again:\n%s", again)
	}
	writeDevFile(t, filepath.Join(dir, "main.go"), cleanMain)
	if out := captureWatch(t, w); !strings.Contains(out, "contracts: clean") {
		t.Errorf("clean not announced:\n%s", out)
	}
	if again := captureWatch(t, w); again != "" {
		t.Errorf("clean announced twice:\n%s", again)
	}
}

func TestWatcherNeverCallsAnIncompleteReportClean(t *testing.T) {
	for name, tc := range map[string]struct{ file, body, want string }{
		"analyzer error": {contracts.SEOFile, `{"version":99}`, "not checked: seo: invalid " + contracts.SEOFile},
		"unparsed file":  {"broken.go", "package main\nfunc {", "not checked: 1 file(s) could not be read or parsed"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeWatchTree(t, nil)
			w := NewDevContractWatch(dir)
			if out := captureWatch(t, w); !strings.Contains(out, "GOFASTR1002") {
				t.Fatalf("no finding:\n%s", out)
			}
			writeDevFile(t, filepath.Join(dir, "main.go"), cleanMain)
			writeDevFile(t, filepath.Join(dir, tc.file), tc.body)
			if out := captureWatch(t, w); strings.Contains(out, "contracts: clean") || !strings.Contains(out, "did not finish") || !strings.Contains(out, tc.want) {
				t.Errorf("incomplete report:\n%s", out)
			}
		})
	}
}

func TestWatcherNarrowsToChangedFiles(t *testing.T) {
	dir := writeWatchTree(t, nil)
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.email=dev@example.com", "-c", "user.name=dev"}, args...)...)
		cmd.Dir = dir
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v unavailable: %v\n%s", args, err, msg)
		}
	}
	git("init")
	git("add", ".")
	git("commit", "-m", "base")
	w := NewDevContractWatch(dir)
	if out := captureWatch(t, w); strings.Contains(out, "GOFASTR1002") {
		t.Fatalf("unchanged file finding reported:\n%s", out)
	}
	src := must(os.ReadFile(filepath.Join(dir, "main.go")))(t)
	writeDevFile(t, filepath.Join(dir, "main.go"), string(src)+"\n// edited\n")
	if out := captureWatch(t, w); !strings.Contains(out, "GOFASTR1002") {
		t.Errorf("changed file finding missed:\n%s", out)
	}
}

func TestDevSummaryScrubsRepoText(t *testing.T) {
	r := devReport(t, 1)
	r.Diagnostics[0].File = "evil\x1b[2J.go"
	r.Diagnostics[0].Message = "msg \x1b]52;c;cHduZWQ=\a\u009b31m"
	if out := NewDevContractWatch(".").Summarise(r); strings.ContainsAny(out, "\x1b\a\u009b") {
		t.Errorf("control byte reached summary: %q", out)
	}
}

func TestDevWatchRunsTrailingSave(t *testing.T) {
	root := must(filepath.EvalSymlinks(t.TempDir()))(t)
	source := filepath.Join(root, "main.go")
	writeDevFile(t, source, "package main\n")
	watch := NewDevContractWatch(root)
	analyzer := contracts.Analyzers()[0]
	original := analyzer.Run
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	var runs atomic.Int32
	observed := make(chan string, 4)
	analyzer.Run = func(pass *contracts.Pass) ([]contracts.Diagnostic, error) {
		if pass.Root != root {
			return original(pass)
		}
		content, err := os.ReadFile(source)
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		observed <- string(content)
		return nil, err
	}
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); waitWatchIdle(t, watch); analyzer.Run = original })
	watch.Run()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("analysis never started")
	}
	latest := "package main\nvar latest = true\n"
	writeDevFile(t, source, latest)
	for range 8 {
		watch.Run()
	}
	releaseOnce.Do(func() { close(release) })
	waitWatchIdle(t, watch)
	<-observed
	if runs.Load() != 2 || <-observed != latest {
		t.Fatalf("trailing save mismatch: runs=%d", runs.Load())
	}
}

func TestMain(m *testing.M) { clitest.Main(m) }

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func writeDevFile(t *testing.T, path, content string) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	noErr(t, os.WriteFile(path, []byte(content), 0o644))
}

func devEnvMap(env []string) map[string]string {
	out := map[string]string{}
	for _, pair := range env {
		if k, v, ok := strings.Cut(pair, "="); ok {
			out[k] = v
		}
	}
	return out
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM on windows: the app is killed at once there")
	}
}

func startReaped(t *testing.T, c *exec.Cmd) <-chan error {
	t.Helper()
	if err := c.Start(); err != nil {
		t.Skipf("cannot start %s: %v", c.Path, err)
	}
	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()
	return waited
}

func runBuildAndServeCap(t *testing.T, dir, pkg, addr string, rt *isolation.Runtime, noA11y bool, h *devHold) (out string, ok bool, mu *sync.Mutex, cmd **exec.Cmd) {
	t.Helper()
	var m sync.Mutex
	var c *exec.Cmd
	out = clitest.CovT_capOutput(t, func() {
		ok = buildAndServe(dir, pkg, addr, rt, &m, &c, noA11y, h, nil)
	})
	return out, ok, &m, &c
}

func TestScanModTimesAndChanged(t *testing.T) {
	dir := t.TempDir()
	empty := ScanModTimes(dir)
	writeDevFile(t, filepath.Join(dir, "a.go"), "package x\n")
	writeDevFile(t, filepath.Join(dir, ".git", "b.go"), "package x\n")
	prev := ScanModTimes(dir)
	if len(prev) != 1 || !Changed(empty, prev) || Changed(prev, ScanModTimes(dir)) {
		t.Fatalf("unexpected scan/changed: %v", prev)
	}
	writeDevFile(t, filepath.Join(dir, "c.go"), "package x\n")
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("adding a file should be detected")
	}
	m1 := map[string]time.Time{"x": time.Unix(1, 0)}
	if !Changed(m1, map[string]time.Time{"x": time.Unix(2, 0)}) || !Changed(m1, map[string]time.Time{"y": time.Unix(1, 0)}) {
		t.Fatal("mod time or renamed key not detected")
	}
}

func TestKillServerNilAndProcess(t *testing.T) {
	var mu sync.Mutex
	var cmd *exec.Cmd
	KillServer(&mu, &cmd)
	cmd = exec.Command("sleep", "30")
	startReaped(t, cmd)
	KillServer(&mu, &cmd)
	if cmd != nil {
		t.Fatal("KillServer should nil out cmd")
	}
}

func TestBuildAndServeBuildsAndStarts(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport (\"os\"; \"strings\")\nfunc main() { _ = os.WriteFile(\"started\", []byte(os.Getenv(\"GOFASTR_DEV\")+\" \"+os.Getenv(\"PORT\")+\" \"+strings.Join(os.Args[1:], \" \")), 0o644) }\n")
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("buildAndServe should succeed for valid main package")
	}
	must(os.Stat(DevServerBinaryPath(rt)))(t)
	var got []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(dir, "started")); err == nil && len(b) > 0 {
			got = b
			break
		}
	}
	if string(got) != "1 localhost:0 --addr localhost:0" {
		t.Fatalf("child saw %q", got)
	}
}

func TestBuildAndServeBuildFails(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nthis is not go\n")
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	rt := must(isolation.Resolve(dir))(t)
	if _, ok, _, _ := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil); ok {
		t.Fatal("buildAndServe should return false on build failure")
	}
}

func TestDesktopRunEnvConstruction(t *testing.T) {
	env := BuildDevChildEnv([]string{"GOFASTR_DEV=0", "HOME=/x"}, "")
	if len(env) != 2 || env[0] != "GOFASTR_DEV=1" || env[1] != "HOME=/x" || strings.HasPrefix(env[len(env)-1], "PORT=") {
		t.Fatalf("env = %v", env)
	}
}

func TestDevRebuildBlocksOnA11yFindings(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	rt := must(isolation.Resolve(root))(t)
	var mu sync.Mutex
	var cmd *exec.Cmd
	if buildAndServe(root, ".", "localhost:0", rt, &mu, &cmd, false, nil, nil) {
		t.Fatal("buildAndServe started a server despite a11y findings")
	}
}

func TestDevA11yGateSkippedWithNoA11y(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	if !devA11yGate(root, true, io.Discard) {
		t.Fatal("--no-a11y must skip gate")
	}
	if devA11yGate(root, false, io.Discard) {
		t.Fatal("gate must block without --no-a11y")
	}
}

func TestDevSandboxGateIgnoresNoA11y(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.ui.go": "package app\n\nfunc render() { go func() {}() }\n"})
	var mu sync.Mutex
	var cmd *exec.Cmd
	out := &holdOutput{}
	var ok bool
	clitest.CovT_capOutput(t, func() { ok = buildGatesAndBinary(root, ".", nil, &mu, &cmd, true, out, nil) })
	if ok || !strings.Contains(out.String(), "screen.ui.go") {
		t.Fatalf("sandbox gate failed: ok=%v out=%s", ok, out.String())
	}
}

func TestParseDevFlagsRefusesBadAddr(t *testing.T) {
	for _, args := range [][]string{
		{"-p", "abc"}, {"-p", "99999"}, {"-p=-1"}, {"-p="}, {"--addr=localhost:"},
		{"--addr", "localhost:http"}, {"--addr", "localhost"}, {"--addr", "70000"}, {"--addr="},
	} {
		if addr, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err == nil {
			t.Errorf("parseDevFlags(%q) accepted addr %q", args, addr)
		}
	}
	for _, args := range [][]string{{"-p", "0"}, {"-p", "65535"}, {"--addr", "9000"}, {"--addr", ":9000"}, {"--addr", "[::1]:9000"}, {"--addr", "127.0.0.1:9000"}} {
		if _, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err != nil {
			t.Errorf("parseDevFlags(%q): %v", args, err)
		}
	}
}

func TestDevRefusesMissingDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	writeDevFile(t, file, "")
	for _, dir := range []string{filepath.Join(t.TempDir(), "missing"), file} {
		type res struct {
			code int
			out  string
		}
		done := make(chan res, 1)
		go func() {
			var r res
			r.out = clitest.CovT_capOutput(t, func() {
				r.code = clitest.CovT_capExit(t, func() { RunDev([]string{"--dir", dir, "-p", "0", "--no-a11y"}) })
			})
			done <- r
		}()
		select {
		case r := <-done:
			if r.code != 1 || !strings.Contains(r.out, dir) || strings.Contains(r.out, "Dev server with hot reload") || (dir == file && !strings.Contains(r.out, "is not a directory")) {
				t.Errorf("dev --dir %s: exit=%d out=%s", dir, r.code, r.out)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("dev --dir %s is still running", dir)
		}
	}
}

func TestScanModTimesPicksUpAllAssetTypes(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"main.go": "package main", "app.js": "// JS", "theme.css": "/* CSS */", "index.html": "<html></html>", "llm.md": "# doc",
	} {
		writeDevFile(t, filepath.Join(dir, name), body)
	}
	result := ScanModTimes(dir)
	if len(result) != 5 {
		t.Fatalf("scanModTimes found %d files, want 5: %+v", len(result), result)
	}
	resolved := must(filepath.EvalSymlinks(dir))(t)
	expected := map[string]bool{}
	for _, n := range []string{"main.go", "app.js", "theme.css", "index.html", "llm.md"} {
		expected[filepath.Join(resolved, n)] = true
	}
	for path := range result {
		if !expected[path] {
			t.Errorf("unexpected file in scan result: %s", path)
		}
	}
}

func TestDevNamesANonMainPackage(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devlib\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "lib.go"), "package devlib\n\nfunc X() int { return 1 }\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	out, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, true, nil)
	KillServer(mu, cmd)
	if ok || !strings.Contains(out, "package devlib, not a main package") || !strings.Contains(out, "--pkg") {
		t.Fatalf("non-main package output mismatch (ok=%v):\n%s", ok, out)
	}
}

func TestDevGoCommandsRunNoGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("git recorder is a shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/vcs\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "x"}} {
		cmd := exec.Command(realGit, args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	noErr(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$@\" >> \"$GIT_RECORDER_CALLS\"\nexec \"$GIT_RECORDER_REAL\" \"$@\"\n"), 0o755))
	for k, v := range map[string]string{"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"), "GIT_RECORDER_CALLS": calls, "GIT_RECORDER_REAL": realGit, "GOFLAGS": "", "TMPDIR": t.TempDir()} {
		t.Setenv(k, v)
	}
	noGit := func(step string) {
		t.Helper()
		if got, err := os.ReadFile(calls); err == nil {
			t.Errorf("%s ran git:\n%s", step, got)
			_ = os.Remove(calls)
		}
	}
	must(listDeps(context.Background(), root, ".", nil))(t)
	noGit("listDeps")
	if name := must(project.PackageName(context.Background(), root, ".", 0))(t); name != "main" {
		t.Fatalf("PackageName = %q", name)
	}
	noGit("PackageName")
	var cmd *exec.Cmd
	if !buildGatesAndBinary(root, ".", nil, &sync.Mutex{}, &cmd, true, io.Discard, nil) {
		t.Fatal("dev build failed")
	}
	noGit("dev go build")
}

func devPkgModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "internal", "greet", "greet.go"), "package greet\n\nfunc Msg() string { return \"hi\" }\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "cmd", "app", "main.go"),
		"package main\n\nimport (\n\t\"os\"\n\t\"time\"\n\n\t\"devtest/internal/greet\"\n)\n\nfunc main() {\n\t_ = os.WriteFile(\"ran-here.txt\", []byte(greet.Msg()), 0o644)\n\ttime.Sleep(time.Hour)\n}\n")
	return dir
}

func TestBuildAndServeWithPkgKeepsProjectRootAsCwd(t *testing.T) {
	dir := devPkgModule(t)
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, "./cmd/app", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("buildAndServe(--pkg ./cmd/app) failed")
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "ran-here.txt")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "cmd", "app", "ran-here.txt")); err == nil {
				t.Fatal("server ran with cwd=cmd/app")
			}
			return
		}
	}
	t.Fatal("timed out waiting for ran-here.txt")
}

func TestScanModTimesWatchesInternalForCmdLayout(t *testing.T) {
	dir := devPkgModule(t)
	prev := ScanModTimes(dir)
	internal := must(filepath.EvalSymlinks(filepath.Join(dir, "internal", "greet", "greet.go")))(t)
	if _, tracked := prev[internal]; !tracked {
		t.Fatalf("internal/ missing from scan: %d files", len(prev))
	}
	time.Sleep(10 * time.Millisecond)
	clitest.WriteFileAll(t, internal, "package greet\n\nfunc Msg() string { return \"edited\" }\n")
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("editing internal/ did not trigger rebuild")
	}
}

func TestBuildAndServePkgDefaultsToDir(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), "package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("root-layout module failed with pkg=\".\"")
	}
}

func TestBuildHeartbeatSaysStillBuilding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	saved := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = saved })
	var err error
	out := clitest.CovT_capStdout(t, func() { err = RunBuildWithHeartbeat(exec.Command("sleep", "0.2"), "./cmd/app", nil) })
	if err != nil || !strings.Contains(out, "Building ./cmd/app") {
		t.Errorf("err=%v out=%q", err, out)
	}
}

func TestDevTimingDefaults(t *testing.T) {
	if killGrace != 5*time.Second || heartbeatEvery != 10*time.Second {
		t.Errorf("timing defaults killGrace=%v heartbeatEvery=%v", killGrace, heartbeatEvery)
	}
}

func TestDevServerBinDirIsPrivate(t *testing.T) {
	dir := DevServerBinDir()
	info := must(os.Stat(dir))(t)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("%s mode %v, want 0700", dir, info.Mode().Perm())
	}
	suffix, ok := strings.CutPrefix(filepath.Base(dir), "gofastr-dev-server-")
	if _, err := strconv.ParseUint(suffix, 10, 64); !ok || err != nil || filepath.Dir(dir) != filepath.Clean(os.TempDir()) {
		t.Errorf("%s is not a random temp dir", dir)
	}
}

func TestIsolatedBinaryPathsDiffer(t *testing.T) {
	for _, key := range []string{"GOFASTR_ISOLATION", "GOFASTR_ISOLATION_APPLIED", "GOFASTR_ISOLATION_ID"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	writeDevFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")
	rt, _, err := resolveDevIsolation(dir, "localhost:8080")
	if err != nil || !rt.Active() {
		t.Fatalf("isolation %v, %v", rt.Active(), err)
	}
	plain, isolated := DevServerBinaryPath(nil), DevServerBinaryPath(rt)
	if filepath.Dir(plain) != DevServerBinDir() || filepath.Dir(isolated) != DevServerBinDir() || plain == isolated || !strings.Contains(isolated, rt.ID()) {
		t.Errorf("binary paths %q and %q", plain, isolated)
	}
}

func TestDevServerBinaryPathUnguessable(t *testing.T) {
	rt := must(isolation.Resolve(t.TempDir()))(t)
	p, p2 := DevServerBinaryPath(rt), DevServerBinaryPath(rt)
	dir, base := filepath.Dir(p), filepath.Base(p)
	predicted := fmt.Sprintf("gofastr-dev-server-%d", os.Getpid())
	if rt.Active() {
		predicted += "-" + rt.ID()
	}
	if runtime.GOOS == "windows" {
		predicted += ".exe"
	}
	privateDir := false
	if dir != filepath.Clean(os.TempDir()) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() && info.Mode().Perm() == 0o700 {
			privateDir = true
		}
	}
	if base == predicted && p == p2 && !privateDir {
		t.Errorf("devServerBinaryPath returned predictable %q", p)
	}
}

func TestDevShutsDownOnHangup(t *testing.T) {
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !slices.Contains(ShutdownSignals, sig) {
			t.Errorf("gofastr dev does not shut down cleanly on %v", sig)
		}
	}
}

func TestKillServerLetsAppDrain(t *testing.T) {
	skipOnWindows(t)
	c := exec.Command("sh", "-c", `trap 'sleep 0.3; exit 0' TERM; while :; do sleep 0.05; done`)
	waited := startReaped(t, c)
	time.Sleep(100 * time.Millisecond)
	var mu sync.Mutex
	KillServer(&mu, &c)
	noErr(t, <-waited)
}

func TestKillServerReturnsOnExit(t *testing.T) {
	skipOnWindows(t)
	c := exec.Command("sleep", "30")
	waited := startReaped(t, c)
	var mu sync.Mutex
	start := time.Now()
	KillServer(&mu, &c)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("KillServer took %v", took)
	}
	<-waited
}

func TestKillServerKillsAfterGrace(t *testing.T) {
	skipOnWindows(t)
	prev := killGrace
	killGrace = 400 * time.Millisecond
	t.Cleanup(func() { killGrace = prev })
	c := exec.Command("sh", "-c", `trap '' TERM; while :; do sleep 0.05; done`)
	waited := startReaped(t, c)
	time.Sleep(100 * time.Millisecond)
	var mu sync.Mutex
	start := time.Now()
	KillServer(&mu, &c)
	select {
	case err := <-waited:
		if err == nil || time.Since(start) < killGrace {
			t.Fatalf("unexpected kill result: err=%v took=%v", err, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("app outlived grace")
	}
}

func TestShutdownInterruptsBuild(t *testing.T) {
	skipOnWindows(t)
	interrupt := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(interrupt) })
	start := time.Now()
	if err := RunBuildWithHeartbeat(exec.Command("sleep", "30"), "test", interrupt); !errors.Is(err, ErrBuildInterrupted) || time.Since(start) > 3*time.Second {
		t.Fatalf("err=%v took=%v", err, time.Since(start))
	}
}

func TestWatcherSkipsHiddenAndOutput(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".proj")
	for _, f := range []string{"main.go", "internal/app/app.go", ".claude/worktrees/agent-1/main.go", ".gofastr/state.md", "dist/bundle.js", "gen/models.go", "node_modules/x/index.js"} {
		writeDevFile(t, filepath.Join(root, filepath.FromSlash(f)), "x")
	}
	if got := watched(root, &Watch{dir: root}); !slices.Equal(got, []string{"internal/app/app.go", "main.go"}) {
		t.Fatalf("watched %v", got)
	}
}

func TestBuildAfterSignalIsInterrupted(t *testing.T) {
	skipOnWindows(t)
	interrupt := make(chan struct{})
	close(interrupt)
	for range 20 {
		build := exec.Command("true")
		if err := RunBuildWithHeartbeat(build, "test", interrupt); !errors.Is(err, ErrBuildInterrupted) || build.Process != nil {
			t.Fatalf("build after signal: err=%v proc=%v", err, build.Process)
		}
	}
}

func TestFirstSnapshotKeepsPreBuildTimes(t *testing.T) {
	old, since, saved := time.Unix(1_000, 0), time.Unix(1_500, 0), time.Unix(2_000, 0)
	before := map[string]time.Time{"screens.go": old, "gone.go": old}
	after := map[string]time.Time{"screens.go": saved, "build/x.cgo1.go": saved}
	if !Changed(FirstSnapshot(before, after, since), after) {
		t.Fatal("save/removal during build missed")
	}
	kept := map[string]time.Time{"screens.go": old, "gone.go": old, "gen/api.go": old}
	if Changed(FirstSnapshot(before, kept, since), kept) {
		t.Fatal("untouched gen/ file marked changed")
	}
	kept["gen/api.go"] = saved
	if !Changed(FirstSnapshot(before, kept, since), kept) {
		t.Fatal("gen/ file saved during build missed")
	}
}

func TestKillAtOnceWaitsForExit(t *testing.T) {
	prev := noSIGTERM
	noSIGTERM = true
	t.Cleanup(func() { noSIGTERM = prev })
	for range 5 {
		c := exec.Command("sleep", "30")
		waited := startReaped(t, c)
		p := c.Process
		var mu sync.Mutex
		KillServer(&mu, &c)
		if !processExited(p) {
			t.Fatal("KillServer returned before app exited")
		}
		<-waited
	}
}

func TestResolveDevIsolationRemapsAddrAndChildEnv(t *testing.T) {
	for _, key := range []string{"GOFASTR_ISOLATION", "GOFASTR_ISOLATION_APPLIED", "GOFASTR_ISOLATION_ID", "GOFASTR_ISOLATION_PORT_8080"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	writeDevFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")
	rt, addr, err := resolveDevIsolation(dir, "localhost:8080")
	noErr(t, err)
	if !rt.Active() || addr != "localhost:9080" {
		t.Fatalf("active=%v addr=%q", rt.Active(), addr)
	}
	env := devEnvMap(rt.Env([]string{"PORT=localhost:8080"}))
	if env["PORT"] != "localhost:9080" || env["GOFASTR_ISOLATION_APPLIED"] != "1" || env["GOFASTR_ISOLATION_PORT_8080"] != "9080" {
		t.Fatalf("child env = %#v", env)
	}
}

func TestParseDevFlagsAcceptsEqualsAndSpaceForms(t *testing.T) {
	for _, tc := range []struct {
		name           string
		args           []string
		addr, dir, pkg string
		noA11y         bool
	}{
		{"addr equals", []string{"--addr=localhost:9090"}, "localhost:9090", ".", ".", false},
		{"addr space", []string{"--addr", "localhost:9090"}, "localhost:9090", ".", ".", false},
		{"p equals", []string{"-p=9090"}, "localhost:9090", ".", ".", false},
		{"p space", []string{"-p", "9090"}, "localhost:9090", ".", ".", false},
		{"dir equals", []string{"--dir=./app"}, "localhost:8080", "./app", ".", false},
		{"dir space", []string{"--dir", "./app"}, "localhost:8080", "./app", ".", false},
		{"pkg equals", []string{"--pkg=./cmd/srv"}, "localhost:8080", ".", "./cmd/srv", false},
		{"pkg space", []string{"--pkg", "./cmd/srv"}, "localhost:8080", ".", "./cmd/srv", false},
		{"no-a11y", []string{"--no-a11y"}, "localhost:8080", ".", ".", true},
		{"combined", []string{"--addr=:9000", "--dir=app", "--pkg=./cmd/srv", "--no-a11y"}, ":9000", "app", "./cmd/srv", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, dir, pkg, noA11y, err := parseDevFlags(tc.args, &devShareOptions{})
			if err != nil || addr != tc.addr || dir != tc.dir || pkg != tc.pkg || noA11y != tc.noA11y {
				t.Fatalf("parseDevFlags(%v) = (%q,%q,%q,%v,%v)", tc.args, addr, dir, pkg, noA11y, err)
			}
		})
	}
}

func TestParseDevFlagsRefusesTypos(t *testing.T) {
	for _, args := range [][]string{{"--addr", "--no-a11y"}, {"--dir", "-p", "9000"}, {"--adr=:9000"}, {"--no-a11y=false"}, {"--addr=:9000", "-p", "9001"}} {
		if _, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err == nil {
			t.Errorf("parseDevFlags(%q) accepted", args)
		}
	}
}

func countEnvPrefix(env []string, prefix string) (first string, count int) {
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if count == 0 {
				first = strings.TrimPrefix(kv, prefix)
			}
			count++
		}
	}
	return first, count
}

func TestBuildDevChildEnvOverridesParentDisable(t *testing.T) {
	out := BuildDevChildEnv([]string{"PATH=/usr/bin", "GOFASTR_DEV=0", "HOME=/tmp"}, "localhost:8080")
	first, count := countEnvPrefix(out, "GOFASTR_DEV=")
	got := devEnvMap(out)
	if first != "1" || count != 1 || got["PATH"] != "/usr/bin" || got["HOME"] != "/tmp" {
		t.Fatalf("env = %v", out)
	}
}

func TestBuildDevChildEnvInjectsResolvedPort(t *testing.T) {
	out := BuildDevChildEnv([]string{"PATH=/usr/bin", "PORT=localhost:8080", "HOME=/tmp"}, "localhost:9000")
	_, count := countEnvPrefix(out, "PORT=")
	got := devEnvMap(out)
	if got["PORT"] != "localhost:9000" || count != 1 || got["GOFASTR_DEV"] != "1" || got["PATH"] != "/usr/bin" || got["HOME"] != "/tmp" {
		t.Fatalf("env = %v", out)
	}
}

func TestBuildDevChildEnvNoAddrLeavesPortUntouched(t *testing.T) {
	if got := devEnvMap(BuildDevChildEnv([]string{"PORT=localhost:8080", "HOME=/tmp"}, "")); got["PORT"] != "localhost:8080" {
		t.Fatalf("PORT = %q", got["PORT"])
	}
}

func TestScanModTimesPicksUpWatchedExtensions(t *testing.T) {
	for _, ext := range []string{".go", ".js", ".css", ".html", ".md"} {
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			writeDevFile(t, filepath.Join(dir, "file"+ext), "watched")
			if len(ScanModTimes(dir)) != 1 {
				t.Fatalf("%s not watched", ext)
			}
		})
	}
}

func TestScanModTimesIgnoresVendorGitNodeModules(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"main.go", "vendor/v.go", ".git/g.go", "node_modules/n.go"} {
		writeDevFile(t, filepath.Join(dir, filepath.FromSlash(rel)), "package x")
	}
	if got := ScanModTimes(dir); len(got) != 1 {
		t.Fatalf("got %d files: %+v", len(got), got)
	}
}

func TestChangedDetectsModifiedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.go")
	writeDevFile(t, p, "package main")
	prev := ScanModTimes(dir)
	writeDevFile(t, p, "package main // modified")
	future := time.Now().Add(time.Second)
	_ = os.Chtimes(p, future, future)
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("modified file not detected")
	}
}

func TestChangedDetectsDeletedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.go")
	writeDevFile(t, p, "package main")
	prev := ScanModTimes(dir)
	_ = os.Remove(p)
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("deleted file not detected")
	}
}

type devExample struct {
	dir, path  string
	wantStatus int
}

var (
	devExamples     = []devExample{{"meridian", "/", http.StatusOK}, {"site", "/examples", http.StatusOK}}
	bannerAddr      = regexp.MustCompile(`Server at (http://[^\s]+)`)
	devFatalMarkers = []string{"Initial build failed", "Server exited"}
)

const (
	devWaitStall = 45 * time.Second
	devWaitCap   = 5 * time.Minute
)

func TestE2E_DevLoop_Examples(t *testing.T) {
	if testing.Short() {
		t.Skip("dev-loop e2e: builds and serves every example")
	}
	repoRoot := must(filepath.Abs(filepath.Join("..", "..", "..", "..")))(t)
	bin := clitest.BuildGofastrBinary(t)
	for _, ex := range devExamples {
		t.Run(ex.dir, func(t *testing.T) { runDevLoopExample(t, bin, filepath.Join(repoRoot, "examples", ex.dir), ex) })
	}
}

func runDevLoopExample(t *testing.T, bin, dir string, ex devExample) {
	t.Helper()
	port := clitest.NextE2EPort(t)
	env := append(append(os.Environ(), clitest.DevTempEnv(t)...),
		"GOFASTR_ISOLATION=off",
		"ADMIN_SEED_PASSWORD=dev-loop-examples-admin-seed-2026", // not-a-secret: test fixture
		"GOFASTR_SERVICE_DATA_DIR="+shortStateDir(t),
	)
	prewarmExampleBuild(t, dir, env)
	ctx, cancel := context.WithCancel(context.Background())
	dev := exec.CommandContext(ctx, bin, "dev", "-p", port, "--dir", dir, "--no-a11y")
	dev.Env = env
	var out clitest.SyncBuffer
	dev.Stdout, dev.Stderr = &out, &out
	clitest.ConfigureTestProcessGroup(dev)
	noErr(t, dev.Start())
	devDone := make(chan error, 1)
	go func() { devDone <- dev.Wait() }()
	t.Cleanup(func() {
		_ = clitest.KillTestProcessTree(dev)
		cancel()
		select {
		case <-devDone:
		default:
		}
	})
	base := waitForBanner(t, &out, devDone, 30*time.Second)
	if want := "http://localhost:" + port; base != want {
		t.Fatalf("banner %s, want %s:\n%s", base, want, clitest.Clip(out.String()))
	}
	if status := waitForDevServe(t, base+ex.path, &out, devDone); status != ex.wantStatus {
		t.Fatalf("GET %s status %d, want %d:\n%s", base+ex.path, status, ex.wantStatus, clitest.Clip(out.String()))
	}
}

func shortStateDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir := must(os.MkdirTemp(base, "svc"))(t)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func prewarmExampleBuild(t *testing.T, dir string, env []string) {
	t.Helper()
	build := BuildCommand(filepath.Join(t.TempDir(), "prewarm"), ".")
	build.Dir, build.Env = dir, env
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("prewarm go build in %s: %v\n%s", dir, err, clitest.Clip(string(out)))
	}
}

func waitForBanner(t *testing.T, devOut *clitest.SyncBuffer, devDone <-chan error, timeout time.Duration) string {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if m := bannerAddr.FindStringSubmatch(devOut.String()); m != nil {
			return m[1]
		}
		select {
		case err := <-devDone:
			t.Fatalf("gofastr dev exited (%v) before banner:\n%s", err, clitest.Clip(devOut.String()))
		default:
		}
	}
	t.Fatalf("no banner within %s:\n%s", timeout, clitest.Clip(devOut.String()))
	return ""
}

func probeDevURL(t *testing.T, client *http.Client, url string, devOut *clitest.SyncBuffer) (int, string, bool) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return 0, err.Error(), false
	}
	hold := resp.Header.Get("X-Gofastr-Dev")
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if hold == "" {
		return resp.StatusCode, "", true
	}
	if hold == holdBuilding {
		return 0, "gofastr dev still building", false
	}
	t.Fatalf("gofastr dev answered %s with %s page:\n%s\ndev output:\n%s", url, hold, body, clitest.Clip(devOut.String()))
	return 0, "", false
}

func waitForDevServe(t *testing.T, url string, devOut *clitest.SyncBuffer, devDone <-chan error) int {
	t.Helper()
	capEnd, fresh, seen := time.Now().Add(devWaitCap), time.Now(), len(devOut.String())
	client := &http.Client{Timeout: 5 * time.Second}
	for {
		if status, lastErr, ok := probeDevURL(t, client, url, devOut); ok {
			return status
		} else {
			out := devOut.String()
			checkDevServeHealth(t, url, out, lastErr, devDone)
			if len(out) != seen {
				seen, fresh = len(out), time.Now()
			}
			if time.Since(fresh) >= devWaitStall || time.Now().After(capEnd) {
				t.Fatalf("gofastr dev stalled/timed out for %s (last error: %s):\n%s", url, lastErr, clitest.Clip(out))
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
}

func checkDevServeHealth(t *testing.T, url, out, lastErr string, devDone <-chan error) {
	t.Helper()
	select {
	case err := <-devDone:
		t.Fatalf("gofastr dev exited (%v) before answering %s (last: %s):\n%s", err, url, lastErr, clitest.Clip(out))
	default:
	}
	for _, marker := range devFatalMarkers {
		if strings.Contains(out, marker) {
			t.Fatalf("%s, so %s will never answer:\n%s", marker, url, clitest.Clip(out))
		}
	}
}

func newTestHold(t *testing.T) *devHold {
	t.Helper()
	h := must(newDevHold("127.0.0.1:0"))(t)
	t.Cleanup(h.release)
	return h
}

func holdGet(t *testing.T, addr, accept string, moreAccept ...string) (*http.Response, string) {
	t.Helper()
	return holdDo(t, http.MethodGet, addr, "/some/page", "", accept, moreAccept...)
}

func holdSend(t *testing.T, method, addr, path, host, accept string, moreAccept ...string) *http.Response {
	t.Helper()
	req := must(http.NewRequest(method, "http://"+addr+path, nil))(t)
	if host != "" {
		req.Host = host
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for _, line := range moreAccept {
		req.Header.Add("Accept", line)
	}
	return must((&http.Client{Timeout: 5 * time.Second}).Do(req))(t)
}

func holdDo(t *testing.T, method, addr, path, host, accept string, moreAccept ...string) (*http.Response, string) {
	t.Helper()
	res := holdSend(t, method, addr, path, host, accept, moreAccept...)
	defer res.Body.Close()
	return res, string(must(io.ReadAll(io.LimitReader(res.Body, 1<<20)))(t))
}

func holdStreamStatus(t *testing.T, addr, host string) int {
	t.Helper()
	res := holdSend(t, http.MethodGet, addr, "/__livereload", host, "")
	_ = res.Body.Close()
	return res.StatusCode
}

func TestDevHoldAnswersWhileBuilding(t *testing.T) {
	h := newTestHold(t)
	res, body := holdGet(t, h.addr, "")
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") || !strings.Contains(body, "building") {
		t.Fatalf("plain building response: status=%d ct=%q body=%q", res.StatusCode, res.Header.Get("Content-Type"), body)
	}
	res, body = holdGet(t, h.addr, "text/html,*/*")
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "<title>") {
		t.Fatalf("HTML building response: %q", body)
	}
}

func TestDevHoldShowsBuildError(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "./main.go:3:2: undefined: <nope>\n")
	if _, text := holdGet(t, h.addr, ""); !strings.Contains(text, "./main.go:3:2: undefined: <nope>") {
		t.Fatalf("plain text missing error: %q", text)
	}
	if _, page := holdGet(t, h.addr, "text/html"); !strings.Contains(page, "undefined: &lt;nope&gt;") || strings.Contains(page, "<nope>") {
		t.Fatalf("HTML page unescaped: %q", page)
	}
}

func TestDevHoldMixedCaseHTML(t *testing.T) {
	h := newTestHold(t)
	for _, tc := range []struct {
		accept string
		want   bool
	}{
		{"Text/HTML; charset=utf-8", true}, {"text/html charset=utf-8", true},
		{"text/html; charset", true}, {"", false}, {"application/json", false},
	} {
		res, _ := holdGet(t, h.addr, tc.accept)
		if strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") != tc.want {
			t.Errorf("Accept %q mismatch", tc.accept)
		}
	}
	t.Run("split", func(t *testing.T) {
		res, _ := holdGet(t, h.addr, "application/json", "Text/HTML charset=utf-8")
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("split Accept: Content-Type = %q", res.Header.Get("Content-Type"))
		}
	})
}

func TestDevHoldReleaseFreesThePort(t *testing.T) {
	h := newTestHold(t)
	h.release()
	ln := must(net.Listen("tcp", h.addr))(t)
	_ = ln.Close()
	h.show(holdExited, "exit status 2")
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "exit status 2") {
		t.Fatalf("hold did not retake address: %q", body)
	}
}

func TestDevHoldShowWaitsForTheFreedPort(t *testing.T) {
	if holdRelistenFor != 3*time.Second {
		t.Errorf("holdRelistenFor = %v, want 3s", holdRelistenFor)
	}
	h := newTestHold(t)
	h.release()
	blocker := must(net.Listen("tcp", h.addr))(t)
	go func() { time.Sleep(time.Second); _ = blocker.Close() }()
	h.show(holdExited, "exit status 3")
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "exit status 3") {
		t.Fatalf("hold did not retake address: %q", body)
	}
}

func TestDevHoldReleaseWaitsForRelisten(t *testing.T) {
	h := newTestHold(t)
	h.release()
	blocker := must(net.Listen("tcp", h.addr))(t)
	showDone := make(chan struct{})
	go func() { h.show(holdExited, "exit status 1"); close(showDone) }()
	for deadline := time.Now().Add(5 * time.Second); h.listenMu.TryLock(); {
		h.listenMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("show never started relistening")
		}
		time.Sleep(5 * time.Millisecond)
	}
	released := make(chan struct{})
	go func() { h.release(); close(released) }()
	time.Sleep(150 * time.Millisecond)
	_ = blocker.Close()
	<-showDone
	<-released
	ln := must(net.Listen("tcp", h.addr))(t)
	_ = ln.Close()
}

func TestDevHoldLiveReloadOnlyOnFailure(t *testing.T) {
	h := newTestHold(t)
	res := must(http.Get("http://" + h.addr + "/__livereload"))(t)
	defer res.Body.Close()
	events := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if id, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				events <- id
			}
		}
		_ = sc.Err()
		close(events)
	}()
	select {
	case id := <-events:
		t.Fatalf("building sent ready event %q", id)
	case <-time.After(300 * time.Millisecond):
	}
	h.show(holdBuildFailed, "boom")
	select {
	case id, ok := <-events:
		if !ok || id == "" {
			t.Fatal("stream closed without ready event")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no ready event after build failure")
	}
	h.release()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("unexpected second event")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("release left livereload stream open")
	}
}

func TestBuildAndServeHoldShowsCompileError(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module holdtest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() { undefinedThing() }\n")
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	if ok {
		KillServer(mu, cmd)
		t.Fatal("broken build reported success")
	}
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "undefined: undefinedThing") {
		t.Fatalf("hold page lacks compiler error: %q", body)
	}
}

func TestBuildAndServeHoldShowsA11yFindings(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	rt := must(isolation.Resolve(root))(t)
	h := newTestHold(t)
	runBuildAndServeCap(t, root, ".", h.addr, rt, false, h)
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "screen.go") || !strings.Contains(body, "Accessibility lint failed") {
		t.Fatalf("hold page lacks a11y findings: %q", body)
	}
}

func holdApp(t *testing.T, dir string, crash bool) {
	t.Helper()
	flag := "false"
	if crash {
		flag = "true"
	}
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module holdtest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport (\"net/http\"; \"os\")\nfunc main() {\n\tif "+flag+" { os.Exit(3) }\n\t_ = http.ListenAndServe(os.Args[len(os.Args)-1], http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(\"app is up\")) }))\n}\n")
}

func pollHold(t *testing.T, addr, want string) string {
	t.Helper()
	var body string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res, err := (&http.Client{Timeout: time.Second}).Get("http://" + addr + "/"); err == nil {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			res.Body.Close()
			if body = string(b); strings.Contains(body, want) {
				return body
			}
		}
	}
	t.Fatalf("%s never answered %q; last %q", addr, want, body)
	return ""
}

func TestBuildAndServeHandsThePortToTheApp(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, false)
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("build failed")
	}
	pollHold(t, h.addr, "app is up")
}

func TestBuildAndServeKillIsNotAnExit(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, false)
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	if !ok {
		KillServer(mu, cmd)
		t.Fatal("build failed")
	}
	pollHold(t, h.addr, "app is up")
	KillServer(mu, cmd)
	time.Sleep(500 * time.Millisecond)
	if phase, _, _, _ := h.state(); phase != holdBuilding {
		t.Fatalf("hold phase after kill = %q, want %q", phase, holdBuilding)
	}
}

func TestBuildAndServeHoldShowsAppExit(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, true)
	h := newTestHold(t)
	_, _, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	defer KillServer(mu, cmd)
	pollHold(t, h.addr, "exit status 3")
}

func TestHoldDevAddrRejectsABusyPort(t *testing.T) {
	ln := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	defer ln.Close()
	if _, err := holdDevAddr(ln.Addr().String()); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy port err = %v", err)
	}
	if h, err := holdDevAddr("127.0.0.1:0"); h != nil || err != nil {
		t.Fatalf("port 0 got %v, %v", h, err)
	}
}

func exposedHold(t *testing.T) (*devHold, string) {
	t.Helper()
	h, err := newDevHold("0.0.0.0:0")
	if err != nil {
		t.Skipf("cannot bind every interface: %v", err)
	}
	t.Cleanup(h.release)
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	return h, net.JoinHostPort("127.0.0.1", port)
}

func TestExposedHoldHidesBuildOutput(t *testing.T) {
	h, addr := exposedHold(t)
	h.show(holdBuildFailed, "/home/dev/secret/main.go:3:2: undefined: x\n")
	for _, accept := range []string{"", "text/html"} {
		res, body := holdGet(t, addr, accept)
		if res.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "secret/main.go") || !strings.Contains(body, "terminal") {
			t.Fatalf("exposed hold (Accept %q): status=%d body=%q", accept, res.StatusCode, body)
		}
	}
}

func TestLoopbackHoldWithholdsBuildOutputFromAForeignHost(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "/home/dev/secret/main.go:3:2: undefined: x\n")
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	for _, accept := range []string{"", "text/html"} {
		for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1.evil.example:" + port} {
			res, body := holdDo(t, http.MethodGet, h.addr, "/", host, accept)
			if res.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "secret/main.go") || !strings.Contains(body, "terminal") {
				t.Errorf("foreign host %q (Accept %q): %d %q", host, accept, res.StatusCode, body)
			}
		}
		for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "LOCALHOST:" + port} {
			res, body := holdDo(t, http.MethodGet, h.addr, "/", host, accept)
			if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "secret/main.go") {
				t.Errorf("loopback host %q (Accept %q) lost output: %d %q", host, accept, res.StatusCode, body)
			}
		}
	}
}

func TestExposedHoldDropsLiveReload(t *testing.T) {
	t.Setenv(dev.LiveReloadExposeEnv, "")
	_, addr := exposedHold(t)
	if code := holdStreamStatus(t, addr, ""); code != http.StatusNotFound {
		t.Fatalf("exposed /__livereload answered %d, want 404", code)
	}
	t.Setenv(dev.LiveReloadExposeEnv, "1")
	_, addr = exposedHold(t)
	if code := holdStreamStatus(t, addr, ""); code != http.StatusOK {
		t.Fatalf("opt-in /__livereload answered %d, want 200", code)
	}
}

func TestLoopbackHoldRefusesLiveReloadToAForeignHost(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "x")
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1.evil.example:" + port} {
		if code := holdStreamStatus(t, h.addr, host); code != http.StatusForbidden {
			t.Errorf("Host %q answered %d, want 403", host, code)
		}
	}
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port} {
		if code := holdStreamStatus(t, h.addr, host); code != http.StatusOK {
			t.Errorf("Host %q answered %d, want 200", host, code)
		}
	}
}

func TestHoldDetailLosesWholeEscapes(t *testing.T) {
	h := &devHold{changed: make(chan struct{}), srv: &http.Server{}}
	h.show("building", "\x1b]0;pwned\x07\x1b[\x1b[31m31mred \x9b1mok\x1b[0m")
	if _, detail, _, _ := h.state(); strings.ContainsAny(detail, "\x1b\u009b") || strings.Contains(detail, "pwned") {
		t.Errorf("hold detail kept escape: %q", detail)
	}
}

func TestDevHoldHeadersNameThePhase(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "boom")
	res, _ := holdGet(t, h.addr, "")
	if res.Header.Get("X-Gofastr-Dev") != holdBuildFailed || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", res.Header)
	}
	head, body := holdDo(t, http.MethodHead, h.addr, "/", "", "")
	if head.StatusCode != http.StatusServiceUnavailable || len(body) != 0 {
		t.Errorf("HEAD: status %d len %d", head.StatusCode, len(body))
	}
}

func TestDevHoldServesItsReloadScript(t *testing.T) {
	h := newTestHold(t)
	res, body := holdDo(t, http.MethodGet, h.addr, holdScriptURL, "", "")
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Gofastr-Dev") == "" {
		t.Fatalf("%s headers/status mismatch: %d %v", holdScriptURL, res.StatusCode, res.Header)
	}
	if !strings.Contains(body, "if (e.data !== id) location.reload()") || !strings.Contains(body, devmode.FollowJS) || strings.Count(body, "new EventSource(") != 1 {
		t.Errorf("reload script mismatch:\n%s", body)
	}
	if _, page := holdGet(t, h.addr, "text/html"); !strings.Contains(page, `<script src="`+holdScriptURL+`" data-hold-id="`) {
		t.Errorf("hold page missing reload script:\n%s", page)
	}
}

func TestDevHoldKeepsTheTailOfLongOutput(t *testing.T) {
	long := strings.Repeat("x", holdDetailLimit) + "the last error"
	if got := tailString(long, holdDetailLimit); len(got) > holdDetailLimit+len("…") || !strings.HasSuffix(got, "the last error") || !strings.HasPrefix(got, "…") {
		t.Errorf("tailString mismatch: len=%d", len(got))
	}
	var o holdOutput
	for _, c := range "xyz" {
		_, _ = o.Write([]byte(strings.Repeat(string(c), holdDetailLimit)))
	}
	_, _ = o.Write([]byte("tail"))
	if s := o.String(); len(s) > 2*holdDetailLimit || !strings.HasSuffix(s, "tail") || strings.Contains(s, "x") {
		t.Errorf("holdOutput mismatch: len=%d", len(s))
	}
}

func TestDevHoldStripsEscapesFromTheOutput(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "\x1b[31m./main.go:3: undefined: x\x1b[0m")
	if _, body := holdGet(t, h.addr, ""); strings.Contains(body, "\x1b") || !strings.Contains(body, "undefined: x") {
		t.Errorf("escape kept or error lost: %q", body)
	}
}

func init() {
	bridgePoll, bridgeWait, bridgeStart = 5*time.Millisecond, 2*time.Second, 200*time.Millisecond
}

var bridgeOwn = []string{
	"browser_act", "browser_audit", "browser_audit_ui", "browser_eval", "browser_open", "browser_page", "browser_screenshot", "browser_taste_profile", "dev_call", "dev_output", "dev_recipes", "dev_restart", "dev_status", "dev_verify",
}

type bridgeClient struct {
	t       *testing.T
	in      io.Writer
	answers chan map[string]any
	notes   chan string
}

func testBridge(t *testing.T) *devBridge {
	t.Helper()
	return must(newDevBridge(t.TempDir(), io.Discard))(t)
}

func startBridge(t *testing.T, project string) *bridgeClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b := must(newDevBridge(devstate.Dir(project), outW))(t)
	served := make(chan error, 1)
	go func() { served <- b.serve(context.Background(), inR); outW.Close() }()
	c := &bridgeClient{t: t, in: inW, answers: make(chan map[string]any, 10), notes: make(chan string, 10)}
	go readBridgeOutput(t, outR, c)
	t.Cleanup(func() {
		inW.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("bridge ended with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("bridge outlived client")
		}
	})
	c.ask("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	return c
}

func readBridgeOutput(t *testing.T, outR io.Reader, c *bridgeClient) {
	lines := bufio.NewScanner(outR)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var msg map[string]any
		if json.Unmarshal(lines.Bytes(), &msg) != nil {
			t.Errorf("not a protocol line: %q", lines.Text())
		} else if method, ok := msg["method"].(string); ok {
			c.notes <- method
		} else {
			c.answers <- msg
		}
	}
	if err := lines.Err(); err != nil {
		t.Error(err)
	}
}

func (c *bridgeClient) send(msg map[string]any) {
	c.t.Helper()
	msg["jsonrpc"] = "2.0"
	data, _ := json.Marshal(msg)
	must(c.in.Write(append(data, '\n')))(c.t)
}

func (c *bridgeClient) initialized() {
	c.t.Helper()
	c.send(map[string]any{"method": "notifications/initialized"})
}

func (c *bridgeClient) ask(method string, params any) map[string]any {
	c.t.Helper()
	c.send(map[string]any{"id": 1, "method": method, "params": params})
	select {
	case msg := <-c.answers:
		return msg
	case <-time.After(10 * time.Second):
		c.t.Fatalf("no answer to %s", method)
		return nil
	}
}

func (c *bridgeClient) call(tool string, args map[string]any) (string, bool) {
	c.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	msg := c.ask("tools/call", map[string]any{"name": tool, "arguments": args})
	result, ok := msg["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s answered %v", tool, msg)
	}
	isError, _ := result["isError"].(bool)
	return result["content"].([]any)[0].(map[string]any)["text"].(string), isError
}

func (c *bridgeClient) tools() []string {
	c.t.Helper()
	var names []string
	for _, tool := range c.ask("tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	return names
}

func (c *bridgeClient) awaitToolsChanged() {
	c.t.Helper()
	select {
	case got := <-c.notes:
		if got != "notifications/tools/list_changed" {
			c.t.Fatalf("notification %q", got)
		}
	case <-time.After(5 * time.Second):
		c.t.Fatal("no notifications/tools/list_changed")
	}
}

func newRecord(t *testing.T, project, addr string) *devstate.Recorder {
	t.Helper()
	r := must(devstate.NewRecorder(project, addr))(t)
	t.Cleanup(r.Close)
	return r
}

func fakeApp(t *testing.T, calls *atomic.Int32, names ...string) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer()
	for _, name := range names {
		noErr(t, srv.RegisterTool(name, "about "+name, map[string]any{"type": "object"}, func(_ context.Context, p map[string]any) (any, error) {
			calls.Add(1)
			return mcp.ToolResult{Content: []mcp.Content{mcp.TextContent(name)}, Structured: p}, nil
		}, mcp.WithLaxArgs(), mcp.WithAnnotations(mcp.Annotations{DestructiveHint: mcp.Bool(true)})))
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return app
}

func appAddr(app *httptest.Server) string { return strings.TrimPrefix(app.URL, "http://") }

func TestBridgeAnswersWithoutADevServer(t *testing.T) {
	c := startBridge(t, t.TempDir())
	if got := c.tools(); !slices.Equal(got, bridgeOwn) {
		t.Fatalf("tools = %v", got)
	}
	if got, isErr := c.call("dev_status", nil); isErr || !strings.Contains(got, "Start `gofastr dev`") {
		t.Fatalf("dev_status = %s", got)
	}
}

func TestBridgeServesTheAppsTools(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes", "dev_status", "browser_eval", devstate.SessionTool)
	project := t.TempDir()
	c := startBridge(t, project)
	newRecord(t, project, appAddr(app)).Started(1)
	select {
	case got := <-c.notes:
		t.Fatalf("%s reached uninitialized client", got)
	case <-time.After(100 * time.Millisecond):
	}
	c.initialized()
	c.awaitToolsChanged()
	if got := c.tools(); !slices.Equal(got, append([]string{"app_routes"}, bridgeOwn...)) {
		t.Fatalf("tools = %v", got)
	}
	msg := c.ask("tools/call", map[string]any{"name": "app_routes", "arguments": map[string]any{"q": "x"}})
	result := msg["result"].(map[string]any)
	if result["content"].([]any)[0].(map[string]any)["text"] != "app_routes" || result["structuredContent"].(map[string]any)["q"] != "x" {
		t.Errorf("app_routes = %v", msg)
	}
	if got, _ := c.call("dev_status", nil); !strings.Contains(got, `"running"`) || calls.Load() != 1 {
		t.Errorf("dev_status = %s", got)
	}
}

func TestDevCallReachesAToolTheClientDoesNotKnow(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "seed_posts", devstate.SessionTool)
	project := t.TempDir()
	c := startBridge(t, project)
	if got, isErr := c.call("dev_call", nil); !isErr || !strings.Contains(got, "did not run") {
		t.Errorf("with no app = %s", got)
	}
	newRecord(t, project, appAddr(app)).Started(1)
	if got, _ := c.call("dev_call", nil); !strings.Contains(got, `"about seed_posts"`) || strings.Contains(got, devstate.SessionTool) {
		t.Errorf("list = %s", got)
	}
	if got, isErr := c.call("dev_call", map[string]any{"tool": "seed_posts", "arguments": map[string]any{"count": 3}}); isErr || got != "seed_posts" || calls.Load() != 1 {
		t.Errorf("seed_posts = %s after %d calls", got, calls.Load())
	}
	for _, name := range []string{devstate.SessionTool, "dev_call", "browser_open"} {
		if got, isErr := c.call("dev_call", map[string]any{"tool": name}); !isErr || !strings.Contains(got, "not one of the app's tools") {
			t.Errorf("SECURITY: [session-exposure] dev_call %s = %s", name, got)
		}
	}
	if calls.Load() != 1 {
		t.Error("refused call reached app")
	}
}

func TestBridgeSendsTheKeyOfTheLoopThatRuns(t *testing.T) {
	project, keys := t.TempDir(), make(chan string, 100)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get(devstate.KeyHeader)
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer app.Close()
	b := must(newDevBridge(devstate.Dir(project), io.Discard))(t)
	for range 2 {
		record := newRecord(t, project, appAddr(app))
		noErr(t, b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, &struct{}{}))
		if got, want := <-keys, devstate.Proof(record.Dir(), 7); got != want || got == "" {
			t.Errorf("proof %q, want %q", got, want)
		}
		record.Close()
	}
}

func TestBridgeRestartAsksTheLoop(t *testing.T) {
	project := t.TempDir()
	c := startBridge(t, project)
	if got, _ := c.call("dev_restart", nil); !strings.Contains(got, "Start `gofastr dev`") {
		t.Errorf("dev_restart with no loop = %s", got)
	}
	record := newRecord(t, project, "127.0.0.1:1")
	record.Phase(devstate.BuildFailed, "old error")
	h := newTestHold(t)
	h.record = record
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := h.restarts(ctx)
	go func() {
		id := <-asked
		record.Phase(devstate.Building, "")
		record.Phase(devstate.BuildFailed, "a save's error")
		time.Sleep(10 * bridgePoll)
		record.Restarting(id)
		record.Phase(devstate.Building, "")
		record.Phase(devstate.BuildFailed, "new error")
	}()
	if got, _ := c.call("dev_restart", nil); !strings.Contains(got, "new error") {
		t.Errorf("dev_restart = %s", got)
	}
	if (*devHold)(nil).restarts(ctx) != nil {
		t.Error("nil hold restarts")
	}
}

func TestBrowserOpensOnlyThisApp(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes")
	project := t.TempDir()
	c := startBridge(t, project)
	if got, isErr := c.call("browser_open", map[string]any{"path": "/"}); !isErr || !strings.Contains(got, "did not run") {
		t.Errorf("browser_open with no app = %s", got)
	}
	if got, isErr := c.call("browser_screenshot", nil); !isErr || !strings.Contains(got, "browser_open first") {
		t.Errorf("browser_screenshot with no page = %s", got)
	}
	newRecord(t, project, appAddr(app)).Started(1)
	for _, path := range []string{"http://example.com/", "//example.com/", `/\example.com/`, "file:///etc/passwd", ""} {
		if got, isErr := c.call("browser_open", map[string]any{"path": path}); !isErr || !strings.Contains(got, "only this app") {
			t.Errorf("SECURITY: [ssrf] browser_open %q = %s", path, got)
		}
	}
	if got, isErr := c.call("browser_open", map[string]any{"path": "/", "as": "a@b.c"}); !isErr || !strings.Contains(got, "battery/auth") {
		t.Errorf("browser_open as user = %s", got)
	}
}

func TestBridgeSaysWhyTheAppIsDown(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes")
	project := t.TempDir()
	record := newRecord(t, project, appAddr(app))
	record.Started(1)
	c := startBridge(t, project)
	c.initialized()
	record.Phase(devstate.Building, "")
	record.Phase(devstate.BuildFailed, "main.go:7: undefined: nope")
	if got, isErr := c.call("app_routes", nil); !isErr || !strings.Contains(got, "undefined: nope") {
		t.Errorf("during failed build = %s", got)
	}
	record.Phase(devstate.Building, "")
	io.WriteString(record.Tee(io.Discard), "panic: DATABASE_URL missing\n")
	record.Phase(devstate.Exited, "exit status 2")
	if got, isErr := c.call("app_routes", nil); !isErr || !strings.Contains(got, "DATABASE_URL missing") || calls.Load() != 0 {
		t.Errorf("after crash = %s calls=%d", got, calls.Load())
	}
	record.Phase(devstate.Building, "")
	time.AfterFunc(100*time.Millisecond, func() { record.Started(2) })
	if got, isErr := c.call("app_routes", nil); isErr || got != "app_routes" {
		t.Errorf("during build = %s isErr=%v", got, isErr)
	}
}

func TestBrowserToolsWaitForTheBuild(t *testing.T) {
	var calls atomic.Int32
	project := t.TempDir()
	record := newRecord(t, project, appAddr(fakeApp(t, &calls)))
	c := startBridge(t, project)
	for tool, args := range map[string]map[string]any{
		"browser_page": nil, "browser_eval": {"js": "1"}, "browser_screenshot": nil, "browser_audit": nil,
		"browser_act": {"steps": []any{map[string]any{"do": "click", "target": "h1"}}},
	} {
		record.Phase(devstate.Building, "")
		if got, isErr := c.call(tool, args); !isErr || !strings.Contains(got, tool+" did not run: it needs the app") {
			t.Errorf("%s in build = %s", tool, got)
		}
		began := time.Now()
		time.AfterFunc(100*time.Millisecond, func() { record.Started(1) })
		if got, _ := c.call(tool, args); !strings.Contains(got, "browser_open first") || time.Since(began) < 100*time.Millisecond {
			t.Errorf("%s during build = %s", tool, got)
		}
	}
	record.Phase(devstate.BuildFailed, "main.go:7: undefined: nope")
	if got, _ := c.call("browser_page", nil); !strings.Contains(got, "browser_open first") {
		t.Errorf("browser_page after failed build = %s", got)
	}
}

func TestBridgeStatusWaitsForTheNextBuild(t *testing.T) {
	project := t.TempDir()
	record := newRecord(t, project, "127.0.0.1:1")
	record.Phase(devstate.BuildFailed, "old error")
	c := startBridge(t, project)
	time.AfterFunc(100*time.Millisecond, func() {
		record.Phase(devstate.Building, "")
		time.Sleep(50 * time.Millisecond)
		record.Phase(devstate.BuildFailed, "new error")
	})
	if got, _ := c.call("dev_status", map[string]any{"after_build": 1}); !strings.Contains(got, "new error") {
		t.Errorf("after_build 1 = %s", got)
	}
	if got, _ := c.call("dev_status", map[string]any{"after_build": 2}); !strings.Contains(got, "No build newer than 2") {
		t.Errorf("after_build 2 = %s", got)
	}
}

func TestBridgeNeverRepeatsACall(t *testing.T) {
	var calls atomic.Int32
	project := t.TempDir()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "tools/list") {
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"orders_create","description":"d","inputSchema":{"type":"object"}}]}}`)
			return
		}
		calls.Add(1)
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer app.Close()
	newRecord(t, project, appAddr(app)).Started(1)
	c := startBridge(t, project)
	if got, isErr := c.call("orders_create", nil); !isErr || !strings.Contains(got, "may or may not have run") || calls.Load() != 1 {
		t.Errorf("broken call = %s, isErr=%v, calls=%d", got, isErr, calls.Load())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBridgeStaysOnThisMachine(t *testing.T) {
	b := testBridge(t)
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("SECURITY: [ssrf] call sent to %s", r.URL.Host)
		return nil, io.EOF
	})
	for _, addr := range []string{"192.0.2.1:80", "example.com:80", "127.0.0.1.example.com:80"} {
		if err := b.ask(context.Background(), devstate.State{Addr: addr}, "tools/list", nil, nil); err == nil {
			t.Errorf("ask(%s) succeeded", addr)
		}
	}
}

func TestBridgeFollowsNoRedirect(t *testing.T) {
	project := t.TempDir()
	newRecord(t, project, "127.0.0.1:1")
	b := must(newDevBridge(devstate.Dir(project), io.Discard))(t)
	stranger := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("SECURITY: [credential-leak] %s with %q followed redirect", r.Method, r.Header.Get(devstate.KeyHeader))
	}))
	defer stranger.Close()
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		app := httptest.NewServer(http.RedirectHandler(stranger.URL, code))
		defer app.Close()
		if err := b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, nil); err == nil {
			t.Errorf("%d passed for an answer", code)
		}
	}
}

func TestHandshakeIsReadAsJSON(t *testing.T) {
	const initialized = `{"jsonrpc":"2.0","method":"notifications\/initialized"}`
	for in, want := range map[string]bool{
		initialized + "\n": true, `{"method":"ping"}` + "\n" + initialized + "\n": true,
		`{"method":"x","params":"notifications/initialized"}` + "\n": false, initialized: false,
	} {
		h := &handshakeReader{r: iotest.OneByteReader(strings.NewReader(in)), ready: make(chan struct{})}
		if got, err := io.ReadAll(h); err != nil || string(got) != in || closed(h.ready) != want {
			t.Errorf("%q: ready=%v want=%v err=%v", in, closed(h.ready), want, err)
		}
	}
}

func TestStoppedAppsOutputStaysInItsBuild(t *testing.T) {
	project, h := t.TempDir(), newTestHold(t)
	h.record = newRecord(t, project, "127.0.0.1:1")
	h.awaitOutput()
	drained := h.appOutput()
	time.AfterFunc(20*time.Millisecond, func() { io.WriteString(h.record.Tee(io.Discard), "last words\n"); close(drained) })
	h.awaitOutput()
	h.show(holdBuilding, "")
	<-drained
	if got, err := devstate.Output(devstate.Dir(project), devstate.Query{Lines: 10}); err != nil || strings.Contains(got["output"].(string), "last words") {
		t.Errorf("next build output = %v, %v", got, err)
	}
}

func recordedHold(t *testing.T, dir, shareMode string) *devHold {
	t.Helper()
	h := newTestHold(t)
	t.Cleanup(recordDevLoop(h, dir, h.addr, shareMode))
	return h
}

func TestDevRecordsByDefault(t *testing.T) {
	t.Setenv(dev.MCPOptOutEnv, "")
	t.Setenv("GOFASTR_ENV", "")
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module rectest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport \"os\"\nfunc main() { println(\"state at \" + os.Getenv(\"GOFASTR_DEV_STATE\")); os.Exit(3) }\n")
	h := recordedHold(t, dir, "")
	var mu sync.Mutex
	var cmd *exec.Cmd
	terminal := clitest.CovT_capOutput(t, func() {
		buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil)
		pollHold(t, h.addr, "exit status 3")
	})
	want := "state at " + devstate.Dir(dir)
	got := devstate.Status(devstate.Dir(dir))
	if out, _ := got["output"].(string); got["phase"] != devstate.Exited || !strings.Contains(out, want) || !strings.Contains(terminal, want) {
		t.Errorf("status=%v terminal=%q", got, terminal)
	}
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() { nope() }\n")
	h.show(holdBuilding, "")
	clitest.CovT_capOutput(t, func() { buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil) })
	if got := devstate.Status(devstate.Dir(dir)); got["build"] != 2 || !strings.Contains(got["error"].(string), "undefined: nope") {
		t.Errorf("status = %v, want build 2 error", got)
	}
}

func TestDevRecordOptOuts(t *testing.T) {
	for _, tc := range []struct{ name, optOut, env, share string }{
		{"GOFASTR_DEV_MCP=0", "0", "", ""}, {"production", "", "production", ""}, {"shared", "", "", "cloudflare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(dev.MCPOptOutEnv, tc.optOut)
			t.Setenv("GOFASTR_ENV", tc.env)
			dir := t.TempDir()
			h := recordedHold(t, dir, tc.share)
			if _, err := os.Stat(devstate.Dir(dir)); err == nil || h.recorder() != nil {
				t.Errorf("record exists: %v", h.recorder())
			}
			if env := recordEnv([]string{"A=1"}, h.recorder()); len(env) != 1 || h.recorder().Tee(os.Stdout) != io.Writer(os.Stdout) {
				t.Errorf("unexpected env/tee: %v", env)
			}
		})
	}
}

func TestNoMCPFlagTurnsTheAppsDevToolsOff(t *testing.T) {
	t.Setenv(dev.MCPOptOutEnv, "")
	var share devShareOptions
	if _, _, _, _, err := parseDevFlags([]string{"--no-mcp"}, &share); err != nil || !share.noMCP {
		t.Fatalf("--no-mcp: %+v, %v", share, err)
	}
	clitest.CovT_capExit(t, func() { RunDev([]string{"--no-mcp", "--dir", filepath.Join(t.TempDir(), "missing")}) })
	if got := os.Getenv(dev.MCPOptOutEnv); got != "0" {
		t.Errorf("%s = %q, want 0", dev.MCPOptOutEnv, got)
	}
}

func TestBridgeRemovesAKilledCommandsProfile(t *testing.T) {
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	ended := exec.Command(os.Args[0], "-test.run=^$")
	noErr(t, ended.Run())
	left := filepath.Join(temp, "gofastr-dev-browser-1")
	noErr(t, os.Mkdir(left, 0o700))
	noErr(t, os.WriteFile(filepath.Join(left, "gofastr.lock"), []byte(fmt.Sprintf("%d 1\n", ended.Process.Pid)), 0o600))
	startBridge(t, t.TempDir())
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if found, err := os.ReadDir(temp); err == nil && len(found) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("killed command profile still exists")
		}
	}
}

func sessionApp(t *testing.T, answers map[string]any) devstate.State {
	t.Helper()
	srv := mcp.NewServer()
	noErr(t, srv.RegisterTool(devstate.SessionTool, "signs in", map[string]any{"type": "object"}, func(_ context.Context, p map[string]any) (any, error) {
		var as string
		err := devstate.Arg(p, "as", &as)
		return answers[as], err
	}, mcp.WithLaxArgs()))
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return devstate.State{Addr: appAddr(app)}
}

func TestBrowserSignsInWithTheAppsSession(t *testing.T) {
	app := sessionApp(t, map[string]any{
		"ada": devstate.Session{Name: "sid", Value: "v", Secure: true}, "eve": devstate.Refused("no user has the email eve"),
		"odd": map[string]any{"value": "v"}, "none": mcp.ToolResult{Content: []mcp.Content{}},
	})
	b := testBridge(t)
	if cookie, err := b.signIn(t.Context(), app, "ada"); err != nil || cookie.Name != "sid" || cookie.Value != "v" || !cookie.Secure {
		t.Errorf("ada: %+v, %v", cookie, err)
	}
	for who, want := range map[string]string{"eve": "no user has the email eve", "odd": "answered no session", "none": "answered no session"} {
		if cookie, err := b.signIn(t.Context(), app, who); err == nil || (err.Error() != want && !strings.HasSuffix(err.Error(), want)) {
			t.Errorf("%s: %+v, %v", who, cookie, err)
		}
	}
}

func TestBrowserRefusesWhatItCannotDo(t *testing.T) {
	b := testBridge(t)
	for _, tc := range []struct {
		step any
		want string
	}{
		{"click", "step 1 is not an object"}, {map[string]any{"do": "fly"}, `unknown step "fly"`},
		{map[string]any{"do": 1.0}, "step 1: "}, {map[string]any{"do": "click", "target": "h1"}, "browser_open first"},
	} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": []any{tc.step}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.step, err, tc.want)
		}
	}
	if _, err := b.browserOpen(t.Context(), map[string]any{"path": "/", "as": "ada", "signed_out": true}); err == nil || !strings.Contains(err.Error(), "either as or signed_out") {
		t.Errorf("as and signed_out: %v", err)
	}
	for _, path := range []string{"", "about", "//evil.example", `/\evil.example`, "/%2Fevil.example", "https://evil.example/"} {
		if _, err := b.browserOpen(t.Context(), map[string]any{"path": path}); err == nil || !strings.Contains(err.Error(), "single /") {
			t.Errorf("SECURITY: [foreign-address] path %q: %v", path, err)
		}
	}
}

func TestBrowserHoldsItsBounds(t *testing.T) {
	b := testBridge(t)
	step := map[string]any{"do": "click", "target": "h1"}
	for n, want := range map[int]string{0: "give 1 to 30 steps", 30: "browser_open first", 31: "give 1 to 30 steps"} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": slices.Repeat([]any{step}, n)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d steps: %v, want %q", n, err, want)
		}
	}
	for size, refused := range map[float64]bool{0: true, 199: true, 200: false, 4000: false, 4001: true} {
		for _, name := range []string{"width", "height"} {
			_, err := b.browserOpen(t.Context(), map[string]any{"path": "/", name: size})
			if (err != nil && strings.Contains(err.Error(), name+" must be")) != refused {
				t.Errorf("%s %v: %v, want refused %v", name, size, err, refused)
			}
		}
	}
}

func TestBridgesHintsSayWhatACallChanges(t *testing.T) {
	want := map[string]effect{
		"dev_status": reads, "dev_output": reads, "dev_recipes": reads, "dev_verify": reads,
		"browser_page": reads, "browser_screenshot": reads, "browser_taste_profile": reads,
		"browser_open": movesBrowser, "browser_audit": movesBrowser, "browser_audit_ui": movesBrowser,
		"dev_restart": acts, "dev_call": acts, "browser_act": acts, "browser_eval": acts,
	}
	listed := testBridge(t).srv.ListTools()
	if len(listed) != len(want) {
		t.Errorf("%d tools, want %d", len(listed), len(want))
	}
	for _, tool := range listed {
		e, ok := want[tool.Name]
		h := tool.Annotations
		if !ok || h == nil || *h.ReadOnlyHint != (e == reads) || *h.DestructiveHint != (e == acts) || *h.IdempotentHint != (e != acts) {
			t.Errorf("%s: hints %+v, want effect %d", tool.Name, h, e)
		}
	}
}

func TestBridgesOwnNamesAreReserved(t *testing.T) {
	for name := range testBridge(t).own {
		if !devstate.Reserved(name) {
			t.Errorf("%s not in devstate.Reserved", name)
		}
	}
	if devstate.Reserved("dev_request") {
		t.Error("dev_request is reserved")
	}
}

func TestBrowserTasteProfileResolvesFromProjectRoot(t *testing.T) {
	root := t.TempDir()
	profilePath := filepath.Join(root, ".gofastr", "taste-profile.yml")
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("name: custom-studio\nextends: swiss-editorial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := newDevBridge(devstate.Dir(root), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.browserTasteProfile(t.Context(), map[string]any{})
	if err != nil {
		t.Fatalf("browserTasteProfile: %v", err)
	}
	out, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	if got, _ := out["source"].(string); got != profilePath {
		t.Fatalf("source = %q, want %q", got, profilePath)
	}
	prof, _ := out["profile"].(*uiaudit.TasteProfile)
	if prof == nil || prof.Name != "custom-studio" {
		t.Fatalf("profile = %+v, want custom-studio", prof)
	}
}

func TestDevVerifyResolvesProjectRootFromDevStateDir(t *testing.T) {
	project := t.TempDir()
	model := filepath.Join(project, "unused.gguf")
	if err := os.WriteFile(model, []byte("must not load on a clean project"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFASTR_CODE_AUDIT_MODEL", model)
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/devverify\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "main_test.go"), []byte("package main\nimport \"testing\"\nfunc TestMain(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := newDevBridge(devstate.Dir(project), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.projectRoot(); got != filepath.Clean(project) {
		t.Fatalf("projectRoot() = %q, want %q (devstate.Dir=%q)", got, project, devstate.Dir(project))
	}
	ans, err := b.verifyCode(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("dev_verify failed when initialized from devstate.Dir(project): %v", err)
	}
	result, ok := ans.(mcp.ToolResult)
	if !ok || len(result.Content) == 0 {
		t.Fatalf("dev_verify returned no graph: %+v", ans)
	}
	facts := result.Content[0].Text
	if !strings.Contains(facts, "gguf:unused") || !strings.Contains(facts, "SKIPPED(0_candidates)") {
		t.Fatalf("expected lazy local model on a clean project: %s", facts)
	}
}
