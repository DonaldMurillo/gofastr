package telemetry

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
	w, err := newWriter(Config{Dir: dir, Retention: 3 * 24 * time.Hour}, func() time.Time { return now }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); !os.IsNotExist(err) {
		t.Fatalf("visitor file older than configured 3d retention survived Prune: err=%v", err)
	}
}

func TestVisitorSnapshotConcurrentObserveNoRace(t *testing.T) {
	dir := t.TempDir()
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC().Truncate(time.Minute)
	issueA := "deadbeef00000001"
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			h1, h2 := vt.HashAccount(fmt.Sprintf("user-%d", i%250))
			vt.Observe(VisitorEvent{At: now, Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: issueA})
		}
	}()
	for range 40 {
		if _, _, err := store.Visitors(now.Add(-time.Minute), now.Add(2*time.Minute), time.Minute, vt); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("Visitors: %v", err)
		}
		if _, err := store.IssuesAffected(now.Add(-time.Minute), now.Add(2*time.Minute), []string{issueA}, vt); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("IssuesAffected: %v", err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestSameMinuteRestartAndHistoricalIssueAffected(t *testing.T) {
	dir := t.TempDir()
	t1 := time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	t2 := time.Date(2026, 6, 20, 12, 0, 40, 0, time.UTC)
	tLater := time.Date(2026, 6, 20, 12, 5, 10, 0, time.UTC)
	issueA, issueB := "aaaa000000000001", "bbbb000000000002"

	w, err := newWriter(Config{Dir: dir}, func() time.Time { return t1 }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	vt1, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Deterministic hashes with distinct HLL register indices (top 10 bits) so
	// the test never flakes on a random 1/1024 register collision.
	h1, h2 := uint64(1)<<54|1, uint64(101)
	vt1.Observe(VisitorEvent{At: t1, Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: issueA})
	if err := w.FlushVisitors(vt1, true); err != nil {
		t.Fatal(err)
	}
	_ = vt1.Close()

	// Process restarts inside the SAME minute and records a second distinct user.
	vt2, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt2.Close()
	h3, h4 := uint64(2)<<54|1, uint64(202)
	vt2.Observe(VisitorEvent{At: t2, Kind: VisitorAccount, Hash1: h3, Hash2: h4, Failed: true, IssueID: issueA})
	h5, h6 := uint64(3)<<54|1, uint64(303)
	vt2.Observe(VisitorEvent{At: tLater, Kind: VisitorAccount, Hash1: h5, Hash2: h6, Failed: true, IssueID: issueB})

	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Same-minute restart must merge both persisted and live users (2, not 1).
	counts, err := store.IssuesAffected(time.Time{}, t2.Add(time.Minute), []string{issueA, issueB}, vt2)
	if err != nil {
		t.Fatalf("IssuesAffected: %v", err)
	}
	if counts[issueA] != 2 {
		t.Fatalf("same-minute restart IssueA affected = %d, want 2", counts[issueA])
	}
	if counts[issueB] != 0 {
		t.Fatalf("until bound leaked later IssueB = %d, want 0", counts[issueB])
	}
	// All-time open bounds with nil live tracker must still read persisted files.
	persisted, err := store.IssuesAffected(time.Time{}, time.Time{}, []string{issueA}, nil)
	if err != nil {
		t.Fatalf("persisted IssuesAffected: %v", err)
	}
	if persisted[issueA] != 1 {
		t.Fatalf("persisted all-time IssueA = %d, want 1", persisted[issueA])
	}

	// Same-minute restart on StatsWithLive must also sum persisted + live.
	r1 := NewRollup()
	r1.ObserveStatus(t1, "GET /x", 200, 10*time.Millisecond, false, false)
	if err := w.FlushStats(r1, true); err != nil {
		t.Fatal(err)
	}
	r2 := NewRollup()
	r2.ObserveStatus(t2, "GET /x", 200, 10*time.Millisecond, false, false)
	st, err := store.StatsWithLive(StatsQuery{From: t1.Truncate(time.Minute), To: t1.Add(2 * time.Minute), Step: time.Minute}, r2)
	if err != nil {
		t.Fatalf("StatsWithLive: %v", err)
	}
	if st.Total.N != 2 {
		t.Fatalf("same-minute restart StatsWithLive Total.N = %d, want 2", st.Total.N)
	}
}

func TestTriageEmptyFileAndByteLimitEviction(t *testing.T) {
	emptyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyDir, triageFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(emptyDir); err == nil {
		t.Fatal("OpenTriage accepted zero-byte truncated triage.json")
	}

	dir := t.TempDir()
	ts, err := OpenTriage(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	base := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	rel := "release-2026-06-20"
	// Insert >1704 entries with release strings so JSON crosses maxTriageBytes before maxTriageEntries.
	for i := range 1850 {
		id := fmt.Sprintf("%016x", i+1)
		if err := ts.Set(id, IssueResolved, rel, 0, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("Set(%d) failed instead of evicting oldest: %v", i, err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, triageFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxTriageBytes {
		t.Fatalf("triage.json size = %d, exceeds %d", info.Size(), maxTriageBytes)
	}
	if got := ts.EffectiveStatus(fmt.Sprintf("%016x", 1850), time.Time{}, base); got != IssueResolved {
		t.Fatalf("newest entry status = %q, want resolved", got)
	}
	// Very long release strings are capped so they cannot blow the file budget.
	if err := ts.Set(fmt.Sprintf("%016x", 9999), IssueResolved, strings.Repeat("r", 500), 0, base.Add(time.Hour)); err != nil {
		t.Fatalf("Set with long release failed: %v", err)
	}
}

func TestIssuesAffectedPropagatesScanErrorAndFIFOTraceBindings(t *testing.T) {
	dir := t.TempDir()
	// Corrupt sealed index must return an error instead of silently returning 0.
	day := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(dir, dayBase(KindVisitors, day)+extIndex), []byte("corrupt-index"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.IssuesAffected(day, day.Add(24*time.Hour), []string{"deadbeef00000001"}, nil); err == nil {
		t.Fatal("IssuesAffected silently ignored corrupt sealed index")
	}

	// FIFO trace binding eviction drops only the oldest entries, keeping pre-overflow survivors.
	vt, err := NewVisitorTracker(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	for i := range maxTraceBindings + 2 {
		tid := fmt.Sprintf("%032x", i+1)
		sid := fmt.Sprintf("%016x", i+1)
		vt.BindTrace(tid, sid, VisitorAccount, uint64(i+1)<<54|1)
	}
	now := time.Now().UTC()
	issueID := "feedface00000001"
	vt.ObserveTraceIssue(now, fmt.Sprintf("%032x", 1), fmt.Sprintf("%016x", 1), issueID) // evicted oldest
	if got := vt.IssueAffected(issueID); got != 0 {
		t.Fatalf("evicted oldest trace binding still active: got %d, want 0", got)
	}
	// Pre-overflow entry #3 (neither evicted nor newly inserted after overflow) must survive.
	vt.ObserveTraceIssue(now, fmt.Sprintf("%032x", 3), fmt.Sprintf("%016x", 3), issueID)
	if got := vt.IssueAffected(issueID); got != 1 {
		t.Fatalf("pre-overflow trace binding #3 lost during eviction: got %d, want 1", got)
	}
	vt.ObserveTraceIssue(now, fmt.Sprintf("%032x", maxTraceBindings+2), fmt.Sprintf("%016x", maxTraceBindings+2), issueID)
	if got := vt.IssueAffected(issueID); got != 2 {
		t.Fatalf("newest trace binding lost during eviction: got %d, want 2", got)
	}
	// Overlapping root spans sharing a trace ID are isolated by span ID.
	sharedTrace := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	isoIssue := "dead000000000099"
	vt.BindTrace(sharedTrace, "1111111111111111", VisitorAccount, uint64(99)<<54|1)
	vt.ObserveTraceIssue(now, sharedTrace, "2222222222222222", isoIssue) // different root span
	if got := vt.IssueAffected(isoIssue); got != 0 {
		t.Fatalf("overlapping root span inherited visitor from sibling span: got %d, want 0", got)
	}
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", "") // clean completion clears binding
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", isoIssue)
	if got := vt.IssueAffected(isoIssue); got != 0 {
		t.Fatalf("completed span binding was not cleared: got %d, want 0", got)
	}
}

func TestMidnightFlushPreservesOriginalMinuteAndOverlapBounds(t *testing.T) {
	dir := t.TempDir()
	midnight := time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC)
	u1At := midnight.Add(-50 * time.Second) // 23:59:10
	u2At := midnight.Add(-10 * time.Second) // 23:59:50
	flushAt := midnight.Add(5 * time.Second)
	issueID := "cafe000000000001"

	w, err := newWriter(Config{Dir: dir}, func() time.Time { return flushAt }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	vt.Observe(VisitorEvent{At: u1At, Kind: VisitorAccount, Hash1: uint64(1)<<54 | 1, Hash2: 11, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: u2At, Kind: VisitorAccount, Hash1: uint64(2)<<54 | 1, Hash2: 22, Failed: true, IssueID: issueID})
	if err := w.FlushVisitors(vt, false); err != nil {
		t.Fatal(err)
	}

	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Before midnight (yesterday's day) must still include the 23:59 minute after flush.
	if got, err := store.IssueAffected(midnight.Add(-24*time.Hour), midnight, issueID, vt); err != nil || got != 2 {
		t.Fatalf("before midnight after flush = (%d, %v), want (2, nil)", got, err)
	}
	// Following day's first minute must NOT inherit yesterday's 23:59 minute.
	if got, err := store.IssueAffected(midnight, midnight.Add(time.Minute), issueID, vt); err != nil || got != 0 {
		t.Fatalf("following day first minute = (%d, %v), want (0, nil)", got, err)
	}
	// Partial-minute lower bound [23:59:30, 00:00:00) overlaps the 23:59 minute bucket.
	if got, err := store.IssueAffected(midnight.Add(-30*time.Second), midnight, issueID, vt); err != nil || got != 2 {
		t.Fatalf("partial-minute overlap [23:59:30, 00:00:00) = (%d, %v), want (2, nil)", got, err)
	}
	// Partial-minute upper bound [0, 23:59:30) also overlaps the 23:59 minute bucket after flush.
	if got, err := store.IssueAffected(time.Time{}, midnight.Add(-30*time.Second), issueID, vt); err != nil || got != 2 {
		t.Fatalf("partial-minute overlap [0, 23:59:30) = (%d, %v), want (2, nil)", got, err)
	}
}

func TestActiveNowIncludesOverlappingFirstMinute(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 6, 20, 12, 0, 50, 0, time.UTC)
	queryTo := time.Date(2026, 6, 20, 12, 5, 30, 0, time.UTC) // 5m ago is 12:00:30, inside bucket 12:00

	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(7)<<54 | 1, Hash2: 77})

	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	sum, _, err := store.Visitors(queryTo.Add(-time.Hour), queryTo, time.Minute, vt)
	if err != nil {
		t.Fatal(err)
	}
	if sum.ActiveNow != 1 {
		t.Fatalf("ActiveNow at 12:05:30 for event at 12:00:50 = %d, want 1", sum.ActiveNow)
	}
}

func TestVisitorFlushFailureRetainsMinutesAndRollupBounds(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(5)<<54 | 1, Hash2: 55})

	// Failed flush retains staged minutes for readers and next retry.
	boom := errors.New("disk unavailable")
	if err := vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Flush error = %v, want boom", err)
	}
	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sum, _, err := store.Visitors(t0.Add(-time.Minute), t0.Add(2*time.Minute), time.Minute, vt)
	if err != nil || sum.Accounts != 1 || sum.NewAccounts != 1 {
		t.Fatalf("after failed flush, Visitors = (%+v, %v), want Accounts=1 NewAccounts=1", sum, err)
	}
	var written []byte
	if err := vt.Flush(t0.Add(2*time.Minute), false, func(b []byte) error { written = append(written, b...); return nil }); err != nil {
		t.Fatalf("retry Flush: %v", err)
	}
	if len(written) == 0 {
		t.Fatal("retry Flush wrote nothing; staged minutes were lost")
	}

	// Rollup status 599 counts as 5xx, 600 does not.
	r := NewRollup()
	r.ObserveStatus(t0, "GET /a", 599, time.Millisecond, true, false)
	r.ObserveStatus(t0, "GET /a", 600, time.Millisecond, true, false)
	st, err := store.StatsWithLive(StatsQuery{From: t0.Truncate(time.Minute), To: t0.Add(2 * time.Minute), Step: time.Minute}, r)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total.S5xx != 1 {
		t.Fatalf("S5xx for statuses 599 and 600 = %d, want 1", st.Total.S5xx)
	}
}

func TestVisitorBloomOnlyPersistsAfterWrite(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := vt.HashAccount("unflushed-user")
	if !vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: h1, Hash2: h2}) {
		t.Fatal("first observation should be new")
	}
	if err := vt.Flush(t0.Add(20*time.Second), false, func([]byte) error { return nil }); err != nil {
		t.Fatalf("empty Flush: %v", err)
	}
	boom := errors.New("write failed")
	if err := vt.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("final Flush = %v, want boom", err)
	}
	if err := vt.Close(); err != nil {
		t.Fatal(err)
	}
	vt2, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt2.Close()
	h1b, h2b := vt2.HashAccount("unflushed-user")
	if !vt2.Observe(VisitorEvent{At: t0.Add(5 * time.Minute), Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}) {
		t.Fatal("account whose minute never persisted was marked returning in Bloom")
	}
}

