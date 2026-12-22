package main

import (
	"slices"
	"strings"
	"testing"
)

// movedMain leaves the feature branch checked out with one change of each
// kind, committed, staged, unstaged and untracked, over an origin/main that
// has moved on. Both sides edited noted/ and its registry entry: the branch a
// comment and the summary, origin/main the code and the rule.
func movedMain(t *testing.T) string {
	t.Helper()
	part := func(id string) string {
		return "primitive: " + id + "\nsummary: Does " + id + ".\ncode:\n  - " + id + "/\non_change:\n  - Look at " + id + " again.\n" +
			"invariants:\n  - id: positive\n    rule: " + id + " is positive.\n    judge: Is it?\n"
	}
	files := map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("committed, staged, unstaged, noted, theirs"),
		".gitignore":                      ".gofastr/\n",
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
	}
	for _, pkg := range []string{"committed", "staged", "unstaged", "noted", "theirs"} {
		files[pkg+"/f.go"] = "package " + pkg + "\n\nconst N = 1\n"
		files["primitives/"+pkg+"/primitive.yml"] = part(pkg)
	}
	root := fixtureRepo(t, files)
	gitRun(t, root, "checkout", "-q", "-b", "feature")
	putFixture(t, root, "committed/f.go", "package committed\n\nconst N = 2\n")
	putFixture(t, root, "noted/f.go", "package noted\n\n// N is one.\nconst N = 1\n")
	putFixture(t, root, "primitives/noted/primitive.yml", strings.Replace(part("noted"), "Does noted", "Does noted well", 1))
	commitFixture(t, root, "mine", "-A")

	gitRun(t, root, "checkout", "-q", "-b", "upstream", "HEAD~1")
	putFixture(t, root, "theirs/f.go", "package theirs\n\nconst N = 2\n")
	putFixture(t, root, "noted/f.go", "package noted\n\nconst N = 1\n\nconst M = 2\n")
	for _, id := range []string{"theirs", "noted"} {
		putFixture(t, root, "primitives/"+id+"/primitive.yml", strings.Replace(part(id), "is positive", "is even", 1))
	}
	commitFixture(t, root, "theirs", "-A")
	gitRun(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitRun(t, root, "checkout", "-q", "feature")
	return root
}

func editUncommitted(t *testing.T, root string) {
	t.Helper()
	putFixture(t, root, "staged/f.go", "package staged\n\nconst N = 2\n")
	gitRun(t, root, "add", "staged/f.go")
	putFixture(t, root, "unstaged/f.go", "package unstaged\n\nconst N = 2\n")
	putFixture(t, root, "untracked/f.go", "package untracked\n")
}

func wantOnlyMine(t *testing.T, root string) {
	t.Helper()
	mine := []string{"committed/f.go", "primitives/noted/primitive.yml", "staged/f.go", "unstaged/f.go", "untracked/f.go"}
	for _, args := range [][]string{{"check", "--json"}, {"check", "--json", "--base", "origin/main"}} {
		r := runCheckJSON(t, root, args...)
		if !slices.Equal(r.Changed, mine) || len(r.RuleEdits) != 0 {
			t.Errorf("%v: changed %v, rule edits %+v; want %v and none", args, r.Changed, r.RuleEdits, mine)
		}
	}
	judged := commandOutput(t, root, 0, "judge")
	stopped := runHookCmd(t, root, "stop", `{"hook_event_name":"Stop","session_id":"s1"}`)
	for _, pkg := range []string{"committed", "staged", "unstaged"} {
		if !strings.Contains(judged, pkg+"/positive") || !strings.Contains(stopped, "You changed "+pkg+" ") {
			t.Errorf("%s/ is this branch's change\njudge: %s\nstop: %s", pkg, judged, stopped)
		}
	}
	if strings.Contains(stopped, "existing registry rule") {
		t.Errorf("only origin/main edited a rule: %s", stopped)
	}
	if strings.Contains(judged, "theirs") || strings.Contains(stopped, "theirs") {
		t.Errorf("theirs/ changed only on origin/main\njudge: %s\nstop: %s", judged, stopped)
	}
	if strings.Contains(stopped, "You changed noted ") {
		t.Errorf("the branch changed only a comment in noted/: %s", stopped)
	}
}

func TestChangesStartWhereTheBranchDid(t *testing.T) {
	root := movedMain(t)
	editUncommitted(t, root)
	wantOnlyMine(t, root)
}

func TestAnOpenMergeOfTheBaseIsNotThisChange(t *testing.T) {
	root := movedMain(t)
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "--no-commit", "--no-ff", "origin/main")
	editUncommitted(t, root)
	wantOnlyMine(t, root)
}

// With nothing in common there is no starting point: reporting too much is
// the side that hides no change.
func TestUnrelatedBaseComparesWithTheBaseItself(t *testing.T) {
	root := movedMain(t)
	gitRun(t, root, "checkout", "-q", "--orphan", "fresh")
	commitFixture(t, root, "fresh", "-A")
	r := runCheckJSON(t, root, "check", "--json")
	if !slices.Contains(r.Changed, "committed/f.go") || !slices.Contains(r.Changed, "theirs/f.go") {
		t.Errorf("changed %v, want every file that differs from origin/main", r.Changed)
	}
	if out := runHookCmd(t, root, "stop", `{"hook_event_name":"Stop","session_id":"s1"}`); !strings.Contains(out, "You changed committed ") {
		t.Errorf("stop went quiet with no merge base: %s", out)
	}
}
