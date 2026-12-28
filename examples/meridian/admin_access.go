package main

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// meridianCapabilities are the permissions Meridian checks: the plan
// catalog's writes (entities/plans.go) and the state override on the
// two entities with a lifecycle. The admin's Roles page draws a row for
// each.
var meridianCapabilities = []access.Permission{
	"plans:write", "plans:admin",
	"invoices:override_state", "subscriptions:override_state",
}

// seedRoles declares the capabilities and the roles a billing team
// splits the back office into, beside admin's Wildcard. Grants made on
// the Roles page persist through adminGrantStore and win over these.
func seedRoles(p *access.RolePolicy) error {
	p.Register(meridianCapabilities...)
	for _, r := range []struct {
		role  string
		perms []access.Permission
	}{
		{"billing", []access.Permission{"plans:write", "invoices:override_state", "subscriptions:override_state"}},
		{"support", []access.Permission{"subscriptions:override_state"}},
	} {
		if err := p.Grant(r.role, r.perms...); err != nil {
			return fmt.Errorf("seed role %s: %w", r.role, err)
		}
	}
	return nil
}

// adminGrantStore keeps the Roles page's grants and revokes in the app's
// database and loads them over the seeded roles at boot.
func adminGrantStore(db *sql.DB, p *access.RolePolicy) (*access.GrantStore, error) {
	if db == nil || p == nil {
		return nil, nil
	}
	ctx := context.Background()
	s := framework.NewGrantStore(db, p)
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, fmt.Errorf("grant store: %w", err)
	}
	if err := s.LoadInto(ctx, p); err != nil {
		return nil, fmt.Errorf("grant store: %w", err)
	}
	return s, nil
}
