package appgen

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestEmptyDeclarationGroupsEmitNothing(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		Scope: &fwentity.ScopeDeclaration{}, Exposure: &fwentity.ExposureDeclaration{ReadScope: &fwentity.ReadScopeDeclaration{}}}
	src, err := RenderEntityRegistration(decl)
	mustNoErr(t, err)
	assertNotContains(t, src, "Scope:", "Exposure:", "ReadScope:")
}

func TestAddedEntitiesContinueTheOrder(t *testing.T) {
	t.Parallel()
	files, err := renderGeneratedProjectWithOrder([]framework.EntityDeclaration{{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}}, 5)
	mustNoErr(t, err)
	assertFileContains(t, filesByName(files), entityFileName("notes"), "registrar{order: 5,")
}

func TestJSONFieldIsAnyJSONValue(t *testing.T) {
	t.Parallel()
	if got := goTypeForField("json"); got != "any" {
		t.Fatalf("goTypeForField(json) = %s, want any: an array or a number must decode", got)
	}
}

func TestDuplicateDeclsSeeStructFields(t *testing.T) {
	t.Parallel()
	src := "package client\n\ntype Notes struct{ UnmarshalJSON int }\n\nfunc (Notes) UnmarshalJSON([]byte) error { return nil }\n"
	if err := refuseDuplicateDecls([]GeneratedFile{{Name: "client/client.go", Content: src}}); err == nil {
		t.Fatal("a field and a method of one name on one type must be refused")
	}
}

func TestAddRebuildsClient(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, frag, addFragmentAppSpec())
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
	assertContains(t, clitest.ReadFile(t, dir, "entities/client/client.go"), "ListComments(", "ListPosts(")
}

func TestRefreshNeverCreatesTheClient(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	mustNoErr(t, os.Remove(filepath.Join(dir, appClientPath)))
	files, err := RefreshAppClient(dir, false, true)
	if err != nil || len(files) != 0 {
		t.Fatalf("refresh with no client: files=%v err=%v", files, err)
	}
	if AppClientPresent(dir) {
		t.Fatal("a refresh created entities/client/client.go")
	}
}

func TestGenerateClientUnknownFlagExitsTwo(t *testing.T) {
	expectExit(t, 2, func() { RunGenerateClient([]string{"--zzz-unknown-flag=1"}) })
}

func TestEndpointNameRefusesMoveKey(t *testing.T) {
	decl := statesFixtureDecls()[0]
	for _, name := range []string{"pay", "issue"} {
		assertErrContains(t, checkEndpointName(decl, name), name, "state move")
	}
	if err := checkEndpointName(decl, "refund"); err != nil {
		t.Errorf("refund: %v", err)
	}
}

func endpointDecls(ep framework.Endpoint) []framework.EntityDeclaration {
	decls := statesFixtureDecls()
	decls = append(decls, framework.EntityDeclaration{
		Name: "customers", Table: "customers",
		Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}},
	})
	ep.SDK = true
	decls[0].Endpoints = []framework.Endpoint{ep}
	return decls
}

func TestEndpointGenerationRefusals(t *testing.T) {
	ret := framework.Endpoint{Name: "best_customer", Method: "GET", Path: "best", Returns: "customers"}
	_, err := buildSDKSpec(endpointDecls(ret), &SdkOptions{only: []string{"invoices"}})
	assertErrContains(t, err, "sdk unselected entity", "selection leaves out")
	_, err = buildCLISpec(endpointDecls(ret), CliOptions{Binary: "shop", exclude: []string{"customers"}}, "x/client")
	assertErrContains(t, err, "cli unselected entity", "selection leaves out")
	if _, err := buildSDKSpec(endpointDecls(ret), &SdkOptions{}); err != nil {
		t.Errorf("sdk: a full selection: %v", err)
	}
	flagged := framework.Endpoint{Name: "fetch", Method: "GET", Path: "fetch", InputSchema: []schema.Field{{Name: "url", Type: schema.String}}}
	_, err = buildCLISpec(endpointDecls(flagged), CliOptions{Binary: "shop"}, "x/client")
	assertErrContains(t, err, "cli url input", "derives CLI flag --url")
	flagged.InputSchema[0].Name = "o"
	_, err = buildCLISpec(endpointDecls(flagged), CliOptions{Binary: "shop"}, "x/client")
	assertErrContains(t, err, "cli o input", "derives CLI flag --o")
	flagged.InputSchema[0].Name = "limit"
	if _, err := buildCLISpec(endpointDecls(flagged), CliOptions{Binary: "shop"}, "x/client"); err != nil {
		t.Errorf("cli: an input named limit: %v", err)
	}
	clash := framework.Endpoint{Name: "audit", Method: "POST", Path: "audit", InputSchema: []schema.Field{{Name: "note", Type: schema.String}}}
	decls := endpointDecls(clash)
	decls[1].Name, decls[1].Table = "audit_request", "audit_request"
	_, err = buildSDKSpec(decls, &SdkOptions{})
	assertErrContains(t, err, "sdk request clash", "AuditRequest is already declared by entity audit_request")
}

