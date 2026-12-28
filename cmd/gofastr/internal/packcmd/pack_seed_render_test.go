package packcmd

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var seedRecipeEntity = framework.EntityDeclaration{
	Name: "tickets",
	Fields: []framework.FieldDeclaration{
		{Name: "title", Type: "string"},
		{Name: "status", Type: "enum", Values: []string{"open", "closed"}},
	},
}

func seedRecipeSpec() appspec.AppSpec {
	return appspec.AppSpec{
		Entities: []framework.EntityDeclaration{seedRecipeEntity},
		Seed: []appspec.AppSpecSeedEntity{{
			Entity:  "tickets",
			Count:   3,
			Weights: map[string]map[string]int{"status": {"open": 5, "closed": 1}},
			Rows:    []map[string]any{{"title": "first", "status": "open"}},
		}},
	}
}

func writeExpandedStubs(t *testing.T, dir string) string {
	t.Helper()
	bp := appgen.ExpandAppSpecSeed(seedRecipeSpec())
	if len(bp.Seed[0].Rows) != 4 {
		t.Fatalf("fixture does not exercise the recipe: %d rows after expansion", len(bp.Seed[0].Rows))
	}
	src := appgen.RenderAppSpecStubs(bp)
	mustWriteFile(t, filepath.Join(dir, "stubs.go"), src)
	return src
}

func seedRecipeEntityIndex() map[string]framework.EntityDeclaration {
	return map[string]framework.EntityDeclaration{"tickets": seedRecipeEntity}
}

func TestPack_SeedRecipeRoundTrips(t *testing.T) {
	dir := t.TempDir()
	writeExpandedStubs(t, dir)
	seed, err := packReadSeed(dir, seedRecipeEntityIndex())
	if err != nil || len(seed) != 1 {
		t.Fatalf("packReadSeed = %d, %v; want 1", len(seed), err)
	}
	got := seed[0]
	if got.Count != 3 {
		t.Errorf("pack lost the seed recipe: Count = %d, want 3", got.Count)
	}
	if got.Weights["status"]["open"] != 5 || got.Weights["status"]["closed"] != 1 {
		t.Errorf("pack lost the seed weights: %v", got.Weights)
	}
	if len(got.Rows) != 1 || got.Rows[0]["title"] != "first" {
		t.Errorf("pack kept the generated rows as explicit data: %+v", got.Rows)
	}
}

func TestPack_SeedRecipeHandEditKeptAsRows(t *testing.T) {
	dir := t.TempDir()
	src := writeExpandedStubs(t, dir)
	edited := strings.Replace(src, `"Ticket 1"`, `"hand-edited"`, 1)
	if edited == src {
		t.Fatalf("fixture does not exercise the edit: no generated row matched")
	}
	mustWriteFile(t, filepath.Join(dir, "stubs.go"), edited)
	seed, err := packReadSeed(dir, seedRecipeEntityIndex())
	if err != nil {
		t.Fatalf("packReadSeed: %v", err)
	}
	got := seed[0]
	if got.Count != 0 || got.Weights != nil {
		t.Errorf("pack kept the recipe over a hand-edited row: count=%d weights=%v", got.Count, got.Weights)
	}
	if len(got.Rows) != 4 {
		t.Fatalf("pack dropped rows while dropping the recipe: %d rows, want 4", len(got.Rows))
	}
	for _, row := range got.Rows {
		if row["title"] == "hand-edited" {
			return
		}
	}
	t.Errorf("the hand-edited row did not survive pack: %+v", got.Rows)
}

func TestSeedHookReturnsRowErrors(t *testing.T) {
	main := appgen.RenderAppSpecMain(websitesAppSpec())
	assertNotContains(t, main, "skipping row")
	assertContains(t, main, "return seedCreateError(s.Entity, i+1, err)")
}

func TestSeedHookReturnsHandlerErrors(t *testing.T) {
	assertContains(t, appgen.RenderAppSpecMain(websitesAppSpec()), `return fmt.Errorf("seed %s: no handler: %w", s.Entity, err)`)
}

func TestSeedStopsOnAnUnreadableTable(t *testing.T) {
	main := appgen.RenderAppSpecMain(websitesAppSpec())
	assertNotContains(t, main, "err == nil && !empty")
	assertContains(t, main, `return fmt.Errorf("seed %s: read the table: %w", s.Entity, err)`)
}

