package livehub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
)

// syncAs runs req as uid. A request with no number gets the next one the
// stream has not seen, as the page would send.
func syncAs(h *Hub, uid string, req syncRequest) (syncResponse, int) {
	if req.G == 0 {
		req.G = 1
		if cs, ok := h.conn(req.C); ok {
			h.mu.Lock()
			req.G = cs.gen + 1
			h.mu.Unlock()
		}
	}
	return h.sync(asUser(uid), req)
}

func serveSync(h *Hub, uid string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SyncPath, bytes.NewReader(body)).WithContext(asUser(uid))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeSync(w, r)
	return w
}

func TestTopicBoundCollapsesEntity(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	var topics []string
	for i := range MaxTopicsPerConn + 100 {
		topics = append(topics, recordTopic(e, itoa(i)))
	}
	h.install(cs, map[int][]string{recordsSub: topics}, nil, 0)
	if n := len(cs.topics); n > MaxTopicsPerConn {
		t.Fatalf("conn holds %d topics, bound is %d", n, MaxTopicsPerConn)
	}
	if !cs.collapsed[e] {
		t.Fatalf("entity %s did not collapse", e)
	}
	h.publish([]change{{entity: e, id: itoa(MaxTopicsPerConn + 99)}})
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("a write to a collapsed record marked %v, want [0]", got)
	}
}

func TestSubscriptionBoundAnswers413(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	h.Open(newFakeConn("c1", "u1"))
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	var subs []syncSub
	for i := 1; i <= MaxSubsPerConn; i++ {
		subs = append(subs, syncSub{I: i, D: d})
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", Subs: subs}); status != http.StatusOK {
		t.Fatalf("256 subscriptions: status %d", status)
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", Subs: []syncSub{{I: 999, D: d}}}); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("257th subscription: status %d, want 413", status)
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", Subs: []syncSub{{I: 5, D: d}}}); status != http.StatusOK {
		t.Fatalf("re-sync of a held subscription: status %d", status)
	}
	body, _ := json.Marshal(syncRequest{C: "c1", G: 1, Subs: append(subs, syncSub{I: 1000, D: d})})
	if w := serveSync(h, "u1", body); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("one sync listing 257 subscriptions: status %d, want 413", w.Code)
	}
}

func TestSyncBodyBounds(t *testing.T) {
	h := newTestHub(newMemStore())
	big := []byte(`{"c":"` + strings.Repeat("x", MaxSyncBody) + `"}`)
	if w := serveSync(h, "u1", big); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body over %d bytes: status %d, want 413", MaxSyncBody, w.Code)
	}
	valField(h, "items")
	h.Open(newFakeConn("c1", "u1"))
	recs := map[string]string{}
	// One entity's held ids go in one IN list, so they stop at its cap.
	for i := range filter.MaxINListEntries {
		recs[itoa(i)] = "v1"
	}
	body, _ := json.Marshal(syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{"items": recs}})
	if w := serveSync(h, "u1", body); w.Code != http.StatusOK {
		t.Fatalf("%d records of one entity, the cap: status %d, want 200", filter.MaxINListEntries, w.Code)
	}
	recs[itoa(filter.MaxINListEntries)] = "v1"
	body, _ = json.Marshal(syncRequest{C: "c1", G: 2, Recs: map[string]map[string]string{"items": recs}})
	if w := serveSync(h, "u1", body); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d records of one entity: status %d, want 413", filter.MaxINListEntries+1, w.Code)
	}
}

