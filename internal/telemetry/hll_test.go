package telemetry

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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

func TestTriageStoreErrorsAndBounds(t *testing.T) {
	dir := t.TempDir()
	// Corrupt JSON must fail OpenTriage rather than silently wiping state.
	if err := os.WriteFile(filepath.Join(dir, triageFile), []byte(`{not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(dir); err == nil {
		t.Fatal("OpenTriage accepted corrupt JSON")
	}
	// Invalid status/ID inside triage.json must fail OpenTriage.
	if err := os.WriteFile(filepath.Join(dir, triageFile), []byte(`{"not-hex":{"status":"resolved"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(dir); err == nil {
		t.Fatal("OpenTriage accepted invalid triage entry")
	}
	if err := os.WriteFile(filepath.Join(dir, triageFile), []byte(`null`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(dir); err == nil {
		t.Fatal("OpenTriage accepted JSON null")
	}
	_ = os.Remove(filepath.Join(dir, triageFile))
	ts, err := OpenTriage(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	if err := ts.Set("bad-id", IssueResolved, "v1", 0, time.Now()); err == nil {
		t.Fatal("Set accepted non-hex issue ID")
	}
}

func TestVisitorFilesHonorConfiguredRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	oldDay := now.Add(-10 * 24 * time.Hour)
	oldName := dayBase(KindVisitors, oldDay) + extPlain
	if err := os.WriteFile(filepath.Join(dir, oldName), []byte(`{"time":"2026-06-10T00:00:00Z","arrivals":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(Config{Dir: dir, Retention: 3 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.now = func() time.Time { return now }
	if err := w.prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); !os.IsNotExist(err) {
		t.Fatalf("visitor file older than configured 3d retention survived Prune: err=%v", err)
	}
}
