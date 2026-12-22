package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/tenant"

	"fieldops/entities"
)

const inviteLife = 7 * 24 * time.Hour

var (
	errInvite    = errors.New("the invite is unknown, used or expired")
	errLastAdmin = errors.New("a company needs at least one admin")
)

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// team changes who belongs to a company and with which role.
type team struct {
	fw     *framework.App
	people directory
}

// invite creates a single-use join code; only its hash is stored.
func (t team) invite(ctx context.Context, role, technicianID string) (string, error) {
	if !slices.Contains(entities.Roles, role) {
		return "", errors.New("unknown role")
	}
	body := map[string]any{"role": role, "codeHash": "", "expiresAt": time.Now().UTC().Add(inviteLife).Format(time.RFC3339)}
	if role == entities.RoleTechnician && technicianID != "" {
		body["technicianId"] = technicianID
	}
	code := rand.Text()
	body["codeHash"] = hashCode(code)
	_, err := t.fw.MustCrudHandler("invites").CreateOne(crud.WithServerWrites(ctx), body)
	return code, err
}

// join spends an invite and makes user a member. The caller has no company
// yet, so the invite's code decides which one.
func (t team) join(ctx context.Context, user auth.User, code, name string) error {
	return t.fw.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var company, role string
		var technician sql.NullString
		err := tx.QueryRowContext(ctx, `UPDATE invites SET used_at = $1
			WHERE code_hash = $2 AND used_at IS NULL AND expires_at > $1
			RETURNING tenant_id, role, technician_id`, time.Now().UTC(), hashCode(code)).Scan(&company, &role, &technician)
		if errors.Is(err, sql.ErrNoRows) {
			return errInvite
		} else if err != nil {
			return err
		}
		ctx = tenant.SetTenantID(ctx, company)
		if err := addMember(ctx, t.fw, user, role); err != nil {
			return err
		}
		if role != entities.RoleTechnician {
			return nil
		}
		trusted := crud.WithElevation(crud.WithServerWrites(ctx), "technicians")
		technicians := t.fw.MustCrudHandler("technicians")
		if technician.Valid && technician.String != "" {
			_, err = technicians.UpdateOne(trusted, technician.String, map[string]any{"userId": user.GetID()})
			return err
		}
		_, err = technicians.CreateOne(trusted, map[string]any{"name": name, "userId": user.GetID()})
		return err
	})
}

// change sets a member's role, or removes the member when role is empty.
func (t team) change(ctx context.Context, memberID, role string) error {
	members := t.fw.MustCrudHandler("memberships")
	return t.fw.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		member, err := members.GetOne(ctx, memberID, nil)
		if err != nil {
			return err
		}
		if role == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE technicians SET user_id = NULL WHERE user_id = $1 AND tenant_id = $2`,
				member["userId"], tenant.GetTenantID(ctx)); err != nil {
				return err
			}
			err = members.DeleteOne(ctx, memberID)
		} else {
			_, err = members.UpdateOne(ctx, memberID, map[string]any{"role": role})
		}
		if err != nil {
			return err
		}
		var admins int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE tenant_id = $1 AND role = $2`,
			tenant.GetTenantID(ctx), entities.RoleAdmin).Scan(&admins); err != nil {
			return err
		}
		if admins == 0 {
			return errLastAdmin
		}
		return nil
	})
}

func (t team) routes() {
	manage := framework.RequirePermission("team:manage")
	r := t.fw.Router()
	r.Post("/team/members/{id}/role", manage(t.edit(func(req *http.Request) string { return req.FormValue("role") })))
	r.Post("/team/members/{id}/remove", manage(t.edit(func(*http.Request) string { return "" })))
	r.Post("/join", auth.RequireSession()(http.HandlerFunc(t.handleJoin)))
}

func (t team) edit(role func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wanted := role(r)
		if wanted != "" && !slices.Contains(entities.Roles, wanted) {
			http.Error(w, "unknown role", http.StatusBadRequest)
			return
		}
		switch err := t.change(r.Context(), r.PathValue("id"), wanted); {
		case crud.IsNotFound(err):
			http.NotFound(w, r)
		case errors.Is(err, errLastAdmin):
			http.Redirect(w, r, "/team?error=last-admin", http.StatusSeeOther)
		case err != nil:
			t.fw.Logger().ErrorContext(r.Context(), "change member", "error", err)
			http.Error(w, "could not change the member", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, "/team", http.StatusSeeOther)
		}
	})
}

func (t team) handleJoin(w http.ResponseWriter, r *http.Request) {
	code, user := r.FormValue("code"), auth.GetCurrentUser(r.Context())
	name := strings.TrimSpace(r.FormValue("name"))
	back := func(reason string) {
		q := url.Values{"code": {code}, "error": {reason}}
		http.Redirect(w, r, "/join?"+q.Encode(), http.StatusSeeOther)
	}
	if name == "" || len(name) > 200 {
		back("name")
		return
	}
	if _, member := t.people.lookup(r.Context()); member {
		back("member")
		return
	}
	switch err := t.join(r.Context(), user, code, name); {
	case errors.Is(err, errInvite):
		back("invite")
	case err != nil:
		t.fw.Logger().ErrorContext(r.Context(), "join company", "error", err)
		back("failed")
	default:
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	}
}

// reason adds the refused fields to a validation error, for the log.
func reason(err error) string {
	var invalid *crud.ValidationError
	if errors.As(err, &invalid) {
		return fmt.Sprint(err, " ", invalid.Fields())
	}
	return err.Error()
}
