package packcmd

import (
	"maps"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

//gofastr:test-reads /cmd/gofastr/internal/appgen/testdata/union/gofastr.yml

func reviewUnionSpec(t *testing.T) appspec.AppSpec {
	t.Helper()
	spec, err := appspec.LoadAppSpec(filepath.Join("..", "appgen", "testdata", "union", "gofastr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func unionContactScreen(t *testing.T) appspec.AppSpecScreen {
	t.Helper()
	s := packTreeScreen(reviewUnionSpec(t), "contact")
	if s == nil {
		t.Fatal("union contact screen missing")
	}
	return *s
}

func TestPack_EmptyMapsRoundTrip(t *testing.T) {
	a := mustDecodeSpec(t, `app:
  name: EmptyMaps
  module: example.com/emptymaps
entities:
  - name: posts
    scope:
    pagination:
    exposure:
      access:
    fields:
      - name: title
        type: string
    properties:
      meta:
seed:
  - entity: posts
    rows:
      - title: first
        meta:
      -
      - title: second
`)
	e := a.Entities[0]
	if e.Scope == nil || e.Pagination == nil || e.Exposure == nil || e.Exposure.Access == nil {
		t.Fatalf("fixture bare group node decoded to nil: scope=%v pagination=%v exposure=%v", e.Scope, e.Pagination, e.Exposure)
	}
	if s, ok := e.Properties["meta"].(map[string]any); !ok || len(s) != 0 {
		t.Fatalf("properties.meta = %#v, want empty non-nil map", e.Properties["meta"])
	}
	rows := a.Seed[0].Rows
	if m, ok := rows[0]["meta"].(map[string]any); !ok || len(m) != 0 || len(rows) != 3 || len(rows[1]) != 0 {
		t.Fatalf("rows fixture invalid: %#v", rows)
	}
	assertSpecEqual(t, mustDecodeSpec(t, mustEncodeSpec(t, a)), a)
}

func TestPack_ColonScalarsInMixedListsRoundTrip(t *testing.T) {
	a := mustDecodeSpec(t, `app:
  name: Colons
  module: example.com/colons
entities:
  - name: posts
    fields:
      - name: title
        type: string
    properties:
      links:
        - "postgres://u@h/db"
        - "a:b"
        - label: home
screens:
  - name: home
    route: /
    body:
      - kind: card
        props:
          links:
            - "https://cdn.example.net/img.png"
            - alt: hero
`)
	links, ok := a.Entities[0].Properties["links"].([]any)
	if !ok || len(links) != 3 || links[0] != "postgres://u@h/db" || links[1] != "a:b" {
		t.Fatalf("properties.links = %#v", a.Entities[0].Properties["links"])
	}
	if _, ok := a.Screens[0].Body[0].Props["links"].([]any); !ok {
		t.Fatalf("block props.links = %#v", a.Screens[0].Body[0].Props["links"])
	}
	assertSpecEqual(t, mustDecodeSpec(t, mustEncodeSpec(t, a)), a)
}

func TestPackKeepsControlScreen(t *testing.T) {
	screen := unionContactScreen(t)
	spec := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Controls", Module: "example.com/controls", DBDriver: "sqlite", DBURL: "controls.db"},
		Screens: []appspec.AppSpecScreen{screen},
	}
	form := &spec.Screens[0].Body[0]
	form.Children = append(form.Children,
		appspec.AppSpecBlock{Kind: "number_field", Props: map[string]any{"name": "count", "label": "Count", "placeholder": "Number", "help": "How many", "required": true, "disabled": true}},
		appspec.AppSpecBlock{Kind: "checkbox", Props: map[string]any{"name": "accept", "label": "Accept", "checked": true, "disabled": true}},
		appspec.AppSpecBlock{Kind: "switch", Props: map[string]any{"name": "alerts", "label": "Alerts", "checked": true}},
	)
	original := mustRenderAppSpecFiles(t, spec)
	packed, err := packReadScreens(materializeAppSpec(t, spec))
	if err != nil {
		t.Fatal(err)
	}
	if len(packed) != 1 || len(packed[0].Body) != len(spec.Screens[0].Body) || len(packed[0].Body[0].Children) != len(form.Children) {
		t.Fatalf("packed control blocks=%#v; want %d blocks, %d controls", packed, len(spec.Screens[0].Body), len(form.Children))
	}
	spec.Screens = packed
	if got, want := allScreenContent(mustRenderAppSpecFiles(t, spec)), allScreenContent(original); got != want {
		t.Fatalf("packed controls regenerate differently:\nGOT:\n%s\nWANT:\n%s", got, want)
	}
}

func TestPackUnionOmitsDerivedDescription(t *testing.T) {
	spec := reviewUnionSpec(t)
	for _, tc := range []struct {
		name string
		spec appspec.AppSpec
	}{
		{"without-entities", appspec.AppSpec{App: spec.App}},
		{"with-entities", spec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			packed, _ := packRoundTripBP(t, tc.spec)
			if packed.App.Description != tc.spec.App.Description {
				t.Fatalf("description=%q, want %q", packed.App.Description, tc.spec.App.Description)
			}
		})
	}
}

func TestPackBaseURLCanonicalRoundTrip(t *testing.T) {
	for _, baseURL := range []string{"https://slash.example/", "https://slash.example/prefix/", "http://localhost:8080", ""} {
		t.Run(baseURL, func(t *testing.T) {
			line := ""
			if baseURL != "" {
				line = "  base_url: " + baseURL + "\n"
			}
			spec, packed, _ := packRoundTripYAML(t, "app:\n  name: Slash\n  module: example.com/slash\n"+line)
			if packed.App.BaseURL != spec.App.BaseURL {
				t.Fatalf("base_url=%q, parsed=%q", packed.App.BaseURL, spec.App.BaseURL)
			}
		})
	}
}

func TestPackUnionControlCanonicalRoundTrip(t *testing.T) {
	screen := unionContactScreen(t)
	screen.Body = append(screen.Body,
		appspec.AppSpecBlock{Kind: "action_button", Props: map[string]any{"label": "Default"}},
		appspec.AppSpecBlock{Kind: "action_button", Props: map[string]any{"label": "Explicit defaults", "variant": "Primary", "type": "Button"}},
		appspec.AppSpecBlock{Kind: "action_button", Props: map[string]any{"label": "Submit", "variant": "Secondary", "type": "Submit"}},
		appspec.AppSpecBlock{Kind: "nav_links", Props: map[string]any{"label": "Default gap", "gap": "md"}},
		appspec.AppSpecBlock{Kind: "nav_links", Props: map[string]any{"label": "Small gap", "gap": "sm"}},
	)
	spec := mustDecodeSpec(t, mustEncodeSpec(t, appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Controls", Module: "example.com/controls"}, Screens: []appspec.AppSpecScreen{screen},
	}))
	packed, _ := packRoundTripBP(t, spec)
	if len(packed.Screens) != 1 || len(packed.Screens[0].Body) != len(spec.Screens[0].Body) {
		t.Fatalf("packed contact screen=%+v", packed.Screens)
	}
	for i, orig := range spec.Screens[0].Body {
		if (orig.Kind == "action_button" || orig.Kind == "nav_links") && !reflect.DeepEqual(orig, packed.Screens[0].Body[i]) {
			t.Errorf("%s %q: packed props=%#v; parsed props=%#v", orig.Kind, orig.Props["label"], packed.Screens[0].Body[i].Props, orig.Props)
		}
	}
}

