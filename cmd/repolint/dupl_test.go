package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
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
	if testing.Short() {
		t.Skip("runs dupl through go run")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "dupl.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTestFile(t, dir, "scripts/dupl.sh", string(src))
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GOWORK=") && !strings.HasPrefix(kv, "GOFLAGS=") {
			env = append(env, kv)
		}
	}
	env = append(env, "GOWORK=off", "GOFLAGS=")
	run := func(args ...string) (string, error) {
		t.Helper()
		add := exec.Command("git", "add", "-A")
		add.Dir = dir
		if out, err := add.CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
		cmd := exec.Command("bash", append([]string{"scripts/dupl.sh"}, args...)...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	baseline := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "scripts", "dupl-baseline.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// accept rebaselines and gives every UNREVIEWED line the reason.
	accept := func(reason string) {
		t.Helper()
		if out, err := run("--rebaseline"); err != nil {
			t.Fatalf("--rebaseline: %v\n%s", err, out)
		}
		writeTestFile(t, dir, "scripts/dupl-baseline.txt", regexp.MustCompile(`UNREVIEWED.*`).ReplaceAllString(baseline(), reason))
		if out, err := run(); err != nil {
			t.Fatalf("the accepted tree failed the gate: %v\n%s", err, out)
		}
	}
	mustFail := func(why, want string) string {
		t.Helper()
		out, err := run()
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("%s passed, or its failure lacks %q: %v\n%s", why, want, err, out)
		}
		return out
	}
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "a/a.go", duplSource("A"))
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	if out, err := run("--rebaseline"); err != nil || !strings.Contains(out, "1 groups are marked UNREVIEWED") {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	mustFail("a group marked UNREVIEWED", "with no reason")
	key := strings.TrimSuffix(regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindString(baseline()), " # ")
	if key == "" {
		t.Fatalf("the baseline keys no group by its files and clone lengths:\n%s", baseline())
	}
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", key+"\n")
	mustFail("a group with no reason", "with no reason")
	// An empty or malformed baseline accepts nothing.
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "# only a comment\n\n")
	mustFail("a group against an empty baseline", "does not accept")
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "abc\n-3 # x\n")
	mustFail("a group against a malformed baseline", "does not accept")
	accept("fixture")

	// On a cold module cache, go's download message is not read as dupl
	// failing to read a file.
	if strings.TrimSpace(goEnv(t, "GOPROXY")) != "off" {
		cold := append(env[:len(env):len(env)], "GOMODCACHE="+t.TempDir(), "GOFLAGS=-modcacherw")
		cmd := exec.Command("bash", "scripts/dupl.sh")
		cmd.Dir, cmd.Env = dir, cold
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the gate failed on a cold module cache: %v\n%s", err, out)
		}
	}

	// One clone moved to another file keeps the count and still fails.
	writeTestFile(t, dir, "b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	writeTestFile(t, dir, "c/c.go", duplSource("C"))
	out := mustFail("a swapped clone", "does not accept")
	if !strings.Contains(out, "c/c.go:") || !strings.Contains(out, "no longer finds") || !strings.Contains(out, key) {
		t.Fatalf("the swap's new and gone groups were not both named:\n%s", out)
	}

	// Between files accepted together, a clone swapped for one of another
	// length, or grown, is new; --rebaseline marks the grown one UNREVIEWED.
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", key+" # fixture\n")
	writeTestFile(t, dir, "a/a.go", "package p\n\nfunc A"+duplOther)
	writeTestFile(t, dir, "b/b.go", "package p\n\nfunc B"+duplOther)
	mustFail("a clone swapped within its accepted files", "does not accept")
	writeTestFile(t, dir, "a/a.go", duplSource("A")+"\nfunc A2"+duplBody)
	writeTestFile(t, dir, "b/b.go", duplSource("B")+"\nfunc B2"+duplBody)
	mustFail("a grown clone", "does not accept")
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	if !strings.Contains(baseline(), " # UNREVIEWED (was: fixture)\n") {
		t.Fatalf("--rebaseline accepted a grown clone, or dropped its old reason:\n%s", baseline())
	}
	mustFail("a grown clone after --rebaseline", "with no reason")

	// A second group between files already accepted together, with the
	// same clone lengths and so the same key, is new: the baseline lists
	// that key once. The failure names both groups' clones.
	writeTestFile(t, dir, "a/a.go", duplSource("A"))
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", key+" # fixture\n")
	if out, err := run(); err != nil {
		t.Fatalf("the restored tree failed: %v\n%s", err, out)
	}
	// A different function between the two keeps dupl from joining them into one group.
	writeTestFile(t, dir, "a/a.go", duplSource("A")+"\nfunc Sep() int { return 1 }\n\nfunc A2"+duplOtherEven)
	writeTestFile(t, dir, "b/b.go", duplSource("B")+"\nfunc Sep(s []string) []string { return append(s, s...) }\n\nfunc B2"+duplOtherEven)
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	keys := regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindAllStringSubmatch(baseline(), -1)
	if len(keys) != 2 || keys[0][1] != keys[1][1] {
		t.Fatalf("the fixture needs two groups with one key:\n%s", baseline())
	}
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", keys[0][1]+" # fixture\n")
	out = mustFail("a second group with an accepted key", "does not accept")
	if starts := regexp.MustCompile(`a/a\.go:(\d+),\d+ b/b\.go`).FindAllStringSubmatch(out, -1); len(starts) != 2 {
		t.Fatalf("the failure did not name both groups that share the key:\n%s", out)
	}

	// Reasons survive --rebaseline byte for byte, backslashes included.
	reason := `kept: \n and \t are text`
	accept("first")
	lines := strings.SplitAfter(strings.TrimSpace(baseline()), "\n")
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", strings.Join(lines[:len(lines)-1], "")+strings.Replace(lines[len(lines)-1], "first", reason, 1)+"\n")
	if out, err := run("--rebaseline"); err != nil {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	if !strings.Contains(baseline(), " # "+reason+"\n") || !strings.Contains(baseline(), " # fixture\n") {
		t.Fatalf("--rebaseline did not keep both reasons as written:\n%s", baseline())
	}

	// A clone in a file whose name is not ASCII is read, not skipped.
	writeTestFile(t, dir, "a/a.go", duplSource("A"))
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", key+" # fixture\n")
	writeTestFile(t, dir, "c/café.go", duplSource("Cafe"))
	mustFail("a clone in café.go", "c/café.go:")
	if err := os.Remove(filepath.Join(dir, "c", "café.go")); err != nil {
		t.Fatal(err)
	}

	// A file dupl cannot parse would hide its clones, so it fails the gate.
	writeTestFile(t, dir, "c/broken.go", "package c\n\nfunc (\n")
	mustFail("a file dupl cannot parse", "could not read every file")
	if err := os.Remove(filepath.Join(dir, "c", "broken.go")); err != nil {
		t.Fatal(err)
	}

	// A clone that is gone must leave the list, so its slot cannot be reused.
	writeTestFile(t, dir, "a/a.go", "package p\n\nfunc A() int { return 3 }\n")
	writeTestFile(t, dir, "b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	mustFail("a stale accepted group", "no longer finds")
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplThresholdOnlyGoesDown(t *testing.T) {
	const highest = 80 // Lower this with the script's THRESHOLD; never raise it.
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "dupl.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// THRESHOLD is written once, as THRESHOLD=<n>: every other mention reads it.
	if n := len(regexp.MustCompile(`(^|[^$A-Za-z0-9_{])THRESHOLD\b`).FindAllString(string(src), -1)); n != 1 {
		t.Fatalf("scripts/dupl.sh writes THRESHOLD %d times, want once", n)
	}
	// dupl runs once, and its only threshold flag is -t "$THRESHOLD".
	calls := regexp.MustCompile(`(?m)^.*"\$tmp/dupl" (.*)$`).FindAllStringSubmatch(string(src), -1)
	flag := regexp.MustCompile(`(^|\s)-{1,2}t(hreshold)?(\s|=|$)`)
	if len(calls) != 1 || len(flag.FindAllStringIndex(calls[0][1], -1)) != 1 || !strings.HasPrefix(calls[0][1], `-t "$THRESHOLD" `) {
		t.Fatalf("scripts/dupl.sh must run dupl once, with -t \"$THRESHOLD\" as its only threshold: %q", calls)
	}
	m := regexp.MustCompile(`(?m)^THRESHOLD=([0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("scripts/dupl.sh sets no THRESHOLD=<n> line")
	}
	if n, _ := strconv.Atoi(string(m[1])); n > highest {
		t.Fatalf("scripts/dupl.sh THRESHOLD=%d is above %d: the gate only tightens", n, highest)
	}
}
