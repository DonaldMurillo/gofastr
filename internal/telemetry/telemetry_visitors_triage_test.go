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

func mustTracker(t *testing.T, dir string) *VisitorTracker {
	t.Helper()
	vt := must(NewVisitorTracker(dir))(t)
	t.Cleanup(func() { _ = vt.Close() })
	return vt
}

func mustTriage(t *testing.T, dir string) *TriageStore {
	t.Helper()
	ts := must(OpenTriage(dir))(t)
	t.Cleanup(func() { _ = ts.Close() })
	return ts
}

func TestHLLSparseDenseMergeAndEncode(t *testing.T) {
	a, b, key := &HLL{}, &HLL{}, []byte("01234567890123456789012345678901")
	for i := range 50 {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		a.Add(h1)
	}
	for i := 25; i < 300; i++ {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		b.Add(h1)
	}
	assert(t, math.Abs(float64(a.Count()-50)) <= 5, "sparse count = %d", a.Count())
	decA, decB := DecodeHLL(a.Encode()), DecodeHLL(b.Encode())
	assert(t, decA.Count() == a.Count() && decB.Count() == b.Count(), "round-trip mismatch")
	decA.Merge(decB)
	assert(t, math.Abs(float64(decA.Count()-300)) <= 25, "merged count = %d", decA.Count())
}

func TestSeenBloomDetectsNewWithoutStoringIDs(t *testing.T) {
	var b SeenBloom
	key, newCount := []byte("01234567890123456789012345678901"), 0
	for i := range 200 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("u:%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
		assert(t, !b.TestAndAdd(h1, h2), "second insert of u:%d reported new", i)
	}
	assert(t, newCount >= 195, "newCount = %d", newCount)
}

func TestVisitorTrackerRoundTripAndNoRawIDOnDisk(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC().Truncate(time.Minute)
	vt := mustTracker(t, dir)
	h1, h2 := vt.HashAccount("alice@secret.example")
	assert(t, vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: "deadbeef12345678"}), "first should be new")
	assert(t, !vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2}), "second should not be new")
	assert(t, vt.IssueAffected("deadbeef12345678") == 1, "IssueAffected != 1")
	lines := string(vt.Take(now, true))
	assert(t, lines != "" && !strings.Contains(lines, "alice") && !strings.Contains(lines, "secret.example"), "lines=%q", lines)
	noErr(t, vt.Close())
	vt2 := mustTracker(t, dir)
	h1b, h2b := vt2.HashAccount("alice@secret.example")
	assert(t, !vt2.Observe(VisitorEvent{At: now, Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}), "persisted filter lost user")
}

func TestTriageStoreErrorsAndBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, triageFile)
	for name, body := range map[string]string{
		"corrupt": `{not-json`, "invalid id": `{"not-hex":{"status":"resolved"}}`, "null": `null`,
	} {
		mustWriteFile(t, path, []byte(body))
		_, err := OpenTriage(dir)
		assert(t, err != nil, "OpenTriage accepted %s", name)
	}
	_ = os.Remove(path)
	assert(t, mustTriage(t, dir).Set("bad-id", IssueResolved, "v1", 0, time.Now()) != nil, "Set accepted non-hex ID")
}

func TestVisitorFilesHonorConfiguredRetention(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	oldName := dayBase(KindVisitors, now.Add(-10*24*time.Hour)) + extPlain
	mustWriteFile(t, filepath.Join(dir, oldName), []byte(`{"time":"2026-06-10T00:00:00Z","arrivals":1}`+"\n"))
	noErr(t, mustWriter(t, Config{Dir: dir, Retention: 3 * 24 * time.Hour}, func() time.Time { return now }, false).prune())
	_, err := os.Stat(filepath.Join(dir, oldName))
	assert(t, os.IsNotExist(err), "old visitor file survived prune: %v", err)
}

func TestVisitorSnapshotConcurrentObserveNoRace(t *testing.T) {
	dir, now, issueA := t.TempDir(), time.Now().UTC().Truncate(time.Minute), "deadbeef00000001"
	vt, store := mustTracker(t, dir), mustOpen(t, dir)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); wg.Wait() })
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
		_, _, err := store.Visitors(now.Add(-time.Minute), now.Add(2*time.Minute), time.Minute, vt)
		noErr(t, err)
		_, err = store.IssuesAffected(now.Add(-time.Minute), now.Add(2*time.Minute), []string{issueA}, vt)
		noErr(t, err)
	}
}