func TestEndpointArgsAvoidReservedNames(t *testing.T) {
	t.Parallel()
	ep := framework.Endpoint{Name: "retype", Method: "POST", Path: "{type}/{input}/{class}/{ctx}/{encode_u_r_i_component}/{undefined}", InputSchema: []schema.Field{
		{Name: "type", Type: schema.String, Required: true}, {Name: "input", Type: schema.String, Required: true},
		{Name: "class", Type: schema.String, Required: true}, {Name: "ctx", Type: schema.String, Required: true},
		{Name: "encode_u_r_i_component", Type: schema.String, Required: true}, {Name: "undefined", Type: schema.String, Required: true},
		{Name: "note", Type: schema.String},
	}}
	assertContains(t, renderClientEndpoint(ep, "posts"), "Retype(ctx context.Context, typeArg string, input string, class string, ctxArg string, encodeURIComponent string, undefined string, in RetypeRequest)")
	assertContains(t, jsEndpointBinding("posts", ep), "(type, inputArg, classArg, ctx, encodeURIComponentArg, undefinedArg, input) =>")
}

func TestCLIEndpointOnlyEntityRegisters(t *testing.T) {
	decls := endpointDecls(framework.Endpoint{Name: "merge", Method: "POST", Path: "{id}/merge", InputSchema: []schema.Field{{Name: "id", Type: schema.String, Required: true}}})
	decls[1].Endpoints, decls[0].Endpoints = decls[0].Endpoints, nil
	spec, err := buildCLISpec(decls, CliOptions{Binary: "shop", verbs: "customers="}, "x/client")
	mustNoErr(t, err)
	assertContains(t, renderCLIMain(spec), "cmds = append(cmds, customersCommands()...)")
}

func TestGenerateEndpointsUnknownFlagExitsTwo(t *testing.T) {
	expectExit(t, 2, func() { runGenerateEndpoints([]string{"--zzz-unknown-flag=1"}) })
}

func mustRenderEntities(t *testing.T, decls []framework.EntityDeclaration) map[string]string {
	t.Helper()
	files, err := RenderGeneratedProject(decls)
	mustNoErr(t, err, "RenderGeneratedProject")
	return filesByName(files)
}

func TestRenderPerEntityFileLayout(t *testing.T) {
	t.Parallel()
	byName := mustRenderEntities(t, []framework.EntityDeclaration{
		{Name: "alpha", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		{Name: "beta", Fields: []framework.FieldDeclaration{{Name: "qty", Type: "int"}}},
		{Name: "gamma", Fields: []framework.FieldDeclaration{{Name: "ok", Type: "bool"}}},
	})
	for _, want := range []string{"register.go", "events.go", "alpha.go", "beta.go", "gamma.go", "client/client.go"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing generated file %q", want)
		}
	}
	for i, ent := range []string{"alpha", "beta", "gamma"} {
		camel := appspec.ToCamelCase(ent)
		assertFileContains(t, byName, ent+".go",
			"func init() {",
			"func register"+camel+"(app *framework.App) {",
			fmt.Sprintf("registrar{order: %d, fn: register%s}", i, camel),
			`app.Entity("`+ent+`", framework.EntityConfig{`,
		)
	}
	assertFileNotContains(t, byName, "register.go", `"alpha"`, `"beta"`, `"gamma"`)
}

