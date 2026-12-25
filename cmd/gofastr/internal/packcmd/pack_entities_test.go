package packcmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

const formFieldsSpec = `app:
  name: Forms
  module: example.com/forms
entities:
  - name: suppliers
    crud: true
    fields:
      - name: name
        type: string
  - name: stock_items
    crud: true
    fields:
      - name: display_name
        type: string
      - name: long_description
        type: text
      - name: stock_state
        type: enum
        values: [in_stock, sold_out]
      - name: main_supplier
        type: relation
        to: suppliers
      - name: is_featured
        type: bool
      - name: units_left
        type: int
      - name: shipping_weight
        type: float
      - name: unit_price
        type: decimal
      - name: launched_on
        type: date
      - name: restocked_at
        type: timestamp
screens:
  - name: home
    route: /
    title: Home
    body:
      - kind: entity_form
        entity: stock_items
        fields: [display_name, long_description, stock_state, main_supplier, is_featured, units_left, shipping_weight, unit_price, launched_on, restocked_at]
  - name: all_fields
    route: /items/new
    title: New item
    body:
      - kind: entity_form
        entity: stock_items
`

func assertScreenFilesEqual(t *testing.T, before, after []appgen.GeneratedFile) {
	t.Helper()
	rendered := make(map[string]string, len(after))
	for _, f := range after {
		rendered[f.Name] = f.Content
	}
	for _, f := range before {
		if strings.Contains(f.Name, "screen_") && rendered[f.Name] != f.Content {
			t.Errorf("%s differs after generate, pack, generate", f.Name)
		}
	}
}

func TestPackFormKeepsMultiWordFields(t *testing.T) {
	spec, packed, _ := packRoundTripYAML(t, formFieldsSpec)
	home := packTreeScreen(packed, "home")
	var got []string
	if home != nil && len(home.Body) == 1 {
		got = home.Body[0].Fields
	}
	if want := spec.Screens[0].Body[0].Fields; !reflect.DeepEqual(got, want) {
		t.Errorf("packed form fields = %v, want %v", got, want)
	}
	back := mustDecodeSpec(t, mustEncodeSpec(t, packed))
	before, err := appgen.RenderAppSpecCode(spec)
	if err != nil {
		t.Fatal(err)
	}
	after, err := appgen.RenderAppSpecCode(back)
	if err != nil {
		t.Fatal(err)
	}
	assertScreenFilesEqual(t, before, after)
}

func TestEntityFormControlFieldIDs(t *testing.T) {
	for _, tc := range []struct{ name, control, want string }{
		{"scoped", `ui.Select(ui.SelectConfig{Name: "mainSupplier", ID: "field-entity_form_home_0_1-main_supplier"})`, "main_supplier"},
		{"scoped For before Name", `ui.FormField(ui.FormFieldConfig{For: "field-entity_form_home_0-launch-date", Input: func() { ui.Control(ui.ControlConfig{Name: "launch-date"}) }})`, "launch-date"},
		{"legacy", `ui.Select(ui.SelectConfig{Name: "entityFormHome0-launchDate", ID: "field-entity_form_home_0-launch_date"})`, "entity_form_home_0-launch_date"},
		{"wire fallback", `ui.Select(ui.SelectConfig{Name: "mainSupplier"})`, "mainSupplier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := entityFormControlField(mustParseExpr(t, tc.control)); got != tc.want {
				t.Errorf("field name = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPack_EntityListFilterRoundTrips(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Folio", Module: "example.com/folio", DBDriver: "sqlite", DBURL: "file:f.db"},
		Entities: []framework.EntityDeclaration{{
			Name: "projects",
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string", Required: true},
				{Name: "featured", Type: "bool"},
			},
		}},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Route: "/",
			Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "projects", Fields: []string{"title"}, Limit: 3, Filter: "featured=true"}},
		}},
	}
	got, _ := packRoundTripBP(t, bp)
	if len(got.Screens) != 1 || len(got.Screens[0].Body) != 1 {
		t.Fatalf("fixture misread: %+v", got.Screens)
	}
	if f := got.Screens[0].Body[0].Filter; f != "featured=true" {
		t.Fatalf("the pinned filter did not survive pack: %q", f)
	}
}

func TestReverseEntityUIRefusesTwoWherePins(t *testing.T) {
	e := mustParseExpr(t, `appUI.List("projects").Where("featured", "true").Where("status", "open").RenderCtx(ctx)`)
	if b, ok := reverseEntityUI(e.(*ast.CallExpr), nil); ok {
		t.Fatalf("a chain with two Where pins reversed to %+v; one equality is the app spec's whole filter", b)
	}
}

