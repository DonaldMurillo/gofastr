package livehub

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
)

// Review 2, finding 1: a replica can stop holding the only registration
// of a region, and nothing on the stream's replica would notice. A
// replica silent for three beats counts as gone; every replica that
// heard it resyncs the streams it holds, whose pages register again
// wherever their next sync lands.
func TestSilentReplicaResyncsTheStreams(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	a := joined(t, s, f)
	// The clock moves only through ahead, so messages still arriving read it
	// safely.
	var ahead atomic.Int64
	a.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	b := newTestHub(s)
	stopB, err := b.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	e := uniq("ent")
	namedRegion(a, "board", e, "grp")
	namedRegion(b, "board", e, "grp")
	a.Attach(island.NewManager())
	c := newFakeConn("c1", "u1")
	a.Open(c)
	d := b.sign("u1", descriptor{Name: "board", Params: map[string]string{"grp": "x"}})
	if _, status := syncAs(b, "u1", syncRequest{C: "c1", G: 1, Subs: []syncSub{{I: 4, D: d}}}); status != http.StatusOK {
		t.Fatalf("sync on b: %d", status)
	}
	bNode := b.fan.node()
	waitFor(t, "a applying b's install", func() bool {
		a.fan.mu.Lock()
		defer a.fan.mu.Unlock()
		return a.fan.seen[bNode] == 1
	})
	stopB()
	// b sends nothing more, but its last messages, such as its answer to
	// a's first beat, may still wait in a's queue. A message published
	// now lands behind them; once a heard it, b's are all in.
	if err := f.Publish(context.Background(), fanoutTopic, fanout.Wrap("marker", []byte(`{"n":0,"b":true}`))); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a draining b's messages", func() bool {
		a.fan.mu.Lock()
		defer a.fan.mu.Unlock()
		_, ok := a.fan.heard["marker"]
		return ok
	})

	ahead.Store(int64(silentAfter - time.Second))
	a.tick()
	if n := c.resyncCount(); n != 0 {
		t.Fatalf("a replica quiet for less than %v resynced %d times", silentAfter, n)
	}
	ahead.Store(int64(silentAfter + time.Second))
	a.tick()
	a.tick()
	if n := c.resyncCount(); n != 1 {
		t.Fatalf("a replica silent past %v resynced the stream %d times, want once", silentAfter, n)
	}
}

// A request older than a sync the replica already saw for the stream, a
// retry's original arriving late, registers nothing.
func TestOlderSyncIsSuperseded(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	s.put(e, map[string]any{"id": "1", "val": "a"})
	s.put(e, map[string]any{"id": "2", "val": "b"})
	c := newFakeConn("c1", "u1")
	h.Open(c)
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 5, Recs: map[string]map[string]string{e: {"2": ""}}}); status != http.StatusOK {
		t.Fatalf("sync: %d", status)
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 4, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusConflict {
		t.Fatalf("an older sync answered %d, want 409", status)
	}
	h.Changed(context.Background(), e, "1", nil)
	if got := c.take(); len(got) != 0 {
		t.Fatalf("the older sync's record marked %v", got)
	}
	h.Changed(context.Background(), e, "2", nil)
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("the newer sync's record marked %v, want [0]", got)
	}
	body := []byte(`{"c":"c1","recs":{}}`)
	if w := serveSync(h, "u1", body); w.Code != http.StatusBadRequest {
		t.Fatalf("a sync with no generation answered %d, want 400", w.Code)
	}
}

// Review 2, finding 7: a sync's cleanup touches only what it registered.
// An older sync whose read finishes after a newer one leaves the newer
// registration alone.
func TestOlderSyncCleanupLeavesTheNewerRegistration(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	s.put(e, map[string]any{"id": "2", "val": "b"})
	c := newFakeConn("c1", "u1")
	h.Open(c)
	once := true
	h.afterRegister = func() {
		if !once {
			return
		}
		once = false
		// The older sync is between its registration and its read.
		if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 2, Recs: map[string]map[string]string{e: {"2": ""}}}); status != http.StatusOK {
			t.Errorf("newer sync: %d", status)
		}
	}
	resp, status := syncAs(h, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"1": ""}}})
	if status != http.StatusOK || !slices.Equal(resp.Lost[e], []string{"1"}) {
		t.Fatalf("older sync: %d lost %v", status, resp.Lost)
	}
	h.Changed(context.Background(), e, "2", nil)
	if got := c.take(); !slices.Equal(got, []int{recordsSub}) {
		t.Fatalf("after the older sync's cleanup a write to record 2 marked %v, want [0]", got)
	}
}

// failingFanout refuses every subscription.
type failingFanout struct{ fanout.Fanout }

func (failingFanout) Subscribe(string, func([]byte)) (func(), error) {
	return nil, errors.New("broker down")
}

// A replica that cannot hear the others registers nothing it would never
// be told about: the sync answers 503 and the page retries.
func TestSyncWithoutTheLaneAnswers503(t *testing.T) {
	h := newTestHub(newMemStore())
	if _, err := h.SetFanout(failingFanout{fanout.NewInProcess()}); err != nil {
		t.Fatal(err)
	}
	e := uniq("ent")
	valField(h, e)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusServiceUnavailable {
		t.Fatalf("a sync on a replica that cannot subscribe answered %d, want 503", status)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.topicConns) != 0 {
		t.Fatal("it registered topics anyway")
	}
}