func TestRenderRegisterSeamIdenticalForAnyEntityCount(t *testing.T) {
	t.Parallel()
	one := mustRenderEntities(t, []framework.EntityDeclaration{{Name: "solo", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}}})
	many := mustRenderEntities(t, []framework.EntityDeclaration{
		{Name: "alpha", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
		{Name: "beta", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
		{Name: "gamma", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
	})
	if one["register.go"] == "" {
		t.Fatal("1-entity project missing register.go")
	}
	if !reflect.DeepEqual(one["register.go"], many["register.go"]) {
		t.Fatalf("register.go differs between 1-entity and 3-entity projects")
	}
}

func TestRenderEventHelpersSeamIdenticalForAnyEntityCount(t *testing.T) {
	one := mustRenderEntities(t, []framework.EntityDeclaration{{Name: "solo", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}}})
	many := mustRenderEntities(t, []framework.EntityDeclaration{
		{Name: "alpha", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
		{Name: "beta", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
		{Name: "gamma", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
	})
	e1 := one["events.go"]
	if e1 == "" {
		t.Fatal("1-entity project missing events.go")
	}
	if e1 != many["events.go"] {
		t.Fatalf("events.go differs between 1-entity and 3-entity projects")
	}
	assertNotContains(t, e1, `"solo"`, `"alpha"`, `"beta"`, `"gamma"`, `Solo`, `Alpha`, `Beta`, `Gamma`)
	assertContains(t, e1, "func onEntityEvent[T any](", "func onEntityDeleted(", "func extractEntityRecord[T any](")
	assertFileContains(t, one, "solo.go",
		`return onEntityEvent[Solo](app, "solo", framework.EntityCreated, fn)`,
		`return onEntityEvent[Solo](app, "solo", framework.EntityUpdated, fn)`,
		`return onEntityDeleted(app, "solo", fn)`,
	)
	assertFileNotContains(t, one, "solo.go", "func onSoloEvent(", "app.Events().Subscribe(")
}

func TestRenderEntityFileNameCollisionGuard(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"register", "events", "shared", "doc"} {
		if got := entityFileName(n); got != "entity_"+n+".go" {
			t.Errorf("entityFileName(%q) = %q, want entity_%s.go", n, got, n)
		}
	}
	byName := mustRenderEntities(t, []framework.EntityDeclaration{
		{Name: "register", Fields: []framework.FieldDeclaration{{Name: "n", Type: "string"}}},
	})
	assertFileNotContains(t, byName, "register.go", `app.Entity("register"`)
	assertFileContains(t, byName, "entity_register.go", `app.Entity("register", framework.EntityConfig{`)
}

func TestRenderPerEntityFilesCompile(t *testing.T) {
	t.Parallel()
	clitest.VariantBuild(t)
	dir := t.TempDir()
	crud := true
	files, err := RenderGeneratedProject([]framework.EntityDeclaration{
		{Pagination: &framework.PaginationDeclaration{}, Name: "posts", Table: "posts", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Scope: &framework.ScopeDeclaration{SoftDelete: true}, Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "author_id", Type: "relation", To: "users"},
		}, Relations: []framework.Relation{{Type: framework.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}}}},
		{Pagination: &framework.PaginationDeclaration{}, Name: "users", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Scope: &framework.ScopeDeclaration{OwnerField: "user_id"}, Fields: []framework.FieldDeclaration{{Name: "email", Type: "string", Unique: true}}},
	})
	mustNoErr(t, err, "renderGeneratedProject")
	for _, f := range files {
		mustWriteFile(t, filepath.Join(dir, "entities", f.Name), f.Content)
	}
	repoRoot := initLocalGoMod(t, dir, "example.com/perentity")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "main.go"), "package main\n\nimport _ \"example.com/perentity/entities\"\n\nfunc main() {}\n")
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated per-entity package did not build: %v\n%s", err, out)
	}
}

func TestPackRoundTripPerEntityFiles(t *testing.T) {
	t.Parallel()
	crud := true
	decls := []framework.EntityDeclaration{
		{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "zebra", Table: "zebra", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		{Name: "alpha", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}, Relations: []framework.Relation{{Type: framework.RelManyToOne, Name: "z", Entity: "zebra", ForeignKey: []string{"z_id"}}}},
		{Pagination: &framework.PaginationDeclaration{}, Name: "mango", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Scope: &framework.ScopeDeclaration{OwnerField: "user_id"}, Fields: []framework.FieldDeclaration{{Name: "qty", Type: "int"}}},
	}
	files, err := RenderGeneratedProject(decls)
	mustNoErr(t, err)
	dir := t.TempDir()
	for _, f := range files {
		mustWriteFile(t, filepath.Join(dir, "entities", f.Name), f.Content)
	}
	got, err := PackReadEntities(dir)
	mustNoErr(t, err, "packReadEntities")
	if len(got) != 3 {
		t.Fatalf("packed %d entities, want 3", len(got))
	}
	for i, w := range []string{"zebra", "alpha", "mango"} {
		if got[i].Name != w {
			t.Fatalf("packed entity[%d] = %q, want %q", i, got[i].Name, w)
		}
	}
	if len(got[1].Relations) != 1 || got[1].Relations[0].Entity != "zebra" {
		t.Errorf("alpha relation lost in round-trip: %#v", got[1].Relations)
	}
	if got[2].Scope.OwnerField != "user_id" {
		t.Errorf("mango owner scope lost in round-trip: %q", got[2].Scope.OwnerField)
	}
}

