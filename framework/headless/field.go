package headless

import (
	"encoding/json"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Field parts.
const (
	PartFieldRow Part = "field-row"
)

// FieldProps is the label / control / hint / error group.
type FieldProps struct {
	Label string
	// For is the control's id.
	For string
	// Hint renders between the label and the control, and stays
	// described beside an Error, after it.
	Hint string
	// Error renders after the control and is described before the hint;
	// it is no live region of its own (the runtime's one polite region
	// reads a refusal).
	Error string
	// ReserveError renders an empty described error node, id For+"-error", for
	// a script to fill; that script also sets aria-invalid.
	ReserveError bool
	// Required marks the label; the caller mirrors it onto the control.
	Required bool

	Parts Parts

	ID         string
	ExtraAttrs html.Attrs
}

// FieldControl is the wiring a field hands the control it builds.
type FieldControl struct {
	ID string
	// DescribedBy is the error's and the hint's ids, error first.
	DescribedBy string
	Invalid     bool
	Required    bool
}

// Field renders the group around the control build returns; it panics
// without Label or For.
func Field(p FieldProps, s Classes, build func(FieldControl) render.HTML) render.HTML {
	ensureValidityBehavior()
	requireNonEmpty("Field", "Label", p.Label, "")
	requireNonEmpty("Field", "For", p.For, "a label that names no control is decoration")
	reserved := p.ReserveError && p.Error == ""
	describedBy, hintID, errID := Describe(p.For, p.Hint, p.Error)
	if reserved {
		errID = orDefault(errID, p.For+"-error")
		describedBy = nonEmpty(errID, describedBy)
	}
	control := build(FieldControl{ID: p.For, DescribedBy: describedBy, Invalid: p.Error != "", Required: p.Required})

	b := p.Parts.Box(s)
	labelAttrs := Flag(kv("for", p.For), "data-required", p.Required)
	var errEl render.HTML
	if p.Error != "" {
		errEl = b.El("p", PartError, Mark(internalKV("id", errID), "data-hui-field-error"), render.Text(p.Error))
	} else if reserved {
		errEl = b.El("p", PartError, Mark(internalKV("id", errID), "data-hui-field-error"))
	}
	own := Mark(rootAttrs(p.ExtraAttrs, p.ID), "data-hui-field")
	return b.El("div", PartRoot, own,
		b.El("label", PartLabel, Internal(labelAttrs), render.Text(p.Label)),
		fieldHintEl(b, hintID, p.Hint),
		control,
		errEl,
	)
}

func nonEmpty(vals ...string) string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v != "" {
			out = append(out, v)
		}
	}
	return strings.Join(out, " ")
}

// FieldRow lays fields side by side.
func FieldRow(s Classes, fields ...render.HTML) render.HTML {
	return El("div", s, PartFieldRow, nil, fields...)
}

// Fieldset parts.
const (
	PartLegend     Part = "legend"
	PartGroupDesc  Part = "group-desc"
	PartFields     Part = "fields"
	PartGroupError Part = "group-error"
)

// FieldsetProps is a titled group of fields.
type FieldsetProps struct {
	// Legend makes the group a fieldset; empty renders a plain div.
	Legend string
	// Description and Error describe the group, in that order.
	Description string
	Error       string

	ID         string
	ExtraAttrs html.Attrs

	Parts Parts
}

