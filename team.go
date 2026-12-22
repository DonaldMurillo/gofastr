package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// TeamScreen lists the company's people and adds new ones. Admins only.
type TeamScreen struct {
	component.ContextOnly
	co *company
}

func (s *TeamScreen) ScreenTitle(context.Context) string       { return "Team" }
func (s *TeamScreen) ScreenDescription(context.Context) string { return "" }
func (s *TeamScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *TeamScreen) RenderCtx(ctx context.Context) render.HTML {
	rows, err := s.co.app.MustCrudHandler("memberships").ListAll(ctx, crud.ListOptions{Limit: 200})
	if err != nil {
		slog.ErrorContext(ctx, "list team", "err", err)
		return ui.EmptyState(ui.EmptyStateConfig{Title: "The team could not be loaded"})
	}
	column := func(key, header string, phone ui.PhoneSlot) ui.ColumnOf[map[string]any] {
		return ui.TextColumn(ui.Column{Key: key, Header: header, Phone: phone}, func(row map[string]any) string { v, _ := row[key].(string); return v })
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Team", Subtitle: "Who can sign in to your company, and what they can do."}),
		ui.DataTable(ui.DataTableConfig{Ctx: ctx, Caption: "Team members", CaptionHidden: true, Responsive: ui.ResponsiveRows},
			rows, column("name", "Name", ui.PhoneTitle), column("email", "Email", ui.PhoneSubtitle), column("role", "Role", ui.PhoneDetail)),
		ui.Section(ui.SectionConfig{Heading: "Add a person"}, addMemberForm(ctx)),
	)
}

func addMemberForm(ctx context.Context) render.HTML {
	var alert render.HTML
	if msg := teamErrors[app.QueryFromContext(ctx).Get("error")]; msg != "" {
		alert = ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: "Not added"}, render.Text(msg))
	}
	field := func(label, id string, input func(headless.FieldControl) render.HTML) render.HTML {
		return ui.FormField(ui.FormFieldConfig{Label: label, For: id, Required: true, Input: input})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, alert,
		ui.Form(ui.FormConfig{Ctx: ctx, Action: "/actions/team/add", SubmitLabel: "Add person"},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: "Name", Required: true, MaxLength: 200}),
			field("Email", "member-email", func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email", NoSpellCheck: true})
			}),
			field("First password", "member-password", func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{Ctx: ctx, Field: c, Name: "password", Autocomplete: "new-password", MinLength: 8})
			}),
			ui.Select(ui.SelectConfig{Ctx: ctx, Name: "role", Label: "Role", Required: true, Selected: roleTechnician, Options: []ui.SelectOption{
				{Value: roleTechnician, Text: "Technician"}, {Value: roleDispatcher, Text: "Dispatcher"}, {Value: roleAdmin, Text: "Admin"},
			}}),
		),
	)
}

var teamErrors = map[string]string{
	"required": "Fill in every field.",
	"email":    "Enter a valid email address.",
	"password": "Use a password of at least 8 characters.",
	"taken":    "That email address already has an account.",
	"failed":   "Something went wrong. Try again.",
}

func (c *company) handleAddMember(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	next := "/team"
	if code := c.addPerson(r); code != "" {
		next += "?error=" + code
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// addPerson creates the login, then the membership, and for a technician the
// technician record that jobs are assigned to. A login whose membership
// failed belongs to no company, so it can reach nothing.
func (c *company) addPerson(r *http.Request) string {
	ctx := r.Context()
	name, role, password := strings.TrimSpace(r.PostFormValue("name")), r.PostFormValue("role"), r.PostFormValue("password")
	if name == "" || !textsafe.Storable(name) || !slices.Contains([]string{roleAdmin, roleDispatcher, roleTechnician}, role) {
		return "required"
	}
	email, err := c.auth.CanonicalEmail(r.PostFormValue("email"))
	if err != nil {
		return "email"
	}
	if auth.ValidatePasswordStrength(password) != nil {
		return "password"
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "password"
	}
	user, err := c.users.CreateUser(ctx, email, hash, []string{"user"})
	if errors.Is(err, auth.ErrEmailTaken) {
		return "taken"
	}
	if err == nil {
		err = c.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			if err := c.addMember(ctx, user, name, role); err != nil || role != roleTechnician {
				return err
			}
			_, err := c.app.MustCrudHandler("technicians").CreateOne(framework.WithServerWrites(ctx),
				map[string]any{"name": name, "userId": user.GetID()})
			return err
		})
	}
	if err != nil {
		slog.ErrorContext(ctx, "add member", "err", err)
		return "failed"
	}
	return ""
}
