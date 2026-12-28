package appgen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/codegen"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestRegisterEmitsAccessLiteral(t *testing.T) {
	t.Parallel()
	files := mustRenderEntities(t, []framework.EntityDeclaration{{
		Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "posts",
		Exposure: &framework.ExposureDeclaration{Access: &entity.AccessDeclaration{Read: "posts:read", Delete: "posts:admin"}},
		Fields:   []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}})
	assertFileContains(t, files, "posts.go", `Access: framework.AccessControl{Read: "posts:read", Delete: "posts:admin"},`)
}

func TestAccessAppSpecRendersAccessLiteral(t *testing.T) {
	t.Parallel()
	files := mustRenderAppSpecFiles(t, mustLoadAppSpec(t, clitest.AccessAppSpecYAML()))
	for _, file := range files {
		if strings.Contains(file.Content, "Access: framework.AccessControl{") {
			return
		}
	}
	t.Fatal("no generated file carries the Access literal")
}

const addProjectSpec = `app:
  name: AddTest
  module: example.com/addtest
  api_prefix: v1
  db:
    driver: sqlite
    url: file:test.db
  auth:
    enabled: true
    dev_mode: true
    base_path: /account
entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: signin
    route: /signin
    body:
      - kind: login_form
`

var addShellProjectSpec = strings.Replace(addProjectSpec, "screens:\n",
	"nav:\n  - label: Home\n    href: /home\nscreens:\n  - name: home\n    route: /home\n    layout: app\n  - name: dash\n    route: /dash\n    access:\n      auth: true\n", 1)

func addFragmentScreen(t *testing.T, project, screens, file string) string {
	t.Helper()
	dir, spec := clitest.AddSetup(t, project)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, "screens:\n"+screens)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true}) })
	return mustReadFile(t, filepath.Join(dir, file))
}

