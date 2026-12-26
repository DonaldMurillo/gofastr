package authui

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

var (
	agentTitle       = i18n.Define("auth.agent_title", "Connect an agent")
	agentCodeLabel   = i18n.Define("auth.agent_code", "Code shown on your device")
	agentWarning     = i18n.Define("auth.agent_warning", "Only enter a code from a device you are using. Never enter a code sent to you by someone else.")
	agentReview      = i18n.Define("auth.agent_review", "Review access")
	agentRequest     = i18n.Define("auth.agent_request", "{{client}} is requesting access to {{resource}} as {{account}} for {{duration}}.")
	agentPermissions = i18n.Define("auth.agent_permissions", "Requested permissions")
	agentMatch       = i18n.Define("auth.agent_match", "Check that your device shows {{code}} before allowing access.")
	agentAllow       = i18n.Define("auth.agent_allow", "Allow access")
	agentDeny        = i18n.Define("auth.agent_deny", "Deny")
	agentApproved    = i18n.Define("auth.agent_approved", "Access granted. Return to your device.")
	agentDenied      = i18n.Define("auth.agent_denied", "Access denied. You can close this page.")
)

// AgentPages renders device verification and consent for auth.AgentPlugin.
func AgentPages(host Host) func(http.ResponseWriter, *http.Request, auth.AgentPage) {
	return func(w http.ResponseWriter, r *http.Request, d auth.AgentPage) {
		host.RenderScreen(w, r, agentScreen{d: d}, uihost.ScreenResponse{})
	}
}

type agentScreen struct {
	component.ContextOnly
	d auth.AgentPage
}

func (s agentScreen) ScreenTitle(ctx context.Context) string { return agentTitle.Text(ctx) }

func (s agentScreen) RenderCtx(ctx context.Context) render.HTML {
	return ui.AuthCard(ui.AuthCardConfig{Title: s.ScreenTitle(ctx), Body: s.content(ctx)})
}

func (s agentScreen) content(ctx context.Context) render.HTML {
	d := s.d
	para := func(text string) render.HTML { return html.Paragraph(html.TextConfig{}, render.Text(text)) }
	switch {
	case d.Result == "allow":
		return para(agentApproved.Text(ctx))
	case d.Result == "deny":
		return para(agentDenied.Text(ctx))
	case d.Ticket == "":
		return ui.Form(ui.FormConfig{Ctx: ctx, Action: d.Action, SubmitLabel: agentReview.Text(ctx), SubmitFullWidth: true},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, ID: "agent-code", Name: "user_code", Label: agentCodeLabel.Text(ctx), Help: agentWarning.Text(ctx), Required: true, AutoComplete: "off"}))
	}
	fields := []render.HTML{para(agentRequest.Text(ctx, map[string]any{"client": d.Client, "account": d.Account, "resource": d.Resource, "duration": d.TTL.String()})),
		para(agentPermissions.Text(ctx)), para(d.Scope)}
	if d.UserCode != "" {
		fields = append(fields, para(agentMatch.Text(ctx, map[string]any{"code": d.UserCode})))
	}
	choice := func(value, label string, variant ui.ButtonVariant) render.HTML {
		return ui.Form(ui.FormConfig{Ctx: ctx, Action: d.Action, SubmitLabel: label, SubmitVariant: variant, SubmitFullWidth: true},
			html.Input(html.InputConfig{Type: "hidden", Name: "ticket", Value: d.Ticket}),
			html.Input(html.InputConfig{Type: "hidden", Name: "decision", Value: value}))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, append(fields, choice("allow", agentAllow.Text(ctx), ui.ButtonPrimary), choice("deny", agentDeny.Text(ctx), ui.ButtonSecondary))...)
}

// ConnectAgent links to device code entry under the manager's configured auth path.
func ConnectAgent(ctx context.Context, mgr *auth.AuthManager) render.HTML {
	return ui.LinkButton(ui.LinkButtonConfig{Href: mgr.Config().BasePath + "/agent/activate", Label: agentTitle.Text(ctx), Variant: ui.ButtonSecondary})
}