func TestVisitorDelayedMidnightRetry(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	now := t0
	w, err := newWriter(Config{Dir: dir}, func() time.Time { return now }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	issueID := "1234567890abcdef"
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(3)<<54 | 1, Hash2: 31, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: t0.Add(30 * time.Second), Kind: VisitorAccount, Hash1: uint64(9)<<54 | 2, Hash2: 92, Failed: true, IssueID: issueID})
	boom := errors.New("write failed")
	if err := vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("expected failed flush, got %v", err)
	}
	now = time.Date(2026, 6, 22, 3, 0, 0, 0, time.UTC)
	if err := w.FlushVisitors(vt, false); err != nil {
		t.Fatalf("delayed FlushVisitors: %v", err)
	}

	store, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	day1Min := time.Date(2026, 6, 20, 23, 59, 0, 0, time.UTC)
	day2Midnight := time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC)
	sum, _, err := store.Visitors(day1Min, day2Midnight, time.Minute, nil)
	if err != nil || sum.Accounts != 2 || sum.NewAccounts != 2 || sum.Affected != 2 {
		t.Fatalf("delayed retry original minute = (%+v, %v), want acct=2 new=2 aff=2", sum, err)
	}
	if aff, err := store.IssueAffected(day1Min, day2Midnight, issueID, nil); err != nil || aff != 2 {
		t.Fatalf("delayed retry IssueAffected = (%d, %v), want 2", aff, err)
	}
}

