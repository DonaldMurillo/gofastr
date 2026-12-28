package appgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func specWorkspace(t *testing.T, yml string) (dir, specPath string) {
	t.Helper()
	dir = t.TempDir()
	specPath = filepath.Join(dir, "gofastr.yml")
	mustWriteFile(t, specPath, yml)
	return dir, specPath
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustLoadAppSpec(t *testing.T, yml string) appspec.AppSpec {
	t.Helper()
	_, specPath := specWorkspace(t, yml)
	bp, err := appspec.LoadAppSpec(specPath)
	if err != nil {
		t.Fatalf("LoadAppSpec failed: %v\n%s", err, yml)
	}
	return bp
}

func mustRenderSpec(t *testing.T, yml string) map[string]string {
	t.Helper()
	return filesByName(mustRenderAppSpecFiles(t, mustLoadAppSpec(t, yml)))
}

func mustGenerateAppSpec(t *testing.T, yml string) string {
	t.Helper()
	dir, specPath := specWorkspace(t, yml)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capOutput(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: specPath, outputDir: dir, outputSet: true})
		})
	})
	if code != -1 {
		t.Fatalf("GenerateFromAppSpec exited with %d\n%s", code, yml)
	}
	return dir
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			t.Fatalf("expected %q in:\n%s", needle, haystack)
		}
	}
}

func assertNotContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if strings.Contains(haystack, needle) {
			t.Fatalf("unexpected %q in:\n%s", needle, haystack)
		}
	}
}

func assertFileContains(t *testing.T, files map[string]string, name string, needles ...string) {
	t.Helper()
	src, ok := files[name]
	if !ok {
		t.Fatalf("missing generated file %q", name)
	}
	assertContains(t, src, needles...)
}

func assertFileNotContains(t *testing.T, files map[string]string, name string, needles ...string) {
	t.Helper()
	src, ok := files[name]
	if !ok {
		t.Fatalf("missing generated file %q", name)
	}
	assertNotContains(t, src, needles...)
}

func assertPathContains(t *testing.T, path string, needles ...string) {
	t.Helper()
	assertContains(t, mustReadFile(t, path), needles...)
}

func assertPathNotContains(t *testing.T, path string, needles ...string) {
	t.Helper()
	assertNotContains(t, mustReadFile(t, path), needles...)
}

func mustNoErr(t *testing.T, err error, context ...string) {
	t.Helper()
	if err != nil {
		if len(context) > 0 {
			t.Fatalf("%s: %v", context[0], err)
		}
		t.Fatal(err)
	}
}

func assertEq[T comparable](t *testing.T, got, want T, label string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func fatalEq[T comparable](t *testing.T, got, want T, label string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func assertPathExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func assertPathNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to exist (stat err=%v)", path, err)
	}
}

func assertErrContains(t *testing.T, err error, context string, substrs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error containing %v, got nil", context, substrs)
	}
	msg := err.Error()
	for _, sub := range substrs {
		if !strings.Contains(msg, sub) {
			t.Fatalf("%s: error %q missing %q", context, msg, sub)
		}
	}
}

func expectExit(t *testing.T, wantCode int, fn func()) (stdout, stderr string) {
	t.Helper()
	var code int
	stderr = clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, fn)
		})
	})
	if code != wantCode {
		t.Fatalf("exit code = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, wantCode, stdout, stderr)
	}
	return stdout, stderr
}

func capExitOut(t *testing.T, fn func()) (code int, out string) {
	t.Helper()
	out = clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, fn) })
	return code, out
}

func expectExitOut(t *testing.T, wantCode int, fn func()) string {
	t.Helper()
	code, out := capExitOut(t, fn)
	if code != wantCode {
		t.Fatalf("exit code = %d, want %d\noutput:\n%s", code, wantCode, out)
	}
	return out
}

func repoRootAndGoVersion(t *testing.T) (repoRoot, goVersion string) {
	t.Helper()
	var err error
	repoRoot, err = filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goVersion, err = clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("RepoGoVersion: %v", err)
	}
	return repoRoot, goVersion
}

func initStandaloneGoMod(t *testing.T, dir, modPath string) {
	t.Helper()
	_, goVersion := repoRootAndGoVersion(t)
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module "+modPath+"\n\ngo "+goVersion+"\n")
}

func initLocalGoMod(t *testing.T, dir, modPath string) string {
	t.Helper()
	repoRoot, goVersion := repoRootAndGoVersion(t)
	goMod := "module " + modPath + "\n\ngo " + goVersion +
		"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	mustWriteFile(t, filepath.Join(dir, "go.mod"), goMod)
	return repoRoot
}

//gofastr:test-reads internal/analyzers/ cmd/vettool/
func runRepoVettool(t *testing.T, dir, label string) {
	t.Helper()
	vettool, err := clitest.RepoVettool()
	if err != nil {
		t.Fatal(err)
	}
	vet := exec.Command("go", "vet", "-vettool="+vettool, "./...")
	vet.Dir = dir
	vet.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	out, err := vet.CombinedOutput()
	if err == nil {
		return
	}
	text := string(out)
	for _, marker := range []string{"cannot find module", "finding module for package", "dial tcp", "module lookup disabled"} {
		if strings.Contains(text, marker) {
			t.Skipf("generated module could not be built in this environment: %s", text)
		}
	}
	t.Errorf("GATE: %s does not pass the repo vettool:\n%s", label, text)
}
