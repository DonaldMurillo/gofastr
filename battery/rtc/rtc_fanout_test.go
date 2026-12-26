package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

func TestRemoteJoinVisibleAcrossReplicas(t *testing.T) {
	base1, base2, s1, s2 := twoReplicas(t, func() Config { return Config{} })
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	b, _ := join(t, base2, "room1", "pB")
	defer b.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s1, "room1", "pB") }, "S1 sees pB")
	mustIf(t, len(s2.Peers("room1")) != 2, "S2 merged roster = %+v", s2.Peers("room1"))
}

func TestRemoteSignalCrossesFanout(t *testing.T) {
	base1, base2, _, _ := twoReplicas(t, func() Config { return Config{} })
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	b, _ := join(t, base2, "room1", "pB")
	defer b.close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b.sendSignal("pA", "offer", map[string]any{"sdp": "v=0\r\nREMOTE-SIGNAL-MARKER"})
		env, err := a.recvEnv(200 * time.Millisecond)
		if err != nil || env.Type != "signal" {
			continue
		}
		var sig signalPayload
		if json.Unmarshal(env.Payload, &sig) == nil && sig.From == "pB" && sig.To == "pA" && strings.Contains(string(sig.Data), "REMOTE-SIGNAL-MARKER") {
			return
		}
	}
	t.Fatal("remote signal never delivered to its target")
}

func TestRemotePeerExpiresAfterTTL(t *testing.T) {
	base1, base2, s1, s2 := twoReplicas(t, func() Config { return Config{} })
	b, _ := join(t, base2, "room1", "pB")
	defer b.close()
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	b.expectEnv(t, "join")
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	s1.haltHeartbeat()
	waitFor(t, 3*time.Second, func() bool { return !hasPeer(s2, "room1", "pA") }, "S2 expires pA")
	b.expectLeave(t, "pA")
}

func TestRemoteReplacesLocalPeer(t *testing.T) {
	base1, base2, _, _ := twoReplicas(t, func() Config { return Config{} })
	old, _ := join(t, base1, "room1", "p1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := join(t, base2, "room1", "p1")
	defer nu.close()

	le := w.expectLeave(t, "p1")
	je, _ := w.expectJoin(t, "p1")
	mustIf(t, je.Sequence <= le.Sequence, "join (%d) must follow leave (%d)", je.Sequence, le.Sequence)
	mustIf(t, !waitSocketClosed(old, 3*time.Second), "locally replaced socket never closed")
	w.expectSilence(t, 500*time.Millisecond)
}

func TestRoomCapCountsRemote(t *testing.T) {
	base1, base2, _, s2 := twoReplicas(t, func() Config { return Config{MaxPeers: 2} })
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	b, _ := join(t, base1, "room1", "pB")
	defer b.close()
	waitFor(t, 3*time.Second, func() bool { return len(s2.Peers("room1")) == 2 }, "S2 sees both")
	expectHTTPStatus(t, base2+"/ws/room1?peer=pC", http.StatusConflict)
}

func TestClosePublishesEmptyRosters(t *testing.T) {
	base1, _, s1, s2 := twoReplicasTTL(t, func() Config { return Config{} }, time.Minute)
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	s1.Close()
	waitFor(t, 3*time.Second, func() bool { return !hasPeer(s2, "room1", "pA") }, "S2 drops pA after Close")
}

func TestRemoteStatusAndLeaveMirrored(t *testing.T) {
	base1, base2, _, s2 := twoReplicas(t, func() Config { return Config{} })
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	b, _ := join(t, base2, "room1", "pB")
	defer b.close()

	a.sendStatus(map[string]any{"muted": true})
	sp := b.expectStatus(t, "pA")
	mustIf(t, !strings.Contains(string(sp.Status), "muted"), "status body = %s", sp.Status)
	a.close()
	b.expectLeave(t, "pA")
}

func TestSetFanoutErrors(t *testing.T) {
	s := newTestSignaler(t, Config{})
	_, err := s.SetFanout(nil)
	mustIf(t, err == nil, "nil fanout should be refused")
	f := fanout.NewInProcess()
	_, err = s.SetFanout(f)
	mustNoErr(t, err)
	_, err = s.SetFanout(f)
	mustIf(t, err == nil, "double attach should be refused")
	s.Close()
	_, err = s.SetFanout(f)
	mustIf(t, err == nil, "attach after Close should be refused")
}

func TestNoFanoutSingleReplica(t *testing.T) {
	s := newTestSignaler(t, Config{MaxPeers: 2})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")
	a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0"})
	b.expectEnv(t, "signal")
	mustIf(t, s.fanout != nil, "no fanout should be attached")
}

func TestDetachTellsBothSidesTheOthersLeft(t *testing.T) {
	bus := fanout.NewInProcess()
	s1, s2 := newTestSignaler(t, Config{}), newTestSignaler(t, Config{})
	stop, err := s1.SetFanout(bus)
	mustNoErr(t, err)
	_, err = s2.SetFanout(bus)
	mustNoErr(t, err)
	a, _ := join(t, startSignaler(t, s1), "room1", "pA")
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	b, _ := join(t, startSignaler(t, s2), "room1", "pB")
	defer b.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s1, "room1", "pB") }, "S1 sees pB")

	stop()
	mustLogIf(t, nextLeave(t, a) != "pB", "detached replica client did not see pB leave")
	mustLogIf(t, nextLeave(t, b) != "pA", "other replica client did not see pA leave")
}

