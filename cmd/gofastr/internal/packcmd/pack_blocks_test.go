package packcmd

import (
	"go/ast"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

//gofastr:test-reads /cmd/gofastr/internal/appgen/testdata/union/gofastr.yml

func assertRegenCodeEqual(t *testing.T, beforeSpec, afterSpec appspec.AppSpec) {
	t.Helper()
	before, err := appgen.RenderAppSpecCode(beforeSpec)
	if err != nil {
		t.Fatal(err)
	}
	after, err := appgen.RenderAppSpecCode(afterSpec)
	if err != nil {
		t.Fatal(err)
	}
	rendered := make(map[string]string, len(after))
	for _, f := range after {
		rendered[f.Name] = f.Content
	}
	if len(after) != len(rendered) {
		t.Fatalf("regenerated app renders %d files under %d names", len(after), len(rendered))
	}
	for _, f := range before {
		got, ok := rendered[f.Name]
		if !ok {
			t.Errorf("%s is missing after generate, pack, generate", f.Name)
		} else if got != f.Content {
			t.Errorf("%s differs after generate, pack, generate", f.Name)
		}
		delete(rendered, f.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(rendered)) {
		t.Errorf("%s appears only after generate, pack, generate", name)
	}
}

func packRoundTrip(t *testing.T, body string) []appspec.AppSpecBlock {
	t.Helper()
	return packRoundTripApp(t, "app:\n  name: Probe\n  module: example.com/probe\nscreens:\n  - name: home\n    route: /\n    body:\n      - kind: page_header\n        props:\n          title: Home\n"+body)
}

func packRoundTripApp(t *testing.T, yml string) []appspec.AppSpecBlock {
	t.Helper()
	spec := mustDecodeSpec(t, yml)
	packed := mustPackDir(t, materializeAppSpec(t, spec))
	back := mustDecodeSpec(t, mustEncodeSpec(t, packed))
	assertRegenCodeEqual(t, spec, back)
	if home := packTreeScreen(packed, "home"); home != nil {
		return home.Body
	}
	t.Fatal("packed spec has no home screen")
	return nil
}

func TestPackKeepsCalloutAndDivider(t *testing.T) {
	body := packRoundTrip(t, `      - kind: callout
        props:
          title: Heads up
        text: Backups run nightly.
      - kind: callout
        text: Untitled note.
      - kind: divider
`)
	if len(body) != 4 {
		t.Fatalf("packed %d blocks, want 4: %#v", len(body), body)
	}
	if b := body[1]; b.Kind != "callout" || b.Props["title"] != "Heads up" || b.Text != "Backups run nightly." {
		t.Fatalf("titled callout packed as %#v", b)
	}
	if b := body[2]; b.Kind != "callout" || b.Props["title"] != nil || b.Text != "Untitled note." {
		t.Fatalf("untitled callout packed as %#v", b)
	}
	if b := body[3]; b.Kind != "divider" {
		t.Fatalf("divider packed as %#v", b)
	}
}

func TestPackKeepsStatGridLayout(t *testing.T) {
	body := packRoundTrip(t, `      - kind: stat_grid
        props:
          min: 20rem
          gap: lg
        children:
          - kind: stat_card
            props:
              label: A
              value: "1"
      - kind: stat_grid
        children:
          - kind: stat_card
            props:
              label: B
              value: "2"
      - kind: stat_row
        children:
          - kind: stat_card
            props:
              label: C
              value: "3"
      - kind: grid
        props:
          min: 24rem
          gap: sm
        children:
          - kind: stat_card
            props:
              label: D
              value: "4"
      - kind: stat_row
        children:
          - kind: card
            props:
              heading: E
`)
	if len(body) != 6 {
		t.Fatalf("packed %d blocks, want 6: %#v", len(body), body)
	}
	if b := body[1]; b.Kind != "stat_grid" || b.Props["min"] != "20rem" || b.Props["gap"] != "lg" {
		t.Fatalf("stat_grid packed as kind=%q props=%v", b.Kind, b.Props)
	}
	if b := body[2]; b.Kind != "stat_grid" || len(b.Props) != 0 {
		t.Fatalf("default stat_grid packed as kind=%q props=%v", b.Kind, b.Props)
	}
	if b := body[3]; b.Kind != "stat_row" || len(b.Props) != 0 {
		t.Fatalf("stat_row packed as kind=%q props=%v", b.Kind, b.Props)
	}
	if v := body[1].Children[0].Props["value"]; v != "1" {
		t.Fatalf("static stat_card value packed as %v", v)
	}
	if b := body[5]; b.Kind != "stat_row" || len(b.Children) != 1 {
		t.Fatalf("stat_row of a card packed as kind=%q children=%d", b.Kind, len(b.Children))
	}
}

func TestPackKeepsHeroImageAndCTAs(t *testing.T) {
	body := packRoundTrip(t, `      - kind: hero
        props:
          title: Ship it
          image: /static/hero.jpg
          cta_text: Start
          cta_href: /start
      - kind: hero
        props:
          title: Media alias
          media: /static/alias.png
      - kind: hero
        props:
          title: Only secondary
          secondary_text: Learn
          secondary_href: /learn
`)
	if len(body) != 4 {
		t.Fatalf("packed %d blocks, want 4: %#v", len(body), body)
	}
	if p := body[1].Props; p["image"] != "/static/hero.jpg" || p["cta_text"] != "Start" {
		t.Fatalf("hero packed props=%v", p)
	}
	if p := body[2].Props; p["image"] != "/static/alias.png" {
		t.Fatalf("media hero packed props=%v", p)
	}
	if p := body[3].Props; p["secondary_text"] != "Learn" || p["secondary_href"] != "/learn" || p["cta_text"] != nil {
		t.Fatalf("secondary-only hero packed props=%v", p)
	}
}

func TestPackKeepsCardHoldingChart(t *testing.T) {
	body := packRoundTripApp(t, `app:
  name: Probe
  module: example.com/probe
entities:
  - name: posts
    fields:
      - name: title
        type: string
screens:
  - name: home
    route: /
    body:
      - kind: card
        props:
          heading: Sales
          text: How we did
        children:
          - kind: bar_chart
            props:
              source:
                entity: posts
                group_by: title
          - kind: card
            props:
              heading: Note
              text: Charts update nightly
      - kind: card
        props:
          heading: Lone
        children:
          - kind: pie_chart
            props:
              source:
                entity: posts
                group_by: title
      - kind: bar_chart
        props:
          title: Titled
          source:
            entity: posts
            group_by: title
`)
	if len(body) != 3 {
		t.Fatalf("packed body has %d blocks, want 3: %+v", len(body), body)
	}
	outer := body[0]
	if outer.Kind != "card" || outer.Props["heading"] != "Sales" || outer.Props["text"] != "How we did" {
		t.Fatalf("card with chart child packed as %+v", outer)
	}
	if len(outer.Children) != 2 || outer.Children[0].Kind != "bar_chart" || outer.Children[1].Kind != "card" {
		t.Fatalf("card children packed as %+v", outer.Children)
	}
	if _, titled := outer.Children[0].Props["title"]; titled {
		t.Errorf("card heading leaked into chart title: %+v", outer.Children[0].Props)
	}
	if lone := body[1]; lone.Kind != "card" || lone.Props["heading"] != "Lone" || len(lone.Children) != 1 || lone.Children[0].Kind != "pie_chart" {
		t.Errorf("card holding one chart packed as %+v", lone)
	}
	if titled := body[2]; titled.Kind != "bar_chart" || titled.Props["title"] != "Titled" {
		t.Errorf("titled chart packed as %+v", titled)
	}
}

func TestPackKeepsSectionAndDivText(t *testing.T) {
	body := packRoundTrip(t, `      - type: section
        class: lead
        text: About this site
      - type: div
        text: A plain note
      - type: header
        class: banner
        text: Top of the page
`)
	want := []appspec.AppSpecBlock{
		{Type: "section", Class: "lead", Text: "About this site"},
		{Type: "div", Text: "A plain note"},
		{Type: "div", Class: "banner", Text: "Top of the page"},
	}
	if len(body) != 1+len(want) {
		t.Fatalf("packed body has %d blocks, want %d: %+v", len(body), 1+len(want), body)
	}
	for i, w := range want {
		got := body[i+1]
		if got.Type != w.Type || got.Class != w.Class || got.Text != w.Text || got.Kind != "" {
			t.Errorf("block %d packed as %+v, want type %q class %q text %q", i+1, got, w.Type, w.Class, w.Text)
		}
	}
}

func TestPackKeepsCardChildren(t *testing.T) {
	e := mustParseExpr(t, `ui.Card(ui.CardConfig{Heading: "Plans", Description: "Pick one"}, ui.LinkButton(ui.LinkButtonConfig{Label: "Start", Href: "/start"}))`)
	b, ok := reverseBlock(e.(*ast.CallExpr), nil)
	if !ok || b.Kind != "card" {
		t.Fatalf("reverseBlock = %+v, %v; want card", b, ok)
	}
	if len(b.Children) != 1 || b.Children[0].Kind != "link_button" || b.Children[0].Props["href"] != "/start" {
		t.Fatalf("card children = %+v", b.Children)
	}
}

func unionNodeScreens(t *testing.T) []appspec.AppSpecScreen {
	t.Helper()
	union, err := appspec.LoadAppSpec(filepath.Join("..", "appgen", "testdata", "union", "gofastr.yml"))
	mustNoErr(t, err)
	var screens []appspec.AppSpecScreen
	for _, screen := range union.Screens {
		if screen.Name == "home" {
			screen.Body = slices.DeleteFunc(slices.Clone(screen.Body), appspec.IsEntityListBlock)
			screens = append(screens, screen)
		} else if screen.Name == "type_spelled" {
			screens = append(screens, screen)
		}
	}
	if len(screens) != 2 {
		t.Fatalf("union home and type_spelled screens missing: got %d", len(screens))
	}
	return append(screens, appspec.AppSpecScreen{Name: "multi", Route: "/multi", Title: "Multi", Body: []appspec.AppSpecBlock{
		{Kind: "heading", Props: map[string]any{"level": int64(1), "text": "Multi"}},
		{Kind: "input", Props: map[string]any{"name": "q", "data-action-hint": "not an action"}, Actions: []appspec.AppSpecAction{
			{Name: "typed", Event: "input", ClientJS: "G.updateText('#out', 'typed');"},
			{Name: "left", Event: "blur", ClientJS: "G.updateText('#out', 'left');"},
		}},
	}})
}

func TestPackKeepsNodeBlocks(t *testing.T) {
	spec := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Nodes", Module: "example.com/nodes", DBDriver: "sqlite", DBURL: "nodes.db"},
		Screens: unionNodeScreens(t),
	}
	original := mustRenderAppSpecFiles(t, spec)
	packed, err := packReadScreens(materializeAppSpec(t, spec))
	mustNoErr(t, err)
	for i, s := range packed {
		if want := len(spec.Screens[i].Body); len(s.Body) != want {
			t.Fatalf("screen %s packed %d blocks, want %d: %#v", s.Name, len(s.Body), want, s.Body)
		}
	}
	input := packed[2].Body[1]
	if !slices.Equal(input.Actions, spec.Screens[2].Body[1].Actions) {
		t.Fatalf("packed actions = %#v, want typed(input) then left(blur)", input.Actions)
	}
	if _, ok := input.Props["data-action"]; ok || input.Props["data-action-hint"] != "not an action" {
		t.Fatalf("packed input props = %#v", input.Props)
	}
	spec.Screens = packed
	spec = mustDecodeSpec(t, mustEncodeSpec(t, spec))
	if got, want := allScreenContent(mustRenderAppSpecFiles(t, spec)), allScreenContent(original); got != want {
		t.Fatalf("packed node blocks regenerate differently:\nGOT:\n%s\nWANT:\n%s", got, want)
	}
}

func TestPackKeepsLineChart(t *testing.T) {
	for _, src := range []string{`appUI.LineChart(ctx, "cards", "order")`, `ui.Card(ui.CardConfig{Heading: "Orders"}, appUI.LineChart(ctx, "cards", "order"))`} {
		b, ok := reverseBlock(mustParseExpr(t, src), nil)
		if !ok || b.Kind != "line_chart" {
			t.Fatalf("%s: reverseBlock = %+v, %v", src, b, ok)
		}
		if source, _ := b.Props["source"].(map[string]any); source["entity"] != "cards" || source["group_by"] != "order" {
			t.Fatalf("%s: source = %#v", src, b.Props["source"])
		}
	}
}

const tableRowsAppSpec = `app:
  name: TableRows
  module: example.com/addtest
  db:
    driver: sqlite
    url: file:table-rows.db
entities:
  - name: widgets
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: roster
    route: /roster
    title: Roster
    body:
      - kind: data_table
        props:
          caption: People
          columns: [Name, Role]
          rows:
            - [Ada, Admin]
            - [Grace, "Developer, Ops"]
`

func TestPackTableRowsStayLists(t *testing.T) {
	dir, _ := generateBaseProject(t, tableRowsAppSpec)
	original, err := appspec.LoadAppSpec(filepath.Join(dir, "gofastr.yml"))
	mustNoErr(t, err)
	packedPath := filepath.Join(t.TempDir(), "packed.yml")
	if code := expectExit(t, func() { clitest.CovT_capStdout(t, func() { RunPack([]string{dir, "-o", packedPath}) }) }); code != -1 && code != 0 {
		t.Fatalf("pack exited %d", code)
	}
	packed, err := appspec.LoadAppSpec(packedPath)
	mustNoErr(t, err, "packed spec does not load")
	if len(packed.Screens) != 1 || len(packed.Screens[0].Body) != 1 {
		t.Fatalf("packed screens = %#v", packed.Screens)
	}
	if got, want := packed.Screens[0].Body[0].Props["rows"], original.Screens[0].Body[0].Props["rows"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("packed rows = %#v; want %#v", got, want)
	}
	if got, want := allScreenContent(mustRenderAppSpecFiles(t, packed)), allScreenContent(mustRenderAppSpecFiles(t, original)); got != want {
		t.Fatalf("packed table regenerates differently:\nGOT:\n%s\nWANT:\n%s", got, want)
	}
}

func TestPackNestedListsRoundTrip(t *testing.T) {
	spec := mustDecodeSpec(t, "app:\n  name: Nested\n  module: example.com/nested\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    properties:\n      grid:\n        - []\n        - [1, \"a, b\", \"x:y\", true, 2.5]\n        -\n          - label: one\n          - plain\n")
	if grid, ok := spec.Entities[0].Properties["grid"].([]any); !ok || len(grid) != 3 {
		t.Fatalf("fixture does not decode to three inner lists: %#v", spec.Entities[0].Properties["grid"])
	}
	assertNotContains(t, assertYAMLRoundTrip(t, spec), "\"[")
}

func TestAppSpecLayoutBlocksRenderAndPack(t *testing.T) {
	body := []appspec.AppSpecBlock{{
		Kind: "stack", Props: map[string]any{"gap": "xl"}, Children: []appspec.AppSpecBlock{
			{Kind: "cluster", Props: map[string]any{"gap": "sm", "align": "center", "justify": "between", "no_wrap": true}, Children: []appspec.AppSpecBlock{
				{Kind: "link_button", Props: map[string]any{"label": "Docs", "href": "/docs", "variant": "primary"}},
			}},
			{Kind: "grid", Props: map[string]any{"min": "14rem", "gap": "lg"}, Children: []appspec.AppSpecBlock{
				{Kind: "card", Props: map[string]any{"heading": "One"}},
				{Kind: "card", Props: map[string]any{"heading": "Two"}},
			}},
		},
	}}
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Layouts", Module: "example.com/layouts", DBDriver: "sqlite", DBURL: "layouts.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Layouts", Body: body}},
	}
	mustNoErr(t, appspec.ValidateAppSpec(bp), "validate layout blocks")
	assertContains(t, allScreenContent(mustRenderAppSpecFiles(t, bp)),
		"ui.Stack(ui.StackConfig{Gap: ui.GapXL",
		"ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true}",
		"ui.Grid(ui.GridConfig{Min: \"14rem\", Gap: ui.GapLG}")
	packed, err := packReadScreens(materializeAppSpec(t, bp))
	mustNoErr(t, err, "pack screens")
	if len(packed) != 1 || !reflect.DeepEqual(packed[0].Body, body) {
		t.Fatalf("layout blocks did not round-trip:\nwant=%#v\ngot=%#v", body, packed[0].Body)
	}
}

