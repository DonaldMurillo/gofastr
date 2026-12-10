package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const preferencesFormPath = bridgePrefix + "/preferences"

// PreferencesScreenOption configures the screen PreferencesScreen builds.
type PreferencesScreenOption func(*preferencesScreen)

// PreferencesScreenPath names the screen's mount path; it panics on a path off the navigate grammar.
func PreferencesScreenPath(path string) PreferencesScreenOption {
	return func(s *preferencesScreen) {
		if !validNavigatePath(path) {
			panic(`desktop: PreferencesScreenPath must be a same-origin absolute path (leading /, no scheme, no //, no control characters, no .. segments), got ` + strconv.Quote(path))
		}
		s.path = path
	}
}

// PreferencesScreen builds the settings form, one field per declared preference.
func PreferencesScreen(b *Battery, opts ...PreferencesScreenOption) *preferencesScreen {
	s := &preferencesScreen{b: b, path: "/settings"}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

type preferencesScreen struct {
	component.ContextOnly
	b    *Battery
	path string
}

func (s *preferencesScreen) ScreenTitle(ctx context.Context) string {
	return pageSettingsTitle.Text(ctx, nil)
}

func (s *preferencesScreen) ScreenDescription(ctx context.Context) string {
	return pageSettingsDescription.Text(ctx, nil)
}

func (s *preferencesScreen) RenderCtx(ctx context.Context) render.HTML {
	p := s.b.Preferences()
	fields := make([]render.HTML, 0, len(p.decls))
	for _, d := range p.Declared() {
		var field render.HTML
		switch d.Kind {
		case PreferenceBool:
			field = boolField(ctx, d, p.Bool(d.Key))
		case PreferenceInt:
			field = intField(ctx, d, p.Int(d.Key))
		case PreferenceChoice:
			field = choiceField(ctx, d, p.String(d.Key))
		default: // PreferenceString; the kinds are a closed set validated at New
			field = stringField(ctx, d, p.String(d.Key))
		}
		fields = append(fields, field)
	}
	action := interactive.Post(preferencesFormPath).OnSuccess(interactive.Navigate(s.path))
	return render.Join(
		ui.PageHeader(ui.PageHeaderConfig{Title: pageSettingsTitle.Text(ctx)}),
		ui.Form(ui.FormConfig{
			Action:      preferencesFormPath,
			Method:      http.MethodPost,
			SubmitLabel: pageSettingsSave.Text(ctx),
			Ctx:         ctx,
			ExtraAttrs:  html.Attrs(action.Attrs()),
		}, fields...),
	)
}

func boolField(ctx context.Context, d Preference, v bool) render.HTML {
	id := "f-" + d.Key
	return render.Join(
		html.Input(html.InputConfig{Type: "hidden", Name: d.Key, Value: "false"}),
		ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: d.Key, Label: d.Label.Text(ctx), ID: id, Value: "true", Checked: v, Help: helpText(ctx, d)}),
	)
}

func intField(ctx context.Context, d Preference, v int) render.HTML {
	id := "f-" + d.Key
	var min, max *float64
	if d.Min != nil {
		f := float64(*d.Min)
		min = &f
	}
	if d.Max != nil {
		f := float64(*d.Max)
		max = &f
	}
	return ui.NumberField(ui.NumberFieldConfig{Ctx: ctx,
		Name: d.Key, Label: d.Label.Text(ctx), ID: id,
		Value: strconv.Itoa(v), Min: min, Max: max,
		Help: intHelp(ctx, d),
	})
}

func choiceField(ctx context.Context, d Preference, cur string) render.HTML {
	id := "f-" + d.Key
	opts := make([]ui.SelectOption, 0, len(d.Choices))
	for _, c := range d.Choices {
		opts = append(opts, ui.SelectOption{Value: c, Text: choiceLabel(c), Selected: c == cur})
	}
	return ui.Select(ui.SelectConfig{Ctx: ctx,
		Name: d.Key, Label: d.Label.Text(ctx), ID: id, Options: opts, Help: helpText(ctx, d),
	})
}

func stringField(ctx context.Context, d Preference, text string) render.HTML {
	id := "f-" + d.Key
	help := helpText(ctx, d)
	if strings.ContainsAny(text, "\r\n") {
		if help != "" {
			help += " "
		}
		help += hintPrefLegacyLines.Text(ctx)
	}
	return ui.TextField(ui.TextFieldConfig{Ctx: ctx,
		Name: d.Key, Label: d.Label.Text(ctx), ID: id, Value: text, Help: help,
	})
}

