package livehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// resetChecks counts the reset checks mb was asked for.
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

// onLane returns a hub on f that stops with the test.
func onLane(t *testing.T, f fanout.Fanout) *Hub {
	t.Helper()
	h := newTestHub(newMemStore())
	stop, err := h.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return h
}

// A lost message shows as a gap in the sender's numbers, and every stream
// on the receiving replica rechecks and resets: a skipped number, a beat
// past the last message, and a first message that is not the sender's
// first.
func TestGapInTheLaneResetsEveryStream(t *testing.T) {
	for name, msgs := range map[string][]envelope{
		"skipped number": {{Ver: envelopeVersion, Seq: 1}, {Ver: envelopeVersion, Seq: 3}},
		"beat past last": {{Ver: envelopeVersion, Seq: 1}, {Seq: 2, Beat: true}},
		"late joiner":    {{Ver: envelopeVersion, Seq: 7}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := projectHub(t, nil)
			_, a, _ := admit(t, h, asUser("u1"), "project/1")
			_, b, _ := admit(t, h, inTenant(asUser("u2"), "t2"))
			for _, m := range msgs {
				h.receive("other", m)
			}
			if a.resetChecks() != 1 || b.resetChecks() != 1 {
				t.Fatalf("reset checks %d and %d, want 1 on every stream", a.resetChecks(), b.resetChecks())
			}
		})
	}
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	for _, m := range []envelope{{Ver: envelopeVersion, Seq: 1}, {Ver: envelopeVersion, Seq: 2}, {Seq: 2, Beat: true}, {Ver: 1, Seq: 3}, {Ver: envelopeVersion, Seq: 4}} {
		h.receive("other", m)
	}
	if mb.resetChecks() != 0 {
		t.Fatal("an unbroken sequence reset the stream")
	}
}

// A message of another envelope version counts for the sequence and is
// otherwise ignored.
func TestOtherEnvelopeVersionIsIgnored(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.receive("other", envelope{Ver: envelopeVersion + 1, Seq: 1, Commit: "x", By: []*group{{C: []wireChange{{E: "issues", I: "1"}}}}})
	if len(mb.takeBumps()) != 0 || mb.resetChecks() != 0 {
		t.Fatal("a message of another version was applied")
	}
}

// A commit on one replica reaches a stream on another with its commit id
// and record tags.
func TestFanoutCarriesCommitsToOtherReplicas(t *testing.T) {
	f := fanout.NewInProcess()
	a, b := onLane(t, f), onLane(t, f)
	for _, h := range []*Hub{a, b} {
		c := testChannel(h, "project/{id}", nil)
		h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	}
	b.Attach(island.NewManager())
	_, mb, _ := admit(t, b, asUser("u1"), "project/1")
	a.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1"})
	waitFor(t, "the commit reaching the other replica", func() bool {
		mb.mu.Lock()
		defer mb.mu.Unlock()
		return len(mb.bumps) == 1
	})
	got := mb.takeBumps()[0]
	if got.Addr != "project/1" || got.Commit == "" || !slices.Equal(got.Tags, []string{b.tag("", "issues", "9")}) {
		t.Fatalf("remote bump %+v", got)
	}
	if mb.resetChecks() != 0 {
		t.Fatal("an unbroken lane reset the stream")
	}
}

// The sender numbers a message when it queues it, so a message its
// publish queue drops is a gap the receiver sees.
func TestDroppedPublishIsAGapAtTheReceiver(t *testing.T) {
	f := fanout.NewInProcess()
	a, b := onLane(t, f), onLane(t, f)
	for _, h := range []*Hub{a, b} {
		testChannel(h, "project/{id}", nil)
	}
	b.Attach(island.NewManager())
	_, mb, _ := admit(t, b, asUser("u1"), "project/1")
	a.fan.mu.Lock()
	send := a.fan.send
	dropped := false
	a.fan.send = func(raw []byte, done func(error)) {
		if !dropped {
			dropped = true
			return
		}
		send(raw, done)
	}
	a.fan.mu.Unlock()
	a.Changed(context.Background(), "issues", "1", nil) // lost
	a.Changed(context.Background(), "issues", "2", nil)
	waitFor(t, "the receiver noticing the lost message", func() bool { return mb.resetChecks() == 1 })
}

