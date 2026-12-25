package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const duplBody = `(xs []int) int {
	total := 0
	for i, x := range xs {
		if x%2 == 0 {
			total += x * i
		} else if x%3 == 0 {
			total -= x + i
		} else {
			total += x - i
		}
	}
	for j := 0; j < len(xs); j++ {
		if xs[j] > total {
			total = xs[j] - total
		} else if xs[j] < -total {
			total = xs[j] + total*2
		}
	}
	for k := len(xs) - 1; k >= 0; k-- {
		switch {
		case xs[k] > 10:
			total += xs[k] / 2
		case xs[k] < -10:
			total -= xs[k] * 3
		default:
			total ^= xs[k]
		}
	}
	return total
}
`

const duplOther = `(m map[string][]string, keys []string) (string, bool) {
	seen := map[string]bool{}
	out := ""
	for _, k := range keys {
		vs, ok := m[k]
		if !ok || seen[k] {
			continue
		}
		seen[k] = true
		for n, v := range vs {
			if len(v) > n {
				out += v[:n] + k
			} else if v != "" {
				out += k + v
			}
		}
		if len(out) > 64 {
			return out[:64], true
		}
	}
	switch len(seen) {
	case 0:
		return "", false
	case 1:
		return out + "!", true
	}
	return out, len(out) > 0
}
`

// duplOtherEven is duplOther padded to duplBody's clone length, so its
// group gets the same key as duplBody's and only a multiset tells them apart.
var duplOtherEven = strings.Replace(duplOther, "\tseen := map[string]bool{}\n", "\tseen := map[string]bool{}\n\t_ = len(keys) + 0\n\t_ = len(keys) + 1\n", 1)

func goEnv(t *testing.T, key string) string {
	t.Helper()
	out, err := exec.Command("go", "env", key).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func duplSource(fn string) string { return "package p\n\nfunc " + fn + duplBody }

//gofastr:test-reads /scripts/dupl.sh
func TestDuplGateAcceptsOnlyTheListedGroups(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs dupl through go run")
	}
	g := newGateRepo(t, "dupl.sh")
	key := duplGateReasonsAreRequired(g)
	duplGateSurvivesAColdCache(g)
	duplGateRefusesChangedClones(g, key)
	duplGateListsAKeyOnce(g, key)
	duplGateKeepsReasonsAsWritten(g)
	duplGateReadsEveryFile(g, key)
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplGateReadsUntrackedFiles(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs dupl through go run")
	}
	g := newGateRepo(t, "dupl.sh")
	g.write("a/a.go", duplSource("A"))
	g.mustPass("the first --rebaseline", "--rebaseline")
	gateReadsUntrackedFiles(g, duplSource("New"))
}

func duplBaseline(g *gateRepo) string { return g.read("scripts/dupl-baseline.txt") }

// duplAccept rebaselines and gives every UNREVIEWED line the reason.
func duplAccept(g *gateRepo, reason string) {
	g.t.Helper()
	g.mustPass("--rebaseline", "--rebaseline")
	g.write("scripts/dupl-baseline.txt", regexp.MustCompile(`UNREVIEWED.*`).ReplaceAllString(duplBaseline(g), reason))
	g.mustPass("the accepted tree")
}

// duplGateReasonsAreRequired: a group needs a line with a reason, and an
// empty or malformed baseline accepts nothing. It returns the group's key.
func duplGateReasonsAreRequired(g *gateRepo) string {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	if out := g.mustPass("--rebaseline", "--rebaseline"); !strings.Contains(out, "1 groups are marked UNREVIEWED") {
		g.t.Fatalf("--rebaseline did not mark the group UNREVIEWED:\n%s", out)
	}
	g.mustFail("a group marked UNREVIEWED", "with no reason")
	key := strings.TrimSuffix(regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindString(duplBaseline(g)), " # ")
	if key == "" {
		g.t.Fatalf("the baseline keys no group by its files and clone lengths:\n%s", duplBaseline(g))
	}
	g.write("scripts/dupl-baseline.txt", key+"\n")
	g.mustFail("a group with no reason", "with no reason")
	g.write("scripts/dupl-baseline.txt", "# only a comment\n\n")
	g.mustFail("a group against an empty baseline", "does not accept")
	g.write("scripts/dupl-baseline.txt", "abc\n-3 # x\n")
	g.mustFail("a group against a malformed baseline", "does not accept")
	duplAccept(g, "fixture")
	return key
}

// duplGateSurvivesAColdCache: on a cold module cache, go's download
// message is not read as dupl failing to read a file.
func duplGateSurvivesAColdCache(g *gateRepo) {
	g.t.Helper()
	if strings.TrimSpace(goEnv(g.t, "GOPROXY")) == "off" {
		return
	}
	cold := append(g.env[:len(g.env):len(g.env)], "GOMODCACHE="+g.t.TempDir(), "GOFLAGS=-modcacherw")
	cmd := exec.Command(g.bash, "scripts/dupl.sh")
	cmd.Dir, cmd.Env = g.dir, cold
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("the gate failed on a cold module cache: %v\n%s", err, out)
	}
}

