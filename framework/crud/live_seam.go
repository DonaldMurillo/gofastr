package crud

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/internal/changesink"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func init() {
	changesink.Register(func(handler any, s changesink.Sink) {
		if ch, ok := handler.(*CrudHandler); ok {
			ch.changes = s
		}
	})
}

func (ch *CrudHandler) stageChange(ctx context.Context, eventType string, record any) {
	if ch.changes == nil || ch.Entity == nil {
		return
	}
	if a, ok := ch.changes.(interface{ Active() bool }); ok && !a.Active() {
		return
	}
	row, ok := record.(map[string]any)
	if !ok {
		return
	}
	id, ok := ch.rowID(row)
	if !ok {
		return
	}
	name := ch.Entity.GetName()
	ctx = ch.rowTenant(ctx, row)
	values := make(map[string]any)
	upsertCreate := eventType == event.EntityCreated && upsertOf(ctx) == ch
	if upsertCreate || eventType != event.EntityCreated && !ch.inTransaction(ctx) {
		// No read here held the row to its write: every By column is unknown.
		ch.changes.Changed(ctx, name, id, values)
		return
	}
	pre := ch.changePre(ctx, eventType, id)
	for _, col := range ch.changes.ByColumns(name) {
		if held, ok := ch.heldValues(col, pre, row, eventType); ok {
			values[col] = held
		}
	}
	ch.changes.Changed(ctx, name, id, values)
}

func (ch *CrudHandler) changePre(ctx context.Context, eventType, id string) map[string]any {
	if eventType == event.EntityCreated {
		return nil
	}
	pre := AuditPreImageFromContext(ctx)
	if pre == nil {
		return nil
	}
	if preID, ok := ch.rowID(pre); !ok || preID != id {
		return nil
	}
	return pre
}

func (ch *CrudHandler) heldValues(col string, pre, row map[string]any, eventType string) ([]any, bool) {
	var held []any
	if eventType != event.EntityCreated {
		v, ok := ch.recordColumn(pre, col)
		if !ok {
			return nil, false
		}
		held = append(held, v)
	}
	if eventType != event.EntityDeleted {
		v, ok := ch.recordColumn(row, col)
		if !ok {
			return nil, false
		}
		held = append(held, v)
	}
	return held, true
}

type upsertKey struct{}

func withUpsert(ctx context.Context, ch *CrudHandler) context.Context {
	return context.WithValue(ctx, upsertKey{}, ch)
}

func upsertOf(ctx context.Context) *CrudHandler {
	ch, _ := ctx.Value(upsertKey{}).(*CrudHandler)
	return ch
}

func (ch *CrudHandler) inTransaction(ctx context.Context) bool {
	if _, ok := db.TxFromContext(ctx); ok {
		return true
	}
	_, ok := ch.DB.(*sql.Tx)
	return ok
}

// rowTenant scopes ctx to the tenant of the row a cross-tenant write touched.
func (ch *CrudHandler) rowTenant(ctx context.Context, row map[string]any) context.Context {
	if !ch.Entity.Config.Scope.MultiTenant || !tenant.IsCrossTenant(ctx) {
		return ctx
	}
	if tid, ok := ch.recordColumn(row, ch.Entity.Config.TenantColumn()); ok && tid != nil && fmt.Sprint(tid) != "" {
		return tenant.SetTenantID(ctx, fmt.Sprint(tid))
	}
	return ctx
}
