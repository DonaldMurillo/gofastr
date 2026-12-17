package livehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

// The model: items carry a group, a value and an owner. A viewer reads an
// item when its owner is in the viewer's grant set. Each client shows one
// region per group plus the value field of every item its regions list.
// Writers change items, permissions change through the grants entity,
// and a scripted transport delays frames and breaks connections. After
// the writers stop and the transport drains, every client must show what
// a fresh read as its viewer shows.

type modelClient struct {
	uid     string
	conn    *fakeConn
	regions map[int]*modelRegion
	held    map[string]modelRecord // item id → what the client shows
	dirty   map[int]bool           // subscriptions to sync, 0 = held records
	seq     int
	gen     uint64 // the last sync number sent, as the page counts
}

type modelRegion struct {
	desc, tag string
	html      render.HTML
}

type modelRecord struct {
	v   string
	val render.HTML
}

type model struct {
	t       *testing.T
	rng     *rand.Rand
	h       *Hub
	s       *memStore
	items   string
	grants  string
	region  *RegionSpec
	clients []*modelClient
	sees    map[string]map[string]bool // viewer → owners it may read
	clock   time.Time
	writes  int
	conns   int
}

var (
	viewers = []string{"u1", "u2", "u3"}
	owners  = []string{"u1", "u2", "u3", "hidden"}
	groups  = []string{"a", "b"}
	valRe   = regexp.MustCompile(`val-([a-z0-9]+)-`)
)

func newModel(t *testing.T, seed uint64) *model {
	m := &model{
		t:      t,
		rng:    rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		s:      newMemStore(),
		items:  uniq("items"),
		grants: uniq("grants"),
		sees:   map[string]map[string]bool{},
		clock:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	m.h = newTestHub(m.s)
	for _, u := range viewers {
		m.sees[u] = map[string]bool{u: true}
	}
	m.s.canRead = func(uid, entity string, row map[string]any) bool {
		if entity != m.items {
			return true
		}
		return m.sees[uid][row["owner"].(string)]
	}
	m.region = &RegionSpec{
		Name: uniq("board"),
		Deps: []DepSpec{{Entity: m.items, By: []string{"grp"}}, {Entity: m.grants, Actor: "viewer"}},
	}
	m.region.Render = func(ctx context.Context, p map[string]string) (render.HTML, error) {
		rd, _ := m.s.reader(ctx, m.items)
		rows, _ := rd.List(crud.ListOptions{})
		var b strings.Builder
		for _, r := range rows {
			if r["grp"] == p["grp"] {
				fmt.Fprintf(&b, "[%v=%v]", r["id"], r["val"])
			}
		}
		return render.HTML(b.String()), nil
	}
	m.h.RegisterRegion(m.region)
	m.h.RegisterField(&FieldSpec{Entity: m.items, Column: "val", Render: func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(fmt.Sprint(row["val"]))
	}})
	for i := 1; i <= 8; i++ {
		m.s.put(m.items, map[string]any{
			"id": itoa(i), "grp": groups[i%2], "owner": owners[i%len(owners)],
			"val": fmt.Sprintf("val-%s-%d", owners[i%len(owners)], i), "updated_at": m.tick(),
		})
	}
	for i, u := range append(viewers, viewers[0]) {
		m.clients = append(m.clients, m.newClient(u, i))
	}
	m.h.afterRegister = func() {
		if m.rng.IntN(3) == 0 {
			m.step(false)
		}
	}
	return m
}

func (m *model) tick() time.Time {
	m.clock = m.clock.Add(time.Millisecond)
	return m.clock
}

func (m *model) ctx(uid string) context.Context { return asUser(uid) }