type holdFirst struct {
	fanout.Fanout
	entered, release, landed chan struct{}
	once                     sync.Once
	mu                       sync.Mutex
	order                    []string
}

func (h *holdFirst) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == rtcFanoutTopic {
		h.recordAndHold(payload)
	}
	return h.Fanout.Publish(ctx, topic, payload)
}

func (h *holdFirst) recordAndHold(payload []byte) {
	_, body, err := fanout.Unwrap(payload)
	var msg fanoutMsg
	if err != nil || json.Unmarshal(body, &msg) != nil {
		return
	}
	if msg.Kind != evRoster || len(msg.Members) > 0 {
		held := false
		h.once.Do(func() { held = true })
		if held {
			close(h.entered)
			<-h.release
			defer close(h.landed)
		}
	}
	h.mu.Lock()
	h.order = append(h.order, fmt.Sprintf("%s/%d", msg.Kind, len(msg.Members)))
	h.mu.Unlock()
}

func waitSignalChan(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func TestDetachEmptyRosterLandsLast(t *testing.T) {
	h := &holdFirst{Fanout: fanout.NewInProcess(), entered: make(chan struct{}), release: make(chan struct{}), landed: make(chan struct{})}
	s := newTestSignaler(t, Config{})
	s.heartbeatEvery = time.Hour
	stop, err := s.SetFanout(h)
	mustNoErr(t, err)
	c, _ := join(t, startSignaler(t, s), "room1", "p1")
	defer c.close()
	waitSignalChan(t, h.entered, 2*time.Second, "join never reached Publish")

	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(100 * time.Millisecond):
	}
	close(h.release)
	waitSignalChan(t, stopped, 5*time.Second, "detach did not return")
	waitSignalChan(t, h.landed, 2*time.Second, "held join never reached bus")
	h.mu.Lock()
	order := append([]string(nil), h.order...)
	h.mu.Unlock()
	mustIf(t, len(order) == 0 || order[len(order)-1] != evRoster+"/0", "lane messages = %v, want empty roster last", order)
}

type signalTrap struct {
	fanout.Fanout
	fail  bool
	stall chan struct{}
}

func (s *signalTrap) Publish(ctx context.Context, topic string, payload []byte) error {
	if _, body, err := fanout.Unwrap(payload); err == nil && bytes.Contains(body, []byte(`"k":"signal"`)) {
		if s.fail {
			return errors.New("backend down")
		}
		select {
		case <-s.stall:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Fanout.Publish(ctx, topic, payload)
}

func lostSignalReplicas(t *testing.T, trap *signalTrap) (a, b *wsClient) {
	t.Helper()
	s1 := newTestSignaler(t, Config{MaxFramesPerSecond: 1000})
	s2 := newTestSignaler(t, Config{MaxFramesPerSecond: 1000})
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = 60*time.Millisecond, 2*time.Second
		_, err := s.SetFanout(trap)
		mustNoErr(t, err)
	}
	a, _ = join(t, startSignaler(t, s1), "room1", "pA")
	t.Cleanup(a.close)
	b, _ = join(t, startSignaler(t, s2), "room1", "pB")
	t.Cleanup(b.close)
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	return a, b
}

func TestFailedRemoteSignalClosesSender(t *testing.T) {
	_, b := lostSignalReplicas(t, &signalTrap{Fanout: fanout.NewInProcess(), fail: true})
	b.sendSignal("pA", "offer", map[string]any{"sdp": "v=0"})
	mustIf(t, !waitSocketClosed(b, 3*time.Second), "sender stayed open after signal publish failed")
}

func TestDroppedRemoteSignalClosesSender(t *testing.T) {
	trap := &signalTrap{Fanout: fanout.NewInProcess(), stall: make(chan struct{})}
	_, b := lostSignalReplicas(t, trap)
	t.Cleanup(func() { close(trap.stall) })
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for range 300 {
			if b.trySend(map[string]any{"kind": "signal", "to": "pA", "type": "ice", "data": map[string]any{"candidate": "c"}}) != nil {
				return
			}
		}
	}()
	closed := waitSocketClosed(b, 3*time.Second)
	<-sent
	mustIf(t, !closed, "sender stayed open after queue dropped signal")
}

