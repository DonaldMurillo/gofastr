package crud

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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

func (ch *CrudHandler) listening() bool {
	if ch.changes == nil || ch.Entity == nil {
		return false
	}
	a, ok := ch.changes.(interface{ Active() bool })
	return !ok || a.Active()
}

func (ch *CrudHandler) stageChange(ctx context.Context, eventType string, record any) error {
	if !ch.listening() {
		return nil
	}
	row, ok := record.(map[string]any)
	if !ok {
		return nil
	}
	id, ok := ch.rowID(row)
	if !ok {
		return nil
	}
	ctx = ch.rowTenant(ctx, row)
	if eventType == event.EntityDeleted && !ch.keepsRow(ctx, id) {
		if err := ch.changedByDelete(ctx); err != nil {
			return err
		}
	}
	name := ch.Entity.GetName()
	values := make(map[string]any)
	upsertCreate := eventType == event.EntityCreated && upsertOf(ctx) == ch
	if upsertCreate || eventType != event.EntityCreated && !ch.inTransaction(ctx) {
		// No read here held the row to its write: every By column is unknown.
		return ch.changes.Changed(ctx, name, id, values)
	}
	pre := ch.changePre(ctx, eventType, id)
	for _, col := range ch.changes.ByColumns(name) {
		if held, ok := ch.heldValues(col, pre, row, eventType); ok {
			values[col] = held
		}
	}
	return ch.changes.Changed(ctx, name, id, values)
}

// bulkWrite runs a write that reads back no row, and tells the sink in its transaction.
func (ch *CrudHandler) bulkWrite(ctx context.Context, eventType string, write func(ctx context.Context, ch *CrudHandler) (int, error)) (int, error) {
	if !ch.listening() {
		return write(ctx, ch)
	}
	n := 0
	err := ch.inTx(ctx, func(ctx context.Context, ch *CrudHandler) (err error) {
		if n, err = write(ctx, ch); err != nil || n == 0 {
			return err
		}
		if eventType == event.EntityDeleted && !ch.keepsRow(ctx, "") {
			if err := ch.changedByDelete(ctx); err != nil {
				return err
			}
		}
		return ch.changes.Changed(ctx, ch.Entity.GetName(), "", nil)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// keepsRow reports whether the delete of id only marks the row. A purge removes it.
func (ch *CrudHandler) keepsRow(ctx context.Context, id string) bool {
	return ch.Entity.Config.Scope.SoftDelete && AuditOperationFor(ctx, ch.Entity.GetName(), id) != "purge"
}

// changedByDelete is for a write that removes rows, whatever the entity's Scope says.
func (ch *CrudHandler) changedByDelete(ctx context.Context) error {
	if ch.Registry == nil {
		return nil
	}
	for _, name := range entitiesDeletedWith(ch.Registry, ch.Entity) {
		if err := ch.changes.Changed(ctx, name, "", nil); err != nil {
			return err
		}
	}
	return nil
}

// entitiesDeletedWith names the entities whose rows go, or lose their key, with a row of ent.
func entitiesDeletedWith(reg entity.Registry, ent *entity.Entity) []string {
	all := reg.AllSorted()
	tables := []string{ent.GetTable()}
	var names []string
	for i := 0; i < len(tables); i++ {
		for _, child := range all {
			action := onDeleteOf(reg, child, tables[i])
			if action == "" {
				continue
			}
			if !slices.Contains(names, child.GetName()) {
				names = append(names, child.GetName())
			}
			if action == entity.OnDeleteCascade && !slices.Contains(tables, child.GetTable()) {
				tables = append(tables, child.GetTable())
			}
		}
	}
	return names
}

func onDeleteOf(reg entity.Registry, child *entity.Entity, table string) entity.OnDeleteAction {
	var action entity.OnDeleteAction
	for _, rel := range child.Config.Relations {
		if rel.Type != entity.RelManyToOne || rel.OnDelete != entity.OnDeleteCascade && rel.OnDelete != entity.OnDeleteSetNull {
			continue
		}
		target, err := entity.ResolveTarget(reg, child, rel.Entity)
		if err != nil || !strings.EqualFold(target.GetTable(), table) {
			continue
		}
		if action = rel.OnDelete; action == entity.OnDeleteCascade {
			break
		}
	}
	return action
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
