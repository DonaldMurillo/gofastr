package livehub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// Join bounds. A page names its addresses in the j query parameter of
// the one SSE GET.
const (
	MaxJoin        = 64      // addresses one stream joins; the rest are skipped
	MaxJoinEncoded = 4 << 10 // bytes of the encoded j parameter
	JoinParam      = "j"     // the query parameter carrying the addresses
	admitDeadline  = 2 * time.Second
	recheckWait    = 2 * time.Second
	admitTries     = 3
	tickWindow     = 60 * time.Second
	tickBudgetMax  = 256  // join calls the periodic recheck may make per window on one replica
	tickCacheMax   = 4096 // (tenant, user, address) answers one window shares
)

var errJoinQuery = errors.New("live: malformed j parameter")

// decodeJoin reads the j parameter: base64url of a JSON array of
// addresses, each at most MaxAddr bytes. Missing j is no addresses.
func decodeJoin(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > MaxJoinEncoded {
		return nil, errJoinQuery
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
	if err != nil {
		return nil, errJoinQuery
	}
	var addrs []string
	if json.Unmarshal(body, &addrs) != nil {
		return nil, errJoinQuery
	}
	for _, a := range addrs {
		if a == "" || len(a) > MaxAddr || !utf8.ValidString(a) {
			return nil, errJoinQuery
		}
	}
	return addrs, nil
}

// EncodeJoin is the j parameter naming addrs, for tests and the load
// generator.
func EncodeJoin(addrs []string) string {
	body, _ := json.Marshal(addrs)
	return base64.RawURLEncoding.EncodeToString(body)
}

// CheckQuery refuses a stream whose j parameter breaks a bound, before
// the stream takes a seat or any join runs.
func (h *Hub) CheckQuery(q url.Values) error {
	if len(q[JoinParam]) > 1 {
		return errJoinQuery
	}
	_, err := decodeJoin(q.Get(JoinParam))
	return err
}

// readyFrame is the first live frame of a stream.
type readyFrame struct {
	Ready   int      `json:"ready"`
	Denied  []string `json:"denied"`
	Skipped []string `json:"skipped"`
}

// Admit joins the stream on mb to the addresses its query names, as the
// viewer on ctx: the stream already holds its seat. It registers the
// viewer's recheck wakeup first, runs each address's join outside every
// lock under one deadline, and installs the approved memberships at once
// unless a check for the viewer or an address raced the joins, in which
// case it runs them again, and past admitTries denies them all. Unknown,
// failed and denied addresses all come back in denied.
func (h *Hub) Admit(ctx context.Context, q url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
	addrs, _ := decodeJoin(q.Get(JoinParam))
	var skipped []string
	addrs = dedupe(addrs)
	if len(addrs) > MaxJoin {
		addrs, skipped = addrs[:MaxJoin], addrs[MaxJoin:]
	}
	s := &stream{h: h, tenant: tenant.GetTenantID(ctx), user: viewer(ctx), mb: mb, joined: map[string]*membership{}}
	h.mu.Lock()
	h.registerLocked(s)
	h.mu.Unlock()
	denied := h.admit(ctx, s, addrs)
	raw, _ := json.Marshal(readyFrame{Ready: 1, Denied: nonNil(denied), Skipped: nonNil(skipped)})
	return s, string(raw)
}

func (h *Hub) admit(ctx context.Context, s *stream, addrs []string) (denied []string) {
	if len(addrs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, admitDeadline)
	defer cancel()
	h.mu.Lock()
	s.admitting = addrs
	h.admitting[s] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		s.admitting = nil
		delete(h.admitting, s)
		h.mu.Unlock()
	}()
	for range admitTries {
		h.mu.Lock()
		start := s.dirty
		h.mu.Unlock()
		approved := map[string]*membership{}
		denied = denied[:0]
		for _, a := range addrs {
			ch, p, ok := h.channelFor(a)
			aud := ""
			if ok {
				aud = h.join(ctx, ch, p)
			}
			if aud == "" {
				denied = append(denied, a)
				continue
			}
			approved[a] = &membership{ch: ch, params: p, audience: aud}
		}
		h.mu.Lock()
		if s.dirty != start || s.closed {
			h.mu.Unlock()
			continue
		}
		h.installLocked(s, approved)
		h.mu.Unlock()
		if h.installed != nil {
			h.installed()
		}
		return denied
	}
	return addrs
}

// installLocked installs approved on s and ends its admission in the same
// locked section, so a check waiting for h.mu finds the memberships and
// reaches the mailbox instead of marking a finished admission dirty.
func (h *Hub) installLocked(s *stream, approved map[string]*membership) {
	gens := make(map[string]uint64, len(approved))
	for a, m := range approved {
		h.gen++
		m.gen = h.gen
		gens[a] = m.gen
		h.addLocked(s, a, m)
	}
	// Under h.mu, so a delivery that sees the membership finds the
	// mailbox already accepting its generation.
	s.mb.Join(gens)
	s.admitting = nil
	delete(h.admitting, s)
}

