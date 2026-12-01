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
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "a/a.go", duplSource("A"))
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	if out, err := run("--rebaseline"); err != nil || !strings.Contains(out, "1 new groups are marked UNREVIEWED") {
		t.Fatalf("--rebaseline: %v\n%s", err, out)
	}
	if out, err := run(); err == nil || !strings.Contains(out, "with no reason") {
		t.Fatalf("a group marked UNREVIEWED passed: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "a/a.go b/b.go\n")
	if out, err := run(); err == nil || !strings.Contains(out, "with no reason") {
		t.Fatalf("a group with no reason passed: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "a/a.go b/b.go # fixture\n")
	if out, err := run(); err != nil || !strings.Contains(out, "1 clone groups, all accepted") {
		t.Fatalf("the accepted tree failed the gate: %v\n%s", err, out)
	}

	// One clone swapped for another keeps the count and still fails.
	writeTestFile(t, dir, "b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	writeTestFile(t, dir, "c/c.go", duplSource("C"))
	out, err := run()
	if err == nil || !strings.Contains(out, "does not accept") || !strings.Contains(out, "c/c.go:") ||
		!strings.Contains(out, "no longer finds") || !strings.Contains(out, "a/a.go b/b.go") {
		t.Fatalf("a swapped clone passed or was not named: %v\n%s", err, out)
	}

	// A second group between files already accepted together is new.
	writeTestFile(t, dir, "b/b.go", duplSource("B"))
	writeTestFile(t, dir, "c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "a/a.go b/b.go # fixture\n")
	if out, err := run(); err != nil {
		t.Fatalf("the restored tree failed: %v\n%s", err, out)
	}
	// A different function between the two keeps dupl from joining them into one group.
	writeTestFile(t, dir, "a/a.go", duplSource("A")+"\nfunc Sep() int { return 1 }\n\nfunc A2"+duplOther)
	writeTestFile(t, dir, "b/b.go", duplSource("B")+"\nfunc Sep(s []string) []string { return append(s, s...) }\n\nfunc B2"+duplOther)
	if out, err := run("--rebaseline"); err != nil || !strings.Contains(out, "2 clone groups") {
		t.Fatalf("the fixture needs two groups between a.go and b.go: %v\n%s", err, out)
	}
	base, err := os.ReadFile(filepath.Join(dir, "scripts", "dupl-baseline.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "a/a.go b/b.go # fixture\na/a.go b/b.go # UNREVIEWED\n") {
		t.Fatalf("--rebaseline lost the written reason or did not mark the new group:\n%s", base)
	}
	writeTestFile(t, dir, "scripts/dupl-baseline.txt", "a/a.go b/b.go # fixture\n")
	if out, err := run(); err == nil || !strings.Contains(out, "does not accept") {
		t.Fatalf("a second group between accepted files passed: %v\n%s", err, out)
	}

	// A clone that is gone must leave the list, so its slot cannot be reused.
	writeTestFile(t, dir, "a/a.go", "package p\n\nfunc A() int { return 3 }\n")
	writeTestFile(t, dir, "b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	if out, err := run(); err == nil || !strings.Contains(out, "no longer finds") {
		t.Fatalf("a stale accepted group passed: %v\n%s", err, out)
	}
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplThresholdOnlyGoesDown(t *testing.T) {
	const highest = 80 // Lower this with the script's THRESHOLD; never raise it.
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "dupl.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^THRESHOLD=([0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("scripts/dupl.sh sets no THRESHOLD=<n> line")
	}
	if n, _ := strconv.Atoi(string(m[1])); n > highest {
		t.Fatalf("scripts/dupl.sh THRESHOLD=%d is above %d: the gate only tightens", n, highest)
	}
}