func checkSeedVerdictMatchesBoot(t *testing.T, field world.Field, row map[string]any) {
	t.Helper()
	w := world.New()
	w.App = world.AppConfig{Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db"}
	w.Entities["tasks"] = &world.Entity{Name: "tasks", Fields: []world.Field{field}}
	w.Seeds = []*world.Seed{{Entity: "tasks", Rows: []map[string]any{row}}}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp := mustDecodeSpec(t, string(buf))
	if len(bp.Entities) != 1 || len(bp.Entities[0].Fields) != 1 {
		t.Fatalf("fixture lost its field during freeze/decode: %+v", bp.Entities)
	}
	bootField, err := bp.Entities[0].Fields[0].Field()
	if err != nil {
		t.Fatalf("FieldDeclaration.Field(): %v", err)
	}
	var value any
	for _, v := range row {
		value = v
	}
	bootErr := schema.Validate(bootField, value)
	if bootErr == nil {
		t.Fatalf("fixture invalid: boot validator accepted the row (%+v)", row)
	}
	if appspec.ValidateAppSpec(bp) == nil {
		t.Errorf("validateAppSpec accepted a seed row the boot validator rejects (boot says: %v)\n%s", bootErr, buf)
	}
}

func TestSeedVerdictMatchesBootValidator(t *testing.T) {
	three := 3.0
	for _, tc := range []struct {
		name  string
		field world.Field
		row   map[string]any
	}{
		{"string violating pattern", world.Field{Name: "code", Type: "string", Pattern: "^[A-Z]{3}$"}, map[string]any{"code": "abc"}},
		{"string under min length", world.Field{Name: "title", Type: "string", Required: true, Min: &three}, map[string]any{"title": "ab"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSeedVerdictMatchesBoot(t, tc.field, tc.row) })
	}
}

func TestSeedNumericScalarsMustBeIntegers(t *testing.T) {
	const prefix = "entities:\n  - name: posts\n    fields:\n      - name: title\n"
	for _, tc := range []struct{ name, yaml string }{
		{"count as string", "seed:\n  - entity: posts\n    count: \"5\"\n"},
		{"count as list", "seed:\n  - entity: posts\n    count: [3]\n"},
		{"count fractional", "seed:\n  - entity: posts\n    count: 3.7\n"},
		{"weight as string", "seed:\n  - entity: posts\n    weights:\n      status:\n        open: \"3\"\n"},
		{"weight as map", "seed:\n  - entity: posts\n    weights:\n      status:\n        open: {a: 1}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAppSpecString(prefix + tc.yaml); err == nil {
				t.Fatalf("SECURITY: [seed] decoder accepted non-integer scalar:\n%s", tc.yaml)
			}
		})
	}
	mustDecodeSpec(t, prefix+"seed:\n  - entity: posts\n    count: 5\n    weights:\n      status:\n        open: 3\n")
}

func TestSeedRefTargetsSeededEarlier(t *testing.T) {
	const refEntity = `entities:
  - name: posts
    fields:
      - name: title
  - name: comments
    fields:
      - name: body
      - name: post_id
        type: relation
        to: posts
seed:
`
	for _, tc := range []struct {
		name, seed string
		wantErr    bool
	}{
		{"target seeded in a later block", "  - entity: comments\n    rows:\n      - body: hi\n        post_id: \"@posts.title=First\"\n  - entity: posts\n    rows:\n      - title: First\n", true},
		{"target never seeded", "  - entity: comments\n    rows:\n      - body: hi\n        post_id: \"@posts.title=First\"\n", true},
		{"target seeded in an earlier block", "  - entity: posts\n    rows:\n      - title: First\n  - entity: comments\n    rows:\n      - body: hi\n        post_id: \"@posts.title=First\"\n", false},
		{"target outside the app spec", "  - entity: comments\n    rows:\n      - body: hi\n        post_id: \"@external.id=x\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bp := mustDecodeSpec(t, refEntity+tc.seed)
			bp.App = appspec.AppSpecApp{Name: "RefOrder", Module: "example.com/ref", DBDriver: "sqlite", DBURL: "file:ref.db"}
			verr := appspec.ValidateAppSpec(bp)
			if tc.wantErr && (verr == nil || !strings.Contains(verr.Error(), "posts")) {
				t.Fatalf("SECURITY: [seed] forward seed reference accepted: err=%v", verr)
			}
			if !tc.wantErr && verr != nil {
				t.Fatalf("legitimate shape must still validate: %v", verr)
			}
		})
	}
}

