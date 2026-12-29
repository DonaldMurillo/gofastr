//gofastr:test-reads /cmd/gofastr/internal/appgen/testdata/union/gofastr.yml

package packcmd

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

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

func secretFixtureBP(name, mod, db string) appspec.AppSpec {
	bp := entityPackApp(name, framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
	bp.App.Module, bp.App.DBDriver, bp.App.DBURL = mod, "postgres", db
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, JWTSecret: "shhh"}
	return bp
}

func TestPackOutOwnerOnlyOnOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := materializeAppSpec(t, secretFixtureBP("Packperm", "example.com/packperm", "postgres://user:pw@db:5432/packperm"))
	_, err := os.Stat(filepath.Join(dir, ".env"))
	mustNoErr(t, err, "generated app has no .env")
	out := filepath.Join(t.TempDir(), "out.yml")
	mustNoErr(t, os.WriteFile(out, []byte("stale\n"), 0o644))
	mustNoErr(t, os.Chmod(out, 0o644))
	if code := expectExit(t, func() { RunPack([]string{dir, "-o", out}) }); code != -1 && code != 0 {
		t.Fatalf("runPack exited %d", code)
	}
	assertContains(t, mustReadFile(t, out), "postgres://user:pw@db:5432/packperm")
	info, err := os.Stat(out)
	mustNoErr(t, err)
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Errorf("SECURITY: pack -o output is %04o — secret-bearing yml readable beyond owner", got)
	}
}

func TestPackDetectsKeywordDSNSecret(t *testing.T) {
	for _, tc := range []struct {
		name, dsn, jwt, seed string
		want                 bool
	}{
		{name: "keyword/value DSN with password", dsn: "host=db user=app password=hunter2 dbname=app", want: true},
		{name: "URL DSN with password", dsn: "postgres://user:pw@db:5432/app", want: true},
		{name: "sqlite file DSN", dsn: "file:app.db", want: false},
		{name: "unparseable URL DSN with userinfo", dsn: "postgres://user:pw%zz@db:5432/app", want: true},
		{name: "JWT secret only", jwt: "s3cr3t", want: true},
		{name: "seed password only", seed: "hunter2", want: true},
		{name: "nothing secret", want: false},
	} {
		bp := appspec.AppSpec{App: appspec.AppSpecApp{DBURL: tc.dsn, Auth: appspec.AppSpecAuth{JWTSecret: tc.jwt}, Admin: appspec.AppSpecAdmin{SeedPassword: tc.seed}}}
		got := secretsInAppSpec(bp)
		if got != tc.want {
			t.Errorf("%s: secretsInAppSpec = %v, want %v", tc.name, got, tc.want)
		}
		if dsnredact.HasSecret(tc.dsn) && !got {
			t.Errorf("%s: dsnredact.HasSecret(%q) = true but secretsInAppSpec = false", tc.name, tc.dsn)
		}
	}
}

func TestPackOutputReplacesWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	mustNoErr(t, os.WriteFile(path, []byte("old"), 0o644))
	filepermtest.AssertReplacesWhole(t, path, func() error { return writeSecretFile(path, "new") })
	if got := mustReadFile(t, path); got != "new" {
		t.Fatalf("gofastr.yml = %q, want new", got)
	}
}

func TestPackStdoutIsOnlyYAML(t *testing.T) {
	bp := secretFixtureBP("Packout", "example.com/packout", "postgres://user:pw@db:5432/packout")
	dir := materializeAppSpec(t, bp)
	_, err := os.Stat(filepath.Join(dir, ".env"))
	mustNoErr(t, err, "generated app has no .env")
	if !secretsInAppSpec(bp) {
		t.Fatal("fixture app spec carries no secrets")
	}
	var out string
	if code := expectExit(t, func() { out = clitest.CovT_capStdout(t, func() { RunPack([]string{dir}) }) }); code != -1 && code != 0 {
		t.Fatalf("runPack exited %d", code)
	}
	assertNotContains(t, out, "⚠", "pack: output contains secrets")
	mustLoadSpecYAML(t, out)
}

func TestPackRefusesBadOutFlag(t *testing.T) {
	dir := materializeAppSpec(t, entityPackApp("Packflag", framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}))
	for _, args := range [][]string{{dir, "-o"}, {dir, "--out"}, {"--output", "x.yml", dir}} {
		var out string
		code := expectExit(t, func() { out = clitest.CovT_capStdout(t, func() { RunPack(args) }) })
		if code != 2 || strings.Contains(out, "entities:") {
			t.Errorf("pack %q exited %d with stdout:\n%s", args, code, out)
		}
	}
}

func TestPackRefusesFlagAsOutput(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	mustWriteFile(t, filepath.Join(dir, ".env"), "JWT_SECRET=never-write-this-secret\n")
	t.Chdir(t.TempDir())
	for _, flag := range []string{"-o", "--out"} {
		for _, val := range []struct{ name, arg string }{{"flag", "--help"}, {"empty", ""}} {
			t.Run(flag+"/"+val.name, func(t *testing.T) { checkRefusesFlagOutput(t, dir, flag, val.arg) })
		}
	}
}

