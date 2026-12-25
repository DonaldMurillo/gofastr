package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func TestFormRequiresAction(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	Form(FormConfig{})
	t.Fatal("expected panic without Action")
}

// An action the anchor policy refuses used to be substituted with "#",
// shipping a form whose submit went nowhere. The refusal is the
// contract now: a dangerous action is a programming error, said at
// render.
func TestFormRefusesAnUnsafeAction(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected a panic for a javascript: action")
		}
	}()
	Form(FormConfig{Action: "javascript:alert(1)"})
}

// A small builder the tests share: a field whose control carries the
// wiring the field hands it.
func testControl(name string) func(headless.FieldControl) render.HTML {
	return func(c headless.FieldControl) render.HTML {
		return Control(ControlConfig{Field: c, Type: "text", Name: name})
	}
}

func TestFormRendersDefaultsAndSubmitButton(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x"},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")}),
	))
	for _, want := range []string{
		`<form`, `action="/x"`, `method="POST"`, `fui-form__body`,
		`fui-form__actions`, `>Save<`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

// Multipart passes through to the form element; the default form sends
// no enctype, so the browser's urlencoded default stands.
func TestFormMultipartSetsEnctype(t *testing.T) {
	t.Parallel()
	const enc = `enctype="multipart/form-data"`
	if h := string(Form(FormConfig{Action: "/x", Multipart: true})); !strings.Contains(h, enc) {
		t.Errorf("Multipart form missing %s: %s", enc, h)
	}
	if h := string(Form(FormConfig{Action: "/x"})); strings.Contains(h, "enctype") {
		t.Errorf("default form carries an enctype: %s", h)
	}
}

func TestFormErrorsRenderTheSummary(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/x",
		ID:     "f",
		Errors: FieldErrors{"e": "Invalid email"},
	},
		FormFieldFor(FieldErrors{"e": "Invalid email"}, "e",
			FormFieldConfig{Label: "Email", For: "e", Input: testControl("e")}),
	))
	for _, want := range []string{
		// The form is marked so the behaviour module moves focus to
		// the summary after a failed submit.
		`data-hui-form-errors`,
		// The summary's id is derived from the form's.
		`id="f-errors"`,
		// Focusable by script, never a tab stop.
		`tabindex="-1"`, `role="alert"`,
		"Invalid email",
		// The per-field error reaches the field too.
		`aria-invalid="true"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

// A form rendering errors without an id has no way to derive a stable
// summary id; two such forms on one page would share a title id. The
// panic names the config field.
func TestFormErrorsRequireAnID(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic for Errors without ID")
		}
		if !strings.Contains(string(r.(string)), "FormConfig.ID") {
			t.Fatalf("panic should name FormConfig.ID, got: %v", r)
		}
	}()
	Form(FormConfig{Action: "/x", Errors: FieldErrors{"e": "bad"}})
}

// Two errored forms on one page keep distinct summary ids — the whole
// reason the id is required.
func TestTwoErroredFormsKeepDistinctSummaryIDs(t *testing.T) {
	t.Parallel()
	a := string(Form(FormConfig{Action: "/x", ID: "form-a", Errors: FieldErrors{"e": "a"}}))
	b := string(Form(FormConfig{Action: "/x", ID: "form-b", Errors: FieldErrors{"e": "b"}}))
	if !strings.Contains(a, `id="form-a-errors"`) || !strings.Contains(b, `id="form-b-errors"`) {
		t.Errorf("summary ids should be derived from each form's id:\n%s\n%s", a, b)
	}
	if strings.Contains(a, "form-b-errors") || strings.Contains(b, "form-a-errors") {
		t.Errorf("each form should carry only its own summary id")
	}
}

// The summary's general sentence (FormConfig.Summary) renders as a text
// row, after the field errors: it belongs to no field, so it links to
// nothing.
func TestFormSummaryGeneralRowRendersAsText(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/x", ID: "f",
		Errors:  FieldErrors{"e": "Invalid"},
		Summary: "Those credentials do not match.",
	}))
	if !strings.Contains(h, "Those credentials do not match.") {
		t.Errorf("the general summary sentence is missing:\n%s", h)
	}
	// The general row must not be a link: there is no field to link to.
	if strings.Contains(h, `href="#">Those credentials`) {
		t.Errorf("the general sentence rendered as an anchor:\n%s", h)
	}
}

func TestFormFieldForPullsErrorByName(t *testing.T) {
	t.Parallel()
	errs := FieldErrors{"n": "Required"}
	h := string(FormFieldFor(errs, "n",
		FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")}))
	if !strings.Contains(h, `aria-invalid="true"`) || !strings.Contains(h, "Required") {
		t.Errorf("expected error wired in: %s", h)
	}
}

func TestFormFieldForNoErrorWhenNotInMap(t *testing.T) {
	t.Parallel()
	errs := FieldErrors{"other": "X"}
	h := string(FormFieldFor(errs, "n",
		FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")}))
	if strings.Contains(h, `aria-invalid="true"`) {
		t.Errorf("expected no invalid state, got: %s", h)
	}
}

func TestValidationSummaryRendersErrors(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID: "sum",
		Errors: FieldErrors{
			"email": "Invalid email",
			"name":  "Required",
		},
	}))
	for _, want := range []string{
		"fui-validation-summary",
		`role="alert"`,
		"Please fix the following errors:",
		"email: Invalid email",
		"name: Required",
		`href="#email"`,
		`href="#name"`,
		"<ul",
		"<li",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

func TestValidationSummaryLinksMeetTouchTargetFloor(t *testing.T) {
	t.Parallel()
	css := validationSummaryCSS(style.Theme{})
	for _, want := range []string{"display: inline-flex", "min-block-size: var(--ui-validation-summary-link-min-height, 24px)"} {
		if !strings.Contains(css, want) {
			t.Errorf("ValidationSummary CSS missing %q", want)
		}
	}
}

func TestValidationSummaryWithFieldLabels(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID:          "sum",
		Errors:      FieldErrors{"email": "Invalid"},
		FieldLabels: map[string]string{"email": "Email Address"},
	}))
	if !strings.Contains(h, "Email Address: Invalid") {
		t.Errorf("expected label to be used: %s", h)
	}
}

func TestValidationSummaryEmptyErrors(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID: "sum", Errors: FieldErrors{},
	}))
	if h != "" {
		t.Errorf("empty errors should render nothing, got: %s", h)
	}
}

func TestValidationSummaryURLEncodesFieldName(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID: "sum", Errors: FieldErrors{"user[email]": "Invalid"},
	}))
	if !strings.Contains(h, `href="#user[email]"`) {
		t.Errorf("href should contain raw field name for anchor link, got: %s", h)
	}
	if strings.Contains(h, "user%5Bemail%5D") {
		t.Errorf("href should NOT be URL-encoded (it's a fragment, not a URL path), got: %s", h)
	}
}

// A-2: ValidationSummary must support FieldIDs map so anchor links
// point to actual input element IDs (which may differ from FieldErrors keys).
func TestValidationSummaryUsesFieldIDs(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID:       "sum",
		Errors:   FieldErrors{"val-name": "Name is required"},
		FieldIDs: map[string]string{"val-name": "f-name"},
	}))
	if !strings.Contains(h, `href="#f-name"`) {
		t.Errorf("expected href to use FieldID f-name, not the map key val-name:\n%s", h)
	}
}

// A-2: Without FieldIDs, fallback to the map key (backward compatible).
func TestValidationSummaryFallsBackToKeyWithoutFieldIDs(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID: "sum", Errors: FieldErrors{"email": "Invalid"},
	}))
	if !strings.Contains(h, `href="#email"`) {
		t.Errorf("expected href to fallback to key email:\n%s", h)
	}
}

// An error whose field has no known id renders as text, not as an
// anchor to nothing. The admin battery's shape: errors keyed by field
// name, controls carrying f_<name> ids — a miss in the map means the
// link would point nowhere.
func TestValidationSummaryUnknownFieldRendersAsText(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID:       "sum",
		Errors:   FieldErrors{"mystery": "No control has this name"},
		FieldIDs: map[string]string{"email": "f-email"},
	}))
	if !strings.Contains(h, "No control has this name") {
		t.Errorf("the message is missing:\n%s", h)
	}
	if strings.Contains(h, "<a") {
		t.Errorf("an unknown field must not render as a link:\n%s", h)
	}
}

func TestValidationSummarySafeWithSpecialChars(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{
		ID:     "sum",
		Errors: FieldErrors{"x": "<script>alert(1)</script> & \"quotes\""},
	}))
	if strings.Contains(h, "<script>") {
		t.Errorf("script not escaped: %s", h)
	}
	if !strings.Contains(h, "&lt;script&gt;") {
		t.Errorf("expected escaped script: %s", h)
	}
}

// D-1: Form Method must be GET or POST. Anything else silently produces
// invalid HTML that browsers treat as GET, potentially exposing sensitive data.
func TestFormPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	Form(FormConfig{Action: "/x", Method: "DELETE"})
	t.Fatal("expected panic on invalid method")
}

func TestFormCustomMethodAndSubmitLabel(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", Method: "GET", SubmitLabel: "Go"},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	if !strings.Contains(h, `method="GET"`) || !strings.Contains(h, ">Go<") {
		t.Errorf("expected custom method and label: %s", h)
	}
	if !strings.Contains(h, `data-cui-spa=""`) {
		t.Errorf("GET form should emit data-cui-spa by default for zero-reload SPA navigation: %s", h)
	}
}

func TestFormSPADefaultsAndOptOut(t *testing.T) {
	t.Parallel()
	// GET with NativeSubmit opts out of data-cui-spa.
	nativeGet := string(Form(FormConfig{Action: "/x", Method: "GET", NativeSubmit: true}))
	if strings.Contains(nativeGet, `data-cui-spa`) {
		t.Errorf("NativeSubmit GET form should omit data-cui-spa: %s", nativeGet)
	}
	// Plain POST stays native by default (preserves auth/redirect contract).
	plainPost := string(Form(FormConfig{Action: "/login", Method: "POST"}))
	if strings.Contains(plainPost, `data-cui-spa`) {
		t.Errorf("plain POST form should stay native unless SPA is set: %s", plainPost)
	}
	// POST with SPA: true opts into data-cui-spa.
	spaPost := string(Form(FormConfig{Action: "/save", Method: "POST", SPA: true}))
	if !strings.Contains(spaPost, `data-cui-spa=""`) {
		t.Errorf("SPA POST form should emit data-cui-spa: %s", spaPost)
	}
	// Contradictory SPA + NativeSubmit panics.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected panic when both SPA and NativeSubmit are set")
			}
		}()
		Form(FormConfig{Action: "/x", SPA: true, NativeSubmit: true})
	}()
}

// TestFormAutoStampsCSRFInput pins V3 #6: a POST form rendered with a
// Ctx that carries a CSRF token auto-embeds the hidden _csrf input as
// the first child, so callers don't have to remember it (and don't
// 403 the moment they forget).
func TestFormAutoStampsCSRFInput(t *testing.T) {
	t.Parallel()
	ctx, token := ctxWithCSRFToken(t)
	h := string(Form(FormConfig{Action: "/x", Ctx: ctx},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	want := `<input type="hidden" name="_csrf" value="m1.`
	if !strings.Contains(h, want) {
		t.Errorf("missing masked CSRF hidden input %q in: %s", want, h)
	}
	if strings.Contains(h, token) {
		t.Errorf("form rendered the raw CSRF token, want it masked: %s", h)
	}
	// The token input is the FIRST child of the body, before the fields.
	body := strings.Index(h, `fui-form__body`)
	csrf := strings.Index(h, want)
	if body == -1 || csrf < body {
		t.Errorf("CSRF input should be inside the body before the fields: %s", h)
	}
}

