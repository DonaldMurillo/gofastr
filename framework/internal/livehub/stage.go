package livehub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// ErrNoCommitQueue refuses a change staged in a transaction that carries
// no commit queue: nothing would hold it until the commit.
var ErrNoCommitQueue = errors.New("live: Changed inside a transaction with no commit queue; carry the transaction with db.WithTxQueue and run the queue after Commit")

// Value bounds.
const (
	MaxPatch      = 4 << 10  // bytes of one encoded Send patch
	MaxValue      = 16 << 10 // bytes of one encoded Values object
	MaxValueDepth = 16       // nesting of a patch or a value
	maxAudiences  = 16       // audiences one NotifyTo names
)

// group is one tenant's share of a commit, as it goes on the wire and to
// the streams here.
type group struct {
	T     string       `json:"t"`
	C     []wireChange `json:"c,omitempty"`
	W     []string     `json:"w,omitempty"` // entities written past the specific-change bound: every address they feed bumps
	B     []wireBump   `json:"b,omitempty"`
	Check *wireCheck   `json:"check,omitempty"`
	R     bool         `json:"r,omitempty"` // the commit passed a bound: every stream of the tenant rechecks and resets
	A     bool         `json:"a,omitempty"` // with R, the resets did not fit either: every stream of every tenant rechecks and resets
}

// wireChange is one committed write: the entity, the record's id and,
// per By column, every value it held. A By column missing from V is
// unknown.
type wireChange struct {
	E string              `json:"e"`
	I string              `json:"i,omitempty"`
	V map[string][]string `json:"v,omitempty"`
}

// wireBump is an explicit bump of one address: Notify, NotifyTo (To
// names the audiences) or Send (Pv, V and P carry the value patch).
type wireBump struct {
	K  string          `json:"k"`
	To []string        `json:"to,omitempty"`
	Pv string          `json:"pv,omitempty"`
	V  string          `json:"v,omitempty"`
	P  json.RawMessage `json:"p,omitempty"`
}

// wireCheck names what must rerun its joins before the commit's bumps
// go out: every membership of some users, every member of some
// addresses, or every stream of the tenant.
type wireCheck struct {
	Users []string `json:"users,omitempty"`
	Addrs []string `json:"addrs,omitempty"`
	All   bool     `json:"all,omitempty"`
}

// staged is one thing a write stages.
type staged struct {
	tenant string
	change *wireChange
	bump   *wireBump
	check  *wireCheck
}

func (s staged) size() int {
	var v any = s.check
	switch {
	case s.change != nil:
		v = s.change
	case s.bump != nil:
		v = s.bump
	}
	raw, err := json.Marshal(v)
	if err != nil {
		// Unencodable: count it past the bound, so the batch resets.
		return MaxEnvelope + 1
	}
	return len(raw) + len(s.tenant) + 8
}

// Changed is Stage for the CRUD routes, which have no error to return: a
// refused change is logged, once per hub.
func (h *Hub) Changed(ctx context.Context, entity, id string, values map[string]any) {
	if err := h.Stage(ctx, entity, id, values); err != nil {
		h.refuseOnce.Do(func() {
			h.env.Logger.Error("live: a CRUD write reached no page", "entity", entity, "err", err)
		})
	}
}

// Stage stages one write of entity's record id on ctx's commit queue, or
// sends it at once when ctx holds no transaction; in a transaction with
// no queue it stages nothing and returns ErrNoCommitQueue. values maps a
// column to the value it held, or to a slice of every value it held (old
// and new); a By column missing from values is unknown. A RecheckOn
// column stages a recheck of the users it names, of every stream of the
// tenant when it is unknown.
func (h *Hub) Stage(ctx context.Context, entity, id string, values map[string]any) error {
	// An App with no live data sends nothing, even with a fanout: it would
	// cost every write a publish no replica reads.
	if !h.registered() {
		return nil
	}
	c := &wireChange{E: entity, I: id, V: map[string][]string{}}
	for col, v := range values {
		c.V[col] = valueStrings(v)
	}
	if len(c.V) == 0 {
		c.V = nil
	}
	items := []staged{{tenant: tenant.GetTenantID(ctx), change: c}}
	if chk := recheckFor(h.recheckColumns(entity), c.V); chk != nil {
		items = append(items, staged{tenant: items[0].tenant, check: chk})
	}
	return h.stage(ctx, items...)
}