func TestAppSpecStackAlignDefaults(t *testing.T) {
	body := []appspec.AppSpecBlock{
		{Kind: "stack", Props: map[string]any{"gap": "xl"}, Children: []appspec.AppSpecBlock{{Kind: "card", Props: map[string]any{"heading": "Fills"}}}},
		{Kind: "stack", Props: map[string]any{"align": "start", "justify": "start"}, Children: []appspec.AppSpecBlock{{Kind: "card", Props: map[string]any{"heading": "Shrinks"}}}},
	}
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Layouts", Module: "example.com/layouts", DBDriver: "sqlite", DBURL: "layouts.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Layouts", Body: body}},
	}
	assertContains(t, allScreenContent(mustRenderAppSpecFiles(t, bp)), "ui.Stack(ui.StackConfig{Gap: ui.GapXL}", "Align: ui.AlignStart, Justify: ui.JustifyStart}")
	packed, err := packReadScreens(materializeAppSpec(t, bp))
	mustNoErr(t, err, "pack")
	if len(packed) != 1 || !reflect.DeepEqual(packed[0].Body, body) {
		t.Fatalf("align props did not round-trip:\nwant=%#v\ngot=%#v", body, packed[0].Body)
	}
}

func TestPackUnwrapsActionsWrapper(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Acts", Module: "example.com/acts", DBDriver: "sqlite", DBURL: "acts.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Acts", Body: []appspec.AppSpecBlock{
			{Type: "heading", Level: 2, Text: "Posts", Actions: []appspec.AppSpecAction{{Name: "save", Event: "click", ClientJS: "x()"}}},
			{Kind: "card", Props: map[string]any{"heading": "One"}},
		}}},
	}
	dir := materializeAppSpec(t, bp)
	assertContains(t, clitest.ReadFile(t, dir, "screen_home.go"), "html.Div(", appgen.AppSpecScreenStackOpen)
	packed, err := packReadScreens(dir)
	if err != nil || len(packed) != 1 {
		t.Fatalf("pack: err=%v len=%d", err, len(packed))
	}
	kinds := make([]string, len(packed[0].Body))
	for i, b := range packed[0].Body {
		kinds[i] = b.Kind
	}
	if !slices.Contains(kinds, "card") || slices.Contains(kinds, "stack") {
		t.Errorf("screen with actions packed to top-level kinds %v", kinds)
	}
}

