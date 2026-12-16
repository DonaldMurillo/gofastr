package livehub

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"runtime"
	"sync"
	"weak"

	"github.com/DonaldMurillo/gofastr/framework/db"
)

type originKey struct{}

type origin struct{ conn, entity, id string }

func withOrigin(ctx context.Context, conn, entity, id string) context.Context {
	if conn == "" {
		return ctx
	}
	return context.WithValue(ctx, originKey{}, origin{conn, entity, id})
}

// ErrNoCommitQueue refuses a change staged in a transaction that carries
// no commit queue: nothing would hold it until the commit.
var ErrNoCommitQueue = errors.New("live: Changed inside a transaction with no commit queue; carry the transaction with db.WithTxQueue and run the queue after Commit")

// Changed is Stage for the CRUD routes, which have no error to return: a
// refused change is logged, once per hub.
func (h *Hub) Changed(ctx context.Context, entity, id string, values map[string]any) {
	if err := h.Stage(ctx, entity, id, values); err != nil {
		h.refuseOnce.Do(func() {
			h.env.Logger.Error("live: a CRUD write reached no page", "entity", entity, "err", err)
		})
	}
}

// Stage stages one write of entity's record id on ctx's commit queue, or
// publishes it at once when ctx holds no transaction; in a transaction
// with no queue it stages nothing and returns ErrNoCommitQueue. values
// maps a column to the value it held, or to a slice of every value it
// held (old and new); the replica that marks connections treats a By
// column of its own registry missing from values as unknown.
func (h *Hub) Stage(ctx context.Context, entity, id string, values map[string]any) error {
	if !h.registered() && !h.fan.active() {
		return nil
	}
	c := change{entity: entity, id: id, values: map[string][]string{}}
	for col, v := range values {
		c.values[col] = valueStrings(v)
	}
	if o, ok := ctx.Value(originKey{}).(origin); ok && o.entity == entity && o.id == id {
		c.origin = o.conn
	}
	return h.stage(ctx, c)
}

func valueStrings(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = valueString(e)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	case []byte, nil:
		return []string{valueString(v)}
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]string, rv.Len())
		for i := range rv.Len() {
			out[i] = valueString(rv.Index(i).Interface())
		}
		return out
	}
	return []string{valueString(v)}
}

// txState is what one transaction has sent across all its savepoints. A
// savepoint's changes are admitted when its queue runs after the outer
// commit, so a rolled-back savepoint uses none of the bound.
type txState struct {
	mu       sync.Mutex
	count    int
	wide     map[string]bool // entities past the bound
	sentWide map[string]bool // entities whose wide change already went out
}

// admit counts one committed change of entity and reports whether it
// stays specific; false means its entity is collapsed.
func (t *txState) admit(entity string) bool {
	if t.wide[entity] {
		return false
	}
	if t.count >= MaxStagedPerTx {
		if t.wide == nil {
			t.wide = map[string]bool{}
		}
		t.wide[entity] = true
		return false
	}
	t.count++
	return true
}

// claimWide reports whether entity's wide change still has to go out.
func (t *txState) claimWide(entity string) bool {
	if t.sentWide[entity] {
		return false
	}
	if t.sentWide == nil {
		t.sentWide = map[string]bool{}
	}
	t.sentWide[entity] = true
	return true
}

// batch is the changes one commit queue staged: at most MaxStagedPerTx
// specific ones, past which the entity goes wide in this batch.
type batch struct {
	mu      sync.Mutex
	tx      *txState
	changes []change
	wide    map[string]bool
	done    bool
}

// add stages c, reporting false when the batch was already published.
func (b *batch) add(c change) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	switch {
	case b.wide[c.entity]:
	case len(b.changes) >= MaxStagedPerTx:
		if b.wide == nil {
			b.wide = map[string]bool{}
		}
		b.wide[c.entity] = true
	default:
		b.changes = append(b.changes, c)
	}
	return true
}

// take closes the batch and admits its changes against the transaction.
func (b *batch) take() []change {
	b.mu.Lock()
	b.done = true
	changes, wide := b.changes, b.wide
	b.changes, b.wide = nil, nil
	b.mu.Unlock()
	t := b.tx
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]change, 0, len(changes)+len(wide))
	for _, c := range changes {
		if wide[c.entity] {
			continue
		}
		if t.admit(c.entity) {
			out = append(out, c)
			continue
		}
		if wide == nil {
			wide = map[string]bool{}
		}
		wide[c.entity] = true
	}
	for e := range wide {
		if t.claimWide(e) {
			out = append(out, change{entity: e, wide: true})
		}
	}
	return out
}

func (h *Hub) stage(ctx context.Context, c change) error {
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		if _, inTx := db.TxFromContext(ctx); inTx {
			return ErrNoCommitQueue
		}
		h.send([]change{c})
		return nil
	}
	key := weak.Make(q)
	if v, ok := h.pending.Load(key); ok && v.(*batch).add(c) {
		return nil
	}
	b := &batch{tx: h.txState(ctx)}
	b.add(c)
	if v, loaded := h.pending.LoadOrStore(key, b); loaded {
		if !v.(*batch).add(c) {
			h.send([]change{c})
		}
		return nil
	}
	runtime.AddCleanup(q, func(k weak.Pointer[db.CommitQueue]) { h.pending.Delete(k) }, key)
	q.Add(func() {
		h.pending.Delete(key)
		h.send(b.take())
	})
	return nil
}

// txState returns the state of ctx's transaction, shared by its
// savepoints.
func (h *Hub) txState(ctx context.Context) *txState {
	tx, ok := db.TxFromContext(ctx)
	if !ok {
		return &txState{}
	}
	key := weak.Make(tx)
	if v, ok := h.txs.Load(key); ok {
		return v.(*txState)
	}
	v, loaded := h.txs.LoadOrStore(key, &txState{})
	if !loaded {
		runtime.AddCleanup(tx, func(k weak.Pointer[sql.Tx]) { h.txs.Delete(k) }, key)
	}
	return v.(*txState)
}

// send publishes committed changes here and to the other replicas.
func (h *Hub) send(changes []change) {
	if len(changes) == 0 {
		return
	}
	h.deliver(changes)
	h.fan.publishChanges(changes)
}
