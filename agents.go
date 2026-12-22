package main

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/docs/mcptools"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	tokenLife        = 90 * 24 * time.Hour
	agentInstruction = "FieldOps: customers, sites, technicians, jobs, notes and files of one field-service company. " +
		"You act as the person who made your token and see what they see. Move a job with jobs_schedule, jobs_start, jobs_complete or jobs_cancel, not jobs_update."
)

// agentScopes caps what any agent token can reach: records, never the team,
// the audit log or tokens. The owner's role narrows it further.
var agentScopes = []string{"jobs:*", "job_notes:*", "attachments:*", "customers:*", "sites:*", "technicians:*"}

// frameworkDocs offers the framework's own docs to a coding agent, in development only.
func frameworkDocs(s *mcp.Server) error {
	if !dev.Enabled() {
		return nil
	}
	return mcptools.Register(s)
}

// agentAccess lets a member give an outside agent a token that acts as them.
type agentAccess struct{ tokens *auth.SQLAPITokenStore }

// AgentScreen lists the caller's tokens and creates new ones.
type AgentScreen struct {
	component.ContextOnly
	access agentAccess
	tokens []auth.APIToken
}

func (*AgentScreen) ScreenTitle(context.Context) string       { return "Agent access" }
func (*AgentScreen) ScreenDescription(context.Context) string { return "" }
func (*AgentScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *AgentScreen) Load(ctx context.Context) error {
	all, err := s.access.tokens.List(ctx, "user", userID(ctx))
	if err != nil {
		return err
	}
	s.tokens = nil
	for _, t := range all {
		if t.RevokedAt == nil {
			s.tokens = append(s.tokens, t)
		}
	}
	return nil
}

func (s *AgentScreen) RenderCtx(ctx context.Context) render.HTML {
	day := func(t *time.Time, none string) string {
		if t == nil {
			return none
		}
		return t.Format(time.DateOnly)
	}
	table := ui.DataTable(ui.DataTableConfig{Ctx: ctx, Caption: "Your tokens", CaptionHidden: true}, s.tokens,
		ui.TextColumn(ui.Column{Key: "name", Header: "Name", RowHeader: true}, func(t auth.APIToken) string { return t.Name }),
		ui.TextColumn(ui.Column{Key: "prefix", Header: "Starts with"}, func(t auth.APIToken) string { return t.Prefix }),
		ui.TextColumn(ui.Column{Key: "used", Header: "Last used"}, func(t auth.APIToken) string { return day(t.LastUsedAt, "Never") }),
		ui.TextColumn(ui.Column{Key: "expires", Header: "Expires"}, func(t auth.APIToken) string { return day(t.ExpiresAt, "Never") }),
		ui.HTMLColumn(ui.Column{Key: "revoke", Header: "Revoke"}, func(t auth.APIToken) render.HTML {
			return ui.Form(ui.FormConfig{Ctx: ctx, Action: "/agents/tokens/" + t.ID + "/revoke", HideSubmit: true},
				ui.Button(ui.ButtonConfig{Label: "Revoke", AriaLabel: "Revoke " + t.Name, Type: "submit", Variant: ui.ButtonDanger}))
		}))
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Agent access",
			Subtitle: "Connect an MCP client to /mcp with a token. It sees and changes what you can, except the team and the audit log."}),
		table,
		ui.Card(ui.CardConfig{Heading: "New token", HeadingLevel: 2, Description: "It works for 90 days."},
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/agents/tokens", SubmitLabel: "Create token"},
				ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: "Name", Required: true, MaxLength: 100, Placeholder: "Planning assistant"}))))
}

// TokenScreen shows a new token, once.
type TokenScreen struct {
	component.ContextOnly
	token string
}

func (*TokenScreen) ScreenTitle(context.Context) string { return "Token created" }

func (s *TokenScreen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Card(ui.CardConfig{Heading: "Token created", HeadingLevel: 1, Description: "Copy it now. It is not shown again."},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			html.Paragraph(html.TextConfig{ID: "agent-token"}, render.Text(s.token)),
			ui.CopyButton(ui.CopyButtonConfig{Ctx: ctx, Target: "agent-token"}),
			ui.Link(ui.LinkConfig{Href: "/agents", Text: "Back to agent access"})))
}

func (a agentAccess) create(host *uihost.UIHost) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form, ok := readForm(w, r)
		if !ok {
			return
		}
		name := strings.TrimSpace(form.Get("name"))
		if name == "" || len(name) > 100 {
			http.Error(w, "give the token a name of up to 100 characters", http.StatusBadRequest)
			return
		}
		token, _, err := auth.IssueToken(r.Context(), a.tokens, auth.TokenSpec{
			Name: name, OwnerKind: "user", OwnerID: userID(r.Context()), Scopes: agentScopes, TTL: tokenLife,
		})
		if err != nil {
			http.Error(w, "could not create the token", http.StatusInternalServerError)
			return
		}
		host.RenderScreen(w, r, &TokenScreen{token: token}, uihost.ScreenResponse{})
	})
}

func (a agentAccess) revoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !textsafe.Storable(id) {
		http.NotFound(w, r)
		return
	}
	if err := a.tokens.Revoke(r.Context(), id, "user", userID(r.Context())); err != nil {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/agents", http.StatusSeeOther)
}
