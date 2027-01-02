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
		w.afterLink = false
		flat := textWS.Replace(strings.TrimRight(code, "\r\n"))
		w.writeOneLineSep()
		if flat == "" {
			return
		}
		w.b.WriteString(mdCodeSpan(escapeCodeContent(flat, w.escMode)))
		w.writeOneLineSep()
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
	lead := w.itemLead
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
	if !lead {
		w.b.WriteByte('\n')
	}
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

func preWillFence(pre *nethtml.Node) bool {
	if isHiddenChrome(pre.Attr) {
		return false
	}
	if _, hasCode := soleCodeChild(pre); hasCode {
		return true
	}
	text := scrubControls(extractPlainText(pre))
	return strings.Contains(strings.TrimRight(text, "\r\n"), "\n") || hasCodeBlockLineSpan(pre)
}

func nextIsImpliedPreFence(p *nethtml.Node) bool {
	ok, _ := nextIsImpliedPreFenceSteps(p)
	return ok
}

func nextIsImpliedPreFenceSteps(p *nethtml.Node) (bool, int) {
	if p == nil || p.Type != nethtml.ElementNode || !strings.EqualFold(p.Data, "p") {
		return false, 0
	}
	next := p.NextSibling
	if next == nil || next.Type != nethtml.ElementNode || !strings.EqualFold(next.Data, "pre") {
		return false, 0
	}
	// HTML5 turns a stray </p> after an auto-closed <p><pre>...</pre>...</p>
	// into an empty trailing <p></p> sibling. Stop at the first element sibling
	// after <pre> so repeated <p>/<pre> pairs stay O(1) per paragraph.
	steps := 0
	for s := next.NextSibling; s != nil; s = s.NextSibling {
		steps++
		if s.Type == nethtml.ElementNode {
			if !strings.EqualFold(s.Data, "p") || s.FirstChild != nil {
				return false, steps
			}
			return preWillFence(next), steps
		}
	}
	return false, steps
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
// nesting (>512 elements) into depth-<=2 HTML so every page renders through
// mdWriter.
func parseHTMLNodes(s string) []*nethtml.Node {
	ctx := &nethtml.Node{Type: nethtml.ElementNode, Data: "body", DataAtom: atom.Body}
	if nodes, err := nethtml.ParseFragmentWithOptions(strings.NewReader(s), ctx, nethtml.ParseOptionEnableScripting(false)); err == nil {
		return nodes
	}
	flat := flattenDeepHTML(s)
	nodes, _ := nethtml.ParseFragmentWithOptions(strings.NewReader(flat), ctx, nethtml.ParseOptionEnableScripting(false))
	return nodes
}

type foreignKind uint8

const (
	foreignSVG foreignKind = iota
	foreignMath
	foreignIntegration
)

type foreignEntry struct {
	kind    foreignKind
	hasText bool
	title   string
}

type flatHTMLWriter struct {
	b                  strings.Builder
	run                strings.Builder
	skipTag            string
	skipDepth          int
	skipContainerDepth int
	skipTemplateDepth  int
	foreignStack       []foreignEntry
	foreignCounts      [3]int
	savedForeignLen    int
	savedForeignCounts [3]int
	capturingSVGTitle  bool
	svgTitleBuf        strings.Builder
	inList             bool
	runIsItem          bool
	afterAnchor        bool
}

// flattenDeepHTML streams s in one O(N) pass into flat HTML
// (<p> and <ul><li> runs, max nesting depth 2) with all text HTML-escaped.
func flattenDeepHTML(s string) string {
	var f flatHTMLWriter
	f.b.Grow(len(s))
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			break
		}
		f.handleToken(tt, z)
	}
	f.flushRun()
	if f.inList {
		f.b.WriteString("</ul>")
	}
	return f.b.String()
}

func (f *flatHTMLWriter) flushRun() {
	if strings.TrimSpace(f.run.String()) == "" {
		f.run.Reset()
		return
	}
	if f.runIsItem {
		if !f.inList {
			f.b.WriteString("<ul>")
			f.inList = true
		}
		f.b.WriteString("<li>")
		f.b.WriteString(f.run.String())
		f.b.WriteString("</li>")
	} else {
		if f.inList {
			f.b.WriteString("</ul>")
			f.inList = false
		}
		f.b.WriteString("<p>")
		f.b.WriteString(f.run.String())
		f.b.WriteString("</p>")
	}
	f.run.Reset()
	f.runIsItem = false
}