func findSeedEntity(seeds []appspec.AppSpecSeedEntity, name string) *appspec.AppSpecSeedEntity {
	for i := range seeds {
		if seeds[i].Entity == name {
			return &seeds[i]
		}
	}
	return nil
}

func TestPackUnionKeepsSeedRecipe(t *testing.T) {
	spec := reviewUnionSpec(t)
	packed, _ := packRoundTripBP(t, spec)
	want := findSeedEntity(appgen.ExpandAppSpecSeed(spec).Seed, "invoices")
	got := findSeedEntity(packed.Seed, "invoices")
	if want == nil || want.Count == 0 || got == nil {
		t.Fatalf("invoices seed missing: want=%+v got=%+v", want, got)
	}
	if got.Count != want.Count || !reflect.DeepEqual(got.Weights, want.Weights) {
		t.Errorf("recipe = count %d weights %v, want count %d weights %v", got.Count, got.Weights, want.Count, want.Weights)
	}
	authored := want.Rows[:want.Authored]
	if want.Authored == 0 || len(got.Rows) != len(authored) {
		t.Fatalf("packed %d rows, want the %d authored ones", len(got.Rows), want.Authored)
	}
	for i := range authored {
		if got.Rows[i]["number"] != authored[i]["number"] || got.Rows[i]["status"] != authored[i]["status"] {
			t.Errorf("row %d = %v, want %v", i, got.Rows[i], authored[i])
		}
	}
}