func TestCollectorPreservesFailedStepCountPastOverflowLimit(t *testing.T) {
	var kept []Trace
	c, err := NewCollector(Config{Dir: t.TempDir(), SampleRate: 1}, func(tr Trace) error {
		kept = append(kept, tr)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	traceID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rootID := "1111111111111111"
	const totalFailed = 577
	for i := range totalFailed {
		c.SpanEnded(SpanEnd{
			TraceID: traceID,
			Span:    Span{SpanID: fmt.Sprintf("%016x", i+2), ParentID: rootID, Name: "db.query", Dur: time.Millisecond, Error: true},
			Start:   t0,
			Error:   true,
			Err:     "boom",
		})
	}
	c.SpanEnded(SpanEnd{
		TraceID: traceID,
		Span:    Span{SpanID: rootID, Name: "GET /many-fail", Dur: 10 * time.Millisecond, Error: true},
		Start:   t0,
		Route:   "GET /many-fail",
		Status:  500,
		Root:    true,
		Error:   true,
	})
	if len(kept) != 1 || kept[0].FailedSteps != totalFailed {
		t.Fatalf("kept=%d FailedSteps=%d, want 1 trace with %d failed steps", len(kept), kept[0].FailedSteps, totalFailed)
	}
}

func TestSeenBloomScalesPast100kAccounts(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		b.TestAndAdd(h1, h2)
	}
	// Replaying the same 100k accounts on day 2 must not recount them as new.
	recounted := 0
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			recounted++
		}
	}
	if recounted != 0 {
		t.Fatalf("day-2 replay recounted %d of 100k returning accounts as new, want 0", recounted)
	}
	// New accounts 100k..200k still register cleanly (>90%).
	newCount := 0
	for i := 100_000; i < 200_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
	}
	if newCount < 90_000 {
		t.Fatalf("new accounts in 100k..200k = %d, want >= 90000 (sliding Bloom saturated)", newCount)
	}
}

