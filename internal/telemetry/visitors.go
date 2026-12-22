package telemetry

import (
	"bytes"
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
)

// KindVisitors is the per-day non-reversible unique-user rollup file
// (visitors-YYYYMMDD.jsonl), retained according to Config.Retention.
const KindVisitors = "visitors"

const (
	visitorKeyFile   = "telemetry.key"
	visitorBloomFile = "visitors.bloom"
	maxMinuteIssues  = 64
	maxTraceBindings = 4096
)

// VisitorKind classifies a request's actor without persisting who they are.
type VisitorKind uint8

const (
	VisitorAnonymous VisitorKind = iota
	VisitorAccount
	VisitorService
)

type traceBindKey struct {
	traceID string
	spanID  string
}

type traceVisitor struct {
	key   traceBindKey
	kind  VisitorKind
	hash1 uint64
}

// VisitorTracker counts unique users, new users, and affected users using
// non-reversible keyed hashes, HyperLogLog sketches, and a fixed-size Bloom
// filter. No user ID, email, IP, or session token is ever written to disk.
type VisitorTracker struct {
	root           *os.Root
	key            [32]byte
	dayKey         [32]byte
	dayNum         int64
	mu             sync.Mutex
	flushMu        sync.RWMutex
	seen           SeenBloom
	persistedSeen  SeenBloom
	persistedDirty bool
	minutes        map[int64]*visitorMinute
	pendingFlush   map[int64]*visitorMinute
	issues         map[string]*HLL
	traceVisitors  map[traceBindKey]*list.Element
	traceOrder     *list.List
}

type visitorMinute struct {
	accounts *HLL
	anon     *HLL
	services *HLL
	affected *HLL
	issues   map[string]*HLL
	newAcct  int64
	newAnon  int64
	arrivals int64
	newSeen  [][2]uint64
	newBloom *SeenBloom
}

// VisitorSummary is the merged unique-user picture over a time range.
type VisitorSummary struct {
	// Unique is total distinct humans (accounts + anonymous visitors).
	// Anonymous visitor keys live only in RAM and rotate daily (and on restart),
	// so multi-day windows sum per-day anonymous visitors rather than tracking
	// anonymous browsers across days.
	Unique int64
	// Accounts is distinct authenticated accounts (pseudonymous HMAC sketches).
	Accounts int64
	// Anonymous is distinct anonymous visitors from RAM-only daily-rotating hashes.
	Anonymous int64
	// Services is distinct API/service callers (kept apart from human users).
	Services int64
	// NewUsers is newly seen accounts + new anonymous visitors in the window.
	NewUsers int64
	// NewAccounts is first-time-seen authenticated accounts.
	NewAccounts int64
	// NewVisitors is first-time anonymous browsers (stateless 1-bit flag or arrivals).
	NewVisitors int64
	// Arrivals is cross-origin/direct document navigations (Sec-Fetch-Site).
	Arrivals int64
	// Affected is distinct users who experienced a failed request in the window.
	Affected int64
	// ActiveNow is distinct humans active in the last 5 minutes.
	ActiveNow int64
	// DaysAvailable is how many days in the requested window had visitor data.
	DaysAvailable int
}

// VisitorPoint is one time-series bucket of unique/new user counts.
type VisitorPoint struct {
	Time     time.Time
	Unique   int64
	NewUsers int64
	Affected int64
}

// NewVisitorTracker opens or initializes the local pseudonymous HMAC key
// (telemetry.key) and sliding seen-filter (visitors.bloom) inside dir.
// Raw user IDs are never written, but anyone holding both dir/telemetry.key
// and the sketches can test candidate IDs against them; treat dir as
// operator-private pseudonymous data.
func NewVisitorTracker(dir string) (*VisitorTracker, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("telemetry: visitors open %s: %w", dir, err)
	}
	vt := &VisitorTracker{
		root:          root,
		dayNum:        time.Now().UTC().Unix() / 86400,
		minutes:       map[int64]*visitorMinute{},
		pendingFlush:  map[int64]*visitorMinute{},
		issues:        map[string]*HLL{},
		traceVisitors: map[traceBindKey]*list.Element{},
		traceOrder:    list.New(),
	}
	if err := vt.loadOrCreateKey(); err != nil {
		_ = root.Close()
		return nil, err
	}
	_, _ = rand.Read(vt.dayKey[:])
	if data, err := root.ReadFile(visitorBloomFile); err == nil {
		vt.seen.Load(data)
		vt.persistedSeen.Load(data)
	}
	return vt, nil
}