func TestAddedScreenUsesProjectAPIPrefix(t *testing.T) {
	for _, tc := range []struct{ name, screen, file, want string }{
		{"form", "  - name: new_post\n    route: /posts/write\n    title: Write\n    body:\n      - kind: entity_form\n        entity: posts\n        fields: [title]\n",
			"screen_new_post.go", `interactive.Post("/v1/posts")`},
		{"invalidation", "  - name: stats\n    route: /stats\n    title: Stats\n    body:\n      - kind: stat_card\n        props:\n          label: Posts\n          source:\n            entity: posts\n            agg: count\n",
			"screen_stats.go", `invalidateScreensOnWrite(fwApp, "/v1/posts"`},
		{"signup", "  - name: join\n    route: /join\n    body:\n      - kind: signup_form\n",
			"screen_join.go", `Action: "/account/register"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertContains(t, addFragmentScreen(t, addProjectSpec, tc.screen, tc.file), tc.want)
		})
	}
}

func TestAddedScreenMatchesFullGenerate(t *testing.T) {
	for _, tc := range []struct{ name, screen string }{
		{"join", "  - name: join\n    route: /join\n    body:\n      - kind: signup_form\n"},
		{"secret", "  - name: secret\n    route: /secret\n    access:\n      auth: true\n"},
		{"plain", "  - name: plain\n    route: /plain\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := "screen_" + tc.name + ".go"
			dir, spec := clitest.AddSetup(t, addShellProjectSpec+tc.screen)
			clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
			if added, full := addFragmentScreen(t, addShellProjectSpec, tc.screen, file), clitest.ReadFile(t, dir, file); added != full {
				t.Errorf("added %s differs from full generate.\nadded:\n%s\nfull:\n%s", file, added, full)
			}
		})
	}
}

func TestAddRefusesUndeclaredShellHelper(t *testing.T) {
	for _, tc := range []struct{ helper, screen string }{
		{"authPolicy", "  - name: secret\n    route: /secret\n    access:\n      auth: true\n"},
		{"marketingLayout", "  - name: secret\n    route: /secret\n    layout: marketing\n"},
	} {
		t.Run(tc.helper, func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addProjectSpec)
			clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
			fragment := filepath.Join(dir, "fragment.yml")
			mustWriteFile(t, fragment, "screens:\n"+tc.screen)
			code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true}) })
			if code != 1 || !strings.Contains(out, "mounts through "+tc.helper) || clitest.FileExists(dir, "screen_secret.go") {
				t.Errorf("add without %s: exit %d, out:\n%s", tc.helper, code, out)
			}
		})
	}
}

func TestAddFindsShellHelperOutsideAppGo(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addProjectSpec)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
	mustWriteFile(t, filepath.Join(dir, "policy.go"), "package main\n\nfunc authPolicy() {}\n")
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, "screens:\n  - name: secret\n    route: /secret\n    access:\n      auth: true\n")
	code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true}) })
	if code > 0 || !clitest.FileExists(dir, "screen_secret.go") {
		t.Errorf("add with authPolicy in policy.go exited %d:\n%s", code, out)
	}
}

func TestLowerFirst(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{{"", ""}, {"A", "a"}, {"Hello", "hello"}, {"XMLReader", "xMLReader"}} {
		if got := lowerFirst(c.in); got != c.want {
			t.Errorf("lowerFirst(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

var layoutProps = map[string]bool{"gap": true, "min": true, "align": true, "justify": true}

func TestCatalogTextPropsCoverGenerator(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "appspec_blocks.go", nil, 0)
	mustNoErr(t, err)
	var render *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "renderAppSpecCatalogBlock" {
			render = fn
		}
	}
	if render == nil {
		t.Fatal("renderAppSpecCatalogBlock not found in appspec_blocks.go")
	}
	checked := 0
	ast.Inspect(render.Body, func(n ast.Node) bool {
		if clause, ok := n.(*ast.CaseClause); ok {
			checked += checkCatalogCaseClauseProps(t, clause)
		}
		return true
	})
	if checked < 20 {
		t.Fatalf("checked %d kind/prop pairs; scan no longer reads renderAppSpecCatalogBlock", checked)
	}
}

func clauseCatalogKinds(clause *ast.CaseClause) []string {
	var kinds []string
	for _, e := range clause.List {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if k, _ := strconv.Unquote(lit.Value); appspec.AppSpecCatalogKind(k) {
				kinds = append(kinds, k)
			}
		}
	}
	return kinds
}

func checkCatalogCaseClauseProps(t *testing.T, clause *ast.CaseClause) int {
	t.Helper()
	kinds := clauseCatalogKinds(clause)
	checked := 0
	for _, stmt := range clause.Body {
		ast.Inspect(stmt, func(m ast.Node) bool {
			key, ok := appSpecPropCallKey(m)
			if !ok || layoutProps[key] {
				return true
			}
			for _, kind := range kinds {
				checked++
				if !slices.Contains(appspec.CatalogTextProps(kind), key) {
					t.Errorf("generator reads %s prop %q as text, missing from catalogTextProps", kind, key)
				}
			}
			return true
		})
	}
	return checked
}

func appSpecPropCallKey(n ast.Node) (string, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "AppSpecProp" {
		return "", false
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	if !ok {
		return "", false
	}
	key, err := strconv.Unquote(lit.Value)
	return key, err == nil
}

func TestRenderCLI_EnforcedStateLeavesChangeFlags(t *testing.T) {
	decl := framework.EntityDeclaration{
		Name: "invoices",
		Fields: []framework.FieldDeclaration{
			{Name: "number", Type: "string", Required: true},
			{Name: "status", Type: "enum", Values: []string{"draft", "open", "paid"}, Default: "draft"},
		},
		States: &framework.StatesConfig{Field: "status", Transitions: []framework.Transition{
			{Key: "issue", From: []string{"draft"}, To: "open"},
			{Key: "mark_paid", From: []string{"open"}, To: "paid"},
		}},
	}
	spec, err := buildCLISpec([]framework.EntityDeclaration{decl}, defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	inv := filesByName(RenderCLIFiles(spec))["invoices.gen.go"]
	assertContains(t, inv,
		`runCreateVerb("invoices create", "/invoices", invoicesMutationFields, args)`,
		`{flag: "status", wire: "status", kind: fieldString, usage: "status (enum) [draft|open|paid]"}`,
		`runUpdateVerb("invoices update", "/invoices", []string{"id"}, invoicesChangeFields, args)`,
		`runPatchVerb("invoices patch", "/invoices", []string{"id"}, invoicesChangeFields, args)`,
	)
	change := between(t, inv, "var invoicesChangeFields = []mutationField{", "}")
	assertNotContains(t, change, `{flag: "status"`)
	assertContains(t, change, `{flag: "number"`)
}

func TestCLIVerbsRefusalIsDeterministic(t *testing.T) {
	t.Parallel()
	opts := defaultCLIOptions()
	opts.verbs = "ghost1=list;ghost2=list;ghost3=list;ghost4=list"
	_, first := buildCLISpec(camelEntityDecls(), opts, "example.com/app/entities/client")
	if first == nil {
		t.Fatal("unknown entities accepted")
	}
	for range 64 {
		if _, err := buildCLISpec(camelEntityDecls(), opts, "example.com/app/entities/client"); err == nil || err.Error() != first.Error() {
			t.Fatalf("refusal changed between runs: %q then %v", first, err)
		}
	}
}

func TestYAMLScalarQuotesWhatYAMLReadsAsAnotherType(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"null", "Null", "true", "no", "y", "*", "", "1x", "a b", "a:b"} {
		if got := yamlScalar(v); got == v {
			t.Errorf("yamlScalar(%q) left it plain", v)
		}
	}
	for _, v := range []string{"mycli", "gen/cli", "api_v2", "a.b-c"} {
		if got := yamlScalar(v); got != v {
			t.Errorf("yamlScalar(%q) = %s, want plain", v, got)
		}
	}
}

var dtsExport = regexp.MustCompile(`(?m)^export (?:declare )?(?:class|interface|type|const|function|enum) ([A-Za-z_$][A-Za-z0-9_$]*)`)

func TestDTSRuntimeTypesListsEveryExport(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "posts", Table: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	ent := buildEntityModel(decl, nil)
	dts := filesByName(renderSDKJSFiles(sdkSpec{Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{ent}}))["client.d.ts"]
	if dts == "" {
		t.Fatal("renderSDKJSFiles wrote no client.d.ts")
	}
	var got []string
	for _, m := range dtsExport.FindAllStringSubmatch(dts, -1) {
		if !strings.HasPrefix(m[1], ent.Struct) && m[1] != jsResourceProp(ent)+"Fields" {
			got = append(got, m[1])
		}
	}
	slices.Sort(got)
	want := slices.Clone(dtsRuntimeTypes)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("dtsRuntimeTypes = %v, runtime block exports %v", want, got)
	}
}

func TestNoBlobEntityRefused(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "no_blob", Table: "no_blob", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	err := checkDTSTypeNames(sdkSpec{Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{buildEntityModel(decl, nil)}})
	assertErrContains(t, err, "checkDTSTypeNames", "NoBlob")
}

func TestRenderedEndpointsCarryMCPHints(t *testing.T) {
	t.Parallel()
	ep := func(name, method string, mcp bool, hints settings.EndpointHints) AppEndpoint {
		return AppEndpoint{
			Endpoint: settings.Endpoint{Name: name, Entity: "posts", Method: method, Path: name, Handler: "entities/posts.go#" + strings.ToUpper(name[:1]) + name[1:], MCP: mcp, Hints: hints},
			input:    "struct{}", output: "struct{}",
		}
	}
	src, err := renderAppEndpoints([]AppEndpoint{
		ep("lookup", "GET", true, settings.EndpointHints{}),
		ep("clear", "DELETE", true, settings.EndpointHints{Title: "Clear the cache", Destructive: settings.HintFalse}),
		ep("plain", "POST", false, settings.EndpointHints{}),
	})
	mustNoErr(t, err)
	assertContains(t, src, `"github.com/DonaldMurillo/gofastr/core/mcp"`)
	compact := strings.Join(strings.Fields(src), " ")
	for name, want := range map[string]string{
		"lookup": `MCPAnnotations: &mcp.Annotations{ ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false), }`,
		"clear":  `MCPAnnotations: &mcp.Annotations{ Title: "Clear the cache", ReadOnlyHint: mcp.Bool(false), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false), }`,
	} {
		block := compact[strings.Index(compact, `Name: "`+name+`"`):]
		assertContains(t, block[:strings.Index(block, "})")], want)
	}
	assertNotContains(t, compact[strings.Index(compact, `Name: "plain"`):], "MCPAnnotations")
	bare, err := renderAppEndpoints([]AppEndpoint{ep("plain", "POST", false, settings.EndpointHints{})})
	mustNoErr(t, err)
	assertNotContains(t, bare, "core/mcp")
}

func entitiesNamed(names ...string) string {
	var spec strings.Builder
	spec.WriteString("app:\n  name: AddTest\n  module: example.com/addtest\nentities:\n")
	for _, name := range names {
		spec.WriteString("  - name: " + name + "\n    fields:\n      - name: title\n        type: string\n")
	}
	return spec.String()
}

func entityRegistrations(t *testing.T, dir, goos, goarch string) int {
	t.Helper()
	target := build.Default
	target.GOOS, target.GOARCH = goos, goarch
	pkg, err := target.ImportDir(filepath.Join(dir, "entities"), 0)
	mustNoErr(t, err)
	n := 0
	for _, file := range pkg.GoFiles {
		n += strings.Count(clitest.ReadFile(t, dir, "entities/"+file), "app.Entity(")
	}
	return n
}

func TestEveryEntityFileIsBuilt(t *testing.T) {
	names := []string{"posts", "windows", "user_windows", "maintenance_linux_amd64", "scores_arm", "notes_test", "MobileIos"}
	dir, _ := generateBaseProject(t, entitiesNamed(names...))
	for _, target := range [][2]string{{"linux", "amd64"}, {"windows", "arm64"}, {"plan9", "386"}} {
		if got := entityRegistrations(t, dir, target[0], target[1]); got != len(names) {
			t.Errorf("%s/%s build registers %d of %d entities", target[0], target[1], got, len(names))
		}
	}
	for _, kept := range []string{"entities/posts.go", "entities/windows.go"} {
		if !clitest.FileExists(dir, kept) {
			t.Errorf("%s is gone", kept)
		}
	}
	bp, err := PackReadEntities(dir)
	if err != nil || len(bp) != len(names) {
		t.Errorf("pack reads back %d of %d entities (err=%v)", len(bp), len(names), err)
	}
}

func olderEntityFiles(t *testing.T, dir string) []string {
	t.Helper()
	older := []string{"entities/user_windows.go", "entities/notes_test.go"}
	for _, name := range older {
		from := filepath.Join(dir, strings.TrimSuffix(name, ".go")+"_.go")
		mustNoErr(t, os.Rename(from, filepath.Join(dir, name)))
	}
	return older
}

func TestAddKeepsAnOlderEntityFile(t *testing.T) {
	dir, spec := generateBaseProject(t, entitiesNamed("posts", "user_windows", "notes_test"))
	older := olderEntityFiles(t, dir)
	out := generationRun(t, GenerateOptions{Spec: spec, add: true})
	for _, name := range older {
		safe := strings.TrimSuffix(name, ".go") + "_.go"
		if clitest.FileExists(dir, safe) {
			t.Errorf("--add wrote %s beside %s", safe, name)
		}
		assertContains(t, out, "Rename it to "+safe)
	}
	assertContains(t, generationRun(t, GenerateOptions{Spec: spec, add: true, json: true}), `"entities/notes_test.go"`)
}

func TestForceReplacesAnOlderEntityFile(t *testing.T) {
	dir, spec := generateBaseProject(t, entitiesNamed("posts", "user_windows", "notes_test"))
	older := olderEntityFiles(t, dir)
	mustWriteFile(t, filepath.Join(dir, older[0]), clitest.ReadFile(t, dir, older[0])+"\nfunc mine() {}\n")
	out := generationRun(t, GenerateOptions{Spec: spec, force: true})
	assertContains(t, out, older[0])
	assertNotContains(t, out, older[1])
	for _, name := range older {
		if clitest.FileExists(dir, name) {
			t.Errorf("--force left %s behind", name)
		}
	}
	if got := entityRegistrations(t, dir, "windows", "amd64"); got != 3 {
		t.Errorf("windows build registers %d entities, want 3", got)
	}
}

func TestHandWrittenTestIsNoOlderEntityFile(t *testing.T) {
	for name, source := range map[string]string{
		"in the package":          "package entities\n\nimport \"testing\"\n\nfunc TestNotes(t *testing.T) {}\n",
		"outside, same type name": "package entities_test\n\nimport \"testing\"\n\ntype NotesTest struct{ title string }\n\nfunc TestNotes(t *testing.T) { _ = NotesTest{} }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, spec := generateBaseProject(t, entitiesNamed("notes", "notes_test"))
			mustWriteFile(t, filepath.Join(dir, "entities", "notes_test.go"), source)
			generationRun(t, GenerateOptions{Spec: spec, force: true})
			if !clitest.FileExists(dir, "entities/notes_test.go") {
				t.Error("--force deleted a hand-written test")
			}
			mustNoErr(t, os.Remove(filepath.Join(dir, "entities", "notes_test_.go")))
			generationRun(t, GenerateOptions{Spec: spec, add: true})
			if !clitest.FileExists(dir, "entities/notes_test.go") {
				t.Error("--add took a hand-written test for the entity's file")
			}
		})
	}
}

const listDrawsEntities = `
app:
  name: Demo
  module: example.com/demo
entities:
  - name: posts
    crud: true
    public: true
    display:
      fields:
        internal_note:
          omit: true
    fields:
      - name: title
        type: string
      - name: author_name
        type: string
      - name: is_featured
        type: bool
      - name: meta
        type: json
      - name: internal_note
        type: string
      - name: secret
        type: string
        hidden: true
screens:
  - name: home
    route: /
    body:
      - kind: entity_list
        entity: posts
`

func renderGeneratedList(t *testing.T, listKeys string) (loadErr error, expr, html, logs string) {
	t.Helper()
	node, err := coreyaml.Parse(listDrawsEntities + listKeys)
	mustNoErr(t, err, "parse")
	bp, err := appspec.DecodeAppSpec(node)
	if err != nil {
		return err, "", "", ""
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		return err, "", "", ""
	}
	files, err := RenderAppSpecCode(bp)
	if err != nil {
		return err, "", "", ""
	}
	for _, f := range files {
		if m := regexp.MustCompile(`appUI\.List\([^\n]*`).FindString(f.Content); m != "" {
			expr = m
		}
	}
	if expr == "" {
		t.Fatal("generator emitted no appUI.List chain")
	}
	b := replayListChain(newListDrawsUI(t, bp).List("posts"), expr)
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	ctx := appui.WithRequest(context.Background(), httptest.NewRequest("GET", "/", nil))
	return nil, expr, string(b.RenderCtx(ctx)), strings.TrimSpace(buf.String())
}

func newListDrawsUI(t *testing.T, bp appspec.AppSpec) *entityui.UI {
	t.Helper()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	for _, decl := range bp.Entities {
		cfg, err := decl.Config()
		mustNoErr(t, err)
		app.Entity(decl.Name, cfg)
	}
	mustNoErr(t, framework.AutoMigrate(db, app.Registry), "automigrate")
	ui := app.EntityUI(entityui.Extensions{})
	h, err := app.CrudHandler("posts")
	mustNoErr(t, err)
	if _, err := h.CreateOne(context.Background(), map[string]any{"title": "Hello row", "authorName": "Ann", "isFeatured": true, "meta": 5}); err != nil {
		t.Fatalf("seed row: %v", err)
	}
	return ui
}

func replayListChain(b *entityui.ListBuilder, expr string) *entityui.ListBuilder {
	if m := regexp.MustCompile(`\.Columns\(([^)]*)\)`).FindStringSubmatch(expr); m != nil {
		var cols []string
		for _, c := range strings.Split(m[1], ", ") {
			cols = append(cols, strings.Trim(c, `"`))
		}
		b = b.Columns(cols...)
	}
	if m := regexp.MustCompile(`\.Where\("([^"]*)", "([^"]*)"\)`).FindStringSubmatch(expr); m != nil {
		b = b.Where(m[1], m[2])
	}
	return b
}