func checkRefusesFlagOutput(t *testing.T, dir, flag, arg string) {
	t.Helper()
	var output string
	if code := expectExit(t, func() {
		output = clitest.CovT_capStdout(t, func() { RunPack([]string{dir, flag, arg}) })
	}); code != 2 {
		t.Errorf("%s %q exited %d, want usage error 2", flag, arg, code)
	}
	if data, err := os.ReadFile("--help"); !os.IsNotExist(err) {
		t.Errorf("flag became an output file containing secret=%t: %v", strings.Contains(string(data), "never-write-this-secret"), err)
	}
	assertNotContains(t, output, "never-write-this-secret")
}

func TestPackAcceptsJoinedOutFlag(t *testing.T) {
	for _, flag := range []string{"--out=x.yml", "-o=x.yml"} {
		opts, err := parsePackArgs([]string{".", flag})
		if err != nil || opts.out != "x.yml" {
			t.Errorf("parsePackArgs(%q) = %+v, %v; want out=x.yml", flag, opts, err)
		}
	}
	for _, flag := range []string{"--out=", "-o="} {
		if _, err := parsePackArgs([]string{flag}); err == nil {
			t.Errorf("parsePackArgs(%q) accepted an empty file name", flag)
		}
	}
}

var packHostileStrings = []string{
	"x\x1b]52;c;cHduZWQ=\x07y",
	"x\x1bcy",
	"x\u009d52;c;cHduZWQ=\ay",
	"x\u009b31my",
	"x\u202ey",
	"x\u200by",
	"x\x7fy",
	"x\x00y",
	"x\ry",
}

func TestPackOutputCarriesNoTerminalControls(t *testing.T) {
	for _, v := range packHostileStrings {
		t.Run(fmt.Sprintf("value %q", v), func(t *testing.T) { checkPackValueRoundTrip(t, v) })
	}
	t.Run("block list item", func(t *testing.T) {
		var sb strings.Builder
		if err := writeYAMLListItem(&sb, packHostileStrings[0], 0, nil, "x"); err != nil {
			t.Fatal(err)
		}
		assertNoTerminalControls(t, sb.String())
	})
	t.Run("check notes", checkPackNotesCarryNoTerminalControls)
	t.Run("map key", func(t *testing.T) {
		for _, k := range packHostileStrings {
			if _, err := encodeKeyValue(k, "v"); err == nil {
				t.Errorf("SECURITY: [pack-terminal-controls] key %q was emitted raw", k)
			}
		}
	})
}

func assertNoTerminalControls(t *testing.T, out string) {
	t.Helper()
	for _, r := range out {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Fatalf("SECURITY: [pack-terminal-controls] pack output carries raw rune %U:\n%q", r, out)
		}
	}
}

func checkPackValueRoundTrip(t *testing.T, v string) {
	out := mustEncodeSpec(t, appspec.AppSpec{
		App:  appspec.AppSpecApp{Name: v, Module: "example.com/probe"},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"cell": v, "tags": []any{"ok", v}}}}},
	})
	assertNoTerminalControls(t, out)
	node, err := coreyaml.Parse(out)
	if err != nil {
		t.Fatalf("emitted file does not parse: %v\n%s", err, out)
	}
	if got, _ := node.Map["app"].Map["name"].Value.(string); got != v {
		t.Errorf("app name = %q, want %q", got, v)
	}
	row := node.Map["seed"].List[0].Map["rows"].List[0]
	if got, _ := row.Map["cell"].Value.(string); got != v {
		t.Errorf("seed cell = %q, want %q", got, v)
	}
	tags := row.Map["tags"]
	if tags == nil || len(tags.List) != 2 {
		t.Errorf("flow list did not round-trip: %+v", tags)
	} else if got, _ := tags.List[1].Value.(string); got != v {
		t.Errorf("flow-list item = %q, want %q", got, v)
	}
}

func checkPackNotesCarryNoTerminalControls(t *testing.T) {
	c := packCheck{
		HandWritten: []string{"entities/" + packHostileStrings[1] + ".go"},
		Unread:      []packFileNote{{Path: packHostileStrings[2] + ".go", Note: "a symlink"}},
		Unrecovered: []packFileNote{{Path: packHostileStrings[4] + ".go", Note: "differs"}},
	}
	assertNoTerminalControls(t, clitest.CovT_capStdout(t, func() { reportPackCheck(c, false) }))
	got := clitest.CovT_capStderr(t, func() { reportPackCheck(c, true) })
	assertContains(t, got, "entities/x")
	assertNoTerminalControls(t, got)
}