func TestListFirstKeepsPageHeading(t *testing.T) {
	bp := entityPackApp("Idx", framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
	bp.Screens = []appspec.AppSpecScreen{
		{Name: "index", Route: "/index", Title: "Posts", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "posts", Text: "Index list"}}},
		{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{{Kind: "page_header", Props: map[string]any{"title": "Home"}}, {Kind: "entity_list", Entity: "posts", Text: "Home list"}}},
		{Name: "para", Route: "/para", Title: "Para", Body: []appspec.AppSpecBlock{{Type: "paragraph", Text: "Recent posts."}, {Kind: "entity_list", Entity: "posts", Text: "Para list"}}},
		{Name: "nested", Route: "/nested", Title: "Nested", Body: []appspec.AppSpecBlock{{Kind: "stack", Children: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "posts", Text: "Nested list"}}}, {Kind: "page_header", Props: map[string]any{"title": "Later"}}}},
		{Name: "titled", Route: "/titled", Title: "Titled", Body: []appspec.AppSpecBlock{{Type: "h1", Text: "Posts"}, {Kind: "stack", Children: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "posts", Text: "Titled list"}}}}},
	}
	var all strings.Builder
	for _, src := range filesByName(mustRenderAppSpecFiles(t, bp)) {
		all.WriteString(inlinePhrases(src))
	}
	assertContains(t, all.String(), `.Heading("Index list", 1)`, `.Heading("Home list", 2)`, `.Heading("Para list", 1)`, `.Heading("Nested list", 1)`, `.Heading("Titled list", 2)`)
	assertNotContains(t, all.String(), "HeadingLevel", "WithHeading")
}

