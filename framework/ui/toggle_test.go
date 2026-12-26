package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestCheckboxRequiresName(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	Checkbox(ToggleConfig{Label: "x"})
	t.Fatal("expected panic with empty Name")
}

func TestCheckboxRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	Checkbox(ToggleConfig{Name: "n"})
	t.Fatal("expected panic with empty Label")
}

func TestCheckboxRendersWrappedLabel(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "notify", Label: "Email me"})
	for _, want := range []string{
		`data-cui-comp="ui-toggle"`,
		`type="checkbox"`,
		`name="notify"`,
		`id="notify"`,
		"Email me",
		"fui-choice--checkbox",
	} {
		mustContain(t, h, want)
	}
	// The label wraps the control: no for/id pair left to go stale.
	if strings.Contains(string(h), " for=") {
		t.Fatalf("the label wraps the control; a for= pair must not ship:\n%s", h)
	}
}

// LabelHidden keeps the label as the control's name and folds its text
// into the visually-hidden recipe, for a checkbox whose meaning the row
// around it already shows (a table's select column). The form attribute
// rides through, so the control can belong to a form outside its cell.
func TestCheckboxLabelHidden(t *testing.T) {
	t.Parallel()
	h := string(Checkbox(ToggleConfig{
		Name: "ids", Value: "r1", ID: "sel-r1", Label: "Select INV-1", LabelHidden: true,
		ExtraAttrs: map[string]string{"form": "bulk"},
	}))
	if !strings.Contains(h, `class="fui-choice__text fui-visually-hidden"`) {
		t.Fatalf("label text is not visually hidden:\n%s", h)
	}
	mustContain(t, render.HTML(h), "Select INV-1")
	mustContain(t, render.HTML(h), `form="bulk"`)
	shown := string(Checkbox(ToggleConfig{Name: "n", Label: "Shown"}))
	if strings.Contains(shown, "fui-visually-hidden") {
		t.Fatalf("a plain checkbox hid its label:\n%s", shown)
	}
}

func TestCheckboxCheckedAndDisabled(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Checked: true, Disabled: true})
	mustContain(t, h, "checked")
	mustContain(t, h, "disabled")
}

func TestCheckboxErrorWiresAriaAndAlertOutsideTheRun(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Error: "Must agree"})
	mustContain(t, h, `aria-invalid="true"`)
	mustContain(t, h, `aria-describedby="n-error"`)
	mustContain(t, h, `id="n-error"`)
	if strings.Contains(string(h), `role="alert"`) {
		t.Errorf("a choice error is no alert of its own: the runtime reads a refusal from one polite region:\n%s", h)
	}
	mustContain(t, h, "Must agree")
	// The message cannot sit inside the label (it would join the
	// control's accessible name); the shell keeps run + message as
	// one unit.
	mustContain(t, h, `class="fui-choice-field"`)
}

func TestCheckboxHelpRidesTheRunAsTheHintPart(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Help: "Optional"})
	mustContain(t, h, "Optional")
	mustContain(t, h, "fui-choice__hint")
	// The hint span sits inside the wrapping label, so it is already
	// part of the control's accessible name: a described-by pointing
	// at it would say everything twice.
	if strings.Contains(string(h), "aria-describedby") {
		t.Fatalf("a checkbox hint rides the name; no described-by should ship:\n%s", h)
	}
}

func TestChoiceHintAlignsFlushWithLabelText(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	hintRule := css[strings.Index(css, ".fui-choice__hint {"):]
	hintRule = hintRule[:strings.Index(hintRule, "}")+1]
	if strings.Contains(hintRule, "margin-inline-start") {
		t.Fatalf(".fui-choice__hint sits inside .fui-choice__text and must not double-indent with margin-inline-start:\n%s", hintRule)
	}
	if !strings.Contains(css, ".fui-choice:has(.fui-choice__hint)") {
		t.Fatalf("toggleCSS must top-align the checkbox/radio box with the first line when a hint is present:\n%s", css)
	}
}

func TestCheckedChoiceInvalidBeatsCheckedSpecificity(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	for _, want := range []string{
		`.fui-choice--checkbox .fui-choice__input:is(:user-invalid, [aria-invalid="true"])`,
		`.fui-choice--radio .fui-choice__input:is(:user-invalid, [aria-invalid="true"])`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("toggleCSS missing checked-equal-specificity invalid rule %q (without it, :checked overrides the danger border)", want)
		}
	}
}

func TestSwitchScalesUpOnTouchAndNarrowViewports(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	if !strings.Contains(css, "--ui-switch-track-width-touch") || !strings.Contains(css, "circle closest-side") {
		t.Fatalf("toggleCSS must scale switch track and thumb proportionally on touch/narrow screens:\n%s", css)
	}
	stCSS := signalToggleCSS(style.Theme{})
	if !strings.Contains(stCSS, "--ui-toggle-track-width-touch") {
		t.Fatalf("signalToggleCSS must scale toggle track on touch/narrow screens:\n%s", stCSS)
	}
}

