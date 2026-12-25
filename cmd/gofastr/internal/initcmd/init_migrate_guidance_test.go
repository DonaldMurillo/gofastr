package initcmd

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The ui template's home-screen comment names the app, not myapp, and its
// CLAUDE.md is the same AGENTS.md import every template writes.
func TestUITemplateGuidanceFitsTheApp(t *testing.T) {
	root := scaffoldApp(t, "myui", "--template=ui")
	if screens := clitest.ReadFile(t, root, "screens.go"); !strings.Contains(screens, `"myui — myui"`) || strings.Contains(screens, "myapp") {
		t.Errorf("screens.go does not name the app in its title comment:\n%s", screens)
	}
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claudeMD {
		t.Errorf("ui CLAUDE.md = %q, want %q", got, claudeMD)
	}
}

// entities.go points at the app's own migrate generate, which needs no
// gofastr.yml, never at the gofastr CLI's.
func TestEntitiesPointAtOwnedMigrateGenerate(t *testing.T) {
	t.Parallel()
	src := entitiesGoTemplate
	if !strings.Contains(src, "go run . migrate generate <name>") {
		t.Errorf("entities.go does not name go run . migrate generate:\n%s", src)
	}
	if strings.Contains(src, "gofastr migrate generate") || strings.Contains(src, "do NOT have to edit") {
		t.Errorf("entities.go still sends users to gofastr migrate generate:\n%s", src)
	}
}

// Generated migrations live in the root migrations/ folder, and //go:embed
// cannot reach ../migrations from package entities, so entities.go and
// AGENTS.md send the embed to package main and main.go names migrate generate.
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
	guide := strings.Join(strings.Fields(clitest.ReadFile(t, root, "AGENTS.md")), " ")
	for _, want := range []string{"go run . migrate generate <name>", "`//go:embed migrations/*.sql` lives in `package main`", "framework.WithMigrations"} {
		if !strings.Contains(guide, want) {
			t.Errorf("AGENTS.md lacks %q", want)
		}
	}
	if main := clitest.ReadFile(t, root, "main.go"); !strings.Contains(main, "migrate generate <name>") {
		t.Errorf("main.go does not name migrate generate:\n%s", main)
	}
}