func TestPackKeepsHandWrittenRootStack(t *testing.T) {
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Root", Module: "example.com/root", DBDriver: "sqlite", DBURL: "root.db"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Root", Body: []appspec.AppSpecBlock{{Kind: "card", Props: map[string]any{"heading": "One"}}}}},
	}
	dir := materializeAppSpec(t, bp)
	path := filepath.Join(dir, "screen_home.go")
	src := mustReadFile(t, path)
	edited := strings.Replace(src, appgen.AppSpecScreenStackOpen, "ui.Stack(ui.StackConfig{Gap: ui.GapXL, Align: ui.AlignStart},", 1)
	if edited == src {
		t.Fatalf("screen stack not found in screen_home.go:\n%s", src)
	}
	mustWriteFile(t, path, edited)
	packed, err := packReadScreens(dir)
	mustNoErr(t, err, "pack")
	for _, s := range packed {
		if len(s.Body) > 0 {
			t.Errorf("screen %q packed to %d blocks; hand-written root stack would lose Align", s.Name, len(s.Body))
		}
	}
}

func TestDashboardCardTitlesAreH2(t *testing.T) {
	crudOn := true
	chart := func(title string) appspec.AppSpecBlock {
		return appspec.AppSpecBlock{Kind: "bar_chart", Props: map[string]any{"title": title, "source": map[string]any{"entity": "tickets", "group_by": "status"}}}
	}
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Dash", Module: "example.com/dash"},
		Entities: []framework.EntityDeclaration{{
			Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "tickets",
			Exposure: &framework.ExposureDeclaration{CRUD: &crudOn},
			Fields:   []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "status", Type: "enum", Values: []string{"open", "closed"}}},
		}},
		Screens: []appspec.AppSpecScreen{{Name: "dashboard", Route: "/", Body: []appspec.AppSpecBlock{
			{Kind: "stat_row", Children: []appspec.AppSpecBlock{{Kind: "stat_card", Props: map[string]any{"label": "Open", "value": "3"}}}},
			chart("Top chart"),
			{Kind: "card", Props: map[string]any{"heading": "Top card", "text": "x"}},
			{Kind: "section", Props: map[string]any{"heading": "Breakdown"}, Children: []appspec.AppSpecBlock{
				chart("Nested chart"),
				{Kind: "card", Props: map[string]any{"heading": "Nested card", "text": "y"}},
			}},
		}}},
	}
	screen := inlinePhrases(filesByName(mustRenderAppSpecFiles(t, bp))["screen_dashboard.go"])
	if screen == "" {
		t.Fatal("no screen_dashboard.go rendered")
	}
	assertContains(t, screen, `ui.CardConfig{Heading: "Top chart", HeadingLevel: 2}`, `ui.CardConfig{Heading: "Top card", Description: "x", HeadingLevel: 2}`, `ui.CardConfig{Heading: "Nested chart"}`, `ui.CardConfig{Heading: "Nested card", Description: "y"}`)
}

