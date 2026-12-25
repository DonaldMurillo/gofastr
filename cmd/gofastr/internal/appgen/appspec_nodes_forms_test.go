package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

// The composite-key screens' emitted wiring, checked without generating
// and building the app as TestCompositeKeyScreens does.
func TestCompositeScreensRenderTheirKeys(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	for _, f := range renderSpecYAML(t, clitest.CompositeScreensSpec) {
		if strings.HasSuffix(f.Name, ".go") && !strings.Contains(f.Name, "/") {
			src.WriteString(f.Content)
		}
	}
	for _, want := range compositeScreenWants("enrollments") {
		if !strings.Contains(src.String(), want) {
			t.Errorf("rendered app lacks %s", want)
		}
	}
}

func nodeScreenFiles(t *testing.T) []GeneratedFile {
	t.Helper()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Nodes", Module: "example.com/nodes"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{
			{Kind: "page_header", Props: map[string]any{"title": "Home"}},
			{Type: "section", Children: []appspec.AppSpecBlock{{Type: "p", Text: "Read the child copy"}}},
		}}},
	}
	return mustRenderAppSpecFiles(t, bp)
}

// A node tree renders through core-ui's noderender, never the kiln
// namespace, and its shared adapter ships once in screen_shared.go.
func TestNodeScreensUseCoreUIRenderer(t *testing.T) {
	t.Parallel()
	files := nodeScreenFiles(t)
	home := fileContent(files, "screen_home.go")
	if !strings.Contains(home, `noderender "github.com/DonaldMurillo/gofastr/core-ui/noderender"`) || strings.Contains(home, "kiln") {
		t.Errorf("the node screen does not import core-ui/noderender:\n%s", home)
	}
	if !strings.Contains(fileContent(files, "screen_shared.go"), "type nodeComponent struct{ node uinode.Node }") {
		t.Error("screen_shared.go with nodeComponent is missing for a node screen")
	}
}

// The words a node shows go through the screen's phrases, so the app's
// catalog translates them.
func TestNodeTextIsAPhrase(t *testing.T) {
	t.Parallel()
	home := fileContent(nodeScreenFiles(t), "screen_home.go")
	if strings.Contains(home, `"text": "Read the child copy"`) || !strings.Contains(home, `"Read the child copy")`) {
		t.Errorf("node text is a literal, not a phrase:\n%s", home)
	}
}

var formEntities = []framework.EntityDeclaration{
	{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
	{Name: "books", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "author_id", Type: "relation", To: "authors"}}},
}

// Only a form with a relation select needs a mount action to fill it.
func TestOnlyRelationFormsMountAnAction(t *testing.T) {
	t.Parallel()
	plain := renderScreen(t, "screen_write.go", formEntities, appspec.AppSpecScreen{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "authors"}}})
	if strings.Contains(plain, "data-action-mount") || strings.Contains(plain, ") Actions()") {
		t.Errorf("a form with no relation mounts an action:\n%s", plain)
	}
	rel := renderScreen(t, "screen_write.go", formEntities, appspec.AppSpecScreen{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "books"}}})
	if !strings.Contains(rel, `"data-action-mount": "entity_form_write_0"`) {
		t.Errorf("a relation form does not mount its action:\n%s", rel)
	}
}

// A login form's forgot_href becomes a link in the form, through ui.Link.
func TestLoginFormLinksForgotPassword(t *testing.T) {
	t.Parallel()
	src := renderScreen(t, "screen_signin.go", nil, appspec.AppSpecScreen{Name: "signin", Route: "/signin", Body: []appspec.AppSpecBlock{
		{Kind: "login_form", Props: map[string]any{"forgot_href": "/forgot"}},
	}})
	if !strings.Contains(src, `ui.Link(ui.LinkConfig{Href: "/forgot", Text: i18nui.AuthForgotPassword.Text(ctx)})`) {
		t.Errorf("the forgot-password link is missing:\n%s", src)
	}
}

// A generated detail screen offers delete and duplicate, and an edit form
// with a fields allowlist omits the rest.
func TestRecordScreensConfigureTheRecordPage(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Lay", Module: "example.com/lay", APIPrefix: "api"},
		Entities: widgetsEntity,
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/widgets", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets"}}},
			{Name: "widget_detail", Route: "/widgets/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
			{Name: "widget_edit", Route: "/widgets/{id}/edit", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "widgets", Mode: "edit", Fields: []string{"name"}}}},
		},
	}
	files := mustRenderAppSpecFiles(t, bp)
	if !strings.Contains(fileContent(files, "screen_widgets_crud.go"), `appUI.Record("widgets", s.id).Delete().Duplicate().RenderCtx(ctx)`) {
		t.Error("the detail screen does not turn on delete and duplicate")
	}
	if edit := fileContent(files, "screen_widget_edit.go"); !strings.Contains(edit, `.Omit("kind")`) {
		t.Errorf("the edit form does not omit the fields outside its allowlist:\n%s", edit)
	}
}
