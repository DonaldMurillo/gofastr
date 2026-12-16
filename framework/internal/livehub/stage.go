package livehub

import (
	"context"
	"database/sql"
	"reflect"
	"runtime"
	"sync"
	"weak"

	"github.com/DonaldMurillo/gofastr/framework/db"
)

type hubKey struct{}

// WithHub returns ctx carrying h, for Changed, Flush and Region.Render.
func WithHub(ctx context.Context, h *Hub) context.Context {
	if h == nil {
		return ctx
	}
	return context.WithValue(ctx, hubKey{}, h)
}

// FromContext returns the hub on ctx, or nil.
func FromContext(ctx context.Context) *Hub {
	h, _ := ctx.Value(hubKey{}).(*Hub)
	return h
}

type originKey struct{}

type origin struct{ conn, entity, id string }

func withOrigin(ctx context.Context, conn, entity, id string) context.Context {
	if conn == "" {
		return ctx
	}
	return context.WithValue(ctx, originKey{}, origin{conn, entity, id})
}

// Changed stages one write of entity's record id on ctx's commit queue, or
// publishes it at once when ctx holds no transaction. values maps a column
// to the value it held, or to a slice of every value it held (old and new);
// a By column missing from values counts as unknown and dirties every
// topic of that column.
func Changed(ctx context.Context, entity, id string, values map[string]any) {
	h := FromContext(ctx)
	if h == nil {
		return
	}
	h.Changed(ctx, entity, id, values)
}

// ByColumns names the columns of entity some region depends on; the CRUD
// seam reads old values only for these.
func (h *Hub) ByColumns(entity string) []string { return ByColumns(entity) }

// Changed is the package Changed for this hub; the CRUD seam calls it.
func (h *Hub) Changed(ctx context.Context, entity, id string, values map[string]any) {
	if !registered() {
		return
	}
	c := change{entity: entity, id: id, values: map[string][]string{}}
	for col, v := range values {
		c.values[col] = valueStrings(v)
	}
	for _, col := range ByColumns(entity) {
		if _, ok := c.values[col]; !ok {
			c.unknown = append(c.unknown, col)
		}
	}
	if o, ok := ctx.Value(originKey{}).(origin); ok && o.entity == entity && o.id == id {
		c.origin = o.conn
	}
	h.stage(ctx, c, false)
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

// Flush asks that the changes ctx's transaction staged, or every pending
// frame when there is none, go out without waiting out the window.
func Flush(ctx context.Context) {
	h := FromContext(ctx)
	if h == nil {
		return
	}
	if _, ok := db.CommitQueueFromContext(ctx); ok {
		h.stage(ctx, change{}, true)
		return
	}
	h.flushAll()
}

// txState is what one transaction staged across all its savepoints: the
// bound counts every level, since each CRUD write in App.InTx runs in a
// savepoint with its own queue.
type txState struct {
	mu       sync.Mutex
	count    int
	wide     map[string]bool // entities past the bound
	sentWide map[string]bool // entities whose wide change already went out
}

// admit counts c against the transaction and reports whether it stays
// specific; false means its entity is collapsed.
func (t *txState) admit(entity string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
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
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sentWide[entity] {
		return false
	}
	if t.sentWide == nil {
		t.sentWide = map[string]bool{}
	}
	t.sentWide[entity] = true
	return true
}

// batch is the changes one commit queue staged.
type batch struct {
	mu      sync.Mutex
	tx      *txState
	changes []change
	wide    map[string]bool
	flush   bool
	done    bool
}

// add stages c, reporting false when the batch was already published.
func (b *batch) add(c change, flush bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	b.flush = b.flush || flush
	switch {
	case c.entity == "":
	case b.wide[c.entity]:
	case !b.tx.admit(c.entity):
		if b.wide == nil {
			b.wide = map[string]bool{}
		}
		b.wide[c.entity] = true
	default:
		b.changes = append(b.changes, c)
	}
	return true
}

func (b *batch) take() ([]change, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.done = true
	out := make([]change, 0, len(b.changes)+len(b.wide))
	for _, c := range b.changes {
		if !b.wide[c.entity] {
			out = append(out, c)
		}
	}
	for e := range b.wide {
		if b.tx.claimWide(e) {
			out = append(out, change{entity: e, wide: true})
		}
	}
	return out, b.flush
}

func (h *Hub) stage(ctx context.Context, c change, flush bool) {
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		if _, inTx := db.TxFromContext(ctx); inTx {
			h.warnOnce.Do(func() {
				h.env.Logger.Warn("live: a change was published before its transaction committed: carry the transaction with db.WithTxQueue so it waits for the commit")
			})
		}
		h.send([]change{c}, flush)
		return
	}
	key := weak.Make(q)
	if v, ok := h.pending.Load(key); ok && v.(*batch).add(c, flush) {
		return
	}
	b := &batch{tx: h.txState(ctx)}
	b.add(c, flush)
	if v, loaded := h.pending.LoadOrStore(key, b); loaded {
		if v.(*batch).add(c, flush) {
			return
		}
		h.send([]change{c}, flush)
		return
	}
	runtime.AddCleanup(q, func(k weak.Pointer[db.CommitQueue]) { h.pending.Delete(k) }, key)
	q.Add(func() {
		h.pending.Delete(key)
		changes, flush := b.take()
		h.send(changes, flush)
	})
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
func (h *Hub) send(changes []change, flush bool) {
	var real []change
	for _, c := range changes {
		if c.entity != "" {
			real = append(real, c)
		}
	}
	if len(real) == 0 && !flush {
		return
	}
	h.deliver(real, flush)
	h.fan.publish(real, flush)
}
