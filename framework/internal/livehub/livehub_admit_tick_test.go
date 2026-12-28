package livehub

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	"github.com/DonaldMurillo/gofastr/internal/streamtest"
)

const Deny = ""

var (
	bg      = context.Background()
	nameSeq atomic.Int64
)

func noErr(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(tb testing.TB) T { tb.Helper(); noErr(tb, err); return v }
}

func req(tb testing.TB, ok bool, format string, args ...any) {
	tb.Helper()
	if !ok {
		tb.Fatalf(format, args...)
	}
}

func chk(tb testing.TB, ok bool, format string, args ...any) {
	tb.Helper()
	if !ok {
		tb.Errorf(format, args...)
	}
}

type testUser struct{ id string }

func (u testUser) GetID() string    { return u.id }
func (u testUser) GetEmail() string { return u.id + "@example.test" }

func asUser(uid string) context.Context {
	if uid == "" {
		return bg
	}
	return handler.SetUser(bg, testUser{uid})
}

func inTenant(ctx context.Context, tnt string) context.Context { return tenant.SetTenantID(ctx, tnt) }
func uniq(prefix string) string                                { return fmt.Sprintf("%s%d", prefix, nameSeq.Add(1)) }
func joinQuery(addrs ...string) url.Values                     { return url.Values{JoinParam: {EncodeJoin(addrs)}} }

type fakeCheck struct {
	addrs []string
	then  liveseam.Then
}

type fakeMailbox struct {
	mu     sync.Mutex
	gens   map[string]uint64
	bumps  []liveseam.Bump
	clears []string
	checks []fakeCheck
	resets int
	log    []string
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

func (m *fakeMailbox) Reset() { m.mu.Lock(); m.resets++; m.mu.Unlock() }

func (m *fakeMailbox) takeBumps() []liveseam.Bump {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.bumps
	m.bumps = nil
	return out
}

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

func (m *fakeMailbox) resetChecks() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.checks {
		if c.then == liveseam.ThenReset && c.addrs == nil {
			n++
		}
	}
	return n
}

func admit(t *testing.T, h *Hub, ctx context.Context, addrs ...string) (*stream, *fakeMailbox, string) {
	t.Helper()
	mb := newMailbox()
	conn, ready := h.Admit(ctx, joinQuery(addrs...), mb)
	s := conn.(*stream)
	t.Cleanup(s.Close)
	return s, mb, ready
}

func testChannel(h *Hub, pattern string, join func(context.Context, map[string]string) (string, error)) *ChannelSpec {
	if join == nil {
		join = func(context.Context, map[string]string) (string, error) { return "member", nil }
	}
	c := &ChannelSpec{Pattern: pattern, Join: join}
	h.RegisterChannel(c)
	return c
}

func projectHub(t *testing.T, join func(context.Context, map[string]string) (string, error)) (*Hub, *ChannelSpec) {
	t.Helper()
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{id}", join)
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	h.AddSource(c, "projects", map[string]string{"id": "id"})
	return h, c
}

type memStore struct {
	mu      sync.Mutex
	rows    map[string]map[string]map[string]any
	canRead func(uid, entity string, row map[string]any) bool
}

func newMemStore() *memStore { return &memStore{rows: map[string]map[string]map[string]any{}} }

func (s *memStore) put(entity string, row map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows[entity] == nil {
		s.rows[entity] = map[string]map[string]any{}
	}
	s.rows[entity][fmt.Sprint(row["id"])] = row
}

func (s *memStore) visible(uid, entity string, keep func(map[string]any) bool) []map[string]any {
	s.mu.Lock()
	canRead := s.canRead
	snap := make([]map[string]any, 0, len(s.rows[entity]))
	for _, r := range s.rows[entity] {
		cp := make(map[string]any, len(r))
		for k, v := range r {
			cp[k] = v
		}
		snap = append(snap, cp)
	}
	s.mu.Unlock()
	var out []map[string]any
	for _, r := range snap {
		if (canRead == nil || canRead(uid, entity, r)) && (keep == nil || keep(r)) {
			out = append(out, r)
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
		InTx:      func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) },
		Logger:    slog.New(slog.DiscardHandler),
	})
}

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
	f := &FieldSpec{Entity: entity, Column: "val", Render: func(_ context.Context, row map[string]any) render.HTML { return render.HTML(fmt.Sprint(row["val"])) }}
	h.RegisterField(f)
	return f
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		req(t, !time.Now().After(deadline), "timed out waiting for %s", what)
		time.Sleep(5 * time.Millisecond)
	}
}

func projectAddrs(first, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("project/%d", first+i)
	}
	return out
}

