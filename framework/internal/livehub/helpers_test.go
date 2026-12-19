package livehub

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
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

// inTenant is ctx in tenant tnt.
func inTenant(ctx context.Context, tnt string) context.Context {
	return tenant.SetTenantID(ctx, tnt)
}

var nameSeq atomic.Int64

// uniq is a name no other test uses.
func uniq(prefix string) string { return fmt.Sprintf("%s%d", prefix, nameSeq.Add(1)) }

// fakeMailbox records what the hub asks of one stream.
type fakeMailbox struct {
	mu     sync.Mutex
	gens   map[string]uint64
	bumps  []liveseam.Bump
	clears []string
	checks []fakeCheck
	resets int
	log    []string // "bump <addr>" and "check", in arrival order
}

type fakeCheck struct {
	addrs []string
	then  liveseam.Then
}

func newMailbox() *fakeMailbox { return &fakeMailbox{gens: map[string]uint64{}} }

func (m *fakeMailbox) Join(gens map[string]uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a, g := range gens {
		m.gens[a] = g
	}
}

func (m *fakeMailbox) Bump(b liveseam.Bump) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bumps = append(m.bumps, b)
	m.log = append(m.log, "bump "+b.Addr)
}

func (m *fakeMailbox) Clear(addrs []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clears = append(m.clears, addrs...)
}

func (m *fakeMailbox) Check(addrs []string, then liveseam.Then) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checks = append(m.checks, fakeCheck{append([]string(nil), addrs...), then})
	m.log = append(m.log, "check")
}

func (m *fakeMailbox) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resets++
}

// takeBumps returns and clears the bumps queued so far.
func (m *fakeMailbox) takeBumps() []liveseam.Bump {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.bumps
	m.bumps = nil
	return out
}

// bumped lists the addresses bumped so far, sorted, and clears them.
func (m *fakeMailbox) bumped() []string {
	var out []string
	for _, b := range m.takeBumps() {
		if !slices.Contains(out, b.Addr) {
			out = append(out, b.Addr)
		}
	}
	sort.Strings(out)
	return out
}

func (m *fakeMailbox) takeChecks() []fakeCheck {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.checks
	m.checks = nil
	return out
}

func (m *fakeMailbox) takeClears() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.clears
	m.clears = nil
	return out
}

// joinQuery is the stream query naming addrs.
func joinQuery(addrs ...string) url.Values {
	return url.Values{JoinParam: {EncodeJoin(addrs)}}
}

// admit opens a stream on h as the viewer on ctx joined to addrs and
// closes it with the test.
func admit(t *testing.T, h *Hub, ctx context.Context, addrs ...string) (*stream, *fakeMailbox, string) {
	t.Helper()
	mb := newMailbox()
	conn, ready := h.Admit(ctx, joinQuery(addrs...), mb)
	s := conn.(*stream)
	t.Cleanup(s.Close)
	return s, mb, ready
}

// testChannel registers pattern on h with join, admitting everyone as
// "member" when join is nil.
func testChannel(h *Hub, pattern string, join func(ctx context.Context, p map[string]string) (string, error)) *ChannelSpec {
	if join == nil {
		join = func(context.Context, map[string]string) (string, error) { return "member", nil }
	}
	c := &ChannelSpec{Pattern: pattern, Join: join}
	h.RegisterChannel(c)
	return c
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

// listRegion registers a region following ch that lists entity's rows
// whose by column equals param by, as "id:val" pairs.
func listRegion(h *Hub, ch *ChannelSpec, entity, by string) *RegionSpec {
	spec := &RegionSpec{Name: uniq("list"), Channels: []*ChannelSpec{ch}}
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

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
