package render

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/net/html"
)

type idScopeKey struct{}

type idScope struct {
	mu      sync.Mutex
	taken   map[string]bool
	last    map[string]int
	rec     *regionLog
	ns      string
	rawNS   string
	nsKind  byte
	outer   context.Context
	settled *settledLog
}

type settledLog struct {
	mu   sync.Mutex
	reps []*tokenReplacer
}

type settledToken struct {
	z        string
	p        string
	s        string
	hasZ     bool
	hasSplit bool
}

type tokenReplacer struct {
	prefix string
	tokens []settledToken
}

func (tr *tokenReplacer) matchAt(s string, after int) (string, int, bool) {
	j := after
	k := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		k = k*10 + int(s[j]-'0')
		j++
		if k >= len(tr.tokens) {
			return "", 0, false
		}
	}
	if j == after || j >= len(s) {
		return "", 0, false
	}
	tok := tr.tokens[k]
	switch s[j] {
	case 'z':
		if tok.hasZ {
			return tok.z, j + 1, true
		}
	case 'p':
		if tok.hasSplit {
			return tok.p, j + 1, true
		}
	case 's':
		if tok.hasSplit {
			return tok.s, j + 1, true
		}
	}
	return "", 0, false
}

func (tr *tokenReplacer) Replace(s string) string {
	idx := strings.Index(s, tr.prefix)
	if idx < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for {
		b.WriteString(s[pos:idx])
		after := idx + len(tr.prefix)
		if val, nextPos, ok := tr.matchAt(s, after); ok {
			b.WriteString(val)
			pos = nextPos
		} else {
			b.WriteString(tr.prefix)
			pos = after
		}
		rel := strings.Index(s[pos:], tr.prefix)
		if rel < 0 {
			b.WriteString(s[pos:])
			return b.String()
		}
		idx = pos + rel
	}
}

func newIDScope(parent *idScope) *idScope {
	s := &idScope{taken: map[string]bool{}, last: map[string]int{}}
	if parent != nil {
		s.settled = parent.settled
	} else {
		s.settled = &settledLog{}
	}
	return s
}

type regionLog struct {
	prefix string
	ops    []idOp
}

type idOp struct {
	id       string
	children []string
	reserve  bool
	split    bool
	target   *idScope
}

func (r *regionLog) add(op idOp) int {
	i := len(r.ops)
	op.children = slices.Clone(op.children)
	r.ops = append(r.ops, op)
	return i
}

const tokenPrefix = "gofastr-idref-"

func tokenSafe(id string, children []string) bool {
	for _, s := range append([]string{id}, children...) {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// WithIDScope returns ctx carrying a fresh id scope; the host installs one per page render.
func WithIDScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, idScopeKey{}, newIDScope(nil))
}

// WithIDNamespace returns ctx carrying a fresh scope whose derived ids read "<encoded ns>--<id>", suffixed within the namespace and reserved in ctx's scope too; an empty ns gives a plain fresh scope.
func WithIDNamespace(ctx context.Context, ns string) context.Context {
	s := newIDScope(scopeOf(ctx))
	s.rawNS, s.ns, s.outer = ns, encodeNamespace(ns), ctx
	return context.WithValue(ctx, idScopeKey{}, s)
}

// WithIDNamespaceKind is [WithIDNamespace] with the namespace "_<kind>-<encoded ns>", apart from every plain one; it panics unless kind is g to z and ns is non-empty.
func WithIDNamespaceKind(ctx context.Context, kind byte, ns string) context.Context {
	if kind < 'g' || kind > 'z' {
		panic("render: WithIDNamespaceKind kind must be a letter from g to z")
	}
	if ns == "" {
		panic("render: WithIDNamespaceKind needs a namespace")
	}
	s := newIDScope(scopeOf(ctx))
	s.rawNS, s.nsKind, s.ns, s.outer = ns, kind, "_"+string(kind)+"-"+encodeNamespace(ns), ctx
	return context.WithValue(ctx, idScopeKey{}, s)
}