func clockedHub(t *testing.T) (*Hub, *time.Time) {
	t.Helper()
	h, now := newTestHub(newMemStore()), time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	testChannel(h, "project/{id}", nil)
	return h, &now
}

type viewerStream struct {
	s   *stream
	ctx context.Context
}

func (v viewerStream) tick() bool { return v.s.Recheck(v.ctx, nil, true) }

func fullStream(t *testing.T, h *Hub, ctx context.Context) viewerStream {
	t.Helper()
	s, _, _ := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	return viewerStream{s, ctx}
}

type readyOut struct {
	Ready   int      `json:"ready"`
	Denied  []string `json:"denied"`
	Skipped []string `json:"skipped"`
}

func parseReady(t *testing.T, raw string) readyOut {
	t.Helper()
	var r readyOut
	err := json.Unmarshal([]byte(raw), &r)
	req(t, err == nil && r.Ready == 1 && r.Denied != nil && r.Skipped != nil, "ready frame %q: %v", raw, err)
	return r
}

func panicOf(fn func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = strings.TrimSpace(strings.ReplaceAll(fmt.Sprint(r), "\n", " "))
		}
	}()
	fn()
	return ""
}

func mustPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	chk(t, panicOf(fn) != "", "%s did not panic", what)
}

func explicitBeforeReset(checks []fakeCheck) bool {
	return len(checks) == 2 && checks[0].then == liveseam.ThenRecheck && checks[0].addrs == nil && checks[1].then == liveseam.ThenReset
}

// --- Pattern & Registration tests ---

func TestPatternsParse(t *testing.T) {
	for _, bad := range []string{"", "a//b", "a/{x", "a/{x}/{x}", "a/{x-y}", "a/b c", "a/../b", "a/./b", "a/{}", "a/%41", strings.Repeat("a/", maxPatternSegs) + "a", strings.Repeat("a", MaxAddr+1)} {
		_, err := parsePattern(bad)
		chk(t, err != nil, "pattern %q parsed", bad)
	}
	for _, good := range []string{"project/{project_id}", "doc/{id}/presence", "global", "a.b~c-d_e/{X1}"} {
		_, err := parsePattern(good)
		chk(t, err == nil, "pattern %q refused: %v", good, err)
	}
}

func TestOverlappingPatternsPanic(t *testing.T) {
	for _, pair := range [][2]string{{"p/{a}", "p/{b}"}, {"p/{a}", "p/x"}, {"{a}/x", "p/{b}"}} {
		h := newTestHub(newMemStore())
		testChannel(h, pair[0], nil)
		mustPanic(t, pair[1]+" beside "+pair[0], func() { testChannel(h, pair[1], nil) })
	}
	h := newTestHub(newMemStore())
	testChannel(h, "p/{a}", nil)
	testChannel(h, "p/{a}/x", nil)
	testChannel(h, "q/{a}", nil)
}

func TestAddressRoundTrips(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "doc/{id}/v/{rev}", nil)
	for _, p := range []map[string]string{{"id": "1", "rev": "2"}, {"id": "a/b", "rev": "c d"}, {"id": "ü?#", "rev": "%"}} {
		addr := must(address(c, p))(t)
		got, ok := c.match(addr)
		req(t, ok && got["id"] == p["id"] && got["rev"] == p["rev"], "%v -> %q -> %v", p, addr, got)
		ch, _, ok := h.channelFor(addr)
		req(t, ok && ch == c, "channelFor(%q) missed", addr)
	}
	_, err := address(c, map[string]string{"id": "1"})
	req(t, err != nil && strings.Contains(err.Error(), `"rev"`), "missing param: %v", err)
	_, err = address(c, map[string]string{"id": strings.Repeat("x", MaxAddr), "rev": "1"})
	req(t, err != nil, "oversized addr made")
	for _, bad := range []string{"doc/1/v", "doc/1/w/2", "doc/%2f/v/1", "doc/%zz/v/1", "doc/a%2Fb/v/1x/"} {
		_, ok := c.match(bad)
		chk(t, !ok, "%q matched", bad)
	}
}

func TestRegistrationChecksNames(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{project_id}", nil)
	mustPanic(t, "From missing param", func() { h.AddSource(c, "issues", map[string]string{"project_id": "nope"}) })
	mustPanic(t, "no join", func() { h.RegisterChannel(&ChannelSpec{Pattern: "x/{a}"}) })
	other := newTestHub(newMemStore())
	mustPanic(t, "foreign channel", func() { other.RegisterRegion(&RegionSpec{Name: "r", Channels: []*ChannelSpec{{Pattern: "f/{a}"}}}) })
	mustPanic(t, "nil Values", func() { h.SetValues(c, nil) })
}

