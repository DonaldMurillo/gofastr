package rtc

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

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
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()

	expectHTTPStatus(t, base+"/ws/room1?peer=pC", http.StatusConflict)
	c, ok := wsTryDial(base + "/ws/room1?peer=pD")
	mustIf(t, !ok, "refused upgrade must be upgraded and closed with code")
	defer c.close()
	_, err := c.recv(2 * time.Second)
	mustIf(t, !errors.Is(err, errClosed) || c.closeCode != 4409, "err=%v code=%d, want 4409", err, c.closeCode)

	re, _ := join(t, base, "room1", "pA")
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
	_, snap1 := join(t, base, "room1", "pA")
	c2, snap2 := join(t, base, "room1", "pA")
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
				fakeReplica(t, bus, "remote", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{{ID: "subject", Order: tc.order}}})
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