func TestPackUnionRegeneratesSameFiles(t *testing.T) {
	spec := reviewUnionSpec(t)
	packed, _ := packRoundTripBP(t, spec)
	assertRegenCodeEqual(t, spec, mustDecodeSpec(t, mustEncodeSpec(t, packed)))
}

func kilnText(s string) world.Node {
	return world.Node{Kind: "text", Props: map[string]any{"value": s}}
}

func kilnButton(label, variant string) world.Node {
	return world.Node{Kind: "link_button", Props: map[string]any{"label": label, "href": "/" + label, "variant": variant}}
}

func freezePage(t *testing.T, n world.Node) (screens, leftOut string) {
	t.Helper()
	w := world.New()
	w.App = world.AppConfig{Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db"}
	w.Pages["/"] = &world.Page{Path: "/", Name: "home", Tree: world.Node{Kind: "stack", Children: []world.Node{n}}}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp := mustDecodeSpec(t, string(buf))
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("the generator refuses the frozen spec: %v\n%s", err, buf)
	}
	return allScreenContent(mustRenderAppSpecFiles(t, bp)), strings.Join(freeze.GraduationWarnings(w), "\n")
}

func TestFreezeCarriesOrNamesEveryBlockProp(t *testing.T) {
	for _, kind := range slices.Sorted(maps.Keys(world.BlockPropNames)) {
		for _, prop := range slices.Sorted(maps.Keys(world.BlockPropNames[kind])) {
			for _, name := range world.BlockPropNames[kind][prop] {
				node, want := nodeWithProp(kind, prop, name)
				screens, leftOut := freezePage(t, node)
				carried, named := strings.Contains(screens, want), strings.Contains(leftOut, "draw the "+prop+" of "+kind)
				if carried == named {
					t.Errorf("%s.%s set as %q: in Go = %v, left out = %v\nleft out: %s", kind, prop, name, carried, named, leftOut)
				}
			}
		}
	}
}

func nodeWithProp(kind, prop, name string) (world.Node, string) {
	props := map[string]any{}
	switch kind {
	case "page_header", "callout":
		props["title"] = "T"
	case "link_button":
		props["label"], props["href"] = "L", "/x"
	case "stat_card":
		props["label"], props["value"] = "L", "1"
	}
	delete(props, prop)
	values := map[string]struct {
		set  any
		want string
	}{
		"gap": {"xl", "ui.GapXL"}, "align": {"center", "ui.AlignCenter"}, "justify": {"between", "ui.JustifyBetween"},
		"no_wrap": {true, "NoWrap: true"}, "min": {"9rem", `"9rem"`}, "href": {"/marker", "/marker"},
		"heading_level": {float64(3), "HeadingLevel: 3"}, "external": {true, "External: true"}, "value": {float64(1234567), `"1234567"`},
	}
	v, ok := values[prop]
	if !ok {
		v.set, v.want = "marker "+prop, "marker "+prop
	}
	props[name] = v.set
	return world.Node{Kind: kind, Props: props}, v.want
}

func TestFreezeCarriesOrNamesBlockParts(t *testing.T) {
	titled := func(kind string, children ...world.Node) world.Node {
		return world.Node{Kind: kind, Props: map[string]any{"title": "T"}, Children: children}
	}
	for name, tc := range map[string]struct {
		node    world.Node
		want    []string
		leftOut string
	}{
		"callout text":                   {world.Node{Kind: "callout", Props: map[string]any{"title": "T", "text": "body words"}}, []string{"body words"}, ""},
		"callout with one text child":    {titled("callout", kilnText("child words")), []string{"child words"}, ""},
		"callout with more":              {titled("callout", kilnButton("go", ""), kilnText("x")), nil, `children of callout "T"`},
		"card with description and text": {world.Node{Kind: "card", Props: map[string]any{"title": "the title", "description": "the description", "text": "the text"}}, []string{"the title", "the description", "the text"}, ""},
		"card with children":             {titled("card", kilnButton("go", "")), []string{`"T"`, `"/go"`}, ""},
		"hero buttons":                   {titled("hero", kilnButton("start", ""), kilnButton("more", "secondary")), []string{`"/start"`, `"/more"`}, ""},
		"hero with a button too many":    {titled("hero", kilnButton("drop", "danger"), kilnButton("start", "primary")), []string{`"/start"`}, `children of hero "T"`},
		"page header actions":            {titled("page_header", kilnButton("go", "")), nil, `children of page_header "T"`},
		"section in a plain element":     {world.Node{Kind: "div", Children: []world.Node{{Kind: "section", Props: map[string]any{"heading": "H", "id": "s1"}}}}, []string{`"s1"`}, `heading of section "H"`},
		"actions":                        {world.Node{Kind: "button", Props: map[string]any{"label": "Go"}, Actions: map[string]world.Action{"click": {Kind: world.ActionNoop}}}, []string{`"Go"`}, `actions of button "Go"`},
	} {
		t.Run(name, func(t *testing.T) {
			screens, leftOut := freezePage(t, tc.node)
			for _, want := range tc.want {
				assertContains(t, screens, want)
			}
			if (leftOut == "") != (tc.leftOut == "") || !strings.Contains(leftOut, tc.leftOut) {
				t.Errorf("left out = %q, want %q", leftOut, tc.leftOut)
			}
		})
	}
}

