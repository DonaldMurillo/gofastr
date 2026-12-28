package appgen

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

//gofastr:test-reads framework/ui/

const catalogAppSpec = `app:
  name: Shop
  module: example.com/addtest
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
screens:
  - name: about
    route: /about
    title: About us
    body:
      - type: heading
        level: 1
        text: Welcome back
`

const catalogProbe = `package main
import ("context"; "strings"; "testing"; "github.com/DonaldMurillo/gofastr/core/i18n")
func TestCatalogProbe(t *testing.T) {
	c, err := i18n.LoadJSONCatalog(localeFS, "locales")
	if err != nil { t.Fatal(err) }
	tr := i18n.NewTranslator(c, "en")
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), tr), i18n.Locale{Tag: "es"})
	s := &AboutScreen{}
	if got := string(s.RenderCtx(ctx)); !strings.Contains(got, "Bienvenido de nuevo") || strings.Contains(got, "Welcome back") { t.Errorf("es body = %s", got) }
	if got := s.ScreenTitle(ctx); got != "Sobre nosotros" { t.Errorf("es title = %q", got) }
	if got := string(s.RenderCtx(context.Background())); !strings.Contains(got, "Welcome back") { t.Errorf("default body lost English: %s", got) }
}
`

func TestGeneratedAppSpeaksItsCatalog(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated app")
	}
	clitest.VariantBuild(t)
	dir, _ := generateBaseProject(t, catalogAppSpec)
	mustWriteFile(t, filepath.Join(dir, "locales", "es.json"), `{"shop":{"screens":{"about":{"welcome_back":"Bienvenido de nuevo","about_us":"Sobre nosotros"}}}}`)
	mustWriteFile(t, filepath.Join(dir, "catalog_probe_test.go"), catalogProbe)
	cmd := exec.Command("go", "test", "-mod=mod", "-run", "TestCatalogProbe", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated app did not speak its catalog: %v\n%s", err, out)
	}
}

func TestGeneratedCatalogTestCatchesStrayKey(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated app")
	}
	clitest.VariantBuild(t)
	dir, _ := generateBaseProject(t, catalogAppSpec)
	run := func(es string) (string, error) {
		t.Helper()
		mustWriteFile(t, filepath.Join(dir, "locales", "es.json"), es)
		cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "-run", "TestCatalogsMatchPhrases", ".")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(`{"shop":{"screens":{"about":{"welcome_back":"Bienvenido de nuevo"}}},"entity":{"posts":{"name":"Entradas"}}}`); err != nil {
		t.Fatalf("catalog of app phrases failed: %v\n%s", err, out)
	}
	out, err := run(`{"shop":{"screens":{"about":{"welcome_bak":"Bienvenido de nuevo"}}}}`)
	if err == nil || !strings.Contains(out, "shop.screens.about.welcome_bak: unknown key") {
		t.Fatalf("stray key passed: %v\n%s", err, out)
	}
}

func collectStructCtxNames(f *ast.File, out map[string]bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		for _, fl := range st.Fields.List {
			for _, name := range fl.Names {
				if name.Name == "Ctx" {
					out[ts.Name.Name] = true
				}
			}
		}
		return true
	})
}

func uiConfigsWithCtx(t *testing.T) map[string]bool {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "..", "framework", "ui")
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		mustNoErr(t, err)
		collectStructCtxNames(f, out)
	}
	if !out["PricingCardConfig"] {
		t.Fatal("found no Ctx-bearing ui configs")
	}
	return out
}

func compositeLitHasKey(lit *ast.CompositeLit, key string) bool {
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == key {
				return true
			}
		}
	}
	return false
}

func checkEmittedFileUICtx(t *testing.T, file GeneratedFile, withCtx map[string]bool, seen map[string]int) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file.Name, file.Content, parser.SkipObjectResolution)
	mustNoErr(t, err)
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "ui" || !withCtx[sel.Sel.Name] {
			return true
		}
		seen[sel.Sel.Name]++
		if !compositeLitHasKey(lit, "Ctx") {
			t.Errorf("%s: ui.%s literal leaves Ctx unset", fset.Position(lit.Pos()), sel.Sel.Name)
		}
		return true
	})
}

