package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestParseZeroContextDiffKeepsNewSideLines(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a/a.go b/a/a.go",
		"--- a/a/a.go",
		"+++ b/a/a.go",
		"@@ -10,2 +12,3 @@ func f() {",
		"-old1",
		"-old2",
		"+new1",
		"+++ b/fake.go",
		"+new3",
		"@@ -40 +44 @@",
		"-x",
		"\\ No newline at end of file",
		"+++ x2",
		"@@ not a hunk header",
		"diff --git a/a/gone.go b/a/gone.go",
		"--- a/a/gone.go",
		"+++ /dev/null",
		"@@ -1,3 +0,0 @@",
		"-a",
		"-+++ b/trick.go",
		"-c",
		"diff --git a/a/cut.go b/a/cut.go",
		"--- a/a/cut.go",
		"+++ b/a/cut.go",
		"@@ -7,2 +6,0 @@",
		"-p",
		"-q",
		"diff --git a/b/new.go b/b/new.go",
		"--- /dev/null",
		"+++ b/b/new.go",
		"@@ -0,0 +1,2 @@",
		"+package b",
		"+++ x",
		"+++ b/sp ace/s.go\t",
		"@@ -0,0 +3 @@",
		"+s",
		`+++ "b/q\"t/\303\251.go"`,
		"@@ -0,0 +4 @@",
		"+z",
		"+++ b/nohunk.go",
		"@@ not a hunk header",
	}, "\n")
	got, err := parseZeroContextDiff([]byte(diff))
	want := map[string][]int{"a/a.go": {12, 13, 14, 44}, "a/cut.go": {}, "b/new.go": {1, 2}, "sp ace/s.go": {3}, "q\"t/é.go": {4}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseZeroContextDiff = %v, %v, want %v", got, err, want)
	}
	for _, bad := range []string{"+++ a/x.go", "+++ x.go", `+++ "b/unclosed`, "+++ b/"} {
		if got, err := parseZeroContextDiff([]byte(bad + "\n@@ -0,0 +1 @@")); err == nil {
			t.Errorf("parseZeroContextDiff(%q) = %v, want an error", bad, got)
		}
	}
}

const proveRegistry = "primitive: x\nsummary: Does x.\ncode:\n  - a/\ninvariants:\n  - id: picks\n    rule: Pick answers by band.\n    enforced_by:\n      - test: a.TestPick\n      - test: b.TestFar\n      - analyzer: a.lyzer\n      - test: TestNoDir\n  - id: again\n    rule: Pick answers again.\n    enforced_by:\n      - test: a.TestPick\n      - test: b.TestFar\n"

const farRegistry = "primitive: z\nsummary: Does z.\ncode:\n  - z/\ninvariants:\n  - id: far\n    rule: Z is tested from b.\n    enforced_by:\n      - test: b.TestZ\n"

const proveSource = "package a\n\nfunc Pick(v int) int {\n\tif v > 10 {\n\t\treturn 2\n\t}\n\tif v < -10 &&\n\t\tv != -99 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n"

