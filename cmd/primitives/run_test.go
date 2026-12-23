package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func fixtureRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestOnlyLintAndStopRunOnARegistryThatDoesNotParse(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\nowner: nobody\ncode:\n  - a/\n",
	})
	for _, args := range [][]string{nil, {"for", "a/a.go"}, {"show", "x"}, {"gen", "--check"}, {"judge"}} {
		var stdout, stderr bytes.Buffer
		if code := run(root, args, strings.NewReader(""), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "does not parse") {
			t.Errorf("primitives %v on a broken registry: exit %d, stderr %q; want 1 and the findings", args, code, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"lint"}, strings.NewReader(""), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "unknown key") {
		t.Errorf("lint on a broken registry: exit %d, stderr %q; want 1 and the finding", code, stderr.String())
	}
}

func TestHookReadsTheEventRunIsGiven(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"b/b.go":                     "package b\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\ntwins:\n  - job: Doing x\n    why: Not merged yet.\n    sites:\n      - path: a/a.go\n        note: first\n      - path: b/b.go\n        note: second\n",
	})
	if err := os.WriteFile(filepath.Join(root, "b/b.go"), []byte("package b // changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	event := `{"hook_event_name":"PostToolUse","session_id":"s1"}`
	if code := run(root, []string{"hook"}, strings.NewReader(event), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "You changed b/b.go") {
		t.Errorf("primitives hook: exit %d, stdout %q; want the same-job notice for the event on its stdin", code, stdout.String())
	}
}

func TestStopSkipsTestdataPackages(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":            "module example.test/m\n",
		"a/a.go":            "package a\n",
		"a/testdata/bad.go": "package bad\n",
	})
	groups := changedPackageGroups(root, []string{"a/a.go", "a/testdata/bad.go"})
	if len(groups) != 1 || len(groups[0].pkgs) != 1 || groups[0].pkgs[0] != "./a" {
		t.Errorf("changedPackageGroups = %+v, want ./a alone: a testdata tree exists to be wrong", groups)
	}
}

func TestStopSkipsUnderscoreAndDotPackages(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                   "module example.test/m\n",
		"a/a.go":                   "package a\n",
		"fixtures/_overlay/bad.go": "package bad\n",
		"fixtures/.hidden/bad.go":  "package bad\n",
		"fixtures/_overlay/go.mod": "module example.test/overlay\n",
	})
	groups := changedPackageGroups(root, []string{"a/a.go", "fixtures/_overlay/bad.go", "fixtures/.hidden/bad.go"})
	if len(groups) != 1 || len(groups[0].pkgs) != 1 || groups[0].pkgs[0] != "./a" {
		t.Errorf("changedPackageGroups = %+v, want ./a alone: go skips _ and . directories", groups)
	}
	if mods := changedModules(root, []string{"fixtures/_overlay/go.mod"}); len(mods) != 0 {
		t.Errorf("changedModules = %+v, want none for _-prefixed overlay module", mods)
	}
}

func TestStopDoesNotRetestATreeThatPassed(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		".gitignore":                      ".gofastr/\n",
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                          "package a\n\nfunc One() int { return 1 }\n",
		"a/a_test.go":                     "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"One is not 1\")\n\t}\n}\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc One() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var control bytes.Buffer
	if run(root, []string{"stop"}, strings.NewReader(`{}`), &control, io.Discard); !strings.Contains(control.String(), "One is not 1") {
		t.Fatalf("control: stop over the failing tree did not report the failure: %q", control.String())
	}
	head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	rememberTold(root, "stop-pass", []string{treeState(root, strings.TrimSpace(string(head)), []string{"a/a.go"})})
	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"stop"}, strings.NewReader(`{}`), &stdout, &stderr); code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("stop over a tree recorded as passing: exit %d, stdout %q, stderr %q; want it let go without running the tests again", code, stdout.String(), stderr.String())
	}
}