func TestEmittedUIConfigsSetCtx(t *testing.T) {
	prev := FontFetcher
	FontFetcher = func(string) ([]byte, error) { return nil, fmt.Errorf("offline") }
	t.Cleanup(func() { FontFetcher = prev })
	withCtx := uiConfigsWithCtx(t)
	bp, err := appspec.LoadAppSpec(filepath.Join("testdata", "union", "gofastr.yml"))
	mustNoErr(t, err)
	seen := map[string]int{}
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		if !strings.HasSuffix(file.Name, ".go") || strings.HasSuffix(file.Name, "_test.go") {
			continue
		}
		checkEmittedFileUICtx(t, file, withCtx, seen)
	}
	for _, want := range []string{"PricingCardConfig", "DataTableConfig", "ButtonConfig", "FormConfig", "TextAreaConfig", "SidebarConfig", "ContentRowConfig"} {
		if seen[want] == 0 {
			t.Errorf("union app emits no ui.%s literal", want)
		}
	}
}

func astUsesPkg(file *ast.File, pkg string) bool {
	used := false
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
				used = true
			}
		}
		return true
	})
	return used
}

func astHasImport(file *ast.File, importPath string) bool {
	quoted := `"` + importPath + `"`
	for _, imp := range file.Imports {
		if imp.Path.Value == quoted {
			return true
		}
	}
	return false
}

func TestHTMLImportIgnoresCopy(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Copy", Module: "example.com/copy", DBDriver: "sqlite", DBURL: "copy.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Copy", Body: []appspec.AppSpecBlock{
			{Kind: "callout", Text: "Compose with html.Div and ui.Stack.", Props: map[string]any{"title": "Tip"}},
		}}},
	}
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		if !strings.HasPrefix(f.Name, "screen_") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f.Name, f.Content, 0)
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		imported := astHasImport(file, "github.com/DonaldMurillo/gofastr/core-ui/html")
		used := astUsesPkg(file, "html")
		if imported != used {
			t.Errorf("%s: imports core-ui/html=%t but calls it=%t", f.Name, imported, used)
		}
	}
}

func TestAppShellFooterAndAuthSubmit(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shell", Module: "example.com/shell", DBDriver: "sqlite", DBURL: "shell.db",
			Auth: appspec.AppSpecAuth{Enabled: true}, ThemeDark: map[string]string{"primary": "#a5b4fc"}},
		Nav: []appspec.AppSpecNavItem{{Label: "Dash", Href: "/app"}},
		Screens: []appspec.AppSpecScreen{
			{Name: "login", Route: "/login", Body: []appspec.AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/auth/login"}}}},
			{Name: "dash", Route: "/app", Layout: "app", Body: []appspec.AppSpecBlock{{Kind: "card", Props: map[string]any{"heading": "One"}}}},
		},
	}
	all := func(bp appspec.AppSpec) string {
		var sb strings.Builder
		for _, f := range mustRenderAppSpecFiles(t, bp) {
			sb.WriteString(f.Content)
		}
		return sb.String()
	}
	assertContains(t, all(bp),
		"SubmitFullWidth: true}",
		"cfg.Footer = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true}, authAction, ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}))",
	)
	bp.App.ThemeDark = nil
	assertContains(t, all(bp), "cfg.Footer = authAction\n")
}

func renderScreen(t *testing.T, file string, entities []framework.EntityDeclaration, screens ...appspec.AppSpecScreen) string {
	t.Helper()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Lay", Module: "example.com/lay", APIPrefix: "api"}, Entities: entities, Screens: screens}
	return fileContent(mustRenderAppSpecFiles(t, bp), file)
}

var widgetsEntity = []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}, {Name: "kind", Type: "string"}}}}

func TestEmptyScreenDrawsItsTitleAsTheH1(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_blank.go", nil, appspec.AppSpecScreen{Name: "blank", Route: "/blank", Title: "Blank"})
	assertContains(t, src, "html.Heading(html.HeadingConfig{Level: 1}, ")
}

func TestStatSourceCheckPanicsAtBoot(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", widgetsEntity, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "stat_card", Props: map[string]any{"label": "Widgets", "source": map[string]any{"entity": "widgets", "agg": "count"}}},
	}})
	assertContains(t, src, "if err := appUI.CheckStat(", `panic("screen \"home\" stat_card \"Widgets\": " + err.Error())`)
}

func TestCrudFileMountsInAuthoredOrder(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_widgets_crud.go", widgetsEntity,
		appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
		appspec.AppSpecScreen{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
	)
	list, detail := strings.Index(src, "func mountWidgetsScreen("), strings.Index(src, "func mountWidgetDetailScreen(")
	if list < 0 || detail < 0 || list > detail {
		t.Errorf("mount funcs out of authored order (list@%d, detail@%d)", list, detail)
	}
}

