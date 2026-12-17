package livehub

import (
	"context"
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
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
	// An App with no live data sends nothing, even with a fanout: it would
	// cost every write a publish no replica reads.
	if !h.registered() {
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

// batch is the changes one commit queue staged: at most MaxStagedPerTx
// specific ones, past which their entity goes wide, and at most
// MaxWideEntities wide entities, past which the batch resyncs every
// stream. A savepoint's batch merges into its parent's when the
// savepoint is released, under the same bounds, and is dropped with its
// queue on a rollback; the outermost batch goes out after the commit.
type batch struct {
	mu      sync.Mutex
	changes []change
	wide    map[string]bool
	all     bool
	done    bool   // the batch went out; later changes go at once
	into    *batch // the parent batch a released savepoint merged into
	hook    sync.Once
}

// add stages c, reporting false when the batch already went out.
func (b *batch) add(c change) bool {
	b.mu.Lock()
	if p := b.into; p != nil {
		b.mu.Unlock()
		return p.add(c)
	}
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	b.addLocked(c)
	return true
}

func (b *batch) addLocked(c change) {
	switch {
	case b.all, b.wide[c.entity]:
	case len(b.changes) >= MaxStagedPerTx:
		b.widenLocked(c.entity)
	default:
		b.changes = append(b.changes, c)
	}
}

func (b *batch) widenLocked(entity string) {
	switch {
	case b.all, b.wide[entity]:
	case len(b.wide) >= MaxWideEntities:
		b.all, b.changes, b.wide = true, nil, nil
	default:
		if b.wide == nil {
			b.wide = map[string]bool{}
		}
		b.wide[entity] = true
	}
}

// drain empties the batch; into, when set, receives every later change.
func (b *batch) drain(into *batch) (changes []change, wide map[string]bool, all bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	changes, wide, all = b.changes, b.wide, b.all
	b.changes, b.wide, b.all = nil, nil, false
	if into != nil {
		b.into = into
	} else {
		b.done = true
	}
	return changes, wide, all
}

// absorb takes a released savepoint's changes, reporting false when the
// batch already went out.
func (b *batch) absorb(changes []change, wide map[string]bool, all bool) bool {
	b.mu.Lock()
	if p := b.into; p != nil {
		b.mu.Unlock()
		return p.absorb(changes, wide, all)
	}
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	if all {
		b.all, b.changes, b.wide = true, nil, nil
	}
	for _, e := range slices.Sorted(maps.Keys(wide)) {
		b.widenLocked(e)
	}
	for _, c := range changes {
		b.addLocked(c)
	}
	return true
}

// outgoing is what a drained batch sends: one resync of every stream, or
// its specific changes and one change per wide entity.
func outgoing(changes []change, wide map[string]bool, all bool) []change {
	if all {
		return []change{{all: true}}
	}
	out := make([]change, 0, len(changes)+len(wide))
	for _, c := range changes {
		if !wide[c.entity] {
			out = append(out, c)
		}
	}
	for _, e := range slices.Sorted(maps.Keys(wide)) {
		out = append(out, change{entity: e, wide: true})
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
	tq, _ := txqueue.Of(q)
	if !h.batchOn(tq).add(c) {
		h.send([]change{c}) // the queue already ran
	}
	return nil
}

// batchOn returns the hub's batch on q: a savepoint's merges into its
// parent's on release, the outermost one is sent after the commit. The
// queue holds its lock while it makes a slot, so the hooks go on after.
func (h *Hub) batchOn(q txqueue.Queue) *batch {
	b := q.Slot(&h.owner, func() any { return &batch{} }).(*batch)
	b.hook.Do(func() {
		if q.OnRelease(func(parent txqueue.Queue) {
			p := h.batchOn(parent)
			changes, wide, all := b.drain(p)
			if !p.absorb(changes, wide, all) {
				h.send(outgoing(changes, wide, all))
			}
		}) {
			return
		}
		q.AddOnce(txqueue.Key{Owner: &h.owner}, math.MaxInt, func() { h.send(outgoing(b.drain(nil))) })
	})
	return b
}

// send publishes committed changes here and to the other replicas; a
// batch past every bound resyncs every stream on every replica instead.
func (h *Hub) send(changes []change) {
	if len(changes) == 0 {
		return
	}
	if changes[0].all {
		h.resyncLocal()
		h.fan.publishResync()
		return
	}
	seq := h.fan.publishChanges(changes)
	h.publishFrom(h.fan.node(), seq, changes)
}