func listDrew(html string) bool {
	return strings.Contains(html, "Hello row") && !strings.Contains(html, "fui-callout--danger")
}

func TestGeneratedEntityListDraws(t *testing.T) {
	for name, tc := range map[string]struct{ keys, chain string }{
		"declared names":    {"        fields: [title, author_name]\n", `.Columns("title", "author_name")`},
		"camelCase field":   {"        fields: [title, authorName]\n", `.Columns("title", "author_name")`},
		"generated id":      {"        fields: [id, title]\n", `.Columns("id", "title")`},
		"pinned":            {"        fields: [title]\n        filter: is_featured=true\n", `.Where("is_featured", "true")`},
		"pinned, camelCase": {"        fields: [title]\n        filter: isFeatured=true\n", `.Where("is_featured", "true")`},
	} {
		t.Run(name, func(t *testing.T) {
			loadErr, expr, html, logs := renderGeneratedList(t, tc.keys)
			if loadErr != nil {
				t.Fatalf("load refused list: %v", loadErr)
			}
			assertContains(t, expr, tc.chain)
			if !listDrew(html) {
				t.Fatalf("list never draws.\n  generated: %s\n  entityui:  %s", expr, logs)
			}
		})
	}
}

func TestEntityListThatCannotDrawIsRefusedAtLoad(t *testing.T) {
	for name, tc := range map[string]struct{ keys, want string }{
		"hidden field":         {"        fields: [title, secret]\n", "hidden"},
		"omitted field":        {"        fields: [title, internal_note]\n", "omitted"},
		"repeated field":       {"        fields: [title, title]\n", "twice"},
		"repeated, camelCase":  {"        fields: [author_name, authorName]\n", "twice"},
		"pin on a json column": {"        fields: [title]\n        filter: meta=5\n", "json"},
	} {
		t.Run(name, func(t *testing.T) {
			loadErr, _, _, _ := renderGeneratedList(t, tc.keys)
			assertErrContains(t, loadErr, name, tc.want, "entity_list")
		})
	}
}

