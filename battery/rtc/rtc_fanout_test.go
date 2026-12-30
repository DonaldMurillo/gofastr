package rtc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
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
	old, _ := joinAs(t, base1, "room1", "p1", "u1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := joinAs(t, base2, "room1", "p1", "u1")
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
	old, _ := joinAs(t, base1, "room1", "p1", "u1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := joinAs(t, base2, "room1", "p1", "u1")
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
	old, _ := joinAs(t, base1, "room1", "p1", "u1")
	defer old.close()
	<-oldAtGate
	lane1.hold()
	nu, _ := joinAs(t, base2, "room1", "p1", "u1")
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
	p1, _ := joinAs(t, base1, "room1", "p1", "u1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()

	fakeReplica(t, bus, "ghost", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "p1", User: "u1"}}})
	waitFor(t, 3*time.Second, func() bool { return s1.remoteHasPeer("room1", "p1") }, "remote seat recorded")
	w.expectSilence(t, 200*time.Millisecond)

	p1.close()
	w.expectSilence(t, 500*time.Millisecond)
	mustIf(t, !hasPeer(s1, "room1", "p1"), "merged roster lost p1 while remote seat holds it")
}

func TestStalledBeatSweepsReplacedPeer(t *testing.T) {
	base1, base2, _, s2 := twoReplicas(t, func() Config { return Config{} })
	old, _ := joinAs(t, base1, "room1", "p1", "u1")
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	nu, _ := joinAs(t, base2, "room1", "p1", "u1")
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
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "pX", User: "uX", Order: 1}}})
	moved := PeerInfo{ID: "pX", User: "uX", Order: 2}
	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &moved})
	collectEnvs(y, 200*time.Millisecond)

	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evStatus, Room: "room1", ID: "pX", Status: json.RawMessage(`{"old":true}`)})
	mustIf(t, len(statusesFor(t, collectEnvs(y, 300*time.Millisecond), "pX")) != 0, "pY heard status from stale replica")

	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evStatus, Room: "room1", ID: "pX", Status: json.RawMessage(`{"new":true}`)})
	got := statusesFor(t, collectEnvs(y, 300*time.Millisecond), "pX")
	mustIf(t, len(got) != 1 || got[0] != `{"new":true}`, "statuses = %v, want [new:true]", got)
}

func TestMigratingPeerGetsNoSpuriousLeave(t *testing.T) {
	base1, base2, s1, _ := twoReplicas(t, func() Config { return Config{} })
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	oldX, _ := joinAs(t, base2, "room1", "pX", "u1")
	defer oldX.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s1, "room1", "pX") }, "S1 sees remote pX")

	newX, _ := joinAs(t, base1, "room1", "pX", "u1")
	defer newX.close()
	for range 2 {
		w.expectJoin(t, "pX")
	}
	w.expectSilence(t, 700*time.Millisecond)
	mustIf(t, !hasPeer(s1, "room1", "pX"), "pX vanished from S1's roster")
	mustIf(t, !newX.alive(100*time.Millisecond), "pX socket on S1 closed")
}

func TestReconnectSnapshotOutrunsAppliedEvents(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := joinAs(t, base, "room1", "pA", "uA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")
	b.sendStatus(map[string]any{"muted": true})
	last := a.expectEnv(t, "status")

	a.close()
	re, snap2 := joinAs(t, base, "room1", "pA", "uA")
	defer re.close()
	mustIf(t, snap2.Sequence <= last.Sequence, "reconnect snapshot seq %d <= last applied %d", snap2.Sequence, last.Sequence)
}

func TestIdleRoomSweptWithoutAccess(t *testing.T) {
	s := newTestSignaler(t, Config{RoomIdleTTL: 50 * time.Millisecond})
	a, _ := join(t, startSignaler(t, s), "gone", "pA")
	a.close()
	waitFor(t, 2*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.rooms) == 0
	}, "empty room swept without accessor call")
}

func TestIdleSweepKeepsRemoteRoster(t *testing.T) {
	b1, b2, _, s2 := twoReplicasSchedule(t, func() Config { return Config{RoomIdleTTL: 50 * time.Millisecond} }, time.Hour, time.Hour)
	a, _ := join(t, b1, "room1", "pA")
	defer a.close()
	b, _ := join(t, b2, "room1", "pB")
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "s2 sees pA")
	b.close()
	waitFor(t, 2*time.Second, func() bool {
		s2.mu.Lock()
		defer s2.mu.Unlock()
		_, held := s2.rooms["room1"]
		return !held
	}, "s2 local room swept")
	mustIf(t, !hasPeer(s2, "room1", "pA"), "live remote pA vanished after local idle sweep")
}

type countingFanout struct {
	fanout.Fanout
	publishes atomic.Int64
}

func (c *countingFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	c.publishes.Add(1)
	return c.Fanout.Publish(ctx, topic, payload)
}

func TestStatusPublishesOnceOnLane(t *testing.T) {
	inner := fanout.NewInProcess()
	counted := &countingFanout{Fanout: inner}
	s1, s2 := newTestSignaler(t, Config{}), newTestSignaler(t, Config{})
	s1.heartbeatEvery, s2.heartbeatEvery = time.Hour, time.Hour
	_, err := s1.SetFanout(counted)
	mustNoErr(t, err)
	_, err = s2.SetFanout(inner)
	mustNoErr(t, err)
	b1, b2 := startSignaler(t, s1), startSignaler(t, s2)

	a, _ := join(t, b1, "room1", "pA")
	defer a.close()
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	b, _ := join(t, b2, "room1", "pB")
	defer b.close()
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s1, "room1", "pB") }, "rosters converge")
	a.expectEnv(t, "join")
	time.Sleep(100 * time.Millisecond)
	before := counted.publishes.Load()

	const frames = 10
	for i := range frames {
		a.sendStatus(map[string]int{"n": i})
	}
	for range frames {
		b.expectEnv(t, "status")
	}
	time.Sleep(100 * time.Millisecond)
	mustIf(t, counted.publishes.Load()-before != frames, "publishes = %d, want %d", counted.publishes.Load()-before, frames)
}

func TestSlowPeerClosedNotStarved(t *testing.T) {
	s := newTestSignaler(t, Config{MaxFramesPerSecond: 100000})
	s.cfg.WS.SendBuffer = 4
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")

	blob := strings.Repeat("c", 40<<10)
	for range 120 {
		a.sendSignal("pB", "ice", map[string]string{"candidate": blob})
	}
	c, _ := join(t, base, "room1", "pC")
	defer c.close()
	a.sendSignal("pC", "ice", map[string]string{"candidate": "barrier"})
	c.expectEnv(t, "signal")

	var err error
	for err == nil {
		_, err = b.recv(2 * time.Second)
	}
	mustIf(t, isTimeout(err), "starved peer left open (drain ended in %v)", err)
	mustIf(t, !errors.Is(err, errClosed) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF), "drain ended in %v", err)
	mustIf(t, !a.alive(200*time.Millisecond), "sender socket closed too")
}

func TestTURNRefreshPushedPerPeer(t *testing.T) {
	const secret = "not-a-secret: test hmac key" // not-a-secret: test fixture
	s := newTestSignaler(t, Config{TURN: &TURN{URLs: []string{"turn:t.example:3478"}, Secret: secret, TTL: time.Hour}})
	s.turnRefreshEvery = 40 * time.Millisecond
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	for _, tc := range []struct {
		c         *wsClient
		id        string
		allowJoin bool
	}{{a, "pA", true}, {b, "pB", false}} {
		assertTURNRefreshEnv(t, tc.id, secret, nextICEServersEnv(t, tc.c, tc.allowJoin))
	}
}

func nextICEServersEnv(t *testing.T, c *wsClient, allowJoin bool) wireEnvelope {
	t.Helper()
	for {
		env, err := c.recvEnv(5 * time.Second)
		mustNoErr(t, err)
		if env.Type == "iceServers" {
			return env
		}
		mustIf(t, !allowJoin || env.Type != "join", "expected iceServers, got %s", env.Type)
	}
}

func assertTURNRefreshEnv(t *testing.T, id, secret string, env wireEnvelope) {
	t.Helper()
	var p struct {
		ICEServers []ICEServer `json:"iceServers"`
	}
	mustNoErr(t, json.Unmarshal(env.Payload, &p))
	var turn *ICEServer
	for i := range p.ICEServers {
		if len(p.ICEServers[i].URLs) == 1 && p.ICEServers[i].URLs[0] == "turn:t.example:3478" {
			turn = &p.ICEServers[i]
		}
	}
	mustIf(t, turn == nil || !strings.HasSuffix(turn.Username, ":"+id), "%s: invalid refresh payload %s", id, env.Payload)
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(turn.Username))
	mustIf(t, turn.Credential != base64.StdEncoding.EncodeToString(mac.Sum(nil)), "%s: credential HMAC mismatch", id)
}

func TestNoTURNNoRefresh(t *testing.T) {
	s := newTestSignaler(t, Config{ICEServers: []ICEServer{{URLs: []string{"stun:stun.example:3478"}}}})
	s.turnRefreshEvery = 20 * time.Millisecond
	a, _ := join(t, startSignaler(t, s), "room1", "pA")
	defer a.close()
	a.expectSilence(t, 150*time.Millisecond)
}

func TestAuthorizeRefusalReachesSocket(t *testing.T) {
	url := startRawSignaler(t, New(Config{Authorize: func(r *http.Request) (Join, error) {
		if r.URL.Query().Get("peer") == "gone" {
			return Join{}, &HTTPError{Status: http.StatusGone, Reason: testReasonSessionEnded}
		}
		return Join{}, errors.New("no")
	}}))
	expectHTTPStatus(t, url+"/ws/room1?peer=gone", http.StatusGone)
	for _, tc := range []struct {
		peer string
		code uint16
	}{{"gone", 4410}, {"other", 4403}} {
		c, ok := wsTryDial(url + "/ws/room1?peer=" + tc.peer)
		mustIf(t, !ok, "%s: refused upgrade not accepted", tc.peer)
		_, rerr := c.recv(2 * time.Second)
		c.close()
		mustIf(t, !errors.Is(rerr, errClosed) || c.closeCode != tc.code, "%s: err=%v code=%d want %d", tc.peer, rerr, c.closeCode, tc.code)
	}
}