func TestRegionWithoutItsParamPanics(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{project_id}", nil)
	spec := listRegion(h, c, "issues", "project_id")
	h.RenderRegion(asUser("u1"), spec, map[string]string{"project_id": "7"})
	msg := panicOf(func() { h.RenderRegion(asUser("u1"), spec, map[string]string{"projectId": "7"}) })
	req(t, strings.Contains(msg, spec.Name) && strings.Contains(msg, "project_id"), "panic %q", msg)
	h.SetForRecord(spec, "projects", "id")
	msg = panicOf(func() { h.RenderRegion(asUser("u1"), spec, map[string]string{"project_id": "7"}) })
	req(t, strings.Contains(msg, spec.Name) && strings.Contains(msg, `"id"`), "panic %q", msg)
}

// --- Admission & Recheck tests ---

func TestJoinQueryBounds(t *testing.T) {
	h := newTestHub(newMemStore())
	enc := func(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }
	long := projectAddrs(0, 600)
	for name, q := range map[string]url.Values{
		"past 4 KiB": {JoinParam: {EncodeJoin(long)}}, "not base64": {JoinParam: {"!!!"}},
		"not array": {JoinParam: {enc(`{"a":1}`)}}, "not strings": {JoinParam: {enc(`[1]`)}},
		"empty addr": {JoinParam: {enc(`[""]`)}}, "long addr": {JoinParam: {EncodeJoin([]string{strings.Repeat("a", MaxAddr+1)})}},
		"j twice": {JoinParam: {EncodeJoin([]string{"a"}), EncodeJoin([]string{"b"})}},
	} {
		chk(t, h.CheckQuery(q) != nil, "%s accepted", name)
	}
	for name, q := range map[string]url.Values{
		"no j": {}, "padded": {JoinParam: {EncodeJoin([]string{"project/1"}) + "="}},
		"past MaxJoin": {JoinParam: {EncodeJoin(long[:MaxJoin+10])}}, "empty": {JoinParam: {EncodeJoin([]string{})}},
	} {
		chk(t, h.CheckQuery(q) == nil, "%s refused", name)
	}
}

func TestAdmitReportsDeniedAndSkipped(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		switch p["id"] {
		case "2":
			return Deny, nil
		case "3":
			return "", errors.New("db down")
		case "4":
			panic("join bug")
		}
		return "member", nil
	})
	_, mb, ready := admit(t, h, asUser("u1"), "project/1", "project/2", "project/3", "project/4", "nope/1", "project/1")
	r := parseReady(t, ready)
	req(t, slices.Equal(r.Denied, []string{"project/2", "project/3", "project/4", "nope/1"}) && len(r.Skipped) == 0 && len(mb.gens) == 1 && mb.gens["project/1"] != 0, "ready=%+v gens=%v", r, mb.gens)

	addrs := projectAddrs(10, MaxJoin+3)
	_, mb, ready = admit(t, h, asUser("u1"), addrs...)
	r = parseReady(t, ready)
	req(t, slices.Equal(r.Skipped, addrs[MaxJoin:]) && len(mb.gens) == MaxJoin, "skipped=%v joined=%d", r.Skipped, len(mb.gens))
}

func TestAdmitJoinsOutsideTheLock(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		h.mu.Lock()
		h.mu.Unlock()
		return "member", nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, _ := h.Admit(asUser("u1"), joinQuery("project/1"), newMailbox())
		c.Close()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock")
	}
}

func raceAdmission(t *testing.T, check func(*Hub, *ChannelSpec) error, races int) {
	t.Helper()
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	var c *ChannelSpec
	c = testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		if int(calls.Add(1)) <= races {
			chk(t, check(h, c) == nil, "check failed")
		}
		return "member", nil
	})
	s, mb, ready := admit(t, h, asUser("u1"), "project/1")
	r := parseReady(t, ready)
	if races < admitTries {
		req(t, int(calls.Load()) == races+1 && len(r.Denied) == 0 && s.joined["project/1"] != nil, "calls=%d ready=%+v", calls.Load(), r)
	} else {
		req(t, len(r.Denied) == 1 && len(s.joined) == 0 && len(mb.gens) == 0, "ready=%+v joined=%d", r, len(s.joined))
	}
	req(t, len(mb.takeChecks()) == 0, "raced check reached mailbox")
}

