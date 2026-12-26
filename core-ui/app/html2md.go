// check-csp:ignore-file

package app

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	tagEnd = `(?:\s(?:[^<>"']|"[^"]*"|'[^']*')*)?/?>`
	// tagRest ends a tag whose quoted > are escaped, and keeps <p from matching <path>.
	tagRest = `(?:[\s/][^>]*)?>`
)

// blockTags break the line on either side, as a browser does.
var blockTags = []string{
	"address", "article", "aside", "blockquote", "details", "dialog", "div", "fieldset", "figcaption", "figure",
	"footer", "form", "header", "hgroup", "legend", "main", "nav", "search", "section",
}

// Lazily compiled regexes: compiled once on first htmlToMarkdown call so
// servers that never render /llm.md do not hold ~515 KiB of DFA state at idle.
var (
	html2mdOnce sync.Once

	reScript        *regexp.Regexp
	reStyle         *regexp.Regexp
	reCode          *regexp.Regexp
	reStrong        *regexp.Regexp
	reB             *regexp.Regexp
	reEm            *regexp.Regexp
	reI             *regexp.Regexp
	reLink          *regexp.Regexp
	reImg           *regexp.Regexp
	reHR            *regexp.Regexp
	reListTag       *regexp.Regexp
	reItemLead      *regexp.Regexp
	rePOpen         *regexp.Regexp
	rePClose        *regexp.Regexp
	reBlockTag      *regexp.Regexp
	reBR            *regexp.Regexp
	reAnyTag        *regexp.Regexp
	reQuotedTag     *regexp.Regexp
	reStripTag      *regexp.Regexp
	reTable         *regexp.Regexp
	reCaption       *regexp.Regexp
	reRow           *regexp.Regexp
	reCell          *regexp.Regexp
	reLineBreak     *regexp.Regexp
	reDtDd          *regexp.Regexp
	reDlBreak       *regexp.Regexp
	reCellSlot      *regexp.Regexp
	rePreBlock      *regexp.Regexp
	rePreBare       *regexp.Regexp
	reCodeBlockLine *regexp.Regexp
	reFenceSlot     *regexp.Regexp
	reTagStart      *regexp.Regexp
	reEntityAmp     *regexp.Regexp
	headingRes      [7]*regexp.Regexp // index 1-6 used
	reHeadingMark   *regexp.Regexp

	textWS            = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ")
	mdTextEscaper     = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`)
	mdLinkTextEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`)
	mdCellEscaper     = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`, `|`, `\|`)
	angleParker       = strings.NewReplacer("<", parkedLT, ">", parkedGT)
)

const (
	slotOpen  = "\x00"
	slotClose = "\x01"
	parkedLT  = "\x02"
	parkedGT  = "\x03"
)

func ensureHTML2MD() {
	html2mdOnce.Do(initHTML2MD)
}

func initHTML2MD() {
	blocks := strings.Join(blockTags, "|")
	reScript = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reStyle = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reCode = regexp.MustCompile(`(?is)<code` + tagRest + `(.*?)</code>`)
	reStrong = regexp.MustCompile(`(?is)<strong` + tagRest + `(.*?)</strong>`)
	reB = regexp.MustCompile(`(?is)<b` + tagRest + `(.*?)</b>`)
	reEm = regexp.MustCompile(`(?is)<em` + tagRest + `(.*?)</em>`)
	reI = regexp.MustCompile(`(?is)<i` + tagRest + `(.*?)</i>`)
	reLink = regexp.MustCompile(`(?is)(<a` + tagEnd + `)(.*?)</a>`)
	reImg = regexp.MustCompile(`(?is)<img` + tagEnd)
	reHR = regexp.MustCompile(`(?is)<hr` + tagRest)
	reListTag = regexp.MustCompile(`(?is)<(/?)(?:(ol)|(ul|menu)|li)` + tagRest)
	reItemLead = regexp.MustCompile(`(?is)^(?:\s|<(?:p|` + blocks + `)` + tagRest + `)+`)
	rePOpen = regexp.MustCompile(`(?is)<p` + tagRest + `[ \t]*`)
	rePClose = regexp.MustCompile(`(?is)</p>`)
	reBlockTag = regexp.MustCompile(`(?is)</?(?:` + blocks + `)` + tagRest + `[ \t]*`)
	reBR = regexp.MustCompile(`(?is)<br` + tagRest)
	reAnyTag = regexp.MustCompile(`</?[a-zA-Z!?][^>]*>`)
	// reQuotedTag is reAnyTag that reads past a > inside a quoted attribute.
	reQuotedTag = regexp.MustCompile(`</?[a-zA-Z!?][^\s<>"'/]*` + tagEnd + `|</?[a-zA-Z!?][^>]*>`)
	reStripTag = regexp.MustCompile(`<[^>]+>`)
	reTable = regexp.MustCompile(`(?is)<table` + tagRest + `(.*?)</table>`)
	reCaption = regexp.MustCompile(`(?is)<caption` + tagRest + `(.*?)</caption>`)
	reRow = regexp.MustCompile(`(?is)<tr` + tagRest + `(.*?)</tr>`)
	reCell = regexp.MustCompile(`(?is)<t[hd]` + tagRest + `(.*?)</t[hd]>`)
	reLineBreak = regexp.MustCompile(`(?is)(?:\s*</?(?:br|p|ol|ul|menu|li|dl|dt|dd|` + blocks + `)` + tagRest + `)+`)
	reDtDd = regexp.MustCompile(`(?is)</dt>\s*<dd(?:\s[^>]*)?>`)
	reDlBreak = regexp.MustCompile(`(?is)<d[td](?:\s[^>]*)?>|</d[td]>`)
	reCellSlot = regexp.MustCompile(slotOpen + "a([0-9]+)" + slotClose)
	rePreBlock = regexp.MustCompile(`(?is)<pre[^>]*>\s*<code[^>]*>(.*?)</code>\s*</pre>`)
	rePreBare = regexp.MustCompile(`(?is)<pre(?:\s[^>]*)?>(.*?)</pre>`)
	reCodeBlockLine = regexp.MustCompile(`(?i)<span\s[^>]*class="[^"]*\bfui-code-block__line\b`)
	reFenceSlot = regexp.MustCompile(slotOpen + "f([0-9]+)" + slotClose)
	reTagStart = regexp.MustCompile(`<([a-zA-Z!/?` + slotOpen + `])`)
	reEntityAmp = regexp.MustCompile(`&(#[0-9]+;|#[xX][0-9a-fA-F]+;|[a-zA-Z][a-zA-Z0-9]*;)`)
	reHeadingMark = regexp.MustCompile(`\n(?:#{1,6} )?`)
	for i := 1; i <= 6; i++ {
		tag := string(rune('0' + i))
		headingRes[i] = regexp.MustCompile(`(?is)<h` + tag + tagRest + `(.*?)</h` + tag + `>`)
	}
	for _, name := range blockTags {
		blockBoundaries[name] = true
	}
}