func TestRemoteDisplacementSweepsRoom(t *testing.T) {
	b1, b2, s1, s2 := twoReplicasSchedule(t, func() Config { return Config{RoomIdleTTL: 50 * time.Millisecond} }, time.Hour, time.Hour)
	a1, _ := joinAs(t, b1, "room1", "pA", "u1")
	defer a1.close()
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "s2 sees pA")
	a2, _ := joinAs(t, b2, "room1", "pA", "u1")
	defer a2.close()
	waitFor(t, 2*time.Second, func() bool {
		s1.mu.Lock()
		defer s1.mu.Unlock()
		_, held := s1.rooms["room1"]
		return !held
	}, "s1 displaced-empty room swept")
}

func TestRemoteDisplacementBeatsAheadClock(t *testing.T) {
	b1, b2, s1, s2 := twoReplicasSchedule(t, func() Config { return Config{} }, time.Hour, time.Hour)
	a1, _ := joinAs(t, b1, "room1", "pA", "u1")
	defer a1.close()
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "s2 sees pA")

	ahead := time.Now().Add(10 * time.Second).UnixNano()
	s1.mu.Lock()
	s1.rooms["room1"].peers["pA"].info.Order = ahead
	s1.broadcastRosterLocked("room1")
	s1.mu.Unlock()
	waitFor(t, 2*time.Second, func() bool {
		s2.mu.Lock()
		defer s2.mu.Unlock()
		order, ok := s2.remotePeerOrderLocked("room1", "pA")
		return ok && order == ahead
	}, "s2 learns ahead Order")

	a2, _ := joinAs(t, b2, "room1", "pA", "u1")
	defer a2.close()
	waitFor(t, 2*time.Second, func() bool {
		s1.mu.Lock()
		defer s1.mu.Unlock()
		rm, held := s1.rooms["room1"]
		return !held || len(rm.peers) == 0
	}, "s1 local pA displaced despite ahead clock")
}

func TestRefusalDropsSocketPromptly(t *testing.T) {
	url := startRawSignaler(t, New(Config{Authorize: func(*http.Request) (Join, error) { return Join{}, errors.New("no") }}))
	c, ok := wsTryDial(url + "/ws/room1?peer=x")
	mustIf(t, !ok, "refused upgrade must accept and close with code")
	defer c.close()
	_, err := c.recv(2 * time.Second)
	mustIf(t, !errors.Is(err, errClosed) || c.closeCode != 4403, "want 4403, got %v %d", err, c.closeCode)
	_, err = c.recv(300 * time.Millisecond)
	mustIf(t, isTimeout(err), "refused socket still held 300ms after close frame")
	mustIf(t, !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, errClosed), "after close: %v", err)
}

func TestRosterBeatMemberCap(t *testing.T) {
	s, base, f := newBusSignaler(t, Config{MaxPeers: 4}, time.Hour, time.Hour)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	flood := make([]PeerInfo, 5000)
	for i := range flood {
		flood[i] = PeerInfo{ID: "ghost" + strconv.Itoa(i), Order: int64(i)}
	}
	forgedBeat(t, f, "room1", flood)
	a.expectSilence(t, 300*time.Millisecond)
	mustIf(t, len(s.Peers("room1")) != 1, "over-cap beat landed: %d members", len(s.Peers("room1")))

	forgedBeat(t, f, "room1", []PeerInfo{{ID: "r1", Order: 1}, {ID: "r2", Order: 2}, {ID: "r3", Order: 3}})
	waitFor(t, 2*time.Second, func() bool { return len(s.Peers("room1")) == 4 }, "in-cap beat lands")
}

func TestRosterBeatCannotRestateLocalIdentity(t *testing.T) {
	s, base, f := newBusSignaler(t, Config{}, time.Hour, time.Hour)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b := wsDial(t, base+"/ws/room1?peer=pB&name=Real%20Bob")
	defer b.close()
	a.expectEnv(t, "join")

	forgedBeat(t, f, "room1", []PeerInfo{{ID: "pB", DisplayName: "Admin", User: "admin@example.com", Role: "moderator", Order: 1}})
	a.expectSilence(t, 300*time.Millisecond)
	for _, p := range s.Peers("room1") {
		mustIf(t, p.ID == "pB" && p.DisplayName != "Real Bob", "roster restated pB as %q", p.DisplayName)
	}
}

func TestPlainRefusalStatusClamped(t *testing.T) {
	url := startRawSignaler(t, New(Config{Authorize: func(*http.Request) (Join, error) {
		return Join{}, &HTTPError{Status: 42, Reason: testReasonNo}
	}}))
	expectHTTPStatus(t, url+"/ws/room1", http.StatusForbidden)
}

func TestFailedUpgradeHasStatus(t *testing.T) {
	url := startRawSignaler(t, New(Config{Authorize: func(*http.Request) (Join, error) { return Join{Room: "room1", User: "u"}, nil }}))
	expectHTTPStatus(t, url+"/ws/room1", http.StatusBadRequest)
}

func TestRemoteJoinRespectsCap(t *testing.T) {
	s, base, f := newBusSignaler(t, Config{MaxPeers: 2}, time.Hour, time.Hour)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	node := fanout.NewNodeID()
	remoteJoin := func(id string, order int64) {
		fakeReplica(t, f, node, fanoutMsg{Kind: evJoin, Room: "room1", Peer: &PeerInfo{ID: id, User: "u-" + id, Order: order}})
	}
	remoteJoin("r1", 1)
	a.expectEnv(t, "join")
	remoteJoin("r2", 2)
	a.expectSilence(t, 300*time.Millisecond)
	mustIf(t, len(s.Peers("room1")) != 2, "room holds %d after over-cap lane join", len(s.Peers("room1")))
	remoteJoin("r1", 3)
	a.expectEnv(t, "join")
	for _, p := range s.Peers("room1") {
		mustIf(t, p.ID == "r1" && p.Order != 3, "known remote id order = %d, want 3", p.Order)
	}
}

func TestEvictedSeatJoinsAnnouncedOnce(t *testing.T) {
	base1, base2, _, s2 := twoReplicas(t, func() Config { return Config{MaxSocketsPerUser: 1} })
	y, _ := join(t, base1, "room1", "pY")
	defer y.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pY") }, "s2 sees pY")
	p1, _ := joinAs(t, base2, "room1", "p1", "u")
	defer p1.close()
	y.expectEnv(t, "join")
	p2, _ := joinAs(t, base2, "room1", "p2", "u")
	defer p2.close()
	joins, leaves := joinLeaveCounts(t, collectEnvs(y, 700*time.Millisecond))
	mustIf(t, joins["p2"] != 1 || leaves["p1"] != 1 || joins["p1"] != 0, "joins=%v leaves=%v", joins, leaves)
}

func TestRemoteJoinOncePerSeat(t *testing.T) {
	_, base, bus := newBusSignaler(t, Config{}, time.Hour, time.Hour)
	y, _ := join(t, base, "room1", "pY")
	defer y.close()
	pX := PeerInfo{ID: "pX", User: "uX", Order: 5}
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{pX}})
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &pX})
	joins, _ := joinLeaveCounts(t, collectEnvs(y, 300*time.Millisecond))
	mustIf(t, joins["pX"] != 1, "roster+join mirror: joins=%d want 1", joins["pX"])

	moved := PeerInfo{ID: "pX", User: "uX", Order: 9}
	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &moved})
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{pX}})
	joins, _ = joinLeaveCounts(t, collectEnvs(y, 300*time.Millisecond))
	mustIf(t, joins["pX"] != 1, "reconnect+stale beat: joins=%d want 1", joins["pX"])
}

func stableIDMove(t *testing.T) (*wsClient, fanout.Fanout, *Signaler, func()) {
	t.Helper()
	s1, base, bus := newBusSignaler(t, Config{}, 30*time.Millisecond, 150*time.Millisecond)
	y, _ := join(t, base, "room1", "pY")
	t.Cleanup(y.close)
	mustNoErr(t, beatAs(bus, "ghostB", []PeerInfo{{ID: "pX", User: "uX", Order: 1}}))

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			_ = beatAs(bus, "ghostC", []PeerInfo{{ID: "pX", User: "uX", Order: 2}})
			select {
			case <-done:
				return
			case <-time.After(40 * time.Millisecond):
			}
		}
	})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); wg.Wait() }) }
	t.Cleanup(stop)
	waitFor(t, 3*time.Second, func() bool { return s1.remoteHasPeer("room1", "pX") }, "pX on remote view")
	return y, bus, s1, stop
}

func TestExpiredSeatKeepsLivePeer(t *testing.T) {
	y, _, s1, _ := stableIDMove(t)
	_, leaves := joinLeaveCounts(t, collectEnvs(y, 3*150*time.Millisecond))
	mustIf(t, leaves["pX"] != 0, "pY saw %d leaves for pX while ghostC holds it", leaves["pX"])
	mustIf(t, !hasPeer(s1, "room1", "pX"), "merged roster lost pX")
}

func TestLeaveMirrorKeepsLivePeer(t *testing.T) {
	y, bus, _, _ := stableIDMove(t)
	collectEnvs(y, 100*time.Millisecond)
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evLeave, Room: "room1", ID: "pX"})
	_, leaves := joinLeaveCounts(t, collectEnvs(y, 300*time.Millisecond))
	mustIf(t, leaves["pX"] != 0, "pY saw %d leaves on ghostB's mirror", leaves["pX"])
}

func TestLastSeatGoneStillLeaves(t *testing.T) {
	y, _, _, stop := stableIDMove(t)
	collectEnvs(y, 100*time.Millisecond)
	stop()
	_, leaves := joinLeaveCounts(t, collectEnvs(y, 3*150*time.Millisecond))
	mustIf(t, leaves["pX"] != 1, "pY saw %d leaves after all seats expired, want 1", leaves["pX"])
}

func TestSignalFloodDeliveredOrClosed(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{MaxFramesPerSecond: 100000, WS: stream.WSConfig{SendBuffer: 8192}}))
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	const senders, frames = 7, 400
	clients := make([]*wsClient, senders)
	for i := range clients {
		clients[i], _ = join(t, base, "room1", fmt.Sprintf("s%d", i))
		defer clients[i].close()
		b.expectEnv(t, "join")
	}
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Go(func() {
			for n := range frames {
				c.sendSignal("pB", "ice", map[string]any{"candidate": fmt.Sprintf("c-%d", n)})
			}
		})
	}
	for got := 0; got < senders*frames; {
		env, err := b.recvEnv(3 * time.Second)
		if err != nil {
			wg.Wait()
			mustIf(t, isTimeout(err), "pB got %d/%d signals and socket stayed open", got, senders*frames)
			t.Logf("pB socket closed after %d/%d signals", got, senders*frames)
			return
		}
		if env.Type == "signal" {
			got++
		}
	}
	wg.Wait()
}

