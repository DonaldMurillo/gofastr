package appgen

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func covT_decode(t *testing.T, yaml string) (appspec.AppSpec, error) {
	t.Helper()
	node, err := coreyaml.Parse(yaml)
	mustNoErr(t, err, "parse")
	return appspec.DecodeAppSpec(node)
}

func covT_f64(v float64) *float64 { return &v }
func covT_bool(v bool) *bool      { return &v }

func covT_writeAppSpec(t *testing.T) (dir, bp string) {
	t.Helper()
	dir = t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp = filepath.Join(dir, "bp.yml")
	mustWriteFile(t, bp, clitest.TestAppSpecYAML())
	return dir, bp
}

func TestRenderAppSpecNodeOnlyScreenBuilds(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skips module build in -short")
	}
	clitest.VariantBuild(t)
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, "example.com/appspec")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "NodeOnly", Module: "example.com/appspec", OutputDir: "gen"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Title: "Home", Type: "page",
			Body: []appspec.AppSpecBlock{{Kind: "section", Children: []appspec.AppSpecBlock{{Type: "p", Text: "child"}}}},
		}},
	}
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		mustWriteFile(t, filepath.Join(dir, "gen", file.Name), file.Content)
	}
	cmd := exec.Command("go", "build", "-mod=mod", "-o", filepath.Join(t.TempDir(), "app"), "./gen")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node-only screen app did not build: %v\n%s", err, output)
	}
}

func TestAppSpecDriverImports(t *testing.T) {
	t.Parallel()
	want := []string{"github.com/DonaldMurillo/gofastr/sqlite/stdlib", "github.com/lib/pq"}
	for _, declared := range []string{"", "sqlite", "sqlite3", "postgres", "postgresql"} {
		if got := appSpecDriverImports(declared); !slices.Equal(got, want) {
			t.Errorf("appSpecDriverImports(%q)=%v want %v", declared, got, want)
		}
	}
	if got := appSpecDriverImports("mysql"); got != nil {
		t.Errorf("appSpecDriverImports(\"mysql\")=%v want nil", got)
	}
}

func TestRenderAppSpecMainSqliteDefault(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "S", Module: "ex.com/s"}, Entities: []framework.EntityDeclaration{{Name: "x", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}}}}
	out := RenderAppSpecMain(bp)
	assertContains(t, out, `_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`, `_ "github.com/lib/pq"`)
}

func TestRenderAppSpecNodeAppBuildsWithoutAuthoringEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("build test")
	}
	clitest.VariantBuild(t)
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Node", Module: "example.com/node"},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Title: "Home", Type: "page",
			Body: []appspec.AppSpecBlock{
				{Kind: "section", Props: map[string]any{"class": "hero", "style": "color:red", "onclick": "x()"}, Children: []appspec.AppSpecBlock{{Type: "p", Text: "hi"}}},
				{Type: "link", Href: "/x", Text: "Go"},
			},
		}},
	}
	dir := t.TempDir()
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		mustWriteFile(t, filepath.Join(dir, f.Name), f.Content)
	}
	repoRoot := initLocalGoMod(t, dir, "example.com/node")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	env := append(os.Environ(), "GOFLAGS=-mod=mod")
	build := exec.Command("go", "build", "-mod=mod", ".")
	build.Dir, build.Env = dir, env
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("generated app did not build: %v\n%s", err, out)
	}
	deps := exec.Command("go", "list", "-mod=mod", "-deps", ".")
	deps.Dir, deps.Env = dir, env
	out, err := deps.CombinedOutput()
	mustNoErr(t, err, "go list -deps .")
	assertNotContains(t, string(out), "gofastr/kiln/expr", "gofastr/kiln/effect", "gofastr/kiln/render")
}

func TestEndpointStubPathFields(t *testing.T) {
	t.Parallel()
	spec := func(path string) appspec.AppSpec {
		return appspec.AppSpec{
			App:       appspec.AppSpecApp{Name: "S", Module: "example.com/s"},
			Entities:  []framework.EntityDeclaration{{Name: "orders", Fields: []framework.FieldDeclaration{{Name: "total", Type: "decimal"}}}},
			Endpoints: []settings.Endpoint{{Name: "move_line", Entity: "orders", Method: "POST", Path: path, Handler: "entities/orders_endpoints.go#MoveLine"}},
		}
	}
	files := mustRenderAppSpecFiles(t, spec("{id}/lines/{line_id}/move"))
	assertFileContains(t, filesByName(files), "entities/orders_endpoints.go", "\tID string `path:\"id\" json:\"-\"`\n\tLineID string `path:\"line_id\" json:\"-\"`\n")
	_, err := RenderAppSpecFiles(spec("{id}/lines/{i_d}/move"))
	assertErrContains(t, err, "folded field", "both become input field ID")
}

func TestColumnConstructorAll(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"int": "framework.NewIntColumn", "integer": "framework.NewIntColumn",
		"float": "framework.NewFloatColumn", "decimal": "framework.NewFloatColumn",
		"bool": "framework.NewBoolColumn", "timestamp": "framework.NewTimestampColumn",
		"date": "framework.NewDateColumn", "uuid": "framework.NewUUIDColumn",
		"relation": "framework.NewUUIDColumn", "string": "framework.NewStringColumn",
		"json": "framework.NewStringColumn",
	}
	for in, want := range cases {
		if got := columnConstructor(in); got != want {
			t.Errorf("columnConstructor(%q)=%q want %q", in, got, want)
		}
	}
}

func TestGenerateProjectDryRunJSONDiscoverError(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	expectExit(t, 1, func() {
		GenerateProject([]string{"--config=" + filepath.Join(dir, "missing.yml"), "--dry-run", "--json"})
	})
}

func TestParseGenerateOptionsFlags(t *testing.T) {
	t.Parallel()
	opts, err := ParseGenerateOptions([]string{"--dry-run", "--json", "--no-clean", "--config=c.yml", "--out=o"})
	mustNoErr(t, err)
	if !opts.dryRun || !opts.json || opts.clean || opts.ConfigPath != "c.yml" || opts.outputDir != "o" || !opts.cleanSet || !opts.outputSet {
		t.Fatalf("opts = %#v", opts)
	}
	opts, err = ParseGenerateOptions([]string{"--config", "c.yml", "--dry-run"})
	if err != nil || opts.ConfigPath != "c.yml" || !opts.dryRun {
		t.Fatalf("space form: opts = %#v, err = %v", opts, err)
	}
}

