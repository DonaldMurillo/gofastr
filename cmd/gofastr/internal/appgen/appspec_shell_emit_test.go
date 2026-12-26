package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// The emitter also serves renders validation never saw: a plugin or
// helper whose name is not a Go identifier is neither stubbed nor
// registered.
func TestPluginAndHelperWithNoGoNameAreLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Stubs", Module: "example.com/stubs"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}},
		Plugins: []appspec.AppSpecNamedStub{{Name: "audit"}, {Name: "9bad"}},
		Helpers: []appspec.AppSpecNamedStub{{Name: "slugify"}, {Name: "9worse"}},
	}
	files := mustRenderAppSpecFiles(t, bp)
	stubs, appGo := fileContent(files, "stubs.go"), fileContent(files, "app.go")
	if !strings.Contains(stubs, "type AuditPlugin struct{}") || !strings.Contains(stubs, "func Slugify() {") || !strings.Contains(appGo, "fwApp.RegisterPlugin(AuditPlugin{})") {
		t.Fatalf("premise: the identifier stubs are not wired:\n%s\n%s", stubs, appGo)
	}
	if strings.Contains(stubs, "9bad") || strings.Contains(stubs, "9worse") || strings.Contains(appGo, "9bad") {
		t.Error("a stub with no Go name reached the generated code")
	}
}

// A seed recipe's weights are emitted with both levels of keys sorted.
func TestSeedWeightsAreSorted(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Seed", Module: "example.com/seed", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "items", Fields: []framework.FieldDeclaration{
			{Name: "size", Type: "enum", Values: []string{"s", "m", "l", "x"}},
			{Name: "tone", Type: "enum", Values: []string{"red", "blue", "green", "gold"}},
		}}},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "items", Count: 2, Weights: map[string]map[string]int{
			"tone": {"red": 1, "gold": 2, "blue": 3, "green": 4},
			"size": {"x": 1, "l": 2, "s": 3, "m": 4},
		}}},
	}
	stubs := fileContent(mustRenderAppSpecFiles(t, bp), "stubs.go")
	if !strings.Contains(stubs, `Weights: map[string]map[string]int{"size": {"l": 2, "m": 4, "s": 3, "x": 1}, "tone": {"blue": 3, "gold": 2, "green": 4, "red": 1}}`) {
		t.Errorf("the weights literal is not sorted:\n%s", stubs)
	}
}

func marketingAppGo(t *testing.T, auth bool, dark bool) string {
	t.Helper()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Mkt", Module: "example.com/mkt"},
		Entities: []framework.EntityDeclaration{{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "string"}}}},
		Screens: []appspec.AppSpecScreen{
			{Name: "home", Route: "/", Layout: "marketing"},
			{Name: "notes", Route: "/notes", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "notes"}}},
		},
	}
	if auth {
		bp.App.Auth.Enabled, bp.App.Auth.DevMode = true, true
		bp.Screens = append(bp.Screens, appspec.AppSpecScreen{Name: "login", Route: "/login", Body: []appspec.AppSpecBlock{{Kind: "login_form"}}})
	}
	if dark {
		bp.App.ThemeDark = map[string]string{"background": "#000000"}
	}
	return fileContent(mustRenderAppSpecFiles(t, bp), "app.go")
}

func sliceBetween(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], to)
	if j < 0 {
		return s[i:]
	}
	return s[i : i+j]
}

// The marketing header: no Links line when no chrome link survives, a
// Dashboard link for a signed-in visitor, the theme toggle when the app
// declares a dark scheme, and the header pinned above the page.
func TestMarketingHeaderShape(t *testing.T) {
	t.Parallel()
	plain := sliceBetween(marketingAppGo(t, false, false), "func marketingHeader(", "func marketingFooter(")
	if plain == "" || strings.Contains(plain, "Links:") {
		t.Errorf("a header with no surviving link still emits Links:\n%s", plain)
	}
	authGo := marketingAppGo(t, true, true)
	header := sliceBetween(authGo, "func marketingHeader(", "func marketingFooter(")
	if !strings.Contains(header, "links = append(links, siteheader.Link{Label: chromeTextDashboard.Text(ctx), Href: ") {
		t.Errorf("the signed-in header has no Dashboard link:\n%s", header)
	}
	if !strings.Contains(header, "ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon})") {
		t.Errorf("a dark-scheme app's header has no theme toggle:\n%s", header)
	}
	if !strings.Contains(authGo, "ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},") {
		t.Error("the marketing layout does not pin its header")
	}
}

// An app whose screens write entities mounts the toast stack the CRUD
// feedback is shown in.
func TestEntityScreensMountTheToastStack(t *testing.T) {
	t.Parallel()
	if appGo := marketingAppGo(t, false, false); !strings.Contains(appGo, `stack := preset.ToastStack("app-toasts").Build()`) {
		t.Error("an app with an entity list mounts no toast stack")
	}
}

// A footer column is emitted only when one of its links survives, so a
// marketing app with no chrome page gets no Columns line.
func TestFooterHasNoEmptyColumns(t *testing.T) {
	t.Parallel()
	footer := sliceBetween(marketingAppGo(t, false, false), "func marketingFooter(", "\n}\n")
	if footer == "" || strings.Contains(footer, "Columns:") {
		t.Errorf("the footer emits columns with no surviving link:\n%s", footer)
	}
}

// RegisterGenerated builds appUI once, before any screen mounts, since
// every generated entity screen renders through it.
func TestAppUIIsBuiltBeforeTheScreensMount(t *testing.T) {
	t.Parallel()
	appGo := marketingAppGo(t, false, false)
	build, mount := strings.Index(appGo, "appUI = fwApp.EntityUI("), strings.Index(appGo, "\tmountGenerated(fwApp, site, db)")
	if build < 0 || mount < 0 || build > mount {
		t.Errorf("appUI is built after the screens mount (build@%d, mount@%d)", build, mount)
	}
}