func TestKilnFreezeAppSpecParsesAndValidates(t *testing.T) {
	timestamps, crud := false, true
	w := world.New()
	w.App = world.AppConfig{
		Name: "forge", Module: "example.com/forge", DBDriver: "sqlite",
		DBURL: "forge.db", StaticDir: "static", APIPrefix: "api", LLMMD: true,
		Theme:     map[string]string{"primary": "#4338ca"},
		ThemeDark: map[string]string{"primary": "#a5b4fc"},
		Auth:      world.AuthConfig{Enabled: true, DevMode: true, BasePath: "/auth"},
		Admin:     world.AdminConfig{Enabled: true, SeedEmail: "admin@example.com", SeedPassword: "seed-pw-123"}, // not-a-secret: fixture seed for the frozen app
		PWA:       world.PWAConfig{Enabled: true, Name: "Forge", StartURL: "/", Scope: "/", Display: "standalone"},
	}
	w.Entities["tasks"] = &world.Entity{
		Name: "tasks", OwnerField: "user_id", CrossOwnerRead: "tasks:read:any",
		SearchFields: []string{"title"}, Timestamps: &timestamps, CRUD: &crud, MCP: true,
		Access:       &world.AccessDeclaration{Read: "tasks:read", Create: "tasks:write"},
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
	bp := mustDecodeSpec(t, string(buf))
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("ValidateAppSpec: %v\n%s", err, buf)
	}
	screens := allScreenContent(mustRenderAppSpecFiles(t, bp))
	for _, want := range []string{"ui.Stack(", "ui.Grid(", "ui.Card("} {
		assertContains(t, screens, want)
	}
	if len(bp.Entities) != 1 || bp.Entities[0].Scope.OwnerField != "user_id" || len(bp.Entities[0].Pagination.CursorFields) != 2 {
		t.Fatalf("entity surface drifted: %+v", bp.Entities)
	}
	if len(bp.Screens) != 1 || bp.Screens[0].Layout != "app" || !bp.Screens[0].Access.Auth || bp.App.APIPrefix != "api" || !bp.App.PWA.Enabled || !bp.App.LLMMD {
		t.Fatalf("screen/app surface drifted: %+v %+v", bp.Screens, bp.App)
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
		var all strings.Builder
		for _, f := range mustRenderAppSpecFiles(t, mustDecodeSpec(t, string(buf))) {
			all.WriteString(f.Content)
		}
		assertContains(t, all.String(), "NoLLMMD: "+map[bool]string{false: "true", true: "false"}[enabled])
	}
}