type recvDropTrap struct {
	fanout.Fanout
	drop bool
}

func (r *recvDropTrap) Subscribe(topic string, fn func([]byte)) (func(), error) {
	var dropped atomic.Bool
	return r.Fanout.Subscribe(topic, func(p []byte) {
		if _, body, err := fanout.Unwrap(p); err == nil && r.drop &&
			bytes.Contains(body, []byte(`"k":"signal"`)) && dropped.CompareAndSwap(false, true) {
			return
		}
		fn(p)
	})
}

func passThrough(f fanout.Fanout) *signalTrap {
	open := make(chan struct{})
	close(open)
	return &signalTrap{Fanout: f, stall: open}
}

func sendTwoSignals(b *wsClient) {
	b.sendSignal("pA", "offer", map[string]any{"sdp": "v=0"})
	b.sendSignal("pA", "ice", map[string]any{"candidate": "c"})
}

func TestRecvDroppedSignalClosesTarget(t *testing.T) {
	a, b := lostSignalReplicas(t, passThrough(&recvDropTrap{Fanout: fanout.NewInProcess(), drop: true}))
	sendTwoSignals(b)
	mustIf(t, !waitSocketClosed(a, 3*time.Second), "target stayed open after lane dropped signal")
}

func TestInOrderSignalsKeepTargetOpen(t *testing.T) {
	a, b := lostSignalReplicas(t, passThrough(&recvDropTrap{Fanout: fanout.NewInProcess()}))
	sendTwoSignals(b)
	got, deadline := 0, time.Now().Add(3*time.Second)
	for got < 2 && time.Now().Before(deadline) {
		env, err := a.recvEnv(time.Until(deadline))
		mustNoErr(t, err)
		if env.Type == "signal" {
			got++
		}
	}
	mustIf(t, got != 2, "target got %d signals, want 2", got)
	a.expectSilence(t, 300*time.Millisecond)
}

func TestSignalSeqRestartsNotGaps(t *testing.T) {
	var from, to, fresh roomPeer
	mustIf(t, from.nextSignalSeqLocked("pA", 100) != 1, "first seq != 1")
	from.nextSignalSeqLocked("pA", 100)
	mustIf(t, from.nextSignalSeqLocked("pA", 200) != 1, "seq after target seat change != 1")
	for _, step := range []struct {
		seq uint64
		gap bool
	}{{1, false}, {2, false}, {7, true}, {1, false}, {2, false}, {0, false}} {
		mustIf(t, to.signalGapLocked("pB", step.seq) != step.gap, "seq %d gap mismatch", step.seq)
	}
	mustIf(t, !fresh.signalGapLocked("pB", 2), "first signal numbered 2 hid loss of 1")
}

type heldFanout struct {
	fanout.Fanout
	mu      sync.Mutex
	holding bool
	queue   []func()
}

