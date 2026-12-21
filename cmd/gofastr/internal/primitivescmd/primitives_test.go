package primitivescmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestMain(m *testing.M) {
	clitest.Main(m)
}

//gofastr:test-reads /go.mod /go.sum /primitives/ cmd/primitives/ internal/primitives/ /gofastr.settings.yml
func TestFrameworkCheckoutUsesProjectChecker(t *testing.T) {
	var out, diagnostic strings.Builder
	if err := runChecker([]string{"for", "primitives.go"}, nil, &out, &diagnostic); err != nil {
		t.Fatalf("GoFastr cannot run its own project checker: %v\n%s", err, diagnostic.String())
	}
	if !strings.Contains(out.String(), "cli.primitives:") || !strings.Contains(out.String(), "gofastr primitives show") {
		t.Errorf("missing checkout guidance: %s", out.String())
	}
}

func TestHelpOutsideProject(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", "")
	out := clitest.CovT_capStdout(t, func() { RunPrimitives([]string{"--help"}) })
	for _, want := range []string{
		"Usage: gofastr primitives", "about", "for <path>", "check", "--staged", "lint [--strict]", "check [--strict]",
		"Strict checks run by default", "strict: false under primitives", "gofastr.settings.yml", "install-hooks", "hook | stop",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q: %s", want, out)
		}
	}
}

func TestMissingGoReportsFailure(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("primitives", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("go.mod", []byte("module example.org/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	var code int
	out := clitest.CovT_capStdout(t, func() {
		defer cli.BeginJSON()()
		code = clitest.CovT_capExit(t, func() { RunPrimitives([]string{"check", "--json"}) })
	})
	var report struct{ Error string }
	if code != 1 || json.Unmarshal([]byte(out), &report) != nil || !strings.Contains(report.Error, "go") {
		t.Fatalf("missing Go: exit %d, output %q", code, out)
	}
}

//gofastr:test-reads cmd/gofastr/ internal/primitives/ /go.mod /go.sum
func TestProveInterruptBeforeCheckerReady(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cannot send Unix signals on Windows")
	}
	bin := clitest.BuildGofastrBinary(t)
	_, file := checkerFixture(t, "")
	clitest.WriteTestFile(t, file, "package main\nimport (\"fmt\"; \"time\")\nfunc main() { fmt.Println(\"starting\"); time.Sleep(30*time.Second) }\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "primitives", "prove")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "starting\n" {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("checker startup: %q, %v: %s", line, err, &stderr)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Error(err)
		cancel()
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("interrupted checker returned %v, want 130: %s", err, &stderr)
	}
}
