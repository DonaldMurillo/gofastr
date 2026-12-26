package rtc

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

func TestCapEvictionKeepsRemotePeer(t *testing.T) {
	for _, tc := range []struct {
		replica   string
		wantJoin  int
		wantLeave int
	}{
		{"none", 0, 1},
		{"older", 0, 0},
		{"newer", 1, 0},
	} {
		t.Run(tc.replica, func(t *testing.T) {
			assertCapEvictionWithRemote(t, tc.replica, tc.wantJoin, tc.wantLeave)
		})
	}
}

func assertCapEvictionWithRemote(t *testing.T, replica string, wantJoin, wantLeave int) {
	t.Helper()
	bus := fanout.NewInProcess()
	signaler := newTestSignaler(t, Config{MaxSocketsPerUser: 1})
	signaler.heartbeatEvery, signaler.remoteTTL = time.Hour, time.Hour
	if _, err := signaler.SetFanout(bus); err != nil {
		t.Fatal(err)
	}
	base := startSignaler(t, signaler)
	peer, _ := joinAs(t, base, "room1", "subject", "user")
	defer peer.close()
	observer, _ := join(t, base, "room1", "observer")
	defer observer.close()
	peer.expectEnv(t, "join")
	if replica != "none" {
		order := int64(1)
		if replica == "newer" {
			order = time.Now().Add(time.Hour).UnixNano()
		}
		remote := PeerInfo{ID: "subject", User: "user", Order: order}
		fakeReplica(t, bus, "remote", fanoutMsg{Kind: evRoster, Room: "room1", Members: []PeerInfo{remote}})
		waitFor(t, 3*time.Second, func() bool { return signaler.remoteHasPeer("room1", "subject") }, "remote subject")
	}
	next, _ := joinAs(t, base, "room2", "next", "user")
	defer next.close()
	joins, leaves := joinLeaveCounts(t, collectEnvs(observer, 200*time.Millisecond))
	if joins["subject"] != wantJoin || leaves["subject"] != wantLeave {
		t.Fatalf("subject joins=%d leaves=%d; want %d/%d", joins["subject"], leaves["subject"], wantJoin, wantLeave)
	}
}