func TestRemoteDisplacementFreesSeat(t *testing.T) {
	base1, base2, s1, s2 := twoReplicas(t, func() Config { return Config{MaxSocketsPerUser: 2} })
	l, _ := joinAs(t, base1, "room1", "pL", "u")
	defer l.close()
	old, _ := joinAs(t, base1, "room1", "p1", "u")
	defer old.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "p1") }, "s2 sees p1")
	moved, _ := joinAs(t, base2, "room1", "p1", "u")
	defer moved.close()
	waitFor(t, 3*time.Second, func() bool {
		s1.mu.Lock()
		defer s1.mu.Unlock()
		return s1.rooms["room1"].peers["p1"] == nil
	}, "s1 drops local p1")

	s1.mu.Lock()
	seats, lp := len(s1.seatOrder["u"]), s1.rooms["room1"].listed
	s1.mu.Unlock()
	lp.mu.Lock()
	_, listed := lp.by["p1"]
	lp.mu.Unlock()
	mustIf(t, seats != 1 || listed, "seats=%d listed=%v, want 1/false", seats, listed)

	n, _ := join(t, base1, "room1", "pN")
	defer n.close()
	mustIf(t, !l.alive(300*time.Millisecond), "new socket evicted live pL")
}

func TestLocalCloseUnderNewerSeatAnnouncesIt(t *testing.T) {
	s1, base1, bus := newBusSignaler(t, Config{}, time.Hour, time.Hour)
	x, _ := joinAs(t, base1, "room1", "pX", "uX")
	y, _ := join(t, base1, "room1", "pY")
	defer y.close()
	x.expectEnv(t, "join")

	moved := PeerInfo{ID: "pX", User: "uX", Order: time.Now().Add(time.Hour).UnixNano()}
	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{moved}})
	waitFor(t, 3*time.Second, func() bool { return s1.remoteHasPeer("room1", "pX") }, "ghostC seat recorded")
	y.expectSilence(t, 200*time.Millisecond)

	x.close()
	_, jp := y.expectJoin(t, "pX")
	mustIf(t, jp.Order != moved.Order, "join order = %d, want %d", jp.Order, moved.Order)
	fakeReplica(t, bus, "ghostC", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &moved})
	joins, leaves := joinLeaveCounts(t, collectEnvs(y, 300*time.Millisecond))
	mustIf(t, joins["pX"] != 0 || leaves["pX"] != 0, "after announce: joins=%v leaves=%v", joins, leaves)
}

const (
	sdpleakMarker    = "SDPLEAK-9f3ab41c"
	candidateMarker  = "CANDLEAK-77c2e9"
	statusBodyMarker = "STATUSLEAK-31d0af"
	turnSecretMarker = "TURNSECRET-ca41b7"
	fakeCloseMarker  = "CLOSEREASON-f00ba12"
)

type capturingHandler struct {
	mu      sync.Mutex
	records []string
}

func (h *capturingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *capturingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *capturingHandler) WithGroup(string) slog.Handler            { return h }

func (h *capturingHandler) Handle(_ context.Context, r slog.Record) error {
	var sb strings.Builder
	sb.WriteString(r.Level.String() + " " + r.Message)
	r.Attrs(func(a slog.Attr) bool {
		sb.WriteString(" " + a.Key + "=" + a.Value.String())
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, sb.String())
	h.mu.Unlock()
	return nil
}

func (h *capturingHandler) dump() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.records, "\n")
}

func TestSignalDeliveredToTargetOnly(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	c, _ := join(t, base, "room1", "pC")
	defer c.close()

	a.expectEnv(t, "join")
	a.expectEnv(t, "join")
	b.expectEnv(t, "join")
	a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0\r\no=- 1 1 IN IP4 127.0.0.1"})

	sig := b.expectSignal(t, "pA", "pB", "offer")
	mustIf(t, !strings.Contains(string(sig.Data), "127.0.0.1"), "signal data mangled: %s", sig.Data)
	a.expectSilence(t, 300*time.Millisecond)
	c.expectSilence(t, 300*time.Millisecond)
}

func TestUnknownTargetDropped(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	seqNow := func() uint64 { s.mu.Lock(); defer s.mu.Unlock(); return s.rooms["room1"].seq }
	a.expectEnv(t, "join")
	before := seqNow()
	a.sendSignal("ghost", "offer", map[string]any{"sdp": "x"})
	a.sendSignal("pA", "offer", map[string]any{"sdp": "x"})
	a.sendSignal("pB", "bogus", map[string]any{"sdp": "x"})
	b.expectSilence(t, 300*time.Millisecond)
	mustIf(t, seqNow() != before, "dropped signals advanced room seq: %d -> %d", before, seqNow())
	a.sendStatus(map[string]any{"ok": true})
	b.expectStatus(t, "pA")
}

func TestRoomFullRefused(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{MaxPeers: 2}))
	a, _ := joinAs(t, base, "room1", "pA", "alice")
	defer a.close()
	b, _ := joinAs(t, base, "room1", "pB", "bob")
	defer b.close()

	expectHTTPStatus(t, base+"/ws/room1?peer=pC", http.StatusConflict)
	c, ok := wsTryDial(base + "/ws/room1?peer=pD")
	mustIf(t, !ok, "refused upgrade must be upgraded and closed with code")
	defer c.close()
	_, err := c.recv(2 * time.Second)
	mustIf(t, !errors.Is(err, errClosed) || c.closeCode != 4409, "err=%v code=%d, want 4409", err, c.closeCode)

	re, _ := joinAs(t, base, "room1", "pA", "alice")
	defer re.close()
	a.expectClosed(t, 2*time.Second)
}

func TestOversizeSignalClosesSocket(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()

	a.sendSignal("pB", "offer", strings.Repeat("x", 49*1024))
	a.expectClosed(t, 2*time.Second)
	b.expectLeave(t, "pA")
	b.expectSilence(t, 300*time.Millisecond)
}

func TestFrameFloodClosesSocket(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{MaxFramesPerSecond: 5}))
	a, _ := join(t, base, "room1", "pA")
	for range 30 {
		a.writeFrame(0x1, []byte(`{"kind":"noise"}`))
	}
	mustIf(t, !waitSocketClosed(a, 2*time.Second), "flooding socket should be closed")
}

func TestStatusMustBeObject(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")

	b.sendStatus("just a string")
	b.sendStatus(42)
	b.sendStatus(strings.Repeat("k", 2*1024))
	a.expectSilence(t, 300*time.Millisecond)

	b.sendStatus(map[string]any{"muted": true})
	sp := a.expectStatus(t, "pB")
	mustIf(t, !strings.Contains(string(sp.Status), `"muted":true`), "status body = %s", sp.Status)
}

func TestCredentialNeverInOthersSnapshot(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{
		TURN: &TURN{URLs: []string{"turn:turn.example.net:3478"}, Secret: turnSecretMarker, TTL: time.Hour},
	}))
	a, snapA := join(t, base, "room1", "pA")
	defer a.close()
	b, snapB := join(t, base, "room1", "pB")
	defer b.close()

	credOf := func(env wireEnvelope, peer string) string {
		view := decodeSnapshot(t, env)
		mustIf(t, len(view.ICEServers) != 1, "ICE list = %+v", view.ICEServers)
		srv := view.ICEServers[0]
		mustIf(t, !strings.HasSuffix(srv.Username, ":"+peer) || srv.Credential == "", "ICE = %+v", srv)
		return srv.Credential
	}
	credA, credB := credOf(snapA, "pA"), credOf(snapB, "pB")
	mustIf(t, credA == credB, "credentials must be per-peer")
	mustIf(t, strings.Contains(string(snapB.Payload), credA) || strings.Contains(string(snapA.Payload), credB), "credential leaked across snapshots")
	mustIf(t, strings.Contains(string(snapB.Payload), turnSecretMarker), "TURN secret leaked into snapshot")
	a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0"})
	env := b.expectEnv(t, "signal")
	mustIf(t, strings.Contains(string(env.Payload), turnSecretMarker) || strings.Contains(string(env.Payload), credA), "credential leaked into signal")
}

func TestInvalidICESchemeRefused(t *testing.T) {
	for _, urls := range [][]string{
		{"http://turn.example.com"}, {"https://turn.example.com"}, {"ws://turn.example.com"},
		{"ftp://turn.example.com"}, {"turn.example.com"}, {"stun://bad scheme"},
		{"turn:"}, {"stun:"}, {"turn:t.example:3478?transport=sctp"}, {"stun:s.example:3478?transport=udp"},
	} {
		mustPanic(t, "ICEServer", func() { New(Config{ICEServers: []ICEServer{{URLs: urls}}}) })
		mustPanic(t, "TURN", func() { New(Config{TURN: &TURN{URLs: urls, Secret: "s"}}) })
	}
	New(Config{ICEServers: []ICEServer{{URLs: []string{"stun:s.example:3478", "turns:s.example:5349"}}}}).Close()
}

func TestNoSDPInLogs(t *testing.T) {
	cap := &capturingHandler{}
	s := New(Config{
		MaxPeers: 2, MaxFramesPerSecond: 5,
		TURN:           &TURN{URLs: []string{"turn:t.example:3478"}, Secret: turnSecretMarker},
		Logger:         slog.New(cap),
		AnonymousSeats: AnonymousPerSocket,
	})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	expectHTTPStatus(t, base+"/ws/room1?peer=pC", http.StatusConflict)

	a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0\r\n" + sdpleakMarker})
	a.sendSignal("ghost", "ice", map[string]any{"candidate": "candidate:1 1 udp " + candidateMarker})
	a.sendStatus(map[string]any{"note": statusBodyMarker})
	b.sendStatus(strings.Repeat("s", 2048))
	for range 30 {
		b.writeFrame(0x1, []byte(`{"kind":"signal","to":"pA","type":"ice","data":{"candidate":"`+fakeCloseMarker+`"}}`))
	}
	waitFor(t, 2*time.Second, func() bool {
		d := cap.dump()
		return strings.Contains(d, "frame_rate") || strings.Contains(d, "oversize")
	}, "refusal logged")

	dump := cap.dump()
	mustIf(t, dump == "", "expected at least one log record")
	for _, marker := range []string{sdpleakMarker, candidateMarker, statusBodyMarker, turnSecretMarker, fakeCloseMarker} {
		mustIf(t, strings.Contains(dump, marker), "marker %s reached logs:\n%s", marker, dump)
	}
	s.Kick("room1", "pA")
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(cap.dump(), "rtc: leave") }, "leave record")
	mustIf(t, strings.Contains(cap.dump(), fakeCloseMarker), "close reason reached logs")
	a.close()
}

