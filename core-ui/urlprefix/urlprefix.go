// Package urlprefix puts a locale prefix in front of the root-relative URLs a response carries.
package urlprefix

import (
	"bytes"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/mediatype"
	xhtml "golang.org/x/net/html"
)

// Rule says how to prefix a URL.
type Rule struct {
	// Prefix goes in front of each root-relative URL: "/es".
	Prefix string
	// Locales lists every locale segment, the default included.
	Locales []string
	// Origins lists absolute origins whose URLs are prefixed too.
	Origins []string
	// Keep, when set and true for a path, leaves its URL alone.
	Keep func(path string) bool
}

// URLAttrs lists the data-cui-* attributes whose value is a same-origin URL.
var URLAttrs = []string{
	"data-cui-intercept-panel",
	"data-cui-match-prefix",
	"data-cui-poll-src",
	"data-cui-push-state",
	"data-cui-rpc",
	"data-cui-rpc-navigate",
}

// Path returns u with the rule's prefix, or u unchanged when the rule
// leaves it alone.
func Path(u string, rule Rule) string {
	if rule.Prefix == "" || u == "" {
		return u
	}
	if rewritten, matched := pathOnOrigin(u, rule); matched {
		return rewritten
	}
	if u[0] != '/' || strings.HasPrefix(u, "//") {
		return u
	}
	if pathSegmentExcluded(u, rule) || pathKept(u, rule) {
		return u
	}
	return applyPathPrefix(u, rule.Prefix)
}

func pathOnOrigin(u string, rule Rule) (string, bool) {
	for _, o := range rule.Origins {
		if o == "" {
			continue
		}
		rest, ok := strings.CutPrefix(u, o)
		if !ok {
			continue
		}
		if rest == "" {
			return o + rule.Prefix, true
		}
		if rest[0] == '/' {
			return o + Path(rest, rule), true
		}
		if rest[0] == '?' || rest[0] == '#' {
			return o + rule.Prefix + rest, true
		}
	}
	return "", false
}

func pathSegmentExcluded(u string, rule Rule) bool {
	seg := u[1:]
	if i := strings.IndexAny(seg, "/?#"); i >= 0 {
		seg = seg[:i]
	}
	if strings.IndexByte(seg, '%') >= 0 {
		if dec, err := url.PathUnescape(seg); err == nil {
			seg, _, _ = strings.Cut(dec, "/")
		}
	}
	if seg == "__gofastr" || slices.Contains(rule.Locales, seg) {
		return true
	}
	return len(seg)+1 == len(rule.Prefix) && rule.Prefix[0] == '/' && rule.Prefix[1:] == seg
}

func pathKept(u string, rule Rule) bool {
	if rule.Keep == nil {
		return false
	}
	p := u
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	//gofastr:allow(recovercallback) Keep is set only by a static export build (framework/static), which calls HTML on its own goroutine; Middleware's per-request rule never sets it, so no request path reaches this call.
	return rule.Keep(p)
}

func applyPathPrefix(u, prefix string) string {
	if u == "/" {
		return prefix
	}
	if u[1] == '?' || u[1] == '#' {
		return prefix + u[1:]
	}
	return prefix + u
}

// Refresh returns v, a Refresh header or meta refresh content, with the rule applied to its URL.
func Refresh(v string, rule Rule) string {
	start, end, ok := refreshURL(v)
	if !ok || rule.Prefix == "" {
		return v
	}
	return v[:start] + Path(v[start:end], rule) + v[end:]
}

func refreshURL(v string) (start, end int, ok bool) {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }
	i := 0
	skip := func() {
		for i < len(v) && space(v[i]) {
			i++
		}
	}
	skip()
	t := i
	for i < len(v) && (v[i] >= '0' && v[i] <= '9' || v[i] == '.') {
		i++
	}
	if i == t || i == len(v) || !(v[i] == ';' || v[i] == ',' || space(v[i])) {
		return 0, 0, false
	}
	skip()
	if i < len(v) && (v[i] == ';' || v[i] == ',') {
		i++
	}
	skip()
	if len(v)-i >= 3 && strings.EqualFold(v[i:i+3], "url") {
		at := i
		i += 3
		skip()
		if i == len(v) || v[i] != '=' {
			i = at
		} else {
			i++
			skip()
		}
	}
	end = len(v)
	if i < len(v) && (v[i] == '\'' || v[i] == '"') {
		q := v[i]
		i++
		if j := strings.IndexByte(v[i:], q); j >= 0 {
			end = i + j
		}
	}
	return i, end, i < end
}

