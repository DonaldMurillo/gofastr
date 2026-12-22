package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

const (
	roleAdmin      = "admin"
	roleDispatcher = "dispatcher"
	roleTechnician = "technician"

	permTeam  access.Permission = "team:manage"
	permAudit access.Permission = "audit:read"
)

var managed = []string{"customers", "sites", "technicians", "jobs", "job_notes", "job_files"}

// newPolicy grants each role its permissions. The verbs match the API token
// scopes: read, create, write, delete.
func newPolicy() (*access.RolePolicy, error) {
	p := framework.NewRolePolicy().StrictCapabilities()
	var staff []access.Permission
	for _, e := range managed {
		for _, verb := range []string{"read", "create", "write", "delete"} {
			staff = append(staff, access.Permission(e+":"+verb))
		}
	}
	staff = append(staff, "jobs:cancel", "customer_emails:read")
	admin := append([]access.Permission{permTeam, permAudit}, staff...)
	p.Register(admin...)
	if err := p.Grant(roleAdmin, admin...); err != nil {
		return nil, err
	}
	if err := p.Grant(roleDispatcher, staff...); err != nil {
		return nil, err
	}
	err := p.Grant(roleTechnician,
		"jobs:read", "jobs:write", "customers:read", "sites:read", "technicians:read",
		"job_notes:read", "job_notes:create", "job_files:read", "job_files:create")
	return p, err
}

// memberRoles reads the role from the membership, never from the client.
func memberRoles(ctx context.Context) []string {
	if m, ok := memberFrom(ctx); ok {
		return []string{m.Role}
	}
	return nil
}

func isTechnician(ctx context.Context) bool {
	m, ok := memberFrom(ctx)
	return ok && m.Role == roleTechnician
}

// needs blocks a screen with 403 unless the caller holds perm.
func needs(perm access.Permission) app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if framework.Can(ctx, perm) {
			return decide.Allow()
		}
		return decide.Block(http.StatusForbidden)
	})
}

// ownRows limits what a technician reaches to their own jobs and the records
// those jobs point at. The key is the entity, $1 the signed-in user's id.
var ownRows = map[string]string{
	"jobs":        `technician_id IN (SELECT id FROM technicians WHERE user_id = $1)`,
	"technicians": `user_id = $1`,
	"job_notes":   `job_id IN (SELECT j.id FROM jobs j JOIN technicians t ON t.id = j.technician_id WHERE t.user_id = $1)`,
	"job_files":   `job_id IN (SELECT j.id FROM jobs j JOIN technicians t ON t.id = j.technician_id WHERE t.user_id = $1)`,
	"customers":   `id IN (SELECT j.customer_id FROM jobs j JOIN technicians t ON t.id = j.technician_id WHERE t.user_id = $1)`,
	"sites":       `id IN (SELECT j.site_id FROM jobs j JOIN technicians t ON t.id = j.technician_id WHERE t.user_id = $1)`,
}

// registerOwnRows applies ownRows to every read. BeforeGet binds writes too,
// so another technician's job is 404 on every verb.
func registerOwnRows(fw *framework.App) {
	for name, where := range ownRows {
		framework.OnBeforeList(fw, name, func(ctx context.Context, p *hook.ListPayload) error {
			if isTechnician(ctx) {
				p.AddWhere(where, auth.GetCurrentUser(ctx).GetID())
			}
			return nil
		})
		framework.OnBeforeGet(fw, name, func(ctx context.Context, p *hook.GetPayload) error {
			if isTechnician(ctx) {
				p.AddWhere(where, auth.GetCurrentUser(ctx).GetID())
			}
			return nil
		})
	}
	// A technician moves a job through its statuses and writes its work
	// summary. Everything else on the job belongs to dispatch.
	fw.HookRegistry("jobs").RegisterHook(framework.BeforeUpdate, func(ctx context.Context, data any) error {
		if !isTechnician(ctx) || framework.TransitionFromContext(ctx) != "" {
			return nil
		}
		for _, key := range slices.Sorted(maps.Keys(data.(map[string]any))) {
			switch key {
			case "work_summary", "workSummary", "_csrf": // a form post carries _csrf into hooks
			default:
				return fmt.Errorf("technicians can change only the status and the work summary, not %s", key)
			}
		}
		return nil
	})
}

// canMove reports whether the caller may offer a status move from status.
func canMove(ctx context.Context, from []string, status, permission string) bool {
	return slices.Contains(from, status) && framework.Can(ctx, "jobs:write") &&
		(permission == "" || framework.Can(ctx, access.Permission(permission)))
}

// auditActor names the person in the audit log, which prints it as stored.
func auditActor(ctx context.Context) string {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return ""
	}
	if m, ok := memberFrom(ctx); ok {
		return fmt.Sprintf("%s (%s)", m.Name, user.GetEmail())
	}
	return user.GetEmail()
}
