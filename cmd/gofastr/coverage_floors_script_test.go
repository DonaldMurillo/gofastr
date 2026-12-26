package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func findCoverageBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Skip("bash not on PATH")
		}
		return bash
	}
	if bash := findWindowsBash(); bash != "" {
		return bash
	}
	t.Skip("native Windows bash (Git Bash / MSYS2) not found; WSL bash does not forward Windows PATH/env")
	return ""
}

func findWindowsBash() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if isWSLBashDir(dir) {
			continue
		}
		if candidate := filepath.Join(dir, "bash.exe"); isRegularFile(candidate) {
			return candidate
		}
	}
	git, err := exec.LookPath("git.exe")
	if err != nil {
		return ""
	}
	for _, rel := range []string{filepath.Join("..", "bin", "bash.exe"), filepath.Join("..", "..", "bin", "bash.exe")} {
		if candidate := filepath.Join(filepath.Dir(git), rel); isRegularFile(candidate) {
			return candidate
		}
	}
	return ""
}

func isWSLBashDir(dir string) bool {
	base := strings.ToLower(filepath.Base(filepath.Clean(dir)))
	return base == "system32" || base == "windowsapps"
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

//gofastr:test-reads scripts/coverage-floors.sh
func TestCoverageReportsMissingAndContinues(t *testing.T) {
	t.Parallel()
	bash := findCoverageBash(t)
	source, err := os.ReadFile(filepath.Join("..", "..", "scripts", "coverage-floors.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "scripts", "coverage-floors.sh"), string(source))
	fakeGo := filepath.Join(dir, "go")
	body := `#!/bin/bash
if [[ "$*" == *'./battery/admin/'* || "$*" == *'./battery/cache/'* ]]; then
  echo '? package [no test files]'
  exit 0
fi
for arg in "$@"; do
  case "$arg" in
    -coverprofile=*) printf 'mode: set\nexample/file.go:1.1,2.2 1 1\n' > "${arg#-coverprofile=}";;
  esac
done
echo 'ok package coverage: 100.0% of statements'
`
	if err := os.WriteFile(fakeGo, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(bash, "scripts/coverage-floors.sh")
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GOFASTR_TEST_ALL=1", "COVERPROFILE=")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("exit=%v stdout=%s", err, output)
	}
	for _, pkg := range []string{"./battery/admin/", "./battery/cache/"} {
		if !strings.Contains(string(output), "FAIL  "+pkg+" — could not compute a coverage percentage") {
			t.Errorf("missing diagnostic for %s: %s", pkg, output)
		}
	}
	if !strings.Contains(string(output), "ok    ./battery/auth/") || !strings.Contains(string(output), "ok    ./battery/log/") {
		t.Errorf("coverage checks stopped after missing measurement: %s", output)
	}
}

//gofastr:test-reads scripts/coverage-floors.sh
func TestCoverageUsesPreparedScope(t *testing.T) {
	t.Parallel()
	bash := findCoverageBash(t)
	dir := t.TempDir()
	profile := filepath.Join(dir, "cover.out")
	scope := filepath.Join(dir, "affected.txt")
	writeFixture(t, profile, "mode: set\ngithub.com/DonaldMurillo/gofastr/battery/admin/admin.go:1.1,2.2 1 1\n")
	check := func(wantSuccess bool, diagnostic string) {
		t.Helper()
		cmd := exec.Command(bash, "scripts/coverage-floors.sh", "--affected-file", scope)
		cmd.Dir = filepath.Join("..", "..")
		cmd.Env = append(os.Environ(), "GOFASTR_TEST_ALL=0", "COVERPROFILE="+profile)
		out, err := cmd.CombinedOutput()
		if (err == nil) != wantSuccess || !strings.Contains(string(out), diagnostic) {
			t.Fatalf("prepared coverage check returned %v, want success=%t and %q: %s", err, wantSuccess, diagnostic, out)
		}
	}
	check(false, "affected.txt")
	writeFixture(t, scope, "./battery/admin\n")
	check(true, "ok    ./battery/admin/")
	writeFixture(t, scope, "./battery/admin\n./battery/auth\n")
	check(false, "FAIL  ./battery/auth/ — affected, but no statements")
}