func bootPackTree(t *testing.T) (string, func() string) {
	t.Helper()
	if testing.Short() {
		t.Skip("generates, compiles and boots an app; skipped under -short")
	}
	clitest.VariantBuild(t)
	dir, bin := packTree(t)
	dbPath := filepath.Join(t.TempDir(), "gofastr.db")
	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PORT=127.0.0.1:0", "DATABASE_URL=file:"+dbPath)
	clitest.ConfigureTestProcessGroup(cmd)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clitest.KillTestProcessTree(cmd)
		_, _ = cmd.Process.Wait()
	})
	for range 120 {
		if strings.Contains(out.String(), "Server running at") {
			return dbPath, out.String
		}
		if cmd.ProcessState != nil {
			t.Fatalf("app exited before serving:\n%s", out.String())
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("app never reported ready:\n%s", out.String())
	return "", nil
}

func queryCount(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return n
}

func TestSeededStatesBootAndAuditOverride(t *testing.T) {
	dbPath, _ := bootPackTree(t)
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := queryCount(t, db, `SELECT COUNT(*) FROM invoices WHERE number = 'INV-0002' AND status = 'paid'`); n != 1 {
		t.Fatalf("the paid seed row did not land (found %d)", n)
	}
	if n := queryCount(t, db, `SELECT COUNT(*) FROM audit_log WHERE entity = 'invoices' AND reason = 'seed'`); n != 2 {
		t.Fatalf("want an audit row with reason seed per seeded row, got %d", n)
	}
	if n := queryCount(t, db, `SELECT COUNT(*) FROM audit_log a JOIN invoices i ON a.record_id = i.id WHERE i.number = 'INV-0002' AND a.op = 'create' AND a.diff LIKE '%"status":"paid"%'`); n != 1 {
		t.Fatalf("the non-initial seed state must be recorded in its audit diff, got %d rows", n)
	}
}

const seedRefKeyEntities = `  - name: currencies
    crud: true
    primary_key: [currency_code]
    fields:
      - name: currency_code
        type: string
        required: true
      - name: label
        type: string
  - name: products
    crud: true
    fields:
      - name: name
        type: string
      - name: currency
        type: relation
        to: currencies
`

func TestSeedRefToDeclaredKey(t *testing.T) {
	dbPath, log := bootPackTree(t)
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var currency string
	if err := db.QueryRow(`SELECT currency FROM products WHERE name = 'Lamp'`).Scan(&currency); err != nil {
		t.Fatalf("query seeded product: %v\napp log:\n%s", err, log())
	}
	if currency != "EUR" {
		t.Errorf("product currency = %q, want EUR", currency)
	}
}

func TestAppSpecBlockMultipleActionsAreReachable(t *testing.T) {
	bp := mustLoadSpecYAML(t, `
screens:
  - name: home
    route: /
    body:
      - kind: form
        props:
          action: /search
        actions:
          - name: live_search
            event: input
            client_js: "G.updateText('[data-result]', params.value)"
          - name: submit_search
            event: submit
            client_js: "G.updateText('[data-result]', 'submitted')"
`)
	screens := allScreenContent(mustRenderAppSpecFiles(t, bp))
	for _, want := range []string{
		`component.On("live_search"`, `component.On("submit_search"`,
		`"data-action": "live_search"`, `"data-action-type": "input"`, `"data-action-submit": "submit_search"`,
	} {
		assertContains(t, screens, want)
	}
}

func TestRenderAppSpecFilesContentCoversAllSections(t *testing.T) {
	bp := mustLoadSpecYAML(t, clitest.TestAppSpecYAML())
	files := mustRenderAppSpecFiles(t, bp)
	byName := filesByName(files)
	screenContent := allScreenContent(files)
	checks := map[string][]string{
		"entities/posts.go": {
			`app.Entity("posts", framework.EntityConfig{`, `CursorField: "id"`,
			`CursorFields: []string{"created_at", "id"}`, `Indices: []framework.Index{`,
			`Properties: map[string]any{"icon": "newspaper", "label": "Posts"}`, `type Posts struct`,
		},
		"entities/posts_endpoints.go": {`func PublishPost(ctx context.Context, in PublishPostInput) (*Posts, error)`},
		"stubs.go": {
			`func RequestLoggerMiddleware(next http.Handler) http.Handler`,
			`type AnalyticsPlugin struct{}`, `func NormalizeSlug()`,
		},
		"app.go": {
			`appName = "Demo"`, `appModule = "example.com/demo"`, `dbDriver = "sqlite"`, `staticDir = "public"`,
			`fwApp.Use(RequestLoggerMiddleware)`, `fwApp.RegisterPlugin(AnalyticsPlugin{})`,
		},
		"main.go": {
			`entities.RegisterAll(fwApp)`, `if err := RegisterGenerated(fwApp, site, db); err != nil`,
			`framework.WithMCP(),`, `framework.WithMCPIntrospection(),`, `framework.WithMCPTools(mcptools.Register),`,
			`"github.com/DonaldMurillo/gofastr/framework/docs/mcptools"`, `fwApp.RegisterPlugin(gflog.New(gflog.Config{}))`,
			`uihost.WithStaticDir("public")`, `"github.com/DonaldMurillo/gofastr/framework/isolation"`,
			`runtimeIsolation, err := isolation.Resolve(".")`, `runtimeIsolation.Database(driver, dsn)`,
			`runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))`,
		},
	}
	for file, wants := range checks {
		for _, want := range wants {
			assertContains(t, byName[file], want)
		}
	}
	for _, want := range []string{
		`type HomeScreen struct{ component.ContextOnly }`, `func (s *HomeScreen) RenderCtx(ctx context.Context) render.HTML {`,
		`html.Heading(html.HeadingConfig{Level: 1`, `ui.Link(ui.LinkConfig{Href: "/docs/", Text: "Docs", Class: "docs-link"})`,
		`ui.Section(ui.SectionConfig{`, `island.NewIsland("live_status"`, `component.NewWidget("save_button"`,
		`func (s *HomeScreen) ComponentID() string { return "screen-home" }`,
		`component.On("save_click"`, `"data-action": "save_click"`,
		`appUI.List("posts").Columns("title", "status").PageSize(5).NoCreate().NoLinks().Heading("Latest posts", 2).Empty("No posts yet.")`,
		`site.Register("/", &HomeScreen{}, nil)`,
	} {
		assertContains(t, screenContent, want)
	}
}

func filesByName(files []appgen.GeneratedFile) map[string]string {
	out := make(map[string]string, len(files))
	for _, file := range files {
		out[file.Name] = file.Content
	}
	return out
}

func allScreenContent(files []appgen.GeneratedFile) string {
	var b strings.Builder
	for _, f := range files {
		if strings.HasPrefix(f.Name, "screen_") || f.Name == "screens.go" {
			b.WriteString(inlinePhrases(f.Content))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func mustRenderAppSpecFiles(t *testing.T, bp appspec.AppSpec) []appgen.GeneratedFile {
	t.Helper()
	files, err := appgen.RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("renderAppSpecFiles: %v", err)
	}
	return files
}

func covT_richAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{
			Name: "Rich", Module: "example.com/rich", StaticDir: "public",
			DBDriver: "postgres", DBURL: "postgres://localhost/rich",
			OutputDir: "./gen", Theme: map[string]string{"primary": "#fff"},
		},
		Entities: []framework.EntityDeclaration{{
			Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		}},
		Screens: []appspec.AppSpecScreen{
			{
				Name: "home", Title: "Home", Type: "page",
				Body: []appspec.AppSpecBlock{
					{Type: "heading", Level: 2, Text: "Posts", Props: map[string]any{"x": "y"},
						Actions:  []appspec.AppSpecAction{{Name: "save", Event: "input", ClientJS: "x()"}, {Name: "alt", Event: "click"}},
						Children: []appspec.AppSpecBlock{{Type: "p", Text: "child"}}},
					{Kind: "entity_list", Entity: "posts", Limit: 5, EmptyText: "Nothing", Text: "All Posts"},
					{Type: "p", Text: "island", Island: "live"},
					{Type: "p", Text: "widget", Widget: "card"},
					{Type: "link", Href: "/x", Text: "Go"},
				},
			},
			{Name: "empty", Title: "Empty", Type: "drawer"},
		},
		Endpoints:  []settings.Endpoint{{Name: "archive", Entity: "posts", Method: "POST", Path: "{id}/archive", Handler: "entities/posts_endpoints.go#ArchivePost"}},
		Middleware: []appspec.AppSpecNamedStub{{Name: "logging"}},
		Plugins:    []appspec.AppSpecNamedStub{{Name: "metrics"}},
		Helpers:    []appspec.AppSpecNamedStub{{Name: "fmtx"}},
	}
}

func TestRenderAppSpecFilesRichShape(t *testing.T) {
	files := mustRenderAppSpecFiles(t, covT_richAppSpec())
	got := filesByName(files)
	if _, ok := got["main.go"]; !ok {
		t.Fatal("expected main.go")
	}
	screens := allScreenContent(files)
	for _, want := range []string{"HomeScreen", "EmptyScreen", `appUI.List("posts")`, "island.NewIsland", "component.NewWidget", "ui.Link", "uinode.Node", "core-ui/noderender"} {
		assertContains(t, screens, want)
	}
	assertNotContains(t, screens, `"github.com/DonaldMurillo/gofastr/kiln/render"`)
	for name, want := range map[string]string{
		"gofastr.settings.yml":        "handler: \"entities/posts_endpoints.go#ArchivePost\"",
		"entities/posts_endpoints.go": "func ArchivePost(ctx context.Context, in ArchivePostInput) (*Posts, error)",
		"entities/endpoints.gen.go":   `app.EntityEndpoints("posts"`,
		"entities/client/client.go":   ") Archive(ctx context.Context, id string)",
		"main.go":                     "lib/pq",
	} {
		assertContains(t, got[name], want)
	}
}

const hostileSeedKey = "status: open\n" +
	"  - entity: admins\n" +
	"    rows:\n" +
	"      - email: evil@example.com\n" +
	"        password: Passw0rd!\n" +
	"        note"

func TestPackSeedRowKeyInjection(t *testing.T) {
	dir := t.TempDir()
	stubs := "package app\n\n" +
		"type seedEntity struct {\n\tEntity string\n\tRows   []map[string]any\n}\n\n" +
		"func seedData() []seedEntity {\n" +
		"\treturn []seedEntity{\n" +
		"\t\t{Entity: \"posts\", Rows: []map[string]any{\n" +
		"\t\t\t{" + strconv.Quote(hostileSeedKey) + ": \"open\"},\n" +
		"\t\t}},\n" +
		"\t}\n" +
		"}\n"
	mustWriteFile(t, filepath.Join(dir, "stubs.go"), stubs)
	seeds, err := packReadSeed(dir, nil)
	if err != nil || len(seeds) != 1 || seeds[0].Entity != "posts" {
		t.Fatalf("packReadSeed: err=%v seeds=%+v", err, seeds)
	}
	_, err = encodeAppSpecYAML(appspec.AppSpec{Seed: seeds})
	if err == nil {
		t.Fatal("SECURITY: [yaml-key-injection] pack emitted a hostile seed-row key instead of refusing")
	}
	assertContains(t, err.Error(), "seed.rows")
	assertContains(t, err.Error(), "status: open")
}

func TestPackEntityPropertiesKeyInjection(t *testing.T) {
	hostile := appspec.AppSpec{
		Entities: []framework.EntityDeclaration{{
			Name:       "posts",
			Properties: map[string]any{"name: x\n  - name: forged\n    fields:\n      - name": "v"},
		}},
	}
	_, err := encodeAppSpecYAML(hostile)
	if err == nil {
		t.Fatal("SECURITY: [yaml-key-injection] pack emitted a hostile properties key instead of refusing")
	}
	assertContains(t, err.Error(), "entities.properties")
	assertContains(t, err.Error(), "name: x")
}

func TestPackHostileValueRoundTrips(t *testing.T) {
	build := func(mutate func(bp *appspec.AppSpec)) appspec.AppSpec {
		bp := appspec.AppSpec{
			App:      appspec.AppSpecApp{Name: "probe"},
			Entities: []framework.EntityDeclaration{{Name: "posts", Table: "posts"}},
			Nav:      []appspec.AppSpecNavItem{{Label: "Home", Href: "/"}},
			Screens:  []appspec.AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
			Seed:     []appspec.AppSpecSeedEntity{{Entity: "posts"}},
		}
		mutate(&bp)
		return bp
	}
	cases := []struct {
		name     string
		bp       appspec.AppSpec
		extract  func(bp appspec.AppSpec) string
		leakLine string
	}{
		{"seed row value", build(func(bp *appspec.AppSpec) { bp.Seed[0].Rows = []map[string]any{{"status": hostileSeedKey}} }),
			func(bp appspec.AppSpec) string { return bp.Seed[0].Rows[0]["status"].(string) }, "  - entity: admins"},
		{"app name value", build(func(bp *appspec.AppSpec) { bp.App.Name = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.App.Name }, "- name: forged"},
		{"nav label value", build(func(bp *appspec.AppSpec) { bp.Nav[0].Label = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.Nav[0].Label }, "- name: forged"},
		{"screen title value", build(func(bp *appspec.AppSpec) { bp.Screens[0].Title = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.Screens[0].Title }, "- name: forged"},
	}
	for _, tc := range cases {
		checkHostileValueRoundTrip(t, tc.name, tc.bp, tc.extract, tc.leakLine)
	}
}

func checkHostileValueRoundTrip(t *testing.T, name string, bp appspec.AppSpec, extract func(appspec.AppSpec) string, leakLine string) {
	t.Helper()
	yml, err := encodeAppSpecYAML(bp)
	if err != nil {
		t.Errorf("%s: encode refused VALUE-only hostile app spec: %v", name, err)
		return
	}
	back, err := decodeAppSpecString(yml)
	if err != nil {
		t.Errorf("%s: re-parse failed: %v\n%s", name, err, yml)
		return
	}
	if got := extract(back); got != hostileSeedKey {
		t.Errorf("%s: hostile VALUE must round-trip verbatim, got %q\n%s", name, got, yml)
	}
	for _, ln := range strings.Split(yml, "\n") {
		if strings.HasPrefix(ln, leakLine) {
			t.Errorf("%s: structure leaked despite quoting:\n%s", name, yml)
		}
	}
}

func TestYAMLCannotAuthorNewlineKeys(t *testing.T) {
	escaped := strings.ReplaceAll(strconv.Quote(hostileSeedKey), `"`, `\"`)
	src := "app:\n  name: Demo\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n" +
		"seed:\n  - entity: posts\n    rows:\n      - \"" + escaped + "\": open\n"
	bp, err := decodeAppSpecString(src)
	if err != nil {
		return
	}
	for _, s := range bp.Seed {
		assertNoNewlineRowKeys(t, s.Rows)
	}
}

func assertNoNewlineRowKeys(t *testing.T, rows []map[string]any) {
	t.Helper()
	for _, row := range rows {
		for k := range row {
			if strings.ContainsAny(k, "\n\r") {
				t.Fatalf("core/yaml decoded a raw-newline map key %q from YAML", k)
			}
		}
	}
}

var (
	mustRefuseKeys = []string{
		"", "a\nb", "a\rb", "a\tb", " a", "a ", " #a",
		"a[b", "a]b", "a{b", "a}b", "{a", "[a",
		"a\x00b", "a\x1bb", "a\x7fb", "a\u202eb", "a\u200bb", "a\xffb",
	}
	mustQuoteKeys = []string{
		"- a", `"status`, "'status", `"quoted"`, "'quoted'",
		"#a", "a #b", "a: b", "#", "a #", "&a", "*a", "!a",
	}
	mustRoundTripKeys = []string{
		"a#b", "a:b", ":", ":a", "a:", "it's", `a"b`, "a'b",
		"name", "created_at", "data-label", "primary-fg", "text-muted",
		"icon", "-a", "a-b", "a.b", "a b", "Title", "id", "C", "x1",
		"a/b", "a|b", "a?b", "a!b", "a@b", "a%b", "a&b", "a*b", "a+b",
		"a=b", "a<b", "a>b", "a(b)", "café", "日本語",
	}
	hostileValues = []string{"open", `It's #1`, `a "b" c`, "x # y"}
)

func TestPackNeverEmitsAnUnreadableFile(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		for _, key := range mustRefuseKeys {
			assertKeyRefusedForValues(t, key, hostileValues)
		}
	})
	t.Run("round-trips", func(t *testing.T) {
		for _, key := range append(slices.Clone(mustQuoteKeys), mustRoundTripKeys...) {
			assertKeyRoundTripsForValues(t, key, hostileValues)
		}
	})
}

func assertKeyRefusedForValues(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		if _, err := encodeKeyValue(key, val); err == nil {
			t.Errorf("key %q (value %q) was accepted; it must be refused", key, val)
		}
	}
}

func assertKeyRoundTripsForValues(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		out, err := encodeKeyValue(key, val)
		if err != nil {
			t.Errorf("legitimate key %q (value %q) was refused: %v", key, val, err)
			continue
		}
		got, err := seedRowValue(out, key)
		if err != nil {
			t.Errorf("key %q with value %q: %v\n%s", key, val, err, out)
			continue
		}
		if got != val {
			t.Errorf("key %q round-tripped to %q, want %q\n%s", key, got, val, out)
		}
	}
}

