// Package changesink hands a CRUD handler the sink its writes report to.
package changesink

import "context"

// Sink is told about every write a CRUD handler makes, inside its transaction.
type Sink interface {
	ByColumns(entity string) []string
	// Changed hears of record id, or with an empty id of any number of the entity's records. Its
	// error refuses the write.
	Changed(ctx context.Context, entity, id string, values map[string]any) error
}

var set func(handler any, s Sink)

// Register is how framework/crud supplies the setter, from its init.
func Register(fn func(handler any, s Sink)) { set = fn }

// Set points handler, a *crud.CrudHandler, at s.
func Set(handler any, s Sink) {
	if set != nil {
		set(handler, s)
	}
}
