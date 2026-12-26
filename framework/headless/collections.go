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
	ensureCollectionsBehavior()
	if p.Name == "" {
		panic("headless: TagInput requires Name — a control with no name submits nothing")
	}
	if p.Label == "" {
		panic("headless: TagInput requires Label — the field and its add control are named from it")
	}
	if p.MaxLength < 0 {
		panic("headless: TagInput MaxLength " + strconv.Itoa(p.MaxLength) + " is negative — a cap below zero caps nothing")
	}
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
	w := p.Strings.readOnly()
	b := p.Parts.Box(s)

	chips := make([]render.HTML, 0, len(p.Values))
	for _, v := range p.Values {
		v = scrubControlBytes(v)
		if p.MaxLength > 0 {
			if r := []rune(v); len(r) > p.MaxLength {
				v = string(r[:p.MaxLength])
			}
		}
		removeBtn := html.Attrs{
			"type":       "button",
			"aria-label": w.fill(w.RemoveLabelled, "label", v),
		}
		Flag(removeBtn, "disabled", p.Disabled)
		chips = append(chips, b.El("li", PartTagInputTag, html.Attrs{
			"data-hui-tag-input-remove": "",
			"aria-label":                w.fill(w.RemoveLabelled, "label", v),
		},
			render.Text(v),
			b.El("button", PartDismiss, removeBtn, render.Text("×")),
			b.El("input", PartControl, html.Attrs{
				"type":  "hidden",
				"name":  p.Name,
				"value": v,
			}),
		))
	}

	field := html.Attrs{
		"type":                     "text",
		"id":                       fieldID,
		"data-hui-tag-input-field": "",
		"aria-label":               p.Label,
		"autocomplete":             "off",
	}
	attrsSet(field, "placeholder", p.Placeholder)
	attrsSet(field, "aria-describedby", hintID)
	Flag(field, "disabled", p.Disabled)
	if p.MaxLength > 0 {
		field["maxlength"] = strconv.Itoa(p.MaxLength)
	}

	add := html.Attrs{
		"type":                   "button",
		"aria-label":             w.fill(w.TagInputAdd, "label", p.Label),
		"data-hui-tag-input-add": "",
	}
	Flag(add, "disabled", p.Disabled)

	zone := []render.HTML{b.El("ul", PartTagInputList, html.Attrs{
		"role":                    "list",
		"data-hui-tag-input-list": "",
	}, chips...)}
	zone = append(zone,
		b.El("input", PartTagInputField, field),
		b.El("button", PartTagInputAdd, add, render.Text("+")))

	kids := []render.HTML{
		b.El("label", PartLabel, Internal(Attrs(map[string]string{"for": fieldID})), render.Text(p.Label)),
	}
	if p.Help != "" {
		kids = append(kids, b.El("p", PartHint, Internal(html.Attrs{"id": hintID}), render.Text(p.Help)))
	}
	kids = append(kids, b.El("div", PartTagInputZone, Internal(nil), zone...))
	kids = append(kids,
		b.El("span", PartStatus, Internal(html.Attrs{
			"role":                       "status",
			"data-hui-tag-input-status":  "",
			"data-hui-tag-input-added":   w.TagInputAdded,
			"data-hui-tag-input-removed": w.TagInputRemoved,
		})),
	)

	own := Merge(Safe(p.ExtraAttrs, "role", "aria-label"), Attrs(map[string]string{
		"role":                            "group",
		"aria-label":                      p.Label,
		"id":                              p.ID,
		"data-hui-tag-input":              p.Name,
		"data-hui-tag-input-remove-label": w.RemoveLabelled,
	}))
	if p.MaxLength > 0 {
		own["data-hui-tag-input-maxlength"] = strconv.Itoa(p.MaxLength)
	}
	return b.El("div", PartRoot, own, kids...)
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
	ensureCollectionsBehavior()
	if p.Name == "" {
		panic("headless: Repeater requires Name — the group's identity and its controls' names derive from it")
	}
	p.AddName = orDefault(p.AddName, p.Name+"_add")
	p.RemoveName = orDefault(p.RemoveName, p.Name+"_remove")
	p.AddValue = orDefault(p.AddValue, "1")
	if p.MinItems < 0 {
		panic("headless: Repeater MinItems " + strconv.Itoa(p.MinItems) + " is negative — a floor below zero is no floor")
	}
	if p.MaxItems < 0 {
		panic("headless: Repeater MaxItems " + strconv.Itoa(p.MaxItems) + " is negative — a ceiling below zero is no ceiling")
	}
	if p.MaxItems > 0 && p.MinItems > p.MaxItems {
		panic("headless: Repeater MinItems " + strconv.Itoa(p.MinItems) + " is above MaxItems " + strconv.Itoa(p.MaxItems) + " — a range that admits no items is a configuration error")
	}
	if p.MaxItems > 0 && len(p.Items) > p.MaxItems {
		panic("headless: Repeater carries " + strconv.Itoa(len(p.Items)) + " items above MaxItems " + strconv.Itoa(p.MaxItems) + " — the server's own props disagree")
	}
	if p.Action == "" && !p.Island.zero() {
		panic("headless: Repeater carries an Island with no Action — the Action is the endpoint the operations go to; without it the Island is a target with no request")
	}
	if p.Action != "" {
		checkSameOrigin("Repeater", "Action", p.Action)
		requireIsland("Repeater with Action", p.Island)
	}

	w := p.Strings.readOnly()
	b := p.Parts.Box(s)
	id := orDefault(p.ID, p.Name)
	ops := Island{Endpoint: p.Action, Signal: p.Island.Signal}
	rows, anyFields := repeaterRows(b, p, ops, w)

	kids := []render.HTML{
		b.El("button", PartDefaultAction, Internal(html.Attrs{
			"type":                      "submit",
			"hidden":                    "",
			"tabindex":                  "-1",
			"data-hui-repeater-default": "",
		})),
	}
	if p.Label != "" {
		kids = append(kids, b.El("span", PartLabel, Internal(nil), render.Text(p.Label)))
	}
	if p.Header != "" {
		kids = append(kids, p.Header)
	}
	itemsAttrs := Attrs(map[string]string{"id": id + "-items", "role": "list"})
	attrsSet(itemsAttrs, "aria-label", p.Label)
	if !anyFields {
		itemsAttrs = Internal(itemsAttrs)
	}
	kids = append(kids, b.El("ul", PartRepeaterItems, itemsAttrs, rows...))
	if addBtn := repeaterAddButton(b, p, ops, w); addBtn != "" {
		kids = append(kids, addBtn)
	}
	kids = append(kids,
		b.El("span", PartStatus, Internal(html.Attrs{
			"role":                     "status",
			"data-hui-repeater-status": "",
		}), render.Text(p.Status)),
	)

	own := Merge(Safe(p.ExtraAttrs, "role", "aria-label"), Attrs(map[string]string{
		"role":              "group",
		"aria-label":        orDefault(p.Label, p.Name),
		"id":                p.ID,
		"data-hui-repeater": p.Name,
	}))
	return b.El("div", PartRoot, own, kids...)
}

