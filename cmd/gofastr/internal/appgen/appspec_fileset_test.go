package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// An app with a module ships its axe and E2E tests, the translator test
// and the locales README, and never a locales/<tag>.json: those are the
// translators' files, and a regenerate keeps them.
func TestFileSetShipsTestsAndNoCatalog(t *testing.T) {
	t.Parallel()
	files := renderSpecYAML(t, wiringSpec)
	for _, name := range []string{"axe_test.go", "e2e_test.go", "i18n_test.go", "i18n.go", "locales/README.md"} {
		if fileContent(files, name) == "" {
			t.Errorf("%s is missing", name)
		}
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "locales/") && strings.HasSuffix(f.Name, ".json") {
			t.Errorf("the generator wrote the catalog %s", f.Name)
		}
	}
}

// A screen with an auth form gets the owned auth_hooks.go seam its
// authError call lives in.
func TestAuthFormScreenGetsTheHooksSeam(t *testing.T) {
	t.Parallel()
	if !strings.Contains(fileContent(renderSpecYAML(t, wiringSpec), "auth_hooks.go"), "func authError(ctx context.Context) render.HTML") {
		t.Error("auth_hooks.go is missing for an app with a login screen")
	}
}

func TestPWAAppShipsItsIcons(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Pwa", Module: "example.com/pwa", StaticDir: "static", PWA: appspec.AppSpecPWA{Enabled: true}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	icons := 0
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		if strings.HasPrefix(f.Name, "static/icons/") && strings.HasSuffix(f.Name, ".png") {
			icons++
		}
	}
	if icons == 0 {
		t.Error("a PWA app ships no icons")
	}
}

// PWA and public LLM markdown are independent host options.
func TestPWADoesNotTurnOnLLMMD(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Pwa", Module: "example.com/pwa", StaticDir: "static", PWA: appspec.AppSpecPWA{Enabled: true}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	if main := fileContent(mustRenderAppSpecFiles(t, bp), "main.go"); strings.Contains(main, "WithPublicLLMMD") {
		t.Error("a PWA app turned on public LLM markdown")
	}
}

func TestDerivedDescriptionPluralizes(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Shop"}, Entities: []framework.EntityDeclaration{{Name: "category"}, {Name: "day"}, {Name: "news"}}}
	if got, want := AppSpecSiteDescription(bp), "Shop: manage categories, days, and news."; got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
}

// The aggregated screens file carries no mount funcs, so it does not
// import database/sql; the per-screen files, which do, import it.
func TestAggregatedScreensImportNoSQL(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Agg", Module: "example.com/agg"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	if strings.Contains(RenderAppSpecScreens(bp), `"database/sql"`) {
		t.Error("the aggregated screens file imports database/sql")
	}
	if !strings.Contains(fileContent(mustRenderAppSpecFiles(t, bp), "screen_home.go"), `"database/sql"`) {
		t.Error("premise: a per-screen file imports database/sql for its mount func")
	}
}

// The admin role defaults to admin, the role the seeded admin holds.
func TestAdminRoleDefaultsToAdmin(t *testing.T) {
	t.Parallel()
	if main := fileContent(renderSpecYAML(t, wiringSpec), "main.go"); !strings.Contains(main, `AdminRole: "admin"`) {
		t.Error("the admin battery's role is not admin by default")
	}
}
