package main

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"fieldops/entities"
)

// WelcomeScreen lets a signed-in user without a company create one.
type WelcomeScreen struct{ component.ContextOnly }

func (*WelcomeScreen) ScreenTitle(context.Context) string       { return "Create your company" }
func (*WelcomeScreen) ScreenDescription(context.Context) string { return "" }
func (*WelcomeScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (*WelcomeScreen) RenderCtx(ctx context.Context) render.HTML {
	var problem string
	switch app.QueryFromContext(ctx).Get("error") {
	case "name":
		problem = "Enter a company name of up to 200 characters."
	case "member":
		problem = "This account already belongs to a company."
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.Card(ui.CardConfig{
			Heading: "Create your company", HeadingLevel: 1,
			Description: "Each company has its own customers, jobs and team. To join an existing company, open the invite link its admin sent you.",
		},
			ui.Form(ui.FormConfig{Ctx: ctx, Action: "/company", SubmitLabel: "Create company"},
				ui.TextField(ui.TextFieldConfig{Name: "name", Label: "Company name", Required: true, Error: problem}),
			),
		),
	)
}

// withoutCompany keeps members off the page that creates a company.
var withoutCompany = app.PolicyFunc(func(ctx context.Context) app.Decision {
	if tenant.GetTenantID(ctx) != "" {
		return decide.Redirect("/jobs")
	}
	return decide.Allow()
})

// createCompany makes a company and its first admin in one transaction.
func createCompany(fw *framework.App) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		form, ok := readForm(w, r)
		if !ok {
			return
		}
		user := auth.GetCurrentUser(r.Context())
		name := strings.TrimSpace(form.Get("name"))
		if name == "" || utf8.RuneCountInString(name) > 200 {
			http.Redirect(w, r, "/welcome?error=name", http.StatusSeeOther)
			return
		}
		err := fw.InTx(r.Context(), func(ctx context.Context, _ *sql.Tx) error {
			company, err := fw.MustCrudHandler("companies").CreateOne(ctx, map[string]any{"name": name})
			if err != nil {
				return err
			}
			id, _ := company["id"].(string)
			return addMember(tenant.SetTenantID(ctx, id), fw, user, entities.RoleAdmin)
		})
		if err != nil {
			fw.Logger().ErrorContext(r.Context(), "create company", "error", err)
			http.Redirect(w, r, "/welcome?error=member", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	}
}

// addMember puts user into the company on ctx. The unique index on user_id
// refuses a second company for one account.
func addMember(ctx context.Context, fw *framework.App, user auth.User, role string) error {
	trusted := crud.WithElevation(crud.WithServerWrites(ctx), "memberships")
	_, err := fw.MustCrudHandler("memberships").CreateOne(trusted, map[string]any{
		"userId": user.GetID(), "email": user.GetEmail(), "role": role,
	})
	return err
}
