package markdown

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const maxInlineDepth = 64

const maxURLParenDepth = 32

func renderInline(input string) string {
	return renderInlineDepth(input, 0)
}

func renderInlineDepth(input string, depth int) string {
	var links *linkIndex
	if strings.IndexByte(input, '[') >= 0 {
		links = buildLinkIndex(input)
	}
	return renderInlineAt(input, depth, links, 0)
}

func renderInlineAt(input string, depth int, links *linkIndex, base int) string {
	if depth >= maxInlineDepth {
		return render.Escape(input)
	}
	w := inlineWriter{in: input, depth: depth, links: links, base: base}
	if strings.IndexByte(input, '`') >= 0 {
		w.runs = buildBacktickRuns(input)
	}
	for i := 0; i < len(input); {
		i = w.next(i)
	}
	return w.sb.String()
}

type inlineWriter struct {
	sb       strings.Builder
	in       string
	depth    int
	links    *linkIndex
	base     int
	runs     *backtickRuns
	noCloser map[int]bool
}

func (w *inlineWriter) next(i int) int {
	switch ch := w.in[i]; ch {
	case '\\':
		return w.escape(i)
	case ' ':
		return w.spaces(i)
	case '`':
		return w.codeSpan(i)
	case '!':
		return w.image(i)
	case '[':
		return w.link(i)
	case '*', '_':
		return w.emphasis(i, ch)
	case '<', '>', '&', '"', '\'':
		w.sb.WriteString(render.Escape(w.in[i : i+1]))
	default:
		w.sb.WriteByte(ch)
	}
	return i + 1
}

func (w *inlineWriter) escape(i int) int {
	switch {
	case i+1 < len(w.in) && w.in[i+1] == '\n':
		w.sb.WriteString("<br>\n")
	case i+1 < len(w.in) && isPunct(w.in[i+1]):
		w.sb.WriteString(render.Escape(w.in[i+1 : i+2]))
	default:
		w.sb.WriteByte('\\')
		return i + 1
	}
	return i + 2
}

func (w *inlineWriter) spaces(i int) int {
	j := i
	for j < len(w.in) && w.in[j] == ' ' {
		j++
	}
	switch {
	case j == len(w.in):
		return j
	case w.in[j] != '\n':
		w.sb.WriteString(w.in[i:j])
		return j
	case j-i >= 2:
		w.sb.WriteString("<br>")
	}
	w.sb.WriteByte('\n')
	return j + 1
}

func (w *inlineWriter) codeSpan(i int) int {
	end, open := w.runs.findCodeEnd(i)
	if end < 0 {
		w.sb.WriteString(w.in[i : i+open])
		return i + open
	}
	w.sb.WriteString("<code>")
	w.sb.WriteString(render.Escape(w.in[i+open : end]))
	w.sb.WriteString("</code>")
	return end + open
}

func (w *inlineWriter) image(i int) int {
	l, ok := w.links.parseLink(w.in, w.base, i+1)
	if !ok {
		w.sb.WriteByte('!')
		return i + 1
	}
	w.sb.WriteString("<img src=\"")
	w.sb.WriteString(render.Escape(safeImageURL(l.url)))
	w.sb.WriteString("\" alt=\"")
	w.sb.WriteString(render.Escape(l.text))
	w.sb.WriteByte('"')
	w.title(l.title)
	w.sb.WriteByte('>')
	return l.end
}

func (w *inlineWriter) link(i int) int {
	l, ok := w.links.parseLink(w.in, w.base, i)
	if !ok {
		w.sb.WriteByte('[')
		return i + 1
	}
	w.sb.WriteString("<a href=\"")
	w.sb.WriteString(render.Escape(safeLinkURL(l.url)))
	w.sb.WriteByte('"')
	w.title(l.title)
	w.sb.WriteByte('>')
	w.sb.WriteString(renderInlineAt(l.text, w.depth+1, w.links, w.base+i+1))
	w.sb.WriteString("</a>")
	return l.end
}

func (w *inlineWriter) title(title string) {
	if title == "" {
		return
	}
	w.sb.WriteString(" title=\"")
	w.sb.WriteString(render.Escape(title))
	w.sb.WriteByte('"')
}