func TestSameMinuteRestartAndHistoricalIssueAffected(t *testing.T) {
	dir, t1 := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	t2, tLater, issueA, issueB := t1.Add(30*time.Second), t1.Add(5*time.Minute), "aaaa000000000001", "bbbb000000000002"
	w, vt1 := mustWriter(t, Config{Dir: dir}, func() time.Time { return t1 }, false), mustTracker(t, dir)
	vt1.Observe(VisitorEvent{At: t1, Kind: VisitorAccount, Hash1: uint64(1)<<54 | 1, Hash2: 101, Failed: true, IssueID: issueA})
	noErr(t, w.FlushVisitors(vt1, true))
	_ = vt1.Close()
	vt2 := mustTracker(t, dir)
	vt2.Observe(VisitorEvent{At: t2, Kind: VisitorAccount, Hash1: uint64(2)<<54 | 1, Hash2: 202, Failed: true, IssueID: issueA})
	vt2.Observe(VisitorEvent{At: tLater, Kind: VisitorAccount, Hash1: uint64(3)<<54 | 1, Hash2: 303, Failed: true, IssueID: issueB})
	store := mustOpen(t, dir)
	counts := must(store.IssuesAffected(time.Time{}, t2.Add(time.Minute), []string{issueA, issueB}, vt2))(t)
	assert(t, counts[issueA] == 2 && counts[issueB] == 0, "same-minute counts = %v", counts)
	persisted := must(store.IssuesAffected(time.Time{}, time.Time{}, []string{issueA}, nil))(t)
	assert(t, persisted[issueA] == 1, "persisted = %v", persisted)
	r1, r2 := NewRollup(), NewRollup()
	r1.ObserveStatus(t1, "GET /x", 200, 10*time.Millisecond, false, false)
	noErr(t, w.FlushStats(r1, true))
	r2.ObserveStatus(t2, "GET /x", 200, 10*time.Millisecond, false, false)
	st := must(store.StatsWithLive(StatsQuery{From: t1.Truncate(time.Minute), To: t1.Add(2 * time.Minute), Step: time.Minute}, r2))(t)
	assert(t, st.Total.N == 2, "StatsWithLive = %+v", st.Total)
}

func TestTriageEmptyFileAndByteLimitEviction(t *testing.T) {
	emptyDir := t.TempDir()
	mustWriteFile(t, filepath.Join(emptyDir, triageFile), nil)
	_, err := OpenTriage(emptyDir)
	assert(t, err != nil, "OpenTriage accepted empty file")
	dir, base := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	ts := mustTriage(t, dir)
	for i := range 1850 {
		noErr(t, ts.Set(fmt.Sprintf("%016x", i+1), IssueResolved, "release-2026-06-20", 0, base.Add(time.Duration(i)*time.Second)))
	}
	assert(t, must(os.Stat(filepath.Join(dir, triageFile)))(t).Size() <= maxTriageBytes, "triage.json > maxTriageBytes")
	assert(t, ts.EffectiveStatus(fmt.Sprintf("%016x", 1850), time.Time{}, base) == IssueResolved, "newest not resolved")
	noErr(t, ts.Set(fmt.Sprintf("%016x", 9999), IssueResolved, strings.Repeat("r", 500), 0, base.Add(time.Hour)))
}

