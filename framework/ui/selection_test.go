package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// The bar and the body are slots: the caller's markup sits in two
// unmarked wrappers, the bar first.
func TestSelectionWrapsBarAndBody(t *testing.T) {
	t.Parallel()
	out := string(Selection(SelectionConfig{ID: "s",
		Bar:  render.HTML(`<form id="bulk"></form>`),
		Body: render.HTML(`<table id="rows"></table>`),
	}))
	for _, want := range []string{
		`<div class="fui-selection" id="s" data-cui-comp="ui-selection">`,
		`<div class="fui-selection__bar"><form id="bulk"></form></div>`,
		`<div class="fui-selection__body"><table id="rows"></table></div>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("selection missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "__bar") > strings.Index(out, "__body") {
		t.Errorf("the bar is not before the body:\n%s", out)
	}
}

func TestSelectionRefusals(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]SelectionConfig{
		"no bar":  {Body: render.Text("x")},
		"no body": {Bar: render.Text("x")},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected a panic")
				}
			}()
			Selection(cfg)
		})
	}
}

// The hide rule sits behind @supports, so a browser without :has()
// shows the bar always instead of never.
func TestSelectionHidesOnlyWhereHasWorks(t *testing.T) {
	t.Parallel()
	css := selectionStyle.Entry().CSSFor(style.DefaultTheme())
	at := strings.Index(css, "@supports selector(:has(*))")
	hide := strings.Index(css, "display: none")
	if at < 0 || hide < at {
		t.Errorf("the bar's hide rule is not inside @supports selector(:has(*)):\n%s", css)
	}
}

// A floating selection draws the rows first and the bar after them, so
// the bar's count (a CSS counter of the checked rows) has seen every
// row; the bar carries the count's word and, with Form, a reset button
// that clears the rows joined to that form.
func TestSelectionFloating(t *testing.T) {
	t.Parallel()
	out := string(Selection(SelectionConfig{ID: "s", Floating: true, Form: "bulk",
		Bar:  render.HTML(`<form id="bulk"></form>`),
		Body: render.HTML(`<table id="rows"></table>`),
	}))
	if strings.Index(out, "__body") > strings.Index(out, "__bar") {
		t.Errorf("a floating bar is not after the body:\n%s", out)
	}
	for _, want := range []string{
		`fui-selection--floating`,
		`<span class="fui-selection__count" data-cui-internal=""><span data-hui-selection-count="">0</span> selected</span>`,
		`data-hui-selection=""`,
		`<button aria-label="Clear selection" class="fui-selection__clear" data-cui-internal="" form="bulk" type="reset">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("floating selection missing %q:\n%s", want, out)
		}
	}
	plain := string(Selection(SelectionConfig{Floating: true,
		Bar: render.HTML(`<p>bar</p>`), Body: render.HTML(`<p>body</p>`)}))
	if strings.Contains(plain, `type="reset"`) {
		t.Errorf("a clear button drew with no Form:\n%s", plain)
	}
}

// The select-all box in a table header is not a row: it does not keep
// the bar up.
func TestSelectionIgnoresSelectAll(t *testing.T) {
	t.Parallel()
	css := selectionStyle.Entry().CSSFor(style.DefaultTheme())
	if !strings.Contains(css, `:not([data-hui-table-select-all]):not(.fui-selection__body form input):checked`) {
		t.Errorf("the hide rule counts the select-all box:\n%s", css)
	}
}

func TestSelectionControlHelpersBindFormAndName(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	sel := SelectionConfig{Ctx: ctx, Form: "bulk-pay", Name: "paid", Floating: true}

	col := sel.SelectAll("Select all unpaid")
	if col.Header != "Select all unpaid" || col.SelectAll != "paid" || !col.Fit || col.Phone != PhoneLead {
		t.Errorf("unexpected SelectAll column: %+v", col)
	}

	visible := string(sel.Checkbox("1048", "Invoice #1048"))
	for _, want := range []string{`id="bulk-pay-paid-1048"`, `name="paid"`, `value="1048"`, `form="bulk-pay"`, "Invoice #1048"} {
		if !strings.Contains(visible, want) {
			t.Errorf("Checkbox missing %q:\n%s", want, visible)
		}
	}
	if strings.Contains(visible, "fui-visually-hidden") {
		t.Errorf("Checkbox should keep its label visible:\n%s", visible)
	}

	row := string(sel.RowCheckbox("1046", "Select invoice #1046"))
	for _, want := range []string{`id="bulk-pay-paid-1046"`, `name="paid"`, `value="1046"`, `form="bulk-pay"`, "fui-visually-hidden"} {
		if !strings.Contains(row, want) {
			t.Errorf("RowCheckbox missing %q:\n%s", want, row)
		}
	}

	first := string(sel.RowCheckbox("a/b", "First"))
	second := string(sel.RowCheckbox("a b", "Second"))
	if !strings.Contains(first, `id="bulk-pay-paid-a-b"`) || !strings.Contains(second, `id="bulk-pay-paid-a-b-2"`) {
		t.Errorf("colliding slugs should get unique scoped IDs:\nfirst=%s\nsecond=%s", first, second)
	}
}

