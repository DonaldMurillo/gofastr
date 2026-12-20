package livehub

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

const (
	MaxStagedPerTx   = 256      // specific changes one transaction sends, savepoints included; past it their entity goes wide
	MaxWideEntities  = 64       // entities one transaction sends wide; past it the transaction resets its scopes
	MaxEnvelope      = 64 << 10 // bytes of one transaction's envelope; past it the transaction resets its scopes
	MaxSyncBody      = 64 << 10 // bytes of one sync or mutation body
	MaxRecsPerSync   = 1024     // held records of one sync, across entities; core-ui/live sends at most this many
	MaxValuesPerSync = 64       // channel values one sync reads
)

// Reader reads one entity as the caller, running every gate a GET runs.
type Reader interface {
	List(opts crud.ListOptions) ([]map[string]any, error)
	Get(id string, includes ...string) (map[string]any, error)
}

// Env is what the App hands the hub.
type Env struct {
	Keys      [][]byte
	Reader    func(ctx context.Context, entity string) (Reader, error)
	KeyColumn func(entity string) string
	CheckID   func(entity, id string) error
	InTx      func(ctx context.Context, fn func(ctx context.Context) error) error
	Activate  func()
	Logger    *slog.Logger
}

type scope struct{ tenant, key string }

// Hub is one App's live data state.
type Hub struct {
	env          Env
	reg          *registry
	activateOnce sync.Once

	mu         sync.Mutex
	streams    map[*stream]struct{}
	members    map[scope]map[string]map[*stream]uint64 // (tenant, address) → audience → stream → membership generation
	patterns   map[scope]map[string]int                // (tenant, pattern) → joined address → members
	users      map[scope]map[*stream]struct{}          // (tenant, user id) → streams
	tenants    map[string]map[*stream]struct{}
	admitting  map[*stream]struct{}
	gen        uint64 // the last membership generation handed out
	installed  func()
	rechecking func(*stream)

	ticks      tickBudget
	rates      admitRates
	owner      txqueue.Owner // names this hub's batches on a commit queue
	fan        fanoutLane
	refuseOnce sync.Once
	now        func() time.Time

	minWindow, maxWindow time.Duration
}

// New returns a hub reading through env.
func New(env Env) *Hub {
	if env.Logger == nil {
		env.Logger = slog.Default()
	}
	return &Hub{
		env:       env,
		reg:       newRegistry(),
		streams:   map[*stream]struct{}{},
		members:   map[scope]map[string]map[*stream]uint64{},
		patterns:  map[scope]map[string]int{},
		users:     map[scope]map[*stream]struct{}{},
		tenants:   map[string]map[*stream]struct{}{},
		admitting: map[*stream]struct{}{},
		now:       time.Now,
	}
}

// SetWindow records the live-frame window Attach hands each island manager.
func (h *Hub) SetWindow(minWindow, maxWindow time.Duration) {
	h.minWindow, h.maxWindow = minWindow, maxWindow
}

// Attach makes the hub admit m's streams.
func (h *Hub) Attach(m *island.Manager) {
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		return
	}
	if h.minWindow > 0 {
		isl.SetStaleWindow(h.minWindow, h.maxWindow)
	}
	isl.SetLiveHooks(&liveseam.Hooks{Check: h.CheckQuery, Limit: h.LimitAdmission, Admit: h.Admit})
	if err := h.listen(); err != nil {
		h.env.Logger.Error("live: subscribing to other replicas' changes failed", "err", err)
	}
}

func viewer(ctx context.Context) string {
	return island.UserIDFromContext(ctx)
}

type stream struct {
	h            *Hub
	tenant, user string
	mb           liveseam.Mailbox
	joined       map[string]*membership // address → membership; guarded by h.mu
	admitting    []string               // the addresses its admission is joining; guarded by h.mu
	dirty        uint64                 // counts the checks that reached it while admitting; guarded by h.mu
	closed       bool                   // guarded by h.mu
}