// TestFormCSRFOmittedWithoutCtx guards backward compat: forms rendered
// without Ctx (legacy callers) emit no hidden input, same as today.
func TestFormCSRFOmittedWithoutCtx(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x"},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	if strings.Contains(h, "_csrf") {
		t.Errorf("CSRF input without Ctx: %s", h)
	}
}

// TestFormCSRFOmittedOnGET pins that GET forms never get a CSRF input
// they aren't behind CSRF middleware (safe method), and a hidden
// input in a search form would surface the token in URLs.
func TestFormCSRFOmittedOnGET(t *testing.T) {
	t.Parallel()
	ctx, _ := ctxWithCSRFToken(t)
	h := string(Form(FormConfig{Action: "/x", Method: "GET", Ctx: ctx},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	if strings.Contains(h, "_csrf") {
		t.Errorf("CSRF input on GET form: %s", h)
	}
}

// TestFormCSRFOmittedWhenNoTokenOnCtx is the safety net for routes
// that don't sit behind CSRF middleware: Form must not stamp an empty
// input that would break form decoding.
func TestFormCSRFOmittedWhenNoTokenOnCtx(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", Ctx: context.Background()},
		FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	if strings.Contains(h, "_csrf") {
		t.Errorf("CSRF input with no token on ctx: %s", h)
	}
}

// ctxWithCSRFToken runs the CSRF middleware once and captures the
// resulting (ctx, token) pair for use in form tests. Using the real
// middleware (rather than seeding a fake key on ctx) keeps the test
// honest about the integration contract.
func ctxWithCSRFToken(t *testing.T) (ctx context.Context, token string) {
	t.Helper()
	var got = struct {
		ctx context.Context
		tok string
	}{}
	mw := middleware.CSRF(middleware.CSRFConfig{})
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.ctx = r.Context()
		got.tok = middleware.TokenFromContext(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if got.tok == "" {
		t.Fatal("middleware did not produce a token")
	}
	return got.ctx, got.tok
}

func TestFormHideSubmitOmitsButton(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action:     "/x",
		HideSubmit: true,
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	if strings.Contains(h, "fui-form__actions") {
		t.Errorf("HideSubmit should omit submit button and actions div, got: %s", h)
	}
	if strings.Contains(h, "<button") {
		t.Errorf("HideSubmit should omit all buttons, got: %s", h)
	}
}

// ─── The request seam ─────────────────────────────────────────────
//
// Form's ExtraAttrs routes every data-cui-* and data-action-* key
// through the typed Request seam (the way Button's Action does), so
// the wiring survives headless's Safe instead of rendering a plain
// form that posts natively.

// The newsletter's shape: a POST whose 200 body lands in a signal.
func TestFormRequestNewsletterShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/__site/headless/subscribe",
		Method: "POST",
		ID:     "hl-subscribe",
		ExtraAttrs: html.MergeAttrs(html.Attrs{"novalidate": ""},
			interactive.Post("/__site/headless/subscribe").
				OnSuccess(interactive.SetSignal("hl-subscribe")).Attrs()),
	}, FormField(FormFieldConfig{Label: "Email", For: "e", Input: testControl("e")})))
	for _, want := range []string{
		`data-cui-rpc="/__site/headless/subscribe"`,
		`data-cui-rpc-method="POST"`,
		`data-cui-rpc-signal="hl-subscribe"`,
		// The native method and action stay for no script.
		`method="POST"`, `action="/__site/headless/subscribe"`,
		// novalidate is decoration and passes through.
		`novalidate`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

// The resource engine's shape: an edit form that natively POSTs but
// PUTs over RPC, then navigates.
func TestFormRequestResourcePUTShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/customers/42",
		Method: "POST",
		ExtraAttrs: interactive.Put("/api/customers/42").
			OnSuccess(interactive.Navigate("/app/customers/42")).Attrs(),
	}, FormField(FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")})))
	if !strings.Contains(h, `data-cui-rpc-method="PUT"`) {
		t.Errorf("the RPC method must be independent of the native one:\n%s", h)
	}
	if !strings.Contains(h, `data-cui-rpc-navigate="/app/customers/42"`) {
		t.Errorf("the navigate effect is missing:\n%s", h)
	}
	if !strings.Contains(h, `method="POST"`) {
		t.Errorf("the native method stays for no script:\n%s", h)
	}
}

