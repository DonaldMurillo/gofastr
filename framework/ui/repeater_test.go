package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestRepeaterRendersItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:  "tags",
		Label: "Tags",
		Items: []render.HTML{
			render.Text("ITEM_A"),
			render.Text("ITEM_B"),
		},
	})
	for _, want := range []string{
		"fui-repeater",
		"Tags",
		"ITEM_A",
		"ITEM_B",
		"fui-repeater__item",
		"fui-repeater__add",
		"Add item",
		"Remove",
	} {
		mustContain(t, h, want)
	}
}

func TestRepeaterUsesTemplateWhenNoItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:     "links",
		MinItems: 2,
		Template: func(i int) render.HTML {
			return render.HTML(fmt.Sprintf("TPL_%d", i))
		},
	})
	mustContain(t, h, "TPL_0")
	mustContain(t, h, "TPL_1")
}

func TestRepeaterMinMaxAttrs(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:     "items",
		MinItems: 1,
		MaxItems: 5,
		Items:    []render.HTML{render.Text("x")},
	})
	// The floor and the ceiling speak through the controls themselves:
	// a row at the floor keeps a disabled remove, a full list a
	// disabled add. No min/max attr is carried for no one.
	mustContain(t, h, `data-hui-repeater-action="remove" disabled=""`)
}

func TestRepeaterRPCAttrs(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:    "items",
		ID:      "items",
		RPCPath: "/api/items/repeater",
		Items:   []render.HTML{render.Text("x")},
	})
	mustContain(t, h, `data-cui-rpc="/api/items/repeater?op=add"`)
	mustContain(t, h, `data-cui-rpc="/api/items/repeater?index=0&amp;op=remove`)
	mustContain(t, h, `data-cui-rpc-signal="items-items"`)
}

func TestRepeaterHidesRemoveOnMinItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:     "items",
		MinItems: 1,
		Template: func(i int) render.HTML { return render.Text("t") },
	})
	// A row at the floor keeps its remove control, disabled: the row
	// is real and the control says it cannot go.
	if !strings.Contains(string(h), `data-hui-repeater-action="remove" disabled=""`) {
		t.Fatalf("expected disabled remove at the floor:\n%s", h)
	}
}

func TestRepeaterRPCPathWithExistingQuery(t *testing.T) {
	t.Parallel()
	// If RPCPath already carries a query string, the action param must
	// be appended with `&`, not `?` (which produces an invalid URL).
	h := Repeater(RepeaterConfig{
		Name:    "items",
		RPCPath: "/api/items?tenant=42",
		Items:   []render.HTML{render.Text("x")},
	})
	s := string(h)
	if strings.Contains(s, `/api/items?tenant=42?action=add`) {
		t.Fatalf("double-? in RPC URL:\n%s", s)
	}
	// Strings are HTML-escaped so & becomes &amp;
	mustContain(t, h, `data-cui-rpc="/api/items?op=add&amp;tenant=42"`)
	mustContain(t, h, `data-cui-rpc="/api/items?index=0&amp;op=remove&amp;tenant=42`)
}

func TestRepeaterItemsAriaLive(t *testing.T) {
	t.Parallel()
	// Add/remove must be announced to SR users: the status node is
	// the live region the module says the operation's outcome through.
	h := Repeater(RepeaterConfig{
		Name:  "items",
		Items: []render.HTML{render.Text("x")},
	})
	mustContain(t, h, `data-hui-repeater-status="" role="status"`)
}

func TestRepeaterCustomLabels(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name:        "items",
		AddLabel:    "Add row",
		RemoveLabel: "Delete",
		Items:       []render.HTML{render.Text("x")},
	})
	mustContain(t, h, "Add row")
	mustContain(t, h, "Delete")
}

func TestRepeaterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "Repeater root")
}

func TestRepeaterClassAndRowAlignment(t *testing.T) {
	t.Parallel()
	h := string(Repeater(RepeaterConfig{Name: "items", Class: "custom-rep"}))
	if !strings.Contains(h, "fui-repeater custom-rep") {
		t.Errorf("Repeater Class did not land on root:\n%s", h)
	}
	css := repeaterCSS(style.Theme{})
	if !strings.Contains(css, "align-items: flex-end;") {
		t.Errorf("Repeater item should align Remove button with the field control (flex-end):\n%s", css)
	}
	if !strings.Contains(css, "min-inline-size: 0;") {
		t.Errorf("Repeater item-fields should set min-inline-size: 0:\n%s", css)
	}
}