func (h *heldFanout) Subscribe(topic string, fn func([]byte)) (func(), error) {
	return h.Fanout.Subscribe(topic, func(payload []byte) {
		h.mu.Lock()
		if h.holding {
			h.queue = append(h.queue, func() { fn(payload) })
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		fn(payload)
	})
}

func (h *heldFanout) hold() {
	h.mu.Lock()
	h.holding = true
	h.mu.Unlock()
}

func (h *heldFanout) release() {
	for {
		h.mu.Lock()
		if len(h.queue) == 0 {
			h.holding = false
			h.mu.Unlock()
			return
		}
		deliver := h.queue[0]
		h.queue = h.queue[1:]
		h.mu.Unlock()
		deliver()
	}
}

func TestHeldFanoutReleaseKeepsOrder(t *testing.T) {
	bus := fanout.NewInProcess()
	h := &heldFanout{Fanout: bus}
	var mu sync.Mutex
	var got []string
	inFirst, arrived := make(chan struct{}), make(chan struct{})
	cancel, err := h.Subscribe("t", func(p []byte) {
		if string(p) == "1" {
			close(inFirst)
			<-arrived
		}
		mu.Lock()
		got = append(got, string(p))
		mu.Unlock()
	})
	mustNoErr(t, err)
	defer cancel()
	publish := func(p string) { mustNoErr(t, bus.Publish(context.Background(), "t", []byte(p))) }
	h.hold()
	publish("1")
	publish("2")
	waitFor(t, 3*time.Second, func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.queue) == 2 }, "both held")
	go h.release()
	<-inFirst
	publish("3")
	waitFor(t, 3*time.Second, func() bool {
		h.mu.Lock()
		q := len(h.queue)
		h.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		return q == 2 || len(got) > 0
	}, "third message queued")
	close(arrived)
	waitFor(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 3 }, "all three delivered")
	mustIf(t, got[0] != "1" || got[1] != "2" || got[2] != "3", "delivery order %v, want [1 2 3]", got)
}

func TestLateJoinMirrorDoesNotKickTheMovedPeer(t *testing.T) {
	bus := fanout.NewInProcess()
	lane2 := &heldFanout{Fanout: bus}
	s1, s2 := newTestSignaler(t, Config{}), newTestSignaler(t, Config{})
	s1.heartbeatEvery, s1.remoteTTL = 60*time.Millisecond, 10*time.Second
	s2.heartbeatEvery, s2.remoteTTL = 60*time.Millisecond, 10*time.Second
	_, err := s1.SetFanout(bus)
	mustNoErr(t, err)
	_, err = s2.SetFanout(lane2)
	mustNoErr(t, err)
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)

	lane2.hold()
	old, _ := join(t, base1, "room1", "p1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := join(t, base2, "room1", "p1")
	defer nu.close()

	w.expectLeave(t, "p1")
	w.expectJoin(t, "p1")
	mustIf(t, !waitSocketClosed(old, 3*time.Second), "locally replaced socket never closed")

	lane2.release()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pW") }, "R2 sees pW")
	w.expectSilence(t, 500*time.Millisecond)
	nu.expectJoin(t, "pW")
	nu.expectSilence(t, 300*time.Millisecond)
	mustIf(t, !hasPeer(s2, "room1", "p1"), "R2 dropped its own live p1")
}

func TestJoinMirrorPublishedLateIsStillStale(t *testing.T) {
	bus := fanout.NewInProcess()
	lane1, lane2 := &heldFanout{Fanout: bus}, &heldFanout{Fanout: bus}
	s1, s2 := newTestSignaler(t, Config{}), newTestSignaler(t, Config{})
	s1.heartbeatEvery, s1.remoteTTL = time.Hour, time.Hour
	s2.heartbeatEvery, s2.remoteTTL = time.Hour, time.Hour
	s1.testAtAnnounce, s1.testAnnounceGate = make(chan string), make(chan struct{})
	oldAtGate, publishOld := make(chan struct{}), make(chan struct{})
	go func() {
		for id := range s1.testAtAnnounce {
			if id == "p1" {
				close(oldAtGate)
				<-publishOld
			}
			s1.testAnnounceGate <- struct{}{}
		}
	}()
	_, err := s1.SetFanout(lane1)
	mustNoErr(t, err)
	_, err = s2.SetFanout(lane2)
	mustNoErr(t, err)
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)

	lane2.hold()
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	old, _ := join(t, base1, "room1", "p1")
	defer old.close()
	<-oldAtGate
	lane1.hold()
	nu, _ := join(t, base2, "room1", "p1")
	defer nu.close()

	close(publishOld)
	w.expectJoin(t, "p1")
	lane1.release()
	w.expectEnv(t, "leave")
	w.expectEnv(t, "join")

	lane2.release()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pW") }, "R2 sees pW")
	w.expectSilence(t, 500*time.Millisecond)
	mustIf(t, !hasPeer(s2, "room1", "p1"), "R2 dropped live p1 on stale mirror")
}

func TestStaleJoinMirrorIsDropped(t *testing.T) {
	s1, base1, bus := newBusSignaler(t, Config{}, 60*time.Millisecond, 10*time.Second)
	p1, _ := join(t, base1, "room1", "p1")
	defer p1.close()
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	p1.expectEnv(t, "join")

	fakeReplica(t, bus, "ghost", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &PeerInfo{ID: "p1", Order: 1}})
	w.expectSilence(t, 300*time.Millisecond)
	p1.expectSilence(t, 100*time.Millisecond)
	mustIf(t, !hasPeer(s1, "room1", "p1"), "stale join mirror displaced live local peer")
}

