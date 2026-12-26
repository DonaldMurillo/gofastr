package rtc

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/stream"
)

func TestMigratingPeerGetsNoSpuriousLeave(t *testing.T) {
	base1, base2, s1, _ := twoReplicas(t, func() Config { return Config{} })
	w, _ := join(t, base1, "room1", "pW")
	defer w.close()
	oldX, _ := join(t, base2, "room1", "pX")
	defer oldX.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s1, "room1", "pX") }, "S1 sees remote pX")

	newX, _ := join(t, base1, "room1", "pX")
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
	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join")
	b.sendStatus(map[string]any{"muted": true})
	last := a.expectEnv(t, "status")

	a.close()
	re, snap2 := join(t, base, "room1", "pA")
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
	a1, _ := join(t, b1, "room1", "pA")
	defer a1.close()
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "s2 sees pA")
	a2, _ := join(t, b2, "room1", "pA")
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
	a1, _ := join(t, b1, "room1", "pA")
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

	a2, _ := join(t, b2, "room1", "pA")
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
		fakeReplica(t, f, node, fanoutMsg{Kind: evJoin, Room: "room1", Peer: &PeerInfo{ID: id, Order: order}})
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
	pX := PeerInfo{ID: "pX", Order: 5}
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{pX}})
	fakeReplica(t, bus, "ghostB", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &pX})
	joins, _ := joinLeaveCounts(t, collectEnvs(y, 300*time.Millisecond))
	mustIf(t, joins["pX"] != 1, "roster+join mirror: joins=%d want 1", joins["pX"])

	moved := PeerInfo{ID: "pX", Order: 9}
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
	mustNoErr(t, beatAs(bus, "ghostB", []PeerInfo{{ID: "pX", Order: 1}}))

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			_ = beatAs(bus, "ghostC", []PeerInfo{{ID: "pX", Order: 2}})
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
	x, _ := join(t, base1, "room1", "pX")
	y, _ := join(t, base1, "room1", "pY")
	defer y.close()
	x.expectEnv(t, "join")

	moved := PeerInfo{ID: "pX", Order: time.Now().Add(time.Hour).UnixNano()}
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