func TestGenerateRejectsUnknownArgs(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--from=f.yml"}, {"--force"}, {"--add"}, {"--config"}, {"--out", "--json"}} {
		if _, err := ParseGenerateOptions(args); err == nil {
			t.Errorf("parseGenerateOptions(%q) accepted it", args)
		}
	}
}

func TestGenerateAppArgs(t *testing.T) {
	t.Parallel()
	opts, err := parseAppGenerateArgs(nil)
	if err != nil || opts.Spec != "gofastr.yml" {
		t.Fatalf("default spec: opts = %#v, err = %v", opts, err)
	}
	opts, err = parseAppGenerateArgs([]string{"specs/", "--out", "app", "--force", "--dry-run", "--json"})
	mustNoErr(t, err)
	if opts.Spec != "specs/" || opts.outputDir != "app" || !opts.outputSet || !opts.force || !opts.dryRun || !opts.json {
		t.Fatalf("opts = %#v", opts)
	}
	for _, args := range [][]string{{"a.yml", "b.yml"}, {"--from=a.yml"}, {"--out"}, {"--out", "--json"}, {"--out="}, {"--out", ""}} {
		if _, err := parseAppGenerateArgs(args); err == nil {
			t.Errorf("parseAppGenerateArgs(%q) accepted it", args)
		}
	}
}

func TestGenerateFromCodegenConfigBadOutputJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	disc := codegen.Discovery{
		ProjectDir: ".", Found: true,
		Config: codegen.Config{Version: 1, Codegen: codegen.CodegenConfig{
			Output: "..", Generators: []codegen.GeneratorConfig{{Name: "go/entities"}},
		}},
	}
	expectExit(t, 1, func() { generateFromCodegenConfig(GenerateOptions{dryRun: true, json: true}, disc) })
}

func TestGenerateFromCodegenConfigRunErrorJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	disc := codegen.Discovery{
		ProjectDir: ".", Found: true,
		Config: codegen.Config{Version: 1, Codegen: codegen.CodegenConfig{
			Output: ".gen", Generators: []codegen.GeneratorConfig{{Name: "go/entities", Source: codegen.SourceConfig{Type: "json_dir", Path: "entities"}}},
		}},
	}
	expectExit(t, 1, func() { generateFromCodegenConfig(GenerateOptions{dryRun: true, json: true}, disc) })
}

func TestGenerateFromCodegenConfigEnterDirErrorJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	disc := codegen.Discovery{
		ProjectDir: filepath.Join(t.TempDir(), "missing-project-dir"), Found: true,
		Config: codegen.Config{Version: 1, Codegen: codegen.CodegenConfig{Output: ".gen"}},
	}
	expectExit(t, 1, func() { generateFromCodegenConfig(GenerateOptions{dryRun: true, json: true}, disc) })
}

func TestGenerateFromAppSpecCleanWriteHappy(t *testing.T) {
	dir, bp := covT_writeAppSpec(t)
	out := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp, outputDir: ".gen", outputSet: true, json: true})
	})
	var report struct {
		Files []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("--json stdout is not one JSON document: %v\n%s", err, out)
	}
	listed := map[string]bool{}
	for _, f := range report.Files {
		listed[f.Path] = true
		info, err := os.Stat(filepath.Join(dir, ".gen", filepath.FromSlash(f.Path)))
		if err != nil || info.Size() != f.Size {
			t.Fatalf("reported %s (%d bytes) not on disk as written: %v %v", f.Path, f.Size, info, err)
		}
	}
	for _, want := range []string{"main.go", "entities/users.go", "entities/posts.go"} {
		if !listed[want] {
			t.Fatalf("report lacks %s: %v", want, listed)
		}
	}
	gen := filepath.Join(dir, ".gen")
	_ = filepath.WalkDir(gen, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(gen, p)
		if err == nil && !d.IsDir() && !strings.HasPrefix(rel, ".gofastr") && !listed[filepath.ToSlash(rel)] {
			t.Errorf("%s written but not reported", rel)
		}
		return nil
	})
}

func TestEnterCodegenProjectDir(t *testing.T) {
	start, err := filepath.EvalSymlinks(t.TempDir())
	mustNoErr(t, err)
	clitest.CovT_chdir(t, start)
	wd := func() string { d, _ := os.Getwd(); return d }
	restore, err := enterCodegenProjectDir(codegen.Discovery{ProjectDir: "."})
	if err != nil || wd() != start {
		t.Fatalf(`"." must not move cwd: err %v, cwd %s`, err, wd())
	}
	restore()
	sub := filepath.Join(start, "proj")
	mustNoErr(t, os.MkdirAll(sub, 0o755))
	restore, err = enterCodegenProjectDir(codegen.Discovery{ProjectDir: sub})
	if err != nil || wd() != sub {
		t.Fatalf("enter: err %v, cwd %s, want %s", err, wd(), sub)
	}
	restore()
	if wd() != start {
		t.Fatalf("restore left cwd at %s, want %s", wd(), start)
	}
	if _, err := enterCodegenProjectDir(codegen.Discovery{ProjectDir: filepath.Join(start, "missing")}); err == nil || wd() != start {
		t.Fatalf("missing dir: err %v, cwd %s", err, wd())
	}
}

func TestErrorDiagnosticFailsGeneration(t *testing.T) {
	if reportCodegenDiagnostics(nil) {
		t.Error("no diagnostics must not fail the run")
	}
	if reportCodegenDiagnostics([]codegen.Diagnostic{{Severity: "warning", Message: "heads up"}}) {
		t.Error("a warning diagnostic must not fail the run")
	}
	if !reportCodegenDiagnostics([]codegen.Diagnostic{{Severity: "warning", Message: "heads up"}, {Severity: "error", Message: "schema is invalid"}}) {
		t.Error("an error diagnostic must fail the run")
	}
	if got := textsafe.ScrubTerminal("a\x1b]0;pwned\x07b\x7fc"); got != "a]0;pwnedbc" {
		t.Errorf("scrubTerminalOutput left escape bytes: %q", got)
	}
	hostile := []codegen.Diagnostic{
		{Severity: "error", Message: "a\x1b]0;pwned\x07b"},
		{Severity: "warning", Message: "c\u202ed"},
		{Severity: "info", Message: "e\u009b2Jf"},
	}
	out := clitest.CovT_capStdout(t, func() { reportCodegenDiagnostics(hostile) })
	assertContains(t, out, "a]0;pwnedb")
	if strings.ContainsAny(out, "\x1b\x07\u202e\u009b") {
		t.Fatalf("diagnostics kept raw control bytes: %q", out)
	}
}

