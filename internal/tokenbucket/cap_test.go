package tokenbucket

import (
	"testing"
	"time"
)

func TestIdleRefillStopsAtTheBurst(t *testing.T) {
	b := New(4)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.Allow(t0)
	later := t0.Add(time.Hour)
	for i := range 8 {
		if !b.Allow(later) {
			t.Fatalf("token %d refused after an idle hour", i)
		}
	}
	if b.Allow(later) {
		t.Fatal("an idle hour refilled past the burst of 8")
	}
}
