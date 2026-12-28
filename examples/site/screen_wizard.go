package main

import (
	"context"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	wizardDemoPath      = "/forms/wizard"
	wizardDemoSignal    = "wizard-demo"
	wizardDemoStepCount = 3
)

var (
	wizardDemoFields = []string{"wd-name", "wd-email", "wd-theme", "wd-comments"}
	wizardDemoLabels = map[string]string{
		"wd-name": "Full name", "wd-email": "Email", "wd-theme": "Theme", "wd-comments": "Comments",
	}
	wizardStepFields = [][]string{{"wd-name", "wd-email"}, {"wd-theme"}, {"wd-comments"}}
)

type wizardDemoState struct {
	Step   int
	Values url.Values
	Errors ui.FieldErrors
	Done   bool
}

type wizardDemoInput struct {
	Step   int
	Action string
	Values url.Values
}

type WizardDemoScreen struct{ State wizardDemoState }

func (*WizardDemoScreen) ScreenTitle(context.Context) string { return "Wizard demo" }
func (*WizardDemoScreen) ScreenDescription(context.Context) string {
	return "A three-step StepWizard that validates each step on the server, swaps in place with script and posts whole pages without it."
}
func (*WizardDemoScreen) ScreenType() app.ScreenType                  { return app.ScreenPage }
func (s *WizardDemoScreen) Render() render.HTML                       { return s.render(context.Background()) }
func (s *WizardDemoScreen) RenderCtx(ctx context.Context) render.HTML { return s.render(ctx) }

func (s *WizardDemoScreen) render(ctx context.Context) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage}, ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    "Wizard demo",
			Subtitle: "Each Continue posts the step to the server, which checks it and answers with the next one. Turn script off and the same form posts whole pages.",
		}),
		interactive.BindHTML(html.Div(html.DivConfig{ID: "wd-region"}, wizardDemoRegionBody(ctx, s.State)), wizardDemoSignal),
	))
}

func wizardDemoRegionBody(ctx context.Context, state wizardDemoState) render.HTML {
	if state.Done {
		items := make([]ui.DetailItem, len(wizardDemoFields))
		for i, name := range wizardDemoFields {
			items[i] = ui.DetailItem{Label: wizardDemoLabels[name], Value: render.Text(state.Values.Get(name))}
		}
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess, ID: "wd-done", Title: "Wizard submitted"},
			ui.DetailList(ui.DetailListConfig{Items: items}))
	}
	values := state.Values
	if values == nil {
		values = url.Values{}
	}
	return ui.StepWizard(ui.StepWizardConfig{
		Action: wizardDemoPath, Method: "POST", CurrentStep: state.Step,
		HiddenFields: wizardDemoHiddenCarry(state.Step, values),
		Steps:        wizardDemoSteps(values, state.Errors),
		Island:       headless.Island{Endpoint: wizardDemoPath, Signal: wizardDemoSignal},
		ExtraAttrs:   html.Attrs{"novalidate": ""},
		ID:           "wd-form", Errors: state.Errors,
		FieldLabels: map[string]string{"wd-name": wizardDemoLabels["wd-name"], "wd-email": wizardDemoLabels["wd-email"]},
		FieldOrder:  []string{"wd-name", "wd-email"}, Ctx: ctx,
	})
}

func wizardDemoPost(host *uihost.UIHost) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		island := strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
		in, ok := wizardDemoReadInput(w, r, island)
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

func wizardDemoReadInput(w http.ResponseWriter, r *http.Request, island bool) (wizardDemoInput, bool) {
	if island {
		return wizardReadJSONInput(w, r)
	}
	return wizardReadFormInput(w, r)
}

func wizardReadJSONInput(w http.ResponseWriter, r *http.Request) (wizardDemoInput, bool) {
	var body struct {
		Name     string `json:"wd-name"`
		Email    string `json:"wd-email"`
		Theme    string `json:"wd-theme"`
		Comments string `json:"wd-comments"`
		Action   string `json:"wizard_action"`
		Step     string `json:"_step"`
	}
	if !decodeStrictJSON(w, r, 4<<10, &body) {
		return wizardDemoInput{}, false
	}
	values := url.Values{}
	for k, v := range map[string]string{"wd-name": body.Name, "wd-email": body.Email, "wd-theme": body.Theme, "wd-comments": body.Comments} {
		if v != "" {
			values.Set(k, v)
		}
	}
	step, _ := strconv.Atoi(body.Step)
	return wizardDemoInput{Step: step, Action: body.Action, Values: values}, true
}

