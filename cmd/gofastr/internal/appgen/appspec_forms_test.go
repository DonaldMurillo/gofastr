package appgen

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAppSpecRefusesEntityOnBatteryTable(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{
			Name: "Tables", Module: "example.com/tables",
			Auth:  appspec.AppSpecAuth{Enabled: true, DevMode: true},
			Admin: appspec.AppSpecAdmin{Enabled: true, Path: "/admin", Role: "admin", LoginPath: "/login", SeedEmail: "admin@example.com", SeedPassword: "roster-pw-123"}, // not-a-secret: synthetic test fixture
		},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
	}
	src := RenderAppSpecApp(bp) + RenderAppSpecMain(bp)
	var tables []string
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`NewEntityUserStore\(db, "([A-Za-z_]+)"\)`),
		regexp.MustCompile(`NewEntitySessionStore\(db, "([A-Za-z_]+)"\)`),
		regexp.MustCompile(`AuditTable: "([A-Za-z_]+)"`),
	} {
		m := re.FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("emitted app no longer matches %s", re)
		}
		tables = append(tables, m[1])
		if strings.Contains(re.String(), "UserStore") {
			tables = append(tables, m[1]+"_oauth_links")
		}
	}
	for _, table := range tables {
		spec := bp
		spec.Entities = append(spec.Entities, framework.EntityDeclaration{Name: "mine", Table: table, Fields: []framework.FieldDeclaration{{Name: "note", Type: "string"}}})
		assertErrContains(t, appspec.ValidateAppSpec(spec), table, `uses the table "`+table+`"`)
	}
}

func softDeleteOnlyAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Entities: []framework.EntityDeclaration{{
			Name:   "posts",
			Scope:  &fwentity.ScopeDeclaration{SoftDelete: true},
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		}},
	}
}

func TestSoftDeleteAppOmitsDeadConfirmAction(t *testing.T) {
	t.Parallel()
	assertNotContains(t, RenderAppSpecApp(softDeleteOnlyAppSpec()), "ConfirmAction", "delete-")
}

func TestSoftDeleteOnlyAppCompiles(t *testing.T) {
	t.Parallel()
	clitest.VariantBuild(t)
	root := clitest.RepoRootDir(t)
	goVersion, err := clitest.RepoGoVersion(root)
	mustNoErr(t, err, "repoGoVersion")
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+root+"\n")
	mustNoErr(t, clitest.CopyGoSum(root, dir), "copy go.sum")
	bp := softDeleteOnlyAppSpec()
	bp.App.OutputDir = "gen"
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		clitest.WriteFileAll(t, filepath.Join(dir, "gen", file.Name), file.Content)
	}
	cmd := exec.Command("go", "build", "-mod=mod", "./gen/entities", "./gen")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("minimal soft-delete app did not build: %v\n%s", err, output)
	}
}

func TestEntityFormBoolPostsTrue(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{
		Name:   "products",
		Fields: []framework.FieldDeclaration{{Name: "active", Type: "bool", Default: true}, {Name: "archived", Type: "bool", Required: true}},
	}
	expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "products"}, nil, map[string]framework.EntityDeclaration{"products": decl}, "/api")
	for _, tc := range []struct{ name, checked string }{{"active", "true"}, {"archived", "false"}} {
		hidden := `html.Input(html.InputConfig{Type: "hidden", Name: "` + tc.name + `", Value: "false"})`
		box := `ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: "` + tc.name + `", Label: i18nui.FieldLabel(ctx, nil, "products", "` + tc.name + `", `
		h, b := strings.Index(expr, hidden), strings.Index(expr, box)
		if h < 0 || b < 0 || h > b {
			t.Fatalf("%s: want hidden false before checkbox:\n%s", tc.name, expr)
		}
		rest := expr[b:]
		rest = rest[:strings.Index(rest, "})")]
		assertContains(t, rest, `Value: "true"`, "Checked: "+tc.checked)
		assertNotContains(t, rest, "Required")
	}
}

