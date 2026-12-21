package main

// =============================================================================
// Wizard demo, /forms/wizard.
//
// A 3-step ui.StepWizard with a real server round trip. GET renders the
// registered screen in the site layout. POST to the same path is
// wizardDemoPost: with the runtime on the page the wizard's Island makes
// each submit an RPC whose answer is the re-rendered region; without it
// the native POST is answered with the whole page through
// UIHost.RenderScreen. Entered values travel in the form body as hidden
// fields, never in the URL, and the server keeps none of them.
// =============================================================================

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	wizardDemoPath = "/forms/wizard"
	// wizardDemoSignal names the region an island answer replaces.
	wizardDemoSignal = "wizard-demo"
	// wizardDemoStepCount is how many steps the demo has; the flow and
	// the completeness check read the same number.
	wizardDemoStepCount = 3
)

// wizardDemoFields lists every input the wizard collects across its three
// steps. A field not on the current step rides forward as a hidden input.
var wizardDemoFields = []string{
	"wd-name", "wd-email", "wd-theme", "wd-comments",
}

// wizardDemoLabels are the reader's words for each field, used by the
// validation summary and the confirmation.
var wizardDemoLabels = map[string]string{
	"wd-name":     "Full name",
	"wd-email":    "Email",
	"wd-theme":    "Theme",
	"wd-comments": "Comments",
}

// wizardDemoState is one render of the wizard region: the step on screen,
// the values carried so far, the failed step's errors, and whether the
// final submit was accepted.
type wizardDemoState struct {
	Step   int
	Values url.Values
	Errors ui.FieldErrors
	Done   bool
}

// wizardDemoInput is what one POST says: the step it was sent from, the
// button pressed and the values the form carried.
type wizardDemoInput struct {
	Step   int
	Action string
	Values url.Values
}

// wizardDemoIslandBody is the island RPC's JSON body: the runtime sends
// every named control of the form, the pressed button included.
type wizardDemoIslandBody struct {
	Name     string `json:"wd-name"`
	Email    string `json:"wd-email"`
	Theme    string `json:"wd-theme"`
	Comments string `json:"wd-comments"`
	Action   string `json:"wizard_action"`
	Step     string `json:"_step"`
}

// WizardDemoScreen is the page at /forms/wizard. The registered zero
// value renders step one; wizardDemoPost renders it with a POST's state.
type WizardDemoScreen struct {
	State wizardDemoState
}

func (*WizardDemoScreen) ScreenTitle(ctx context.Context) string { return "Wizard demo" }

func (*WizardDemoScreen) ScreenDescription(ctx context.Context) string {
	return "A three-step StepWizard that validates each step on the server, swaps in place with script and posts whole pages without it."
}

func (*WizardDemoScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *WizardDemoScreen) Render() render.HTML { return s.render(context.Background()) }

func (s *WizardDemoScreen) RenderCtx(ctx context.Context) render.HTML { return s.render(ctx) }

func (s *WizardDemoScreen) render(ctx context.Context) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage}, ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    "Wizard demo",
			Subtitle: "Each Continue posts the step to the server, which checks it and answers with the next one. Turn script off and the same form posts whole pages.",
		}),
		wizardDemoRegion(ctx, s.State),
	))
}

// wizardDemoRegion is the signal-bound region the island answer replaces.
func wizardDemoRegion(ctx context.Context, state wizardDemoState) render.HTML {
	return interactive.BindHTML(
		html.Div(html.DivConfig{ID: "wd-region"}, wizardDemoRegionBody(ctx, state)),
		wizardDemoSignal)
}

// wizardDemoRegionBody is the region's content: the wizard at its step,
// or the confirmation once the final submit is accepted.
func wizardDemoRegionBody(ctx context.Context, state wizardDemoState) render.HTML {
	if state.Done {
		return wizardDemoConfirmation(state.Values)
	}
	values := state.Values
	if values == nil {
		values = url.Values{}
	}
	return ui.StepWizard(ui.StepWizardConfig{
		Action:       wizardDemoPath,
		Method:       "POST",
		CurrentStep:  state.Step,
		HiddenFields: wizardDemoHiddenCarry(state.Step, values),
		Steps:        wizardDemoSteps(values, state.Errors),
		Island:       headless.Island{Endpoint: wizardDemoPath, Signal: wizardDemoSignal},
		// The server owns validation, so the form is novalidate: a
		// browser bubble on an untouched step would stop the flow the
		// demo exists to show.
		ExtraAttrs: html.Attrs{"novalidate": ""},
		// The control ids equal the field names, so the summary's links
		// need no FieldIDs map.
		ID:          "wd-form",
		Errors:      state.Errors,
		FieldLabels: map[string]string{"wd-name": wizardDemoLabels["wd-name"], "wd-email": wizardDemoLabels["wd-email"]},
		FieldOrder:  []string{"wd-name", "wd-email"},
		Ctx:         ctx,
	})
}