func TestRelationTypeConstAll(t *testing.T) {
	t.Parallel()
	for in, want := range map[framework.RelationType]string{
		framework.RelHasOne: "RelHasOne", framework.RelHasMany: "RelHasMany",
		framework.RelManyToOne: "RelManyToOne", framework.RelManyToMany: "RelManyToMany",
		framework.RelationType(99): "RelManyToOne",
	} {
		if got := relationTypeConst(in); got != want {
			t.Errorf("relationTypeConst(%d)=%q want %q", in, got, want)
		}
	}
}

func TestSchemaConstNameAll(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "String", "string": "String", "text": "Text", "int": "Int", "integer": "Int",
		"float": "Float", "number": "Float", "decimal": "Decimal", "bool": "Bool",
		"boolean": "Bool", "enum": "Enum", "uuid": "UUID", "timestamp": "Timestamp",
		"datetime": "Timestamp", "date": "Date", "json": "JSON", "relation": "Relation",
		"image": "Image", "file": "File",
	} {
		if got, err := schemaConstName(in); err != nil || got != want {
			t.Errorf("schemaConstName(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	if _, err := schemaConstName("bogus"); err == nil {
		t.Fatal("expected error for bogus type")
	}
}

func TestAutoGenerateConstNameAll(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "AutoNone", "none": "AutoNone", "uuid": "AutoUUID", "timestamp": "AutoTimestamp",
		"increment": "AutoIncrement", "auto_increment": "AutoIncrement",
	} {
		if got, err := autoGenerateConstName(in); err != nil || got != want {
			t.Errorf("autoGenerateConstName(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	if _, err := autoGenerateConstName("nope"); err == nil {
		t.Fatal("expected error")
	}
}

func TestGoTypeForFieldAll(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"int": "int", "integer": "int", "float": "float64", "number": "float64",
		"bool": "bool", "boolean": "bool", "json": "any", "string": "string", "x": "string",
	} {
		if got := goTypeForField(in); got != want {
			t.Errorf("goTypeForField(%q)=%q want %q", in, got, want)
		}
	}
}

func TestRenderGoLiteralAllTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   any
		want string
	}{
		{nil, "nil"}, {true, "true"}, {"hi", `"hi"`},
		{float64(3), "3"}, {float64(3.5), "3.5"}, {42, "42"}, {int64(7), "7"},
		{[]string{"a", "b"}, `[]string{"a", "b"}`},
		{[]any{float64(1), "x"}, `[]any{1, "x"}`},
		{map[string]any{"k": "v"}, `map[string]any{"k": "v"}`},
		{json.Number("9007199254740993"), "9007199254740993"},
		{json.Number("2.5"), "2.5"},
		{map[string]any{"n": json.Number("-4")}, `map[string]any{"n": -4}`},
	}
	for _, c := range cases {
		if got, err := renderGoLiteral(c.in); err != nil || got != c.want {
			t.Errorf("renderGoLiteral(%v)=%q,%v want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []any{json.Number("12x"), struct{}{}, []any{struct{}{}}, map[string]any{"k": struct{}{}}} {
		if _, err := renderGoLiteral(bad); err == nil {
			t.Errorf("expected error for %#v", bad)
		}
	}
}

func TestRenderIndexLiteral(t *testing.T) {
	t.Parallel()
	assertContains(t, renderIndexLiteral(framework.Index{Name: "ix", Columns: []string{"a", "b"}, Unique: true}),
		`Name: "ix"`, `Columns: []string{"a", "b"}`, "Unique: true")
	if got := renderIndexLiteral(framework.Index{}); got != "{}" {
		t.Fatalf("empty index: %s", got)
	}
	assertContains(t, renderIndexLiteral(framework.Index{Name: "uniq_email_lower", Expression: "LOWER(email)", Unique: true}),
		`Name: "uniq_email_lower"`, `Expression: "LOWER(email)"`, "Unique: true")
}

func TestRenderRelationLiteralFull(t *testing.T) {
	t.Parallel()
	got := renderRelationLiteral(framework.Relation{
		Type: framework.RelManyToMany, Name: "tags", Entity: "tag",
		ForeignKey: []string{"fk"}, Through: "jt", LocalKey: "lk", ForeignKeyTarget: "fkt",
	})
	assertContains(t, got, "RelManyToMany", `Name: "tags"`, `Entity: "tag"`, `ForeignKey: []string{"fk"}`, `Through: "jt"`, `LocalKey: "lk"`, `ForeignKeyTarget: "fkt"`)
}

func TestRenderFieldLiteralFull(t *testing.T) {
	t.Parallel()
	got, err := renderFieldLiteral(framework.FieldDeclaration{
		Name: "score", Type: "float", Required: true, Unique: true, ReadOnly: true,
		Hidden: true, Default: float64(1), AutoGenerate: "uuid",
		Max: covT_f64(10), Min: covT_f64(0), Pattern: "^x$",
		Values: []string{"a", "b"}, To: "user", Many: true,
	})
	mustNoErr(t, err)
	assertContains(t, got, "Required: true", "Unique: true", "ReadOnly: true", "Hidden: true",
		"Default: 1", "AutoGenerate: schema.AutoUUID", "Max: floatPtr(10)", "Min: floatPtr(0)",
		`Pattern: "^x$"`, `Values: []string{"a", "b"}`, `To: "user"`, "Many: true")
}

func TestRenderFieldLiteralErrors(t *testing.T) {
	t.Parallel()
	for _, f := range []framework.FieldDeclaration{
		{Name: "x", Type: "bogus"},
		{Name: "x", Type: "string", AutoGenerate: "bogus"},
		{Name: "x", Type: "string", Default: struct{}{}},
	} {
		if _, err := renderFieldLiteral(f); err == nil {
			t.Errorf("expected error for %+v", f)
		}
	}
}

func TestRenderEntityRegistrationFull(t *testing.T) {
	got, err := RenderEntityRegistration(framework.EntityDeclaration{
		Name: "user", Table: "users",
		Fields:     []framework.FieldDeclaration{{Name: "name", Type: "string"}},
		Relations:  []framework.Relation{{Type: framework.RelHasMany, Name: "posts", Entity: "post"}},
		Scope:      &framework.ScopeDeclaration{SoftDelete: true, MultiTenant: true},
		Exposure:   &framework.ExposureDeclaration{CRUD: covT_bool(true), MCP: true},
		Pagination: &framework.PaginationDeclaration{CursorField: "id", CursorFields: []string{"a", "b"}},
		Indices:    []framework.Index{{Name: "ix", Columns: []string{"name"}}},
		Properties: map[string]any{"k": "v"},
		Timestamps: covT_bool(true),
	})
	mustNoErr(t, err)
	assertContains(t, got, `app.Entity("user"`, `Table: "users"`, "Relations:", "SoftDelete: true",
		"MultiTenant: true", "CRUD: boolPtr(true)", "MCP: true", `CursorField: "id"`,
		`CursorFields: []string{"a", "b"}`, "Indices:", "Properties:", ".WithTimestamps(true)")
}

func TestRenderEntityRegistrationFieldError(t *testing.T) {
	t.Parallel()
	if _, err := RenderEntityRegistration(framework.EntityDeclaration{Name: "x", Fields: []framework.FieldDeclaration{{Name: "f", Type: "bogus"}}}); err == nil {
		t.Fatal("expected field error")
	}
	if _, err := RenderEntityRegistration(framework.EntityDeclaration{Name: "x", Properties: map[string]any{"k": struct{}{}}}); err == nil {
		t.Fatal("expected properties error")
	}
}

func TestRenderEntityModelRelations(t *testing.T) {
	t.Parallel()
	got := renderEntityModel(framework.EntityDeclaration{
		Name:   "user",
		Fields: []framework.FieldDeclaration{{Name: "id", Type: "string"}, {Name: "age", Type: "int"}},
		Relations: []framework.Relation{
			{Type: framework.RelHasOne, Name: "profile", Entity: "profile"},
			{Type: framework.RelHasMany, Name: "posts", Entity: "post"},
		},
	})
	assertContains(t, got, "type User struct", "ID string", "Age *int", "Profile *Profile", "Posts []*Post")
}

func TestValidateOutputDir(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"", " ", t.TempDir(), ".", "..", "../b"} {
		if err := validateOutputDir(d); err == nil {
			t.Errorf("validateOutputDir(%q) = nil, want error", d)
		}
	}
	if err := validateOutputDir("gen/entities"); err != nil {
		t.Errorf("valid dir rejected: %v", err)
	}
}