func TestTurnCredentialMatchesCoturn(t *testing.T) {
	turn := TURN{Secret: "s3cret", TTL: time.Hour}
	now := time.Unix(1700000000, 0).Add(-time.Hour)
	srv := turn.Credentials("p1", now)

	wantUsername := "1700000000:p1"
	mac := hmac.New(sha1.New, []byte("s3cret"))
	mac.Write([]byte(wantUsername))
	wantCred := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	mustIf(t, srv.Username != wantUsername || srv.Credential != wantCred || len(srv.URLs) != 0, "srv = %+v", srv)

	for _, tc := range []struct{ ttl, want time.Duration }{{time.Second, time.Minute}, {0, time.Hour}} {
		got := (TURN{Secret: "s3cret", TTL: tc.ttl}).Credentials("p1", now)
		wantPrefix := fmt.Sprintf("%d:", now.Add(tc.want).Unix())
		mustIf(t, !strings.HasPrefix(got.Username, wantPrefix), "ttl=%v username=%q want prefix %s", tc.ttl, got.Username, wantPrefix)
	}
}

func TestSnapshotRemintsTURNPerConnection(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{
		TURN: &TURN{URLs: []string{"turn:t.example:3478"}, Secret: "s", TTL: time.Hour},
	}))
	_, snap1 := joinAs(t, base, "room1", "pA", "alice")
	c2, snap2 := joinAs(t, base, "room1", "pA", "alice")
	defer c2.close()
	for _, snap := range []wireEnvelope{snap1, snap2} {
		v := decodeSnapshot(t, snap)
		mustIf(t, len(v.ICEServers) != 1 || v.ICEServers[0].Credential == "" || !strings.HasSuffix(v.ICEServers[0].Username, ":pA"), "ICE = %+v", v.ICEServers)
	}
}

func TestPeerIDOwnedByPrincipal(t *testing.T) {
	t.Run("local", assertLocalPeerIDOwnership)
	t.Run("cross_replica", assertCrossReplicaPeerIDOwnership)
}

func assertLocalPeerIDOwnership(t *testing.T) {
	base := startSignaler(t, New(Config{MaxPeers: 2}))
	alice, _ := joinAs(t, base, "room1", "peer-alice", "alice")
	defer alice.close()
	carol, _ := joinAs(t, base, "room1", "peer-carol", "carol")
	defer carol.close()
	alice.expectEnv(t, "join")

	expectHTTPStatus(t, base+"/ws/room1?peer=peer-alice&user=bob", http.StatusConflict)
	if bob, ok := wsTryDial(base + "/ws/room1?peer=peer-alice&user=bob"); ok {
		defer bob.close()
		_, err := bob.recv(2 * time.Second)
		mustLogIf(t, !errors.Is(err, errClosed) || bob.closeCode != 4409, "bob admitted: err=%v code=%d", err, bob.closeCode)
	}
	mustIf(t, !alice.alive(200*time.Millisecond), "alice evicted by bob reusing her PeerID")
	carol.sendSignal("peer-alice", "offer", map[string]any{"sdp": "for-alice"})
	alice.expectSignal(t, "peer-carol", "peer-alice", "offer")

	alice2, _ := joinAs(t, base, "room1", "peer-alice", "alice")
	defer alice2.close()
	mustIf(t, !waitSocketClosed(alice, 2*time.Second), "alice reconnecting did not replace old socket")
}

func assertCrossReplicaPeerIDOwnership(t *testing.T) {
	f := fanout.NewInProcess()
	s1, s2 := New(Config{}), New(Config{})
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = 60*time.Millisecond, 2*time.Second
		_, err := s.SetFanout(f)
		mustNoErr(t, err)
	}
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)
	alice, _ := joinAs(t, base1, "room1", "peer-alice", "alice")
	defer alice.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "peer-alice") }, "s2 sees alice")

	if bob, ok := wsTryDial(base2 + "/ws/room1?peer=peer-alice&user=bob"); ok {
		defer bob.close()
		_, err := bob.recv(2 * time.Second)
		mustLogIf(t, !errors.Is(err, errClosed) || bob.closeCode != 4409, "replica 2 admitted bob: err=%v code=%d", err, bob.closeCode)
	}
	forged := PeerInfo{ID: "peer-alice", User: "bob", Order: time.Now().Add(time.Hour).UnixNano()}
	fakeReplica(t, f, "rogue", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &forged})
	mustIf(t, !alice.alive(300*time.Millisecond), "alice evicted by forged cross-user mirror")
}

func TestCrossOriginRefusedBeforeAuth(t *testing.T) {
	var authCalls atomic.Int32
	url := startRawSignaler(t, New(Config{
		Authorize: func(*http.Request) (Join, error) {
			authCalls.Add(1)
			return Join{Room: "room1", User: "alice"}, nil
		},
	}))
	host := strings.TrimPrefix(url, "http://")
	for _, tc := range []struct {
		name      string
		origins   []string
		upgrade   bool
		wantCode  int
		wantCalls int32
	}{
		{"ws_cross_origin", []string{"https://evil.example"}, true, http.StatusForbidden, 0},
		{"ws_duplicate_origin", []string{"http://" + host, "https://evil.example"}, true, http.StatusForbidden, 0},
		{"plain_cross_origin", []string{"https://evil.example"}, false, http.StatusForbidden, 0},
		{"ws_same_origin", []string{"http://" + host}, true, http.StatusSwitchingProtocols, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authCalls.Store(0)
			code := sendOriginHandshake(t, host, tc.origins, tc.upgrade)
			mustLogIf(t, code != tc.wantCode, "status = %d, want %d", code, tc.wantCode)
			mustLogIf(t, authCalls.Load() != tc.wantCalls, "Authorize ran %d, want %d", authCalls.Load(), tc.wantCalls)
		})
	}
}

func sendOriginHandshake(t *testing.T, host string, origins []string, upgrade bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", host)
	mustNoErr(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var b strings.Builder
	b.WriteString("GET /__gofastr/rtc?room=secret HTTP/1.1\r\nHost: " + host + "\r\n")
	for _, o := range origins {
		b.WriteString("Origin: " + o + "\r\n")
	}
	if upgrade {
		b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
	}
	b.WriteString("\r\n")
	_, err = conn.Write([]byte(b.String()))
	mustNoErr(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	mustNoErr(t, err)
	resp.Body.Close()
	return resp.StatusCode
}

func TestSignalBlockedAcrossRooms(t *testing.T) {
	base := startSignaler(t, New(Config{}))
	a, _ := joinAs(t, base, "roomA", "pA", "alice")
	defer a.close()
	b, _ := joinAs(t, base, "roomB", "pB", "bob")
	defer b.close()
	for _, typ := range []string{"offer", "answer", "ice"} {
		a.sendSignal("pB", typ, map[string]any{"sdp": "x"})
	}
	b.expectSilence(t, 250*time.Millisecond)
}

func TestAnonymousPeerIDCannotHijack(t *testing.T) {
	f := fanout.NewInProcess()
	s1 := newTestSignaler(t, Config{MaxPeers: 2})
	s2 := newTestSignaler(t, Config{MaxPeers: 2})
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = 60*time.Millisecond, 2*time.Second
		_, err := s.SetFanout(f)
		mustNoErr(t, err)
	}
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)
	anon, _ := join(t, base1, "room1", "anon-1")
	defer anon.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "anon-1") }, "s2 sees anon-1")

	for _, target := range []string{base1, base2} {
		hijack, ok := wsTryDial(target + "/ws/room1?peer=anon-1")
		if ok {
			defer hijack.close()
			_, err := hijack.recv(2 * time.Second)
			mustIf(t, !errors.Is(err, errClosed) || hijack.closeCode != 4409, "anonymous hijack on %s admitted (err=%v code=%d), want close 4409", target, err, hijack.closeCode)
		}
	}
	forged := PeerInfo{ID: "anon-1", User: "", Order: time.Now().Add(time.Hour).UnixNano()}
	fakeReplica(t, f, "rogue", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &forged})
	mustIf(t, !anon.alive(300*time.Millisecond), "anonymous peer was evicted by forged anonymous join mirror")
}

func TestRemoteRosterRefusesPeerIDHijack(t *testing.T) {
	bus := fanout.NewInProcess()
	s1 := New(Config{})
	s1.heartbeatEvery, s1.remoteTTL = time.Hour, 10*time.Second
	_, err := s1.SetFanout(bus)
	mustNoErr(t, err)
	base1 := startSignaler(t, s1)
	alice, _ := joinAs(t, base1, "room1", "peer-alice", "alice")
	defer alice.close()

	fakeReplica(t, bus, "repA", fanoutMsg{
		Kind: evRoster, Room: "room1",
		Members: []PeerInfo{{ID: "peer-carol", User: "carol", Order: 10}},
	})
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s1, "room1", "peer-carol") }, "s1 sees carol")

	fakeReplica(t, bus, "repB", fanoutMsg{
		Kind: evRoster, Room: "room1",
		Members: []PeerInfo{
			{ID: "peer-alice", User: "bob", Order: 999999999999999999},
			{ID: "peer-carol", User: "bob", Order: 999999999999999999},
			{ID: "peer-dave", User: "dave", Order: 20},
		},
	})
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s1, "room1", "peer-dave") }, "s1 accepts non-conflicting dave")
	for _, p := range s1.Peers("room1") {
		mustIf(t, p.ID == "peer-alice" && p.User != "alice", "evRoster swapped local peer-alice owner to %q", p.User)
		mustIf(t, p.ID == "peer-carol" && p.User != "carol", "evRoster swapped remote peer-carol owner to %q", p.User)
	}
	s1.mu.Lock()
	stored, kept := s1.remoteViewLocked("room1", time.Now())["peer-alice"]
	s1.mu.Unlock()
	mustIf(t, kept, "evRoster stored a remote peer-alice owned by %q behind the local one", stored.User)
}