func TestIssuesAffectedPropagatesScanErrorAndFIFOTraceBindings(t *testing.T) {
	dir, day := t.TempDir(), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	mustWriteFile(t, filepath.Join(dir, dayBase(KindVisitors, day)+extIndex), []byte("corrupt-index"))
	_, err := mustOpen(t, dir).IssuesAffected(day, day.Add(24*time.Hour), []string{"deadbeef00000001"}, nil)
	assert(t, err != nil, "IssuesAffected ignored corrupt index")
	vt := mustTracker(t, t.TempDir())
	for i := range maxTraceBindings + 2 {
		vt.BindTrace(fmt.Sprintf("%032x", i+1), fmt.Sprintf("%016x", i+1), VisitorAccount, uint64(i+1)<<54|1)
	}
	now, issueID := time.Now().UTC(), "feedface00000001"
	for _, tc := range []struct {
		idx  int
		want int64
	}{{1, 0}, {3, 1}, {maxTraceBindings + 2, 2}} {
		vt.ObserveTraceIssue(now, fmt.Sprintf("%032x", tc.idx), fmt.Sprintf("%016x", tc.idx), issueID)
		assert(t, vt.IssueAffected(issueID) == tc.want, "after idx %d: affected=%d want=%d", tc.idx, vt.IssueAffected(issueID), tc.want)
	}
	sharedTrace, isoIssue := strings.Repeat("a", 32), "dead000000000099"
	vt.BindTrace(sharedTrace, "1111111111111111", VisitorAccount, uint64(99)<<54|1)
	vt.ObserveTraceIssue(now, sharedTrace, "2222222222222222", isoIssue)
	assert(t, vt.IssueAffected(isoIssue) == 0, "sibling span inherited visitor")
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", "")
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", isoIssue)
	assert(t, vt.IssueAffected(isoIssue) == 0, "completed span binding not cleared")
}

func TestMidnightFlushPreservesOriginalMinuteAndOverlapBounds(t *testing.T) {
	dir, midnight, issueID := t.TempDir(), time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC), "cafe000000000001"
	w, vt := mustWriter(t, Config{Dir: dir}, func() time.Time { return midnight.Add(5 * time.Second) }, false), mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: midnight.Add(-50 * time.Second), Kind: VisitorAccount, Hash1: uint64(1)<<54 | 1, Hash2: 11, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: midnight.Add(-10 * time.Second), Kind: VisitorAccount, Hash1: uint64(2)<<54 | 1, Hash2: 22, Failed: true, IssueID: issueID})
	noErr(t, w.FlushVisitors(vt, false))
	store := mustOpen(t, dir)
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     int64
	}{
		{"before midnight", midnight.Add(-24 * time.Hour), midnight, 2},
		{"following minute", midnight, midnight.Add(time.Minute), 0},
		{"partial lower", midnight.Add(-30 * time.Second), midnight, 2},
		{"partial upper", time.Time{}, midnight.Add(-30 * time.Second), 2},
	} {
		assert(t, must(store.IssueAffected(tc.from, tc.to, issueID, vt))(t) == tc.want, "%s", tc.name)
	}
}

func TestActiveNowIncludesOverlappingFirstMinute(t *testing.T) {
	dir := t.TempDir()
	at, queryTo := time.Date(2026, 6, 20, 12, 0, 50, 0, time.UTC), time.Date(2026, 6, 20, 12, 5, 30, 0, time.UTC)
	vt := mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(7)<<54 | 1, Hash2: 77})
	sum, _, err := mustOpen(t, dir).Visitors(queryTo.Add(-time.Hour), queryTo, time.Minute, vt)
	assert(t, err == nil && sum.ActiveNow == 1, "ActiveNow=(%d, %v)", sum.ActiveNow, err)
}

func TestVisitorFlushFailureRetainsMinutesAndRollupBounds(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	vt := mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(5)<<54 | 1, Hash2: 55})
	boom := errors.New("disk unavailable")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }), boom), "want boom")
	store := mustOpen(t, dir)
	sum, _, err := store.Visitors(t0.Add(-time.Minute), t0.Add(2*time.Minute), time.Minute, vt)
	assert(t, err == nil && sum.Accounts == 1 && sum.NewAccounts == 1, "after failed flush: %+v %v", sum, err)
	var written []byte
	noErr(t, vt.Flush(t0.Add(2*time.Minute), false, func(b []byte) error { written = append(written, b...); return nil }))
	assert(t, len(written) > 0, "retry Flush wrote nothing")
	r := NewRollup()
	r.ObserveStatus(t0, "GET /a", 599, time.Millisecond, true, false)
	r.ObserveStatus(t0, "GET /a", 600, time.Millisecond, true, false)
	st := must(store.StatsWithLive(StatsQuery{From: t0.Truncate(time.Minute), To: t0.Add(2 * time.Minute), Step: time.Minute}, r))(t)
	assert(t, st.Total.S5xx == 1, "S5xx = %d", st.Total.S5xx)
}

