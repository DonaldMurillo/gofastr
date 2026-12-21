package telemetry

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestHLLSparseDenseMergeAndEncode(t *testing.T) {
	a, b := &HLL{}, &HLL{}
	key := []byte("01234567890123456789012345678901")
	for i := range 50 {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		a.Add(h1)
	}
	// Repeat overlaps to verify idempotence.
	for i := 25; i < 300; i++ {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		b.Add(h1)
	}
	if got := a.Count(); math.Abs(float64(got-50)) > 5 {
		t.Fatalf("sparse count = %d, want ~50", got)
	}
	encA := a.Encode()
	decA := DecodeHLL(encA)
	if decA.Count() != a.Count() {
		t.Fatalf("sparse round-trip = %d, want %d", decA.Count(), a.Count())
	}
	encB := b.Encode()
	decB := DecodeHLL(encB)
	if decB.Count() != b.Count() {
		t.Fatalf("dense round-trip = %d, want %d", decB.Count(), b.Count())
	}
	decA.Merge(decB)
	if got := decA.Count(); math.Abs(float64(got-300)) > 25 {
		t.Fatalf("merged count = %d, want ~300", got)
	}
}

func TestSeenBloomDetectsNewWithoutStoringIDs(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	newCount := 0
	for i := range 200 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("u:%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
		if b.TestAndAdd(h1, h2) {
			t.Fatalf("second insert of u:%d reported as new", i)
		}
	}
	if newCount < 195 {
		t.Fatalf("newCount = %d, want ~200", newCount)
	}
}

func TestVisitorTrackerRoundTripAndNoRawIDOnDisk(t *testing.T) {
	dir := t.TempDir()
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	h1, h2 := vt.HashAccount("alice@secret.example")
	if !vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: "deadbeef12345678"}) {
		t.Fatal("first observation should be new")
	}
	if vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2}) {
		t.Fatal("second observation should not be new")
	}
	if got := vt.IssueAffected("deadbeef12345678"); got != 1 {
		t.Fatalf("IssueAffected = %d, want 1", got)
	}
	lines := vt.Take(now, true)
	if string(lines) == "" {
		t.Fatal("expected visitor line")
	}
	if contains := string(lines); contains != "" {
		for _, secret := range []string{"alice", "secret.example"} {
			if indexOf(contains, secret) >= 0 {
				t.Fatalf("visitor line leaked raw identity %q: %s", secret, contains)
			}
		}
	}
	if err := vt.Close(); err != nil {
		t.Fatal(err)
	}
	// Re-open persists the seen Bloom filter so alice is still returning.
	vt2, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt2.Close()
	h1b, h2b := vt2.HashAccount("alice@secret.example")
	if vt2.Observe(VisitorEvent{At: now, Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}) {
		t.Fatal("persisted seen filter lost previous user")
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