func dedupe(in []string) []string {
	out := in[:0:0]
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Recheck runs the join of the stream's memberships, addrs or every one
// when nil, as the viewer on ctx under recheckWait, and drops each one
// now denied or given another audience: the page gets a clear for it,
// and for a new audience a recheck frame, so it joins again under the
// new label on a new stream. A periodic check (tick) shares answers per
// (tenant, user, address) across the window and stays inside the
// replica's join budget; it reports false, checking nothing, when the
// budget is spent.
func (s *stream) Recheck(ctx context.Context, addrs []string, tick bool) bool {
	h := s.h
	h.mu.Lock()
	if s.closed {
		h.mu.Unlock()
		return true
	}
	list := s.recheckListLocked(addrs)
	h.mu.Unlock()
	if len(list) == 0 {
		return true
	}
	if tick && !s.tickAnswers(list) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, recheckWait)
	defer cancel()
	s.runRecheckJoins(ctx, list, tick)
	h.mu.Lock()
	cleared, relabeled := s.dropChangedLocked(list)
	h.mu.Unlock()
	s.mb.Clear(cleared)
	if relabeled {
		s.mb.Check([]string{}, liveseam.ThenRecheck)
	}
	return true
}

// AdmittedAs reports whether ctx runs as the viewer and in the tenant s
// was admitted as: every index entry of s is under that pair.
func (s *stream) AdmittedAs(ctx context.Context) bool {
	return viewer(ctx) == s.user && tenant.GetTenantID(ctx) == s.tenant
}

// recheckItem is one membership a Recheck runs the join of again.
type recheckItem struct {
	addr string
	m    *membership
	aud  string
	done bool
}

// recheckListLocked lists the stream's memberships in addrs, every one
// when addrs is nil.
func (s *stream) recheckListLocked(addrs []string) []*recheckItem {
	var list []*recheckItem
	for a, m := range s.joined {
		if addrs == nil || slices.Contains(addrs, a) {
			list = append(list, &recheckItem{addr: a, m: m})
		}
	}
	return list
}

// tickAnswers fills each item the tick cache answers and spends the
// budget for the rest, false when the budget is spent.
func (s *stream) tickAnswers(list []*recheckItem) bool {
	h := s.h
	need := 0
	for _, c := range list {
		if aud, ok := h.ticks.cached(h.now(), s.tenant, s.user, c.addr); ok {
			c.aud, c.done = aud, true
		} else {
			need++
		}
	}
	return h.ticks.take(h.now(), need)
}

// runRecheckJoins runs the join of each item no cached answer settled,
// storing a tick's answers in the cache.
func (s *stream) runRecheckJoins(ctx context.Context, list []*recheckItem, tick bool) {
	h := s.h
	for _, c := range list {
		if c.done {
			continue
		}
		c.aud = h.join(ctx, c.m.ch, c.m.params)
		if tick {
			h.ticks.store(h.now(), s.tenant, s.user, c.addr, c.aud)
		}
	}
}

// dropChangedLocked drops each still-held membership whose audience
// changed, returning the cleared addresses and whether any got a new
// audience rather than a denial.
func (s *stream) dropChangedLocked(list []*recheckItem) (cleared []string, relabeled bool) {
	for _, c := range list {
		if s.joined[c.addr] != c.m || c.aud == c.m.audience {
			continue
		}
		s.h.dropLocked(s, c.addr)
		cleared = append(cleared, c.addr)
		relabeled = relabeled || c.aud != ""
	}
	return cleared, relabeled
}

// tickBudget is the periodic recheck's share of join calls per window on
// one replica, and the answers it shares within the window.
type tickBudget struct {
	mu    sync.Mutex
	start time.Time
	spent int
	cache map[tickKey]string
}

type tickKey struct{ tenant, user, addr string }

func (b *tickBudget) roll(now time.Time) {
	if now.Sub(b.start) >= tickWindow || now.Before(b.start) {
		b.start, b.spent, b.cache = now, 0, nil
	}
}

// cached is an answer the window already holds. Anonymous viewers share
// none: two anonymous streams may be two people.
func (b *tickBudget) cached(now time.Time, tnt, user, addr string) (string, bool) {
	if user == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	aud, ok := b.cache[tickKey{tnt, user, addr}]
	return aud, ok
}

// take spends n join calls, false when the window has fewer left.
func (b *tickBudget) take(now time.Time, n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	if b.spent+n > tickBudgetMax {
		return false
	}
	b.spent += n
	return true
}

func (b *tickBudget) store(now time.Time, tnt, user, addr, aud string) {
	if user == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	if b.cache == nil {
		b.cache = map[tickKey]string{}
	}
	if len(b.cache) >= tickCacheMax {
		return
	}
	b.cache[tickKey{tnt, user, addr}] = aud
}

// forget drops every shared answer: a check was asked for, so an answer
// from before it may be stale.
func (b *tickBudget) forget() {
	b.mu.Lock()
	b.cache = nil
	b.mu.Unlock()
}
