package rtc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
)

// registerWithoutConnecting stops pB between registerPeer and Connect, a
// gap in which its socket is up and a signal to it goes nowhere. The
// returned func finishes the join as serve does.
func registerWithoutConnecting(t *testing.T, s *Signaler) (*wsClient, func()) {
	t.Helper()
	conns := make(chan *stream.WebSocketConn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := stream.Upgrade(w, r, stream.WSConfig{})
		if err != nil {
			t.Errorf("upgrade: %v", err)
		}
		conns <- conn
	}))
	t.Cleanup(srv.Close)
	b := wsDial(t, srv.URL+"/ws/room1")
	t.Cleanup(b.close)
	p := &roomPeer{info: PeerInfo{ID: "pB", Order: nextMonotonicOrder(time.Now().UnixNano())}, conn: <-conns}
	pB := Join{Room: "room1", PeerID: "pB"}
	rm, _, _, reason := s.registerPeer(pB, p)
	if rm == nil {
		t.Fatalf("pB was refused: %s", reason)
	}
	return b, func() {
		rm.channel.Connect("pB", p.conn)
		s.announceJoin(pB, rm, p)
	}
}

func peerIDs(peers []PeerInfo) []string {
	var ids []string
	for _, p := range peers {
		ids = append(ids, p.ID)
	}
	return ids
}

// A peer that sees another in its first snapshot offers to it at once.
// An offer sent before the other can receive is lost, and then both sides
// wait for good.
func TestSnapshotListsOnlyPeersThatCanReceive(t *testing.T) {
	s := newTestSignaler(t, Config{})
	base := startSignaler(t, s)
	b, connect := registerWithoutConnecting(t, s)

	c, env := join(t, base, "room1", "pC")
	defer c.close()
	var snap roomSnapshot
	if err := json.Unmarshal(env.Payload, &snap); err != nil {
		t.Fatal(err)
	}
	offer := func() {
		c.send(map[string]any{"kind": "signal", "to": "pB", "type": "offer", "data": map[string]any{"sdp": "v=0"}})
	}
	early := slices.Contains(peerIDs(snap.Peers), "pB")
	if early {
		offer()
		c.send(map[string]any{"kind": "status", "data": map[string]any{"sent": true}})
		waitFor(t, 5*time.Second, func() bool {
			return slices.ContainsFunc(s.Peers("room1"), func(p PeerInfo) bool { return p.ID == "pC" && p.Status != nil })
		}, "the server to read pC's offer")
	}
	connect()
	if !early {
		c.expectEnv(t, "join")
		offer()
	}
	b.expectEnv(t, "snapshot")
	if env, err := b.recvEnv(2 * time.Second); err != nil || env.Type != "signal" {
		t.Fatalf("pB got %q (%v), want pC's offer; pC's snapshot listed %v", env.Type, err, peerIDs(snap.Peers))
	}
}

// Another replica learns of a peer from the roster too, and its members
// offer to every peer they are told of.
func TestRosterNamesOnlyPeersThatCanReceive(t *testing.T) {
	base1, _, s1, s2 := twoReplicas(t, func() Config { return Config{} })
	_, connect := registerWithoutConnecting(t, s1)

	a, _ := join(t, base1, "room1", "pA") // its roster follows on the same lane
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	s1.mu.Lock()
	s1.broadcastRosterLocked("room1")
	s1.mu.Unlock()
	d, _ := join(t, base1, "room1", "pD")
	defer d.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pD") }, "S2 sees pD")
	if hasPeer(s2, "room1", "pB") {
		t.Fatal("S2 lists pB, which cannot receive a signal yet")
	}
	connect()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pB") }, "S2 sees pB")
}