func TestEntityListFilterEmitsWhere(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "D", Module: "ex.com/d"},
		Entities: []framework.EntityDeclaration{{Name: "projects", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "featured", Type: "bool"}}}},
		Screens:  []appspec.AppSpecScreen{{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "projects", Fields: []string{"title"}, Filter: "featured=true"}}}},
	}
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err, "render")
	var src strings.Builder
	for _, f := range files {
		src.WriteString(f.Content)
	}
	assertContains(t, src.String(), `.Where("featured", "true")`)
}

func TestGeneratedEntityLLMMDConfig(t *testing.T) {
	for _, value := range []string{"", "false", "true"} {
		t.Run("value="+value, func(t *testing.T) {
			src := "app:\n  name: Demo\n  module: example.com/demo\n"
			if value != "" {
				src += "  entity_llm_md: " + value + "\n"
			}
			spec, err := covT_decode(t, src)
			mustNoErr(t, err)
			file, err := parser.ParseFile(token.NewFileSet(), "main.go", RenderAppSpecMain(spec), 0)
			mustNoErr(t, err)
			lits := findAppConfigLits(file)
			if len(lits) != 1 {
				t.Fatalf("generated %d AppConfig literals, want 1", len(lits))
			}
			verifyAppConfigNoLLMMD(t, lits[0], value)
		})
	}
}

func findAppConfigLits(file *ast.File) []*ast.CompositeLit {
	var lits []*ast.CompositeLit
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if typ, ok := lit.Type.(*ast.SelectorExpr); ok && typ.Sel.Name == "AppConfig" {
				lits = append(lits, lit)
			}
		}
		return true
	})
	return lits
}

func verifyAppConfigNoLLMMD(t *testing.T, lit *ast.CompositeLit, value string) {
	t.Helper()
	found := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "NoLLMMD" {
			found = true
			want := "false"
			if value == "false" {
				want = "true"
			}
			if got, ok := kv.Value.(*ast.Ident); !ok || got.Name != want {
				t.Errorf("NoLLMMD = %v, want %s", kv.Value, want)
			}
		}
	}
	if found != (value != "") {
		t.Errorf("NoLLMMD present = %v for setting %q", found, value)
	}
}

func camelEntityDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{{
		Name:      "BlogPost",
		Fields:    []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		Endpoints: []framework.Endpoint{{Name: "publish", Method: "POST", Path: "{id}/publish", SDK: true}},
	}}
}

func TestCamelEntityUsesSnakeRoute(t *testing.T) {
	t.Parallel()
	decls := camelEntityDecls()
	if got := buildEntityModel(decls[0], nil).Table; got != "blog_post" {
		t.Errorf("entity model table = %q, want blog_post", got)
	}
	if got := endpointRoute(decls[0]); got != "blog_post" {
		t.Errorf("endpoint route = %q, want blog_post", got)
	}
	client := renderClient(decls)
	assertContains(t, client, `"/blog_post"`)
	assertNotContains(t, client, `"/BlogPost`)
	spec, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	var cliOut strings.Builder
	for _, f := range RenderCLIFiles(spec) {
		cliOut.WriteString(f.Content)
	}
	assertContains(t, cliOut.String(), `"/blog_post"`)
	assertNotContains(t, cliOut.String(), `"/BlogPost"`)
}

func TestExposureReaderDeclarationReachesTheConfig(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, "\napp:\n  name: Headless\nentities:\n  - name: ledger\n    exposure:\n      crud: false\n      reader: true\n    fields:\n      - name: title\n        type: string\n")
	decl := bp.Entities[0]
	if cfg, err := decl.Config(); err != nil || !cfg.Exposure.Reader {
		t.Fatalf("YAML exposure.reader: Config() = %+v, %v", cfg.Exposure, err)
	}
	generated, err := RenderEntityRegistration(decl)
	mustNoErr(t, err)
	assertContains(t, generated, "Reader: true")
	for _, raw := range []string{
		`{"name":"ledger","exposure":{"crud":false,"reader":true},"fields":[{"name":"title","type":"string"}]}`,
		`{"name":"ledger","crud":false,"reader":true,"fields":[{"name":"title","type":"string"}]}`,
	} {
		var jd entity.EntityDeclaration
		mustNoErr(t, json.Unmarshal([]byte(raw), &jd))
		if cfg, err := jd.Config(); err != nil || !cfg.Exposure.Reader {
			t.Fatalf("JSON reader: Config() = %+v, %v", cfg.Exposure, err)
		}
	}
}

func noQueryGeneratorFixture() (framework.EntityDeclaration, cliEntity) {
	decl := framework.EntityDeclaration{
		Name:   "cards",
		Table:  "cards",
		Fields: []framework.FieldDeclaration{{Name: "number", Type: "string", NoQuery: true}, {Name: "title", Type: "string"}},
	}
	return decl, buildEntityModel(decl, []string{"list"})
}

func TestEntityModelPreservesNoQueryAndSuppressesFilterKinds(t *testing.T) {
	_, model := noQueryGeneratorFixture()
	if len(model.Fields) != 2 || !model.Fields[0].NoQuery || len(model.Fields[0].FilterOps) != 0 {
		t.Fatalf("unexpected model fields: %+v", model.Fields)
	}
}

func TestCLIListRendererOmitsNoQueryFlagsAndForwarding(t *testing.T) {
	_, model := noQueryGeneratorFixture()
	var source strings.Builder
	renderCLIListTables(&source, model)
	assertNotContains(t, source.String(), `{flag: "number"`, `{flag: "number-like"`)
	assertContains(t, source.String(), `{flag: "title"`)
}

func TestSDKJSFieldConstantsOmitNoQueryFields(t *testing.T) {
	decl, model := noQueryGeneratorFixture()
	var js, dts strings.Builder
	writeJSEntity(&js, &dts, decl, model, []framework.EntityDeclaration{decl})
	assertNotContains(t, js.String(), `"number": "number"`)
	assertContains(t, js.String(), `"title": "title"`)
}