func TestEntityFormStartsAtDefaults(t *testing.T) {
	t.Parallel()
	decls := map[string]framework.EntityDeclaration{
		"categories": {Name: "categories", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		"items": {Name: "items", Fields: []framework.FieldDeclaration{
			{Name: "code", Type: "string", Default: "0x1F"},
			{Name: "qty", Type: "int", Default: 7},
			{Name: "price", Type: "decimal", Default: 12.5},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}, Default: "live"},
			{Name: "category", Type: "relation", To: "categories", Default: "3"},
			{Name: "notes", Type: "text", Default: "hello"},
			{Name: "due", Type: "date", Default: "2026-01-02"},
			{Name: "starts", Type: "timestamp", Default: "2026-01-02T09:30:00Z"},
			{Name: "opens", Type: "timestamp", Default: "2026-01-02T09:30:15Z"},
			{Name: "ends", Type: "timestamp", Default: "2026-01-02T09:30:15.25Z"},
			{Name: "label", Type: "string"},
		}},
	}
	expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "items"}, nil, decls, "/api")
	assertContains(t, expr,
		`ui.Control(ui.ControlConfig{Field: c, Type: "text", Name: "code", Value: "0x1F"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "number", Name: "qty", Value: "7", Step: "1"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "number", Name: "price", Value: "12.5", Step: "0.0001"})`,
		`Required: false, Selected: "live"})`,
		`Required: false, Selected: "3", ExtraAttrs: html.Attrs{"data-rel-entity": "categories"}})`,
		`ui.TextArea(ui.TextAreaConfig{Ctx: ctx, Name: "notes", Label: i18nui.FieldLabel(ctx, nil, "items", "notes", "Notes"), ID: "field-entity_form_home-notes", Required: false, Value: "hello"})`,
		`ui.DateField(ui.DateFieldConfig{Ctx: ctx, Name: "due", Label: i18nui.FieldLabel(ctx, nil, "items", "due", "Due"), ID: "field-entity_form_home-due", Required: false, Value: "2026-01-02"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "datetime-local", Name: "starts", Value: "2026-01-02T09:30"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "datetime-local", Name: "opens", Value: "2026-01-02T09:30:15", Step: "1"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "datetime-local", Name: "ends", Value: "2026-01-02T09:30:15.250", Step: "0.001"})`,
		`ui.Control(ui.ControlConfig{Field: c, Type: "text", Name: "label"})`,
	)
	if n := len(regexp.MustCompile(`Selected: `).FindAllString(expr, -1)); n != 2 {
		t.Errorf("want Selected on enum and relation only, got %d", n)
	}
}

func relationMountOptions(t *testing.T, def, body string) string {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	field := framework.FieldDeclaration{Name: "category", Type: "relation", To: "categories"}
	options := `option("", "Select")`
	if def != "" {
		field.Default = def
		options += `, option(` + strconv.Quote(def) + `, ` + strconv.Quote(def) + `)`
	}
	js := appSpecEntityFormClientJS(appspec.AppSpecBlock{Kind: "entity_form", Entity: "items"}, map[string]framework.EntityDeclaration{
		"categories": {Name: "categories", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		"items":      {Name: "items", Fields: []framework.FieldDeclaration{field}},
	}, "/api", "entity_form_items_0")
	probe := `const option = (value, textContent) => ({ value, textContent });
const sel = { options: [` + options + `], dataset: {}, getAttribute: (name) => (name === "data-rel-entity" ? "categories" : null), appendChild(o) { this.options.push(o); } };
globalThis.window = {};
globalThis.document = { querySelector: () => ({ querySelectorAll: () => [sel] }), createElement: () => option("", "") };
const body = ` + strconv.Quote(body) + `;
globalThis.fetch = async () => new Response(body, { headers: { "Content-Type": "application/json" } });
await ` + strings.TrimSuffix(js, ";") + `;
console.log(JSON.stringify(sel.options.map((o) => [o.value, o.textContent])));
`
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "probe.mjs"), probe)
	cmd := exec.Command(nodePath, "probe.mjs")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	mustNoErr(t, err, "node")
	return strings.TrimSpace(string(output))
}

func TestEntityFormRelationMountKeepsDefaultOption(t *testing.T) {
	t.Parallel()
	if got, want := relationMountOptions(t, "3", `{"data":[{"id":3,"name":"Cat 3"},{"id":4,"name":"Cat 4"}]}`), `[["","Select"],["3","Cat 3"],["4","Cat 4"]]`; got != want {
		t.Errorf("relation options = %s, want %s", got, want)
	}
}

func TestEntityFormRelationKeepsBigIntKey(t *testing.T) {
	t.Parallel()
	if got, want := relationMountOptions(t, "", `{"data":[{"id":9007199254740993,"name":"Big"}]}`), `[["","Select"],["9007199254740993","Big"]]`; got != want {
		t.Errorf("relation options = %s, want %s", got, want)
	}
}