func perscreenBP() appspec.AppSpec {
	crud := true
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Test", Module: "example.com/test", DBDriver: "sqlite"},
		Entities: []framework.EntityDeclaration{
			{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "customers", Table: "customers", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Fields: []framework.FieldDeclaration{
				{Name: "name", Type: "string"},
			}},
		},
		Screens: []appspec.AppSpecScreen{
			{Name: "home", Route: "/", Title: "Home", Layout: "marketing"},
			{Name: "customers", Route: "/customers", Title: "Customers", Layout: "app", Body: []appspec.AppSpecBlock{
				{Kind: "entity_list", Entity: "customers", Create: true},
			}},
			{Name: "customer_detail", Route: "/customers/{id}", Title: "Customer", Layout: "app", Body: []appspec.AppSpecBlock{
				{Kind: "entity_detail", Entity: "customers"},
			}},
		},
		Nav: []appspec.AppSpecNavItem{{Label: "Customers", Href: "/customers"}},
	}
}

func fileContent(files []GeneratedFile, name string) string {
	for _, f := range files {
		if f.Name == name {
			return f.Content
		}
	}
	return ""
}

func sortedFileNames(files []GeneratedFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Name)
	}
	sort.Strings(out)
	return out
}

func TestScreenSeamIdenticalForAnyCount(t *testing.T) {
	t.Parallel()
	one := appspec.AppSpec{App: appspec.AppSpecApp{Name: "T", Module: "m"}, Screens: []appspec.AppSpecScreen{
		{Name: "solo", Route: "/", Title: "Solo"},
	}}
	seamOne := fileContent(mustRenderAppSpecFiles(t, one), "screens_register.go")
	seamMany := fileContent(mustRenderAppSpecFiles(t, perscreenBP()), "screens_register.go")
	if seamOne == "" {
		t.Fatal("screens_register.go not emitted for one-screen project")
	}
	if seamOne != seamMany {
		t.Fatalf("screens_register.go must be byte-identical regardless of screen count")
	}
	assertNotContains(t, seamOne, `"home"`, `"customers"`, `"customer_detail"`, `"solo"`, `HomeScreen`, `CustomersScreen`)
}

func TestPerScreenFileLayout(t *testing.T) {
	t.Parallel()
	files := filesByName(mustRenderAppSpecFiles(t, perscreenBP()))
	for _, want := range []string{"screens_register.go", "screen_home.go", "screen_customers_crud.go"} {
		if files[want] == "" {
			t.Fatalf("missing %q", want)
		}
	}
	if files["screens.go"] != "" {
		t.Fatal("aggregated screens.go must not be emitted in the per-screen layout")
	}
	assertFileContains(t, files, "screen_customers_crud.go",
		"type CustomersScreen struct",
		"type CustomerDetailScreen struct",
		"type CustomersCreateScreen struct",
		"mountCustomersScreen(",
		"mountCustomersCreateScreen(",
		"mountCustomerDetailScreen(",
	)
	assertFileNotContains(t, files, "screen_customers_crud.go", "CustomersEditScreen", "CustomersNewScreen", "/edit")
	assertFileContains(t, files, "app.go", "mountGenerated(")
	assertFileNotContains(t, files, "app.go", "&HomeScreen", "&CustomersScreen", "site.Register(", "site.RegisterScreen(")
}

func TestCrudScreensLiveInCrudFile(t *testing.T) {
	t.Parallel()
	files := filesByName(mustRenderAppSpecFiles(t, perscreenBP()))
	assertFileContains(t, files, "screen_customers_crud.go", `appUI.List("customers")`)
	assertFileNotContains(t, files, "app.go", `appUI.List("customers")`)
}

func TestEnumConstsSkipUnnamedValues(t *testing.T) {
	t.Parallel()
	out := renderEntityEnums(framework.EntityDeclaration{
		Name: "posts",
		Fields: []framework.FieldDeclaration{{
			Name: "status", Type: "enum",
			Values: []string{"draft", "past_due", "past-due", "N/A", "a\nb"},
		}},
	})
	assertContains(t, out,
		"type PostsStatusValue string",
		`PostsStatusDraft PostsStatusValue = "draft"`,
		`// No constant for "past_due", "past-due", "N/A", "a\nb": the value has no identifier form. Write PostsStatusValue(<value>).`,
	)
	assertNotContains(t, out, "PostsStatusPastDue")
	if _, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+out, 0); err != nil {
		t.Fatalf("enum block does not parse: %v\n%s", err, out)
	}
}

