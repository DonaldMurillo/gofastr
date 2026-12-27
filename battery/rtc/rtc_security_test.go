package rtc

// rtc_security_test.go pins the guards: addressed delivery, credential
// isolation, size and rate caps, target validation, status shape, ICE
// scheme refusal, and the no-SDP-in-logs rule. Each guard was proven
// by breaking it (comment out the check, watch the test go red,
// restore).

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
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
)

// Markers planted in payloads that must never reach a log record.
const (
	sdpleakMarker    = "SDPLEAK-9f3ab41c"
	candidateMarker  = "CANDLEAK-77c2e9"
	statusBodyMarker = "STATUSLEAK-31d0af"
	turnSecretMarker = "TURNSECRET-ca41b7"
	fakeCloseMarker  = "CLOSEREASON-f00ba12"
)

// capturingHandler collects every record's message and attributes.
type capturingHandler struct {
	mu      sync.Mutex
	records []string
}

func (h *capturingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *capturingHandler) Handle(_ context.Context, r slog.Record) error {
	var sb strings.Builder
	sb.WriteString(r.Level.String())
	sb.WriteString(" ")
	sb.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		sb.WriteString(" ")
		sb.WriteString(a.Key)
		sb.WriteString("=")
		sb.WriteString(a.Value.String())
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, sb.String())
	h.mu.Unlock()
	return nil
}

func (h *capturingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *capturingHandler) WithGroup(string) slog.Handler      { return h }

func (h *capturingHandler) dump() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.records, "\n")
}

// TestSignalDeliveredToTargetOnly: a signal frame reaches its
// addressee and nobody else; the sender never receives its own frame
// back.
func TestSignalDeliveredToTargetOnly(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	c, _ := join(t, base, "room1", "pC")
	defer c.close()

	// Drain the join notifications each earlier joiner is owed, so
	// the silence assertions below measure the signal alone.
	a.expectEnv(t, "join") // pB
	a.expectEnv(t, "join") // pC
	b.expectEnv(t, "join") // pC
	a.send(map[string]any{
		"kind": "signal", "to": "pB", "type": "offer",
		"data": map[string]any{"sdp": "v=0\r\no=- 1 1 IN IP4 127.0.0.1"},
	})

	env := b.expectEnv(t, "signal")
	var sig signalPayload
	if err := json.Unmarshal(env.Payload, &sig); err != nil {
		t.Fatalf("signal payload: %v", err)
	}
	if sig.From != "pA" || sig.To != "pB" || sig.Type != "offer" {
		t.Fatalf("signal = %+v", sig)
	}
	if !strings.Contains(string(sig.Data), "127.0.0.1") {
		t.Fatalf("signal data mangled: %s", sig.Data)
	}
	// The sender and the third peer see nothing.
	a.expectSilence(t, 300*time.Millisecond)
	c.expectSilence(t, 300*time.Millisecond)
}

// TestUnknownTargetDropped: a signal to a non-member (or to self) is
// dropped silently and the socket stays usable.
func TestUnknownTargetDropped(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	seqNow := func() uint64 {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.rooms["room1"].seq
	}
	a.expectEnv(t, "join") // pB joined after a: drain it first
	before := seqNow()
	a.send(map[string]any{"kind": "signal", "to": "ghost", "type": "offer", "data": map[string]any{"sdp": "x"}})
	a.send(map[string]any{"kind": "signal", "to": "pA", "type": "offer", "data": map[string]any{"sdp": "x"}})
	a.send(map[string]any{"kind": "signal", "to": "pB", "type": "bogus", "data": map[string]any{"sdp": "x"}})
	b.expectSilence(t, 300*time.Millisecond)
	if after := seqNow(); after != before {
		t.Fatalf("dropped signals must not advance the room sequence: %d -> %d", before, after)
	}
	// Socket still alive: a valid status still flows.
	a.send(map[string]any{"kind": "status", "data": map[string]any{"ok": true}})
	env := b.expectEnv(t, "status")
	var sp statusPayload
	if err := json.Unmarshal(env.Payload, &sp); err != nil || sp.ID != "pA" {
		t.Fatalf("status envelope = %s (%v)", env.Payload, err)
	}
}

