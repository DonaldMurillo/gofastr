package livehub

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// Bounds. Every table the hub keeps is held to one of these.
const (
	MaxTopicsPerConn  = 512      // past it, the entity whose collapse frees the most collapses to its entity-wide topic
	MaxSubsPerConn    = 256      // region subscriptions one connection holds; a sync past it answers 413
	MaxStagedPerTx    = 256      // changes one transaction sends, savepoints included; past it they collapse to entity-wide
	MaxWideEntities   = 64       // entities one transaction sends entity-wide; past it every stream resyncs
	MaxSyncBody       = 64 << 10 // bytes of one sync or mutation body
	MaxRecsPerSync    = 1024     // held records of one sync, across entities; core-ui/live sends at most this many
	MaxDroppedPerConn = 512      // dropped subscriptions a connection remembers, so a late install cannot bring one back
	recordsSub        = 0        // the subscription number of a connection's held records
)

// Conn is one open stream as the hub drives it.
type Conn = liveseam.Conn

// Reader reads one entity as the caller on the context it was made for,
// running every gate a GET runs.
type Reader interface {
	List(opts crud.ListOptions) ([]map[string]any, error)
	Get(id string, includes ...string) (map[string]any, error)
}

// Env is what the App hands the hub.
type Env struct {
	// Keys sign descriptors with the first and verify with any.
	Keys [][]byte
	// Reader returns a scoped reader of entity for the caller on ctx.
	Reader func(ctx context.Context, entity string) (Reader, error)
	// KeyColumn names the key column of entity, for id IN lists.
	KeyColumn func(entity string) string
	// CheckID refuses an id that is not a value of entity's key; a sync
	// holding one answers 400 before anything registers. Nil checks
	// only the id's length and characters.
	CheckID func(entity, id string) error
	// InTx runs fn in a transaction on the App's DB.
	InTx func(ctx context.Context, fn func(ctx context.Context) error) error
	// Activate runs once, on the first registration.
	Activate func()
	Logger   *slog.Logger
}

// Hub is one App's live data state: its registry, the connections this
// replica tracks, what each subscribed to, and the changes waiting on
// commit queues.
type Hub struct {
	env          Env
	reg          *registry
	activateOnce sync.Once

	mu          sync.Mutex
	conns       map[string]*connState // streams this replica holds; the only ones it tracks
	topicConns  map[string]map[*connState]struct{}
	prefixConns map[string]map[*connState]struct{}
	entityConns map[string]map[*connState]struct{}

	owner      txqueue.Owner // names this hub's batches on a commit queue
	fan        fanoutLane
	ring       changeRing // recent changes, for installs to replay
	refuseOnce sync.Once
	now        func() time.Time

	minWindow, maxWindow time.Duration

	// afterRegister runs between a sync's registration and its reads;
	// tests use it to land writes in that gap.
	afterRegister func()
}

// New returns a hub reading through env.
func New(env Env) *Hub {
	if env.Logger == nil {
		env.Logger = slog.Default()
	}
	return &Hub{
		env:         env,
		reg:         newRegistry(),
		conns:       map[string]*connState{},
		topicConns:  map[string]map[*connState]struct{}{},
		prefixConns: map[string]map[*connState]struct{}{},
		entityConns: map[string]map[*connState]struct{}{},
		now:         time.Now,
	}
}

// SetWindow records the stale-frame window Attach hands each island
// manager.
func (h *Hub) SetWindow(minWindow, maxWindow time.Duration) {
	h.minWindow, h.maxWindow = minWindow, maxWindow
}

// Attach makes the hub track m's streams.
func (h *Hub) Attach(m *island.Manager) {
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		return
	}
	if h.minWindow > 0 {
		isl.SetStaleWindow(h.minWindow, h.maxWindow)
	}
	isl.SetConnHooks(h.Open, h.Close)
	if err := h.listen(); err != nil {
		h.env.Logger.Error("live: subscribing to other replicas' changes failed", "err", err)
	}
}

// subState is one subscription as one sync registered it; a sync's
// cleanup changes it only while it is still that sync's.
type subState struct {
	topics []string
	gen    uint64 // the sync that registered it
}

type connState struct {
	conn      Conn
	gen       uint64         // the newest sync admitted for the stream
	dropped   map[int]uint64 // a dropped subscription → the sync that dropped it
	floor     uint64         // the newest sync among those dropped and forgotten
	subs      map[int]*subState
	topics    map[string]map[int]struct{}
	prefixes  map[string]map[int]int // entity:col= → sub → topics holding it
	entities  map[string]map[int]int // entity → sub → topics holding it
	collapsed map[string]bool
}

