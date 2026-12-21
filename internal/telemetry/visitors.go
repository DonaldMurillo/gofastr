package telemetry

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
)

// KindVisitors is the per-day non-reversible unique-user rollup file
// (visitors-YYYYMMDD.jsonl), retained for 35 days so WAU/MAU stay accurate
// even when raw logs/traces expire at 14 days.
const KindVisitors = "visitors"

// DefaultVisitorRetention keeps daily distinct sketches long enough for 30-day MAU.
const DefaultVisitorRetention = 35 * 24 * time.Hour

const (
	visitorKeyFile   = "telemetry.key"
	visitorBloomFile = "visitors.bloom"
)

// VisitorKind classifies a request's actor without persisting who they are.
type VisitorKind uint8

const (
	VisitorAnonymous VisitorKind = iota
	VisitorAccount
	VisitorService
)

// VisitorTracker counts unique users, new users, and affected users using
// non-reversible keyed hashes, HyperLogLog sketches, and a fixed-size Bloom
// filter. No user ID, email, IP, or session token is ever written to disk.
type VisitorTracker struct {
	root    *os.Root
	key     [32]byte
	dayKey  [32]byte
	dayNum  int64
	mu      sync.Mutex
	seen    SeenBloom
	dirty   bool
	minutes map[int64]*visitorMinute
	// routeHLL and issueHLL track recent unique affected/active users in RAM
	// per minute-bucketed key, flushed into stats/visitors without storing IDs.
	issues map[string]*HLL
}

type visitorMinute struct {
	accounts *HLL
	anon     *HLL
	services *HLL
	affected *HLL
	newAcct  int64
	newAnon  int64
	arrivals int64
}