// newClient is a page as first rendered, then its stream opening.
func (m *model) newClient(uid string, n int) *modelClient {
	c := &modelClient{uid: uid, regions: map[int]*modelRegion{}, held: map[string]modelRecord{}, dirty: map[int]bool{}}
	for i, g := range groups {
		html, _ := m.region.Render(m.ctx(uid), map[string]string{"grp": g})
		c.regions[i+1] = &modelRegion{desc: m.h.sign(uid, descriptor{Name: m.region.Name, Params: map[string]string{"grp": g}}), tag: contentTag(html), html: html}
	}
	for _, id := range c.listed() {
		row, err := memReader{m.s, m.items, uid}.Get(id)
		if err == nil {
			c.held[id] = modelRecord{v: m.h.Version(m.items, row), val: render.HTML(fmt.Sprint(row["val"]))}
		}
	}
	m.connect(c)
	return c
}

// connect opens a fresh stream; a client that connects syncs everything,
// since it cannot know what changed while it had no stream.
func (m *model) connect(c *modelClient) {
	if c.conn != nil {
		m.h.Close(c.conn)
	}
	m.conns++
	c.conn = newFakeConn(fmt.Sprintf("conn%d", m.conns), c.uid)
	m.h.Open(c.conn)
	for num := range c.regions {
		c.dirty[num] = true
	}
	c.dirty[recordsSub] = true
}