func TestVisitorBloomOnlyPersistsAfterWrite(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	vt := mustTracker(t, dir)
	h1, h2 := vt.HashAccount("unflushed-user")
	assert(t, vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: h1, Hash2: h2}), "first should be new")
	noErr(t, vt.Flush(t0.Add(20*time.Second), false, func([]byte) error { return nil }))
	boom := errors.New("write failed")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return boom }), boom), "want boom")
	noErr(t, vt.Close())
	vt2 := mustTracker(t, dir)
	h1b, h2b := vt2.HashAccount("unflushed-user")
	assert(t, vt2.Observe(VisitorEvent{At: t0.Add(5 * time.Minute), Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}), "unflushed account marked returning")
}

func TestVisitorDelayedMidnightRetry(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	now, issueID := t0, "1234567890abcdef"
	w, vt := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false), mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(3)<<54 | 1, Hash2: 31, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: t0.Add(30 * time.Second), Kind: VisitorAccount, Hash1: uint64(9)<<54 | 2, Hash2: 92, Failed: true, IssueID: issueID})
	boom := errors.New("write failed")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }), boom), "want boom")
	now = time.Date(2026, 6, 22, 3, 0, 0, 0, time.UTC)
	noErr(t, w.FlushVisitors(vt, false))
	store := mustOpen(t, dir)
	day1Min, day2Mid := time.Date(2026, 6, 20, 23, 59, 0, 0, time.UTC), time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC)
	sum, _, err := store.Visitors(day1Min, day2Mid, time.Minute, nil)
	assert(t, err == nil && sum.Accounts == 2 && sum.NewAccounts == 2 && sum.Affected == 2, "retry = %+v %v", sum, err)
	assert(t, must(store.IssueAffected(day1Min, day2Mid, issueID, nil))(t) == 2, "retry IssueAffected != 2")
}

func TestCollectorPreservesFailedStepCountPastOverflowLimit(t *testing.T) {
	var kept []Trace
	c := mustCollector(t, Config{Dir: t.TempDir(), SampleRate: 1}, func(tr Trace) error { kept = append(kept, tr); return nil })
	t0, traceID, rootID := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC), strings.Repeat("a", 32), strings.Repeat("1", 16)
	const totalFailed = 577
	for i := range totalFailed {
		c.SpanEnded(SpanEnd{TraceID: traceID, Start: t0, Error: true, Err: "boom",
			Span: Span{SpanID: fmt.Sprintf("%016x", i+2), ParentID: rootID, Name: "db.query", Dur: time.Millisecond, Error: true}})
	}
	c.SpanEnded(SpanEnd{TraceID: traceID, Start: t0, Route: "GET /many-fail", Status: 500, Root: true, Error: true,
		Span: Span{SpanID: rootID, Name: "GET /many-fail", Dur: 10 * time.Millisecond, Error: true}})
	assert(t, len(kept) == 1 && kept[0].FailedSteps == totalFailed, "kept=%d FailedSteps=%d", len(kept), kept[0].FailedSteps)
}

func TestSeenBloomScalesPast100kAccounts(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		b.TestAndAdd(h1, h2)
	}
	recounted := 0
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			recounted++
		}
	}
	assert(t, recounted == 0, "day-2 replay recounted %d", recounted)
	newCount := 0
	for i := 100_000; i < 200_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
	}
	assert(t, newCount >= 90_000, "newCount = %d < 90000", newCount)
}

