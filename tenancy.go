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
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// member is the signed-in user's place in their company.
type member struct {
	CompanyID, Role, Name string
}

type memberKey struct{}

// company groups the account code that spans auth and the tenant tables.
type company struct {
	app   *framework.App
	db    *sql.DB
	auth  *auth.AuthManager
	users *auth.EntityUserStore
}

func memberFrom(ctx context.Context) (member, bool) {
	m, ok := ctx.Value(memberKey{}).(member)
	return m, ok
}

// loadMember finds the caller's membership once per request. Any failure
// leaves the request with no company, which every tenant check refuses.
func (c *company) loadMember(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := auth.GetCurrentUser(r.Context()); user != nil {
			var m member
			err := c.db.QueryRowContext(r.Context(),
				`SELECT tenant_id, role, name FROM memberships WHERE user_id = $1`, user.GetID()).
				Scan(&m.CompanyID, &m.Role, &m.Name)
			if err == nil {
				r = r.WithContext(context.WithValue(r.Context(), memberKey{}, m))
			} else if !errors.Is(err, sql.ErrNoRows) {
				slog.ErrorContext(r.Context(), "load membership", "err", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func resolveTenant() func(http.Handler) http.Handler {
	return tenant.ResolveMiddleware(func(ctx context.Context) string {
		m, _ := memberFrom(ctx)
		return m.CompanyID
	})
}

// create makes a company and its first member in one transaction.
func (c *company) create(ctx context.Context, user auth.User, name, person string) error {
	return c.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		row, err := c.app.MustCrudHandler("companies").CreateOne(ctx, map[string]any{"name": name})
		if err != nil {
			return fmt.Errorf("create company: %w", err)
		}
		ctx = framework.SetTenantID(ctx, fmt.Sprint(row["id"]))
		return c.addMember(ctx, user, person, roleAdmin)
	})
}

func (c *company) addMember(ctx context.Context, user auth.User, person, role string) error {
	_, err := c.app.MustCrudHandler("memberships").CreateOne(ctx, map[string]any{
		"userId": user.GetID(), "email": user.GetEmail(), "name": person, "role": role,
	})
	if err != nil {
		return fmt.Errorf("add member: %w", err)
	}
	return nil
}

// companyPolicy sends a signed-in user with no company to the setup screen.
var companyPolicy = app.PolicyFunc(func(ctx context.Context) app.Decision {
	if _, ok := memberFrom(ctx); ok {
		return decide.Allow()
	}
	return decide.Redirect("/onboarding")
})

func (c *company) handleOnboarding(w http.ResponseWriter, r *http.Request) {
	user := auth.GetCurrentUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if _, ok := memberFrom(r.Context()); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !parseForm(w, r) {
		return
	}
	name, person := strings.TrimSpace(r.PostFormValue("company")), strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || person == "" || !textsafe.Storable(name) || !textsafe.Storable(person) {
		http.Redirect(w, r, "/onboarding?error=required", http.StatusSeeOther)
		return
	}
	if err := c.create(r.Context(), user, name, person); err != nil {
		slog.ErrorContext(r.Context(), "onboarding", "err", err)
		http.Redirect(w, r, "/onboarding?error=failed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
