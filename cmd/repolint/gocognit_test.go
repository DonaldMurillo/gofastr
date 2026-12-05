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
	g := newGateRepo(t, "gocognit.sh")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = g.dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// A's raw string holds a line that is a lone closing brace, which must
	// not end A's span early.
	src := "package p\n\n// A is listed.\nfunc A" + strings.Replace(cognitBody, " int {\n", " int {\n\t_ = `\n}\n`\n", 1) + "\nfunc Small() int {\n\treturn 1\n}\n"
	writeTestFile(t, g.dir, "a/a.go", src)
	g.mustPass("--rebaseline", "--rebaseline")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	pass := g.mustPass
	fail := func(why string, args ...string) {
		t.Helper()
		out, err := g.run(args...)
		if err == nil || !strings.Contains(out, "edits functions that score over") || !strings.Contains(out, "36 a/a.go A") {
			t.Fatalf("%s passed, or did not name A: %v\n%s", why, err, out)
		}
	}
	pass("an unchanged tree", "--base", base)

	// Edits outside the listed function pass.
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\treturn 1\n}\n", "\treturn 2\n}\n", 1))
	pass("an edit to a small function beside a listed one", "--base", base)
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "// A is listed.", "// A is still listed.", 1))
	pass("an edit to a listed function's doc comment", "--base", base)

	// A changed, added or deleted line inside it fails.
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\treturn 0\n", "\treturn 2\n", 1))
	fail("a changed line in a listed function", "--base", base)
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\tif a > 0 {\n", "\t// note\n\tif a > 0 {\n", 1))
	fail("an added line in a listed function", "--base", base)
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\treturn 0\n", "", 1))
	fail("a deleted line in a listed function", "--base", base)

	// CI's pull request base, and the merge-base with main, are used too.
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\treturn 0\n", "\treturn 2\n", 1))
	g.env = append(g.env, "GOFASTR_AFFECTED_BASE="+base)
	fail("an edit against GOFASTR_AFFECTED_BASE")
	g.env = g.env[:len(g.env)-1]
	git("checkout", "-q", "-b", "work")
	git("branch", "-f", "main", base)
	fail("an edit against the merge-base with main")

	// A merge does not count what it brings in from main as an edit.
	writeTestFile(t, g.dir, "a/a.go", src)
	git("checkout", "-q", "main")
	writeTestFile(t, g.dir, "a/a.go", strings.Replace(src, "\treturn 0\n", "\treturn 2\n", 1))
	git("commit", "-q", "-am", "main edits A")
	git("checkout", "-q", "work")
	git("merge", "-q", "--no-ff", "--no-commit", "main")
	pass("a merge of main's edit to a listed function")
	git("merge", "--abort")

	g.mustFail("an unknown base", "is not a commit", "--base", "no-such-rev")

	// Brought under the threshold, it passes once its line is dropped.
	writeTestFile(t, g.dir, "a/a.go", "package p\n\n// A is listed.\nfunc A"+cognitSimple+"\nfunc Small() int {\n\treturn 1\n}\n")
	pass("--rebaseline", "--rebaseline")
	pass("a listed function brought under the threshold")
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

// The pre-commit hook runs the gate unconditionally: a line of its own at
// the top level of the script, outside any if or skip variable.
//
//gofastr:test-reads /.githooks/pre-commit
func TestPreCommitHookRunsTheCognitGate(t *testing.T) {
	body, err := os.ReadFile("../../.githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`^(\./|bash |sh )?scripts/gocognit\.sh( \|\||$)`)
	for _, line := range strings.Split(string(body), "\n") {
		if call.MatchString(line) {
			return
		}
	}
	t.Fatal(".githooks/pre-commit has no top-level line running scripts/gocognit.sh with no arguments")
}