func chartAppSpecYAML(chartKind string) string {
	return "app:\n  name: Charts\n  module: example.com/charts\nentities:\n  - name: orders\n    fields:\n      - name: status\n        type: string\nscreens:\n  - name: dashboard\n    route: /\n    body:\n      - kind: " + chartKind + "\n        props:\n          title: Orders by status\n          source:\n            entity: orders\n            group_by: status\n"
}

func TestGeneratorEmitsNoBespokeClasses(t *testing.T) {
	files := mustRenderAppSpecFiles(t, mustLoadSpecYAML(t, chartAppSpecYAML("bar_chart")))
	for _, f := range files {
		assertNotContains(t, f.Content, "mrd-", `class: "gofastr-`, `class=\"gofastr-`)
	}
	assertContains(t, allScreenContent(files), `ui.Card(ui.CardConfig{Heading: "Orders by status", HeadingLevel: 2}`)
}

func TestLineChartRenders(t *testing.T) {
	screens := allScreenContent(mustRenderAppSpecFiles(t, mustLoadSpecYAML(t, chartAppSpecYAML("line_chart"))))
	assertContains(t, screens, `appUI.LineChart(ctx, "orders", "status")`)
	assertNotContains(t, screens, "noderender")
}

const controlBlocksBody = `    body:
      - kind: custom_form
        props:
          action: /contact
          submit: Send
        children:
          - kind: text_field
            props:
              label: Email
              name: email
              required: true
          - kind: select_field
            props:
              label: Topic
              name: topic
              options: [Sales, Support]
          - kind: radio_group
            props:
              legend: Plan
              name: plan
              options:
                - label: Free
                  value: free
                  checked: true
                - label: Pro
                  value: pro
      - kind: data_table
        props:
          caption: People
          columns: [Name]
          rows:
            - [Ada]
      - kind: item_list
        props:
          ordered: true
        children:
          - type: link
            href: /terms
            text: Terms
      - kind: action_button
        props:
          label: Cancel
          variant: Ghost
      - kind: nav_links
        props:
          label: More
        children:
          - type: link
            href: /help
            text: Help
      - kind: data_table
        props:
          caption: People
          id: people-2
          columns: [Name]
      - kind: custom_form
        props:
          action: /search
          method: GET
          hide_submit: true
`