var emphasisTags = [...][2]string{1: {"<em>", "</em>"}, 2: {"<strong>", "</strong>"}, 3: {"<strong><em>", "</em></strong>"}}

func (w *inlineWriter) emphasis(i int, ch byte) int {
	if ch == '_' && wordByteBefore(w.in, i) {
		j := i + runLen(w.in, i, ch)
		w.sb.WriteString(w.in[i:j])
		return j
	}
	delim, run := scanRun(w.in, i, ch)
	if i+run >= len(w.in) || isBlank(w.in[i+run]) {
		w.sb.WriteString(w.in[i : i+run])
		return i + run
	}
	closeIdx := w.closer(i+run, delim, run)
	if closeIdx < 0 {
		w.sb.WriteByte(ch)
		return i + 1
	}
	w.sb.WriteString(emphasisTags[run][0])
	w.sb.WriteString(renderInlineAt(w.in[i+run:closeIdx], w.depth+1, w.links, w.base+i+run))
	w.sb.WriteString(emphasisTags[run][1])
	return closeIdx + run
}

func (w *inlineWriter) closer(start int, delim byte, run int) int {
	key := int(delim)<<2 | run
	if w.noCloser[key] {
		return -1
	}
	closeIdx := findClosingDelim(w.runs, w.links, w.in, w.base, start, delim, run)
	if closeIdx < 0 {
		if w.noCloser == nil {
			w.noCloser = make(map[int]bool, 4)
		}
		w.noCloser[key] = true
	}
	return closeIdx
}

func scanRun(s string, i int, delim byte) (byte, int) {
	n := 0
	for n < 3 && i+n < len(s) && s[i+n] == delim {
		n++
	}
	return delim, n
}

func runLen(s string, i int, ch byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == ch {
		n++
	}
	return n
}

func findClosingDelim(runs *backtickRuns, links *linkIndex, s string, base, start int, delim byte, run int) int {
	i, inner := start, 0
	for i < len(s) {
		if next := skipLinkOrCode(runs, links, s, base, i); next > i {
			i = next
			continue
		}
		if s[i] != delim {
			i++
			continue
		}
		n := runLen(s, i, delim)
		closes := !isBlank(s[i-1]) && (delim != '_' || !wordByteAt(s, i+n))
		switch {
		case closes && (n == run || n == 3 && inner == n-run):
			return i + n - run
		case closes && n == inner:
			inner = 0
		case i+n < len(s) && !isBlank(s[i+n]) && (delim != '_' || !wordByteBefore(s, i)):
			inner = n
		}
		i += n
	}
	return -1
}

func skipLinkOrCode(runs *backtickRuns, links *linkIndex, s string, base, i int) int {
	switch s[i] {
	case '[':
		if l, ok := links.parseLink(s, base, i); ok {
			return l.end
		}
		return i + 1
	case '`':
		end, open := runs.findCodeEnd(i)
		return max(i, end) + open
	case '\\':
		return min(i+2, len(s))
	}
	return i
}

type backtickRuns struct {
	start []int
	lens  []int
	byLen map[int][]int
}

func buildBacktickRuns(s string) *backtickRuns {
	b := &backtickRuns{byLen: make(map[int][]int)}
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i + 1
		for j < len(s) && s[j] == '`' {
			j++
		}
		l := j - i
		b.start = append(b.start, i)
		b.lens = append(b.lens, l)
		b.byLen[l] = append(b.byLen[l], i)
		i = j
	}
	return b
}

func (b *backtickRuns) findCodeEnd(i int) (end, open int) {
	r := sort.Search(len(b.start), func(k int) bool { return b.start[k] > i }) - 1
	open = b.start[r] + b.lens[r] - i
	starts := b.byLen[open]
	k := sort.Search(len(starts), func(k int) bool { return starts[k] >= i+open })
	if k == len(starts) {
		return -1, open
	}
	return starts[k], open
}

type linkIndex struct {
	opens   []int
	match   []int
	parens  []int
	lparens []int
}

