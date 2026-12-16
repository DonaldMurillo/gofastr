package crud

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/event"
)

// ChangeSink is told about every write a handler makes, inside the
// write's transaction, so live data can mark what the write touched once
// it commits. framework/live's hub implements it.
type ChangeSink interface {
	// ByColumns names the columns of entity whose old and new values
	// the sink wants.
	ByColumns(entity string) []string
	// Changed stages the write to entity's record id. values maps each
	// By column to every value it held across the write.
	Changed(ctx context.Context, entity, id string, values map[string]any)
}

// stageChange tells the change sink about the write StageEvent is
// staging. A By column whose old or new value is not in hand is left out,
// which the sink treats as unknown.
func (ch *CrudHandler) stageChange(ctx context.Context, eventType string, record any) {
	if ch.Changes == nil || ch.Entity == nil {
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
	pre := ch.changePre(ctx, eventType, id)
	values := make(map[string]any)
	for _, col := range ch.Changes.ByColumns(name) {
		if held, ok := ch.heldValues(col, pre, row, eventType); ok {
			values[col] = held
		}
	}
	ch.Changes.Changed(ctx, name, id, values)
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