// recheckFor is the recheck a change with column values vals stages for
// the RecheckOn columns cols, nil when it names no one.
func recheckFor(cols []string, vals map[string][]string) *wireCheck {
	chk := &wireCheck{}
	for _, col := range cols {
		vs, ok := vals[col]
		if !ok {
			chk.All = true
			break
		}
		for _, v := range vs {
			if v != "" && !slices.Contains(chk.Users, v) {
				chk.Users = append(chk.Users, v)
			}
		}
	}
	if chk.All || len(chk.Users) > 0 {
		return chk
	}
	return nil
}

// Notify bumps c's address at p for every audience, staged like Stage.
func (h *Hub) Notify(ctx context.Context, c *ChannelSpec, p map[string]string) error {
	addr, err := liveAddress(c, p)
	if err != nil {
		return err
	}
	return h.stage(ctx, staged{tenant: tenant.GetTenantID(ctx), bump: &wireBump{K: addr}})
}

// NotifyTo bumps c's address at p for the named audiences only.
func (h *Hub) NotifyTo(ctx context.Context, c *ChannelSpec, p map[string]string, to []string) error {
	addr, err := liveAddress(c, p)
	if err != nil {
		return err
	}
	if len(to) == 0 || len(to) > maxAudiences {
		return fmt.Errorf("live: NotifyTo on %s names %d audiences; it takes 1 to %d", c.Pattern, len(to), maxAudiences)
	}
	aud := make([]string, 0, len(to))
	for _, a := range to {
		if a == "" {
			return fmt.Errorf("live: NotifyTo on %s names Deny, which no viewer holds", c.Pattern)
		}
		if !slices.Contains(aud, a) {
			aud = append(aud, a)
		}
	}
	return h.stage(ctx, staged{tenant: tenant.GetTenantID(ctx), bump: &wireBump{K: addr, To: aud}})
}

// Send moves c's value at p from revision prev to rev by merging patch,
// for every audience.
func (h *Hub) Send(ctx context.Context, c *ChannelSpec, p map[string]string, prev, rev uint64, patch map[string]any) error {
	if c.values == nil {
		return fmt.Errorf("live: Send on %s, which declares no Values", c.Pattern)
	}
	if rev <= prev {
		return fmt.Errorf("live: Send on %s moves the value from revision %d to %d; rev must be newer", c.Pattern, prev, rev)
	}
	addr, err := liveAddress(c, p)
	if err != nil {
		return err
	}
	raw, err := encodeValue(patch, MaxPatch)
	if err != nil {
		return fmt.Errorf("live: Send on %s: %w", c.Pattern, err)
	}
	return h.stage(ctx, staged{tenant: tenant.GetTenantID(ctx), bump: &wireBump{K: addr, Pv: utoa(prev), V: utoa(rev), P: raw}})
}

// RecheckAddress reruns join for every member of c's address at p.
func (h *Hub) RecheckAddress(ctx context.Context, c *ChannelSpec, p map[string]string) error {
	addr, err := liveAddress(c, p)
	if err != nil {
		return err
	}
	return h.stage(ctx, staged{tenant: tenant.GetTenantID(ctx), check: &wireCheck{Addrs: []string{addr}}})
}

// RecheckUser reruns join for every membership of userID's streams.
func (h *Hub) RecheckUser(ctx context.Context, userID string) error {
	if userID == "" {
		return errors.New("live: Recheck needs a user id")
	}
	return h.stage(ctx, staged{tenant: tenant.GetTenantID(ctx), check: &wireCheck{Users: []string{userID}}})
}

func valueStrings(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = valueString(e)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	case []byte, nil:
		return []string{valueString(v)}
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]string, rv.Len())
		for i := range rv.Len() {
			out[i] = valueString(rv.Index(i).Interface())
		}
		return out
	}
	return []string{valueString(v)}
}

// valueString is a column value as an address and a record key spell it.
func valueString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
	case float32:
		if x == float32(int64(x)) {
			return fmt.Sprint(int64(x))
		}
	}
	return fmt.Sprint(v)
}