type scannedAttr struct {
	nameStart, nameEnd int
	valStart, valEnd   int
	end                int
	hasVal             bool
	quoted             byte // 0, '\'', or '"'
}

type attrEdit struct {
	start, end int
	nameLower  string
	// When newVal != "", write newVal escaped; otherwise write rule.Prefix + page[valStart:valEnd] escaped.
	newVal           string
	valStart, valEnd int
}

// HTML returns page with the rule applied to each navigation URL attribute, or page unchanged when it cannot be read.
func HTML(page []byte, rule Rule) []byte {
	if rule.Prefix == "" || len(page) == 0 {
		return page
	}
	var out []byte
	last := 0
	var attrBuf [16]scannedAttr
	var editBuf [8]attrEdit

	for i := 0; i < len(page); {
		rel := bytes.IndexByte(page[i:], '<')
		if rel < 0 {
			break
		}
		lt := i + rel
		nextPos, tagBytes, attrs, selfClosing, ok := scanHTMLMarkup(page, lt, attrBuf[:0])
		if !ok {
			return page
		}
		if len(attrs) > 0 {
			edits := evalTagEdits(page, tagBytes, attrs, rule, editBuf[:0])
			out, last = appendAttrEdits(out, page, last, edits, rule.Prefix)
		}
		i = skipRawtextIfNeeded(page, nextPos, tagBytes, selfClosing)
	}
	if out == nil {
		return page
	}
	return append(out, page[last:]...)
}

func skipRawtextIfNeeded(page []byte, pos int, tag []byte, _ bool) int {
	if len(tag) == 0 {
		return pos
	}
	rawTag := rawtextTagName(tag)
	if rawTag == "plaintext" {
		return len(page)
	}
	if rawTag != "" {
		return skipRawtext(page, pos, rawTag)
	}
	return pos
}

func scanHTMLMarkup(page []byte, lt int, attrBuf []scannedAttr) (nextPos int, tag []byte, attrs []scannedAttr, selfClosing, ok bool) {
	if lt+1 >= len(page) {
		return 0, nil, nil, false, false
	}
	switch next := page[lt+1]; {
	case next == '/' || next == '?':
		gt := bytes.IndexByte(page[lt+2:], '>')
		if gt < 0 {
			return 0, nil, nil, false, false
		}
		return lt + 2 + gt + 1, nil, nil, false, true
	case next == '!':
		end, valid := scanMarkupDecl(page, lt)
		return end, nil, nil, false, valid
	case !isASCIIAlpha(next):
		return lt + 1, nil, nil, false, true
	}
	pos := lt + 2
	for pos < len(page) && !isHTMLSpace(page[pos]) && page[pos] != '>' && page[pos] != '/' {
		pos++
	}
	tag = page[lt+1 : pos]
	attrs = attrBuf
	nextPos, selfClosing, ok = scanTagAttrs(page, pos, &attrs)
	return nextPos, tag, attrs, selfClosing, ok
}

func appendAttrEdits(out, page []byte, last int, edits []attrEdit, prefix string) ([]byte, int) {
	if len(edits) == 0 {
		return out, last
	}
	if out == nil {
		out = make([]byte, 0, len(page)+len(page)/8)
	}
	for _, ed := range edits {
		out = append(out, page[last:ed.start]...)
		out = append(out, ed.nameLower...)
		out = append(out, '=', '"')
		if ed.newVal != "" {
			out = appendHTMLEscaped(out, ed.newVal)
		} else {
			out = appendHTMLEscaped(out, prefix)
			out = appendHTMLEscaped(out, page[ed.valStart:ed.valEnd])
		}
		out = append(out, '"')
		last = ed.end
	}
	return out, last
}