func TestProvePlanPicksTheChangedGuardsAndTheirNamedTests(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     proveSource,
		"a/a_test.go":                "package a\n\nfunc helper(v int) bool {\n\tif v > 0 {\n\t\treturn true\n\t}\n\treturn false\n}\n",
		"a/testdata/x.go":            proveSource,
		"a/inner/go.mod":             "module example.test/inner\n",
		"a/inner/i.go":               strings.Replace(proveSource, "package a", "package inner", 1),
		"c/c.go":                     strings.Replace(proveSource, "package a", "package c", 1),
		"a/ignored.go":               "//go:build ignore\n\n" + proveSource,
		"primitives/x/primitive.yml": proveRegistry,
	})
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatalf("load: %v %v", err, findings)
	}
	defer c.Close()
	got, err := provePlan(c, map[string][]int{
		"a/a.go":          {8},
		"a/a_test.go":     nil,
		"a/testdata/x.go": nil,
		"a/inner/i.go":    nil,
		"c/c.go":          {2, 3},
		"a/ignored.go":    nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []proveTarget{
		{File: "a/a.go", Lines: []int{7}, Guards: 1, Tests: []string{"TestPick"}, Elsewhere: []string{"b.TestFar"}},
		{File: "a/ignored.go", Lines: []int{6, 9}, Guards: 2, Excluded: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan for an edit to a condition's second line = %+v, want %+v", got, want)
	}
	got, err = provePlan(c, map[string][]int{"a/a.go": nil, "c/c.go": {4}})
	if err != nil {
		t.Fatal(err)
	}
	want = []proveTarget{
		{File: "a/a.go", Lines: []int{4, 7}, Guards: 2, Tests: []string{"TestPick"}, Elsewhere: []string{"b.TestFar"}},
		{File: "c/c.go", Lines: []int{4}, Guards: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan for a new file and an unowned one = %+v, want %+v", got, want)
	}
}

type proveStubs struct {
	built, ran  []string
	interruptOn string
}

func stubProve(t *testing.T, fail bool) *proveStubs {
	t.Helper()
	got := &proveStubs{}
	oldRun, oldBuild := runMutate, buildMutate
	t.Cleanup(func() { runMutate, buildMutate = oldRun, oldBuild })
	buildMutate = func(root, dir string, sigs <-chan os.Signal) (string, error) {
		got.built = append(got.built, root)
		if fail {
			return "", errors.New("no compiler")
		}
		return filepath.Join(dir, "mutate"), nil
	}
	runMutate = func(bin, root string, target proveTarget, sigs <-chan os.Signal, stdout, stderr io.Writer) error {
		got.ran = append(got.ran, target.File)
		if got.interruptOn == target.File {
			return primitives.ErrProveInterrupted
		}
		return nil
	}
	return got
}

func proveFixture(t *testing.T) string {
	t.Helper()
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"c/c.go":                     "package c\n",
		"z/z.go":                     "package z\n",
		"primitives/x/primitive.yml": proveRegistry,
		"primitives/z/primitive.yml": farRegistry,
	})
	return root
}

func writeGuarded(t *testing.T, root, file string) {
	t.Helper()
	pkg := path.Base(path.Dir(file))
	if err := os.WriteFile(filepath.Join(root, file), []byte(strings.Replace(proveSource, "package a", "package "+pkg, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func proveRun(t *testing.T, root string, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(root, append([]string{"prove", "--base", "HEAD"}, args...), strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestProveRefusesAGuardNoNamedTestCanReach(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "c/c.go")
	stubs := stubProve(t, false)
	code, out := proveRun(t, root)
	if code != 1 || len(stubs.built)+len(stubs.ran) > 0 || !strings.Contains(out, "UNPROVEN  no test the registry names for this file runs in ./c/") || strings.Contains(out, "named in other packages") {
		t.Fatalf("prove over an unowned guard: exit %d, built %v, ran %v\n%s", code, stubs.built, stubs.ran, out)
	}
	writeGuarded(t, root, "z/z.go")
	code, out = proveRun(t, root)
	if code != 1 || !strings.Contains(out, "named in other packages, which mutate does not run: b.TestZ") {
		t.Fatalf("prove over a guard named only from another package: exit %d\n%s", code, out)
	}
}

func TestProvePlanReadsNothingOutsideTheRepo(t *testing.T) {
	root := proveFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.go"), []byte(proveSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a", "out")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatalf("load: %v %v", err, findings)
	}
	defer c.Close()
	if got, err := provePlan(c, map[string][]int{"a/out/x.go": nil}); err == nil {
		t.Fatalf("provePlan read a file through a symlink out of the repo: %+v", got)
	}
	// A leaf symlink to a file the build constraints leave out: its build
	// tag is read only through the repository, so this is an error too.
	if err := os.WriteFile(filepath.Join(outside, "y.go"), []byte("//go:build ignore\n\n"+proveSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "y.go"), filepath.Join(root, "a", "y.go")); err != nil {
		t.Fatal(err)
	}
	if got, err := provePlan(c, map[string][]int{"a/y.go": nil}); err == nil {
		t.Fatalf("provePlan judged a build tag through a symlink out of the repo: %+v", got)
	}
}

func TestProvePlanRefusesAFileThatDoesNotParse(t *testing.T) {
	root := proveFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a/broken.go"), []byte("package a\n\nfunc {\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatalf("load: %v %v", err, findings)
	}
	defer c.Close()
	if got, err := provePlan(c, map[string][]int{"a/broken.go": nil}); err == nil {
		t.Fatalf("provePlan over a file that does not parse = %+v, want an error", got)
	}
}

func TestBuildsJudgesTheBytesItIsGiven(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a/f.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if builds(root, "a/f.go", []byte("//go:build ignore\n\npackage a\n")) {
		t.Fatal("builds judged the file on disk, not the bytes read through the root")
	}
	if !builds(root, "a/f.go", []byte("package a\n")) {
		t.Fatal("builds left out a file with no constraint")
	}
}

func TestProveListsFilesTheBuildConstraintsLeaveOut(t *testing.T) {
	root := proveFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a/only.go"), []byte("//go:build ignore\n\n"+proveSource), 0o600); err != nil {
		t.Fatal(err)
	}
	stubs := stubProve(t, false)
	code, out := proveRun(t, root)
	if code != 0 || len(stubs.built)+len(stubs.ran) > 0 || !strings.Contains(out, "a/only.go: 2 guard(s)") ||
		!strings.Contains(out, "  SKIPPED  the build constraints leave this file out") || !strings.Contains(out, ", 1 left out by build constraints\n") {
		t.Fatalf("prove over a file the build leaves out: exit %d, built %v, ran %v\n%s", code, stubs.built, stubs.ran, out)
	}
}

func TestProveStopsOnASignal(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	writeGuarded(t, root, "a/b.go")
	stubs := stubProve(t, false)
	var tmp string
	build := buildMutate
	buildMutate = func(root, dir string, sigs <-chan os.Signal) (string, error) {
		tmp = dir
		return build(root, dir, sigs)
	}
	stubs.interruptOn = "a/a.go"
	code, out := proveRun(t, root)
	if code != 130 || !reflect.DeepEqual(stubs.ran, []string{"a/a.go"}) || !strings.Contains(out, "interrupted") {
		t.Fatalf("prove after mutate was interrupted: exit %d, ran %v\n%s", code, stubs.ran, out)
	}
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prove left its build directory %s: %v", tmp, err)
	}
	// A signal that comes while mutate builds stops the run before any
	// mutant is made.
	defer func(old func() (<-chan os.Signal, func())) { notifySignals = old }(notifySignals)
	notifySignals = func() (<-chan os.Signal, func()) {
		sigs := make(chan os.Signal, 1)
		sigs <- os.Interrupt
		return sigs, func() {}
	}
	stubs.ran, stubs.interruptOn = nil, ""
	if code, out := proveRun(t, root); code != 130 || len(stubs.ran) > 0 {
		t.Fatalf("prove with a signal before its first run: exit %d, ran %v\n%s", code, stubs.ran, out)
	}
}

func TestProveInterruptedBuild(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	original := notifySignals
	t.Cleanup(func() { notifySignals = original })
	notifySignals = func() (<-chan os.Signal, func()) {
		ch := make(chan os.Signal, 1)
		ch <- os.Interrupt
		return ch, func() {}
	}
	t.Setenv("GOPROXY", "off")
	code, out := proveRun(t, root)
	if code != 130 || !strings.Contains(out, "interrupted") || strings.Contains(out, "UNPROVEN") {
		t.Fatalf("interruption before compilation: exit %d\n%s", code, out)
	}
}

func TestProveWhenChildHandlesInterruptFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell script executable")
	}
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	writeGuarded(t, root, "a/b.go")
	bin := filepath.Join(t.TempDir(), "mutate")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 130\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	original := buildMutate
	t.Cleanup(func() { buildMutate = original })
	buildMutate = func(string, string, <-chan os.Signal) (string, error) { return bin, nil }
	code, out := proveRun(t, root)
	if code != 130 || !strings.Contains(out, "interrupted") || strings.Contains(out, "UNPROVEN") || strings.Contains(out, "a/b.go") {
		t.Fatalf("mutate handled Ctrl-C: exit %d\n%s", code, out)
	}
}

func TestRunMutateReportsAnInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM to pass on Windows")
	}
	bin := filepath.Join(t.TempDir(), "mutate")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGTERM
	if err := runMutate(bin, t.TempDir(), proveTarget{File: "a/a.go", Lines: []int{1}, Tests: []string{"TestX"}}, sigs, io.Discard, io.Discard); !errors.Is(err, primitives.ErrProveInterrupted) {
		t.Fatalf("runMutate after a signal = %v, want primitives.ErrProveInterrupted", err)
	}
}

func TestWaitForwardingPassesTheSignalToMutate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM to pass on Windows")
	}
	mark := filepath.Join(t.TempDir(), "got")
	cmd := exec.Command("sh", "-c", `trap 'echo restored > "$0"; exit 0' TERM; echo ready; while :; do sleep 0.05; done`, mark)
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(ready).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGTERM
	type result struct {
		got os.Signal
		err error
	}
	done := make(chan result, 1)
	go func() { got, err := primitives.WaitForwarding(cmd, sigs); done <- result{got, err} }()
	select {
	case r := <-done:
		if body, _ := os.ReadFile(mark); r.got != syscall.SIGTERM || r.err != nil || string(body) != "restored\n" {
			t.Fatalf("waitForwarding = %v, %v; child wrote %q", r.got, r.err, body)
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("waitForwarding did not pass SIGTERM on: the child is still running")
	}
}

