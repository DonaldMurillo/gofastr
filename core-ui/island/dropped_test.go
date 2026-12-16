package island

import (
	"fmt"
	"testing"
)

// TestManager_DroppedUpdatesCounter pins I3: an update the mailbox cannot
// hold increments DroppedUpdates, so the loss is observable. Repeated
// updates to one island replace each other and never count as drops.
func TestManager_DroppedUpdatesCounter(t *testing.T) {
	m := NewManager()
	mb, cancel, err := m.connect("s1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	for i := range 3 * maxIslandSlots {
		m.PushUpdate(IslandUpdate{IslandID: "same", HTML: fmt.Sprint(i)}, "s1")
	}
	if got := m.DroppedUpdates(); got != 0 {
		t.Fatalf("updates to one island replace each other, got %d drops", got)
	}
	for i := 1; i < maxIslandSlots; i++ {
		m.PushUpdate(IslandUpdate{IslandID: fmt.Sprint("i", i), HTML: "x"}, "s1")
	}
	if got := m.DroppedUpdates(); got != 0 {
		t.Fatalf("no drops expected within %d islands, got %d", maxIslandSlots, got)
	}

	m.PushUpdate(IslandUpdate{IslandID: "one-too-many", HTML: "x"}, "s1")
	if got := m.DroppedUpdates(); got != 1 {
		t.Errorf("DroppedUpdates = %d, want 1", got)
	}
	frames := mb.drain()
	if len(frames) != maxIslandSlots {
		t.Fatalf("drained %d frames, want %d", len(frames), maxIslandSlots)
	}
	if frames[0].data != islandJSON("same", fmt.Sprint(3*maxIslandSlots-1)) {
		t.Errorf("first frame = %s, want the latest content of island same", frames[0].data)
	}
}