func htmlToMarkdown(h string) string {
	ensureHTML2MD()
	s := scrubControls(h)

	s = reScript.ReplaceAllString(s, "")
	s = reStyle.ReplaceAllString(s, "")
	s = escapeQuotedTagGT(s)
	s = dropHiddenChrome(s)
	s = dropChartTitles(s)
	s = separateAdjacentRuns(s)

	s, fences := extractFencedBlocks(s)
	var inlineCode []string
	s = reCode.ReplaceAllStringFunc(s, func(match string) string {
		inlineCode = append(inlineCode, textWS.Replace(decodeEntities(stripTags(submatch(match, reCode, 1)))))
		return "<code></code>"
	})

	s = decodeTextNodes(s)

	inlineIndex := 0
	s = reCode.ReplaceAllStringFunc(s, func(string) string {
		content := inlineCode[inlineIndex]
		inlineIndex++
		return mdCodeSpan(angleParker.Replace(content))
	})

	for i := 6; i >= 1; i-- {
		prefix := strings.Repeat("#", i)
		res := headingRes[i]
		s = res.ReplaceAllStringFunc(s, func(m string) string {
			return "\n" + prefix + " " + mdInlineText(oneLine(submatch(m, res, 1))) + "\n"
		})
	}

	s = reStrong.ReplaceAllStringFunc(s, func(m string) string {
		return "**" + mdInlineText(submatch(m, reStrong, 1)) + "**"
	})
	s = reB.ReplaceAllStringFunc(s, func(m string) string {
		return "**" + mdInlineText(submatch(m, reB, 1)) + "**"
	})

	s = reEm.ReplaceAllStringFunc(s, func(m string) string {
		return "*" + mdInlineText(submatch(m, reEm, 1)) + "*"
	})
	s = reI.ReplaceAllStringFunc(s, func(m string) string {
		return "*" + mdInlineText(submatch(m, reI, 1)) + "*"
	})

	s = convertTables(s, fences)

	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := reLink.FindStringSubmatch(m)
		href, ok := tagAttribute(tagAttributes(sub[1]), "href")
		if !ok {
			return m
		}
		link := func(text string) string { return "[" + mdLinkText(text) + "](" + mdLinkDest(href) + ")" }
		if text := oneLine(reHeadingMark.ReplaceAllString(sub[2], "<br>")); text != sub[2] {
			return "\n" + link(text) + "\n"
		}
		return link(sub[2])
	})

	// Images: alt text and src treated exactly like link text/dest.
	s = reImg.ReplaceAllStringFunc(s, func(m string) string {
		alt, src, ok := imageAttributes(m)
		if !ok {
			return m
		}
		return "![" + mdImageAlt(alt) + "](" + mdLinkDest(src) + ")"
	})

	s = reHR.ReplaceAllString(s, "\n---\n")

	s = convertLists(s)

	s = reDtDd.ReplaceAllString(s, ": ")
	s = reDlBreak.ReplaceAllString(s, "\n")

	s = rePOpen.ReplaceAllString(s, "\n\n")
	s = rePClose.ReplaceAllString(s, "\n")

	s = reBlockTag.ReplaceAllString(s, "\n")

	s = reBR.ReplaceAllString(s, "\n")

	s = reAnyTag.ReplaceAllString(s, "")

	s = collapseWhitespace(s)
	s = restoreFences(s, fences)
	s = strings.NewReplacer(parkedLT, "<", parkedGT, ">").Replace(s)
	return strings.TrimSpace(s)
}