func (f *flatHTMLWriter) handleToken(tt nethtml.TokenType, z *nethtml.Tokenizer) {
	switch tt {
	case nethtml.TextToken:
		f.handleText(z.Text())
	case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
		tok := z.Token()
		tag := strings.ToLower(tok.Data)
		if tt == nethtml.SelfClosingTagToken && f.inForeign() {
			z.NextIsNotRawText()
		}
		f.handleStart(tt, tag, tok.Attr)
	case nethtml.EndTagToken:
		f.handleEnd(strings.ToLower(z.Token().Data))
	}
}

func (f *flatHTMLWriter) handleText(raw []byte) {
	if f.skipDepth > 0 {
		return
	}
	if f.capturingSVGTitle {
		f.svgTitleBuf.Write(raw)
		return
	}
	text := string(raw)
	if strings.TrimSpace(text) != "" {
		f.afterAnchor = false
	}
	if s := f.run.String(); len(s) > 0 && s[len(s)-1] == ' ' {
		text = strings.TrimLeft(text, " \t")
	}
	f.run.WriteString(nethtml.EscapeString(text))
}

func (f *flatHTMLWriter) startSkip(tag string) {
	f.skipTag = tag
	f.skipDepth = 1
	f.skipContainerDepth = 0
	f.skipTemplateDepth = 0
	f.savedForeignLen = len(f.foreignStack)
	f.savedForeignCounts = f.foreignCounts
}

func (f *flatHTMLWriter) endSkip() {
	f.skipTag = ""
	f.skipDepth = 0
	f.skipContainerDepth = 0
	f.skipTemplateDepth = 0
	f.popForeignTo(f.savedForeignLen)
}

func foreignTagKind(tag string) (foreignKind, bool) {
	switch tag {
	case "svg":
		return foreignSVG, true
	case "math":
		return foreignMath, true
	case "foreignobject", "desc", "annotation-xml":
		return foreignIntegration, true
	}
	return 0, false
}

func (f *flatHTMLWriter) inForeign() bool {
	n := len(f.foreignStack)
	return n > 0 && f.foreignStack[n-1].kind != foreignIntegration
}

func (f *flatHTMLWriter) inSVG() bool {
	n := len(f.foreignStack)
	return n > 0 && f.foreignStack[n-1].kind == foreignSVG
}

func (f *flatHTMLWriter) pushForeign(k foreignKind) {
	f.foreignStack = append(f.foreignStack, foreignEntry{kind: k})
	f.foreignCounts[k]++
}

func (f *flatHTMLWriter) popForeignTop() foreignEntry {
	top := f.foreignStack[len(f.foreignStack)-1]
	f.foreignStack = f.foreignStack[:len(f.foreignStack)-1]
	f.foreignCounts[top.kind]--
	return top
}

func (f *flatHTMLWriter) popForeignTo(targetLen int) {
	for len(f.foreignStack) > targetLen {
		f.popForeignTop()
	}
}

func (f *flatHTMLWriter) popForeignBreakout(minLen int) {
	for len(f.foreignStack) > minLen && f.foreignStack[len(f.foreignStack)-1].kind != foreignIntegration {
		f.popForeignTop()
	}
}

func (f *flatHTMLWriter) updateForeignStart(tag string, selfClose bool, minLen int) {
	if !selfClose {
		switch tag {
		case "svg":
			f.pushForeign(foreignSVG)
			return
		case "math":
			f.pushForeign(foreignMath)
			return
		case "foreignobject", "desc", "annotation-xml":
			if f.inForeign() {
				f.pushForeign(foreignIntegration)
				return
			}
		}
	}
	if f.inForeign() && isHTMLForeignBreakout(tag) {
		f.popForeignBreakout(minLen)
	}
}

func (f *flatHTMLWriter) updateForeignEnd(tag string, skipping bool) {
	kind, ok := foreignTagKind(tag)
	if !ok {
		return
	}
	minLen, minCount := 0, 0
	if skipping {
		minLen = f.savedForeignLen
		minCount = f.savedForeignCounts[kind]
	}
	if f.foreignCounts[kind] <= minCount {
		return
	}
	for len(f.foreignStack) > minLen {
		top := f.popForeignTop()
		if !skipping && top.kind == foreignSVG && !top.hasText && top.title != "" {
			f.emitInlineText(top.title)
		}
		if top.kind == kind {
			return
		}
	}
}

func (f *flatHTMLWriter) emitInlineText(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	f.writeFlatSpace()
	f.run.WriteString(nethtml.EscapeString(text))
	f.writeFlatSpace()
	f.afterAnchor = false
}