func TestRadioRequiresValue(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	Radio(ToggleConfig{Name: "n", Label: "x"})
	t.Fatal("expected panic without Value")
}

func TestRadioEmitsCorrectTypeAndDerivedID(t *testing.T) {
	t.Parallel()
	h := Radio(ToggleConfig{Name: "color", Value: "red", Label: "Red"})
	mustContain(t, h, `type="radio"`)
	mustContain(t, h, `value="red"`)
	mustContain(t, h, "fui-choice--radio")
	// The id derives from name + value so each radio in a group is
	// distinct.
	mustContain(t, h, `id="color-red"`)
}

func TestSwitchRendersSwitchSemantics(t *testing.T) {
	t.Parallel()
	h := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi"})
	mustContain(t, h, `type="checkbox"`)
	mustContain(t, h, `role="switch"`)
	mustContain(t, h, "fui-switch")
	if strings.Contains(string(h), "fui-choice--") {
		t.Fatalf("a switch wears its own root, not a choice variant:\n%s", h)
	}
}

func TestSwitchMessageWiresDescribedBy(t *testing.T) {
	t.Parallel()
	h := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi", Help: "Turns off at 2am"})
	mustContain(t, h, `aria-describedby="wifi-hint"`)
	mustContain(t, h, `id="wifi-hint"`)
	mustContain(t, h, "Turns off at 2am")

	e := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi", Error: "No radio"})
	mustContain(t, e, `aria-invalid="true"`)
	mustContain(t, e, `aria-describedby="wifi-error"`)
	if strings.Contains(string(e), `role="alert"`) {
		t.Errorf("a switch error is no alert of its own:\n%s", e)
	}
}

func TestToggleCustomIDOverridesName(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", ID: "custom"})
	mustContain(t, h, `id="custom"`)
	if strings.Contains(string(h), `id="n"`) {
		t.Fatalf("custom ID should override Name as id:\n%s", h)
	}
}

func TestToggleRequiredAttribute(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Required: true})
	mustContain(t, h, "required")
}

// A caller's Class reaches the root of all three controls — Checkbox
// and Radio always carried it; the Switch dropped it on both render
// paths. The message path is covered too: the switch wraps in the
// errored-run shell there, and the class must survive the wrap.
func TestToggleCustomClassReachesTheRootOfAllThree(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		html string
	}{
		{"Checkbox", string(Checkbox(ToggleConfig{Name: "n", Label: "x", Class: "track-hook"}))},
		{"Radio", string(Radio(ToggleConfig{Name: "n", Value: "v", Label: "x", Class: "track-hook"}))},
		{"Switch", string(Switch(ToggleConfig{Name: "n", Label: "x", Class: "track-hook"}))},
		{"Switch with help", string(Switch(ToggleConfig{Name: "n", Label: "x", Help: "h", Class: "track-hook"}))},
	}
	for _, c := range cases {
		i := strings.Index(c.html, "<label")
		if i < 0 {
			t.Fatalf("%s: no label root rendered:\n%s", c.name, c.html)
		}
		root := c.html[i : i+strings.Index(c.html[i:], ">")+1]
		if !strings.Contains(root, "track-hook") {
			t.Errorf("%s: custom class must reach the root:\n%s", c.name, root)
		}
	}
}

// A required group marks every leaf's input required — that is how
// HTML makes a radio group required — and draws no legend asterisk:
// headless.Group owns the legend and takes plain text, and an
// aria-hidden asterisk communicated nothing to assistive tech anyway.
// A required group carries two different things, and needs both: the
// rule the browser enforces, on the leaves, and the cue a sighted
// reader looks for, on the legend. A group with only the rule looks
// optional; one with only the cue lies.
func TestRequiredGroupMarksTheLegendAndTheLeaves(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{
		Name: "plan", Legend: "Plan", Required: true,
		Options: []RadioGroupOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
	}))
	// The leading space keeps this off the legend's data-required.
	if got := strings.Count(h, ` required=""`); got != 2 {
		t.Fatalf("required group marked %d leaves, want 2:\n%s", got, h)
	}
	if !strings.Contains(h, `data-required`) {
		t.Fatalf("the legend carries no required state, so nothing draws the mark:\n%s", h)
	}
	// The asterisk is drawn by the stylesheet from that state, never
	// written into the markup, so it stays out of the accessible name.
	if strings.Contains(h, "*") {
		t.Fatalf("the required mark is written into the markup; it belongs to the sheet:\n%s", h)
	}
	plain := string(RadioGroup(RadioGroupConfig{
		Name: "plan", Legend: "Plan",
		Options: []RadioGroupOption{{Value: "a", Label: "A"}},
	}))
	if strings.Contains(plain, "required") {
		t.Fatalf("an optional group carries a required state:\n%s", plain)
	}
}

