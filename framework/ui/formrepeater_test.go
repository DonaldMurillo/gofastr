package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestFormRepeaterRequiresName(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	FormRepeater(FormRepeaterConfig{})
	t.Fatal("expected panic without Name")
}

func TestFormRepeaterRendersEmpty(t *testing.T) {
	t.Parallel()
	h := string(FormRepeater(FormRepeaterConfig{
		Name: "items",
	}))
	for _, want := range []string{
		`data-cui-comp="ui-form-repeater"`,
		"fui-form-repeater",
		">Add item<",
		`name="items_add"`,
		`value="1"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

func TestFormRepeaterRendersItems(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "items[0].name", ID: "i0"})
	h := string(FormRepeater(FormRepeaterConfig{
		Name:  "items",
		Items: [][]render.HTML{{in}},
	}))
	for _, want := range []string{
		"fui-form-repeater__item",
		`data-hui-repeater-index="0"`,
		`aria-label="Remove item 1"`,
		`name="items_remove"`,
		`value="0"`,
		">Add item<",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

func TestFormRepeaterMinItemsDisablesRemove(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	h := string(FormRepeater(FormRepeaterConfig{
		Name:     "items",
		Items:    [][]render.HTML{{in}},
		MinItems: 1,
	}))
	if !strings.Contains(h, `disabled`) {
		t.Errorf("Remove should be disabled when len(Items) <= MinItems, got: %s", h)
	}
}

// D-2: MinItems must not exceed MaxItems: creates impossible state
// where both add and remove are permanently disabled.
func TestFormRepeaterPanicOnMinExceedsMax(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("FormRepeater with MinItems > MaxItems should panic")
		}
	}()
	FormRepeater(FormRepeaterConfig{
		Name:     "items",
		Items:    [][]render.HTML{{render.Text("x")}},
		MinItems: 5,
		MaxItems: 3,
	})
}

func TestFormRepeaterMaxItemsDisablesAdd(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	h := string(FormRepeater(FormRepeaterConfig{
		Name:     "items",
		Items:    [][]render.HTML{{in}},
		MaxItems: 1,
	}))
	if !strings.Contains(h, `disabled`) {
		t.Errorf("Add should be disabled when len(Items) >= MaxItems, got: %s", h)
	}
}

func TestFormRepeaterCustomLabels(t *testing.T) {
	t.Parallel()
	h := string(FormRepeater(FormRepeaterConfig{
		Name:        "links",
		AddLabel:    "Add link",
		RemoveLabel: "Delete",
		Items:       [][]render.HTML{{render.Text("x")}},
	}))
	if !strings.Contains(h, ">Add link<") {
		t.Errorf("expected custom AddLabel, got: %s", h)
	}
	if !strings.Contains(h, ">Delete<") {
		t.Errorf("expected custom RemoveLabel, got: %s", h)
	}
}

func TestFormRepeaterMultipleItems(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	h := string(FormRepeater(FormRepeaterConfig{
		Name:  "items",
		Items: [][]render.HTML{{in1}, {in2}},
	}))
	if !strings.Contains(h, `data-hui-repeater-index="0"`) {
		t.Errorf("missing index 0, got: %s", h)
	}
	if !strings.Contains(h, `data-hui-repeater-index="1"`) {
		t.Errorf("missing index 1, got: %s", h)
	}
	// Two items, no MinItems, so Remove should not be disabled.
	if strings.Contains(h, `disabled`) {
		t.Errorf("Remove should NOT be disabled when > MinItems, got: %s", h)
	}
}

func TestFormRepeaterCustomClass(t *testing.T) {
	t.Parallel()
	h := string(FormRepeater(FormRepeaterConfig{
		Name:  "items",
		Class: "extra",
	}))
	if !strings.Contains(h, "fui-form-repeater extra") {
		t.Errorf("expected custom class, got: %s", h)
	}
}

func TestFormRepeaterHasAriaLive(t *testing.T) {
	t.Parallel()
	h := string(FormRepeater(FormRepeaterConfig{
		Name: "items",
	}))
	if !strings.Contains(h, `data-hui-repeater-status="" role="status"`) {
		t.Errorf("the live region the module announces through is missing, got:\n%s", h)
	}
}

func TestFormRepeaterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FormRepeater(FormRepeaterConfig{
		Name:       "items",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "form repeater root")
}

func TestFormRepeaterIconsAndCustomPlacement(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "urls[0]", ID: "u0"})
	withIcons := string(FormRepeater(FormRepeaterConfig{
		Name:           "urls",
		AddLabel:       "Add URL",
		AddIcon:        "plus",
		RemoveIcon:     "trash-2",
		RemoveIconOnly: true,
		Items:          [][]render.HTML{{in}},
	}))
	for _, want := range []string{
		`aria-label="Add URL"`,
		`>Add URL<`,
		`fui-button--icon-only`,
		`aria-label="Remove item 1"`,
		`<svg`,
	} {
		if !strings.Contains(withIcons, want) {
			t.Errorf("icon FormRepeater missing %q:\n%s", want, withIcons)
		}
	}

	custom := string(FormRepeater(FormRepeaterConfig{
		Name:       "urls",
		HideAdd:    true,
		HideRemove: true,
		Header: RepeaterAddButton(RepeaterAddButtonConfig{
			Name:  "urls",
			Label: "Add endpoint",
			Icon:  "plus",
		}),
		Items: [][]render.HTML{{
			in,
			RepeaterRemoveButton(RepeaterRemoveButtonConfig{
				Name:     "urls",
				Index:    0,
				Label:    "Delete endpoint",
				Icon:     "trash-2",
				IconOnly: true,
			}),
		}},
	}))
	for _, want := range []string{
		`data-hui-repeater-action="add"`,
		`name="urls_add"`,
		`data-hui-repeater-action="remove"`,
		`name="urls_remove"`,
		`value="0"`,
		`aria-label="Delete endpoint"`,
	} {
		if !strings.Contains(custom, want) {
			t.Errorf("custom-placement FormRepeater missing %q:\n%s", want, custom)
		}
	}
	if strings.Contains(custom, "fui-form-repeater__item-actions") {
		t.Errorf("HideRemove should suppress default actions wrapper:\n%s", custom)
	}
}