func TestSafeCleanOutputDir(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	mustNoErr(t, err)
	mustNoErr(t, safeCleanOutputDir(filepath.Join(base, "nope")), "missing dir")
	sub := filepath.Join(base, "out")
	for _, n := range []string{"main.go", "register.go", "models.go", ".gitkeep"} {
		mustWriteFile(t, filepath.Join(sub, n), "x")
	}
	mustNoErr(t, safeCleanOutputDir(sub), "clean owned")
	for _, n := range []string{"main.go", "register.go"} {
		assertPathNotExists(t, filepath.Join(sub, n))
	}
	mustWriteFile(t, filepath.Join(sub, "secret.txt"), "x")
	if err := safeCleanOutputDir(sub); err == nil {
		t.Fatal("expected refusal for unknown entry")
	}
	fpath := filepath.Join(base, "afile")
	mustWriteFile(t, fpath, "x")
	if err := safeCleanOutputDir(fpath); err == nil {
		t.Fatal("expected not-a-directory error")
	}
}

func TestPrintJSONHelpers(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() {
		printGeneratedFilesJSON([]GeneratedFile{{Name: "a.go", Content: "xy"}, {Name: "b.go", Content: "z"}})
	})
	assertContains(t, out, `"path":"a.go"`, `"size":2`)
	out = clitest.CovT_capStdout(t, func() {
		printGeneratedErrorsJSON(errString("boom"), errString("bad"))
	})
	assertContains(t, out, `"message":"boom"`)
}

type errString string

func (e errString) Error() string { return string(e) }

func TestGenerateFromAppSpecWritesFiles(t *testing.T) {
	dir, bp := covT_writeAppSpec(t)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp, outputDir: "gen", outputSet: true}) })
	if top, _ := os.ReadDir(dir); len(top) != 2 {
		t.Fatalf("generation wrote outside --out=gen: %v", top)
	}
	gen := filepath.Join(dir, "gen")
	for name, want := range map[string]string{
		"main.go":              "package main",
		"entities/users.go":    `app.Entity("users", framework.EntityConfig{`,
		"entities/posts.go":    `app.Entity("posts", framework.EntityConfig{`,
		"entities/register.go": "func RegisterAll(app *framework.App)",
	} {
		assertPathContains(t, filepath.Join(gen, name), want)
	}
	n := 0
	_ = filepath.WalkDir(gen, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(p, ".gofastr"+string(filepath.Separator)) {
			n++
		}
		return nil
	})
	assertContains(t, out, fmt.Sprintf("Generated %d file(s) in gen", n))
}

func TestGenerateFromAppSpecJSON(t *testing.T) {
	_, bp := covT_writeAppSpec(t)
	assertContains(t, clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp, outputDir: "gen", json: true})
	}), `"files"`)
}

func TestGenerateFromAppSpecDryRunText(t *testing.T) {
	_, bp := covT_writeAppSpec(t)
	assertContains(t, clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp, outputDir: "gen", dryRun: true})
	}), "Would generate")
}

func TestGenerateFromAppSpecLoadErrorJSON(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	expectExit(t, 1, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "missing.yml"), outputDir: "gen", dryRun: true, json: true})
	})
}

func TestGenerateFromAppSpecBadOutputDirJSON(t *testing.T) {
	_, bp := covT_writeAppSpec(t)
	expectExit(t, 1, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp, outputDir: "..", outputSet: true, dryRun: true, json: true})
	})
}

func TestFileSetFromGeneratedFiles(t *testing.T) {
	t.Parallel()
	fs, err := FileSetFromGeneratedFiles([]GeneratedFile{{Name: "a.go", Content: "package a\n"}, {Name: ".env", Content: "K=v\n", Mode: 0o600}}, "owner")
	if err != nil {
		t.Fatalf("fileSet err=%v", err)
	}
	got := map[string]os.FileMode{}
	for _, f := range fs.All() {
		if f.Owner != "owner" {
			t.Fatalf("%s owner = %q, want owner", f.Path, f.Owner)
		}
		got[f.Path] = f.Mode
	}
	if aMode, ok := got["a.go"]; len(got) != 2 || got[".env"] != 0o600 || !ok || aMode != 0 {
		t.Fatalf("paths/modes not carried through: %v", got)
	}
	if _, err := FileSetFromGeneratedFiles([]GeneratedFile{{Name: "a.go", Content: "package a\n"}, {Name: "a.go", Content: "package b\n"}}, "owner"); err == nil {
		t.Fatal("a path collision should be an error")
	}
}