// dropHiddenChrome parses s the way a browser does, so an end tag HTML
// implies (option, p, li, tr, ...) closes a hidden element, and renders
// it back only when something was dropped.
func dropHiddenChrome(s string) string {
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "hidden") && !strings.Contains(lower, "data-hui-copy") {
		return s
	}
	ctx := &nethtml.Node{Type: nethtml.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := nethtml.ParseFragment(strings.NewReader(s), ctx)
	if err != nil {
		return s
	}
	root := &nethtml.Node{Type: nethtml.DocumentNode}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	if !pruneHiddenChrome(root) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for n := root.FirstChild; n != nil; n = n.NextSibling {
		if err := nethtml.Render(&b, n); err != nil {
			return s
		}
	}
	return b.String()
}

func pruneHiddenChrome(n *nethtml.Node) bool {
	dropped := false
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.ElementNode && isHiddenChrome(c.Attr) {
			n.RemoveChild(c)
			dropped = true
		} else if pruneHiddenChrome(c) {
			dropped = true
		}
		c = next
	}
	return dropped
}

func dropChartTitles(s string) string {
	if !strings.Contains(s, "<svg") || !strings.Contains(s, "<title") || !strings.Contains(s, "<text") {
		return s
	}
	d := chartTitleDropper{}
	d.b.Grow(len(s))
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			d.flush()
			return d.b.String()
		}
		name := tokenTagName(z, tt)
		if d.depth == 0 && !(tt == nethtml.StartTagToken && name == "svg") {
			d.b.Write(z.Raw())
			continue
		}
		d.svg = append(d.svg, svgToken{tt, name, string(z.Raw())})
		d.trackSVG(tt, name)
	}
}