func repeaterOpQuery(op string, index int) string {
	q := "?op=" + op
	if index >= 0 {
		q += "&index=" + strconv.Itoa(index)
	}
	return q
}

func repeaterRows(b Box, p RepeaterProps, ops Island, w *Strings) ([]render.HTML, bool) {
	anyFields := false
	rows := make([]render.HTML, 0, len(p.Items))
	for i, item := range p.Items {
		if len(item.Fields) > 0 {
			anyFields = true
		}
		rows = append(rows, repeaterRow(b, p, ops, w, i, item))
	}
	return rows, anyFields
}

func repeaterRow(b Box, p RepeaterProps, ops Island, w *Strings, i int, item RepeaterItem) render.HTML {
	itemOwn := html.Attrs{
		"data-hui-repeater-item":  "",
		"data-hui-repeater-index": strconv.Itoa(i),
	}
	if len(item.Fields) == 0 && (p.HideRemove || p.RemoveContent == "" || ownedSlot(p.RemoveContent)) {
		itemOwn = Internal(itemOwn)
	}
	rowKids := []render.HTML{b.El("div", PartRepeaterFields, nil, item.Fields...)}
	if !p.HideRemove {
		rowKids = append(rowKids, repeaterRemoveButton(b, p, ops, w, i))
	}
	return b.El("li", PartRepeaterItem, itemOwn, rowKids...)
}