func encodeNamespace(ns string) string {
	alnum := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	var b strings.Builder
	for i := 0; i < len(ns); i++ {
		c := ns[i]
		switch {
		case alnum(c):
			b.WriteByte(c)
		case c == '-' && i > 0 && alnum(ns[i-1]) && i+1 < len(ns) && alnum(ns[i+1]):
			b.WriteByte(c)
		default:
			const hex = "0123456789abcdef"
			b.WriteByte('_')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func recordingScopeOf(ctx context.Context) *idScope {
	for cur := scopeOf(ctx); cur != nil; cur = scopeOf(cur.outer) {
		if cur.rec != nil {
			return cur
		}
	}
	return nil
}

// UniqueID returns id, or id-2, id-3 on a repeat in ctx's scope, taking id and each id+child; with no scope or an empty id it returns id, and in a region a placeholder Settle replaces.
func UniqueID(ctx context.Context, id string, children ...string) string {
	s := scopeOf(ctx)
	if s == nil || id == "" {
		return id
	}
	if rec := recordingScopeOf(ctx); rec != nil && tokenSafe(id, children) {
		var target *idScope
		if rec != s {
			target = s
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		i := rec.rec.add(idOp{id: id, children: children, target: target})
		return rec.rec.prefix + strconv.Itoa(i) + "z"
	}
	pre, suf := s.split(id, children)
	return pre + id + suf
}

func (s *idScope) split(id string, children []string) (pre, suf string) {
	if s.rec != nil {
		s.mu.Lock()
		k := strconv.Itoa(s.rec.add(idOp{id: id, children: children, split: true}))
		s.mu.Unlock()
		return s.rec.prefix + k + "p", s.rec.prefix + k + "s"
	}
	if rec := recordingScopeOf(s.outer); rec != nil {
		rec.mu.Lock()
		k := strconv.Itoa(rec.rec.add(idOp{id: id, children: children, split: true, target: s}))
		rec.mu.Unlock()
		return rec.rec.prefix + k + "p", rec.rec.prefix + k + "s"
	}
	return s.splitAgainst(s.outer, id, children, nil)
}

func (s *idScope) effectiveNS(resolve func(string) string) string {
	if s.rawNS == "" || resolve == nil || !containsToken(s.rawNS) {
		return s.ns
	}
	resolved := resolve(s.rawNS)
	if s.nsKind != 0 {
		return "_" + string(s.nsKind) + "-" + encodeNamespace(resolved)
	}
	return encodeNamespace(resolved)
}

func (s *idScope) splitAgainst(outer context.Context, id string, children []string, resolve func(string) string) (pre, suf string) {
	parent := scopeOf(outer)
	s.mu.Lock()
	if ns := s.effectiveNS(resolve); ns != "" {
		pre = ns + "--"
	}
	final := s.nextAgainst(parent, pre+id, children)
	s.mu.Unlock()
	if outer != nil {
		ReserveID(outer, final, children...)
	}
	return pre, final[len(pre)+len(id):]
}

func (s *idScope) isFreeIn(parent *idScope, id string, children []string) bool {
	if !s.free(id, children) {
		return false
	}
	if parent == nil || parent == s {
		return true
	}
	parent.mu.Lock()
	ok := parent.free(id, children)
	parent.mu.Unlock()
	return ok
}

func (s *idScope) nextAgainst(parent *idScope, id string, children []string) string {
	if s.last[id] == 0 && s.isFreeIn(parent, id, children) {
		s.last[id] = 1
		s.take(id, children)
		return id
	}
	n := max(s.last[id], 1)
	for {
		n++
		cand := id + "-" + strconv.Itoa(n)
		if s.isFreeIn(parent, cand, children) {
			s.last[id] = n
			s.take(cand, children)
			return cand
		}
	}
}

func (s *idScope) free(id string, children []string) bool {
	if s.taken[id] {
		return false
	}
	for _, c := range children {
		if s.taken[id+c] {
			return false
		}
	}
	return true
}

func (s *idScope) take(id string, children []string) {
	s.taken[id] = true
	for _, c := range children {
		s.taken[id+c] = true
	}
}

func (s *idScope) next(id string, children []string) string {
	if s.last[id] == 0 && s.free(id, children) {
		s.last[id] = 1
		s.take(id, children)
		return id
	}
	n := max(s.last[id], 1)
	for {
		n++
		cand := id + "-" + strconv.Itoa(n)
		if s.free(cand, children) {
			s.last[id] = n
			s.take(cand, children)
			return cand
		}
	}
}

// ReserveID records an explicit id and its children in ctx's scope unchanged, so a derived id that would repeat one is suffixed.
func ReserveID(ctx context.Context, id string, children ...string) {
	s := scopeOf(ctx)
	if s == nil || id == "" || containsToken(id) {
		return
	}
	s.mu.Lock()
	s.take(id, children)
	if s.rec != nil {
		s.rec.add(idOp{id: id, children: children, reserve: true})
	}
	outer := s.outer
	s.mu.Unlock()
	if outer != nil {
		ReserveID(outer, id, children...)
	}
}

// HasIDScope reports whether ctx carries an id scope.
func HasIDScope(ctx context.Context) bool { return scopeOf(ctx) != nil }

func scopeOf(ctx context.Context) *idScope {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(idScopeKey{}).(*idScope)
	return s
}

var batchSeq atomic.Uint64

// RegionBatch settles the ids of n concurrently rendered regions: render region i with Context(i), then call Settle for each region in order.
type RegionBatch struct {
	parent     context.Context
	regions    []*idScope
	settled    []bool
	settledRep []*tokenReplacer
	reserved   bool
}

// NewRegionBatch prepares n regions under ctx's scope; with no scope every region renders with ctx and Settle changes nothing.
func NewRegionBatch(ctx context.Context, n int) *RegionBatch {
	b := &RegionBatch{parent: ctx}
	if scopeOf(ctx) == nil {
		return b
	}
	seq := strconv.FormatUint(batchSeq.Add(1), 10)
	b.regions = make([]*idScope, n)
	b.settled = make([]bool, n)
	b.settledRep = make([]*tokenReplacer, n)
	for i := range b.regions {
		s := newIDScope(scopeOf(ctx))
		s.rec = &regionLog{prefix: tokenPrefix + seq + "x" + strconv.Itoa(i) + "x"}
		b.regions[i] = s
	}
	return b
}

// Context returns the render context of region i.
func (b *RegionBatch) Context(i int) context.Context {
	if b.regions == nil {
		return b.parent
	}
	return context.WithValue(b.parent, idScopeKey{}, b.regions[i])
}

// Reset clears an unsettled region i before any Settle call so its render can be retried with a fresh placeholder prefix.
func (b *RegionBatch) Reset(i int) {
	if b.regions == nil {
		return
	}
	if b.reserved || b.settled[i] {
		panic("render: RegionBatch.Reset called after Settle")
	}
	seq := strconv.FormatUint(batchSeq.Add(1), 10)
	s := newIDScope(scopeOf(b.parent))
	s.rec = &regionLog{prefix: tokenPrefix + seq + "x" + strconv.Itoa(i) + "x"}
	b.regions[i] = s
}

// Rebind returns ctx routed to region i when ctx is recording inside another region of b,
// preserving ctx's values, cancellation, and any open ID namespaces.
func (b *RegionBatch) Rebind(i int, ctx context.Context) context.Context {
	if b.regions == nil {
		return ctx
	}
	var chain []*idScope
	var rec *idScope
	for cur := scopeOf(ctx); cur != nil; cur = scopeOf(cur.outer) {
		if cur.rec != nil {
			rec = cur
			break
		}
		chain = append(chain, cur)
	}
	if rec == nil || rec == b.regions[i] || !slices.Contains(b.regions, rec) {
		return ctx
	}
	out := context.WithValue(ctx, idScopeKey{}, b.regions[i])
	for j := len(chain) - 1; j >= 0; j-- {
		ns := chain[j]
		if ns.nsKind != 0 {
			out = WithIDNamespaceKind(out, ns.nsKind, ns.rawNS)
		} else {
			out = WithIDNamespace(out, ns.rawNS)
		}
	}
	return out
}

// Settle hands region i's ids out from the parent scope, explicit ids of every region first on the first call, and returns the replacer for region i's output; call it once per region, in order, after all have rendered.
func (b *RegionBatch) Settle(i int) func(HTML) HTML {
	keep := func(h HTML) HTML { return h }
	if b.regions == nil {
		return keep
	}
	if !b.reserved {
		b.reserved = true
		b.reserveInto(b.parent)
	}
	rep, ok := b.settleInto(b.parent, i, nil)
	b.settled[i] = true
	if !ok {
		return keep
	}
	b.settledRep[i] = rep
	log := b.regions[i].settled
	log.mu.Lock()
	log.reps = append(log.reps, rep)
	log.mu.Unlock()
	return func(h HTML) HTML { return HTML(rep.Replace(string(h))) }
}

// Preview returns the replacer Settle(i) would produce without mutating the batch or parent id scope.
func (b *RegionBatch) Preview(i int) func(HTML) HTML {
	keep := func(h HTML) HTML { return h }
	if b.regions == nil {
		return keep
	}
	if b.settled[i] {
		if rep := b.settledRep[i]; rep != nil {
			return func(h HTML) HTML { return HTML(rep.Replace(string(h))) }
		}
		return keep
	}
	clones := map[*idScope]*idScope{}
	parentScope := cloneIDScope(scopeOf(b.parent), clones)
	parentCtx := context.WithValue(b.parent, idScopeKey{}, parentScope)
	if !b.reserved {
		b.reserveInto(parentCtx)
	}
	var targetRep *tokenReplacer
	for j := 0; j <= i; j++ {
		if b.settled[j] {
			continue
		}
		rep, ok := b.settleInto(parentCtx, j, clones)
		if !ok {
			continue
		}
		parentScope.settled.reps = append(parentScope.settled.reps, rep)
		if j == i {
			targetRep = rep
		}
	}
	if targetRep == nil {
		return keep
	}
	return func(h HTML) HTML { return HTML(targetRep.Replace(string(h))) }
}

func (b *RegionBatch) reserveInto(parent context.Context) {
	for _, r := range b.regions {
		for _, op := range r.record() {
			if op.reserve {
				ReserveID(parent, op.id, op.children...)
			}
		}
	}
}

func (b *RegionBatch) settleInto(parent context.Context, i int, clones map[*idScope]*idScope) (*tokenReplacer, bool) {
	r := b.regions[i]
	ops := r.record()
	tokens := make([]settledToken, len(ops))
	hasAny := false
	for k, op := range ops {
		if op.reserve {
			continue
		}
		if clones != nil && op.target != nil {
			op.target = cloneIDScope(op.target, clones)
		}
		curRep := &tokenReplacer{prefix: r.rec.prefix, tokens: tokens[:k]}
		resolvePrev := func(raw string) string {
			return resolvePendingToken(parent, curRep, raw)
		}
		tokens[k] = settleRegionOp(parent, op, resolvePrev)
		hasAny = true
	}
	if !hasAny {
		return nil, false
	}
	return &tokenReplacer{prefix: r.rec.prefix, tokens: tokens}, true
}

type tokenRef struct {
	prefix string
	idx    int
	kind   byte
}

const maxTokenExpansions = 1024

func resolvePendingToken(parent context.Context, curRep *tokenReplacer, raw string) string {
	if !strings.Contains(raw, tokenPrefix) {
		return raw
	}
	var reps []*tokenReplacer
	if sc := scopeOf(parent); sc != nil && sc.settled != nil {
		sc.settled.mu.Lock()
		reps = append(reps, sc.settled.reps...)
		sc.settled.mu.Unlock()
	}
	if curRep != nil && len(curRep.tokens) > 0 {
		reps = append(reps, curRep)
	}
	if len(reps) == 0 {
		return raw
	}
	byPrefix := make(map[string]*tokenReplacer, len(reps))
	for _, tr := range reps {
		byPrefix[tr.prefix] = tr
	}
	budget := maxTokenExpansions
	return expandTokens(raw, byPrefix, map[tokenRef]bool{}, &budget)
}

func expandTokens(s string, byPrefix map[string]*tokenReplacer, visiting map[tokenRef]bool, budget *int) string {
	idx := strings.Index(s, tokenPrefix)
	if idx < 0 || *budget <= 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for {
		b.WriteString(s[pos:idx])
		if ref, val, nextPos, ok := matchAnyToken(s, idx, byPrefix); ok && !visiting[ref] && *budget > 0 {
			*budget--
			visiting[ref] = true
			b.WriteString(expandTokens(val, byPrefix, visiting, budget))
			delete(visiting, ref)
			pos = nextPos
		} else {
			b.WriteString(tokenPrefix)
			pos = idx + len(tokenPrefix)
		}
		rel := strings.Index(s[pos:], tokenPrefix)
		if rel < 0 {
			b.WriteString(s[pos:])
			return b.String()
		}
		idx = pos + rel
	}
}

func matchAnyToken(s string, start int, byPrefix map[string]*tokenReplacer) (tokenRef, string, int, bool) {
	i := start + len(tokenPrefix)
	for n := 0; n < 2; n++ {
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i || j >= len(s) || s[j] != 'x' {
			return tokenRef{}, "", 0, false
		}
		i = j + 1
	}
	tr := byPrefix[s[start:i]]
	if tr == nil {
		return tokenRef{}, "", 0, false
	}
	val, nextPos, ok := tr.matchAt(s, i)
	if !ok {
		return tokenRef{}, "", 0, false
	}
	k, _ := strconv.Atoi(s[i : nextPos-1])
	return tokenRef{prefix: tr.prefix, idx: k, kind: s[nextPos-1]}, val, nextPos, true
}

func cloneIDScope(s *idScope, clones map[*idScope]*idScope) *idScope {
	if s == nil {
		return nil
	}
	if c, ok := clones[s]; ok {
		return c
	}
	s.mu.Lock()
	c := &idScope{
		taken:   maps.Clone(s.taken),
		last:    maps.Clone(s.last),
		ns:      s.ns,
		rawNS:   s.rawNS,
		nsKind:  s.nsKind,
		outer:   s.outer,
		settled: cloneSettledLog(s.settled),
	}
	if s.rec != nil {
		c.rec = &regionLog{prefix: s.rec.prefix, ops: slices.Clone(s.rec.ops)}
	}
	s.mu.Unlock()
	if c.taken == nil {
		c.taken = map[string]bool{}
	}
	if c.last == nil {
		c.last = map[string]int{}
	}
	clones[s] = c
	if outer := scopeOf(c.outer); outer != nil {
		c.outer = context.WithValue(c.outer, idScopeKey{}, cloneIDScope(outer, clones))
	}
	return c
}

func cloneSettledLog(log *settledLog) *settledLog {
	if log == nil {
		return &settledLog{}
	}
	log.mu.Lock()
	reps := slices.Clone(log.reps)
	log.mu.Unlock()
	return &settledLog{reps: reps}
}

func resolveOpStrings(op idOp, resolve func(string) string) (string, []string) {
	id := op.id
	if resolve != nil && containsToken(id) {
		id = resolve(id)
	}
	children := op.children
	cloned := false
	for i, c := range children {
		if resolve != nil && containsToken(c) {
			if !cloned {
				children = slices.Clone(op.children)
				cloned = true
			}
			children[i] = resolve(c)
		}
	}
	return id, children
}

func settleRegionOp(parent context.Context, op idOp, resolve func(string) string) settledToken {
	if op.target != nil {
		return settleNamespacedOp(parent, op, resolve)
	}
	id, children := op.id, op.children
	if recordingScopeOf(parent) == nil {
		id, children = resolveOpStrings(op, resolve)
	}
	if op.split {
		pre, suf := scopeOf(parent).split(id, children)
		return settledToken{p: pre, s: suf, hasSplit: true}
	}
	return settledToken{z: UniqueID(parent, id, children...), hasZ: true}
}

func settleNamespacedOp(parent context.Context, op idOp, resolve func(string) string) settledToken {
	if rec := recordingScopeOf(parent); rec != nil {
		rec.mu.Lock()
		i := rec.rec.add(idOp{id: op.id, children: op.children, split: op.split, target: op.target})
		rec.mu.Unlock()
		k := strconv.Itoa(i)
		if op.split {
			return settledToken{p: rec.rec.prefix + k + "p", s: rec.rec.prefix + k + "s", hasSplit: true}
		}
		return settledToken{z: rec.rec.prefix + k + "z", hasZ: true}
	}
	id, children := resolveOpStrings(op, resolve)
	pre, suf := op.target.splitAgainst(parent, id, children, resolve)
	if op.split {
		return settledToken{p: pre, s: suf, hasSplit: true}
	}
	return settledToken{z: pre + id + suf, hasZ: true}
}

// ReserveRendered reserves for region i every id attribute written in hs; call it before the first Settle, after which it reserves in the parent scope at once.
func (b *RegionBatch) ReserveRendered(i int, hs ...HTML) {
	if b.regions == nil {
		return
	}
	r := b.regions[i]
	for _, h := range hs {
		for _, id := range writtenIDs(string(h)) {
			if b.reserved {
				ReserveID(b.parent, id)
				continue
			}
			r.mu.Lock()
			r.rec.ops = append(r.rec.ops, idOp{id: id, reserve: true})
			r.mu.Unlock()
		}
	}
}

func writtenIDs(s string) []string {
	if !mayContainIDAttr(s) {
		return nil
	}
	if ids, ok := writtenIDsFast(s); ok {
		return ids
	}
	return writtenIDsTokenizer(s)
}

func writtenIDsFast(s string) ([]string, bool) {
	var out []string
	for i := 0; i < len(s); {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			return out, true
		}
		next, stop, fallback := advanceWrittenIDMarkup(s, i+lt, &out)
		if fallback {
			return nil, false
		}
		if stop {
			return out, true
		}
		i = next
	}
	return out, true
}

func writtenIDsTokenizer(s string) []string {
	var out []string
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return out
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		if id := tokenizerTagID(z); id != "" && !containsToken(id) {
			out = append(out, id)
		}
	}
}

func tokenizerTagID(z *html.Tokenizer) string {
	_, more := z.TagName()
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == "id" {
			return string(v)
		}
	}
	return ""
}

func advanceWrittenIDMarkup(s string, ltPos int, out *[]string) (int, bool, bool) {
	if ltPos+1 >= len(s) {
		return len(s), true, false
	}
	next := s[ltPos+1]
	switch {
	case next == '!':
		return skipBangMarkup(s, ltPos+2), false, false
	case next == '?':
		gt := strings.IndexByte(s[ltPos+2:], '>')
		if gt < 0 {
			return len(s), true, false
		}
		return ltPos + 2 + gt + 1, false, false
	case next == '/':
		return skipClosingTag(s, ltPos+2)
	case isASCIIAlpha(next):
		return scanWrittenIDTag(s, ltPos+1, out)
	default:
		return ltPos + 1, false, false
	}
}

func scanWrittenIDTag(s string, nameStart int, out *[]string) (int, bool, bool) {
	end, tagName, id, complete := scanStartTagForID(s, nameStart)
	if !complete {
		return len(s), true, false
	}
	if id != "" && !containsToken(id) {
		*out = append(*out, id)
	}
	if isRawTextTag(tagName) {
		next, ok := skipRawTextEnd(s, end, tagName)
		if !ok {
			return 0, false, true
		}
		return next, false, false
	}
	return end, false, false
}

func skipClosingTag(s string, start int) (int, bool, bool) {
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '>':
			return i + 1, false, false
		case '"', '\'', '=', '<':
			// Non-simple closing tag with attributes/quotes: defer to x/net/html.
			return 0, false, true
		}
	}
	return len(s), true, false
}