func TestStagedBoundCollapsesAcrossSavepoints(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	var sent [][]byte
	h.fan.send, h.fan.nodeID = func(b []byte, _ func(error)) { sent = append(sent, b) }, "node-a"
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	h.install(cs, map[int][]string{recordsSub: []string{recordTopic(e, "999")}}, nil, 0)

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	const writes = 1000
	for i := range writes {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, e, itoa(i), nil) })
	}
	inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, e, "999", nil) })
	if got := c.take(); len(got) != 0 {
		t.Fatalf("stale before commit: %v", got)
	}
	q.RunAfterCommit()
	if n := len(sent); n > MaxStagedPerTx+1 {
		t.Fatalf("%d writes in one transaction sent %d fanout messages, want at most %d", writes, n, MaxStagedPerTx+1)
	}
	var wide int
	for _, raw := range sent {
		_, body, err := fanout.Unwrap(raw)
		if err != nil {
			t.Fatal(err)
		}
		var msg wireMsg
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Fatal(err)
		}
		for _, c := range msg.Changes {
			if c.Wide {
				wide++
			}
		}
	}
	if wide != 1 {
		t.Fatalf("sent %d entity-wide changes, want 1", wide)
	}
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("collapse did not reach a held record: %v", got)
	}
}

func TestRollbackDropsStagedChange(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	valField(h, e)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	h.install(cs, map[int][]string{recordsSub: []string{recordTopic(e, "1")}}, nil, 0)

	tx := &sql.Tx{}
	ctx, _ := db.WithTxQueue(context.Background(), tx)
	h.Changed(ctx, e, "1", nil)
	// The transaction rolls back: its queue never drains.
	if got := c.take(); len(got) != 0 {
		t.Fatalf("rolled-back write marked %v", got)
	}

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, e, "1", nil) })
	q.RunAfterCommit()
	if got := c.take(); len(got) != 0 {
		t.Fatalf("write in a rolled-back savepoint marked %v", got)
	}
}

// A CRUD write in a transaction with no commit queue cannot wait for the
// commit; the hub sends nothing and says so in the log, once.
func TestCrudWriteWithNoQueueIsLoggedNotSent(t *testing.T) {
	h := newTestHub(newMemStore())
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	e := uniq("ent")
	valField(h, e)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	h.install(cs, map[int][]string{recordsSub: []string{recordTopic(e, "1")}}, nil, 0)

	ctx := db.WithTx(context.Background(), &sql.Tx{})
	h.Changed(ctx, e, "1", nil)
	h.Changed(ctx, e, "1", nil)
	if got := c.take(); len(got) != 0 {
		t.Fatalf("a write with no queue marked %v before its commit", got)
	}
	if n := strings.Count(logged.String(), "reached no page"); n != 1 {
		t.Fatalf("logged the refusal %d times, want once:\n%s", n, logged.String())
	}
}

// A descriptor past the bound verify takes would answer gone on the first
// sync and empty a region SSR showed. RenderRegion checks the same bound:
// the region renders as static markup and the app hears why.
func TestRegionPastTheDescriptorBoundRendersStatic(t *testing.T) {
	h := newTestHub(newMemStore())
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	ctx := context.Background()

	fits := string(h.RenderRegion(ctx, spec, map[string]string{"grp": strings.Repeat("a", 1000)}))
	d, ok := attr(fits, "data-cui-live")
	if !ok {
		t.Fatal("a region under the bound rendered without a descriptor")
	}
	if _, ok := h.verify("", d); !ok {
		t.Fatal("a descriptor RenderRegion signed does not verify")
	}

	long := string(h.RenderRegion(ctx, spec, map[string]string{"grp": strings.Repeat("a", 1600)}))
	if strings.Contains(long, "data-cui-live") {
		t.Fatalf("a region past the bound carries a descriptor sync refuses: %.80s", long)
	}
	if !strings.Contains(logged.String(), "too long to sync") || !strings.Contains(logged.String(), spec.Name) {
		t.Fatalf("the app was not told which region went static:\n%s", logged.String())
	}
}

// attr is the value of attribute name in markup.
func attr(markup, name string) (string, bool) {
	_, rest, ok := strings.Cut(markup, name+`="`)
	if !ok {
		return "", false
	}
	v, _, ok := strings.Cut(rest, `"`)
	return html.UnescapeString(v), ok
}