type svgToken struct {
	tt   nethtml.TokenType
	name string
	raw  string
}

type chartTitleDropper struct {
	b     strings.Builder
	svg   []svgToken
	depth int
}

func tokenTagName(z *nethtml.Tokenizer, tt nethtml.TokenType) string {
	if tt == nethtml.StartTagToken || tt == nethtml.EndTagToken || tt == nethtml.SelfClosingTagToken {
		n, _ := z.TagName()
		return string(n)
	}
	return ""
}

func (d *chartTitleDropper) trackSVG(tt nethtml.TokenType, name string) {
	if name != "svg" {
		return
	}
	switch tt {
	case nethtml.StartTagToken:
		d.depth++
	case nethtml.EndTagToken:
		if d.depth--; d.depth == 0 {
			d.flush()
		}
	}
}

func (d *chartTitleDropper) flush() {
	hasText := svgDrawsText(d.svg)
	inTitle := 0
	for _, t := range d.svg {
		if hasText && t.name == "title" {
			if next, isTag := titleDepth(t.tt, inTitle); isTag {
				inTitle = next
				continue
			}
		}
		if inTitle == 0 {
			d.b.WriteString(t.raw)
		}
	}
	d.svg = d.svg[:0]
}

func svgDrawsText(svg []svgToken) bool {
	for _, t := range svg {
		if t.tt == nethtml.StartTagToken && t.name == "text" {
			return true
		}
	}
	return false
}

func titleDepth(tt nethtml.TokenType, inTitle int) (int, bool) {
	switch tt {
	case nethtml.StartTagToken:
		return inTitle + 1, true
	case nethtml.EndTagToken:
		return max(0, inTitle-1), true
	}
	return inTitle, false
}

var runEnds = map[string]bool{
	"option": true, "kbd": true, "text": true, "tspan": true, "title": true,
	"button": true, "summary": true, "label": true, "cite": true,
}

func separateAdjacentRuns(s string) string {
	if !hasAdjacentRunCandidate(s) {
		return s
	}
	r := runSeparator{last: ' '}
	r.b.Grow(len(s) + 32)
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		afterLink := r.linkEnd
		r.linkEnd = false
		switch tt {
		case nethtml.ErrorToken:
			r.release(false)
			return r.b.String()
		case nethtml.TextToken:
			r.text(z.Raw())
			continue
		case nethtml.StartTagToken, nethtml.EndTagToken, nethtml.SelfClosingTagToken:
			if r.tag(z, tt, afterLink) {
				continue
			}
		}
		r.write(z.Raw())
	}
}

func hasAdjacentRunCandidate(s string) bool {
	s = strings.ToLower(s)
	if strings.Contains(s, "</a><a") {
		return true
	}
	for name := range runEnds {
		if strings.Contains(s, "</"+name) {
			return true
		}
	}
	return false
}

type runSeparator struct {
	b, held strings.Builder
	pending bool
	last    rune
	linkEnd bool
	pre     int
}

func (r *runSeparator) release(space bool) {
	if space {
		r.b.WriteByte(' ')
	}
	r.b.WriteString(r.held.String())
	r.held.Reset()
	r.pending = false
}

func (r *runSeparator) text(raw []byte) {
	if len(raw) == 0 {
		return
	}
	text := raw
	if bytes.IndexByte(raw, '&') >= 0 {
		text = []byte(html.UnescapeString(string(raw)))
	}
	if r.pending {
		first, _ := utf8.DecodeRune(text)
		r.release(isWordRune(r.last) && isWordRune(first))
	}
	r.last, _ = utf8.DecodeLastRune(text)
	r.b.Write(raw)
}