// listed is every item id the client's regions show.
func (c *modelClient) listed() []string {
	var ids []string
	for _, r := range c.regions {
		for _, part := range strings.Split(string(r.html), "]") {
			if id, _, ok := strings.Cut(strings.TrimPrefix(part, "["), "="); ok {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// step is one random action. writesOnly limits it to writers.
func (m *model) step(transport bool) {
	switch k := m.rng.IntN(10); {
	case k < 4:
		m.writeItem()
	case k < 5:
		m.changeGrant()
	case !transport:
		m.writeItem()
	case k < 7:
		m.deliver(m.clients[m.rng.IntN(len(m.clients))])
	case k < 9:
		m.sync(m.clients[m.rng.IntN(len(m.clients))])
	default:
		m.connect(m.clients[m.rng.IntN(len(m.clients))])
	}
}

func (m *model) writeItem() {
	id := itoa(1 + m.rng.IntN(8))
	row := m.s.row(m.items, id)
	next := map[string]any{"id": id, "grp": row["grp"], "owner": row["owner"], "val": row["val"], "updated_at": m.tick()}
	switch m.rng.IntN(3) {
	case 0:
		next["grp"] = groups[m.rng.IntN(len(groups))]
	case 1:
		next["owner"] = owners[m.rng.IntN(len(owners))]
	}
	m.writes++
	next["val"] = fmt.Sprintf("val-%s-w%d", next["owner"], m.writes)
	var values map[string]any
	if m.rng.IntN(4) != 0 {
		values = map[string]any{"grp": []any{row["grp"], next["grp"]}}
	}
	switch m.rng.IntN(3) {
	case 0: // outside a transaction
		m.s.put(m.items, next)
		m.h.Changed(m.ctx(""), m.items, id, values)
	case 1: // committed transaction
		ctx, q := db.WithTxQueue(m.ctx(""), &sql.Tx{})
		m.s.put(m.items, next)
		m.h.Changed(ctx, m.items, id, values)
		q.RunAfterCommit()
	default: // rolled back: neither the row nor the change survives
		ctx, _ := db.WithTxQueue(m.ctx(""), &sql.Tx{})
		m.h.Changed(ctx, m.items, id, values)
	}
}

func (m *model) changeGrant() {
	u := viewers[m.rng.IntN(len(viewers))]
	o := owners[m.rng.IntN(len(owners)-1)] // "hidden" is never granted
	m.sees[u][o] = !m.sees[u][o]
	m.h.Changed(m.ctx(""), m.grants, u, map[string]any{"viewer": u})
}

func (m *model) deliver(c *modelClient) {
	for _, num := range c.conn.take() {
		c.dirty[num] = true
	}
}

// sync sends what the client holds dirty and applies the answer.
func (m *model) sync(c *modelClient) {
	if len(c.dirty) == 0 {
		return
	}
	c.gen++
	req := syncRequest{C: c.conn.id, G: c.gen}
	for num := range c.dirty {
		if r := c.regions[num]; r != nil {
			req.Subs = append(req.Subs, syncSub{I: num, D: r.desc, Tag: r.tag})
		}
	}
	if c.dirty[recordsSub] {
		held := map[string]string{}
		for id, r := range c.held {
			held[id] = r.v
		}
		req.Recs = map[string]map[string]string{m.items: held}
		req.Fields = map[string][]string{m.items: {"val"}}
	}
	clear(c.dirty)
	before := maps.Clone(m.sees[c.uid])
	resp, status := m.h.sync(m.ctx(c.uid), req)
	if status != 200 {
		m.t.Fatalf("sync status %d", status)
	}
	m.checkCanary(c.uid, before, resp)
	c.apply(m.items, resp)
}

// apply takes a sync answer the way the page does, then marks the
// records a region now lists but the client does not hold yet.
func (c *modelClient) apply(items string, resp syncResponse) {
	for num, out := range resp.Subs {
		var n int
		fmt.Sscan(num, &n)
		c.regions[n].tag, c.regions[n].html = out.Tag, out.HTML
	}
	for _, num := range resp.Gone {
		delete(c.regions, num)
	}
	for id, out := range resp.Recs[items] {
		c.held[id] = modelRecord{v: out.V, val: out.F["val"]}
	}
	for _, id := range resp.Lost[items] {
		delete(c.held, id)
	}
	listed := c.listed()
	for id := range c.held {
		if !slices.Contains(listed, id) {
			delete(c.held, id)
		}
	}
	for _, id := range listed {
		if _, ok := c.held[id]; !ok {
			c.held[id] = modelRecord{}
			c.dirty[recordsSub] = true
		}
	}
}

// checkCanary fails when an answer carries a value the viewer could read
// neither when the sync started nor when it ended: the hidden owner's, or
// one whose grant was revoked before the sync.
func (m *model) checkCanary(uid string, before map[string]bool, resp syncResponse) {
	b, _ := json.Marshal(resp)
	for _, match := range valRe.FindAllStringSubmatch(string(b), -1) {
		if !before[match[1]] && !m.sees[uid][match[1]] {
			m.t.Fatalf("%s received %q it may not read", uid, match[0])
		}
	}
}

func (m *model) quiesce() {
	for range 50 {
		busy := false
		for _, c := range m.clients {
			m.deliver(c)
			if len(c.dirty) > 0 {
				busy = true
				m.sync(c)
			}
		}
		if !busy {
			return
		}
	}
	m.t.Fatal("clients never went quiet")
}

func (m *model) check(seed uint64) {
	for i, c := range m.clients {
		for num, r := range c.regions {
			want, _ := m.region.Render(m.ctx(c.uid), map[string]string{"grp": groups[num-1]})
			if r.html != want {
				m.t.Fatalf("seed %d client %d (%s) region %d shows %q, a fresh read shows %q", seed, i, c.uid, num, r.html, want)
			}
		}
		for id, r := range c.held {
			row, err := memReader{m.s, m.items, c.uid}.Get(id)
			if err != nil {
				m.t.Fatalf("seed %d client %d (%s) holds item %s it cannot read", seed, i, c.uid, id)
			}
			if r.v != m.h.Version(m.items, row) || string(r.val) != fmt.Sprint(row["val"]) {
				m.t.Fatalf("seed %d client %d (%s) item %s shows %s@%s, a fresh read shows %v@%s", seed, i, c.uid, id, r.val, r.v, row["val"], m.h.Version(m.items, row))
			}
		}
	}
}

func TestModelConvergesToAFreshRead(t *testing.T) {
	for seed := range uint64(40) {
		m := newModel(t, seed)
		for range 400 {
			m.step(true)
		}
		m.h.afterRegister = nil
		m.quiesce()
		m.check(seed)
	}
}
