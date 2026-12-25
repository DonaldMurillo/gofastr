package initcmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// Bug: `gofastr init` scaffolds the sample posts entity with only
// Exposure{CRUD: true}, so the first documented curl answers 401, and
// until these tests, no scaffold-generated surface (entity file, printed
// next steps, AGENTS.md) named the escape hatches: `Public: true` for
// anonymous access, or battery/auth for a real login flow. Secure by
// default stays (issue #65); the scaffold must teach the way out.

func TestWriteEntitiesGoTeachesPublicEscapeHatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "entities"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeEntitiesGo(dir)
	src, err := os.ReadFile(filepath.Join(dir, "entities", "entities.go"))
	if err != nil {
		t.Fatalf("read scaffolded entities.go: %v", err)
	}
	body := string(src)
	for _, want := range []string{
		"Public: true",                     // the concrete opt-out, verbatim as it compiles
		"session",                          // why the 401 happens
		"battery/auth",                     // the production path
		"gofastr docs entity-declarations", // where the Public opt-out is documented
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scaffolded entities.go missing %q — a newcomer's first CRUD call 401s with no path out:\n%s", want, body)
		}
	}
	// The guidance must sit on the Exposure block itself, not in a
	// comment blocks away that the user never connects to the 401.
	guide := strings.Index(body, "Public: true")
	exp := strings.Index(body, "Exposure:")
	if guide < 0 || exp < 0 {
		t.Fatalf("missing Exposure or guidance in:\n%s", body)
	}
	// Directly above the Exposure line = a small negative offset.
	if d := guide - exp; d > 0 || d < -300 {
		t.Errorf("'Public: true' guidance sits %d bytes from the Exposure block — put it directly above", d)
	}
}

func TestPrintInitNextStepsTeachesPublicEscapeHatch(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { printInitNextSteps("myapp", templateFullstack) })
	for _, want := range []string{"Public: true", "battery/auth"} {
		if !strings.Contains(out, want) {
			t.Errorf("init next steps missing %q:\n%s", want, out)
		}
	}
	// --no-entity scaffolds no posts entity: the note would point at a
	// file that was never generated.
	noEntity := clitest.CovT_capStdout(t, func() { printInitNextSteps("myapp", templateMinimal) })
	if strings.Contains(noEntity, "Public: true") {
		t.Errorf("--no-entity next steps point at /posts CRUD guidance, but no entity was scaffolded:\n%s", noEntity)
	}
}

func TestInitAdviceWorksOnInitApp(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit([]string{"myapp"}) })
	root := filepath.Join(dir, "myapp")
	clitest.CovT_chdir(t, root)
	guide := clitest.ReadFile(t, root, "AGENTS.md")
	for _, want := range []string{"`entities/`", "`site.Register`", "`gofastr generate screen <name>`"} {
		if !strings.Contains(guide, want) {
			t.Errorf("AGENTS.md does not name the init seam or command %q", want)
		}
	}
	if !strings.Contains(clitest.ReadFile(t, root, "entities/entities.go"), "func RegisterAll(") {
		t.Fatal("the entity seam AGENTS.md names is missing from the init output")
	}
	if code := clitest.CovT_capExit(t, func() { appgen.GenerateScaffoldScreen([]string{"about"}) }); code > 0 {
		t.Fatalf("the documented screen command refused the init app (exit %d)", code)
	}
	if !strings.Contains(clitest.ReadFile(t, root, "main.go"), `site.Register("/about", &AboutScreen{}, nil)`) || !clitest.FileExists(root, "screen_about.go") {
		t.Fatal("the documented screen command did not create and register About")
	}
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { appgen.GenerateScaffoldEntity([]string{"notes"}) })
	})
	if code != 1 || strings.Contains(out, "gofastr pack") || !strings.Contains(out, "gofastr init") {
		t.Errorf("entity refusal (exit %d) must name the init layout, not gofastr pack:\n%s", code, out)
	}
}

// init ignored *.db but not the -shm/-wal files SQLite writes beside it in WAL
// mode, so a first commit of the whole tree picked up a live database sidecar.
func TestInitIgnoresSQLiteSidecars(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit([]string{"myapp"}) })
	b, err := os.ReadFile(filepath.Join(dir, "myapp", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	for _, want := range []string{"bin/", "dist/browser/", "dist/cloudflare/*", "!dist/cloudflare/wrangler.jsonc", "*.db", "*.db-shm", "*.db-wal", ".env", ".env.*", "!.env.example"} {
		if !slices.Contains(lines, want) {
			t.Errorf("init .gitignore does not ignore %s; got:\n%s", want, b)
		}
	}
}

// The sample posts entity holds per-user rows, so it is owner-scoped like
// every per-user entity (crud.scope/per-user-entity-is-scoped), and its
// versioned migration creates the owner column.
func TestEntitiesScaffoldScopesPostsToOwner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "entities"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeEntitiesGo(dir)
	src, err := os.ReadFile(filepath.Join(dir, "entities", "entities.go"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	for _, want := range []string{
		`Scope: &entity.ScopeConfig{OwnerField: "user_id"}`,
		`user_id TEXT NOT NULL DEFAULT ''`,
		"framework.WithMigrations(entities.RegisterMigrations)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scaffolded entities.go missing %q:\n%s", want, body)
		}
	}
}