func TestRadioGroupStructure(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{
		Name:    "freq",
		Legend:  "Notification frequency",
		Options: []RadioGroupOption{{Value: "all", Label: "Always"}, {Value: "none", Label: "Never"}},
	}))
	for _, want := range []string{
		"<fieldset", "</fieldset>", "<legend", "Notification frequency",
		`class="fui-choice-group"`, `id="freq-group"`,
		`type="radio"`, `name="freq"`, `id="freq-group-0"`, `id="freq-group-1"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in:\n%s", want, h)
		}
	}
	// The fieldset is the native group semantic; headless renders no
	// role on it and neither does the styled layer.
	if strings.Contains(h, `role="radiogroup"`) || strings.Contains(h, `role="group"`) {
		t.Errorf("the fieldset's native group semantic is the contract; no role should ship:\n%s", h)
	}
}

// The group's error belongs on the group — never on each leaf — and
// the fieldset's described-by names it.
func TestGroupErrorBelongsOnTheGroup(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{
		Name: "plan", Legend: "Plan", Error: "Pick one",
		Options: []RadioGroupOption{{Value: "a", Label: "A"}},
	}))
	if !strings.Contains(h, `aria-describedby="plan-group-error"`) {
		t.Fatalf("fieldset described-by missing:\n%s", h)
	}
	if !strings.Contains(h, `id="plan-group-error"`) || !strings.Contains(h, "Pick one") {
		t.Fatalf("group error message missing:\n%s", h)
	}
	if strings.Contains(h, "aria-invalid") {
		t.Fatalf("a group error marks no single leaf invalid:\n%s", h)
	}
	// Either/or: the help is dropped when the error is set.
	if strings.Contains(h, "plan-group-hint") {
		t.Fatalf("error and hint are either/or in this family:\n%s", h)
	}
}

func TestGroupHelpWiresDescribedBy(t *testing.T) {
	t.Parallel()
	h := RadioGroup(RadioGroupConfig{
		Name: "plan", Legend: "Plan", Help: "You can change this later",
		Options: []RadioGroupOption{{Value: "a", Label: "A"}},
	})
	mustContain(t, h, `aria-describedby="plan-group-hint"`)
	mustContain(t, h, `id="plan-group-hint"`)
	mustContain(t, h, "You can change this later")
}

func TestToggleCSSStylesTheFamily(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	for _, want := range []string{
		".fui-choice", ".fui-choice--checkbox", ".fui-choice--radio",
		".fui-switch", ".fui-choice-group", ".fui-choice-field",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("toggleCSS missing %q — part of the family ships unstyled", want)
		}
	}
}

func TestToggleExtraAttrsLandOnTheInput(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{
		Name: "n", Label: "x",
		ExtraAttrs: map[string]string{"data-test": "hook", "for": "evil"},
	})
	s := string(h)
	i := strings.Index(s, "<input")
	input := s[i : i+strings.Index(s[i:], ">")+1]
	if !strings.Contains(input, `data-test="hook"`) {
		t.Errorf("input missing data-test:\n%s", input)
	}
	if strings.Contains(input, "for=") {
		t.Errorf("the label wraps the control; a caller's for= is inert and must not ship:\n%s", input)
	}
	if !strings.Contains(input, `type="checkbox"`) {
		t.Errorf("input type lost:\n%s", input)
	}
}

func TestRadioGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := RadioGroup(RadioGroupConfig{
		Name:       "plan",
		Legend:     "Plan",
		Options:    []RadioGroupOption{{Value: "pro", Label: "Pro"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "fieldset")
}

func TestCheckboxGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := CheckboxGroup(CheckboxGroupConfig{
		Name:       "feats",
		Legend:     "Features",
		Options:    []CheckboxGroupOption{{Value: "a", Label: "A"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "fieldset")
}

// The checkbox's check is two corner-keyword gradient strokes. An
// angle gradient (45deg, 135deg) only runs corner to corner in a
// square tile; in the 12x9 tile the long leg used, the strokes missed
// each other and every checked box drew a crossed mark (caught in a
// desktop-window capture, then in plain Chrome).
func TestCheckboxCheckUsesCornerGradients(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	i := strings.Index(css, ".fui-choice--checkbox .fui-choice__input:checked {")
	if i < 0 {
		t.Fatal("no checked-checkbox rule")
	}
	rule := css[i : i+strings.Index(css[i:], "}")]
	for _, want := range []string{"linear-gradient(to top right,", "linear-gradient(to bottom right,"} {
		if !strings.Contains(rule, want) {
			t.Errorf("checked rule lacks %q:\n%s", want, rule)
		}
	}
	if strings.Contains(rule, "deg,") {
		t.Errorf("checked rule still draws with an angle gradient:\n%s", rule)
	}
}

func TestSwitchStylesLiveFieldError(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	if !strings.Contains(css, ".fui-switch + [data-hui-field-error]") {
		t.Errorf("toggleCSS missing .fui-switch + [data-hui-field-error] for live RPC form errors:\n%s", css)
	}
}
