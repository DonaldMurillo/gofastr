package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"

	"fieldops/entities"
)

// roleOptions words the roles for people.
var roleOptions = []ui.SelectOption{
	{Value: entities.RoleTechnician, Text: "Technician"},
	{Value: entities.RoleDispatcher, Text: "Dispatcher"},
	{Value: entities.RoleAdmin, Text: "Admin"},
}

// TeamScreen lists members and creates invites. Admins only.
type TeamScreen struct {
	component.ContextOnly
	team        team
	members     []map[string]any
	technicians []ui.SelectOption
}

func (*TeamScreen) ScreenTitle(context.Context) string       { return "Team" }
func (*TeamScreen) ScreenDescription(context.Context) string { return "" }
func (*TeamScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *TeamScreen) Load(ctx context.Context) error {
	var err error
	if s.members, err = s.team.fw.MustCrudHandler("memberships").ListAll(ctx, crud.ListOptions{Limit: 200}); err != nil {
		return err
	}
	rows, err := s.team.fw.MustCrudHandler("technicians").ListAll(ctx, crud.ListOptions{Limit: 200})
	if err != nil {
		return err
	}
	s.technicians = []ui.SelectOption{{Value: "", Text: "Create a new technician record"}}
	for _, row := range rows {
		if row["userId"] == nil {
			s.technicians = append(s.technicians, ui.SelectOption{Value: fmt.Sprint(row["id"]), Text: fmt.Sprint(row["name"])})
		}
	}
	return nil
}

func (s *TeamScreen) RenderCtx(ctx context.Context) render.HTML {
	var alert render.HTML
	if app.QueryFromContext(ctx).Get("error") == "last-admin" {
		alert = ui.Callout(ui.CalloutConfig{Title: "Not changed"}, render.Text("A company needs at least one admin."))
	}
	path := func(m map[string]any, verb string) string { return fmt.Sprintf("/team/members/%s/%s", m["id"], verb) }
	table := ui.DataTable(ui.DataTableConfig{Ctx: ctx, Caption: "Members", CaptionHidden: true}, s.members,
		ui.TextColumn(ui.Column{Key: "email", Header: "Email"}, func(m map[string]any) string { return fmt.Sprint(m["email"]) }),
		ui.HTMLColumn(ui.Column{Key: "role", Header: "Role"}, func(m map[string]any) render.HTML {
			return ui.Form(ui.FormConfig{Ctx: ctx, Action: path(m, "role"), SubmitLabel: "Change role"},
				ui.Select(ui.SelectConfig{Ctx: ctx, ID: "role-" + fmt.Sprint(m["id"]), Name: "role", Label: "Role of " + fmt.Sprint(m["email"]),
					LabelHidden: true, Options: roleOptions, Selected: fmt.Sprint(m["role"])}))
		}),
		ui.HTMLColumn(ui.Column{Key: "remove", Header: "Remove"}, func(m map[string]any) render.HTML {
			return ui.Form(ui.FormConfig{Ctx: ctx, Action: path(m, "remove"), HideSubmit: true},
				ui.Button(ui.ButtonConfig{Label: "Remove", AriaLabel: "Remove " + fmt.Sprint(m["email"]), Type: "submit", Variant: ui.ButtonDanger}))
		}),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Team", Subtitle: "Admins manage the team, dispatchers plan jobs, technicians see their own jobs."}),
		alert, table,
		ui.Card(ui.CardConfig{Heading: "Invite someone", HeadingLevel: 2, Description: "You get a link to send them. It works once, for seven days."},
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/team/invites", SubmitLabel: "Create invite"},
				ui.Select(ui.SelectConfig{Ctx: ctx, Name: "role", Label: "Role", Options: roleOptions}),
				ui.Select(ui.SelectConfig{Ctx: ctx, Name: "technician_id", Label: "Technician record", Options: s.technicians, Help: "Used only when the role is Technician."}),
			)),
	)
}

// InviteScreen shows a new invite link, once.
type InviteScreen struct {
	component.ContextOnly
	link string
}

func (*InviteScreen) ScreenTitle(context.Context) string { return "Invite created" }

func (s *InviteScreen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Card(ui.CardConfig{Heading: "Invite created", HeadingLevel: 1, Description: "Copy this link now. It is not shown again."},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			html.Paragraph(html.TextConfig{ID: "invite-link"}, render.Text(s.link)),
			ui.CopyButton(ui.CopyButtonConfig{Ctx: ctx, Target: "invite-link"}),
			ui.Link(ui.LinkConfig{Href: "/team", Text: "Back to team"})))
}

func (t team) createInvite(host *uihost.UIHost) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form, ok := readForm(w, r)
		if !ok {
			return
		}
		code, err := t.invite(r.Context(), form.Get("role"), form.Get("technician_id"))
		if err != nil {
			t.fw.Logger().WarnContext(r.Context(), "create invite", "error", reason(err))
			http.Error(w, "could not create the invite", http.StatusBadRequest)
			return
		}
		host.RenderScreen(w, r, &InviteScreen{link: publicURL(r) + "/join?code=" + code}, uihost.ScreenResponse{})
	})
}

// JoinScreen accepts an invite.
type JoinScreen struct{ component.ContextOnly }

func (*JoinScreen) ScreenTitle(context.Context) string       { return "Join a company" }
func (*JoinScreen) ScreenDescription(context.Context) string { return "" }
func (*JoinScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (*JoinScreen) RenderCtx(ctx context.Context) render.HTML {
	q := app.QueryFromContext(ctx)
	problems := map[string]string{
		"invite": "This invite is unknown, used or expired. Ask for a new one.",
		"member": "This account already belongs to a company.",
		"failed": "Something went wrong. Try again.",
	}
	var alert render.HTML
	if text, ok := problems[q.Get("error")]; ok {
		alert = render.Text(text)
	}
	var nameProblem string
	if q.Get("error") == "name" {
		nameProblem = "Enter your name."
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.AuthCard(ui.AuthCardConfig{Title: "Join a company", Alert: alert,
			Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/join", SubmitLabel: "Join"},
				html.Input(html.InputConfig{Type: "hidden", Name: "code", Value: q.Get("code")}),
				ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: "Your name", Required: true, AutoComplete: "name", Error: nameProblem}),
			)}))
}
