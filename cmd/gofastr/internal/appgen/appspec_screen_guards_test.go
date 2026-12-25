package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// A detail screen slides over its entity's list only when its base route
// is that list's route; one under another base is a page of its own.
func TestDrawerOnlyOverTheListItSitsUnder(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
			{Name: "archived_widget", Route: "/archive/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
		},
	}
	crud := fileContent(mustRenderAppSpecFiles(t, bp), "screen_widgets_crud.go")
	if !strings.Contains(crud, `record.Intercept = &app.Intercept{From: "/widgets", As: app.ScreenDrawer}`) {
		t.Fatalf("the list's own detail screen is not a drawer:\n%s", crud)
	}
	if strings.Count(crud, "record.Intercept") != 1 {
		t.Errorf("a detail screen under another base slides over the list:\n%s", crud)
	}
}

// The emitter also serves renders validation never saw: a screen whose
// type name would not be a Go identifier is left out, not emitted broken.
func TestScreenWithNoGoNameIsLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Odd", Module: "example.com/odd"},
		Screens: []appspec.AppSpecScreen{
			{Name: "home", Route: "/"},
			{Name: "9lives", Route: "/nine"},
		},
	}
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("a screen with no Go name broke the render: %v", err)
	}
	if got := fileContent(files, appspec.ScreenFileName("9lives")); got != "package main\n" {
		t.Errorf("the screen was emitted:\n%s", got)
	}
}

func TestCrudScreenWithNoGoNameIsLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Odd", Module: "example.com/odd", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "9lives", Route: "/nine", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
		},
	}
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("a CRUD screen with no Go name broke the render: %v", err)
	}
	if crud := fileContent(files, "screen_widgets_crud.go"); !strings.Contains(crud, "WidgetsScreen") || strings.Contains(crud, "9lives") {
		t.Errorf("the CRUD file does not keep only the screens with Go names:\n%s", crud)
	}
}

// A link's href is a string in the emitted code; naming html.Div there is
// not a call, so it does not pull in core-ui/html.
func TestHTMLImportIgnoresStringsThatNameIt(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Mention", Module: "example.com/mention"},
		Screens: []appspec.AppSpecScreen{{Name: "docs", Route: "/docs", Body: []appspec.AppSpecBlock{
			{Kind: "page_header", Props: map[string]any{"title": "Docs"}},
			{Kind: "link_button", Props: map[string]any{"label": "Guide", "href": "/guide/html.Div"}},
		}}},
	}
	screen := fileContent(mustRenderAppSpecFiles(t, bp), "screen_docs.go")
	if !strings.Contains(screen, `"/guide/html.Div"`) {
		t.Fatalf("premise: the href is not in the screen:\n%s", screen)
	}
	if strings.Contains(screen, `"github.com/DonaldMurillo/gofastr/core-ui/html"`) {
		t.Errorf("the screen imports core-ui/html for a string that names it")
	}
}
