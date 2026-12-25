package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// cognitBody scores 36 under gocognit: each nested if adds its depth.
const cognitBody = `(a, b, c, d, e, f, g, h int) int {
	if a > 0 {
		if b > 0 {
			if c > 0 {
				if d > 0 {
					if e > 0 {
						if f > 0 {
							if g > 0 {
								if h > 0 {
									return 1
								}
							}
						}
					}
				}
			}
		}
	}
	return 0
}
`

// cognitDeeper is cognitBody with one more nested if: 45.
var cognitDeeper = strings.Replace(cognitBody, "\t\t\t\t\t\t\t\t\treturn 1\n", "\t\t\t\t\t\t\t\t\tif a > h {\n\t\t\t\t\t\t\t\t\t\treturn 1\n\t\t\t\t\t\t\t\t\t}\n", 1)

// cognitSimple scores 6, under the threshold.
const cognitSimple = `(a, b, c, d, e, f, g, h int) int {
	if a > 0 {
		if b > 0 {
			if c > 0 {
				return 1
			}
		}
	}
	return 0
}
`

func cognitSource(fn, body string) string { return "package p\n\nfunc " + fn + body }

//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateOnlyLetsScoresFall(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds gocognit through go install")
	}
	g := newGateRepo(t, "gocognit.sh")
	g.write("a/a.go", cognitSource("A", cognitBody))
	g.write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	cognitFirstBaseline(g)
	cognitNoNewLines(g)
	cognitNoGrowthOrRename(g)
	cognitLowerScoresLeaveTheList(g)
	cognitUnparsableAndInit(g)
}

func cognitBaseline(g *gateRepo) string { return g.read("scripts/gocognit-baseline.txt") }

// cognitFirstBaseline: a missing baseline fails, and the first --rebaseline
// writes every function found.
func cognitFirstBaseline(g *gateRepo) {
	g.t.Helper()
	g.mustFail("a run with no baseline", "missing baseline")
	g.mustPass("the first --rebaseline", "--rebaseline")
	if !strings.Contains(cognitBaseline(g), "\n36 a/a.go A\n") {
		g.t.Fatalf("the first baseline does not list A at 36:\n%s", cognitBaseline(g))
	}
	g.mustPass("the baselined tree")
}

// cognitNoNewLines: a malformed line fails, an empty list accepts nothing,
// and --rebaseline never adds a function.
func cognitNoNewLines(g *gateRepo) {
	g.t.Helper()
	g.write("scripts/gocognit-baseline.txt", "36 a/a.go\n")
	g.mustFail("a line with no function", "are not")
	g.write("scripts/gocognit-baseline.txt", "# only a comment\n\n")
	out := g.mustFail("a function against an empty baseline", "does not list")
	if !strings.Contains(out, "36 a/a.go A") {
		g.t.Fatalf("the failure does not name the function and its score:\n%s", out)
	}
	g.mustFail("--rebaseline with a new function", "may not rise", "--rebaseline")
	if strings.Contains(cognitBaseline(g), "a/a.go") {
		g.t.Fatalf("--rebaseline wrote the new function:\n%s", cognitBaseline(g))
	}
	g.write("scripts/gocognit-baseline.txt", "36 a/a.go A\n")
	g.mustPass("the hand-listed function")
}

// cognitNoGrowthOrRename: a listed function that grows fails and keeps its
// old line; the same function moved to another file, or renamed, is new.
func cognitNoGrowthOrRename(g *gateRepo) {
	g.t.Helper()
	g.write("a/a.go", cognitSource("A", cognitDeeper))
	g.mustFail("a grown function", "got more complex")
	g.mustFail("--rebaseline with a grown function", "45 a/a.go A (listed: 36)", "--rebaseline")
	if !strings.Contains(cognitBaseline(g), "\n36 a/a.go A\n") {
		g.t.Fatalf("--rebaseline changed the grown function's line:\n%s", cognitBaseline(g))
	}
	g.write("a/a.go", "package p\n")
	g.write("b/b.go", "package b\n\nfunc B() int { return 1 }\n\nfunc A"+cognitBody)
	out := g.mustFail("a moved function", "does not list")
	if !strings.Contains(out, "b/b.go A") || !strings.Contains(out, "a/a.go A: listed 36") {
		g.t.Fatalf("the move's new and stale lines were not both named:\n%s", out)
	}
	g.write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	g.write("a/a.go", cognitSource("Renamed", cognitBody))
	g.mustFail("a renamed function", "does not list")
}