func TestSDKJSReadmeExampleSkipsLeadingNoQueryField(t *testing.T) {
	decl, model := noQueryGeneratorFixture()
	got := renderSDKJSReadme(sdkSpec{App: "cards", SDKVersion: "test", GofastrVersion: "test", BaseURL: "https://example.test", Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{model}})
	assertNotContains(t, got, "Fields.number")
	assertContains(t, got, "Fields.title")
}

func TestSDKGoReadmeExampleSkipsLeadingNoQueryField(t *testing.T) {
	decl, model := noQueryGeneratorFixture()
	got := renderSDKGoReadme(sdkSpec{App: "cards", SDKVersion: "test", GofastrVersion: "test", BaseURL: "https://example.test", Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{model}})
	assertNotContains(t, got, `params.Set("number"`)
	assertContains(t, got, `params.Set("title"`)
}

func TestTypedColumnRendererOmitsNoQueryFields(t *testing.T) {
	decl, _ := noQueryGeneratorFixture()
	got := renderEntityColumns(decl)
	assertNotContains(t, got, "CardsNumber")
	assertContains(t, got, "CardsTitle")
}

func TestGeneratedNoQueryResourceBehavior(t *testing.T) {
	clitest.VariantBuild(t)
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, "example.com/noquerytest")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir))
	bp, err := covT_decode(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: cards\n    route: /cards\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label, number]\n")
	mustNoErr(t, err)
	bp.App.Module, bp.App.OutputDir = "example.com/noquerytest", "gen"
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		mustWriteFile(t, filepath.Join(dir, "gen", file.Name), file.Content)
	}
	mustWriteFile(t, filepath.Join(dir, "gen", "noquery_resource_test.go"), `package main
import (
	"context"
	"database/sql"
	"strings"
	"testing"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)
func TestGeneratedNoQueryResourceBehavior(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil { t.Fatal(err) }
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE cards (id TEXT PRIMARY KEY, label TEXT, number TEXT); INSERT INTO cards VALUES ('c1','gold','4111')"); err != nil { t.Fatal(err) }
	fwApp := framework.NewApp(framework.WithDB(db))
	fwApp.Entity("cards", entity.EntityConfig{
		Fields: []schema.Field{{Name: "label", Type: schema.String}, {Name: "number", Type: schema.String, NoQuery: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	html := fwApp.EntityUI(appExtensions).List("cards").RenderCtx(context.Background()).String()
	if !strings.Contains(html, "4111") || strings.Contains(html, "sort=number") {
		t.Fatalf("unexpected NoQuery HTML: %s", html)
	}
}
`)
	cmd := exec.Command("go", "test", "-short", "-mod=mod", "-run", "TestGeneratedNoQueryResourceBehavior", "./gen")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated NoQuery resource test failed: %v\n%s", err, output)
	}
}

func TestNoQueryReachesGeneratedField(t *testing.T) {
	t.Parallel()
	literal, err := renderFieldLiteral(framework.FieldDeclaration{Name: "card", Type: "string", NoQuery: true})
	mustNoErr(t, err, "renderFieldLiteral")
	assertContains(t, literal, "NoQuery: true")
}

func TestNoQueryOmittedWhenUnset(t *testing.T) {
	t.Parallel()
	literal, err := renderFieldLiteral(framework.FieldDeclaration{Name: "title", Type: "string"})
	mustNoErr(t, err, "renderFieldLiteral")
	assertNotContains(t, literal, "NoQuery")
}

func TestNoQueryReachesGeneratedScreens(t *testing.T) {
	t.Parallel()
	bp, err := covT_decode(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: cards\n    route: /cards\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label, number]\n")
	mustNoErr(t, err, "decode")
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	assertFileContains(t, files, "screen_cards_crud.go", `appUI.List("cards").Columns("label", "number")`)
	assertFileNotContains(t, files, "screen_cards_crud.go", "NoQuery")
	assertFileContains(t, files, "entities/cards.go", "NoQuery: true")
}

func TestProjectAdminPathIgnoresOtherConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "app.go"), "package main\n")
	mustWriteFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {\n\tadminCfg := admin.Config{PathPrefix: \"/backoffice\", Title: appName}\n\tprinter := print.New(print.Config{PathPrefix: \"/print\"})\n\t_, _ = adminCfg, printer\n}\n")
	app, ok := projectRouteApp(dir)
	if !ok || !app.Admin.Enabled || app.Admin.Path != "/backoffice" {
		t.Fatalf("admin = %+v (ok=%v), want enabled at /backoffice", app.Admin, ok)
	}
}

func TestProjectBaseURLExplicitLocalhost(t *testing.T) {
	t.Parallel()
	for fallback, want := range map[string]string{
		`"http://localhost:8080"`: "http://localhost:8080",
		`"https://shop.example"`:  "https://shop.example",
		"devBaseURL":              "",
	} {
		dir := t.TempDir()
		mustWriteFile(t, filepath.Join(dir, "app.go"), "package main\n")
		mustWriteFile(t, filepath.Join(dir, "main.go"), "package main\nfunc appBaseURL() string {\n\treturn getEnv(\"APP_BASE_URL\", "+fallback+")\n}\n")
		app, ok := projectRouteApp(dir)
		if !ok || app.BaseURL != want {
			t.Errorf("fallback %s: BaseURL = %q (ok=%v), want %q", fallback, app.BaseURL, ok, want)
		}
	}
}

