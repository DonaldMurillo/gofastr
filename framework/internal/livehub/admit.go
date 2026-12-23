package livehub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

const (
	// Join bounds; a page names its addresses in the j parameter of the SSE GET.
	MaxJoin        = 64      // addresses one stream joins; the rest are skipped
	MaxJoinEncoded = 4 << 10 // bytes of the encoded j parameter
	JoinParam      = "j"     // the query parameter carrying the addresses
	admitDeadline  = 2 * time.Second
	recheckWait    = 2 * time.Second
	admitTries     = 3
)

var errJoinQuery = errors.New("live: malformed j parameter")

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

// EncodeJoin is the j parameter naming addrs, for tests and the load generator.
func EncodeJoin(addrs []string) string {
	body, _ := json.Marshal(addrs)
	return base64.RawURLEncoding.EncodeToString(body)
}

// CheckQuery refuses a stream whose j parameter breaks a bound.
func (h *Hub) CheckQuery(q url.Values) error {
	if len(q[JoinParam]) > 1 {
		return errJoinQuery
	}
	_, err := decodeJoin(q.Get(JoinParam))
	return err
}

type readyFrame struct {
	Ready   int      `json:"ready"`
	Denied  []string `json:"denied"`
	Skipped []string `json:"skipped"`
	Moved   bool     `json:"moved,omitempty"` // the viewer is not the one the tabs sharing this stream name
}

// Admit joins the stream on mb to the addresses its query names, as the viewer.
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
	raw, _ := json.Marshal(readyFrame{Ready: 1, Denied: nonNil(denied), Skipped: nonNil(skipped), Moved: liveseam.AsksForAnotherViewersTabs(ctx)})
	return s, string(raw)
}

func (h *Hub) admit(ctx context.Context, s *stream, addrs []string) []string {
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
		approved, denied := h.joinAll(ctx, addrs)
		h.mu.Lock()
		if s.closed {
			h.mu.Unlock()
			return addrs
		}
		if s.dirty != start {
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

func (h *Hub) joinAll(ctx context.Context, addrs []string) (map[string]*membership, []string) {
	approved := map[string]*membership{}
	var denied []string
	for i, a := range addrs {
		if ctx.Err() != nil {
			return approved, append(denied, addrs[i:]...)
		}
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
	return approved, denied
}

func (h *Hub) installLocked(s *stream, approved map[string]*membership) {
	gens := make(map[string]uint64, len(approved))
	for a, m := range approved {
		h.gen++
		m.gen = h.gen
		gens[a] = m.gen
		h.addLocked(s, a, m)
	}
	// Under h.mu, so a delivery that sees the membership finds the mailbox accepting it.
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

// Recheck reruns the join of addrs, nil for every membership, and drops what
// changed. A join with no answer keeps its membership, and Recheck reports
// false so the stream retries the check soon.
func (s *stream) Recheck(ctx context.Context, addrs []string, tick bool) bool {
	h := s.h
	h.mu.Lock()
	if s.closed {
		h.mu.Unlock()
		return true
	}
	list := s.recheckListLocked(addrs)
	putOff := tick && len(list) > 0 && !h.ticks.take(h.now(), s, len(list))
	h.mu.Unlock()
	if h.rechecking != nil {
		h.rechecking(s)
	}
	if putOff || len(list) == 0 {
		return !putOff
	}
	ctx, cancel := context.WithTimeout(ctx, recheckWait)
	defer cancel()
	unanswered := h.rejoin(ctx, list)
	h.mu.Lock()
	cleared, relabeled := s.dropChangedLocked(list)
	h.mu.Unlock()
	s.mb.Clear(cleared)
	if relabeled {
		s.mb.Check([]string{}, liveseam.ThenRecheck)
	}
	if tick && len(unanswered) > 0 {
		// The periodic check's joins ran and gave no answer: an explicit
		// check of those addresses holds their work until one answers.
		s.mb.Check(unanswered, liveseam.ThenNothing)
		return true
	}
	return len(unanswered) == 0
}

// rejoin runs the join of each item until ctx ends and returns the
// addresses that got no answer; each item's aud is its answer, or its
// current audience when it got none.
func (h *Hub) rejoin(ctx context.Context, list []*recheckItem) (unanswered []string) {
	for _, c := range list {
		c.aud = c.m.audience
		if ctx.Err() != nil {
			unanswered = append(unanswered, c.addr)
			continue
		}
		if aud, ok := h.joinAnswer(ctx, c.m.ch, c.m.params); ok {
			c.aud = aud
		} else {
			unanswered = append(unanswered, c.addr)
		}
	}
	return unanswered
}

// AdmittedAs reports whether ctx runs as the viewer and tenant s was admitted as.
func (s *stream) AdmittedAs(ctx context.Context) bool {
	return viewer(ctx) == s.user && tenant.GetTenantID(ctx) == s.tenant
}

type recheckItem struct {
	addr string
	m    *membership
	aud  string
}

func (s *stream) recheckListLocked(addrs []string) []*recheckItem {
	var list []*recheckItem
	for a, m := range s.joined {
		if addrs == nil || slices.Contains(addrs, a) {
			list = append(list, &recheckItem{addr: a, m: m})
		}
	}
	return list
}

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
