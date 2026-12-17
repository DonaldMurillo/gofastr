package livehub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
)

func held(h *Hub, topic string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.topicConns[topic])
}

// Two replicas that share no registry and no memory: the stream is open
// on a, its page's sync lands on b. b registers nothing; it installs on
// a, which matches every write, wherever it was made, against the stream
// (live/subscriptions-live-with-the-stream).
func TestSyncOnAnotherReplicaInstallsOnTheStreamsReplica(t *testing.T) {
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
	if _, status := syncAs(b, "u1", syncRequest{C: "c1", G: 1, Subs: []syncSub{{I: 4, D: d}}}); status != http.StatusOK {
		t.Fatalf("sync on b: %d", status)
	}
	topic := columnTopic(e, "grp", "x")
	waitFor(t, "the install reaching a", func() bool { return held(a, topic) == 1 })
	if n := held(b, topic); n != 0 {
		t.Fatalf("the replica that served the sync holds %d registrations of a stream it does not hold", n)
	}
	a.Changed(context.Background(), e, "9", map[string]any{"grp": "x"})
	if !c.has(4) {
		t.Fatal("a write on the stream's replica did not mark the installed region")
	}
	c.take()
	b.Changed(context.Background(), e, "9", map[string]any{"grp": "x"})
	waitFor(t, "a write on b marking the region on a", func() bool { return c.has(4) })
}

// An install naming another user than the stream's registers nothing.
func TestInstallNeedsTheStreamsOwnUser(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	c := newFakeConn("c1", "u1")
	h.Open(c)
	h.applyInstall(wireInstall{Conn: "c1", User: "u2", Gen: 1, Subs: map[int][]string{3: {recordTopic(e, "1")}}})
	if n := held(h, recordTopic(e, "1")); n != 0 {
		t.Fatal("an install naming another user registered on the stream")
	}
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 1, Subs: map[int][]string{3: {recordTopic(e, "1")}}})
	if n := held(h, recordTopic(e, "1")); n != 1 {
		t.Fatal("an install naming the stream's user did not register")
	}
}

// Without other replicas a sync for a stream this replica does not hold
// registers nothing and still answers.
func TestSyncForAnUnknownStreamWithoutFanout(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	if _, status := syncAs(h, "u1", syncRequest{C: "elsewhere", G: 1, Subs: []syncSub{{I: 1, D: d}}}); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.conns) != 0 || len(h.topicConns) != 0 {
		t.Fatal("a replica with no fanout kept a subscription for a stream it cannot reach")
	}
}

// A replica that registers nothing, such as a worker, still sends its
// writes; the replica that holds the region works out which By columns
// the write left unknown from its own registry.
func TestOnlyAnAppWithLiveDataPublishes(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	var changes atomic.Int32
	cancel, err := f.Subscribe(fanoutTopic, func(raw []byte) {
		_, body, _ := fanout.Unwrap(raw)
		var m wireMsg
		if json.Unmarshal(body, &m) == nil && !m.Beat {
			changes.Add(1)
		}
	})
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
	if _, status := syncAs(web, "u1", syncRequest{C: "c1", G: 1, Subs: []syncSub{{I: 2, D: d}}}); status != http.StatusOK {
		t.Fatalf("sync: %d", status)
	}

	// An App with no live data sends nothing for its writes.
	worker.Changed(context.Background(), e, "5", nil)
	// A worker running the same registration sends them, and they mark
	// the page's region on the replica serving it.
	listRegion(worker, e, "grp")
	worker.Changed(context.Background(), e, "6", nil)
	waitFor(t, "the worker's write marking the region", func() bool { return c.has(2) })
	if n := changes.Load(); n != 1 {
		t.Fatalf("the lane carried %d messages besides beats, want the one change", n)
	}
}

// blackHole takes every message and never says how it went.
func blackHole([]byte, func(error)) {}

