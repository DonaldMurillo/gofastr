package livehub

import (
	"container/list"
	"context"
	"errors"
	"log/slog"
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
	MaxShadows        = 4096     // subscriptions this replica keeps for streams other replicas hold
	MaxShadowsPerUser = 32       // of those, per signed-in user id
	MaxAnonShadows    = 256      // of those, for anonymous streams together; an anonymous flood evicts only these
	ShadowTTL         = 15 * time.Minute
	recordsSub        = 0 // the subscription number of a connection's held records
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
	conns       map[string]*connState // streams this replica holds
	shadows     map[string]*connState // streams another replica holds
	shadowLRU   *list.List            // of *connState, most recent first
	shadowUsers map[string]int        // signed-in user id → shadows
	topicConns  map[string]map[*connState]struct{}
	prefixConns map[string]map[*connState]struct{}
	entityConns map[string]map[*connState]struct{}

	owner      txqueue.Owner // names this hub's batches on a commit queue
	fan        fanoutLane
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
		shadows:     map[string]*connState{},
		shadowLRU:   list.New(),
		shadowUsers: map[string]int{},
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

type subState struct{ topics []string }

type connState struct {
	conn      Conn
	gen       uint64         // the newest sync this replica has seen for the stream
	gens      map[int]uint64 // the sync that registered each held subscription
	remote    *remoteConn    // set on a shadow
	lru       *list.Element
	seen      time.Time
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
		gens:      map[int]uint64{},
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

// Close drops c and every topic it held, and tells the other replicas to
// drop what they keep for it.
func (h *Hub) Close(c Conn) {
	h.mu.Lock()
	cs, ok := h.conns[c.ID()]
	if !ok || cs.conn != c {
		h.mu.Unlock()
		return
	}
	h.dropAllLocked(cs)
	delete(h.conns, c.ID())
	h.mu.Unlock()
	h.fan.publishClosed(c.ID())
}

func (h *Hub) dropAllLocked(cs *connState) {
	for num := range cs.subs {
		h.dropSubLocked(cs, num)
	}
}

// conn returns the state a sync from userID registers on for stream id:
// the stream itself when this replica holds it, else, with other replicas
// to forward to, a shadow of it. ok is false when the sync registers
// nothing.
func (h *Hub) conn(id, userID string) (*connState, bool) {
	if id == "" {
		return nil, false
	}
	h.mu.Lock()
	if cs, ok := h.conns[id]; ok {
		h.mu.Unlock()
		return cs, cs.conn.UserID() == userID
	}
	h.mu.Unlock()
	if !h.fan.active() || h.listen() != nil {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shadowLocked(id, userID)
}

// shadowLocked returns, creating or refreshing it, the shadow of stream
// id that another replica holds for userID.
func (h *Hub) shadowLocked(id, userID string) (*connState, bool) {
	if cs, ok := h.shadows[id]; ok {
		if cs.remote.uid != userID {
			return nil, false
		}
		cs.seen = h.now()
		h.shadowLRU.MoveToFront(cs.lru)
		return cs, true
	}
	if h.shadowUsers[userID] >= shadowQuota(userID) {
		h.evictLocked(h.oldestShadowOfLocked(userID))
	}
	for h.shadowLRU.Len() >= MaxShadows {
		h.evictLocked(h.shadowLRU.Back().Value.(*connState))
	}
	rc := &remoteConn{id: id, uid: userID}
	cs := newConnState(rc)
	cs.remote = rc
	cs.seen = h.now()
	cs.lru = h.shadowLRU.PushFront(cs)
	h.shadows[id] = cs
	h.shadowUsers[userID]++
	return cs, true
}

// shadowQuota is how many shadows one signed-in user, or every anonymous
// stream together, may hold. Anything can sync anonymously with any
// stream id, so anonymous shadows share one small quota and never evict
// a signed-in user's.
func shadowQuota(userID string) int {
	if userID == "" {
		return MaxAnonShadows
	}
	return MaxShadowsPerUser
}

func (h *Hub) oldestShadowOfLocked(userID string) *connState {
	for e := h.shadowLRU.Back(); e != nil; e = e.Prev() {
		if cs := e.Value.(*connState); cs.remote.uid == userID {
			return cs
		}
	}
	return nil
}

// evictLocked drops shadow cs and asks the stream it stands for to
// resync, so its page registers again wherever its next sync lands.
func (h *Hub) evictLocked(cs *connState) {
	if cs == nil {
		return
	}
	h.removeShadowLocked(cs)
	h.fan.publishForward([]wireForward{{Conn: cs.remote.id, User: cs.remote.uid, Resync: true}})
}

func (h *Hub) removeShadowLocked(cs *connState) {
	h.dropAllLocked(cs)
	h.shadowLRU.Remove(cs.lru)
	delete(h.shadows, cs.remote.id)
	uid := cs.remote.uid
	if h.shadowUsers[uid]--; h.shadowUsers[uid] <= 0 {
		delete(h.shadowUsers, uid)
	}
}

// sweepShadows evicts shadows no sync refreshed within ShadowTTL.
func (h *Hub) sweepShadows() {
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := h.now().Add(-ShadowTTL)
	for e := h.shadowLRU.Back(); e != nil; {
		cs := e.Value.(*connState)
		if cs.seen.After(cutoff) {
			return
		}
		e = e.Prev()
		h.evictLocked(cs)
	}
}

// dropShadow forgets the shadow of a stream its replica closed.
func (h *Hub) dropShadow(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cs, ok := h.shadows[id]; ok {
		h.removeShadowLocked(cs)
	}
}

// tracked reports whether cs is still the state the hub holds for its
// stream.
func (h *Hub) trackedLocked(cs *connState) bool {
	if cs.remote != nil {
		return h.shadows[cs.remote.id] == cs
	}
	return h.conns[cs.conn.ID()] == cs
}

// remoteConn stands for a stream another replica holds; what the hub asks
// of it goes to that replica on the fanout.
type remoteConn struct{ id, uid string }

func (c *remoteConn) ID() string     { return c.id }
func (c *remoteConn) UserID() string { return c.uid }
func (c *remoteConn) Stale(...int)   {}
func (c *remoteConn) Resync()        {}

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
	delete(cs.gens, num)
}

// Why install refused.
var (
	errConnGone   = errors.New("live: connection closed")
	errTooMany    = errors.New("live: too many subscriptions or topics")
	errSuperseded = errors.New("live: a newer sync of this stream came first")
)

// install, for the sync numbered gen, drops the subscriptions in drops and
// replaces the topics of every one in updates on cs, all or nothing. It
// refuses a sync older than one already seen for the stream, here or in
// another replica's claim, and a set that would hold more than
// MaxSubsPerConn regions, or more than MaxTopicsPerConn topics after every
// collapse. A sync's own cleanup installs under its gen again, so it
// never undoes what a newer sync registered.
func (h *Hub) install(cs *connState, updates map[int][]string, drops []int, gen uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.trackedLocked(cs) {
		return errConnGone
	}
	if gen < cs.gen {
		return errSuperseded
	}
	all := nextSubs(cs, updates, drops)
	if regionCount(all) > MaxSubsPerConn {
		return errTooMany
	}
	collapsed, ok := planCollapse(all, cs.collapsed)
	if !ok {
		return errTooMany
	}
	cs.gen = gen
	for _, num := range drops {
		if _, up := updates[num]; !up {
			h.dropSubLocked(cs, num)
		}
	}
	for num, topics := range all {
		folded := fold(topics, collapsed)
		_, up := updates[num]
		if !up && equal(folded, topics) {
			continue
		}
		h.putSubLocked(cs, num, folded, up)
	}
	for e := range collapsed {
		if _, held := cs.entities[e]; held {
			cs.collapsed[e] = true
		}
	}
	return nil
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

// putSubLocked replaces subscription num's topics with folded; an updated
// one takes the current sync's number, a refolded one keeps its own.
func (h *Hub) putSubLocked(cs *connState, num int, folded []string, updated bool) {
	gen := cs.gens[num]
	if updated {
		gen = cs.gen
	}
	h.dropSubLocked(cs, num)
	cs.subs[num] = &subState{topics: folded}
	cs.gens[num] = gen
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

// publish marks stale every subscription a change dirties on this
// replica, and forwards the marks of shadows to the replicas holding
// their streams.
func (h *Hub) publish(changes []change) {
	for i := range changes {
		h.settle(&changes[i])
	}
	marks := staleMarks{}
	h.mu.Lock()
	for _, c := range changes {
		h.markLocked(marks, c)
	}
	h.mu.Unlock()
	var forwards []wireForward
	for cs, set := range marks {
		nums := make([]int, 0, len(set))
		for n := range set {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		if cs.remote != nil {
			forwards = append(forwards, wireForward{Conn: cs.remote.id, User: cs.remote.uid, Subs: nums})
			continue
		}
		cs.conn.Stale(nums...)
	}
	h.fan.publishForward(forwards)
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

// resyncAll asks every stream this replica tracks, held or shadowed, to
// resync: a change may have been lost on the way.
func (h *Hub) resyncAll() {
	h.resyncLocal()
	h.mu.Lock()
	forwards := make([]wireForward, 0, len(h.shadows))
	for _, cs := range h.shadows {
		forwards = append(forwards, wireForward{Conn: cs.remote.id, User: cs.remote.uid, Resync: true})
	}
	h.mu.Unlock()
	h.fan.publishForward(forwards)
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

// applyForward delivers marks another replica made for a stream this
// replica holds, when the stream belongs to the user the marks name.
func (h *Hub) applyForward(fw []wireForward) {
	for _, f := range fw {
		h.mu.Lock()
		cs, ok := h.conns[f.Conn]
		h.mu.Unlock()
		if !ok || cs.conn.UserID() != f.User {
			continue
		}
		if f.Resync {
			cs.conn.Resync()
			continue
		}
		cs.conn.Stale(f.Subs...)
	}
}

// applyClaims applies what other replicas' syncs registered: each claim
// takes its subscriptions off this replica's copy of the stream, held or
// shadowed, where this replica registered them for an older sync, and
// records the claim's sync as the newest seen, so an older request
// arriving here later registers nothing.
func (h *Hub) applyClaims(claims []wireClaim) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range claims {
		cs, ok := h.conns[k.Conn]
		if !ok {
			cs, ok = h.shadows[k.Conn]
		}
		if !ok || cs.conn.UserID() != k.User {
			continue
		}
		cs.gen = max(cs.gen, k.Gen)
		for _, num := range k.Subs {
			if g, held := cs.gens[num]; held && g < k.Gen {
				h.dropSubLocked(cs, num)
			}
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