func TestListTitleLevelFollowsTheH1Before(t *testing.T) {
	t.Parallel()
	list := appspec.AppSpecBlock{Kind: "entity_list", Entity: "widgets", Text: "All widgets"}
	under := renderScreen(t, "screen_widgets_crud.go", widgetsEntity, appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Widgets"}}, list,
	}})
	assertContains(t, under, ".Text(ctx), 2)")
	alone := renderScreen(t, "screen_widgets_crud.go", widgetsEntity, appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{list}})
	assertContains(t, alone, ".Text(ctx), 1)")
}

func TestStackAxisOnlyWhenSet(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", nil, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Home"}},
		{Kind: "stack", Children: []appspec.AppSpecBlock{{Kind: "divider"}}},
		{Kind: "stack", Props: map[string]any{"align": "center"}, Children: []appspec.AppSpecBlock{{Kind: "divider"}}},
	}})
	assertContains(t, src, "ui.Stack(ui.StackConfig{Gap: ui.GapMD}, ui.Divider(", "ui.Stack(ui.StackConfig{Gap: ui.GapMD, Align: ui.AlignCenter}, ")
}

func TestSectionGridOnlyForCards(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", nil, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Home"}},
		{Kind: "section", Props: map[string]any{"heading": "Cards"}, Children: []appspec.AppSpecBlock{{Kind: "card"}, {Kind: "stat_card"}}},
		{Kind: "section", Props: map[string]any{"heading": "Mixed"}, Children: []appspec.AppSpecBlock{{Kind: "card"}, {Kind: "link_button", Props: map[string]any{"label": "Go", "href": "/go"}}}},
	}})
	if strings.Count(src, `ui.Grid(ui.GridConfig{Min: "16rem"}, ui.Card(`) != 1 || !strings.Contains(src, "ui.Stack(ui.StackConfig{Align: ui.AlignStart}, ui.Card(") {
		t.Errorf("section children not laid out by kind:\n%s", src)
	}
}

const componentIDAppSpec = `app:
  name: Shop
  module: example.com/addtest
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: authors
    fields:
      - name: name
        type: string
  - name: posts
    fields:
      - name: title
        type: string
      - name: author_id
        type: relation
        to: authors
screens:
  - name: new_post
    route: /posts/new
    title: New post
    body:
      - type: entity_form
        entity: posts
`

const componentIDProbe = `package main
import ("net/http/httptest"; "strings"; "testing"; "github.com/DonaldMurillo/gofastr/core-ui/app"; "github.com/DonaldMurillo/gofastr/framework/uihost")
func TestComponentIDProbe(t *testing.T) {
	s := &NewPostScreen{}
	if _, ok := any(s).(app.ScreenDescriber); ok { t.Fatal("NewPostScreen has a ScreenDescription") }
	a := app.NewApp("probe")
	a.RegisterScreen(app.NewScreen("/posts/new", s), nil)
	ds := uihost.New(a)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/posts/new", nil))
	body, id := w.Body.String(), s.ComponentID()
	if !strings.Contains(body, "data-component=\""+id+"\"") { t.Fatalf("missing data-component=%q", id) }
	if tag := "src=\"/__gofastr/widget/" + id + ".js?v="; !strings.Contains(body, tag) { t.Fatalf("missing %s", tag) }
	if !strings.Contains(ds.GetActionJS(), id) { t.Fatalf("no action compiled under %q", id) }
}
`

func TestUndescribedScreenGetsItsWidgetScript(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated app")
	}
	clitest.VariantBuild(t, "framework/uihost/actions.go", "cmd/gofastr/internal/appgen/appspec_screens.go", "cmd/gofastr/internal/appgen/appspec_forms.go")
	dir, _ := generateBaseProject(t, componentIDAppSpec)
	screen := clitest.ReadFile(t, dir, "screen_new_post.go")
	assertContains(t, screen, ") ComponentID() string", ") Actions()")
	assertNotContains(t, screen, "ScreenDescription(")
	mustWriteFile(t, filepath.Join(dir, "component_id_probe_test.go"), componentIDProbe)
	cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "-run", "TestComponentIDProbe", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated undescribed screen lost widget script: %v\n%s", err, out)
	}
}

