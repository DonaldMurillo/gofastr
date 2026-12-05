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

// gateRepo is a git repository in a temp dir holding a copy of one gate
// script from scripts/, run against the fixture tree a test writes there.
type gateRepo struct {
	t      *testing.T
	dir    string
	env    []string
	script string
}

func newGateRepo(t *testing.T, script string) *gateRepo {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "scripts/"+script, string(src))
	var env []string
	for _, kv := range os.Environ() {
		// CI's pull request base names a commit the fixture repo lacks.
		if !strings.HasPrefix(kv, "GOWORK=") && !strings.HasPrefix(kv, "GOFLAGS=") && !strings.HasPrefix(kv, "GOFASTR_AFFECTED_BASE=") {
			env = append(env, kv)
		}
	}
	env = append(env, "GOWORK=off", "GOFLAGS=")
	return &gateRepo{t: t, dir: dir, env: env, script: script}
}

// run stages the whole tree, as the script reads git ls-files, and runs
// the script with args.
func (g *gateRepo) run(args ...string) (string, error) {
	g.t.Helper()
	add := exec.Command("git", "add", "-A")
	add.Dir = g.dir
	if out, err := add.CombinedOutput(); err != nil {
		g.t.Fatalf("git add: %v\n%s", err, out)
	}
	cmd := exec.Command("bash", append([]string{"scripts/" + g.script}, args...)...)
	cmd.Dir = g.dir
	cmd.Env = g.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// mustFail runs the gate with args and fails the test unless the gate
// fails saying want.
func (g *gateRepo) mustFail(why, want string, args ...string) string {
	g.t.Helper()
	out, err := g.run(args...)
	if err == nil || !strings.Contains(out, want) {
		g.t.Fatalf("%s passed, or its failure lacks %q: %v\n%s", why, want, err, out)
	}
	return out
}

// mustPass runs the gate with args and fails the test if the gate fails.
func (g *gateRepo) mustPass(why string, args ...string) string {
	g.t.Helper()
	out, err := g.run(args...)
	if err != nil {
		g.t.Fatalf("%s failed the gate: %v\n%s", why, err, out)
	}
	return out
}

// write writes body to the file at rel in the repository.
func (g *gateRepo) write(rel, body string) {
	g.t.Helper()
	writeTestFile(g.t, g.dir, rel, body)
}

// read returns the file at rel in the repository.
func (g *gateRepo) read(rel string) string {
	g.t.Helper()
	b, err := os.ReadFile(filepath.Join(g.dir, filepath.FromSlash(rel)))
	if err != nil {
		g.t.Fatal(err)
	}
	return string(b)
}

// checkThresholdOnlyGoesDown fails unless scripts/<script> writes
// THRESHOLD once, as THRESHOLD=<n> with n at most highest, and runs tool
// once with `<flag> "$THRESHOLD"` as the only argument thresholds matches.
func checkThresholdOnlyGoesDown(t *testing.T, script, tool, flag string, thresholds *regexp.Regexp, highest int) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	// THRESHOLD is written once, as THRESHOLD=<n>: every other mention reads it.
	if n := len(regexp.MustCompile(`(^|[^$A-Za-z0-9_{])THRESHOLD\b`).FindAllString(string(src), -1)); n != 1 {
		t.Fatalf("scripts/%s writes THRESHOLD %d times, want once", script, n)
	}
	calls := regexp.MustCompile(`(?m)^.*"\$tmp/`+regexp.QuoteMeta(tool)+`" (.*)$`).FindAllStringSubmatch(string(src), -1)
	if len(calls) != 1 || len(thresholds.FindAllStringIndex(calls[0][1], -1)) != 1 || !strings.HasPrefix(calls[0][1], flag+` "$THRESHOLD" `) {
		t.Fatalf("scripts/%s must run %s once, with %s \"$THRESHOLD\" as its only threshold: %q", script, tool, flag, calls)
	}
	m := regexp.MustCompile(`(?m)^THRESHOLD=([0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatalf("scripts/%s sets no THRESHOLD=<n> line", script)
	}
	if n, _ := strconv.Atoi(string(m[1])); n > highest {
		t.Fatalf("scripts/%s THRESHOLD=%d is above %d: the gate only tightens", script, n, highest)
	}
}