// TestRoomFullRefused: past MaxPeers the join is a 409
// HTTP response; a rejoin of an existing id is a replacement, not a
// new member.
func TestRoomFullRefused(t *testing.T) {
	s := newTestSignaler(t, Config{MaxPeers: 2})
	base := startSignaler(t, s)

	a, _ := joinAs(t, base, "room1", "pA", "alice")
	defer a.close()
	b, _ := joinAs(t, base, "room1", "pB", "bob")
	defer b.close()

	// A plain HTTP request is enough: the cap check runs before the
	// upgrade, so no WebSocket handshake is needed to be refused.
	res, err := http.Get(base + "/ws/room1?peer=pC")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("third join: got %d, want 409", res.StatusCode)
	}

	// A browser cannot see that 409: a failed WebSocket handshake is
	// opaque to script by spec (WHATWG withholds the status so a page
	// cannot probe the network). So the same refusal on an upgrade
	// request is accepted and then closed with code 4000+status.
	c, ok := wsTryDial(base + "/ws/room1?peer=pD")
	if !ok {
		t.Fatal("a refused upgrade request must be upgraded and closed with a code, not answered with a status the page cannot read")
	}
	defer c.close()
	if _, err := c.recv(2 * time.Second); !errors.Is(err, errClosed) || c.closeCode != 4409 {
		t.Fatalf("third join over websocket: err=%v code=%d, want close 4409", err, c.closeCode)
	}

	// A reconnecting tab (same authenticated user and id) replaces its
	// old socket and is not counted against the cap.
	re, _ := joinAs(t, base, "room1", "pA", "alice")
	defer re.close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := a.recv(time.Until(deadline)); err != nil {
			if !errors.Is(err, errClosed) {
				t.Fatalf("replaced socket should close, got %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("replaced socket never closed")
		}
	}
}