// A replica silent for silentAfter counts as gone: it may have dropped a
// commit it never sent, so every stream here resets.
func TestSilentReplicaResetsTheStreams(t *testing.T) {
	h, _ := projectHub(t, nil)
	var ahead atomic.Int64
	start := time.Now()
	h.now = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.receive("other", envelope{Seq: 0, Beat: true})
	ahead.Store(int64(silentAfter - time.Second))
	h.tick()
	if mb.resetChecks() != 0 {
		t.Fatal("a replica quiet for less than silentAfter reset the stream")
	}
	ahead.Store(int64(silentAfter + time.Second))
	h.tick()
	h.tick()
	if n := mb.resetChecks(); n != 1 {
		t.Fatalf("a silent replica reset the stream %d times, want once", n)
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
// to listenRetryMax, and once it hears the others again resets every
// stream it holds: they missed whatever was sent meanwhile.
func TestFailedSubscriptionIsRetriedAndResets(t *testing.T) {
	f := &flakyFanout{Fanout: fanout.NewInProcess(), fails: 2}
	h := onLane(t, f)
	testChannel(h, "project/{id}", nil)
	now := time.Now()
	h.now = func() time.Time { return now }
	h.Attach(island.NewManager()) // try 1 fails, the next is due in beatEvery
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")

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
	if mb.resetChecks() != 0 {
		t.Fatal("reset before hearing the others")
	}
	h.now = func() time.Time { return now.Add(3 * beatEvery) }
	h.tick() // try 3 succeeds
	if n := f.attempts(); n != 3 || mb.resetChecks() != 1 {
		t.Fatalf("after recovering: %d tries, %d resets; want 3 and 1", n, mb.resetChecks())
	}
	h.now = func() time.Time { return now.Add(time.Hour) }
	h.tick()
	if n := f.attempts(); n != 3 {
		t.Fatal("a replica already listening subscribed again")
	}

	g := &flakyFanout{Fanout: fanout.NewInProcess(), fails: 1}
	h2 := onLane(t, g)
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

// While one subscription try runs, another answers errNotListening
// without trying.
func TestOneSubscriptionTryAtATime(t *testing.T) {
	var l fanoutLane
	l.f = fanout.NewInProcess()
	if f, _, err := l.startTry(time.Now()); f == nil || err != nil {
		t.Fatalf("the first try did not start: %v", err)
	}
	if f, _, err := l.startTry(time.Now()); f != nil || !errors.Is(err, errNotListening) {
		t.Fatalf("a second try started while one ran: %v", err)
	}
}

// Stopping the lane says this replica's last number, so a replica that
// missed its last commit sees the gap.
func TestStopSendsTheLastBeat(t *testing.T) {
	f := fanout.NewInProcess()
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", nil)
	var mu sync.Mutex
	var got []envelope
	cancel, err := f.Subscribe(fanoutTopic, func(raw []byte) {
		_, body, _ := fanout.Unwrap(raw)
		var env envelope
		if json.Unmarshal(body, &env) == nil {
			mu.Lock()
			got = append(got, env)
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	stop, err := h.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	h.Changed(context.Background(), "issues", "1", nil)
	stop()
	waitFor(t, "the last beat", func() bool {
		mu.Lock()
		defer mu.Unlock()
		n := len(got)
		return n > 0 && got[n-1].Beat && got[n-1].Seq == 1
	})
}

// The origins a replica tracks are bounded; one forgotten while it still
// sends comes back as a late joiner, so the streams reset.
func TestOriginsAreBounded(t *testing.T) {
	var l fanoutLane
	now := time.Now()
	for i := range maxOrigins + 10 {
		l.gap(fmt.Sprint("o", i), 1, false, now)
	}
	if len(l.seen) != maxOrigins || len(l.heard) != maxOrigins || len(l.order) != maxOrigins {
		t.Fatalf("tracking %d origins, bound %d", len(l.seen), maxOrigins)
	}
	if missed, _ := l.gap("o0", 5, false, now); !missed {
		t.Fatal("a forgotten origin came back without a gap")
	}
}