func repeaterRemoveButton(b Box, p RepeaterProps, ops Island, w *Strings, i int) render.HTML {
	remove := html.Attrs{
		"type":                     "submit",
		"data-hui-repeater-action": "remove",
		"aria-label":               w.fill(w.RepeaterRemove, "n", i+1),
	}
	if p.RemoveName != "" {
		remove["name"] = p.RemoveName
		remove["value"] = strconv.Itoa(i)
	}
	if p.Action != "" {
		mergeAttrsInto(remove, ops.attrs(repeaterOpQuery("remove", i), "POST"))
	}
	Flag(remove, "disabled", len(p.Items) <= p.MinItems)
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
	add := html.Attrs{
		"type":                     "submit",
		"data-hui-repeater-action": "add",
	}
	if p.AddName != "" {
		add["name"] = p.AddName
		add["value"] = orDefault(p.AddValue, "1")
	}
	if p.Action != "" {
		mergeAttrsInto(add, ops.attrs(repeaterOpQuery("add", -1), "POST"))
	}
	Flag(add, "disabled", p.MaxItems > 0 && len(p.Items) >= p.MaxItems)
	addBody := p.AddContent
	addAttrs := Internal(add)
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
	}
	if name == "" {
		panic("headless: " + compName + " requires Name")
	}
	if op == "remove" && index < 0 {
		panic("headless: RepeaterRemove Index must be non-negative")
	}
	if action == "" && !island.zero() {
		panic("headless: " + compName + " carries an Island with no Action")
	}
	if action != "" {
		checkSameOrigin(compName, "Action", action)
		requireIsland(compName+" with Action", island)
	}
}

func repeaterControl(op, name string, index int, controlName, value, ariaLabel string, disabled bool, action string, island Island, extra html.Attrs, parts Parts, stringsCfg *Strings, s Classes, content ...render.HTML) render.HTML {
	validateRepeaterControl(op, name, index, action, island)
	w := stringsCfg.readOnly()
	b := parts.Box(s)
	own := Merge(Safe(extra, "type", "name", "value", "disabled", "aria-label"), html.Attrs{
		"type":                     "submit",
		"data-hui-repeater-action": op,
	})
	defaultText := w.RepeaterAdd
	if op == "add" {
		own["name"] = orDefault(controlName, name+"_add")
		own["value"] = orDefault(value, "1")
		attrsSet(own, "aria-label", ariaLabel)
	} else {
		defaultText = w.fill(w.RepeaterRemove, "n", index+1)
		own["name"] = orDefault(controlName, name+"_remove")
		own["value"] = strconv.Itoa(index)
		own["aria-label"] = orDefault(ariaLabel, defaultText)
	}
	if action != "" {
		q := repeaterOpQuery(op, -1)
		if op == "remove" {
			q = repeaterOpQuery(op, index)
		}
		mergeAttrsInto(own, Island{Endpoint: action, Signal: island.Signal}.attrs(q, "POST"))
	}
	Flag(own, "disabled", disabled)
	if len(content) == 0 {
		content = []render.HTML{render.Text(orDefault(ariaLabel, defaultText))}
	}
	return b.El("button", PartRoot, own, content...)
}

