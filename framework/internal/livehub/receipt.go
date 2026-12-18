package livehub

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// Receipt headers. The runtime names the addresses its page follows in
// WantHeader on a write; the answer carries what the write's commits
// bumped on them in ChangesHeader, in the stream's batch frame format, so
// the writer's tab need not wait for its stream.
const (
	WantHeader    = "X-Gofastr-Live-Want"
	ChangesHeader = "X-Gofastr-Live-Changes"
	MaxReceipt    = 4 << 10 // bytes of either header

	maxReceiptCommits = 16
)

// Receipt collects the commits one request's writes made.
type Receipt struct {
	mu      sync.Mutex
	tenant  string
	want    []string
	commits []receiptCommit
	over    bool
}

type receiptCommit struct {
	commit string
	groups []*group
}

type receiptKey struct{}

// NewReceipt starts the receipt of a request on ctx whose want header is
// want; false when the header is missing or breaks a bound.
func NewReceipt(ctx context.Context, want string) (*Receipt, bool) {
	if want == "" || len(want) > MaxReceipt {
		return nil, false
	}
	addrs, err := decodeJoin(want)
	if err != nil || len(addrs) == 0 {
		return nil, false
	}
	addrs = dedupe(addrs)
	if len(addrs) > MaxJoin {
		addrs = addrs[:MaxJoin]
	}
	return &Receipt{tenant: tenant.GetTenantID(ctx), want: addrs}, true
}

// WithReceipt carries rc on ctx, so every write staged on it records its
// commit there.
func WithReceipt(ctx context.Context, rc *Receipt) context.Context {
	return context.WithValue(ctx, receiptKey{}, rc)
}

func receiptOf(ctx context.Context) *Receipt {
	rc, _ := ctx.Value(receiptKey{}).(*Receipt)
	return rc
}

// add records one commit's share of the receipt's tenant.
func (rc *Receipt) add(commit string, groups []*group) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.over {
		return
	}
	var mine []*group
	for _, g := range groups {
		if g.T == rc.tenant || g.A {
			mine = append(mine, g)
		}
	}
	if len(mine) == 0 {
		return
	}
	if len(rc.commits) >= maxReceiptCommits {
		rc.over, rc.commits = true, nil
		return
	}
	rc.commits = append(rc.commits, receiptCommit{commit, mine})
}

// receiptEntry is one entry of a receipt, as a batch frame writes it.
type receiptEntry struct {
	K  string          `json:"k"`
	X  string          `json:"x"`
	R  []string        `json:"r,omitempty"`
	Pv string          `json:"pv,omitempty"`
	V  string          `json:"v,omitempty"`
	P  json.RawMessage `json:"p,omitempty"`
}

// ReceiptHeader is the ChangesHeader value of rc as the viewer on ctx,
// after the request's commits: "" when they bumped nothing the page
// follows, a reset past MaxReceipt or when a commit passed a bound. An
// entry goes in only when the viewer's join, run after the commit, admits
// its address; a NotifyTo also needs the viewer's audience to be one it
// names. The joins share one admitDeadline.
func (h *Hub) ReceiptHeader(ctx context.Context, rc *Receipt) string {
	rc.mu.Lock()
	commits, over := rc.commits, rc.over
	rc.mu.Unlock()
	if over {
		return `{"r":1}`
	}
	if len(commits) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, admitDeadline)
	defer cancel()
	auds := &receiptAudiences{h: h, ctx: ctx, auds: map[string]string{}}
	var out []any
	for _, c := range commits {
		for _, g := range c.groups {
			if g.R {
				return `{"r":1}`
			}
			out = h.receiptGroup(out, rc, auds, c.commit, g)
		}
	}
	return encodeReceipt(out)
}

// receiptAudiences runs the viewer's join at most once per wanted address
// of one receipt, and on at most MaxJoin addresses, and keeps the audience
// it returned.
type receiptAudiences struct {
	h    *Hub
	ctx  context.Context
	auds map[string]string
}

// of is the viewer's audience on w, "" when the join denies it, the
// deadline passed or the receipt already ran MaxJoin joins.
func (a *receiptAudiences) of(w receiptWant) string {
	if aud, ok := a.auds[w.addr]; ok {
		return aud
	}
	if len(a.auds) >= MaxJoin || a.ctx.Err() != nil {
		return ""
	}
	aud := a.h.join(a.ctx, w.ch, w.p)
	a.auds[w.addr] = aud
	return aud
}

