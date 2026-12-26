package rtc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework"
)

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
	old, _ := join(t, base, "room1", "p1")
	watcher, _ := join(t, base, "room1", "pW")
	defer watcher.close()
	nu, _ := join(t, base, "room1", "p1")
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