func TestSeenBloomPrevGenAndLoadRecount(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	sh1, sh2 := hmacPair(key, "acct", "sentinel-user")
	assert(t, b.TestAndAdd(sh1, sh2), "sentinel should start new")
	for i := 0; b.activeBits > 0 && i < 300_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("fill-%d", i))
		b.TestAndAdd(h1, h2)
	}
	assert(t, b.activeBits == 0, "filter did not rotate")
	isNew, promoted := b.Touch(sh1, sh2)
	assert(t, !isNew && promoted, "sentinel in prev: %v %v", isNew, promoted)
	var nearlyFull, reloaded SeenBloom
	for i := 0; nearlyFull.activeBits < bloomRotateBits-200; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("nf-%d", i))
		nearlyFull.TestAndAdd(h1, h2)
	}
	beforeBits := nearlyFull.activeBits
	reloaded.Load(nearlyFull.Bytes())
	assert(t, reloaded.activeBits == beforeBits, "reloaded activeBits = %d", reloaded.activeBits)
	rotated := false
	for i := range 5000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("push-%d", i))
		reloaded.TestAndAdd(h1, h2)
		if reloaded.activeBits < beforeBits {
			rotated = true
			break
		}
	}
	assert(t, rotated, "reloaded SeenBloom did not rotate")
}

func TestSeenBloomPromotesRegularsAcrossRestart(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)
	vt1 := mustTracker(t, dir)
	rh1, rh2 := vt1.HashAccount("regular-1")
	vt1.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: rh1, Hash2: rh2})
	noErr(t, vt1.Flush(t0.Add(time.Minute), true, func([]byte) error { return nil }))
	vt1.mu.Lock()
	vt1.seen.prev, vt1.seen.activeBits = vt1.seen.active, 0
	clear(vt1.seen.active[:])
	vt1.persistedSeen.prev, vt1.persistedSeen.activeBits, vt1.persistedDirty = vt1.persistedSeen.active, 0, true
	clear(vt1.persistedSeen.active[:])
	vt1.mu.Unlock()
	assert(t, !vt1.Observe(VisitorEvent{At: t0.Add(time.Minute), Kind: VisitorAccount, Hash1: rh1, Hash2: rh2}), "regular-1 counted new")
	noErr(t, vt1.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return nil }))
	noErr(t, vt1.Close())
	vt2 := mustTracker(t, dir)
	vt2.mu.Lock()
	clear(vt2.seen.prev[:])
	vt2.mu.Unlock()
	rh1b, rh2b := vt2.HashAccount("regular-1")
	assert(t, !vt2.Observe(VisitorEvent{At: t0.Add(3 * time.Minute), Kind: VisitorAccount, Hash1: rh1b, Hash2: rh2b}), "regular-1 not promoted")
}

func TestVisitorTrackerRecoversBadKeyAndDeduplicatesDailyAnon(t *testing.T) {
	dir1 := t.TempDir()
	mustWriteFile(t, filepath.Join(dir1, visitorKeyFile), []byte("short"))
	vt1, warn1, err := NewVisitorTrackerRecover(dir1)
	assert(t, err == nil && vt1 != nil && warn1 != "", "short key recovery = (%v, %q, %v)", vt1, warn1, err)
	_ = vt1.Close()
	backups := must(filepath.Glob(filepath.Join(dir1, visitorKeyFile+".corrupt.*")))(t)
	assert(t, len(backups) == 1 && string(must(os.ReadFile(backups[0]))(t)) == "short", "backups = %v", backups)
	dir2 := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir2, visitorKeyFile), 0o700))
	vt2, warn2, err := NewVisitorTrackerRecover(dir2)
	assert(t, err == nil && vt2 != nil && strings.Contains(warn2, "unreadable"), "dir key recovery = (%v, %q, %v)", vt2, warn2, err)
	defer vt2.Close()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	h1, h2 := vt2.HashAnonymous(now, "198.51.100.7|Mozilla/5.0")
	for i := range 5 {
		vt2.Observe(VisitorEvent{At: now.Add(time.Duration(i) * time.Second), Kind: VisitorAnonymous, Hash1: h1, Hash2: h2, NewBrowser: true, Arrival: true})
	}
	sum, _, err := mustOpen(t, dir2).Visitors(now.Add(-time.Minute), now.Add(time.Minute), time.Minute, vt2)
	assert(t, err == nil && sum.Unique == 1 && sum.NewUsers == 1 && sum.Arrivals == 5, "anon = %+v %v", sum, err)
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
	mustWriteFile(t, filepath.Join(dir1, triageFile), []byte(sb.String()))
	_, err := OpenTriage(dir1)
	assert(t, err != nil, "OpenTriage accepted > maxTriageEntries")
	dir2, prefix := t.TempDir(), `{"0123456789abcdef":{"status":"resolved","updated_at":"2026-06-20T00:00:00Z"}`
	mustWriteFile(t, filepath.Join(dir2, triageFile), []byte(prefix+strings.Repeat(" ", maxTriageBytes-len(prefix))+"}"))
	_, err = OpenTriage(dir2)
	assert(t, err != nil && strings.Contains(err.Error(), "size limit"), "oversized err = %v", err)
	rec, backup, err := OpenTriageRecover(dir2)
	assert(t, err != nil && rec != nil && backup != "", "recover = (%v, %q, %v)", rec, backup, err)
	_ = rec.Close()
}

