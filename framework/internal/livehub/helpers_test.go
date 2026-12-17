package livehub

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

type testUser struct{ id string }

func (u testUser) GetID() string    { return u.id }
func (u testUser) GetEmail() string { return u.id + "@example.test" }

// asUser is a context whose caller is uid; "" is anonymous.
func asUser(uid string) context.Context {
	if uid == "" {
		return context.Background()
	}
	return handler.SetUser(context.Background(), testUser{uid})
}

var nameSeq atomic.Int64

// uniq is a name no other test uses.
func uniq(prefix string) string { return fmt.Sprintf("%s%d", prefix, nameSeq.Add(1)) }

// fakeConn records what the hub asks of a stream.
type fakeConn struct {
	id, uid string
	mu      sync.Mutex
	stale   map[int]bool
	resyncs int
}

func newFakeConn(id, uid string) *fakeConn {
	return &fakeConn{id: id, uid: uid, stale: map[int]bool{}}
}

func (c *fakeConn) ID() string     { return c.id }
func (c *fakeConn) UserID() string { return c.uid }
func (c *fakeConn) Stale(subs ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range subs {
		c.stale[s] = true
	}
}
func (c *fakeConn) Resync() { c.mu.Lock(); c.resyncs++; c.mu.Unlock() }

// take returns and clears the stale set.
func (c *fakeConn) take() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]int, 0, len(c.stale))
	for s := range c.stale {
		out = append(out, s)
	}
	clear(c.stale)
	sort.Ints(out)
	return out
}

// memStore is an in-memory table set read as a viewer: canRead decides
// which rows a viewer sees.
type memStore struct {
	mu      sync.Mutex
	rows    map[string]map[string]map[string]any
	canRead func(uid, entity string, row map[string]any) bool
}

func newMemStore() *memStore {
	return &memStore{rows: map[string]map[string]map[string]any{}}
}

func (s *memStore) put(entity string, row map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows[entity] == nil {
		s.rows[entity] = map[string]map[string]any{}
	}
	s.rows[entity][fmt.Sprint(row["id"])] = row
}

func (s *memStore) row(entity, id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[entity][id]
}

func (s *memStore) readable(uid, entity string, row map[string]any) bool {
	return s.canRead == nil || s.canRead(uid, entity, row)
}

// visible lists entity's rows uid may read, sorted by id, as copies.
func (s *memStore) visible(uid, entity string, keep func(map[string]any) bool) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, r := range s.rows[entity] {
		if s.readable(uid, entity, r) && (keep == nil || keep(r)) {
			cp := make(map[string]any, len(r))
			for k, v := range r {
				cp[k] = v
			}
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]["id"]) < fmt.Sprint(out[j]["id"]) })
	return out
}

func (s *memStore) reader(ctx context.Context, entity string) (Reader, error) {
	return memReader{s: s, entity: entity, uid: viewer(ctx)}, nil
}

type memReader struct {
	s      *memStore
	entity string
	uid    string
}

func (r memReader) List(opts crud.ListOptions) ([]map[string]any, error) {
	var keep func(map[string]any) bool
	if p := opts.Where; p != nil && p.Op == filter.OpIn {
		keep = func(row map[string]any) bool { return slices.Contains(p.Values, fmt.Sprint(row[p.Field])) }
	}
	rows := r.s.visible(r.uid, r.entity, keep)
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows, nil
}

func (r memReader) Get(id string, _ ...string) (map[string]any, error) {
	rows := r.s.visible(r.uid, r.entity, func(row map[string]any) bool { return fmt.Sprint(row["id"]) == id })
	if len(rows) == 0 {
		return nil, errGone
	}
	return rows[0], nil
}

func newTestHub(s *memStore) *Hub {
	return New(Env{
		Keys:      [][]byte{[]byte("test-key-0123456789abcdef0123456")},
		Reader:    s.reader,
		KeyColumn: func(string) string { return "id" },
		InTx:      func(ctx context.Context, fn func(ctx context.Context) error) error { return fn(ctx) },
		Logger:    slog.New(slog.DiscardHandler),
	})
}

// listRegion registers a region listing entity's rows whose by column
// equals param by, as "id:val" pairs.
func listRegion(h *Hub, entity, by string) *RegionSpec {
	return namedRegion(h, uniq("list"), entity, by)
}

// namedRegion is listRegion under a name of the caller's choosing.
func namedRegion(h *Hub, name, entity, by string) *RegionSpec {
	spec := &RegionSpec{
		Name: name,
		Deps: []DepSpec{{Entity: entity, By: []string{by}}},
	}
	spec.Render = func(ctx context.Context, p map[string]string) (render.HTML, error) {
		rd, err := h.env.Reader(ctx, entity)
		if err != nil {
			return "", err
		}
		rows, err := rd.List(crud.ListOptions{})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, r := range rows {
			if fmt.Sprint(r[by]) == p[by] {
				fmt.Fprintf(&b, "%v:%v;", r["id"], r["val"])
			}
		}
		return render.HTML(b.String()), nil
	}
	h.RegisterRegion(spec)
	return spec
}

func valField(h *Hub, entity string) *FieldSpec {
	f := &FieldSpec{Entity: entity, Column: "val", Render: func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(fmt.Sprint(row["val"]))
	}}
	h.RegisterField(f)
	return f
}

// install puts updates and drops on cs as the sync gen, as an admitted
// sync or an applied install would.
func (h *Hub) install(cs *connState, updates map[int][]string, drops []int, gen uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.installLocked(cs, updates, drops, gen)
	return err
}

// publish marks what changes dirty, as a write committed here without a
// fanout would.
func (h *Hub) publish(changes []change) { h.publishFrom("", 0, changes) }