func TestProveRefusesAnUnknownArgument(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	stubs := stubProve(t, false)
	for _, args := range [][]string{{"--bogus"}, {"--base"}, {"--base", "--plan"}, {"--base", "-x"}} {
		var stdout, stderr bytes.Buffer
		code := run(root, append([]string{"prove"}, args...), strings.NewReader(""), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "usage: primitives prove") || len(stubs.built)+len(stubs.ran) > 0 {
			t.Fatalf("prove %v: exit %d, built %v, ran %v\n%s%s", args, code, stubs.built, stubs.ran, stdout.String(), stderr.String())
		}
	}
}

func TestProvePlanRunsNothing(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	stubs := stubProve(t, false)
	code, out := proveRun(t, root, "--plan")
	if code != 0 || len(stubs.built)+len(stubs.ran) > 0 || !strings.Contains(out, "  tests: TestPick\n") || !strings.Contains(out, "(plan only)") {
		t.Fatalf("plan over a named guard: exit %d, built %v, ran %v\n%s", code, stubs.built, stubs.ran, out)
	}
	writeGuarded(t, root, "c/c.go")
	if code, out := proveRun(t, root, "--plan"); code != 1 || len(stubs.built)+len(stubs.ran) > 0 {
		t.Fatalf("plan over an unnamed guard: exit %d\n%s", code, out)
	}
}

func TestProvePassesWhenEveryRunPasses(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	stubs := stubProve(t, false)
	code, out := proveRun(t, root)
	if code != 0 || len(stubs.built) != 1 || !reflect.DeepEqual(stubs.ran, []string{"a/a.go"}) || !strings.Contains(out, "1 proven, 0 with") {
		t.Fatalf("prove with every run passing: exit %d, built %v, ran %v\n%s", code, stubs.built, stubs.ran, out)
	}
	stubs = stubProve(t, true)
	if code, out := proveRun(t, root); code != 2 || !strings.Contains(out, "no compiler") || len(stubs.ran) > 0 {
		t.Fatalf("prove when mutate does not build: exit %d, ran %v\n%s", code, stubs.ran, out)
	}
}

func TestChangedLinesSeesEditsCommitsAndNewFiles(t *testing.T) {
	root := proveFixture(t)
	start := strings.TrimSpace(gitOut(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nvar A = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", "edit a")
	if err := os.WriteFile(filepath.Join(root, "c/c.go"), []byte("package c\n\nvar C = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "c/new.go"), []byte("package c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "c/notes.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := changedLines(root, start)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]int{"a/a.go": {2, 3}, "c/c.go": {2, 3}, "c/new.go": nil}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changedLines = %#v, want %#v", got, want)
	}
}

func TestChangedLinesRefusesABaseThatDoesNotResolve(t *testing.T) {
	root := proveFixture(t)
	writeGuarded(t, root, "a/a.go")
	if got, err := changedLines(root, "nosuchref"); err == nil || !strings.Contains(err.Error(), "nosuchref") {
		t.Fatalf("changedLines(nosuchref) = %v, %v, want an error naming the ref", got, err)
	}
	stubs := stubProve(t, false)
	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"prove", "--plan", "--base", "nosuchref"}, strings.NewReader(""), &stdout, &stderr); code != 2 || len(stubs.built)+len(stubs.ran) > 0 {
		t.Fatalf("prove --base nosuchref: exit %d, built %v, ran %v\n%s%s", code, stubs.built, stubs.ran, stdout.String(), stderr.String())
	}
}

