package headless

import (
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Control parts. The input inside an affix shell is PartControl.
const (
	PartOption      Part = "option"
	PartAffixButton Part = "affix-button"
	PartAffixSwatch Part = "affix-swatch"
)

// InputProps is the single-line control every Input flavour renders.
type InputProps struct {
	Type string
	// DescribedBy is the aria-describedby a Field hands down.
	DescribedBy string
	Name        string
	Value       string
	Placeholder string
	Required    bool
	Disabled    bool
	Invalid     bool
	// AriaLabel names the control where a visible label cannot go.
	AriaLabel string
	// Dictate renders data-cui-dictate for on-device speech-to-text dictation.
	Dictate bool
	// DictateModel overrides the model name in data-cui-dictate="<model>".
	DictateModel string
	// DictateWorker overrides the compute worker in data-cui-dictate-worker.
	DictateWorker string
	// DictateLang sets the language code in data-cui-dictate-lang.
	DictateLang string
	// DictateStatus controls the built-in status pill via data-cui-dictate-status
	// ("none" suppresses it for custom HUDs; an element id mounts it there).
	DictateStatus string

	ID    string
	Extra html.Attrs
	// Owned holds min, max and step only, set over Extra.
	Owned html.Attrs
}

func Input(p InputProps, s Classes) render.HTML {
	requireNonEmpty("Input", "Name", p.Name, "a control with no name submits nothing")
	attrs := putKV(Safe(p.Extra), "type", orDefault(p.Type, "text"), "value", p.Value, "aria-label", p.AriaLabel, "placeholder", p.Placeholder)
	applyControlAttrs(attrs, p.Name, p.ID, p.DescribedBy, p.Required, p.Disabled, p.Invalid)
	applyDictateAttrs(attrs, p.Dictate, p.DictateModel, p.DictateWorker, p.DictateLang, p.DictateStatus)
	applyInputOwned(attrs, p.Owned)
	return El("input", s, PartRoot, attrs)
}

func applyInputOwned(attrs, owned html.Attrs) {
	seen := map[string]bool{}
	for k, v := range owned {
		key := strings.ToLower(k)
		if key != "min" && key != "max" && key != "step" {
			panic("headless: Input Owned carries " + k + " — Owned is for min, max and step only")
		}
		if v == "" {
			continue
		}
		if seen[key] {
			panic("headless: Input Owned repeats " + key + " under two spellings")
		}
		seen[key] = true
		attrs[key] = v
	}
}

// TextareaProps configures a multiline control.
type TextareaProps struct {
	Name        string
	DescribedBy string
	Value       string
	Placeholder string
	Rows        int
	Required    bool
	Disabled    bool
	Invalid     bool
	// Autogrow renders data-cui-autogrow, the runtime's auto-resize.
	Autogrow bool
	// Dictate renders data-cui-dictate for on-device speech-to-text dictation.
	Dictate bool
	// DictateModel overrides the model name in data-cui-dictate="<model>".
	DictateModel string
	// DictateWorker overrides the compute worker in data-cui-dictate-worker.
	DictateWorker string
	// DictateLang sets the language code in data-cui-dictate-lang.
	DictateLang string
	// DictateStatus controls the built-in status pill via data-cui-dictate-status
	// ("none" suppresses it for custom HUDs; an element id mounts it there).
	DictateStatus string
	// JSON is the sentence said when the text is not JSON.
	JSON string

	ID    string
	Extra html.Attrs
}

// Textarea renders the multiline control, with the value as its content.
func Textarea(p TextareaProps, s Classes) render.HTML {
	requireNonEmpty("Textarea", "Name", p.Name, "a control with no name submits nothing")
	attrs := putKV(Safe(p.Extra), "placeholder", p.Placeholder, "data-hui-json", scrubControlBytes(p.JSON))
	if p.JSON != "" {
		ensureControlsBehavior()
	}
	if p.Rows > 0 {
		attrs["rows"] = strconv.Itoa(p.Rows)
	}
	Flag(attrs, "data-cui-autogrow", p.Autogrow)
	applyDictateAttrs(attrs, p.Dictate, p.DictateModel, p.DictateWorker, p.DictateLang, p.DictateStatus)
	applyControlAttrs(attrs, p.Name, p.ID, p.DescribedBy, p.Required, p.Disabled, p.Invalid)
	return El("textarea", s, PartRoot, attrs, render.Text(html.TextAreaContent(p.Value)))
}

func applyControlAttrs(attrs html.Attrs, name, id, describedBy string, required, disabled, invalid bool) {
	putKV(attrs, "name", name, "id", id, "aria-describedby", describedBy)
	Flag(attrs, "required", required)
	Flag(attrs, "disabled", disabled)
	if invalid {
		attrs["aria-invalid"] = "true"
	}
}

func fieldLabelEl(b Box, forID, label string) render.HTML {
	return b.El("label", PartLabel, internalKV("for", forID), render.Text(label))
}

func fieldHintEl(b Box, id, text string) render.HTML {
	if text == "" {
		return ""
	}
	return b.El("p", PartHint, internalKV("id", id), render.Text(text))
}

func fieldErrorEl(b Box, id, text string) render.HTML {
	if text == "" {
		return ""
	}
	return b.El("p", PartError, internalKV("id", id), render.Text(text))
}

func applyDictateAttrs(attrs html.Attrs, dictate bool, model, worker, lang, status string) {
	model, worker = scrubControlBytes(model), scrubControlBytes(worker)
	lang, status = scrubControlBytes(lang), scrubControlBytes(status)
	if !dictate && model == "" && worker == "" && lang == "" {
		return
	}
	attrs["data-cui-dictate"] = model
	putKV(attrs, "data-cui-dictate-worker", worker, "data-cui-dictate-lang", lang, "data-cui-dictate-status", status)
}

// Option is one entry in a Select's list.
type Option struct {
	Value string
	Label string
	// ExtraAttrs is option metadata; it cannot set value, selected or disabled.
	ExtraAttrs html.Attrs
}

// SelectProps configures a dropdown.
type SelectProps struct {
	Name        string
	DescribedBy string
	Options     []Option
	// Selected marks the matching option; an unlisted value draws its own.
	Selected string
	// Placeholder renders a disabled first option with an empty value.
	Placeholder string
	Required    bool
	Disabled    bool
	Invalid     bool

	ID    string
	Extra html.Attrs
}

// Select renders the native dropdown.
func Select(p SelectProps, s Classes) render.HTML {
	requireNonEmpty("Select", "Name", p.Name, "a select with no name submits nothing")
	kids := make([]render.HTML, 0, len(p.Options)+1)
	if p.Placeholder != "" {
		ph := Flag(html.Attrs{"value": "", "disabled": ""}, "selected", p.Selected == "")
		kids = append(kids, El("option", s, PartOption, Internal(ph), render.Text(p.Placeholder)))
	}
	for _, o := range p.Options {
		a := Safe(o.ExtraAttrs, "value", "selected", "disabled")
		a["value"] = o.Value
		Flag(a, "selected", o.Value == p.Selected && (p.Selected != "" || p.Placeholder == ""))
		kids = append(kids, El("option", s, PartOption, Internal(a), render.Text(o.Label)))
	}
	if p.Selected != "" && !slices.ContainsFunc(p.Options, func(o Option) bool { return o.Value == p.Selected }) {
		kids = append(kids, El("option", s, PartOption, Internal(html.Attrs{"value": p.Selected, "selected": ""}), render.Text(p.Selected)))
	}
	attrs := Safe(p.Extra)
	applyControlAttrs(attrs, p.Name, p.ID, p.DescribedBy, p.Required, p.Disabled, p.Invalid)
	return El("select", s, PartRoot, attrs, kids...)
}

// PasswordProps configures a password control.
type PasswordProps struct {
	Name        string
	Placeholder string
	Required    bool
	Disabled    bool
	Invalid     bool

	// ID and Extra land on the inner input, not the shell.
	ID          string
	Extra       html.Attrs
	DescribedBy string

	Parts Parts
	// Strings are the words it says; nil means the English defaults.
	Strings *Strings
}

// Password renders a password input and a reveal toggle in an affix shell.
func Password(p PasswordProps, s Classes) render.HTML {
	ensureBehavior()
	b := p.Parts.Box(s)
	requireNonEmpty("Password", "Name", p.Name, "a control with no name submits nothing")
	// The reveal retypes the input to text, where a spell checker (some
	// send the text off the device) and auto-capitalisation would read
	// or change the secret: both stay off whichever type it shows.
	input := Merge(Safe(p.Extra), html.Attrs{
		"data-hui-affix-input": "", "data-hui-password": "",
		"type": "password", "spellcheck": "false", "autocapitalize": "off",
	})
	attrsSet(input, "placeholder", p.Placeholder)
	applyControlAttrs(input, p.Name, p.ID, p.DescribedBy, p.Required, p.Disabled, p.Invalid)

	w := p.Strings.readOnly()
	reveal := Flag(html.Attrs{
		"type": "button", "data-hui-reveal": "",
		"data-hui-reveal-hide": w.RevealHide, "data-hui-reveal-hide-label": w.HidePassword,
		"aria-label": w.ShowPassword,
	}, "disabled", p.Disabled)
	shell := Flag(html.Attrs{"data-hui-affix": ""}, "data-invalid", p.Invalid)
	return b.El("div", PartRoot, shell,
		b.El("input", PartControl, Internal(input)),
		b.El("button", PartAffixButton, Internal(reveal), render.Text(w.RevealShow)),
	)
}

// ColorProps configures a colour control.
type ColorProps struct {
	Name     string
	Value    string
	Disabled bool
	Invalid  bool
	Required bool

	// ID and Extra land on the hex text input.
	ID          string
	Extra       html.Attrs
	DescribedBy string

	Parts Parts
	// Strings are the words it says; nil means the English defaults.
	Strings *Strings
}

// Color renders an unnamed swatch beside the hex text input that submits.
func Color(p ColorProps, s Classes) render.HTML {
	ensureBehavior()
	b := p.Parts.Box(s)
	requireNonEmpty("Color", "Name", p.Name, "the hex field is what submits, and without a name it sends nothing")
	value, pickable := swatchValue(p.Value)
	if !pickable {
		value = "#000000"
	}

	w := p.Strings.readOnly()
	swatch := Flag(html.Attrs{
		"data-hui-affix-swatch": "", "type": "color", "value": value,
		"tabindex": "-1", "aria-label": w.fill(w.PickColor, "name", p.Name),
	}, "disabled", p.Disabled)
	if p.ID != "" {
		swatch["id"] = p.ID + "-picker"
	}

	hex := Merge(Safe(p.Extra), html.Attrs{
		"data-hui-affix-input": "", "type": "text", "value": p.Value,
		"spellcheck": "false", "autocapitalize": "off", "autocomplete": "off",
	})
	applyControlAttrs(hex, p.Name, p.ID, p.DescribedBy, p.Required, p.Disabled, p.Invalid)

	shell := Flag(html.Attrs{"data-hui-affix": "", "data-hui-color": ""}, "data-invalid", p.Invalid || (p.Value != "" && !pickable))
	return b.El("div", PartRoot, shell,
		b.El("input", PartAffixSwatch, Internal(swatch)),
		b.El("input", PartControl, Internal(hex)),
	)
}

func attrsSet(a html.Attrs, key, val string) {
	if val != "" {
		a[key] = val
	}
}

func swatchValue(s string) (string, bool) {
	if !isHexColor(s) {
		return s, false
	}
	if len(s) == 4 {
		return "#" + string([]byte{s[1], s[1], s[2], s[2], s[3], s[3]}), true
	}
	return s, true
}

func isHexColor(s string) bool {
	if (len(s) != 7 && len(s) != 4) || s[0] != '#' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func registerSpec_control_1() {
	registerBuiltin(Spec{
		Name: "Input", Anatomy: []Part{PartRoot},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("described", "the description it is handed is written out: six of the eight text controls once accepted DescribedBy and dropped it, so the field wired a relationship to an attribute nobody rendered — here the control sits in a Field the way a page would use it, and the hint arrives through that relationship",
					Field(FieldProps{Label: "Port", For: "input-port", Hint: "1–65535"}, k.For("Field"), func(c FieldControl) render.HTML {
						return Input(InputProps{Name: "port", ID: c.ID, DescribedBy: c.DescribedBy, Value: "8080"}, s)
					})),
				specCase("invalid", "aria-invalid is the state; the red border is the picture of it",
					Field(FieldProps{Label: "Port", For: "input-port-bad", Error: "Already in use."}, k.For("Field"), func(c FieldControl) render.HTML {
						return Input(InputProps{Name: "port", ID: c.ID, Invalid: c.Invalid, DescribedBy: c.DescribedBy}, s)
					})),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Textarea", Anatomy: []Part{PartRoot}, Hooks: []string{"data-hui-json"},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("with content", "the value is the element's text, not an attribute — which is why it is the one control whose content must be escaped rather than quoted",
					Textarea(TextareaProps{Name: "notes", ID: "notes", Value: "Restarted after the 4am alert."}, s)),
				specCase("growing", "autogrow is the one core-runtime hook a control here renders — the behaviour belongs to the control, and the prop is the only seam that survives the prefix refusal",
					Field(FieldProps{Label: "Release notes", For: "notes-grow"}, k.For("Field"), func(c FieldControl) render.HTML {
						return Textarea(TextareaProps{Name: "notes", ID: c.ID, Value: "Grows to fit whatever is typed.", Autogrow: true}, s)
					})),
				specCase("json", "a JSON field says the text is not JSON as it is typed and before the submit, where the server would only say so after",
					Textarea(TextareaProps{Name: "meta", ID: "meta", Value: `{"plan": "pro"}`, JSON: "Enter valid JSON"}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Select", Anatomy: []Part{PartRoot, PartOption},
		Cases: func(k Kit) []Case {
			return []Case{specCase("options", "a real select, because the platform's own picker is the one thing that already works on a phone, with a keyboard, and under every screen reader",
				Select(SelectProps{Name: "region", ID: "region", Options: []Option{{Value: "us-east", Label: "US East"}, {Value: "eu-west", Label: "EU West"}}, Selected: "eu-west"}, k.Classes))}
		},
	})
	registerBuiltin(Spec{
		Name: "Password", Anatomy: []Part{PartRoot, PartControl, PartAffixButton},
		Hooks: []string{"data-hui-affix", "data-hui-affix-input", "data-hui-password", "data-hui-reveal", "data-hui-reveal-hide", "data-hui-reveal-hide-label"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Password(PasswordProps{Name: "token", ID: "token", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			return []Case{specCase("revealable", "the reveal button is an action button without aria-pressed: it swaps both its visible word (Show/Hide) and its accessible name (Show password/Hide password) so sighted and screen-reader users both hear what the next click will do",
				Field(FieldProps{Label: "Registry token", For: "password-token"}, k.For("Field"), func(c FieldControl) render.HTML {
					return Password(PasswordProps{Name: "token", ID: c.ID}, k.Classes)
				}))}
		},
	})
	registerBuiltin(Spec{
		Name: "Color", Anatomy: []Part{PartRoot, PartControl, PartAffixSwatch},
		Hooks: []string{"data-hui-affix", "data-hui-color", "data-hui-affix-input", "data-hui-affix-swatch"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Color(ColorProps{Name: "accent", ID: "accent", Value: "#10b981", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			return []Case{specCase("swatch", "a colour input is useless alone to anyone who cannot see it, so the hex value stays beside it as text that can be read and typed — inside a Field, so the value is a labelled setting and not a bare control",
				Field(FieldProps{Label: "Accent colour", For: "color-accent"}, k.For("Field"), func(c FieldControl) render.HTML {
					return Color(ColorProps{Name: "accent", ID: c.ID, Value: "#10b981"}, k.Classes)
				}))}
		},
	})
}