func (f *flatHTMLWriter) writeFlatSpace() {
	s := f.run.String()
	if len(s) > 0 && s[len(s)-1] != ' ' {
		f.run.WriteByte(' ')
	}
}

func isTableSectionTag(tag string) bool {
	return tag == "thead" || tag == "tbody" || tag == "tfoot"
}

func isTableInnerTag(tag string) bool {
	switch tag {
	case "caption", "colgroup", "thead", "tbody", "tfoot", "tr", "td", "th":
		return true
	}
	return false
}

func closesParagraphTag(tag string) bool {
	if blockTagSet[tag] {
		return true
	}
	switch tag {
	case "p", "h1", "h2", "h3", "h4", "h5", "h6",
		"ul", "ol", "menu", "li", "dl", "dt", "dd",
		"pre", "table", "hr",
		"caption", "thead", "tbody", "tfoot", "tr", "td", "th":
		return true
	}
	return false
}

func closesParagraphEndTag(tag string) bool {
	if tag == "textarea" || tag == "iframe" || tag == "xmp" {
		return false
	}
	return isFlatBlockTag(tag)
}

func closesImpliedSkipEnd(skipTag, tag string) bool {
	if skipTag == "p" {
		return closesParagraphEndTag(tag)
	}
	if tag == skipTag {
		return true
	}
	switch skipTag {
	case "option":
		return tag == "optgroup"
	case "tr":
		return isTableSectionTag(tag)
	case "td", "th":
		return tag == "tr" || isTableSectionTag(tag)
	}
	return false
}

func (f *flatHTMLWriter) handleStart(tt nethtml.TokenType, tag string, attrs []nethtml.Attribute) {
	selfClose := f.isFlatSelfClose(tt, tag)
	if f.skipDepth > 0 {
		if !f.handleSkipStart(tag, selfClose) {
			return
		}
		selfClose = f.isFlatSelfClose(tt, tag)
	}
	if f.inForeign() && isHTMLForeignBreakout(tag) {
		f.popForeignBreakout(0)
	}
	if isFlatSkipStart(tag, attrs) {
		if !selfClose {
			f.startSkip(tag)
			f.updateForeignStart(tag, false, f.savedForeignLen)
		}
		return
	}
	if f.handleVisibleForeignTag(tag, attrs, selfClose) {
		return
	}
	f.updateForeignStart(tag, selfClose, 0)
	if tag == "option" || (tag == "a" && f.afterAnchor) {
		f.writeFlatSpace()
	}
	f.afterAnchor = false
	if tag == "li" {
		f.flushRun()
		f.runIsItem = true
	} else if isFlatBlockTag(tag) {
		f.flushRun()
	}
}

func (f *flatHTMLWriter) handleVisibleForeignTag(tag string, attrs []nethtml.Attribute, selfClose bool) bool {
	if tag == "img" {
		if alt, ok := attrVal(attrs, "alt"); ok {
			f.emitInlineText(alt)
		}
		return true
	}
	if !f.inSVG() {
		return false
	}
	if tag == "title" {
		if !selfClose {
			f.capturingSVGTitle = true
			f.svgTitleBuf.Reset()
		}
		return true
	}
	if tag == "text" {
		f.foreignStack[len(f.foreignStack)-1].hasText = true
	}
	return false
}

func (f *flatHTMLWriter) handleSkipStart(tag string, selfClose bool) bool {
	if f.skipTemplateDepth > 0 {
		if !selfClose && tag == "template" {
			f.skipTemplateDepth++
		}
		return false
	}
	if !selfClose && tag == "template" && f.skipTag != "template" {
		f.skipTemplateDepth = 1
		return false
	}
	if isImpliedSkipTag(f.skipTag) {
		if f.skipContainerDepth == 0 && closesImpliedSkipStart(f.skipTag, tag) {
			f.endSkip()
			return true
		}
		if !selfClose && isSkipContainer(f.skipTag, tag) {
			f.skipContainerDepth++
		}
	} else if !selfClose && tag == f.skipTag {
		f.skipDepth++
	}
	f.updateForeignStart(tag, selfClose, f.savedForeignLen)
	return false
}

func (f *flatHTMLWriter) finishSVGTitle() {
	f.capturingSVGTitle = false
	title := strings.TrimSpace(f.svgTitleBuf.String())
	f.svgTitleBuf.Reset()
	if title == "" || !f.inSVG() {
		return
	}
	top := &f.foreignStack[len(f.foreignStack)-1]
	if top.title != "" {
		top.title += " "
	}
	top.title += title
}