func TestRTCRefusesCrossSiteFetchMetadata(t *testing.T) {
	var authCalls atomic.Int32
	s := New(Config{
		Authorize: func(r *http.Request) (Join, error) {
			authCalls.Add(1)
			return Join{Room: "room1", User: "alice"}, nil
		},
	})
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	for _, tc := range []struct {
		name       string
		origins    []string
		fetchSites []string
	}{
		{"cross-site without Origin", nil, []string{"cross-site"}},
		{"two-line mixed-case Sec-Fetch-Site", nil, []string{"same-origin", "Cross-Site"}},
		{"same-site scheme downgrade", []string{"https://" + host}, []string{"same-site"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authCalls.Store(0)
			code := sendRTCFetchMeta(t, srv.URL, tc.origins, tc.fetchSites)
			mustLogIf(t, code != http.StatusForbidden || authCalls.Load() != 0, "%s: status=%d authCalls=%d, want 403 and 0", tc.name, code, authCalls.Load())
		})
	}
	authCalls.Store(0)
	code := sendRTCFetchMeta(t, srv.URL, []string{"http://" + host}, []string{"same-origin"})
	mustLogIf(t, code == http.StatusForbidden || authCalls.Load() != 1, "control same-origin: status=%d authCalls=%d, want non-403 and 1", code, authCalls.Load())
}

func sendRTCFetchMeta(t *testing.T, baseURL string, origins, fetchSites []string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/__gofastr/rtc?room=room1", nil)
	for _, o := range origins {
		req.Header.Add("Origin", o)
	}
	for _, fs := range fetchSites {
		req.Header.Add("Sec-Fetch-Site", fs)
	}
	res, err := http.DefaultClient.Do(req)
	mustNoErr(t, err)
	res.Body.Close()
	return res.StatusCode
}

func TestAnonymousJoinRefusedByDefault(t *testing.T) {
	base := startSignaler(t, New(Config{}))
	expectHTTPStatus(t, base+"/ws/room1?peer=pA", http.StatusForbidden)
	c, _ := joinAs(t, base, "room1", "pB", "u")
	c.close()
}

func TestAnonymousPerSocketNoEviction(t *testing.T) {
	base := startSignaler(t, New(Config{AnonymousSeats: AnonymousPerSocket}))
	const n = defaultSeatsPerUser + 1
	conns := make([]*wsClient, 0, n)
	defer func() {
		for _, c := range conns {
			c.close()
		}
	}()
	for i := range n {
		c, _ := join(t, base, fmt.Sprintf("lobby-%d", i), fmt.Sprintf("p%d", i))
		conns = append(conns, c)
	}
	mustIf(t, !conns[0].alive(300*time.Millisecond), "the %dth anonymous socket evicted the first", n)
}

func TestCapEvictionKeepsRemotePeer(t *testing.T) {
	for _, tc := range []struct {
		replica            string
		order              int64
		wantJoin, wantLeft int
	}{
		{"none", 0, 0, 1},
		{"older", 1, 0, 0},
		{"newer", time.Now().Add(time.Hour).UnixNano(), 1, 0},
	} {
		t.Run(tc.replica, func(t *testing.T) {
			s, base, bus := newBusSignaler(t, Config{MaxSocketsPerUser: 1}, time.Hour, time.Hour)
			peer, _ := joinAs(t, base, "room1", "subject", "user")
			defer peer.close()
			observer, _ := join(t, base, "room1", "observer")
			defer observer.close()
			peer.expectEnv(t, "join")
			if tc.replica != "none" {
				fakeReplica(t, bus, "remote", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "subject", User: "user", Order: tc.order}}})
				waitFor(t, 3*time.Second, func() bool { return s.remoteHasPeer("room1", "subject") }, "remote subject")
			}
			next, _ := joinAs(t, base, "room2", "next", "user")
			defer next.close()
			joins, leaves := joinLeaveCounts(t, collectEnvs(observer, 200*time.Millisecond))
			mustIf(t, joins["subject"] != tc.wantJoin || leaves["subject"] != tc.wantLeft,
				"subject joins=%d leaves=%d; want %d/%d", joins["subject"], leaves["subject"], tc.wantJoin, tc.wantLeft)
		})
	}
}

func TestSeatFloodRedCapsSocketsPerUser(t *testing.T) {
	s := newTestSignaler(t, Config{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		room, _ := strings.CutPrefix(r.URL.Path, "/ws/")
		s.Serve(w, r, Join{Room: room, PeerID: r.URL.Query().Get("peer"), User: "u"})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)

	const seats = 16
	conns := make([]*wsClient, 0, seats+1)
	defer func() {
		for _, c := range conns {
			c.close()
		}
	}()
	for i := range seats + 1 {
		c, _ := join(t, srv.URL, fmt.Sprintf("flood-%d", i), fmt.Sprintf("p%d", i))
		conns = append(conns, c)
	}
	s.mu.Lock()
	held := 0
	for _, rm := range s.rooms {
		for _, p := range rm.peers {
			if p.info.User == "u" {
				held++
			}
		}
	}
	s.mu.Unlock()
	mustLogIf(t, held > seats, "SECURITY: [rtc-seat-flood] principal holds %d sockets (bound %d)", held, seats)
	mustLogIf(t, !waitSocketClosed(conns[0], 2*time.Second), "SECURITY: [rtc-seat-flood] %dth socket did not evict 1st", seats+1)
}

var _ framework.EmbedReserving = (*Signaler)(nil)

type embedProbeScreen struct{ p string }

func (s embedProbeScreen) RoutePath() string { return s.p }

func TestEmbedGrantCannotJoinRTC(t *testing.T) {
	h, err := embed.New(embed.Config{
		Surfaces:  []embed.Surface{{Name: "reports", Screen: embedProbeScreen{"/reports"}, Origins: []string{"https://customer.example"}}},
		BurnStore: embed.NewMemoryBurnStore(),
		Resolve:   func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	mustNoErr(t, err)
	h.SetKeys([]byte("nonce-key-0123456789abcdef012345"), []byte("grant-key-0123456789abcdef012345"))

	authorized := false
	sig := New(Config{
		ICEServers: []ICEServer{{URLs: []string{"stun:stun.example.net:3478"}}},
		Authorize: func(*http.Request) (Join, error) {
			authorized = true
			return Join{}, &HTTPError{Status: http.StatusUnauthorized, Reason: testReasonNo}
		},
	})
	defer sig.Close()
	mustIf(t, len(sig.ReservedEmbedPrefixes()) != 1 || sig.ReservedEmbedPrefixes()[0] != DefaultPath, "prefixes = %v", sig.ReservedEmbedPrefixes())
	mustNoErr(t, h.AddReservedPrefixes(sig.ReservedEmbedPrefixes()...))

	nonce, err := h.MintNonce(context.Background(), "reports", "viewer-42", "https://customer.example", nil)
	mustNoErr(t, err)
	res, err := h.Exchange(context.Background(), nonce, "https://customer.example")
	mustNoErr(t, err)

	mux := http.NewServeMux()
	mux.Handle("GET "+DefaultPath, sig)
	req := httptest.NewRequest(http.MethodGet, DefaultPath+"?room=support-17", nil)
	for k, v := range map[string]string{
		"Upgrade": "websocket", "Connection": "Upgrade",
		"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
		embed.GrantHeader: res.Grant,
	} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.Middleware()(mux).ServeHTTP(rec, req)
	mustIf(t, rec.Code != http.StatusForbidden || authorized, "grant at %s: status %d authorized=%v", DefaultPath, rec.Code, authorized)
}

func TestRTCReservesConfiguredPath(t *testing.T) {
	sig := New(Config{
		Path:       "/live/signal",
		ICEServers: []ICEServer{{URLs: []string{"stun:stun.example.net:3478"}}},
		Authorize:  func(*http.Request) (Join, error) { return Join{}, nil },
	})
	defer sig.Close()
	mustIf(t, len(sig.ReservedEmbedPrefixes()) != 1 || sig.ReservedEmbedPrefixes()[0] != "/live/signal", "prefixes = %v", sig.ReservedEmbedPrefixes())
}

func TestICEURIDepthRedRefusesBadPorts(t *testing.T) {
	for _, u := range []string{
		"turn:host:99999", "turn:host:", "turn:user:secret@host:3478", "stun:host:70000",
		"stun:host/path", "turn:host/path:3478", "stun:[not-an-ip]", "stun:[10.0.0.1]:3478",
		"stun://host/path", "turn://user:pw@host:3478", "stun:host#frag",
	} {
		mustLogIf(t, validICEURLs([]string{u}), "SECURITY: [rtc-ice-uri-depth] validICEURLs accepted %q", u)
		mustPanic(t, "ICEServer "+u, func() { New(Config{ICEServers: []ICEServer{{URLs: []string{u}}}}) })
		mustPanic(t, "TURN "+u, func() { New(Config{TURN: &TURN{URLs: []string{u}, Secret: "k"}}) })
	}
	for _, u := range []string{
		"turn:[2001:db8::1]:3478", "turn:host:3478?transport=tcp",
		"stun:stun.example.net", "turns:turn.example.net?transport=tcp", "turn:[2001:db8::1]",
	} {
		mustLogIf(t, !validICEURLs([]string{u}), "validICEURLs over-refuses %q", u)
	}
	New(Config{ICEServers: []ICEServer{{URLs: []string{"turn:[2001:db8::1]:3478"}}}}).Close()
}

func frameStrictAssertDropped(t *testing.T, raw, name string) {
	t.Helper()
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")

	a.writeFrame(0x1, []byte(raw))
	b.expectSilence(t, 300*time.Millisecond)
	a.sendStatus(map[string]any{"ok": true})
	b.expectStatus(t, "pA")
	_ = name
}

func TestFrameDecodeRedRefusesFoldedKeys(t *testing.T) {
	frameStrictAssertDropped(t, `{"kind":"status","Kind":"signal","to":"pB","type":"offer","data":{}}`, "case-folded")
}

func TestFrameDecodeRedRefusesDuplicateKind(t *testing.T) {
	frameStrictAssertDropped(t, `{"kind":"status","kind":"signal","to":"pB","type":"offer","data":{}}`, "duplicate-kind")
}

func TestFrameDecodeRedWellFormedDelivers(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")

	a.sendStatus(map[string]any{"muted": false})
	b.expectStatus(t, "pA")
	a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0"})
	b.expectSignal(t, "pA", "pB", "offer")
}

func startRecheckServer(t *testing.T, s *Signaler, revoked *atomic.Bool, principal bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !principal {
			s.ServeHTTP(w, r)
			return
		}
		r = r.WithContext(handler.WithPrincipalCheck(r.Context(), func(c context.Context) (context.Context, bool) {
			return c, !revoked.Load()
		}))
		s.Serve(w, r, Join{Room: "room1", User: "u1"})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	return srv.URL
}

func TestRevokedPeerIsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		every time.Duration
		frame bool
		via   string
	}{
		{"authorize idle", 20 * time.Millisecond, false, "authorize"},
		{"authorize on frame", time.Hour, true, "authorize"},
		{"authorize moves room", 20 * time.Millisecond, false, "moved"},
		{"principal idle", 20 * time.Millisecond, false, "principal"},
		{"principal on frame", time.Hour, true, "principal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var revoked atomic.Bool
			s := newTestSignaler(t, Config{Authorize: func(*http.Request) (Join, error) {
				if revoked.Load() && tc.via == "authorize" {
					return Join{}, errors.New("session revoked")
				}
				if revoked.Load() && tc.via == "moved" {
					return Join{Room: "room2", User: "u1"}, nil
				}
				return Join{Room: "room1", User: "u1"}, nil
			}})
			s.recheckEvery = tc.every
			url := startRecheckServer(t, s, &revoked, tc.via == "principal")
			c := wsDial(t, url+"/ws/room1")
			c.expectEnv(t, "snapshot")
			revoked.Store(true)
			if tc.frame {
				c.sendStatus(map[string]any{"ok": true})
			}
			c.expectClosed(t, 3*time.Second)
		})
	}
}

