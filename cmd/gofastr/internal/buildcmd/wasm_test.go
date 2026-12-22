package buildcmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/wasmcmd"
)

func runBuild(t *testing.T, args ...string) (code int, output string) {
	t.Helper()
	output = clitest.CovT_capStdout(t, func() {
		output := clitest.CovT_capStderr(t, func() {
			code = clitest.CovT_capExit(t, func() { RunBuild(append([]string{"--no-generate"}, args...)) })
		})
		_, _ = os.Stdout.WriteString(output)
	})
	return code, output
}

func addFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildForAWasmTarget(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "run.go", "package main\n\nimport \"os/exec\"\n\nfunc init() { _ = exec.Command(\"ls\").Run() }\n")
	for _, target := range []string{"browser", "cloudflare"} {
		out := filepath.Join(dir, "dist", target)
		if code, output := runBuild(t, "--target="+target, "--check"); code != -1 || !strings.Contains(output, "starts other programs") {
			t.Errorf("--check for %s: exit %d\n%s", target, code, output)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("--check wrote %s: %v", out, err)
		}
		if code, output := runBuild(t, "--target="+target); code != -1 || !strings.Contains(output, "starts other programs") {
			t.Errorf("a build for %s: exit %d\n%s", target, code, output)
		}
	}
	for _, name := range []string{"browser/sw.js", "browser/index.html", "cloudflare/worker.mjs", "cloudflare/app.wasm"} {
		if _, err := os.Stat(filepath.Join(dir, "dist", name)); err != nil {
			t.Error(err)
		}
	}
}

func TestAWasmBuildSaysItIsAnExperiment(t *testing.T) {
	covT_tinyModule(t)
	for _, args := range [][]string{{"--target=browser"}, {"--target=cloudflare"}, {"--target=browser", "--check"}, {"--target=cloudflare", "--check"}} {
		if code, output := runBuild(t, args...); code != -1 || !strings.Contains(output, "an experiment and not supported yet") {
			t.Errorf("%q: exit %d\n%s", args, code, output)
		}
	}
}

func TestCheckGeneratesNoCode(t *testing.T) {
	dir := covT_tinyModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      output: cmd/shop\n      config:\n        binary: shop\n        from_openapi: openapi.json\n")
	addFile(t, dir, "openapi.json", `{"openapi": "3.0.3", "info": {"title": "Shop", "version": "1.0.0"},
		"paths": {"/items": {"get": {"operationId": "listItems", "responses": {"200": {"description": "OK"}}}}}}`)
	code := clitest.CovT_capExit(t, func() { RunBuild([]string{"--target=browser", "--check"}) })
	if _, err := os.Stat(filepath.Join(dir, "cmd")); code != -1 || !os.IsNotExist(err) {
		t.Errorf("exit %d, and cmd/shop: %v", code, err)
	}
}

func TestBuildStopsOnAPackageWasmCannotCompile(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "lock.go", "package main\n\nvar _ = take()\n")
	addFile(t, dir, "lock_unix.go", "//go:build unix\n\npackage main\n\nfunc take() int { return 1 }\n")
	for _, args := range [][]string{{"--target=browser", "--check"}, {"--target=browser"}} {
		if code, output := runBuild(t, args...); code != 1 || !strings.Contains(output, "undefined: take") {
			t.Errorf("%q: exit %d\n%s", args, code, output)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Errorf("a refused build wrote dist: %v", err)
	}
}

func TestAFailedGateWritesNoWasmBuild(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "view.ui.go", "package main\n\nfunc view() { go func() {}() }\n")
	if code, output := runBuild(t, "--target=browser"); code != 1 || !strings.Contains(output, ".ui.go sandbox lint") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Errorf("it wrote dist: %v", err)
	}
}

func TestAWasmBuildKeepsTheProjectsFiles(t *testing.T) {
	dir := covT_tinyModule(t)
	if err := os.Mkdir(filepath.Join(dir, "public"), 0o700); err != nil {
		t.Fatal(err)
	}
	addFile(t, dir, "public/index.html", "mine")
	code, output := runBuild(t, "--target=browser", "-o", "public")
	if got, err := os.ReadFile(filepath.Join(dir, "public/index.html")); err != nil || string(got) != "mine" {
		t.Errorf("index.html is %q, %v", got, err)
	}
	if code != 1 || !strings.Contains(output, "index.html") || strings.Contains(output, "Running go vet") {
		t.Errorf("exit %d\n%s", code, output)
	}
}

func TestTheEnvironmentFileIsReadFirst(t *testing.T) {
	dir := covT_tinyModule(t)
	if code, output := runBuild(t, "--target=browser", "--env-file=app.env"); code != 1 || strings.Contains(output, "Running go vet") {
		t.Errorf("without the file: exit %d\n%s", code, output)
	}
	addFile(t, dir, "app.env", "GREETING=hello\nSTRIPE_KEY=sk_live\n")
	code, output := runBuild(t, "--target=browser", "--env-file=app.env")
	if code != -1 || !strings.Contains(output, "GREETING, STRIPE_KEY") || strings.Contains(output, "sk_live") {
		t.Errorf("exit %d\n%s", code, output)
	}
}

func TestCheckSaysAWorkerIsTooLarge(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "large.bin", strings.Repeat("x", wasmcmd.WorkerLimit))
	addFile(t, dir, "large.go", "package main\n\nimport _ \"embed\"\n\n//go:embed large.bin\nvar large string\n\nfunc init() { println(large) }\n")
	if code, output := runBuild(t, "--target=cloudflare", "--check"); code != 1 || !strings.Contains(output, "at most 64.0 MiB") {
		t.Errorf("--check for cloudflare: exit %d\n%s", code, output)
	}
	if code, output := runBuild(t, "--target=browser", "--check"); code != -1 {
		t.Errorf("--check for browser: exit %d\n%s", code, output)
	}
}

// TestAWasmBuildChecksWhatItCompiles has files only the build compiles, beside
// a test and a command it does not.
func TestAWasmBuildChecksWhatItCompiles(t *testing.T) {
	dir := covT_tinyModule(t)
	if err := errors.Join(os.Remove(filepath.Join(dir, "main.go")), os.Mkdir(filepath.Join(dir, "worker"), 0o700), os.Mkdir(filepath.Join(dir, "lib"), 0o700)); err != nil {
		t.Fatal(err)
	}
	addFile(t, dir, "main_js.go", "package main\n\nimport \"buildtest/lib\"\n\nfunc main() { lib.Run() }\n")
	addFile(t, dir, "lib/lib.go", "package lib\n\nfunc Run() { run() }\n")
	addFile(t, dir, "lib/run_js.go", "package lib\n\nfunc run() {}\n")
	addFile(t, dir, "lib/lib_test.go", "package lib\n\nimport \"syscall\"\n\nvar _ = syscall.SIGUSR1\n")
	addFile(t, dir, "worker/main.go", "package main\n\nimport \"syscall\"\n\nfunc main() { _ = syscall.SIGUSR1 }\n")
	if code, output := runBuild(t, "--target=browser"); code != -1 {
		t.Errorf("exit %d\n%s", code, output)
	}
	addFile(t, dir, "say_js.go", "package main\n\nimport \"fmt\"\n\nfunc init() { fmt.Printf(\"%d\", \"x\") }\n")
	if code, output := runBuild(t, "--target=browser"); code != 1 || !strings.Contains(output, "say_js.go") || !strings.Contains(output, "go vet found issues") {
		t.Errorf("a mistake only this build has: exit %d\n%s", code, output)
	}
}