func TestReverseEntityUIRefusesNonLiteralWhere(t *testing.T) {
	for _, src := range []string{
		`appUI.List("projects").Where(col, val).RenderCtx(ctx)`,
		`appUI.List("projects").Where("status", 1).RenderCtx(ctx)`,
	} {
		if b, ok := reverseEntityUI(mustParseExpr(t, src).(*ast.CallExpr), nil); ok {
			t.Fatalf("%s reversed to filter=%q; a pin the spec cannot spell must stay irreversible", src, b.Filter)
		}
	}
}

const readScopeRoundTripYAML = `app:
  name: RSRT
  module: example.com/rsrt
entities:
  - name: posts
    crud: true
    read_scope:
      unrestricted: posts:review
      filter:
        - field: status
          op: eq
          value: published
        - field: category
          op: neq
          value: internal
        - field: visibility
          op: in
          values: [public, unlisted]
        - field: approved
          op: not_in
          values: ["false", "pending"]
    fields:
      - name: title
        type: string
      - name: status
        type: enum
        values: [draft, published]
      - name: category
        type: string
      - name: visibility
        type: string
      - name: approved
        type: bool
  - name: comments
    crud: true
    read_scope:
      filter:
        - field: approved
          value: "true"
    fields:
      - name: body
        type: text
      - name: approved
        type: bool
`

func TestPack_ReadScopeSerializerRoundTrip(t *testing.T) {
	a := mustDecodeSpec(t, readScopeRoundTripYAML)
	b := mustDecodeSpec(t, mustEncodeSpec(t, a))
	assertSpecEqual(t, b, a)
}

func TestPack_ReadScopeRoundTripsThroughGo(t *testing.T) {
	a := mustDecodeSpec(t, readScopeRoundTripYAML)
	got, err := appgen.PackReadEntities(materializeAppSpec(t, a))
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("recovered %d entities, want 2", len(got))
	}
	posts := got[0].Exposure.ReadScope
	if posts == nil || posts.Unrestricted != "posts:review" || len(posts.Filter) != 4 {
		t.Fatalf("posts ReadScope changed: %#v", posts)
	}
	if posts.Filter[2].Op != "in" || !reflect.DeepEqual(posts.Filter[2].Values, []string{"public", "unlisted"}) {
		t.Fatalf("in-predicate changed: %#v", posts.Filter[2])
	}
	if posts.Filter[3].Op != "not_in" || !reflect.DeepEqual(posts.Filter[3].Values, []string{"false", "pending"}) {
		t.Fatalf("not_in-predicate changed: %#v", posts.Filter[3])
	}
	comments := got[1].Exposure.ReadScope
	if comments == nil || len(comments.Filter) != 1 || comments.Filter[0].Value != "true" || comments.Filter[0].Op != "" {
		t.Fatalf("comments ReadScope changed: %#v", comments)
	}
}

func TestRegisterEmitsReadScopeLiteral(t *testing.T) {
	bp := mustDecodeSpec(t, readScopeRoundTripYAML)
	files, err := appgen.RenderGeneratedProject(bp.Entities)
	if err != nil {
		t.Fatalf("renderGeneratedProject: %v", err)
	}
	entityFile := fileByName(files, "posts.go")
	if entityFile == "" {
		t.Fatalf("no posts entity file among %d files", len(files))
	}
	want := `ReadScope: &framework.ReadScopeConfig{Unrestricted: "posts:review", Filter: []framework.RowPredicate{framework.RowPredicate{Field: "status", Op: "eq", Value: "published"}, framework.RowPredicate{Field: "category", Op: "neq", Value: "internal"}, framework.RowPredicate{Field: "visibility", Op: "in", Values: []string{"public", "unlisted"}}, framework.RowPredicate{Field: "approved", Op: "not_in", Values: []string{"false", "pending"}}}`
	assertContains(t, entityFile, want)
}

func TestAppSpecListBulkEmitsBulk(t *testing.T) {
	bp := mustLoadSpecYAML(t, `
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
screens:
  - name: posts
    route: /posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
        bulk: true
`)
	assertContains(t, allScreenContent(mustRenderAppSpecFiles(t, bp)), `appUI.List("posts").Columns("title").NoCreate().NoLinks().Bulk()`)
}

