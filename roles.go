package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/hook"

	"fieldops/entities"
)

// newPolicy says what each role may do. Which rows a technician sees is
// decided by technicianRows.
func newPolicy() (*framework.RolePolicy, error) {
	p := framework.NewRolePolicy().StrictCapabilities()
	office := []access.Permission{"jobs:dispatch", "emails:read"}
	for _, name := range []string{"customers", "sites", "technicians", "jobs", "job_notes", "attachments"} {
		for _, verb := range []string{"read", "create", "update", "delete"} {
			office = append(office, access.Permission(name+":"+verb))
		}
	}
	p.Register(office...)
	p.Register("team:manage")
	if err := p.Grant(entities.RoleAdmin, append(office, "team:manage")...); err != nil {
		return nil, err
	}
	if err := p.Grant(entities.RoleDispatcher, office...); err != nil {
		return nil, err
	}
	return p, p.Grant(entities.RoleTechnician,
		"customers:read", "sites:read", "technicians:read",
		"jobs:read", "jobs:update", "job_notes:read", "job_notes:create",
		"attachments:read", "attachments:create")
}

// roles is the caller's role in their company, asked afresh on each request.
func (d directory) roles(ctx context.Context) []string {
	if m, ok := d.lookup(ctx); ok {
		return []string{m.Role}
	}
	return nil
}

// may gates a screen on a permission: 403 without it.
func may(permission access.Permission) app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if !access.Can(ctx, permission) {
			return decide.Block(http.StatusForbidden)
		}
		return decide.Allow()
	})
}

const myTechnicians = `SELECT id FROM technicians WHERE user_id = $1`

// technicianRows is what a technician may see of each entity, given their user id.
var technicianRows = map[string]string{
	"jobs":        `technician_id IN (` + myTechnicians + `)`,
	"technicians": `user_id = $1`,
	"customers":   `id IN (SELECT customer_id FROM jobs WHERE technician_id IN (` + myTechnicians + `))`,
	"sites":       `id IN (SELECT site_id FROM jobs WHERE technician_id IN (` + myTechnicians + `))`,
	"emails":      `1 = 0 AND id = $1`,
	"attachments": `job_id IN (SELECT id FROM jobs WHERE technician_id IN (` + myTechnicians + `))`,
	"job_notes":   `job_id IN (SELECT id FROM jobs WHERE technician_id IN (` + myTechnicians + `))`,
}

// seesWholeCompany is false for technicians and for a caller with no known role.
func seesWholeCompany(ctx context.Context) bool {
	roles := framework.GetRoles(ctx)
	return slices.Contains(roles, entities.RoleAdmin) || slices.Contains(roles, entities.RoleDispatcher)
}

// isAdmin says who may see the audit log.
func isAdmin(ctx context.Context) bool {
	return slices.Contains(framework.GetRoles(ctx), entities.RoleAdmin)
}

// audited lists the entities whose changes are recorded.
var audited = []string{"jobs", "job_notes", "attachments", "customers", "sites", "technicians", "memberships"}

var technicianEdit = i18n.Define("fieldops.technician_edit", "Technicians can change a job's description and status only.")

// officeOnly holds the job fields a technician may not write. The hook also
// sees form keys that are no field at all, such as _csrf.
var officeOnly = map[string]bool{
	"title": true, "customerid": true, "siteid": true, "technicianid": true, "scheduledfor": true,
}

func fold(key string) string { return strings.ToLower(strings.ReplaceAll(key, "_", "")) }

// guardRows applies technicianRows to every read and, through BeforeGet, to every write.
func guardRows(fw *framework.App) {
	for name, where := range technicianRows {
		framework.OnBeforeList(fw, name, func(ctx context.Context, p *hook.ListPayload) error {
			if !seesWholeCompany(ctx) {
				p.AddWhere(where, userID(ctx))
			}
			return nil
		})
		framework.OnBeforeGet(fw, name, func(ctx context.Context, p *hook.GetPayload) error {
			if !seesWholeCompany(ctx) {
				p.AddWhere(where, userID(ctx))
			}
			return nil
		})
	}
	fw.HookRegistry("jobs").RegisterHook(framework.BeforeUpdate, func(ctx context.Context, data any) error {
		if seesWholeCompany(ctx) || crud.TransitionFromContext(ctx) != "" {
			return nil
		}
		patch, ok := data.(map[string]any)
		if !ok {
			return fmt.Errorf("unexpected patch %T", data)
		}
		for key := range patch {
			if officeOnly[fold(key)] {
				return forbid(ctx, handler.Fail(http.StatusForbidden, technicianEdit))
			}
		}
		return nil
	})
}