func TestEntityFormDefaultsReadLikeEntityUI(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 1, 2, 9, 30, 0, 0, time.FixedZone("plus2", 2*3600))
	for _, tc := range []struct {
		field framework.FieldDeclaration
		want  string
	}{
		{framework.FieldDeclaration{Type: "string", Default: "0x1F"}, `Value: "0x1F"`},
		{framework.FieldDeclaration{Type: "int", Default: 7}, `Value: "7", Step: "1"`},
		{framework.FieldDeclaration{Type: "decimal", Default: 12.5}, `Value: "12.5", Step: "0.0001"`},
		{framework.FieldDeclaration{Type: "bool", Default: true}, `Checked: true`},
		{framework.FieldDeclaration{Type: "bool", Default: "yes"}, `Checked: true`},
		{framework.FieldDeclaration{Type: "bool", Default: false}, `Checked: false`},
		{framework.FieldDeclaration{Type: "date", Default: day}, `Value: "2026-01-02"`},
		{framework.FieldDeclaration{Type: "date", Default: "2026-01-02T00:00:00Z"}, `Value: "2026-01-02"`},
		{framework.FieldDeclaration{Type: "timestamp", Default: day}, `Value: "2026-01-02T07:30"})`},
		{framework.FieldDeclaration{Type: "timestamp", Default: day.Add(15 * time.Second)}, `Value: "2026-01-02T07:30:15", Step: "1"`},
		{framework.FieldDeclaration{Type: "timestamp", Default: day.Add(15250 * time.Millisecond)}, `Value: "2026-01-02T07:30:15.250", Step: "0.001"`},
		{framework.FieldDeclaration{Type: "json", Default: map[string]any{"a": 1.0, "b": []any{"x"}}}, `Value: "{\"a\":1,\"b\":[\"x\"]}"`},
		{framework.FieldDeclaration{Type: "json", Default: []any{1.0, "x"}}, `Value: "[1,\"x\"]"`},
		{framework.FieldDeclaration{Type: "json", Default: map[string]string{"theme": "light"}}, `Value: "{\"theme\":\"light\"}"`},
		{framework.FieldDeclaration{Type: "json", Default: []string{"light", "dark"}}, `Value: "[\"light\",\"dark\"]"`},
		{framework.FieldDeclaration{Type: "string"}, ``},
		{framework.FieldDeclaration{Type: "image", Default: "uploads/a.png"}, ``},
	} {
		tc.field.Name = "f"
		expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
			appspec.AppSpecBlock{Kind: "entity_form", Entity: "items"}, nil,
			map[string]framework.EntityDeclaration{"items": {Name: "items", Fields: []framework.FieldDeclaration{tc.field}}}, "/api")
		if tc.want == "" {
			assertNotContains(t, expr, "Value: ")
			continue
		}
		assertContains(t, expr, tc.want)
	}
}

func TestEntityFormNumberSteps(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{
		Name: "products",
		Fields: []framework.FieldDeclaration{
			{Name: "stock", Type: "int"}, {Name: "count", Type: "integer"},
			{Name: "price", Type: "decimal", Required: true}, {Name: "weight", Type: "float"},
		},
	}
	expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "products"}, []int{0}, map[string]framework.EntityDeclaration{"products": decl}, "/api")
	for name, step := range map[string]string{"stock": "1", "count": "1", "price": "0.0001", "weight": "any"} {
		re := regexp.MustCompile(`ui\.Control\(ui\.ControlConfig\{Field: c, Type: "number", Name: "` + name + `", Step: "` + regexp.QuoteMeta(step) + `"\}\)`)
		if !re.MatchString(expr) {
			t.Errorf("%s: want number control with step %q:\n%s", name, step, expr)
		}
	}
	if !regexp.MustCompile(`ui\.FormField\(ui\.FormFieldConfig\{Label: i18nui\.FieldLabel\(ctx, nil, "products", "price", "Price"\), For: "field-entity_form_home_0-price", Required: true,`).MatchString(expr) {
		t.Errorf("required decimal lost Required:\n%s", expr)
	}
}

func TestEntityFormPostsToTable(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "posts", Table: "blog_posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "posts"}, nil, map[string]framework.EntityDeclaration{"posts": decl}, "/api")
	assertContains(t, expr, `interactive.Post("/api/blog_posts")`)
}

func TestEntityFormInvalidatesDependentScreens(t *testing.T) {
	t.Parallel()
	files := mustRenderAppSpecFiles(t, freshnessAppSpec(t))
	byName := filesByName(files)
	assertFileContains(t, byName, "screen_notes_crud.go",
		`invalidateScreensOnWrite(fwApp, "/api/memos", "/")`,
		`invalidateScreensOnWrite(fwApp, "/api/memos", "/mirror")`,
	)
	var helpers int
	for _, file := range files {
		helpers += strings.Count(file.Content, "func invalidateScreensOnWrite(")
		if file.Name != "screens_register.go" && strings.Contains(file.Content, "fwApp.Use(func(next http.Handler)") {
			t.Errorf("%s duplicates shared invalidation middleware", file.Name)
		}
	}
	if helpers != 1 {
		t.Errorf("generated app has %d invalidation helpers, want 1", helpers)
	}
	assertFileContains(t, byName, "screens_register.go", `r.URL.Path == api || strings.HasPrefix(r.URL.Path, api+"/")`, `ui.InvalidateScreens(w, paths...)`)
	assertFileContains(t, byName, "screen_note_new.go", `OnSuccess(interactive.ResetForm())`)
	assertFileNotContains(t, byName, "screen_note_new.go", `interactive.Navigate(`, "invalidateScreensOnWrite(")
}

func TestStandaloneScreenInvalidatesEntityViews(t *testing.T) {
	t.Parallel()
	bp := freshnessAppSpec(t)
	screen := appspec.AppSpecScreen{Name: "edit", Route: "/notes/{id}/edit", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "notes", Mode: "edit"}}}
	src := renderAppSpecStandaloneScreenFile(screen, bp, map[string]framework.EntityDeclaration{"notes": bp.Entities[0]}, "/api", 0).Content
	assertContains(t, src, `invalidateScreensOnWrite(fwApp, "/api/memos", "*")`)
}