func TestDescriptorBindsViewerAndParams(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	if _, ok := h.verify("u1", d); !ok {
		t.Fatal("descriptor does not verify for its own viewer")
	}
	if _, ok := h.verify("u2", d); ok {
		t.Fatal("descriptor verifies for another viewer")
	}
	other := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "b"}})
	payload, _, _ := strings.Cut(other, ".")
	_, sum, _ := strings.Cut(d, ".")
	if _, ok := h.verify("u1", payload+"."+sum); ok {
		t.Fatal("changed params verify under the old signature")
	}
	rotated := newTestHub(newMemStore())
	rotated.env.Keys = [][]byte{[]byte("new-key-0123456789abcdef01234567"), h.env.Keys[0]}
	if _, ok := rotated.verify("u1", d); !ok {
		t.Fatal("previous key no longer verifies")
	}

	h.Open(newFakeConn("c2", "u2"))
	resp, _ := syncAs(h, "u2", syncRequest{C: "c2", Subs: []syncSub{{I: 4, D: d}}})
	if !slices.Equal(resp.Gone, []int{4}) || len(resp.Subs) != 0 {
		t.Fatalf("another viewer's descriptor: gone %v subs %v", resp.Gone, resp.Subs)
	}
}

func TestSyncRegistersOnlyTheCallersConn(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	h.Open(newFakeConn("c1", "u1"))
	d := h.sign("u2", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u2", syncRequest{C: "c1", Subs: []syncSub{{I: 1, D: d}}, Recs: map[string]map[string]string{e: {"1": ""}}})
	cs, _ := h.conn("c1")
	if len(cs.subs) != 0 || len(cs.topics) != 0 {
		t.Fatalf("u2 registered on u1's connection: %v", cs.topics)
	}
}

func TestCloseDropsEveryIndexEntry(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	c := newFakeConn("c1", "u1")
	h.Open(c)
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u1", syncRequest{C: "c1", Subs: []syncSub{{I: 1, D: d}}, Recs: map[string]map[string]string{e: {"1": "", "2": ""}}})
	cs, _ := h.conn("c1")
	if len(cs.topics) == 0 {
		t.Fatal("sync registered nothing")
	}
	h.Close(c)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.conns)+len(h.topicConns)+len(h.prefixConns)+len(h.entityConns) != 0 {
		t.Fatalf("after close: conns %d topics %d prefixes %d entities %d", len(h.conns), len(h.topicConns), len(h.prefixConns), len(h.entityConns))
	}
}

func TestByColumnChangesMarkOldAndNewValues(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	conns := map[string]*fakeConn{}
	for _, g := range []string{"a", "b", "c"} {
		c := newFakeConn("c"+g, "u1")
		conns[g] = c
		h.Open(c)
		d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": g}})
		syncAs(h, "u1", syncRequest{C: c.id, Subs: []syncSub{{I: 1, D: d}}})
	}
	ctx := context.Background()
	h.Changed(ctx, e, "7", map[string]any{"grp": []any{"a", "b"}})
	for g, want := range map[string]bool{"a": true, "b": true, "c": false} {
		if got := len(conns[g].take()) > 0; got != want {
			t.Errorf("grp=%s marked %v, want %v", g, got, want)
		}
	}
	h.Changed(ctx, e, "7", nil) // grp unknown
	for g, c := range conns {
		if len(c.take()) == 0 {
			t.Errorf("unknown grp did not mark grp=%s", g)
		}
	}
}

// A region on the entity's key listens to that record's topic: a write
// of record 1 marks only row 1's regions, whether or not its values name
// the key, and only a change naming no record marks them all.
func TestKeyRegionsListenToTheirRecord(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "id")
	conns := map[string]*fakeConn{}
	for _, id := range []string{"1", "2"} {
		c := newFakeConn("c"+id, "u1")
		conns[id] = c
		h.Open(c)
		d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"id": id}})
		syncAs(h, "u1", syncRequest{C: c.id, Subs: []syncSub{{I: 1, D: d}}})
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		id     string
		values map[string]any
		want   map[string]bool
	}{
		{"id only", "1", nil, map[string]bool{"1": true, "2": false}},
		{"key in values", "", map[string]any{"id": "2"}, map[string]bool{"1": false, "2": true}},
		{"no record", "", nil, map[string]bool{"1": true, "2": true}},
	} {
		h.Changed(ctx, e, tc.id, tc.values)
		for id, want := range tc.want {
			if got := len(conns[id].take()) > 0; got != want {
				t.Errorf("%s: row %s marked %v, want %v", tc.name, id, got, want)
			}
		}
	}
}

