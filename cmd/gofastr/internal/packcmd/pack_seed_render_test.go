package packcmd

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/settings"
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

func TestSeedHookReturnsCountAllErrors(t *testing.T) {
	main := appgen.RenderAppSpecMain(websitesAppSpec())
	assertNotContains(t, main, "err == nil && n > 0")
	assertContains(t, main, `return fmt.Errorf("seed %s: count: %w", s.Entity, err)`)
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