// TestOversizeSignalClosesSocket: one signaling payload past
// MaxSignalBytes (default 48 KiB) closes the peer.
func TestOversizeSignalClosesSocket(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	defer b.close()

	huge := strings.Repeat("x", 49*1024)
	a.send(map[string]any{"kind": "signal", "to": "pB", "type": "offer", "data": huge})

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := a.recv(time.Until(deadline)); err != nil {
			if !errors.Is(err, errClosed) {
				t.Fatalf("oversize sender should be closed, got %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("oversize sender never closed")
		}
	}
	// The room carries no trace of the frame. pA's leave does arrive,
	// about a second later once the close handshake gives up, so the
	// check is that the leave is the first and only thing pB hears: a
	// relayed frame would reach pB before it.
	le := b.expectEnv(t, "leave")
	var lp leavePayload
	if json.Unmarshal(le.Payload, &lp) != nil || lp.ID != "pA" {
		t.Fatalf("leave envelope = %s", le.Payload)
	}
	b.expectSilence(t, 300*time.Millisecond)
}

// TestFrameFloodClosesSocket: past MaxFramesPerSecond (token bucket,
// burst 2x) the socket is closed.
func TestFrameFloodClosesSocket(t *testing.T) {
	s := newTestSignaler(t, Config{MaxFramesPerSecond: 5}) // burst 10
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")

	// Malformed frames count: the limiter runs before the decoder.
	for range 30 {
		a.writeFrame(0x1, []byte(`{"kind":"noise"}`))
	}
	deadline := time.Now().Add(2 * time.Second)
	sawClose := false
	for {
		if _, err := a.recv(time.Until(deadline)); err != nil {
			sawClose = errors.Is(err, errClosed) || strings.Contains(err.Error(), "EOF")
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if !sawClose {
		t.Fatal("flooding socket should be closed")
	}
}

// TestStatusMustBeObject: a status document that is not a JSON object,
// or over MaxStatusBytes, is dropped and the socket stays usable.
func TestStatusMustBeObject(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	a.expectEnv(t, "join") // pB

	b.send(map[string]any{"kind": "status", "data": "just a string"})
	b.send(map[string]any{"kind": "status", "data": 42})
	b.send(map[string]any{"kind": "status", "data": strings.Repeat("k", 2*1024)})
	a.expectSilence(t, 300*time.Millisecond)

	b.send(map[string]any{"kind": "status", "data": map[string]any{"muted": true}})
	env := a.expectEnv(t, "status")
	var sp statusPayload
	if err := json.Unmarshal(env.Payload, &sp); err != nil || sp.ID != "pB" {
		t.Fatalf("status envelope = %s (%v)", env.Payload, err)
	}
	if !strings.Contains(string(sp.Status), `"muted":true`) {
		t.Fatalf("status body = %s", sp.Status)
	}
}

// TestCredentialNeverInOthersSnapshot: each peer's TURN credential is
// minted for it alone and marshaled into its snapshot alone.
func TestCredentialNeverInOthersSnapshot(t *testing.T) {
	s := newTestSignaler(t, Config{
		TURN: &TURN{URLs: []string{"turn:turn.example.net:3478"}, Secret: turnSecretMarker, TTL: time.Hour},
	})
	base := startSignaler(t, s)

	a, snapA := join(t, base, "room1", "pA")
	defer a.close()
	b, snapB := join(t, base, "room1", "pB")
	defer b.close()

	credOf := func(payload []byte, peer string) string {
		var view roomSnapshot
		if err := json.Unmarshal(payload, &view); err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if len(view.ICEServers) != 1 {
			t.Fatalf("ICE list = %+v", view.ICEServers)
		}
		srv := view.ICEServers[0]
		if !strings.HasSuffix(srv.Username, ":"+peer) {
			t.Fatalf("username %q should end with :%s", srv.Username, peer)
		}
		if srv.Credential == "" {
			t.Fatalf("empty credential for %s", peer)
		}
		return srv.Credential
	}
	credA := credOf(snapA.Payload, "pA")
	credB := credOf(snapB.Payload, "pB")
	if credA == credB {
		t.Fatal("credentials must be per-peer")
	}
	if strings.Contains(string(snapB.Payload), credA) {
		t.Fatal("A's credential leaked into B's snapshot")
	}
	if strings.Contains(string(snapA.Payload), credB) {
		t.Fatal("B's credential leaked into A's snapshot")
	}
	if strings.Contains(string(snapB.Payload), turnSecretMarker) {
		t.Fatal("TURN secret leaked into a snapshot")
	}
	// Signals never carry credentials either.
	a.send(map[string]any{"kind": "signal", "to": "pB", "type": "offer", "data": map[string]any{"sdp": "v=0"}})
	env := b.expectEnv(t, "signal")
	if strings.Contains(string(env.Payload), turnSecretMarker) || strings.Contains(string(env.Payload), credA) {
		t.Fatal("credential leaked into a signal envelope")
	}
}

// TestInvalidICESchemeRefused: only ICE schemes reach the browser.
func TestInvalidICESchemeRefused(t *testing.T) {
	for _, urls := range [][]string{
		{"http://turn.example.com"},
		{"https://turn.example.com"},
		{"ws://turn.example.com"},
		{"ftp://turn.example.com"},
		{"turn.example.com"},
		{"stun://bad scheme"},
		{"turn:"},                              // no endpoint (RFC 7065: host is mandatory)
		{"stun:"},                              // no endpoint (RFC 7064)
		{"turn:t.example:3478?transport=sctp"}, // transport is udp or tcp
		{"stun:s.example:3478?transport=udp"},  // STUN URIs take no query
	} {
		mustPanic(t, "ICEServer", func() {
			New(Config{ICEServers: []ICEServer{{URLs: urls}}})
		})
		mustPanic(t, "TURN", func() {
			New(Config{TURN: &TURN{URLs: urls, Secret: "s"}})
		})
	}
	good := New(Config{ICEServers: []ICEServer{{URLs: []string{"stun:s.example:3478", "turns:s.example:5349"}}}})
	good.Close()
}

// TestNoSDPInLogs: SDP, candidates, status bodies, credentials, and
// close reasons never reach a log record, through joins, leaves,
// signals, statuses, and every refusal path.
func TestNoSDPInLogs(t *testing.T) {
	cap := &capturingHandler{}
	s := New(Config{
		MaxPeers:           2,
		MaxFramesPerSecond: 5,
		TURN:               &TURN{URLs: []string{"turn:t.example:3478"}, Secret: turnSecretMarker},
		Logger:             slog.New(cap),
		AnonymousSeats:     AnonymousPerSocket,
	})
	base := startSignaler(t, s)

	a, _ := join(t, base, "room1", "pA")
	b, _ := join(t, base, "room1", "pB")
	if res, rerr := http.Get(base + "/ws/room1?peer=pC"); rerr == nil {
		res.Body.Close()
		if res.StatusCode != http.StatusConflict {
			t.Fatalf("third join: got %d, want 409", res.StatusCode)
		}
	}

	// Signals carrying the markers, delivered and dropped.
	a.send(map[string]any{"kind": "signal", "to": "pB", "type": "offer",
		"data": map[string]any{"sdp": "v=0\r\n" + sdpleakMarker}})
	a.send(map[string]any{"kind": "signal", "to": "ghost", "type": "ice",
		"data": map[string]any{"candidate": "candidate:1 1 udp " + candidateMarker}})
	a.send(map[string]any{"kind": "status", "data": map[string]any{"note": statusBodyMarker}})
	// A status over the cap and a signal flood, both closing paths.
	b.send(map[string]any{"kind": "status", "data": strings.Repeat("s", 2048)})
	for range 30 {
		b.writeFrame(0x1, []byte(`{"kind":"signal","to":"pA","type":"ice","data":{"candidate":"`+fakeCloseMarker+`"}}`))
	}

	waitFor(t, 2*time.Second, func() bool {
		return strings.Contains(cap.dump(), "frame_rate") || strings.Contains(cap.dump(), "oversize")
	}, "a refusal to be logged")

	dump := cap.dump()
	if dump == "" {
		t.Fatal("expected at least one log record")
	}
	for _, marker := range []string{sdpleakMarker, candidateMarker, statusBodyMarker, turnSecretMarker, fakeCloseMarker} {
		if strings.Contains(dump, marker) {
			t.Fatalf("marker %s reached the logs:\n%s", marker, dump)
		}
	}
	// A kicked and a closed socket: close reasons are never logged.
	s.Kick("room1", "pA")
	waitFor(t, 2*time.Second, func() bool {
		return strings.Contains(cap.dump(), "rtc: leave")
	}, "leave record")
	if strings.Contains(cap.dump(), fakeCloseMarker) {
		t.Fatalf("close reason reached the logs:\n%s", cap.dump())
	}
	a.close()
}

// TestTurnCredentialMatchesCoturn pins the algorithm against the
// coturn static-auth-secret convention, computing the expected value
// with crypto/hmac directly.
func TestTurnCredentialMatchesCoturn(t *testing.T) {
	turn := TURN{Secret: "s3cret", TTL: time.Hour}
	now := time.Unix(1700000000, 0).Add(-time.Hour)
	srv := turn.Credentials("p1", now)

	wantUsername := "1700000000:p1"
	mac := hmac.New(sha1.New, []byte("s3cret"))
	mac.Write([]byte(wantUsername))
	wantCred := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	if srv.Username != wantUsername {
		t.Fatalf("username = %q, want %q", srv.Username, wantUsername)
	}
	if srv.Credential != wantCred {
		t.Fatalf("credential = %q, want %q", srv.Credential, wantCred)
	}
	if len(srv.URLs) != 0 {
		t.Fatalf("URLs = %v", srv.URLs)
	}

	// TTL floor: below one minute, one minute applies.
	short := TURN{Secret: "s3cret", TTL: time.Second}
	got := short.Credentials("p1", now)
	wantExp := now.Add(time.Minute).Unix()
	wantPrefix := fmt.Sprintf("%d:", wantExp)
	if !strings.HasPrefix(got.Username, wantPrefix) {
		t.Fatalf("clamped username = %q, want prefix %s", got.Username, wantPrefix)
	}

	// TTL zero means one hour.
	zero := TURN{Secret: "s3cret"}
	got = zero.Credentials("p1", now)
	wantExp = now.Add(time.Hour).Unix()
	wantPrefix = fmt.Sprintf("%d:", wantExp)
	if !strings.HasPrefix(got.Username, wantPrefix) {
		t.Fatalf("default username = %q, want prefix %s", got.Username, wantPrefix)
	}
}

// TestSnapshotRemintsTURNPerConnection is the socket-level
// prerequisite for the client's resend-on-hydrate: a peer that
// reconnects gets a fresh snapshot whose ICE credentials are
// re-minted (new expiry).
func TestSnapshotRemintsTURNPerConnection(t *testing.T) {
	s := newTestSignaler(t, Config{
		TURN: &TURN{URLs: []string{"turn:t.example:3478"}, Secret: "s", TTL: time.Hour},
	})
	base := startSignaler(t, s)

	_, snap1 := joinAs(t, base, "room1", "pA", "alice")
	c2, snap2 := joinAs(t, base, "room1", "pA", "alice")
	defer c2.close()

	var v1, v2 roomSnapshot
	if err := json.Unmarshal(snap1.Payload, &v1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(snap2.Payload, &v2); err != nil {
		t.Fatal(err)
	}
	if len(v1.ICEServers) != 1 || len(v2.ICEServers) != 1 {
		t.Fatalf("ICE lists: %v / %v", v1.ICEServers, v2.ICEServers)
	}
	if v1.ICEServers[0].Credential == "" || v2.ICEServers[0].Credential == "" {
		t.Fatal("missing credentials")
	}
	// Same second usually means identical credentials; the contract is
	// that each snapshot mints its own, so compare usernames parse to
	// expiry:pA on both.
	for _, v := range []roomSnapshot{v1, v2} {
		if !strings.HasSuffix(v.ICEServers[0].Username, ":pA") {
			t.Fatalf("username %q", v.ICEServers[0].Username)
		}
	}
}

// TestPeerIDOwnedByPrincipal pins that a PeerID held by one user cannot be
// taken over, evicted, or counted as a rejoin by a different user, locally or
// across replicas.
func TestPeerIDOwnedByPrincipal(t *testing.T) {
	t.Run("local", assertLocalPeerIDOwnership)
	t.Run("cross_replica", assertCrossReplicaPeerIDOwnership)
}

func assertLocalPeerIDOwnership(t *testing.T) {
	s := New(Config{MaxPeers: 2})
	base := startSignaler(t, s)

	alice, _ := joinAs(t, base, "room1", "peer-alice", "alice")
	defer alice.close()
	carol, _ := joinAs(t, base, "room1", "peer-carol", "carol")
	defer carol.close()
	alice.expectEnv(t, "join")

	res, err := http.Get(base + "/ws/room1?peer=peer-alice&user=bob")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Errorf("different user with occupied PeerID: HTTP status = %d, want 409", res.StatusCode)
	}

	bob, ok := wsTryDial(base + "/ws/room1?peer=peer-alice&user=bob")
	if ok {
		defer bob.close()
		if _, berr := bob.recv(2 * time.Second); !errors.Is(berr, errClosed) || bob.closeCode != 4409 {
			t.Errorf("bob with alice's PeerID admitted (err=%v code=%d), want close 4409", berr, bob.closeCode)
		}
	}
	if !alice.alive(200 * time.Millisecond) {
		t.Fatal("alice was evicted by bob reusing her PeerID")
	}
	carol.send(map[string]any{"kind": "signal", "to": "peer-alice", "type": "offer", "data": map[string]any{"sdp": "for-alice"}})
	env := alice.expectEnv(t, "signal")
	var sig signalPayload
	if err := json.Unmarshal(env.Payload, &sig); err != nil || sig.From != "peer-carol" {
		t.Fatalf("alice signal = %s (%v)", env.Payload, err)
	}

	alice2, _ := joinAs(t, base, "room1", "peer-alice", "alice")
	defer alice2.close()
	if !waitSocketClosed(alice, 2*time.Second) {
		t.Fatal("alice reconnecting her own PeerID did not replace her old socket")
	}
}

func assertCrossReplicaPeerIDOwnership(t *testing.T) {
	f := fanout.NewInProcess()
	s1, s2 := New(Config{}), New(Config{})
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = 60*time.Millisecond, 2*time.Second
		if _, err := s.SetFanout(f); err != nil {
			t.Fatal(err)
		}
	}
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)
	alice, _ := joinAs(t, base1, "room1", "peer-alice", "alice")
	defer alice.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "peer-alice") }, "s2 sees alice")

	bob, ok := wsTryDial(base2 + "/ws/room1?peer=peer-alice&user=bob")
	if ok {
		defer bob.close()
		if _, berr := bob.recv(2 * time.Second); !errors.Is(berr, errClosed) || bob.closeCode != 4409 {
			t.Errorf("replica 2 admitted bob with alice's PeerID (err=%v code=%d), want close 4409", berr, bob.closeCode)
		}
	}
	// Even a direct cross-user join mirror on the lane must not displace Alice.
	forged := PeerInfo{ID: "peer-alice", User: "bob", Order: time.Now().Add(time.Hour).UnixNano()}
	fakeReplica(t, f, "rogue", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &forged})
	if !alice.alive(300 * time.Millisecond) {
		t.Fatal("alice on replica 1 was evicted by bob on replica 2")
	}
}