func TestLocalCloseUnderRemoteSeatPublishesNoLeave(t *testing.T) {
	s1, base1, bus := newBusSignaler(t, Config{}, 60*time.Millisecond, 10*time.Second)
	p1, _ := join(t, base1, "room1", "p1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()

	fakeReplica(t, bus, "ghost", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "p1"}}})
	waitFor(t, 3*time.Second, func() bool { return s1.remoteHasPeer("room1", "p1") }, "remote seat recorded")
	w.expectSilence(t, 200*time.Millisecond)

	p1.close()
	w.expectSilence(t, 500*time.Millisecond)
	mustIf(t, !hasPeer(s1, "room1", "p1"), "merged roster lost p1 while remote seat holds it")
}

func TestStalledBeatSweepsReplacedPeer(t *testing.T) {
	base1, base2, _, s2 := twoReplicas(t, func() Config { return Config{} })
	old, _ := join(t, base1, "room1", "p1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := join(t, base2, "room1", "p1")
	defer nu.close()

	w.expectEnv(t, "leave")
	w.expectEnv(t, "join")
	waitSocketClosed(old, 3*time.Second)
	s2.haltHeartbeat()
	w.expectLeave(t, "p1")
}

func TestRosterBeatTrimsOverCap(t *testing.T) {
	_, base, f := newBusSignaler(t, Config{MaxPeers: 2}, time.Hour, time.Hour)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")

	forgedBeat(t, f, "room1", []PeerInfo{{ID: "rLate", Order: math.MaxInt64}})
	for _, c := range []*wsClient{a, b} {
		code, closed := closedWithin(c, 300*time.Millisecond)
		mustIf(t, closed, "later remote seat closed local peer with %d", code)
	}
	forgedBeat(t, f, "room1", []PeerInfo{{ID: "rEarly", Order: 1}})
	code, closed := closedWithin(b, 2*time.Second)
	mustIf(t, !closed || code != 4409, "pB past cap: closed=%v code=%d, want 4409", closed, code)
	code, closed = closedWithin(a, 300*time.Millisecond)
	mustIf(t, closed, "pA within cap closed with %d", code)
}

func statusesFor(t *testing.T, envs []wireEnvelope, id string) []string {
	t.Helper()
	var out []string
	for _, env := range envs {
		if env.Type != "status" {
			continue
		}
		var sp statusPayload
		mustNoErr(t, json.Unmarshal(env.Payload, &sp))
		if sp.ID == id {
			out = append(out, string(sp.Status))
		}
	}
	return out
}

func TestRosterBeatRepairsStatus(t *testing.T) {
	_, base, bus := newBusSignaler(t, Config{}, time.Hour, time.Hour)
	y, _ := join(t, base, "room1", "pY")
	defer y.close()
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "pX", Order: 5, Status: json.RawMessage(`{"muted":false}`)}}})
	collectEnvs(y, 200*time.Millisecond)

	for range 2 {
		fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "pX", Order: 5, Status: json.RawMessage(`{"muted":true}`)}}})
	}
	got := statusesFor(t, collectEnvs(y, 300*time.Millisecond), "pX")
	mustIf(t, len(got) != 1 || got[0] != `{"muted":true}`, "statuses = %v, want [muted:true]", got)
}

func TestStaleReplicaStatusIsDropped(t *testing.T) {
	_, base, bus := newBusSignaler(t, Config{}, time.Hour, time.Hour)
	y, _ := join(t, base, "room1", "pY")
	defer y.close()
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "pX", Order: 1}}})
	moved := PeerInfo{ID: "pX", Order: 2}
	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &moved})
	collectEnvs(y, 200*time.Millisecond)

	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evStatus, Room: "room1", ID: "pX", Status: json.RawMessage(`{"old":true}`)})
	mustIf(t, len(statusesFor(t, collectEnvs(y, 300*time.Millisecond), "pX")) != 0, "pY heard status from stale replica")

	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evStatus, Room: "room1", ID: "pX", Status: json.RawMessage(`{"new":true}`)})
	got := statusesFor(t, collectEnvs(y, 300*time.Millisecond), "pX")
	mustIf(t, len(got) != 1 || got[0] != `{"new":true}`, "statuses = %v, want [new:true]", got)
}
