package devcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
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