func scanMarkupDecl(page []byte, lt int) (int, bool) {
	n := len(page)
	if lt+3 < n && page[lt+2] == '-' && page[lt+3] == '-' {
		return scanHTMLComment(page, lt)
	}
	if lt+9 <= n && bytes.Equal(page[lt+2:lt+9], []byte("[CDATA[")) {
		k := bytes.Index(page[lt+9:], []byte("]]>"))
		if k < 0 {
			return 0, false
		}
		return lt + 9 + k + 3, true
	}
	gt := bytes.IndexByte(page[lt+2:], '>')
	if gt < 0 {
		return 0, false
	}
	return lt + 2 + gt + 1, true
}

func scanHTMLComment(page []byte, lt int) (int, bool) {
	n := len(page)
	if lt+4 < n && page[lt+4] == '>' {
		return lt + 5, true
	}
	if lt+5 < n && page[lt+4] == '-' && page[lt+5] == '>' {
		return lt + 6, true
	}
	for pos := lt + 4; pos < n; {
		k := bytes.Index(page[pos:], []byte("--"))
		if k < 0 {
			return 0, false
		}
		end := pos + k + 2
		if end < n && page[end] == '>' {
			return end + 1, true
		}
		if end+1 < n && page[end] == '!' && page[end+1] == '>' {
			return end + 2, true
		}
		pos = pos + k + 1
	}
	return 0, false
}

func skipHTMLSpaces(page []byte, pos int) int {
	for pos < len(page) && isHTMLSpace(page[pos]) {
		pos++
	}
	return pos
}

func scanTagAttrs(page []byte, pos int, attrs *[]scannedAttr) (int, bool, bool) {
	n := len(page)
	for pos < n {
		pos = skipHTMLSpaces(page, pos)
		if pos >= n {
			return 0, false, false
		}
		if page[pos] == '>' {
			return pos + 1, false, true
		}
		if page[pos] == '/' {
			if pos+1 < n && page[pos+1] == '>' {
				return pos + 2, true, true
			}
			pos++
			continue
		}
		attr, nextPos, ok := scanOneAttr(page, pos)
		if !ok {
			return 0, false, false
		}
		*attrs = append(*attrs, attr)
		pos = nextPos
	}
	return 0, false, false
}

func scanOneAttr(page []byte, pos int) (scannedAttr, int, bool) {
	n := len(page)
	nameStart := pos
	for pos < n && !isHTMLSpace(page[pos]) && page[pos] != '=' && page[pos] != '>' && page[pos] != '/' {
		pos++
	}
	nameEnd := pos
	pos = skipHTMLSpaces(page, pos)
	if pos >= n {
		return scannedAttr{}, 0, false
	}
	if page[pos] != '=' {
		return scannedAttr{nameStart: nameStart, nameEnd: nameEnd, end: nameEnd}, pos, true
	}
	pos = skipHTMLSpaces(page, pos+1)
	if pos >= n {
		return scannedAttr{}, 0, false
	}
	valStart, valEnd, attrEnd, quoted, ok := scanAttrValue(page, pos)
	if !ok {
		return scannedAttr{}, 0, false
	}
	return scannedAttr{
		nameStart: nameStart, nameEnd: nameEnd,
		valStart: valStart, valEnd: valEnd,
		end: attrEnd, hasVal: true, quoted: quoted,
	}, attrEnd, true
}

func scanAttrValue(page []byte, pos int) (valStart, valEnd, attrEnd int, quoted byte, ok bool) {
	if q := page[pos]; q == '"' || q == '\'' {
		valStart = pos + 1
		rel := bytes.IndexByte(page[valStart:], q)
		if rel < 0 {
			return 0, 0, 0, 0, false
		}
		valEnd = valStart + rel
		return valStart, valEnd, valEnd + 1, q, true
	}
	valStart = pos
	for pos < len(page) && !isHTMLSpace(page[pos]) && page[pos] != '>' {
		pos++
	}
	return valStart, pos, pos, 0, true
}

