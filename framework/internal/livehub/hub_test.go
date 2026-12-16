package livehub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

func syncAs(h *Hub, uid string, req syncRequest) (syncResponse, int) {
	return h.sync(WithHub(asUser(uid), h), req)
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
	cs, _ := h.conn("c1", "u1")
	var topics []string
	for i := range MaxTopicsPerConn + 100 {
		topics = append(topics, recordTopic(e, itoa(i)))
	}
	h.register(cs, recordsSub, topics)
	if n := len(cs.topics); n > MaxTopicsPerConn {
		t.Fatalf("conn holds %d topics, bound is %d", n, MaxTopicsPerConn)
	}
	if !cs.collapsed[e] {
		t.Fatalf("entity %s did not collapse", e)
	}
	h.publish([]change{{entity: e, id: itoa(MaxTopicsPerConn + 99)}}, false)
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("a write to a collapsed record marked %v, want [0]", got)
	}
}

func TestSubscriptionBoundAnswers413(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(e, "grp")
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
	body, _ := json.Marshal(syncRequest{C: "c1", Subs: append(subs, syncSub{I: 1000, D: d})})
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
	recs := map[string]string{}
	for i := range MaxRecsPerEntity + 1 {
		recs[itoa(i)] = "v1"
	}
	body, _ := json.Marshal(syncRequest{Recs: map[string]map[string]string{"items": recs}})
	if w := serveSync(h, "u1", body); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d records of one entity: status %d, want 413", MaxRecsPerEntity+1, w.Code)
	}
}

// fakeSavepoint is a savepoint's queue as db.InSavepoint builds it: its
// own queue, drained by the parent's once released.
func fakeSavepoint(ctx context.Context, tx *sql.Tx, release bool) context.Context {
	parent, _ := db.CommitQueueFromContext(ctx)
	child, q := db.WithTxQueue(ctx, tx)
	if release {
		parent.Add(q.RunAfterCommit)
	}
	return child
}

func TestStagedBoundCollapsesAcrossSavepoints(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(e)
	var sent [][]byte
	h.fan.send, h.fan.nodeID = func(b []byte) { sent = append(sent, b) }, "node-a"
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1", "u1")
	h.register(cs, recordsSub, []string{recordTopic(e, "999")})

	tx := &sql.Tx{}
	ctx, q := db.WithTxQueue(WithHub(context.Background(), h), tx)
	const writes = 1000
	for i := range writes {
		h.Changed(fakeSavepoint(ctx, tx, true), e, itoa(i), nil)
	}
	h.Changed(fakeSavepoint(ctx, tx, false), e, "999", nil) // rolled back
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
		var msg wireBatch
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
	valField(e)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1", "u1")
	h.register(cs, recordsSub, []string{recordTopic(e, "1")})

	tx := &sql.Tx{}
	ctx, _ := db.WithTxQueue(WithHub(context.Background(), h), tx)
	h.Changed(ctx, e, "1", nil)
	// The transaction rolls back: its queue never drains.
	if got := c.take(); len(got) != 0 {
		t.Fatalf("rolled-back write marked %v", got)
	}

	ctx, q := db.WithTxQueue(WithHub(context.Background(), h), &sql.Tx{})
	h.Changed(fakeSavepoint(ctx, tx, false), e, "1", nil)
	q.RunAfterCommit()
	if got := c.take(); len(got) != 0 {
		t.Fatalf("write in a rolled-back savepoint marked %v", got)
	}
}

func TestDescriptorBindsViewerAndParams(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(e, "grp")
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
	spec := listRegion(e, "grp")
	h.Open(newFakeConn("c1", "u1"))
	d := h.sign("u2", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u2", syncRequest{C: "c1", Subs: []syncSub{{I: 1, D: d}}, Recs: map[string]map[string]string{e: {"1": ""}}})
	cs, _ := h.conn("c1", "u1")
	if len(cs.subs) != 0 || len(cs.topics) != 0 {
		t.Fatalf("u2 registered on u1's connection: %v", cs.topics)
	}
}

func TestCloseDropsEveryIndexEntry(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(e, "grp")
	c := newFakeConn("c1", "u1")
	h.Open(c)
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u1", syncRequest{C: "c1", Subs: []syncSub{{I: 1, D: d}}, Recs: map[string]map[string]string{e: {"1": "", "2": ""}}})
	cs, _ := h.conn("c1", "u1")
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
	spec := listRegion(e, "grp")
	conns := map[string]*fakeConn{}
	for _, g := range []string{"a", "b", "c"} {
		c := newFakeConn("c"+g, "u1")
		conns[g] = c
		h.Open(c)
		d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": g}})
		syncAs(h, "u1", syncRequest{C: c.id, Subs: []syncSub{{I: 1, D: d}}})
	}
	ctx := WithHub(context.Background(), h)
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

func TestOriginConnSkipsOnlyItsOwnRecord(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(e, "grp")
	valField(e)
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "x"})
	mine, theirs := newFakeConn("mine", "u1"), newFakeConn("theirs", "u2")
	for _, c := range []*fakeConn{mine, theirs} {
		h.Open(c)
		d := h.sign(c.uid, descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
		syncAs(h, c.uid, syncRequest{C: c.id, Subs: []syncSub{{I: 3, D: d}}, Recs: map[string]map[string]string{e: {"1": ""}}})
	}
	ctx := withOrigin(WithHub(context.Background(), h), "mine", e, "1")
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
	spec := listRegion(e, "grp")
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "x"})
	c := newFakeConn("c", "u1")
	h.Open(c)
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	syncAs(h, "u1", syncRequest{C: "c", Subs: []syncSub{{I: 1, D: d}, {I: 2, D: d}}})
	if _, status := syncAs(h, "u1", syncRequest{C: "c", Drop: []int{2}}); status != http.StatusOK {
		t.Fatalf("drop answered %d", status)
	}
	h.Changed(WithHub(context.Background(), h), e, "1", map[string]any{"grp": "a"})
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