// VisitorSummary is the merged unique-user picture over a time range.
type VisitorSummary struct {
	// Unique is total distinct humans (accounts + anonymous visitors).
	Unique int64
	// Accounts is distinct authenticated accounts.
	Accounts int64
	// Anonymous is distinct anonymous visitors (from ephemeral daily hash or arrivals).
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

// NewVisitorTracker opens or initializes the local non-reversible key and
// seen-filter inside dir.
func NewVisitorTracker(dir string) (*VisitorTracker, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("telemetry: visitors open %s: %w", dir, err)
	}
	vt := &VisitorTracker{
		root:    root,
		dayNum:  time.Now().UTC().Unix() / 86400,
		minutes: map[int64]*visitorMinute{},
		issues:  map[string]*HLL{},
	}
	if err := vt.loadOrCreateKey(); err != nil {
		_ = root.Close()
		return nil, err
	}
	_, _ = rand.Read(vt.dayKey[:])
	if data, err := root.ReadFile(visitorBloomFile); err == nil {
		vt.seen.Load(data)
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

// Close persists the non-reversible Bloom filter and closes the directory root.
func (vt *VisitorTracker) Close() error {
	vt.mu.Lock()
	dirty := vt.dirty
	var snap [16 << 10]byte
	if dirty {
		copy(snap[:], vt.seen.Bytes())
		vt.dirty = false
	}
	vt.mu.Unlock()
	var perr error
	if dirty {
		perr = vt.writeBloom(snap[:])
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
	if err := errors.Join(werr, f.Close()); err != nil {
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
	vt.observeIssueLocked(ev)
	return isNew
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
		vt.dirty = true
		isNew = true
	}
	if ev.Failed {
		m.affected.Add(ev.Hash1)
	}
	return isNew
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

func (vt *VisitorTracker) observeIssueLocked(ev VisitorEvent) {
	if !ev.Failed || ev.IssueID == "" || ev.Hash1 == 0 || ev.Kind == VisitorService {
		return
	}
	ih := vt.issues[ev.IssueID]
	if ih == nil && len(vt.issues) < MaxIssues {
		ih = &HLL{}
		vt.issues[ev.IssueID] = ih
	}
	if ih != nil {
		ih.Add(ev.Hash1)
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

// Take removes finished minutes before now (or all when all=true) and encodes
// them as compact JSONL lines for visitors-YYYYMMDD.jsonl, and persists the
// seen Bloom filter if updated.
func (vt *VisitorTracker) Take(now time.Time, all bool) []byte {
	current := now.UTC().Unix() / 60
	midnight := now.UTC().Truncate(24*time.Hour).Unix() / 60
	vt.mu.Lock()
	var keys []int64
	for k := range vt.minutes {
		if all || k < current {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var out []byte
	for _, k := range keys {
		m := vt.minutes[k]
		delete(vt.minutes, k)
		ts := time.Unix(max(k, midnight)*60, 0).UTC()
		out = appendVisitorLine(out, ts, m)
	}
	dirty := vt.dirty
	var snap [16 << 10]byte
	if dirty {
		copy(snap[:], vt.seen.Bytes())
		vt.dirty = false
	}
	vt.mu.Unlock()
	if dirty {
		_ = vt.writeBloom(snap[:])
	}
	return out
}

// SnapshotInto merges in-memory (unflushed) visitor minutes into the summary
// and points for [from, to) so live dashboards never lag behind by a minute.
func (vt *VisitorTracker) SnapshotInto(from, to time.Time, step time.Duration, acc, anon, svc, aff *HLL, pts []*visitorMinute, newAcct, newAnon, arrivals *int64) {
	if vt == nil {
		return
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	for minKey, m := range vt.minutes {
		at := time.Unix(minKey*60, 0).UTC()
		if at.Before(from) || !at.Before(to) {
			continue
		}
		acc.Merge(m.accounts)
		anon.Merge(m.anon)
		svc.Merge(m.services)
		aff.Merge(m.affected)
		*newAcct += m.newAcct
		*newAnon += m.newAnon
		*arrivals += m.arrivals
		if len(pts) > 0 && step > 0 {
			i := int(at.Sub(from) / step)
			if i >= 0 && i < len(pts) {
				pts[i].accounts.Merge(m.accounts)
				pts[i].anon.Merge(m.anon)
				pts[i].affected.Merge(m.affected)
				pts[i].newAcct += m.newAcct
				pts[i].newAnon += m.newAnon
			}
		}
	}
}

func appendVisitorLine(b []byte, at time.Time, m *visitorMinute) []byte {
	b = append(b, `{"time":"`...)
	b = at.UTC().AppendFormat(b, time.RFC3339)
	b = append(b, '"')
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
	return append(b, "}\n"...)
}

// Visitors reads and merges non-reversible unique-user sketches over [from, to)
// in step buckets, plus any live in-memory minutes from live.
func (s *Store) Visitors(from, to time.Time, step time.Duration, live *VisitorTracker) (VisitorSummary, []VisitorPoint, error) {
	from, step, steps, err := visitorWindow(from, to, step)
	if err != nil {
		return VisitorSummary{}, nil, err
	}
	a := newVisitorAcc(from, to, step, steps)
	if err := s.scan(KindVisitors, from, to, false, false, a.foldLine); err != nil {
		return VisitorSummary{}, nil, err
	}
	if live != nil {
		live.SnapshotInto(from, to, step, a.acc, a.anon, a.svc, a.aff, a.pts, &a.newAcct, &a.newAnon, &a.arrivals)
		if a.hasActivity() {
			a.daysSeen[to.UTC().Unix()/86400] = true
		}
	}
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
		ActiveNow:     s.activeNowVisitors(to, live),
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

func (a *visitorAcc) hasActivity() bool {
	return !a.acc.Empty() || !a.anon.Empty() || a.newAcct > 0 || a.newAnon > 0 || a.arrivals > 0
}

func decodeHLLField(line []byte, key string) *HLL {
	if enc, ok := stringField(line, key); ok {
		return DecodeHLL(enc)
	}
	return nil
}

func (a *visitorAcc) foldLine(line []byte) bool {
	at, ok := lineTime(line)
	if !ok || at.Before(a.from) || !at.Before(a.to) {
		return true
	}
	a.daysSeen[at.UTC().Unix()/86400] = true
	aH := decodeHLLField(line, `"acct":`)
	nH := decodeHLLField(line, `"anon":`)
	sH := decodeHLLField(line, `"svc":`)
	fH := decodeHLLField(line, `"aff":`)
	a.acc.Merge(aH)
	a.anon.Merge(nH)
	a.svc.Merge(sH)
	a.aff.Merge(fH)
	na, _ := intField(line, `"new_acct":`)
	nv, _ := intField(line, `"new_anon":`)
	ar, _ := intField(line, `"arrivals":`)
	na, nv, ar = max(na, 0), max(nv, 0), max(ar, 0)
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

func (s *Store) activeNowVisitors(to time.Time, live *VisitorTracker) int64 {
	nowAcc, nowAnon := &HLL{}, &HLL{}
	fiveMin := to.Add(-5 * time.Minute)
	if live != nil {
		var d1, d2, d3 int64
		live.SnapshotInto(fiveMin, to, time.Minute, nowAcc, nowAnon, &HLL{}, &HLL{}, nil, &d1, &d2, &d3)
	}
	_ = s.scan(KindVisitors, fiveMin, to, false, false, func(line []byte) bool {
		at, ok := lineTime(line)
		if !ok || at.Before(fiveMin) || !at.Before(to) {
			return true
		}
		nowAcc.Merge(decodeHLLField(line, `"acct":`))
		nowAnon.Merge(decodeHLLField(line, `"anon":`))
		return true
	})
	return nowAcc.Count() + nowAnon.Count()
}