func TestFreezeEnvRefNeverBootsAsLiteral(t *testing.T) {
	w := world.New()
	w.App = world.AppConfig{
		Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db",
		Auth:  world.AuthConfig{Enabled: true, DevMode: false, JWTSecret: "live-freeze-time-secret"},
		Admin: world.AdminConfig{Enabled: true, SeedEmail: "admin@example.com", SeedPassword: "fixture-not-a-real-secret"}, // not-a-secret: obviously-fake fixture value, never a credential
	}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp := mustDecodeSpec(t, string(buf))
	if bp.App.Auth.JWTSecret != "${JWT_SECRET}" || bp.App.Admin.SeedPassword != "${ADMIN_SEED_PASSWORD}" {
		t.Fatalf("precondition: unexpected freeze refs: jwt=%q seed=%q", bp.App.Auth.JWTSecret, bp.App.Admin.SeedPassword)
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("validateAppSpec: %v", err)
	}
	files := mustRenderAppSpecFiles(t, bp)
	envContent, ok := filesByName(files)[".env"]
	if !ok {
		t.Fatalf("no .env emitted; files: %v", sortedNames(files))
	}
	envPath := filepath.Join(t.TempDir(), ".env")
	mustWriteFile(t, envPath, envContent)
	envrefScrubEnv(t, "JWT_SECRET", "ADMIN_SEED_PASSWORD")
	if err := dotenv.LoadAndApply(envPath); err != nil {
		t.Fatalf("dotenv.LoadAndApply: %v\n.env:\n%s", err, envContent)
	}
	jwt := os.Getenv("JWT_SECRET")
	if jwt == "${JWT_SECRET}" {
		t.Errorf("JWT_SECRET booted as literal ref\n.env:\n%s", envContent)
	}
	if os.Getenv("ADMIN_SEED_PASSWORD") == "${ADMIN_SEED_PASSWORD}" {
		t.Errorf("ADMIN_SEED_PASSWORD booted as literal ref\n.env:\n%s", envContent)
	}
	assertForgedLiteralTokenRejected(t, jwt)
}

func assertForgedLiteralTokenRejected(t *testing.T, jwt string) {
	t.Helper()
	if jwt == "" || jwt == "${JWT_SECRET}" {
		return
	}
	forger := auth.NewJWTAuth("${JWT_SECRET}", time.Hour)
	tok, err := forger.GenerateToken(&auth.BasicUser{ID: "attacker", Email: "attacker@example.com", Roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("forge token: %v", err)
	}
	if claims, err := auth.NewJWTAuth(jwt, time.Hour).ValidateToken(tok); err == nil {
		t.Errorf("forged token verified against app signing key (claims: id=%s roles=%v)", claims.UserID, claims.Roles)
	}
}

func envrefScrubEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		old, had := os.LookupEnv(k)
		os.Unsetenv(k)
		t.Cleanup(func() {
			if had {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
		})
	}
}

func TestEnvValuesRoundTrip(t *testing.T) {
	jwt := `"leading quote" and $dollar`
	seed := `'quoted' #hash \backslash`
	dsn := "postgres://app:plainpw@db:5432/app"
	var bp appspec.AppSpec
	bp.App.Name, bp.App.Module, bp.App.DBURL = "RT", "example.com/rt", dsn
	bp.App.Auth.Enabled, bp.App.Auth.JWTSecret = true, jwt
	bp.App.Admin.SeedEmail, bp.App.Admin.SeedPassword = "admin@example.com", seed // not-a-secret: the caller passes a test value

	env := appgen.RenderAppSpecEnv(bp)
	want := map[string]string{"JWT_SECRET": jwt, "DATABASE_URL": dsn, "ADMIN_SEED_PASSWORD": seed}
	parsed, err := dotenv.Parse(strings.NewReader(env))
	if err != nil {
		t.Fatalf("core/dotenv parse: %v\n%s", err, env)
	}
	assertEnvMapMatches(t, "dotenv", parsed, want)
	path := filepath.Join(t.TempDir(), ".env")
	clitest.WriteTestFile(t, path, env)
	packed, err := packReadDotEnv(path)
	if err != nil {
		t.Fatalf("packReadDotEnv: %v", err)
	}
	assertEnvMapMatches(t, "pack", packed, want)
}

func assertEnvMapMatches(t *testing.T, label string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s round-trip %s = %q, want %q", label, k, got[k], v)
		}
	}
}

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

func stubFontFetcher(t *testing.T, fn func(family string) ([]byte, error)) {
	t.Helper()
	prev := appgen.FontFetcher
	appgen.FontFetcher = fn
	t.Cleanup(func() { appgen.FontFetcher = prev })
}

const appHomeSpec = `app:
  name: Home
  module: example.com/home
  auth:
    enabled: true
screens:
  - name: home
    route: /
    title: Home
    body:
      - kind: heading
        text: Welcome
  - name: pricing
    route: /pricing
    layout: marketing
    title: Pricing
    body:
      - kind: heading
        text: Pricing
  - name: login
    route: /login
    layout: marketing
    title: Sign in
    body:
      - kind: login_form
  - name: signup
    route: /signup
    layout: marketing
    title: Create your account
    body:
      - kind: signup_form
  - name: dashboard
    route: /app
    layout: app
    title: Dashboard
    access:
      auth: true
    body:
      - kind: heading
        text: Dashboard
  - name: reports
    route: /reports
    layout: app
    title: Reports
    body:
      - kind: heading
        text: Reports
`

func TestPackKeepsTheAppHome(t *testing.T) {
	variants := map[string]string{
		"nav":          appHomeSpec + "nav:\n  - label: Dashboard\n    href: /app\n  - label: Reports\n    href: /reports\n",
		"no-nav":       appHomeSpec,
		"default-home": strings.ReplaceAll(strings.Replace(appHomeSpec, "route: /\n", "route: /welcome\n", 1), "    layout: app\n", "") + "nav:\n  - label: Dashboard\n    href: /app\n",
	}
	for name, yml := range variants {
		t.Run(name, func(t *testing.T) {
			spec := mustDecodeSpec(t, yml)
			packed := mustPackDir(t, materializeAppSpec(t, spec))
			assertRegenCodeEqual(t, spec, mustDecodeSpec(t, mustEncodeSpec(t, packed)))
		})
	}
}

