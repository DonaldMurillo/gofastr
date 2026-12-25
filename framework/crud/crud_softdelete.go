package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// ErrNoSoftDelete answers restore, purge or a Deleted list on an entity
// without Scope.SoftDelete; ErrNotSoftDeleted answers restore or purge of
// a live row.
var (
	ErrNoSoftDelete   = errors.New("crud: entity does not use soft delete")
	ErrNotSoftDeleted = errors.New("crud: record is not soft-deleted")
)

// ErrForbidden is wrapped around every RestoreOne/PurgeOne permission
// refusal.
var ErrForbidden = errors.New("crud: forbidden")

type auditOperationKey struct{}

type auditOperation struct {
	entity string
	id     string
	op     string
}

func withAuditOperation(ctx context.Context, entity, id, op string) context.Context {
	if op == "" {
		return ctx
	}
	return context.WithValue(ctx, auditOperationKey{}, auditOperation{entity: entity, id: id, op: op})
}

func withoutAuditOperation(ctx context.Context) context.Context {
	if _, ok := ctx.Value(auditOperationKey{}).(auditOperation); !ok {
		return ctx
	}
	return context.WithValue(ctx, auditOperationKey{}, auditOperation{})
}

// AuditOperationFor returns the operation ("restore", "purge",
// "state_override", "transition:<key>") the running write stamped for
// exactly this entity and record id, or "" when none matches.
func AuditOperationFor(ctx context.Context, entity, id string) string {
	o, ok := ctx.Value(auditOperationKey{}).(auditOperation)
	if !ok || o.entity != entity || o.id != id {
		return ""
	}
	return o.op
}

func (ch *CrudHandler) checkSoftDeleteOp(ctx context.Context, op crudOp, id string) error {
	if !ch.Entity.Config.Scope.SoftDelete {
		return ErrNoSoftDelete
	}
	if err := ch.checkInProcessScope(ctx); err != nil {
		return err
	}
	if !serverWrites(ctx) && !ch.itemPermitted(ctx, op, id) {
		return ch.errForbiddenOp(op)
	}
	return nil
}

// RestoreOne clears the soft-delete marker on one record, in-process
// only. It runs as an update: the update permission (wrapped in
// ErrForbidden when refused; skipped under WithServerWrites), the update
// hooks, an audit row with operation "restore" and entity.updated. A row
// outside the caller's owner or tenant scope answers the not-found a read
// gives; a live row answers ErrNotSoftDeleted; an entity without
// Scope.SoftDelete answers ErrNoSoftDelete.
func (ch *CrudHandler) RestoreOne(ctx context.Context, id string) error {
	ctx = withEventStamps(ctx)
	if err := ch.checkSoftDeleteOp(ctx, opUpdate, id); err != nil {
		return err
	}
	req := syntheticRequest(ctx, http.MethodPatch, "/")
	var result map[string]any
	if err := ch.inTx(ctx, func(ctx context.Context, ch *CrudHandler) error {
		var err error
		result, err = ch.doRestore(ctx, req, id)
		return err
	}); err != nil {
		return err
	}
	ch.EmitEvent(ctx, event.EntityUpdated, result)
	return nil
}

// PurgeOne hard-deletes a record that is already soft-deleted, in-process
// only; a live row answers ErrNotSoftDeleted. It runs as a delete: the
// delete permission, the delete hooks, an audit row with operation
// "purge", entity.deleted, and the row's stored files. Errors as
// RestoreOne.
func (ch *CrudHandler) PurgeOne(ctx context.Context, id string) error {
	ctx = withEventStamps(ctx)
	if err := ch.checkSoftDeleteOp(ctx, opDelete, id); err != nil {
		return err
	}
	req := syntheticRequest(ctx, http.MethodDelete, "/")
	if err := ch.inTx(ctx, func(ctx context.Context, ch *CrudHandler) error {
		return ch.doPurge(ctx, req, id)
	}); err != nil {
		return err
	}
	ch.EmitEvent(withAuditOperation(ctx, ch.Entity.GetName(), id, "purge"), event.EntityDeleted, ch.keyPayload(id))
	return nil
}

