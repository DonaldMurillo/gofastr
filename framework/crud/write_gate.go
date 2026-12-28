package crud

import (
	"cmp"
	"context"
	"net/http"
)

// CanUpdateRecordScoped reports whether PUT /<entity>/{id} would let ctx
// through its gates for record id. The in-process UpdateOne asks no RBAC
// question, so a surface writing through it checks each record here first.
func (ch *CrudHandler) CanUpdateRecordScoped(ctx context.Context, id string) bool {
	return ch.canScopedRecord(ctx, opUpdate, id)
}

// CanCreateScoped is CanUpdateRecordScoped for POST /<entity>.
func (ch *CrudHandler) CanCreateScoped(ctx context.Context) bool {
	return ch.canScopedRecord(ctx, opCreate, "")
}

// CanDeleteRecordScoped is CanUpdateRecordScoped for DELETE /<entity>/{id}.
func (ch *CrudHandler) CanDeleteRecordScoped(ctx context.Context, id string) bool {
	return ch.canScopedRecord(ctx, opDelete, id)
}

// UpdateTarget returns the stored row UpdateOne would write for id, or an
// error IsNotFound reports. ReadScope does not hide it.
func (ch *CrudHandler) UpdateTarget(ctx context.Context, id string) (map[string]any, error) {
	if err := cmp.Or(ch.requireOwnerContext(ctx), ch.requireTenantContext(ctx)); err != nil {
		return nil, err
	}
	req := syntheticRequest(ctx, http.MethodPut, "/")
	if err := ch.refuseHiddenTarget(ctx, req, id, targetLive); err != nil {
		return nil, err
	}
	return ch.selectWriteTarget(ctx, req, id)
}

func (ch *CrudHandler) canScopedRecord(ctx context.Context, op crudOp, id string) bool {
	return ch != nil && ch.Entity != nil && ch.scopeGate(ctx, op, id) == nil
}