func TestScreenInvalidationDependencies(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Entities: []framework.EntityDeclaration{{Name: "posts", Table: "blog_posts"}}}
	bp.App.APIPrefix = "/v2"
	for _, kind := range []string{"entity_list", "entity_detail", "entity_form"} {
		screen := appspec.AppSpecScreen{Route: "/posts/{id}", Body: []appspec.AppSpecBlock{{Kind: "section", Children: []appspec.AppSpecBlock{{Kind: kind, Entity: "posts", Mode: "edit"}}}}}
		assertContains(t, appSpecScreenInvalidation(screen, bp), `invalidateScreensOnWrite(fwApp, "/v2/blog_posts", "*")`)
	}
	for _, blocks := range [][]appspec.AppSpecBlock{nil, {{Kind: "entity_form", Entity: "posts"}}, {{Kind: "entity_list", Entity: "missing"}}} {
		if src := appSpecScreenInvalidation(appspec.AppSpecScreen{Route: "/", Body: blocks}, bp); src != "" {
			t.Errorf("screen with no readable dependency emitted invalidation: %s", src)
		}
	}
}

func TestRelationSelectUsesTargetKey(t *testing.T) {
	t.Parallel()
	entities := map[string]framework.EntityDeclaration{
		"currencies": {Name: "currencies", PrimaryKey: []string{"currency_code"}, Fields: []framework.FieldDeclaration{{Name: "currency_code", Type: "string", Required: true}}},
		"vendors":    {Name: "vendors", Table: "shop_vendors", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		"notes":      {Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "text"}}},
		"pairs":      {Name: "pairs", PrimaryKey: []string{"a", "b"}, Fields: []framework.FieldDeclaration{{Name: "a", Type: "string"}, {Name: "b", Type: "string"}}},
		"products": {Name: "products", Fields: []framework.FieldDeclaration{
			{Name: "currency", Type: "relation", To: "currencies"},
			{Name: "vendor", Type: "relation", To: "vendors"},
			{Name: "pair", Type: "relation", To: "pairs"},
			{Name: "ghost", Type: "relation", To: "ghosts"},
			{Name: "note", Type: "string", To: "notes"},
		}},
	}
	js := appSpecEntityFormClientJS(appspec.AppSpecBlock{Kind: "entity_form", Entity: "products"}, entities, "/api", "entity_form_products_0")
	assertContains(t, js,
		`const targets = {"currencies":{"key":"currencyCode","path":"/api/currencies"},"vendors":{"key":"id","path":"/api/shop_vendors"}};`,
		"if (row[t.key] == null) continue;", "Object.hasOwn(targets, rel)", "((window.__gofastr && window.__gofastr.fetch) || fetch)(t.path",
	)
	assertNotContains(t, js, "row.id;", "apiBase + '/' + target")
}

func TestE2ETargetUsesTable(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		Entities: []framework.EntityDeclaration{{Name: "posts", Table: "blog_posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
		Screens:  []appspec.AppSpecScreen{{Name: "posts", Route: "/posts", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "posts", Create: true}}}},
	}
	got, ok := appSpecE2EWritableTarget(bp)
	if !ok || got.apiPath != "/blog_posts" {
		t.Fatalf("e2e target = %+v (ok=%v), want /blog_posts", got, ok)
	}
}

func TestEntityFormUsesWireNames(t *testing.T) {
	t.Parallel()
	var fields []framework.FieldDeclaration
	for _, field := range []struct{ name, kind string }{
		{"street_line_1", "string"}, {"delivery_notes", "text"}, {"address_category", "enum"},
		{"billing_contact", "relation"}, {"is_primary", "bool"}, {"floor_number", "int"},
		{"move_in_date", "date"}, {"last_verified_at", "datetime"}, {"proof_of_address", "file"}, {"contact_email", "email"},
	} {
		fields = append(fields, framework.FieldDeclaration{Name: field.name, Type: field.kind, To: "postal_addresses", Values: []string{"home", "work"}})
	}
	expr := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "addresses"}, []int{0},
		map[string]framework.EntityDeclaration{"addresses": {Name: "addresses", Fields: fields}}, "/api")
	for _, field := range fields {
		wire := appspec.WireKey(field.Name)
		assertContains(t, expr, `Name: "`+wire+`"`, `"field-entity_form_home_0-`+field.Name+`"`, `"addresses", "`+field.Name+`",`)
		assertNotContains(t, expr, `Name: "`+field.Name+`"`)
	}
	assertContains(t, expr, `"data-rel-entity": "postal_addresses"`)
}

func TestCompositeScreensRenderTheirKeys(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	for _, f := range renderSpecYAML(t, clitest.CompositeScreensSpec) {
		if strings.HasSuffix(f.Name, ".go") && !strings.Contains(f.Name, "/") {
			src.WriteString(f.Content)
		}
	}
	assertContains(t, src.String(), compositeScreenWants("enrollments")...)
}