func wizardReadFormInput(w http.ResponseWriter, r *http.Request) (wizardDemoInput, bool) {
	if !parseCappedForm(w, r, 4<<10, "invalid form") {
		return wizardDemoInput{}, false
	}
	values := url.Values{}
	for _, name := range wizardDemoFields {
		if v := r.PostForm.Get(name); v != "" {
			values.Set(name, v)
		}
	}
	step, _ := strconv.Atoi(r.PostForm.Get("_step"))
	return wizardDemoInput{Step: step, Action: r.PostForm.Get("wizard_action"), Values: values}, true
}

func wizardDemoNext(in wizardDemoInput) wizardDemoState {
	state := wizardDemoState{Values: in.Values, Errors: ui.FieldErrors{}}
	switch in.Action {
	case "next":
		if errs := wizardDemoValidate(in.Step, in.Values); len(errs) > 0 {
			state.Step, state.Errors = in.Step, errs
		} else if in.Step < wizardDemoStepCount-1 {
			state.Step = in.Step + 1
		} else if errs, bad := wizardDemoComplete(in.Values); len(errs) > 0 {
			state.Step, state.Errors = bad, errs
		} else {
			state.Done = true
		}
	case "back":
		state.Step = in.Step - 1
	}
	state.Step = max(0, min(state.Step, wizardDemoStepCount-1))
	return state
}

func wizardDemoComplete(values url.Values) (ui.FieldErrors, int) {
	for step := range wizardDemoStepCount {
		if errs := wizardDemoValidate(step, values); len(errs) > 0 {
			return errs, step
		}
	}
	return ui.FieldErrors{}, 0
}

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

func wizardDemoHiddenCarry(current int, values url.Values) []render.HTML {
	var visible []string
	if current >= 0 && current < len(wizardStepFields) {
		visible = wizardStepFields[current]
	}
	var out []render.HTML
	for _, name := range wizardDemoFields {
		if !slices.Contains(visible, name) {
			if v := values.Get(name); v != "" {
				out = append(out, html.Input(html.InputConfig{Type: "hidden", Name: name, Value: v}))
			}
		}
	}
	return append(out, html.Input(html.InputConfig{Type: "hidden", Name: "_step", Value: strconv.Itoa(current)}))
}

func wizardDemoSteps(values url.Values, errs ui.FieldErrors) []ui.StepWizardStep {
	cur := values.Get("wd-theme")
	return []ui.StepWizardStep{
		{
			Heading: "Personal info", Description: "Your basic details.",
			Fields: []render.HTML{
				ui.TextField(ui.TextFieldConfig{Name: "wd-name", Label: "Full name", ID: "wd-name", Required: true, Value: values.Get("wd-name"), Error: errs["wd-name"]}),
				ui.FormField(ui.FormFieldConfig{
					Label: "Email", For: "wd-email", Required: true, Error: errs["wd-email"],
					Input: func(c headless.FieldControl) render.HTML {
						return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "wd-email", Value: values.Get("wd-email")})
					},
				}),
			},
		},
		{
			Heading: "Preferences", Description: "Pick a theme.",
			Fields: []render.HTML{ui.RadioGroup(ui.RadioGroupConfig{
				Name: "wd-theme", Legend: "Theme",
				Options: []ui.RadioGroupOption{{Label: "Light", Value: "light", Checked: cur == "light"}, {Label: "Dark", Value: "dark", Checked: cur == "dark"}},
			})},
		},
		{
			Heading: "Review", Description: "Add a final comment.",
			Fields: []render.HTML{ui.TextField(ui.TextFieldConfig{Name: "wd-comments", Label: "Comments", ID: "wd-comments", Value: values.Get("wd-comments")})},
		},
	}
}
