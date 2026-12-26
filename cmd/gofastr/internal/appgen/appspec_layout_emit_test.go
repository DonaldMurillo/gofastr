package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

func renderScreen(t *testing.T, file string, entities []framework.EntityDeclaration, screens ...appspec.AppSpecScreen) string {
	t.Helper()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Lay", Module: "example.com/lay", APIPrefix: "api"}, Entities: entities, Screens: screens}
	return fileContent(mustRenderAppSpecFiles(t, bp), file)
}

var widgetsEntity = []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}, {Name: "kind", Type: "string"}}}}

func TestEmptyScreenDrawsItsTitleAsTheH1(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_blank.go", nil, appspec.AppSpecScreen{Name: "blank", Route: "/blank", Title: "Blank"})
	if !strings.Contains(src, "html.Heading(html.HeadingConfig{Level: 1}, ") {
		t.Errorf("an empty screen does not draw its title as the h1:\n%s", src)
	}
}

// A sourced stat card whose source cannot compute panics at boot, naming
// the screen and the block.
func TestStatSourceCheckPanicsAtBoot(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", widgetsEntity, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "stat_card", Props: map[string]any{"label": "Widgets", "source": map[string]any{"entity": "widgets", "agg": "count"}}},
	}})
	if !strings.Contains(src, "if err := appUI.CheckStat(") || !strings.Contains(src, `panic("screen \"home\" stat_card \"Widgets\": " + err.Error())`) {
		t.Errorf("the stat source is not checked at boot:\n%s", src)
	}
}

// A CRUD file mounts its screens in authored order, whatever order the
// synthesized screens are added in.
func TestCrudFileMountsInAuthoredOrder(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_widgets_crud.go", widgetsEntity,
		appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
		appspec.AppSpecScreen{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
	)
	list, detail := strings.Index(src, "func mountWidgetsScreen("), strings.Index(src, "func mountWidgetDetailScreen(")
	if list < 0 || detail < 0 || list > detail {
		t.Errorf("mount funcs out of authored order (list@%d, detail@%d)", list, detail)
	}
}

// A list title under an earlier h1 is a section of that page, level 2;
// with none before it, it is the page's h1.
func TestListTitleLevelFollowsTheH1Before(t *testing.T) {
	t.Parallel()
	list := appspec.AppSpecBlock{Kind: "entity_list", Entity: "widgets", Text: "All widgets"}
	under := renderScreen(t, "screen_widgets_crud.go", widgetsEntity, appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Widgets"}}, list,
	}})
	if !strings.Contains(under, ".Text(ctx), 2)") {
		t.Errorf("a list under a page header keeps level 1:\n%s", under)
	}
	alone := renderScreen(t, "screen_widgets_crud.go", widgetsEntity, appspec.AppSpecScreen{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{list}})
	if !strings.Contains(alone, ".Text(ctx), 1)") {
		t.Errorf("a list with no h1 before it is not the page's h1:\n%s", alone)
	}
}

// A stack's Align is set only when the block sets it, so the component's
// own default holds otherwise.
func TestStackAxisOnlyWhenSet(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", nil, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Home"}},
		{Kind: "stack", Children: []appspec.AppSpecBlock{{Kind: "divider"}}},
		{Kind: "stack", Props: map[string]any{"align": "center"}, Children: []appspec.AppSpecBlock{{Kind: "divider"}}},
	}})
	if !strings.Contains(src, "ui.Stack(ui.StackConfig{Gap: ui.GapMD}, ui.Divider(") {
		t.Errorf("an unset align was emitted:\n%s", src)
	}
	if !strings.Contains(src, "ui.Stack(ui.StackConfig{Gap: ui.GapMD, Align: ui.AlignCenter}, ") {
		t.Errorf("a set align was dropped:\n%s", src)
	}
}

// Only cards flow in a section's grid; mixed children keep their width
// in a left-aligned stack.
func TestSectionGridOnlyForCards(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_home.go", nil, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "page_header", Props: map[string]any{"title": "Home"}},
		{Kind: "section", Props: map[string]any{"heading": "Cards"}, Children: []appspec.AppSpecBlock{{Kind: "card"}, {Kind: "stat_card"}}},
		{Kind: "section", Props: map[string]any{"heading": "Mixed"}, Children: []appspec.AppSpecBlock{{Kind: "card"}, {Kind: "link_button", Props: map[string]any{"label": "Go", "href": "/go"}}}},
	}})
	if strings.Count(src, `ui.Grid(ui.GridConfig{Min: "16rem"}, ui.Card(`) != 1 || !strings.Contains(src, "ui.Stack(ui.StackConfig{Align: ui.AlignStart}, ui.Card(") {
		t.Errorf("section children are not laid out by kind:\n%s", src)
	}
}
