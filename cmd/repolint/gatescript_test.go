package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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
	bash   string
}

// bashBinary returns a native POSIX bash path, skipping if none is installed.
// On Windows, exec.LookPath("bash") often resolves to System32\bash.exe (WSL),
// which runs inside Linux, drops Windows environment variables, and strips
// backslashes from Windows paths; prefer Git Bash beside git.exe instead.
func bashBinary(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		if p := findWindowsShell("bash.exe"); p != "" {
			return p
		}
		t.Skip("Git Bash not found on Windows")
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	return p
}

// shBinary returns a native POSIX sh path, skipping if none is installed.
func shBinary(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		if p := findWindowsShell("sh.exe"); p != "" {
			return p
		}
		t.Skip("Git sh not found on Windows")
	}
	p, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not on PATH")
	}
	return p
}

func findWindowsShell(name string) string {
	if git, err := exec.LookPath("git.exe"); err == nil {
		dir := filepath.Dir(git)
		for _, candidate := range []string{
			filepath.Join(dir, "..", "bin", name),
			filepath.Join(dir, "..", "..", "bin", name),
			filepath.Join(dir, "..", "usr", "bin", name),
			filepath.Join(dir, "..", "..", "usr", "bin", name),
		} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
	}
	if p, err := exec.LookPath(name); err == nil && !isWindowsSystemShell(p) {
		return p
	}
	return ""
}

func isWindowsSystemShell(p string) bool {
	low := strings.ToLower(filepath.Clean(p))
	return strings.Contains(low, `\system32\`) || strings.Contains(low, `\syswow64\`) || strings.Contains(low, `\windowsapps\`)
}

// newGateRepo makes a git repository holding scripts/gocognit.sh's
// neighbour run-chunked.sh beside the named gate, which the gate runs on
// its file list.
func newGateRepo(t *testing.T, script string) *gateRepo {
	t.Helper()
	bash := bashBinary(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	chunked, err := os.ReadFile(filepath.Join("..", "..", "scripts", "run-chunked.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "scripts/"+script, string(src))
	writeExecutable(t, dir, "scripts/run-chunked.sh", string(chunked))
	var env []string
	for _, kv := range os.Environ() {
		// CI's pull request base names a commit the fixture repo lacks.
		if !strings.HasPrefix(kv, "GOWORK=") && !strings.HasPrefix(kv, "GOFLAGS=") && !strings.HasPrefix(kv, "GOFASTR_AFFECTED_BASE=") {
			env = append(env, kv)
		}
	}
	env = append(env, "GOWORK=off", "GOFLAGS=")
	return &gateRepo{t: t, dir: dir, env: env, script: script, bash: bash}
}

// run stages the whole tree and runs the script with args.
func (g *gateRepo) run(args ...string) (string, error) {
	g.t.Helper()
	add := exec.Command("git", "add", "-A")
	add.Dir = g.dir
	if out, err := add.CombinedOutput(); err != nil {
		g.t.Fatalf("git add: %v\n%s", err, out)
	}
	return g.runUnstaged(args...)
}

// runUnstaged runs the script with args and leaves the index as it is.
func (g *gateRepo) runUnstaged(args ...string) (string, error) {
	g.t.Helper()
	cmd := exec.Command(g.bash, append([]string{"scripts/" + g.script}, args...)...)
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

// gateReadsUntrackedFiles: a file git does not track yet is checked, so the
// gate says before `git add` what it says after; one git ignores is not.
func gateReadsUntrackedFiles(g *gateRepo, body string) {
	g.t.Helper()
	g.mustPass("the tree before the new file")
	g.write(".gitignore", "/scratch/\n")
	g.write("scratch/new.go", body)
	if out, err := g.runUnstaged(); err != nil {
		g.t.Fatalf("an ignored file failed the gate: %v\n%s", err, out)
	}
	g.write("untracked/new.go", body)
	if out, err := g.runUnstaged(); err == nil || !strings.Contains(out, "untracked/new.go") {
		g.t.Fatalf("an untracked file passed, or the failure does not name it: %v\n%s", err, out)
	}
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