func TestAppHomeSkipsSymlinkedAppGo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	const src = "package main\nfunc marketingHeader() {\n\tif u := handler.GetUser(ctx); u != nil {\n\t\t_ = ui.Link{Href: \"/linked\"}\n\t}\n}\n"
	mustWriteFile(t, filepath.Join(dir, "real.txt"), src)
	mustWriteFile(t, filepath.Join(dir, "app.go"), src)
	if got := packReadAppHome(dir); got != "/linked" {
		t.Fatalf("regular app.go: home = %q, want /linked", got)
	}
	mustWriteFile(t, filepath.Join(dir, "app.go"), strings.Replace(src, "package main\n", "package main\nfunc (kind) marketingHeader() string { return \"\" }\n", 1))
	if got := packReadAppHome(dir); got != "/linked" {
		t.Fatalf("a method named marketingHeader above the function: home = %q, want /linked", got)
	}
	if err := os.Remove(filepath.Join(dir, "app.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(dir, "app.go")); err != nil {
		t.Fatal(err)
	}
	if got := packReadAppHome(dir); got != "" {
		t.Fatalf("symlinked app.go parsed: home = %q", got)
	}
}

func TestPackRoundTripPerScreenFiles(t *testing.T) {
	crud := true
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "T", Module: "example.com/rt", DBDriver: "sqlite"},
		Entities: []framework.EntityDeclaration{{
			Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
			Name: "zebra", Exposure: &framework.ExposureDeclaration{CRUD: &crud},
			Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}},
		}},
		Screens: []appspec.AppSpecScreen{
			{Name: "zebra", Route: "/zebra", Title: "Zebras", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "zebra", Create: true}}},
			{Name: "alpha", Route: "/alpha", Title: "Alpha"},
			{Name: "zebra_detail", Route: "/zebra/{id}", Title: "Zebra", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "zebra"}}},
		},
	}
	got, err := packReadScreens(materializeAppSpec(t, bp))
	if err != nil {
		t.Fatalf("packReadScreens: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("packed %d screens, want 3: %+v", len(got), got)
	}
	gotNames := make([]string, len(got))
	for i, s := range got {
		gotNames[i] = s.Name
	}
	if want := []string{"zebra", "alpha", "zebra_detail"}; !reflect.DeepEqual(want, gotNames) {
		t.Fatalf("screen order not recovered: want %v, got %v", want, gotNames)
	}
}

func TestPackLegacyAggregatedScreens(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "screens.go"), `package main
import (
	"context"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)
type HomeScreen struct{}
func (s *HomeScreen) ScreenTitle(ctx context.Context) string { return "Home" }
func (s *HomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *HomeScreen) Render() render.HTML { return render.Tag("div", nil, nil) }
`)
	mustWriteFile(t, filepath.Join(dir, "app.go"), `package main
import "database/sql"
import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
)
func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) {
	site.Register("/", &HomeScreen{}, nil)
}
`)
	got, err := packReadScreens(dir)
	if err != nil || len(got) != 1 || got[0].Name != "home" || got[0].Route != "/" {
		t.Fatalf("legacy fallback: got=%+v err=%v", got, err)
	}
}

func generatedFuncBody(src, name string) string {
	start := strings.Index(src, "func "+name+"(")
	if start < 0 {
		return ""
	}
	depth := 0
	for i := start; i < len(src); i++ {
		if src[i] == '{' {
			depth++
		} else if src[i] == '}' {
			depth--
			if depth == 0 {
				return src[start : i+1]
			}
		}
	}
	return ""
}

func registeredScreenRoutes(files []appgen.GeneratedFile) map[string]bool {
	registered := map[string]bool{}
	re1 := regexp.MustCompile(`\bsite\.Register\("([^"]+)"`)
	re2 := regexp.MustCompile(`\bsite\.RegisterScreen\(app\.NewScreen\("([^"]+)"`)
	for _, f := range files {
		for _, m := range re1.FindAllStringSubmatch(f.Content, -1) {
			registered[m[1]] = true
		}
		for _, m := range re2.FindAllStringSubmatch(f.Content, -1) {
			registered[m[1]] = true
		}
	}
	return registered
}

func collectMarketingHrefs(t *testing.T, appGo string) (map[string]string, []string) {
	t.Helper()
	hrefRe := regexp.MustCompile(`Href: "([^"]+)"`)
	bodies := map[string]string{}
	var hrefs []string
	for _, fn := range []string{"marketingHeader", "marketingFooter"} {
		body := generatedFuncBody(appGo, fn)
		found := hrefRe.FindAllStringSubmatch(body, -1)
		if body == "" || len(found) == 0 {
			t.Fatalf("app.go %s missing or emits no Href:\n%s", fn, body)
		}
		bodies[fn] = body
		for _, m := range found {
			hrefs = append(hrefs, m[1])
		}
	}
	return bodies, hrefs
}