func TestAppSpecOffHomeListLinksHome(t *testing.T) {
	bp := mustLoadSpecYAML(t, `
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
screens:
  - name: dashboard
    route: /app
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
  - name: posts
    route: /app/posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
        create: true
  - name: post_detail
    route: /app/posts/{id}
    body:
      - kind: entity_detail
        entity: posts
`)
	screens := allScreenContent(mustRenderAppSpecFiles(t, bp))
	for _, want := range []string{
		`appUI.List("posts").Columns("title").NoCreate().Base("/app/posts").RenderCtx(ctx)`,
		`appUI.List("posts").Columns("title").RenderCtx(ctx)`,
		`appUI.Create("posts").Base("/app/posts")`,
		`app.Intercept{From: "/app/posts"`,
	} {
		assertContains(t, screens, want)
	}
}

func TestAppSpecEntityHomeOrder(t *testing.T) {
	render := func(dashCreate, postsCreate, detail string) string {
		bp := mustLoadSpecYAML(t, `
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
screens:
  - name: dashboard
    route: /app
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
        create: `+dashCreate+`
  - name: posts
    route: /app/posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
        create: `+postsCreate+`
`+detail)
		return allScreenContent(mustRenderAppSpecFiles(t, bp))
	}
	detail := "\n  - name: post_detail\n    route: /app/posts/{id}\n    body:\n      - kind: entity_detail\n        entity: posts\n"
	byDetail := render("true", "false", detail)
	assertContains(t, byDetail, `appUI.List("posts").Columns("title").Base("/app/posts").RenderCtx(ctx)`)
	assertContains(t, byDetail, `site.Register("/app/posts/create"`)

	byCreate := render("false", "true", "")
	assertContains(t, byCreate, `appUI.List("posts").Columns("title").NoCreate().NoLinks().RenderCtx(ctx)`)
	assertContains(t, byCreate, `appUI.Create("posts").Base("/app/posts")`)
}

func TestEditFormPacksBack(t *testing.T) {
	bp := mustLoadSpecYAML(t, strings.Replace(clitest.CompositeScreensSpec, "        mode: edit\n", "        mode: edit\n        fields: [grade]\n", 1))
	packed, dir := packRoundTripBP(t, bp)
	screen := packTreeScreen(packed, "enrollment_edit")
	var edit *appspec.AppSpecBlock
	if screen != nil && len(screen.Body) == 1 {
		edit = &screen.Body[0]
	}
	if edit == nil || edit.Kind != "entity_form" || edit.Mode != "edit" || !slices.Equal(edit.Fields, []string{"grade"}) || edit.Props != nil {
		t.Fatalf("packed edit form = %+v, want entity_form mode edit fields [grade]", edit)
	}
	if c := packAndCheck(t, dir); len(c.HandWritten) != 0 || len(c.Unrecovered) != 0 {
		t.Fatalf("packed spec does not regenerate the app: %+v", c)
	}
}

func TestForeignKeyListReachesRegistration(t *testing.T) {
	bp, err := loadBPWithEntity(t, clitest.OrderLinesYAML)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []string{"order_store", "order_no"}
	decl := bp.Entities[1]
	if rel := decl.Relations[0]; !slices.Equal(rel.ForeignKey, want) {
		t.Fatalf("ForeignKey = %v, want %v", rel.ForeignKey, want)
	}
	src, call := mustParseRegCall(t, decl)
	assertContains(t, src, `ForeignKey: []string{"order_store", "order_no"}`)
	packed, err := appspec.PackEntityDeclFromCall(call)
	if err != nil || len(packed.Relations) != 1 || !slices.Equal(packed.Relations[0].ForeignKey, want) {
		t.Fatalf("packed relations = %+v, %v; want ForeignKey %v", packed.Relations, err, want)
	}
	again := mustDecodeSpec(t, mustEncodeSpec(t, bp))
	if got := again.Entities[1].Relations[0].ForeignKey; !slices.Equal(got, want) {
		t.Errorf("YAML round trip ForeignKey = %v; want %v", got, want)
	}
}

const enrollmentsYAML = `  - name: enrollments
    primary_key: [student_id, course_id]
    fields:
      - name: student_id
        type: string
        required: true
      - name: course_id
        type: string
        required: true
      - name: grade
        type: string
`

