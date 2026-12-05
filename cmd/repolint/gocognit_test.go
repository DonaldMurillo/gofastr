package main

import (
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

// cognitShallower drops cognitBody's innermost if: 28, under the threshold.
var cognitShallower = strings.Replace(strings.Replace(cognitBody, "\t\t\t\t\t\t\t\tif h > 0 {\n", "", 1), "\t\t\t\t\t\t\t\t}\n\t\t\t\t\t\t\t}\n", "\t\t\t\t\t\t\t}\n", 1)

func cognitSource(fn, body string) string { return "package p\n\nfunc " + fn + body }

//gofastr:test-reads /scripts/gocognit.sh
func TestCognitGateOnlyLetsScoresFall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds gocognit through go install")
	}
	g := newGateRepo(t, "gocognit.sh")
	dir, run, mustFail := g.dir, g.run, g.mustFail
	baseline := func() string { return g.read("scripts/gocognit-baseline.txt") }
	mustPass := func(why string) {
		t.Helper()
		if out, err := run(); err != nil {
			t.Fatalf("%s failed the gate: %v\n%s", why, err, out)
		}
	}
	writeTestFile(t, dir, "a/a.go", cognitSource("A", cognitBody))
	writeTestFile(t, dir, "b/b.go", "package b\n\nfunc B() int { return 1 }\n")

	mustFail("a run with no baseline", "missing baseline")
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("the first --rebaseline: %v\n%s", err, out)
	}
	if !strings.Contains(baseline(), "\n36 a/a.go A\n") {
		t.Fatalf("the first baseline does not list A at 36:\n%s", baseline())
	}
	mustPass("the baselined tree")

	// A malformed line fails, and an empty list accepts nothing.
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "36 a/a.go\n")
	mustFail("a line with no function", "are not")
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "# only a comment\n\n")
	out := mustFail("a function against an empty baseline", "does not list")
	if !strings.Contains(out, "36 a/a.go A") {
		t.Fatalf("the failure does not name the function and its score:\n%s", out)
	}

	// --rebaseline never adds a function or raises a score.
	if out, err := run("--rebaseline"); err == nil || !strings.Contains(out, "may not rise") {
		t.Fatalf("--rebaseline accepted a new function: %v\n%s", err, out)
	}
	if strings.Contains(baseline(), "a/a.go") {
		t.Fatalf("--rebaseline wrote the new function:\n%s", baseline())
	}
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "36 a/a.go A\n")
	mustPass("the hand-listed function")

	// A listed function that grows fails, and --rebaseline keeps its old score.
	writeTestFile(t, dir, "a/a.go", cognitSource("A", cognitDeeper))
	mustFail("a grown function", "got more complex")
	if out, err := run("--rebaseline"); err == nil || !strings.Contains(out, "45 a/a.go A (listed: 36)") {
		t.Fatalf("--rebaseline accepted a grown function: %v\n%s", err, out)
	}
	if !strings.Contains(baseline(), "\n36 a/a.go A\n") {
		t.Fatalf("--rebaseline changed the grown function's line:\n%s", baseline())
	}

	// The same function moved to another file, or renamed, is new.
	writeTestFile(t, dir, "a/a.go", "package p\n")
	writeTestFile(t, dir, "b/b.go", "package b\n\nfunc B() int { return 1 }\n\nfunc A"+cognitBody)
	out = mustFail("a moved function", "does not list")
	if !strings.Contains(out, "b/b.go A") || !strings.Contains(out, "a/a.go A: listed 36") {
		t.Fatalf("the move's new and stale lines were not both named:\n%s", out)
	}
	writeTestFile(t, dir, "b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	writeTestFile(t, dir, "a/a.go", cognitSource("Renamed", cognitBody))
	mustFail("a renamed function", "does not list")

	// A function that got simpler fails until --rebaseline lowers its line,
	// so the room it freed cannot be spent elsewhere.
	writeTestFile(t, dir, "a/a.go", cognitSource("A", cognitBody))
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "45 a/a.go A\n")
	mustFail("a listed score above the code's", "higher than the code's")
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	if !strings.Contains(baseline(), "\n36 a/a.go A\n") {
		t.Fatalf("--rebaseline did not lower the line to 36:\n%s", baseline())
	}
	mustPass("the lowered baseline")

	// Under the threshold, the line is stale and --rebaseline drops it.
	writeTestFile(t, dir, "a/a.go", cognitSource("A", cognitShallower))
	mustFail("a function now under the threshold", "or gone")
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	if strings.Contains(baseline(), "a/a.go") {
		t.Fatalf("--rebaseline kept the simplified function:\n%s", baseline())
	}
	mustPass("the emptied baseline")

	// A file gocognit cannot parse fails the gate rather than going unscored.
	writeTestFile(t, dir, "b/b.go", "package b\n\nfunc B( {\n")
	mustFail("an unparsable file", "could not score every file")
	writeTestFile(t, dir, "b/b.go", "package b\n\nfunc B() int { return 1 }\n")

	// Functions sharing a name in one file (init) pair up by score, so
	// the lower one cannot take the higher one's room.
	writeTestFile(t, dir, "a/a.go", "package p\n\nfunc init"+cognitInit(cognitBody)+"\nfunc init"+cognitInit(cognitDeeper))
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "36 a/a.go init\n45 a/a.go init\n")
	mustPass("two listed init funcs")
	writeTestFile(t, dir, "scripts/gocognit-baseline.txt", "36 a/a.go init\n36 a/a.go init\n")
	mustFail("an init that outgrew its pair", "45 a/a.go init (listed: 36)")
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
	const highest = 30 // Lower this with the script's THRESHOLD; never raise it.
	checkThresholdOnlyGoesDown(t, "gocognit.sh", "gocognit", "-over", regexp.MustCompile(`(^|\s)-{1,2}(over|top)(\s|=|$)`), highest)
}