func nodeScreenFiles(t *testing.T) map[string]string {
	t.Helper()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Nodes", Module: "example.com/nodes"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{
			{Kind: "page_header", Props: map[string]any{"title": "Home"}},
			{Type: "section", Children: []appspec.AppSpecBlock{{Type: "p", Text: "Read the child copy"}}},
		}}},
	}
	return filesByName(mustRenderAppSpecFiles(t, bp))
}

func TestNodeScreensUseCoreUIRenderer(t *testing.T) {
	t.Parallel()
	files := nodeScreenFiles(t)
	assertFileContains(t, files, "screen_home.go", `noderender "github.com/DonaldMurillo/gofastr/core-ui/noderender"`)
	assertFileNotContains(t, files, "screen_home.go", "kiln")
	assertFileContains(t, files, "screen_shared.go", "type nodeComponent struct{ node uinode.Node }")
}

func TestNodeTextIsAPhrase(t *testing.T) {
	t.Parallel()
	files := nodeScreenFiles(t)
	assertFileContains(t, files, "screen_home.go", `"Read the child copy")`)
	assertFileNotContains(t, files, "screen_home.go", `"text": "Read the child copy"`)
	worded := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Nodes", Module: "example.com/nodes"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{{Type: "img", Text: "One", Props: map[string]any{
			"label": "Two", "title": "Three", "alt": "Four", "placeholder": "Five", "aria-label": "Six",
		}}}}},
	}
	first := mustRenderAppSpecFiles(t, worded)
	for range 20 {
		if again := mustRenderAppSpecFiles(t, worded); !reflect.DeepEqual(first, again) {
			t.Fatal("one spec rendered two different apps: a node's phrases are numbered in map order")
		}
	}
}

var formEntities = []framework.EntityDeclaration{
	{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
	{Name: "books", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "author_id", Type: "relation", To: "authors"}}},
}

func TestOnlyRelationFormsMountAnAction(t *testing.T) {
	t.Parallel()
	plain := renderScreen(t, "screen_write.go", formEntities, appspec.AppSpecScreen{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "authors"}}})
	assertNotContains(t, plain, "data-action-mount", ") Actions()")
	rel := renderScreen(t, "screen_write.go", formEntities, appspec.AppSpecScreen{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "books"}}})
	assertContains(t, rel, `"data-action-mount": "entity_form_write_0"`)
}

func TestLoginFormLinksForgotPassword(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_signin.go", nil, appspec.AppSpecScreen{Name: "signin", Route: "/signin", Body: []appspec.AppSpecBlock{
		{Kind: "login_form", Props: map[string]any{"forgot_href": "/forgot"}},
	}})
	assertContains(t, src, `ui.Link(ui.LinkConfig{Href: "/forgot", Text: i18nui.AuthForgotPassword.Text(ctx)})`)
}

func TestRecordScreensConfigureTheRecordPage(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Lay", Module: "example.com/lay", APIPrefix: "api"}, Entities: widgetsEntity,
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
			{Name: "widget_edit", Route: "/widgets/{id}/edit", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "widgets", Mode: "edit", Fields: []string{"name"}}}},
		},
	}
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	assertFileContains(t, files, "screen_widgets_crud.go", `appUI.Record("widgets", s.id).Delete().Duplicate().RenderCtx(ctx)`)
	assertFileContains(t, files, "screen_widget_edit.go", `.Omit("kind")`)
}

// TestCompositeKeyScreens generates an app whose record screens show a
// composite-key entity and checks the screens it emits: one path segment
// per key column, the joined key, an escaped base, and an e2e test that
// reads the key columns back. TestUnionApp builds and runs the same shape,
// its bookings entity, through the generated e2e suite and editSaveTest.
func TestCompositeKeyScreens(t *testing.T) {
	if testing.Short() {
		t.Skip("generates an app; skipped under -short")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/roster\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+repoRoot+"\n")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "gofastr.yml"), clitest.CompositeScreensSpec)
	oldWD, err := os.Getwd()
	mustNoErr(t, err)
	defer os.Chdir(oldWD)
	mustNoErr(t, os.Chdir(dir))
	RunGenerateApp([]string{"gofastr.yml"})
	var src strings.Builder
	matches, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, m := range matches {
		b, err := os.ReadFile(m)
		mustNoErr(t, err)
		src.Write(b)
	}
	for _, want := range compositeScreenWants("enrollments") {
		assertContains(t, src.String(), want)
	}
}

// compositeScreenWants is what an app emits for entity, keyed on
// [student_id, course_id], with a list, a record screen and an edit
// screen at /{term}/<entity>/{id}/edit: a route segment per key column,
// the joined key, an escaped base, and an e2e test that reads the key
// columns back.
func compositeScreenWants(entity string) []string {
	return []string{
		`app.NewScreen("/` + entity + `/:student_id/:course_id"`,
		`app.NewScreen("/:term/` + entity + `/:student_id/:course_id/edit"`,
		`s.id = framework.JoinKey([]string{p["student_id"], p["course_id"]})`,
		`s.base = "/" + url.PathEscape(p["term"]) + "/` + entity + `"`,
		`appUI.Record("` + entity + `", s.id).Base(s.base).RenderCtx(ctx)`,
		`appUI.Record("` + entity + `", s.id).Delete().Duplicate().RenderCtx(ctx)`,
		`var e2eKeyCols = []string{"studentId", "courseId"}`,
	}
}