func TestDrawerOnlyOverTheListItSitsUnder(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}}},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
			{Name: "archived_widget", Route: "/archive/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
		},
	}
	crud := fileContent(mustRenderAppSpecFiles(t, bp), "screen_widgets_crud.go")
	assertContains(t, crud, `record.Intercept = &app.Intercept{From: "/widgets", As: app.ScreenDrawer}`)
	if strings.Count(crud, "record.Intercept") != 1 {
		t.Errorf("detail screen under another base slides over list:\n%s", crud)
	}
}

func TestScreenWithNoGoNameIsLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Odd", Module: "example.com/odd"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}, {Name: "9lives", Route: "/nine"}},
	}
	if got := fileContent(mustRenderAppSpecFiles(t, bp), appspec.ScreenFileName("9lives")); got != "package main\n" {
		t.Errorf("screen was emitted:\n%s", got)
	}
}

func TestCrudScreenWithNoGoNameIsLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Odd", Module: "example.com/odd", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}}},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "9lives", Route: "/nine", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
		},
	}
	crud := fileContent(mustRenderAppSpecFiles(t, bp), "screen_widgets_crud.go")
	assertContains(t, crud, "WidgetsScreen")
	assertNotContains(t, crud, "9lives")
}

func TestHTMLImportIgnoresStringsThatNameIt(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Mention", Module: "example.com/mention"},
		Screens: []appspec.AppSpecScreen{{Name: "docs", Route: "/docs", Body: []appspec.AppSpecBlock{
			{Kind: "page_header", Props: map[string]any{"title": "Docs"}},
			{Kind: "link_button", Props: map[string]any{"label": "Guide", "href": "/guide/html.Div"}},
		}}},
	}
	screen := fileContent(mustRenderAppSpecFiles(t, bp), "screen_docs.go")
	assertContains(t, screen, `"/guide/html.Div"`)
	assertNotContains(t, screen, `"github.com/DonaldMurillo/gofastr/core-ui/html"`)
}

func loadH1Spec(t *testing.T, screens string) map[string]string {
	t.Helper()
	return mustRenderSpec(t, "app:\n  name: Desk\n  module: example.com/desk\nentities:\n  - name: tickets\n    crud: true\n    fields:\n      - name: subject\n        type: string\nscreens:\n"+screens)
}

func TestScreenWithNoH1GetsPageHeader(t *testing.T) {
	t.Parallel()
	const header = "ui.PageHeader(ui.PageHeaderConfig{Title: "
	for _, tc := range []struct {
		name, body string
		headers    int
	}{
		{"stats only", "      - kind: stat_row\n        children:\n          - kind: stat_card\n            props:\n              label: Open\n              value: \"12\"\n", 1},
		{"own page header", "      - kind: page_header\n        props:\n          title: Metrics\n      - kind: stat_card\n        props:\n          label: Open\n          value: \"12\"\n", 1},
		{"level 1 heading", "      - type: heading\n        text: Metrics\n", 0},
		{"node heading level 3", "      - kind: heading\n        props:\n          level: 3\n          text: Metrics\n", 1},
		{"markdown h1", "      - kind: markdown\n        text: \"# Metrics\\n\\nBody.\"\n", 0},
		{"h1 at level 3", "      - type: h1\n        level: 3\n        text: Metrics\n", 1},
		{"h2 at level 1", "      - type: h2\n        level: 1\n        text: Metrics\n", 0},
		{"markdown tab-indented", "      - kind: markdown\n        text: \"Example:\\n\\n\\t# not a heading\\n\"\n", 1},
		{"markdown space-indented", "      - kind: markdown\n        text: \"   # not a heading\\n\"\n", 1},
		{"markdown setext", "      - kind: markdown\n        text: \"Metrics\\n=======\\n\"\n", 1},
		{"markdown fenced", "      - kind: markdown\n        text: \"```\\n# code\\n```\\n\"\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := loadH1Spec(t, "  - name: metrics\n    route: /metrics\n    title: Key Metrics\n    body:\n"+tc.body)["screen_metrics.go"]
			if got := strings.Count(src, header); got != tc.headers {
				t.Fatalf("%d page headers, want %d:\n%s", got, tc.headers, src)
			}
			if tc.headers == 1 && tc.name != "own page header" {
				assertContains(t, src, `"Key Metrics"`)
			}
		})
	}
}