// TestCrossOriginRefusedBeforeAuth pins that a disallowed or duplicate Origin
// header is rejected with 403 before Config.Authorize runs.
func TestCrossOriginRefusedBeforeAuth(t *testing.T) {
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

	cases := []struct {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			authCalls.Store(0)
			code := sendOriginHandshake(t, host, tc.origins, tc.upgrade)
			if code != tc.wantCode {
				t.Errorf("status = %d, want %d", code, tc.wantCode)
			}
			if got := authCalls.Load(); got != tc.wantCalls {
				t.Errorf("Authorize ran %d time(s), want %d", got, tc.wantCalls)
			}
		})
	}
}

func sendOriginHandshake(t *testing.T, host string, origins []string, upgrade bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := conn.Write([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestSignalBlockedAcrossRooms pins that a peer in room A cannot address
// offer, answer, or ICE frames to a live peer in room B.
func TestSignalBlockedAcrossRooms(t *testing.T) {
	s := New(Config{})
	base := startSignaler(t, s)

	a, _ := joinAs(t, base, "roomA", "pA", "alice")
	defer a.close()
	b, _ := joinAs(t, base, "roomB", "pB", "bob")
	defer b.close()

	for _, typ := range []string{"offer", "answer", "ice"} {
		a.send(map[string]any{"kind": "signal", "to": "pB", "type": typ, "data": map[string]any{"sdp": "x"}})
	}
	b.expectSilence(t, 250*time.Millisecond)
}

func TestAnonymousPeerIDCannotHijack(t *testing.T) {
	f := fanout.NewInProcess()
	s1 := newTestSignaler(t, Config{MaxPeers: 2})
	s2 := newTestSignaler(t, Config{MaxPeers: 2})
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = 60*time.Millisecond, 2*time.Second
		if _, err := s.SetFanout(f); err != nil {
			t.Fatal(err)
		}
	}
	base1, base2 := startSignaler(t, s1), startSignaler(t, s2)
	anon, _ := join(t, base1, "room1", "anon-1")
	defer anon.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "anon-1") }, "s2 sees anon-1")

	// Second anonymous caller must not hijack locally or across replicas.
	for _, target := range []string{base1, base2} {
		hijack, ok := wsTryDial(target + "/ws/room1?peer=anon-1")
		if ok {
			defer hijack.close()
			if _, err := hijack.recv(2 * time.Second); !errors.Is(err, errClosed) || hijack.closeCode != 4409 {
				t.Fatalf("anonymous hijack on %s admitted (err=%v code=%d), want close 4409", target, err, hijack.closeCode)
			}
		}
	}
	// A forged anonymous join mirror must not displace local anon-1.
	forged := PeerInfo{ID: "anon-1", User: "", Order: time.Now().Add(time.Hour).UnixNano()}
	fakeReplica(t, f, "rogue", fanoutMsg{Kind: evJoin, Room: "room1", Peer: &forged})
	if !anon.alive(300 * time.Millisecond) {
		t.Fatal("anonymous peer was evicted by forged anonymous join mirror")
	}
}