// duplGateRefusesChangedClones: one clone moved to another file keeps the
// count and still fails; between files accepted together, a clone swapped
// for one of another length, or grown, is new, and --rebaseline marks the
// grown one UNREVIEWED.
func duplGateRefusesChangedClones(g *gateRepo, key string) {
	g.t.Helper()
	g.write("b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	g.write("c/c.go", duplSource("C"))
	out := g.mustFail("a swapped clone", "does not accept")
	if !strings.Contains(out, "c/c.go:") || !strings.Contains(out, "no longer finds") || !strings.Contains(out, key) {
		g.t.Fatalf("the swap's new and gone groups were not both named:\n%s", out)
	}
	g.write("b/b.go", duplSource("B"))
	g.write("c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.write("a/a.go", "package p\n\nfunc A"+duplOther)
	g.write("b/b.go", "package p\n\nfunc B"+duplOther)
	g.mustFail("a clone swapped within its accepted files", "does not accept")
	g.write("a/a.go", duplSource("A")+"\nfunc A2"+duplBody)
	g.write("b/b.go", duplSource("B")+"\nfunc B2"+duplBody)
	g.mustFail("a grown clone", "does not accept")
	g.mustPass("--rebaseline", "--rebaseline")
	if !strings.Contains(duplBaseline(g), " # UNREVIEWED (was: fixture)\n") {
		g.t.Fatalf("--rebaseline accepted a grown clone, or dropped its old reason:\n%s", duplBaseline(g))
	}
	g.mustFail("a grown clone after --rebaseline", "with no reason")
}

// duplGateListsAKeyOnce: a second group between files already accepted
// together, with the same clone lengths and so the same key, is new: the
// baseline lists that key once. The failure names both groups' clones.
func duplGateListsAKeyOnce(g *gateRepo, key string) {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.mustPass("the restored tree")
	// A different function between the two keeps dupl from joining them into one group.
	g.write("a/a.go", duplSource("A")+"\nfunc Sep() int { return 1 }\n\nfunc A2"+duplOtherEven)
	g.write("b/b.go", duplSource("B")+"\nfunc Sep(s []string) []string { return append(s, s...) }\n\nfunc B2"+duplOtherEven)
	g.mustPass("--rebaseline", "--rebaseline")
	keys := regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindAllStringSubmatch(duplBaseline(g), -1)
	if len(keys) != 2 || keys[0][1] != keys[1][1] {
		g.t.Fatalf("the fixture needs two groups with one key:\n%s", duplBaseline(g))
	}
	g.write("scripts/dupl-baseline.txt", keys[0][1]+" # fixture\n")
	out := g.mustFail("a second group with an accepted key", "does not accept")
	if starts := regexp.MustCompile(`a/a\.go:(\d+),\d+ b/b\.go`).FindAllStringSubmatch(out, -1); len(starts) != 2 {
		g.t.Fatalf("the failure did not name both groups that share the key:\n%s", out)
	}
}

// duplGateKeepsReasonsAsWritten: reasons survive --rebaseline byte for
// byte, backslashes included.
func duplGateKeepsReasonsAsWritten(g *gateRepo) {
	g.t.Helper()
	reason := `kept: \n and \t are text`
	duplAccept(g, "first")
	lines := strings.SplitAfter(strings.TrimSpace(duplBaseline(g)), "\n")
	g.write("scripts/dupl-baseline.txt", strings.Join(lines[:len(lines)-1], "")+strings.Replace(lines[len(lines)-1], "first", reason, 1)+"\n")
	g.mustPass("--rebaseline", "--rebaseline")
	if !strings.Contains(duplBaseline(g), " # "+reason+"\n") || !strings.Contains(duplBaseline(g), " # fixture\n") {
		g.t.Fatalf("--rebaseline did not keep both reasons as written:\n%s", duplBaseline(g))
	}
}

// duplGateReadsEveryFile: a clone in a file whose name is not ASCII is
// read, a file dupl cannot parse fails the gate rather than hiding its
// clones, and a clone that is gone must leave the list, so its slot
// cannot be reused.
func duplGateReadsEveryFile(g *gateRepo, key string) {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.write("c/café.go", duplSource("Cafe"))
	g.mustFail("a clone in café.go", "c/café.go:")
	if err := os.Remove(filepath.Join(g.dir, "c", "café.go")); err != nil {
		g.t.Fatal(err)
	}
	g.write("c/broken.go", "package c\n\nfunc (\n")
	g.mustFail("a file dupl cannot parse", "could not read every file")
	if err := os.Remove(filepath.Join(g.dir, "c", "broken.go")); err != nil {
		g.t.Fatal(err)
	}
	g.write("a/a.go", "package p\n\nfunc A() int { return 3 }\n")
	g.write("b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	g.mustFail("a stale accepted group", "no longer finds")
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplThresholdOnlyGoesDown(t *testing.T) {
	t.Parallel()
	const highest = 80 // Lower this with the script's THRESHOLD; never raise it.
	checkThresholdOnlyGoesDown(t, "dupl.sh", "dupl", "-t", regexp.MustCompile(`(^|\s)-{1,2}t(hreshold)?(\s|=|$)`), highest)
}
