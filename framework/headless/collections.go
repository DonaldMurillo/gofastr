package headless

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TagInput parts.
const (
	PartTagInputList  Part = "tag-input-list"
	PartTagInputTag   Part = "tag-input-tag"
	PartTagInputZone  Part = "tag-input-zone"
	PartTagInputField Part = "tag-input-field"
	PartTagInputAdd   Part = "tag-input-add"
)

// TagInputProps configures a free-form tag field.
type TagInputProps struct {
	// Name is the form-field name every value submits under. Required.
	Name string
	// Label is the visible label. Required.
	Label string
	// Values are the committed tags, each a chip holding its hidden input.
	Values      []string
	Placeholder string
	// MaxLength caps one tag's length in characters, rendered values included. Zero is no cap.
	MaxLength int
	// Help is the rule the values obey.
	Help string
	// Disabled disables the remove controls, the draft input and the add control.
	Disabled bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	// Ctx scopes the draft field's id derived from Name when ID is empty.
	Ctx context.Context
}

// TagInput renders the chips, the draft input and the add control.
func TagInput(p TagInputProps, s Classes) render.HTML {
	requireNonEmpty("TagInput", "Name", p.Name, "a control with no name submits nothing")
	requireNonEmpty("TagInput", "Label", p.Label, "the field and its add control are named from it")
	checkNonNegative("TagInput", "MaxLength", p.MaxLength, "a cap below zero caps nothing")
	var fieldID string
	if p.ID != "" {
		render.ReserveID(p.Ctx, p.ID, "-field", "-field-hint")
		fieldID = p.ID + "-field"
	} else {
		fieldID = render.UniqueID(p.Ctx, p.Name, "-hint")
	}
	hintID := ""
	if p.Help != "" {
		hintID = fieldID + "-hint"
	}
	w, b := p.Strings.Resolve(), p.Parts.Box(s)

	chips := make([]render.HTML, 0, len(p.Values))
	for _, v := range p.Values {
		v = scrubControlBytes(v)
		if p.MaxLength > 0 {
			if r := []rune(v); len(r) > p.MaxLength {
				v = string(r[:p.MaxLength])
			}
		}
		rmLabel := w.fill(w.RemoveLabelled, "label", v)
		removeBtn := Flag(html.Attrs{"type": "button", "aria-label": rmLabel}, "disabled", p.Disabled)
		chips = append(chips, b.El("li", PartTagInputTag, html.Attrs{"data-hui-tag-input-remove": "", "aria-label": rmLabel},
			render.Text(v),
			b.El("button", PartDismiss, removeBtn, render.Text("×")),
			b.El("input", PartControl, html.Attrs{"type": "hidden", "name": p.Name, "value": v}),
		))
	}
	field := Flag(putKV(html.Attrs{
		"type": "text", "id": fieldID, "data-hui-tag-input-field": "", "aria-label": p.Label, "autocomplete": "off",
	}, "placeholder", p.Placeholder, "aria-describedby", hintID), "disabled", p.Disabled)
	if p.MaxLength > 0 {
		field["maxlength"] = strconv.Itoa(p.MaxLength)
	}
	add := Flag(html.Attrs{"type": "button", "aria-label": w.fill(w.TagInputAdd, "label", p.Label), "data-hui-tag-input-add": ""}, "disabled", p.Disabled)
	zone := b.El("div", PartTagInputZone, Internal(nil),
		b.El("ul", PartTagInputList, html.Attrs{"role": "list", "data-hui-tag-input-list": ""}, chips...),
		b.El("input", PartTagInputField, field),
		b.El("button", PartTagInputAdd, add, render.Text("+")),
	)
	status := b.El("span", PartStatus, Internal(html.Attrs{
		"role": "status", "data-hui-tag-input-status": "",
		"data-hui-tag-input-added": w.TagInputAdded, "data-hui-tag-input-removed": w.TagInputRemoved,
	}))
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label"),
		"role", "group", "aria-label", p.Label, "data-hui-tag-input", p.Name, "data-hui-tag-input-remove-label", w.RemoveLabelled)
	if p.MaxLength > 0 {
		own["data-hui-tag-input-maxlength"] = strconv.Itoa(p.MaxLength)
	}
	return b.El("div", PartRoot, own, fieldLabelEl(b, fieldID, p.Label), fieldHintEl(b, hintID, p.Help), zone, status)
}