func utoa(n uint64) string { return fmt.Sprint(n) }

// batch is what one commit queue staged, grouped by tenant: at most
// MaxStagedPerTx specific changes, past which their entity goes wide;
// at most MaxWideEntities wide entities in a group, past which the group
// resets its tenant; and at most MaxEnvelope bytes, past which every
// group resets keeping its checks, then the longest check lists, largest
// first, become a check of their whole tenant until the batch fits, and
// only when those resets do not fit either is the batch one reset of
// every tenant. A savepoint's batch
// merges into its parent's when the savepoint is released, under the
// same bounds, and is dropped with its queue on a rollback; the
// outermost batch goes out after the commit.
type batch struct {
	mu       sync.Mutex
	groups   []*group
	specific int
	size     int  // bytes the groups take in the envelope, counted high
	over     bool // size passed envelopeRoom: every group is a reset
	receipts []*Receipt
	done     bool   // the batch went out; later changes go at once
	into     *batch // the parent batch a released savepoint merged into
	hook     sync.Once
}

// add stages items, reporting false when the batch already went out.
func (b *batch) add(rc *Receipt, items ...staged) bool {
	b.mu.Lock()
	if p := b.into; p != nil {
		b.mu.Unlock()
		return p.add(rc, items...)
	}
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	b.receiptLocked(rc)
	for _, it := range items {
		b.addLocked(it)
	}
	return true
}

func (b *batch) receiptLocked(rc *Receipt) {
	if rc != nil && !slices.Contains(b.receipts, rc) {
		b.receipts = append(b.receipts, rc)
	}
}

// envelopeRoom is the bytes a batch's groups may take: the rest of
// MaxEnvelope holds the envelope's version, number and commit id.
const envelopeRoom = MaxEnvelope - 128

// groupLocked is t's group, made when t has none: a reset once the
// batch is over its bound, and the one reset of every tenant once even
// the resets did not fit.
func (b *batch) groupLocked(t string) *group {
	for _, g := range b.groups {
		if g.T == t || g.A {
			return g
		}
	}
	g := &group{T: t, R: b.over}
	b.groups = append(b.groups, g)
	if b.growLocked(groupSize(g)); b.groups[0].A {
		return b.groups[0]
	}
	return g
}

// growLocked counts n more bytes of the groups. Past envelopeRoom it
// takes one step at a time, the next only when the last did not fit:
// every group resets and keeps its checks; the tenants with the longest
// check lists, largest first and only as many as the batch needs to
// fit, get one check of their whole tenant; the batch becomes one reset
// of every tenant. So a tenant's long check list resets that tenant
// alone and widens no other tenant's checks.
func (b *batch) growLocked(n int) {
	b.size += n
	if b.size <= envelopeRoom {
		return
	}
	if !b.over {
		b.over = true
		b.refitLocked(func(g *group) { b.resetLocked(g) })
		if b.size <= envelopeRoom {
			return
		}
	}
	if b.size -= widenLargestFirst(b.groups, b.size-envelopeRoom); b.size <= envelopeRoom {
		return
	}
	b.everyTenantLocked()
}

// refitLocked applies step to every group and counts the groups again.
func (b *batch) refitLocked(step func(*group)) {
	b.size = 0
	for _, g := range b.groups {
		step(g)
		b.size += groupSize(g)
	}
}

// everyTenantLocked makes the batch, with more, one reset of every
// tenant, which keeps any check as a check of every stream.
func (b *batch) everyTenantLocked(more ...*group) {
	b.groups = resetEverything(append(b.groups, more...))
	b.over, b.specific, b.size = true, 0, groupSize(b.groups[0])
}

// groupSize is the bytes g takes in the envelope while it names nothing
// but its tenant, its flags and its checks.
func groupSize(g *group) int {
	n := jsonLen(g.T) + len(`{"t":},`) + checkSize(g.Check)
	if g.R {
		n += len(`,"r":true`)
	}
	if g.A {
		n += len(`,"a":true`)
	}
	return n
}

func checkSize(c *wireCheck) int {
	if c == nil {
		return 0
	}
	raw, _ := json.Marshal(c)
	return len(raw) + len(`,"check":`)
}