func (r *runSeparator) tag(z *nethtml.Tokenizer, tt nethtml.TokenType, afterLink bool) bool {
	n, _ := z.TagName()
	name := string(n)
	if r.inPre(name, tt) {
		return false
	}
	if name == "a" {
		if afterLink && tt == nethtml.StartTagToken && !r.pending {
			r.b.WriteByte(' ')
		}
		r.linkEnd = tt == nethtml.EndTagToken
	}
	if r.pending && blockBoundaries[name] {
		r.release(false)
	}
	if name == "cite" && tt == nethtml.StartTagToken {
		r.pending = true
	}
	if tt != nethtml.EndTagToken || !runEnds[name] {
		return false
	}
	if r.pending {
		r.release(false)
	}
	r.b.Write(z.Raw())
	r.pending = true
	return true
}

// inPre tracks pre nesting: a code sample's runs are kept as written.
func (r *runSeparator) inPre(name string, tt nethtml.TokenType) bool {
	if name == "pre" {
		switch tt {
		case nethtml.StartTagToken:
			r.pre++
		case nethtml.EndTagToken:
			r.pre = max(0, r.pre-1)
		}
	}
	if r.pre == 0 {
		return false
	}
	if r.pending {
		r.release(false)
	}
	return true
}

// write writes a token, holding it while a space decision is pending.
func (r *runSeparator) write(raw []byte) {
	if r.pending {
		r.held.Write(raw)
	} else {
		r.b.Write(raw)
	}
}