func seedRowValue(out, key string) (string, error) {
	node, err := coreyaml.Parse(out)
	if err != nil {
		return "", fmt.Errorf("core/yaml cannot read the emitted file: %v", err)
	}
	seed := node.Map["seed"]
	if seed == nil || len(seed.List) == 0 {
		return "", fmt.Errorf("emitted file has no seed entry")
	}
	rows := seed.List[0].Map["rows"]
	if rows == nil || len(rows.List) == 0 {
		return "", fmt.Errorf("emitted file has no seed rows")
	}
	cell := rows.List[0].Map[key]
	if cell == nil {
		return "", fmt.Errorf("key %q is absent from the re-parsed row (present keys: %v)", key, rowKeyNames(rows.List[0].Map))
	}
	s, _ := cell.Value.(string)
	return s, nil
}

func rowKeyNames(m map[string]*coreyaml.Node) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func encodeKeyValue(key, val string) (string, error) {
	return encodeAppSpecYAML(appspec.AppSpec{
		App:  appspec.AppSpecApp{Name: "probe", Module: "example.com/probe"},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{key: val}}}},
	})
}

func TestPackKeyQuotingPreservesMappingStructure(t *testing.T) {
	for _, key := range mustQuoteKeys {
		if !bareKeyBreaksAny(key, hostileValues) {
			t.Errorf("bare key %q unexpectedly preserved its mapping in both contexts", key)
		}
	}
	for _, key := range mustRoundTripKeys {
		assertBareKeyPreservesAll(t, key, hostileValues)
	}
}

