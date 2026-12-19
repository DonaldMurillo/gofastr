package livehub

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// When one tenant's checks overflow the envelope, only that tenant's
// checks become a check of the whole tenant, in the batch and on the
// lane. Another tenant keeps its user check, a later check of that
// tenant in the same transaction stays a user check too, and its other
// streams get the reset but no explicit recheck.
func TestOnlyTheOverflowingTenantsChecksWiden(t *testing.T) {
	h, c := projectHub(t, nil)
	_, named, _ := admit(t, h, inTenant(asUser("u5"), "t2"), "project/1")
	_, other, _ := admit(t, h, inTenant(asUser("u7"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	if err := h.RecheckUser(inTenant(ctx, "t2"), "u5"); err != nil {
		t.Fatal(err)
	}
	for i := range 6000 {
		if err := h.RecheckAddress(inTenant(ctx, "t1"), c, map[string]string{"id": itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.RecheckUser(inTenant(ctx, "t2"), "u6"); err != nil {
		t.Fatal(err)
	}
	checkOnlyT1Widened(t, "the batch", h.batchOn(mustQueue(t, ctx)).groups)
	q.RunAfterCommit()
	if got := named.takeChecks(); !slices.ContainsFunc(got, func(c fakeCheck) bool { return c.then == liveseam.ThenRecheck }) {
		t.Fatalf("u5's stream got checks %+v, want its explicit recheck", got)
	}
	if got := other.takeChecks(); slices.ContainsFunc(got, func(c fakeCheck) bool { return c.then == liveseam.ThenRecheck }) {
		t.Fatalf("u7's stream got checks %+v, want only its tenant's reset", got)
	}

	t1 := &group{T: "t1", Check: &wireCheck{}}
	for i := range 6000 {
		t1.Check.Addrs = append(t1.Check.Addrs, fmt.Sprintf("project/%d", i))
	}
	t2 := &group{T: "t2", Check: &wireCheck{Users: []string{"u5", "u6"}}}
	body, err := fitEnvelope(envelope{Ver: envelopeVersion, Seq: 1, Commit: "x", By: []*group{t1, t2}})
	var env envelope
	if err != nil || len(body) > MaxEnvelope || json.Unmarshal(body, &env) != nil {
		t.Fatalf("the lane carried %d bytes, want at most %d: %v", len(body), MaxEnvelope, err)
	}
	checkOnlyT1Widened(t, "the lane", env.By)
}

// checkOnlyT1Widened fails t unless groups are a reset of t1 checking
// all of it and a reset of t2 checking users u5 and u6.
func checkOnlyT1Widened(t *testing.T, where string, groups []*group) {
	t.Helper()
	if len(groups) != 2 {
		t.Fatalf("%s: %d groups, want t1's and t2's", where, len(groups))
	}
	for _, g := range groups {
		if !g.R || g.A || g.Check == nil {
			t.Fatalf("%s: group %q reset %v every tenant %v check %+v, want a reset of its tenant with a check", where, g.T, g.R, g.A, g.Check)
		}
		switch g.T {
		case "t1":
			if !g.Check.All {
				t.Fatalf("%s: t1's check %+v, want all of t1", where, g.Check)
			}
		case "t2":
			if g.Check.All || !slices.Equal(g.Check.Users, []string{"u5", "u6"}) {
				t.Fatalf("%s: t2's check %+v, want users u5 and u6 only", where, g.Check)
			}
		default:
			t.Fatalf("%s: a group of tenant %q", where, g.T)
		}
	}
}
