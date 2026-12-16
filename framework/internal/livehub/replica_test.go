package livehub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
)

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

func (c *fakeConn) has(sub int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stale[sub]
}

func (c *fakeConn) resyncCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resyncs
}

// joined returns a hub on f that stops with the test.
func joined(t *testing.T, s *memStore, f fanout.Fanout) *Hub {
	t.Helper()
	h := newTestHub(s)
	stop, err := h.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return h
}

// Two replicas that share no registry and no memory: the stream is open
// on a, its page's sync lands on b. A write anywhere still reaches the
// stream, because b keeps the subscription and forwards its marks to a.
func TestSyncOnAnotherReplicaStillMarksTheStream(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	a, b := joined(t, s, f), joined(t, s, f)
	e := uniq("ent")
	namedRegion(a, "board", e, "grp")
	namedRegion(b, "board", e, "grp")
	a.Attach(island.NewManager())
	c := newFakeConn("c1", "u1")
	a.Open(c)

	d := b.sign("u1", descriptor{Name: "board", Params: map[string]string{"grp": "x"}})
	if _, status := syncAs(b, "u1", syncRequest{C: "c1", Subs: []syncSub{{I: 4, D: d}}}); status != http.StatusOK {
		t.Fatalf("sync on b: %d", status)
	}
	a.Changed(context.Background(), e, "9", map[string]any{"grp": "x"})
	waitFor(t, "the mark b forwards for a's stream", func() bool { return c.has(4) })

	// The stream closes on a: b forgets the shadow.
	a.Close(c)
	waitFor(t, "b dropping the closed stream's shadow", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.shadows) == 0 && len(b.topicConns) == 0
	})
}

// A mark forwarded under another user's id never reaches the stream.
func TestForwardNeedsTheStreamsOwnUser(t *testing.T) {
	h := newTestHub(newMemStore())
	c := newFakeConn("c1", "u1")
	h.Open(c)
	h.applyForward([]wireForward{{Conn: "c1", User: "u2", Subs: []int{3}}, {Conn: "c1", User: "u2", Resync: true}})
	if c.has(3) || c.resyncCount() != 0 {
		t.Fatal("a forward naming another user reached the stream")
	}
	h.applyForward([]wireForward{{Conn: "c1", User: "u1", Subs: []int{3}}})
	if !c.has(3) {
		t.Fatal("a forward naming the stream's user did not reach it")
	}
}

// Shadows are bounded: past the per-user and total caps the oldest goes,
// and its stream is asked to resync so its page registers again.
func TestShadowsAreBoundedAndEvictionResyncs(t *testing.T) {
	h := newTestHub(newMemStore())
	var sent []wireMsg
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		var m wireMsg
		_ = json.Unmarshal(body, &m)
		sent = append(sent, m)
	}, "node"
	h.fan.f = fanout.NewInProcess()
	for i := range MaxShadowsPerUser + 1 {
		if _, ok := h.conn("s"+itoa(i), "u1"); !ok {
			t.Fatalf("shadow %d refused", i)
		}
	}
	h.mu.Lock()
	n, users := len(h.shadows), h.shadowUsers["u1"]
	_, first := h.shadows["s0"]
	h.mu.Unlock()
	if n != MaxShadowsPerUser || users != MaxShadowsPerUser || first {
		t.Fatalf("after %d shadows of one user: %d held, %d counted, oldest kept %v", MaxShadowsPerUser+1, n, users, first)
	}
	if len(sent) != 1 || len(sent[0].Forward) != 1 || sent[0].Forward[0].Conn != "s0" || !sent[0].Forward[0].Resync {
		t.Fatalf("evicting a shadow sent %+v, want one resync for s0", sent)
	}
	for i := range MaxShadows + 10 {
		h.conn("x"+itoa(i), "user"+itoa(i))
	}
	h.mu.Lock()
	n = len(h.shadows)
	h.mu.Unlock()
	if n != MaxShadows {
		t.Fatalf("%d shadows held, bound is %d", n, MaxShadows)
	}

	// A resync of every shadow goes out in messages of at most
	// forwardsPerMsg marks.
	sent = nil
	h.resyncAll()
	total := 0
	for _, m := range sent {
		if len(m.Forward) > forwardsPerMsg {
			t.Fatalf("one message carried %d forwards, bound is %d", len(m.Forward), forwardsPerMsg)
		}
		total += len(m.Forward)
	}
	if total != MaxShadows {
		t.Fatalf("resync forwarded %d streams, want %d", total, MaxShadows)
	}

	// An expired shadow goes on the next sweep.
	h.now = func() time.Time { return time.Now().Add(ShadowTTL + time.Minute) }
	h.sweepShadows()
	h.mu.Lock()
	n = len(h.shadows) + h.shadowLRU.Len() + len(h.shadowUsers)
	h.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d shadow entries left after every one expired", n)
	}
}