func TestTriageSetEvictsOldestAtEntryCap(t *testing.T) {
	ts, now := mustTriage(t, t.TempDir()), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	ts.mu.Lock()
	for i := range maxTriageEntries {
		ts.items[fmt.Sprintf("%016x", i+1)] = IssueTriage{Status: IssueResolved, UpdatedAt: now.Add(-time.Duration(maxTriageEntries-i) * time.Second)}
	}
	ts.mu.Unlock()
	extraID := fmt.Sprintf("%016x", maxTriageEntries+1)
	noErr(t, ts.Set(extraID, IssueResolved, "", 0, now))
	ts.mu.RLock()
	gotLen := len(ts.items)
	_, oldestPresent := ts.items[fmt.Sprintf("%016x", 1)]
	_, extraPresent := ts.items[extraID]
	ts.mu.RUnlock()
	assert(t, gotLen == maxTriageEntries && !oldestPresent && extraPresent, "len=%d oldest=%v extra=%v", gotLen, oldestPresent, extraPresent)
}

func TestVisitorPendingFlushCappedOnRepeatedWriteErrors(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	vt, t0, boom := mustTracker(t, t.TempDir()), time.Date(2026, 6, 20, 0, 0, 10, 0, time.UTC), errors.New("io error")
	for i := range maxPendingVisitorMinutes + 30 {
		at := t0.Add(time.Duration(i) * time.Minute)
		vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(i+1)<<54 | 1, Hash2: uint64(i + 1)})
		_ = vt.Flush(at.Add(time.Minute), false, func([]byte) error { return boom })
	}
	vt.mu.Lock()
	got := len(vt.pendingFlush)
	vt.mu.Unlock()
	assert(t, got <= maxPendingVisitorMinutes && strings.Contains(logBuf.String(), "visitor flush backlog cap reached") && strings.Contains(logBuf.String(), "dropped="), "pending=%d log=%q", got, logBuf.String())
}

func TestDecodeHLLRejectsImpossibleRegisterValues(t *testing.T) {
	dense := bytes.Repeat([]byte{255}, 1+hllM)
	dense[0] = 2
	sparse := func(idx uint16, rank byte) []byte {
		b := make([]byte, 4)
		b[0], b[3] = 1, rank
		binary.LittleEndian.PutUint16(b[1:], idx)
		return b
	}
	for name, raw := range map[string][]byte{
		"dense rank 255": dense, "sparse high rank": sparse(0, hllMaxRank+1),
		"sparse zero rank": sparse(0, 0), "sparse bad idx": sparse(hllM, 5),
	} {
		assert(t, DecodeHLL(base64.RawStdEncoding.EncodeToString(raw)) == nil, "%s decoded non-nil", name)
	}
}

func TestTriageRecoverGuardsTransientOpenErrAndPrunesBackups(t *testing.T) {
	dir1 := t.TempDir()
	path1, validJSON := filepath.Join(dir1, triageFile), `{"abcdef0123456789":{"status":"resolved"}}`
	mustWriteFile(t, path1, []byte(validJSON))
	ts1, backup1, err1 := openTriageRecoverWith(dir1, func(*os.Root) (map[string]IssueTriage, error) {
		return nil, fmt.Errorf("open: %w", syscall.EMFILE)
	})
	if ts1 != nil {
		_ = ts1.Close()
	}
	assert(t, errors.Is(err1, syscall.EMFILE) && backup1 == "" && string(must(os.ReadFile(path1))(t)) == validJSON, "EMFILE = %q %v", backup1, err1)
	dir2 := t.TempDir()
	path2 := filepath.Join(dir2, triageFile)
	for i := range maxTriageBackups + 3 {
		mustWriteFile(t, path2, []byte("{corrupt"))
		ts, backup, _ := OpenTriageRecover(dir2)
		if ts != nil {
			_ = ts.Close()
		}
		assert(t, backup != "", "iter %d empty backup", i)
		time.Sleep(time.Millisecond)
	}
	assert(t, len(must(filepath.Glob(filepath.Join(dir2, triageFile+".corrupt.*")))(t)) == maxTriageBackups, "backups count != %d", maxTriageBackups)
}

func TestVisitorTrackerPreservesUnreadableKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0000")
	}
	dir := t.TempDir()
	vtOrig := mustTracker(t, dir)
	origH1, origH2 := vtOrig.HashAccount("alice")
	_ = vtOrig.Close()
	keyPath := filepath.Join(dir, visitorKeyFile)
	noErr(t, os.Chmod(keyPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })
	vtUnreadable, warn, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && vtUnreadable != nil && strings.Contains(warn, "unreadable"), "mode 0000 = (%v, %q, %v)", vtUnreadable, warn, err)
	_ = vtUnreadable.Close()
	noErr(t, os.Chmod(keyPath, 0o600))
	vtRestored, warnRestored, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && warnRestored == "", "restored = (%q, %v)", warnRestored, err)
	gotH1, gotH2 := vtRestored.HashAccount("alice")
	_ = vtRestored.Close()
	assert(t, gotH1 == origH1 && gotH2 == origH2, "unreadable key overwritten")
}

func TestVisitorTrackerWritesKeyAtomically(t *testing.T) {
	dir := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir, visitorKeyFile+extTmp), 0o700))
	vt, warn, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && vt != nil && warn != "", "blocked .tmp = (%v, %q, %v)", vt, warn, err)
	_ = vt.Close()
	_, err = os.Stat(filepath.Join(dir, visitorKeyFile))
	assert(t, errors.Is(err, os.ErrNotExist), "non-atomic write created key")
}

func TestDiskUsageExcludesAuxiliaryFiles(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, visitorKeyFile), make([]byte, 32))
	mustWriteFile(t, filepath.Join(dir, visitorBloomFile), make([]byte, 256<<10))
	mustWriteFile(t, filepath.Join(dir, triageFile), []byte(`{}`))
	w := must(NewWriter(Config{Dir: dir, MaxDiskBytes: 64 << 10}))(t)
	line := []byte(`{"time":"2026-06-20T12:00:00Z","level":"INFO","msg":"hi"}`)
	noErr(t, w.WriteLog(line))
	noErr(t, w.prune())
	noErr(t, w.WriteLog(line))
	_ = w.Close()
	used, _, _, _ := mustOpen(t, dir).DiskUsage()
	assert(t, used == int64(2*(len(line)+1)), "DiskUsage = %d", used)
}

func TestVisitorTrackerMidnightOutOfOrderDoesNotResetToday(t *testing.T) {
	vt := mustTracker(t, t.TempDir())
	day1, day2 := time.Date(2026, 6, 20, 23, 59, 55, 0, time.UTC), time.Date(2026, 6, 21, 0, 0, 5, 0, time.UTC)
	hA1, hA2 := vt.HashAnonymous(day1, "198.51.100.1|UA-A")
	hB1, hB2 := vt.HashAnonymous(day2, "198.51.100.2|UA-B")
	assert(t, vt.Observe(VisitorEvent{At: day2, Kind: VisitorAnonymous, Hash1: hB1, Hash2: hB2, NewBrowser: true}), "first day2 visit should be new")
	vt.Observe(VisitorEvent{At: day1, Kind: VisitorAnonymous, Hash1: hA1, Hash2: hA2, NewBrowser: true})
	hB1Again, hB2Again := vt.HashAnonymous(day2.Add(time.Second), "198.51.100.2|UA-B")
	assert(t, hB1Again == hB1 && hB2Again == hB2 && !vt.Observe(VisitorEvent{At: day2.Add(time.Second), Kind: VisitorAnonymous, Hash1: hB1Again, Hash2: hB2Again, NewBrowser: true}), "corrupted day2 state")
}