// cognitLowerScoresLeaveTheList: a function that got simpler fails until
// --rebaseline lowers its line, so the room it freed cannot be spent
// elsewhere; under the threshold, --rebaseline drops the line.
func cognitLowerScoresLeaveTheList(g *gateRepo) {
	g.t.Helper()
	g.write("a/a.go", cognitSource("A", cognitBody))
	g.write("scripts/gocognit-baseline.txt", "45 a/a.go A\n")
	g.mustFail("a listed score above the code's", "higher than the code's")
	g.mustPass("--rebaseline", "--rebaseline")
	if !strings.Contains(cognitBaseline(g), "\n36 a/a.go A\n") {
		g.t.Fatalf("--rebaseline did not lower the line to 36:\n%s", cognitBaseline(g))
	}
	g.mustPass("the lowered baseline")
	g.write("a/a.go", cognitSource("A", cognitSimple))
	g.mustFail("a function now under the threshold", "or gone")
	g.mustPass("--rebaseline", "--rebaseline")
	if strings.Contains(cognitBaseline(g), "a/a.go") {
		g.t.Fatalf("--rebaseline kept the simplified function:\n%s", cognitBaseline(g))
	}
	g.mustPass("the emptied baseline")
}

// cognitUnparsableAndInit: a file gocognit cannot parse fails the gate
// rather than going unscored, and functions sharing a name in one file
// (init) pair up by score, so the lower one cannot take the higher one's room.
func cognitUnparsableAndInit(g *gateRepo) {
	g.t.Helper()
	g.write("b/b.go", "package b\n\nfunc B( {\n")
	g.mustFail("an unparsable file", "could not score every file")
	g.write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	g.write("a/a.go", "package p\n\nfunc init"+cognitInit(cognitBody)+"\nfunc init"+cognitInit(cognitDeeper))
	g.write("scripts/gocognit-baseline.txt", "36 a/a.go init\n45 a/a.go init\n")
	g.mustPass("two listed init funcs")
	g.write("scripts/gocognit-baseline.txt", "36 a/a.go init\n36 a/a.go init\n")
	g.mustFail("an init that outgrew its pair", "45 a/a.go init (listed: 36)")
}

//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateReadsUntrackedFiles(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds gocognit through go install")
	}
	g := newGateRepo(t, "gocognit.sh")
	g.write("a/a.go", cognitSource("A", cognitBody))
	g.mustPass("the first --rebaseline", "--rebaseline")
	gateReadsUntrackedFiles(g, cognitSource("New", cognitBody))
}

//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateRefusesMissingTrackedFile(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds gocognit through go install")
	}
	g := newGateRepo(t, "gocognit.sh")
	g.write("a/a.go", cognitSource("A", cognitBody))
	g.write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	g.mustPass("the first --rebaseline", "--rebaseline")
	// The deletion stays unstaged, as a split commit leaves it: the index
	// still lists b/b.go and the working tree does not hold it.
	if err := os.Remove(filepath.Join(g.dir, "b", "b.go")); err != nil {
		t.Fatal(err)
	}
	out, err := g.runUnstaged()
	if err == nil || !strings.Contains(out, "b.go") {
		t.Fatalf("expected the gate to report missing tracked b.go, got %v:\n%s", err, out)
	}
}

//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateMakesAnEditedFunctionSimpler(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds gocognit through go install")
	}
	r := newCognitEditRepo(t)
	r.pass("an unchanged tree", "--base", r.base)
	cognitEditsOutsideAListedFunctionPass(r)
	cognitEditsInsideAListedFunctionFail(r)
	cognitEditsAreFoundFromEveryBase(r)
	cognitAMergeCountsOnlyTheBranch(r)
	r.mustFail("an unknown base", "is not a commit", "--base", "no-such-rev")

	// Brought under the threshold, it passes once its line is dropped.
	r.write("a/a.go", "package p\n\n// A is listed.\nfunc A"+cognitSimple+"\nfunc Small() int {\n\treturn 1\n}\n")
	r.pass("--rebaseline", "--rebaseline")
	r.pass("a listed function brought under the threshold")
}