func TestFileSetFromGeneratedFilesFormatsGo(t *testing.T) {
	t.Parallel()
	fs, err := FileSetFromGeneratedFiles([]GeneratedFile{
		{Name: "messy.go", Content: "package a\nfunc  F( ){\nreturn\n}\n"},
		{Name: "data.json", Content: "{ \"x\":1 }"},
	}, "owner")
	if err != nil {
		t.Fatalf("fileSet err=%v", err)
	}
	byPath := map[string]string{}
	for _, f := range fs.All() {
		byPath[f.Path] = f.Content
	}
	assertContains(t, byPath["messy.go"], "func F() {")
	if byPath["data.json"] != "{ \"x\":1 }" {
		t.Errorf("non-Go file should pass through untouched, got %q", byPath["data.json"])
	}
}

func TestRenderGeneratedProjectEndpointsRejected(t *testing.T) {
	t.Parallel()
	decls := []framework.EntityDeclaration{{
		Name: "users", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}},
		Endpoints: []framework.Endpoint{{Method: "GET", Path: "/x", Name: "x"}},
	}}
	if _, err := RenderGeneratedProject(decls); err == nil {
		t.Fatal("expected endpoints rejection")
	}
}

func TestRenderAppSpecBlockTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		block appspec.AppSpecBlock
		want  string
	}{
		{appspec.AppSpecBlock{Type: "p", Text: "hi"}, `html.Paragraph(html.TextConfig{Class: ""}, render.Text("hi"))`},
		{appspec.AppSpecBlock{Type: "text", Text: "hi", Class: "lead"}, `html.Paragraph(html.TextConfig{Class: "lead"}, render.Text("hi"))`},
		{appspec.AppSpecBlock{Type: "heading", Level: 2, Text: "H"}, "html.Heading"},
		{appspec.AppSpecBlock{Type: "h3", Text: "H"}, "Level: 3"},
		{appspec.AppSpecBlock{Type: "h6", Text: "H"}, "Level: 6"},
		{appspec.AppSpecBlock{Type: "link", Href: "/x", Text: "L"}, "ui.Link"},
		{appspec.AppSpecBlock{Type: "link", Href: "/docs"}, `ui.Link(ui.LinkConfig{Href: "/docs", Text: "/docs", Class: ""})`},
		{appspec.AppSpecBlock{Type: "section", Text: "S", Class: "c"}, "section"},
		{appspec.AppSpecBlock{Type: "weird", Text: "D"}, `html.Div(html.DivConfig{Class: ""}, render.Text("D"))`},
		{appspec.AppSpecBlock{Type: "weird", Text: "D", Class: "k"}, `html.Div(html.DivConfig{Class: "k"}, render.Text("D"))`},
	}
	for _, c := range cases {
		assertContains(t, renderAppSpecBlockForScreen(appspec.AppSpec{}, appspec.AppSpecScreen{}, c.block, nil, nil, "/api"), c.want)
	}
}

func TestAppSpecActionNameAndEvent(t *testing.T) {
	t.Parallel()
	if appSpecActionName(appspec.AppSpecAction{Name: "Save"}) != "Save" || appSpecActionName(appspec.AppSpecAction{Event: "Submit"}) != "submit" || appspec.AppSpecActionEvent(appspec.AppSpecAction{}) != "click" {
		t.Fatal("action name/event fallback mismatch")
	}
	if got := screenActionComponentID(appspec.AppSpecScreen{Name: "/"}); got != "screen-screen" {
		t.Fatalf("sentinel id = %q", got)
	}
	if got := screenActionComponentID(appspec.AppSpecScreen{Name: "My Page"}); !strings.HasPrefix(got, "screen-") {
		t.Fatalf("id = %q", got)
	}
}

func TestPrintCodegenFilesJSON(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() {
		printCodegenFilesJSON([]codegen.GeneratedFile{{Path: "x.go", Content: "abc"}, {Path: "y.go", Content: "de"}})
	})
	assertContains(t, out, `"path":"x.go"`, `"size":3`)
}

func assertDSNSecretsOutOfSource(t *testing.T, dsn string, secretNeedles ...string) {
	t.Helper()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "store", Module: "local/store", DBDriver: "postgres", DBURL: dsn}}
	for _, source := range []string{RenderAppSpecMain(bp), RenderAppSpecApp(bp)} {
		assertNotContains(t, source, secretNeedles...)
	}
	assertContains(t, RenderAppSpecEnv(bp), dsn)
}

func TestDSNParseSuccessAmbiguousSecretsStayOutOfSource(t *testing.T) {
	for _, prefix := range []string{"123", "00080"} {
		for _, delimiter := range []string{"/", "?", "#"} {
			t.Run(prefix+delimiter, func(t *testing.T) {
				dsn := "postgres://u:" + prefix + delimiter + "credentialtail@host/db"
				if _, err := url.Parse(dsn); err != nil {
					t.Fatalf("fixture must parse successfully: %v", err)
				}
				assertDSNSecretsOutOfSource(t, dsn, "u:"+prefix, "credentialtail")
			})
		}
	}
}

func TestDSNQuerySecretsStayOutOfSource(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"postgres://db/app?password=fixturecredential",
		"postgres://db/app?%70assword=fixturecredential",
		"host=db sslpassword=fixturecredential dbname=app",
	} {
		assertDSNSecretsOutOfSource(t, dsn, "fixturecredential")
	}
}

func TestSpacedDSNSecretsStayInEnv(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"password", "sslpassword"} {
		assertDSNSecretsOutOfSource(t, fmt.Sprintf("host=db %s = fixturecredential dbname=store", key), "fixturecredential")
	}
}

func TestGeneratedEnvIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{
			Name: "Envperm", Module: "example.com/envperm", DBDriver: "postgres",
			DBURL: "postgres://user:pw@db:5432/envperm",
			Auth:  appspec.AppSpecAuth{Enabled: true, JWTSecret: "shhh"},
		},
		Entities: []framework.EntityDeclaration{{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
	}
	files := mustRenderAppSpecFiles(t, bp)
	if _, ok := filesByName(files)[".env"]; !ok {
		t.Fatal("app spec rendered no .env")
	}
	for _, tc := range []struct {
		name    string
		preMode os.FileMode
	}{
		{"fresh generate", 0},
		{"--force over world-readable", 0o644},
		{"--force over group-writable", 0o664},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkGeneratedEnvMode(t, files, tc.preMode)
		})
	}
}