func checkMarketingChromeLinks(t *testing.T, withAuth bool) {
	t.Helper()
	files := mustRenderAppSpecFiles(t, mustLoadSpecYAML(t, clitest.MarketingLinksFixtureYAML(withAuth)))
	registered := registeredScreenRoutes(files)
	for _, mustExist := range []string{"/", "/pricing"} {
		if !registered[mustExist] {
			t.Fatalf("fixture route %s not registered; registered=%v", mustExist, slices.Sorted(maps.Keys(registered)))
		}
	}
	appGo := inlinePhrases(fileByName(files, "app.go"))
	if appGo == "" {
		t.Fatal("generation produced no app.go")
	}
	bodies, hrefs := collectMarketingHrefs(t, appGo)
	for _, href := range hrefs {
		if !registered[href] {
			t.Errorf("marketing chrome links to %q, not registered (%v)", href, slices.Sorted(maps.Keys(registered)))
		}
	}
	for _, absent := range []string{"/about", "/terms", "/privacy"} {
		if slices.Contains(hrefs, absent) {
			t.Errorf("chrome still links %q though no screen registers it", absent)
		}
	}
	assertContains(t, bodies["marketingHeader"], `Href: "/pricing"`)
	assertContains(t, bodies["marketingFooter"], `Title: "Product"`)
	assertContains(t, bodies["marketingFooter"], `{Label: "Pricing", Href: "/pricing"}`)
}

func TestMarketingChromeLinksMatchRegisteredScreens(t *testing.T) {
	for _, tc := range []struct {
		name     string
		withAuth bool
	}{{"plain", false}, {"auth_header", true}} {
		t.Run(tc.name, func(t *testing.T) { checkMarketingChromeLinks(t, tc.withAuth) })
	}
}

func websitesAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", StaticDir: "static", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "categories", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
			{Name: "items", Fields: []framework.FieldDeclaration{
				{Name: "name", Type: "string", Required: true},
				{Name: "status", Type: "enum", Values: []string{"draft", "published"}},
				{Name: "category_id", Type: "relation", To: "categories"},
				{Name: "price", Type: "decimal"},
			}},
		},
		Screens: []appspec.AppSpecScreen{
			{Name: "dashboard", Route: "/", Body: []appspec.AppSpecBlock{
				{Kind: "section", Props: map[string]any{"class": "wrap"}, Children: []appspec.AppSpecBlock{
					{Kind: "entity_list", Entity: "items", Fields: []string{"name", "status"}, Limit: 5},
				}},
				{Kind: "entity_form", Entity: "items", Mode: "create"},
			}},
			{Name: "item_detail", Route: "/items/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "items"}}},
		},
		Seed: []appspec.AppSpecSeedEntity{
			{Entity: "categories", Rows: []map[string]any{{"name": "Tools"}}},
			{Entity: "items", Rows: []map[string]any{{"name": "Hammer", "price": 9.99}}},
		},
	}
}

func TestAppSpec_APIPrefixAndSeedWiring(t *testing.T) {
	main := appgen.RenderAppSpecMain(websitesAppSpec())
	assertContains(t, main, "APIPrefix: apiPrefix", "fwApp.WithSeed(", "seedData()",
		"ch.TableEmpty(ctx)", `uihost.WithStaticDir("static"), uihost.WithCustomCSS(fontFaceCSS)`)
	assertNotContains(t, main, "appBaseCSS", "ReadCustomCSSFile")
}

func TestAppSpec_AppConstsAndRoutes(t *testing.T) {
	bp := websitesAppSpec()
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, `apiPrefix = "api"`)
	assertContains(t, allScreenContent(mustRenderAppSpecFiles(t, bp)), `site.Register("/items/:id"`)
	assertNotContains(t, app, "appBaseCSS", ".gofastr-entity", ".gofastr-auth")
}

func TestAppSpec_ScreensAreKilnFree(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertNotContains(t, screens, "gofastr/kiln")
	if strings.Contains(screens, "noderender") && !strings.Contains(screens, "core-ui/noderender") {
		t.Error("screens use a non-first-party noderender")
	}
}

func TestAppSpec_NestedEntityListRenders(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertNotContains(t, screens, `Kind: "entity_list"`)
	assertContains(t, screens, `appUI.List("items")`)
}

func TestAppSpec_FormEnumAndRelationFields(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertContains(t, screens, `interactive.Post("/api/items")`, `Value: "draft"`, `Value: "published"`, `"data-rel-entity": "categories"`)
	assertNotContains(t, screens, `"data-cui-rpc": "/api/items"`)
}

func TestAppSpec_AppCRUDScreensSynthesized(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{
			{Name: "name", Type: "string", Required: true},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}},
		}}},
		Nav: []appspec.AppSpecNavItem{{Label: "Widgets", Href: "/app/widgets"}},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/app/widgets", Layout: "app", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets", Fields: []string{"name", "status"}, Create: true}}},
			{Name: "widget_detail", Route: "/app/widgets/{id}", Layout: "app", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
		},
	}
	files := mustRenderAppSpecFiles(t, bp)
	screens := allScreenContent(files)
	crudFile := fileByName(files, "screen_widgets_crud.go")
	if crudFile == "" {
		t.Fatalf("missing screen_widgets_crud.go; files=%v", sortedNames(files))
	}
	assertContains(t, screens, `appUI.Create("widgets").Base("/app/widgets")`, `appUI.Record("widgets", s.id).Delete().Duplicate()`, `appUI.List("widgets").Columns("name", "status")`, `"/app/widgets/create"`)
	assertNotContains(t, screens, `appUI.List("widgets").Columns("name", "status").NoCreate()`, "/edit")
	assertContains(t, crudFile, `record.Intercept = &app.Intercept{From: "/app/widgets", As: app.ScreenDrawer}`)
	appGo := fileByName(files, "app.go")
	assertNotContains(t, appGo, `appUI.List("widgets")`)
	assertContains(t, appGo, "var appUI *entityui.UI", "appUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))")
	assertContains(t, fileByName(files, "extensions.go"), "var appExtensions = entityui.Extensions{}")
}

