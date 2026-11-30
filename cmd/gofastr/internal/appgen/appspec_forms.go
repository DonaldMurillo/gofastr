package appgen

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

func appSpecSignupRoute(bp appspec.AppSpec) (string, bool) {
	var hasSignup func([]appspec.AppSpecBlock) bool
	hasSignup = func(blocks []appspec.AppSpecBlock) bool {
		for _, b := range blocks {
			if isSignupFormBlock(b) || hasSignup(b.Children) {
				return true
			}
		}
		return false
	}
	for _, s := range bp.Screens {
		if hasSignup(s.Body) {
			return s.Route, true
		}
	}
	return "", false
}

func appSpecLoginRoute(bp appspec.AppSpec) string {
	var hasLogin func([]appspec.AppSpecBlock) bool
	hasLogin = func(blocks []appspec.AppSpecBlock) bool {
		for _, b := range blocks {
			if isLoginFormBlock(b) {
				return true
			}
			if hasLogin(b.Children) {
				return true
			}
		}
		return false
	}
	if shell, ok := bp.ProjectShell(); ok && shell.LoginRoute != "" {
		return shell.LoginRoute
	}
	for _, s := range bp.Screens {
		if hasLogin(s.Body) {
			return s.Route
		}
	}
	return "/login"
}

func screenHasAuthForm(s appspec.AppSpecScreen) bool {
	var any func([]appspec.AppSpecBlock) bool
	any = func(blocks []appspec.AppSpecBlock) bool {
		for _, b := range blocks {
			if isLoginFormBlock(b) || isSignupFormBlock(b) || any(b.Children) {
				return true
			}
		}
		return false
	}
	return any(s.Body)
}

func appSpecHasAuthFormScreen(bp appspec.AppSpec) bool {
	for _, s := range bp.Screens {
		if screenHasAuthForm(s) {
			return true
		}
	}
	return false
}

func appSpecNeedsAuthHooks(bp appspec.AppSpec) bool {
	for _, s := range bp.Screens {
		if screenHasAuthForm(s) {
			return true
		}
	}
	return false
}

func appSpecAuthHooksGo(bp appspec.AppSpec) string {
	return strings.ReplaceAll(appSpecAuthHooksTemplate, "{{app}}", appSpecPhraseApp(bp.PhraseApp()))
}

func isLoginFormBlock(block appspec.AppSpecBlock) bool {
	return appspec.AppSpecBlockKindIs(block, "login_form")
}

func isSignupFormBlock(block appspec.AppSpecBlock) bool {
	return appspec.AppSpecBlockKindIs(block, "signup_form")
}

func appSpecAuthFormExpr(bp appspec.AppSpec, heading, action, nextExpr, submitLabel, pwAutocomplete string, pwMinLength int, forgotHref, footerHref, footerText string) string {
	hidden := fmt.Sprintf(`html.Input(html.InputConfig{Type: "hidden", Name: "next", Value: %s})`, nextExpr)
	emailField := `ui.FormField(ui.FormFieldConfig{Label: i18nui.AuthEmail.Text(ctx), For: "auth-email", Required: true,` +
		` Input: func(c headless.FieldControl) render.HTML { return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email", AutoComplete: "username", EnterKeyHint: "next", NoSpellCheck: true}) }})`
	minLen := ""
	if pwMinLength > 0 {
		minLen = fmt.Sprintf(", MinLength: %d", pwMinLength)
	}
	pwField := `ui.FormField(ui.FormFieldConfig{Label: i18nui.AuthPassword.Text(ctx), For: "auth-password", Required: true,` +
		fmt.Sprintf(` Input: func(c headless.FieldControl) render.HTML { return ui.PasswordInput(ui.PasswordInputConfig{Ctx: ctx, Field: c, Name: "password", Autocomplete: %q%s, EnterKeyHint: "go"}) }})`, pwAutocomplete, minLen)
	forgot := ""
	if forgotHref != "" {
		forgot = fmt.Sprintf(", ui.Link(ui.LinkConfig{Href: %q, Text: i18nui.AuthForgotPassword.Text(ctx)})", forgotHref)
	}
	form := fmt.Sprintf(
		"ui.Form(ui.FormConfig{Ctx: ctx, Action: %q, Method: \"POST\", SubmitLabel: %s, SubmitFullWidth: true}, %s, %s, %s%s)",
		action, appSpecTx(bp, submitLabel), hidden, emailField, pwField, forgot)
	footer := ""
	if footerHref != "" {
		footer = fmt.Sprintf(", Footer: ui.Link(ui.LinkConfig{Href: %q, Text: %s})", footerHref, appSpecTx(bp, footerText))
	}
	return fmt.Sprintf("ui.AuthCard(ui.AuthCardConfig{Title: %s, Alert: authError(ctx), Body: %s%s})", appSpecTx(bp, heading), form, footer)
}

func renderAppSpecSignupFormExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	propStr := func(k string) string { s, _ := block.Props[k].(string); return s }
	action := propStr("action")
	if action == "" {
		action = appSpecAuthBase(bp) + "/" + appspec.AuthRegisterSegment
	}
	next := propStr("next")
	if next == "" {
		next = "/"
	}
	heading := block.Text
	if heading == "" {
		heading = "Create your account"
	}
	return appSpecAuthFormExpr(bp, heading, action, strconv.Quote(next), "Create account", "new-password", 8, "", propStr("login_href"), "Already have an account? Sign in")
}

func renderAppSpecLoginFormExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	propStr := func(k string) string { s, _ := block.Props[k].(string); return s }
	action := propStr("action")
	if action == "" {
		action = appSpecAuthBase(bp) + "/" + appspec.AuthLoginSegment
	}
	next := propStr("next")
	if next == "" {
		next = "/"
	}
	heading := block.Text
	if heading == "" {
		heading = "Sign in"
	}
	nextExpr := fmt.Sprintf(`handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), %q)`, next)
	return appSpecAuthFormExpr(bp, heading, action, nextExpr, "Sign in", "current-password", 0, propStr("forgot_href"), propStr("register_href"), "Create an account")
}

func appSpecAuthBase(bp appspec.AppSpec) string {
	if base := bp.RouteApp().Auth.BasePath; base != "" {
		return base
	}
	return "/auth"
}

func appSpecSignOutExpr(bp appspec.AppSpec) string {
	if base := appSpecAuthBase(bp); base != "/auth" {
		return fmt.Sprintf("ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: \"/\", Action: %q})", base+"/logout")
	}
	return `ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/"})`
}

func appSpecFormInputType(fieldType string) string {
	switch fieldType {
	case "int", "integer", "float", "decimal":
		return "number"
	case "date":
		return "date"
	case "timestamp", "datetime":
		return "datetime-local"
	case "image":
		return "file"
	default:
		return "text"
	}
}

