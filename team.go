package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"

	"local/fieldops/entities"
)

const inviteTTL = 7 * 24 * time.Hour

var errInvite = errors.New("invite is unknown, used or expired")

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func (m *memberStore) createInvite(ctx context.Context, role, name string) (code string, err error) {
	code = rand.Text()
	_, err = m.app.MustCrudHandler("invites").CreateOne(ctx, map[string]any{
		"codeHash": hashCode(code), "companyId": tenant.GetTenantID(ctx), "role": role, "name": name,
		"expiresUnix": time.Now().Add(inviteTTL).Unix(),
	})
	return code, err
}

// acceptInvite spends the code once and joins userID to its company.
func (m *memberStore) acceptInvite(ctx context.Context, userID, code string) error {
	return m.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var company, role, name string
		err := tx.QueryRowContext(ctx, `UPDATE invites SET used_by = $1
			WHERE code_hash = $2 AND used_by IS NULL AND expires_unix > $3
			RETURNING company_id, role, name`, userID, hashCode(code), time.Now().Unix()).Scan(&company, &role, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return errInvite
		} else if err != nil {
			return err
		}
		ctx = tenant.SetTenantID(ctx, company)
		member := map[string]any{"userId": userID, "companyId": company, "role": role}
		if role == "technician" {
			tech, err := m.app.MustCrudHandler("technicians").CreateOne(ctx, map[string]any{"name": name})
			if err != nil {
				return err
			}
			member["technicianId"] = tech["id"]
		}
		_, err = m.app.MustCrudHandler("memberships").CreateOne(ctx, member)
		return err
	})
}

type teamMember struct{ userID, email, role string }