func (vt *VisitorTracker) loadOrCreateKey() error {
	if b, err := vt.root.ReadFile(visitorKeyFile); err == nil && len(b) == len(vt.key) {
		copy(vt.key[:], b)
		return nil
	}
	if _, err := rand.Read(vt.key[:]); err != nil {
		return fmt.Errorf("telemetry: generate key: %w", err)
	}
	f, err := vt.root.OpenFile(visitorKeyFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("telemetry: write key: %w", err)
	}
	_, werr := f.Write(vt.key[:])
	return errors.Join(werr, f.Close())
}

// Close persists the sliding Bloom filter for minutes that were successfully
// written and closes the directory root.
func (vt *VisitorTracker) Close() error {
	vt.mu.Lock()
	dirty := vt.persistedDirty
	var snap []byte
	if dirty {
		snap = vt.persistedSeen.Bytes()
		vt.persistedDirty = false
	}
	vt.mu.Unlock()
	var perr error
	if dirty {
		perr = vt.writeBloom(snap)
	}
	return errors.Join(perr, vt.root.Close())
}

func (vt *VisitorTracker) writeBloom(data []byte) error {
	tmp := visitorBloomFile + extTmp
	f, err := vt.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		_ = vt.root.Remove(tmp)
		return err
	}
	return vt.root.Rename(tmp, visitorBloomFile)
}

func hmacPair(key []byte, domain, value string) (uint64, uint64) {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(domain))
	mac.Write([]byte{0})
	mac.Write([]byte(value))
	sum := mac.Sum(nil)
	return binary.LittleEndian.Uint64(sum[0:8]), binary.LittleEndian.Uint64(sum[8:16])
}

// HashAccount computes a non-reversible 64-bit keyed hash for an authenticated
// account ID, used purely for in-memory HLL/Bloom updates.
func (vt *VisitorTracker) HashAccount(accountID string) (uint64, uint64) {
	return hmacPair(vt.key[:], "acct", accountID)
}

// HashAnonymous computes a daily-rotating ephemeral 64-bit hash (key lives in
// RAM only and rotates at UTC midnight so it cannot correlate across days).
func (vt *VisitorTracker) HashAnonymous(now time.Time, fingerprint string) (uint64, uint64) {
	day := now.UTC().Unix() / 86400
	vt.mu.Lock()
	if day != vt.dayNum {
		_, _ = rand.Read(vt.dayKey[:])
		vt.dayNum = day
	}
	k := vt.dayKey
	vt.mu.Unlock()
	return hmacPair(k[:], "anon", fingerprint)
}

// VisitorEvent describes one qualifying user-facing request without storing
// raw identity.
type VisitorEvent struct {
	At         time.Time
	Kind       VisitorKind
	Hash1      uint64
	Hash2      uint64
	Failed     bool
	NewBrowser bool // true when stateless 1-bit gf_seen cookie was absent
	Arrival    bool // true on non-same-origin document navigation (Sec-Fetch-Site)
	Route      string
	IssueID    string
}

func newVisitorMinute() *visitorMinute {
	return &visitorMinute{
		accounts: &HLL{},
		anon:     &HLL{},
		services: &HLL{},
		affected: &HLL{},
	}
}

// Observe folds one qualifying request into the minute's non-reversible sketches.
func (vt *VisitorTracker) Observe(ev VisitorEvent) (isNew bool) {
	minute := ev.At.UTC().Unix() / 60
	vt.mu.Lock()
	defer vt.mu.Unlock()
	m := vt.minuteLocked(minute)
	switch ev.Kind {
	case VisitorAccount:
		isNew = vt.observeAccountLocked(m, ev)
	case VisitorService:
		if ev.Hash1 != 0 {
			m.services.Add(ev.Hash1)
		}
	case VisitorAnonymous:
		isNew = observeAnonymous(m, ev)
	}
	vt.observeIssueLocked(m, ev.IssueID, ev.Kind, ev.Hash1, ev.Failed)
	return isNew
}