func TestMarkerVersionIsReleaseOrDev(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]string{
		"v0.92.0": "v0.92.0", "v0.92.0-rc.1": "v0.92.0-rc.1", "dev": "dev", "": "dev",
		"v0.91.1-0.20261019184220-15b42c88f694":       "dev",
		"v0.91.1-0.20261019184220-15b42c88f694+dirty": "dev",
		"v0.92.0+dirty": "dev",
	} {
		if got := MarkerVersion(v); got != want {
			t.Errorf("MarkerVersion(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestFileEdited(t *testing.T) {
	t.Parallel()
	stamped, err := codegen.Stamp("a.go", "package a\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	mustNoErr(t, err)
	if fileEdited("a.go", stamped, "package b\n") || !fileEdited("a.go", stamped+"// x\n", stamped) || !fileEdited("a.go", "package a\n", "package b\n") || fileEdited("a.go", "package a\n", "package a\n") {
		t.Error("fileEdited returned unexpected result")
	}
}

func TestGenerateStylesWarnsEditedOutput(t *testing.T) {
	for _, tc := range []struct{ gen, sheet string }{
		{"issuecard_style.gen.go", "issuecard.style.css"},
		{"ui/acme_tokens.gen.go", "ui/acme.tokens.css"},
	} {
		t.Run(tc.gen, func(t *testing.T) {
			dir, code, printed := runStylesCase(t, map[string]string{
				"issuecard.style.css": "", "ui.go": "", "ui/acme.tokens.css": acmeTokensFixture, "ui/ui.go": "package ui\n",
			}, "")
			assertStylesOK(t, code, printed)
			gen := filepath.Join(dir, filepath.FromSlash(tc.gen))
			mustWriteFile(t, gen, mustReadFile(t, gen)+"\n// hand edit\n")
			out := clitest.CovT_capStdout(t, func() { runGenerateStyles(nil) })
			assertContains(t, out, tc.gen+" was edited since `gofastr generate styles` wrote it", "Make the change in "+tc.sheet)
		})
	}
}

func TestGenerateConfigWarnsEditedOutput(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	files := codegen.NewFileSet()
	for _, p := range []string{"kept.txt", "edited.txt"} {
		mustNoErr(t, files.Add(codegen.GeneratedFile{Path: p, Content: "x\n"}))
	}
	mustNoErr(t, codegen.WriteFiles(files, codegen.WriteOptions{OutputRoot: "gen"}))
	mustWriteFile(t, filepath.Join("gen", "edited.txt"), "y\n")
	out := clitest.CovT_capStdout(t, func() { warnEditedOutputs(codegen.CodegenConfig{Output: "gen"}, files.All()) })
	assertContains(t, out, filepath.Join("gen", "edited.txt")+" was edited since")
	assertNotContains(t, out, "kept.txt")
	clean := false
	if out = clitest.CovT_capStdout(t, func() { warnEditedOutputs(codegen.CodegenConfig{Output: "gen", Clean: &clean}, nil) }); out != "" {
		t.Fatalf("unclean run warned:\n%s", out)
	}
}

func TestGenerateConfigRunWarnsEdited(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	mustNoErr(t, os.MkdirAll("tools", 0o700))
	extCmd := clitest.WriteReportExtension(t, filepath.Join(dir, "tools"), "")
	mustWriteFile(t, "input.json", `{"ok":true}`)
	writeCodegenConfig(t, dir, "    - name: custom/report\n      extension: report\n      source:\n        type: json_file\n        path: input.json\n  extensions:\n    - name: report\n      command: "+extCmd+"\n")
	assertContains(t, clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, func() { GenerateProject([]string{"--config=gofastr.settings.yml"}) }) }), "Generated 1 file(s)")
	mustWriteFile(t, filepath.Join("gen", "report.go"), "package reports\n// edited\n")
	assertContains(t, clitest.CovT_capStdout(t, func() { clitest.CovT_capExit(t, func() { GenerateProject([]string{"--config=gofastr.settings.yml"}) }) }), filepath.Join("gen", "report.go")+" was edited since the last `gofastr generate`")
}

func TestStampKeepsAnExistingMarker(t *testing.T) {
	t.Parallel()
	styled, err := stampFile("styles", "x.go", "package x\n")
	mustNoErr(t, err)
	restamped, err := stampFile("app", "x.go", styled)
	mustNoErr(t, err)
	if m, _, ok := codegen.ReadMarker("x.go", restamped); !ok || m.Generator != "styles" {
		t.Fatalf("app generator re-stamped styles file: %+v", m)
	}
}

func TestSettingsFileStaysUnmarked(t *testing.T) {
	t.Parallel()
	files, err := StampGeneratedFiles("app", []GeneratedFile{{Name: settings.FileName, Content: "endpoints: []\n"}, {Name: "main.go", Content: "package main\n"}})
	mustNoErr(t, err)
	if files[0].Content != "endpoints: []\n" {
		t.Errorf("settings file was stamped:\n%s", files[0].Content)
	}
	if _, _, ok := codegen.ReadMarker("main.go", files[1].Content); !ok {
		t.Errorf("main.go was not stamped:\n%s", files[1].Content)
	}
}

func nullableDecl() framework.EntityDeclaration {
	return framework.EntityDeclaration{
		Name:       "notes",
		PrimaryKey: []string{"code"},
		Fields: []framework.FieldDeclaration{
			{Name: "code", Type: "string", Required: true},
			{Name: "title", Type: "string", Required: true},
			{Name: "ref", Type: "string", AutoGenerate: "uuid"},
			{Name: "body", Type: "text"},
			{Name: "views", Type: "int", Default: 5},
			{Name: "pinned", Type: "bool"},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}, Default: "draft"},
			{Name: "meta", Type: "json"},
		},
	}
}

func TestModelOptionalScalarsArePointers(t *testing.T) {
	out := renderEntityModel(nullableDecl())
	assertContains(t, out,
		"\tCode string `json:\"code,omitempty\"`\n",
		"\tTitle string `json:\"title,omitempty\"`\n",
		"\tRef string `json:\"ref,omitempty\"`\n",
		"\tBody *string `json:\"body,omitempty\"`\n",
		"\tViews *int `json:\"views,omitempty\"`\n",
		"\tPinned *bool `json:\"pinned,omitempty\"`\n",
		"\tStatus *NotesStatusValue `json:\"status,omitempty\"`\n",
		"\tMeta any `json:\"meta,omitempty\"`\n",
	)
}

func TestClientReadOptionalScalarsArePointers(t *testing.T) {
	decl := nullableDecl()
	decl.Timestamps = new(false)
	read := between(t, renderClientEntity(decl, []framework.EntityDeclaration{decl}), "type Notes struct {", "}") + "\n"
	assertContains(t, read,
		"\tCode string `json:\"code,omitempty\"`\n",
		"\tTitle string `json:\"title,omitempty\"`\n",
		"\tRef string `json:\"ref,omitempty\"`\n",
		"\tBody *string `json:\"body,omitempty\"`\n",
		"\tViews *int `json:\"views,omitempty\"`\n",
		"\tPinned *bool `json:\"pinned,omitempty\"`\n",
		"\tStatus *string `json:\"status,omitempty\"`\n",
		"\tMeta any `json:\"meta,omitempty\"`\n",
	)
	assertNotContains(t, read, "\tMeta *any ")
}

func TestReadFieldTakesValue(t *testing.T) {
	decl := nullableDecl()
	for _, f := range decl.Fields {
		want := f.Name == "code" || f.Name == "title" || f.Name == "ref" || f.Name == "meta"
		if got := readFieldTakesValue(decl, f); got != want {
			t.Errorf("readFieldTakesValue(%s) = %v, want %v", f.Name, got, want)
		}
	}
	if !readFieldTakesValue(decl, framework.FieldDeclaration{Name: "created_at", Type: "timestamp", AutoGenerate: "timestamp"}) {
		t.Error("injected timestamp must take a value")
	}
}

