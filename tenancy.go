package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// memberStore reads which company a user belongs to.
type memberStore struct {
	app *framework.App
	db  *sql.DB
}

// companyID resolves the request's tenant from the signed-in user, never from request input.
func (m *memberStore) companyID(ctx context.Context) string {
	company, _ := m.membership(ctx)
	return company
}

// roles resolves the signed-in user's role in their company.
func (m *memberStore) roles(ctx context.Context) []string {
	if _, role := m.membership(ctx); role != "" {
		return []string{role}
	}
	return nil
}

func (m *memberStore) membership(ctx context.Context) (company, role string) {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return "", ""
	}
	err := m.db.QueryRowContext(ctx, `SELECT company_id, role FROM memberships WHERE user_id = $1`, user.GetID()).Scan(&company, &role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.ErrorContext(ctx, "resolve membership", "error", err)
	}
	return company, role
}

// createCompany makes a company with userID as its admin.
func (m *memberStore) createCompany(ctx context.Context, userID, name string) error {
	return m.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		company, err := m.app.MustCrudHandler("companies").CreateOne(ctx, map[string]any{"name": name})
		if err != nil {
			return err
		}
		ctx = tenant.SetTenantID(ctx, fmt.Sprint(company["id"]))
		_, err = m.app.MustCrudHandler("memberships").CreateOne(ctx, map[string]any{"userId": userID, "companyId": company["id"], "role": "admin"})
		return err
	})
}

// memberPolicy admits signed-in company members and sends everyone else to the step they miss.
func memberPolicy() app.Policy {
	signedIn := auth.SessionPolicy(auth.WithRedirect("/login"))
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if d := signedIn.Decide(ctx); d.Kind != app.DecisionAllow {
			return d
		}
		if tenant.GetTenantID(ctx) == "" {
			return decide.Redirect("/welcome")
		}
		return decide.Allow()
	})
}

// permissionPolicy is memberPolicy plus a permission; a member without it gets 403.
func permissionPolicy(permission access.Permission) app.Policy {
	member := memberPolicy()
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if d := member.Decide(ctx); d.Kind != app.DecisionAllow {
			return d
		}
		if !access.Can(ctx, permission) {
			return decide.Block(http.StatusForbidden)
		}
		return decide.Allow()
	})
}

// homePolicy shows home to visitors and members, and sends a user with no company to set one up.
func homePolicy() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if auth.GetCurrentUser(ctx) != nil && tenant.GetTenantID(ctx) == "" {
			return decide.Redirect("/welcome")
		}
		return decide.Allow()
	})
}

// WelcomeScreen asks a new user to name their company.
type WelcomeScreen struct{ component.ContextOnly }

func (s *WelcomeScreen) ScreenTitle(context.Context) string { return "Set up your company" }
func (s *WelcomeScreen) ScreenDescription(context.Context) string {
	return "Create the company your jobs and customers belong to."
}
func (s *WelcomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *WelcomeScreen) RenderCtx(ctx context.Context) render.HTML {
	var alert render.HTML
	if app.QueryFromContext(ctx).Get("error") != "" {
		alert = render.Text("Enter a company name of up to 200 characters.")
	}
	return ui.AuthCard(ui.AuthCardConfig{
		Title: "Set up your company",
		Alert: alert,
		Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/welcome", Method: "POST", SubmitLabel: "Create company", SubmitFullWidth: true},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Label: "Company name", Name: "company", Required: true, MaxLength: 200}),
		),
	})
}

func registerWelcome(fwApp *framework.App, site *app.App, members *memberStore) {
	signedIn := auth.SessionPolicy(auth.WithRedirect("/login"))
	newcomer := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if d := signedIn.Decide(ctx); d.Kind != app.DecisionAllow {
			return d
		}
		if tenant.GetTenantID(ctx) != "" {
			return decide.Redirect("/jobs")
		}
		return decide.Allow()
	})
	site.RegisterScreen(app.NewScreen("/welcome", &WelcomeScreen{}).WithPolicy(newcomer), nil)
	signedInRoutes := fwApp.Router().Group("/welcome", auth.RequireSession(auth.WithRedirectOnFail("/login")))
	signedInRoutes.PostFunc("", func(w http.ResponseWriter, r *http.Request) {
		if !parseForm(w, r) {
			return
		}
		name := strings.TrimSpace(r.PostFormValue("company"))
		if name == "" || len([]rune(name)) > 200 || !textsafe.Storable(name) {
			http.Redirect(w, r, "/welcome?error=name", http.StatusSeeOther)
			return
		}
		if tenant.GetTenantID(r.Context()) == "" {
			if err := members.createCompany(r.Context(), auth.GetCurrentUser(r.Context()).GetID(), name); err != nil {
				slog.ErrorContext(r.Context(), "create company", "error", err)
				http.Error(w, "Could not create the company. Try again.", http.StatusInternalServerError)
				return
			}
		}
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	})
}

const maxFormBytes = 64 << 10

// parseForm reads a small form post, answering 413 or 400 itself when it cannot.
func parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	err := r.ParseForm()
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		http.Error(w, "Request too large.", http.StatusRequestEntityTooLarge)
	case err != nil:
		http.Error(w, "Malformed form.", http.StatusBadRequest)
	}
	return err == nil
}