type membership struct {
	ch       *ChannelSpec
	params   map[string]string
	audience string
	gen      uint64
}

func (h *Hub) addLocked(s *stream, addr string, m *membership) {
	s.joined[addr] = m
	k := scope{s.tenant, addr}
	byAud := h.members[k]
	if byAud == nil {
		byAud = map[string]map[*stream]uint64{}
		h.members[k] = byAud
	}
	set := byAud[m.audience]
	if set == nil {
		set = map[*stream]uint64{}
		byAud[m.audience] = set
	}
	set[s] = m.gen
	pk := scope{s.tenant, m.ch.Pattern}
	if h.patterns[pk] == nil {
		h.patterns[pk] = map[string]int{}
	}
	h.patterns[pk][addr]++
}

func (h *Hub) dropLocked(s *stream, addr string) {
	m := s.joined[addr]
	if m == nil {
		return
	}
	delete(s.joined, addr)
	k := scope{s.tenant, addr}
	if byAud := h.members[k]; byAud != nil {
		if set := byAud[m.audience]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(byAud, m.audience)
			}
		}
		if len(byAud) == 0 {
			delete(h.members, k)
		}
	}
	pk := scope{s.tenant, m.ch.Pattern}
	if addrs := h.patterns[pk]; addrs != nil {
		if addrs[addr]--; addrs[addr] <= 0 {
			delete(addrs, addr)
		}
		if len(addrs) == 0 {
			delete(h.patterns, pk)
		}
	}
}

// registerLocked indexes s before it joins anything, so a check of its user reaches it.
func (h *Hub) registerLocked(s *stream) {
	h.streams[s] = struct{}{}
	if h.tenants[s.tenant] == nil {
		h.tenants[s.tenant] = map[*stream]struct{}{}
	}
	h.tenants[s.tenant][s] = struct{}{}
	if s.user != "" {
		k := scope{s.tenant, s.user}
		if h.users[k] == nil {
			h.users[k] = map[*stream]struct{}{}
		}
		h.users[k][s] = struct{}{}
	}
}

// Close drops s and every index entry it held.
func (s *stream) Close() {
	h := s.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	h.ticks.drop(s)
	for addr := range s.joined {
		h.dropLocked(s, addr)
	}
	delete(h.streams, s)
	if set := h.tenants[s.tenant]; set != nil {
		delete(set, s)
		if len(set) == 0 {
			delete(h.tenants, s.tenant)
		}
	}
	if s.user != "" {
		k := scope{s.tenant, s.user}
		if set := h.users[k]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(h.users, k)
			}
		}
	}
}

func guard[T any](name string, fn func() (T, error)) (out T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("live: %s panicked: %v", name, r)
		}
	}()
	return fn()
}

func (h *Hub) join(ctx context.Context, c *ChannelSpec, p map[string]string) string {
	aud, _ := h.joinAnswer(ctx, c, p)
	return aud
}

// joinAnswer is the join's audience; ok is false when the join gave no answer,
// because it failed with an error other than gone or ctx ended. A refusal, a
// gone error or a Deny, is an answer even after ctx ended; an audience the
// join returned after ctx ended is not trusted.
func (h *Hub) joinAnswer(ctx context.Context, c *ChannelSpec, p map[string]string) (aud string, ok bool) {
	aud, err := guard("join of "+c.Pattern, func() (string, error) { return c.Join(ctx, p) })
	switch {
	case err != nil && gone(err), err == nil && aud == "":
		return "", true
	case ctx.Err() != nil:
		return "", false
	case err == nil:
		return aud, true
	}
	h.env.Logger.Warn("live: a channel join failed", "channel", c.Pattern, "err", err)
	return "", false
}

func (h *Hub) localCount() (streams, members int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, byAud := range h.members {
		for _, set := range byAud {
			members += len(set)
		}
	}
	return len(h.streams), members
}

func (h *Hub) emptyIndexes() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.streams)+len(h.members)+len(h.patterns)+len(h.users)+len(h.tenants) == 0
}