// cognitEditRepo is a gate repository whose first commit, base, holds
// src: A, listed at 36, beside Small.
type cognitEditRepo struct {
	*gateRepo
	src, base string
}

func newCognitEditRepo(t *testing.T) *cognitEditRepo {
	t.Helper()
	// A's raw string holds a line that is a lone closing brace, and a
	// //line directive renumbers the lines after it; neither may end A's
	// span early.
	body := strings.Replace(cognitBody, " int {\n", " int {\n\t_ = `\n}\n`\n//line elsewhere.go:1\n", 1)
	r := &cognitEditRepo{gateRepo: newGateRepo(t, "gocognit.sh")}
	r.src = "package p\n\n// A is listed.\nfunc A" + body + "\nfunc Small() int {\n\treturn 1\n}\n"
	r.write("a/a.go", r.src)
	r.pass("--rebaseline", "--rebaseline")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "base")
	r.base = r.git("rev-parse", "HEAD")
	return r
}

func (r *cognitEditRepo) pass(why string, args ...string) { r.t.Helper(); r.mustPass(why, args...) }

func (r *cognitEditRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// edit writes src with old replaced by new.
func (r *cognitEditRepo) edit(old, new string) {
	r.t.Helper()
	r.write("a/a.go", strings.Replace(r.src, old, new, 1))
}

// fail runs the gate and fails the test unless it names A as edited.
func (r *cognitEditRepo) fail(why string, args ...string) {
	r.t.Helper()
	out, err := r.run(args...)
	if err == nil || !strings.Contains(out, "edits functions that score over") || !strings.Contains(out, "36 a/a.go A") {
		r.t.Fatalf("%s passed, or did not name A: %v\n%s", why, err, out)
	}
}

func cognitEditsOutsideAListedFunctionPass(r *cognitEditRepo) {
	r.t.Helper()
	r.edit("\treturn 1\n}\n", "\treturn 2\n}\n")
	r.pass("an edit to a small function beside a listed one", "--base", r.base)
	r.edit("// A is listed.", "// A is still listed.")
	r.pass("an edit to a listed function's doc comment", "--base", r.base)
}

// A changed, added or deleted line inside a listed function fails,
// including one after its raw string and its //line directive.
func cognitEditsInsideAListedFunctionFail(r *cognitEditRepo) {
	r.t.Helper()
	r.edit("\treturn 0\n", "\treturn 2\n")
	r.fail("a changed line in a listed function", "--base", r.base)
	r.edit("\tif a > 0 {\n", "\t// note\n\tif a > 0 {\n")
	r.fail("an added line in a listed function", "--base", r.base)
	r.edit("\treturn 0\n", "")
	r.fail("a deleted line in a listed function", "--base", r.base)
	// Two changed files make the touched list span lines, which BSD awk
	// refused as a -v value.
	r.write("b/b.go", "package p\n\nfunc B() int {\n\treturn 1\n}\n")
	r.git("add", "-N", "b/b.go")
	r.edit("\treturn 0\n", "\treturn 2\n")
	r.fail("a listed function edited beside another file", "--base", r.base)
	r.git("rm", "-q", "--cached", "b/b.go")
	if err := os.Remove(filepath.Join(r.dir, "b", "b.go")); err != nil {
		r.t.Fatal(err)
	}
}

// CI's pull request base and the merge-base with main are used too; git's
// diff.noprefix does not hide the edit; and the gate builds gocognit from
// a warm module cache with no proxy.
func cognitEditsAreFoundFromEveryBase(r *cognitEditRepo) {
	r.t.Helper()
	r.edit("\treturn 0\n", "\treturn 2\n")
	env := r.env
	r.env = append(env[:len(env):len(env)], "GOFASTR_AFFECTED_BASE="+r.base)
	r.fail("an edit against GOFASTR_AFFECTED_BASE")
	r.env = append(env[:len(env):len(env)], "GOPROXY=off")
	r.fail("an edit with no module proxy", "--base", r.base)
	r.env = env
	r.git("config", "diff.noprefix", "true")
	r.fail("an edit with diff.noprefix set", "--base", r.base)
	r.git("config", "--unset", "diff.noprefix")
	r.git("checkout", "-q", "-b", "work")
	r.git("branch", "-f", "main", r.base)
	r.fail("an edit against the merge-base with main")
	r.write("a/a.go", r.src)
}

// A merge does not count what it brings in from main as an edit, and
// still counts the branch's own.
func cognitAMergeCountsOnlyTheBranch(r *cognitEditRepo) {
	r.t.Helper()
	r.git("checkout", "-q", "main")
	r.edit("\treturn 0\n", "\treturn 2\n")
	r.git("commit", "-q", "-am", "main edits A")
	r.git("checkout", "-q", "work")
	r.git("merge", "-q", "--no-ff", "--no-commit", "main")
	r.pass("a merge of main's edit to a listed function")
	r.git("merge", "--abort")
	r.edit("\tif a > 0 {\n", "\t// note\n\tif a > 0 {\n")
	r.git("commit", "-q", "-am", "work edits A")
	r.git("merge", "-q", "--no-ff", "--no-commit", "main")
	r.fail("a merge over the branch's own edit to a listed function")
	r.git("merge", "--abort")
}

// cognitInit turns a cognitBody-shaped function into an init body.
func cognitInit(body string) string {
	return strings.NewReplacer(
		"(a, b, c, d, e, f, g, h int) int {", "() {\n\ta, b, c, d, e, f, g, h := 1, 1, 1, 1, 1, 1, 1, 1",
		"return 1", "_ = a",
		"\treturn 0\n", "",
	).Replace(body)
}

func TestCognitThresholdOnlyGoesDown(t *testing.T) {
	t.Parallel()
	const highest = 15 // Lower this with the script's THRESHOLD; never raise it.
	checkThresholdOnlyGoesDown(t, "gocognit.sh", "gocognit", "-over", regexp.MustCompile(`(^|\s)-{1,2}(over|top)(\s|=|$)`), highest)
}

// The pre-commit hook runs the gate and stops the commit when it fails,
// whatever skip variable is set. The hook itself is run, so a wrapper,
// an early exit or a heredoc around the line fails this however it is
// written.
//
//gofastr:test-reads /.githooks/pre-commit
//gofastr:test-reads /internal/hookenv/strip-git-path.sh
func TestPreCommitHookRunsTheCognitGate(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../.githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	if err := hookStopsAtGate(t, string(body)); err != nil {
		t.Fatal(".githooks/pre-commit: ", err)
	}
}

// Every way to keep the gate line but stop it failing the commit is
// caught: each case below rewrites only the gate line of the real hook.
//
//gofastr:test-reads /.githooks/pre-commit
//gofastr:test-reads /internal/hookenv/strip-git-path.sh
func TestHookStopsAtGateSeesWrappers(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../.githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^\./scripts/gocognit\.sh \|\| \{ fail "[^"]*"; exit 1; \}$`)
	gate := line.FindString(string(body))
	if gate == "" {
		t.Fatal(".githooks/pre-commit has no ./scripts/gocognit.sh || { fail ...; exit 1; } line to rewrite")
	}
	for name, wrap := range map[string]string{
		"or true instead of exit":                        "./scripts/gocognit.sh || true",
		"backgrounded":                                   gate + " &",
		"in a background group":                          "{\n" + gate + "\n} &",
		"in a group opened with a comment, backgrounded": "{ # (run it)\n" + gate + "\n} &",
		"in an uncalled function":                        "gate() {\n" + gate + "\n}",
		"in an uncalled keyword function":                "function gate() { # (never called)\n" + gate + "\n}",
		"in an if that is false":                         "if false; then # ) }\n" + gate + "\nfi",
		"in a heredoc":                                   ": <<'EOF'\n" + gate + "\nEOF",
		"after an exit":                                  "exit 0\n" + gate,
		"after false and":                                "false &&\n" + gate,
		"behind a skip variable":                         "[ -n \"$GOFASTR_SKIP_COGNIT\" ] || " + gate,
		"with an argument":                               strings.Replace(gate, "gocognit.sh", "gocognit.sh --base HEAD", 1),
		"commented out":                                  "# " + gate,
		"behind a skip variable without the prefix":      "[ -n \"${SKIP_GOCOGNIT:-}\" ] || " + gate,
		"behind a skip variable in mixed case":           "[ -n \"${GOFASTR_SKIP_cognit:-}\" ] || " + gate,
		"in an if on a skip variable":                    "if [ -z \"${NO_COGNIT:-}\" ]; then\n" + gate + "\nfi",
		"with the base set on the line":                  "GOFASTR_AFFECTED_BASE=HEAD " + gate,
		"with the base exported before it":               "export GOFASTR_AFFECTED_BASE=HEAD\n" + gate,
		"in an if on a variable being 1":                 "if [ \"${RUN_COGNIT:-}\" = 1 ]; then\n" + gate + "\nfi",
		"behind a skip that another variable turns off":  "{ [ -n \"${SKIP_COG:-}\" ] && [ -z \"${CI:-}\" ]; } || " + gate,
		"behind a skip on a variable's length":           "[ ${#SKIPLEN} -gt 0 ] || " + gate,
	} {
		err := hookStopsAtGate(t, strings.Replace(string(body), gate, wrap, 1))
		if err == nil {
			t.Errorf("%s: the hook still counts as stopping at the gate", name)
		}
		t.Logf("%s: %v", name, firstLine(err))
	}
	for name, wrap := range map[string]string{
		"backgrounded with a process that holds the output":              gate + " &\nsleep 30",
		"backgrounded, exiting 0 while a process still holds the output": gate + " &\nsleep 30 &\nexit 0",
	} {
		start := time.Now()
		err := hookStopsAtGateWithin(t, strings.Replace(string(body), gate, wrap, 1), 2*time.Second)
		if took := time.Since(start); took > 15*time.Second {
			t.Errorf("%s: the run took %s, past its 2s timeout", name, took.Round(time.Second))
		}
		if err == nil {
			t.Errorf("%s: the hook still counts as stopping at the gate", name)
		}
		t.Logf("%s: %v", name, firstLine(err))
	}
}

// hookStopsAtGate runs hook twice, once with every variable it names set
// to 1 and once with all of them unset, so a gate that runs only under one
// of the two fails. It returns nil only when both runs stop at the gate.
func hookStopsAtGate(t *testing.T, hook string) error {
	t.Helper()
	return hookStopsAtGateWithin(t, hook, time.Minute)
}

// hookStopsAtGateWithin runs hook with every variable it names set to 1,
// with all of them unset, and with each one alone set to 1, so a gate that
// runs only under one of those fails. It returns nil only when every run
// stops at the gate.
func hookStopsAtGateWithin(t *testing.T, hook string, timeout time.Duration) error {
	t.Helper()
	type run struct {
		label string
		set   func(string) bool
	}
	runs := []run{
		{"every variable it names set to 1", func(string) bool { return true }},
		{"every variable it names unset", func(string) bool { return false }},
	}
	for _, name := range hookVars(hook) {
		runs = append(runs, run{"only " + name + " set to 1", func(n string) bool { return n == name }})
	}
	for _, r := range runs {
		if err := hookRunStopsAtGate(t, hook, r.set, timeout); err != nil {
			return fmt.Errorf("with %s: %w", r.label, err)
		}
	}
	return nil
}

// hookVars lists, sorted, the variables hook names as $X, ${X…} or ${#X},
// except the ones the shell, git or the gate's base use.
func hookVars(hook string) []string {
	named := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$\{?#?([A-Za-z_][A-Za-z0-9_]*)`).FindAllStringSubmatch(hook, -1) {
		if !isReservedHookVar(m[1]) {
			named[m[1]] = true
		}
	}
	names := make([]string, 0, len(named))
	for name := range named {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func isReservedHookVar(name string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(name, "PATH") || strings.EqualFold(name, "HOME") ||
			strings.EqualFold(name, "TMPDIR") || strings.EqualFold(name, "PWD") ||
			strings.EqualFold(name, "IFS") || strings.EqualFold(name, "GOFASTR_AFFECTED_BASE") ||
			strings.HasPrefix(strings.ToUpper(name), "GIT_")
	}
	switch name {
	case "PATH", "HOME", "TMPDIR", "PWD", "IFS", "GOFASTR_AFFECTED_BASE":
		return true
	}
	return strings.HasPrefix(name, "GIT_")
}

func hookEnvKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// hookRunStopsAtGate runs hook in a scratch checkout where go and gofmt do
// nothing, the real scripts/run-chunked.sh feeds gofmt no path, and
// scripts/gocognit.sh records its arguments and the base it reads from the
// environment and exits 1. It returns nil only when the hook ran the gate
// with no arguments and no base, exited non-zero within timeout, and ran go
// no more after it.
func hookRunStopsAtGate(t *testing.T, hook string, set func(string) bool, timeout time.Duration) error {
	t.Helper()
	dir := t.TempDir()
	strip, err := os.ReadFile("../../internal/hookenv/strip-git-path.sh")
	if err != nil {
		t.Fatal(err)
	}
	chunked, err := os.ReadFile("../../scripts/run-chunked.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "goroot")
	files := map[string]string{
		".githooks/pre-commit":               hook,
		"internal/hookenv/strip-git-path.sh": string(strip),
		"scripts/run-chunked.sh":             string(chunked),
		"scripts/gocognit.sh":                "#!/bin/sh\necho \"$# ${GOFASTR_AFFECTED_BASE-unset}\" >\"$(dirname \"$0\")/../gate.ran\"\nexit 1\n",
		"bin/go": "#!/bin/sh\n[ ! -f " + shQuote(filepath.Join(dir, "gate.ran")) + " ] || echo \"$*\" >>" +
			shQuote(filepath.Join(dir, "after.log")) + "\n[ \"$1 $2\" != \"env GOROOT\" ] || echo " + shQuote(root) + "\n",
		"goroot/bin/gofmt": "#!/bin/sh\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := hookEnv(dir, hook, set)
	initCmd := exec.Command("git", "-C", dir, "init", "-q")
	initCmd.Env = env
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shBinary(t), ".githooks/pre-commit")
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, time.Second
	out, _ := cmd.CombinedOutput()
	ran, err := os.ReadFile(filepath.Join(dir, "gate.ran"))
	switch {
	case err != nil:
		return fmt.Errorf("the hook never ran scripts/gocognit.sh:\n%s", out)
	case strings.TrimSpace(string(ran)) != "0 unset":
		return fmt.Errorf("the hook ran scripts/gocognit.sh with %q (arguments, then GOFASTR_AFFECTED_BASE), want \"0 unset\"", strings.TrimSpace(string(ran)))
	case ctx.Err() != nil:
		return fmt.Errorf("the hook was still running %s after it started, past the gate that failed:\n%s", timeout, out)
	case cmd.ProcessState != nil && cmd.ProcessState.Success():
		return fmt.Errorf("the hook exited 0 after scripts/gocognit.sh failed:\n%s", out)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "after.log")); err == nil {
		return fmt.Errorf("the hook went on after scripts/gocognit.sh failed and ran go %s", strings.TrimSpace(string(after)))
	}
	return nil
}

// hookEnv is the environment hookRunStopsAtGate runs the hook in: bin
// first on PATH, no inherited GIT_ or GOFASTR_ variable, and each variable
// hookVars lists set to 1 when set says so and left out otherwise.
func hookEnv(dir, hook string, set func(string) bool) []string {
	vars := hookVars(hook)
	named := map[string]bool{}
	for _, name := range vars {
		named[hookEnvKey(name)] = true
	}
	env := []string{"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		key := hookEnvKey(name)
		if key != hookEnvKey("PATH") && !named[key] && !strings.HasPrefix(key, "GIT_") && !strings.HasPrefix(key, "GOFASTR_") {
			env = append(env, kv)
		}
	}
	for _, name := range vars {
		if set(name) {
			env = append(env, name+"=1")
		}
	}
	return env
}

func firstLine(err error) string {
	if err == nil {
		return "<nil>"
	}
	first, _, _ := strings.Cut(err.Error(), "\n")
	return first
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// The gate builds gocognit with go's checksum checks on, so a tampered
// zip in the module cache fails the build instead of running in every
// commit's hook.
//
//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateKeepsChecksumsOn(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../scripts/gocognit.sh")
	if err != nil {
		t.Fatal(err)
	}
	off := regexp.MustCompile(`GOSUMDB=["']?off|GONOSUMDB|GONOSUMCHECK|GOINSECURE|GOFLAGS=[^ ]*-insecure|GOPRIVATE`)
	for i, line := range strings.Split(string(body), "\n") {
		if m := off.FindString(line); m != "" && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			t.Errorf("scripts/gocognit.sh:%d sets %s, which turns off checksum checks for the gocognit build", i+1, m)
		}
	}
}