// blockBoundaries are the elements the converter turns into a line or
// paragraph break, which already separate the text on either side.
var blockBoundaries = map[string]bool{
	"p": true, "br": true, "menu": true, "hr": true, "li": true, "ul": true, "ol": true,
	"dl": true, "dt": true, "dd": true, "table": true, "tr": true, "td": true, "th": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "pre": true,
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isHiddenChrome(attrs []nethtml.Attribute) bool {
	for _, a := range attrs {
		val := strings.TrimSpace(a.Val)
		switch a.Key {
		case "hidden":
			if !strings.EqualFold(val, "until-found") {
				return true
			}
		case "aria-hidden":
			if strings.EqualFold(val, "true") {
				return true
			}
		case "data-hui-copy":
			return true
		}
	}
	return false
}

func tagAttributes(tag string) []nethtml.Attribute {
	z := nethtml.NewTokenizer(strings.NewReader(tag))
	z.Next()
	return z.Token().Attr
}

func tagAttribute(attrs []nethtml.Attribute, key string) (string, bool) {
	for _, attr := range attrs {
		if attr.Key == key {
			return scrubControls(attr.Val), true
		}
	}
	return "", false
}

func imageAttributes(tag string) (alt, src string, ok bool) {
	attrs := tagAttributes(tag)
	alt, hasAlt := tagAttribute(attrs, "alt")
	src, hasSrc := tagAttribute(attrs, "src")
	return alt, src, hasAlt && hasSrc
}

func convertTables(h string, fences []fencedBlock) string {
	return reTable.ReplaceAllStringFunc(h, func(table string) string {
		var b strings.Builder
		b.WriteString("\n")
		if caption := reCaption.FindStringSubmatch(table); caption != nil {
			b.WriteString(caption[1] + "\n\n")
		}
		first := true
		for _, row := range reRow.FindAllString(table, -1) {
			cells := reCell.FindAllStringSubmatch(row, -1)
			if len(cells) == 0 {
				continue
			}
			writeTableRow(&b, cells, fences)
			if first {
				b.WriteString(strings.Repeat("| --- ", len(cells)) + "|\n")
				first = false
			}
		}
		b.WriteString("\n")
		return b.String()
	})
}

func writeTableRow(b *strings.Builder, cells [][]string, fences []fencedBlock) {
	b.WriteString("| ")
	for _, cell := range cells {
		b.WriteString(mdTableCellHTML(cell[1], fences) + " | ")
	}
	b.WriteString("\n")
}

func mdTableCellHTML(cellHTML string, fences []fencedBlock) string {
	var parked []string
	park := func(md string) string {
		parked = append(parked, md)
		return fmt.Sprintf(slotOpen+"a%d"+slotClose, len(parked)-1)
	}
	cellHTML = reFenceSlot.ReplaceAllStringFunc(cellHTML, func(m string) string {
		idx, err := strconv.Atoi(reFenceSlot.FindStringSubmatch(m)[1])
		if err != nil || idx >= len(fences) {
			return ""
		}
		code := strings.ReplaceAll(textWS.Replace(strings.TrimRight(fences[idx].code, "\r\n")), "|", `\|`)
		return park(angleParker.Replace(mdCodeSpan(code)))
	})
	text := func(v string) string {
		return strings.ReplaceAll(mdLinkText(stripTags(oneLine(v))), "|", `\|`)
	}
	dest := func(v string) string { return strings.ReplaceAll(mdLinkDest(v), "|", "%7C") }
	image := func(alt, src string) string {
		return "![" + strings.ReplaceAll(mdImageAlt(alt), "|", `\|`) + "](" + dest(src) + ")"
	}
	c := reImg.ReplaceAllStringFunc(cellHTML, func(m string) string {
		alt, src, ok := imageAttributes(m)
		if !ok {
			return m
		}
		return park(image(alt, src))
	})
	c = reLink.ReplaceAllStringFunc(c, func(m string) string {
		sub := reLink.FindStringSubmatch(m)
		href, ok := tagAttribute(tagAttributes(sub[1]), "href")
		if !ok {
			return m
		}
		return park("[" + strings.TrimSpace(text(sub[2])) + "](" + dest(href) + ")")
	})
	c = oneLine(c)
	c = mdTableCell(strings.TrimSpace(stripTags(c)))
	return restoreCellSlots(c, parked, len(parked))
}

func restoreCellSlots(s string, parked []string, limit int) string {
	return reCellSlot.ReplaceAllStringFunc(s, func(m string) string {
		idx, err := strconv.Atoi(reCellSlot.FindStringSubmatch(m)[1])
		if err != nil || idx >= limit {
			return ""
		}
		return restoreCellSlots(parked[idx], parked, idx)
	})
}

const maxListIndent = 32

type listWriter struct {
	b      strings.Builder
	open   []openList
	closed bool
}

type openList struct {
	marker  string
	hasItem bool
}

// convertLists gives each item the marker of the list it is in, indented under the item that list is in.
func convertLists(s string) string {
	var w listWriter
	for {
		m := reListTag.FindStringSubmatchIndex(s)
		if m == nil {
			w.between(s)
			return w.b.String()
		}
		w.between(s[:m[0]])
		end, ordered, bulleted := m[2] < m[3], m[4] >= 0, m[6] >= 0
		s = s[m[1]:]
		switch {
		case ordered || bulleted:
			w.list(end, ordered)
		case !end:
			w.item()
			s = s[len(reItemLead.FindString(s)):]
		}
	}
}

func (w *listWriter) between(s string) {
	if w.closed && strings.TrimSpace(s) != "" {
		w.b.WriteByte('\n')
		w.closed = false
	}
	w.b.WriteString(s)
}

func (w *listWriter) list(end, ordered bool) {
	switch {
	case !end && ordered:
		w.open = append(w.open, openList{marker: "1. "})
	case !end:
		w.open = append(w.open, openList{marker: "- "})
	case len(w.open) > 0:
		w.open = w.open[:len(w.open)-1]
	}
	w.closed = end
}

func (w *listWriter) item() {
	w.b.WriteByte('\n')
	w.closed = false
	if len(w.open) == 0 {
		w.b.WriteString("- ")
		return
	}
	last := len(w.open) - 1
	for _, outer := range w.open[:min(last, maxListIndent)] {
		if outer.hasItem {
			w.b.WriteString(strings.Repeat(" ", len(outer.marker)))
		}
	}
	w.b.WriteString(w.open[last].marker)
	w.open[last].hasItem = true
}

// oneLine turns the tags that break a line into spaces, for a heading, link or table cell, which markdown ends with its line.
func oneLine(s string) string {
	if t := reLineBreak.ReplaceAllString(s, " "); t != s {
		return strings.TrimSpace(t)
	}
	return s
}

func stripTags(s string) string {
	const maxPasses = 8
	for range maxPasses {
		next := reStripTag.ReplaceAllString(s, "")
		if next == s {
			return next
		}
		s = next
	}
	return ""
}

func collapseWhitespace(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	s = strings.Join(lines, "\n")

	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}

	return s
}

