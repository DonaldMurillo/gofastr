package rtc

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

// Detaching the fanout forgot the peers on the other replicas without telling
// the local ones: the browsers here went on listing them, and nothing later
// could correct it, since the replica no longer hears that they left.
func TestDetachTellsBothSidesTheOthersLeft(t *testing.T) {
	bus := fanout.NewInProcess()
	s1, s2 := newTestSignaler(t, Config{}), newTestSignaler(t, Config{})
	stop, err := s1.SetFanout(bus)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.SetFanout(bus); err != nil {
		t.Fatal(err)
	}
	a, _ := join(t, startSignaler(t, s1), "room1", "pA")
	defer a.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s2, "room1", "pA") }, "S2 sees pA")
	b, _ := join(t, startSignaler(t, s2), "room1", "pB")
	defer b.close()
	waitFor(t, 3*time.Second, func() bool { return hasPeer(s1, "room1", "pB") }, "S1 sees pB")

	stop()
	for name, c := range map[string]struct {
		client *wsClient
		other  string
	}{"the detached replica": {a, "pB"}, "the other replica": {b, "pA"}} {
		if got := nextLeave(t, c.client); got != c.other {
			t.Errorf("a client of %s was told that %q left, want %s", name, got, c.other)
		}
	}
}

// nextLeave is the peer named by the next leave c is sent, or "" when none
// comes.
func nextLeave(t *testing.T, c *wsClient) string {
	t.Helper()
	for {
		env, err := c.recvEnv(3 * time.Second)
		if err != nil {
			return ""
		}
		if _, leaves := joinLeaveCounts(t, []wireEnvelope{env}); len(leaves) > 0 {
			return slices.Sorted(maps.Keys(leaves))[0]
		}
	}
}