func TestHookStateIsKeptOnlyForANameableSession(t *testing.T) {
	root := t.TempDir()
	for _, session := range []string{"", "a b", "../escape", "a/b", strings.Repeat("x", 81)} {
		rememberTold(root, session, []string{"f.go"})
		if got := toldFiles(root, session); got != nil {
			t.Errorf("session %q was remembered as %v: a name outside the pattern must be told every time", session, got)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(root, hookStateDir)); len(entries) > 0 {
		t.Errorf("an unnameable session wrote hook state: %v", entries)
	}
	if err := os.MkdirAll(filepath.Join(root, hookStateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, hookStateDir, "a b"), []byte("f.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := toldFiles(root, "a b"); got != nil {
		t.Errorf("state planted under an unnameable session was read: %v", got)
	}
	rememberTold(root, "ok-1_A", []string{"f.go"})
	if got := toldFiles(root, "ok-1_A"); len(got) != 1 || got[0] != "f.go" {
		t.Errorf("a nameable session was not remembered: %v", got)
	}
	info, err := os.Stat(filepath.Join(root, hookStateDir, "ok-1_A"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("hook state file mode %v, want 0600", info.Mode().Perm())
	}
}

func TestStopBuildsAChangedModuleWhole(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                     "package a\n",
		"b/b.go":                     "package b\n\nvar _ = doesNotExist\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test/m\n\ngo 1.24\n\n// changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	run(root, []string{"stop"}, strings.NewReader(`{}`), &stdout, io.Discard)
	if out := stdout.String(); !strings.Contains(out, "go build ./... failed") || !strings.Contains(out, "doesNotExist") {
		t.Fatalf("stop after a go.mod change did not report the unchanged package that no longer builds: %q", out)
	}
}

func TestStopLeavesNoBuiltProgram(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                     "package a\n",
		"app/go.mod":                 "module example.test/app\n\ngo 1.24\n",
		"app/main.go":                "package main\n\nfunc main() {}\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	putFixture(t, root, "app/go.mod", "module example.test/app\n\ngo 1.24\n\n// changed\n")
	stopOutput := func() string {
		t.Helper()
		var stdout bytes.Buffer
		run(root, []string{"stop"}, strings.NewReader(`{}`), &stdout, io.Discard)
		return stdout.String()
	}
	if out := stopOutput(); strings.Contains(out, "go build") {
		t.Fatalf("stop blocked a module that builds: %q", out)
	}
	entries, err := os.ReadDir(filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "go.mod main.go" {
		t.Fatalf("app holds %q after stop, want only go.mod and main.go", got)
	}

	// A skipped build leaves no program either. This one compiles and fails
	// only at link time, so stop must have built the whole program.
	putFixture(t, root, "app/main.go", "package main\n\nfunc missing()\n\nfunc main() { missing() }\n")
	putFixture(t, root, "app/main.s", "")
	if out := stopOutput(); !strings.Contains(out, "go build ./... failed") || !strings.Contains(out, "relocation target main.missing not defined") {
		t.Fatalf("stop did not report the program that no longer links: %q", out)
	}
}

// TestAMainThatMovedOnIsNotThisBranchsChange: origin/main gained commits
// after the branch started. What only main changed is not the branch's, for
// stop, check and judge, also while main is being merged in.
func TestAMainThatMovedOnIsNotThisBranchsChange(t *testing.T) {
	entry := func(id string) string {
		return "primitive: " + id + "\nsummary: Does " + id + ".\ncode:\n  - " + id + "/\non_change:\n  - \"Look at the callers of " + id + ".\"\ninvariants:\n" +
			"  - id: holds\n    rule: " + id + " holds.\n    judge: Does this break " + id + "?\n"
	}
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("a, b"),
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                          "package a\n",
		"b/b.go":                          "package b\n",
		"c/c.go":                          "package c\n",
		"primitives/a/primitive.yml":      entry("a"),
		"primitives/b/primitive.yml":      entry("b"),
	})
	gitRun(t, root, "checkout", "-q", "-b", "moved")
	putFixture(t, root, "b/b.go", "package b\n\nfunc B() {}\n")
	putFixture(t, root, "c/c.go", "package c\n\nfunc C() {}\n")
	for _, id := range []string{"a", "b"} {
		putFixture(t, root, "primitives/"+id+"/primitive.yml", strings.Replace(entry(id), id+" holds.", id+" always holds.", 1))
	}
	commitFixture(t, root, "main moves on", "-A")
	gitRun(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitRun(t, root, "checkout", "-q", "-b", "work", "HEAD~1")
	putFixture(t, root, "a/a.go", "package a\n\nfunc A() {}\n")
	putFixture(t, root, "primitives/a/primitive.yml", strings.Replace(entry("a"), "Does a.", "Does a well.", 1))
	commitFixture(t, root, "work", "-A")
	putFixture(t, root, "a/more.go", "package a\n\nfunc More() {}\n")
	putFixture(t, root, "c/c.go", "// Package c is only commented here.\npackage c\n")

	verify := func(when string, want []string) {
		t.Helper()
		report := runCheckJSON(t, root, "check", "--json")
		if !slices.Equal(report.Changed, want) || len(report.RuleEdits) != 0 {
			t.Errorf("%s: check lists %v and rule edits %+v, want %v and none", when, report.Changed, report.RuleEdits, want)
		}
		if out := commandOutput(t, root, 0, "judge"); !strings.Contains(out, "Does this break a?") || strings.Contains(out, "Does this break b?") {
			t.Errorf("%s: judge does not ask about the branch's part alone:\n%s", when, out)
		}
	}
	own := []string{"a/a.go", "a/more.go", "primitives/a/primitive.yml"}
	verify("behind main", own)
	code, msg := stopDecision(t, root, `{"session_id":"s1"}`)
	if code != 2 || !strings.Contains(msg, "Look at the callers of a.") {
		t.Errorf("stop = %d without the reminder for the branch's own change:\n%s", code, msg)
	}
	for _, other := range []string{"callers of b", "a/holds", "b/holds"} {
		if strings.Contains(msg, other) {
			t.Errorf("stop blames the branch for what main changed (%s):\n%s", other, msg)
		}
	}

	if err := os.RemoveAll(filepath.Join(root, ".gofastr")); err != nil {
		t.Fatal(err)
	}
	commitFixture(t, root, "more", "a/more.go")
	gitRun(t, root, "checkout", "-q", "--", "c/c.go")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "--no-commit", "--no-ff", "origin/main")
	verify("while main is merged in", own)
}

func TestAMergeWithoutItsRecordIsNotThisBranchsChange(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		"go.mod":                          "module example.test/m\n",
		"a/a.go":                          "package a\n",
		"a/b.go":                          "package a\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	gitRun(t, root, "branch", "work")
	putFixture(t, root, "a/b.go", "package a\n\nfunc B() {}\n")
	commitFixture(t, root, "main moves on", "-A")
	gitRun(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitRun(t, root, "checkout", "-q", "work")
	putFixture(t, root, "a/a.go", "package a\n\nfunc A() {}\n")
	commitFixture(t, root, "work", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "--squash", "origin/main")
	if report := runCheckJSON(t, root, "check", "--json"); !slices.Equal(report.Changed, []string{"a/a.go"}) {
		t.Errorf("after a squashed merge of main check lists %v, want a/a.go", report.Changed)
	}
}

func TestABaseWithNoSharedCommitIsComparedDirectly(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		"go.mod":                          "module example.test/m\n",
		"a/a.go":                          "package a\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	gitRun(t, root, "branch", "work")
	gitRun(t, root, "checkout", "-q", "--orphan", "apart")
	putFixture(t, root, "a/a.go", "package a\n\nfunc Apart() {}\n")
	commitFixture(t, root, "apart", "-A")
	gitRun(t, root, "checkout", "-q", "work")
	if report := runCheckJSON(t, root, "check", "--base", "apart", "--json"); !slices.Equal(report.Changed, []string{"a/a.go"}) {
		t.Errorf("against a base with no shared commit check lists %v, want a/a.go", report.Changed)
	}
}