func registerSpec_collections_1() {
	registerBuiltin(Spec{
		Name: "TagInput",
		Anatomy: []Part{PartRoot, PartLabel, PartTagInputZone, PartTagInputList,
			PartTagInputTag, PartDismiss, PartControl, PartTagInputField,
			PartTagInputAdd, PartStatus, PartHint},
		Hooks: []string{"data-hui-tag-input", "data-hui-tag-input-list", "data-hui-tag-input-field",
			"data-hui-tag-input-add", "data-hui-tag-input-remove", "data-hui-tag-input-status",
			"data-hui-tag-input-added", "data-hui-tag-input-removed",
			"data-hui-tag-input-remove-label", "data-hui-tag-input-maxlength"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return TagInput(TagInputProps{Name: "tags", Label: "Tags", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "values, visible and submittable",
				Why:  "every committed value is a chip with its own named remove control AND a hidden input — what a reader sees removed is what a submit stops carrying, on the first paint, with no module at all",
				HTML: TagInput(TagInputProps{Name: "tags", Label: "Tags",
					Values: []string{"go", "css"}}, s),
			}, {
				Name: "an empty list with a draft field",
				Why:  "an empty tag field still renders its list and its status wiring, so the module that binds the field arrives to a page shaped like the one it expects",
				HTML: TagInput(TagInputProps{Name: "topics", Label: "Topics",
					Placeholder: "Type a topic"}, s),
			}, {
				Name: "a capped, helped field",
				Why:  "the cap rides both the draft input and the rendered values — a server value longer than the cap cannot submit unchanged while a typed one is refused — and the rule rides the field's own description",
				HTML: TagInput(TagInputProps{Name: "labels", Label: "Labels",
					Values: []string{"prod"}, MaxLength: 8,
					Help: "One word each, eight characters at most."}, s),
			}}
		},
	})

	registerBuiltin(Spec{
		Name: "Repeater",
		Anatomy: []Part{PartRoot, PartDefaultAction, PartLabel, PartRepeaterItems, PartRepeaterItem,
			PartRepeaterFields, PartActions, PartDismiss, PartRepeaterAdd, PartStatus},
		Hooks: []string{"data-hui-repeater", "data-hui-repeater-default", "data-hui-repeater-item",
			"data-hui-repeater-action", "data-hui-repeater-index", "data-hui-repeater-status"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			fields := func() []render.HTML {
				return []render.HTML{Input(InputProps{Name: "links-label", AriaLabel: "Link label"}, s)}
			}
			return []Case{{
				Name: "named submit controls, no script",
				Why:  "the add and remove controls are named submit buttons riding the surrounding form — the no-script page adds and removes rows through ordinary POSTs, and each remove names its row",
				HTML: Repeater(RepeaterProps{Name: "links", Label: "Links",
					Items:      []RepeaterItem{{Fields: fields()}, {Fields: fields()}},
					AddName:    "links_add",
					RemoveName: "links_remove"}, s),
			}, {
				Name: "an island repeater",
				Why:  "the same buttons carry the framework's RPC contract beside their submit semantics — the href-shaped operation in the endpoint's query — so the region swaps in place and the module restores focus to the row or the add control",
				HTML: Repeater(RepeaterProps{Name: "guests", Label: "Guests",
					Items:  []RepeaterItem{{Fields: fields()}},
					Action: "/island/guests",
					Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, s),
			}, {
				Name: "at the floor",
				Why:  "a min of one disables the single row's remove control rather than hiding it — the row is real, and the control says it cannot go",
				HTML: Repeater(RepeaterProps{Name: "owners", Label: "Owners",
					Items: []RepeaterItem{{Fields: fields()}}, MinItems: 1,
					AddName: "owners_add", RemoveName: "owners_remove",
					Status: "One owner is required."}, s),
			}, {
				Name: "custom-placed controls (HideAdd / HideRemove)",
				Why:  "suppressing the built-in Add and Remove controls lets callers render RepeaterAdd in Header and RepeaterRemove anywhere inside a row while keeping the exact data-hui-repeater-action contract",
				HTML: Repeater(RepeaterProps{
					Name:       "targets",
					MinItems:   1,
					MaxItems:   4,
					HideAdd:    true,
					HideRemove: true,
					Header:     RepeaterAdd(RepeaterAddProps{Name: "targets"}, s, render.Text("+ Add target")),
					Items: []RepeaterItem{{Fields: append(fields(),
						RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 0, Disabled: true}, s, render.Text("×")),
					)}},
				}, s),
			}}
		},
	})

	registerBuiltin(Spec{
		Name:    "RepeaterAdd",
		Anatomy: []Part{PartRoot},
		Hooks:   []string{"data-hui-repeater-action"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return RepeaterAdd(RepeaterAddProps{Name: "targets", Parts: parts}, s, render.Text("Add target"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "named submit button",
				Why:  "renders a standalone submit control wired to data-hui-repeater-action=\"add\" so callers can place it in a Repeater Header or toolbar",
				HTML: RepeaterAdd(RepeaterAddProps{Name: "targets"}, s, render.Text("+ Add target")),
			}, {
				Name: "island add button at ceiling",
				Why:  "wires the same POST ?op=add island endpoint and disables cleanly when MaxItems is reached",
				HTML: RepeaterAdd(RepeaterAddProps{
					Name:     "targets",
					Disabled: true,
					Action:   "/island/targets",
					Island:   Island{Endpoint: "/island/targets", Signal: "targets-items"},
				}, s, render.Text("+ Add target")),
			}}
		},
	})

	registerBuiltin(Spec{
		Name:    "RepeaterRemove",
		Anatomy: []Part{PartRoot},
		Hooks:   []string{"data-hui-repeater-action"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 0, Parts: parts}, s, render.Text("Remove"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "row remove submit button",
				Why:  "carries the 0-based row index as its submit value and derives a 1-based accessible name so icon-only buttons stay clear to assistive technology",
				HTML: RepeaterRemove(RepeaterRemoveProps{Name: "targets", Index: 1}, s, render.Text("×")),
			}, {
				Name: "island remove button at floor",
				Why:  "wires POST ?op=remove&index=0 and disables cleanly when MinItems is reached",
				HTML: RepeaterRemove(RepeaterRemoveProps{
					Name:     "targets",
					Index:    0,
					Disabled: true,
					Action:   "/island/targets",
					Island:   Island{Endpoint: "/island/targets", Signal: "targets-items"},
				}, s, render.Text("×")),
			}}
		},
	})
}