func (f *flatHTMLWriter) handleEnd(tag string) {
	if f.skipDepth > 0 {
		if !f.handleSkipEnd(tag) {
			return
		}
	} else {
		if f.capturingSVGTitle && tag == "title" {
			f.finishSVGTitle()
			return
		}
		f.updateForeignEnd(tag, false)
	}
	if isFlatBlockTag(tag) {
		f.flushRun()
		if tag == "li" || tag == "ul" || tag == "ol" || tag == "menu" {
			f.runIsItem = false
		}
		f.afterAnchor = false
		return
	}
	if tag == "a" {
		f.afterAnchor = true
		return
	}
	if runEnds[tag] {
		f.writeFlatSpace()
	}
}

func (f *flatHTMLWriter) handleSkipEnd(tag string) bool {
	if f.skipTemplateDepth > 0 {
		if tag == "template" {
			f.skipTemplateDepth--
		}
		return false
	}
	f.updateForeignEnd(tag, true)
	if !isImpliedSkipTag(f.skipTag) {
		if tag == f.skipTag {
			f.skipDepth--
			if f.skipDepth == 0 {
				f.endSkip()
			}
		}
		return false
	}
	if isSkipContainer(f.skipTag, tag) {
		if f.skipContainerDepth == 0 {
			f.endSkip()
			return true
		}
		f.skipContainerDepth--
		return false
	}
	if f.skipContainerDepth == 0 && closesImpliedSkipEnd(f.skipTag, tag) {
		wasP := f.skipTag == "p"
		f.endSkip()
		return wasP
	}
	return false
}

func isImpliedSkipTag(tag string) bool {
	switch tag {
	case "li", "p", "dt", "dd", "option", "optgroup", "caption", "tr", "td", "th", "thead", "tbody", "tfoot":
		return true
	}
	return false
}

func isSkipContainer(skipTag, tag string) bool {
	switch skipTag {
	case "p":
		return tag == "object" || tag == "button"
	case "li":
		return tag == "ul" || tag == "ol" || tag == "menu" || tag == "table"
	case "dt", "dd":
		return tag == "dl" || tag == "table"
	case "caption", "tr", "td", "th", "thead", "tbody", "tfoot":
		return tag == "table"
	case "option", "optgroup":
		return tag == "select"
	}
	return false
}

func closesImpliedSkipStart(skipTag, tag string) bool {
	switch skipTag {
	case "p":
		return closesParagraphTag(tag)
	case "li", "optgroup":
		return tag == skipTag
	case "option":
		return tag == "option" || tag == "optgroup"
	case "dt", "dd":
		return tag == "dt" || tag == "dd"
	case "caption":
		return isTableInnerTag(tag)
	case "thead", "tbody", "tfoot":
		return isTableSectionTag(tag)
	case "tr":
		return tag == "tr" || isTableSectionTag(tag)
	case "td", "th":
		return tag == "td" || tag == "th" || tag == "tr" || isTableSectionTag(tag)
	}
	return false
}

func isFlatSkipStart(tag string, attrs []nethtml.Attribute) bool {
	if tag == "script" || tag == "style" || tag == "template" || tag == "noscript" {
		return true
	}
	return isHiddenChrome(attrs)
}

func isFlatBlockTag(tag string) bool {
	if isBlockBoundary(tag) {
		return true
	}
	switch tag {
	case "caption", "thead", "tbody", "tfoot", "summary", "textarea", "iframe", "xmp":
		return true
	}
	return false
}

func (f *flatHTMLWriter) isFlatSelfClose(tt nethtml.TokenType, tag string) bool {
	if isVoidHTMLTag(tag) {
		return true
	}
	if tt != nethtml.SelfClosingTagToken {
		return false
	}
	if tag == "svg" || tag == "math" {
		return true
	}
	return f.inForeign() && !isFlatBlockTag(tag) && !isHTMLForeignBreakout(tag)
}

func isHTMLForeignBreakout(tag string) bool {
	switch tag {
	case "b", "big", "blockquote", "body", "br", "center",
		"code", "dd", "div", "dl", "dt", "em", "embed",
		"h1", "h2", "h3", "h4", "h5", "h6", "head",
		"hr", "i", "img", "li", "listing", "menu", "meta",
		"nobr", "noscript", "ol", "p", "pre", "ruby", "s",
		"small", "span", "strike", "strong", "sub", "sup",
		"table", "template", "tt", "u", "ul", "var":
		return true
	}
	return false
}

func isVoidHTMLTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}