// editSaveTest joins the generated app's own e2e package: it boots the
// app, opens the edit screen of an entity record whose key values need
// escaping and reads where Save goes. The edit route continues past the
// record, so the page's default base (the request path less one segment
// per key column) would send Save to /<entity>/ann%20lee/ann%20lee/c%201.
func editSaveTest(entity string) string {
	return strings.ReplaceAll(editSaveSource, "{entity}", entity)
}

const editSaveSource = `package main

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestEditSavesToRecord(t *testing.T) {
	t.Setenv("ADMIN_SEED_PASSWORD", "roster-pw-123")
	dir := t.TempDir()
	bin := filepath.Join(dir, "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	srv := exec.Command(bin)
	srv.Dir = dir
	srv.Env = append(os.Environ(), "PORT="+e2eAnyPort, "DATABASE_URL=file:"+filepath.Join(dir, "e2e.db"))
	e2eCaptureServerLog(t, srv, dir)
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := e2eWaitReady(t, srv)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	if _, err := client.PostForm(base+"/account/login", url.Values{"email": {"admin@example.com"}, "password": {"roster-pw-123"}}); err != nil {
		t.Fatalf("login: %v", err)
	}
	if code, body := e2eDo(t, client, "POST", base+"/api/{entity}", ` + "`" + `{"student_id": "ann lee", "course_id": "c 1", "grade": "B"}` + "`" + `); code != http.StatusCreated {
		t.Fatalf("create = %d: %s", code, body)
	}
	code, body := e2eDo(t, client, "GET", base+"/fall%3F24/{entity}/ann%20lee/c%201/edit", "")
	if code != http.StatusOK {
		t.Fatalf("edit screen = %d", code)
	}
	if want := ` + "`" + `data-cui-rpc-navigate="/fall%3F24/{entity}/ann%20lee/c%201"` + "`" + `; !strings.Contains(body, want) {
		i := strings.Index(body, "data-cui-rpc-navigate")
		t.Fatalf("Save does not land on the record (%s): %.120s", want, body[max(i, 0):])
	}
}
`

// An entity keyed on one declared column has no "id" in its create
// response: the generated e2e test reads the record's path from the key
// column instead.
// The e2e create sends no relation, so a relation in the declared key
// leaves the record with no id: the entity is no create target, whether
// the relation is required or not.
func TestE2ESkipsRelationKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	mustWriteFile(t, path, clitest.CompositeScreensSpec)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "load")
	decl := bp.Entities[0]
	if appSpecUnfillableRelation(decl) {
		t.Fatal("control: a key of plain columns must stay a create target")
	}
	for i := range decl.Fields {
		decl.Fields[i].Required = false
		if decl.Fields[i].Name == "student_id" {
			decl.Fields[i].Type = "relation"
		}
	}
	if !appSpecUnfillableRelation(decl) {
		t.Error("an optional relation in the key must disqualify the create target")
	}
	// primary_key: [id] with id a relation is the same shape.
	decl.PrimaryKey = []string{"id"}
	decl.Fields = append(decl.Fields, framework.FieldDeclaration{Name: "id", Type: "relation", To: "people"})
	if !appSpecUnfillableRelation(decl) {
		t.Error("an optional relation id key must disqualify the create target")
	}
}

func TestE2EReadsDeclaredKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	mustWriteFile(t, path, strings.Replace(clitest.CompositeScreensSpec, "primary_key: [student_id, course_id]", "primary_key: [student_id]", 1))
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "load")
	if src := renderAppSpecE2ETest(bp); !strings.Contains(src, `var e2eKeyCols = []string{"studentId"}`) {
		t.Errorf("e2e test does not read the student_id key:\n%s", src)
	}
	// The create sends the key column even when it is optional, and the
	// update leaves it alone.
	decl := bp.Entities[0]
	for i := range decl.Fields {
		decl.Fields[i].Required = decl.Fields[i].Name == "grade"
	}
	create, update, _ := appSpecE2ECreateBody(decl)
	if !strings.Contains(create, `"student_id"`) || strings.Contains(update, `"student_id"`) {
		t.Errorf("create %s / update %s: want the key in the create only", create, update)
	}
	// A uuid key the server does not generate is sent too.
	decl.Fields[0].Type = "uuid"
	if create, _, _ := appSpecE2ECreateBody(decl); !strings.Contains(create, `"student_id": "00000000-0000-4000-8000-`) {
		t.Errorf("create %s: want a uuid for the student_id key", create)
	}
	// auto_generate: none is no generation: the create still sends it, and
	// the form and seed rows still fill it.
	decl.Fields[0].AutoGenerate = " None"
	if create, _, _ := appSpecE2ECreateBody(decl); !strings.Contains(create, `"student_id": "00000000-0000-4000-8000-`) {
		t.Errorf("create %s: auto_generate none dropped the student_id key", create)
	}
	if appSpecFormFieldSkipped(decl.Fields[0], nil) {
		t.Error("the form skips a field with auto_generate none")
	}
	rows := appspec.AppSpecGenerateSeedRows(decl, 1, nil)
	if len(rows) != 1 || rows[0]["student_id"] == nil {
		t.Fatalf("seed rows %v: auto_generate none dropped student_id", rows)
	}
	// The app seeds before the e2e test creates: the two keys differ.
	if create, _, _ := appSpecE2ECreateBody(decl); strings.Contains(create, `"`+rows[0]["student_id"].(string)+`"`) {
		t.Errorf("seed key %v collides with the e2e create %s", rows[0]["student_id"], create)
	}
}