func skipBangMarkup(s string, after int) int {
	if strings.HasPrefix(s[after:], "--") {
		return skipHTMLComment(s, after+2)
	}
	gt := strings.IndexByte(s[after:], '>')
	if gt < 0 {
		return len(s)
	}
	return after + gt + 1
}

func skipHTMLComment(s string, body int) int {
	if strings.HasPrefix(s[body:], ">") {
		return body + 1
	}
	if strings.HasPrefix(s[body:], "->") {
		return body + 2
	}
	for pos := body; pos < len(s); {
		dash := strings.Index(s[pos:], "--")
		if dash < 0 {
			return len(s)
		}
		pos += dash
		if strings.HasPrefix(s[pos:], "-->") {
			return pos + 3
		}
		if strings.HasPrefix(s[pos:], "--!>") {
			return pos + 4
		}
		pos++
	}
	return len(s)
}

func scanTagNameEnd(s string, i int) int {
	for i < len(s) && !isHTMLSpaceByte(s[i]) && s[i] != '>' && s[i] != '/' {
		i++
	}
	return i
}

func skipAttrSeparators(s string, i int) int {
	for i < len(s) && (isHTMLSpaceByte(s[i]) || s[i] == '/') {
		i++
	}
	return i
}

func scanAttrName(s string, i int) (string, int) {
	start := i
	if s[i] == '=' {
		i++
	}
	for i < len(s) && !isHTMLSpaceByte(s[i]) && s[i] != '=' && s[i] != '>' && s[i] != '/' {
		i++
	}
	return s[start:i], i
}