func TestAdmissionRacingACheckRunsAgain(t *testing.T) {
	for name, check := range map[string]func(*Hub, *ChannelSpec) error{
		"user": func(h *Hub, _ *ChannelSpec) error { return h.RecheckUser(asUser("admin"), "u1") },
		"address": func(h *Hub, c *ChannelSpec) error {
			return h.RecheckAddress(asUser("admin"), c, map[string]string{"id": "1"})
		},
		"tenant": func(h *Hub, _ *ChannelSpec) error { h.checkEveryStream(liveseam.ThenReset); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			for _, races := range []int{1, admitTries} {
				raceAdmission(t, check, races)
			}
		})
	}
}

type joinSpy struct {
	*fakeMailbox
	onJoin func()
}

func (m joinSpy) Join(gens map[string]uint64) { m.fakeMailbox.Join(gens); m.onJoin() }

func TestRecheckWaitingAtTheInstallReachesTheStream(t *testing.T) {
	h, _ := projectHub(t, nil)
	waited := make(chan struct{})
	mb := joinSpy{newMailbox(), func() {
		go func() { defer close(waited); chk(t, h.RecheckUser(asUser("admin"), "u1") == nil, "recheck err") }()
	}}
	h.installed = func() { <-waited }
	conn, ready := h.Admit(asUser("u1"), joinQuery("project/1"), mb)
	t.Cleanup(conn.Close)
	req(t, len(parseReady(t, ready).Denied) == 0, "denied")
	got := mb.takeChecks()
	req(t, len(got) == 1 && got[0].then == liveseam.ThenRecheck, "checks=%+v", got)
}

func TestAdmissionDeadline(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "slow/{id}", func(ctx context.Context, _ map[string]string) (string, error) { <-ctx.Done(); return "member", nil })
	start := time.Now()
	_, mb, ready := admit(t, h, asUser("u1"), "slow/1")
	req(t, time.Since(start) <= admitDeadline+time.Second && len(parseReady(t, ready).Denied) == 1 && len(mb.gens) == 0, "deadline failed")
}

func TestCloseDropsEveryIndexEntry(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", nil)
	var conns []liveseam.Conn
	for i, ctx := range []context.Context{asUser("u1"), asUser(""), inTenant(asUser("u1"), "t2"), inTenant(asUser("u2"), "t2")} {
		c, _ := h.Admit(ctx, joinQuery("project/1", fmt.Sprintf("project/%d", i+2)), newMailbox())
		conns = append(conns, c)
	}
	streams, members := h.localCount()
	req(t, streams == 4 && members == 8, "holding %d/%d", streams, members)
	for _, c := range conns {
		c.Close()
		c.Close()
	}
	req(t, h.emptyIndexes(), "indexes left")
}

func TestRecheckClearsWhatIsNowDenied(t *testing.T) {
	h := newTestHub(newMemStore())
	var revoked atomic.Bool
	c := testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		if p["id"] == "1" && revoked.Load() {
			return Deny, nil
		}
		return "member", nil
	})
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	revoked.Store(true)
	req(t, s.Recheck(asUser("u1"), nil, false), "recheck put off")
	req(t, slices.Equal(mb.takeClears(), []string{"project/1"}) && len(mb.takeChecks()) == 0, "clears/checks wrong")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": []any{"1", "2"}})
	req(t, slices.Equal(mb.bumped(), []string{"project/2"}), "bumped wrong")
}

func TestRelabelClearsAndAsksForARecheck(t *testing.T) {
	h := newTestHub(newMemStore())
	var label atomic.Value
	label.Store("viewer")
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) { return label.Load().(string), nil })
	s, mb, _ := admit(t, h, asUser("u1"), "project/1")
	label.Store("editor")
	s.Recheck(asUser("u1"), []string{"project/1"}, false)
	checks := mb.takeChecks()
	req(t, slices.Equal(mb.takeClears(), []string{"project/1"}) && len(checks) == 1 && checks[0].then == liveseam.ThenRecheck && len(checks[0].addrs) == 0 && len(s.joined) == 0, "relabel failed")
}

func TestRecheckCoversOnlyItsAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	var mu sync.Mutex
	var seen []string
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		mu.Lock()
		seen = append(seen, p["id"])
		mu.Unlock()
		return "member", nil
	})
	s, _, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	mu.Lock()
	seen = nil
	mu.Unlock()
	s.Recheck(asUser("u1"), []string{"project/2"}, false)
	mu.Lock()
	defer mu.Unlock()
	req(t, slices.Equal(seen, []string{"2"}), "seen=%v", seen)
}