func evalTagEdits(page []byte, tag []byte, attrs []scannedAttr, rule Rule, edits []attrEdit) []attrEdit {
	if asciiEqualFold(tag, "meta") {
		return evalMetaRefresh(page, attrs, rule, edits)
	}
	isLink := asciiEqualFold(tag, "a") || asciiEqualFold(tag, "area")
	if isLink && hasSkipLinkAttr(page, attrs) {
		return edits
	}
	isForm := !isLink && asciiEqualFold(tag, "form")
	isActionBtn := !isLink && !isForm && (asciiEqualFold(tag, "button") || asciiEqualFold(tag, "input"))
	for _, a := range attrs {
		if ed, ok := evalOneURLAttr(page, a, isLink, isForm, isActionBtn, rule); ok {
			edits = append(edits, ed)
		}
	}
	return edits
}

func evalMetaRefresh(page []byte, attrs []scannedAttr, rule Rule, edits []attrEdit) []attrEdit {
	refresh := false
	contentIdx := -1
	for i, a := range attrs {
		name := page[a.nameStart:a.nameEnd]
		if asciiEqualFold(name, "http-equiv") {
			refresh = strings.EqualFold(strings.TrimSpace(attrValString(page, a)), "refresh")
		} else if asciiEqualFold(name, "content") {
			contentIdx = i
		}
	}
	if !refresh || contentIdx < 0 {
		return edits
	}
	a := attrs[contentIdx]
	val := attrValString(page, a)
	if v := Refresh(val, rule); v != val {
		return append(edits, attrEdit{start: a.nameStart, end: a.end, nameLower: "content", newVal: v})
	}
	return edits
}

func hasSkipLinkAttr(page []byte, attrs []scannedAttr) bool {
	for _, a := range attrs {
		name := page[a.nameStart:a.nameEnd]
		if asciiEqualFold(name, "hreflang") || asciiEqualFold(name, "download") {
			return true
		}
	}
	return false
}

func evalOneURLAttr(page []byte, a scannedAttr, isLink, isForm, isActionBtn bool, rule Rule) (attrEdit, bool) {
	if !a.hasVal || a.valStart == a.valEnd {
		return attrEdit{}, false
	}
	nameLower, match := matchURLAttr(isLink, isForm, isActionBtn, page[a.nameStart:a.nameEnd])
	if !match {
		return attrEdit{}, false
	}
	raw := page[a.valStart:a.valEnd]
	if len(rule.Origins) == 0 && rule.Keep == nil && bytes.IndexByte(raw, '&') < 0 {
		return evalSlashFastAttr(a, raw, nameLower, rule)
	}
	val := attrValString(page, a)
	if v := Path(val, rule); v != val {
		return attrEdit{start: a.nameStart, end: a.end, nameLower: nameLower, newVal: v}, true
	}
	return attrEdit{}, false
}

func evalSlashFastAttr(a scannedAttr, raw []byte, nameLower string, rule Rule) (attrEdit, bool) {
	if raw[0] != '/' || (len(raw) >= 2 && raw[1] == '/') || !slashBytesNeedPrefix(raw, rule) {
		return attrEdit{}, false
	}
	vs := a.valStart
	if len(raw) == 1 || raw[1] == '?' || raw[1] == '#' {
		vs++
	}
	return attrEdit{start: a.nameStart, end: a.end, nameLower: nameLower, valStart: vs, valEnd: a.valEnd}, true
}

func slashBytesNeedPrefix(raw []byte, rule Rule) bool {
	seg := raw[1:]
	for i, c := range seg {
		if c == '/' || c == '?' || c == '#' {
			seg = seg[:i]
			break
		}
	}
	if bytes.IndexByte(seg, '%') >= 0 {
		if dec, err := url.PathUnescape(string(seg)); err == nil {
			s, _, _ := strings.Cut(dec, "/")
			return !segmentExcluded(s, rule)
		}
	}
	return !segmentExcluded(seg, rule)
}

func segmentExcluded[S ~string | ~[]byte](seg S, rule Rule) bool {
	if equalStr(seg, "__gofastr") {
		return true
	}
	for _, loc := range rule.Locales {
		if equalStr(seg, loc) {
			return true
		}
	}
	return len(seg)+1 == len(rule.Prefix) && rule.Prefix[0] == '/' && equalStr(seg, rule.Prefix[1:])
}