func scanStartTagForID(s string, nameStart int) (end int, tagName, id string, complete bool) {
	i := scanTagNameEnd(s, nameStart)
	tagName = s[nameStart:i]
	seenID, needFallback := false, false
	for {
		i = skipAttrSeparators(s, i)
		if i >= len(s) {
			return i, tagName, "", false
		}
		if s[i] == '>' {
			if needFallback {
				id = decodeTagIDWithTokenizer(s[nameStart-1 : i+1])
			}
			return i + 1, tagName, id, true
		}
		key, next := scanAttrName(s, i)
		val, nextPos, ok := scanAttrValue(s, next)
		if !ok {
			return nextPos, tagName, "", false
		}
		i = nextPos
		recordTagID(key, val, &seenID, &needFallback, &id)
	}
}

func recordTagID(key, val string, seenID, needFallback *bool, id *string) {
	if *seenID || !isIDAttrName(key) {
		return
	}
	*seenID = true
	if needsIDDecode(val) {
		*needFallback = true
		return
	}
	*id = val
}

func scanAttrValue(s string, i int) (val string, next int, ok bool) {
	j := i
	for j < len(s) && isHTMLSpaceByte(s[j]) {
		j++
	}
	if j >= len(s) || s[j] != '=' {
		return "", j, true
	}
	j++
	for j < len(s) && isHTMLSpaceByte(s[j]) {
		j++
	}
	if j >= len(s) {
		return "", j, false
	}
	if s[j] == '"' || s[j] == '\'' {
		q := s[j]
		vStart := j + 1
		closeOff := strings.IndexByte(s[vStart:], q)
		if closeOff < 0 {
			return "", len(s), false
		}
		return s[vStart : vStart+closeOff], vStart + closeOff + 1, true
	}
	vStart := j
	for j < len(s) && !isHTMLSpaceByte(s[j]) && s[j] != '>' {
		j++
	}
	return s[vStart:j], j, true
}