// BindTrace remembers the non-reversible visitor hash for an active root span
// (keyed by traceID + spanID so concurrent requests sharing a W3C trace ID
// cannot cross-contaminate) so the collector can attribute finalized issues.
func (vt *VisitorTracker) BindTrace(traceID, spanID string, kind VisitorKind, hash1 uint64) {
	if vt == nil || traceID == "" || spanID == "" || hash1 == 0 || kind == VisitorService {
		return
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	k := traceBindKey{traceID: traceID, spanID: spanID}
	entry := traceVisitor{key: k, kind: kind, hash1: hash1}
	if el, ok := vt.traceVisitors[k]; ok {
		el.Value = entry
		vt.traceOrder.MoveToBack(el)
		return
	}
	if len(vt.traceVisitors) >= maxTraceBindings {
		if front := vt.traceOrder.Front(); front != nil {
			old := front.Value.(traceVisitor)
			vt.traceOrder.Remove(front)
			delete(vt.traceVisitors, old.key)
		}
	}
	vt.traceVisitors[k] = vt.traceOrder.PushBack(entry)
}

// ObserveTraceIssue consumes any bound visitor hash for (traceID, spanID) and,
// when issueID is non-empty, attributes the finalized failed trace to the
// affected user. An empty issueID clears the binding for completed non-error
// or dropped traces; an empty spanID clears all bindings for traceID when an
// unfinished trace is evicted from the collector.
func (vt *VisitorTracker) ObserveTraceIssue(at time.Time, traceID, spanID, issueID string) {
	if vt == nil || traceID == "" {
		return
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	if spanID == "" {
		vt.clearTraceLocked(traceID)
		return
	}
	k := traceBindKey{traceID: traceID, spanID: spanID}
	el, ok := vt.traceVisitors[k]
	if !ok {
		return
	}
	tv := el.Value.(traceVisitor)
	vt.traceOrder.Remove(el)
	delete(vt.traceVisitors, k)
	if issueID == "" {
		return
	}
	m := vt.minuteLocked(at.UTC().Unix() / 60)
	m.affected.Add(tv.hash1)
	vt.observeIssueLocked(m, issueID, tv.kind, tv.hash1, true)
}

func (vt *VisitorTracker) clearTraceLocked(traceID string) {
	for el := vt.traceOrder.Front(); el != nil; {
		next := el.Next()
		tv := el.Value.(traceVisitor)
		if tv.key.traceID == traceID {
			vt.traceOrder.Remove(el)
			delete(vt.traceVisitors, tv.key)
		}
		el = next
	}
}

func (vt *VisitorTracker) minuteLocked(minute int64) *visitorMinute {
	m := vt.minutes[minute]
	if m == nil {
		m = newVisitorMinute()
		vt.minutes[minute] = m
	}
	return m
}

func (vt *VisitorTracker) observeAccountLocked(m *visitorMinute, ev VisitorEvent) (isNew bool) {
	if ev.Hash1 == 0 {
		return false
	}
	m.accounts.Add(ev.Hash1)
	if vt.seen.TestAndAdd(ev.Hash1, ev.Hash2) {
		m.newAcct++
		m.recordNewSeen(ev.Hash1, ev.Hash2)
		isNew = true
	}
	if ev.Failed {
		m.affected.Add(ev.Hash1)
	}
	return isNew
}

const maxMinuteNewSeen = 1024

func (m *visitorMinute) recordNewSeen(h1, h2 uint64) {
	if m.newBloom != nil {
		m.newBloom.TestAndAdd(h1, h2)
		return
	}
	if len(m.newSeen) >= maxMinuteNewSeen {
		b := &SeenBloom{}
		for _, pair := range m.newSeen {
			b.TestAndAdd(pair[0], pair[1])
		}
		m.newSeen = nil
		b.TestAndAdd(h1, h2)
		m.newBloom = b
		return
	}
	m.newSeen = append(m.newSeen, [2]uint64{h1, h2})
}

func observeAnonymous(m *visitorMinute, ev VisitorEvent) (isNew bool) {
	if ev.Hash1 != 0 {
		m.anon.Add(ev.Hash1)
		if ev.Failed {
			m.affected.Add(ev.Hash1)
		}
	}
	if ev.NewBrowser {
		m.newAnon++
		isNew = true
	}
	if ev.Arrival {
		m.arrivals++
	}
	return isNew
}

func (vt *VisitorTracker) observeIssueLocked(m *visitorMinute, issueID string, kind VisitorKind, hash1 uint64, failed bool) {
	if !failed || issueID == "" || hash1 == 0 || kind == VisitorService {
		return
	}
	ih := vt.issues[issueID]
	if ih == nil && len(vt.issues) < MaxIssues {
		ih = &HLL{}
		vt.issues[issueID] = ih
	}
	if ih != nil {
		ih.Add(hash1)
	}
	addMinuteIssue(m, issueID, hash1)
}

func addMinuteIssue(m *visitorMinute, issueID string, hash1 uint64) {
	if m == nil {
		return
	}
	if m.issues == nil {
		m.issues = map[string]*HLL{}
	}
	mh := m.issues[issueID]
	if mh == nil && len(m.issues) < maxMinuteIssues {
		mh = &HLL{}
		m.issues[issueID] = mh
	}
	if mh != nil {
		mh.Add(hash1)
	}
}

// IssueAffected returns the estimated distinct humans affected by issueID
// since startup (0 if unknown).
func (vt *VisitorTracker) IssueAffected(issueID string) int64 {
	if vt == nil || issueID == "" {
		return 0
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	if h := vt.issues[issueID]; h != nil {
		return h.Count()
	}
	return 0
}

func mergeVisitorMinute(dst, src *visitorMinute) {
	dst.accounts.Merge(src.accounts)
	dst.anon.Merge(src.anon)
	dst.services.Merge(src.services)
	dst.affected.Merge(src.affected)
	dst.newAcct += src.newAcct
	dst.newAnon += src.newAnon
	dst.arrivals += src.arrivals
	for id, h := range src.issues {
		if dst.issues == nil {
			dst.issues = map[string]*HLL{}
		}
		if dst.issues[id] == nil && len(dst.issues) < maxMinuteIssues {
			dst.issues[id] = &HLL{}
		}
		if dst.issues[id] != nil {
			dst.issues[id].Merge(h)
		}
	}
	for _, pair := range src.newSeen {
		dst.recordNewSeen(pair[0], pair[1])
	}
	if src.newBloom != nil {
		if dst.newBloom == nil {
			dst.newBloom = &SeenBloom{}
			for _, pair := range dst.newSeen {
				dst.newBloom.TestAndAdd(pair[0], pair[1])
			}
			dst.newSeen = nil
		}
		dst.newBloom.Merge(src.newBloom)
	}
}

func encodeVisitorMinutes(minutes map[int64]*visitorMinute, midnight int64) []byte {
	keys := make([]int64, 0, len(minutes))
	for k := range minutes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []byte
	for _, k := range keys {
		orig := time.Unix(k*60, 0).UTC()
		ts := time.Unix(max(k, midnight)*60, 0).UTC()
		out = appendVisitorLine(out, ts, orig, minutes[k])
	}
	return out
}

const maxPendingVisitorMinutes = 120

func (vt *VisitorTracker) stageFlushLocked(current int64, all bool) {
	for k, m := range vt.minutes {
		if !all && k >= current {
			continue
		}
		delete(vt.minutes, k)
		if existing := vt.pendingFlush[k]; existing != nil {
			mergeVisitorMinute(existing, m)
		} else {
			vt.pendingFlush[k] = m
		}
	}
	// Cap pendingFlush when writes fail repeatedly for non-disk-full reasons so
	// unpersisted minutes cannot grow memory without bound.
	if len(vt.pendingFlush) > maxPendingVisitorMinutes {
		keys := make([]int64, 0, len(vt.pendingFlush))
		for k := range vt.pendingFlush {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys[:len(keys)-maxPendingVisitorMinutes] {
			delete(vt.pendingFlush, k)
		}
	}
}

func (vt *VisitorTracker) promotePersistedSeenLocked(minutes map[int64]*visitorMinute) {
	for _, m := range minutes {
		for _, pair := range m.newSeen {
			if vt.persistedSeen.TestAndAdd(pair[0], pair[1]) {
				vt.persistedDirty = true
			}
		}
		if m.newBloom != nil && vt.persistedSeen.Merge(m.newBloom) {
			vt.persistedDirty = true
		}
	}
}

func (vt *VisitorTracker) persistBloomIfDirty() {
	vt.mu.Lock()
	dirty := vt.persistedDirty
	var snap []byte
	if dirty {
		snap = vt.persistedSeen.Bytes()
		vt.persistedDirty = false
	}
	vt.mu.Unlock()
	if !dirty {
		return
	}
	if err := vt.writeBloom(snap); err != nil {
		vt.mu.Lock()
		vt.persistedDirty = true
		vt.mu.Unlock()
	}
}

// Drop removes unpersisted minutes strictly older than before without marking
// their accounts as persisted in the on-disk Bloom filter. Used when the disk
// budget forces dropping stale backlog.
func (vt *VisitorTracker) Drop(before time.Time) int {
	if vt == nil {
		return 0
	}
	cutoff := before.UTC().Unix() / 60
	vt.mu.Lock()
	defer vt.mu.Unlock()
	dropped := 0
	for k := range vt.minutes {
		if k < cutoff {
			delete(vt.minutes, k)
			dropped++
		}
	}
	for k := range vt.pendingFlush {
		if k < cutoff {
			delete(vt.pendingFlush, k)
			dropped++
		}
	}
	return dropped
}

// Take removes finished minutes before now (or all when all=true) and encodes
// them as compact JSONL lines for visitors-YYYYMMDD.jsonl, and persists the
// seen Bloom filter for the taken minutes.
func (vt *VisitorTracker) Take(now time.Time, all bool) []byte {
	current := now.UTC().Unix() / 60
	midnight := now.UTC().Truncate(24*time.Hour).Unix() / 60
	vt.mu.Lock()
	vt.stageFlushLocked(current, all)
	taken := map[int64]*visitorMinute{}
	for k, m := range vt.pendingFlush {
		if all || k < current {
			taken[k] = m
			delete(vt.pendingFlush, k)
		}
	}
	vt.promotePersistedSeenLocked(taken)
	out := encodeVisitorMinutes(taken, midnight)
	vt.mu.Unlock()
	vt.persistBloomIfDirty()
	return out
}

func (vt *VisitorTracker) rlockFlush() {
	if vt != nil {
		vt.flushMu.RLock()
	}
}

func (vt *VisitorTracker) runlockFlush() {
	if vt != nil {
		vt.flushMu.RUnlock()
	}
}

// Flush stages finished minutes (or all when all=true) and passes them to
// write while holding flushMu. If write returns an error, the staged batch
// remains in pendingFlush for retry and stays visible to concurrent readers
// until persistence succeeds, and unpersisted accounts are not written to the
// on-disk Bloom filter.
func (vt *VisitorTracker) Flush(now time.Time, all bool, write func([]byte) error) error {
	if vt == nil {
		return nil
	}
	vt.flushMu.Lock()
	defer vt.flushMu.Unlock()
	current := now.UTC().Unix() / 60
	midnight := now.UTC().Truncate(24*time.Hour).Unix() / 60
	vt.mu.Lock()
	vt.stageFlushLocked(current, all)
	lines := encodeVisitorMinutes(vt.pendingFlush, midnight)
	vt.mu.Unlock()
	if len(lines) == 0 {
		vt.persistBloomIfDirty()
		return nil
	}
	if err := write(lines); err != nil {
		return err
	}
	vt.mu.Lock()
	vt.promotePersistedSeenLocked(vt.pendingFlush)
	clear(vt.pendingFlush)
	vt.mu.Unlock()
	vt.persistBloomIfDirty()
	return nil
}

type liveVisitorSnap struct {
	minute   int64
	accounts *HLL
	anon     *HLL
	services *HLL
	affected *HLL
	issues   map[string]*HLL
	newAcct  int64
	newAnon  int64
	arrivals int64
}

func (vt *VisitorTracker) snapshotMinutes(from, to time.Time) []liveVisitorSnap {
	if vt == nil {
		return nil
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	out := make([]liveVisitorSnap, 0, len(vt.minutes)+len(vt.pendingFlush))
	out = appendMinuteSnaps(out, vt.pendingFlush, from, to)
	out = appendMinuteSnaps(out, vt.minutes, from, to)
	return out
}

func appendMinuteSnaps(out []liveVisitorSnap, minutes map[int64]*visitorMinute, from, to time.Time) []liveVisitorSnap {
	for minKey, m := range minutes {
		at := time.Unix(minKey*60, 0).UTC()
		if (!from.IsZero() && at.Before(from)) || (!to.IsZero() && !at.Before(to)) {
			continue
		}
		out = append(out, snapshotOneMinute(minKey, m))
	}
	return out
}

func snapshotOneMinute(minKey int64, m *visitorMinute) liveVisitorSnap {
	snap := liveVisitorSnap{
		minute:   minKey,
		accounts: m.accounts.Clone(),
		anon:     m.anon.Clone(),
		services: m.services.Clone(),
		affected: m.affected.Clone(),
		newAcct:  m.newAcct,
		newAnon:  m.newAnon,
		arrivals: m.arrivals,
	}
	if len(m.issues) > 0 {
		snap.issues = make(map[string]*HLL, len(m.issues))
		for id, h := range m.issues {
			snap.issues[id] = h.Clone()
		}
	}
	return snap
}

func appendVisitorLine(b []byte, at, orig time.Time, m *visitorMinute) []byte {
	b = append(b, `{"time":"`...)
	b = at.UTC().AppendFormat(b, time.RFC3339)
	b = append(b, '"')
	if !orig.IsZero() && !orig.Equal(at) {
		b = append(b, `,"orig":"`...)
		b = orig.UTC().AppendFormat(b, time.RFC3339)
		b = append(b, '"')
	}
	if s := m.accounts.Encode(); s != "" {
		b = append(b, `,"acct":"`...)
		b = append(b, s...)
		b = append(b, '"')
	}
	if s := m.anon.Encode(); s != "" {
		b = append(b, `,"anon":"`...)
		b = append(b, s...)
		b = append(b, '"')
	}
	if s := m.services.Encode(); s != "" {
		b = append(b, `,"svc":"`...)
		b = append(b, s...)
		b = append(b, '"')
	}
	if s := m.affected.Encode(); s != "" {
		b = append(b, `,"aff":"`...)
		b = append(b, s...)
		b = append(b, '"')
	}
	if m.newAcct > 0 {
		b = append(b, `,"new_acct":`...)
		b = strconv.AppendInt(b, m.newAcct, 10)
	}
	if m.newAnon > 0 {
		b = append(b, `,"new_anon":`...)
		b = strconv.AppendInt(b, m.newAnon, 10)
	}
	if m.arrivals > 0 {
		b = append(b, `,"arrivals":`...)
		b = strconv.AppendInt(b, m.arrivals, 10)
	}
	b = appendVisitorIssues(b, m.issues)
	return append(b, "}\n"...)
}

func appendVisitorIssues(b []byte, issues map[string]*HLL) []byte {
	if len(issues) == 0 {
		return b
	}
	keys := make([]string, 0, len(issues))
	for id, h := range issues {
		if h != nil && !h.Empty() {
			keys = append(keys, id)
		}
	}
	if len(keys) == 0 {
		return b
	}
	slices.Sort(keys)
	b = append(b, `,"iss":{`...)
	for i, id := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendJSONString(b, id)
		b = append(b, `:"`...)
		b = append(b, issues[id].Encode()...)
		b = append(b, '"')
	}
	return append(b, '}')
}

func visitorLineTime(line []byte) (time.Time, bool) {
	if s, ok := stringField(line, `"orig":`); ok {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t, true
		}
	}
	return lineTime(line)
}

func inVisitorRange(at, fromMin, to time.Time) bool {
	if !fromMin.IsZero() && at.Before(fromMin) {
		return false
	}
	return to.IsZero() || at.Before(to)
}

func initIssueHLLs(issueIDs []string) map[string]*HLL {
	merged := make(map[string]*HLL, len(issueIDs))
	for _, id := range issueIDs {
		if id != "" {
			merged[id] = &HLL{}
		}
	}
	return merged
}

func countIssueHLLs(merged map[string]*HLL) map[string]int64 {
	out := make(map[string]int64, len(merged))
	for id, h := range merged {
		out[id] = h.Count()
	}
	return out
}

// IssuesAffected returns the estimated distinct humans affected by each
// requested issueID in a single scan over persisted visitor files plus live
// in-memory minutes. Visitor sketches are aggregated in 1-minute UTC buckets,
// so [from, to) includes every 1-minute bucket overlapping the requested range
// (i.e. bucket start in [from.UTC().Truncate(time.Minute), to)). Zero from or
// to leaves that bound open.
func (s *Store) IssuesAffected(from, to time.Time, issueIDs []string, live *VisitorTracker) (map[string]int64, error) {
	if !from.IsZero() && !to.IsZero() && !to.After(from) {
		return nil, nil
	}
	merged := initIssueHLLs(issueIDs)
	if len(merged) == 0 {
		return nil, nil
	}
	fromMin := from
	if !fromMin.IsZero() {
		fromMin = fromMin.UTC().Truncate(time.Minute)
	}
	live.rlockFlush()
	defer live.runlockFlush()
	// Scan with an open upper bound because delayed retries across UTC midnight
	// land in a later day's file with "time" clamped to 00:00Z and the true
	// event minute preserved in "orig"; inVisitorRange filters exact bounds.
	err := s.scan(KindVisitors, fromMin, time.Time{}, false, false, func(line []byte) bool {
		if at, ok := visitorLineTime(line); ok && inVisitorRange(at, fromMin, to) {
			foldIssueHLLs(line, merged)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	for _, sn := range live.snapshotMinutes(fromMin, to) {
		for id, h := range merged {
			h.Merge(sn.issues[id])
		}
	}
	return countIssueHLLs(merged), nil
}

// IssueAffected returns the estimated distinct humans affected by issueID
// across every 1-minute UTC bucket overlapping [from, to). Zero from or to
// leaves that bound open.
func (s *Store) IssueAffected(from, to time.Time, issueID string, live *VisitorTracker) (int64, error) {
	if issueID == "" {
		return 0, nil
	}
	counts, err := s.IssuesAffected(from, to, []string{issueID}, live)
	if err != nil {
		return 0, err
	}
	return counts[issueID], nil
}

func foldIssueHLLs(line []byte, merged map[string]*HLL) {
	i := bytes.Index(line, []byte(`"iss":{`))
	if i < 0 {
		return
	}
	sub := line[i+len(`"iss":`):]
	end := bytes.IndexByte(sub, '}')
	if end < 0 {
		return
	}
	var m map[string]string
	if err := json.Unmarshal(sub[:end+1], &m); err != nil {
		return
	}
	for id, enc := range m {
		if target := merged[id]; target != nil && enc != "" {
			target.Merge(DecodeHLL(enc))
		}
	}
}

// Visitors reads and merges non-reversible unique-user sketches over [from, to)
// in step buckets, plus any live in-memory minutes from live without dropping
// or double-counting across a concurrent flush or same-minute restart.
func (s *Store) Visitors(from, to time.Time, step time.Duration, live *VisitorTracker) (VisitorSummary, []VisitorPoint, error) {
	from, step, steps, err := visitorWindow(from, to, step)
	if err != nil {
		return VisitorSummary{}, nil, err
	}
	live.rlockFlush()
	defer live.runlockFlush()
	a := newVisitorAcc(from, to, step, steps)
	// Open upper scan bound so delayed retries written into later UTC day files
	// (with original minute in "orig") are included before a.foldLine filters to [from, to).
	if err := s.scan(KindVisitors, from, time.Time{}, false, false, a.foldLine); err != nil {
		return VisitorSummary{}, nil, err
	}
	a.foldLive(live.snapshotMinutes(from, to))
	accN, anonN := a.acc.Count(), a.anon.Count()
	sum := VisitorSummary{
		Unique:        accN + anonN,
		Accounts:      accN,
		Anonymous:     anonN,
		Services:      a.svc.Count(),
		NewUsers:      a.newAcct + a.newAnon,
		NewAccounts:   a.newAcct,
		NewVisitors:   a.newAnon,
		Arrivals:      a.arrivals,
		Affected:      a.aff.Count(),
		ActiveNow:     s.activeNowVisitorsLocked(to, live),
		DaysAvailable: len(a.daysSeen),
	}
	return sum, a.points(), nil
}

func visitorWindow(from, to time.Time, step time.Duration) (time.Time, time.Duration, int, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return time.Time{}, 0, 0, errors.New("telemetry: visitors need From before To")
	}
	if step < time.Minute || step%time.Minute != 0 {
		step = time.Minute
	}
	from = from.UTC().Truncate(step)
	steps := int(to.Sub(from) / step)
	if to.Sub(from)%step != 0 {
		steps++
	}
	if steps > maxStatsPoints {
		steps = maxStatsPoints
	}
	return from, step, steps, nil
}

type visitorAcc struct {
	from, to time.Time
	step     time.Duration
	pts      []*visitorMinute
	acc      *HLL
	anon     *HLL
	svc      *HLL
	aff      *HLL
	newAcct  int64
	newAnon  int64
	arrivals int64
	daysSeen map[int64]bool
}

func newVisitorAcc(from, to time.Time, step time.Duration, steps int) *visitorAcc {
	pts := make([]*visitorMinute, steps)
	for i := range pts {
		pts[i] = newVisitorMinute()
	}
	return &visitorAcc{
		from:     from,
		to:       to,
		step:     step,
		pts:      pts,
		acc:      &HLL{},
		anon:     &HLL{},
		svc:      &HLL{},
		aff:      &HLL{},
		daysSeen: map[int64]bool{},
	}
}

func (a *visitorAcc) foldLive(snaps []liveVisitorSnap) {
	for _, sn := range snaps {
		at := time.Unix(sn.minute*60, 0).UTC()
		a.daysSeen[at.Unix()/86400] = true
		a.mergeBucket(at, sn.accounts, sn.anon, sn.services, sn.affected, sn.newAcct, sn.newAnon, sn.arrivals)
	}
}

func (a *visitorAcc) mergeBucket(at time.Time, aH, nH, sH, fH *HLL, na, nv, ar int64) {
	a.acc.Merge(aH)
	a.anon.Merge(nH)
	a.svc.Merge(sH)
	a.aff.Merge(fH)
	a.newAcct += na
	a.newAnon += nv
	a.arrivals += ar
	if i := int(at.Sub(a.from) / a.step); i >= 0 && i < len(a.pts) {
		a.pts[i].accounts.Merge(aH)
		a.pts[i].anon.Merge(nH)
		a.pts[i].affected.Merge(fH)
		a.pts[i].newAcct += na
		a.pts[i].newAnon += nv
	}
}

func decodeHLLField(line []byte, key string) *HLL {
	if enc, ok := stringField(line, key); ok {
		return DecodeHLL(enc)
	}
	return nil
}

func (a *visitorAcc) foldLine(line []byte) bool {
	at, ok := visitorLineTime(line)
	if !ok || at.Before(a.from) || !at.Before(a.to) {
		return true
	}
	a.daysSeen[at.UTC().Unix()/86400] = true
	na, _ := intField(line, `"new_acct":`)
	nv, _ := intField(line, `"new_anon":`)
	ar, _ := intField(line, `"arrivals":`)
	a.mergeBucket(at,
		decodeHLLField(line, `"acct":`),
		decodeHLLField(line, `"anon":`),
		decodeHLLField(line, `"svc":`),
		decodeHLLField(line, `"aff":`),
		max(na, 0), max(nv, 0), max(ar, 0))
	return true
}

func (a *visitorAcc) points() []VisitorPoint {
	out := make([]VisitorPoint, len(a.pts))
	for i, pm := range a.pts {
		out[i] = VisitorPoint{
			Time:     a.from.Add(time.Duration(i) * a.step),
			Unique:   pm.accounts.Count() + pm.anon.Count(),
			NewUsers: pm.newAcct + pm.newAnon,
			Affected: pm.affected.Count(),
		}
	}
	return out
}

func (s *Store) activeNowVisitorsLocked(to time.Time, live *VisitorTracker) int64 {
	nowAcc, nowAnon := &HLL{}, &HLL{}
	fiveMin := to.Add(-5 * time.Minute).UTC().Truncate(time.Minute)
	_ = s.scan(KindVisitors, fiveMin, time.Time{}, false, false, func(line []byte) bool {
		at, ok := visitorLineTime(line)
		if !ok || at.Before(fiveMin) || !at.Before(to) {
			return true
		}
		nowAcc.Merge(decodeHLLField(line, `"acct":`))
		nowAnon.Merge(decodeHLLField(line, `"anon":`))
		return true
	})
	for _, sn := range live.snapshotMinutes(fiveMin, to) {
		nowAcc.Merge(sn.accounts)
		nowAnon.Merge(sn.anon)
	}
	return nowAcc.Count() + nowAnon.Count()
}