func intHelp(ctx context.Context, d Preference) string {
	hint := ""
	switch {
	case d.Min != nil && d.Max != nil:
		hint = hintPrefBetween.Text(ctx, map[string]any{"min": *d.Min, "max": *d.Max})
	case d.Min != nil:
		hint = hintPrefAtLeast.Text(ctx, map[string]any{"min": *d.Min})
	case d.Max != nil:
		hint = hintPrefAtMost.Text(ctx, map[string]any{"max": *d.Max})
	}
	help := helpText(ctx, d)
	if help == "" {
		return hint
	}
	if hint == "" {
		return help
	}
	return help + " " + hint
}

func helpText(ctx context.Context, d Preference) string {
	if d.Help.IsZero() {
		return ""
	}
	return d.Help.Text(ctx)
}

func choiceLabel(c string) string {
	if c == "" {
		return c
	}
	r := []rune(c)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

func (b *Battery) handlePreferencesForm() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b.stateStore() == nil {
			writePreferencesEnvelope(w, r, http.StatusServiceUnavailable, reasonPrefsNeedHost, nil)
			return
		}
		form, ok := readPreferencesForm(w, r)
		if !ok {
			return
		}
		values, fieldErrs := collectPreferenceValues(b.prefs, form)
		if len(fieldErrs) > 0 {
			writePreferencesEnvelope(w, r, http.StatusBadRequest, reasonPrefsInvalid, fieldErrs)
			return
		}
		if _, err := b.prefs.setValues(values, true); err != nil {
			writePreferencesSaveError(w, r, err)
			return
		}
		writePreferencesEnvelope(w, r, http.StatusOK, i18n.Phrase{}, nil)
	}
}

func readPreferencesForm(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writePreferencesEnvelope(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType, nil)
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCallBody))
	if err != nil {
		status, reason := bodylimit.ReadRefusal(err)
		writePreferencesEnvelope(w, r, status, reason, nil)
		return nil, false
	}
	var form map[string]json.RawMessage
	if len(body) > 0 {
		if err := handler.UnmarshalStrict(body, &form); err != nil || form == nil {
			writePreferencesEnvelope(w, r, http.StatusBadRequest, reasonPrefsNotObject, nil)
			return nil, false
		}
	}
	return form, true
}

func collectPreferenceValues(p *Preferences, form map[string]json.RawMessage) (map[string]json.RawMessage, map[string]*preferenceError) {
	values := make(map[string]json.RawMessage, len(form))
	fieldErrs := make(map[string]*preferenceError)
	for _, name := range slices.Sorted(maps.Keys(form)) {
		if name == csrfFormSkip {
			continue
		}
		d, ok := p.index[name]
		if !ok {
			fieldErrs[name] = &preferenceError{key: name, reason: reasonPrefUndeclared}
			continue
		}
		if p.decls[d].Kind == PreferenceInt && string(form[name]) == `""` {
			continue // blank number input: keep what is stored
		}
		values[name] = form[name]
	}
	return values, fieldErrs
}

func writePreferencesSaveError(w http.ResponseWriter, r *http.Request, err error) {
	var pe *preferenceError
	if errors.As(err, &pe) {
		writePreferencesEnvelope(w, r, http.StatusBadRequest, reasonPrefsInvalid,
			map[string]*preferenceError{pe.key: pe})
		return
	}
	var de *Error
	if errors.As(err, &de) && de.Code == CodeUnsupported {
		writePreferencesEnvelope(w, r, http.StatusServiceUnavailable, reasonPrefsNeedHost, nil)
		return
	}
	writePreferencesEnvelope(w, r, http.StatusInternalServerError, reasonPrefsSaveFailed, nil)
}

const csrfFormSkip = "_csrf"

type preferencesEnvelope struct {
	Error        string              `json:"error,omitempty"`
	Reason       string              `json:"reason,omitempty"`
	Fields       map[string][]string `json:"fields,omitempty"`
	FieldReasons map[string][]string `json:"field_reasons,omitempty"`
	OK           bool                `json:"ok"`
}

func writePreferencesEnvelope(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase, fields map[string]*preferenceError) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	env := preferencesEnvelope{OK: status == http.StatusOK}
	keys := slices.Sorted(maps.Keys(fields))
	if !reason.IsZero() {
		env.Error = reason.Text(r.Context(), map[string]any{"fields": strings.Join(keys, ", ")})
		env.Reason = reason.Code()
	}
	for _, key := range keys {
		if env.Fields == nil {
			env.Fields, env.FieldReasons = map[string][]string{}, map[string][]string{}
		}
		pe := fields[key]
		env.Fields[key] = []string{pe.reason.Text(r.Context(), pe.params)}
		env.FieldReasons[key] = []string{pe.reason.Code()}
	}
	_ = json.NewEncoder(w).Encode(env)
}
