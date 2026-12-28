//gofastr:test-reads /go.mod /go.sum /primitives/ cmd/primitives/ internal/primitives/ /gofastr.settings.yml
//gofastr:test-reads cmd/gofastr/ internal/primitives/ /go.mod /go.sum

package primitivescmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestMain(m *testing.M) {
	clitest.Main(m)
}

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

func gitFixture(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func checkerFixture(t *testing.T, replacement string) (string, string) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "test-index"))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	gitFixture(t, "init", "-q")
	dir := filepath.Join(root, "services", "shop")
	app := project.GofastrModule
	tool := dir
	requires := ""
	if replacement != "" {
		app = "example.org/shop"
		tool = filepath.Join(dir, filepath.FromSlash(replacement))
		clitest.WriteFileAll(t, filepath.Join(tool, "go.mod"), "module "+project.GofastrModule+"\n\ngo 1.27.5\n")
		requires = "\nrequire " + project.GofastrModule + " v0.0.0\nreplace " + project.GofastrModule + " => " + replacement + "\n"
	}
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module "+app+"\n\ngo 1.27.5\n\ntool "+primitives.ToolPath+"\n"+requires)
	clitest.WriteFileAll(t, filepath.Join(dir, "primitives/app/primitive.yml"), "primitive: app\nsummary: Shop.\ncode: [go.mod]\n")
	file := filepath.Join(tool, "cmd/primitives/main.go")
	clitest.WriteFileAll(t, file, "package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"indexed\")}\n")
	gitFixture(t, "add", "-A")
	t.Chdir(dir)
	return dir, file
}

func assertStagedTool(t *testing.T) {
	t.Helper()
	var out, diagnostic strings.Builder
	err := runChecker([]string{"check", "--staged"}, nil, &out, &diagnostic)
	if err != nil || strings.TrimSpace(out.String()) != "indexed" {
		t.Fatalf("expected the indexed tool, got %q, %v\n%s", out.String(), err, diagnostic.String())
	}
}

func TestStagedCheckerSources(t *testing.T) {
	for _, tc := range []struct{ name, replace string }{
		{"own module", ""}, {"local", "./local"}, {"sibling", "../shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, file := checkerFixture(t, tc.replace)
			clitest.WriteTestFile(t, file, "package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"working\")}\n")
			assertStagedTool(t)
		})
	}
}

func TestStagedToolchainIgnoresWorkingModule(t *testing.T) {
	dir, _ := checkerFixture(t, "./local")
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.org/shop\n\ngo 1.99.0\n")
	t.Setenv("GOTOOLCHAIN", "auto")
	assertStagedTool(t)
}

func TestStagedCheckerPinsIndex(t *testing.T) {
	dir, tool := checkerFixture(t, "./local")
	original := gitFixture(t, "rev-parse", "--path-format=absolute", "--git-path", "index")
	t.Setenv("ORIGINAL_INDEX", original)
	clitest.WriteTestFile(t, tool, `package main
import (
	"fmt"
	"os"
	"os/exec"
)
func main() {
	add := exec.Command("git", "add", "late.go")
	add.Env = append(os.Environ(), "GIT_INDEX_FILE="+os.Getenv("ORIGINAL_INDEX"))
	if out, err := add.CombinedOutput(); err != nil {
		panic(string(out))
	}
	files, err := exec.Command("git", "ls-files", "--", "late.go").Output()
	if err != nil || len(files) != 0 {
		panic("the checker saw a change made after tool selection")
	}
	fmt.Println("indexed")
}
`)
	gitFixture(t, "add", "local")
	clitest.WriteTestFile(t, filepath.Join(dir, "late.go"), "package shop\n")
	assertStagedTool(t)
	if got := gitFixture(t, "ls-files", "--", "late.go"); got != "late.go" {
		t.Fatalf("the check disturbed the caller's index: %q", got)
	}
}

func TestStagedCheckerWithAbsoluteReplacement(t *testing.T) {
	dir, file := checkerFixture(t, "./local")
	replacement := filepath.ToSlash(filepath.Join(dir, "local"))
	mod := strings.Replace(clitest.ReadFile(t, dir, "go.mod"), "./local", `"`+replacement+`"`, 1)
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), mod)
	gitFixture(t, "add", "go.mod")
	clitest.WriteTestFile(t, file, "package main\nfunc main() {}\n")
	assertStagedTool(t)
}

func TestStagedCheckerInVendoredMainModule(t *testing.T) {
	dir, file := checkerFixture(t, "")
	clitest.WriteFileAll(t, filepath.Join(dir, "vendor", "modules.txt"), "")
	gitFixture(t, "add", "-f", "vendor")
	clitest.WriteTestFile(t, file, "package main\nfunc main() {}\n")
	assertStagedTool(t)
}

func TestStagedCheckerIgnoresReplaceRefs(t *testing.T) {
	dir, _ := checkerFixture(t, "./local")
	before := gitFixture(t, "rev-parse", ":./go.mod")
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.org/shop\n\ngo 1.27.5\n")
	after := gitFixture(t, "hash-object", "-w", "go.mod")
	gitFixture(t, "replace", before, after)
	assertStagedTool(t)
}

func TestStagedCheckerWithAliasedReplacement(t *testing.T) {
	dir, file := checkerFixture(t, "./local")
	root := filepath.Dir(filepath.Dir(dir))
	alias := filepath.Join(t.TempDir(), "link")
	clitest.LinkProjectDir(t, alias, root)
	abs := filepath.Join(alias, "services", "shop", "local")
	rel, err := filepath.Rel(dir, abs)
	if err != nil {
		t.Fatal(err)
	}
	base := clitest.ReadFile(t, dir, "go.mod")
	clitest.WriteTestFile(t, file, "package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"working\")}\n")
	for _, target := range []string{abs, rel} {
		t.Run(filepath.ToSlash(target), func(t *testing.T) {
			mod := strings.Replace(base, "./local", "\""+filepath.ToSlash(target)+"\"", 1)
			clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), mod)
			gitFixture(t, "add", "go.mod")
			assertStagedTool(t)
		})
	}
	if err := os.Rename(filepath.Join(dir, "local"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	assertStagedTool(t)
}

func TestStagedCheckerWithFoldedReplacement(t *testing.T) {
	dir, _ := checkerFixture(t, "../shared")
	if _, err := os.Stat(filepath.Join(dir, "../SHARED")); os.IsNotExist(err) {
		t.Skip("case-sensitive checkout")
	}
	mod := strings.Replace(clitest.ReadFile(t, dir, "go.mod"), "../shared", "../SHARED", 1)
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), mod)
	gitFixture(t, "add", "go.mod")
	if err := os.Rename(filepath.Join(dir, "../shared"), filepath.Join(dir, "../moved")); err != nil {
		t.Fatal(err)
	}
	assertStagedTool(t)
}

func TestStagedCheckerKeepsVersionSpecificReplacement(t *testing.T) {
	dir, _ := checkerFixture(t, "./local")
	base := clitest.ReadFile(t, dir, "go.mod")
	for _, fallback := range []string{"./missing", "../../../missing"} {
		mod := strings.Replace(base, "=> ./local", "=> "+fallback+"\nreplace "+project.GofastrModule+" v0.0.0 => ./local", 1)
		clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), mod)
		gitFixture(t, "add", "go.mod")
		assertStagedTool(t)
	}
}