func TestSelectionControlHelpersRefuseIncompleteConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]func(){
		"selectAll no name": func() { SelectionConfig{Form: "f"}.SelectAll("All") },
		"checkbox no form":  func() { SelectionConfig{Name: "ids"}.Checkbox("1", "One") },
		"checkbox no name":  func() { SelectionConfig{Form: "f"}.Checkbox("1", "One") },
		"checkbox no value": func() { SelectionConfig{Form: "f", Name: "ids"}.Checkbox("", "One") },
		"checkbox no label": func() { SelectionConfig{Form: "f", Name: "ids"}.Checkbox("1", "") },
		"row no form":       func() { SelectionConfig{Name: "ids"}.RowCheckbox("1", "One") },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			fn()
		})
	}
}

func TestSelectionCustomBarAndSignal(t *testing.T) {
	t.Parallel()
	custom := string(Selection(SelectionConfig{
		ID: "s", Floating: true, CustomBar: true, Form: "bulk", SignalName: "picked", Copy: "/export.csv",
		Bar:  render.HTML(`<form id="bulk"><button type="reset">Clear</button></form>`),
		Body: render.HTML(`<p>rows</p>`),
	}))
	for _, want := range []string{`fui-selection--floating`, `fui-selection--custom-bar`, `data-hui-selection=""`, `data-hui-selection-signal="picked"`} {
		if !strings.Contains(custom, want) {
			t.Errorf("custom floating selection missing %q:\n%s", want, custom)
		}
	}
	for _, unwanted := range []string{`fui-selection__count`, `fui-selection__clear`, `data-hui-selection-copy`} {
		if strings.Contains(custom, unwanted) {
			t.Errorf("CustomBar should omit built-in %q:\n%s", unwanted, custom)
		}
	}

	above := string(Selection(SelectionConfig{
		SignalName: "picked",
		Bar:        render.HTML(`<p>bar</p>`),
		Body:       render.HTML(`<p>body</p>`),
	}))
	for _, want := range []string{`data-hui-selection=""`, `data-hui-selection-signal="picked"`} {
		if !strings.Contains(above, want) {
			t.Errorf("non-floating selection with SignalName missing %q:\n%s", want, above)
		}
	}

	for _, bad := range []string{"__proto__", "constructor", "prototype"} {
		t.Run("reserved-"+bad, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("expected panic for reserved signal %q", bad)
				}
			}()
			Selection(SelectionConfig{SignalName: bad, Bar: render.Text("b"), Body: render.Text("r")})
		})
	}
}

func TestSelectionItemBindsCustomContent(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	sel := SelectionConfig{Ctx: ctx, Form: "avatar-invite", Name: "member"}
	got := string(sel.Item("ada", "Select Ada Lovelace", Avatar(AvatarConfig{Name: "Ada Lovelace"})))
	for _, want := range []string{
		`class="fui-selection__item"`,
		`class="fui-selection__item-input"`,
		`type="checkbox"`,
		`name="member"`,
		`value="ada"`,
		`form="avatar-invite"`,
		`id="avatar-invite-member-item-ada"`,
		`aria-label="Select Ada Lovelace"`,
		`class="fui-selection__item-content"`,
		`AL`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sel.Item missing %q:\n%s", want, got)
		}
	}
}

func TestSelectionIDsWithoutScope(t *testing.T) {
	t.Parallel()
	sel := SelectionConfig{Form: "bulk", Name: "rows"}
	other := SelectionConfig{Form: "bulk", Name: "groups"}
	team := SelectionConfig{Form: "bulk", Name: "rows-team"}
	itemName := SelectionConfig{Form: "bulk", Name: "rows-item"}
	items := []render.HTML{
		sel.Checkbox("Sales/A", "First"),
		sel.RowCheckbox("sales-a", "Second"),
		sel.Item("sales a", "Third", render.Text("Tile")),
		sel.Checkbox("42", "Fourth"),
		sel.RowCheckbox("42", "Fourth row"),
		sel.Item("42", "Fifth", render.Text("Tile")),
		sel.Checkbox("item-42", "Item-42 checkbox"),
		itemName.Checkbox("42", "Rows-item checkbox"),
		sel.RowCheckbox("team-a", "Rows team-a"),
		team.RowCheckbox("a", "Rows-team a"),
		other.RowCheckbox("42", "Sixth"),
	}
	seen := map[string]bool{}
	for _, item := range items {
		_, tail, _ := strings.Cut(string(item), ` id="`)
		id, _, ok := strings.Cut(tail, `"`)
		if !ok || id == "" || seen[id] {
			t.Errorf("missing or duplicate id %q: %s", id, item)
		}
		seen[id] = true
	}
}