// receiptWant is one wanted address with its channel and params.
type receiptWant struct {
	addr string
	ch   *ChannelSpec
	p    map[string]string
}

// receiptGroup appends to out the entries group g of commit owes each
// address rc wants. The join runs only for an address g hit.
func (h *Hub) receiptGroup(out []any, rc *Receipt, auds *receiptAudiences, commit string, g *group) []any {
	for _, addr := range rc.want {
		ch, p, ok := h.channelFor(addr)
		if !ok {
			continue
		}
		w := receiptWant{addr, ch, p}
		x := h.receiptHit(rc.tenant, ch, p, g)
		out, x = auds.bumps(out, x, w, commit, g)
		if x != nil && auds.of(w) != "" {
			e := receiptEntry{K: addr, X: commit}
			if !x.unkeyed {
				e.R = x.tags
			}
			out = append(out, e)
		}
	}
	return out
}

// bumps applies g's explicit bumps on w: a value patch goes into out when
// the viewer is admitted, a NotifyTo naming the viewer's audience or a
// Notify makes x unkeyed, which receiptGroup then gates on the join.
func (a *receiptAudiences) bumps(out []any, x *hit, w receiptWant, commit string, g *group) ([]any, *hit) {
	for _, b := range g.B {
		if b.K != w.addr {
			continue
		}
		switch {
		case b.P != nil:
			if a.of(w) != "" {
				out = append(out, receiptEntry{K: w.addr, X: commit, R: []string{}, Pv: b.Pv, V: b.V, P: b.P})
			}
		case b.To != nil:
			if aud := a.of(w); aud != "" && slices.Contains(b.To, aud) {
				x = x.orUnkeyed()
			}
		default:
			x = x.orUnkeyed()
		}
	}
	return out, x
}

// encodeReceipt is the header value carrying out, in ASCII: "" when out
// is empty, a reset past MaxReceipt once escaped, when out does not
// encode or when the JSON holds a line break.
func encodeReceipt(out []any) string {
	if len(out) == 0 {
		return ""
	}
	raw, err := json.Marshal(map[string]any{"b": out})
	if err != nil {
		return `{"r":1}`
	}
	s := asciiJSON(raw)
	if len(s) > MaxReceipt || strings.ContainsAny(s, "\r\n") {
		return `{"r":1}`
	}
	return s
}

// asciiJSON is the JSON raw with every character outside printable ASCII
// written as a \u escape, a pair of them past U+FFFF: a browser reads a
// header's bytes one per character, so UTF-8 there would not parse back.
// Outside its strings JSON is ASCII, and json.Marshal already escapes
// control characters inside them.
func asciiJSON(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range string(raw) {
		if r < utf8.RuneSelf && r != 0x7f {
			b.WriteRune(r)
			continue
		}
		if r1, r2 := utf16.EncodeRune(r); r1 != utf8.RuneError {
			fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
			continue
		}
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String()
}

func (x *hit) orUnkeyed() *hit {
	if x == nil {
		x = &hit{}
	}
	x.add(nil, true)
	return x
}

// receiptHit is the plain bump g's changes owe the address of ch at p,
// nil when none: the same match deliver makes, against one address.
func (h *Hub) receiptHit(tnt string, ch *ChannelSpec, p map[string]string, g *group) *hit {
	var x *hit
	mark := func(tags []string, unkeyed bool) {
		if x == nil {
			x = &hit{}
		}
		x.add(tags, unkeyed)
	}
	for _, e := range g.W {
		if len(h.sourcesOn(ch, e)) > 0 {
			mark(nil, true)
		}
	}
	for i := range g.C {
		c := &g.C[i]
		key := h.recordKey(c.E)
		for _, cols := range h.sourcesOn(ch, c.E) {
			if match, unknown := receiptMatch(c, key, cols, p); match {
				mark(h.tags(tnt, c.E, c.I), unknown)
			}
		}
	}
	return x
}

// receiptMatch reports whether change c's values on cols agree with p,
// and whether some mapped column's value is unknown.
func receiptMatch(c *wireChange, key string, cols, p map[string]string) (match, unknown bool) {
	for col, param := range cols {
		vals, ok := changeValues(c, key, col)
		if !ok {
			unknown = true
			continue
		}
		if !slices.Contains(vals, p[param]) {
			return false, unknown
		}
	}
	return true, unknown
}
