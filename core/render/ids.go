package render

import (
	"bytes"
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/net/html"
)

type idScopeKey struct{}

type requestPathKey struct{}

// WithRequestPath returns ctx carrying path, the current request's URL path,
// so navigation components can mark the active link and open its ancestor
// groups during SSR without each call site threading CurrentPath by hand.
func WithRequestPath(ctx context.Context, path string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestPathKey{}, path)
}

// RequestPath returns the request path attached to ctx by WithRequestPath, or "".
func RequestPath(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	p, _ := ctx.Value(requestPathKey{}).(string)
	return p
}

type requestOriginKey struct{}

// WithRequestOrigin returns ctx carrying origin, the current request's scheme and host
// ("https://example.com"), so a navigation component can tell a link that spells out this site's
// own origin from a link to another site, as the browser's URL.origin does.
func WithRequestOrigin(ctx context.Context, origin string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestOriginKey{}, origin)
}

// RequestOrigin returns the origin attached to ctx by WithRequestOrigin, or "".
func RequestOrigin(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	o, _ := ctx.Value(requestOriginKey{}).(string)
	return o
}

type requestQueryKey struct{}

// WithRequestQuery returns ctx carrying query, the current request's raw URL query (no leading
// "?"), so a navigation component resolving its current link from RequestPath can tell
// /orders?status=open from /orders.
func WithRequestQuery(ctx context.Context, query string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestQueryKey{}, query)
}

// RequestQuery returns the raw query attached to ctx by WithRequestQuery, or "".
func RequestQuery(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	q, _ := ctx.Value(requestQueryKey{}).(string)
	return q
}

type requestEscapedPathKey struct{}

// WithRequestEscapedPath returns ctx carrying path, the current request's URL path as the browser
// sent it (url.URL.EscapedPath), so RequestURI keeps an escaped %3F or %2F apart from the ? and /
// that RequestPath's decoded form turns them into.
func WithRequestEscapedPath(ctx context.Context, path string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestEscapedPathKey{}, path)
}

// RequestURI returns the request path, then "?" and RequestQuery when the query is non-empty: the
// page URL a navigation component marks current, spelled as the browser's location spells it. The
// path is the one WithRequestEscapedPath attached while it still decodes to RequestPath, else
// RequestPath. "" when ctx carries no path.
func RequestURI(ctx context.Context) string {
	p := RequestPath(ctx)
	if ctx != nil {
		e, _ := ctx.Value(requestEscapedPathKey{}).(string)
		if d, err := url.PathUnescape(e); err == nil && e != "" && d == p {
			p = e
		}
	}
	if q := RequestQuery(ctx); p != "" && q != "" {
		return p + "?" + q
	}
	return p
}