// A sync for a stream another replica holds answers 200 only once its
// install left; one the backend refused or never took answers 503, and
// the page retries.
func TestRemoteSyncAnswers503WhenTheInstallDoesNotLeave(t *testing.T) {
	for name, send := range map[string]func([]byte, func(error)){
		"refused":    func(_ []byte, done func(error)) { done(errors.New("broker down")) },
		"never sent": blackHole,
	} {
		t.Run(name, func(t *testing.T) {
			s := newMemStore()
			b := joined(t, s, fanout.NewInProcess())
			e := uniq("ent")
			valField(b, e)
			b.fan.mu.Lock()
			b.fan.send, b.fan.wait = send, 20*time.Millisecond
			b.fan.mu.Unlock()
			if _, status := syncAs(b, "u1", syncRequest{C: "far", G: 1, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusServiceUnavailable {
				t.Fatalf("a sync whose install did not leave answered %d, want 503", status)
			}
		})
	}
}

// Review 3: W's change commits after b's read began and reaches a before
// b's install does, so a matched it against the topics the stream held
// then and missed it. The install carries what b had heard of each
// sender before it read; a replays every change it holds past that
// against what the install put there
// (live/install-replays-what-the-read-may-have-missed).
func TestInstallReplaysWhatTheReadMayHaveMissed(t *testing.T) {
	s := newMemStore()
	f := fanout.NewInProcess()
	a, b, w := joined(t, s, f), joined(t, s, f), joined(t, s, f)
	e := uniq("ent")
	for _, h := range []*Hub{a, b, w} {
		valField(h, e)
	}
	s.put(e, map[string]any{"id": "7", "val": "old"})
	a.Attach(island.NewManager())
	c := newFakeConn("c1", "u1")
	a.Open(c)
	wNode := w.fan.node()
	b.afterRegister = func() {
		// b has captured what it heard and is about to read. W commits a
		// change the read does not see, and a hears it first.
		w.Changed(context.Background(), e, "7", nil)
		waitFor(t, "a hearing W's change", func() bool {
			a.fan.mu.Lock()
			defer a.fan.mu.Unlock()
			return a.fan.seen[wNode] == 1
		})
	}
	read := b.env.Reader
	b.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
		// The read's snapshot predates W's commit.
		return read(ctx, entity)
	}
	if _, status := syncAs(b, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"7": ""}}}); status != http.StatusOK {
		t.Fatalf("sync on b: %d", status)
	}
	waitFor(t, "the install reaching a", func() bool { return held(a, recordTopic(e, "7")) == 1 })
	if !c.has(recordsSub) {
		t.Fatal("a change a heard before the install was never matched against what it installed")
	}
	if n := c.resyncCount(); n != 0 {
		t.Fatalf("the replay resynced the stream %d times", n)
	}
}

// The same hole, driven message by message: a change W sent past the
// number the install names marks the installed record; one at or before
// it does not.
func TestInstallReplaysOnlyChangesPastWhatTheReaderHeard(t *testing.T) {
	e := uniq("ent")
	for name, tc := range map[string]struct {
		seen uint64
		want []int
	}{
		"read before the change": {0, []int{recordsSub}},
		"read after the change":  {1, []int{}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestHub(newMemStore())
			c := newFakeConn("c1", "u1")
			a.Open(c)
			a.receive("W", wireMsg{Seq: 1, Changes: []wireChange{{Entity: e, ID: "7"}}})
			a.receive("B", wireMsg{Seq: 1, Install: &wireInstall{Conn: "c1", User: "u1", Gen: 1,
				Subs: map[int][]string{recordsSub: {recordTopic(e, "7")}}, Seen: map[string]uint64{"W": tc.seen}}})
			if got := c.take(); !slices.Equal(got, tc.want) {
				t.Fatalf("marked %v, want %v", got, tc.want)
			}
			if n := c.resyncCount(); n != 0 {
				t.Fatalf("resynced %d times", n)
			}
		})
	}
}