func TestSeenBloomPrevGenAndLoadRecount(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	sh1, sh2 := hmacPair(key, "acct", "sentinel-user")
	if !b.TestAndAdd(sh1, sh2) {
		t.Fatal("sentinel should start new")
	}
	for i := 0; b.activeBits > 0 && i < 300_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("fill-%d", i))
		b.TestAndAdd(h1, h2)
	}
	if b.activeBits != 0 {
		t.Fatal("filter did not rotate active -> prev")
	}
	if isNew, promoted := b.Touch(sh1, sh2); isNew || !promoted {
		t.Fatalf("sentinel in prev: isNew=%v promoted=%v, want false, true", isNew, promoted)
	}

	var nearlyFull SeenBloom
	for i := 0; nearlyFull.activeBits < bloomRotateBits-200; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("nf-%d", i))
		nearlyFull.TestAndAdd(h1, h2)
	}
	beforeBits := nearlyFull.activeBits
	var reloaded SeenBloom
	reloaded.Load(nearlyFull.Bytes())
	if reloaded.activeBits != beforeBits {
		t.Fatalf("reloaded activeBits = %d, want %d", reloaded.activeBits, beforeBits)
	}
	rotated := false
	for i := range 5000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("push-%d", i))
		reloaded.TestAndAdd(h1, h2)
		if reloaded.activeBits < beforeBits {
			rotated = true
			break
		}
	}
	if !rotated {
		t.Fatal("reloaded SeenBloom did not rotate past 40% fill (activeBits not recounted on Load)")
	}
}

func TestSeenBloomPromotesRegularsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	vt1, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	rh1, rh2 := vt1.HashAccount("regular-1")
	t0 := time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)
	vt1.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: rh1, Hash2: rh2})
	// Flush minute t0 BEFORE rotating active -> prev so only the subsequent
	// returning visit (promoted=true, isNew=false) can re-populate persisted active.
	if err := vt1.Flush(t0.Add(time.Minute), true, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	vt1.mu.Lock()
	vt1.seen.prev = vt1.seen.active
	clear(vt1.seen.active[:])
	vt1.seen.activeBits = 0
	vt1.persistedSeen.prev = vt1.persistedSeen.active
	clear(vt1.persistedSeen.active[:])
	vt1.persistedSeen.activeBits = 0
	vt1.persistedDirty = true
	vt1.mu.Unlock()
	if vt1.Observe(VisitorEvent{At: t0.Add(time.Minute), Kind: VisitorAccount, Hash1: rh1, Hash2: rh2}) {
		t.Fatal("regular-1 in prev was counted as new")
	}
	if err := vt1.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := vt1.Close(); err != nil {
		t.Fatal(err)
	}
	vt2, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt2.Close()
	vt2.mu.Lock()
	clear(vt2.seen.prev[:])
	vt2.mu.Unlock()
	rh1b, rh2b := vt2.HashAccount("regular-1")
	if vt2.Observe(VisitorEvent{At: t0.Add(3 * time.Minute), Kind: VisitorAccount, Hash1: rh1b, Hash2: rh2b}) {
		t.Fatal("regular-1 was not promoted into persisted active generation before restart")
	}
}

func TestVisitorTrackerRecoversBadKeyAndDeduplicatesDailyAnon(t *testing.T) {
	// 1. Short/corrupt key is quarantined to telemetry.key.corrupt.* and regenerated.
	dir1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir1, visitorKeyFile), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	vt1, warn1, err := NewVisitorTrackerRecover(dir1)
	if err != nil || vt1 == nil || warn1 == "" {
		t.Fatalf("short key recovery = (%v, %q, %v), want tracker + warning", vt1, warn1, err)
	}
	_ = vt1.Close()
	backups, err := filepath.Glob(filepath.Join(dir1, visitorKeyFile+".corrupt.*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 corrupt key backup, got %v (err=%v)", backups, err)
	}
	if raw, err := os.ReadFile(backups[0]); err != nil || string(raw) != "short" {
		t.Fatalf("corrupt key backup content = %q (err=%v), want %q", raw, err, "short")
	}

	// 2. Directory at telemetry.key path warns "unreadable" and falls back to ephemeral RAM key.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, visitorKeyFile), 0o700); err != nil {
		t.Fatal(err)
	}
	vt2, warn2, err := NewVisitorTrackerRecover(dir2)
	if err != nil || vt2 == nil || !strings.Contains(warn2, "unreadable") {
		t.Fatalf("dir key recovery = (%v, %q, %v), want tracker + unreadable warning", vt2, warn2, err)
	}
	defer vt2.Close()

	// 3. Repeat anonymous visits without cookie count as 1 new user and 5 arrivals.
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	h1, h2 := vt2.HashAnonymous(now, "198.51.100.7|Mozilla/5.0")
	for i := range 5 {
		vt2.Observe(VisitorEvent{
			At: now.Add(time.Duration(i) * time.Second), Kind: VisitorAnonymous,
			Hash1: h1, Hash2: h2, NewBrowser: true, Arrival: true,
		})
	}
	st, err := Open(Config{Dir: dir2})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sum, _, err := st.Visitors(now.Add(-time.Minute), now.Add(time.Minute), time.Minute, vt2)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Unique != 1 || sum.NewUsers != 1 || sum.Arrivals != 5 {
		t.Fatalf("repeat anon visits = (Unique=%d NewUsers=%d Arrivals=%d), want (1, 1, 5)", sum.Unique, sum.NewUsers, sum.Arrivals)
	}
}