func (m *memberStore) team(ctx context.Context) ([]teamMember, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT m.user_id, u.email, m.role FROM memberships m
		JOIN auth_users u ON u.id = m.user_id WHERE m.company_id = $1 ORDER BY u.email`, tenant.GetTenantID(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []teamMember
	for rows.Next() {
		var t teamMember
		if err := rows.Scan(&t.userID, &t.email, &t.role); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TeamScreen lists members and invites new ones. inviteURL is set right after an invite is made.
type TeamScreen struct {
	component.ContextOnly
	members   *memberStore
	inviteURL string
}

func (s *TeamScreen) ScreenTitle(context.Context) string       { return "Team" }
func (s *TeamScreen) ScreenDescription(context.Context) string { return "Members and invitations." }
func (s *TeamScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *TeamScreen) RenderCtx(ctx context.Context) render.HTML {
	team, err := s.members.team(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "list team", "error", err)
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: "The team could not be loaded."})
	}
	rows := make([]render.HTML, 0, len(team))
	for _, t := range team {
		cell := []render.HTML{render.Text(t.email), ui.StatusBadge(ui.StatusBadgeConfig{Label: t.role})}
		if t.userID != userID(ctx) {
			cell = append(cell, ui.Form(ui.FormConfig{Ctx: ctx, Action: "/team/remove", Method: "POST", HideSubmit: true},
				html.Input(html.InputConfig{Type: "hidden", Name: "user", Value: t.userID}),
				ui.Button(ui.ButtonConfig{Label: "Remove " + t.email, Type: "submit", Variant: ui.ButtonGhost})))
		}
		rows = append(rows, ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, cell...))
	}
	var notice render.HTML
	if s.inviteURL != "" {
		notice = ui.Callout(ui.CalloutConfig{Title: "Invitation ready"},
			html.Paragraph(html.TextConfig{}, render.Text("Send this link to one person. It works once, for 7 days, and is not shown again.")),
			ui.CodeBlock(ui.CodeBlockConfig{Code: s.inviteURL}))
	}
	options := make([]ui.SelectOption, len(entities.Roles))
	for i, r := range entities.Roles {
		options[i] = ui.SelectOption{Value: r, Text: r}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Team"}),
		notice,
		ui.Section(ui.SectionConfig{Heading: "Members"}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, rows...)),
		ui.Section(ui.SectionConfig{Heading: "Invite someone"},
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/team/invite", Method: "POST", SubmitLabel: "Create invitation"},
				ui.TextField(ui.TextFieldConfig{Ctx: ctx, Label: "Name", Name: "name", Required: true, MaxLength: 200}),
				ui.Select(ui.SelectConfig{Ctx: ctx, Label: "Role", Name: "role", Required: true, Options: options, Selected: "technician"}),
			)),
	)
}

// JoinScreen confirms joining a company through an invitation link.
type JoinScreen struct{ component.ContextOnly }

func (s *JoinScreen) ScreenTitle(context.Context) string { return "Join your team" }
func (s *JoinScreen) ScreenDescription(context.Context) string {
	return "Accept an invitation to a company."
}
func (s *JoinScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *JoinScreen) RenderCtx(ctx context.Context) render.HTML {
	var alert render.HTML
	switch app.QueryFromContext(ctx).Get("error") {
	case "member":
		alert = render.Text("You already belong to a company.")
	case "invite":
		alert = render.Text("This invitation is not valid. Ask for a new one.")
	}
	return ui.AuthCard(ui.AuthCardConfig{Title: "Join your team", Alert: alert,
		Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/join", Method: "POST", SubmitLabel: "Join", SubmitFullWidth: true},
			html.Input(html.InputConfig{Type: "hidden", Name: "code", Value: app.QueryFromContext(ctx).Get("code")})),
	})
}

func registerTeam(fwApp *framework.App, site *app.App, host *uihost.UIHost, members *memberStore) {
	site.RegisterScreen(app.NewScreen("/team", &TeamScreen{members: members}).WithPolicy(permissionPolicy("team:manage")), nil)
	site.RegisterScreen(app.NewScreen("/join", &JoinScreen{}).WithPolicy(auth.SessionPolicy(auth.WithRedirect("/login"))), nil)

	session := auth.RequireSession(auth.WithRedirectOnFail("/login"))
	team := fwApp.Router().Group("/team", session, framework.RequirePermission("team:manage"))
	team.PostFunc("/invite", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		role, name := r.PostFormValue("role"), strings.TrimSpace(r.PostFormValue("name"))
		if !slices.Contains(entities.Roles, role) || name == "" || len([]rune(name)) > 200 || !textsafe.Storable(name) {
			http.Error(w, "Enter a name and pick a role.", http.StatusBadRequest)
			return
		}
		code, err := members.createInvite(r.Context(), role, name)
		if err != nil {
			serverError(w, r, "create invite", err)
			return
		}
		link := baseURL() + "/join?code=" + url.QueryEscape(code)
		host.RenderScreen(w, r, &TeamScreen{members: members, inviteURL: link}, uihost.ScreenResponse{Status: http.StatusOK})
	})
	team.PostFunc("/remove", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		target := r.PostFormValue("user")
		if target == userID(r.Context()) || !textsafe.Storable(target) {
			http.Error(w, "You cannot remove yourself.", http.StatusBadRequest)
			return
		}
		if err := members.remove(r.Context(), target); errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			serverError(w, r, "remove member", err)
			return
		}
		http.Redirect(w, r, "/team", http.StatusSeeOther)
	})
	fwApp.Router().Group("/join", session).PostFunc("", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		if tenant.GetTenantID(r.Context()) != "" {
			http.Redirect(w, r, "/join?error=member", http.StatusSeeOther)
			return
		}
		err := members.acceptInvite(r.Context(), userID(r.Context()), r.PostFormValue("code"))
		if errors.Is(err, errInvite) {
			http.Redirect(w, r, "/join?error=invite", http.StatusSeeOther)
			return
		} else if err != nil {
			serverError(w, r, "accept invite", err)
			return
		}
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	})
}

// remove takes a user out of the caller's company.
func (m *memberStore) remove(ctx context.Context, target string) error {
	var id string
	err := m.db.QueryRowContext(ctx, `SELECT id FROM memberships WHERE user_id = $1 AND company_id = $2`, target, tenant.GetTenantID(ctx)).Scan(&id)
	if err != nil {
		return err
	}
	return m.app.MustCrudHandler("memberships").DeleteOne(ctx, id)
}

func serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), what, "error", err)
	http.Error(w, "Something went wrong. Try again.", http.StatusInternalServerError)
}

func baseURL() string { return strings.TrimRight(getEnv("APP_BASE_URL", "http://localhost:8080"), "/") }