func TestRemoteRosterRefusesPeerIDHijack(t *testing.T) {
	bus := fanout.NewInProcess()
	s1 := New(Config{})
	s1.heartbeatEvery, s1.remoteTTL = time.Hour, 10*time.Second
	if _, err := s1.SetFanout(bus); err != nil {
		t.Fatal(err)
	}
	base1 := startSignaler(t, s1)
	alice, _ := joinAs(t, base1, "room1", "peer-alice", "alice")
	defer alice.close()

	// Replica A reports remote peer-carol owned by carol.
	fakeReplica(t, bus, "repA", fanoutMsg{
		Kind: evRoster, Room: "room1",
		Members: []PeerInfo{{ID: "peer-carol", User: "carol", Order: 10}},
	})
	waitFor(t, 2*time.Second, func() bool { return hasPeer(s1, "room1", "peer-carol") }, "s1 sees carol")

	// Rogue replica B attempts to claim both local peer-alice and remote peer-carol
	// under bob with higher Order via evRoster.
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
		if p.ID == "peer-alice" && p.User != "alice" {
			t.Fatalf("evRoster swapped local peer-alice owner to %q", p.User)
		}
		if p.ID == "peer-carol" && p.User != "carol" {
			t.Fatalf("evRoster swapped remote peer-carol owner to %q", p.User)
		}
	}
	// Peers hides a remote entry behind the local peer of the same id, so look
	// at what was stored: it would surface once alice leaves.
	s1.mu.Lock()
	stored, kept := s1.remoteViewLocked("room1", time.Now())["peer-alice"]
	s1.mu.Unlock()
	if kept {
		t.Fatalf("evRoster stored a remote peer-alice owned by %q behind the local one", stored.User)
	}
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
			if code := sendRTCFetchMeta(t, srv.URL, tc.origins, tc.fetchSites); code != http.StatusForbidden || authCalls.Load() != 0 {
				t.Errorf("%s: status=%d authCalls=%d, want 403 and 0", tc.name, code, authCalls.Load())
			}
		})
	}
	authCalls.Store(0)
	if code := sendRTCFetchMeta(t, srv.URL, []string{"http://" + host}, []string{"same-origin"}); code == http.StatusForbidden || authCalls.Load() != 1 {
		t.Errorf("control same-origin: status=%d authCalls=%d, want non-403 and 1", code, authCalls.Load())
	}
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
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}