func TestAppSpecYAMLControlBlocksBuild(t *testing.T) {
	yml := clitest.AddScreenBaseAppSpec("example.com/addtest") + controlBlocksBody
	dir, _ := generateBaseProject(t, yml)
	assertContains(t, inlinePhrases(clitest.ReadFile(t, dir, "screen_about.go")),
		`ui.Form(ui.FormConfig{Action: "/contact", SubmitLabel: "Send", Ctx: ctx}`,
		`ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "email", Label: "Email", Required: true})`,
		`[]ui.SelectOption{{Value: "Sales", Text: "Sales"}, {Value: "Support", Text: "Support"}}`,
		`{Value: "free", Label: "Free", Checked: true}`,
		`html.OrderedList(`,
		`ui.Button(ui.ButtonConfig{Label: "Cancel", Variant: ui.ButtonGhost, Type: "button", Ctx: ctx})`,
		`html.Nav(html.NavConfig{Label: "More"}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}`,
		`ID: "people-2"`, `Method: "GET"`)
	clitest.VariantBuild(t)
	mine, shared := mustDecodeSpec(t, yml), mustDecodeSpec(t, packTreeYAML)
	if got, want := packTreeScreen(shared, "about"), packTreeScreen(mine, "about"); want == nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("packTreeYAML about screen mismatch:\n got: %+v\nwant: %+v", got, want)
	}
	packTree(t)
}
