package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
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
func TestCognitGateMakesAnEditedFunctionSimpler(t *testing.T) {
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
	const highest = 15 // Lower this with the script's THRESHOLD; never raise it.
	checkThresholdOnlyGoesDown(t, "gocognit.sh", "gocognit", "-over", regexp.MustCompile(`(^|\s)-{1,2}(over|top)(\s|=|$)`), highest)
}

// The pre-commit hook runs the gate unconditionally and fails the commit
// when it fails: a line of its own outside any if, loop, case, group,
// subshell or function, with nothing after the call but the hook's
// fail-and-exit.
//
//gofastr:test-reads /.githooks/pre-commit
func TestPreCommitHookRunsTheCognitGate(t *testing.T) {
	body, err := os.ReadFile("../../.githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	if !hookRunsAtTopLevel(string(body), regexp.MustCompile(`^\./scripts/gocognit\.sh \|\| \{ fail "[^"]*"; exit 1; \}$`)) {
		t.Fatal(".githooks/pre-commit has no top-level line running ./scripts/gocognit.sh || { fail \"...\"; exit 1; }")
	}
}

// hookRunsAtTopLevel reports whether a line of the sh script matches call
// while nothing it opened is still open: an if, for, while, until or case,
// or a group, subshell or function body, whether the line opening it
// starts with { or (, ends with { or (, or starts a function body,
// unless it also closes on that line. A line starting with } or ) closes one.
func hookRunsAtTopLevel(script string, call *regexp.Regexp) bool {
	open := regexp.MustCompile(`^(if|for|while|until|case)\s|[{(]$|^[({]|^(function\s+\w+|\w+\s*\(\))\s*\{`)
	shut := regexp.MustCompile(`^((fi|done|esac)\b|[})])`)
	oneLine := regexp.MustCompile(`;\s*(fi|done|esac)\b|^[({].*[)}]\s*&?$|\(\)\s*\{.*\}$`)
	depth := 0
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#"):
		case depth == 0 && call.MatchString(line):
			return true
		case open.MatchString(line) && !oneLine.MatchString(line):
			depth++
		case shut.MatchString(line):
			depth--
		}
	}
	return false
}

// A gate line the hook would not stop on is not top-level: wrapped in a
// block, a subshell, a background group or an uncalled function, however
// the opening line is written. A heredoc, an exit before the line or a
// false && on the line before are out of a line scanner's reach.
func TestHookRunsAtTopLevelSeesWrappers(t *testing.T) {
	const gate = `./scripts/gocognit.sh || { fail "gate"; exit 1; }`
	call := regexp.MustCompile(`^\./scripts/gocognit\.sh \|\| \{ fail "[^"]*"; exit 1; \}$`)
	for _, c := range []struct {
		name, script string
		want         bool
	}{
		{"at top level", gate, true},
		{"after a function", "fail() {\n  echo \"$1\"\n}\n" + gate, true},
		{"after a one-line function", "fail() { echo \"$1\"; }\n" + gate, true},
		{"after a one-line group", "{ echo hi; } &\n" + gate, true},
		{"after a one-line subshell", "(cd . && true)\n" + gate, true},
		{"in an if", "if true; then\n  " + gate + "\nfi", false},
		{"in a loop", "for x in a; do\n" + gate + "\ndone", false},
		{"commented out", "# " + gate, false},
		{"in a subshell", "(\n" + gate + "\n)", false},
		{"in a background group", "{\n" + gate + "\n} &", false},
		{"in an uncalled function", "gate() {\n" + gate + "\n}", false},
		{"in a subshell opened with a comment", "( # run the gate\n" + gate + "\n)", false},
		{"in a group opened with a comment", "{ # run the gate\n" + gate + "\n} &", false},
		{"in a function opened with a comment", "gate() { # never called\n" + gate + "\n}", false},
		{"in a subshell opened with a command", "(cd . &&\n" + gate + "\n)", false},
		{"in a group opened with a command", "{ :\n" + gate + "\n} &", false},
		{"in a function opened with a command", "gate() { :\n" + gate + "\n}", false},
		{"in a function keyword body", "function gate {\n" + gate + "\n}", false},
		{"in a function with its brace below", "gate()\n{\n" + gate + "\n}", false},
		{"in a keyword function opened with a command", "function gate { :\n" + gate + "\n}", false},
		{"after a function with its brace below", "fail()\n{\n  echo \"$1\"\n}\n" + gate, true},
	} {
		if got := hookRunsAtTopLevel(c.script, call); got != c.want {
			t.Errorf("%s: hookRunsAtTopLevel = %v, want %v", c.name, got, c.want)
		}
	}
}

// The gate builds gocognit with go's checksum checks on, so a tampered
// zip in the module cache fails the build instead of running in every
// commit's hook.
//
//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateKeepsChecksumsOn(t *testing.T) {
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