func newConnState(c Conn) *connState {
	return &connState{
		conn:      c,
		subs:      map[int]*subState{},
		dropped:   map[int]uint64{},
		topics:    map[string]map[int]struct{}{},
		prefixes:  map[string]map[int]int{},
		entities:  map[string]map[int]int{},
		collapsed: map[string]bool{},
	}
}

// Open starts tracking c.
func (h *Hub) Open(c Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.conns[c.ID()] = newConnState(c)
}

// Close drops c and every topic it held.
func (h *Hub) Close(c Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.conns[c.ID()]
	if !ok || cs.conn != c {
		return
	}
	h.dropAllLocked(cs)
	delete(h.conns, c.ID())
}

func (h *Hub) dropAllLocked(cs *connState) {
	for num := range cs.subs {
		h.dropSubLocked(cs, num)
	}
}

// conn returns the stream id when this replica holds it.
func (h *Hub) conn(id string) (*connState, bool) {
	if id == "" {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.conns[id]
	return cs, ok
}

// trackedLocked reports whether cs is still the state the hub holds for
// its stream.
func (h *Hub) trackedLocked(cs *connState) bool {
	return h.conns[cs.conn.ID()] == cs
}

func addRef[K comparable](m map[string]map[K]int, key string, k K) bool {
	inner, ok := m[key]
	if !ok {
		inner = map[K]int{}
		m[key] = inner
	}
	inner[k]++
	return len(inner) == 1 && inner[k] == 1
}

func dropRef[K comparable](m map[string]map[K]int, key string, k K) bool {
	inner := m[key]
	if inner == nil {
		return false
	}
	if inner[k]--; inner[k] <= 0 {
		delete(inner, k)
	}
	if len(inner) == 0 {
		delete(m, key)
		return true
	}
	return false
}

func indexAdd(m map[string]map[*connState]struct{}, key string, cs *connState) {
	inner, ok := m[key]
	if !ok {
		inner = map[*connState]struct{}{}
		m[key] = inner
	}
	inner[cs] = struct{}{}
}

func indexDrop(m map[string]map[*connState]struct{}, key string, cs *connState) {
	if inner := m[key]; inner != nil {
		delete(inner, cs)
		if len(inner) == 0 {
			delete(m, key)
		}
	}
}

func (h *Hub) addTopicLocked(cs *connState, num int, t string) {
	subs, ok := cs.topics[t]
	if !ok {
		subs = map[int]struct{}{}
		cs.topics[t] = subs
		indexAdd(h.topicConns, t, cs)
	}
	if _, held := subs[num]; held {
		return
	}
	subs[num] = struct{}{}
	if p := topicPrefix(t); p != "" && addRef(cs.prefixes, p, num) {
		indexAdd(h.prefixConns, p, cs)
	}
	if addRef(cs.entities, topicEntity(t), num) {
		indexAdd(h.entityConns, topicEntity(t), cs)
	}
}

func (h *Hub) dropTopicLocked(cs *connState, num int, t string) {
	subs := cs.topics[t]
	if _, held := subs[num]; !held {
		return
	}
	delete(subs, num)
	if len(subs) == 0 {
		delete(cs.topics, t)
		indexDrop(h.topicConns, t, cs)
	}
	if p := topicPrefix(t); p != "" && dropRef(cs.prefixes, p, num) {
		indexDrop(h.prefixConns, p, cs)
	}
	if e := topicEntity(t); dropRef(cs.entities, e, num) {
		indexDrop(h.entityConns, e, cs)
		delete(cs.collapsed, e)
	}
}

func (h *Hub) dropSubLocked(cs *connState, num int) {
	sub, ok := cs.subs[num]
	if !ok {
		return
	}
	for _, t := range sub.topics {
		h.dropTopicLocked(cs, num, t)
	}
	delete(cs.subs, num)
}

// forgetSubLocked drops subscription num for the sync gen and remembers
// that it did, so an install of an older sync cannot bring it back; past
// MaxDroppedPerConn the oldest goes, raising the floor below which a sync
// can no longer tell.
func (h *Hub) forgetSubLocked(cs *connState, num int, gen uint64) {
	h.dropSubLocked(cs, num)
	cs.dropped[num] = max(cs.dropped[num], gen)
	for len(cs.dropped) > MaxDroppedPerConn {
		oldest, at := 0, uint64(0)
		first := true
		for n, g := range cs.dropped {
			if first || g < at || g == at && n < oldest {
				oldest, at, first = n, g, false
			}
		}
		delete(cs.dropped, oldest)
		cs.floor = max(cs.floor, at)
	}
}

// Why install refused.
var (
	errConnGone   = errors.New("live: connection closed")
	errTooMany    = errors.New("live: too many subscriptions or topics")
	errSuperseded = errors.New("live: a newer sync of this stream came first")
)

// admit installs, for the sync numbered gen that this replica serves,
// drops and updates on cs, and returns what it registered, for the
// sync's own cleanup. A sync no newer than one already admitted for the
// stream registers nothing (live/sync-numbers-only-rise).
func (h *Hub) admit(cs *connState, updates map[int][]string, drops []int, gen uint64) (map[int]*subState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.trackedLocked(cs) {
		return nil, errConnGone
	}
	if gen <= cs.gen {
		return nil, errSuperseded
	}
	reg, err := h.installLocked(cs, updates, drops, gen)
	if err == nil {
		cs.gen = gen
	}
	return reg, err
}

// installLocked drops the subscriptions in drops and replaces the topics
// of every one in updates on cs, all or nothing, each as the sync gen,
// and returns the subscriptions it put. It refuses a set that would hold
// more than MaxSubsPerConn regions, or more than MaxTopicsPerConn topics
// after every collapse.
func (h *Hub) installLocked(cs *connState, updates map[int][]string, drops []int, gen uint64) (map[int]*subState, error) {
	all := nextSubs(cs, updates, drops)
	if regionCount(all) > MaxSubsPerConn {
		return nil, errTooMany
	}
	collapsed, ok := planCollapse(all, cs.collapsed)
	if !ok {
		return nil, errTooMany
	}
	for _, num := range drops {
		if _, up := updates[num]; !up {
			h.forgetSubLocked(cs, num, gen)
		}
	}
	reg := make(map[int]*subState, len(updates))
	for num, topics := range all {
		folded := fold(topics, collapsed)
		if _, up := updates[num]; up {
			h.putSubLocked(cs, num, folded, gen, true)
			reg[num] = cs.subs[num]
			delete(cs.dropped, num)
		} else if !equal(folded, topics) {
			h.putSubLocked(cs, num, folded, cs.subs[num].gen, false)
		}
	}
	for e := range collapsed {
		if _, held := cs.entities[e]; held {
			cs.collapsed[e] = true
		}
	}
	return reg, nil
}

// settleSub is a sync's cleanup of subscription num: it replaces the
// topics with topics, or drops the subscription when topics is nil, only
// while num is still what that sync registered, own, so it never undoes
// what a newer sync registered.
func (h *Hub) settleSub(cs *connState, num int, own *subState, topics []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if own == nil || !h.trackedLocked(cs) || cs.subs[num] != own {
		return
	}
	if topics == nil {
		h.forgetSubLocked(cs, num, own.gen)
		return
	}
	h.putSubLocked(cs, num, fold(topics, cs.collapsed), own.gen, false)
}

// nextSubs is cs's subscriptions once drops leave and updates land.
func nextSubs(cs *connState, updates map[int][]string, drops []int) map[int][]string {
	all := make(map[int][]string, len(cs.subs)+len(updates))
	for num, sub := range cs.subs {
		all[num] = sub.topics
	}
	for _, num := range drops {
		delete(all, num)
	}
	for num, topics := range updates {
		all[num] = topics
	}
	return all
}

// putSubLocked sets subscription num's topics to folded as the sync gen.
// fresh makes it a new registration; otherwise the one held keeps its
// identity, so the cleanup of the sync that registered it still finds it.
func (h *Hub) putSubLocked(cs *connState, num int, folded []string, gen uint64, fresh bool) {
	sub, held := cs.subs[num]
	if held {
		for _, t := range sub.topics {
			h.dropTopicLocked(cs, num, t)
		}
	}
	if fresh || !held {
		sub = &subState{}
		cs.subs[num] = sub
	}
	sub.topics, sub.gen = folded, gen
	for _, t := range folded {
		h.addTopicLocked(cs, num, t)
	}
}

func regionCount(all map[int][]string) int {
	n := len(all)
	if _, ok := all[recordsSub]; ok {
		n--
	}
	return n
}

// planCollapse returns the entities to collapse so that all, folded,
// holds at most MaxTopicsPerConn distinct topics, starting from the ones
// already collapsed. ok is false when no collapse gets it there.
func planCollapse(all map[int][]string, start map[string]bool) (map[string]bool, bool) {
	collapsed := make(map[string]bool, len(start))
	for e := range start {
		collapsed[e] = true
	}
	for {
		distinct := map[string]bool{}
		for _, topics := range all {
			for _, t := range fold(topics, collapsed) {
				distinct[t] = true
			}
		}
		if len(distinct) <= MaxTopicsPerConn {
			return collapsed, true
		}
		e, ok := bestCollapse(distinct)
		if !ok {
			return nil, false
		}
		collapsed[e] = true
	}
}

// bestCollapse is the entity whose collapse removes the most topics from
// distinct, ties broken by name; false when no collapse removes any.
func bestCollapse(distinct map[string]bool) (string, bool) {
	gain := map[string]int{}
	for t := range distinct {
		if e := topicEntity(t); e != t {
			gain[e]++
		}
	}
	best, n := "", 0
	for e, g := range gain {
		if !distinct[entityTopic(e)] {
			g-- // the entity topic it adds
		}
		if g > n || (g == n && g > 0 && e < best) {
			best, n = e, g
		}
	}
	return best, n > 0
}

// fold replaces every topic of a collapsed entity with its entity topic,
// keeping order and dropping repeats.
func fold(topics []string, collapsed map[string]bool) []string {
	out := make([]string, 0, len(topics))
	seen := make(map[string]bool, len(topics))
	for _, t := range topics {
		if e := topicEntity(t); collapsed[e] {
			t = entityTopic(e)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// publishFrom keeps sender's changes, message seq, in the ring (0: not
// sent on the fanout) and marks stale every subscription here they dirty.
// The ring takes them before any mark, so an install applied meanwhile
// either finds them there or is in place when they are matched.
func (h *Hub) publishFrom(sender string, seq uint64, changes []change) {
	if len(changes) == 0 {
		return
	}
	for i := range changes {
		h.settle(&changes[i])
	}
	if seq > 0 {
		h.ring.add(sender, seq, h.now(), changes)
	}
	marks := staleMarks{}
	h.mu.Lock()
	for _, c := range changes {
		h.markLocked(marks, c)
	}
	h.mu.Unlock()
	for cs, set := range marks {
		cs.conn.Stale(sortedNums(set)...)
	}
}

func sortedNums(set map[int]struct{}) []int {
	nums := make([]int, 0, len(set))
	for n := range set {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	return nums
}

// settle reads c against this hub's registry. A By column c carries no
// values for is unknown, except the entity's key: regions on it listen
// to the record topic, which c's id names. A change with neither the id
// nor the key's values marks the whole entity.
func (h *Hub) settle(c *change) {
	if c.wide {
		return
	}
	c.key = h.recordKey(c.entity)
	for _, col := range h.ByColumns(c.entity) {
		if _, ok := c.values[col]; ok {
			continue
		}
		if col != c.key {
			c.unknown = append(c.unknown, col)
		} else if c.id == "" {
			c.wide, c.unknown = true, nil
			return
		}
	}
}

// resyncLocal asks every stream this replica holds to resync.
func (h *Hub) resyncLocal() {
	h.mu.Lock()
	local := make([]Conn, 0, len(h.conns))
	for _, cs := range h.conns {
		local = append(local, cs.conn)
	}
	h.mu.Unlock()
	for _, c := range local {
		c.Resync()
	}
}

// applyInstall applies what a sync served on another replica registered
// for a stream this replica holds, when the stream belongs to the user it
// names. Each subscription takes the install unless a newer sync already
// set or dropped it; one this replica can no longer tell about, or a set
// past the bounds, resyncs the stream. Then the changes the sync's read
// may have missed are matched against what it installed
// (live/install-replays-what-the-read-may-have-missed).
func (h *Hub) applyInstall(in wireInstall) {
	h.mu.Lock()
	cs, ok := h.conns[in.Conn]
	if !ok || cs.conn.UserID() != in.User {
		h.mu.Unlock()
		return
	}
	updates, drops, unsure := map[int][]string{}, []int(nil), false
	for num, topics := range in.Subs {
		take, unknown := takes(cs, num, in.Gen)
		unsure = unsure || unknown
		if take {
			updates[num] = topics
		}
	}
	for _, num := range in.Drop {
		if _, up := in.Subs[num]; up {
			continue
		}
		take, unknown := takes(cs, num, in.Gen)
		unsure = unsure || unknown
		if take {
			drops = append(drops, num)
		}
	}
	reg, err := h.installLocked(cs, updates, drops, in.Gen)
	cs.gen = max(cs.gen, in.Gen)
	installed := snapshot(reg)
	h.mu.Unlock()
	if err != nil || unsure {
		cs.conn.Resync()
		return
	}
	marks, complete := h.replay(cs.conn.ID(), installed, in.Seen)
	switch {
	case !complete:
		cs.conn.Resync()
	case len(marks) > 0:
		cs.conn.Stale(marks...)
	}
}

// takes says whether an install for the sync gen may set subscription
// num of cs, and whether cs no longer remembers enough to tell.
func takes(cs *connState, num int, gen uint64) (take, unknown bool) {
	if sub, held := cs.subs[num]; held {
		return gen > sub.gen, false
	}
	if g, was := cs.dropped[num]; was {
		return gen > g, false
	}
	return gen > cs.floor, gen <= cs.floor
}

func snapshot(reg map[int]*subState) map[int][]string {
	out := make(map[int][]string, len(reg))
	for num, sub := range reg {
		out[num] = append([]string(nil), sub.topics...)
	}
	return out
}

// replay matches the ring's changes each sender sent after the number
// seen names for it against installed, the topics an install put on
// stream conn, and returns the subscriptions they hit. complete is false
// when the ring no longer holds all of those changes.
func (h *Hub) replay(conn string, installed map[int][]string, seen map[string]uint64) (marks []int, complete bool) {
	if len(installed) == 0 {
		return nil, true
	}
	idx := indexTopics(installed)
	hit := map[int]struct{}{}
	complete = h.ring.since(seen, func(c change) { idx.match(c, conn, hit) })
	if !complete {
		return nil, false
	}
	return sortedNums(hit), true
}

// topicIndex is one stream's installed subscriptions by what marks them,
// as markLocked reads the hub's indexes.
type topicIndex struct {
	byTopic, byPrefix, byEntity map[string][]int
}

func indexTopics(installed map[int][]string) topicIndex {
	idx := topicIndex{map[string][]int{}, map[string][]int{}, map[string][]int{}}
	for num, topics := range installed {
		for _, t := range topics {
			idx.byTopic[t] = append(idx.byTopic[t], num)
			if p := topicPrefix(t); p != "" {
				idx.byPrefix[p] = append(idx.byPrefix[p], num)
			}
			idx.byEntity[topicEntity(t)] = append(idx.byEntity[topicEntity(t)], num)
		}
	}
	return idx
}

// match adds to hit the subscriptions change c marks on stream conn.
func (idx topicIndex) match(c change, conn string, hit map[int]struct{}) {
	add := func(nums []int) {
		for _, n := range nums {
			hit[n] = struct{}{}
		}
	}
	if c.wide {
		add(idx.byEntity[c.entity])
		return
	}
	topics, prefixes := c.topics()
	own := recordTopic(c.entity, c.id)
	for _, t := range topics {
		nums := idx.byTopic[t]
		if t == own && c.origin != "" && c.origin == conn {
			nums = slices.DeleteFunc(slices.Clone(nums), func(n int) bool { return n == recordsSub })
		}
		add(nums)
	}
	for _, p := range prefixes {
		add(idx.byPrefix[p])
	}
}

// staleMarks is, per connection, the subscriptions a publish marks stale.
type staleMarks map[*connState]map[int]struct{}

func addMarks[V any](m staleMarks, cs *connState, nums map[int]V) {
	set, ok := m[cs]
	if !ok {
		set = map[int]struct{}{}
		m[cs] = set
	}
	for num := range nums {
		set[num] = struct{}{}
	}
}

// markLocked marks every subscription change c touches. The connection
// that made a write gets no stale mark on its held record for it: its
// HTTP answer already carries the new value.
func (h *Hub) markLocked(marks staleMarks, c change) {
	if c.wide {
		for cs := range h.entityConns[c.entity] {
			addMarks(marks, cs, cs.entities[c.entity])
		}
		return
	}
	topics, prefixes := c.topics()
	own := recordTopic(c.entity, c.id)
	for _, t := range topics {
		for cs := range h.topicConns[t] {
			nums := cs.topics[t]
			if t == own && c.origin != "" && cs.conn.ID() == c.origin {
				nums = without(nums, recordsSub)
			}
			addMarks(marks, cs, nums)
		}
	}
	for _, p := range prefixes {
		for cs := range h.prefixConns[p] {
			addMarks(marks, cs, cs.prefixes[p])
		}
	}
}

func without[V any](nums map[int]V, num int) map[int]V {
	if _, ok := nums[num]; !ok {
		return nums
	}
	out := make(map[int]V, len(nums))
	for n, c := range nums {
		if n != num {
			out[n] = c
		}
	}
	return out
}
