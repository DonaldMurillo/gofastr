package ui

import (
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestTextFieldWiresLabelHelpAndTypedAttributes(t *testing.T) {
	t.Parallel()
	h := string(TextField(TextFieldConfig{
		Name: "email", Label: "Email", Value: "a@example.com",
		Placeholder: "you@example.com", AutoComplete: "email",
		Required: true, MinLength: 3, MaxLength: 120, Help: "Work address",
	}))
	for _, want := range []string{
		`for="email"`, `type="text"`, `name="email"`, `id="email"`,
		`value="a@example.com"`, `placeholder="you@example.com"`,
		`autocomplete="email"`, `minlength="3"`, `maxlength="120"`,
		`required`, `aria-describedby="email-hint"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("TextField output missing %q: %s", want, h)
		}
	}
}

func TestTextFieldDictateAddsMarker(t *testing.T) {
	t.Parallel()
	on := string(TextField(TextFieldConfig{Name: "note", Label: "Note", Dictate: true}))
	if !strings.Contains(on, "data-cui-dictate") {
		t.Errorf("Dictate=true should emit data-cui-dictate: %s", on)
	}
	off := string(TextField(TextFieldConfig{Name: "note", Label: "Note"}))
	if strings.Contains(off, "data-cui-dictate") {
		t.Errorf("Dictate=false should not emit data-cui-dictate: %s", off)
	}
	btn := string(Button(ButtonConfig{
		Label:      "Dictate",
		Icon:       "mic",
		IconOnly:   true,
		Variant:    ButtonGhost,
		ExtraAttrs: html.Attrs{"data-cui-dictate-trigger": "note"},
	}))
	if !strings.Contains(btn, `data-cui-dictate-trigger="note"`) {
		t.Errorf("Button dictate trigger missing: %s", btn)
	}
}

func TestNumberFieldWiresBoundsAndError(t *testing.T) {
	t.Parallel()
	min, max, step := -10.5, 25.0, 0.5
	h := string(NumberField(NumberFieldConfig{
		Name: "temperature", Label: "Temperature", Value: "3.5",
		Min: &min, Max: &max, Step: &step, Error: "Outside supported range",
	}))
	for _, want := range []string{
		`type="number"`, `min="-10.5"`, `max="25"`, `step="0.5"`,
		`aria-invalid="true"`, `aria-describedby="temperature-error"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("NumberField output missing %q: %s", want, h)
		}
	}
	if strings.Contains(h, `inputmode=`) {
		t.Errorf("negative-capable NumberField must omit inputmode so iOS keeps the minus key: %s", h)
	}
}

func TestNumberFieldInputMode(t *testing.T) {
	t.Parallel()
	zero, max, dec, whole := 0.0, 100.0, 0.5, 1.0
	if h := string(NumberField(NumberFieldConfig{Name: "pct", Label: "Discount", Min: &zero, Max: &max, Step: &dec})); !strings.Contains(h, `inputmode="decimal"`) {
		t.Errorf("non-negative fractional NumberField should emit inputmode=decimal: %s", h)
	}
	if h := string(NumberField(NumberFieldConfig{Name: "qty", Label: "Quantity", Min: &zero, Step: &whole})); !strings.Contains(h, `inputmode="numeric"`) {
		t.Errorf("non-negative integer NumberField should emit inputmode=numeric: %s", h)
	}
	if h := string(NumberField(NumberFieldConfig{Name: "seats", Label: "Seats", ExtraAttrs: html.Attrs{"inputmode": "numeric"}})); !strings.Contains(h, `inputmode="numeric"`) {
		t.Errorf("explicit ExtraAttrs inputmode should pass through: %s", h)
	}
}

func TestDateFieldWiresDateBounds(t *testing.T) {
	t.Parallel()
	h := string(DateField(DateFieldConfig{
		Name: "starts_on", Label: "Starts on", Value: "2026-07-22",
		Min: "2026-01-01", Max: "2026-12-31", Disabled: true,
	}))
	for _, want := range []string{
		`type="date"`, `value="2026-07-22"`, `min="2026-01-01"`,
		`max="2026-12-31"`, `disabled`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("DateField output missing %q: %s", want, h)
		}
	}
}

