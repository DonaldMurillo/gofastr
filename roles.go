package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func newRolePolicy() (*access.RolePolicy, error) {
	p := access.NewRolePolicy().StrictCapabilities()
	p.Register(
		"customers:read", "customers:write", "sites:read", "sites:write",
		"technicians:read", "technicians:write",
		"jobs:read", "jobs:update", "jobs:write",
		"team:manage", "audit:read", "emails:read",
		"job_files:read", "job_files:create", "job_files:delete",
		"job_notes:read", "job_notes:create", "job_notes:delete",
	)
	office := []access.Permission{"customers:*", "sites:*", "technicians:*", "jobs:*", "emails:read", "job_files:*", "job_notes:*"}
	for role, grants := range map[string][]access.Permission{
		"admin":      append([]access.Permission{"team:manage", "audit:read"}, office...),
		"dispatcher": office,
		"technician": {"customers:read", "sites:read", "technicians:read", "jobs:read", "jobs:update", "job_files:read", "job_files:create", "job_notes:read", "job_notes:create"},
	} {
		if err := p.Grant(role, grants...); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// officeStaff reports whether the caller may see every row of their company.
func officeStaff(ctx context.Context) bool {
	roles := framework.GetRoles(ctx)
	return slices.Contains(roles, "admin") || slices.Contains(roles, "dispatcher")
}

const ownJobs = `(SELECT id FROM jobs WHERE deleted_at IS NULL AND technician_id = ` + ownTechnician + `)`

const ownTechnician = `(SELECT technician_id FROM memberships WHERE user_id = $1)`

// technicianRows is the extra row filter per entity for callers who are not office staff.
var technicianRows = map[string]string{
	"jobs":        `technician_id = ` + ownTechnician,
	"job_notes":   `job_id IN ` + ownJobs,
	"job_files":   `job_id IN ` + ownJobs,
	"technicians": `id = ` + ownTechnician,
	"customers":   `id IN (SELECT customer_id FROM jobs WHERE deleted_at IS NULL AND technician_id = ` + ownTechnician + `)`,
	"sites":       `id IN (SELECT site_id FROM jobs WHERE deleted_at IS NULL AND technician_id = ` + ownTechnician + `)`,
}

// scopeTechnicians limits technicians to their own jobs, and to the customers and sites of those jobs.
func scopeTechnicians(app *framework.App) {
	for entity, where := range technicianRows {
		framework.OnBeforeList(app, entity, func(ctx context.Context, p *hook.ListPayload) error {
			if !officeStaff(ctx) {
				p.AddWhere(where, userID(ctx))
			}
			return nil
		})
		framework.OnBeforeGet(app, entity, func(ctx context.Context, p *hook.GetPayload) error {
			if !officeStaff(ctx) {
				p.AddWhere(where, userID(ctx))
			}
			return nil
		})
	}
	app.HookRegistry("jobs").RegisterHook(framework.BeforeUpdate, technicianJobFields)
}

var errTechnicianField = errors.New("technicians can only change a job's description and status")

type forbiddenKey struct{}

// forbiddenWrites answers 403 where a hook refused a write over the caller's role.
// The framework answers every hook refusal with 400, whatever error the hook returns.
func forbiddenWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch && r.Method != http.MethodPut {
			next.ServeHTTP(w, r)
			return
		}
		fw := &forbiddenWriter{ResponseWriter: w, r: r}
		next.ServeHTTP(fw, r.WithContext(context.WithValue(r.Context(), forbiddenKey{}, &fw.refused)))
	})
}

type forbiddenWriter struct {
	http.ResponseWriter
	r        *http.Request
	refused  atomic.Bool
	replaced bool
}

func (w *forbiddenWriter) WriteHeader(code int) {
	if !w.refused.Load() || code != http.StatusBadRequest {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.replaced = true
	w.Header().Del("Content-Length")
	handler.WriteError(w.ResponseWriter, w.r, handler.Errorf(http.StatusForbidden, "%s", errTechnicianField))
}

func (w *forbiddenWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *forbiddenWriter) ReadFrom(r io.Reader) (int64, error) {
	if w.replaced {
		return io.Copy(io.Discard, r)
	}
	return io.Copy(w.ResponseWriter, r)
}

func (w *forbiddenWriter) Write(b []byte) (int, error) {
	if w.replaced {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// technicianJobFields lets a technician change a job's description or move its status, nothing else.
func technicianJobFields(ctx context.Context, data any) error {
	if officeStaff(ctx) || crud.TransitionFromContext(ctx) != "" {
		return nil
	}
	patch, ok := data.(map[string]any)
	if !ok {
		return handler.Errorf(http.StatusInternalServerError, "unexpected job patch")
	}
	for field := range patch {
		// Hooks also see the form's CSRF field, which is no column.
		if field != "description" && field != "_csrf" {
			if refused, ok := ctx.Value(forbiddenKey{}).(*atomic.Bool); ok {
				refused.Store(true)
			}
			return errTechnicianField
		}
	}
	return nil
}

func userID(ctx context.Context) string {
	if user := auth.GetCurrentUser(ctx); user != nil {
		return user.GetID()
	}
	return ""
}
