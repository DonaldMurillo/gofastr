package reviewgate

//gofastr:test-reads .claude/skills/review-gate/

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// findDriver imports review3.py and prints what find_codex returns, or
// the not-found message. RG_PLATFORM and RG_OSNAME stand in for another
// OS; RG_MAC_APPS moves the system Applications root off the real one.
const findDriver = `
import os, sys
sys.path.insert(0, os.environ["RG_DIR"])
import review3
if os.environ.get("RG_PLATFORM"):
    review3.sys.platform = os.environ["RG_PLATFORM"]
if os.environ.get("RG_OSNAME"):
    review3.os.name = os.environ["RG_OSNAME"]
review3.MAC_APPS = os.environ["RG_MAC_APPS"]
print(review3.find_codex(None) or review3.codex_missing())
`

// copyRunner copies review3.py and prompt.md into a temp dir, so Go's
// test cache keys on the script's content, and returns the dir.
func copyRunner(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	dir := t.TempDir()
	for _, name := range []string{"review3.py", "prompt.md"} {
		b, err := os.ReadFile(filepath.Join(skillDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// place writes an executable stub at path, making its parents.
func place(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// find runs findDriver with HOME at home and an empty PATH, plus env.
func find(t *testing.T, runner, home string, env ...string) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	cmd := exec.Command(py, "-c", findDriver)
	cmd.Env = append([]string{
		"HOME=" + home,
		"PATH=" + t.TempDir(),
		"RG_DIR=" + runner,
		"RG_MAC_APPS=" + filepath.Join(home, "no-system-apps"),
		"RG_PLATFORM=linux",
	}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCodexFoundOffPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are POSIX executables")
	}
	runner := copyRunner(t)
	nvmBin := func(home, v string) string {
		return filepath.Join(home, ".nvm", "versions", "node", v, "bin", "codex")
	}

	t.Run("newest nvm version", func(t *testing.T) {
		// v22.10.0 sorts after v22.9.1 by number, before it by string.
		home := t.TempDir()
		place(t, nvmBin(home, "v20.1.0"), 0o700)
		place(t, nvmBin(home, "v22.9.1"), 0o700)
		want := place(t, nvmBin(home, "v22.10.0"), 0o700)
		if got := find(t, runner, home); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("skips a non-executable", func(t *testing.T) {
		home := t.TempDir()
		want := place(t, nvmBin(home, "v22.9.1"), 0o700)
		place(t, nvmBin(home, "v22.10.0"), 0o600)
		if got := find(t, runner, home); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("NVM_DIR moves nvm", func(t *testing.T) {
		home, nvm := t.TempDir(), t.TempDir()
		place(t, nvmBin(home, "v22.9.1"), 0o700)
		want := place(t, filepath.Join(nvm, "versions", "node", "v18.0.0", "bin", "codex"), 0o700)
		if got := find(t, runner, home, "NVM_DIR="+nvm); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("macOS app before nvm", func(t *testing.T) {
		home := t.TempDir()
		place(t, nvmBin(home, "v22.10.0"), 0o700)
		app := filepath.Join("ChatGPT.app", "Contents", "Resources", "codex-cli", "bin", "codex")
		sys := filepath.Join(home, "sys")
		want := place(t, filepath.Join(sys, app), 0o700)
		place(t, filepath.Join(home, "Applications", app), 0o700)
		got := find(t, runner, home, "RG_PLATFORM=darwin", "RG_MAC_APPS="+sys)
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if got := find(t, runner, home, "RG_PLATFORM=darwin"); got != filepath.Join(home, "Applications", app) {
			t.Fatalf("user Applications: got %q", got)
		}
		if got := find(t, runner, home); got != nvmBin(home, "v22.10.0") {
			t.Fatalf("off macOS the app is not tried: got %q", got)
		}
	})
	t.Run("windows spots", func(t *testing.T) {
		home, nvmHome, appData := t.TempDir(), t.TempDir(), t.TempDir()
		place(t, filepath.Join(nvmHome, "v20.1.0", "codex.cmd"), 0o600)
		want := place(t, filepath.Join(nvmHome, "v22.10.0", "codex.cmd"), 0o600)
		npm := place(t, filepath.Join(appData, "npm", "codex.cmd"), 0o600)
		env := []string{"RG_OSNAME=nt", "APPDATA=" + appData}
		if got := find(t, runner, home, append(env, "NVM_HOME="+nvmHome)...); got != want {
			t.Fatalf("nvm-windows: got %q, want %q", got, want)
		}
		if got := find(t, runner, home, env...); got != npm {
			t.Fatalf("npm global: got %q, want %q", got, npm)
		}
	})
	t.Run("not found names the spots", func(t *testing.T) {
		home := t.TempDir()
		got := find(t, runner, home)
		if !strings.HasPrefix(got, "codex not found") ||
			!strings.Contains(got, filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "codex")) {
			t.Fatalf("got %q", got)
		}
	})
}