func TestTriageCapsOnEntriesAndLoadSize(t *testing.T) {
	dir1 := t.TempDir()
	var sb strings.Builder
	sb.WriteByte('{')
	for i := range maxTriageEntries + 1 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `"%016x":{"status":"resolved","updated_at":"2026-06-20T00:00:00Z"}`, i+1)
	}
	sb.WriteByte('}')
	if err := os.WriteFile(filepath.Join(dir1, triageFile), []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(dir1); err == nil {
		t.Fatal("OpenTriage accepted > maxTriageEntries entries")
	}

	dir2 := t.TempDir()
	prefix := `{"0123456789abcdef":{"status":"resolved","updated_at":"2026-06-20T00:00:00Z"}`
	oversized := prefix + strings.Repeat(" ", maxTriageBytes-len(prefix)) + "}"
	if err := os.WriteFile(filepath.Join(dir2, triageFile), []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTriage(dir2); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("OpenTriage(maxTriageBytes+1) err = %v, want size limit error", err)
	}
	rec, backup, err := OpenTriageRecover(dir2)
	if err == nil || rec == nil || backup == "" {
		t.Fatalf("OpenTriageRecover = (%v, %q, %v), want non-nil store, backup name, and load error", rec, backup, err)
	}
	_ = rec.Close()
}

func TestTriageSetEvictsOldestAtEntryCap(t *testing.T) {
	dirSet := t.TempDir()
	tsSet, err := OpenTriage(dirSet)
	if err != nil {
		t.Fatal(err)
	}
	defer tsSet.Close()
	now := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	tsSet.mu.Lock()
	for i := range maxTriageEntries {
		tsSet.items[fmt.Sprintf("%016x", i+1)] = IssueTriage{
			Status:    IssueResolved,
			UpdatedAt: now.Add(-time.Duration(maxTriageEntries-i) * time.Second),
		}
	}
	tsSet.mu.Unlock()
	extraID := fmt.Sprintf("%016x", maxTriageEntries+1)
	if err := tsSet.Set(extraID, IssueResolved, "", 0, now); err != nil {
		t.Fatalf("TriageStore.Set at cap failed: %v", err)
	}
	tsSet.mu.RLock()
	gotLen := len(tsSet.items)
	_, oldestStillPresent := tsSet.items[fmt.Sprintf("%016x", 1)]
	_, extraPresent := tsSet.items[extraID]
	tsSet.mu.RUnlock()
	if gotLen != maxTriageEntries || oldestStillPresent || !extraPresent {
		t.Fatalf("after Set past cap: len=%d (want %d), oldestStillPresent=%v, extraPresent=%v", gotLen, maxTriageEntries, oldestStillPresent, extraPresent)
	}
}

func TestVisitorPendingFlushCappedOnRepeatedWriteErrors(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	dir := t.TempDir()
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	t0 := time.Date(2026, 6, 20, 0, 0, 10, 0, time.UTC)
	boom := errors.New("io error")
	for i := range maxPendingVisitorMinutes + 30 {
		at := t0.Add(time.Duration(i) * time.Minute)
		vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(i+1)<<54 | 1, Hash2: uint64(i + 1)})
		_ = vt.Flush(at.Add(time.Minute), false, func([]byte) error { return boom })
	}
	vt.mu.Lock()
	got := len(vt.pendingFlush)
	vt.mu.Unlock()
	if got > maxPendingVisitorMinutes {
		t.Fatalf("pendingFlush grew to %d minutes, want <= %d", got, maxPendingVisitorMinutes)
	}
	if !strings.Contains(logBuf.String(), "visitor flush backlog cap reached") || !strings.Contains(logBuf.String(), "dropped=") {
		t.Fatalf("expected warning log when backlog cap drops minutes, got %q", logBuf.String())
	}
}

