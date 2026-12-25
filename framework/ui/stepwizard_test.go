package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func TestStepWizardRequiresAtLeastOneStep(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	StepWizard(StepWizardConfig{Action: "/wiz"})
	t.Fatal("expected panic without Steps")
}

func TestStepWizardRequiresAction(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}})
	t.Fatal("expected panic without Action")
}

func TestStepWizardRejectsOutOfRangeCurrentStep(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	StepWizard(StepWizardConfig{
		Steps:       []StepWizardStep{{Heading: "A"}},
		Action:      "/wiz",
		CurrentStep: 5,
	})
	t.Fatal("expected panic for out-of-range CurrentStep")
}

func TestStepWizardRendersSingleStep(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "name", ID: "name"})
	h := string(StepWizard(StepWizardConfig{
		Steps: []StepWizardStep{
			{Heading: "Personal Info", Description: "Enter your details", Fields: []render.HTML{in}},
		},
		Action: "/wiz",
	}))
	for _, want := range []string{
		`data-cui-comp="ui-step-wizard"`,
		`action="/wiz"`,
		`method="POST"`,
		"fui-step-wizard__indicator",
		`data-state="current"`,
		"Personal Info",
		"Enter your details",
		"fui-step-wizard__actions",
		`name="wizard_action"`,
		`value="next"`,
		">Submit<",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in:\n%s", want, h)
		}
	}
	// Single step should NOT have a Back button.
	if strings.Contains(h, ">Back<") {
		t.Error("single step should not have a Back button")
	}
}

func TestStepWizardRendersMultiStepWithNavigation(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	in3 := html.Input(html.InputConfig{Type: "text", Name: "n3", ID: "n3"})
	h := string(StepWizard(StepWizardConfig{
		Steps: []StepWizardStep{
			{Heading: "Step 1", Fields: []render.HTML{in1}},
			{Heading: "Step 2", Fields: []render.HTML{in2}},
			{Heading: "Step 3", Fields: []render.HTML{in3}},
		},
		CurrentStep: 1,
		Action:      "/wiz",
	}))
	for _, want := range []string{
		`data-state="current"`,
		`data-state="done"`,
		">Continue<",
		">Back<",
		`name="wizard_action"`,
		"Step 2",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in:\n%s", want, h)
		}
	}
	// Back is the subdued control and Continue/Submit the step's one
	// weighted action: the back button wears the wizard's own back
	// class, and no other button may (a wizard step with two equally
	// filled primary buttons loses its hierarchy).
	backAt := strings.Index(h, `value="back"`)
	if backAt < 0 {
		t.Fatalf("no back button in:\n%s", h)
	}
	tagStart := strings.LastIndex(h[:backAt], "<button")
	if !strings.Contains(h[tagStart:backAt], "fui-step-wizard__back") {
		t.Errorf("the Back button is not the subdued control:\n%s", h[tagStart:backAt])
	}
	if n := strings.Count(h, "fui-step-wizard__back"); n != 1 {
		t.Errorf("fui-step-wizard__back appears %d times, want exactly once:\n%s", n, h)
	}
}

func TestStepWizardSecondStepShowsBackAndSubmit(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	h := string(StepWizard(StepWizardConfig{
		Steps: []StepWizardStep{
			{Heading: "A", Fields: []render.HTML{in}},
			{Heading: "B", Fields: []render.HTML{in}},
		},
		CurrentStep: 1,
		Action:      "/wiz",
	}))
	if !strings.Contains(h, ">Submit<") {
		t.Error("last step should show Submit, not Continue")
	}
	if !strings.Contains(h, ">Back<") {
		t.Error("step > 0 should show Back button")
	}
}

func TestStepWizardCustomMethod(t *testing.T) {
	t.Parallel()
	h := string(StepWizard(StepWizardConfig{
		Steps:  []StepWizardStep{{Heading: "A"}},
		Action: "/wiz",
		Method: "GET",
	}))
	if !strings.Contains(h, `method="GET"`) {
		t.Errorf("expected method=GET, got: %s", h)
	}
}

