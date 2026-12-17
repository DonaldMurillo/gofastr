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

// stageChange tells the change sink about the write StageEvent is
// staging. A By column whose old or new value is not in hand is left out,
// which the sink treats as unknown.
func (ch *CrudHandler) stageChange(ctx context.Context, eventType string, record any) {
	if ch.changes == nil || ch.Entity == nil {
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
		// An upsert that found no row may still update one another
		// writer inserted meanwhile, and a write outside a transaction
		// cannot hold the row it read to its write: no read here saw the
		// old values. Every By column is unknown.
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

// changePre is the row as it stood before this write: the audit
// pre-image, used only when it is this record's. A create has none.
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

// heldValues lists every value col held across the write, or false when
// one of them is not in hand.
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

// withUpsert marks the write on ctx as ch's upsert.
func withUpsert(ctx context.Context, ch *CrudHandler) context.Context {
	return context.WithValue(ctx, upsertKey{}, ch)
}

func upsertOf(ctx context.Context) *CrudHandler {
	ch, _ := ctx.Value(upsertKey{}).(*CrudHandler)
	return ch
}

// inTransaction reports whether a write on ctx runs in a transaction,
// which holds the row it read until its write: FOR UPDATE on Postgres,
// and on SQLite no other write lands between the two.
func (ch *CrudHandler) inTransaction(ctx context.Context) bool {
	if _, ok := db.TxFromContext(ctx); ok {
		return true
	}
	_, ok := ch.DB.(*sql.Tx)
	return ok
}

// rowTenant is ctx scoped to the tenant of a multi-tenant row a
// cross-tenant write touched, so its change reaches that tenant's pages.
func (ch *CrudHandler) rowTenant(ctx context.Context, row map[string]any) context.Context {
	if !ch.Entity.Config.Scope.MultiTenant || !tenant.IsCrossTenant(ctx) {
		return ctx
	}
	if tid, ok := ch.recordColumn(row, ch.Entity.Config.TenantColumn()); ok && tid != nil && fmt.Sprint(tid) != "" {
		return tenant.SetTenantID(ctx, fmt.Sprint(tid))
	}
	return ctx
}
