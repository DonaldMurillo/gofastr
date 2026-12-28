package entityui

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func canRead(ctx context.Context, ch *crud.CrudHandler) bool {
	return ch != nil && ch.CanReadScoped(ctx)
}

func requireRead(w http.ResponseWriter, r *http.Request, ctx context.Context, m *meta) bool {
	if m.ch == nil {
		writeBulkError(w, r, http.StatusForbidden, reasonAccessDenied)
		return false
	}
	return m.ch.RequireRead(w, r.WithContext(ctx))
}

func canReadRelated(ctx context.Context, ch *crud.CrudHandler) bool {
	return ch != nil && ch.CanReadRelatedScoped(ctx)
}

func canReadRecord(ctx context.Context, ch *crud.CrudHandler, id string) bool {
	return ch != nil && ch.CanReadRecordScoped(ctx, id)
}

func canCreate(ctx context.Context, m *meta) bool { return m.hasAPI && m.ch.CanCreateScoped(ctx) }

func canUpdate(ctx context.Context, m *meta, id string) bool {
	return m.hasAPI && m.ch.CanUpdateRecordScoped(ctx, id) && inWriteOwnerScope(ctx, m, id)
}

func canDelete(ctx context.Context, m *meta, id string) bool {
	return m.hasAPI && m.ch.CanDeleteRecordScoped(ctx, id) && inWriteOwnerScope(ctx, m, id)
}

func crossOwnerReadActive(ctx context.Context, m *meta) bool {
	sc := m.e.Config.Scope
	if sc == nil || sc.OwnerField == "" || sc.CrossOwnerRead == "" || owner.IsCrossOwner(ctx) {
		return false
	}
	return access.CanResource(ctx, access.Permission(sc.CrossOwnerRead), access.Ref{Type: m.name})
}

func withoutCrossOwnerRead(ctx context.Context, m *meta) context.Context {
	perm := access.Permission(m.e.Config.Scope.CrossOwnerRead)
	prev := access.GetDecider(ctx)
	return access.WithDecider(ctx, func(dctx context.Context, roles []string, cap access.Permission, ref access.Ref) access.Decision {
		if cap == perm && ref.Type == m.name {
			return access.DecisionDeny
		}
		if prev != nil {
			return prev(dctx, roles, cap, ref)
		}
		return access.DecisionAbstain
	})
}

func inWriteOwnerScope(ctx context.Context, m *meta, id string) bool {
	if id == "" || !crossOwnerReadActive(ctx, m) {
		return true
	}
	wctx := withoutCrossOwnerRead(ctx, m)
	rows, err := m.listByIDs(wctx, []string{id}, crud.ListOptions{Fields: m.keys})
	if err == nil && len(rows) > 0 {
		return true
	}
	if m.e.Config.Scope.SoftDelete {
		rows, err = m.listByIDs(wctx, []string{id}, crud.ListOptions{Fields: m.keys, Deleted: true})
		return err == nil && len(rows) > 0
	}
	return false
}

func writeOwnedIDs(ctx context.Context, m *meta, ids []string) map[string]bool {
	if len(ids) == 0 || !crossOwnerReadActive(ctx, m) {
		return nil
	}
	rows, err := m.listByIDs(withoutCrossOwnerRead(ctx, m), ids, crud.ListOptions{Fields: m.keys})
	out := make(map[string]bool, len(rows))
	if err != nil {
		return out
	}
	for _, row := range rows {
		out[m.rowID(row)] = true
	}
	return out
}

// AccessDeniedTitle is the heading drawn in place of rows the caller may not read.
var AccessDeniedTitle = i18n.Define("entityui.access_denied_title", "Not available")

func accessDenied(ctx context.Context, title, plural string, level int) render.HTML {
	return render.Join(
		ui.PageHeader(ui.PageHeaderConfig{Title: title, HeadingLevel: level}),
		ui.Callout(ui.CalloutConfig{Title: AccessDeniedTitle.Text(ctx), Variant: ui.StatusWarning},
			render.Text(i18nui.EntityAccessDenied.Text(ctx, map[string]any{"entity": plural}))))
}

func slotFailed(ctx context.Context) render.HTML {
	return ui.Callout(ui.CalloutConfig{Title: i18nui.EntitySlotFailed.Text(ctx), Variant: ui.StatusDanger},
		render.Text(i18nui.EntitySlotFailedBody.Text(ctx)))
}