func TestAppSpec_LoginScreenAndAdminWiring(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{
		Enabled: true, Path: "/admin", Role: "admin", LoginPath: "/login",
		SeedEmail: "admin@example.com", SeedPassword: "secret-123", // not-a-secret: test fixture
	}
	bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
		Name: "login", Route: "/login",
		Body: []appspec.AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/auth/login", "next": "/admin"}}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp), "ui.AuthCard(", `Action: "/auth/login"`, `Name: "email"`, `Name: "password"`)
	assertContains(t, appgen.RenderAppSpecMain(bp), "battery/admin", "admin.New(", "admin.Config{", "applyAdminBatteryConfigurators(&adminCfg)", `LoginPath: "/login"`, `AdminRole: "admin"`)
	assertContains(t, appgen.RenderAppSpecApp(bp), "fwApp.WithSeed(func(ctx context.Context) error", "auth.HashPassword(", `CreateUser(ctx, "admin@example.com"`, `[]string{"admin", "user"}`)
}

func TestAdminMainAuditsEntityWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states bool
	}{{"plain", false}, {"states and seed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			bp := websitesAppSpec()
			bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
			bp.App.Admin = appspec.AppSpecAdmin{Enabled: true, Role: "admin", LoginPath: "/login"}
			if tc.states {
				bp.Entities[1].States = &framework.StatesConfig{
					Field: "status", Initial: []string{"draft"},
					Transitions: []framework.Transition{{Key: "publish", From: []string{"draft"}, To: "published"}},
				}
			}
			main := appgen.RenderAppSpecMain(bp)
			if n := strings.Count(main, "fwApp.WithAuditLog(framework.AuditConfig{})"); n != 1 {
				t.Fatalf("WithAuditLog count = %d, want 1:\n%s", n, main)
			}
			e, a, r := strings.Index(main, "entities.RegisterAll(fwApp)"), strings.Index(main, "fwApp.WithAuditLog("), strings.Index(main, "fwApp.RegisterBattery(admin.New(adminCfg))")
			if e < 0 || r < 0 || e > a || a > r {
				t.Fatalf("WithAuditLog ordering wrong:\n%s", main)
			}
			if strings.Count(main, `AuditTable: "audit_log"`) != 1 {
				t.Errorf("admin.Config must name AuditTable: audit_log once")
			}
		})
	}
}

func TestAppSpec_AdminSeedAfterMigrate(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{
		Enabled: true, Role: "admin", LoginPath: "/login",
		SeedEmail: "admin@example.com", SeedPassword: "secret-123", // not-a-secret: test fixture
	}
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, "fwApp.WithSeed(func(ctx context.Context) error")
	assertNotContains(t, app, "FindByEmail(context.Background()")
}

func TestAppSpec_AdminAndRBACAdditiveSeam(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{Enabled: true, Role: "admin", LoginPath: "/login"}
	bp.Entities[0].Exposure = &entity.ExposureDeclaration{Access: &entity.AccessDeclaration{Read: "items:read"}}
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, "var (", "\tauthMgr *auth.AuthManager", "\trolePolicy *access.RolePolicy", "authMgr = auth.New(authCfg)", "rolePolicy = access.NewRolePolicy()", "access.Middleware(rolePolicy,")
	assertNotContains(t, app, "authMgr := auth.New", "rbac := access.NewRolePolicy")
	seam := fileByName(mustRenderAppSpecFiles(t, bp), "admin_register.go")
	if seam == "" {
		t.Fatal("admin_register.go not emitted when admin.Enabled")
	}
	assertContains(t, seam, "var adminBatteryConfigurators []func(*admin.Config)", "func applyAdminBatteryConfigurators(cfg *admin.Config)", "// admin_rbac.go (your file, additive)")
}

func TestAppSpec_SeedOrderedAndDecimalCoerced(t *testing.T) {
	stubs := appgen.RenderAppSpecStubs(websitesAppSpec())
	assertContains(t, stubs, "[]seedEntity{")
	ci, ii := strings.Index(stubs, `Entity: "categories"`), strings.Index(stubs, `Entity: "items"`)
	if ci < 0 || ii < 0 || ci > ii {
		t.Errorf("seed order not preserved (categories=%d items=%d)", ci, ii)
	}
	assertContains(t, stubs, `"price": "9.99"`)
}

func TestAppSpec_DynamicScreenGetsSetParams(t *testing.T) {
	for _, tt := range []struct{ name, screen, route, heading, setParams string }{
		{"brace route", "article", "/articles/{slug}", "Article", "func (s *ArticleScreen) SetParams("},
		{"colon route", "post", "/posts/:slug", "Post", "func (s *PostScreen) SetParams("},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bp := websitesAppSpec()
			bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
				Name: tt.screen, Route: tt.route,
				Body: []appspec.AppSpecBlock{{Kind: "heading", Props: map[string]any{"level": int64(1), "text": tt.heading}}},
			})
			screens := appgen.RenderAppSpecScreens(bp)
			assertContains(t, screens, tt.setParams)
			assertContains(t, screens, `p["slug"]`)
		})
	}
}