func TestTickRecheckStaysInsideTheBudget(t *testing.T) {
	h, now := clockedHub(t)
	var calls atomic.Int32
	testChannel(h, "doc/{id}", func(context.Context, map[string]string) (string, error) { calls.Add(1); return "member", nil })
	s, _, _ := admit(t, h, asUser(""), "doc/1", "doc/2")
	calls.Store(0)
	h.ticks.mu.Lock()
	h.ticks.rollLocked(*now)
	h.ticks.tenants.add("", tickBudgetMax-1, tickTenantsMax)
	h.ticks.mu.Unlock()
	req(t, !s.Recheck(asUser(""), nil, true) && calls.Load() == 0, "tick ran past budget")
	req(t, s.Recheck(asUser(""), nil, false) && calls.Load() == 2, "explicit held to budget")
	*now = now.Add(tickWindow)
	req(t, s.Recheck(asUser(""), nil, true) && calls.Load() == 4, "window did not roll")
}

func TestTickRecheckSharesNoAnswers(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) { calls.Add(1); return "member", nil })
	a, _, _ := admit(t, h, asUser("u1"), "project/1")
	b, _, _ := admit(t, h, asUser("u1"), "project/1")
	x, _, _ := admit(t, h, asUser(""), "project/1")
	y, _, _ := admit(t, h, asUser(""), "project/1")
	calls.Store(0)
	a.Recheck(asUser("u1"), nil, true)
	b.Recheck(asUser("u1"), nil, true)
	req(t, calls.Load() == 2, "u1 shared: %d", calls.Load())
	x.Recheck(asUser(""), nil, true)
	y.Recheck(asUser(""), nil, true)
	req(t, calls.Load() == 4, "anon shared: %d", calls.Load())
	noErr(t, h.RecheckUser(bg, "u2"))
	a.Recheck(asUser("u1"), nil, true)
	req(t, calls.Load() == 5, "after check: %d", calls.Load())
}

func TestTickBudgetTablesAreBounded(t *testing.T) {
	var b, w tickBudget
	now := time.Unix(1000, 0)
	for i := range tickPrincipalsMax + 10 {
		b.take(now, &stream{tenant: fmt.Sprint("t", i%(tickTenantsMax+10)), user: fmt.Sprint("u", i)}, 1)
	}
	req(t, len(b.tenants.spent) == tickTenantsMax && len(b.principals.spent) == tickPrincipalsMax, "bounds exceeded")
	w.take(now, &stream{user: "a"}, tickPrincipalShare)
	w.take(now, &stream{user: "b"}, tickPrincipalShare)
	for range tickWaitPerPrincipal + 1 {
		w.take(now, &stream{user: "p"}, 1)
	}
	req(t, len(w.waiting) == tickWaitPerPrincipal, "per-principal wait=%d", len(w.waiting))
	for i := range tickWaitMax + 10 {
		w.take(now, &stream{user: fmt.Sprint("w", i)}, 1)
	}
	req(t, len(w.waiting) == tickWaitMax, "total wait=%d", len(w.waiting))
}

func TestRecheckStopsOnceItsContextEnds(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	var cancel context.CancelFunc
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		if calls.Add(1) > MaxJoin && cancel != nil {
			cancel()
		}
		return "member", nil
	})
	ctx := asUser("u1")
	s, mb, _ := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	cancel = stop
	req(t, !s.Recheck(rctx, nil, false) && calls.Load()-MaxJoin == 1 && len(mb.takeClears()) == 0, "did not stop cleanly")
	req(t, s.Recheck(ctx, nil, false) && len(mb.takeClears()) == 0, "retry failed")
}

func TestRecheckKeepsMembershipWhenAJoinFails(t *testing.T) {
	h := newTestHub(newMemStore())
	var answer atomic.Value
	answer.Store("member")
	c := testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		if p["id"] != "1" {
			return "member", nil
		}
		switch a := answer.Load().(string); a {
		case "down":
			return "", errors.New("database is down")
		case "gone":
			return "", errGone
		default:
			return a, nil
		}
	})
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	answer.Store("down")
	req(t, !s.Recheck(asUser("u1"), nil, false) && len(mb.takeClears()) == 0, "failed join cleared")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": []any{"1", "2"}})
	req(t, slices.Equal(mb.bumped(), []string{"project/1", "project/2"}), "bumped wrong")
	for _, deny := range []string{"gone", Deny} {
		answer.Store("member")
		s, mb, _ := admit(t, h, asUser("u1"), "project/1")
		answer.Store(deny)
		req(t, s.Recheck(asUser("u1"), nil, false) && slices.Equal(mb.takeClears(), []string{"project/1"}), "deny %q failed", deny)
	}
}

func TestRecheckClearsARefusalAtTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, aud string
		err       error
		answered  bool
		cleared   []string
	}{
		{"gone", "", sql.ErrNoRows, true, []string{"project/1"}},
		{"deny", Deny, nil, true, []string{"project/1"}},
		{"late relabel", "editor", nil, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(newMemStore())
			var cancel atomic.Pointer[context.CancelFunc]
			testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
				if f := cancel.Load(); f != nil {
					(*f)()
					return tc.aud, tc.err
				}
				return "member", nil
			})
			ctx := asUser("u1")
			s, mb, _ := admit(t, h, ctx, "project/1")
			rctx, stop := context.WithCancel(ctx)
			defer stop()
			cancel.Store(&stop)
			req(t, s.Recheck(rctx, nil, false) == tc.answered && slices.Equal(mb.takeClears(), tc.cleared) && len(mb.takeChecks()) == 0, "mismatch")
		})
	}
}

func TestUnansweredTickAsksForAnExplicitCheck(t *testing.T) {
	h := newTestHub(newMemStore())
	var down atomic.Bool
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		if down.Load() && p["id"] == "1" {
			return "", errors.New("database is down")
		}
		return "member", nil
	})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	mb.takeChecks()
	down.Store(true)
	req(t, s.Recheck(asUser("u1"), nil, true), "tick asked for own retry")
	got := mb.takeChecks()
	req(t, len(got) == 1 && slices.Equal(got[0].addrs, []string{"project/1"}) && got[0].then == liveseam.ThenNothing, "checks=%+v", got)
	req(t, !s.Recheck(asUser("u1"), nil, false) && len(mb.takeChecks()) == 0, "explicit check failed")
}

// --- Admit rate & stop tests ---

func TestAdmissionStopsOnceItsContextEnds(t *testing.T) {
	h := newTestHub(newMemStore())
	ctx, cancel := context.WithCancel(asUser("u1"))
	defer cancel()
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) { calls.Add(1); cancel(); return "member", nil })
	_, mb, ready := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	req(t, calls.Load() == 1 && len(parseReady(t, ready).Denied) == MaxJoin && len(mb.gens) == 0, "calls=%d", calls.Load())
}

func TestAdmissionStopsWhenTheStreamCloses(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		h.mu.Lock()
		var open []*stream
		for s := range h.streams {
			open = append(open, s)
		}
		h.mu.Unlock()
		for _, s := range open {
			s.Close()
		}
		return "member", nil
	})
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	req(t, calls.Load() == 1 && len(mb.gens) == 0, "calls=%d gens=%v", calls.Load(), mb.gens)
}

func TestAdmissionJoinsAreRateLimitedPerClient(t *testing.T) {
	h, now := clockedHub(t)
	full := joinQuery(projectAddrs(1, MaxJoin)...)
	for range admitJoinBurst / MaxJoin {
		noErr(t, h.LimitAdmission("ip:192.0.2.1", full))
	}
	req(t, h.LimitAdmission("ip:192.0.2.1", full) != nil, "past rate admitted")
	noErr(t, h.LimitAdmission("ip:192.0.2.2", full))
	noErr(t, h.LimitAdmission("ip:192.0.2.1", joinQuery()))
	*now = now.Add(time.Second)
	noErr(t, h.LimitAdmission("ip:192.0.2.1", full))
}

func TestAdmissionRateTableIsBounded(t *testing.T) {
	h, now := clockedHub(t)
	one, full := joinQuery("project/1"), joinQuery(projectAddrs(1, MaxJoin)...)
	for i := range admitClientsMax + 10 {
		noErr(t, h.LimitAdmission(fmt.Sprintf("ip:%d", i), one))
	}
	req(t, h.rates.size() <= admitClientsMax, "size=%d", h.rates.size())
	refused := false
	for i := range admitJoinBurst/MaxJoin + 1 {
		refused = refused || h.LimitAdmission(fmt.Sprintf("late:%d", i), full) != nil
	}
	req(t, refused, "overflow not rate limited")
	*now = now.Add(time.Minute)
	req(t, h.LimitAdmission("late:fresh", full) == nil && h.rates.clients["late:fresh"] != nil && h.rates.size() <= admitClientsMax, "eviction failed")
}

// --- Identity & SSE stream tests ---