func seedKeyString(decl framework.EntityDeclaration, row map[string]any) string {
	parts := make([]string, len(decl.PrimaryKey))
	for i, c := range decl.PrimaryKey {
		parts[i] = fmt.Sprint(row[c])
	}
	return strings.Join(parts, "|")
}

func seedCountRefused(decl framework.EntityDeclaration, count int) bool {
	bp := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: decl.Name, Count: count}}}
	return appspec.ValidateAppSpecSeedStructure(bp, map[string]framework.EntityDeclaration{decl.Name: decl}) != nil
}

func assertDistinctSeedKeys(t *testing.T, decl framework.EntityDeclaration, n int) {
	t.Helper()
	create, _, _ := appSpecE2ECreateBody(decl)
	e2eKey := map[string]any{}
	_ = json.Unmarshal([]byte(create), &e2eKey)
	seen := map[string]bool{seedKeyString(decl, e2eKey): true}
	for _, row := range appspec.AppSpecGenerateSeedRows(decl, n, nil) {
		if k := seedKeyString(decl, row); seen[k] {
			t.Errorf("%s: seed key %s repeats (e2e create %s)", decl.Name, k, create)
		} else {
			seen[k] = true
		}
	}
}

func checkSeedCountEnumAndRelation(t *testing.T, enums, ints framework.EntityDeclaration) {
	t.Helper()
	type F = framework.FieldDeclaration
	if seedCountRefused(enums, 5) || !seedCountRefused(enums, 6) {
		t.Error("slots has 6 key combinations, one kept for e2e: want 5 accepted, 6 refused")
	}
	mixed := enums
	mixed.PrimaryKey = []string{"day", "label"}
	mixed.Fields = append(slices.Clone(enums.Fields), F{Name: "label", Type: "string"})
	if seedCountRefused(mixed, 50) {
		t.Error("string key column refused count 50")
	}
	rel := framework.EntityDeclaration{Name: "members", PrimaryKey: []string{"team", "role"},
		Fields: []F{{Name: "team", Type: "relation", To: "teams"}, {Name: "role", Type: "string"}}}
	if !seedCountRefused(rel, 1) {
		t.Error("count seeding accepted relation key column")
	}
	shared := framework.EntityDeclaration{Name: "profiles", PrimaryKey: []string{"id"}, Fields: []F{{Name: "id", Type: "relation", To: "users"}}}
	sharedSeed := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "profiles", Count: 1}}}
	assertErrContains(t, appspec.ValidateAppSpecSeedStructure(sharedSeed, map[string]framework.EntityDeclaration{"profiles": shared}), "relation key id", "cannot fabricate the required relation")
	if !seedCountRefused(enums, math.MaxInt) {
		t.Error("count MaxInt passed enum key limit")
	}
	dup := framework.EntityDeclaration{Name: "codes", PrimaryKey: []string{"code"}, Fields: []F{{Name: "code", Type: "enum", Values: []string{"A", "B", "B"}}}}
	if seedCountRefused(dup, 1) || !seedCountRefused(dup, 2) {
		t.Error("codes has two distinct values: want 1 accepted, 2 refused")
	}
	bp := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "codes", Count: 2}}}
	assertErrContains(t, appspec.ValidateAppSpecSeedStructure(bp, map[string]framework.EntityDeclaration{"codes": dup}), "codes count 2", "Lower the count to 1")
	abc := dup
	abc.Fields = []F{{Name: "code", Type: "enum", Values: []string{"A", "B", "C"}}}
	for _, c := range []struct {
		decl framework.EntityDeclaration
		row  map[string]any
	}{{abc, map[string]any{"code": "B"}}, {ints, map[string]any{"code": 1001, "title": "x"}}} {
		bp := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: c.decl.Name, Count: 1, Rows: []map[string]any{c.row}}}}
		if appspec.ValidateAppSpecSeedStructure(bp, map[string]framework.EntityDeclaration{c.decl.Name: c.decl}) == nil {
			t.Errorf("%s: generated key repeating explicit row %v passed", c.decl.Name, c.row)
		}
	}
}