// selectTrashedRow reads row id, live or trashed, under the tenant and
// owner write scope.
func (ch *CrudHandler) selectTrashedRow(ctx context.Context, r *http.Request, id string) (map[string]any, error) {
	cols := withDeletedAtColumn(ch.visibleFields())
	kc, ka := ch.keyWhere(id)
	qb := query.Select(ch.keyedCols(cols)...).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyWriteScopes(ch, qb, r)
	sqlStr, args := qb.Build()
	return ch.scanOwn(ctx, id, cols, sqlStr, args)
}

func withDeletedAtColumn(cols []string) []string {
	if slices.Contains(cols, "deleted_at") {
		return cols
	}
	return append(slices.Clone(cols), "deleted_at")
}

func (ch *CrudHandler) prepareTrashedOp(ctx context.Context, r *http.Request, id, op string) (context.Context, error) {
	if err := ch.refuseHiddenTarget(ctx, r, id, targetTrashed); err != nil {
		return ctx, err
	}
	pre, err := ch.selectTrashedRow(ctx, r, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ctx, errNotFound
		}
		return ctx, fmt.Errorf("%s %s: %w", op, ch.Entity.GetName(), err)
	}
	if pre[ch.convertKey("deleted_at")] == nil {
		return ctx, ErrNotSoftDeleted
	}
	return withAuditOperation(WithAuditPreImage(ctx, pre), ch.Entity.GetName(), id, op), nil
}

func (ch *CrudHandler) doRestore(ctx context.Context, r *http.Request, id string) (map[string]any, error) {
	ctx, err := ch.prepareTrashedOp(ctx, r, id, "restore")
	if err != nil {
		return nil, err
	}
	if ch.Hooks != nil {
		if err := runHooks(ch.Hooks, ctx, hook.BeforeUpdate, map[string]any{}); err != nil {
			return nil, &beforeHookError{err: err}
		}
	}
	if err := ch.stampRow(ctx, id); err != nil {
		return nil, err
	}
	kc, ka := ch.keyWhere(id)
	ub := query.Update(ch.Entity.GetTable()).Set("deleted_at", nil).Where(kc, ka...)
	applyWriteScopes(ch, ub, r)
	ub.Where("deleted_at IS NOT NULL")
	if col := autoUpdatedAtColumn(ch.Entity); col != "" {
		ub.Set(col, generateFieldValue(schema.AutoTimestamp))
	}
	visFields := ch.visibleFields()
	ub.Returning(ch.keyedCols(visFields)...)
	sqlStr, args := ub.Build()
	result, err := ch.writeOwn(ctx, id, visFields, sqlStr, args)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound
		}
		return nil, fmt.Errorf("restore: %w", err)
	}
	if err := ch.finishRowWrite(ctx, hook.AfterUpdate, "after-update hook", event.EntityUpdated, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (ch *CrudHandler) doPurge(ctx context.Context, r *http.Request, id string) error {
	ctx, err := ch.prepareTrashedOp(ctx, r, id, "purge")
	if err != nil {
		return err
	}
	if err := ch.stampRow(ctx, id); err != nil {
		return err
	}
	if ch.Hooks != nil {
		if err := runHooks(ch.Hooks, ctx, hook.BeforeDelete, id); err != nil {
			return &beforeHookError{err: err}
		}
	}
	idKey, _ := ch.idVals(id)
	objs, err := ch.objectsBefore(ctx, r, id, idKey, nil, true)
	if err != nil {
		return fmt.Errorf("purge: %w", err)
	}
	kc, ka := ch.keyWhere(id)
	db := query.Delete(ch.Entity.GetTable()).Where(kc, ka...)
	applyWriteScopes(ch, db, r)
	db.Where("deleted_at IS NOT NULL")
	affected, err := ch.execOwn(ctx, id, db.Matching, func(returning []string) (string, []any) {
		return db.Returning(returning...).Build()
	})
	if err != nil {
		return fmt.Errorf("purge: %w", err)
	}
	if affected == 0 {
		return errNotFound
	}
	if err := ch.releaseObjects(ctx, r, id, idKey, objs, true); err != nil {
		return fmt.Errorf("purge: %w", err)
	}
	return ch.finishDeleteWrite(ctx, id)
}

func (ch *CrudHandler) errForbiddenOp(op crudOp) error {
	if perm := ch.permissionForOp(op); perm != permRefused {
		return fmt.Errorf("%w: missing permission %s", ErrForbidden, perm)
	}
	return fmt.Errorf("%w: the entity declares no permission for the operation", ErrForbidden)
}