// R3 new 1: an Actor column that is the entity's key listens to the
// viewer's own record, as a By column on the key does, so a write of
// that record reaches it with or without the key in values.
func TestActorOnTheKeyListensToTheViewersRecord(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("users")
	spec := &RegionSpec{Name: uniq("me"), Deps: []DepSpec{{Entity: e, Actor: "id"}},
		Render: func(context.Context, map[string]string) (render.HTML, error) { return "me", nil }}
	h.RegisterRegion(spec)
	conns := map[string]*fakeConn{}
	for _, uid := range []string{"u1", "u2"} {
		c := newFakeConn("c"+uid, uid)
		conns[uid] = c
		h.Open(c)
		syncAs(h, uid, syncRequest{C: c.id, Subs: []syncSub{{I: 1, D: h.sign(uid, descriptor{Name: spec.Name})}}})
	}
	ctx := context.Background()
	for _, values := range []map[string]any{nil, {"id": "u1"}} {
		h.Changed(ctx, e, "u1", values)
		if got := conns["u1"].take(); !slices.Equal(got, []int{1}) {
			t.Fatalf("values %v: u1's region marked %v, want [1]", values, got)
		}
		if got := conns["u2"].take(); len(got) != 0 {
			t.Fatalf("values %v: u2's region marked %v, want none", values, got)
		}
	}
}

func TestOriginConnSkipsOnlyItsOwnRecord(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	valField(h, e)
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "x"})
	mine, theirs := newFakeConn("mine", "u1"), newFakeConn("theirs", "u2")
	for _, c := range []*fakeConn{mine, theirs} {
		h.Open(c)
		d := h.sign(c.uid, descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
		syncAs(h, c.uid, syncRequest{C: c.id, Subs: []syncSub{{I: 3, D: d}}, Recs: map[string]map[string]string{e: {"1": ""}}})
	}
	ctx := withOrigin(context.Background(), "mine", e, "1")
	h.Changed(ctx, e, "1", map[string]any{"grp": "a"})
	if got := mine.take(); !slices.Equal(got, []int{3}) {
		t.Fatalf("origin conn marked %v, want only its region [3]", got)
	}
	if got := theirs.take(); !slices.Equal(got, []int{0, 3}) {
		t.Fatalf("other conn marked %v, want [0 3]", got)
	}
}

// A region the page dropped stops listening: a later change marks only
// the regions still on the page, and the dropped number frees its slot.
func TestDropUnsubscribesARegion(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "x"})
	c := newFakeConn("c", "u1")
	h.Open(c)
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u1", syncRequest{C: "c", Subs: []syncSub{{I: 1, D: d}, {I: 2, D: d}}})
	if _, status := syncAs(h, "u1", syncRequest{C: "c", Drop: []int{2}}); status != http.StatusOK {
		t.Fatalf("drop answered %d", status)
	}
	h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
	if got := c.take(); !slices.Equal(got, []int{1}) {
		t.Fatalf("change marked %v after dropping 2, want [1]", got)
	}
	h.mu.Lock()
	_, held := h.conns["c"].subs[2]
	h.mu.Unlock()
	if held {
		t.Fatal("the dropped region still holds its slot")
	}
}