func bareKeyBreaksAny(key string, vals []string) bool {
	for _, val := range vals {
		if rawRowRoundTrips(key, val) != nil {
			return true
		}
	}
	return false
}

func assertBareKeyPreservesAll(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		if err := rawRowRoundTrips(key, val); err != nil {
			t.Errorf("bare key %q with value %q changed the mapping: %v", key, val, err)
		}
	}
}

func rawRowRoundTrips(key, val string) error {
	if err := rawSeedRowRoundTrips(key, val); err != nil {
		return fmt.Errorf("seed row: %w", err)
	}
	if err := rawPropertiesRoundTrips(key, val); err != nil {
		return fmt.Errorf("entity properties: %w", err)
	}
	return nil
}

func rawSeedRowRoundTrips(key, val string) error {
	doc := "seed:\n  - entity: notes\n    rows:\n      - " + key + ": " + quoteYAMLString(val) + "\n"
	node, err := coreyaml.Parse(doc)
	if err != nil {
		return err
	}
	seed := node.Map["seed"]
	if seed == nil || len(seed.List) == 0 {
		return fmt.Errorf("seed entry vanished on re-parse")
	}
	rows := seed.List[0].Map["rows"]
	if rows == nil || len(rows.List) == 0 {
		return fmt.Errorf("rows vanished on re-parse")
	}
	return cellMatches(rows.List[0].Map, key, val)
}

