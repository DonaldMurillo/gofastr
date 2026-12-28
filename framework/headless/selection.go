package headless

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// SelectionProps configures a body of selectable rows and the bar that acts on the checked ones.
type SelectionProps struct {
	Bar        render.HTML // required: acts on the selection, e.g. a bulk-action form
	Body       render.HTML // required: the selectable rows and their checkboxes
	Floating   bool        // the bar follows the rows and counts the checked ones
	CustomBar  bool        // with Floating, renders Bar alone without the built-in count, copy or clear controls
	Form       string      // with Floating, the bar ends with a reset button for this form
	Signal     string      // optional client signal name updated with the checked-row count
	Copy       render.HTML // with Floating and CopyURL, a control that copies the checked rows as CSV
	CopyURL    string      // same-origin route answering CSV for repeated _id parameters
	ID         string
	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings // nil means the English defaults
}

// Selection renders the rows and their bar.
func Selection(p SelectionProps, s Classes) render.HTML {
	ensureBehavior()
	ensureSelectionCopyBehavior()
	requireTrimmed("Selection", "Bar", string(p.Bar), "with nothing to act on the selection, render Body alone")
	requireTrimmed("Selection", "Body", string(p.Body), "the rows the bar acts on")
	if p.Signal != "" {
		checkSignalName(p.Signal)
	}
	b := p.Parts.Box(s)
	root := Flag(putKV(rootAttrs(p.ExtraAttrs, p.ID), "data-hui-selection-signal", p.Signal), "data-hui-selection", p.Floating || p.Signal != "")
	body := b.El("div", PartBody, nil, p.Body)
	if !p.Floating {
		return b.El("div", PartRoot, root, b.El("div", PartActions, nil, p.Bar), body)
	}
	if p.CustomBar {
		return b.El("div", PartRoot, root, body, b.El("div", PartActions, nil, p.Bar))
	}
	w := p.Strings.readOnly()
	before, after, _ := strings.Cut(w.SelectionCount, "{{n}}")
	bar := []render.HTML{
		b.El("span", PartStatus, Internal(nil), render.Text(before), render.Tag("span", map[string]string{"data-hui-selection-count": ""}, render.Text(w.Number(0))), render.Text(after)),
		p.Bar,
	}
	if strings.TrimSpace(string(p.Copy)) != "" && p.CopyURL != "" {
		bar = append(bar, b.El("span", PartSelectionCopy, internalKV(
			"data-hui-selection-copy", p.CopyURL, "data-hui-selection-copied", w.SelectionCopied, "data-hui-selection-copy-failed", w.SelectionCopyFailed,
		), p.Copy))
	}
	if p.Form != "" {
		bar = append(bar, b.El("button", PartControl, internalKV("type", "reset", "form", p.Form, "aria-label", w.SelectionClear),
			render.Tag("span", map[string]string{"aria-hidden": "true"}, render.Text("×"))))
	}
	return b.El("div", PartRoot, root, body, b.El("div", PartActions, nil, bar...))
}

// SelectionItemProps configures a selectable custom visual (an avatar, card,
// or media tile) backed by a real checkbox inside a label so clicking the
// content toggles selection with native keyboard, form, and reset support.
type SelectionItemProps struct {
	Name       string      // required: checkbox form field name
	Value      string      // required: submitted value when checked
	Label      string      // required: accessible name for the checkbox
	Content    render.HTML // required: clickable visual content (avatar, card, tile)
	Form       string      // form attribute associating the checkbox with a bar form
	ID         string      // optional input id
	Checked    bool
	Disabled   bool
	ExtraAttrs html.Attrs
	Parts      Parts
}

// SelectionItem renders a <label> wrapping a checkbox input and custom Content.
func SelectionItem(p SelectionItemProps, s Classes) render.HTML {
	requireNonEmpty("SelectionItem", "Name", p.Name, "")
	requireNonEmpty("SelectionItem", "Value", p.Value, "")
	requireNonEmpty("SelectionItem", "Label", p.Label, "")
	requireTrimmed("SelectionItem", "Content", string(p.Content), "")
	b := p.Parts.Box(s)
	inputAttrs := Flag(Flag(internalKV(
		"type", "checkbox", "name", p.Name, "value", p.Value, "id", p.ID, "form", p.Form, "aria-label", p.Label,
	), "checked", p.Checked), "disabled", p.Disabled)
	return b.El("label", PartRoot, Safe(p.ExtraAttrs), b.El("input", PartControl, inputAttrs), b.El("span", PartBody, nil, p.Content))
}

// PartSelectionCopy wraps a Selection's Copy control in its hooks.
const PartSelectionCopy Part = "selection-copy"

func registerSpec_selection_1() {
	registerBuiltin(Spec{
		Name:    "Selection",
		Anatomy: []Part{PartRoot, PartBody, PartActions, PartStatus, PartControl, PartSelectionCopy},
		Hooks:   []string{"data-hui-selection", "data-hui-selection-count", "data-hui-selection-signal", "data-hui-selection-copy", "data-hui-selection-copied", "data-hui-selection-copy-failed"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Selection(SelectionProps{Floating: true, Form: "bulk", Parts: parts, Bar: render.HTML(`<form id="bulk"></form>`), Body: render.HTML(`<p>rows</p>`)}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			bar, body := render.HTML(`<form id="bulk"></form>`), render.HTML(`<p>rows</p>`)
			return []Case{
				specCase("above", "the bar sits above the rows it acts on and shows only while one is checked, so a list nobody is selecting from carries no action form",
					Selection(SelectionProps{Bar: bar, Body: body}, s)),
				specCase("copy", "a floating bar can copy the checked rows as CSV: the wrapper around the control names the export route and the toasts' words, and the behaviour gathers the checked rows' ids when it is pressed, since only the page knows them",
					Selection(SelectionProps{Floating: true, Form: "bulk", Copy: render.Tag("button", kv("type", "button", "class", s[PartControl]), render.Text((*Strings)(nil).readOnly().SelectionCopy)), CopyURL: "/api/apps/_export.csv", Bar: bar, Body: body}, s)),
				specCase("floating", "a floating bar comes after the rows so it can stay in view at the bottom of the screen, says how many rows it acts on, and clears them by resetting their form, which needs no script",
					Selection(SelectionProps{Floating: true, Form: "bulk", Bar: bar, Body: body}, s)),
				specCase("custom-signal", "a custom floating bar with Signal keeps the floating pill and behaviour hooks while letting the caller own the bar chrome and bind other regions to the checked count",
					Selection(SelectionProps{Floating: true, CustomBar: true, Signal: "picked", Bar: bar, Body: body}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name:    "SelectionItem",
		Anatomy: []Part{PartRoot, PartControl, PartBody},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return SelectionItem(SelectionItemProps{Name: "members", Value: "ada", Label: "Select Ada", Form: "bulk", Content: render.HTML(`<span>AL</span>`), Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			return []Case{specCase("clickable visual",
				"a label wrapping a real checkbox and caller markup turns any visual (an avatar, card or tile) into a selectable item that works with CSS :has(), form submit, keyboard Space and reset without script",
				SelectionItem(SelectionItemProps{Name: "members", Value: "ada", Label: "Select Ada", Form: "bulk", Content: render.HTML(`<span>AL</span>`)}, k.Classes))}
		},
	})
}
