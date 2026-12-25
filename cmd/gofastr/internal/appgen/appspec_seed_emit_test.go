package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

func seedStubs(t *testing.T, fields []framework.FieldDeclaration, row map[string]any) string {
	t.Helper()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Seed", Module: "example.com/seed", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "items", Fields: fields}},
		Seed:     []appspec.AppSpecSeedEntity{{Entity: "items", Rows: []map[string]any{row}}},
	}
	return fileContent(mustRenderAppSpecFiles(t, bp), "stubs.go")
}

// A decimal column validates as a decimal string, so a YAML number seeds
// as one.
func TestDecimalSeedIsAString(t *testing.T) {
	t.Parallel()
	stubs := seedStubs(t, []framework.FieldDeclaration{{Name: "price", Type: "decimal"}}, map[string]any{"price": 12.5})
	if !strings.Contains(stubs, `"price": "12.5"`) {
		t.Errorf("the decimal seed value is not its decimal string:\n%s", stubs)
	}
}

// Row keys and object keys are emitted sorted, so a regenerate does not
// churn the diff.
func TestSeedLiteralKeysAreSorted(t *testing.T) {
	t.Parallel()
	keys := []string{"h", "c", "f", "a", "g", "b", "e", "d"}
	var fields []framework.FieldDeclaration
	row, obj := map[string]any{}, map[string]any{}
	for i, k := range keys {
		fields = append(fields, framework.FieldDeclaration{Name: k, Type: "int"})
		row[k] = i
		obj[k] = i
	}
	fields = append(fields, framework.FieldDeclaration{Name: "meta", Type: "json"})
	row["meta"] = obj
	stubs := seedStubs(t, fields, row)
	if !strings.Contains(stubs, `{"a": 3, "b": 5, "c": 1, "d": 7, "e": 6, "f": 2, "g": 4, "h": 0, "meta": map[string]any{"a": 3, "b": 5, "c": 1, "d": 7, "e": 6, "f": 2, "g": 4, "h": 0}}`) {
		t.Errorf("seed keys are not sorted:\n%s", stubs)
	}
}

// An earlier list of another entity drew the page's h1, so a later list's
// title drops to level 2.
func TestSecondListTitleIsLevelTwo(t *testing.T) {
	t.Parallel()
	entities := []framework.EntityDeclaration{
		{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		{Name: "gadgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
	}
	src := renderScreen(t, "screen_widgets_crud.go", entities, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "entity_list", Entity: "widgets", Text: "Widgets"},
		{Kind: "entity_list", Entity: "gadgets", Text: "Gadgets"},
	}})
	first, second := strings.Index(src, `appUI.List("widgets")`), strings.Index(src, `appUI.List("gadgets")`)
	if first < 0 || second < 0 {
		t.Fatalf("the lists are not on the screen:\n%s", src)
	}
	if !strings.Contains(src[first:second], ".Text(ctx), 1)") || !strings.Contains(src[second:], ".Text(ctx), 2)") {
		t.Errorf("the first list is not the h1 or the second not level 2:\n%s", src[first:])
	}
}