func TestTURNRefreshSkipsRevokedPeer(t *testing.T) {
	for _, via := range []string{"principal", "authorize"} {
		t.Run(via, func(t *testing.T) {
			var revoked atomic.Bool
			s := newTestSignaler(t, Config{
				TURN: &TURN{URLs: []string{"turn:t.example:3478"}, Secret: "not-a-secret: test hmac key", TTL: time.Hour}, // not-a-secret: test fixture
				Authorize: func(*http.Request) (Join, error) {
					if revoked.Load() {
						return Join{}, errors.New("session revoked")
					}
					return Join{Room: "room1", User: "u1"}, nil
				},
			})
			s.recheckEvery = time.Hour
			s.turnRefreshEvery = 20 * time.Millisecond
			url := startRecheckServer(t, s, &revoked, via == "principal")

			c := wsDial(t, url+"/ws/room1")
			c.expectEnv(t, "snapshot")
			c.expectEnv(t, "iceServers")
			revoked.Store(true)
			flipped := time.Now()
			for {
				env, err := c.recvEnv(time.Until(flipped.Add(3 * time.Second)))
				if err != nil {
					mustIf(t, !errors.Is(err, errClosed), "SECURITY: revoked socket stayed open: %v", err)
					return
				}
				mustIf(t, env.Type == "iceServers" && time.Since(flipped) > 100*time.Millisecond,
					"SECURITY: TURN refresh minted credential for revoked peer")
			}
		})
	}
}

func TestSnapshotShape(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, snapA := join(t, base, "room1", "pA")
	defer a.close()
	view := decodeSnapshot(t, snapA)
	mustIf(t, view.Room != "room1" || view.Self.ID != "pA" || len(view.Peers) != 0, "snapshot = %+v", view)
	mustIf(t, len(view.ICEServers) != 0, "static ICE list = %v", view.ICEServers)

	b, snapB := join(t, base, "room1", "pB")
	defer b.close()
	viewB := decodeSnapshot(t, snapB)
	mustIf(t, len(viewB.Peers) != 1 || viewB.Peers[0].ID != "pA" || viewB.Self.ID != "pB", "B snapshot = %+v", viewB)
	je, _ := a.expectJoin(t, "pB")
	mustIf(t, je.Sequence <= snapA.Sequence, "join seq %d <= snapshot %d", je.Sequence, snapA.Sequence)
}

func TestLeaveEventAndRosters(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()

	waitFor(t, 2*time.Second, func() bool { return len(s.Peers("room1")) == 2 }, "both peers")
	mustIf(t, !slices.Equal(s.Rooms(), []string{"room1"}), "Rooms = %v", s.Rooms())
	a.close()
	b.expectLeave(t, "pA")
	waitFor(t, 2*time.Second, func() bool { return len(s.Peers("room1")) == 1 }, "peer removed")
	mustIf(t, s.Peers("room1")[0].ID != "pB", "remaining = %s", s.Peers("room1")[0].ID)
	mustIf(t, len(s.Peers("nope")) != 0, "unknown room Peers = %v", s.Peers("nope"))
}

func TestReplacedPeerSeesLeaveThenJoin(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	old, _ := joinAs(t, base, "room1", "p1", "u1")
	watcher, _ := join(t, base, "room1", "pW")
	defer watcher.close()
	nu, _ := joinAs(t, base, "room1", "p1", "u1")
	defer nu.close()

	le := watcher.expectLeave(t, "p1")
	je, _ := watcher.expectJoin(t, "p1")
	mustIf(t, je.Sequence <= le.Sequence, "join (%d) must follow leave (%d)", je.Sequence, le.Sequence)
	old.expectClosed(t, 2*time.Second)
	waitFor(t, 2*time.Second, func() bool { return len(s.Peers("room1")) == 2 }, "replacement merged")
}

func TestEmptyRoomDroppedAfterTTL(t *testing.T) {
	s := newTestSignaler(t, Config{RoomIdleTTL: 60 * time.Millisecond})
	base := startSignaler(t, s)
	a, _ := join(t, base, "gone", "pA")
	busy, _ := join(t, base, "busy", "pB")
	defer busy.close()

	waitFor(t, 2*time.Second, func() bool { return len(s.Rooms()) == 2 }, "both rooms")
	a.close()
	time.Sleep(150 * time.Millisecond)
	mustIf(t, !slices.Equal(s.Rooms(), []string{"busy"}), "Rooms after TTL = %v, want [busy]", s.Rooms())
	mustIf(t, len(s.Peers("gone")) != 0, "dropped room Peers = %v", s.Peers("gone"))
}

func TestPeersSortedByOrderThenID(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "zz")
	defer a.close()
	b, _ := join(t, base, "room1", "aa")
	defer b.close()

	waitFor(t, 2*time.Second, func() bool { return len(s.Peers("room1")) == 2 }, "both peers")
	got := s.Peers("room1")
	mustIf(t, got[0].ID != "zz" || got[1].ID != "aa" || got[0].Order > got[1].Order, "join order = %+v", got)

	s.mu.Lock()
	s.rooms["room1"].peers["zz"].info.Order = 123
	s.rooms["room1"].peers["aa"].info.Order = 123
	s.mu.Unlock()
	got = s.Peers("room1")
	mustIf(t, got[0].ID != "aa" || got[1].ID != "zz", "tie order = %+v", got)
}

func TestMintedPeerIDIsHex(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	c, snap := join(t, base, "room1", "")
	defer c.close()
	id := decodeSnapshot(t, snap).Self.ID
	mustIf(t, len(id) != 32, "minted id = %q, want 32 hex chars", id)
	for _, r := range id {
		mustIf(t, !strings.ContainsRune("0123456789abcdef", r), "minted id %q is not hex", id)
	}
}

func TestJoinValidationRefused(t *testing.T) {
	s := newTestSignaler(t, Config{})
	startSignaler(t, s)
	for _, j := range []Join{
		{Room: ""}, {Room: "has space"}, {Room: strings.Repeat("r", 129)},
		{Room: "room", PeerID: "bad id"}, {Room: "room", PeerID: strings.Repeat("p", 65)},
		{Room: "room", Role: strings.Repeat("x", 33)}, {Room: "room", DisplayName: "bad\x01name"},
		{Room: "room", DisplayName: strings.Repeat("n", 65)}, {Room: "room", User: strings.Repeat("u", 129)},
	} {
		w := httptest.NewRecorder()
		s.Serve(w, httptest.NewRequest(http.MethodGet, "/ws/room1", nil), j)
		mustIf(t, w.Code != http.StatusBadRequest, "Join %+v: got %d, want 400", j, w.Code)
	}
}

func TestNewPanicsOnBadConfig(t *testing.T) {
	for _, p := range []string{"rel", "/", "/tail/", "/a/b/..", "/p%20th", "/a//b", "/a?b", "/live/{room}", "/a$b", "/__gofastr", "/__gofastr/sse"} {
		mustPanic(t, "path "+p, func() { New(Config{Path: p}) })
	}
	for name, cfg := range map[string]Config{
		"http ICE URL":          {ICEServers: []ICEServer{{URLs: []string{"http://turn.example.com"}}}},
		"mixed ICE URLs":        {ICEServers: []ICEServer{{URLs: []string{"turn:example.com", "ftp://x"}}}},
		"TURN without URLs":     {TURN: &TURN{Secret: "s"}},
		"TURN URL no scheme":    {TURN: &TURN{URLs: []string{"h:1"}, Secret: "s"}},
		"negative MaxPeers":     {TURN: &TURN{URLs: []string{"turn:h:1"}, Secret: "s"}, MaxPeers: -1},
		"MaxSignalBytes > cap":  {MaxSignalBytes: 100 * 1024},
		"MaxStatusBytes > cap":  {MaxStatusBytes: 70 * 1024},
		"MaxSignalBytes > read": {MaxSignalBytes: 20 * 1024, WS: stream.WSConfig{ReadLimit: 16 * 1024}},
	} {
		mustPanic(t, name, func() { New(cfg) })
	}
	New(Config{
		ICEServers: []ICEServer{{URLs: []string{"stun:stun.example.net:3478", "stuns:h:5349"}}},
		TURN:       &TURN{URLs: []string{"turn:h:3478?transport=udp", "turns:h:5349"}, Secret: "s"},
		Path:       "/rtc",
	}).Close()
}