func jsonLen(s string) int {
	raw, _ := json.Marshal(s)
	return len(raw)
}

func (b *batch) addLocked(it staged) {
	g := b.groupLocked(it.tenant)
	if g.R {
		b.keepCheckLocked(g, it.check)
		return
	}
	if b.growLocked(it.size()); g.R {
		b.keepCheckLocked(b.groupLocked(it.tenant), it.check)
		return
	}
	switch {
	case it.change != nil:
		c := it.change
		switch {
		case slices.Contains(g.W, c.E):
		case b.specific >= MaxStagedPerTx:
			b.widenLocked(g, c.E)
		default:
			g.C = append(g.C, *c)
			b.specific++
		}
	case it.bump != nil:
		g.B = append(g.B, *it.bump)
	case it.check != nil:
		mergeCheck(g, it.check)
	}
}

// mergeCheck adds c to g's check. A check of the whole tenant covers
// every user and address, so it lists none.
func mergeCheck(g *group, c *wireCheck) {
	if g.Check == nil {
		g.Check = &wireCheck{}
	}
	if g.Check.All = g.Check.All || c.All; g.Check.All {
		g.Check.Users, g.Check.Addrs = nil, nil
		return
	}
	for _, u := range c.Users {
		if !slices.Contains(g.Check.Users, u) {
			g.Check.Users = append(g.Check.Users, u)
		}
	}
	for _, a := range c.Addrs {
		if !slices.Contains(g.Check.Addrs, a) {
			g.Check.Addrs = append(g.Check.Addrs, a)
		}
	}
}

func (b *batch) widenLocked(g *group, entity string) {
	if slices.Contains(g.W, entity) || g.R {
		return
	}
	if len(g.W) >= MaxWideEntities {
		b.resetLocked(g)
		return
	}
	if b.growLocked(jsonLen(entity) + len(`,"w":[]`)); g.R {
		return
	}
	g.W = append(g.W, entity)
	kept := g.C[:0]
	for _, c := range g.C {
		if c.E == entity {
			b.specific--
		} else {
			kept = append(kept, c)
		}
	}
	g.C = kept
}

// resetLocked makes g reset its tenant, or every tenant: it sends
// nothing else but the checks staged on it.
func (b *batch) resetLocked(g *group) {
	b.specific -= len(g.C)
	*g = *resetOf(g)
}

// resetOf is g as a reset of its tenant, or of every tenant, that keeps
// g's checks and sends nothing else.
func resetOf(g *group) *group {
	return &group{T: g.T, R: true, A: g.A, Check: g.Check}
}

// wholeTenantCheck is c as one check of every stream of its group's
// tenant, nil when c is.
func wholeTenantCheck(c *wireCheck) *wireCheck {
	if c == nil {
		return nil
	}
	return &wireCheck{All: true}
}

// whole reports whether g checks every stream of its tenant, so a check
// merged into it later lists nothing.
func (g *group) whole() bool { return g.Check != nil && g.Check.All }

// widenLargestFirst turns the checks of groups into checks of their
// whole tenant, the one that lists the most bytes first, until they shed
// excess bytes or none lists any; it returns the bytes they shed. It
// sets a new check on each group it widens and changes no check in
// place.
func widenLargestFirst(groups []*group, excess int) int {
	type listed struct {
		g *group
		n int
	}
	var todo []listed
	for _, g := range groups {
		if g.Check != nil && !g.whole() {
			todo = append(todo, listed{g, checkSize(g.Check)})
		}
	}
	slices.SortStableFunc(todo, func(a, b listed) int { return b.n - a.n })
	shed := 0
	for _, l := range todo {
		if shed >= excess {
			break
		}
		l.g.Check = wholeTenantCheck(l.g.Check)
		shed += l.n - checkSize(l.g.Check)
	}
	return shed
}

// keepCheckLocked stages check c on g, a reset: in the one reset of
// every tenant as a check of every stream, and on a group whose checks
// were widened as nothing more, since its check covers every stream.
func (b *batch) keepCheckLocked(g *group, c *wireCheck) {
	if c == nil {
		return
	}
	if g.A {
		c = wholeTenantCheck(c)
	}
	before := checkSize(g.Check)
	mergeCheck(g, c)
	b.growLocked(checkSize(g.Check) - before)
}