func TestDecodeHLLRejectsImpossibleRegisterValues(t *testing.T) {
	// Dense payload with rank 255 (> hllMaxRank=55) must be rejected.
	dense := make([]byte, 1+hllM)
	dense[0] = 2
	for i := 1; i < len(dense); i++ {
		dense[i] = 255
	}
	if got := DecodeHLL(base64.RawStdEncoding.EncodeToString(dense)); got != nil {
		t.Fatalf("dense HLL with rank 255 decoded to non-nil (count=%d)", got.Count())
	}
	// Sparse payload with rank 56 (> hllMaxRank=55), rank 0, or out-of-range index must be rejected.
	sparseBadRank := make([]byte, 4)
	sparseBadRank[0] = 1
	binary.LittleEndian.PutUint16(sparseBadRank[1:], 0)
	sparseBadRank[3] = hllMaxRank + 1
	if got := DecodeHLL(base64.RawStdEncoding.EncodeToString(sparseBadRank)); got != nil {
		t.Fatalf("sparse HLL with rank %d decoded to non-nil", hllMaxRank+1)
	}
	sparseZeroRank := make([]byte, 4)
	sparseZeroRank[0] = 1
	binary.LittleEndian.PutUint16(sparseZeroRank[1:], 0)
	sparseZeroRank[3] = 0
	if got := DecodeHLL(base64.RawStdEncoding.EncodeToString(sparseZeroRank)); got != nil {
		t.Fatalf("sparse HLL with zero rank decoded to non-nil")
	}
	sparseBadIdx := make([]byte, 4)
	sparseBadIdx[0] = 1
	binary.LittleEndian.PutUint16(sparseBadIdx[1:], hllM)
	sparseBadIdx[3] = 5
	if got := DecodeHLL(base64.RawStdEncoding.EncodeToString(sparseBadIdx)); got != nil {
		t.Fatalf("sparse HLL with idx=%d decoded to non-nil", hllM)
	}
}

func TestTriageRecoverGuardsTransientOpenErrAndPrunesBackups(t *testing.T) {
	// 1. Transient EMFILE error must not quarantine valid triage.json.
	dir1 := t.TempDir()
	path1 := filepath.Join(dir1, triageFile)
	const validJSON = `{"abcdef0123456789":{"status":"resolved"}}`
	if err := os.WriteFile(path1, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	ts1, backup1, err1 := openTriageRecoverWith(dir1, func(*os.Root) (map[string]IssueTriage, error) {
		return nil, fmt.Errorf("open: %w", syscall.EMFILE)
	})
	if ts1 != nil {
		_ = ts1.Close()
	}
	if !errors.Is(err1, syscall.EMFILE) || backup1 != "" {
		t.Fatalf("EMFILE recovery = (backup=%q, err=%v), want empty backup + EMFILE", backup1, err1)
	}
	if raw, err := os.ReadFile(path1); err != nil || string(raw) != validJSON {
		t.Fatalf("EMFILE altered triage.json: raw=%q err=%v", raw, err)
	}

	// 2. Repeated corrupt recoveries prune oldest backups down to maxTriageBackups (3).
	dir2 := t.TempDir()
	path2 := filepath.Join(dir2, triageFile)
	for i := range maxTriageBackups + 3 {
		if err := os.WriteFile(path2, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		ts, backup, _ := OpenTriageRecover(dir2)
		if ts != nil {
			_ = ts.Close()
		}
		if backup == "" {
			t.Fatalf("iteration %d: expected backup name", i)
		}
		time.Sleep(time.Millisecond)
	}
	backups, err := filepath.Glob(filepath.Join(dir2, triageFile+".corrupt.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != maxTriageBackups {
		t.Fatalf("corrupt backups kept = %d, want %d (%v)", len(backups), maxTriageBackups, backups)
	}
}

func TestVisitorTrackerPreservesUnreadableKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0000")
	}
	dir := t.TempDir()
	vtOrig, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	origH1, origH2 := vtOrig.HashAccount("alice")
	_ = vtOrig.Close()
	keyPath := filepath.Join(dir, visitorKeyFile)
	if err := os.Chmod(keyPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })
	vtUnreadable, warn, err := NewVisitorTrackerRecover(dir)
	if err != nil || vtUnreadable == nil || !strings.Contains(warn, "unreadable") {
		t.Fatalf("mode 0000 key recovery = (%v, %q, %v), want tracker + unreadable warning", vtUnreadable, warn, err)
	}
	_ = vtUnreadable.Close()
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	vtRestored, warnRestored, err := NewVisitorTrackerRecover(dir)
	if err != nil || warnRestored != "" {
		t.Fatalf("restored key open = (warn=%q, err=%v), want clean open", warnRestored, err)
	}
	gotH1, gotH2 := vtRestored.HashAccount("alice")
	_ = vtRestored.Close()
	if gotH1 != origH1 || gotH2 != origH2 {
		t.Fatal("unreadable telemetry.key was overwritten instead of preserved")
	}
}