func TestMountPanicsWithoutAuthorize(t *testing.T) {
	s := New(Config{})
	defer s.Close()
	mustPanic(t, "Mount without Authorize", func() { s.Mount(router.New()) })

	authed := New(Config{Authorize: func(*http.Request) (Join, error) { return Join{}, errors.New("no") }})
	defer authed.Close()
	rt := router.New()
	authed.Mount(rt)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest(http.MethodGet, DefaultPath, nil))
	mustIf(t, w.Code != http.StatusForbidden, "mounted route: got %d, want 403", w.Code)
	nf := httptest.NewRecorder()
	rt.ServeHTTP(nf, httptest.NewRequest(http.MethodGet, "/nowhere", nil))
	mustIf(t, nf.Code != http.StatusNotFound, "unmounted path: got %d, want 404", nf.Code)
}

func TestServeHTTPAuthorizeRefuses(t *testing.T) {
	for _, tc := range []struct {
		target   string
		auth     func(*http.Request) (Join, error)
		wantCode int
		wantBody string
	}{
		{"/x", func(*http.Request) (Join, error) {
			return Join{}, &HTTPError{Status: http.StatusGone, Reason: testReasonSessionEnded}
		}, http.StatusGone, "session ended\n"},
		{"/x", func(*http.Request) (Join, error) { return Join{}, errors.New("no") }, http.StatusForbidden, ""},
		{"/x?room=", func(r *http.Request) (Join, error) { return Join{Room: r.URL.Query().Get("room")}, nil }, http.StatusBadRequest, ""},
	} {
		s := newTestSignaler(t, Config{Authorize: tc.auth})
		defer s.Close()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.target, nil))
		mustIf(t, w.Code != tc.wantCode, "ServeHTTP(%s): got %d, want %d", tc.target, w.Code, tc.wantCode)
		mustIf(t, tc.wantBody != "" && w.Body.String() != tc.wantBody, "body = %q, want %q", w.Body.String(), tc.wantBody)
	}
}

func TestServeHTTPPanicsWithoutAuthorize(t *testing.T) {
	s := New(Config{})
	defer s.Close()
	mustPanic(t, "ServeHTTP without Authorize", func() {
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	})
}

func TestInitMountsAndStopsWithApp(t *testing.T) {
	s := New(Config{
		AnonymousSeats: AnonymousPerSocket,
		Authorize: func(*http.Request) (Join, error) {
			return Join{}, &HTTPError{Status: http.StatusUnauthorized, Reason: testReasonNoSession}
		},
	})
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(s)
	mustNoErr(t, app.InitPlugins())

	w := httptest.NewRecorder()
	app.Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, DefaultPath, nil))
	mustIf(t, w.Code != http.StatusUnauthorized, "route after Init: got %d, want 401", w.Code)

	c, _ := join(t, startSignaler(t, s), "room1", "pA")
	defer c.close()
	waitFor(t, 2*time.Second, func() bool { return len(s.Rooms()) == 1 }, "room registered")

	mustNoErr(t, app.Shutdown(context.Background()))
	mustIf(t, len(s.Rooms()) != 0, "Rooms after Shutdown = %v", s.Rooms())
	_, err := c.recv(2 * time.Second)
	mustIf(t, !errors.Is(err, errClosed), "socket should close on Shutdown, got %v", err)
	w2 := httptest.NewRecorder()
	s.Serve(w2, httptest.NewRequest(http.MethodGet, "/ws/room1", nil), Join{Room: "room1"})
	mustIf(t, w2.Code != http.StatusServiceUnavailable, "Serve after Shutdown: got %d, want 503", w2.Code)
}

func TestInitRefusesNilAuthorize(t *testing.T) {
	s := New(Config{})
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(s)
	mustIf(t, app.InitPlugins() == nil, "Init without Authorize should return an error")
}

func TestKickClosesPeer(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()

	mustIf(t, s.Kick("room1", "ghost"), "kick of unknown peer should report false")
	mustIf(t, !s.Kick("room1", "pA"), "kick of live peer should report true")
	a.expectClosed(t, 2*time.Second)
	b.expectLeave(t, "pA")
}

func TestCloseClosesSocketsAndRefusesJoins(t *testing.T) {
	s := newTestSignaler(t, Config{})
	a, _ := join(t, startSignaler(t, s), "room1", "pA")
	s.Close()
	s.Close()
	_, err := a.recv(2 * time.Second)
	mustIf(t, !errors.Is(err, errClosed), "socket should close on Close, got %v", err)
	w := httptest.NewRecorder()
	s.Serve(w, httptest.NewRequest(http.MethodGet, "/ws/room1", nil), Join{Room: "room1"})
	mustIf(t, w.Code != http.StatusServiceUnavailable, "join after Close: got %d, want 503", w.Code)
}

func TestPermissionsPolicyOpensSelf(t *testing.T) {
	for _, tc := range []struct {
		features []Feature
		want     string
	}{
		{nil, "geolocation=(), microphone=(), camera=(), display-capture=()"},
		{[]Feature{Camera}, "geolocation=(), microphone=(), camera=(self), display-capture=()"},
		{[]Feature{Camera, Microphone}, "geolocation=(), microphone=(self), camera=(self), display-capture=()"},
		{[]Feature{Microphone}, "geolocation=(), microphone=(self), camera=(), display-capture=()"},
		{[]Feature{Camera, Microphone, DisplayCapture}, "geolocation=(), microphone=(self), camera=(self), display-capture=(self)"},
		{[]Feature{DisplayCapture}, "geolocation=(), microphone=(), camera=(), display-capture=(self)"},
		{[]Feature{Camera, Camera}, "geolocation=(), microphone=(), camera=(self), display-capture=()"},
	} {
		got := PermissionsPolicy(tc.features...)
		mustIf(t, got != tc.want, "PermissionsPolicy(%v) = %q, want %q", tc.features, got, tc.want)
	}
}

func TestSignalerNeedsAFanoutOnReplicas(t *testing.T) {
	s := New(Config{})
	t.Cleanup(s.Close)
	mustIf(t, len(s.CheckDeployShape(deploy.Shape{Replicas: 1, ScaleToZero: true})) != 0, "1 replica failed")
	got := s.CheckDeployShape(deploy.Shape{Replicas: 2})
	mustIf(t, len(got) != 1 || !got[0].Refuse, "2 replicas no fanout: %+v", got)
	stop, err := s.SetFanout(fanout.NewInProcess())
	mustNoErr(t, err)
	t.Cleanup(stop)
	mustIf(t, len(s.CheckDeployShape(deploy.Shape{Replicas: 2})) != 0, "2 replicas with fanout failed")
}

func TestRemotePeerEntryIsBounded(t *testing.T) {
	s := newTestSignaler(t, Config{})
	defer s.Close()
	for _, p := range []PeerInfo{
		{ID: ""}, {ID: "a b"}, {ID: "p", User: "u\n"},
		{ID: "p", Status: []byte(`[1]`)}, {ID: "p", Status: []byte(`{"x":` + strings.Repeat("1", s.cfg.MaxStatusBytes) + `}`)},
	} {
		mustLogIf(t, s.validRemotePeer(p), "validRemotePeer(%+v) = true, want refusal", p)
	}
	mustIf(t, !s.validRemotePeer(PeerInfo{ID: "p", Status: []byte(`{"m":1}`)}), "valid remote entry refused")
}

func TestValidJoinRefusesEachBadField(t *testing.T) {
	for _, j := range []Join{
		{Room: ""}, {Room: "has space"}, {Room: strings.Repeat("r", 129)},
		{Room: "room", PeerID: "bad id"}, {Room: "room", Role: strings.Repeat("x", 33)},
		{Room: "room", User: "u\x00"}, {Room: "room", User: strings.Repeat("u", 129)},
		{Room: "room", DisplayName: "bad\x01name"}, {Room: "room", DisplayName: strings.Repeat("n", 65)},
	} {
		mustLogIf(t, validJoin(j) == nil, "validJoin(%+v) = nil, want refusal", j)
	}
	mustNoErr(t, validJoin(Join{Room: "room-1", User: "u1", PeerID: "p1"}))
}

func TestDefaultRoomHolds8Peers(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	for i := range 8 {
		c, _ := join(t, base, "room1", "p"+strconv.Itoa(i))
		defer c.close()
	}
	c := wsDial(t, base+"/ws/room1?peer=p8")
	defer c.close()
	_, err := c.recv(5 * time.Second)
	mustLogIf(t, !errors.Is(err, errClosed) || c.closeCode != 4409, "ninth peer: %v code=%d, want 4409", err, c.closeCode)
}

func TestDefaultSignalIsUpTo48KiB(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.sendSignal("pB", "offer", strings.Repeat("x", (48<<10)-2))
	b.expectEnv(t, "signal")
	a.sendSignal("pB", "offer", strings.Repeat("x", (48<<10)-1))
	a.expectClosed(t, 5*time.Second)
}

