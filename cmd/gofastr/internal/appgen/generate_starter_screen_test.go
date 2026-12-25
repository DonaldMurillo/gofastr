package appgen

import (
	"encoding/json"
	"os"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"path/filepath"
	"runtime"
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
	if clitest.FileExists(dir, starterScreenLock) || clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != starterWithMount {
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
			switch name {
			case "file":
				clitest.WriteFileAll(t, filepath.Join(dir, "screen_about.go"), "package main\n// Owner edits\n")
			case "type":
				clitest.WriteFileAll(t, filepath.Join(dir, "existing.go"), "package main\ntype AboutScreen struct{}\n")
			}
			if status, _ := runStarterScreen(t, "about"); status != 1 {
				t.Fatalf("expected conflict; exit %d", status)
			}
			if clitest.ReadFile(t, dir, "main.go") != main {
				t.Fatal("conflict altered main.go")
			}
			assertStarterCollisionFile(t, dir, name == "file")
		})
	}
}

func assertStarterCollisionFile(t *testing.T, dir string, existed bool) {
	t.Helper()
	if existed {
		if clitest.ReadFile(t, dir, "screen_about.go") != "package main\n// Owner edits\n" {
			t.Fatal("conflict replaced owned screen")
		}
	} else if clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("conflict left a new screen file")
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

func TestStarterScreenPreservesLayoutGuard(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	if status, output := runStarterScreen(t, "about"); status != -1 {
		t.Fatalf("generate screen: %d %s", status, output)
	}
	frag := filepath.Join(dir, "fragment.yml")
	clitest.WriteFileAll(t, frag, addScreenFragment())
	for _, tc := range []struct {
		name string
		run  func()
	}{
		{"entity", func() { GenerateScaffoldEntity([]string{"invoices", "--json"}) }},
		{"app --add", func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true, json: true}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := clitest.CovT_capExit(t, tc.run)
			if status != 1 {
				t.Fatalf("expected init layout refusal, got %d", status)
			}
			if clitest.FileExists(dir, "entities/invoices.go") || clitest.FileExists(dir, "entities/register.go") || clitest.FileExists(dir, "screen_contact.go") {
				t.Fatal("unsupported generator wrote files")
			}
		})
	}
}

func TestStarterScreenRequiresManualRegistrationForNonliteralRoute(t *testing.T) {
	main := strings.Replace(starterWithMount, "func main() {", "const existing = \"/about\"\nfunc main() {", 1)
	main = strings.Replace(main, `Register("/"`, `Register(existing`, 1)
	dir := starterScreenTestDir(t, main)
	status, output := runStarterScreen(t, "about", "--json")
	if status != -1 || !strings.Contains(output, "manual_registration") {
		t.Fatalf("expected a manual registration warning, got %d %s", status, output)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("must scaffold without shadowing the existing route")
	}
}

func TestStarterScreenRequiresManualRegistrationForRegisterScreen(t *testing.T) {
	main := strings.Replace(starterWithMount, `site.Register("/", &HomeScreen{}, nil)`, `site.RegisterScreen(&app.Screen{Path: "/about", Component: &HomeScreen{}}, nil)`, 1)
	dir := starterScreenTestDir(t, main)
	status, output := runStarterScreen(t, "about", "--json")
	var result struct {
		Manual  string   `json:"manual_registration"`
		Updated []string `json:"updated"`
	}
	err := json.Unmarshal([]byte(output), &result)
	if status != -1 || err != nil || result.Manual != `site.Register("/about", &AboutScreen{}, nil)` || len(result.Updated) != 0 {
		t.Fatalf("expected manual wiring without updates, got %d %s (%v)", status, output, err)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("scaffolding changed an existing RegisterScreen route")
	}
}

func TestStarterScreenRollsBackWhenMainChanges(t *testing.T) {
	t.Parallel()
	dir := starterScreenTestDir(t, starterWithMount)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about", Type: "page"}}}
	plan, err := planStarterScreen(root, dir, bp)
	if err != nil || plan.mainAfter == nil {
		t.Fatalf("plan not ready: %v", err)
	}
	want := starterWithMount + "\n// An intervening edit.\n"
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), want)
	if err := writeStarterScreen(root, ".", plan); err == nil || !strings.Contains(err.Error(), "changed while generating") {
		t.Fatalf("expected stale plan rejection: %v", err)
	}
	if clitest.ReadFile(t, dir, "main.go") != want || clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("failed generation did not roll back cleanly")
	}
}

func TestStarterScreenLockPreventsOverlappingWrites(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "linux", "freebsd", "netbsd", "openbsd", "dragonfly", "windows":
	default:
		t.Skip("filelock has no backend on this OS")
	}
	dir := starterScreenTestDir(t, starterWithMount)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	lock, err := lockStarterScreens(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if status, _ := runStarterScreen(t, "about"); status != 1 {
		t.Fatalf("overlapping generator was not refused: %d", status)
	}
	if clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != starterWithMount {
		t.Fatal("overlapping generator wrote source files")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"about", "contact"} {
		if status, output := runStarterScreen(t, name); status != -1 {
			t.Fatalf("retry failed: %d %s", status, output)
		}
		if !clitest.FileExists(dir, "screen_"+name+".go") {
			t.Fatalf("missing screen file for %s", name)
		}
	}
	main := clitest.ReadFile(t, dir, "main.go")
	if !strings.Contains(main, `Register("/about"`) || !strings.Contains(main, `Register("/contact"`) {
		t.Fatal("retry lost a registration")
	}
}

func TestStarterScreenDryRunRefusesReadOnlyMain(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	if err := os.Chmod(filepath.Join(dir, "main.go"), 0o444); err != nil {
		t.Fatal(err)
	}
	if status, _ := runStarterScreen(t, "about", "--dry-run"); status != 1 {
		t.Fatalf("dry run accepted a read-only registration target: %d", status)
	}
	if clitest.FileExists(dir, starterScreenLock) || clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("dry run wrote files")
	}
}
