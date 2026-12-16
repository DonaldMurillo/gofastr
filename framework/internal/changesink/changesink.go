// Package changesink hands a CRUD handler the sink its writes report to,
// so framework/crud exports no field an app could point elsewhere.
package changesink

import "context"

// Sink is told about every write a CRUD handler makes, inside the write's
// transaction; the App's live data hub is the one implementation.
type Sink interface {
	// ByColumns names the columns of entity whose old and new values
	// the sink wants.
	ByColumns(entity string) []string
	// Changed stages the write to entity's record id. values maps each
	// By column to every value it held across the write.
	Changed(ctx context.Context, entity, id string, values map[string]any)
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
