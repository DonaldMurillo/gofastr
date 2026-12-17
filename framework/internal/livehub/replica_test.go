package livehub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/render"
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

// Security R3 N2: a sync that fails after registering takes back the
// regions it registered too, so a region rendered before the failure
// stops hearing writes until the page syncs again and passes.
func TestFailedSyncKeepsNoRegions(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	ok := listRegion(h, e, "grp")
	boom := &RegionSpec{Name: uniq("boom"), Deps: []DepSpec{{Entity: e}},
		Render: func(context.Context, map[string]string) (render.HTML, error) { return "", errors.New("boom") }}
	h.RegisterRegion(boom)
	s.put(e, map[string]any{"id": "1", "val": "a", "grp": "a"})
	c := newFakeConn("c1", "u1")
	h.Open(c)
	_, status := syncAs(h, "u1", syncRequest{C: "c1", Subs: []syncSub{
		{I: 1, D: h.sign("u1", descriptor{Name: ok.Name, Params: map[string]string{"grp": "a"}})},
		{I: 2, D: h.sign("u1", descriptor{Name: boom.Name})},
	}})
	if status != http.StatusInternalServerError {
		t.Fatalf("sync answered %d, want 500", status)
	}
	h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
	if got := c.take(); len(got) != 0 {
		t.Fatalf("after a failed sync, a write marked %v", got)
	}
}

// A caller that hangs up mid-sync gets no answer worth logging, and the
// sync takes back what it registered like any other failure.
func TestCanceledSyncKeepsNothing(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	s.put(e, map[string]any{"id": "1", "val": "a", "grp": "a"})
	c := newFakeConn("c1", "u1")
	h.Open(c)
	ctx, cancel := context.WithCancel(asUser("u1"))
	h.afterRegister = cancel
	read := h.env.Reader
	h.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return read(ctx, entity)
	}
	_, status := h.sync(ctx, syncRequest{C: "c1", G: 1, Subs: []syncSub{
		{I: 1, D: h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})},
	}, Recs: map[string]map[string]string{}})
	if status != statusCanceled {
		t.Fatalf("canceled sync answered %d, want %d", status, statusCanceled)
	}
	h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
	if got := c.take(); len(got) != 0 {
		t.Fatalf("after a canceled sync, a write marked %v", got)
	}
}