func TestEnumConstsAvoidFileNames(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{
		Name: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "status", Type: "enum", Values: []string{"draft", "value", "title"}},
			{Name: "status_title", Type: "string"},
		},
	}
	out, err := renderEntityFile(decl, 0, nil)
	mustNoErr(t, err)
	mustNoErr(t, refuseDuplicateDecls([]GeneratedFile{{Name: "entities/posts.go", Content: out}}), "entity file")
	assertContains(t, out, `PostsStatusDraft PostsStatusValue = "draft"`, `// No constant for "value", "title"`)
}

func TestFieldNamedPatchFailsGenerate(t *testing.T) {
	t.Parallel()
	out, err := renderEntityFile(framework.EntityDeclaration{
		Name:   "releases",
		Fields: []framework.FieldDeclaration{{Name: "major", Type: "int"}, {Name: "patch", Type: "int"}},
	}, 0, nil)
	mustNoErr(t, err)
	assertErrContains(t, refuseDuplicateDecls([]GeneratedFile{{Name: "entities/releases.go", Content: out}}), "ReleasesPatch", "ReleasesPatch", "fields")
}

func TestNoQueryFieldReservesNoName(t *testing.T) {
	t.Parallel()
	out := renderEntityEnums(framework.EntityDeclaration{
		Name: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "status", Type: "enum", Values: []string{"title"}},
			{Name: "status_title", Type: "string", NoQuery: true},
		},
	})
	assertContains(t, out, `PostsStatusTitle PostsStatusValue = "title"`)
}

func TestWriteShapesDropServerFields(t *testing.T) {
	decl := framework.EntityDeclaration{
		Name:  "notes",
		Scope: &framework.ScopeDeclaration{OwnerField: "user_id", MultiTenant: true},
		Fields: []framework.FieldDeclaration{
			{Name: "body", Type: "string", Required: true},
			{Name: "kind", Type: "enum", Required: true, Values: []string{"note", "page"}, Default: "note"},
			{Name: "ref", Type: "string", AutoGenerate: "uuid"},
			{Name: "user_id", Type: "string"},
			{Name: "tenant_id", Type: "string"},
		},
	}
	shapes := renderEntityWriteShapes(decl, nil)
	client := renderClientEntity(decl, nil)
	for _, body := range []string{
		between(t, shapes, "type NotesInput struct {", "}"),
		between(t, client, "type NotesInput struct {", "}"),
	} {
		assertContains(t, body, "Body string `json:\"body\"`", "Kind *", `json:"kind,omitempty"`)
		assertNotContains(t, body, "Ref ")
	}
	for _, body := range []string{
		between(t, shapes, "type NotesPatch struct {", "}"),
		between(t, client, "type NotesPatch struct {", "}"),
		between(t, client, "type NotesBatchPatch struct {", "}"),
	} {
		assertNotContains(t, body, "Ref ", "UserId ", "TenantId ")
		assertContains(t, body, "Body *string")
	}
	spec, err := buildSDKSpec([]framework.EntityDeclaration{decl}, &SdkOptions{name: "myapp", sdkVersion: "1.0.0"})
	mustNoErr(t, err, "buildSDKSpec")
	dts := filesByName(renderSDKJSFiles(spec))["client.d.ts"]
	tsInput := shapeBody(t, dts, "export interface NotesInput {")
	assertContains(t, tsInput, "body: string", "kind?:")
	assertNotContains(t, tsInput, "ref")
	assertContains(t, dts, `export type NotesPatch = Partial<Omit<NotesInput, "userId" | "tenantId">>;`)
}

func TestNestedChildCarriesItsOwnKey(t *testing.T) {
	shelves := framework.EntityDeclaration{
		Name:   "shelves",
		Fields: []framework.FieldDeclaration{{Name: "label", Type: "string"}},
		Relations: []framework.Relation{
			{Type: framework.RelHasMany, Name: "books", Entity: "books", ForeignKey: []string{"shelf_id"}, CascadeWrite: true},
			{Type: framework.RelHasMany, Name: "notes", Entity: "notes", ForeignKey: []string{"shelf_id"}, CascadeWrite: true},
		},
	}
	books := framework.EntityDeclaration{
		Name:       "books",
		PrimaryKey: []string{"isbn_code"},
		Fields: []framework.FieldDeclaration{
			{Name: "isbn_code", Type: "string", Required: true},
			{Name: "title", Type: "string"},
			{Name: "shelf_id", Type: "string"},
		},
	}
	notes := framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "string"}, {Name: "shelf_id", Type: "string"}}}
	shapes := renderEntityWriteShapes(shelves, []framework.EntityDeclaration{shelves, books, notes})
	keyed := between(t, shapes, "type ShelvesBooksNested struct {", "}")
	assertContains(t, keyed, "IsbnCode string `json:\"isbnCode,omitempty\"`")
	assertNotContains(t, keyed, `json:"id`)
	assertContains(t, between(t, shapes, "type ShelvesNotesNested struct {", "}"), "ID string `json:\"id,omitempty\"`")
}