func TestChangedLinesReadsAnyDiffConfigAndPathName(t *testing.T) {
	root := proveFixture(t)
	start := strings.TrimSpace(gitOut(t, root, "rev-parse", "HEAD"))
	untracked := `q"t/q.go`
	if runtime.GOOS == "windows" {
		// Windows forbids double quotes in filenames; TestParseZeroContextDiffKeepsNewSideLines
		// still covers quoted diff headers with embedded '"' on all OSes.
		untracked = `q't/q.go`
	}
	files := map[string]string{"sp ace/s.go": "package s\n", "é/e.go": "package e\n", untracked: "package q\n", "ign/i.go": "package i\n", ".gitignore": "ign/\n"}
	for name, body := range files {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitOut(t, root, "add", "sp ace", "é", ".gitignore")
	gitOut(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "odd names")
	want := map[string][]int{"sp ace/s.go": {1}, "é/e.go": {1}, untracked: nil}
	for _, cfg := range [][]string{nil, {"diff.noprefix", "true"}, {"diff.mnemonicPrefix", "true"}, {"core.quotePath", "true"}} {
		if cfg != nil {
			gitOut(t, root, "config", cfg[0], cfg[1])
		}
		got, err := changedLines(root, start)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("with %v: changedLines = %#v, %v, want %#v", cfg, got, err, want)
		}
		if cfg != nil {
			gitOut(t, root, "config", "--unset", cfg[0])
		}
	}
}

func TestChangedLinesDiffsFromTheMergeBase(t *testing.T) {
	root := proveFixture(t)
	commit := func(file, body, msg string) {
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		gitOut(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", msg)
	}
	gitOut(t, root, "checkout", "-q", "-b", "upstream")
	commit("c/c.go", "package c\n\nvar C = 1\n", "upstream moves on")
	gitOut(t, root, "checkout", "-q", "-")
	commit("a/a.go", "package a\n\nvar A = 1\n", "branch work")
	got, err := changedLines(root, "upstream")
	if want := map[string][]int{"a/a.go": {2, 3}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("changedLines(upstream) = %#v, %v, want %#v", got, err, want)
	}
}

func TestProveReportsTheGuardItsNamedTestsMiss(t *testing.T) {
	bin := filepath.Join(t.TempDir(), mutateBinaryName())
	if out, err := exec.Command("go", "build", "-o", bin, "../mutate").CombinedOutput(); err != nil {
		t.Fatalf("build mutate: %v\n%s", err, out)
	}
	defer func(old func(string, string, <-chan os.Signal) (string, error)) { buildMutate = old }(buildMutate)
	buildMutate = func(string, string, <-chan os.Signal) (string, error) { return bin, nil }
	t.Setenv("GOWORK", "off")
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.21\n",
		"a/a.go":                     "package a\n",
		"a/a_test.go":                "package a\n\nimport \"testing\"\n\nfunc TestPick(t *testing.T) {\n\tif Pick(11) != 2 || Pick(0) != 0 {\n\t\tt.Fatal(\"wrong band\")\n\t}\n}\n\nfunc TestPickAll(t *testing.T) {\n\tif Pick(-11) != 1 {\n\t\tt.Fatal(\"wrong band\")\n\t}\n}\n",
		"primitives/x/primitive.yml": proveRegistry,
	})
	start := strings.TrimSpace(gitOut(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte(proveSource), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", "add Pick")
	var stdout, stderr bytes.Buffer
	code := run(root, []string{"prove", "--base", start}, strings.NewReader(""), &stdout, &stderr)
	out := stdout.String()
	if code != 1 || !strings.Contains(out, "SURVIVED  a.go:7 never") || strings.Contains(out, "a.go:4") ||
		!strings.Contains(out, "0 proven, 1 with a guard no named test catches") {
		t.Fatalf("prove over a committed change: exit %d\n%s%s", code, out, stderr.String())
	}
}

func gitOut(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
