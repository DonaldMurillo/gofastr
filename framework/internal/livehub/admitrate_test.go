package livehub

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// Admission runs no join once its context ended, a client that hung up
// or the admission deadline: the addresses still waiting are denied.
func TestAdmissionStopsOnceItsContextEnds(t *testing.T) {
	h := newTestHub(newMemStore())
	ctx, cancel := context.WithCancel(asUser("u1"))
	defer cancel()
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		cancel()
		return "member", nil
	})
	_, mb, ready := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	if n := calls.Load(); n != 1 {
		t.Fatalf("admission ran %d joins after its context ended, want 1", n)
	}
	if r := parseReady(t, ready); len(r.Denied) != MaxJoin || len(mb.gens) != 0 {
		t.Fatalf("ready %+v, mailbox %v: want every address denied", r, mb.gens)
	}
}

// Admission of a stream that closed meanwhile stops at once instead of
// running its joins again.
func TestAdmissionStopsWhenTheStreamCloses(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		h.mu.Lock()
		var open []*stream
		for s := range h.streams {
			open = append(open, s)
		}
		h.mu.Unlock()
		for _, s := range open {
			s.Close()
		}
		return "member", nil
	})
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	if n := calls.Load(); n != 1 {
		t.Fatalf("admission of a closed stream ran %d joins, want 1", n)
	}
	if len(mb.gens) != 0 {
		t.Fatalf("a closed stream joined %v", mb.gens)
	}
}

// Admission's joins are charged to the stream request's client: a busy
// page fits with room to spare, a client past its rate is refused before
// its stream takes a seat, another client is not, a stream with no
// addresses costs nothing, and the rate refills.
func TestAdmissionJoinsAreRateLimitedPerClient(t *testing.T) {
	h, now := clockedHub(t)
	full := joinQuery(projectAddrs(1, MaxJoin)...)
	for i := range admitJoinBurst / MaxJoin {
		if err := h.LimitAdmission("ip:192.0.2.1", full); err != nil {
			t.Fatalf("full stream %d of one client was refused: %v", i, err)
		}
	}
	if h.LimitAdmission("ip:192.0.2.1", full) == nil {
		t.Fatal("a client past its admission rate was admitted")
	}
	if err := h.LimitAdmission("ip:192.0.2.2", full); err != nil {
		t.Fatalf("one client's rate refused another: %v", err)
	}
	if err := h.LimitAdmission("ip:192.0.2.1", joinQuery()); err != nil {
		t.Fatalf("a stream with no addresses was charged: %v", err)
	}
	*now = now.Add(time.Second)
	if err := h.LimitAdmission("ip:192.0.2.1", full); err != nil {
		t.Fatalf("the rate did not refill: %v", err)
	}
}

// The client table is bounded: past admitClientsMax active clients the
// rest share one more rate, and a client whose rate refilled leaves the
// table to make room.
func TestAdmissionRateTableIsBounded(t *testing.T) {
	h, now := clockedHub(t)
	one := joinQuery("project/1")
	for i := range admitClientsMax + 10 {
		if err := h.LimitAdmission(fmt.Sprintf("ip:%d", i), one); err != nil {
			t.Fatalf("client %d refused: %v", i, err)
		}
	}
	if n := h.rates.size(); n > admitClientsMax {
		t.Fatalf("the table holds %d clients, bound %d", n, admitClientsMax)
	}
	full := joinQuery(projectAddrs(1, MaxJoin)...)
	refused := false
	for i := range admitJoinBurst/MaxJoin + 1 {
		refused = refused || h.LimitAdmission(fmt.Sprintf("late:%d", i), full) != nil
	}
	if !refused {
		t.Fatal("clients past the table's bound were not held to one shared rate")
	}
	*now = now.Add(time.Minute)
	if err := h.LimitAdmission("late:fresh", full); err != nil || h.rates.clients["late:fresh"] == nil {
		t.Fatalf("a full table of idle clients kept a new one out of the table: %v", err)
	}
	if n := h.rates.size(); n > admitClientsMax {
		t.Fatalf("the table holds %d clients, bound %d", n, admitClientsMax)
	}
}