func scrubControls(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, s)
}

func decodeEntities(s string) string {
	return scrubControls(html.UnescapeString(s))
}

type fencedBlock struct {
	md, code string
}

func extractFencedBlocks(s string) (string, []fencedBlock) {
	var blocks []fencedBlock
	add := func(content string) string {
		code := decodeEntities(content)
		blocks = append(blocks, fencedBlock{md: mdFencedBlock(code), code: code})
		return fmt.Sprintf(slotOpen+"f%d"+slotClose, len(blocks)-1)
	}
	s = rePreBlock.ReplaceAllStringFunc(s, func(m string) string {
		return add(trimPreNewline(stripTags(rePreBlock.FindStringSubmatch(m)[1])))
	})
	s = rePreBare.ReplaceAllStringFunc(s, func(m string) string {
		inner := rePreBare.FindStringSubmatch(m)[1]
		content := trimPreNewline(stripTags(inner))
		if !strings.Contains(strings.TrimRight(content, "\r\n"), "\n") && !reCodeBlockLine.MatchString(inner) {
			return m
		}
		return add(content)
	})
	return s, blocks
}

// trimPreNewline drops the one newline HTML ignores after <pre>, which an
// HTML parser has already dropped when hidden chrome re-rendered the page.
func trimPreNewline(s string) string {
	if t, ok := strings.CutPrefix(s, "\r\n"); ok {
		return t
	}
	return strings.TrimPrefix(s, "\n")
}

func restoreFences(s string, blocks []fencedBlock) string {
	if len(blocks) == 0 {
		return s
	}
	var b strings.Builder
	for {
		m := reFenceSlot.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			break
		}
		idx, _ := strconv.Atoi(s[m[2]:m[3]])
		b.WriteString(s[:m[0]])
		b.WriteString(blocks[idx].md)
		head, rest := escapeLeadingSplit(s[m[1]:])
		b.WriteString(head)
		s = rest
	}
	return b.String()
}

func escapeQuotedTagGT(s string) string {
	if !strings.Contains(s, ">") || (!strings.Contains(s, `"`) && !strings.Contains(s, `'`)) {
		return s
	}
	return reQuotedTag.ReplaceAllStringFunc(s, escapeTagAttrGT)
}