// Security F2: any caller can sync anonymously naming any stream id, so
// anonymous shadows share one small quota; a flood of them evicts only
// anonymous shadows, never a signed-in user's.
func TestAnonymousShadowsCannotEvictSignedInOnes(t *testing.T) {
	h := newTestHub(newMemStore())
	h.fan.send, h.fan.nodeID = func([]byte, func(error)) {}, "node"
	h.fan.f = fanout.NewInProcess()
	for i := range MaxShadowsPerUser {
		if _, ok := h.conn("s"+itoa(i), "u1"); !ok {
			t.Fatalf("shadow %d refused", i)
		}
	}
	for i := range MaxShadows + 10 {
		if _, ok := h.conn("anon"+itoa(i), ""); !ok {
			t.Fatalf("anonymous shadow %d refused", i)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.shadowUsers["u1"]; n != MaxShadowsPerUser {
		t.Fatalf("an anonymous flood left u1 %d of %d shadows", n, MaxShadowsPerUser)
	}
	if n := h.shadowUsers[""]; n != MaxAnonShadows {
		t.Fatalf("%d anonymous shadows held, quota is %d", n, MaxAnonShadows)
	}
	if n := len(h.shadows); n != MaxShadowsPerUser+MaxAnonShadows {
		t.Fatalf("%d shadows held, want %d", n, MaxShadowsPerUser+MaxAnonShadows)
	}
}

// Without other replicas a sync for a stream this replica does not hold
// registers nothing and still answers.
func TestSyncForAnUnknownStreamWithoutFanout(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	if _, status := syncAs(h, "u1", syncRequest{C: "elsewhere", Subs: []syncSub{{I: 1, D: d}}}); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if len(h.shadows) != 0 || len(h.topicConns) != 0 {
		t.Fatal("a replica with no fanout kept a subscription for a stream it cannot reach")
	}
}

// A replica that registers nothing, such as a worker, still sends its
// writes; the replica that holds the region works out which By columns
// the write left unknown from its own registry.
func TestOnlyAnAppWithLiveDataPublishes(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	var heard atomic.Int32
	cancel, err := f.Subscribe(fanoutTopic, func([]byte) { heard.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	worker, web := joined(t, s, f), joined(t, s, f)
	e := uniq("ent")
	spec := listRegion(web, e, "grp")
	web.Attach(island.NewManager())
	c := newFakeConn("c1", "u1")
	web.Open(c)
	d := web.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
	syncAs(web, "u1", syncRequest{C: "c1", G: 1, Subs: []syncSub{{I: 2, D: d}}})
	waitFor(t, "the sync's claim", func() bool { return heard.Load() == 1 })

	// An App with no live data sends nothing for its writes.
	worker.Changed(context.Background(), e, "5", nil)
	// A worker running the same registration sends them, and they mark
	// the page's region on the replica serving it.
	listRegion(worker, e, "grp")
	worker.Changed(context.Background(), e, "6", nil)
	waitFor(t, "the worker's write marking the region", func() bool { return c.has(2) })
	if n := heard.Load(); n != 2 {
		t.Fatalf("the lane carried %d messages, want the claim and one change", n)
	}
}

// A lost message shows as a gap in the sender's numbers, and every stream
// on the receiving replica resyncs: a skipped number, a beat past the
// last message, and a first message that is not the sender's first.
func TestGapInTheLaneResyncsEveryStream(t *testing.T) {
	for name, msgs := range map[string][]wireMsg{
		"skipped number": {{Seq: 1}, {Seq: 3}},
		"beat past last": {{Seq: 1}, {Seq: 2, Beat: true}},
		"late joiner":    {{Seq: 7}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHub(newMemStore())
			c := newFakeConn("c1", "u1")
			h.Open(c)
			for _, m := range msgs {
				h.receive("other", m)
			}
			if c.resyncCount() != 1 {
				t.Fatalf("resyncs %d, want 1", c.resyncCount())
			}
		})
	}
	h := newTestHub(newMemStore())
	c := newFakeConn("c1", "u1")
	h.Open(c)
	for _, m := range []wireMsg{{Seq: 1}, {Seq: 2}, {Seq: 2, Beat: true}, {Seq: 3}} {
		h.receive("other", m)
	}
	if c.resyncCount() != 0 {
		t.Fatalf("an unbroken sequence resynced %d times", c.resyncCount())
	}
}

// The sender numbers a message when it queues it, so a message its
// publish queue drops is a gap the receiver sees.
func TestDroppedPublishIsAGapAtTheReceiver(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	a, b := joined(t, s, f), joined(t, s, f)
	e := uniq("ent")
	valField(a, e)
	valField(b, e)
	b.Attach(island.NewManager())
	c := newFakeConn("c1", "u1")
	b.Open(c)

	a.fan.mu.Lock()
	send := a.fan.send
	dropped := false
	a.fan.send = func(raw []byte, failed func(error)) {
		if !dropped {
			dropped = true
			return
		}
		send(raw, failed)
	}
	a.fan.mu.Unlock()
	a.Changed(context.Background(), e, "1", nil) // seq 1, lost
	a.Changed(context.Background(), e, "2", nil) // seq 2
	waitFor(t, "the receiver noticing the lost message", func() bool { return c.resyncCount() == 1 })
}

// Neon 1: once a sync lists a record lost, writes to it stop marking the
// stream, so its writes cannot be watched by someone who cannot read it.
func TestLostRecordsStopListening(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	s.put(e, map[string]any{"id": "1", "val": "a", "owner": "u1"})
	s.put(e, map[string]any{"id": "2", "val": "b", "owner": "u2"})
	s.canRead = func(uid, _ string, row map[string]any) bool { return row["owner"] == uid }
	c := newFakeConn("c1", "u1")
	h.Open(c)
	resp, status := syncAs(h, "u1", syncRequest{C: "c1", Recs: map[string]map[string]string{e: {"1": "", "2": ""}}})
	if status != http.StatusOK || !slices.Equal(resp.Lost[e], []string{"2"}) {
		t.Fatalf("sync: %d lost %v", status, resp.Lost)
	}
	h.Changed(context.Background(), e, "2", nil)
	if got := c.take(); len(got) != 0 {
		t.Fatalf("a write to a lost record marked %v", got)
	}
	h.Changed(context.Background(), e, "1", nil)
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("a write to a held record marked %v, want [0]", got)
	}
}

// Neon 2: a sync holding a record of an entity no field renders, or with
// a malformed id, is refused before anything registers; the record cap
// counts every entity together.
func TestSyncRefusesRecordsItCannotHold(t *testing.T) {
	h := newTestHub(newMemStore())
	e, other := uniq("ent"), uniq("ent")
	valField(h, e)
	valField(h, other)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	half := func(prefix string) map[string]string {
		out := map[string]string{}
		for i := range MaxRecsPerSync/2 + 1 {
			out[prefix+itoa(i)] = ""
		}
		return out
	}
	for name, tc := range map[string]struct {
		recs map[string]map[string]string
		want int
	}{
		"unregistered entity":          {map[string]map[string]string{"nope": {"1": ""}}, http.StatusBadRequest},
		"empty id":                     {map[string]map[string]string{e: {"": ""}}, http.StatusBadRequest},
		"control in id":                {map[string]map[string]string{e: {"1\n2": ""}}, http.StatusBadRequest},
		"long id":                      {map[string]map[string]string{e: {string(make([]byte, maxIDLen+1)): ""}}, http.StatusBadRequest},
		"over the cap across entities": {map[string]map[string]string{e: half("a"), other: half("b")}, http.StatusRequestEntityTooLarge},
	} {
		body, _ := json.Marshal(syncRequest{C: "c1", G: 1, Recs: tc.recs})
		if w := serveSync(h, "u1", body); w.Code != tc.want {
			t.Errorf("%s: status %d, want %d", name, w.Code, tc.want)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.topicConns) != 0 {
		t.Fatalf("a refused sync registered %d topics", len(h.topicConns))
	}
}

// Security F1: a sync that fails after registering never learned which
// held records the caller may read, so it keeps none of them: a write to
// a record the caller cannot read never marks its stream.
func TestFailedSyncKeepsNoRecords(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e, bad := uniq("ent"), uniq("bad")
	valField(h, e)
	valField(h, bad)
	read := h.env.Reader
	h.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
		if entity == bad {
			return nil, errors.New("read failed")
		}
		return read(ctx, entity)
	}
	s.put(e, map[string]any{"id": "1", "val": "a", "owner": "u2"})
	s.canRead = func(uid, _ string, row map[string]any) bool { return row["owner"] == uid }
	c := newFakeConn("c1", "u1")
	h.Open(c)
	_, status := syncAs(h, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"1": ""}, bad: {"9": ""}}})
	if status != http.StatusInternalServerError {
		t.Fatalf("sync answered %d, want 500", status)
	}
	h.Changed(context.Background(), e, "1", nil)
	h.Changed(context.Background(), bad, "9", nil)
	if got := c.take(); len(got) != 0 {
		t.Fatalf("after a failed sync, writes marked %v", got)
	}
}