// Astra 9: a topic set no collapse can bring under the bound is refused
// whole, and the connection keeps what it held.
func TestIrreducibleTopicSetIsRefused(t *testing.T) {
	h := newTestHub(newMemStore())
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	held := []string{recordTopic("keep", "1")}
	if err := h.install(cs, map[int][]string{recordsSub: held}, nil, 0); err != nil {
		t.Fatal(err)
	}
	var topics []string
	for i := range MaxTopicsPerConn + 1 {
		topics = append(topics, recordTopic("e"+itoa(i), "1")) // one record of each entity
	}
	if err := h.install(cs, map[int][]string{1: topics}, nil, 0); !errors.Is(err, errTooMany) {
		t.Fatalf("install of %d one-record entities: %v, want errTooMany", len(topics), err)
	}
	if len(cs.topics) != 1 || len(cs.subs) != 1 || len(cs.collapsed) != 0 {
		t.Fatalf("a refused install changed the connection: %d topics, %d subs, %d collapsed", len(cs.topics), len(cs.subs), len(cs.collapsed))
	}
}

// Astra 9: collapse state goes with the last topic of its entity, so
// replacing a set again and again keeps no history.
func TestCollapseStateGoesWithItsLastTopic(t *testing.T) {
	h := newTestHub(newMemStore())
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	for round := range 20 {
		e := "ent" + itoa(round)
		var topics []string
		for i := range MaxTopicsPerConn + 1 {
			topics = append(topics, recordTopic(e, itoa(i)))
		}
		if err := h.install(cs, map[int][]string{recordsSub: topics}, nil, 0); err != nil {
			t.Fatal(err)
		}
		if len(cs.collapsed) != 1 || !cs.collapsed[e] {
			t.Fatalf("round %d: collapsed %v, want only %s", round, cs.collapsed, e)
		}
	}
	h.unregister(cs, recordsSub)
	if len(cs.collapsed) != 0 {
		t.Fatalf("collapse state outlived its topics: %v", cs.collapsed)
	}
}

// Astra 10: a rolled-back savepoint uses none of the transaction's bound,
// and one savepoint holds at most MaxStagedPerTx changes before its
// entity goes wide.
func TestRolledBackSavepointsUseNoneOfTheBound(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	valField(h, e)
	var got []change
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		var m wireMsg
		_ = json.Unmarshal(body, &m)
		for _, w := range m.Changes {
			got = append(got, change{entity: w.Entity, id: w.ID, wide: w.Wide})
		}
	}, "node"

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	for i := range MaxStagedPerTx + 50 {
		inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, e, itoa(i), nil) })
	}
	for i := range 5 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, e, "kept"+itoa(i), nil) })
	}
	q.RunAfterCommit()
	if len(got) != 5 || slices.ContainsFunc(got, func(c change) bool { return c.wide }) {
		t.Fatalf("after %d rolled-back writes, 5 committed ones sent %+v", MaxStagedPerTx+50, got)
	}

	got = nil
	ctx, q = db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		for i := range MaxStagedPerTx + 10 {
			h.Changed(ctx, e, itoa(i), nil)
		}
		if n := len(h.batchOn(mustQueue(t, ctx)).changes); n != MaxStagedPerTx {
			t.Fatalf("one savepoint holds %d changes, bound is %d", n, MaxStagedPerTx)
		}
	})
	q.RunAfterCommit()
	if len(got) != 1 || !got[0].wide {
		t.Fatalf("a savepoint past the bound sent %d changes, want one entity-wide", len(got))
	}
}

func mustQueue(t *testing.T, ctx context.Context) txqueue.Queue {
	t.Helper()
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		t.Fatal("no commit queue on ctx")
	}
	tq, _ := txqueue.Of(q)
	return tq
}