func openSSEStream(t *testing.T, h *Hub, uid, tnt *atomic.Pointer[string], timeout time.Duration, addrs ...string) *streamtest.Tail {
	t.Helper()
	mgr := island.NewManager()
	h.Attach(mgr)
	inT := tenant.ResolveMiddleware(func(context.Context) string { return *tnt.Load() })(http.HandlerFunc(mgr.ServeSSE))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(r.Context(), func(c context.Context) (context.Context, bool) {
			return handler.SetUser(c, testUser{*uid.Load()}), true
		})
		ctx, _ = handler.RecheckPrincipal(ctx)
		inT.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	r := must(http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?session=s1&"+joinQuery(addrs...).Encode(), nil))(t)
	resp := must(http.DefaultClient.Do(r))(t)
	t.Cleanup(func() { _ = resp.Body.Close() })
	got := streamtest.Read(resp.Body)
	waitFor(t, "ready frame", func() bool { return strings.Contains(got.Text(), `{"ready":1,"denied":[]`) })
	return got
}

func streamAfterMove(t *testing.T, move string, each bool) {
	h, c := projectHub(t, nil)
	if each {
		h.SetEachChange(c)
	}
	var uid, tnt atomic.Pointer[string]
	u1, t1, u2, t2 := "u1", "t1", "u2", "t2"
	uid.Store(&u1)
	tnt.Store(&t1)
	got := openSSEStream(t, h, &uid, &tnt, 5*time.Second, "project/7")
	if move == "tenant" {
		tnt.Store(&t2)
	} else {
		uid.Store(&u2)
	}
	for _, in := range []string{"t1", "t2"} {
		h.Changed(inTenant(bg, in), "issues", "9", map[string]any{"project_id": "7"})
	}
	leaked := func() bool { return strings.Contains(got.Text(), `"b":[`) }
	waitFor(t, "close or bump", func() bool { return got.Done() || leaked() })
	req(t, !leaked(), "frame leaked after %s moved:\n%s", move, got.Text())
}

func TestStreamClosesWhenItsViewerOrTenantMoves(t *testing.T) {
	for _, move := range []string{"tenant", "viewer"} {
		for _, each := range []bool{false, true} {
			name := move
			if each {
				name += " checking each change"
			}
			t.Run(name, func(t *testing.T) { streamAfterMove(t, move, each) })
		}
	}
}

func TestUnansweredEachChangeCheckRetriesPastASpentBudget(t *testing.T) {
	var joins, failsLeft atomic.Int32
	h, c := projectHub(t, func(context.Context, map[string]string) (string, error) {
		joins.Add(1)
		if failsLeft.Add(-1) >= 0 {
			return "", errors.New("database is down")
		}
		return "member", nil
	})
	h.SetEachChange(c)
	var uid, tnt atomic.Pointer[string]
	u1, t0 := "u1", ""
	uid.Store(&u1)
	tnt.Store(&t0)
	got := openSSEStream(t, h, &uid, &tnt, 15*time.Second, "project/7")
	h.ticks.mu.Lock()
	h.ticks.rollLocked(h.now())
	h.ticks.tenants.add("", tickBudgetMax, tickTenantsMax)
	h.ticks.mu.Unlock()
	before := joins.Load()
	failsLeft.Store(1)
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "7"})
	waitFor(t, "failed join", func() bool { return joins.Load() > before })
	req(t, !strings.Contains(got.Text(), `"b":[`), "bump sent on failed join")
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(got.Text(), `"b":[`) {
		req(t, !time.Now().After(deadline), "bump never went out; joins=%d", joins.Load()-before)
		time.Sleep(20 * time.Millisecond)
	}
	req(t, joins.Load()-before == 2, "joins=%d, want 2", joins.Load()-before)
}

// --- Tick budget & Reset check tests ---

func TestTickBudgetIsFairPerTenantAndPrincipal(t *testing.T) {
	h, _ := clockedHub(t)
	u1 := asUser("u1")
	req(t, fullStream(t, h, u1).tick() && fullStream(t, h, u1).tick() && !fullStream(t, h, u1).tick(), "u1 share wrong")
	req(t, fullStream(t, h, asUser("")).tick() && !fullStream(t, h, asUser("")).tick(), "anon share wrong")
	req(t, fullStream(t, h, asUser("u2")).tick() && !fullStream(t, h, asUser("u3")).tick(), "tenant share wrong")
	req(t, fullStream(t, h, inTenant(asUser("u1"), "t2")).tick(), "t2 affected")
}

func TestTickBudgetRotatesAcrossStreams(t *testing.T) {
	h, now := clockedHub(t)
	var busy []viewerStream
	for _, u := range []string{"u1", "u1", "u2", "u2"} {
		busy = append(busy, fullStream(t, h, asUser(u)))
	}
	late := fullStream(t, h, asUser("late"))
	for _, v := range busy {
		req(t, v.tick(), "busy refused")
	}
	req(t, !late.tick(), "late fit spent tenant")
	*now = now.Add(tickWindow)
	refused := 0
	for _, v := range busy {
		if !v.tick() {
			refused++
		}
	}
	req(t, refused > 0 && late.tick(), "rotation failed")
}