// The generator's shape: a create form with reset and a relation
// mount. data-action-mount is refused by Safe like every data-action-*
// key — riding the seam is what keeps it rendered.
func TestFormRequestGeneratorShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/products",
		Method: "POST",
		ExtraAttrs: html.MergeAttrs(
			html.Attrs{
				"data-entity-form":  "products",
				"data-entity-mode":  "create",
				"data-action-mount": "productFormMount",
			},
			interactive.Post("/api/products").
				OnSuccess(interactive.ResetForm()).Attrs()),
	}, FormField(FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")})))
	for _, want := range []string{
		`data-cui-rpc-reset`,
		`data-action-mount="productFormMount"`,
		// The entity markers are plain data attrs and survive.
		`data-entity-form="products"`, `data-entity-mode="create"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

// A key outside the vocabulary panics, naming the key and the seam.
func TestFormRequestRefusesUnknownKeys(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic for an unknown wiring key")
		}
		msg := r.(string)
		if !strings.Contains(msg, "data-cui-rpc-body") || !strings.Contains(msg, "Request") {
			t.Fatalf("the panic should name the key and the seam, got: %v", r)
		}
	}()
	Form(FormConfig{
		Action:     "/x",
		ExtraAttrs: html.Attrs{"data-cui-rpc-body": `{"a":1}`},
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")}))
}

// The widget-effect family and the live-search pair all ride the seam.
func TestFormRequestAdmitsCloseOpenRefreshTrigger(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/x",
		ExtraAttrs: html.MergeAttrs(
			interactive.Post("/x").
				OnSuccess(interactive.CloseWidget(), interactive.ResetForm(), interactive.OpenWidget("results")).Attrs(),
			html.Attrs{
				// The refresh pair has no typed constructor; the raw
				// keys ride the seam and take their checks there.
				"data-cui-rpc-refresh":     "panel",
				"data-cui-rpc-trigger":     "input",
				"data-cui-rpc-debounce-ms": "150",
			}),
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	for _, want := range []string{
		"data-cui-rpc-close", "data-cui-rpc-reset", `data-cui-rpc-open="results"`,
		`data-cui-rpc-refresh="panel"`, `data-cui-rpc-trigger="input"`, `data-cui-rpc-debounce-ms="150"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in: %s", want, h)
		}
	}
}