func between(t *testing.T, s, start, end string) string {
	t.Helper()
	i := strings.Index(s, start)
	if i < 0 {
		t.Fatalf("missing %q in:\n%s", start, s)
	}
	rest := s[i+len(start):]
	j := strings.Index(rest, "\n"+end)
	if j < 0 {
		t.Fatalf("no %q after %q", end, start)
	}
	return rest[:j]
}

const repoIntegrationTestSource = `package integration_test

import (
	"context"
	"database/sql"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/framework"

	"example.com/repo/gen/entities"
)

func val[T any](t *testing.T, p *T) T {
	t.Helper()
	if p == nil {
		t.Fatal("an optional field read as nil; want the stored value")
	}
	return *p
}

func TestGeneratedRepo(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(app)
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	ctx := context.Background()
	posts := entities.NewPostsRepo(app)

	p, err := posts.Create(ctx, entities.PostsInput{Title: "a", Published: new(false), Views: new(0)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if p.ID == "" || val(t, p.Published) || val(t, p.Views) != 0 {
		t.Fatalf("create dropped zero values: %+v", p)
	}
	if got := val(t, p.Status); got != entities.PostsStatusDraft {
		t.Fatalf("status = %q, want the default %q", got, entities.PostsStatusDraft)
	}
	d, err := posts.Create(ctx, entities.PostsInput{Title: "defaults"})
	if err != nil {
		t.Fatalf("create defaults: %v", err)
	}
	if !val(t, d.Published) || val(t, d.Views) != 5 || d.Kind != entities.PostsKindNote {
		t.Fatalf("omitted fields lost their defaults: %+v", d)
	}

	u, err := posts.Update(ctx, d.ID, entities.PostsPatch{Published: new(false), Views: new(0)})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if val(t, u.Published) || val(t, u.Views) != 0 || u.Title != "defaults" {
		t.Fatalf("patch did not write zero values or touched title: %+v", u)
	}
	if got, err := posts.Get(ctx, d.ID); err != nil || val(t, got.Published) || val(t, got.Views) != 0 {
		t.Fatalf("stored row after patch = %+v, %v", got, err)
	}

	if _, err := posts.Update(ctx, p.ID, entities.PostsPatch{Status: new(entities.PostsStatusLive)}); err != nil {
		t.Fatalf("update status: %v", err)
	}
	live, err := posts.Query().Where(entities.PostsStatus.Eq(entities.PostsStatusLive)).Find(ctx)
	if err != nil || len(live) != 1 || live[0].ID != p.ID {
		t.Fatalf("enum query = %+v, %v", live, err)
	}
	if n, err := posts.Query().Where(entities.PostsStatus.In(entities.PostsStatusDraft, entities.PostsStatusLive)).Count(ctx); err != nil || n != 2 {
		t.Fatalf("enum In count = %d, %v", n, err)
	}

	made, err := posts.BatchCreate(ctx, []entities.PostsInput{{Title: "b1", Published: new(false)}, {Title: "b2"}})
	if err != nil || len(made) != 2 || val(t, made[0].Published) || !val(t, made[1].Published) {
		t.Fatalf("batch create = %+v, %v", made, err)
	}
	fixed, err := posts.BatchUpdate(ctx, []string{made[1].ID}, []entities.PostsPatch{{Published: new(false)}})
	if err != nil || len(fixed) != 1 || val(t, fixed[0].Published) || fixed[0].Title != "b2" {
		t.Fatalf("batch update = %+v, %v", fixed, err)
	}
	again, err := posts.FirstOrCreate(ctx, entities.PostsInput{Title: "a"}, entities.PostsTitle.Eq("a"))
	if err != nil || again.ID != p.ID {
		t.Fatalf("first or create = %+v, %v", again, err)
	}
	fresh, err := posts.FirstOrCreate(ctx, entities.PostsInput{Title: "new", Published: new(false)}, entities.PostsTitle.Eq("new"))
	if err != nil || fresh.ID == "" || fresh.ID == p.ID || val(t, fresh.Published) {
		t.Fatalf("first or create on a miss = %+v, %v", fresh, err)
	}

	parent, err := posts.Create(ctx, entities.PostsInput{Title: "parent",
		Comments: []entities.CommentsInput{{Body: "c1"}, {Body: "c2"}}})
	if err != nil {
		t.Fatalf("cascade create: %v", err)
	}
	comments := entities.NewCommentsRepo(app)
	kids, err := comments.Query().Where(entities.CommentsPostId.Eq(parent.ID)).Order(entities.CommentsBody.Asc()).Find(ctx)
	if err != nil || len(kids) != 2 || kids[0].Body != "c1" {
		t.Fatalf("cascaded children = %+v, %v", kids, err)
	}
	if _, err := posts.Update(ctx, parent.ID, entities.PostsPatch{Comments: []entities.PostsCommentsNested{
		{ID: kids[0].ID, CommentsPatch: entities.CommentsPatch{Body: new("c1 edited")}},
		{CommentsPatch: entities.CommentsPatch{Body: new("c3")}},
	}}); err != nil {
		t.Fatalf("cascade update: %v", err)
	}
	kids, err = comments.Query().Where(entities.CommentsPostId.Eq(parent.ID)).Order(entities.CommentsBody.Asc()).Find(ctx)
	if err != nil || len(kids) != 3 || kids[0].Body != "c1 edited" || kids[2].Body != "c3" {
		t.Fatalf("children after cascade update = %+v, %v", kids, err)
	}

	invoices := entities.NewInvoicesRepo(app)
	inv, err := invoices.Create(ctx, entities.InvoicesInput{Number: "INV-1"})
	if err != nil {
		t.Fatalf("create invoice: %v", err)
	}
	moved, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveIssue)
	if err != nil || val(t, moved.Status) != entities.InvoicesStatusOpen {
		t.Fatalf("issue = %+v, %v", moved, err)
	}
	if _, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveMarkOverdue); err != nil {
		t.Fatalf("system move: %v", err)
	}
	paid, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMovePay)
	if err != nil || val(t, paid.Status) != entities.InvoicesStatusPaid || val(t, paid.PaidOn) == "" {
		t.Fatalf("pay = %+v, %v", paid, err)
	}
	if _, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveIssue); err == nil {
		t.Fatal("issue from paid succeeded; want a conflict")
	}
}
`

func TestGeneratedRepoRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated module; skipped under -short")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/generate.go", "cmd/gofastr/internal/appgen/generate_typed.go",
		"cmd/gofastr/internal/appgen/generate_repo.go", "cmd/gofastr/internal/appgen/generate_entities_test.go")
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, "example.com/repo")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "gofastr.yml"), `app:
  name: repo
entities:
  - name: posts
    crud: true
    public: true
    timestamps: false
    fields:
      - name: title
        type: string
        required: true
      - name: views
        type: int
        default: 5
      - name: published
        type: bool
        default: true
      - name: status
        type: enum
        values: [draft, live]
        default: draft
      - name: kind
        type: enum
        values: [note, page]
        required: true
        default: note
    relations:
      - type: has_many
        name: comments
        entity: comments
        foreign_key: post_id
        cascade_write: true
  - name: comments
    crud: true
    public: true
    timestamps: false
    fields:
      - name: body
        type: string
        required: true
      - name: post_id
        type: uuid
  - name: invoices
    crud: true
    public: true
    timestamps: false
    fields:
      - name: number
        type: string
        required: true
      - name: status
        type: enum
        values: [draft, open, paid]
        default: draft
      - name: paid_on
        type: date
    states:
      field: status
      initial: [draft]
      transitions:
        - key: issue
          from: [draft]
          to: open
        - key: pay
          from: [open]
          to: paid
          stamp: paid_on
        - key: mark_overdue
          from: [open]
          to: open
          system: true
`)
	clitest.CovT_chdir(t, dir)
	RunGenerateApp([]string{"gofastr.yml", "--out=gen"})
	mustWriteFile(t, filepath.Join(dir, "integration", "repo_integration_test.go"), repoIntegrationTestSource)
	cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "./integration/...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated repo integration failed: %v\n%s", err, out)
	}
}

func TestRepoWriteShapesKeepHiddenFields(t *testing.T) {
	decl := framework.EntityDeclaration{
		Name: "notes",
		Fields: []framework.FieldDeclaration{
			{Name: "body", Type: "string", Required: true},
			{Name: "api_secret", Type: "string", Hidden: true},
		},
	}
	shapes := renderEntityWriteShapes(decl, nil)
	for _, open := range []string{"type NotesInput struct {", "type NotesPatch struct {"} {
		assertContains(t, between(t, shapes, open, "}"), "ApiSecret *string")
	}
	assertNotContains(t, renderClientEntity(decl, nil), "ApiSecret")
}