// When the ring no longer holds every change past what the reader heard,
// by age, by count, or because a message went missing, the install
// resyncs its own stream and no other.
func TestInstallResyncsWhenTheRingIsTooShort(t *testing.T) {
	e := uniq("ent")
	install := func(h *Hub, seen uint64) {
		h.receive("B", wireMsg{Seq: 1, Install: &wireInstall{Conn: "c1", User: "u1", Gen: 1,
			Subs: map[int][]string{recordsSub: {recordTopic(e, "7")}}, Seen: map[string]uint64{"W": seen}}})
	}
	for name, fill := range map[string]func(h *Hub){
		"aged out": func(h *Hub) {
			h.receive("W", wireMsg{Seq: 1, Changes: []wireChange{{Entity: e, ID: "7"}}})
			h.ring.expire(time.Now().Add(RingAge + time.Second))
		},
		"evicted by count": func(h *Hub) {
			batch := make([]wireChange, RingChanges/2)
			for i := range batch {
				batch[i] = wireChange{Entity: e, ID: itoa(i)}
			}
			for seq := uint64(1); seq <= 3; seq++ {
				h.receive("W", wireMsg{Seq: seq, Changes: batch})
			}
		},
		"lost on the way": func(h *Hub) {
			h.receive("W", wireMsg{Seq: 1, Changes: []wireChange{{Entity: e, ID: "1"}}})
			h.receive("W", wireMsg{Seq: 3, Changes: []wireChange{{Entity: e, ID: "3"}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHub(newMemStore())
			c, other := newFakeConn("c1", "u1"), newFakeConn("c2", "u2")
			h.Open(c)
			h.Open(other)
			fill(h)
			before := other.resyncCount()
			c.mu.Lock()
			c.resyncs = 0
			c.mu.Unlock()
			install(h, 0)
			if n := c.resyncCount(); n != 1 {
				t.Fatalf("the installed stream resynced %d times, want once", n)
			}
			if n := other.resyncCount(); n != before {
				t.Fatal("a short ring resynced a stream the install did not name")
			}
		})
	}
}

// The ring holds at most RingChanges changes and none older than
// RingAge; what leaves raises its sender's floor.
func TestRingIsBoundedByCountAndAge(t *testing.T) {
	var r changeRing
	now := time.Now()
	one := []change{{entity: "e", id: "1"}}
	for seq := uint64(1); seq <= RingChanges+5; seq++ {
		r.add("W", seq, now, one)
	}
	if r.n != RingChanges || len(r.msgs) != RingChanges || r.floor["W"] != 5 {
		t.Fatalf("after %d changes: %d held in %d messages, floor %d; want %d held, floor 5", RingChanges+5, r.n, len(r.msgs), r.floor["W"], RingChanges)
	}
	r.add("V", 1, now.Add(RingAge/2), one)
	r.expire(now.Add(RingAge + time.Second))
	if r.n != 1 || r.floor["W"] != RingChanges+5 || r.floor["V"] != 0 {
		t.Fatalf("after RingAge: %d held, floors %v; want V's one change kept", r.n, r.floor)
	}
	var got int
	if !r.since(map[string]uint64{"W": RingChanges + 5}, func(change) { got++ }) || got != 1 {
		t.Fatalf("since past the floor: replayed %d, want V's one change", got)
	}
	if r.since(map[string]uint64{"W": RingChanges}, func(change) {}) {
		t.Fatal("since before W's floor claimed the ring was complete")
	}
}

// Review 3, old 7: a sync numbered no higher than one already admitted
// for the stream, an install's included, registers nothing; an install
// older than what a subscription holds leaves it as it is.
func TestSyncNumbersOnlyRise(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	s.put(e, map[string]any{"id": "1", "val": "a"})
	s.put(e, map[string]any{"id": "2", "val": "b"})
	c := newFakeConn("c1", "u1")
	h.Open(c)
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 2, Subs: map[int][]string{recordsSub: {recordTopic(e, "2")}}})
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusConflict {
		t.Fatalf("a sync older than an applied install answered %d, want 409", status)
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 2, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusConflict {
		t.Fatalf("a sync numbered like an applied install answered %d, want 409", status)
	}
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 1, Subs: map[int][]string{recordsSub: {recordTopic(e, "1")}}})
	if held(h, recordTopic(e, "1")) != 0 || held(h, recordTopic(e, "2")) != 1 {
		t.Fatal("an older install replaced a newer registration")
	}
	if _, status := syncAs(h, "u1", syncRequest{C: "c1", G: 3, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusOK {
		t.Fatalf("a newer sync answered %d", status)
	}
	if held(h, recordTopic(e, "1")) != 1 || held(h, recordTopic(e, "2")) != 0 {
		t.Fatal("a newer sync did not replace the install's records")
	}
}

// A subscription a newer sync dropped stays dropped when an older
// install for it arrives late. Past MaxDroppedPerConn the oldest drop is
// forgotten, and an install the stream can no longer judge resyncs it.
func TestDroppedSubscriptionsStayDropped(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	c := newFakeConn("c1", "u1")
	h.Open(c)
	cs, _ := h.conn("c1")
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 1, Subs: map[int][]string{4: {recordTopic(e, "4")}}})
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 3, Drop: []int{4}})
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 2, Subs: map[int][]string{4: {recordTopic(e, "4")}}})
	if held(h, recordTopic(e, "4")) != 0 || c.resyncCount() != 0 {
		t.Fatal("an install older than the drop brought the subscription back")
	}

	h.mu.Lock()
	for num := range MaxDroppedPerConn {
		h.forgetSubLocked(cs, 100+num, uint64(10+num))
	}
	n, floor := len(cs.dropped), cs.floor
	h.mu.Unlock()
	if n != MaxDroppedPerConn || floor != 3 {
		t.Fatalf("after %d drops: %d remembered, floor %d; want %d and the oldest drop's sync, 3", MaxDroppedPerConn+1, n, floor, MaxDroppedPerConn)
	}
	h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 3, Subs: map[int][]string{4: {recordTopic(e, "4")}}})
	if held(h, recordTopic(e, "4")) != 0 || c.resyncCount() != 1 {
		t.Fatal("an install the stream can no longer judge did not resync it")
	}
}