func needsIDDecode(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] == '&' || raw[i] == '\r' || raw[i] == 0 {
			return true
		}
	}
	return false
}

func decodeTagIDWithTokenizer(tag string) string {
	z := html.NewTokenizer(strings.NewReader(tag))
	if tt := z.Next(); tt == html.StartTagToken || tt == html.SelfClosingTagToken {
		_, more := z.TagName()
		for more {
			var k, v []byte
			k, v, more = z.TagAttr()
			if string(k) == "id" {
				return string(v)
			}
		}
	}
	return ""
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isHTMLSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func isIDAttrName(k string) bool {
	return len(k) == 2 && (k[0] == 'i' || k[0] == 'I') && (k[1] == 'd' || k[1] == 'D')
}

func isRawTextTag(name string) bool {
	switch len(name) {
	case 3:
		return strings.EqualFold(name, "xmp")
	case 5:
		return strings.EqualFold(name, "style") || strings.EqualFold(name, "title")
	case 6:
		return strings.EqualFold(name, "script") || strings.EqualFold(name, "iframe")
	case 7:
		return strings.EqualFold(name, "noembed")
	case 8:
		return strings.EqualFold(name, "textarea") || strings.EqualFold(name, "noframes") || strings.EqualFold(name, "noscript")
	case 9:
		return strings.EqualFold(name, "plaintext")
	default:
		return false
	}
}

func skipRawTextEnd(s string, from int, tagName string) (int, bool) {
	if strings.EqualFold(tagName, "plaintext") {
		return len(s), true
	}
	isScript := strings.EqualFold(tagName, "script")
	n := len(tagName)
	scanFrom := from
	for i := from; i+2+n <= len(s); {
		off := strings.Index(s[i:], "</")
		if off < 0 {
			return len(s), true
		}
		if isScript && scriptChunkHasCommentOpen(s, from, scanFrom, i+off) {
			// HTML5 script data escaped / double-escaped state ("<!--" inside <script>)
			// can nest <script>...</script> before closing; defer to x/net/html.
			return 0, false
		}
		pos := i + off + 2
		scanFrom = pos
		end, matched, fallback := matchRawTextClose(s, pos, tagName)
		if fallback {
			return 0, false
		}
		if matched {
			return end, true
		}
		i = pos
	}
	return len(s), true
}

func scriptChunkHasCommentOpen(s string, from, scanFrom, end int) bool {
	lo := scanFrom - 3
	if lo < from {
		lo = from
	}
	if end <= lo {
		return false
	}
	return strings.Contains(s[lo:end], "<!--")
}

func matchRawTextClose(s string, pos int, tagName string) (int, bool, bool) {
	n := len(tagName)
	if pos+n > len(s) || !strings.EqualFold(s[pos:pos+n], tagName) {
		return 0, false, false
	}
	after := pos + n
	if after < len(s) && !isHTMLSpaceByte(s[after]) && s[after] != '>' && s[after] != '/' {
		return 0, false, false
	}
	end, _, fallback := skipClosingTag(s, after)
	if fallback {
		return 0, false, true
	}
	return end, true, false
}

func mayContainIDAttr(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if (s[i] == 'i' || s[i] == 'I') && (s[i+1] == 'd' || s[i+1] == 'D') {
			j := i + 2
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r' || s[j] == '\f') {
				j++
			}
			if j < len(s) && s[j] == '=' {
				return true
			}
		}
	}
	return false
}