func TestRefusalReadsEveryUpgradeLine(t *testing.T) {
	url := startRawSignaler(t, New(Config{Authorize: func(*http.Request) (Join, error) { return Join{}, errors.New("no") }}))
	host := strings.TrimPrefix(url, "http://")
	conn, err := net.Dial("tcp", host)
	mustNoErr(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := "GET /ws/room1?peer=p HTTP/1.1\r\nHost: " + host +
		"\r\nUpgrade: h2c\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
	_, err = conn.Write([]byte(req))
	mustNoErr(t, err)
	status, err := bufio.NewReader(conn).ReadString('\n')
	mustNoErr(t, err)
	mustIf(t, !strings.Contains(status, " 101 "), "status line %q, want 101", strings.TrimSpace(status))
}

func TestJoinForListedPeerDroppedOnce(t *testing.T) {
	s := newTestSignaler(t, Config{})
	t.Cleanup(s.Close)
	s.mu.Lock()
	rm := s.newRoomLocked("r")
	rm.peers["pA"] = &roomPeer{info: PeerInfo{ID: "pA"}}
	rm.peers["pB"] = &roomPeer{info: PeerInfo{ID: "pB"}}
	s.mu.Unlock()
	src := roomSource{s: s, name: "r", listed: rm.listed}

	snap, _ := src.SnapshotFor("pA")
	mustIf(t, len(snap.Peers) != 1 || snap.Peers[0].ID != "pB", "pA snapshot = %+v", snap.Peers)
	joinB := roomEvent{kind: evJoin, peer: PeerInfo{ID: "pB"}}
	_, ok := src.FilterEvent("pA", joinB)
	mustIf(t, ok, "pA was sent duplicate join for listed pB")
	_, ok = src.FilterEvent("pA", roomEvent{kind: evLeave, id: "pB"})
	mustIf(t, !ok, "pA missed pB leave")
	_, ok = src.FilterEvent("pA", joinB)
	mustIf(t, !ok, "pA missed pB rejoin")

	src.SnapshotFor("pA")
	_, ok = src.FilterEvent("pA", roomEvent{kind: evLeave, id: "pB"})
	mustIf(t, !ok, "pA missed second pB leave")
	_, ok = src.FilterEvent("pA", joinB)
	mustIf(t, !ok, "pA missed rejoin after leave cleared mark")
	_, ok = src.FilterEvent("pA", roomEvent{kind: evJoin, peer: PeerInfo{ID: "pC"}})
	mustIf(t, !ok, "pA missed unlisted pC join")
}

func registerWithoutConnecting(t *testing.T, s *Signaler) (*wsClient, func()) {
	t.Helper()
	conns := make(chan *stream.WebSocketConn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := stream.Upgrade(w, r, stream.WSConfig{})
		mustLogIf(t, err != nil, "upgrade: %v", err)
		conns <- conn
	}))
	t.Cleanup(srv.Close)
	b := wsDial(t, srv.URL+"/ws/room1")
	t.Cleanup(b.close)
	p := &roomPeer{info: PeerInfo{ID: "pB", Order: nextMonotonicOrder(time.Now().UnixNano())}, conn: <-conns}
	pB := Join{Room: "room1", PeerID: "pB"}
	rm, _, _, reason := s.registerPeer(pB, p)
	mustIf(t, rm == nil, "pB refused: %s", reason)
	return b, func() {
		rm.channel.Connect("pB", p.conn)
		s.announceJoin(pB, rm, p)
	}
}

func TestSnapshotListsOnlyPeersThatCanReceive(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	b, connect := registerWithoutConnecting(t, s)

	c, env := join(t, base, "room1", "pC")
	defer c.close()
	snap := decodeSnapshot(t, env)
	offer := func() { c.sendSignal("pB", "offer", map[string]any{"sdp": "v=0"}) }
	early := slices.ContainsFunc(snap.Peers, func(p PeerInfo) bool { return p.ID == "pB" })
	if early {
		offer()
		c.sendStatus(map[string]any{"sent": true})
		waitFor(t, 5*time.Second, func() bool {
			return slices.ContainsFunc(s.Peers("room1"), func(p PeerInfo) bool { return p.ID == "pC" && p.Status != nil })
		}, "server to read pC's offer")
	}
	connect()
	if !early {
		c.expectEnv(t, "join")
		offer()
	}
	b.expectEnv(t, "snapshot")
	got, err := b.recvEnv(2 * time.Second)
	mustIf(t, err != nil || got.Type != "signal", "pB got %q (%v), want pC's offer", got.Type, err)
}

func TestRosterNamesOnlyPeersThatCanReceive(t *testing.T) {
	base1, _, s1, s2 := twoReplicas(t, func() Config { return Config{} })
	_, connect := registerWithoutConnecting(t, s1)
	a, _ := join(t, base1, "room1", "pA")
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	s1.mu.Lock()
	s1.broadcastRosterLocked("room1")
	s1.mu.Unlock()
	d, _ := join(t, base1, "room1", "pD")
	defer d.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pD") }, "S2 sees pD")
	mustIf(t, hasPeer(s2, "room1", "pB"), "S2 lists pB before it can receive")
	connect()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pB") }, "S2 sees pB")
}

func TestClosingADisplacedSocketBlocksNoOneElse(t *testing.T) {
	const closeTimeout, bound = 5 * time.Second, 2 * time.Second
	for _, tc := range []struct {
		name, old string
		cfg       Config
		act       func(t *testing.T, s *Signaler, base string)
	}{
		{"rejoin", "/ws/room1?peer=p1&user=u1", Config{}, func(t *testing.T, _ *Signaler, base string) {
			c, _ := joinAs(t, base, "room1", "p1", "u1")
			t.Cleanup(c.close)
		}},
		{"seat cap", "/ws/roomA?peer=p1&user=u1", Config{MaxSocketsPerUser: 1}, func(t *testing.T, _ *Signaler, base string) {
			c, _ := joinAs(t, base, "roomB", "p2", "u1")
			t.Cleanup(c.close)
		}},
		{"kick", "/ws/room1?peer=p1&user=u1", Config{}, func(t *testing.T, s *Signaler, _ string) {
			mustIf(t, !s.Kick("room1", "p1"), "Kick did not find peer")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.WS = stream.WSConfig{CloseTimeout: closeTimeout}
			s := newTestSignaler(t, tc.cfg)
			base := startSignaler(t, s)
			old := wsDial(t, base+tc.old)
			t.Cleanup(old.close)
			old.expectEnv(t, "snapshot")
			start := time.Now()
			tc.act(t, s, base)
			mustIf(t, time.Since(start) > bound, "took %v > %v", time.Since(start), bound)
			_, err := old.recv(bound)
			mustIf(t, err != errClosed, "old socket: got %v, want close frame", err)
		})
	}
}

func TestLateJoinNotReplayedToHydratedPeer(t *testing.T) {
	s := newTestSignaler(t, Config{})
	s.testAtAnnounce, s.testAnnounceGate = make(chan string), make(chan struct{})
	var base string
	var b *wsClient
	dialed := make(chan error, 1)
	go func() {
		for id := range s.testAtAnnounce {
			if id == "pA" {
				c, err := wsConnect(base + "/ws/room1?peer=pB")
				if err == nil {
					b = c
					_, _ = b.recvEnv(300 * time.Millisecond)
				}
				dialed <- err
			}
			s.testAnnounceGate <- struct{}{}
		}
	}()
	base = startSignaler(t, s)
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	mustNoErr(t, <-dialed)
	defer b.close()
	a.expectEnv(t, "join")

	for _, env := range collectEnvs(b, time.Second) {
		if env.Type != "join" {
			continue
		}
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(env.Payload, &p)
		mustIf(t, p.ID == "pA", "pB heard duplicate join for pA: %s", env.Payload)
	}
}

func TestConcurrentJoinsNeverExceedCap(t *testing.T) {
	s := newTestSignaler(t, Config{MaxPeers: 2})
	base := startSignaler(t, s)
	const dials = 12
	var wg sync.WaitGroup
	clients := make([]*wsClient, dials)
	for i := range dials {
		wg.Go(func() {
			if c, ok := wsTryDial(base + "/ws/room1?peer=p" + string(rune('a'+i))); ok {
				clients[i] = c
			}
		})
	}
	wg.Wait()
	for _, c := range clients {
		if c != nil {
			defer c.close()
		}
	}
	waitFor(t, 2*time.Second, func() bool {
		open := 0
		for _, c := range clients {
			if c != nil && c.alive(50*time.Millisecond) {
				open++
			}
		}
		return open <= 2
	}, "over-cap sockets to close")
	mustIf(t, len(s.Peers("room1")) != 2, "room has %d members, want 2", len(s.Peers("room1")))
}

func TestOfferOnJoinReachesNewcomer(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()

	offered, joinSeq := make(chan error, 1), make(chan uint64, 1)
	go func() {
		env, err := a.recvEnv(5 * time.Second)
		if err != nil {
			offered <- err
			return
		}
		if env.Type != "join" {
			offered <- errors.New("unexpected " + env.Type)
			return
		}
		joinSeq <- env.Sequence
		a.sendSignal("pB", "offer", map[string]any{"sdp": "v=0 first-offer"})
		offered <- nil
	}()
	b, snapB := join(t, base, "room1", "pB")
	defer b.close()
	mustNoErr(t, <-offered)
	js := <-joinSeq
	mustIf(t, snapB.Sequence >= js, "newcomer snapshot seq %d >= join seq %d", snapB.Sequence, js)
	b.expectSignal(t, "pA", "pB", "offer")
}

func TestConfigRefusalsAndLogScrubbing(t *testing.T) {
	turn := []string{"turn:turn.example:3478"}
	for name, cfg := range map[string]Config{
		"TURN without a secret":   {TURN: &TURN{URLs: turn}},
		"negative TURN TTL":       {TURN: &TURN{URLs: turn, Secret: "k", TTL: -time.Second}},
		"unknown anonymous seats": {AnonymousSeats: AnonymousSeatPolicy(7)},
	} {
		mustPanic(t, name, func() { New(cfg) })
	}
	for raw, want := range map[string]bool{
		"stun:[::1]:3478": true, "stun:[::1": false, "stun:[::1]x": false, "stun:[::1]:": false, "stun:[1.2.3.4]:3478": false,
		"stun:[fe80::1%25eth0]:3478": false, "stun:host.example:0": false, "stun:host.example:65536": false, "stun:host.example:65535": true,
	} {
		mustLogIf(t, validICEURLs([]string{raw}) != want, "validICEURLs(%q) != %v", raw, want)
	}
	for in, want := range map[string]string{"room-1": "room-1", "a\x00b\x7fc\r\nd\x1b[31m": "abcd[31m", "\n": ""} {
		mustLogIf(t, scrubLogField(in) != want, "scrubLogField(%q) = %q, want %q", in, scrubLogField(in), want)
	}
	refusal := &HTTPError{Status: http.StatusGone, Reason: testReasonSessionEnded, Params: map[string]any{"room": "r1"}}
	reason, params := refusal.Phrased()
	mustIf(t, refusal.Error() != testReasonSessionEnded.English() || reason != testReasonSessionEnded || params["room"] != "r1", "HTTPError = %q, %v, %v", refusal.Error(), reason, params)
}

func TestHostOriginCheckDecidesTheJoin(t *testing.T) {
	for allow, want := range map[bool]int{false: http.StatusForbidden, true: http.StatusBadRequest} {
		cfg := Config{Authorize: func(*http.Request) (Join, error) { return Join{Room: "room1", User: "u"}, nil }}
		cfg.WS.CheckOrigin = func(r *http.Request) bool { return allow && r.Header.Get("Origin") == "https://other.example" }
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, startRawSignaler(t, New(cfg))+"/ws/room1", nil)
		mustNoErr(t, err)
		req.Header.Set("Origin", "https://other.example")
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		mustNoErr(t, err)
		res.Body.Close()
		mustIf(t, res.StatusCode != want, "CheckOrigin=%v: status %d, want %d", allow, res.StatusCode, want)
	}
}
