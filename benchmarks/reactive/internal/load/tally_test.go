package load

import (
	"testing"
	"time"
)

func TestArrival(t *testing.T) {
	t0 := time.Unix(0, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	c := &client{receipts: []receipt{
		{at: at(1), island: "row-7", causeID: 7, causeV: 2, version: 2},
		// Another row's write re-rendered row 7 at version 3 before row
		// 7's own push for version 3 arrived.
		{at: at(2), island: "row-7", causeID: 9, causeV: 4, version: 3},
		{at: at(3), island: "row-7", causeID: 7, causeV: 3, version: 3},
		// Version 4 never arrived on its own: 5 stood in for it.
		{at: at(4), island: "row-7", causeID: 7, causeV: 5, version: 5},
		{at: at(5), island: "row-8", causeID: 8, causeV: 9, version: 9},
	}}
	cases := []struct {
		v      int
		at     int // 0: no arrival
		seen   bool
		reason string
	}{
		{2, 1, true, "its own push"},
		{3, 2, true, "the first arrival at its version, whatever caused it"},
		{4, 4, false, "superseded by version 5"},
		{6, 0, false, "nothing that new arrived"},
		{1, 1, false, "a newer version arrived, never this one"},
	}
	for _, tc := range cases {
		rc, seen := c.arrival("row-7", tc.v)
		switch {
		case tc.at == 0 && rc != nil:
			t.Errorf("v%d (%s): arrival at %v, want none", tc.v, tc.reason, rc.at.Sub(t0))
		case tc.at != 0 && (rc == nil || !rc.at.Equal(at(tc.at))):
			t.Errorf("v%d (%s): arrival %+v, want at %dms", tc.v, tc.reason, rc, tc.at)
		case seen != tc.seen:
			t.Errorf("v%d (%s): seen %v, want %v", tc.v, tc.reason, seen, tc.seen)
		}
	}
}
