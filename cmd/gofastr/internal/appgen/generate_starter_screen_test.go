package appgen

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

const starterWithMount = `package main
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func main() {
	site.Register("/", &HomeScreen{}, nil)
	// An owner-edit: preserve the bytes and placement of this comment.
	fwApp.Mount(uihost.New(site))
}
`

func starterScreenTestDir(t *testing.T, main string) string {
	t.Helper()
	dir := clitest.ScaffoldEmptyDir(t)
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), main)
	clitest.WriteFileAll(t, filepath.Join(dir, "screens.go"), "package main\n\ntype HomeScreen struct{}\n")
	return dir
}

func runStarterScreen(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out string
	status := clitest.CovT_capExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { GenerateScaffoldScreen(args) })
	})
	return status, out
}

func TestStarterScreenGeneration(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	status, out := runStarterScreen(t, "about", "--dry-run", "--json")
	var dry struct {
		Updated []string
	}
	if err := json.Unmarshal([]byte(out), &dry); status != -1 || err != nil || strings.Join(dry.Updated, "") != "main.go" {
		t.Fatalf("dry-run result: exit %d, err %v, output %s", status, err, out)
	}
	if clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != starterWithMount {
		t.Fatal("dry run changed files")
	}
	if status, output := runStarterScreen(t, "about"); status != -1 {
		t.Fatalf("generate: exit %d, output %s", status, output)
	}
	want := strings.Replace(starterWithMount, "\tfwApp.Mount(", "\tsite.Register(\"/about\", &AboutScreen{}, nil)\n\tfwApp.Mount(", 1)
	if got := clitest.ReadFile(t, dir, "main.go"); got != want {
		t.Fatalf("main.go changed beyond the inserted registration:\n%s", got)
	}
	got := clitest.ReadFile(t, dir, "screen_about.go")
	if !strings.Contains(got, "type AboutScreen") || strings.Contains(got, "screenRegistrars") {
		t.Fatalf("generated screen depends on the wrong layout:\n%s", got)
	}
}

func TestStarterScreenRefusesCollisions(t *testing.T) {
	for _, name := range []string{"route", "file", "type"} {
		t.Run(name, func(t *testing.T) {
			main := starterWithMount
			if name == "route" {
				main = strings.Replace(main, `Register("/"`, `Register("/about"`, 1)
			}
			dir := starterScreenTestDir(t, main)
			if name == "file" {
				clitest.WriteFileAll(t, filepath.Join(dir, "screen_about.go"), "package main\n// Owner edits\n")
			}
			if name == "type" {
				clitest.WriteFileAll(t, filepath.Join(dir, "existing.go"), "package main\ntype AboutScreen struct{}\n")
			}
			if status, _ := runStarterScreen(t, "about"); status != 1 {
				t.Fatalf("expected conflict; exit %d", status)
			}
			if clitest.ReadFile(t, dir, "main.go") != main {
				t.Fatal("conflict altered main.go")
			}
			if name == "file" {
				if clitest.ReadFile(t, dir, "screen_about.go") != "package main\n// Owner edits\n" {
					t.Fatal("conflict replaced owned screen")
				}
			} else if clitest.FileExists(dir, "screen_about.go") {
				t.Fatal("conflict left a new screen file")
			}
		})
	}
}

func TestStarterScreenUnknownMountStillScaffolds(t *testing.T) {
	main := strings.Replace(starterWithMount, "uihost.New(site)", "uihost.New(customSite)", 1)
	dir := starterScreenTestDir(t, main)
	if status, _ := runStarterScreen(t, "about", "--json"); status != -1 {
		t.Fatalf("exit %d", status)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("custom mount must receive the new file without altering main.go")
	}
}