func equalStr[S ~string | ~[]byte](a S, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func matchURLAttr(isLink, isForm, isActionBtn bool, name []byte) (string, bool) {
	if isLink && asciiEqualFold(name, "href") {
		return "href", true
	}
	if isForm && asciiEqualFold(name, "action") {
		return "action", true
	}
	if isActionBtn && asciiEqualFold(name, "formaction") {
		return "formaction", true
	}
	return matchDataCuiAttr(name)
}

func matchDataCuiAttr(name []byte) (string, bool) {
	if len(name) <= len("data-cui-") || !asciiHasPrefixFold(name, "data-cui-") {
		return "", false
	}
	for _, ua := range URLAttrs {
		if asciiEqualFold(name, ua) {
			return ua, true
		}
	}
	return "", false
}

func attrValString(page []byte, a scannedAttr) string {
	if !a.hasVal {
		return ""
	}
	raw := page[a.valStart:a.valEnd]
	if bytes.IndexByte(raw, '&') < 0 {
		return string(raw)
	}
	return unescapeAttrBytes(raw, a.quoted)
}

// unescapeAttrBytes decodes character references using HTML attribute-value
// rules (leaving ambiguous ampersands like "&notin=2" intact).
func unescapeAttrBytes(raw []byte, quote byte) string {
	var buf bytes.Buffer
	buf.Grow(len(raw) + 8)
	buf.WriteString("<a v=")
	if quote == '"' || quote == '\'' {
		buf.WriteByte(quote)
		buf.Write(raw)
		buf.WriteByte(quote)
		buf.WriteByte('>')
	} else {
		// Unquoted attribute values contain no HTML whitespace or '>'.
		// A trailing space avoids misreading a final '/' as self-closing.
		buf.Write(raw)
		buf.WriteString(" >")
	}
	z := xhtml.NewTokenizer(&buf)
	if z.Next() == xhtml.StartTagToken {
		_, val, _ := z.TagAttr()
		return string(val)
	}
	return string(raw)
}

func appendHTMLEscaped[S ~string | ~[]byte](dst []byte, s S) []byte {
	last := 0
	for i := 0; i < len(s); i++ {
		esc := htmlEscapeByte(s[i])
		if esc == "" {
			continue
		}
		dst = append(dst, s[last:i]...)
		dst = append(dst, esc...)
		last = i + 1
	}
	return append(dst, s[last:]...)
}

func htmlEscapeByte(c byte) string {
	switch c {
	case '&':
		return "&amp;"
	case '<':
		return "&lt;"
	case '>':
		return "&gt;"
	case '"':
		return "&#34;"
	case '\'':
		return "&#39;"
	}
	return ""
}

var rawtextTags = []string{"script", "style", "textarea", "title", "iframe", "xmp", "noembed", "noframes", "plaintext"}

func rawtextTagName(tag []byte) string {
	if len(tag) < 3 || len(tag) > 9 {
		return ""
	}
	for _, rt := range rawtextTags {
		if asciiEqualFold(tag, rt) {
			return rt
		}
	}
	return ""
}

func skipRawtext(page []byte, pos int, tag string) int {
	for pos < len(page) {
		rel := bytes.Index(page[pos:], []byte("</"))
		if rel < 0 {
			return len(page)
		}
		at := pos + rel + 2
		if end, matched := matchRawtextClose(page, at, tag); matched {
			return end
		}
		pos = at
	}
	return len(page)
}

func matchRawtextClose(page []byte, at int, tag string) (int, bool) {
	tlen := len(tag)
	if at+tlen >= len(page) || !asciiEqualFold(page[at:at+tlen], tag) {
		return 0, false
	}
	after := page[at+tlen]
	if after == '>' {
		return at + tlen + 1, true
	}
	if !isHTMLSpace(after) && after != '/' {
		return 0, false
	}
	gt := bytes.IndexByte(page[at+tlen:], '>')
	if gt < 0 {
		return len(page), true
	}
	return at + tlen + gt + 1, true
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func asciiEqualFold(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func asciiHasPrefixFold(b []byte, lower string) bool {
	if len(b) < len(lower) {
		return false
	}
	return asciiEqualFold(b[:len(lower)], lower)
}

// Middleware rewrites the URLs of every response to a request under a prefixed locale.
func Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			prefix := i18n.PathPrefix(r.Context())
			if prefix == "" {
				next.ServeHTTP(w, r)
				return
			}
			set, _, _ := i18n.PathLocale(r.Context())
			rule := Rule{
				Prefix:  prefix,
				Locales: append([]string{set.Default}, set.Prefixed...),
				Origins: []string{"http://" + r.Host, "https://" + r.Host},
			}
			rw := &writer{ResponseWriter: w, rule: rule}
			next.ServeHTTP(rw, r)
			rw.finish()
		})
	}
}