func TestKilnFreezeKeywordDSNGeneratesPostgresApp(t *testing.T) {
	for _, dsn := range []string{
		"host=db.internal dbname=prod user=kiln password=S3CRET-DB-PASSWORD",
		"host=db.internal dbname=prod user=kiln",
		" postgres://kiln:S3CRET-DB-PASSWORD@db.internal:5432/prod",
	} {
		assertContains(t, frozenMain(t, dsn), `getEnv("DB_DRIVER", "postgres")`)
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
	return fileByName(mustRenderAppSpecFiles(t, mustDecodeSpec(t, string(buf))), "main.go")
}

const displayStatesYAML = `app:
  name: DS
  module: example.com/dstest
entities:
` + displayStatesEntities

const displayStatesEntities = `  - name: invoices
    crud: true
    search_fields: [number]
    fields:
      - name: number
        type: string
        required: true
      - name: amount
        type: decimal
      - name: status
        type: enum
        values: [draft, open, paid, void]
        default: draft
      - name: issued_on
        type: date
      - name: paid_on
        type: date
      - name: memo
        type: text
      - name: recurring
        type: bool
      - name: internal_code
        type: string
    states:
      field: status
      initial: [draft]
      transitions:
        - key: send
          label: Send
          from: [draft]
          to: open
          stamp: issued_on
        - key: mark_paid
          label: Mark paid
          from: [open]
          to: paid
          stamp: paid_on
          variant: primary
          permission: invoices:pay
        - key: void
          from: [draft, open]
          to: void
          variant: danger
        - key: archive
          from: [paid]
          to: void
          system: true
    display:
      singular: Invoice
      plural: Invoices
      title_fields: [number, issued_on]
      description: One billed order.
      columns: [number, amount, status, issued_on]
      nav:
        group: billing
        icon: receipt
        order: 2
        hide: true
        hide_count: true
      views:
        - key: open
          label: Open
          where: 'status = "open"'
          sort: issued_on ASC
          default: true
        - key: big
          where: 'amount >= 1000'
          sort: amount DESC
          as: cards
      facets: [status, recurring]
      form:
        main:
          - row: [number, amount]
          - section: dates
            help: The moves set these.
            items:
              - row: [issued_on, paid_on]
          - section: notes
            collapsed: true
            items: [memo]
        side: [status, recurring]
      card:
        title: number
        subtitle: memo
        badge: status
        meta: [amount, issued_on]
      fields:
        number:
          label: Number
          help: The invoice number
          placeholder: INV-0001
        amount:
          input: money
        memo:
          locked: true
        paid_on:
          show_when: 'status = "paid"'
        internal_code:
          omit: true
      page_sizes: [10, 25, 100]
      no_duplicate: true
      no_bulk: true
  - name: tags
    crud: true
    fields:
      - name: label
        type: string
        required: true
      - name: stage
        type: enum
        values: [new, gone]
        default: new
    states:
      field: stage
      advisory: true
      transitions:
        - key: retire
          from: [new]
          to: gone
    display:
      singular: Tag
`

func checkDisplayStatesEmission(t *testing.T, invoices, tags framework.EntityDeclaration) {
	t.Helper()
	src, err := appgen.RenderEntityRegistration(invoices)
	if err != nil {
		t.Fatalf("renderEntityRegistration: %v", err)
	}
	for _, want := range []string{
		"States: &framework.StatesConfig{", "Display: &framework.DisplayConfig{",
		`{Key: "mark_paid", Label: "Mark paid"`, "Hide: true, HideCount: true",
		`As: "cards"`, "Default: true", "Collapsed: true", "NoDuplicate: true",
	} {
		assertContains(t, src, want)
	}
	for _, refuse := range []string{`: ""`, ": false", ": 0,"} {
		assertNotContains(t, src, refuse)
	}
	tagSrc, err := appgen.RenderEntityRegistration(tags)
	if err != nil {
		t.Fatalf("renderEntityRegistration(tags): %v", err)
	}
	assertContains(t, tagSrc, "Advisory: true")
}

func TestDisplayStatesRoundTripThroughGo(t *testing.T) {
	bp := mustDecodeSpec(t, displayStatesYAML)
	invoices, tags := packTreeEntity(bp.Entities, "invoices"), packTreeEntity(bp.Entities, "tags")
	if invoices == nil || invoices.Display == nil || invoices.States == nil {
		t.Fatalf("fixture must decode display and states on invoices, got %+v", invoices)
	}
	if tags == nil || tags.States == nil || !tags.States.Advisory {
		t.Fatalf("fixture must decode an advisory states on tags, got %+v", tags)
	}
	checkDisplayStatesEmission(t, *invoices, *tags)
	clitest.VariantBuild(t)
	shared := mustDecodeSpec(t, packTreeYAML)
	for _, want := range []*framework.EntityDeclaration{invoices, tags} {
		if got := packTreeEntity(shared.Entities, want.Name); got == nil || !reflect.DeepEqual(*got, *want) {
			t.Fatalf("packTreeYAML's %s drifted:\n got: %+v\nwant: %+v", want.Name, got, *want)
		}
	}
	dir, _ := packTree(t)
	cmd := exec.Command("go", "test", "-short", "-mod=mod", "-run", "^TestRegisteredDisplayStatesMatchDeclaration$", ".")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated display/states round-trip test failed: %v\n%s", err, output)
	}
}
