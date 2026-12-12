package store

import (
	"context"
	"testing"
)

func TestSnapshotValuesIsolatesWritesAndReferenceMutations(t *testing.T) {
	ns := New("snaptest")
	strSlice := ns.String("name", "")
	mapSlice := JSON(ns, "meta", map[string]any(nil))
	listSlice := JSON(ns, "items", []any(nil))

	live := WithValues(context.Background())
	strSlice.Seed(live, "Alice")
	mapSlice.Seed(live, map[string]any{"role": "admin"})
	listSlice.Seed(live, []any{"a", "b"})

	snap := SnapshotValues(live)
	if got := strSlice.resolve(snap); got != "Alice" {
		t.Fatalf("snap string = %q, want Alice", got)
	}
	strSlice.Seed(snap, "Bob")
	if got := strSlice.resolve(live); got != "Alice" {
		t.Errorf("live string mutated to %q after snap.Seed", got)
	}

	snapMap := mapSlice.resolve(snap)
	snapMap["role"] = "guest"
	if got := mapSlice.resolve(live)["role"]; got != "admin" {
		t.Errorf("live map mutated to %v through snapshot", got)
	}

	snapList := listSlice.resolve(snap)
	snapList[0] = "z"
	if got := listSlice.resolve(live)[0]; got != "a" {
		t.Errorf("live list mutated to %v through snapshot", got)
	}
}