type writer struct {
	http.ResponseWriter
	rule      Rule
	headed    bool
	buffering bool
	pending   bool
	code      int
	buf       bytes.Buffer
	snap      http.Header
}

const sniffLen = 512

func (w *writer) rewriteHeaders() {
	h := w.ResponseWriter.Header()
	for _, k := range []string{"Location", "Content-Location", "X-Gofastr-Location", "X-Gofastr-Push-State", "X-Gofastr-Document"} {
		if v := h.Get(k); v != "" {
			h.Set(k, Path(v, w.rule))
		}
	}
	for i, v := range h.Values("Refresh") {
		h["Refresh"][i] = Refresh(v, w.rule)
	}
}

func (w *writer) WriteHeader(code int) {
	if w.headed {
		return
	}
	if code >= 100 && code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.headed = true
	w.code = code
	w.rewriteHeaders()
	h := w.ResponseWriter.Header()
	if h.Get("Content-Encoding") == "" {
		if mediatype.IsHTML(h.Get("Content-Type")) {
			w.buffering = true
			w.snap = h.Clone()
			w.snap.Del("Content-Length")
			return
		}
		if _, typed := h["Content-Type"]; !typed && bodyAllowed(code) {
			w.pending = true
			w.snap = h.Clone()
			return
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) commit() {
	h := w.ResponseWriter.Header()
	declared := map[string]bool{}
	for _, v := range w.snap.Values("Trailer") {
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				declared[http.CanonicalHeaderKey(k)] = true
			}
		}
	}
	for k, v := range h {
		if declared[k] || strings.HasPrefix(k, http.TrailerPrefix) {
			w.snap[k] = v
		}
	}
	for k := range h {
		delete(h, k)
	}
	for k, v := range w.snap {
		h[k] = v
	}
	w.ResponseWriter.WriteHeader(w.code)
}

func bodyAllowed(code int) bool {
	return code != http.StatusNoContent && code != http.StatusNotModified
}

func (w *writer) settle() error {
	w.pending = false
	held := w.buf.Bytes()
	if len(held) == 0 {
		w.commit()
		return nil
	}
	ct := http.DetectContentType(held)
	w.snap.Set("Content-Type", ct)
	if mediatype.IsHTML(ct) {
		w.buffering = true
		w.snap.Del("Content-Length")
		return nil
	}
	w.commit()
	_, err := w.ResponseWriter.Write(held)
	w.buf = bytes.Buffer{}
	return err
}

func (w *writer) Write(b []byte) (int, error) {
	if !w.headed {
		w.WriteHeader(http.StatusOK)
	}
	if w.pending {
		w.buf.Write(b)
		if w.buf.Len() < sniffLen {
			return len(b), nil
		}
		if err := w.settle(); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	if w.buffering {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *writer) Flush() { _ = w.FlushError() }

func (w *writer) FlushError() error {
	if !w.headed {
		w.WriteHeader(http.StatusOK)
	}
	if w.pending {
		if err := w.settle(); err != nil {
			return err
		}
	}
	if w.buffering {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *writer) finish() {
	if !w.headed {
		w.rewriteHeaders()
		return
	}
	if w.pending {
		if w.settle() != nil || !w.buffering {
			return
		}
	}
	if !w.buffering {
		return
	}
	w.commit()
	_, _ = w.ResponseWriter.Write(HTML(w.buf.Bytes(), w.rule))
}
