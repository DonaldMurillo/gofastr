package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const agentTokenTTL = 90 * 24 * time.Hour

// agentAccess lets a person connect an outside agent. A token acts as its
// owner and is narrowed by its scopes, so it never reaches more than they do.
type agentAccess struct {
	tokens auth.APITokenStore
	host   *uihost.UIHost
}

// agentScopes cover the business records only: never the team or the audit log.
func agentScopes(readOnly bool) []string {
	verb := "*"
	if readOnly {
		verb = "read"
	}
	scopes := make([]string, len(managed))
	for i, e := range managed {
		scopes[i] = e + ":" + verb
	}
	return scopes
}

func (a *agentAccess) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	user, ok := auth.SessionFrom(r.Context())
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !ok || name == "" || len(name) > 100 || !textsafe.Storable(name) {
		http.Redirect(w, r, "/agents?error=name", http.StatusSeeOther)
		return
	}
	secret, _, err := auth.IssueToken(r.Context(), a.tokens, auth.TokenSpec{
		Name: name, OwnerKind: "user", OwnerID: user.GetID(), TTL: agentTokenTTL,
		Scopes: agentScopes(r.PostFormValue("access") != "update"),
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "issue token", "err", err)
		http.Redirect(w, r, "/agents?error=failed", http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.host.RenderScreen(w, r, &AgentsScreen{access: a, secret: secret}, uihost.ScreenResponse{})
}

func (a *agentAccess) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	id := r.PostFormValue("id")
	if user, ok := auth.SessionFrom(r.Context()); ok && textsafe.Storable(id) {
		if err := a.tokens.Revoke(r.Context(), id, "user", user.GetID()); err != nil {
			slog.WarnContext(r.Context(), "revoke token", "err", err)
		}
	}
	http.Redirect(w, r, "/agents", http.StatusSeeOther)
}

// AgentsScreen creates and revokes the caller's own agent tokens.
type AgentsScreen struct {
	component.ContextOnly
	access *agentAccess
	secret string
}

func (s *AgentsScreen) ScreenTitle(context.Context) string       { return "Agent access" }
func (s *AgentsScreen) ScreenDescription(context.Context) string { return "" }
func (s *AgentsScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *AgentsScreen) RenderCtx(ctx context.Context) render.HTML {
	parts := []render.HTML{ui.PageHeader(ui.PageHeaderConfig{
		Title: "Agent access", Subtitle: "Let an outside agent work with your jobs over MCP at /mcp. It can see and do only what you can.",
	})}
	if s.secret != "" {
		parts = append(parts, ui.Callout(ui.CalloutConfig{Title: "Copy this token now. It is not shown again.", Variant: ui.StatusSuccess},
			ui.CodeBlock(ui.CodeBlockConfig{Code: s.secret})))
	}
	if code := app.QueryFromContext(ctx).Get("error"); code != "" {
		parts = append(parts, ui.Callout(ui.CalloutConfig{Title: "The token was not created", Variant: ui.StatusDanger},
			render.Text("Enter a name of up to 100 characters and try again.")))
	}
	parts = append(parts, s.tokenList(ctx), ui.Section(ui.SectionConfig{Heading: "New token"},
		ui.Form(ui.FormConfig{Ctx: ctx, Action: "/actions/tokens", SubmitLabel: "Create token"},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: "Name", Required: true, MaxLength: 100}),
			ui.Select(ui.SelectConfig{Ctx: ctx, Name: "access", Label: "Access", Selected: "read", Options: []ui.SelectOption{
				{Value: "read", Text: "Read only"}, {Value: "update", Text: "Read and update"},
			}}),
		)))
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, parts...)
}

func (s *AgentsScreen) tokenList(ctx context.Context) render.HTML {
	user, ok := auth.SessionFrom(ctx)
	if !ok {
		return ""
	}
	all, err := s.access.tokens.List(ctx, "user", user.GetID())
	if err != nil {
		slog.ErrorContext(ctx, "list tokens", "err", err)
		return ui.EmptyState(ui.EmptyStateConfig{Title: "Your tokens could not be loaded", Compact: true})
	}
	live := make([]auth.APIToken, 0, len(all))
	for _, t := range all {
		if t.RevokedAt == nil {
			live = append(live, t)
		}
	}
	return ui.DataTable(ui.DataTableConfig{Ctx: ctx, Caption: "Your tokens", Responsive: ui.ResponsiveRows, Empty: ui.EmptyStateConfig{Title: "No tokens yet"}}, live,
		ui.TextColumn(ui.Column{Header: "Name", Phone: ui.PhoneTitle}, func(t auth.APIToken) string { return t.Name }),
		ui.TextColumn(ui.Column{Header: "Starts with", Phone: ui.PhoneSubtitle}, func(t auth.APIToken) string { return t.Prefix }),
		ui.TextColumn(ui.Column{Header: "Access", Phone: ui.PhoneDetail}, func(t auth.APIToken) string {
			if slices.Contains(t.Scopes, "jobs:*") {
				return "Read and update"
			}
			return "Read only"
		}),
		ui.HTMLColumn(ui.Column{Header: "", Fit: true, Phone: ui.PhoneEnd}, func(t auth.APIToken) render.HTML {
			return ui.Form(ui.FormConfig{Ctx: ctx, Action: "/actions/tokens/revoke", HideSubmit: true},
				render.Tag("input", map[string]string{"type": "hidden", "name": "id", "value": t.ID}),
				ui.Button(ui.ButtonConfig{Label: "Revoke", AriaLabel: "Revoke " + t.Name, Type: "submit", Size: ui.ButtonSizeSmall, Variant: ui.ButtonSecondary}))
		}),
	)
}