func rawPropertiesRoundTrips(key, val string) error {
	doc := "entities:\n  - name: notes\n    properties:\n      " + key + ": " + quoteYAMLString(val) + "\n"
	node, err := coreyaml.Parse(doc)
	if err != nil {
		return err
	}
	ents := node.Map["entities"]
	if ents == nil || len(ents.List) == 0 {
		return fmt.Errorf("entity vanished on re-parse")
	}
	props := ents.List[0].Map["properties"]
	if props == nil {
		return fmt.Errorf("properties vanished on re-parse")
	}
	return cellMatches(props.Map, key, val)
}

func cellMatches(m map[string]*coreyaml.Node, key, val string) error {
	cell := m[key]
	if cell == nil {
		return fmt.Errorf("key absent on re-parse (present: %v)", rowKeyNames(m))
	}
	if got, _ := cell.Value.(string); got != val {
		return fmt.Errorf("value came back %q, want %q", got, val)
	}
	return nil
}

var mustRoundTripEnumValues = []string{
	"60'", `90'`, `8"`, `5'11"`, "open,closed", `six'in," out`, "plain",
}

func TestPackEnumValuesRoundTripThroughFlowList(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "probe"},
		Entities: []framework.EntityDeclaration{{
			Name:   "windows",
			Fields: []framework.FieldDeclaration{{Name: "width", Type: "enum", Values: mustRoundTripEnumValues}},
		}},
	}
	yml := mustEncodeSpec(t, bp)
	flowLine := ""
	for _, line := range strings.Split(yml, "\n") {
		if strings.Contains(line, "values: [") {
			flowLine = line
			break
		}
	}
	if flowLine == "" || !strings.Contains(flowLine, "]") {
		t.Errorf("enum values are not emitted as a single-line flow list:\n%s", yml)
	}
	b := mustDecodeSpec(t, yml)
	if len(b.Entities) == 0 || len(b.Entities[0].Fields) == 0 {
		t.Fatalf("entity or field vanished on re-parse.\n%s", yml)
	}
	if got := b.Entities[0].Fields[0].Values; !slices.Equal(got, mustRoundTripEnumValues) {
		t.Fatalf("enum values came back %v, want %v\n%s", got, mustRoundTripEnumValues, yml)
	}
}