func escapeTagAttrGT(tag string) string {
	if strings.HasPrefix(tag, "<!") || strings.HasPrefix(tag, "<?") || strings.Count(tag, ">") <= 1 {
		return tag
	}
	var b strings.Builder
	b.Grow(len(tag) + 8)
	var quote byte
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if quote == 0 {
			if c == '"' || c == '\'' {
				quote = c
			}
			b.WriteByte(c)
			continue
		}
		if c == quote {
			quote = 0
			b.WriteByte(c)
		} else if c == '>' {
			b.WriteString("&gt;")
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func decodeTextNodes(s string) string {
	var b strings.Builder
	pos := 0
	for {
		loc := reQuotedTag.FindStringIndex(s[pos:])
		if loc == nil {
			b.WriteString(decodeTextNode(s[pos:]))
			break
		}
		b.WriteString(decodeTextNode(s[pos : pos+loc[0]]))
		b.WriteString(s[pos+loc[0] : pos+loc[1]])
		pos += loc[1]
	}
	return b.String()
}

func decodeTextNode(t string) string {
	if t == "" {
		return t
	}
	d := t
	if strings.Contains(d, "&") {
		d = reTagStart.ReplaceAllString(reEntityAmp.ReplaceAllString(decodeAroundFenceSlots(d), "&amp;$1"), "&lt;$1")
	}
	d = textWS.Replace(d)
	head, rest := escapeLeadingSplit(d)
	return angleParker.Replace(head + rest)
}

func decodeAroundFenceSlots(t string) string {
	var b strings.Builder
	for {
		loc := reFenceSlot.FindStringIndex(t)
		if loc == nil {
			b.WriteString(decodeEntities(t))
			return b.String()
		}
		b.WriteString(decodeEntities(t[:loc[0]]))
		b.WriteString(t[loc[0]:loc[1]])
		t = t[loc[1]:]
	}
}

func escapeLeadingSplit(s string) (head, rest string) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return s, ""
	}
	escapeAt := func(j int) (string, string) {
		return s[:j] + `\` + s[j:j+1], s[j+1:]
	}
	switch c := s[i]; {
	case c == '#' || c == '>' || c == '-' || c == '+' || c == '*' || c == '`' || c == '=' || c == '|':
		return escapeAt(i)
	case c == '!' && i+1 < len(s) && s[i+1] == '[':
		return escapeAt(i)
	case c >= '0' && c <= '9':
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j < len(s) && (s[j] == '.' || s[j] == ')') {
			return escapeAt(j)
		}
	}
	return "", s
}

func mdInlineText(s string) string {
	return mdTextEscaper.Replace(textWS.Replace(s))
}

func mdLinkText(s string) string {
	return mdLinkTextEscaper.Replace(textWS.Replace(s))
}

func mdImageAlt(alt string) string {
	return mdLinkText(reTagStart.ReplaceAllString(alt, "&lt;$1"))
}

func mdLinkDest(u string) string {
	var b strings.Builder
	for _, c := range []byte(u) {
		switch c {
		case ' ', '\t', '\n', '\r', '(', ')', '<', '>', '\\':
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func mdTableCell(s string) string {
	return mdCellEscaper.Replace(textWS.Replace(s))
}

func mdHeadField(s string) string {
	line := s
	if i := strings.IndexAny(s, "\n\r"); i >= 0 {
		line = s[:i]
	}
	return strings.TrimRight(mdInlineText(line), " \t")
}

func mdCodeSpan(content string) string {
	run := strings.Repeat("`", longestBacktickRun(content)+1)
	spaced := strings.HasPrefix(content, " ") && strings.HasSuffix(content, " ") && strings.Trim(content, " ") != ""
	if spaced || strings.HasPrefix(content, "`") || strings.HasSuffix(content, "`") {
		return run + " " + content + " " + run
	}
	return run + content + run
}

func mdFencedBlock(content string) string {
	n := longestBacktickRun(content)
	if n < 3 {
		n = 3
	}
	fence := strings.Repeat("`", n+1)
	var b strings.Builder
	b.WriteString("\n" + fence + "\n")
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " "), "```") {
			b.WriteString("\t")
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString(fence + "\n")
	return b.String()
}

func longestBacktickRun(s string) int {
	best, cur := 0, 0
	for _, c := range []byte(s) {
		if c == '`' {
			cur++
			if cur > best {
				best = cur
			}
		} else {
			cur = 0
		}
	}
	return best
}

func submatch(m string, re *regexp.Regexp, n int) string {
	return re.FindStringSubmatch(m)[n]
}