func appSpecEntityFormExpr(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) string {
	entity := strings.Trim(block.Entity, "/")
	decl, ok := entityMap[entity]
	if !ok {
		return fmt.Sprintf("ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: \"Form error\"}, render.Text(%q))", "unknown entity "+entity)
	}
	title := block.Text
	if title == "" {
		title = "New " + appspec.ToDisplayName(entity)
	}
	rpcPath := appSpecEntityAPIPath(apiBase, decl)
	markerParts := []string{
		fmt.Sprintf("\"data-entity-form\": %q", entity),
		`"data-entity-mode": "create"`,
	}
	formID := appSpecEntityFormActionName(screen, path)
	if appSpecFormHasRelation(block, entityMap) {
		markerParts = append(markerParts, fmt.Sprintf("\"data-action-mount\": %q", formID))
	}
	markers := "html.Attrs{" + strings.Join(markerParts, ", ") + "}"
	actionExpr := fmt.Sprintf("interactive.Post(%q).OnSuccess(interactive.ResetForm())", rpcPath)
	extraAttrs := "html.MergeAttrs(" + markers + ", " + actionExpr + ".Attrs())"

	var fields []string
	for _, field := range decl.Fields {
		if appSpecFormFieldSkipped(field, block.Fields) {
			continue
		}
		label := fmt.Sprintf("i18nui.FieldLabel(ctx, nil, %q, %q, %q)", entity, field.Name, appspec.ToDisplayName(field.Name))
		fieldID := "field-" + formID + "-" + field.Name
		inputName := appspec.WireKey(field.Name)
		req := fmt.Sprintf("%t", field.Required)
		var value, selected string
		def, defStep := appSpecFormDefault(field)
		if def != "" {
			value, selected = fmt.Sprintf(", Value: %q", def), fmt.Sprintf(", Selected: %q", def)
		}
		var expr string
		switch field.Type {
		case "enum":
			var opts strings.Builder
			opts.WriteString("[]ui.SelectOption{")
			for _, v := range field.Values {
				fmt.Fprintf(&opts, "{Value: %q, Text: i18nui.FieldValueLabel(ctx, nil, %q, %q, %q)},", v, entity, field.Name, v)
			}
			opts.WriteString("}")
			expr = fmt.Sprintf("ui.Select(ui.SelectConfig{Ctx: ctx, Name: %q, Label: %s, ID: %q, Placeholder: i18nui.EntitySelect.Text(ctx), Options: %s, Required: %s%s})",
				inputName, label, fieldID, opts.String(), req, selected)
		case "relation":
			expr = fmt.Sprintf("ui.Select(ui.SelectConfig{Ctx: ctx, Name: %q, Label: %s, ID: %q, Placeholder: i18nui.EntitySelect.Text(ctx), Required: %s%s, ExtraAttrs: html.Attrs{\"data-rel-entity\": %q}})",
				inputName, label, fieldID, req, selected, field.To)
		case "text":
			expr = fmt.Sprintf("ui.TextArea(ui.TextAreaConfig{Ctx: ctx, Name: %q, Label: %s, ID: %q, Required: %s%s})",
				inputName, label, fieldID, req, value)
		case "bool", "boolean":
			expr = fmt.Sprintf("render.Join(html.Input(html.InputConfig{Type: \"hidden\", Name: %q, Value: \"false\"}), ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: %q, Label: %s, ID: %q, Value: \"true\", Checked: %t}))",
				inputName, inputName, label, fieldID, fieldtext.Truthy(def))
		case "int", "integer", "float", "decimal":
			step := map[string]string{"float": "any", "decimal": "0.0001"}[field.Type]
			if step == "" {
				step = "1"
			}
			expr = fmt.Sprintf("ui.FormField(ui.FormFieldConfig{Label: %s, For: %q, Required: %s, Input: func(c headless.FieldControl) render.HTML { return ui.Control(ui.ControlConfig{Field: c, Type: \"number\", Name: %q%s, Step: %q}) }})",
				label, fieldID, req, inputName, value, step)
		case "date":
			expr = fmt.Sprintf("ui.DateField(ui.DateFieldConfig{Ctx: ctx, Name: %q, Label: %s, ID: %q, Required: %s%s})",
				inputName, label, fieldID, req, value)
		default:
			if defStep != "" {
				value += fmt.Sprintf(", Step: %q", defStep)
			}
			expr = fmt.Sprintf("ui.FormField(ui.FormFieldConfig{Label: %s, For: %q, Required: %s, Input: func(c headless.FieldControl) render.HTML { return ui.Control(ui.ControlConfig{Field: c, Type: %q, Name: %q%s}) }})",
				label, fieldID, req, appSpecFormInputType(field.Type), inputName, value)
		}
		fields = append(fields, expr)
	}
	form := fmt.Sprintf("ui.Form(ui.FormConfig{Ctx: ctx, Action: %q, Method: \"POST\", SubmitLabel: %s, ExtraAttrs: %s}, %s)", rpcPath, appSpecTx(bp, "Create"), extraAttrs, strings.Join(fields, ", "))
	return fmt.Sprintf("render.Join(ui.PageHeader(ui.PageHeaderConfig{Title: %s}), %s)", appSpecTx(bp, title), form)
}

func appSpecFormDefault(field framework.FieldDeclaration) (value, step string) {
	if field.Default == nil || appSpecFormInputType(field.Type) == "file" {
		return "", ""
	}
	f, err := field.Field()
	if err != nil {
		f = schema.Field{Name: field.Name, Type: schema.String, Default: field.Default}
	}
	text := fieldtext.Form(f, field.Default)
	switch f.Type {
	case schema.Date:
		return fieldtext.DateInput(text), ""
	case schema.Timestamp:
		value = fieldtext.TimestampInput(text)
		if s := fieldtext.TimestampStep(value); s != 0 {
			step = strconv.FormatFloat(s, 'f', -1, 64)
		}
		return value, step
	default:
		return text, ""
	}
}

func appSpecFormFieldSkipped(field framework.FieldDeclaration, filterFields []string) bool {
	return appspec.CreateFormFieldOmission(field) != appspec.CreateFormFieldDrawn ||
		(len(filterFields) > 0 && !slices.Contains(filterFields, field.Name))
}