func TestListAfterH3KeepsH1(t *testing.T) {
	t.Parallel()
	src := loadH1Spec(t, "  - name: tickets\n    route: /tickets\n    body:\n      - kind: heading\n        props:\n          level: 3\n          text: Queue\n      - kind: entity_list\n        entity: tickets\n        text: Tickets\n        fields: [subject]\n")["screen_tickets_crud.go"]
	if !regexp.MustCompile(`\.Heading\([^,]+, 1\)`).MatchString(src) {
		t.Fatalf("list title is not level 1:\n%s", src)
	}
}

func TestAuthScreensMountWithDescription(t *testing.T) {
	t.Parallel()
	login := appspec.AppSpecScreen{Name: "login", Route: "/login", Title: "Sign in", Description: "Sign in to your account.", Body: []appspec.AppSpecBlock{{Kind: "login_form"}}}
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Auth: appspec.AppSpecAuth{Enabled: true}}, Screens: []appspec.AppSpecScreen{login}}
	for _, tc := range []struct {
		name   string
		screen appspec.AppSpecScreen
	}{
		{"auth-gated", appspec.AppSpecScreen{Name: "dashboard", Route: "/app", Title: "Overview", Description: "Your revenue at a glance.", Access: appspec.AppSpecAccess{Auth: true}}},
		{"guest login form", login},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertContains(t, AppSpecScreenMountStmt(tc.screen, bp), `.WithDescription("`+tc.screen.Description+`")`, `.WithTitle("`)
		})
	}
}

func importedPkgNames(file *ast.File) map[string]bool {
	imported := map[string]bool{}
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		n := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			n = imp.Name.Name
		}
		imported[n] = true
	}
	return imported
}

func parseRenderedMainPackage(t *testing.T, files []GeneratedFile, target string) (screen *ast.File, src string, declared map[string]bool) {
	t.Helper()
	declared = map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		if !strings.HasSuffix(f.Name, ".go") || strings.Contains(f.Name, "/") {
			continue
		}
		pf, err := parser.ParseFile(fset, f.Name, f.Content, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s does not parse: %v", f.Name, err)
		}
		if f.Name == target {
			screen, src = pf, f.Content
		}
		for _, n := range topLevelNames(pf) {
			declared[n] = true
		}
	}
	if screen == nil {
		t.Fatalf("no %s generated", target)
	}
	return screen, src, declared
}

func checkTypeSpelledBlockCase(t *testing.T, body, want, refuse string) {
	t.Helper()
	node, err := coreyaml.Parse("\napp:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: home\n    route: /\n    body:\n" + body)
	mustNoErr(t, err, "parse")
	bp, err := appspec.DecodeAppSpec(node)
	mustNoErr(t, err, "decode")
	mustNoErr(t, appspec.ValidateAppSpec(bp), "validate")
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err, "render")
	screen, src, declared := parseRenderedMainPackage(t, files, "screen_home.go")
	assertContains(t, src, want)
	assertNotContains(t, src, refuse)
	imported := importedPkgNames(screen)
	for _, pkg := range []string{"noderender", "uinode", "ui", "html", "render"} {
		if astUsesPkg(screen, pkg) && !imported[pkg] && !declared[pkg] {
			t.Errorf("screen_home.go uses %s.* without importing it", pkg)
		}
	}
}

func TestTypeSpelledCatalogBlockGeneratesAsKind(t *testing.T) {
	for name, tc := range map[string]struct{ body, want, refuse string }{
		"type: card with children":       {"      - type: card\n        children:\n          - type: paragraph\n            text: hello\n", "ui.Card(", "noderender."},
		"type: page_header":              {"      - type: page_header\n        props:\n          title: Welcome\n", "ui.PageHeader(", "noderender."},
		"type: stat_card":                {"      - type: stat_card\n        props:\n          label: Posts\n          source:\n            entity: posts\n", "ui.StatCard(", "noderender."},
		"type: stat_card, legacy filter": {"      - type: stat_card\n        props:\n          label: Open\n          source:\n            entity: posts\n            filter: title=open\n", `title = \"open\"`, "noderender."},
		"type: section with children":    {"      - type: section\n        children:\n          - type: paragraph\n            text: hello\n", "noderender.RenderTrustedNode(", "ui.Section("},
		"kind: card with children":       {"      - kind: card\n        children:\n          - type: paragraph\n            text: hello\n", "ui.Card(", "noderender."},
		"kind: section with children":    {"      - kind: section\n        children:\n          - type: paragraph\n            text: hello\n", "ui.Section(", "noderender."},
	} {
		t.Run(name, func(t *testing.T) { checkTypeSpelledBlockCase(t, tc.body, tc.want, tc.refuse) })
	}
}