// A failure that names no field is still a failure the reader has to
// see. A save refused by a guard, or a conflict, sets the general
// sentence and no field errors; gating the summary on Errors alone
// rendered nothing at all for it — the admin battery's general flash
// going silent on exactly the saves it exists for.
func TestFormRendersASummaryForAGeneralOnlyFailure(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action:  "/save",
		ID:      "settings",
		Summary: "That name is taken by another workspace.",
	}))
	for _, want := range []string{
		`id="settings-errors"`,
		"That name is taken by another workspace.",
		"data-hui-form-errors", // so focus moves to it, as with field errors
	} {
		if !strings.Contains(h, want) {
			t.Errorf("a general-only failure lost %q:\n%s", want, h)
		}
	}
}

// And a form with neither renders no summary at all, so an ordinary
// form is not decorated with an empty alert.
func TestFormWithNoErrorsAndNoSummaryRendersNoSummary(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/save", ID: "settings"}))
	if strings.Contains(h, "settings-errors") || strings.Contains(h, "data-hui-form-errors") {
		t.Errorf("a form with nothing wrong rendered a summary:\n%s", h)
	}
}

// Every text control shares the --ui-control-padding-y knob (default
// 10px) so a dense surface (a desktop window) tightens them together.
func TestControlsShareControlPaddingKnob(t *testing.T) {
	t.Parallel()
	for name, css := range map[string]string{
		"button":         buttonCSS(style.Theme{}),
		"form-field":     formFieldCSS(style.Theme{}),
		"input-group":    inputGroupCSS(style.Theme{}),
		"password-input": passwordInputCSS(style.Theme{}),
		"search-input":   searchInputCSS(style.Theme{}),
		"select":         selectCSS(style.Theme{}),
		"textarea":       textAreaCSS(style.Theme{}),
		"color-field":    colorFieldCSS(style.Theme{}),
	} {
		if !strings.Contains(css, "padding: var(--ui-control-padding-y, 10px)") {
			t.Errorf("%s CSS does not read --ui-control-padding-y", name)
		}
	}
}