func checkGeneratedEnvMode(t *testing.T, files []GeneratedFile, preMode os.FileMode) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	if preMode != 0 {
		mustWriteFile(t, filepath.Join(dir, ".env"), "STALE=1\n")
		mustNoErr(t, os.Chmod(filepath.Join(dir, ".env"), preMode))
	}
	fileSet, err := FileSetFromGeneratedFiles(files, "app")
	mustNoErr(t, err, "FileSetFromGeneratedFiles")
	mustNoErr(t, codegen.WriteFiles(fileSet, codegen.WriteOptions{OutputRoot: ".", SkipManifest: true, Conflict: codegen.ConflictOverwrite}), "WriteFiles")
	info, err := os.Stat(filepath.Join(dir, ".env"))
	mustNoErr(t, err)
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Errorf("SECURITY: generated .env is %04o — readable beyond its owner", got)
	}
}

func TestHiddenRelationSurvivesGeneration(t *testing.T) {
	files := mustRenderEntities(t, []framework.EntityDeclaration{{
		Name:      "users",
		Fields:    []framework.FieldDeclaration{{Name: "name", Type: "string"}},
		Relations: []framework.Relation{{Type: framework.RelHasMany, Name: "notes", Entity: "notes", ForeignKey: []string{"user_id"}, Hidden: true}},
	}})
	parsed, err := parser.ParseFile(token.NewFileSet(), "users.go", files["users.go"], 0)
	mustNoErr(t, err)
	call := findEntityCall(parsed)
	if call == nil {
		t.Fatal("generated users entity was not found")
	}
	decl, err := appspec.PackEntityDeclFromCall(call)
	mustNoErr(t, err)
	if len(decl.Relations) != 1 || !decl.Relations[0].Hidden {
		t.Fatalf("generated and packed relation lost Hidden: %+v", decl.Relations)
	}
}

func findEntityCall(file *ast.File) *ast.CallExpr {
	var found *ast.CallExpr
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Entity" {
				found = call
				return false
			}
		}
		return true
	})
	return found
}

func TestEmitOwnerField(t *testing.T) {
	t.Parallel()
	reg, err := RenderEntityRegistration(framework.EntityDeclaration{
		Pagination: &framework.PaginationDeclaration{},
		Exposure:   &framework.ExposureDeclaration{},
		Name:       "notes",
		Scope:      &framework.ScopeDeclaration{OwnerField: "user_id"},
		Fields:     []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	})
	mustNoErr(t, err, "RenderEntityRegistration")
	assertContains(t, reg, `OwnerField: "user_id"`)
}

func TestStubIdentSkipsBadMiddleware(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return nil, fmt.Errorf("offline") })
	bp := appspec.AppSpec{
		App:        appspec.AppSpecApp{Name: "app", Module: "m"},
		Entities:   []framework.EntityDeclaration{{Name: "tickets", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
		Screens:    []appspec.AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
		Middleware: []appspec.AppSpecNamedStub{{Name: "2bad"}},
	}
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("SECURITY: [stub-ident-guard-asymmetry] Middleware{Name:\"2bad\"} failed generate: %v", err)
	}
	for _, f := range files {
		assertNotContains(t, f.Content, "2badMiddleware")
	}
}

func TestWriteRootSymlinkReadRefused(t *testing.T) {
	writeRoot, outside := t.TempDir(), t.TempDir()
	mustWriteFile(t, filepath.Join(outside, "screen_x.go"), "package main")
	mustWriteFile(t, filepath.Join(outside, "main.go"), "entities.RegisterAll(")
	mustWriteFile(t, filepath.Join(outside, "retired.go"), "Code generated by gofastr. DO NOT EDIT.")
	mustWriteFile(t, filepath.Join(writeRoot, "real.go"), "entities.RegisterAll(")
	for link, target := range map[string]string{
		"main.go":          filepath.Join(outside, "main.go"),
		"linked":           outside,
		"resource_test.go": filepath.Join(outside, "retired.go"),
	} {
		mustNoErr(t, os.Symlink(target, filepath.Join(writeRoot, link)))
	}
	if fileExistsUnder(writeRoot, "main.go") || fileExistsUnder(writeRoot, "linked/screen_x.go") {
		t.Error("SECURITY: [generate-rootread] fileExistsUnder saw through symlink out of writeRoot")
	}
	if missingCallSite(writeRoot, "main.go", "mountGenerated(") || missingCallSite(writeRoot, "linked/main.go", "mountGenerated(") {
		t.Error("SECURITY: [generate-rootread] missingCallSite read through symlink out of writeRoot")
	}
	if edited := editedTargets([]GeneratedFile{{Name: "main.go", Content: "package main"}}, writeRoot, writeRoot); len(edited) != 0 {
		t.Errorf("SECURITY: [generate-rootread] editedTargets read through symlink: %v", edited)
	}
	if err := removeRetiredAppSpecFiles(writeRoot); err == nil {
		if _, lerr := os.Lstat(filepath.Join(writeRoot, "resource_test.go")); lerr != nil {
			t.Error("SECURITY: [generate-rootread] removeRetiredAppSpecFiles acted on symlinked file")
		}
	}
	if missingCallSite(writeRoot, "real.go", "entities.RegisterAll(") || !missingCallSite(writeRoot, "real.go", "mountGenerated(") {
		t.Error("control: missingCallSite mismatch on real.go")
	}
}

func assertGenerateJSONError(t *testing.T, run func()) {
	t.Helper()
	assertGenerateJSONErrorExit(t, 1, run)
}

func assertGenerateJSONErrorExit(t *testing.T, wantExit int, run func()) {
	t.Helper()
	code := 0
	output := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, run) })
	var document struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil || len(document.Errors) != 1 || document.Errors[0].Message == "" || code != wantExit {
		t.Fatalf("exit=%d (want %d), error=%v, stdout=%s", code, wantExit, err, output)
	}
}

func jsonExtension(t *testing.T, diagnostic string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	command := clitest.WriteReportExtension(t, dir, "")
	var argv []string
	mustNoErr(t, json.Unmarshal([]byte(command), &argv))
	script := argv[len(argv)-1]
	content := mustReadFile(t, script)
	if diagnostic != "" {
		content = strings.ReplaceAll(content, `{"files":`, `{"diagnostics":[{"severity":"`+diagnostic+`","message":"extension notice"}],"files":`)
		mustWriteFile(t, script, content)
	}
	mustWriteFile(t, "input.json", `{}`)
	writeCodegenConfig(t, dir, "    - name: custom/report\n      extension: report\n      source:\n        type: json_file\n        path: input.json\n  extensions:\n    - name: report\n      command: "+command+"\n")
	return dir
}