func TestPrimaryKeyReachesRegistration(t *testing.T) {
	bp, err := loadBPWithEntity(t, enrollmentsYAML)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []string{"student_id", "course_id"}
	decl := bp.Entities[0]
	if cfg, err := decl.Config(); err != nil || !slices.Equal(cfg.PrimaryKey, want) {
		t.Fatalf("Config().PrimaryKey = %v, %v; want %v", cfg.PrimaryKey, err, want)
	}
	src, call := mustParseRegCall(t, decl)
	assertContains(t, src, `PrimaryKey: []string{"student_id", "course_id"},`)
	if packed, err := appspec.PackEntityDeclFromCall(call); err != nil || !slices.Equal(packed.PrimaryKey, want) {
		t.Errorf("packed PrimaryKey = %v, %v; want %v", packed.PrimaryKey, err, want)
	}
	again := mustDecodeSpec(t, mustEncodeSpec(t, bp))
	if !reflect.DeepEqual(again.Entities[0].PrimaryKey, want) {
		t.Errorf("YAML round trip PrimaryKey = %v; want %v", again.Entities[0].PrimaryKey, want)
	}
}

func checkEntityLLMMDRoundTripCase(t *testing.T, value string) {
	t.Helper()
	src := "app:\n  name: Demo\n  module: example.com/demo\n"
	if value != "" {
		src += "  entity_llm_md: " + value + "\n"
	}
	spec := mustDecodeSpec(t, src)
	main, err := parser.ParseFile(token.NewFileSet(), "main.go", appgen.RenderAppSpecMain(spec), 0)
	if err != nil {
		t.Fatal(err)
	}
	app, err := parser.ParseFile(token.NewFileSet(), "app.go", "package main", 0)
	if err != nil {
		t.Fatal(err)
	}
	got, present := appToMap(appspec.ReadGeneratedApp(app, main))["entity_llm_md"]
	if present != (value != "") || (present && got != (value == "true")) {
		t.Fatalf("packed entity_llm_md = %v (present=%v), input %q", got, present, value)
	}
}

func TestEntityLLMMDRoundTrip(t *testing.T) {
	for _, value := range []string{"", "false", "true"} {
		t.Run("value="+value, func(t *testing.T) { checkEntityLLMMDRoundTripCase(t, value) })
	}
}

func TestNoQuerySurvivesPackRoundTrip(t *testing.T) {
	m := fieldToMap(framework.FieldDeclaration{Name: "number", Type: "string", NoQuery: true})
	if v, ok := m["no_query"]; !ok || v != true {
		t.Errorf("fieldToMap dropped no_query: %+v", m)
	}
	plain := fieldToMap(framework.FieldDeclaration{Name: "label", Type: "string"})
	if _, ok := plain["no_query"]; ok {
		t.Errorf("fieldToMap emits no_query for a normal field: %+v", plain)
	}
}

func TestPackOmitsImplicitAdminDefaults(t *testing.T) {
	for _, customized := range []bool{false, true} {
		admin := appspec.AppSpecAdmin{Enabled: true}
		if customized {
			admin.Path, admin.Role = "/backoffice", "operator"
		}
		spec := appspec.AppSpec{App: appspec.AppSpecApp{
			Name: "Admin", Module: "example.com/admin", DBDriver: "sqlite", DBURL: "file:admin.db", Admin: admin,
		}}
		packed, _ := packRoundTripBP(t, spec)
		if !packed.App.Admin.Enabled || packed.App.Admin.Path != admin.Path || packed.App.Admin.Role != admin.Role {
			t.Errorf("custom=%v: admin=%+v, want %+v", customized, packed.App.Admin, admin)
		}
	}
}

func TestPackPreservesAppMetadata(t *testing.T) {
	spec := appspec.AppSpec{App: appspec.AppSpecApp{
		Name: "Metadata", Module: "example.com/metadata", DBDriver: "sqlite", DBURL: "file:metadata.db",
		Description: "An authored application description.", BaseURL: "https://metadata.example", PublicOpenAPI: true,
	}}
	packed, _ := packRoundTripBP(t, spec)
	if packed.App.Description != spec.App.Description || packed.App.BaseURL != spec.App.BaseURL || !packed.App.PublicOpenAPI {
		t.Fatalf("app metadata lost: description=%q base_url=%q public_openapi=%v", packed.App.Description, packed.App.BaseURL, packed.App.PublicOpenAPI)
	}
}

func TestToKebabCase(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"Primary", "primary"},
		{"PrimaryFg", "primary-fg"},
		{"SurfaceSoft", "surface-soft"},
		{"BorderStrong", "border-strong"},
		{"HTTPServer", "http-server"},
		{"APIKey", "api-key"},
		{"TextMuted", "text-muted"},
		{"primary", "primary"},
	} {
		if got := toKebabCase(c.in); got != c.want {
			t.Errorf("toKebabCase(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