// F3: a region the viewer loses access to answers gone, with no html,
// and stops listening; the page empties it on gone (core-ui/live).
func TestRevokedRegionIsGoneAndStopsListening(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	allowed := spec.Render
	var revoked atomic.Bool
	spec.Render = func(ctx context.Context, p map[string]string) (render.HTML, error) {
		if revoked.Load() {
			return "", crud.ErrForbidden
		}
		return allowed(ctx, p)
	}
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "secret"})
	c := newFakeConn("c", "u1")
	h.Open(c)
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	first, _ := syncAs(h, "u1", syncRequest{C: "c", Subs: []syncSub{{I: 1, D: d}}})
	if !strings.Contains(string(first.Subs["1"].HTML), "secret") {
		t.Fatalf("first sync did not render the region: %v", first.Subs)
	}

	revoked.Store(true)
	h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
	if got := c.take(); !slices.Equal(got, []int{1}) {
		t.Fatalf("change marked %v, want [1]", got)
	}
	resp, status := syncAs(h, "u1", syncRequest{C: "c", Subs: []syncSub{{I: 1, D: d, Tag: first.Subs["1"].Tag}}})
	if status != http.StatusOK || !slices.Equal(resp.Gone, []int{1}) {
		t.Fatalf("revoked region: status %d gone %v, want 200 [1]", status, resp.Gone)
	}
	if out, ok := resp.Subs["1"]; ok && strings.Contains(string(out.HTML), "secret") {
		t.Fatal("a gone region still answers its rows")
	}
	h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
	if got := c.take(); len(got) != 0 {
		t.Fatalf("a gone region still listens: marked %v", got)
	}
}

// F4: a declared integer version column wins over updated_at, which wins
// over a hash; the prefixes w, v, h sort in that order for the page.
func TestVersionPrefersTheDeclaredColumn(t *testing.T) {
	h := newTestHub(newMemStore())
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	row := map[string]any{"id": "1", "rev": int64(7), "updated_at": at}
	want := "v" + strconv.FormatInt(at.UnixMicro(), 10)
	if got := h.Version("docs", row); got != want {
		t.Fatalf("undeclared: %q, want %q", got, want)
	}
	h.RegisterVersionColumn("docs", "rev")
	for _, tc := range []struct {
		rev  any
		want string
	}{
		{int64(7), "w7"}, {7, "w7"}, {float64(7), "w7"}, {[]byte("7"), "w7"}, {"7", "w7"},
		{nil, want}, {int64(-1), want}, {7.5, want}, {"seven", want},
	} {
		row["rev"] = tc.rev
		if got := h.Version("docs", row); got != tc.want {
			t.Errorf("rev %#v: %q, want %q", tc.rev, got, tc.want)
		}
	}
	if got := h.Version("other", map[string]any{"rev": int64(7)}); got[0] != 'h' {
		t.Fatalf("another entity took docs' column: %q", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a second, different version column did not panic")
		}
	}()
	h.RegisterVersionColumn("docs", "rev")
	h.RegisterVersionColumn("docs", "other")
}

// F6: a region rendered without a param for one of its By columns panics
// with both names, instead of listening to the whole entity unnoticed.
func TestRegionWithoutItsByParamPanics(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := namedRegion(h, "board", "issues", "project_id")
	h.RenderRegion(asUser("u1"), spec, map[string]string{"project_id": "7"})
	defer func() {
		msg := fmt.Sprint(recover())
		if !strings.Contains(msg, `"board"`) || !strings.Contains(msg, `"project_id"`) || !strings.Contains(msg, "issues") {
			t.Fatalf("panic %q does not name the region, the entity and the column", msg)
		}
	}()
	h.RenderRegion(asUser("u1"), spec, map[string]string{"projectId": "7"})
}

func TestFailedRenderSignsNoDescriptor(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := &RegionSpec{Name: uniq("boom"), Deps: []DepSpec{{Entity: uniq("ent")}},
		Render: func(context.Context, map[string]string) (render.HTML, error) {
			return "secret", errors.New("not found")
		}}
	h.RegisterRegion(spec)
	out := string(h.RenderRegion(asUser("u1"), spec, nil))
	if strings.Contains(out, "data-cui-live") || strings.Contains(out, "secret") {
		t.Fatalf("a failed render came out as %q, want an empty element with no descriptor", out)
	}
}