// Repeater parts.
const (
	PartRepeaterItems  Part = "repeater-items"
	PartRepeaterItem   Part = "repeater-item"
	PartRepeaterFields Part = "repeater-fields"
	PartRepeaterAdd    Part = "repeater-add"
)

// RepeaterItem is one repeated row of caller fields.
type RepeaterItem struct {
	Fields []render.HTML
}

// RepeaterProps configures a repeated field group.
type RepeaterProps struct {
	// Name is the group's name and the default controls' names. Required.
	Name string
	// Label names the group and the items list. Optional.
	Label string
	Items []RepeaterItem
	// MinItems disables removal at the floor; MaxItems disables addition at the ceiling (zero is unlimited).
	MinItems int
	MaxItems int
	// AddLabel and RemoveLabel override the controls' visible text.
	AddLabel    string
	RemoveLabel string
	// AddContent and RemoveContent replace the built-in buttons' inner
	// HTML (for icons or icon-only controls) while keeping accessible
	// names and submit/island behavior.
	AddContent    render.HTML
	RemoveContent render.HTML
	// Header is optional markup rendered inside the repeater above the
	// items list (for example, a group heading with a custom-placed Add
	// button when HideAdd is true).
	Header render.HTML
	// HideAdd and HideRemove suppress the built-in Add or per-row Remove
	// buttons so callers can place RepeaterAdd / RepeaterRemove controls
	// anywhere inside the repeater while keeping focus-restore and
	// Enter-key behavior.
	HideAdd    bool
	HideRemove bool
	// AddName (default Name_add), AddValue (default 1) and RemoveName (default Name_remove, value the 0-based row index) name the submit controls.
	AddName    string
	AddValue   string
	RemoveName string
	// Action is the same-origin endpoint add and remove go to in place; it requires Island.
	Action string
	// Island is where an add or remove result lands.
	Island Island
	// Status is the server's sentence in the live region.
	Status string

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// Repeater renders the rows with their named add and remove submit controls.
func Repeater(p RepeaterProps, s Classes) render.HTML {
	requireNonEmpty("Repeater", "Name", p.Name, "the group's identity and its controls' names derive from it")
	p.AddName = orDefault(p.AddName, p.Name+"_add")
	p.RemoveName = orDefault(p.RemoveName, p.Name+"_remove")
	p.AddValue = orDefault(p.AddValue, "1")
	checkNonNegative("Repeater", "MinItems", p.MinItems, "a floor below zero is no floor")
	checkNonNegative("Repeater", "MaxItems", p.MaxItems, "a ceiling below zero is no ceiling")
	if p.MaxItems > 0 {
		checkIntRange("Repeater", "MinItems", "MaxItems", p.MinItems, p.MaxItems, "a range that admits no items is a configuration error")
		if len(p.Items) > p.MaxItems {
			panic("headless: Repeater carries " + strconv.Itoa(len(p.Items)) + " items above MaxItems " + strconv.Itoa(p.MaxItems) + " — the server's own props disagree")
		}
	}
	checkRepeaterAction("Repeater", p.Action, p.Island)

	w, b, id := p.Strings.Resolve(), p.Parts.Box(s), orDefault(p.ID, p.Name)
	ops := Island{Endpoint: p.Action, Signal: p.Island.Signal}
	rows, anyFields := repeaterRows(b, p, ops, w)

	var labelEl render.HTML
	if p.Label != "" {
		labelEl = b.El("span", PartLabel, Internal(nil), render.Text(p.Label))
	}
	itemsAttrs := internalIf(!anyFields, kv("id", id+"-items", "role", "list", "aria-label", p.Label))
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label"),
		"role", "group", "aria-label", orDefault(p.Label, p.Name), "data-hui-repeater", p.Name)
	return b.El("div", PartRoot, own,
		b.El("button", PartDefaultAction, Internal(html.Attrs{"type": "submit", "hidden": "", "tabindex": "-1", "data-hui-repeater-default": ""})),
		labelEl, p.Header,
		b.El("ul", PartRepeaterItems, itemsAttrs, rows...),
		repeaterAddButton(b, p, ops, w),
		b.El("span", PartStatus, Internal(html.Attrs{"role": "status", "data-hui-repeater-status": ""}), render.Text(p.Status)),
	)
}

