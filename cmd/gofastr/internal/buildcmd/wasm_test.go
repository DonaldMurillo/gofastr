package buildcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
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