func checkSeedCountKeyBounds(t *testing.T, ints framework.EntityDeclaration) {
	t.Helper()
	type F = framework.FieldDeclaration
	lo, hi := 1.0, 100.0
	bounded := ints
	bounded.Fields = []F{{Name: "code", Type: "int", Min: &lo, Max: &hi}, {Name: "title", Type: "string"}}
	if rows := appspec.AppSpecGenerateSeedRows(bounded, 1, nil); rows[0]["code"] != 2 {
		t.Errorf("bounded key seeded %v, want 2", rows[0]["code"])
	}
	if seedCountRefused(bounded, 99) || !seedCountRefused(bounded, 100) {
		t.Error("code in [1, 100] less e2e's 1: want 99 accepted, 100 refused")
	}
	untyped := framework.EntityDeclaration{Name: "tags", PrimaryKey: []string{"code"}, Fields: []F{{Name: "code", Required: true}}}
	if seedCountRefused(untyped, 3) {
		t.Error("count seeding refused untyped key")
	}
	filed := untyped
	filed.Fields = []F{{Name: "code", Type: "file"}}
	if !seedCountRefused(filed, 1) {
		t.Error("count seeding accepted file key")
	}
	served := untyped
	served.Fields = []F{{Name: "code", Type: "uuid", AutoGenerate: "uuid"}, {Name: "title", Type: "string"}}
	if seedCountRefused(served, 3) {
		t.Error("count seeding refused server-generated key")
	}
	ownID := framework.EntityDeclaration{Name: "notes", Fields: []F{{Name: "id", Type: "uuid", Required: true}, {Name: "body", Type: "string"}}}
	if !seedCountRefused(ownID, 1) {
		t.Error("count seeding accepted unfillable declared id")
	}
	bp := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "widgets", Count: 1, Rows: []map[string]any{{"code": "01001", "title": "x"}}}}}
	if appspec.ValidateAppSpecSeedStructure(bp, map[string]framework.EntityDeclaration{"widgets": ints}) == nil {
		t.Error(`generated 1001 repeating explicit "01001" passed`)
	}
	big, huge := 4503599627370497.0, 1e19
	bigMin := ints
	bigMin.Fields = []F{{Name: "code", Type: "int", Min: &big}, {Name: "title", Type: "string"}}
	if rows := appspec.AppSpecGenerateSeedRows(bigMin, 1, nil); strconv.IntSize == 64 && (fmt.Sprint(rows[0]["code"]) != "4503599627370497" || seedCountRefused(bigMin, 1)) {
		t.Errorf("min %v seeded %v", big, rows[0]["code"])
	}
	bigMin.Fields[0].Min = &huge
	if !seedCountRefused(bigMin, 1) {
		t.Error("key min past int64 passed")
	}
	near, top := 9007199254740990.0, 9007199254740992.0
	bigMin.Fields[0].Min, bigMin.Fields[0].Max = &near, &top
	if seedCountRefused(bigMin, 3) || !seedCountRefused(bigMin, 4) {
		t.Error("key in [2^53-2, 2^53]: want 3 accepted, 4 refused")
	}
	million := 1000000.0
	bigMin.Fields[0].Min, bigMin.Fields[0].Max = &million, nil
	bp = appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "widgets", Count: 1, Rows: []map[string]any{{"code": 1000000.0, "title": "x"}}}}}
	if appspec.ValidateAppSpecSeedStructure(bp, map[string]framework.EntityDeclaration{"widgets": bigMin}) == nil {
		t.Error("generated 1000000 repeating explicit 1000000.0 passed")
	}
}

func TestSeedCountKeysDistinct(t *testing.T) {
	type F = framework.FieldDeclaration
	ints := framework.EntityDeclaration{Name: "widgets", PrimaryKey: []string{"code"}, Fields: []F{{Name: "code", Type: "int", Required: true}, {Name: "title", Type: "string"}}}
	enums := framework.EntityDeclaration{Name: "slots", PrimaryKey: []string{"day", "shift"}, Fields: []F{{Name: "day", Type: "enum", Values: []string{"mon", "tue"}}, {Name: "shift", Type: "enum", Values: []string{"am", "pm", "eve"}}}}
	assertDistinctSeedKeys(t, ints, 100)
	assertDistinctSeedKeys(t, enums, 5)
	checkSeedCountEnumAndRelation(t, enums, ints)
	checkSeedCountKeyBounds(t, ints)
}

// An edit screen whose record param opens the route bases at the root,
// or the record page would take /abc as its base and save to /abc/abc.
func TestRecordBaseAtRoot(t *testing.T) {
	t.Parallel()
	edit := []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "posts", Mode: "edit"}}
	for route, want := range map[string]string{
		"/{id}/edit":       `"/"`,
		"/{org}/{id}/edit": `"/" + url.PathEscape(p["org"])`,
		"/posts/{id}":      ``,
	} {
		if got := screenRecordBase(appspec.AppSpec{}, appspec.AppSpecScreen{Route: route, Body: edit}); got != want {
			t.Errorf("%s: base %s, want %s", route, got, want)
		}
	}
}