func TestGenerateFailuresAreJSON(t *testing.T) {
	for _, command := range []struct {
		name string
		run  func()
	}{
		{"project", func() { GenerateProject([]string{"--json"}) }},
		{"app", func() { RunGenerateApp([]string{"missing.yml", "--json"}) }},
		{"sdk", func() { RunGenerateSDK([]string{"--json"}) }},
		{"cli", func() { RunGenerateCLI([]string{"--json"}) }},
		{"openapi", func() { RunGenerateCLI([]string{"--from-openapi=missing.json", "--json"}) }},
		{"screen", func() { GenerateScaffoldScreen([]string{"report", "--from-a11y=missing.txt", "--json"}) }},
	} {
		t.Run(command.name, func(t *testing.T) {
			clitest.CovT_chdir(t, t.TempDir())
			assertGenerateJSONError(t, command.run)
		})
	}
}

func TestGenerateWriteFailureIsJSON(t *testing.T) {
	dir := jsonExtension(t, "")
	mustWriteFile(t, filepath.Join(dir, "gen"), "not a directory")
	assertGenerateJSONError(t, func() { GenerateProject([]string{"--config=gofastr.settings.yml", "--no-clean", "--json"}) })
}

func TestGenerateRebuildFailureIsOneJSON(t *testing.T) {
	dir := jsonExtension(t, "")
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/jsonfail\n\ngo 1.26\n")
	mustWriteFile(t, filepath.Join(dir, "entities", "broken.go"), "not valid Go")
	mustWriteFile(t, filepath.Join(dir, appClientPath), "package client\n")
	assertGenerateJSONError(t, func() { GenerateProject([]string{"--config=gofastr.settings.yml", "--json"}) })
	assertPathExists(t, filepath.Join(dir, "gen", "report.go"))
}

func TestSDKWriteFailureIsJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	mustWriteFile(t, "go.mod", "module example.com/jsonsdk\n\ngo 1.26\n")
	mustWriteFile(t, "app.yml", addTestAppSpec("example.com/jsonsdk"))
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, func() { RunGenerateApp([]string{"app.yml", "--json"}) }) })
	mustWriteFile(t, "sdk-output", "not a directory")
	assertGenerateJSONError(t, func() { RunGenerateSDK([]string{"--out=sdk-output", "--json"}) })
}

func TestAppConflictIsOneJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	mustWriteFile(t, "go.mod", "module example.com/jsonconflict\n\ngo 1.26\n")
	mustWriteFile(t, "app.yml", addTestAppSpec("example.com/jsonconflict"))
	run := func() { RunGenerateApp([]string{"app.yml", "--json"}) }
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	assertGenerateJSONError(t, run)
}

func TestAddEndpointWriteFailureIsJSON(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() {
		clitest.CovT_capExit(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, json: true}) })
	})
	mustNoErr(t, os.Mkdir(filepath.Join(dir, AppEndpointsPath), 0o700))
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, "endpoints:\n  - name: publish_post\n    entity: posts\n    method: POST\n    path: \"{id}/publish\"\n    handler: entities/posts_endpoints.go#PublishPost\n")
	assertGenerateJSONError(t, func() { RunGenerateApp([]string{fragment, "--add", "--json"}) })
}

func TestGenerateFlagsAreJSON(t *testing.T) {
	for _, command := range []struct {
		name string
		run  func([]string)
		exit int
	}{
		{"project", GenerateProject, 2},
		{"app", RunGenerateApp, 2},
		{"entity", GenerateScaffoldEntity, 2},
		{"screen", GenerateScaffoldScreen, 2},
		{"sdk", RunGenerateSDK, 2},
		{"cli", RunGenerateCLI, 2},
		{"client", RunGenerateClient, 2},
		{"endpoints", runGenerateEndpoints, 2},
		{"styles", runGenerateStyles, 2},
		{"package", runGeneratePackage, 2},
	} {
		t.Run(command.name, func(t *testing.T) {
			for _, args := range [][]string{{"--json", "--bogus"}, {"--invalid=1", "--json"}} {
				assertGenerateJSONErrorExit(t, command.exit, func() { command.run(args) })
			}
		})
	}
}

func TestGenerateMissingArgsAreJSON(t *testing.T) {
	for _, run := range []func([]string){GenerateScaffoldEntity, GenerateScaffoldScreen} {
		for _, args := range [][]string{{"--out", "--json"}, {"--json"}, {"--from-a11y=", "--json"}} {
			assertGenerateJSONErrorExit(t, 2, func() { run(args) })
		}
	}
}

func TestPackageArgErrorsAreJSON(t *testing.T) {
	for _, args := range [][]string{{"--json"}, {"siteheader", "--json"}, {"--out", "--json"}} {
		assertGenerateJSONErrorExit(t, 2, func() { runGeneratePackage(args) })
	}
}

func TestGenerateNoticesKeepJSON(t *testing.T) {
	for _, severity := range []string{"warning", "info", "ERROR"} {
		t.Run(severity, func(t *testing.T) {
			jsonExtension(t, severity)
			run := func() { GenerateProject([]string{"--config=gofastr.settings.yml", "--dry-run", "--json"}) }
			if severity == "ERROR" {
				assertGenerateJSONError(t, run)
				return
			}
			output := clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
			if !json.Valid([]byte(output)) {
				t.Fatalf("notice corrupted JSON: %s", output)
			}
		})
	}
}

func TestGenerateEditedOutputKeepsJSON(t *testing.T) {
	dir := jsonExtension(t, "")
	run := func() { GenerateProject([]string{"--config=gofastr.settings.yml", "--json"}) }
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	mustWriteFile(t, filepath.Join(dir, "gen", "report.go"), "package reports\n// edited\n")
	output := clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	if !json.Valid([]byte(output)) {
		t.Fatalf("edit warning corrupted JSON: %s", output)
	}
}

func TestJSONRefusesStylesBeforeWrites(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	writeCodegenConfig(t, dir, "    - name: styles\n")
	assertGenerateJSONError(t, func() { GenerateProject([]string{"--json"}) })
}

func TestForcedAppEditsKeepJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	mustWriteFile(t, "go.mod", "module example.com/jsonnotice\n\ngo 1.26\n")
	mustWriteFile(t, "app.yml", addTestAppSpec("example.com/jsonnotice"))
	run := func() { RunGenerateApp([]string{"app.yml", "--force", "--json"}) }
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	mustWriteFile(t, "main.go", "package main\n// edited\n")
	output := clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	if !json.Valid([]byte(output)) {
		t.Fatalf("force warning corrupted JSON: %s", output)
	}
}

func TestSDKEditsKeepJSON(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	mustWriteFile(t, "go.mod", "module example.com/jsonnotice\n\ngo 1.26\n")
	mustWriteFile(t, "app.yml", addTestAppSpec("example.com/jsonnotice"))
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, func() { RunGenerateApp([]string{"app.yml", "--json"}) }) })
	run := func() { RunGenerateSDK([]string{"--out=sdk-output", "--json"}) }
	clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	clientPath := filepath.Join("sdk-output", "go", "client.go")
	client := mustReadFile(t, clientPath)
	mustWriteFile(t, clientPath, client+"\n// edited\n")
	output := clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, run) })
	if !json.Valid([]byte(output)) {
		t.Fatalf("SDK edit warning corrupted JSON: %s", output)
	}
}

func TestCodegenJSONPathsIncludeOutput(t *testing.T) {
	outputDirs := []string{"gen", "generated/reports with spaces"}
	if runtime.GOOS != "windows" {
		outputDirs = append(outputDirs, "generated/report\x1b", "generated/report\u202e", "generated/report\u0085", "generated/report\u200b")
	}
	for _, outputDir := range outputDirs {
		t.Run(outputDir+"/write", func(t *testing.T) { checkCodegenJSONPathCase(t, outputDir, false) })
		t.Run(outputDir+"/dry", func(t *testing.T) { checkCodegenJSONPathCase(t, outputDir, true) })
	}
}

func checkCodegenJSONPathCase(t *testing.T, outputDir string, dryRun bool) {
	t.Helper()
	dir := jsonExtension(t, "")
	args := []string{"--config=gofastr.settings.yml", "--json", "--out=" + outputDir}
	if dryRun {
		args = append(args, "--dry-run")
	}
	output := clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, func() { GenerateProject(args) }) })
	var document struct{ Files []struct{ Path string } }
	mustNoErr(t, json.Unmarshal([]byte(output), &document))
	want := filepath.Join(outputDir, "report.go")
	if len(document.Files) != 1 || document.Files[0].Path != want {
		t.Fatalf("reported %s, want %s", output, want)
	}
	if !dryRun {
		assertPathExists(t, filepath.Join(dir, document.Files[0].Path))
	}
}

func TestE2ESkipsUnfillableConstraints(t *testing.T) {
	t.Parallel()
	for _, field := range []framework.FieldDeclaration{
		{Name: "value", Type: "int", Required: true, Min: new(float64(10))},
		{Name: "value", Type: "float", Required: true, Max: new(float64(-1))},
		{Name: "value", Type: "string", Required: true, Min: new(float64(20))},
		{Name: "value", Type: "string", Required: true, Pattern: "^[A-Z]{4}$"},
	} {
		specification := appspec.AppSpec{Entities: []framework.EntityDeclaration{
			{Name: "alpha", Fields: []framework.FieldDeclaration{field}},
			{Name: "beta", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}},
		}, Screens: []appspec.AppSpecScreen{
			{Name: "alpha", Route: "/alpha", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "alpha", Create: true}}},
			{Name: "beta", Route: "/beta", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "beta", Create: true}}},
		}}
		if target, found := appSpecE2EWritableTarget(specification); !found || target.entity != "beta" {
			t.Errorf("constrained %s picked invalid synthetic target: %+v, %v", field.Type, target, found)
		}
	}
}

func TestE2EHomeCheckNeedsHomeScreen(t *testing.T) {
	t.Parallel()
	const home = `e2eDo(t, e2eClient, "GET", base+"/", "")`
	screen := func(name, route string) appspec.AppSpecScreen {
		return appspec.AppSpecScreen{Name: name, Route: route, Title: name, Body: []appspec.AppSpecBlock{{Type: "heading", Text: name}}}
	}
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Desk", Module: "example.com/desk", DBDriver: "sqlite", DBURL: "desk.db"}}
	bp.Screens = []appspec.AppSpecScreen{screen("tickets", "/tickets"), screen("stats", "/stats")}
	assertNotContains(t, renderAppSpecE2ETest(bp), home)
	bp.Screens = append(bp.Screens, screen("home", "/"))
	assertContains(t, renderAppSpecE2ETest(bp), home)
}

func TestE2EHomeCheckLooksForTheEscapedBrand(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: `Ben & Jerry's "Best"`, Module: "example.com/ben", DBDriver: "sqlite", DBURL: "ben.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{{Type: "heading", Text: "Home"}}}},
	}
	const want = `strings.Contains(body, "Ben &amp; Jerry&#39;s &quot;Best&quot;")`
	if e2e := renderAppSpecE2ETest(bp); strings.Count(e2e, want) != 2 {
		t.Errorf("home check did not match escaped brand twice:\n%s", e2e)
	}
}

func TestE2EExpects403ForRoleAdminLacks(t *testing.T) {
	t.Parallel()
	bp := authBaseSpec("")
	bp.Screens = append(bp.Screens,
		appspec.AppSpecScreen{Name: "editor", Route: "/editor", Layout: "app", Access: appspec.AppSpecAccess{Auth: true, Role: "editor"}, Body: []appspec.AppSpecBlock{{Kind: "text", Text: "ed"}}},
		appspec.AppSpecScreen{Name: "staff", Route: "/staff", Layout: "app", Access: appspec.AppSpecAccess{Auth: true, Role: "admin"}, Body: []appspec.AppSpecBlock{{Kind: "text", Text: "st"}}},
	)
	assertContains(t, renderAppSpecE2ETest(bp),
		"for _, p := range []string{\"/dashboard\", \"/staff\"} {\n\t\tif code, body := e2eDo(t, client, \"GET\", base+p, \"\"); code != http.StatusOK {",
		"for _, p := range []string{\"/editor\"} {\n\t\tif code, _ := e2eDo(t, client, \"GET\", base+p, \"\"); code != http.StatusForbidden {",
	)
}

func TestEmittedE2ERedProbesBounded(t *testing.T) {
	src := e2eTestGo(t, "sqlite")
	assertContains(t, src, "e2eWaitReady", "e2eDo(", "Timeout:")
	assertNotContains(t, src, "http.Get(", "http.Post(", "http.DefaultClient")
}
