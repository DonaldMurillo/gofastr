package appgen

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// The expanded rows go into a fresh array even when the caller's Rows
// slice has room past its length.
func TestSeedExpansionLeavesSpareCapacityAlone(t *testing.T) {
	t.Parallel()
	rows := make([]map[string]any, 1, 8)
	rows[0] = map[string]any{"title": "authored"}
	bp := appspec.AppSpec{
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
		Seed:     []appspec.AppSpecSeedEntity{{Entity: "posts", Rows: rows, Count: 3}},
	}
	if got := ExpandAppSpecSeed(bp).Seed[0].Rows; len(got) != 4 {
		t.Fatalf("expanded %d rows, want 4", len(got))
	}
	if spare := rows[:4]; spare[1] != nil || spare[3] != nil {
		t.Errorf("expansion wrote into the caller's array: %v", spare)
	}
}

// RenderAppSpecCode reads the code and writes nothing, so it fetches no font.
func TestCodeRenderFetchesNoFont(t *testing.T) {
	prev := FontFetcher
	t.Cleanup(func() { FontFetcher = prev })
	calls := 0
	FontFetcher = func(string) ([]byte, error) { calls++; return []byte("woff2"), nil }
	bp := loadSpecYAML(t, wiringSpec)
	if _, err := RenderAppSpecCode(bp); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Errorf("RenderAppSpecCode fetched %d font(s)", calls)
	}
	mustRenderAppSpecFiles(t, bp)
	if calls == 0 {
		t.Error("premise: RenderAppSpecFiles fetches the theme font")
	}
}

func parsedFiles(t *testing.T, srcs map[string]string) []parsedGoFile {
	t.Helper()
	var out []parsedGoFile
	for name, src := range srcs {
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, parsedGoFile{name: name, file: f})
	}
	return out
}

// package main_test is a package of its own: it may declare what package
// main declares.
func TestExternalTestPackageIsCheckedApart(t *testing.T) {
	t.Parallel()
	err := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"app.go":      "package main\n\nfunc helper() {}\n",
		"app_test.go": "package main_test\n\nfunc helper() {}\n",
	}))
	if err != nil {
		t.Errorf("main and main_test were checked as one package: %v", err)
	}
}

// An import of a /vN path binds the element before the version.
func TestMajorVersionImportBindsTheModuleName(t *testing.T) {
	t.Parallel()
	clash := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"a.go": "package main\n\nimport \"example.com/widget/v2\"\n\nvar _ = widget.X\n",
		"b.go": "package main\n\nfunc widget() {}\n",
	}))
	if clash == nil {
		t.Error("a func named like a /v2 import's package passed")
	}
	if err := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"a.go": "package main\n\nimport \"example.com/widget/v2\"\n\nvar _ = widget.X\n",
		"b.go": "package main\n\nfunc v2() {}\n",
	})); err != nil {
		t.Errorf("a func named v2 was taken for the import's name: %v", err)
	}
}

// A seed of an entity with states turns the audit log on even without the
// admin: the state override it runs under needs one. The posts have no
// owner here, since owned rows need the admin.
func TestStateSeedTurnsOnTheAuditLog(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "  admin:\n    enabled: true\n    seed_email: admin@example.com\n    seed_password: correct-horse-battery\n", "", 1)
	spec = strings.Replace(spec, "    owner_field: user_id\n", "", 1)
	main := fileContent(renderSpecYAML(t, spec), "main.go")
	if strings.Contains(main, "admin.Config") {
		t.Fatal("premise: the admin is off")
	}
	if !strings.Contains(main, "fwApp.WithAuditLog(framework.AuditConfig{})") {
		t.Error("a state seed without the admin does not enable the audit log")
	}
}

// A ${DATABASE_URL} reference is not a DSN: it is never the committed
// fallback, so an unset variable stops the boot instead.
func TestDatabaseURLReferenceIsNoFallback(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "    url: file:wiring.db\n", "    url: ${DATABASE_URL}\n", 1)
	main := fileContent(renderSpecYAML(t, spec), "main.go")
	if !strings.Contains(main, `getEnv("DATABASE_URL", "")`) || strings.Contains(main, `"${DATABASE_URL}"`) {
		t.Errorf("the reference became the fallback DSN:\n%s", main[strings.Index(main, "func openDB"):])
	}
}

// With no committed fallback, openDB refuses an empty DATABASE_URL before
// it resolves a driver, so the app never boots on an empty DSN; a plain
// DSN stays the fallback and needs no refusal.
func TestNoFallbackDSNRefusesAnEmptyDatabaseURL(t *testing.T) {
	t.Parallel()
	const refusal = "\tif dsn == \"\" {\n\t\treturn nil, fmt.Errorf(\"DATABASE_URL is not set"
	for _, tc := range []struct {
		driver, url string
		refuses     bool
	}{
		{"postgres", "postgres://app:fixturecredential@db:5432/app", true},
		{"postgres", "${DATABASE_URL}", true},
		{"sqlite", "file:plain.db", false},
	} {
		bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "store", Module: "local/store", DBDriver: tc.driver, DBURL: tc.url}}
		main := RenderAppSpecMain(bp)
		openDB := main[strings.Index(main, "func openDB"):]
		at, resolve := strings.Index(openDB, refusal), strings.Index(openDB, "runtimeIsolation.Database(")
		if got := at >= 0 && at < resolve; got != tc.refuses {
			t.Errorf("DSN %q: openDB refuses an empty DATABASE_URL = %v, want %v:\n%s", tc.url, got, tc.refuses, openDB)
		}
	}
}

// With no app.base_url the sitemap falls back to the devBaseURL constant,
// so a reader of the source tells it apart from a declared base URL.
func TestDevBaseURLIsAConstant(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	if !strings.Contains(main, `getEnv("APP_BASE_URL", devBaseURL)`) || !strings.Contains(main, "const devBaseURL = ") {
		t.Errorf("main.go does not fall back to the devBaseURL constant")
	}
	declared := fileContent(renderSpecYAML(t, strings.Replace(wiringSpec, "  module: example.com/wiring\n", "  module: example.com/wiring\n  base_url: https://wiring.example\n", 1)), "main.go")
	if !strings.Contains(declared, `getEnv("APP_BASE_URL", "https://wiring.example")`) || strings.Contains(declared, "devBaseURL") {
		t.Errorf("a declared base_url is not the literal fallback")
	}
}

func TestPackageRefIsASelectorOnTheBareName(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{
		"html.Div(html.DivConfig{})": true,
		"x.html.Div":                 false,
		"html.div":                   false,
		`"html.Div"`:                 false,
	} {
		if got := emitsPkgRef(code, "html"); got != want {
			t.Errorf("emitsPkgRef(%q) = %v, want %v", code, got, want)
		}
	}
}

// A screen with actions carries its data-component marker on an html.Div
// around the stack: headless refuses it from a component's ExtraAttrs.
func TestScreenWithActionsWrapsItsStack(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Acts", Module: "example.com/acts", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
			{Name: "books", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "author_id", Type: "relation", To: "authors"}}},
		},
		Screens: []appspec.AppSpecScreen{{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "books"}}}},
	}
	screen := fileContent(mustRenderAppSpecFiles(t, bp), "screen_write.go")
	if !strings.Contains(screen, `return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-component": s.ComponentID()}}, `+AppSpecScreenStackOpen) {
		t.Errorf("the action-bearing screen does not wrap its stack in the marked div:\n%s", screen)
	}
}
