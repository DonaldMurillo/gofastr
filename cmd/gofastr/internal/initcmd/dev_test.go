package initcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestInitGeneratedMainUsesIsolationHelpers(t *testing.T) {
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Mkdir("demo", 0o755); err != nil {
		t.Fatal(err)
	}

	writeMainGo("demo", "app", "example.com/demo", templateFullstack, "sqlite", "file:demo.db")
	data, err := os.ReadFile(filepath.Join("demo", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{
		`"github.com/DonaldMurillo/gofastr/framework/isolation"`,
		`runtimeIsolation, err := isolation.Resolve(".")`,
		`dsn := getEnv("DATABASE_URL", "file:demo.db")`,
		`runtimeIsolation.Database("sqlite3", dsn)`,
		`runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("generated main.go missing %q:\n%s", want, got)
		}
	}
}

// TestInitSQLiteDriverAgreesEndToEnd pins that the generated app wires ONE
// consistent SQLite driver: the name passed to isolation.Database and the
// blank-imported driver package agree, and the versioned migrations go
// through WithMigrations, which reads the dialect from the database. Both
// the friendly "sqlite" spelling and the wire "sqlite3" spelling must yield
// identical, self-consistent pure-Go SQLite wiring.
func TestInitSQLiteDriverAgreesEndToEnd(t *testing.T) {
	t.Parallel()
	for _, dbDriver := range []string{"sqlite", "sqlite3"} {
		t.Run(dbDriver, func(t *testing.T) {
			dir := t.TempDir()
			project := filepath.Join(dir, "app")
			if err := os.Mkdir(project, 0o755); err != nil {
				t.Fatal(err)
			}
			writeMainGo(project, "app", "example.com/app", templateFullstack, dbDriver, "file:app.db")
			got, err := os.ReadFile(filepath.Join(project, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			src := string(got)
			for _, want := range []string{
				`runtimeIsolation.Database("sqlite3",`,
				`_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`,
				`framework.WithMigrations(entities.RegisterMigrations)`,
				`framework.MainFunc(buildApp)`,
				`return fwApp, addr, nil`,
			} {
				if !strings.Contains(src, want) {
					t.Errorf("dbDriver=%q: generated main.go missing %q\n%s", dbDriver, want, src)
				}
			}
		})
	}
}

func TestInitGeneratedUIIsFrameworkComposed(t *testing.T) {
	for _, tmpl := range []initTemplate{templateMinimal, templateUI, templateFullstack} {
		t.Run(string(tmpl), func(t *testing.T) {
			mainBody, homeBody, shell := generateUISources(t, tmpl)
			combined := mainBody + "\n" + homeBody + "\n" + shell
			for _, forbidden := range []string{
				"WithCustomCSS", "CreateStyleSheet", "style.NewStyleSheet", "render.Tag(",
			} {
				if strings.Contains(combined, forbidden) {
					t.Errorf("generated UI must not contain app-owned styling or structural markup %q", forbidden)
				}
			}
			for _, required := range []string{"ui.Container", "ui.Stack", "ui.PageHeader", "ui.Section"} {
				if !strings.Contains(homeBody+shell, required) {
					t.Errorf("generated home screen and layout missing framework primitive %q", required)
				}
			}
		})
	}
}

// generateUISources writes main.go, screens.go and, when tmpl has one,
// layout.go into a new project and returns their text; shell is "" for
// a template without a layout.
func generateUISources(t *testing.T, tmpl initTemplate) (mainBody, homeBody, shell string) {
	t.Helper()
	project := filepath.Join(t.TempDir(), "demo")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMainGo(project, "app", "example.com/demo", tmpl, "sqlite", "file:demo.db")
	writeScreensGo(project, "app", tmpl)
	if tmpl.hasLayout() {
		writeLayoutGo(project, tmpl)
		shell = clitest.ReadFile(t, project, "layout.go")
	}
	mainBody = clitest.ReadFile(t, project, "main.go")
	homeBody = clitest.ReadFile(t, project, "screens.go")
	return mainBody, homeBody, shell
}

// The generated gofastr.yml must not advertise strategy values that the
// isolation resolver doesn't consult. A reader who edits "strategy: path"
// to "strategy: foo" expects to see behavior change, and nothing happens.
// Drop the decorative field rather than mislead.
func TestInitIsolationConfigOmitsDecorativeStrategy(t *testing.T) {
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Mkdir("demo", 0o755); err != nil {
		t.Fatal(err)
	}

	writeSettingsFile("demo", "sqlite")
	data, err := os.ReadFile(filepath.Join("demo", "gofastr.settings.yml"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, bad := range []string{"strategy: path", "strategy: offset"} {
		if strings.Contains(got, bad) {
			t.Errorf("generated yml advertises unrecognized %q:\n%s", bad, got)
		}
	}
}
