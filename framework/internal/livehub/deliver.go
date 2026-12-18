package livehub

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"slices"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

const (
	tagDomain     = "gofastr/live/tag/v1"
	maxTagsPerKey = 32 // record tags one address carries per commit; past it the bump is unkeyed
	maxFanAddrs   = 16 // addresses one change spells out; past it, it matches the joined addresses instead
)

// tag is the opaque record tag of entity's record id in tenant: a
// member learns that some record changed, and can tell repeat changes of
// one record apart, but not its id.
// Markup carries the tag under the current key.
func (h *Hub) tag(tnt, entity, id string) string {
	if len(h.env.Keys) == 0 || id == "" {
		return ""
	}
	return recordTag(h.env.Keys[0], tnt, entity, id)
}

// tags is the record's tag under every key the hub accepts, the current
// one first, nil when there is no key or no id: a node rendered before a
// key rotation still carries an older key's tag.
func (h *Hub) tags(tnt, entity, id string) []string {
	if len(h.env.Keys) == 0 || id == "" {
		return nil
	}
	out := make([]string, len(h.env.Keys))
	for i, k := range h.env.Keys {
		out[i] = recordTag(k, tnt, entity, id)
	}
	return out
}

func recordTag(key []byte, tnt, entity, id string) string {
	m := hmac.New(sha256.New, key)
	for _, part := range []string{tagDomain, tnt, entity, id} {
		m.Write([]byte(part))
		m.Write([]byte{0})
	}
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:8])
}

// hit is the plain bump one commit owes one address.
type hit struct {
	tags    []string
	unkeyed bool
}

// add names tags on the bump; no tags, an unkeyed change or more than
// maxTagsPerKey tags in all make it unkeyed.
func (x *hit) add(tags []string, unkeyed bool) {
	if x.unkeyed {
		return
	}
	if unkeyed || len(tags) == 0 {
		x.unkeyed, x.tags = true, nil
		return
	}
	for _, t := range tags {
		if slices.Contains(x.tags, t) {
			continue
		}
		if len(x.tags) >= maxTagsPerKey {
			x.unkeyed, x.tags = true, nil
			return
		}
		x.tags = append(x.tags, t)
	}
}

// deliver hands one commit to the streams this replica holds: per
// tenant, its checks first, then the bumps its changes resolve to, then
// its explicit bumps and value patches.
func (h *Hub) deliver(commit string, groups []*group) {
	for _, g := range groups {
		if g != nil {
			h.deliverGroup(commit, g)
		}
	}
}

func (h *Hub) deliverGroup(commit string, g *group) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// A reset keeps the explicit checks staged with it: they run outside
	// the tick budget, the reset inside it.
	switch {
	case g.Check != nil && g.A:
		h.checkEveryStreamLocked(liveseam.ThenRecheck)
	case g.Check != nil:
		h.checkLocked(g.T, g.Check)
	}
	switch {
	case g.R && g.A:
		h.checkEveryStreamLocked(liveseam.ThenReset)
		return
	case g.R:
		h.checkTenantLocked(g.T, liveseam.ThenReset)
		return
	}
	hits := h.hitsLocked(g)
	for _, addr := range hits.order {
		x := hits.hits[addr]
		var tags []string
		if !x.unkeyed {
			tags = x.tags
		}
		h.bumpLocked(g.T, liveseam.Bump{Addr: addr, Commit: commit, Tags: tags}, nil)
	}
	for _, b := range g.B {
		bump := liveseam.Bump{Addr: b.K, Commit: commit}
		if b.P != nil {
			bump.Prev, bump.Rev, bump.Patch, bump.Tags = b.Pv, b.V, b.P, []string{}
		}
		h.bumpLocked(g.T, bump, b.To)
	}
}

// hitSet gathers one group's plain bumps per joined address, in the order
// they were first hit; it is read and written under the hub lock.
type hitSet struct {
	h     *Hub
	tnt   string
	hits  map[string]*hit
	order []string
}

// add records tags on addr when a stream here joined addr in the set's tenant.
func (s *hitSet) add(addr string, tags []string, unkeyed bool) {
	x := s.hits[addr]
	if x == nil {
		if _, joined := s.h.members[scope{s.tnt, addr}]; !joined {
			return
		}
		x = &hit{}
		s.hits[addr] = x
		s.order = append(s.order, addr)
	}
	x.add(tags, unkeyed)
}

// hitsLocked gathers the plain bumps g's changes and wide entities owe the
// addresses joined here.
func (h *Hub) hitsLocked(g *group) *hitSet {
	set := &hitSet{h: h, tnt: g.T, hits: map[string]*hit{}}
	for i := range g.C {
		h.resolveLocked(g.T, &g.C[i], set.add)
	}
	for _, e := range g.W {
		for _, src := range h.sourcesOf(e) {
			for addr := range h.patterns[scope{g.T, src.ch.Pattern}] {
				set.add(addr, nil, true)
			}
		}
	}
	return set
}

// resolveLocked turns change c into the addresses it bumps: each From
// that names c's entity fills its pattern from c's values. A value the
// change does not know, or more addresses than maxFanAddrs, matches
// every address of the pattern joined here instead, and an unknown value
// makes the bump unkeyed.
func (h *Hub) resolveLocked(tnt string, c *wireChange, add addHit) {
	tags := h.tags(tnt, c.E, c.I)
	key := h.recordKey(c.E)
	for _, src := range h.sourcesOf(c.E) {
		known, unknown := knownValues(c, key, src.cols)
		if n := fanCount(src.ch.params, known); n >= 0 && n <= maxFanAddrs && !unknown {
			spellAddrs(src.ch, known, tags, add)
			continue
		}
		h.matchJoinedLocked(tnt, src.ch, known, tags, unknown, add)
	}
}

