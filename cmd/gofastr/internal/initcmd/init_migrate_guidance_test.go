package initcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The ui template has no entities package, so its CLAUDE.md starts entity
// work from WithDB, and its home-screen comment names the app, not myapp.
func TestUITemplateGuidanceFitsTheApp(t *testing.T) {
	root := scaffoldApp(t, "myui", "--template=ui")
	if screens := clitest.ReadFile(t, root, "screens.go"); !strings.Contains(screens, `"myui — myui"`) || strings.Contains(screens, "myapp") {
		t.Errorf("screens.go does not name the app in its title comment:\n%s", screens)
	}
	guide := clitest.ReadFile(t, root, "CLAUDE.md")
	if strings.Contains(guide, "entities/entities.go") {
		t.Errorf("ui CLAUDE.md points at entities/entities.go, which ui does not write:\n%s", guide)
	}
	for _, want := range []string{"framework.WithDB(db)", "fwApp.Entity(", "go run . migrate generate <name>"} {
		if !strings.Contains(guide, want) {
			t.Errorf("ui CLAUDE.md lacks %q", want)
		}
	}
	if !strings.Contains(clitest.ReadFile(t, scaffoldApp(t, "myapp"), "CLAUDE.md"), "go run . migrate generate <name>") {
		t.Error("fullstack CLAUDE.md does not name go run . migrate generate")
	}
}

// entities.go points at the app's own migrate generate, which needs no
// gofastr.yml, never at the gofastr CLI's.
func TestEntitiesPointAtOwnedMigrateGenerate(t *testing.T) {
	src := entitiesGoTemplate
	if !strings.Contains(src, "go run . migrate generate <name>") {
		t.Errorf("entities.go does not name go run . migrate generate:\n%s", src)
	}
	if strings.Contains(src, "gofastr migrate generate") || strings.Contains(src, "do NOT have to edit") {
		t.Errorf("entities.go still sends users to gofastr migrate generate:\n%s", src)
	}
}

// --reinit picks the CLAUDE.md variant from entities/entities.go: a ui
// project holding the old shared text gets the ui text, and a fullstack
// project keeps the fullstack one; an edited file is left alone.
func TestReinitPicksClaudeMDVariant(t *testing.T) {
	ui := scaffoldApp(t, "myui", "--template=ui")
	if err := os.WriteFile(filepath.Join(ui, "CLAUDE.md"), claudeMDContent(templateFullstack), 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runReinit(ui, false) })
	if got := clitest.ReadFile(t, ui, "CLAUDE.md"); got != string(claudeMDContent(templateUI)) {
		t.Errorf("--reinit left the fullstack CLAUDE.md in a ui project:\n%s", got)
	}

	full := scaffoldApp(t, "myapp")
	clitest.CovT_capStdout(t, func() { runReinit(full, false) })
	if got := clitest.ReadFile(t, full, "CLAUDE.md"); got != string(claudeMDContent(templateFullstack)) {
		t.Errorf("--reinit swapped a fullstack CLAUDE.md:\n%s", got)
	}

	edited := string(claudeMDContent(templateUI)) + "\nOur own rule.\n"
	if err := os.WriteFile(filepath.Join(ui, "CLAUDE.md"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runReinit(ui, false) })
	if got := clitest.ReadFile(t, ui, "CLAUDE.md"); got != edited {
		t.Errorf("--reinit clobbered an edited CLAUDE.md:\n%s", got)
	}
}

// Generated migrations live in the root migrations/ folder, and //go:embed
// cannot reach ../migrations from package entities, so entities.go and
// CLAUDE.md send the embed to package main and main.go names migrate generate.
func TestMigrationEmbedLivesInPackageMain(t *testing.T) {
	src := entitiesGoTemplate
	for _, want := range []string{"//go:embed migrations/*.sql", "from package main", "framework.WithMigrations(...)", "gofastr docs migrations", "gofastr migrate force"} {
		if !strings.Contains(src, want) {
			t.Errorf("entities.go lacks %q:\n%s", want, src)
		}
	}
	if strings.Contains(src, "migrations/*.sql here") {
		t.Errorf("entities.go still says to embed migrations/*.sql in package entities:\n%s", src)
	}

	root := scaffoldApp(t, "myapp")
	guide := clitest.ReadFile(t, root, "CLAUDE.md")
	for _, want := range []string{"from `package main`", "framework.WithMigrations", "gofastr docs migrations"} {
		if !strings.Contains(guide, want) {
			t.Errorf("fullstack CLAUDE.md lacks %q", want)
		}
	}
	if strings.Contains(guide, "embed it in\n  `RegisterMigrations`") {
		t.Error("fullstack CLAUDE.md still says to embed SQL in RegisterMigrations")
	}
	if main := clitest.ReadFile(t, root, "main.go"); !strings.Contains(main, "migrate generate <name>") {
		t.Errorf("main.go does not name migrate generate:\n%s", main)
	}

	for _, tmpl := range []string{"--template=ui", "--template=minimal"} {
		g := clitest.ReadFile(t, scaffoldApp(t, "myui", tmpl), "CLAUDE.md")
		if !strings.Contains(g, "framework.WithMigrations(...)") || !strings.Contains(g, "gofastr docs migrations") {
			t.Errorf("%s CLAUDE.md does not wire framework.WithMigrations:\n%s", tmpl, g)
		}
	}
}