func TestExplicitChecksSpendNoTickBudget(t *testing.T) {
	h, _ := clockedHub(t)
	var calls atomic.Int32
	testChannel(h, "doc/{id}", func(context.Context, map[string]string) (string, error) { calls.Add(1); return "member", nil })
	docs := make([]string, MaxJoin)
	for i := range docs {
		docs[i] = fmt.Sprintf("doc/%d", i)
	}
	ctx := asUser("u1")
	s, _, _ := admit(t, h, ctx, docs...)
	calls.Store(0)
	for range 4 {
		req(t, s.Recheck(ctx, nil, false), "explicit put off")
	}
	req(t, calls.Load() == 4*MaxJoin && s.Recheck(ctx, nil, true) && s.Recheck(ctx, nil, true), "explicit spent tick share")
}

func TestResetKeepsTheExplicitChecks(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	noErr(t, h.RecheckUser(ctx, "u1"))
	for i := range MaxStagedPerTx {
		h.Changed(ctx, "issues", itoa(i), nil)
	}
	for range MaxWideEntities + 1 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, uniq("wide"), "1", nil) })
	}
	b := h.batchOn(mustQueue(t, ctx))
	req(t, len(b.groups) == 1 && b.groups[0].R && b.groups[0].Check != nil && len(b.groups[0].Check.Users) == 1, "reset dropped check")
	noErr(t, h.RecheckUser(ctx, "u2"))
	req(t, b.groups[0].Check != nil && len(b.groups[0].Check.Users) == 2, "post-reset check dropped")
	q.RunAfterCommit()
	req(t, explicitBeforeReset(mb.takeChecks()), "missing explicit check")
	remote, _ := projectHub(t, nil)
	_, rmb, _ := admit(t, remote, asUser("u2"), "project/1")
	remote.receive("node", sent()[0])
	req(t, explicitBeforeReset(rmb.takeChecks()), "remote dropped check")
}

func TestEveryTenantResetKeepsItsChecks(t *testing.T) {
	var b batch
	b.add(nil, staged{tenant: "t1", check: &wireCheck{Users: []string{"u1"}}})
	for i := range 6000 {
		b.add(nil, staged{tenant: fmt.Sprintf("t%04d", i), change: &wireChange{E: "issues", I: "1"}})
	}
	req(t, len(b.groups) == 1 && b.groups[0].A && b.groups[0].Check != nil && b.groups[0].Check.All, "batch dropped check")
	for _, shrink := range []func([]*group) []*group{resetGroups, resetEverything} {
		req(t, shrink([]*group{{T: "t1", Check: &wireCheck{Users: []string{"u1"}}}, {T: "t2"}})[0].Check != nil, "refit dropped check")
	}
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, inTenant(asUser("u9"), "t9"), "project/1")
	h.deliver("x", []*group{{R: true, A: true, Check: &wireCheck{All: true}}})
	req(t, explicitBeforeReset(mb.takeChecks()), "missing explicit check")
}

func TestTickAnswerFromBeforeACheckIsNotReused(t *testing.T) {
	h := newTestHub(newMemStore())
	var allowed, hold atomic.Bool
	allowed.Store(true)
	entered, release := make(chan struct{}), make(chan struct{})
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		ok := allowed.Load()
		if hold.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		if ok {
			return "member", nil
		}
		return "", nil
	})
	u1 := asUser("u1")
	a, _, _ := admit(t, h, u1, "project/1")
	b, bmb, _ := admit(t, h, u1, "project/1")
	hold.Store(true)
	done := make(chan bool)
	go func() { done <- a.Recheck(u1, nil, true) }()
	<-entered
	allowed.Store(false)
	noErr(t, h.RecheckUser(bg, "u1"))
	close(release)
	<-done
	req(t, b.Recheck(u1, nil, true) && len(bmb.takeClears()) == 1, "reused stale answer")
}

func TestClosedStreamNeverWaitsForTheBudget(t *testing.T) {
	h, _ := clockedHub(t)
	u1 := asUser("u1")
	req(t, fullStream(t, h, u1).tick() && fullStream(t, h, u1).tick(), "share failed")
	late := fullStream(t, h, u1)
	h.rechecking = func(s *stream) {
		if s == late.s {
			s.Close()
		}
	}
	req(t, !late.tick(), "not put off")
	h.ticks.mu.Lock()
	defer h.ticks.mu.Unlock()
	req(t, h.ticks.waitOf(late.s) == nil, "closed stream waiting")
}