func TestAppSpec_NestedRouteReadsRecordParam(t *testing.T) {
	bp := websitesAppSpec()
	bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
		Name: "item_detail", Route: "/categories/{category_id}/items/{id}",
		Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "items"}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp), `func (s *ItemDetailScreen) SetParams(p map[string]string) { s.id = p["id"] }`)
	bp2 := websitesAppSpec()
	bp2.Screens = append(bp2.Screens, appspec.AppSpecScreen{
		Name: "member_detail", Route: "/orgs/{org_slug}/members/{member_slug}",
		Body: []appspec.AppSpecBlock{{Kind: "heading", Props: map[string]any{"level": int64(1), "text": "Member"}}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp2), `p["member_slug"]`)
}

func pwaTestAppSpec(t *testing.T, appExtras string) appspec.AppSpec {
	t.Helper()
	return mustLoadSpecYAML(t, "app:\n  name: Demo\n  module: example.com/demo\n"+appExtras+"\nscreens:\n  - name: home\n    route: /\n    title: Home\n")
}

func pwaRenderedMain(t *testing.T, bp appspec.AppSpec) (string, []appgen.GeneratedFile) {
	t.Helper()
	files := mustRenderAppSpecFiles(t, bp)
	mainGo := fileByName(files, "main.go")
	if mainGo == "" {
		t.Fatal("no main.go in rendered files")
	}
	return mainGo, files
}

const pwaBlockYAML = `  pwa:
    enabled: true
    short_name: Dm
    description: Demo tracker
    theme_color: "#112233"
    background_color: "#ffffff"
    display: minimal-ui
`

func TestAppSpecDecodesPWA(t *testing.T) {
	bp := pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n")
	p := bp.App.PWA
	if !p.Enabled || p.ShortName != "Dm" || p.Description != "Demo tracker" || p.ThemeColor != "#112233" || p.BackgroundColor != "#ffffff" || p.Display != "minimal-ui" {
		t.Fatalf("unexpected pwa decode: %#v", p)
	}
	if !bp.App.LLMMD {
		t.Errorf("llm_md should decode true")
	}
}

func TestAppSpecPWAEmitsWithPWA(t *testing.T) {
	mainGo, files := pwaRenderedMain(t, pwaTestAppSpec(t, pwaBlockYAML))
	for _, want := range []string{
		"uihost.WithPWA(uihost.PWAConfig{", "uihost.PWADisplayMinimalUI",
		`"/icons/icon-192.png"`, `"/icons/icon-512.png"`, `"/icons/icon-maskable.png"`,
		"uihost.PWAIconPurposeMaskable",
	} {
		assertContains(t, mainGo, want)
	}
	assertNotContains(t, mainGo, "WithPublicLLMMD")
	for _, name := range []string{"static/icons/icon-192.png", "static/icons/icon-512.png", "static/icons/icon-maskable.png"} {
		body := fileByName(files, name)
		if body == "" || !strings.HasPrefix(body, "\x89PNG\r\n\x1a\n") {
			t.Errorf("missing or non-PNG scaffolded icon %s", name)
		}
	}
}

func TestAppSpecPWACustomPrefixesDenied(t *testing.T) {
	mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, "  api_prefix: v1\n"+pwaBlockYAML+"  auth:\n    enabled: true\n    base_path: /account\n"))
	assertContains(t, mainGo, `DenyPaths: []string{"/v1", "/account"}`)
	plainMain, _ := pwaRenderedMain(t, pwaTestAppSpec(t, pwaBlockYAML))
	assertNotContains(t, plainMain, "DenyPaths")
}

func TestAppSpecLLMMDEmitsOption(t *testing.T) {
	mainGo, files := pwaRenderedMain(t, pwaTestAppSpec(t, "  llm_md: true\n"))
	assertContains(t, mainGo, "uihost.WithPublicLLMMD()")
	assertNotContains(t, mainGo, "WithPWA")
	for _, f := range files {
		if strings.Contains(f.Name, "icons/") {
			t.Errorf("llm_md alone must not scaffold icons: %s", f.Name)
		}
	}
}

func TestAppSpecPWALLMMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, extras      string
		wantPWA, wantLLMM bool
	}{
		{"neither", "", false, false},
		{"pwa-only", pwaBlockYAML, true, false},
		{"both", pwaBlockYAML + "  llm_md: true\n", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, tc.extras))
			if got := strings.Contains(mainGo, "uihost.WithPWA("); got != tc.wantPWA {
				t.Errorf("WithPWA = %v, want %v", got, tc.wantPWA)
			}
			if got := strings.Contains(mainGo, "uihost.WithPublicLLMMD()"); got != tc.wantLLMM {
				t.Errorf("WithPublicLLMMD = %v, want %v", got, tc.wantLLMM)
			}
		})
	}
}

func TestPackReadsPWAAndLLMMD(t *testing.T) {
	bp := pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n")
	got, err := packReadApp(materializeAppSpec(t, bp))
	if err != nil {
		t.Fatalf("packReadApp: %v", err)
	}
	if got.PWA != bp.App.PWA || !got.LLMMD {
		t.Errorf("pack pwa/llm_md mismatch: got=%+v want=%+v", got, bp.App)
	}
}