func containsToken(s string) bool {
	digits := func(i int) int {
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i {
			return -1
		}
		return j
	}
	for off := 0; ; {
		k := strings.Index(s[off:], tokenPrefix)
		if k < 0 {
			return false
		}
		i := off + k + len(tokenPrefix)
		off = i
		ok := true
		for n := 0; n < 3 && ok; n++ {
			if i = digits(i); i < 0 {
				ok = false
				break
			}
			sep := byte('x')
			if n == 2 {
				sep = 0
			}
			if sep != 0 {
				if i >= len(s) || s[i] != sep {
					ok = false
				} else {
					i++
				}
			}
		}
		if ok && i < len(s) && (s[i] == 'z' || s[i] == 'p' || s[i] == 's') {
			return true
		}
	}
}

// SettleIDs replaces the placeholders in s that the regions settled so
// far under ctx's scope stand for. A value a component built during a
// region's render (HTML seeded into a signal slice, say) holds the
// region's placeholders, and the region's Settle only rewrote the HTML
// it was handed: the host runs a value that leaves the render some
// other way through SettleIDs once the render is done. With no scope s
// is returned as is.
func SettleIDs(ctx context.Context, s string) string {
	sc := scopeOf(ctx)
	if sc == nil || !strings.Contains(s, tokenPrefix) {
		return s
	}
	sc.settled.mu.Lock()
	reps := sc.settled.reps
	sc.settled.mu.Unlock()
	for _, r := range reps {
		s = r.Replace(s)
	}
	return s
}

func (s *idScope) record() []idOp {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.ops
}