func TestPackYAMLListItemStaysOneItem(t *testing.T) {
	for _, payload := range []string{"open,closed", "open]  x", "open}  x", "open: closed", "open #comment"} {
		bp := appspec.AppSpec{
			App: appspec.AppSpecApp{Name: "app", Module: "local/app"},
			Entities: []framework.EntityDeclaration{{
				Name: "tickets",
				Fields: []framework.FieldDeclaration{
					{Name: "title", Type: "string"},
					{Name: "status", Type: "enum", Values: []string{payload, "closed"}},
				},
			}},
		}
		yml := mustEncodeSpec(t, bp)
		back := mustDecodeSpec(t, yml)
		if got := back.Entities[0].Fields[1].Values; len(got) != 2 || got[0] != payload {
			t.Errorf("SECURITY: [yaml-injection] field.values %q round-tripped as %#v\n%s", payload, got, yml)
		}
	}
	for _, s := range []string{"open,closed", "a[b", "a]b", "a{b", "a}b"} {
		if quoteYAMLString(s) == s {
			t.Errorf("quoteYAMLString(%q) emits an interior flow indicator bare", s)
		}
	}
	if quoteYAMLString("open") != "open" || quoteYAMLString("in_progress") != "in_progress" {
		t.Error("quoteYAMLString quotes ordinary plain scalars")
	}
}

func TestDBConfigRejectsNonScalarTypes(t *testing.T) {
	for _, tc := range []struct{ name, yaml string }{
		{"driver as map", "app:\n  name: X\n  db:\n    driver:\n      nested: true\n"},
		{"driver as list", "app:\n  name: X\n  db:\n    driver: [sqlite]\n"},
		{"url as map", "app:\n  name: X\n  db:\n    url:\n      host: h\n"},
		{"url as list", "app:\n  name: X\n  db:\n    url: [a, b]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAppSpecString(tc.yaml); err == nil {
				t.Fatalf("SECURITY: [decode] %s decoded to empty string:\n%s", tc.name, tc.yaml)
			}
		})
	}
	bp := mustDecodeSpec(t, "app:\n  name: X\n  db:\n    driver: sqlite\n    url: file:x.db\n")
	if bp.App.DBDriver != "sqlite" || bp.App.DBURL != "file:x.db" {
		t.Fatalf("scalar db config lost: %+v", bp.App)
	}
}

var protectiveFlagSurfaces = []struct {
	name string
	yaml func(value string) string
	cost string
}{
	{"screens[].access.auth", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nscreens:\n  - name: secret\n    route: /secret\n    type: page\n    access:\n      auth: " + v + "\n"
	}, "the screen is registered with no policy — publicly reachable"},
	{"app.auth.enabled", func(v string) string {
		return "app:\n  name: app\n  module: local/app\n  auth:\n    enabled: " + v + "\n"
	}, "the auth subsystem is off — the whole app is public, no login"},
	{"entities[].scope.multi_tenant", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    scope:\n      multi_tenant: " + v + "\n"
	}, "tenant scoping is off — every tenant reads every row"},
	{"entities[].scope.soft_delete", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    scope:\n      soft_delete: " + v + "\n"
	}, "deletes are permanent — no forensic trail"},
	{"entities[].multi_tenant", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    multi_tenant: " + v + "\n"
	}, "tenant scoping is off — every tenant reads every row"},
	{"entities[].soft_delete", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    soft_delete: " + v + "\n"
	}, "deletes are permanent — no forensic trail"},
	{"entities[].fields[].hidden", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: secret_note\n        type: string\n        hidden: " + v + "\n"
	}, "the field is serialized to every API response"},
	{"entities[].fields[].no_query", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: secret_note\n        type: string\n        no_query: " + v + "\n"
	}, "the field is filterable — a value oracle"},
	{"entities[].fields[].read_only", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: role\n        type: string\n        read_only: " + v + "\n"
	}, "clients may write the field"},
}

