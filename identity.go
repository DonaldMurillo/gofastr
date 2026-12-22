package main

import (
	"context"
	"database/sql"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// directory answers which company the signed-in user belongs to. It asks the
// database each time, so a removed member loses access on the next request.
type directory struct{ db *sql.DB }

type membership struct{ CompanyID, Role string }

func (d directory) lookup(ctx context.Context) (membership, bool) {
	var m membership
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return m, false
	}
	const q = `SELECT tenant_id, role FROM memberships WHERE user_id = $1`
	row := d.db.QueryRowContext(ctx, q, user.GetID())
	if tx, ok := framework.TxFromContext(ctx); ok {
		row = tx.QueryRowContext(ctx, q, user.GetID())
	}
	err := row.Scan(&m.CompanyID, &m.Role)
	return m, err == nil
}

func userID(ctx context.Context) string {
	if user := auth.GetCurrentUser(ctx); user != nil {
		return user.GetID()
	}
	return ""
}

func (d directory) company(ctx context.Context) string {
	m, _ := d.lookup(ctx)
	return m.CompanyID
}

func (d directory) companyName(ctx context.Context) string {
	var name string
	err := d.db.QueryRowContext(ctx, `SELECT name FROM companies WHERE id = $1`, tenant.GetTenantID(ctx)).Scan(&name)
	if err != nil {
		return ""
	}
	return name
}

// memberOnly sends a signed-in user without a company to the page that creates one.
var memberOnly = app.PolicyFunc(func(ctx context.Context) app.Decision {
	if tenant.GetTenantID(ctx) == "" {
		return decide.Redirect("/welcome")
	}
	return decide.Allow()
})