// wizardDemoPost answers POST /forms/wizard. A JSON body is the island
// RPC and gets the region's HTML; any other body is the native POST and
// gets the whole page through the host's document pipeline. Neither
// answer is cached, since both echo what the reader typed.
func wizardDemoPost(host *uihost.UIHost) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		island := strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
		// A sitemap-listed public form must not buffer an attacker-chosen
		// body; 4 KiB covers four short fields.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var in wizardDemoInput
		var ok bool
		if island {
			in, ok = wizardDemoReadJSON(w, r)
		} else {
			in, ok = wizardDemoReadForm(w, r)
		}
		if !ok {
			return
		}
		state := wizardDemoNext(in)
		if island {
			w.Header().Set("Cache-Control", "no-store")
			render.RespondHTML(w, wizardDemoRegionBody(r.Context(), state))
			return
		}
		host.RenderScreen(w, r, &WizardDemoScreen{State: state}, uihost.ScreenResponse{CacheControl: "no-store"})
	}
}

func wizardDemoReadForm(w http.ResponseWriter, r *http.Request) (wizardDemoInput, bool) {
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return wizardDemoInput{}, false
		}
		http.Error(w, "invalid form", http.StatusBadRequest)
		return wizardDemoInput{}, false
	}
	values := url.Values{}
	for _, name := range wizardDemoFields {
		if v := r.PostForm.Get(name); v != "" {
			values.Set(name, v)
		}
	}
	return wizardDemoInput{
		Step:   wizardDemoAtoi(r.PostForm.Get("_step")),
		Action: r.PostForm.Get("wizard_action"),
		Values: values,
	}, true
}

func wizardDemoReadJSON(w http.ResponseWriter, r *http.Request) (wizardDemoInput, bool) {
	var body wizardDemoIslandBody
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return wizardDemoInput{}, false
		}
		// Constant on purpose: the parse error text is request data.
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return wizardDemoInput{}, false
	}
	values := url.Values{}
	for name, v := range map[string]string{
		"wd-name": body.Name, "wd-email": body.Email,
		"wd-theme": body.Theme, "wd-comments": body.Comments,
	} {
		if v != "" {
			values.Set(name, v)
		}
	}
	return wizardDemoInput{Step: wizardDemoAtoi(body.Step), Action: body.Action, Values: values}, true
}

func wizardDemoAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// wizardDemoNext is the flow: validate the step the POST came from, then
// move forward, back, or to the confirmation.
func wizardDemoNext(in wizardDemoInput) wizardDemoState {
	state := wizardDemoState{Values: in.Values, Errors: ui.FieldErrors{}}
	switch in.Action {
	case "next":
		// A step that fails validation renders itself again.
		if errs := wizardDemoValidate(in.Step, in.Values); len(errs) > 0 {
			state.Step, state.Errors = in.Step, errs
			break
		}
		if in.Step < wizardDemoStepCount-1 {
			state.Step = in.Step + 1
			break
		}
		// Final-step Next means Submit. The step number came from the
		// client, so every required field is checked again here, and a
		// failure sends the reader to the first step that is wrong.
		if errs, bad := wizardDemoComplete(in.Values); len(errs) > 0 {
			state.Step, state.Errors = bad, errs
			break
		}
		state.Done = true
	case "back":
		state.Step = in.Step - 1
	default:
		state.Step = 0
	}
	state.Step = max(0, min(state.Step, wizardDemoStepCount-1))
	return state
}

// wizardDemoComplete validates every required field the wizard collects,
// whatever step the client says it is on, and names the first step that
// fails.
func wizardDemoComplete(values url.Values) (ui.FieldErrors, int) {
	for step := range wizardDemoStepCount {
		if errs := wizardDemoValidate(step, values); len(errs) > 0 {
			return errs, step
		}
	}
	return ui.FieldErrors{}, 0
}