type idScope struct {
	mu      sync.Mutex
	taken   map[string]bool
	last    map[string]int
	rec     *regionLog
	ns      string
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

func matchToken[T ~string | ~[]byte](tr *tokenReplacer, s T, after int) (string, int, bool) {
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

func appendSettled[T ~string | ~[]byte](dst []byte, tr *tokenReplacer, s T, index func(s, sub T) int) []byte {
	prefix := T(tr.prefix)
	pos := 0
	for {
		rel := index(s[pos:], prefix)
		if rel < 0 {
			return append(dst, s[pos:]...)
		}
		after := pos + rel + len(prefix)
		if val, next, ok := matchToken(tr, s, after); ok {
			dst = append(append(dst, s[pos:pos+rel]...), val...)
			pos = next
			continue
		}
		dst = append(dst, s[pos:after]...)
		pos = after
	}
}

func (tr *tokenReplacer) Replace(s string) string {
	if !strings.Contains(s, tr.prefix) {
		return s
	}
	if len(s) > maxPooledBufCap { // the pool would drop the buffer, so the string takes it
		out := appendSettled(make([]byte, 0, len(s)), tr, s, strings.Index)
		return unsafe.String(unsafe.SliceData(out), len(out))
	}
	w := AcquireBuf(len(s))
	defer ReleaseBuf(w)
	w.b = appendSettled(w.b, tr, s, strings.Index)
	return string(w.b)
}

func (tr *tokenReplacer) replaceBuf(w *Buf, start int) {
	if !bytes.Contains(w.b[start:], []byte(tr.prefix)) {
		return
	}
	out := AcquireBuf(len(w.b))
	out.b = append(out.b, w.b[:start]...)
	out.b = appendSettled(out.b, tr, w.b[start:], bytes.Index)
	w.b, out.b = out.b, w.b
	ReleaseBuf(out)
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

// WithIDScopeFrom returns ctx carrying scopeCtx's id scope (or none if scopeCtx has none),
// keeping ctx's deadline, cancellation, and other values intact.
func WithIDScopeFrom(ctx, scopeCtx context.Context) context.Context {
	if scopeOf(ctx) == scopeOf(scopeCtx) {
		return ctx
	}
	return context.WithValue(ctx, idScopeKey{}, scopeOf(scopeCtx))
}

// WithIDNamespace returns ctx carrying a fresh scope whose derived ids read "<encoded ns>--<id>", suffixed within the namespace and reserved in ctx's scope too; an empty ns gives a plain fresh scope.
func WithIDNamespace(ctx context.Context, ns string) context.Context {
	s := newIDScope(scopeOf(ctx))
	s.ns, s.outer = encodeNamespace(ns), ctx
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
	s.ns, s.outer = "_"+string(kind)+"-"+encodeNamespace(ns), ctx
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

// UniqueID returns id, or id-2, id-3 on a repeat in ctx's scope, taking id and each id+child; with no scope or an empty id it returns id, and in a region a placeholder Settle replaces.
func UniqueID(ctx context.Context, id string, children ...string) string {
	s := scopeOf(ctx)
	if s == nil || id == "" {
		return id
	}
	if s.rec != nil && tokenSafe(id, children) {
		s.mu.Lock()
		defer s.mu.Unlock()
		i := s.rec.add(idOp{id: id, children: children})
		return s.rec.prefix + strconv.Itoa(i) + "z"
	}
	pre, suf := s.split(id, children)
	return pre + id + suf
}

func (s *idScope) split(id string, children []string) (pre, suf string) {
	s.mu.Lock()
	if s.rec != nil {
		k := strconv.Itoa(s.rec.add(idOp{id: id, children: children, split: true}))
		s.mu.Unlock()
		return s.rec.prefix + k + "p", s.rec.prefix + k + "s"
	}
	if s.ns != "" {
		pre = s.ns + "--"
	}
	final := s.next(pre+id, children)
	outer := s.outer
	s.mu.Unlock()
	if outer != nil {
		ReserveID(outer, final, children...)
	}
	return pre, final[len(pre)+len(id):]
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
	parent   context.Context
	regions  []*idScope
	reserved bool
}

// NewRegionBatch prepares n regions under ctx's scope; with no scope every region renders with ctx and Settle changes nothing.
func NewRegionBatch(ctx context.Context, n int) *RegionBatch {
	b := &RegionBatch{parent: ctx}
	if scopeOf(ctx) == nil {
		return b
	}
	seq := strconv.FormatUint(batchSeq.Add(1), 10)
	b.regions = make([]*idScope, n)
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

// Settle hands region i's ids out from the parent scope, explicit ids of every region first on the first call, and returns the replacer for region i's output; call it once per region, in order, after all have rendered.
func (b *RegionBatch) Settle(i int) func(HTML) HTML {
	rep := b.settle(i)
	if rep == nil {
		return func(h HTML) HTML { return h }
	}
	return func(h HTML) HTML { return HTML(rep.Replace(string(h))) }
}

// SettleBuf is Settle for a region written to w from start on: it settles that output in place, with no copy of the page as a string, and returns the replacer for the region's other output. It gives w new storage, so a slice from w.Bytes() before the call is stale after it.
func (b *RegionBatch) SettleBuf(i int, w *Buf, start int) func(HTML) HTML {
	rep := b.settle(i)
	if rep == nil {
		return func(h HTML) HTML { return h }
	}
	rep.replaceBuf(w, start)
	return func(h HTML) HTML { return HTML(rep.Replace(string(h))) }
}

func (b *RegionBatch) settle(i int) *tokenReplacer {
	if b.regions == nil {
		return nil
	}
	if !b.reserved {
		b.reserved = true
		b.reserveInto(b.parent)
	}
	rep, ok := b.settleInto(b.parent, i)
	if !ok {
		return nil
	}
	log := b.regions[i].settled
	log.mu.Lock()
	log.reps = append(log.reps, rep)
	log.mu.Unlock()
	return rep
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

func (b *RegionBatch) settleInto(parent context.Context, i int) (*tokenReplacer, bool) {
	r := b.regions[i]
	ops := r.record()
	tokens := make([]settledToken, len(ops))
	hasAny := false
	for k, op := range ops {
		if op.reserve {
			continue
		}
		id, children := resolveOpPrev(parent, r.rec.prefix, tokens[:k], op)
		if op.split {
			pre, suf := scopeOf(parent).split(id, children)
			tokens[k] = settledToken{p: pre, s: suf, hasSplit: true}
		} else {
			tokens[k] = settledToken{z: UniqueID(parent, id, children...), hasZ: true}
		}
		hasAny = true
	}
	if !hasAny {
		return nil, false
	}
	return &tokenReplacer{prefix: r.rec.prefix, tokens: tokens}, true
}

func resolveOpPrev(parent context.Context, prefix string, prev []settledToken, op idOp) (string, []string) {
	resolve := func(s string) string {
		if !containsToken(s) {
			return s
		}
		s = SettleIDs(parent, s)
		if len(prev) > 0 && strings.Contains(s, prefix) {
			tr := &tokenReplacer{prefix: prefix, tokens: prev}
			s = tr.Replace(s)
		}
		return s
	}
	id := resolve(op.id)
	children := op.children
	cloned := false
	for i, c := range children {
		if containsToken(c) {
			if !cloned {
				children = slices.Clone(op.children)
				cloned = true
			}
			children[i] = resolve(c)
		}
	}
	return id, children
}

// ReserveRendered reserves for region i every id attribute written in hs; call it before the first Settle, after which it reserves in the parent scope at once.
func (b *RegionBatch) ReserveRendered(i int, hs ...HTML) {
	if b.regions == nil {
		return
	}
	for _, h := range hs {
		for _, id := range writtenIDs(string(h)) {
			b.reserveWritten(i, id)
		}
	}
}

// ReserveRenderedBytes is ReserveRendered for output still in a [Buf], read in place; it keeps no reference to seg.
func (b *RegionBatch) ReserveRenderedBytes(i int, seg []byte) {
	if b.regions == nil {
		return
	}
	for _, id := range writtenIDs(unsafe.String(unsafe.SliceData(seg), len(seg))) {
		b.reserveWritten(i, strings.Clone(id))
	}
}

func (b *RegionBatch) reserveWritten(i int, id string) {
	if b.reserved {
		ReserveID(b.parent, id)
		return
	}
	r := b.regions[i]
	r.mu.Lock()
	r.rec.ops = append(r.rec.ops, idOp{id: id, reserve: true})
	r.mu.Unlock()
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
	for i < len(s) && !endsAttrName[s[i]] {
		i++
	}
	return s[start:i], i
}

var endsAttrName = [256]bool{' ': true, '\t': true, '\n': true, '\r': true, '\f': true, '=': true, '>': true, '/': true}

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