// addHit records a change's record tags on one address it bumps.
type addHit func(addr string, tags []string, unkeyed bool)

// changeValues is the values change c names for col, its record id when
// col is the record key and the change left it out; false when unknown.
func changeValues(c *wireChange, key, col string) ([]string, bool) {
	vals, ok := c.V[col]
	if !ok && col == key && c.I != "" {
		vals, ok = []string{c.I}, true
	}
	return vals, ok
}

// knownValues is the values change c names for each param cols maps, ""
// included, and whether some mapped column's value is unknown.
func knownValues(c *wireChange, key string, cols map[string]string) (map[string][]string, bool) {
	known := map[string][]string{}
	unknown := false
	for col, param := range cols {
		vals, ok := changeValues(c, key, col)
		if !ok {
			unknown = true
			continue
		}
		for _, v := range vals {
			if !slices.Contains(known[param], v) {
				known[param] = append(known[param], v)
			}
		}
		if _, has := known[param]; !has {
			known[param] = nil
		}
	}
	return known, unknown
}

// fanCount is the number of addresses known spells out over params, -1
// when a param has no entry in known.
func fanCount(params []string, known map[string][]string) int {
	n := 1
	for _, p := range params {
		vals, ok := known[p]
		if !ok {
			return -1
		}
		n *= len(vals)
	}
	return n
}

// spellAddrs adds every address of ch that known spells out, keyed by tags.
func spellAddrs(ch *ChannelSpec, known map[string][]string, tags []string, add addHit) {
	for _, p := range combos(ch.params, known) {
		if addr, err := liveAddress(ch, p); err == nil {
			add(addr, tags, false)
		}
	}
}

// matchJoinedLocked adds every address of ch joined here in tnt that
// agrees with known.
func (h *Hub) matchJoinedLocked(tnt string, ch *ChannelSpec, known map[string][]string, tags []string, unknown bool, add addHit) {
	for addr := range h.patterns[scope{tnt, ch.Pattern}] {
		p, ok := ch.match(addr)
		if ok && matchesKnown(p, known) {
			add(addr, tags, unknown)
		}
	}
}

// combos is every assignment of params from vals.
func combos(params []string, vals map[string][]string) []map[string]string {
	out := []map[string]string{{}}
	for _, p := range params {
		var next []map[string]string
		for _, base := range out {
			for _, v := range vals[p] {
				m := make(map[string]string, len(base)+1)
				for k, x := range base {
					m[k] = x
				}
				m[p] = v
				next = append(next, m)
			}
		}
		out = next
	}
	return out
}

func matchesKnown(p map[string]string, known map[string][]string) bool {
	for param, vals := range known {
		if !slices.Contains(vals, p[param]) {
			return false
		}
	}
	return true
}

// bumpLocked queues b for every member of its address in tnt, only those
// whose audience is in to when to is set.
func (h *Hub) bumpLocked(tnt string, b liveseam.Bump, to []string) {
	for aud, set := range h.members[scope{tnt, b.Addr}] {
		if to != nil && !slices.Contains(to, aud) {
			continue
		}
		for s, gen := range set {
			b.Gen = gen
			m := s.joined[b.Addr]
			b.Check = m != nil && m.ch.each
			s.mb.Bump(b)
		}
	}
}

// checkLocked asks the streams a check names to rerun their joins; an
// admission it races runs its joins again.
func (h *Hub) checkLocked(tnt string, c *wireCheck) {
	if c.All {
		h.checkTenantLocked(tnt, liveseam.ThenRecheck)
		return
	}
	h.checkUsersLocked(tnt, c.Users)
	h.checkAddrsLocked(tnt, c.Addrs)
}

// checkUsersLocked asks every stream of users in tnt to rerun its joins;
// a stream mid-admission is marked dirty instead.
func (h *Hub) checkUsersLocked(tnt string, users []string) {
	for _, u := range users {
		for s := range h.users[scope{tnt, u}] {
			if s.admitting != nil {
				s.dirty++
				continue
			}
			s.mb.Check(nil, liveseam.ThenRecheck)
		}
	}
}

// checkAddrsLocked asks every member of addrs in tnt to rerun the join of
// that address, and marks dirty an admission in tnt that asks for one.
func (h *Hub) checkAddrsLocked(tnt string, addrs []string) {
	for _, a := range addrs {
		for _, set := range h.members[scope{tnt, a}] {
			for s := range set {
				s.mb.Check([]string{a}, liveseam.ThenNothing)
			}
		}
		for s := range h.admitting {
			if s.tenant == tnt && slices.Contains(s.admitting, a) {
				s.dirty++
			}
		}
	}
}

// checkTenantLocked asks every stream of tnt to rerun its joins, then
// send then's frame.
func (h *Hub) checkTenantLocked(tnt string, then liveseam.Then) {
	for s := range h.tenants[tnt] {
		if s.admitting != nil {
			s.dirty++
			continue
		}
		s.mb.Check(nil, then)
	}
}

// checkEveryStream asks every stream here to rerun its joins, then send
// then's frame: this replica may have missed a commit.
func (h *Hub) checkEveryStream(then liveseam.Then) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checkEveryStreamLocked(then)
}

func (h *Hub) checkEveryStreamLocked(then liveseam.Then) {
	for s := range h.streams {
		if s.admitting != nil {
			s.dirty++
			continue
		}
		s.mb.Check(nil, then)
	}
}