func scaffoldEntityBase(module string) string {
	return fmt.Sprintf(`app:
  name: ScaffoldBase
  module: %s
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: widgets
    fields:
      - name: label
        type: string
        required: true
  - name: gadgets
    fields:
      - name: title
        type: string
`, module)
}

func generateBaseProject(t *testing.T, baseYml string) (dir, bp string) {
	t.Helper()
	dir, bp = clitest.AddSetup(t, baseYml)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	return dir, bp
}

func TestScaffoldEntityIntoProjectNextOrder(t *testing.T) {
	dir, _ := generateBaseProject(t, scaffoldEntityBase("example.com/addtest"))
	mainBefore := clitest.ReadFile(t, dir, "main.go")
	appBefore := clitest.ReadFile(t, dir, "app.go")
	registerBefore := clitest.ReadFile(t, dir, "entities/register.go")
	clitest.CovT_capStdout(t, func() { GenerateScaffoldEntity([]string{"posts"}) })
	assertContains(t, clitest.ReadFile(t, dir, "entities/posts.go"), "registrar{order: 2")
	if clitest.ReadFile(t, dir, "main.go") != mainBefore || clitest.ReadFile(t, dir, "app.go") != appBefore || clitest.ReadFile(t, dir, "entities/register.go") != registerBefore {
		t.Error("additive scaffold changed existing shell/register files")
	}
	clitest.VariantBuild(t)
	clitest.BuildGenerated(t, dir)
}

func TestScaffoldScreenIntoProjectNextOrder(t *testing.T) {
	dir, _ := generateBaseProject(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateScaffoldScreen([]string{"contact"}) })
	assertContains(t, clitest.ReadFile(t, dir, "screen_contact.go"), "screenRegistrar{order: 1, fn: mountContactScreen}")
	clitest.VariantBuild(t)
	clitest.BuildGenerated(t, dir)
}

func TestScaffoldEntityIntoEmptyDirEmitsShell(t *testing.T) {
	dir := clitest.ScaffoldEmptyDir(t)
	clitest.CovT_capStdout(t, func() { GenerateScaffoldEntity([]string{"posts"}) })
	if !clitest.FileExists(dir, "main.go") || !clitest.FileExists(dir, "entities/posts.go") {
		t.Fatal("missing main.go or entities/posts.go scaffolding into an empty dir")
	}
	clitest.VariantBuild(t)
	clitest.BuildGenerated(t, dir)
}

func TestScaffoldEntityCollisionSkipped(t *testing.T) {
	dir, _ := generateBaseProject(t, addTestAppSpec("example.com/addtest"))
	postsBefore := clitest.ReadFile(t, dir, "entities/posts.go")
	out := clitest.CovT_capStdout(t, func() { GenerateScaffoldEntity([]string{"posts"}) })
	if clitest.ReadFile(t, dir, "entities/posts.go") != postsBefore {
		t.Error("entities/posts.go was overwritten by a re-scaffold")
	}
	assertContains(t, out, "skipped")
}

func TestScaffoldEntityJSONShape(t *testing.T) {
	dir, _ := generateBaseProject(t, addTestAppSpec("example.com/addtest"))
	js := clitest.CovT_capStdout(t, func() { GenerateScaffoldEntity([]string{"comments", "--json"}) })
	var shape struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
		SkippedExisting []string `json:"skipped_existing"`
	}
	if err := json.Unmarshal([]byte(js), &shape); err != nil {
		t.Fatalf("scaffold --json did not parse: %v\n%s", err, js)
	}
	if len(shape.Files) == 0 || len(shape.SkippedExisting) == 0 || !clitest.FileExists(dir, "entities/comments.go") {
		t.Errorf("unexpected scaffold --json shape:\n%s", js)
	}
}

func TestScaffoldEntityRefusesLegacyLayout(t *testing.T) {
	dir, _ := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	mustWriteFile(t, filepath.Join(dir, "entities", "register.go"), legacyRegisterGo)
	code, out := capExitOut(t, func() { GenerateScaffoldEntity([]string{"comments"}) })
	assertNotContains(t, out, "gofastr pack", "--force")
	assertContains(t, out, "scratch")
	if code != 1 {
		t.Fatalf("want exit 1 scaffolding into a legacy layout, got %d", code)
	}
	if clitest.FileExists(dir, "entities/comments.go") {
		t.Error("entities/comments.go written into a legacy layout")
	}
}
