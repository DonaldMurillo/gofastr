package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func buildCSPCommand(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "check-csp")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	return binary
}

func TestCLIIgnoresDanglingNonSourceLinks(t *testing.T) {
	binary := buildCSPCommand(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "vendor"} {
		if err := os.Symlink("missing", filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	output, err := exec.Command(binary, root).CombinedOutput()
	if err != nil || !strings.Contains(string(output), "✓") {
		t.Fatalf("check-csp: %v\n%s", err, output)
	}
}

func TestCLINormalizesExplicitRootSpelling(t *testing.T) {
	binary := buildCSPCommand(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".app"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{root, filepath.Join(root, ".app")} {
		if err := os.WriteFile(filepath.Join(directory, "page.go"), []byte("package app\nvar markup = `<div style=\"display:none\"></div><script>alert(1)</script>`\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var first string
	for _, spelling := range []string{".", "./", ".app/"} {
		command := exec.Command(binary, spelling)
		command.Dir = root
		output, err := command.CombinedOutput()
		if err == nil || command.ProcessState.ExitCode() != 1 || !strings.Contains(string(output), "1 inline-script") || !strings.Contains(string(output), "1 inline-style") {
			t.Errorf("root=%q code=%d err=%v\n%s", spelling, command.ProcessState.ExitCode(), err, output)
		}
		if spelling == "." {
			first = string(output)
		} else if spelling == "./" && string(output) != first {
			t.Errorf(". and ./ differ:\n%s\n%s", first, output)
		}
	}
}

func TestCLIExitsTwoWhenTheWalkFails(t *testing.T) {
	binary := buildCSPCommand(t)
	command := exec.Command(binary, filepath.Join(t.TempDir(), "missing"))
	output, _ := command.CombinedOutput()
	if code := command.ProcessState.ExitCode(); code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, output)
	}
}

func TestMainPrintsTheTickForACleanTree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "page.go"), []byte("package app\nvar markup = `<p class=\"x\">hi</p>`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"check-csp", root}
	if out := outputtest.Stdout(t, main); out != "  ✓ no inline <script> blocks or style=\"…\" attributes\n" {
		t.Fatalf("explicit root: stdout = %q", out)
	}
	t.Chdir(root)
	os.Args = []string{"check-csp"}
	if out := outputtest.Stdout(t, main); !strings.HasPrefix(out, "  ✓ no inline") {
		t.Fatalf("default root: stdout = %q", out)
	}
}
