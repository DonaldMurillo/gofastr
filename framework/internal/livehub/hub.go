package livehub

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// Bounds. Every table the hub keeps is held to one of these.
const (
	MaxTopicsPerConn = 512      // past it, the entity with the most topics collapses to its entity-wide topic
	MaxSubsPerConn   = 256      // region subscriptions one connection holds; a sync past it answers 413
	MaxStagedPerTx   = 256      // changes one transaction stages, savepoints included; past it they collapse to entity-wide
	MaxSyncBody      = 64 << 10 // bytes of one sync or mutation body
	MaxRecsPerEntity = 256      // held records of one entity in one sync
	recordsSub       = 0        // the subscription number of a connection's held records
)

// Conn is one open stream as the hub drives it; *island.Conn satisfies it.
type Conn interface {
	ID() string
	UserID() string
	Stale(subs ...int)
	Resync()
	Flush()
}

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
	// InTx runs fn in a transaction on the App's DB.
	InTx   func(ctx context.Context, fn func(ctx context.Context) error) error
	Logger *slog.Logger
}

// Hub is one App's live data state: the connections this replica holds,
// what each subscribed to, and the changes waiting on commit queues.
type Hub struct {
	env Env

	mu          sync.Mutex
	conns       map[string]*connState
	topicConns  map[string]map[*connState]struct{}
	prefixConns map[string]map[*connState]struct{}
	entityConns map[string]map[*connState]struct{}
	seq         uint64

	pending  sync.Map // weak.Pointer[db.CommitQueue] → *batch
	txs      sync.Map // weak.Pointer[sql.Tx] → *txState
	fan      fanoutLane
	warnOnce sync.Once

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
		conns:       map[string]*connState{},
		topicConns:  map[string]map[*connState]struct{}{},
		prefixConns: map[string]map[*connState]struct{}{},
		entityConns: map[string]map[*connState]struct{}{},
	}
}

// SetWindow records the coalescing window Attach hands each island manager.
func (h *Hub) SetWindow(minWindow, maxWindow time.Duration) {
	h.minWindow, h.maxWindow = minWindow, maxWindow
}

// Attach makes the hub track m's streams.
func (h *Hub) Attach(m *island.Manager) {
	if h.minWindow > 0 {
		m.SetFlushWindow(h.minWindow, h.maxWindow)
	}
	m.SetConnHooks(func(c *island.Conn) { h.Open(c) }, func(c *island.Conn) { h.Close(c) })
	if err := h.listen(); err != nil {
		h.env.Logger.Error("live: subscribing to other replicas' changes failed", "err", err)
	}
}

type subState struct {
	topics []string
	seen   uint64
}

type connState struct {
	conn      Conn
	subs      map[int]*subState
	topics    map[string]map[int]struct{}
	prefixes  map[string]map[int]int // entity:col= → sub → topics holding it
	entities  map[string]map[int]int // entity → sub → topics holding it
	collapsed map[string]bool
}

// Open starts tracking c.
func (h *Hub) Open(c Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.conns[c.ID()] = &connState{
		conn:      c,
		subs:      map[int]*subState{},
		topics:    map[string]map[int]struct{}{},
		prefixes:  map[string]map[int]int{},
		entities:  map[string]map[int]int{},
		collapsed: map[string]bool{},
	}
}

// Close drops c and every topic it held.
func (h *Hub) Close(c Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.conns[c.ID()]
	if !ok || cs.conn != c {
		return
	}
	for num := range cs.subs {
		h.dropSubLocked(cs, num)
	}
	delete(h.conns, c.ID())
}

// conn returns the tracked connection id when it was opened for userID.
func (h *Hub) conn(id, userID string) (*connState, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.conns[id]
	if !ok || cs.conn.UserID() != userID {
		return nil, false
	}
	return cs, true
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
	if dropRef(cs.entities, topicEntity(t), num) {
		indexDrop(h.entityConns, topicEntity(t), cs)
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

// register replaces subscription num's topics on cs. A new region past
// the subscription bound is refused; topics past the topic bound collapse
// to their entity.
func (h *Hub) register(cs *connState, num int, topics []string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[cs.conn.ID()] != cs {
		return false
	}
	if _, held := cs.subs[num]; !held && num != recordsSub && h.regionsLocked(cs) >= MaxSubsPerConn {
		return false
	}
	h.dropSubLocked(cs, num)
	h.seq++
	sub := &subState{seen: h.seq}
	seen := map[string]bool{}
	for _, t := range topics {
		if e := topicEntity(t); cs.collapsed[e] {
			t = entityTopic(e)
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		sub.topics = append(sub.topics, t)
	}
	cs.subs[num] = sub
	for _, t := range sub.topics {
		h.addTopicLocked(cs, num, t)
	}
	for len(cs.topics) > MaxTopicsPerConn {
		if !h.collapseLocked(cs) {
			break
		}
	}
	return true
}

func (h *Hub) regionsLocked(cs *connState) int {
	n := len(cs.subs)
	if _, ok := cs.subs[recordsSub]; ok {
		n--
	}
	return n
}

// fits reports whether cs can hold the region numbers nums on top of the
// ones it already holds.
func (h *Hub) fits(cs *connState, nums []int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.regionsLocked(cs)
	for _, num := range nums {
		if _, held := cs.subs[num]; !held {
			n++
		}
	}
	return n <= MaxSubsPerConn
}

func (h *Hub) collapseLocked(cs *connState) bool {
	e, ok := widestEntity(cs)
	if !ok {
		return false
	}
	cs.collapsed[e] = true
	for num, sub := range cs.subs {
		h.foldLocked(cs, num, sub, e)
	}
	return true
}

// widestEntity is the entity with the most record and column topics on
// cs, ties broken by name.
func widestEntity(cs *connState) (string, bool) {
	counts := map[string]int{}
	for t := range cs.topics {
		if e := topicEntity(t); e != t {
			counts[e]++
		}
	}
	best, n := "", 0
	for e, c := range counts {
		if c > n || (c == n && e < best) {
			best, n = e, c
		}
	}
	return best, n > 0
}

// foldLocked replaces sub's record and column topics of entity e with
// e's entity topic.
func (h *Hub) foldLocked(cs *connState, num int, sub *subState, e string) {
	kept := sub.topics[:0:0]
	folded := false
	for _, t := range sub.topics {
		if topicEntity(t) == e && t != e {
			h.dropTopicLocked(cs, num, t)
			folded = true
			continue
		}
		kept = append(kept, t)
	}
	if !folded {
		return
	}
	if !contains(kept, e) {
		kept = append(kept, e)
		h.addTopicLocked(cs, num, e)
	}
	sub.topics = kept
}

// publish marks stale every subscription a change dirties on this replica.
func (h *Hub) publish(changes []change, flush bool) {
	marks := staleMarks{}
	h.mu.Lock()
	for _, c := range changes {
		h.markLocked(marks, c)
	}
	h.mu.Unlock()
	for cs, set := range marks {
		nums := make([]int, 0, len(set))
		for n := range set {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		cs.conn.Stale(nums...)
		if flush {
			cs.conn.Flush()
		}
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

// flushAll sends every local connection's pending frames now.
func (h *Hub) flushAll() {
	h.mu.Lock()
	conns := make([]Conn, 0, len(h.conns))
	for _, cs := range h.conns {
		conns = append(conns, cs.conn)
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.Flush()
	}
}
