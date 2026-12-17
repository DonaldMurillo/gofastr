package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestNumberInputRequiresName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NumberInput without Name should panic")
		}
	}()
	NumberInput(NumberInputConfig{Label: "x"})
}

func TestNumberInputRequiresLabel(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NumberInput without Label should panic")
		}
	}()
	NumberInput(NumberInputConfig{Name: "x"})
}

func TestNumberInputEmitsTypeNumber(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Value: 3}))
	if !strings.Contains(h, `type="number"`) {
		t.Errorf("expected type=number:\n%s", h)
	}
	if !strings.Contains(h, `value="3"`) {
		t.Errorf("expected initial value=3:\n%s", h)
	}
}

func TestNumberInputEmitsStepperButtons(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Step: 5}))
	// The hooks the headless-controls module resolves the input by,
	// one per button; the step size the module reads off the input's
	// own step attribute, so the two can never disagree.
	if !strings.Contains(h, `data-hui-number-input-decrement=""`) {
		t.Errorf("expected the decrement hook on the minus button:\n%s", h)
	}
	if !strings.Contains(h, `data-hui-number-input-increment=""`) {
		t.Errorf("expected the increment hook on the plus button:\n%s", h)
	}
	if !strings.Contains(h, `data-hui-number-input-for="qty"`) {
		t.Errorf("expected data-hui-number-input-for=qty on buttons:\n%s", h)
	}
	if !strings.Contains(h, `step="5"`) {
		t.Errorf("expected the configured step on the input the module reads:\n%s", h)
	}
}

func TestNumberInputEmitsMinMaxWhenSet(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Min: 1, Max: 99, Value: 5}))
	if !strings.Contains(h, `min="1"`) {
		t.Errorf("expected min=1:\n%s", h)
	}
	if !strings.Contains(h, `max="99"`) {
		t.Errorf("expected max=99:\n%s", h)
	}
}

func TestNumberInputErrorState(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{
		Name: "qty", Label: "Quantity", Error: "Out of range",
	}))
	if !strings.Contains(h, "is-error") {
		t.Errorf("Error state should add .is-error class:\n%s", h)
	}
	if !strings.Contains(h, `aria-invalid="true"`) {
		t.Errorf("Error state should mark input aria-invalid:\n%s", h)
	}
	if !strings.Contains(h, "Out of range") {
		t.Errorf("Error message should render:\n%s", h)
	}
}

func TestNumberInputAccessibleLabelOnButtons(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity"}))
	if !strings.Contains(h, `aria-label="Decrement Quantity"`) {
		t.Errorf("− button should have aria-label=Decrement <Label>:\n%s", h)
	}
	if !strings.Contains(h, `aria-label="Increment Quantity"`) {
		t.Errorf("+ button should have aria-label=Increment <Label>:\n%s", h)
	}
}

// extraAttrsOpeningTag returns the opening tag of the first <tag>
// element in h, attributes included. ExtraAttrs-contract tests pin
// where extras land by inspecting that element.
func extraAttrsOpeningTag(t *testing.T, h string, tag string) string {
	t.Helper()
	i := strings.Index(h, "<"+tag)
	if i < 0 {
		t.Fatalf("no <%s> element in output:\n%s", tag, h)
	}
	end := strings.Index(h[i:], ">")
	if end < 0 {
		t.Fatalf("unterminated <%s> element:\n%s", tag, h)
	}
	return h[i : i+end+1]
}

// rootOpeningTag returns h through its first ">": the root element's
// opening tag, attributes included.
func rootOpeningTag(t *testing.T, h string) string {
	t.Helper()
	end := strings.Index(h, ">")
	if end < 0 {
		t.Fatalf("unterminated root element:\n%s", h)
	}
	return h[:end+1]
}

// wantRootHook proves an ExtraAttrs data-test hook lands on the root
// opening tag; label names the root in the failure message.
func wantRootHook(t *testing.T, h string, label string) {
	t.Helper()
	root := rootOpeningTag(t, h)
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("%s missing data-test:\n%s", label, root)
	}
}

// ExtraAttrs land on the <input> but never override what the component
// owns (#262): step/value/min/max (and the other owned keys) keep their
// framework values; class/id/data-cui-* case-variants are dropped.
func TestNumberInputExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{
		Name: "qty", Label: "Quantity", Min: 1, Max: 9, Step: 2, Value: 4, Class: "mine",
		ExtraAttrs: map[string]string{
			"data-test": "hook", "step": "evil", "Class": "evil", "data-cui-comp": "spoof",
		},
	}))
	// Extras land on the root and the input's own attributes cannot
	// be reached by them: the sanitiser drops every key the component
	// owns and every forged hook, wherever the caller spelled it.
	root := h[:strings.Index(h, ">")+1]
	for _, banned := range []string{"evil", "spoof"} {
		if strings.Contains(h, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, h)
		}
	}
	for _, want := range []string{
		`data-test="hook"`, `type="number"`, `name="qty"`, `step="2"`, `value="4"`,
		`min="1"`, `max="9"`, `class="fui-number-input__input`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q:\n%s", want, h)
		}
	}
	if !strings.Contains(root, `class="fui-number-input mine"`) {
		t.Errorf("wrapper class should stay framework+caller:\n%s", root)
	}
}

// A configured ID lands on the <input> once. The wrapper used to carry
// it too, so getElementById — the stepper module's own lookup, and any
// page script's — answered the wrapper (#460).
func TestNumberInputIDIsOnTheInputOnly(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{ID: "size", Name: "size", Label: "Size (px)", Value: 300}))
	if n := strings.Count(h, `id="size"`); n != 1 {
		t.Errorf("id=\"size\" appears %d times, want once:\n%s", n, h)
	}
	input := h[strings.Index(h, "<input "):]
	input = input[:strings.Index(input, ">")+1]
	if !strings.Contains(input, `id="size"`) {
		t.Errorf("the id should be on the input, got %s", input)
	}
}

func TestNumberInputCSSInvalidAndDisabled(t *testing.T) {
	css := numberInputCSS(style.Theme{})
	for _, want := range []string{
		`.fui-number-input__row:has(> .fui-number-input__input:is(:user-invalid, [aria-invalid="true"]))`,
		`.fui-number-input__row:has(> .fui-number-input__input:disabled)`,
		`background: var(--color-surface-soft, #F4F4F5);`,
		`.fui-number-input__input:disabled`,
		`color: var(--color-text-muted, #52525B);`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("numberInputCSS missing %q:\n%s", want, css)
		}
	}
}