// A DateTimeField is a native datetime-local input; Step is in seconds
// and a zero Step leaves the browser's minute default.
func TestDateTimeFieldWiresBoundsAndStep(t *testing.T) {
	t.Parallel()
	h := string(DateTimeField(DateTimeFieldConfig{
		Name: "paid_at", Label: "Paid at", Value: "2026-07-22T09:30",
		Min: "2026-01-01T00:00", Max: "2026-12-31T23:59", Step: 1,
	}))
	for _, want := range []string{
		`type="datetime-local"`, `value="2026-07-22T09:30"`,
		`min="2026-01-01T00:00"`, `max="2026-12-31T23:59"`, `step="1"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("DateTimeField output missing %q: %s", want, h)
		}
	}
	if h := string(DateTimeField(DateTimeFieldConfig{Name: "at", Label: "At"})); strings.Contains(h, "step=") {
		t.Errorf("zero Step drew a step: %s", h)
	}
	for _, step := range []float64{-1, math.Inf(1), math.NaN()} {
		if h := string(DateTimeField(DateTimeFieldConfig{Name: "at", Label: "At", Step: step})); strings.Contains(h, "step=") {
			t.Errorf("Step %v drew a step: %s", step, h)
		}
	}
}

// A fractional Step admits milliseconds: a value with them at a whole
// second step is one the browser refuses to submit.
func TestDateTimeFieldFractionalStep(t *testing.T) {
	t.Parallel()
	h := string(DateTimeField(DateTimeFieldConfig{
		Name: "at", Label: "At", Value: "2026-10-27T10:00:00.531", Step: 0.001,
	}))
	if !strings.Contains(h, `step="0.001"`) {
		t.Errorf("Step 0.001 drew no step=\"0.001\": %s", h)
	}
}

func TestTypedFieldsRequireNameAndLabel(t *testing.T) {
	t.Parallel()
	for name, render := range map[string]func(){
		"text":   func() { TextField(TextFieldConfig{Label: "Label"}) },
		"number": func() { NumberField(NumberFieldConfig{Name: "n"}) },
		"date":   func() { DateField(DateFieldConfig{}) },
		"time":   func() { DateTimeField(DateTimeFieldConfig{Name: "at"}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected invalid typed field config to panic")
				}
			}()
			render()
		})
	}
}

// inputOpenTag is the first <input ...> open tag in h.
func inputOpenTag(t *testing.T, h string) string {
	t.Helper()
	start := strings.Index(h, "<input")
	if start < 0 {
		t.Fatalf("no input element:\n%s", h)
	}
	return h[start : start+strings.Index(h[start:], ">")+1]
}

// A typed field's ExtraAttrs land on its input, beside the owned
// attributes they may not displace.
func TestTypedFieldExtraAttrsOnInput(t *testing.T) {
	t.Parallel()
	hook := map[string]string{"data-test": "hook"}
	for _, c := range []struct {
		name string
		h    render.HTML
		owns []string
	}{
		{"text", TextField(TextFieldConfig{Name: "email", Label: "Email", ExtraAttrs: hook}), []string{`type="text"`}},
		{"number", NumberField(NumberFieldConfig{Name: "qty", Label: "Qty", ExtraAttrs: hook}), []string{`type="number"`, `name="qty"`}},
		{"date", DateField(DateFieldConfig{Name: "when", Label: "When", ExtraAttrs: hook}), []string{`type="date"`}},
	} {
		open := inputOpenTag(t, string(c.h))
		if !strings.Contains(open, `data-test="hook"`) {
			t.Errorf("%s: input missing data-test:\n%s", c.name, open)
		}
		for _, w := range c.owns {
			if !strings.Contains(open, w) {
				t.Errorf("%s: owned %s lost:\n%s", c.name, w, open)
			}
		}
	}
}

// A JSON text area carries the check's hook with its sentence.
func TestTextAreaJSONCheck(t *testing.T) {
	t.Parallel()
	h := string(TextArea(TextAreaConfig{Name: "meta", Label: "Meta", JSON: true}))
	if !strings.Contains(h, `data-hui-json="Enter valid JSON"`) {
		t.Errorf("no JSON hook: %s", h)
	}
	if plain := string(TextArea(TextAreaConfig{Name: "notes", Label: "Notes"})); strings.Contains(plain, "data-hui-json") {
		t.Errorf("a plain text area checks JSON: %s", plain)
	}
}

// Each typed field takes LabelHidden: the label stays for assistive
// tech, the root carries the modifier the field sheet hides it by.
func TestTypedFieldsLabelHidden(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"text":     TextField(TextFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"number":   NumberField(NumberFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"date":     DateField(DateFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"datetime": DateTimeField(DateTimeFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
	} {
		if s := string(h); !strings.Contains(s, "fui-field--label-hidden") || !strings.Contains(s, ">A</label>") {
			t.Errorf("%s: no hidden-label modifier, or the label is gone:\n%s", name, s)
		}
	}
	if strings.Contains(string(TextField(TextFieldConfig{Name: "a", Label: "A"})), "label-hidden") {
		t.Error("a plain field carries the hidden-label modifier")
	}
}

func TestFormFieldCSSStylesDisabledInput(t *testing.T) {
	t.Parallel()
	css := formFieldCSS(style.DefaultTheme())
	for _, want := range []string{".fui-input:disabled", "cursor: not-allowed;", "var(--opacity-muted, 0.6)"} {
		if !strings.Contains(css, want) {
			t.Errorf("formFieldCSS missing %q:\n%s", want, css)
		}
	}
}

func TestTemporalInputsResetAppearanceAndBoundWidth(t *testing.T) {
	t.Parallel()
	fieldCSS := formFieldCSS(style.DefaultTheme())
	for _, want := range []string{
		"max-width: 100%;",
		"min-width: 0;",
		"-webkit-appearance: none;",
		"appearance: none;",
		"::-webkit-date-and-time-value",
	} {
		if !strings.Contains(fieldCSS, want) {
			t.Errorf("formFieldCSS missing iOS temporal overflow guard %q:\n%s", want, fieldCSS)
		}
	}
	tpCSS := timePickerCSS(style.DefaultTheme())
	for _, want := range []string{
		"grid-template-columns: minmax(0, 1fr);",
		"width: 100%;",
		"max-width: 100%;",
		"min-width: 0;",
		"box-sizing: border-box;",
		"-webkit-appearance: none;",
		"appearance: none;",
		"::-webkit-date-and-time-value",
	} {
		if !strings.Contains(tpCSS, want) {
			t.Errorf("timePickerCSS missing iOS temporal overflow guard %q:\n%s", want, tpCSS)
		}
	}
}

func TestNumberFieldFractionalMinimum(t *testing.T) {
	t.Parallel()
	minimum, step := 0.25, 1.0
	cfg := NumberFieldConfig{Name: "qty", Label: "Quantity", Min: &minimum, Step: &step}
	if h := string(NumberField(cfg)); !strings.Contains(h, `inputmode="decimal"`) {
		t.Errorf("fractional step base needs decimal keyboard: %s", h)
	}
	cfg.ExtraAttrs = html.Attrs{"inputmode": "text"}
	if h := string(NumberField(cfg)); !strings.Contains(h, `inputmode="text"`) {
		t.Errorf("explicit keyboard overridden: %s", h)
	}
}
