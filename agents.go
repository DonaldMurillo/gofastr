package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const tokenTTL = 90 * 24 * time.Hour

// tokenScopes narrow what the owner's role already allows; they never widen it.
var tokenScopes = map[string][]string{
	"read": {"jobs:read", "job_notes:read", "job_files:read", "customers:read", "sites:read", "technicians:read"},
	"update": {"jobs:read", "jobs:write", "jobs:update", "job_notes:read", "job_notes:write", "job_notes:create",
		"job_files:read", "customers:read", "sites:read", "technicians:read"},
}

// AgentsScreen manages the caller's API tokens. issued is the new token, shown once.
type AgentsScreen struct {
	component.ContextOnly
	tokens auth.APITokenStore
	issued string
}

func (s *AgentsScreen) ScreenTitle(context.Context) string { return "Agent access" }
func (s *AgentsScreen) ScreenDescription(context.Context) string {
	return "Tokens that let an agent work with your jobs over MCP."
}
func (s *AgentsScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *AgentsScreen) RenderCtx(ctx context.Context) render.HTML {
	list, err := s.tokens.List(ctx, "user", userID(ctx))
	if err != nil {
		slog.ErrorContext(ctx, "list tokens", "error", err)
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: "Your tokens could not be loaded."})
	}
	rows := []render.HTML{}
	for _, t := range list {
		if t.RevokedAt != nil {
			continue
		}
		rows = append(rows, ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, render.Text(t.Name),
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/agents/revoke", Method: "POST", HideSubmit: true},
				html.Input(html.InputConfig{Type: "hidden", Name: "id", Value: t.ID}),
				ui.Button(ui.ButtonConfig{Label: "Revoke " + t.Name, Type: "submit", Variant: ui.ButtonGhost}))))
	}
	if len(rows) == 0 {
		rows = append(rows, ui.Muted(render.Text("No tokens yet")))
	}
	var notice render.HTML
	if s.issued != "" {
		notice = ui.Callout(ui.CalloutConfig{Title: "Token created"},
			html.Paragraph(html.TextConfig{}, render.Text("Copy it now; it is not shown again. Point the agent at "+baseURL()+"/mcp and send it as a Bearer token.")),
			ui.CodeBlock(ui.CodeBlockConfig{Code: s.issued}))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Agent access", Subtitle: "An agent with your token sees what you see and can do no more than you can."}),
		notice,
		ui.Section(ui.SectionConfig{Heading: "Your tokens"}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, rows...)),
		ui.Section(ui.SectionConfig{Heading: "New token"},
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/agents/create", Method: "POST", SubmitLabel: "Create token"},
				ui.TextField(ui.TextFieldConfig{Ctx: ctx, Label: "Name", Name: "name", Required: true, MaxLength: 100}),
				ui.Select(ui.SelectConfig{Ctx: ctx, Label: "Access", Name: "access", Required: true, Selected: "update", Options: []ui.SelectOption{
					{Value: "update", Text: "Read, update jobs and add notes"}, {Value: "read", Text: "Read only"},
				}}),
			)),
	)
}

func registerAgents(fwApp *framework.App, site *app.App, host *uihost.UIHost, tokens auth.APITokenStore) {
	site.RegisterScreen(app.NewScreen("/agents", &AgentsScreen{tokens: tokens}).WithPolicy(permissionPolicy("jobs:read")), nil)

	// RequireSession refuses API tokens, so a token cannot mint or revoke tokens.
	agents := fwApp.Router().Group("/agents", auth.RequireSession(auth.WithRedirectOnFail("/login")), framework.RequirePermission("jobs:read"))
	agents.PostFunc("/create", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		name, scopes := strings.TrimSpace(r.PostFormValue("name")), tokenScopes[r.PostFormValue("access")]
		if name == "" || len([]rune(name)) > 100 || !textsafe.Storable(name) || scopes == nil {
			http.Error(w, "Enter a name and pick an access level.", http.StatusBadRequest)
			return
		}
		token, _, err := auth.IssueToken(r.Context(), tokens, auth.TokenSpec{
			Name: name, OwnerKind: "user", OwnerID: userID(r.Context()), Scopes: scopes, TTL: tokenTTL,
		})
		if err != nil {
			serverError(w, r, "issue token", err)
			return
		}
		host.RenderScreen(w, r, &AgentsScreen{tokens: tokens, issued: token}, uihost.ScreenResponse{Status: http.StatusOK})
	})
	agents.PostFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		id := r.PostFormValue("id")
		if !textsafe.Storable(id) {
			http.NotFound(w, r)
			return
		}
		if err := tokens.Revoke(r.Context(), id, "user", userID(r.Context())); errors.Is(err, auth.ErrTokenNotFound) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			serverError(w, r, "revoke token", err)
			return
		}
		http.Redirect(w, r, "/agents", http.StatusSeeOther)
	})
}