func TestStepWizardHiddenFields(t *testing.T) {
	t.Parallel()
	h := string(StepWizard(StepWizardConfig{
		Steps:        []StepWizardStep{{Heading: "A"}},
		Action:       "/wiz",
		HiddenFields: []render.HTML{render.Tag("input", map[string]string{"type": "hidden", "name": "token", "value": "abc"})},
	}))
	if !strings.Contains(h, `name="token"`) {
		t.Errorf("hidden field should be rendered, got: %s", h)
	}
}

func TestStepWizardCustomClass(t *testing.T) {
	t.Parallel()
	h := string(StepWizard(StepWizardConfig{
		Steps:  []StepWizardStep{{Heading: "A"}},
		Action: "/wiz",
		Class:  "extra",
	}))
	if !strings.Contains(h, "fui-step-wizard extra") {
		t.Errorf("expected custom class, got: %s", h)
	}
}

func TestStepWizardCurrentStepHasAriaCurrent(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	h := string(StepWizard(StepWizardConfig{
		Steps: []StepWizardStep{
			{Heading: "Step 1", Fields: []render.HTML{in1}},
			{Heading: "Step 2", Fields: []render.HTML{in2}},
		},
		CurrentStep: 1,
		Action:      "/wiz",
	}))
	if !strings.Contains(h, `aria-current="step"`) {
		t.Errorf("current step dot should have aria-current=step, got:\n%s", h)
	}
	// Ensure aria-current appears on the is-current dot, not the is-completed dot.
	// Count occurrences: must be exactly 1.
	count := strings.Count(h, `aria-current="step"`)
	if count != 1 {
		t.Errorf("expected exactly 1 aria-current=step, got %d", count)
	}
}

// StepWizard must validate Method: rejects non-GET/POST.
func TestStepWizardPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("StepWizard with invalid Method should panic")
		}
	}()
	StepWizard(StepWizardConfig{
		Steps:       []StepWizardStep{{Heading: "A"}, {Heading: "B"}},
		CurrentStep: 0,
		Action:      "/wizard",
		Method:      "DELETE",
	})
}

func TestStepWizardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StepWizard(StepWizardConfig{
		Steps:      []StepWizardStep{{Heading: "A"}},
		Action:     "/wizard",
		ExtraAttrs: map[string]string{"data-test": "hook", "action": "javascript:alert(1)"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("form missing data-test:\n%s", root)
	}
	if !strings.Contains(root, `action="/wizard"`) {
		t.Errorf("owned action must win over ExtraAttrs:\n%s", root)
	}
	if !strings.Contains(root, `data-cui-comp="ui-step-wizard"`) {
		t.Errorf("comp marker lost:\n%s", root)
	}
}

// Errors renders the same ValidationSummary ui.Form renders, between
// the indicator and the step's fields, and marks the form so the
// behaviour module moves focus to the summary after a failed submit.
func TestStepWizardRendersValidationSummaryForErrors(t *testing.T) {
	t.Parallel()
	h := StepWizard(StepWizardConfig{
		Action:      "/wiz",
		CurrentStep: 0,
		ID:          "wiz-form",
		Errors:      FieldErrors{"name": "Your full name is required."},
		FieldLabels: map[string]string{"name": "Full name"},
		Steps:       []StepWizardStep{{Heading: "A"}},
	})
	s := string(h)
	for _, want := range []string{
		`data-hui-form-errors`,
		`id="wiz-form-errors"`,
		`href="#name"`,
		"Full name: Your full name is required.",
		`id="wiz-form"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("StepWizard with Errors missing %q:\n%s", want, s)
		}
	}
	// The summary sits between the indicator and the step content:
	// indicator < summary < heading.
	indAt := classTokenIndex(s, "fui-step-wizard__indicator")
	sumAt := strings.Index(s, `id="wiz-form-errors"`)
	headingAt := classTokenIndex(s, "fui-step-wizard__heading")
	if indAt == -1 || sumAt == -1 || headingAt == -1 {
		t.Fatalf("indicator, summary or heading missing (%d/%d/%d):\n%s", indAt, sumAt, headingAt, s)
	}
	if !(indAt < sumAt && sumAt < headingAt) {
		t.Errorf("the summary is not between the indicator and the step content:\n%s", s)
	}
	// No errors, no mark: an unmarked form would be focused by a
	// module that has nothing to announce.
	clean := string(StepWizard(StepWizardConfig{Action: "/wiz", ID: "wiz-form",
		Steps: []StepWizardStep{{Heading: "A"}}}))
	if strings.Contains(clean, "data-hui-form-errors") || classTokenPresent(clean, "fui-validation-summary") {
		t.Errorf("a clean wizard carries the error surface anyway:\n%s", clean)
	}
}

// The same refusal ui.Form applies: a summary with no ID to derive
// its own id from is a render-time programming error.
// Both operands of the guard, because a summary rendered from either
// one derives its id from the wizard's: dropping the Summary operand
// would let two general-only wizards on a page share a title id, and
// a test that only exercises Errors would stay green through it.
func TestStepWizardErrorsRequireID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  StepWizardConfig
	}{
		{"errors without an id", StepWizardConfig{
			Action:      "/wiz",
			CurrentStep: 0,
			Errors:      FieldErrors{"name": "required"},
			Steps:       []StepWizardStep{{Heading: "A"}},
		}},
		{"a general summary without an id", StepWizardConfig{
			Action:      "/wiz",
			CurrentStep: 0,
			Summary:     "That plan is no longer available.",
			Steps:       []StepWizardStep{{Heading: "A"}},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected a panic naming StepWizardConfig.ID")
				}
				if msg, _ := r.(string); !strings.Contains(msg, "ID") {
					t.Errorf("panic %q does not name the field to set", msg)
				}
			}()
			StepWizard(c.cfg)
		})
	}
}

func TestStepWizardSPADefaultsAndCSRF(t *testing.T) {
	t.Parallel()
	steps := []StepWizardStep{{Heading: "Step 1"}}
	getHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Method: "GET"}))
	if !strings.Contains(getHTML, "data-cui-spa") {
		t.Errorf("GET StepWizard should emit data-cui-spa by default:\n%s", getHTML)
	}
	nativeHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Method: "GET", NativeSubmit: true}))
	if strings.Contains(nativeHTML, "data-cui-spa") {
		t.Errorf("GET StepWizard with NativeSubmit should omit data-cui-spa:\n%s", nativeHTML)
	}
	postHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz"}))
	if strings.Contains(postHTML, "data-cui-spa") {
		t.Errorf("POST StepWizard should omit data-cui-spa by default:\n%s", postHTML)
	}
	postSPA := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", SPA: true}))
	if !strings.Contains(postSPA, "data-cui-spa") {
		t.Errorf("POST StepWizard with SPA=true should emit data-cui-spa:\n%s", postSPA)
	}
	islandHTML := string(StepWizard(StepWizardConfig{
		Steps:  steps,
		Action: "/wiz",
		Method: "GET",
		Island: headless.Island{Endpoint: "/island/wiz", Signal: "wiz"},
	}))
	if strings.Contains(islandHTML, "data-cui-spa") {
		t.Errorf("StepWizard with Island should not also emit data-cui-spa:\n%s", islandHTML)
	}
	ctx, rawToken := ctxWithCSRFToken(t)
	csrfHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Ctx: ctx}))
	if !strings.Contains(csrfHTML, `name="_csrf"`) {
		t.Errorf("POST StepWizard with CSRF Ctx should emit hidden _csrf input:\n%s", csrfHTML)
	}
	if strings.Contains(csrfHTML, rawToken) {
		t.Errorf("POST StepWizard rendered the raw CSRF token instead of masked:\n%s", csrfHTML)
	}
	css := stepWizardCSS(style.Theme{})
	if !strings.Contains(css, "min-block-size: var(--spacing-touch-target, 44px)") {
		t.Errorf("stepWizardCSS missing coarse-pointer/mobile 44px touch target floor:\n%s", css)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("StepWizard with both SPA and NativeSubmit must panic")
			}
		}()
		StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", SPA: true, NativeSubmit: true})
	}()
}