// A textarea floors at the density control height like the select
// and the text inputs, so a theme that lowers the touch target (the
// desktop theme's 24) lowers it too; a literal 44px left it taller
// than every control beside it.
func TestTextareaFloorsAtDensityHeight(t *testing.T) {
	t.Parallel()
	for name, css := range map[string]string{
		"select":   selectCSS(style.Theme{}),
		"textarea": textAreaCSS(style.Theme{}),
	} {
		if !strings.Contains(css, "min-block-size: var(--fui-density-control-h);") {
			t.Errorf("%s does not floor at --fui-density-control-h", name)
		}
	}
}

func TestFormSubmitVariant(t *testing.T) {
	t.Parallel()
	if got := string(Form(FormConfig{Action: "/x", SubmitVariant: ButtonSecondary})); !strings.Contains(got, "fui-button--secondary") || strings.Contains(got, "fui-button--primary") {
		t.Errorf("a secondary submit is not one:\n%s", got)
	}
	if got := string(Form(FormConfig{Action: "/x"})); !strings.Contains(got, "fui-button--primary") {
		t.Errorf("a submit is primary unless told otherwise:\n%s", got)
	}
}

// LeaveGuard is the record form's hook: non-empty marks the form for
// headless-leaveguard with these words, and the dialog's title and
// accept label ride beside them; empty emits none of them (a bare mark
// with no message is a different caller's shape).
func TestFormLeaveGuard(t *testing.T) {
	t.Parallel()
	guarded := string(Form(FormConfig{Action: "/x", LeaveGuard: "You have unsaved changes.",
		LeaveGuardTitle: "Discard changes?", LeaveGuardAccept: "Discard", LeaveGuardCancel: "Keep writing", LeaveGuardAnyQuery: true}))
	for _, want := range []string{
		`data-hui-leave-guard=""`,
		`data-hui-leave-guard-message="You have unsaved changes."`,
		`data-hui-leave-guard-title="Discard changes?"`,
		`data-hui-leave-guard-accept="Discard"`,
		`data-hui-leave-guard-cancel="Keep writing"`,
		`data-hui-carry=""`,
	} {
		if !strings.Contains(guarded, want) {
			t.Errorf("a guarded form is missing %s:\n%s", want, guarded)
		}
	}
	plain := string(Form(FormConfig{Action: "/x", LeaveGuardTitle: "Discard changes?", LeaveGuardAccept: "Discard", LeaveGuardAnyQuery: true}))
	if strings.Contains(plain, "data-hui-leave-guard") || strings.Contains(plain, "data-hui-carry") {
		t.Errorf("an unguarded form must carry no guard:\n%s", plain)
	}
	bare := string(Form(FormConfig{Action: "/x", LeaveGuard: "You have unsaved changes."}))
	if strings.Contains(bare, "data-hui-leave-guard-title") || strings.Contains(bare, "data-hui-leave-guard-accept") || strings.Contains(bare, "data-hui-carry") {
		t.Errorf("an empty title or accept must be left to the dialog's own, and the query counts unless told otherwise:\n%s", bare)
	}
}

// A form's RPC success toast rides the typed Request seam (ExtraAttrs
// would be decoration, and headless refuses unknown wiring keys), so a
// save that navigates away can still say "Saved" before it goes.
func TestFormCarriesRPCSuccessToast(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/things",
		ExtraAttrs: interactive.Post("/api/things").
			OnSuccessToast("Saved.").
			OnSuccess(interactive.Navigate("/things")).
			Attrs(),
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	for _, want := range []string{
		`data-cui-rpc="/api/things"`,
		`data-cui-rpc-success-toast="Saved."`,
		`data-cui-rpc-navigate="/things"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in:\n%s", want, h)
		}
	}
}

func TestFormNativeSubmitRejectsSPAAttribute(t *testing.T) {
	t.Parallel()
	for _, attr := range []string{"data-cui-spa", "Data-CuI-SpA"} {
		assertPanics(t, attr, func() {
			Form(FormConfig{Action: "/x", Method: "GET", NativeSubmit: true, ExtraAttrs: html.Attrs{attr: ""}})
		})
	}
}