// Review 3, old 7: a sync's cleanup changes a subscription only while it
// is still the one that sync registered. An install of a newer sync that
// lands during an older sync's read keeps its records.
func TestOlderSyncCleanupLeavesTheInstallsRegistration(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	c := newFakeConn("c1", "u1")
	h.Open(c)
	h.afterRegister = func() {
		h.afterRegister = nil
		h.applyInstall(wireInstall{Conn: "c1", User: "u1", Gen: 2, Subs: map[int][]string{recordsSub: {recordTopic(e, "1")}}})
	}
	// Record 1 does not exist, so the older sync lists it lost and its
	// cleanup would drop it.
	resp, status := syncAs(h, "u1", syncRequest{C: "c1", G: 1, Recs: map[string]map[string]string{e: {"1": ""}}})
	if status != http.StatusOK || !slices.Equal(resp.Lost[e], []string{"1"}) {
		t.Fatalf("older sync: %d lost %v", status, resp.Lost)
	}
	if held(h, recordTopic(e, "1")) != 1 {
		t.Fatal("the older sync's cleanup removed what the newer install registered")
	}
}

// flakyFanout refuses the first fails subscriptions.
type flakyFanout struct {
	fanout.Fanout
	mu    sync.Mutex
	fails int
	tries int
}

func (f *flakyFanout) Subscribe(topic string, fn func([]byte)) (func(), error) {
	f.mu.Lock()
	f.tries++
	fail := f.tries <= f.fails
	f.mu.Unlock()
	if fail {
		return nil, errors.New("broker down")
	}
	return f.Fanout.Subscribe(topic, fn)
}

func (f *flakyFanout) attempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tries
}

// A replica whose subscription failed tries again on a growing wait, up
// to listenRetryMax, and once it hears the others again resyncs every
// stream it holds: they missed whatever was sent meanwhile.
func TestFailedSubscriptionIsRetriedAndResyncs(t *testing.T) {
	f := &flakyFanout{Fanout: fanout.NewInProcess(), fails: 2}
	h := joined(t, newMemStore(), f)
	now := time.Now()
	h.now = func() time.Time { return now }
	h.Attach(island.NewManager()) // try 1 fails, the next is due in beatEvery
	c := newFakeConn("c1", "u1")
	h.Open(c)

	h.tick()
	if n := f.attempts(); n != 1 {
		t.Fatalf("a tick before the retry was due subscribed %d times", n)
	}
	h.now = func() time.Time { return now.Add(beatEvery) }
	h.tick() // try 2 fails, the next is due 2*beatEvery later
	if n := f.attempts(); n != 2 {
		t.Fatalf("tries %d, want 2", n)
	}
	h.now = func() time.Time { return now.Add(2 * beatEvery) }
	h.tick()
	if n := f.attempts(); n != 2 {
		t.Fatal("the wait after a second failure did not grow")
	}
	if n := c.resyncCount(); n != 0 {
		t.Fatalf("resynced %d times before hearing the others", n)
	}
	h.now = func() time.Time { return now.Add(3 * beatEvery) }
	h.tick() // try 3 succeeds
	if n := f.attempts(); n != 3 || c.resyncCount() != 1 {
		t.Fatalf("after recovering: %d tries, %d resyncs; want 3 and 1", n, c.resyncCount())
	}
	h.now = func() time.Time { return now.Add(time.Hour) }
	h.tick()
	if n := f.attempts(); n != 3 {
		t.Fatal("a replica already listening subscribed again")
	}

	// The wait stops growing at listenRetryMax.
	h.fan.mu.Lock()
	h.fan.retryGap = listenRetryMax
	h.fan.mu.Unlock()
	g := &flakyFanout{Fanout: fanout.NewInProcess(), fails: 1}
	h2 := joined(t, newMemStore(), g)
	h2.fan.mu.Lock()
	h2.fan.retryGap = listenRetryMax
	h2.fan.mu.Unlock()
	h2.Attach(island.NewManager())
	h2.fan.mu.Lock()
	gap := h2.fan.retryGap
	h2.fan.mu.Unlock()
	if gap != listenRetryMax {
		t.Fatalf("retry wait %v, cap is %v", gap, listenRetryMax)
	}
}

// The beat drops old changes from the ring even when nothing new
// arrives, this replica's own included, which no silence forgets.
func TestTickExpiresTheRing(t *testing.T) {
	h := joined(t, newMemStore(), fanout.NewInProcess())
	h.publishFrom(h.fan.node(), 1, []change{{entity: "e", id: "1"}})
	h.ring.mu.Lock()
	n := h.ring.n
	h.ring.mu.Unlock()
	if n != 1 {
		t.Fatalf("ring holds %d changes, want the one sent", n)
	}
	h.now = func() time.Time { return time.Now().Add(RingAge + time.Second) }
	h.tick()
	h.ring.mu.Lock()
	defer h.ring.mu.Unlock()
	if h.ring.n != 0 || len(h.ring.msgs) != 0 {
		t.Fatalf("after RingAge the ring holds %d changes", h.ring.n)
	}
}