func checkRepeaterAction(component, action string, island Island) {
	if action == "" && !island.zero() {
		panic("headless: " + component + " carries an Island with no Action — the Action is the endpoint the operations go to; without it the Island is a target with no request")
	}
	if action != "" {
		checkSameOrigin(component, "Action", action)
		requireIsland(component+" with Action", island)
	}
}

func repeaterOpQuery(op string, index int) string {
	if index >= 0 {
		return "?op=" + op + "&index=" + strconv.Itoa(index)
	}
	return "?op=" + op
}

func repeaterRows(b Box, p RepeaterProps, ops Island, w *Strings) ([]render.HTML, bool) {
	anyFields := false
	rows := make([]render.HTML, 0, len(p.Items))
	for i, item := range p.Items {
		anyFields = anyFields || len(item.Fields) > 0
		rows = append(rows, repeaterRow(b, p, ops, w, i, item))
	}
	return rows, anyFields
}

func repeaterRow(b Box, p RepeaterProps, ops Island, w *Strings, i int, item RepeaterItem) render.HTML {
	itemOwn := internalIf(len(item.Fields) == 0 && (p.HideRemove || p.RemoveContent == "" || ownedSlot(p.RemoveContent)), html.Attrs{
		"data-hui-repeater-item": "", "data-hui-repeater-index": strconv.Itoa(i),
	})
	rowKids := []render.HTML{b.El("div", PartRepeaterFields, nil, item.Fields...)}
	if !p.HideRemove {
		rowKids = append(rowKids, repeaterRemoveButton(b, p, ops, w, i))
	}
	return b.El("li", PartRepeaterItem, itemOwn, rowKids...)
}

func repeaterRemoveButton(b Box, p RepeaterProps, ops Island, w *Strings, i int) render.HTML {
	remove := Flag(html.Attrs{
		"type": "submit", "data-hui-repeater-action": "remove",
		"aria-label": w.fill(w.RepeaterRemove, "n", i+1),
	}, "disabled", len(p.Items) <= p.MinItems)
	if p.RemoveName != "" {
		remove["name"], remove["value"] = p.RemoveName, strconv.Itoa(i)
	}
	if p.Action != "" {
		mergeAttrsInto(remove, ops.attrs(repeaterOpQuery("remove", i), "POST"))
	}
	rmBody := p.RemoveContent
	actAttrs := Internal(nil)
	if rmBody == "" {
		rmBody = render.Text(orDefault(p.RemoveLabel, w.fill(w.RepeaterRemove, "n", i+1)))
	} else if !ownedSlot(rmBody) {
		actAttrs = nil
	}
	return b.El("div", PartActions, actAttrs, b.El("button", PartDismiss, remove, rmBody))
}

func repeaterAddButton(b Box, p RepeaterProps, ops Island, w *Strings) render.HTML {
	if p.HideAdd {
		return ""
	}
	add := Flag(html.Attrs{"type": "submit", "data-hui-repeater-action": "add"}, "disabled", p.MaxItems > 0 && len(p.Items) >= p.MaxItems)
	if p.AddName != "" {
		add["name"], add["value"] = p.AddName, orDefault(p.AddValue, "1")
	}
	if p.Action != "" {
		mergeAttrsInto(add, ops.attrs(repeaterOpQuery("add", -1), "POST"))
	}
	addBody, addAttrs := p.AddContent, Internal(add)
	if addBody == "" {
		addBody = render.Text(orDefault(p.AddLabel, w.RepeaterAdd))
	} else {
		add["aria-label"] = orDefault(p.AddLabel, w.RepeaterAdd)
		addAttrs = internalIf(ownedSlot(addBody), add)
	}
	return b.El("button", PartRepeaterAdd, addAttrs, addBody)
}

func mergeAttrsInto(dst, src html.Attrs) {
	for k, v := range src {
		dst[k] = v
	}
}

