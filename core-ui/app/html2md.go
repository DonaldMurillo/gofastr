// check-csp:ignore-file

package app

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var blockTagSet = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "details": true,
	"dialog": true, "div": true, "fieldset": true, "figcaption": true, "figure": true,
	"footer": true, "form": true, "header": true, "hgroup": true, "legend": true,
	"main": true, "nav": true, "search": true, "section": true,
}

var runEnds = map[string]bool{
	"option": true, "kbd": true, "text": true, "tspan": true, "title": true,
	"button": true, "summary": true, "label": true, "cite": true,
}

func isBlockBoundary(tag string) bool {
	if blockTagSet[tag] {
		return true
	}
	switch tag {
	case "p", "br", "menu", "hr", "li", "ul", "ol",
		"dl", "dt", "dd", "table", "tr", "td", "th",
		"h1", "h2", "h3", "h4", "h5", "h6", "pre":
		return true
	}
	return false
}

var (
	textWS            = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ")
	mdTextEscaper     = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`)
	mdLinkTextEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`)
	mdCellEscaper     = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`, `|`, `\|`)
)

const maxListIndent = 32

type openList struct {
	marker  string
	hasItem bool
}

type textEscapeMode uint8

const (
	escapeNormal textEscapeMode = iota
	escapeInline
	escapeLink
	escapeCell
	escapeCellLink
)

func isCellMode(m textEscapeMode) bool {
	return m == escapeCell || m == escapeCellLink
}

type mdWriter struct {
	b                     strings.Builder
	held                  strings.Builder
	fences                *[]string
	open                  []openList
	listClosed            bool
	itemLead              bool
	inSVGWithText         bool
	inPre                 int
	oneLine               bool
	escMode               textEscapeMode
	pendingSpace          bool
	afterLink             bool
	lastRune              rune
	stripLeadSpace        bool
	sawText               bool
	firstTextRune         rune
	hitBoundaryBeforeText bool
}

func htmlToMarkdown(h string) string {
	s := scrubControls(h)
	if s == "" {
		return ""
	}
	nodes := parseHTMLNodes(s)
	root := &nethtml.Node{Type: nethtml.DocumentNode}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	var fences []string
	w := mdWriter{fences: &fences, lastRune: ' '}
	w.b.Grow(len(s))
	w.walkChildren(root)
	w.releasePending(false)
	out := collapseWhitespace(w.b.String())
	if len(fences) > 0 {
		out = restoreFencesLinear(out, fences)
	}
	return strings.TrimSpace(out)
}

func (w *mdWriter) walk(n *nethtml.Node) {
	switch n.Type {
	case nethtml.TextNode:
		w.writeTextNode(n)
	case nethtml.ElementNode:
		w.walkElement(n)
	}
}

func (w *mdWriter) walkChildren(n *nethtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c)
	}
}

func (w *mdWriter) walkElement(n *nethtml.Node) {
	tag := strings.ToLower(n.Data)
	if tag == "script" || tag == "style" || isHiddenChrome(n.Attr) {
		return
	}
	if tag == "title" && w.inSVGWithText {
		return
	}
	if tag == "svg" {
		prev := w.inSVGWithText
		w.inSVGWithText = svgNodeHasText(n)
		w.walkChildren(n)
		w.inSVGWithText = prev
		return
	}
	if w.walkFormattedElement(n, tag) {
		return
	}
	if w.walkStructuralElement(n, tag) {
		return
	}
	w.walkGenericElement(n, tag)
}

func (w *mdWriter) walkFormattedElement(n *nethtml.Node, tag string) bool {
	switch tag {
	case "pre":
		w.writePre(n)
	case "code":
		w.writeInlineCode(n)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.writeHeading(n, int(tag[1]-'0'))
	case "strong", "b":
		w.writeWrapped(n, "**", escapeInline)
	case "em", "i":
		w.writeWrapped(n, "*", escapeInline)
	case "a":
		w.writeLink(n)
	case "img":
		w.writeImage(n)
	default:
		return false
	}
	return true
}

func (w *mdWriter) walkStructuralElement(n *nethtml.Node, tag string) bool {
	switch tag {
	case "table":
		w.writeTable(n)
	case "hr":
		w.breakBoundary()
		if w.oneLine {
			w.writeOneLineSep()
		} else {
			w.b.WriteString("\n---\n")
		}
	case "br":
		w.breakBoundary()
		if w.oneLine {
			w.writeOneLineSep()
		} else {
			w.b.WriteByte('\n')
		}
	case "ul", "ol", "menu":
		w.writeList(n, tag == "ol")
	case "li":
		w.writeListItem(n)
	case "dl", "dt", "dd":
		w.writeDL(n, tag)
	case "p":
		w.writeParagraph(n)
	default:
		if blockTagSet[tag] {
			w.writeBlock(n)
			return true
		}
		return false
	}
	return true
}

func (w *mdWriter) walkGenericElement(n *nethtml.Node, tag string) {
	w.afterLink = false
	w.stripLeadSpace = false
	w.itemLead = false
	if tag == "cite" && w.inPre == 0 && !w.pendingSpace {
		w.pendingSpace = true
	}
	if isBlockBoundary(tag) {
		w.breakBoundary()
	}
	w.walkChildren(n)
	if w.inPre == 0 && runEnds[tag] {
		w.startPendingSpace()
	}
}

func (w *mdWriter) out() *strings.Builder {
	if w.pendingSpace {
		return &w.held
	}
	return &w.b
}

func (w *mdWriter) releasePending(space bool) {
	if !w.pendingSpace {
		return
	}
	if space {
		w.b.WriteByte(' ')
	}
	if w.held.Len() > 0 {
		w.b.WriteString(w.held.String())
		w.held.Reset()
	}
	w.pendingSpace = false
}

func (w *mdWriter) startPendingSpace() {
	w.releasePending(false)
	w.pendingSpace = true
}

func (w *mdWriter) resolvePendingForRune(first rune) {
	if !w.pendingSpace {
		return
	}
	w.releasePending(isWordRune(w.lastRune) && isWordRune(first))
}

func (w *mdWriter) noteText(s string) {
	if s == "" {
		return
	}
	first, _ := utf8.DecodeRuneInString(s)
	if !w.sawText && !w.hitBoundaryBeforeText {
		w.firstTextRune = first
	}
	w.sawText = true
	w.resolvePendingForRune(first)
	w.lastRune, _ = utf8.DecodeLastRuneInString(s)
}

func (w *mdWriter) breakBoundary() {
	w.releasePending(false)
	if !w.sawText {
		w.hitBoundaryBeforeText = true
	}
	w.afterLink = false
	w.stripLeadSpace = false
}

func (w *mdWriter) writeOneLineSep() {
	if w.b.Len() == 0 {
		return
	}
	s := w.b.String()
	if s[len(s)-1] != ' ' {
		w.b.WriteByte(' ')
	}
}

func (w *mdWriter) writePre(n *nethtml.Node) {
	w.breakBoundary()
	codeNode, hasCode := soleCodeChild(n)
	if hasCode {
		code := trimPreNewline(scrubControls(extractPlainText(codeNode)))
		w.emitFenced(code)
		return
	}
	text := scrubControls(extractPlainText(n))
	if strings.Contains(strings.TrimRight(text, "\r\n"), "\n") || hasCodeBlockLineSpan(n) {
		w.emitFenced(text)
		return
	}
	w.inPre++
	w.walkChildren(n)
	w.inPre--
	w.breakBoundary()
}

func (w *mdWriter) emitFenced(code string) {
	if w.oneLine || isCellMode(w.escMode) {
		flat := textWS.Replace(strings.TrimRight(code, "\r\n"))
		w.b.WriteString(mdCodeSpan(escapeCodeContent(flat, w.escMode)))
		return
	}
	w.itemLead = false
	w.listClosed = false
	idx := len(*w.fences)
	*w.fences = append(*w.fences, mdFencedBlock(code))
	w.b.WriteByte(0)
	w.b.WriteString(fmt.Sprintf("f%d", idx))
	w.b.WriteByte(1)
}

func escapeCodeContent(content string, mode textEscapeMode) string {
	switch mode {
	case escapeLink:
		return mdLinkTextEscaper.Replace(content)
	case escapeCell:
		return strings.ReplaceAll(content, "|", `\|`)
	case escapeCellLink:
		return mdCellEscaper.Replace(content)
	default:
		return content
	}
}

func (w *mdWriter) flushClosedList() {
	if !w.listClosed {
		return
	}
	w.releasePending(false)
	w.b.WriteByte('\n')
	w.listClosed = false
}

func (w *mdWriter) writeInlineCode(n *nethtml.Node) {
	w.flushClosedList()
	w.itemLead = false
	w.stripLeadSpace = false
	w.afterLink = false
	content := textWS.Replace(scrubControls(extractPlainText(n)))
	w.noteText(content)
	content = escapeCodeContent(content, w.escMode)
	w.out().WriteString(mdCodeSpan(content))
}

func (w *mdWriter) writeHeading(n *nethtml.Node, level int) {
	w.breakBoundary()
	w.itemLead = false
	w.listClosed = false
	mode := escapeInline
	if isCellMode(w.escMode) || w.escMode == escapeLink {
		mode = w.escMode
	}
	body := w.renderSubtree(n, true, mode)
	if w.oneLine {
		w.writeOneLineSep()
		w.b.WriteString(body)
		w.writeOneLineSep()
		return
	}
	w.b.WriteByte('\n')
	for range level {
		w.b.WriteByte('#')
	}
	w.b.WriteByte(' ')
	w.b.WriteString(body)
	w.b.WriteByte('\n')
}

func (w *mdWriter) writeWrapped(n *nethtml.Node, delim string, mode textEscapeMode) {
	w.flushClosedList()
	w.itemLead = false
	w.stripLeadSpace = false
	w.afterLink = false
	prev := w.escMode
	if w.escMode == escapeNormal {
		w.escMode = mode
	}
	w.out().WriteString(delim)
	w.walkChildren(n)
	w.out().WriteString(delim)
	w.escMode = prev
}

func (w *mdWriter) applySubtreeTextMeta(sub *mdWriter) {
	if w.pendingSpace {
		if sub.hitBoundaryBeforeText {
			w.releasePending(false)
		} else if sub.sawText {
			w.resolvePendingForRune(sub.firstTextRune)
		}
	}
	if sub.sawText {
		if !w.sawText && !w.hitBoundaryBeforeText {
			w.firstTextRune = sub.firstTextRune
		}
		w.sawText = true
		w.lastRune = sub.lastRune
		return
	}
	if sub.hitBoundaryBeforeText && !w.sawText {
		w.hitBoundaryBeforeText = true
	}
}

func (w *mdWriter) writeLink(n *nethtml.Node) {
	if w.afterLink && !w.pendingSpace {
		w.out().WriteByte(' ')
	}
	href, ok := attrVal(n.Attr, "href")
	if !ok {
		w.afterLink = false
		w.walkChildren(n)
		w.afterLink = true
		return
	}
	w.flushClosedList()
	w.itemLead = false
	w.stripLeadSpace = false
	hasBlocks := subtreeHasBlockBreak(n)
	mode := escapeLink
	if isCellMode(w.escMode) {
		mode = escapeCellLink
	}
	text, sub := w.renderSubtreeMeta(n, hasBlocks || w.oneLine, mode)
	w.applySubtreeTextMeta(&sub)
	dest := mdLinkDest(href)
	if isCellMode(w.escMode) {
		text = strings.TrimSpace(text)
		dest = strings.ReplaceAll(dest, "|", "%7C")
	}
	w.emitLinkMarkdown(text, dest, hasBlocks && !w.oneLine)
	w.afterLink = true
}

func (w *mdWriter) emitLinkMarkdown(text, dest string, blockWrap bool) {
	out := w.out()
	if blockWrap {
		out.WriteByte('\n')
	}
	out.WriteByte('[')
	out.WriteString(text)
	out.WriteString("](")
	out.WriteString(dest)
	out.WriteByte(')')
	if blockWrap {
		out.WriteByte('\n')
	}
}

func (w *mdWriter) writeImage(n *nethtml.Node) {
	alt, hasAlt := attrVal(n.Attr, "alt")
	src, hasSrc := attrVal(n.Attr, "src")
	if !hasAlt || !hasSrc {
		return
	}
	w.flushClosedList()
	w.itemLead = false
	w.stripLeadSpace = false
	w.afterLink = false
	altMD := mdImageAlt(alt)
	dest := mdLinkDest(src)
	if isCellMode(w.escMode) {
		altMD = strings.ReplaceAll(altMD, "|", `\|`)
		dest = strings.ReplaceAll(dest, "|", "%7C")
	}
	out := w.out()
	out.WriteString("![")
	out.WriteString(altMD)
	out.WriteString("](")
	out.WriteString(dest)
	out.WriteByte(')')
}

func (w *mdWriter) writeList(n *nethtml.Node, ordered bool) {
	w.breakBoundary()
	if w.oneLine {
		w.writeOneLineSep()
		w.walkChildren(n)
		w.breakBoundary()
		w.writeOneLineSep()
		return
	}
	marker := "- "
	if ordered {
		marker = "1. "
	}
	w.open = append(w.open, openList{marker: marker})
	w.listClosed = false
	w.walkChildren(n)
	w.breakBoundary()
	if len(w.open) > 0 {
		w.open = w.open[:len(w.open)-1]
	}
	w.listClosed = true
}

func (w *mdWriter) writeListItem(n *nethtml.Node) {
	w.breakBoundary()
	if w.oneLine {
		w.writeOneLineSep()
		w.walkChildren(n)
		w.breakBoundary()
		w.writeOneLineSep()
		return
	}
	w.writeListItemMarker()
	w.walkChildren(n)
	w.breakBoundary()
	w.itemLead = false
}

func (w *mdWriter) writeListItemMarker() {
	w.b.WriteByte('\n')
	w.listClosed = false
	if len(w.open) == 0 {
		w.b.WriteString("- ")
	} else {
		last := len(w.open) - 1
		for _, outer := range w.open[:min(last, maxListIndent)] {
			if outer.hasItem {
				w.b.WriteString(strings.Repeat(" ", len(outer.marker)))
			}
		}
		w.b.WriteString(w.open[last].marker)
		w.open[last].hasItem = true
	}
	w.itemLead = true
}

func (w *mdWriter) writeDL(n *nethtml.Node, tag string) {
	w.breakBoundary()
	if w.oneLine {
		w.writeOneLineSep()
		w.walkChildren(n)
		w.breakBoundary()
		w.writeOneLineSep()
		return
	}
	switch tag {
	case "dl":
		w.walkChildren(n)
		w.breakBoundary()
	case "dt":
		w.b.WriteByte('\n')
		w.walkChildren(n)
		w.breakBoundary()
		if nextVisibleElement(n) == "dd" {
			w.b.WriteString(": ")
			w.stripLeadSpace = true
		} else {
			w.b.WriteByte('\n')
		}
	case "dd":
		if prevVisibleElement(n) != "dt" {
			w.b.WriteByte('\n')
		}
		w.walkChildren(n)
		w.breakBoundary()
		w.b.WriteByte('\n')
	}
}

func (w *mdWriter) writeParagraph(n *nethtml.Node) {
	w.breakBoundary()
	if w.oneLine {
		w.writeOneLineSep()
		w.walkChildren(n)
		w.breakBoundary()
		w.writeOneLineSep()
		return
	}
	if !w.itemLead {
		w.b.WriteString("\n\n")
		w.stripLeadSpace = true
	}
	w.walkChildren(n)
	w.breakBoundary()
	// Avoid doubling the newline when HTML5 auto-closed <p> right before a
	// fenced <pre> that still had a stray </p> closing it later.
	if nextIsImpliedPreFence(n) {
		return
	}
	w.b.WriteByte('\n')
}

func (w *mdWriter) writeBlock(n *nethtml.Node) {
	w.breakBoundary()
	if w.oneLine {
		w.writeOneLineSep()
		w.walkChildren(n)
		w.breakBoundary()
		w.writeOneLineSep()
		return
	}
	if !w.itemLead {
		w.b.WriteByte('\n')
		w.stripLeadSpace = true
	}
	w.walkChildren(n)
	w.breakBoundary()
	w.b.WriteByte('\n')
}

func (w *mdWriter) writeTable(n *nethtml.Node) {
	w.breakBoundary()
	if w.oneLine {
		w.writeTableOneLine(n)
		return
	}
	w.itemLead = false
	w.listClosed = false
	w.b.WriteByte('\n')
	if capNode := findDirectCaption(n); capNode != nil {
		w.walkChildren(capNode)
		w.breakBoundary()
		w.b.WriteString("\n\n")
	}
	var rows []*nethtml.Node
	collectTableRows(n, &rows)
	first := true
	for _, row := range rows {
		cells := collectRowCells(row)
		if len(cells) == 0 {
			continue
		}
		w.b.WriteString("| ")
		for _, cell := range cells {
			w.b.WriteString(strings.TrimSpace(w.renderSubtree(cell, true, escapeCell)))
			w.b.WriteString(" | ")
		}
		w.b.WriteByte('\n')
		if first {
			for range cells {
				w.b.WriteString("| --- ")
			}
			w.b.WriteString("|\n")
			first = false
		}
	}
	w.b.WriteByte('\n')
}

func (w *mdWriter) writeTableOneLine(n *nethtml.Node) {
	w.writeOneLineSep()
	if capNode := findDirectCaption(n); capNode != nil {
		w.walkChildren(capNode)
		w.breakBoundary()
		w.writeOneLineSep()
	}
	var rows []*nethtml.Node
	collectTableRows(n, &rows)
	for _, row := range rows {
		for _, cell := range collectRowCells(row) {
			w.walkChildren(cell)
			w.breakBoundary()
			w.writeOneLineSep()
		}
	}
}

func (w *mdWriter) renderSubtree(n *nethtml.Node, oneLine bool, mode textEscapeMode) string {
	out, _ := w.renderSubtreeMeta(n, oneLine, mode)
	return out
}

func (w *mdWriter) renderSubtreeMeta(n *nethtml.Node, oneLine bool, mode textEscapeMode) (string, mdWriter) {
	sub := mdWriter{
		fences:        w.fences,
		inSVGWithText: w.inSVGWithText,
		inPre:         w.inPre,
		oneLine:       oneLine,
		escMode:       mode,
		lastRune:      ' ',
	}
	sub.walkChildren(n)
	sub.releasePending(false)
	out := sub.b.String()
	if oneLine {
		out = strings.TrimSpace(out)
	}
	return out, sub
}

func (w *mdWriter) writeTextNode(n *nethtml.Node) {
	t := textWS.Replace(scrubControls(n.Data))
	if t == "" {
		return
	}
	t, keep := w.trimLeadingText(t)
	if !keep {
		return
	}
	if w.listClosed && strings.TrimSpace(t) != "" {
		w.flushClosedList()
	}
	if w.oneLine {
		t = collapseSpaces(t)
	}
	w.noteText(t)
	w.afterLink = false
	t = escapeTextNode(t, w.escMode, nextIsImpliedPreFence(n.Parent) && n.NextSibling == nil)
	if w.oneLine && hasTrailingSpace(&w.b) && strings.HasPrefix(t, " ") {
		t = t[1:]
	}
	w.b.WriteString(t)
}

func (w *mdWriter) trimLeadingText(t string) (string, bool) {
	if w.itemLead {
		t = strings.TrimLeft(t, " \t")
		if t == "" {
			return "", false
		}
		w.itemLead = false
	}
	if w.stripLeadSpace {
		t = strings.TrimLeft(t, " \t")
		if t == "" {
			return "", false
		}
		w.stripLeadSpace = false
	}
	return t, true
}

func hasTrailingSpace(b *strings.Builder) bool {
	return b.Len() > 0 && b.String()[b.Len()-1] == ' '
}

func escapeTextNode(t string, mode textEscapeMode, trailingPreLT bool) string {
	if strings.IndexAny(t, "&<") >= 0 {
		t = escapeEntitiesAndTags(t, trailingPreLT)
	}
	head, rest := escapeLeadingSplit(t)
	s := head + rest
	switch mode {
	case escapeInline:
		return mdTextEscaper.Replace(s)
	case escapeLink:
		return mdLinkTextEscaper.Replace(s)
	case escapeCell, escapeCellLink:
		return mdCellEscaper.Replace(s)
	default:
		return s
	}
}

func escapeEntitiesAndTags(s string, trailingPreLT bool) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '&' && isEntityAfterAmp(s[i+1:]) {
			b.WriteString("&amp;")
			continue
		}
		if c == '<' && (isTagStartAfterLT(s[i+1:]) || (trailingPreLT && i+1 == len(s))) {
			b.WriteString("&lt;")
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isEntityAfterAmp(rest string) bool {
	if len(rest) < 2 {
		return false
	}
	if rest[0] == '#' {
		return isNumericEntity(rest[1:])
	}
	if !isASCIIAlpha(rest[0]) {
		return false
	}
	for i := 1; i < len(rest); i++ {
		c := rest[i]
		if c == ';' {
			return true
		}
		if !isASCIIAlphaNum(c) {
			return false
		}
	}
	return false
}

func isNumericEntity(rest string) bool {
	if len(rest) < 2 {
		return false
	}
	hex := rest[0] == 'x' || rest[0] == 'X'
	i := 0
	if hex {
		i = 1
	}
	start := i
	for ; i < len(rest); i++ {
		c := rest[i]
		if c == ';' {
			return i > start
		}
		if hex {
			if !isASCIIHex(c) {
				return false
			}
		} else if c < '0' || c > '9' {
			return false
		}
	}
	return false
}

func isTagStartAfterLT(rest string) bool {
	if len(rest) == 0 {
		return false
	}
	c := rest[0]
	return isASCIIAlpha(c) || c == '!' || c == '/' || c == '?'
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIAlphaNum(c byte) bool {
	return isASCIIAlpha(c) || (c >= '0' && c <= '9')
}

func isASCIIHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func nextIsImpliedPreFence(p *nethtml.Node) bool {
	if p == nil || p.Type != nethtml.ElementNode || !strings.EqualFold(p.Data, "p") {
		return false
	}
	next := p.NextSibling
	if next == nil || next.Type != nethtml.ElementNode || !strings.EqualFold(next.Data, "pre") {
		return false
	}
	// HTML5 turns a stray </p> after an auto-closed <p><pre>...</pre>...</p>
	// into an empty trailing <p></p> sibling.
	for s := next.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == nethtml.ElementNode && strings.EqualFold(s.Data, "p") && s.FirstChild == nil {
			return true
		}
	}
	return false
}

func svgNodeHasText(n *nethtml.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != nethtml.ElementNode || isSkippedElement(c) {
			continue
		}
		if strings.EqualFold(c.Data, "text") {
			return true
		}
		if !strings.EqualFold(c.Data, "svg") && svgNodeHasText(c) {
			return true
		}
	}
	return false
}

func isSkippedElement(n *nethtml.Node) bool {
	return strings.EqualFold(n.Data, "script") || strings.EqualFold(n.Data, "style") || isHiddenChrome(n.Attr)
}

func soleCodeChild(pre *nethtml.Node) (*nethtml.Node, bool) {
	var code *nethtml.Node
	for c := pre.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == nethtml.TextNode && strings.TrimSpace(c.Data) == "" {
			continue
		}
		if c.Type == nethtml.ElementNode && isSkippedElement(c) {
			continue
		}
		if c.Type == nethtml.ElementNode && strings.EqualFold(c.Data, "code") && code == nil {
			code = c
			continue
		}
		return nil, false
	}
	return code, code != nil
}

func hasCodeBlockLineSpan(n *nethtml.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != nethtml.ElementNode || isSkippedElement(c) {
			continue
		}
		//gofastr:allow(layerprefix) markdown converter detects kit code-block line spans when rendering page HTML to llm.md
		if strings.EqualFold(c.Data, "span") && hasClassToken(c.Attr, "fui-code-block__line") {
			return true
		}
		if hasCodeBlockLineSpan(c) {
			return true
		}
	}
	return false
}

func hasClassToken(attrs []nethtml.Attribute, token string) bool {
	for _, a := range attrs {
		if !strings.EqualFold(a.Key, "class") {
			continue
		}
		for _, field := range strings.Fields(a.Val) {
			if field == token {
				return true
			}
		}
	}
	return false
}

func extractPlainText(n *nethtml.Node) string {
	var b strings.Builder
	writePlainText(&b, n)
	return b.String()
}

func writePlainText(b *strings.Builder, n *nethtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case nethtml.TextNode:
			b.WriteString(c.Data)
		case nethtml.ElementNode:
			if !isSkippedElement(c) {
				writePlainText(b, c)
			}
		}
	}
}

func subtreeHasBlockBreak(n *nethtml.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != nethtml.ElementNode || isSkippedElement(c) {
			continue
		}
		tag := strings.ToLower(c.Data)
		if isBlockBoundary(tag) {
			return true
		}
		if subtreeHasBlockBreak(c) {
			return true
		}
	}
	return false
}

func findDirectCaption(table *nethtml.Node) *nethtml.Node {
	for c := table.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == nethtml.ElementNode && strings.EqualFold(c.Data, "caption") && !isHiddenChrome(c.Attr) {
			return c
		}
	}
	return nil
}

func collectTableRows(n *nethtml.Node, out *[]*nethtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != nethtml.ElementNode || isHiddenChrome(c.Attr) {
			continue
		}
		switch strings.ToLower(c.Data) {
		case "tr":
			*out = append(*out, c)
		case "thead", "tbody", "tfoot":
			collectTableRows(c, out)
		}
	}
}

func collectRowCells(row *nethtml.Node) []*nethtml.Node {
	var cells []*nethtml.Node
	for c := row.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != nethtml.ElementNode || isHiddenChrome(c.Attr) {
			continue
		}
		tag := strings.ToLower(c.Data)
		if tag == "td" || tag == "th" {
			cells = append(cells, c)
		}
	}
	return cells
}

func nextVisibleElement(n *nethtml.Node) string {
	for s := n.NextSibling; s != nil; s = s.NextSibling {
		if isIgnoredSibling(s) {
			continue
		}
		if s.Type == nethtml.ElementNode {
			return strings.ToLower(s.Data)
		}
		return ""
	}
	return ""
}

func prevVisibleElement(n *nethtml.Node) string {
	for s := n.PrevSibling; s != nil; s = s.PrevSibling {
		if isIgnoredSibling(s) {
			continue
		}
		if s.Type == nethtml.ElementNode {
			return strings.ToLower(s.Data)
		}
		return ""
	}
	return ""
}

func isIgnoredSibling(s *nethtml.Node) bool {
	switch s.Type {
	case nethtml.TextNode:
		return strings.TrimSpace(s.Data) == ""
	case nethtml.CommentNode:
		return true
	case nethtml.ElementNode:
		return isSkippedElement(s)
	}
	return false
}

func attrVal(attrs []nethtml.Attribute, key string) (string, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return scrubControls(a.Val), true
		}
	}
	return "", false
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

func collapseSpaces(s string) string {
	if !strings.Contains(s, "  ") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteByte(s[i])
	}
	return b.String()
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	nlRun := 0
	for len(s) > 0 {
		line, rest, hasNL := strings.Cut(s, "\n")
		trimmed := strings.TrimRight(line, " \t")
		if trimmed != "" {
			nlRun = 0
			b.WriteString(trimmed)
		}
		if hasNL {
			nlRun++
			if nlRun <= 2 {
				b.WriteByte('\n')
			}
		}
		s = rest
	}
	return b.String()
}

func scrubControls(s string) string {
	hasCtrl := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			hasCtrl = true
			break
		}
	}
	if !hasCtrl {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func trimPreNewline(s string) string {
	if t, ok := strings.CutPrefix(s, "\r\n"); ok {
		return t
	}
	return strings.TrimPrefix(s, "\n")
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
	return mdLinkText(escapeTagStartsOnly(alt))
}

func escapeTagStartsOnly(s string) string {
	if strings.IndexByte(s, '<') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		if s[i] == '<' && isTagStartAfterLT(s[i+1:]) {
			b.WriteString("&lt;")
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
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

func restoreFencesLinear(s string, fences []string) string {
	var b strings.Builder
	b.Grow(len(s) + len(fences)*32)
	for {
		start := strings.IndexByte(s, 0)
		if start < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := strings.IndexByte(s[start+1:], 1)
		if end < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:start])
		slot := s[start+1 : start+1+end]
		if len(slot) > 1 && slot[0] == 'f' {
			if idx, ok := parseUintASCII(slot[1:]); ok && idx < len(fences) {
				b.WriteString(fences[idx])
			}
		}
		rest := s[start+1+end+1:]
		head, tail := escapeLeadingSplit(rest)
		b.WriteString(head)
		s = tail
	}
}

func parseUintASCII(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

// parseHTMLNodes parses s with scripting disabled, flattening pathological
// nesting (>512 elements) first so every page renders through mdWriter.
func parseHTMLNodes(s string) []*nethtml.Node {
	ctx := &nethtml.Node{Type: nethtml.ElementNode, Data: "body", DataAtom: atom.Body}
	if nodes, err := nethtml.ParseFragmentWithOptions(strings.NewReader(s), ctx, nethtml.ParseOptionEnableScripting(false)); err == nil {
		return nodes
	}
	flat := flattenDeepHTML(s, 80, 180)
	if nodes, err := nethtml.ParseFragmentWithOptions(strings.NewReader(flat), ctx, nethtml.ParseOptionEnableScripting(false)); err == nil {
		return nodes
	}
	plain := flattenDeepHTML(s, 0, 0)
	nodes, err := nethtml.ParseFragmentWithOptions(strings.NewReader(plain), ctx, nethtml.ParseOptionEnableScripting(false))
	if err != nil {
		return []*nethtml.Node{{Type: nethtml.TextNode, Data: plain}}
	}
	return nodes
}

type flatElem struct {
	tag     string
	emitted bool
}

type htmlFlattener struct {
	b              strings.Builder
	stack          []flatElem
	emittedTags    []string
	openCounts     map[string]int
	emittedLists   int
	skipAt         int
	noscriptAt     int
	inNoscriptBody bool
	svgDepth       int
	preDepth       int
	breakCount     int
	scanSteps      int
	softDepth      int
	maxDepth       int
}

// flattenDeepHTML trims excess nesting so nethtml.ParseFragmentWithOptions
// accepts documents deeper than x/net/html's 512-node cap while preserving
// text, void elements, block boundaries, and hidden/script/style suppression.
func flattenDeepHTML(s string, softDepth, maxDepth int) string {
	out, _ := flattenDeepHTMLStats(s, softDepth, maxDepth)
	return out
}

func flattenDeepHTMLStats(s string, softDepth, maxDepth int) (string, int) {
	f := htmlFlattener{
		openCounts: make(map[string]int, 16),
		skipAt:     -1,
		noscriptAt: -1,
		breakCount: 2,
		softDepth:  softDepth,
		maxDepth:   maxDepth,
	}
	f.b.Grow(len(s))
	f.flattenRaw(s)
	return f.b.String(), f.scanSteps
}

func (f *htmlFlattener) flattenRaw(s string) {
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			return
		}
		f.handleToken(tt, z)
	}
}

func (f *htmlFlattener) skipping() bool {
	return f.skipAt >= 0
}

func (f *htmlFlattener) syncSkip() {
	if f.skipAt >= len(f.stack) {
		f.skipAt = -1
	}
	if f.noscriptAt >= len(f.stack) {
		f.noscriptAt = -1
	}
}

func isListTag(tag string) bool {
	return tag == "ul" || tag == "ol" || tag == "menu"
}

func (f *htmlFlattener) pushStack(tag string, emitted bool) {
	f.stack = append(f.stack, flatElem{tag: tag, emitted: emitted})
	f.openCounts[tag]++
	if tag == "svg" {
		f.svgDepth++
	}
	if tag == "pre" {
		f.preDepth++
	}
	if emitted {
		f.emittedTags = append(f.emittedTags, tag)
		if isListTag(tag) {
			f.emittedLists++
		}
	}
}

func (f *htmlFlattener) canEmitBlockBreak() bool {
	if f.preDepth > 0 || f.svgDepth > 0 {
		return false
	}
	if n := len(f.emittedTags); n > 0 {
		switch f.emittedTags[n-1] {
		case "table", "thead", "tbody", "tfoot", "tr", "ul", "ol", "menu":
			return false
		}
	}
	return true
}

func (f *htmlFlattener) emitBlockBreak() {
	if f.breakCount >= 2 || !f.canEmitBlockBreak() {
		return
	}
	f.b.WriteString("<br>")
	f.breakCount++
}

func (f *htmlFlattener) popTo(idx int) {
	wasSkipping := f.skipping()
	for i := len(f.stack) - 1; i >= idx; i-- {
		el := f.stack[i]
		f.popElem(el, wasSkipping)
	}
	f.stack = f.stack[:idx]
	f.syncSkip()
}

func (f *htmlFlattener) popElem(el flatElem, wasSkipping bool) {
	f.openCounts[el.tag]--
	if el.tag == "svg" {
		f.svgDepth--
	}
	if el.tag == "pre" {
		f.preDepth--
	}
	if el.emitted {
		f.emittedTags = f.emittedTags[:len(f.emittedTags)-1]
		if isListTag(el.tag) {
			f.emittedLists--
		}
		f.b.WriteString("</")
		f.b.WriteString(el.tag)
		f.b.WriteByte('>')
		if isBlockBoundary(el.tag) {
			f.breakCount = 2
		}
		return
	}
	if !wasSkipping && isBlockBoundary(el.tag) && !isListTag(el.tag) {
		f.emitBlockBreak()
	}
}

func (f *htmlFlattener) handleToken(tt nethtml.TokenType, z *nethtml.Tokenizer) {
	switch tt {
	case nethtml.TextToken:
		if f.skipping() {
			return
		}
		raw := z.Raw()
		if f.noscriptAt >= 0 {
			f.flattenNoscript(string(raw))
			return
		}
		f.b.Write(raw)
		if strings.TrimSpace(string(raw)) != "" {
			f.breakCount = 0
		}
	case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
		raw := append([]byte(nil), z.Raw()...)
		f.handleStart(tt, z.Token(), raw)
	case nethtml.EndTagToken:
		f.handleEnd(strings.ToLower(z.Token().Data))
	}
}

func (f *htmlFlattener) flattenNoscript(raw string) {
	prev := f.noscriptAt
	f.noscriptAt = -1
	f.inNoscriptBody = true
	f.flattenRaw(raw)
	f.inNoscriptBody = false
	f.noscriptAt = prev
	f.syncSkip()
}

func (f *htmlFlattener) isSelfClosingLeaf(tt nethtml.TokenType, tag string) bool {
	if isVoidHTMLTag(tag) {
		return true
	}
	if tt != nethtml.SelfClosingTagToken {
		return false
	}
	return tag == "svg" || tag == "math" || (f.svgDepth > 0 && tag != "script" && tag != "style")
}

func (f *htmlFlattener) handleSelfClosingLeaf(tag string, attrs []nethtml.Attribute, raw []byte) {
	if tag == "hr" {
		f.closeScoped(isPScopeStop, "p", "")
	}
	if f.skipping() || isHiddenChrome(attrs) {
		return
	}
	f.b.Write(raw)
	if tag == "br" || tag == "hr" {
		f.breakCount = 2
	} else {
		f.breakCount = 0
	}
}

func (f *htmlFlattener) handleStart(tt nethtml.TokenType, tok nethtml.Token, raw []byte) {
	tag := strings.ToLower(tok.Data)
	if f.isSelfClosingLeaf(tt, tag) {
		f.handleSelfClosingLeaf(tag, tok.Attr, raw)
		return
	}
	f.closeImplied(tag)
	if f.skipping() {
		f.pushStack(tag, false)
		return
	}
	isHidden := tag == "script" || tag == "style" || isHiddenChrome(tok.Attr)
	if len(f.emittedTags) >= f.maxDepth {
		f.pushOmitted(tag, isHidden)
		return
	}
	if !isHidden && len(f.emittedTags) >= f.softDepth && f.shouldFlattenWrapper(tag, tok.Attr) {
		f.pushOmitted(tag, false)
		return
	}
	f.b.Write(raw)
	f.pushStack(tag, true)
	if isBlockBoundary(tag) {
		f.breakCount = 2
	} else {
		f.breakCount = 0
	}
}

func (f *htmlFlattener) pushOmitted(tag string, isHidden bool) {
	if !isHidden && isBlockBoundary(tag) && !isListTag(tag) {
		f.emitBlockBreak()
	}
	f.pushStack(tag, false)
	if isHidden {
		f.skipAt = len(f.stack) - 1
	} else if tag == "noscript" && !f.inNoscriptBody {
		f.noscriptAt = len(f.stack) - 1
	}
}

func (f *htmlFlattener) handleEnd(tag string) {
	if f.openCounts[tag] == 0 {
		return
	}
	for i := len(f.stack) - 1; i >= 0; i-- {
		f.scanSteps++
		if f.stack[i].tag == tag {
			f.popTo(i)
			return
		}
	}
}

func (f *htmlFlattener) shouldFlattenWrapper(tag string, attrs []nethtml.Attribute) bool {
	if tag == "span" {
		//gofastr:allow(layerprefix) markdown converter preserves kit code-block line spans when flattening deep HTML
		return !hasClassToken(attrs, "fui-code-block__line")
	}
	if blockTagSet[tag] {
		return true
	}
	if isListTag(tag) {
		return f.emittedLists > 0
	}
	return false
}

func closesParagraph(tag string) bool {
	if blockTagSet[tag] {
		return true
	}
	switch tag {
	case "p", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "menu", "dl", "pre", "table":
		return true
	}
	return false
}

func (f *htmlFlattener) closeImplied(tag string) {
	if closesParagraph(tag) {
		f.closeScoped(isPScopeStop, "p", "")
	}
	switch tag {
	case "li":
		f.closeScoped(isListScopeStop, "li", "")
	case "td", "th":
		f.closeScoped(isCellScopeStop, "td", "th")
	case "tr":
		f.closeScoped(isTableScopeStop, "tr", "")
	case "dt", "dd":
		f.closeScoped(isDLScopeStop, "dt", "dd")
	case "option":
		f.closeScoped(isSelectScopeStop, "option", "")
	}
}

func (f *htmlFlattener) closeScoped(stop func(flatElem, bool) bool, matchA, matchB string) {
	if f.openCounts[matchA] == 0 && (matchB == "" || f.openCounts[matchB] == 0) {
		return
	}
	for i := len(f.stack) - 1; i >= 0; i-- {
		f.scanSteps++
		el := f.stack[i]
		if el.tag == matchA || (matchB != "" && el.tag == matchB) {
			f.popTo(i)
			return
		}
		if stop(el, i == f.skipAt) {
			return
		}
	}
}

func isListScopeStop(el flatElem, isSkipRoot bool) bool {
	if !el.emitted && !isSkipRoot {
		return false
	}
	switch el.tag {
	case "ul", "ol", "menu", "table", "td", "th", "caption":
		return true
	}
	return false
}

func isCellScopeStop(el flatElem, _ bool) bool {
	switch el.tag {
	case "tr", "table", "thead", "tbody", "tfoot":
		return true
	}
	return false
}

func isTableScopeStop(el flatElem, _ bool) bool {
	return el.tag == "table"
}

func isDLScopeStop(el flatElem, _ bool) bool {
	return el.tag == "dl"
}

func isSelectScopeStop(el flatElem, _ bool) bool {
	return el.tag == "select"
}

func isPScopeStop(el flatElem, _ bool) bool {
	switch el.tag {
	case "table", "td", "th", "caption", "button", "ul", "ol", "menu", "li", "dl", "dt", "dd", "select", "object", "template":
		return true
	}
	return blockTagSet[el.tag]
}

func isVoidHTMLTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}
