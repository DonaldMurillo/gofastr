package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func findGitBash(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git.exe")
	if err != nil {
		t.Skip("Git for Windows is not installed")
	}
	for _, candidate := range []string{
		filepath.Join(filepath.Dir(git), "..", "bin", "bash.exe"),
		filepath.Join(filepath.Dir(git), "..", "..", "bin", "bash.exe"),
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	t.Skipf("Git Bash is not available beside %s", git)
	return ""
}

func windowsShellCmd(shell, bash, work, bin string) *exec.Cmd {
	var cmd *exec.Cmd
	switch shell {
	case "cmd":
		cmd = exec.Command("cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c ""%GOFASTR_INIT_TEST_BIN%" init shell-app --module=local/shell-app"`}
	case "powershell":
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`& $env:GOFASTR_INIT_TEST_BIN init shell-app --module=local/shell-app; exit $LASTEXITCODE`)
	case "git-bash":
		cmd = exec.Command(bash, "--noprofile", "--norc", "-c", `"$GOFASTR_INIT_TEST_BIN" init shell-app --module=local/shell-app`)
	}
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "GOFASTR_INIT_TEST_BIN="+filepath.ToSlash(bin))
	return cmd
}

func TestInitWindowsShells(t *testing.T) {
	bin := clitest.BuildGofastrBinary(t)
	for _, shell := range []string{"cmd", "powershell", "git-bash"} {
		t.Run(shell, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "path with spaces")
			noErr(t, os.Mkdir(work, 0o755))
			var bash string
			if shell == "git-bash" {
				bash = findGitBash(t)
			}
			out, err := windowsShellCmd(shell, bash, work, bin).CombinedOutput()
			if err != nil || strings.Count(string(out), "Created project shell-app") != 1 || strings.Contains(string(out), "already exists") {
				t.Fatalf("%s fresh init: %v\n%s", shell, err, out)
			}
			if !clitest.FileExists(work, "shell-app/go.mod") {
				t.Fatal("missing shell-app/go.mod")
			}
			sentinel, envPath := filepath.Join(work, "shell-app", "main.go"), filepath.Join(work, "shell-app", ".env")
			envBefore := clitest.ReadFile(t, work, "shell-app/.env")
			writeFileMode(t, sentinel, "keep this file\n", 0o644)
			out, err = windowsShellCmd(shell, bash, work, bin).CombinedOutput()
			assertWindowsRepeatInitRefused(t, shell, string(out), err, sentinel, envPath, envBefore)
		})
	}
}

func assertWindowsRepeatInitRefused(t *testing.T, shell, out string, err error, sentinel, envPath, envBefore string) {
	t.Helper()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 ||
		!strings.Contains(out, "already exists") ||
		!strings.Contains(out, "This invocation has not written any files") ||
		strings.Contains(out, "Created project") ||
		strings.Contains(out, "run 'gofastr init .'") {
		t.Fatalf("%s repeat init: %v\n%s", shell, err, out)
	}
	if string(must(os.ReadFile(sentinel))(t)) != "keep this file\n" {
		t.Fatalf("%s repeat init changed existing file", shell)
	}
	if string(must(os.ReadFile(envPath))(t)) != envBefore {
		t.Fatalf("%s repeat init changed existing .env", shell)
	}
}