// RepeaterAddProps configures a custom-placed RepeaterAdd submit control
// inside a Repeater with HideAdd: true.
type RepeaterAddProps struct {
	// Name is the repeater's Name; the submit name defaults to Name_add. Required.
	Name string
	// ControlName overrides Name_add; Value overrides "1".
	ControlName string
	Value       string
	// AriaLabel sets aria-label on the button (recommended for icon-only controls).
	AriaLabel string
	// Disabled marks the button disabled (e.g. at MaxItems).
	Disabled bool
	// Action and Island match RepeaterProps for in-place island updates.
	Action string
	Island Island

	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

// RepeaterRemoveProps configures a custom-placed RepeaterRemove submit control
// inside a Repeater row when HideRemove: true.
type RepeaterRemoveProps struct {
	// Name is the repeater's Name; the submit name defaults to Name_remove. Required.
	Name string
	// Index is the 0-based row index submitted as the remove value.
	Index int
	// ControlName overrides Name_remove.
	ControlName string
	// AriaLabel overrides the default localized "Remove item N" aria-label.
	AriaLabel string
	// Disabled marks the button disabled (e.g. at MinItems).
	Disabled bool
	// Action and Island match RepeaterProps for in-place island updates.
	Action string
	Island Island

	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

// RepeaterAdd renders a submit control wired to headless-collections'
// add action so callers can place it anywhere inside a Repeater (e.g. in Header).
func RepeaterAdd(p RepeaterAddProps, s Classes, content ...render.HTML) render.HTML {
	return repeaterControl("add", p.Name, 0, p.ControlName, p.Value, p.AriaLabel, p.Disabled, p.Action, p.Island, p.ExtraAttrs, p.Parts, p.Strings, s, content...)
}

// RepeaterRemove renders a submit control wired to headless-collections'
// remove action for row Index so callers can place it anywhere inside a row.
func RepeaterRemove(p RepeaterRemoveProps, s Classes, content ...render.HTML) render.HTML {
	return repeaterControl("remove", p.Name, p.Index, p.ControlName, "", p.AriaLabel, p.Disabled, p.Action, p.Island, p.ExtraAttrs, p.Parts, p.Strings, s, content...)
}

func validateRepeaterControl(op, name string, index int, action string, island Island) {
	compName := "RepeaterAdd"
	if op == "remove" {
		compName = "RepeaterRemove"
		checkNonNegative("RepeaterRemove", "Index", index, "")
	}
	requireNonEmpty(compName, "Name", name, "")
	checkRepeaterAction(compName, action, island)
}

func repeaterControl(op, name string, index int, controlName, value, ariaLabel string, disabled bool, action string, island Island, extra html.Attrs, parts Parts, stringsCfg *Strings, s Classes, content ...render.HTML) render.HTML {
	validateRepeaterControl(op, name, index, action, island)
	w, b := stringsCfg.Resolve(), parts.Box(s)
	own := Flag(Merge(Safe(extra, "type", "name", "value", "disabled", "aria-label"),
		html.Attrs{"type": "submit", "data-hui-repeater-action": op}), "disabled", disabled)
	defaultText := w.RepeaterAdd
	if op == "add" {
		own["name"], own["value"] = orDefault(controlName, name+"_add"), orDefault(value, "1")
		attrsSet(own, "aria-label", ariaLabel)
	} else {
		defaultText = w.fill(w.RepeaterRemove, "n", index+1)
		own["name"], own["value"], own["aria-label"] = orDefault(controlName, name+"_remove"), strconv.Itoa(index), orDefault(ariaLabel, defaultText)
	}
	if action != "" {
		idx := -1
		if op == "remove" {
			idx = index
		}
		mergeAttrsInto(own, Island{Endpoint: action, Signal: island.Signal}.attrs(repeaterOpQuery(op, idx), "POST"))
	}
	if len(content) == 0 {
		content = []render.HTML{render.Text(orDefault(ariaLabel, defaultText))}
	}
	return b.El("button", PartRoot, own, content...)
}

func registerSpec_collections_1() {
	registerBuiltin(Spec{
		Name: "TagInput", Anatomy: []Part{PartRoot, PartLabel, PartTagInputZone, PartTagInputList, PartTagInputTag, PartDismiss, PartControl, PartTagInputField, PartTagInputAdd, PartStatus, PartHint},
		Hooks: []string{"data-hui-tag-input", "data-hui-tag-input-list", "data-hui-tag-input-field", "data-hui-tag-input-add", "data-hui-tag-input-remove", "data-hui-tag-input-status", "data-hui-tag-input-added", "data-hui-tag-input-removed", "data-hui-tag-input-remove-label", "data-hui-tag-input-maxlength"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return TagInput(TagInputProps{Name: "tags", Label: "Tags", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("values, visible and submittable", "every committed value is a chip with its own named remove control AND a hidden input — what a reader sees removed is what a submit stops carrying, on the first paint, with no module at all",
					TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go", "css"}}, s)),
				specCase("an empty list with a draft field", "an empty tag field still renders its list and its status wiring, so the module that binds the field arrives to a page shaped like the one it expects",
					TagInput(TagInputProps{Name: "topics", Label: "Topics", Placeholder: "Type a topic"}, s)),
				specCase("a capped, helped field", "the cap rides both the draft input and the rendered values — a server value longer than the cap cannot submit unchanged while a typed one is refused — and the rule rides the field's own description",
					TagInput(TagInputProps{Name: "labels", Label: "Labels", Values: []string{"prod"}, MaxLength: 8, Help: "One word each, eight characters at most."}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Repeater", Anatomy: []Part{PartRoot, PartDefaultAction, PartLabel, PartRepeaterItems, PartRepeaterItem, PartRepeaterFields, PartActions, PartDismiss, PartRepeaterAdd, PartStatus},
		Hooks: []string{"data-hui-repeater", "data-hui-repeater-default", "data-hui-repeater-item", "data-hui-repeater-action", "data-hui-repeater-index", "data-hui-repeater-status"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			fields := func() []render.HTML {
				return []render.HTML{Input(InputProps{Name: "links-label", AriaLabel: "Link label"}, s)}
			}
			return []Case{
				specCase("named submit controls, no script", "the add and remove controls are named submit buttons riding the surrounding form — the no-script page adds and removes rows through ordinary POSTs, and each remove names its row",
					Repeater(RepeaterProps{Name: "links", Label: "Links", Items: []RepeaterItem{{Fields: fields()}, {Fields: fields()}}, AddName: "links_add", RemoveName: "links_remove"}, s)),
				specCase("an island repeater", "the same buttons carry the framework's RPC contract beside their submit semantics — the href-shaped operation in the endpoint's query — so the region swaps in place and the module restores focus to the row or the add control",
					Repeater(RepeaterProps{Name: "guests", Label: "Guests", Items: []RepeaterItem{{Fields: fields()}}, Action: "/island/guests", Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, s)),
				specCase("at the floor", "a min of one disables the single row's remove control rather than hiding it — the row is real, and the control says it cannot go",
					Repeater(RepeaterProps{Name: "owners", Label: "Owners", Items: []RepeaterItem{{Fields: fields()}}, MinItems: 1, AddName: "owners_add", RemoveName: "owners_remove", Status: "One owner is required."}, s)),
				specCase("custom-placed controls (HideAdd / HideRemove)", "suppressing the built-in Add and Remove controls lets callers render RepeaterAdd in Header and RepeaterRemove anywhere inside a row while keeping the exact data-hui-repeater-action contract",
					Repeater(RepeaterProps{Name: "targets", MinItems: 1, MaxItems: 4, HideAdd: true, HideRemove: true,
						Header: RepeaterAdd(RepeaterAddProps{Name: "targets"}, s, render.Text("+ Add target")),
						Items:  []RepeaterItem{{Fields: append(fields(), RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 0, Disabled: true}, s, render.Text("×")))}}}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "RepeaterAdd", Anatomy: []Part{PartRoot}, Hooks: []string{"data-hui-repeater-action"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return RepeaterAdd(RepeaterAddProps{Name: "targets", Parts: parts}, s, render.Text("Add target"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("named submit button", "renders a standalone submit control wired to data-hui-repeater-action=\"add\" so callers can place it in a Repeater Header or toolbar",
					RepeaterAdd(RepeaterAddProps{Name: "targets"}, s, render.Text("+ Add target"))),
				specCase("island add button at ceiling", "wires the same POST ?op=add island endpoint and disables cleanly when MaxItems is reached",
					RepeaterAdd(RepeaterAddProps{Name: "targets", Disabled: true, Action: "/island/targets", Island: Island{Endpoint: "/island/targets", Signal: "targets-items"}}, s, render.Text("+ Add target"))),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "RepeaterRemove", Anatomy: []Part{PartRoot}, Hooks: []string{"data-hui-repeater-action"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 0, Parts: parts}, s, render.Text("Remove"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("row remove submit button", "carries the 0-based row index as its submit value and derives a 1-based accessible name so icon-only buttons stay clear to assistive technology",
					RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 1}, s, render.Text("×"))),
				specCase("island remove button at floor", "wires POST ?op=remove&index=0 and disables cleanly when MinItems is reached",
					RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 0, Disabled: true, Action: "/island/targets", Island: Island{Endpoint: "/island/targets", Signal: "targets-items"}}, s, render.Text("×"))),
			}
		},
	})
}