// Fieldset renders the group; Description or Error with no ID or Legend panics.
func Fieldset(p FieldsetProps, s Classes, fields ...render.HTML) render.HTML {
	if (p.Description != "" || p.Error != "") && p.ID == "" && p.Legend == "" {
		panic("headless: Fieldset Description and Error need ID or Legend — their ids are derived from one of them, and a group instruction nothing can point at is advice nobody hears")
	}
	b := p.Parts.Box(s)
	base := orDefault(p.ID, slugID("fieldset", p.Legend))
	own := rootAttrs(p.ExtraAttrs, p.ID, "aria-describedby")
	var head []render.HTML
	var described []string
	if p.Legend != "" {
		head = append(head, b.El("legend", PartLegend, Internal(nil), render.Text(p.Legend)))
	}
	if p.Description != "" {
		descID := base + "-desc"
		described = append(described, descID)
		head = append(head, b.El("p", PartGroupDesc, internalKV("id", descID), render.Text(p.Description)))
	}
	if p.Error != "" {
		errID := base + "-error"
		described = append(described, errID)
		head = append(head, b.El("p", PartGroupError, internalKV("id", errID), render.Text(p.Error)))
	}
	attrsSet(own, "aria-describedby", strings.Join(described, " "))
	body := b.El("div", PartFields, internalIf(len(fields) == 0, nil), fields...)
	tag := "fieldset"
	if p.Legend == "" {
		tag = "div"
	}
	return b.El(tag, PartRoot, own, append(head, body)...)
}

// ConditionalFieldProps is a region shown when another field has a value.
type ConditionalFieldProps struct {
	// When is the name of the watched field.
	When string
	// Value or Values, exactly one and never empty, shows the region.
	Value  string
	Values []string

	ID         string
	ExtraAttrs html.Attrs
}

// ConditionalField renders the region visible; headless-when hides it.
func ConditionalField(p ConditionalFieldProps, s Classes, children ...render.HTML) render.HTML {
	ensureWhenBehavior()
	requireNonEmpty("ConditionalField", "When", p.When, "a region that watches nothing is always shown")
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "data-hui-when", "data-hui-when-value", "data-hui-when-in"), "data-hui-when", p.When)
	switch {
	case p.Value != "" && len(p.Values) > 0:
		panic("headless: ConditionalField takes Value or Values, not both — two conditions cannot share one region")
	case p.Value != "":
		own["data-hui-when-value"] = p.Value
	case len(p.Values) > 0:
		for _, v := range p.Values {
			if v == "" {
				panic("headless: ConditionalField Values holds an empty value — it matches only the empty string, which the single-value form already refuses; watch a control whose values are all stated")
			}
		}
		raw, err := json.Marshal(p.Values)
		if err != nil {
			panic("headless: ConditionalField Values did not encode: " + err.Error())
		}
		own["data-hui-when-in"] = string(raw)
	default:
		panic("headless: ConditionalField requires Value or Values — shown on every value is the same as always shown")
	}
	return El("div", s, PartRoot, own, children...)
}