func TestGeneratedE2ERejectsRecoveredRenderPanic(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := initLocalGoMod(t, dir, "local/renderprobe")
	mustNoErr(t, clitest.CopyGoSum(root, dir))
	mustWriteFile(t, filepath.Join(dir, "e2e_test.go"), renderAppSpecE2ETest(appspec.AppSpec{}))
	mustWriteFile(t, filepath.Join(dir, "main.go"), `package main
import (
 "fmt"
 "net"
 "net/http"
 "os"
 "strings"
 "github.com/DonaldMurillo/gofastr/core-ui/component"
 "github.com/DonaldMurillo/gofastr/core/render"
)
type brokenSidebar struct{}
func (brokenSidebar) Render() render.HTML { if os.Getenv("RENDER_PROBE_BROKEN") == "1" { panic("sidebar exploded") }; return "GoFastr" }
func (brokenSidebar) RenderError(error) render.HTML { return "GoFastr" }
func main() {
 http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
  html, _ := component.SafeRenderCtx(r.Context(), brokenSidebar{})
  fmt.Fprint(w, html, strings.Repeat("padding", 30))
 })
 ln, err := net.Listen("tcp", os.Getenv("PORT"))
 if err != nil { panic(err) }
 fmt.Printf("Now Listening: Podcasts server ready\nPID: %d\nListening: http://%s\n", os.Getpid(), ln.Addr())
 if err := http.Serve(ln, nil); err != nil { panic(err) }
}
`)
	for _, broken := range []string{"0", "1"} {
		cmd := exec.Command("go", "test", "-mod=mod", "-run", "^TestE2E$", "-count=1")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RENDER_PROBE_BROKEN="+broken, "GOFLAGS=-mod=mod")
		output, err := cmd.CombinedOutput()
		if broken == "0" && err != nil {
			t.Fatalf("healthy generated suite failed: %v\n%s", err, output)
		}
		if broken == "1" && (err == nil || !strings.Contains(string(output), "brokenSidebar: sidebar exploded")) {
			t.Fatalf("generated suite accepted recovered panic: %v\n%s", err, output)
		}
	}
}

func TestRewriteImportPrefixKeepsSiblings(t *testing.T) {
	t.Parallel()
	src := "package x\n\nimport (\n\t\"" + project.GofastrModule + "/battery/auth\"\n\t\"" + project.GofastrModule + "/battery/auth/oidc\"\n\t\"" + project.GofastrModule + "/battery/authz\"\n)\n\n// \"" + project.GofastrModule + "/battery/auth\" in a comment\n"
	got, changed, err := RewriteImportPrefix(src, project.GofastrModule+"/battery/auth", "example.com/app/auth")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	assertContains(t, got, `"example.com/app/auth"`, `"example.com/app/auth/oidc"`, `"`+project.GofastrModule+`/battery/authz"`, `// "`+project.GofastrModule+`/battery/auth" in a comment`)
}

func TestCheckUnmountOverlap(t *testing.T) {
	entries := []settings.Unmounted{{Source: project.GofastrModule + "/battery/auth", Path: "unmounted/battery/auth"}}
	for _, tc := range []struct {
		source, path string
		rewire       bool
		want         string
	}{
		{project.GofastrModule + "/battery/auth", "x", true, "already unmounted"},
		{project.GofastrModule + "/battery/auth/oidc", "x", true, "part of the unmounted copy"},
		{project.GofastrModule + "/battery", "x", true, "remount it first"},
		{project.GofastrModule + "/core/yaml", "unmounted/battery/auth/yaml", true, "overlaps"},
		{project.GofastrModule + "/battery/authz", "unmounted/battery/authz", true, ""},
		{project.GofastrModule + "/battery/auth", "beta/auth", false, ""},
		{project.GofastrModule + "/battery/auth", "unmounted/battery/auth/x", false, "overlaps"},
	} {
		err := CheckUnmountOverlap(settings.Unmounted{Source: tc.source, Path: tc.path}, entries, tc.rewire)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s at %s: err = %v, want %q", tc.source, tc.path, err, tc.want)
		}
	}
}

func TestPackageCopyRollbackRemovesSubdirs(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteTestModule(t, dir)
	clitest.CovT_chdir(t, dir)
	packageWriteFiles = func(files *codegen.FileSet, opts codegen.WriteOptions) error {
		if err := codegen.WriteFiles(files, opts); err != nil {
			return err
		}
		return errors.New("disk full")
	}
	t.Cleanup(func() { packageWriteFiles = codegen.WriteFiles })
	wd, _ := os.Getwd()
	tgt, err := ResolvePackageTarget("demo", "unmounted/demo", wd)
	mustNoErr(t, err)
	files := []GeneratedFile{{Name: "demo.go", Content: "package demo\n"}, {Name: "a/b/c.go", Content: "package b\n"}, {Name: "a/d.go", Content: "package a\n"}}
	_, err = WritePackageCopy(tgt, files)
	assertErrContains(t, err, "WritePackageCopy", "disk full")
	assertPathNotExists(t, filepath.Join(dir, "unmounted"))
}

func TestPackageCopyUndo(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteTestModule(t, dir)
	clitest.CovT_chdir(t, dir)
	wd, _ := os.Getwd()
	files := []GeneratedFile{{Name: "demo.go", Content: "package demo\n"}, {Name: "a/d.go", Content: "package a\n"}}
	tgt, err := ResolvePackageTarget("demo", "unmounted/battery/demo", wd)
	mustNoErr(t, err)
	undo, err := WritePackageCopy(tgt, files)
	mustNoErr(t, err)
	undo()
	assertPathNotExists(t, filepath.Join(dir, "unmounted"))
	mustNoErr(t, os.MkdirAll(filepath.Join(dir, "mine"), 0o755))
	tgt, err = ResolvePackageTarget("demo", "mine", wd)
	mustNoErr(t, err)
	if undo, err = WritePackageCopy(tgt, files); err != nil {
		t.Fatal(err)
	}
	undo()
	if entries, err := os.ReadDir(filepath.Join(dir, "mine")); err != nil || len(entries) != 0 {
		t.Errorf("undo altered existing dir: %v %v", entries, err)
	}
}

func TestUnmountHookImportCannotCollide(t *testing.T) {
	tree := UnmountTree{Source: project.GofastrModule + "/battery/demo", Version: "v0.91.0", Files: []PackageFile{{Name: "demo.go", Content: "package demo\n\nvar unmounted = 1\n"}}}
	files, err := BuildUnmountCopy(tree, "example.com/app/demo")
	mustNoErr(t, err)
	content := filesByName(files)[UnmountHookFile]
	if content == "" {
		t.Fatal("no root hook file")
	}
	hook, err := parser.ParseFile(token.NewFileSet(), UnmountHookFile, content, parser.ImportsOnly)
	mustNoErr(t, err)
	local := path.Base(UnmountRegistryImport)
	if hook.Imports[0].Name != nil {
		local = hook.Imports[0].Name.Name
	}
	if local == "unmounted" {
		t.Fatalf("hook imports registry as colliding %q", local)
	}
}

func TestMainBannerAfterBind(t *testing.T) {
	t.Parallel()
	out := RenderAppSpecMain(appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
	})
	assertNotContains(t, out, `fmt.Printf("Server starting at http://%s\n", addr)`)
	assertContains(t, out, "fwApp.OnReady(")
	if ready, start := strings.Index(out, "fwApp.OnReady("), strings.Index(out, "return fwApp, addr, nil"); start < 0 || start < ready {
		t.Fatal("OnReady must precede return fwApp, addr, nil")
	}
}

func TestModuleMismatchErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Module: "example.com/other"}}
	assertErrContains(t, ResolveAppSpecModule(&bp, dir), "ResolveAppSpecModule", "example.com/other", "example.com/app", "go.mod")
}

func TestModuleDerivedFromGoMod(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	bp := appspec.AppSpec{}
	if err := ResolveAppSpecModule(&bp, dir); err != nil || bp.App.Module != "example.com/app" {
		t.Fatalf("derived module = %q, err=%v", bp.App.Module, err)
	}
	sub := filepath.Join(dir, "svc", "api")
	mustNoErr(t, os.MkdirAll(sub, 0o755))
	bp = appspec.AppSpec{}
	if err := ResolveAppSpecModule(&bp, sub); err != nil || bp.App.Module != "example.com/app/svc/api" {
		t.Fatalf("subdir derived module = %q, err=%v", bp.App.Module, err)
	}
}

func TestModuleKeptWithoutGoMod(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Module: "example.com/standalone"}}
	if err := ResolveAppSpecModule(&bp, t.TempDir()); err != nil || bp.App.Module != "example.com/standalone" {
		t.Fatalf("module changed to %q (err=%v)", bp.App.Module, err)
	}
}

func TestGenerateModuleMismatchExits1(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), "app:\n  name: Demo\n  module: example.com/other\n")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", dryRun: true})
		})
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d\n%s", code, out)
	}
	assertContains(t, out, "example.com/app")
}

func stubBuildInfo(t *testing.T, info *debug.BuildInfo) {
	t.Helper()
	old := project.ReadBuildInfo
	project.ReadBuildInfo = func() (*debug.BuildInfo, bool) { return info, info != nil }
	t.Cleanup(func() { project.ReadBuildInfo = old })
}

func TestVersionReadsGoInstallBuildInfo(t *testing.T) {
	stubBuildInfo(t, &debug.BuildInfo{Path: project.GofastrModule + "/cmd/gofastr", Main: debug.Module{Path: project.GofastrModule, Version: "v0.87.0"}})
	if got := project.VersionLine(); !strings.HasPrefix(got, "GoFastr v0.87.0 ") {
		t.Fatalf("VersionLine() = %q", got)
	}
}

func TestVersionLdflagsWinOverBuildInfo(t *testing.T) {
	stubBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: project.GofastrModule, Version: "v0.1.0"}})
	old := cli.Version
	cli.Version = "v0.87.2"
	t.Cleanup(func() { cli.Version = old })
	if got := project.CliVersion(); got != "v0.87.2" {
		t.Fatalf("CliVersion() = %q, want v0.87.2", got)
	}
}

func TestVersionCheckoutBuildShowsCommit(t *testing.T) {
	stubBuildInfo(t, &debug.BuildInfo{
		Main:     debug.Module{Path: project.GofastrModule, Version: "(devel)"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "bdea4ca6d0123456789abcdef"}, {Key: "vcs.time", Value: "2026-10-12T15:00:00Z"}},
	})
	got := project.VersionLine()
	if !strings.HasPrefix(got, "GoFastr dev ") {
		t.Errorf("VersionLine() = %q, want dev", got)
	}
	assertContains(t, got, "commit: bdea4ca6d012,", "committed: 2026-10-12T15:00:00Z")
	assertNotContains(t, got, "built: 2026")
}

func TestVersionIgnoresForeignModule(t *testing.T) {
	stubBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: "example.com/app", Version: "v3.0.0"}})
	if got := project.CliVersion(); got != "dev" {
		t.Fatalf("CliVersion() = %q, want dev", got)
	}
}

type wireKeyPair struct{ server, wrong string }

func TestGeneratedWireKeysMatchServer(t *testing.T) {
	authors := framework.EntityDeclaration{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}}}
	posts := framework.EntityDeclaration{
		Name: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "Title", Type: "string"}, {Name: "_note", Type: "string"},
			{Name: "HTTPCode", Type: "int"}, {Name: "ok_field", Type: "string"},
			{Name: "Author_id", Type: "relation", To: "authors"},
		},
		Relations: []framework.Relation{{Type: framework.RelManyToOne, Name: "Writer", Entity: "authors", ForeignKey: []string{"Author_id"}}},
	}
	decls := []framework.EntityDeclaration{authors, posts}
	cfg, err := posts.Config()
	mustNoErr(t, err)
	h := framework.NewCrudHandler(framework.Define(posts.Name, cfg), nil)
	keys := collectWireKeyPairs(t, h, []string{"Title", "_note", "HTTPCode", "Author_id", "Writer"})
	if got := h.WireKey("ok_field"); got != "okField" {
		t.Fatalf("control: ok_field = %q, want okField", got)
	}
	spec, err := buildSDKSpec(decls, &SdkOptions{name: "app"})
	mustNoErr(t, err)
	sdk, err := renderSDKFiles(spec, []string{"go", "js"}, false)
	mustNoErr(t, err)
	sdkByName := filesByName(sdk)
	goSurfaces := map[string]string{
		"entity model":      renderEntityModel(posts),
		"repo write shapes": renderEntityWriteShapes(posts, decls),
		"typed client":      renderClientEntity(posts, decls),
		"Go SDK client":     sdkByName["go/client.go"],
	}
	for surface, src := range goSurfaces {
		assertGoSurfaceWireKeys(t, surface, src, keys)
	}
	dts := sdkByName["js/client.d.ts"]
	for _, k := range keys[:3] {
		assertContains(t, dts, "  "+k.server+"?:")
		assertNotContains(t, dts, "  "+k.wrong+"?:", "  "+k.wrong+":")
	}
}

func collectWireKeyPairs(t *testing.T, h *framework.CrudHandler, names []string) []wireKeyPair {
	t.Helper()
	var keys []wireKeyPair
	for _, name := range names {
		srv := h.WireKey(name)
		wrong := strings.ToLower(srv[:1]) + srv[1:]
		if srv == wrong {
			t.Fatalf("%s: server key %q is already lower-first", name, srv)
		}
		keys = append(keys, wireKeyPair{server: srv, wrong: wrong})
	}
	return keys
}

func assertGoSurfaceWireKeys(t *testing.T, surface, src string, keys []wireKeyPair) {
	t.Helper()
	for _, k := range keys {
		if k.server == "Writer" && surface != "entity model" {
			continue
		}
		assertContains(t, src, `json:"`+k.server)
		assertNotContains(t, src, `json:"`+k.wrong+`"`, `json:"`+k.wrong+`,`)
	}
}

func TestWireKeyMatchesCrudHandler(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "things", Fields: []framework.FieldDeclaration{{Name: "label", Type: "string"}}}
	cfg, err := decl.Config()
	mustNoErr(t, err)
	h := framework.NewCrudHandler(framework.Define(decl.Name, cfg), nil)
	for _, name := range []string{"label", "ok_field", "Title", "_note", "__proto__", "HTTPCode", "HTTP_server", "a__b", "x_", "a_1b", "already_camelCase", "line_2_total"} {
		if got, want := appspec.WireKey(name), h.WireKey(name); got != want {
			t.Errorf("WireKey(%q) = %q, server sends %q", name, got, want)
		}
	}
}