// drain empties the batch; into, when set, receives every later change.
func (b *batch) drain(into *batch) ([]*group, []*Receipt) {
	b.mu.Lock()
	defer b.mu.Unlock()
	groups, receipts := b.groups, b.receipts
	b.groups, b.receipts, b.specific, b.size, b.over = nil, nil, 0, 0, false
	if into != nil {
		b.into = into
	} else {
		b.done = true
	}
	return groups, receipts
}

// absorb takes a released savepoint's groups, reporting false when the
// batch already went out. A savepoint that became the one reset of every
// tenant makes the batch that too, keeping every check as a check of
// every stream.
func (b *batch) absorb(groups []*group, receipts []*Receipt) bool {
	b.mu.Lock()
	if p := b.into; p != nil {
		b.mu.Unlock()
		return p.absorb(groups, receipts)
	}
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	for _, rc := range receipts {
		b.receiptLocked(rc)
	}
	for _, sg := range groups {
		switch {
		case sg.A:
			b.everyTenantLocked(sg)
		case sg.R:
			b.resetLocked(b.groupLocked(sg.T))
			b.keepCheckLocked(b.groupLocked(sg.T), sg.Check)
		default:
			b.mergeLocked(sg)
		}
	}
	return true
}

// mergeLocked adds a released savepoint's group sg, which is no reset,
// to the batch under its bounds.
func (b *batch) mergeLocked(sg *group) {
	g := b.groupLocked(sg.T)
	for _, e := range sg.W {
		b.widenLocked(g, e)
	}
	for i := range sg.C {
		b.addLocked(staged{tenant: sg.T, change: &sg.C[i]})
	}
	for i := range sg.B {
		b.addLocked(staged{tenant: sg.T, bump: &sg.B[i]})
	}
	if sg.Check != nil {
		b.addLocked(staged{tenant: sg.T, check: sg.Check})
	}
}

// stage puts items on ctx's commit queue, or sends them at once outside
// a transaction.
func (h *Hub) stage(ctx context.Context, items ...staged) error {
	rc := receiptOf(ctx)
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		if _, inTx := db.TxFromContext(ctx); inTx {
			return ErrNoCommitQueue
		}
		b := &batch{}
		b.add(rc, items...)
		h.send(b.drain(nil))
		return nil
	}
	tq, _ := txqueue.Of(q)
	if !h.batchOn(tq).add(rc, items...) {
		// The queue already ran.
		b := &batch{}
		b.add(rc, items...)
		h.send(b.drain(nil))
	}
	return nil
}

// batchOn returns the hub's batch on q: a savepoint's merges into its
// parent's on release, the outermost one is sent after the commit. The
// queue holds its lock while it makes a slot, so the hooks go on after.
func (h *Hub) batchOn(q txqueue.Queue) *batch {
	b := q.Slot(&h.owner, func() any { return &batch{} }).(*batch)
	b.hook.Do(func() {
		if q.OnRelease(func(parent txqueue.Queue) {
			p := h.batchOn(parent)
			groups, receipts := b.drain(p)
			if !p.absorb(groups, receipts) {
				h.send(groups, receipts)
			}
		}) {
			return
		}
		q.AddOnce(txqueue.Key{Owner: &h.owner}, math.MaxInt, func() { h.send(b.drain(nil)) })
	})
	return b
}

// send gives one commit an id, publishes it to the other replicas,
// delivers it to the streams here and records it in the writers'
// receipts.
func (h *Hub) send(groups []*group, receipts []*Receipt) {
	groups = slices.DeleteFunc(groups, func(g *group) bool {
		return !g.R && len(g.C) == 0 && len(g.W) == 0 && len(g.B) == 0 && g.Check == nil
	})
	if len(groups) == 0 {
		return
	}
	commit := newCommitID()
	h.fan.publish(commit, groups)
	h.deliver(commit, groups)
	for _, rc := range receipts {
		rc.add(commit, groups)
	}
}

// newCommitID names one outer commit; the page applies each once.
func newCommitID() string {
	var b [9]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