func TestAppToMapSerializesPWAAndLLMMD(t *testing.T) {
	m := appToMap(pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n").App)
	pwa, ok := m["pwa"].(map[string]any)
	if !ok || pwa["display"] != "minimal-ui" || pwa["theme_color"] != "#112233" || m["llm_md"] != true {
		t.Fatalf("appToMap pwa/llm_md = %#v", m)
	}
	pm := appToMap(pwaTestAppSpec(t, "").App)
	if _, has := pm["pwa"]; has {
		t.Errorf("no pwa key expected when disabled")
	}
	if _, has := pm["llm_md"]; has {
		t.Errorf("no llm_md key expected when disabled")
	}
}

func TestAppSpecLocalePrefixesOption(t *testing.T) {
	mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, "  locale_prefixes: true\n"))
	assertContains(t, mainGo, "framework.WithLocalePrefixes(),")
	plain, _ := pwaRenderedMain(t, pwaTestAppSpec(t, ""))
	assertNotContains(t, plain, "WithLocalePrefixes")
}

func TestLocalesReadmeFollowsPrefixes(t *testing.T) {
	readme := func(extra string) string {
		_, files := pwaRenderedMain(t, pwaTestAppSpec(t, extra))
		body := fileByName(files, "locales/README.md")
		if body == "" {
			t.Fatal("no locales/README.md")
		}
		return body
	}
	got := readme("  locale_prefixes: true\n")
	assertContains(t, got, "`/es/` serves es.json")
	assertNotContains(t, got, "Accept-Language")
	plain := readme("")
	assertContains(t, plain, "Accept-Language picks the locale")
	assertNotContains(t, plain, "{{pick}}")
}

func collectPhraseEnglish(file *ast.File) map[string]string {
	english := map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if len(vs.Values) != 1 {
				continue
			}
			if call, ok := vs.Values[0].(*ast.CallExpr); ok && PackIsSel(call.Fun, "i18n", "Define") && len(call.Args) == 2 {
				english[vs.Names[0].Name], _ = AstStringLit(call.Args[1])
			}
		}
	}
	return english
}

func inlinePhrases(src string) string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return src
	}
	english := collectPhraseEnglish(file)
	type span struct {
		start, end int
		lit        string
	}
	var spans []span
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if en, ok := PackPhraseEnglish(call, english); ok {
				spans = append(spans, span{fset.Position(call.Pos()).Offset, fset.Position(call.End()).Offset, strconv.Quote(en)})
				return false
			}
		}
		return true
	})
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	for _, s := range spans {
		src = src[:s.start] + s.lit + src[s.end:]
	}
	return src
}

func TestPackInlinesScreenPhrases(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop"},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Route: "/", Title: "Welcome",
			Body: []appspec.AppSpecBlock{{Kind: "page_header", Props: map[string]any{"title": "Hello"}}},
		}},
	}
	file, err := parser.ParseFile(token.NewFileSet(), "screen_home.go", filesByName(mustRenderAppSpecFiles(t, bp))["screen_home.go"], 0)
	if err != nil {
		t.Fatal(err)
	}
	packResolvePhrases(file)
	var lits []string
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Text" {
			if id, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(id.Name, "homeScreenText") {
				t.Errorf("phrase read %s.Text left unresolved", id.Name)
			}
		}
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			lits = append(lits, lit.Value)
		}
		return true
	})
	joined := strings.Join(lits, " ")
	for _, want := range []string{`"Welcome"`, `"Hello"`} {
		if strings.Count(joined, want) < 2 {
			t.Errorf("%s not read back as a literal: %s", want, joined)
		}
	}
}

func TestChartSourceNeedsNoRegistry(t *testing.T) {
	crudOn := true
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Dash", Module: "example.com/dash"},
		Entities: []framework.EntityDeclaration{{
			Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
			Name: "tickets", Exposure: &framework.ExposureDeclaration{CRUD: &crudOn},
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "status", Type: "enum", Values: []string{"open", "closed"}}},
		}},
		Screens: []appspec.AppSpecScreen{{Name: "dashboard", Route: "/", Body: []appspec.AppSpecBlock{{
			Kind: "bar_chart", Props: map[string]any{"title": "By status", "source": map[string]any{"entity": "tickets", "group_by": "status"}},
		}}}},
	}
	files := mustRenderAppSpecFiles(t, bp)
	assertContains(t, allScreenContent(files), `appUI.GroupBars(ctx, "tickets", "status")`)
	if f := filesByName(files)["screen_tickets_crud.go"]; f != "" {
		t.Fatalf("screen-less sourced entity must not grow crud file:\n%s", f)
	}
	if f := filesByName(files)["resource.go"]; f != "" {
		t.Fatalf("resource.go should not exist:\n%s", f)
	}
}

func TestAppSpecScreenWithDescriptionKeepsDescriber(t *testing.T) {
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about", Title: "About", Description: "Who we are."}},
	}
	got := inlinePhrases(appgen.RenderAppSpecScreens(bp))
	assertContains(t, got, `func (s *AboutScreen) ScreenDescription(ctx context.Context) string { return "Who we are." }`)
	assertNotContains(t, got, `func (s *AboutScreen) ScreenSEO(`)
}