func appSpecEntityFormClientJS(block appspec.AppSpecBlock, entityMap map[string]framework.EntityDeclaration, apiBase, mountAction string) string {
	name := strings.Trim(block.Entity, "/")
	type relTarget struct {
		Key  string `json:"key"`
		Path string `json:"path"`
	}
	targets := map[string]relTarget{}
	for _, f := range entityMap[name].Fields {
		if f.Type != "relation" || f.To == "" {
			continue
		}
		decl, ok := entityMap[f.To]
		keys := appspec.AppSpecKeyColNames(decl)
		if !ok || len(keys) != 1 {
			continue
		}
		targets[f.To] = relTarget{Key: appspec.WireKey(keys[0]), Path: appSpecEntityAPIPath(apiBase, decl)}
	}
	targetsJSON, err := json.Marshal(targets)
	if err != nil {
		targetsJSON = []byte("{}")
	}
	return fmt.Sprintf(`(async () => {
%s
  const targets = %s;
  const form = document.querySelector('form[data-action-mount="%s"]');
  if (!form) return;
  const labelFor = (row) => String(row.name ?? row.title ?? row.label ?? row.email ?? row.code ?? row.id ?? '');
  for (const sel of form.querySelectorAll('select[data-rel-entity]')) {
    const rel = sel.getAttribute('data-rel-entity');
    const t = rel && Object.hasOwn(targets, rel) ? targets[rel] : null;
    if (!t || sel.dataset.relLoaded) continue;
    try {
      // window.__gofastr.fetch goes through a native host's transport
      // (runtime-contract.md, Host transport); a page with no runtime
      // falls back to fetch.
      const res = await ((window.__gofastr && window.__gofastr.fetch) || fetch)(t.path + '?limit=100', { headers: { 'Accept': 'application/json' } });
      if (!res.ok) continue;
      const payload = parseJSON(await res.text());
      const rows = Array.isArray(payload.data) ? payload.data : [];
      for (const row of rows) {
        if (row[t.key] == null) continue;
        const value = String(row[t.key]);
        // The field's Default is drawn as an option of its own: name it.
        const drawn = Array.from(sel.options).find((o) => o.value === value);
        const opt = drawn || document.createElement('option');
        opt.value = value;
        opt.textContent = labelFor(row);
        if (!drawn) sel.appendChild(opt);
      }
      sel.dataset.relLoaded = '1';
    } catch (_) {}
  }
})();`, jsParseJSON, targetsJSON, mountAction)
}

func appSpecEntityFormActionName(screen appspec.AppSpecScreen, path []int) string {
	parts := []string{"entity_form", appspec.ToCamelJSON(screen.Name)}
	for _, index := range path {
		parts = append(parts, strconv.Itoa(index))
	}
	return strings.Join(parts, "_")
}

const appSpecAuthHooksTemplate = `package main

import (
	"context"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// The auth screens' error copy, in English. The app's catalog
// (locales/*.json) translates it by key.
var (
	authErrInvalidCredentials = i18n.Define("{{app}}.auth.invalid_credentials", "Invalid email or password.")
	authErrCredentialsMissing = i18n.Define("{{app}}.auth.credentials_required", "Enter your email and password.")
	authErrRateLimit          = i18n.Define("{{app}}.auth.rate_limit", "Too many attempts. Please wait a moment and try again.")
	authErrEmailTaken         = i18n.Define("{{app}}.auth.email_taken", "That email is already registered.")
	authErrUnknown            = i18n.Define("{{app}}.auth.unknown", "Sorry, something went wrong. Please try again.")
)

// authError maps auth redirect codes to the alert rendered by generated auth
// screens. Edit this hook when the app needs different copy or extra codes.
func authError(ctx context.Context) render.HTML {
	var p i18n.Phrase
	switch appui.QueryFromContext(ctx).Get("error") {
	case "":
		return ""
	case "invalid_credentials":
		p = authErrInvalidCredentials
	case "credentials_required":
		p = authErrCredentialsMissing
	case "rate_limit":
		p = authErrRateLimit
	case "email_taken", "user_exists", "duplicate":
		p = authErrEmailTaken
	default:
		p = authErrUnknown
	}
	return render.Text(p.Text(ctx))
}
`