// wizardDemoValidate checks the fields shown on the given step. Only step
// one has required fields.
func wizardDemoValidate(step int, values url.Values) ui.FieldErrors {
	errs := ui.FieldErrors{}
	if step != 0 {
		return errs
	}
	if strings.TrimSpace(values.Get("wd-name")) == "" {
		errs["wd-name"] = "Your full name is required."
	}
	if v := strings.TrimSpace(values.Get("wd-email")); v == "" {
		errs["wd-email"] = "Your email is required."
	} else if _, err := mail.ParseAddress(v); err != nil {
		errs["wd-email"] = "That email address does not look right."
	}
	return errs
}

// wizardDemoConfirmation shows what the server received. The demo keeps
// nothing, so this answer is the only record of the submission.
func wizardDemoConfirmation(values url.Values) render.HTML {
	items := make([]ui.DetailItem, 0, len(wizardDemoFields))
	for _, name := range wizardDemoFields {
		items = append(items, ui.DetailItem{
			Label: wizardDemoLabels[name],
			Value: render.Text(values.Get(name)),
		})
	}
	return ui.Callout(ui.CalloutConfig{
		Variant: ui.StatusSuccess,
		ID:      "wd-done",
		Title:   "Wizard submitted",
	}, ui.DetailList(ui.DetailListConfig{Items: items}))
}

// wizardDemoHiddenCarry emits hidden inputs for every field not shown on
// the current step, plus a _step marker naming the step the form is on.
func wizardDemoHiddenCarry(current int, values url.Values) []render.HTML {
	visible := map[string]bool{}
	switch current {
	case 0:
		visible["wd-name"] = true
		visible["wd-email"] = true
	case 1:
		visible["wd-theme"] = true
	case 2:
		visible["wd-comments"] = true
	}
	out := []render.HTML{}
	for _, name := range wizardDemoFields {
		if visible[name] {
			continue
		}
		if v := values.Get(name); v != "" {
			out = append(out, html.Input(html.InputConfig{Type: "hidden", Name: name, Value: v}))
		}
	}
	return append(out, html.Input(html.InputConfig{Type: "hidden", Name: "_step", Value: strconv.Itoa(current)}))
}

func wizardDemoSteps(values url.Values, errs ui.FieldErrors) []ui.StepWizardStep {
	themes := []ui.RadioGroupOption{
		{Label: "Light", Value: "light"},
		{Label: "Dark", Value: "dark"},
	}
	return []ui.StepWizardStep{
		{
			Heading:     "Personal info",
			Description: "Your basic details.",
			Fields: []render.HTML{
				ui.TextField(ui.TextFieldConfig{
					Name: "wd-name", Label: "Full name", ID: "wd-name", Required: true,
					Value: values.Get("wd-name"), Error: errs["wd-name"],
				}),
				ui.FormField(ui.FormFieldConfig{
					Label: "Email", For: "wd-email", Required: true,
					Error: errs["wd-email"],
					Input: func(c headless.FieldControl) render.HTML {
						return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "wd-email",
							Value: values.Get("wd-email")})
					},
				}),
			},
		},
		{
			Heading:     "Preferences",
			Description: "Pick a theme.",
			Fields: []render.HTML{
				wizardDemoRadioGroup("wd-theme", "Theme", themes, values.Get("wd-theme")),
			},
		},
		{
			Heading:     "Review",
			Description: "Add a final comment.",
			Fields: []render.HTML{
				ui.TextField(ui.TextFieldConfig{
					Name: "wd-comments", Label: "Comments", ID: "wd-comments",
					Value: values.Get("wd-comments"),
				}),
			},
		},
	}
}

// wizardDemoRadioGroup pre-checks the carried option so Back keeps the
// reader's earlier choice.
func wizardDemoRadioGroup(name, legend string, options []ui.RadioGroupOption, current string) render.HTML {
	dup := make([]ui.RadioGroupOption, len(options))
	for i, o := range options {
		dup[i] = o
		if o.Value == current {
			dup[i].Checked = true
		}
	}
	return ui.RadioGroup(ui.RadioGroupConfig{
		Name:    name,
		Legend:  legend,
		Options: dup,
	})
}