func TestVisitorTrackerWritesKeyAtomically(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, visitorKeyFile+extTmp), 0o700); err != nil {
		t.Fatal(err)
	}
	vt, warn, err := NewVisitorTrackerRecover(dir)
	if err != nil || vt == nil || warn == "" {
		t.Fatalf("blocked .tmp atomic key write = (%v, %q, %v), want ephemeral warning", vt, warn, err)
	}
	_ = vt.Close()
	if _, err := os.Stat(filepath.Join(dir, visitorKeyFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-atomic write created %s despite blocked %s", visitorKeyFile, visitorKeyFile+extTmp)
	}
}

func TestDiskUsageExcludesAuxiliaryFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, visitorKeyFile), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, visitorBloomFile), make([]byte, 256<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, triageFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(Config{Dir: dir, MaxDiskBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(`{"time":"2026-06-20T12:00:00Z","level":"INFO","msg":"hi"}`)
	if err := w.WriteLog(line); err != nil {
		t.Fatalf("WriteLog with small cap and 256 KiB bloom failed: %v", err)
	}
	if err := w.prune(); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteLog(line); err != nil {
		t.Fatalf("WriteLog after prune blocked by auxiliary files: %v", err)
	}
	_ = w.Close()

	st, err := Open(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	used, _, _, _ := st.DiskUsage()
	want := int64(2 * (len(line) + 1))
	if used != want {
		t.Fatalf("DiskUsage = %d, want %d (day files only, excluding auxiliary files)", used, want)
	}
}

func TestVisitorTrackerMidnightOutOfOrderDoesNotResetToday(t *testing.T) {
	dir := t.TempDir()
	vt, err := NewVisitorTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer vt.Close()
	day1 := time.Date(2026, 6, 20, 23, 59, 55, 0, time.UTC)
	day2 := time.Date(2026, 6, 21, 0, 0, 5, 0, time.UTC)

	// Request A hashes before midnight on day1, then pauses.
	hA1, hA2 := vt.HashAnonymous(day1, "198.51.100.1|UA-A")

	// Request B arrives on day2, rotating the tracker forward and registering B in day2's filter.
	hB1, hB2 := vt.HashAnonymous(day2, "198.51.100.2|UA-B")
	if !vt.Observe(VisitorEvent{At: day2, Kind: VisitorAnonymous, Hash1: hB1, Hash2: hB2, NewBrowser: true}) {
		t.Fatal("first day2 visit for B should count as new")
	}

	// Late pre-midnight Observe for A must not rotate dayKey backward or clear day2's filter.
	vt.Observe(VisitorEvent{At: day1, Kind: VisitorAnonymous, Hash1: hA1, Hash2: hA2, NewBrowser: true})

	// Repeat visit for B on day2 must keep the same hash and NOT be counted as new again.
	hB1Again, hB2Again := vt.HashAnonymous(day2.Add(time.Second), "198.51.100.2|UA-B")
	if hB1Again != hB1 || hB2Again != hB2 {
		t.Fatal("late pre-midnight Observe rotated day2's anonymous key")
	}
	if vt.Observe(VisitorEvent{At: day2.Add(time.Second), Kind: VisitorAnonymous, Hash1: hB1Again, Hash2: hB2Again, NewBrowser: true}) {
		t.Fatal("late pre-midnight Observe cleared day2's anonymous dedup filter")
	}
}