func registerSpec_field_1() {
	specFieldInput := func(k Kit, label, name string) render.HTML {
		return Field(FieldProps{Label: label, For: name}, k.For("Field"), func(c FieldControl) render.HTML {
			return Input(InputProps{Name: name, ID: c.ID}, k.For("Input"))
		})
	}
	registerBuiltin(Spec{
		Name: "Fieldset", Anatomy: []Part{PartRoot, PartLegend, PartGroupDesc, PartFields, PartGroupError},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Fieldset(FieldsetProps{Legend: "Access", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a titled group", "a real legend in a real fieldset names every control inside without a single aria attribute — the native group semantic a wrapper div has to fake with labels nobody checks",
					Fieldset(FieldsetProps{Legend: "Notifications", Description: "How this app tells you about deploys."}, s, specFieldInput(k, "Deploy email", "deploy-email"), specFieldInput(k, "Failure email", "failure-email"))),
				specCase("a group error", "the error that belongs to the group as a whole is wired by aria-describedby on the group, so it is read with the question and never replaces a field's own error",
					Fieldset(FieldsetProps{Legend: "Access", Error: "Pick at least one role."}, s, specFieldInput(k, "Admin", "role-admin"))),
				specCase("no title", "a group with no name renders as a plain div: an unlabelled fieldset is a landmark that names nothing, and a screen reader announcing an empty group label is the alternative",
					Fieldset(FieldsetProps{ID: "misc", Description: "The remaining settings."}, s, specFieldInput(k, "Retries", "retries"))),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Field", Anatomy: []Part{PartRoot, PartLabel, PartHint, PartError},
		Hooks: []string{"data-hui-field", "data-hui-field-error"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Field(FieldProps{Label: "Port", For: "field-parts", Hint: "1–65535", Parts: parts}, s, func(c FieldControl) render.HTML {
				return Input(InputProps{Name: c.ID, ID: c.ID, DescribedBy: c.DescribedBy}, s)
			})
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			input := func(c FieldControl) render.HTML {
				return Input(InputProps{Name: c.ID, ID: c.ID, DescribedBy: c.DescribedBy, Invalid: c.Invalid, Required: c.Required}, s)
			}
			return []Case{
				specCase("hinted", "the hint is tied to the control by id, or it is on screen for sighted users only and the format rule never arrives; it sits between the label and the control, so the rule is read before the reader starts typing and an autofill popup or an on-screen keyboard never covers it",
					Field(FieldProps{Label: "Port", For: "field-port", Hint: "1–65535"}, s, input)),
				specCase("errored", "the error JOINS the hint in the description, ahead of it: the hint is the rule the value must obey and the error is the violation, so dropping the rule exactly when it was broken is dropping it when it is needed most — and the correction is read first because it comes first",
					Field(FieldProps{Label: "Port", For: "field-port-bad", Hint: "1–65535", Error: "Already in use."}, s, input)),
				specCase("reserved error node", "a script that fills the error without re-rendering needs the node and its id already in the description — an empty described-by target announces nothing until it is filled, which is the point, and the stylesheet keeps the empty node out of the layout; the node is no live region, so a form with ten errors is not ten interruptions: the filling script announces once, from one polite region",
					Field(FieldProps{Label: "Token", For: "field-token-live", ReserveError: true}, s, input)),
				specCase("required", "required is a state the parser is told about, not a red asterisk — which is a picture of a rule",
					Field(FieldProps{Label: "App name", For: "app", Required: true}, s, input)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "FieldRow", Anatomy: []Part{PartFieldRow},
		Cases: func(k Kit) []Case {
			return []Case{specCase("pair", "two fields side by side are still two fields: the row adds layout and no semantics, so nothing here is announced",
				FieldRow(k.Classes, specFieldInput(k, "From", "from"), specFieldInput(k, "To", "to")))}
		},
	})
	registerBuiltin(Spec{
		Name: "ConditionalField", Anatomy: []Part{PartRoot},
		Hooks: []string{"data-hui-when", "data-hui-when-value", "data-hui-when-in"},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("shown when the watched field matches", "rendered visible with no hidden attribute, because a field only script can reveal is a field a scriptless reader never reaches — the runtime hides it when the watched field does not match, and not before",
					render.Join(
						Choice(ChoiceProps{Type: "radio", Name: "notify", Value: "webhook", Label: "Webhook"}, k.For("Choice")),
						ConditionalField(ConditionalFieldProps{When: "notify", Value: "webhook"}, s,
							Field(FieldProps{Label: "Webhook URL", For: "cond-webhook-url"}, k.For("Field"), func(c FieldControl) render.HTML {
								return Input(InputProps{Name: "webhook-url", ID: c.ID}, k.For("Input"))
							})),
					)),
				specCase("shown when the watched field matches any listed value", "the list is one JSON attribute, so a member value holding a comma, a quote or a bracket stays one member — the module's JSON.parse and the browser's attribute parser each see exactly what Go encoded",
					render.Join(
						Select(SelectProps{Name: "notify", ID: "cond-notify-in", Options: []Option{{Value: "email", Label: "Email"}, {Value: `webhook, "both"]`, Label: "Both"}, {Value: "none", Label: "None"}}}, k.For("Select")),
						ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{"email", `webhook, "both"]`}}, s,
							Field(FieldProps{Label: "Address", For: "cond-notify-addr"}, k.For("Field"), func(c FieldControl) render.HTML {
								return Input(InputProps{Name: "notify-addr", ID: c.ID}, k.For("Input"))
							})),
					)),
			}
		},
	})
}