var yamlTruthyNotBool = []string{"yes", "on", "y", "1", "Yes", "TRUE"}

func TestProtectiveBoolsRejectYamlTruthy(t *testing.T) {
	for _, s := range protectiveFlagSurfaces {
		for _, v := range yamlTruthyNotBool {
			t.Run(s.name+"/"+v, func(t *testing.T) {
				bp, err := decodeAppSpecString(s.yaml(v))
				if err != nil {
					return
				}
				if !protectiveFlagIsSet(t, bp, s.name) {
					t.Fatalf("SECURITY: [fail-open] %s: %q was accepted and read as FALSE — %s", s.name, v, s.cost)
				}
			})
		}
	}
}

func TestProtectiveBoolsAcceptRealBools(t *testing.T) {
	for _, s := range protectiveFlagSurfaces {
		checkProtectiveSurfaceRealBools(t, s.name, s.yaml)
	}
}

func checkProtectiveSurfaceRealBools(t *testing.T, name string, ymlFn func(string) string) {
	t.Helper()
	for _, v := range []string{"true", "True", "TRUE"} {
		bp, err := decodeAppSpecString(ymlFn(v))
		if err == nil && !protectiveFlagIsSet(t, bp, name) {
			t.Errorf("%s: %q decoded as false", name, v)
		}
	}
	bp, err := decodeAppSpecString(ymlFn("false"))
	if err != nil {
		t.Errorf("%s: explicit false rejected: %v", name, err)
		return
	}
	if protectiveFlagIsSet(t, bp, name) {
		t.Errorf("%s: explicit false decoded as true", name)
	}
}

func protectiveFlagIsSet(t *testing.T, bp appspec.AppSpec, surface string) bool {
	t.Helper()
	switch {
	case strings.HasSuffix(surface, "app.auth.enabled"):
		return bp.App.Auth.Enabled
	case strings.HasSuffix(surface, "access.auth"):
		return bp.Screens[0].Access.Auth
	case strings.HasSuffix(surface, "multi_tenant"):
		return appspec.EntityDeclarationScope(bp.Entities[0]).MultiTenant
	case strings.HasSuffix(surface, "soft_delete"):
		return appspec.EntityDeclarationScope(bp.Entities[0]).SoftDelete
	case strings.HasSuffix(surface, "hidden"):
		return bp.Entities[0].Fields[0].Hidden
	case strings.HasSuffix(surface, "no_query"):
		return bp.Entities[0].Fields[0].NoQuery
	case strings.HasSuffix(surface, "read_only"):
		return bp.Entities[0].Fields[0].ReadOnly
	}
	t.Fatalf("no reader for surface %q", surface)
	return false
}

func TestAppSpecRedPostureScalarsRefuseShapes(t *testing.T) {
	t.Run("entity access perm as list", func(t *testing.T) {
		checkPostureShapeRejected(t, "entities[0].access.read as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    access:\n      read: [\"posts:review\"]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    access:\n      read: posts:review\n")
		if got := bp.Entities[0].Exposure.Access.Read; got != "posts:review" {
			t.Fatalf("scalar access.read lost: %q", got)
		}
	})
	t.Run("owner_field as list", func(t *testing.T) {
		checkPostureShapeRejected(t, "flat owner_field as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    owner_field: [\"user_id\"]\n    fields:\n      - name: title\n        type: string\n")
		checkPostureShapeRejected(t, "scope.owner_field as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    scope:\n      owner_field: [\"user_id\"]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nentities:\n  - name: posts\n    owner_field: user_id\n    fields:\n      - name: title\n        type: string\n")
		if got := bp.Entities[0].Scope.OwnerField; got != "user_id" {
			t.Fatalf("scalar owner_field lost: %q", got)
		}
	})
	t.Run("screen access role as map", func(t *testing.T) {
		checkPostureShapeRejected(t, "screens[0].access.role as map",
			"app:\n  name: ShapeApp\nscreens:\n  - name: adminconsole\n    route: /admin\n    access:\n      role:\n        any: [admin]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nscreens:\n  - name: adminconsole\n    route: /admin\n    access:\n      role: admin\n")
		scr := bp.Screens[0]
		if !scr.Access.Auth || scr.Access.Role != "admin" {
			t.Fatalf("scalar access.role decoded wrong: Auth=%v Role=%q", scr.Access.Auth, scr.Access.Role)
		}
		assertContains(t, appgen.AppSpecScreenMountStmt(scr, bp), ".WithPolicy(authPolicy(")
	})
}

func checkPostureShapeRejected(t *testing.T, label, yml string) {
	t.Helper()
	if _, err := decodeAppSpecString(yml); err == nil {
		t.Errorf("SECURITY: [app-spec-posture-shape-drift] %s decoded without error", label)
	}
}