func buildLinkIndex(s string) *linkIndex {
	l := &linkIndex{}
	var stack []int
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			stack = append(stack, len(l.opens))
			l.opens = append(l.opens, i)
			l.match = append(l.match, -1)
		case ']':
			if n := len(stack); n > 0 {
				l.match[stack[n-1]] = i
				stack = stack[:n-1]
			}
		case '(':
			l.lparens = append(l.lparens, i)
		case ')':
			l.parens = append(l.parens, i)
		}
	}
	return l
}

type inlineLink struct {
	text, url, title string
	end              int
}

func (l *linkIndex) parseLink(s string, base, i int) (link inlineLink, ok bool) {
	if l == nil || i >= len(s) || s[i] != '[' {
		return link, false
	}
	limit := base + len(s)
	o := sort.SearchInts(l.opens, base+i)
	if o == len(l.opens) || l.opens[o] != base+i {
		return link, false
	}
	if m := l.match[o]; m < 0 || m >= limit {
		return link, false
	}
	j := l.match[o] - base
	if j+1 >= len(s) || s[j+1] != '(' {
		return link, false
	}
	urlStart := j + 2
	p := sort.SearchInts(l.parens, base+urlStart)
	if p == len(l.parens) || l.parens[p] >= limit {
		return link, false
	}
	lo := sort.SearchInts(l.lparens, base+urlStart)
	for q := p; q < len(l.parens) && l.parens[q] < limit && q-p <= maxURLParenDepth; q++ {
		if sort.SearchInts(l.lparens, l.parens[q])-lo == q-p {
			p = q
			break
		}
	}
	k := l.parens[p] - base
	url, title := splitTitle(strings.TrimSpace(s[urlStart:k]))
	return inlineLink{text: s[i+1 : j], url: url, title: title, end: k + 1}, true
}

func splitTitle(dest string) (url, title string) {
	open := titleStart(dest)
	if open < 0 {
		return dest, ""
	}
	opener, closer := dest[open], dest[open]
	if opener == '(' {
		closer = ')'
	}
	last := len(dest) - 1
	for i := open + 1; i <= last; i++ {
		switch dest[i] {
		case '\\':
			i++
		case closer:
			if i < last {
				return dest, ""
			}
			return strings.TrimSpace(dest[:open]), unescapeTitle(dest[open+1 : last])
		case opener:
			return dest, ""
		}
	}
	return dest, ""
}

func titleStart(dest string) int {
	spaced := false
	for i := 1; i < len(dest); i++ {
		if !isBlank(dest[i-1]) || isBlank(dest[i]) {
			continue
		}
		if dest[i] == '"' || dest[i] == '\'' || dest[i] == '(' && !spaced {
			return i
		}
		spaced = true
	}
	return -1
}

func unescapeTitle(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (isPunct(s[i+1]) || s[i+1] == '"' || s[i+1] == '\'') {
			i++
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

func wordByteBefore(s string, i int) bool {
	if i == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func wordByteAt(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isBlank(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n'
}

func isPunct(b byte) bool {
	return strings.ContainsRune("\\`*_{}[]()#+-.!|~>", rune(b))
}

func slugify(text string) string {
	var sb strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			sb.WriteRune(r)
			prevDash = false
		case r == ' ' || r == '-' || r == '_':
			if !prevDash {
				sb.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(sb.String(), "-")
}

func safeLinkURL(url string) string {
	url = stripURLControlBytes(url)
	if urlsafe.Clean(url, urlsafe.Anchor) == "" {
		return "#"
	}
	return url
}

func safeImageURL(url string) string {
	url = stripURLControlBytes(url)
	if urlsafe.Clean(url, urlsafe.ImageSource) == "" {
		return "#"
	}
	return url
}

func stripURLControlBytes(url string) string {
	if !strings.ContainsAny(url, "\t\n\r\x00") {
		return url
	}
	var sb strings.Builder
	sb.Grow(len(url))
	for i := 0; i < len(url); i++ {
		switch url[i] {
		case '\t', '\n', '\r', '\x00':
		default:
			sb.WriteByte(url[i])
		}
	}
	return sb.String()
}
