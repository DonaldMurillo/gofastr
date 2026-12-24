package packcmd

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// This is the cross-package parity gate: Kiln's emitted YAML must decode and
// validate through the exact current generator, not a second approximation of
// the app spec schema.
func TestKilnFreezeAppSpecParsesAndValidates(t *testing.T) {
	timestamps := false
	crud := true
	w := world.New()
	w.App = world.AppConfig{
		Name: "forge", Module: "example.com/forge", DBDriver: "sqlite",
		DBURL: "forge.db", StaticDir: "static", APIPrefix: "api", LLMMD: true,
		Theme:     map[string]string{"primary": "#4338ca"},
		ThemeDark: map[string]string{"primary": "#a5b4fc"},
		Auth:      world.AuthConfig{Enabled: true, DevMode: true, BasePath: "/auth"},
		// The seeded tasks belong to this admin; without one the app never starts.
		Admin: world.AdminConfig{Enabled: true, SeedEmail: "admin@example.com", SeedPassword: "seed-pw-123"}, // not-a-secret: fixture seed for the frozen app
		PWA:   world.PWAConfig{Enabled: true, Name: "Forge", StartURL: "/", Scope: "/", Display: "standalone"},
	}
	w.Entities["tasks"] = &world.Entity{
		Name: "tasks", OwnerField: "user_id", CrossOwnerRead: "tasks:read:any",
		SearchFields: []string{"title"}, Timestamps: &timestamps, CRUD: &crud, MCP: true,
		Access: &world.AccessDeclaration{Read: "tasks:read", Create: "tasks:write"},
		// A composite cursor over DECLARED columns. This used to name
		// created_at while the same entity sets Timestamps=false, which is a
		// column the table never gets. The decoder now rejects that, so the
		// fixture named an entity that could not have worked at runtime.
		// "title" keeps the multi-field cursor shape under test.
		CursorFields: []string{"title", "id"},
		Indices:      []world.Index{{Name: "idx_tasks_status", Columns: []string{"status"}}},
		Properties:   map[string]any{"label": "Tasks"},
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
			{Name: "status", Type: "enum", Values: []string{"open", "done"}, Default: "open"},
		},
	}
	w.Pages["/"] = &world.Page{
		Path: "/", Name: "home", Title: "Forge", Description: "Task overview",
		Layout: &world.Layout{Name: "app"}, Access: world.PageAccess{Auth: true},
		Tree: world.Node{Kind: "stack", Props: map[string]any{"gap": "xl"}, Children: []world.Node{
			{Kind: "page_header", Props: map[string]any{"title": "Forge"}},
			{Kind: "grid", Props: map[string]any{"min": "14rem", "gap": "lg"}, Children: []world.Node{
				{Kind: "card", Props: map[string]any{"heading": "Tasks"}},
				{Kind: "card", Props: map[string]any{"heading": "Owners"}},
			}},
		}},
	}
	w.Nav = []world.NavItem{{Label: "Home", Href: "/"}}
	w.Seeds = []*world.Seed{{Entity: "tasks", Rows: []map[string]any{{"title": "Ship", "status": "open"}}}}

	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp, err := decodeAppSpecString(string(buf))
	if err != nil {
		t.Fatalf("current decoder rejected Kiln output: %v\n%s", err, buf)
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("current validator rejected Kiln output: %v\n%s", err, buf)
	}
	files, err := appgen.RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("current renderer rejected Kiln output: %v\n%s", err, buf)
	}
	screens := allScreenContent(files)
	for _, want := range []string{"ui.Stack(", "ui.Grid(", "ui.Card("} {
		if !strings.Contains(screens, want) {
			t.Fatalf("frozen layout did not reach current generator %q:\n%s", want, screens)
		}
	}
	if len(bp.Entities) != 1 || bp.Entities[0].Scope.OwnerField != "user_id" || len(bp.Entities[0].Pagination.CursorFields) != 2 {
		t.Fatalf("entity surface drifted during freeze: %+v", bp.Entities)
	}
	if len(bp.Screens) != 1 || bp.Screens[0].Layout != "app" || !bp.Screens[0].Access.Auth {
		t.Fatalf("screen surface drifted during freeze: %+v", bp.Screens)
	}
	if bp.App.APIPrefix != "api" || !bp.App.PWA.Enabled || !bp.App.LLMMD {
		t.Fatalf("app surface drifted during freeze: %+v", bp.App)
	}
}

func TestKilnFreezeEntityLLMMDReachesGeneratedGo(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		w := world.New()
		w.App = world.AppConfig{Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db", LLMMD: enabled}
		buf, err := freeze.AppSpecYAML(w)
		if err != nil {
			t.Fatal(err)
		}
		bp, err := decodeAppSpecString(string(buf))
		if err != nil {
			t.Fatal(err)
		}
		files, err := appgen.RenderAppSpecFiles(bp)
		if err != nil {
			t.Fatal(err)
		}
		var all strings.Builder
		for _, f := range files {
			all.WriteString(f.Content)
		}
		want := "NoLLMMD: " + map[bool]string{false: "true", true: "false"}[enabled]
		if !strings.Contains(all.String(), want) {
			t.Fatalf("llm_md=%v: generated Go lacks %q\n%s", enabled, want, buf)
		}
	}
}

// A keyword string hides its password behind ${DATABASE_URL} as a URL does, so
// the frozen spec has to name the engine or the generated app opens SQLite.
func TestKilnFreezeKeywordDSNGeneratesPostgresApp(t *testing.T) {
	for _, dsn := range []string{
		"host=db.internal dbname=prod user=kiln password=S3CRET-DB-PASSWORD",
		"host=db.internal dbname=prod user=kiln",
		" postgres://kiln:S3CRET-DB-PASSWORD@db.internal:5432/prod",
	} {
		main := frozenMain(t, dsn)
		if want := `getEnv("DB_DRIVER", "postgres")`; !strings.Contains(main, want) {
			t.Errorf("db_url %q: the generated main.go lacks %s", dsn, want)
		}
	}
}

func frozenMain(t *testing.T, dsn string) string {
	t.Helper()
	w := world.New()
	w.App = world.AppConfig{Name: "blog", Module: "example.com/blog", DBURL: dsn}
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp, err := decodeAppSpecString(string(buf))
	if err != nil {
		t.Fatalf("decode: %v\n%s", err, buf)
	}
	files, err := appgen.RenderAppSpecFiles(bp)
	if err != nil {
		t.Errorf("db_url %q: %v", dsn, err)
	}
	return fileContent(files, "main.go")
}
