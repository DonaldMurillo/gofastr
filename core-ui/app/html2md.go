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
)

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
	ctx := &nethtml.Node{Type: nethtml.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := nethtml.ParseFragmentWithOptions(strings.NewReader(s), ctx, nethtml.ParseOptionEnableScripting(false))
	if err != nil {
		return htmlToMarkdownStreaming(s)
	}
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
	if w.escMode == escapeCell {
		flat := strings.ReplaceAll(textWS.Replace(strings.TrimRight(code, "\r\n")), "|", `\|`)
		w.b.WriteString(mdCodeSpan(flat))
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
	switch w.escMode {
	case escapeLink:
		content = mdLinkTextEscaper.Replace(content)
	case escapeCell:
		content = strings.ReplaceAll(content, "|", `\|`)
	}
	w.out().WriteString(mdCodeSpan(content))
}

func (w *mdWriter) writeHeading(n *nethtml.Node, level int) {
	w.breakBoundary()
	w.itemLead = false
	w.listClosed = false
	mode := escapeInline
	if w.escMode == escapeCell || w.escMode == escapeLink {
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
	if w.escMode == escapeCell {
		mode = escapeCell
	}
	text, sub := w.renderSubtreeMeta(n, hasBlocks || w.oneLine, mode)
	w.applySubtreeTextMeta(&sub)
	dest := mdLinkDest(href)
	if w.escMode == escapeCell {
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
	if w.escMode == escapeCell {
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
	case escapeCell:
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
		if c.Type != nethtml.ElementNode {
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
		if s.Type == nethtml.TextNode && strings.TrimSpace(s.Data) == "" {
			continue
		}
		if s.Type == nethtml.ElementNode && !isHiddenChrome(s.Attr) {
			return strings.ToLower(s.Data)
		}
		return ""
	}
	return ""
}

func prevVisibleElement(n *nethtml.Node) string {
	for s := n.PrevSibling; s != nil; s = s.PrevSibling {
		if s.Type == nethtml.TextNode && strings.TrimSpace(s.Data) == "" {
			continue
		}
		if s.Type == nethtml.ElementNode && !isHiddenChrome(s.Attr) {
			return strings.ToLower(s.Data)
		}
		return ""
	}
	return ""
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

type streamLink struct {
	href  string
	open  int
	start int
}

type streamTable struct {
	open        int
	firstRow    bool
	rowOpen     int
	rowCells    int
	cellOpen    int
	cellStart   int
	captionOpen int
}

type streamMD struct {
	w              mdWriter
	open           []string
	skipAt         int
	noscriptAt     int
	inNoscriptBody bool
	preAt          int
	preBuf         strings.Builder
	preHasCode     bool
	preHasCodeLine bool
	codeAt         int
	codeBuf        strings.Builder
	links          []streamLink
	tables         []streamTable
	afterDT        bool
}

// htmlToMarkdownStreaming is a linear O(n) fallback used only when
// nethtml.ParseFragmentWithOptions refuses a document deeper than x/net/html's
// 512-node nesting cap (for example, deeply nested lists).
func htmlToMarkdownStreaming(s string) string {
	z := nethtml.NewTokenizer(strings.NewReader(s))
	var fences []string
	st := streamMD{
		w:          mdWriter{fences: &fences, lastRune: ' '},
		skipAt:     -1,
		noscriptAt: -1,
		preAt:      -1,
		codeAt:     -1,
	}
	st.w.b.Grow(len(s))
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			st.open = st.open[:0]
			st.syncClosed()
			st.flushAfterDT()
			st.w.releasePending(false)
			out := collapseWhitespace(st.w.b.String())
			if len(fences) > 0 {
				out = restoreFencesLinear(out, fences)
			}
			return strings.TrimSpace(out)
		}
		st.handleToken(tt, z)
	}
}

func (st *streamMD) skipping() bool {
	return st.skipAt >= 0
}

func (st *streamMD) curLen() int {
	return st.w.b.Len() + st.w.held.Len()
}

func (st *streamMD) curTable() *streamTable {
	if len(st.tables) == 0 {
		return nil
	}
	return &st.tables[len(st.tables)-1]
}

func (st *streamMD) inCell() bool {
	tbl := st.curTable()
	return tbl != nil && tbl.cellOpen >= 0
}

func (st *streamMD) inCaption() bool {
	tbl := st.curTable()
	return tbl != nil && tbl.captionOpen >= 0
}

func (st *streamMD) syncSkip() {
	if st.skipAt >= len(st.open) {
		st.skipAt = -1
	}
	if st.noscriptAt >= len(st.open) {
		st.noscriptAt = -1
	}
}

func (st *streamMD) syncClosed() {
	st.syncSkip()
	st.syncPre()
	st.syncCode()
	st.closeLinks()
	st.syncTables()
}

func (st *streamMD) syncPre() {
	if st.preAt < 0 || st.preAt < len(st.open) {
		return
	}
	code := trimPreNewline(scrubControls(st.preBuf.String()))
	hasCode := st.preHasCode
	hasLine := st.preHasCodeLine
	st.preAt = -1
	st.preBuf.Reset()
	st.preHasCode = false
	st.preHasCodeLine = false
	st.w.breakBoundary()
	if st.w.oneLine {
		flat := textWS.Replace(strings.TrimRight(code, "\r\n"))
		switch st.w.escMode {
		case escapeCell:
			flat = strings.ReplaceAll(flat, "|", `\|`)
		case escapeLink:
			flat = mdLinkTextEscaper.Replace(flat)
		}
		st.w.b.WriteString(mdCodeSpan(flat))
		return
	}
	if hasCode || hasLine || strings.Contains(strings.TrimRight(code, "\r\n"), "\n") {
		st.w.emitFenced(code)
		return
	}
	st.w.writeTextNode(&nethtml.Node{Type: nethtml.TextNode, Data: code})
	st.w.breakBoundary()
}

func (st *streamMD) syncCode() {
	if st.codeAt < 0 || st.codeAt < len(st.open) {
		return
	}
	content := textWS.Replace(scrubControls(st.codeBuf.String()))
	st.codeAt = -1
	st.codeBuf.Reset()
	st.w.noteText(content)
	switch st.w.escMode {
	case escapeLink:
		content = mdLinkTextEscaper.Replace(content)
	case escapeCell:
		content = strings.ReplaceAll(content, "|", `\|`)
	}
	st.w.out().WriteString(mdCodeSpan(content))
}

func (st *streamMD) syncEscMode() {
	inCell := st.inCell()
	inLink := len(st.links) > 0
	st.w.oneLine = inCell || inLink
	switch {
	case inCell:
		st.w.escMode = escapeCell
	case inLink:
		st.w.escMode = escapeLink
	default:
		st.w.escMode = escapeNormal
	}
}

func (st *streamMD) closeLinks() {
	closed := false
	for n := len(st.links); n > 0 && st.links[n-1].open >= len(st.open); n = len(st.links) {
		href := st.links[n-1].href
		st.links = st.links[:n-1]
		out := st.w.out()
		out.WriteString("](")
		out.WriteString(href)
		out.WriteByte(')')
		closed = true
	}
	st.syncEscMode()
	if closed {
		st.w.afterLink = true
	}
}

func (st *streamMD) syncTables() {
	for len(st.tables) > 0 {
		tbl := &st.tables[len(st.tables)-1]
		st.syncTableInner(tbl)
		if tbl.open < len(st.open) {
			break
		}
		st.w.breakBoundary()
		st.tables = st.tables[:len(st.tables)-1]
		st.w.b.WriteByte('\n')
	}
	st.syncEscMode()
}

func (st *streamMD) syncTableInner(tbl *streamTable) {
	if tbl.captionOpen >= 0 && tbl.captionOpen >= len(st.open) {
		st.w.breakBoundary()
		tbl.captionOpen = -1
		st.w.b.WriteString("\n\n")
	}
	if tbl.cellOpen >= 0 && tbl.cellOpen >= len(st.open) {
		st.w.breakBoundary()
		if st.w.b.Len() > tbl.cellStart && hasTrailingSpace(&st.w.b) {
			st.w.b.WriteString("| ")
		} else {
			st.w.b.WriteString(" | ")
		}
		tbl.cellOpen = -1
	}
	st.syncTableRow(tbl)
}

func (st *streamMD) syncTableRow(tbl *streamTable) {
	if tbl.rowOpen < 0 || tbl.rowOpen < len(st.open) {
		return
	}
	st.w.breakBoundary()
	tbl.rowOpen = -1
	if tbl.rowCells == 0 {
		return
	}
	st.w.b.WriteByte('\n')
	if tbl.firstRow {
		for range tbl.rowCells {
			st.w.b.WriteString("| --- ")
		}
		st.w.b.WriteString("|\n")
		tbl.firstRow = false
	}
	tbl.rowCells = 0
}

func (st *streamMD) flushAfterDT() {
	if !st.afterDT {
		return
	}
	st.afterDT = false
	st.w.breakBoundary()
	st.w.b.WriteByte('\n')
}

func (st *streamMD) closeUntil(tag string) bool {
	for i := len(st.open) - 1; i >= 0; i-- {
		if st.open[i] == tag {
			st.open = st.open[:i]
			st.syncClosed()
			return true
		}
	}
	return false
}

func (st *streamMD) closeUntilScoped(stopA, stopB, matchA, matchB string) {
	for i := len(st.open) - 1; i >= 0; i-- {
		cur := st.open[i]
		if cur == stopA || (stopB != "" && cur == stopB) {
			return
		}
		if cur == matchA || cur == matchB {
			st.open = st.open[:i]
			st.syncClosed()
			return
		}
	}
}

func (st *streamMD) closeImplied(tag string) {
	switch tag {
	case "td", "th":
		st.closeUntilScoped("tr", "table", "td", "th")
	case "dt", "dd":
		st.closeUntilScoped("dl", "", "dt", "dd")
	case "tr":
		st.closeUntilScoped("table", "", "tr", "tr")
	case "option":
		wasSkipping := st.skipping()
		if st.closeUntil("option") && !wasSkipping {
			st.w.startPendingSpace()
		}
	case "p", "li", "h1", "h2", "h3", "h4", "h5", "h6":
		st.closeUntil(tag)
	}
}

func (st *streamMD) pushOpen(tag string, tt nethtml.TokenType) {
	if (tt == nethtml.StartTagToken || tt == nethtml.SelfClosingTagToken) && !isVoidHTMLTag(tag) {
		st.open = append(st.open, tag)
	}
}

func (st *streamMD) handleToken(tt nethtml.TokenType, z *nethtml.Tokenizer) {
	switch tt {
	case nethtml.TextToken:
		st.handleText(z.Token().Data)
	case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
		st.handleStart(tt, z.Token())
	case nethtml.EndTagToken:
		st.handleEndToken(strings.ToLower(z.Token().Data))
	}
}

func (st *streamMD) streamNoscript(raw string) {
	prev := st.noscriptAt
	st.noscriptAt = -1
	st.inNoscriptBody = true
	sub := nethtml.NewTokenizer(strings.NewReader(raw))
	for {
		tt := sub.Next()
		if tt == nethtml.ErrorToken {
			break
		}
		st.handleToken(tt, sub)
	}
	st.inNoscriptBody = false
	st.noscriptAt = prev
}

func (st *streamMD) handleText(data string) {
	if st.skipping() {
		return
	}
	if st.preAt >= 0 {
		st.preBuf.WriteString(data)
		return
	}
	if st.codeAt >= 0 {
		st.codeBuf.WriteString(data)
		return
	}
	if st.noscriptAt >= 0 {
		st.streamNoscript(data)
		return
	}
	if st.skipInterTagWhitespace(data) {
		return
	}
	st.flushAfterDT()
	st.w.writeTextNode(&nethtml.Node{Type: nethtml.TextNode, Data: data})
}

func (st *streamMD) skipInterTagWhitespace(data string) bool {
	if strings.TrimSpace(data) != "" {
		return false
	}
	if st.afterDT {
		return true
	}
	return len(st.tables) > 0 && !st.inCell() && !st.inCaption()
}

func (st *streamMD) handleEndToken(tag string) {
	wasSkipping := st.skipping()
	skipRoot := ""
	if wasSkipping {
		skipRoot = st.open[st.skipAt]
	}
	st.closeUntil(tag)
	if st.preAt >= 0 || st.codeAt >= 0 {
		return
	}
	if !wasSkipping || (!st.skipping() && tag != skipRoot) {
		st.handleEnd(tag)
	}
}

func isVoidHTMLTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func (st *streamMD) startSkip(tag string, tt nethtml.TokenType) {
	n := len(st.open)
	st.pushOpen(tag, tt)
	if len(st.open) > n {
		st.skipAt = len(st.open) - 1
	}
}

func (st *streamMD) handleBufferedStart(tag string, attrs []nethtml.Attribute) bool {
	if st.preAt >= 0 {
		if tag == "code" {
			if !st.preHasCode && strings.TrimSpace(st.preBuf.String()) == "" {
				st.preBuf.Reset()
			}
			st.preHasCode = true
		}
		//gofastr:allow(layerprefix) markdown converter detects kit code-block line spans when rendering page HTML to llm.md
		if tag == "span" && hasClassToken(attrs, "fui-code-block__line") {
			st.preHasCodeLine = true
		}
		return true
	}
	if st.codeAt >= 0 {
		return true
	}
	if tag == "pre" {
		st.w.breakBoundary()
		st.preAt = len(st.open) - 1
		st.preBuf.Reset()
		st.preHasCode = false
		st.preHasCodeLine = false
		return true
	}
	return false
}

func (st *streamMD) handleStart(tt nethtml.TokenType, tok nethtml.Token) {
	tag := strings.ToLower(tok.Data)
	if tt == nethtml.StartTagToken || tt == nethtml.SelfClosingTagToken {
		st.closeImplied(tag)
	}
	if st.skipping() {
		st.pushOpen(tag, tt)
		return
	}
	if tag == "script" || tag == "style" || isHiddenChrome(tok.Attr) {
		st.startSkip(tag, tt)
		return
	}
	st.pushOpen(tag, tt)
	if st.handleBufferedStart(tag, tok.Attr) {
		return
	}
	if tag == "noscript" && !st.inNoscriptBody {
		st.noscriptAt = len(st.open) - 1
		return
	}
	if tag != "dd" {
		st.flushAfterDT()
	}
	if st.handleInlineStart(tag, tok.Attr) {
		return
	}
	st.handleBlockStart(tag)
}

func (st *streamMD) handleInlineStart(tag string, attrs []nethtml.Attribute) bool {
	if tag == "a" {
		st.handleStreamLinkStart(attrs)
		return true
	}
	st.w.afterLink = false
	switch tag {
	case "img":
		st.handleStreamImage(attrs)
	case "strong", "b":
		st.w.out().WriteString("**")
	case "em", "i":
		st.w.out().WriteByte('*')
	case "code":
		st.codeAt = len(st.open) - 1
		st.codeBuf.Reset()
	case "cite":
		if !st.w.pendingSpace {
			st.w.pendingSpace = true
		}
	default:
		return false
	}
	return true
}

func (st *streamMD) handleStreamLinkStart(attrs []nethtml.Attribute) {
	if st.w.afterLink && !st.w.pendingSpace {
		st.w.out().WriteByte(' ')
	}
	st.w.afterLink = false
	href, ok := attrVal(attrs, "href")
	if !ok {
		return
	}
	dest := mdLinkDest(href)
	if st.inCell() {
		dest = strings.ReplaceAll(dest, "|", "%7C")
	}
	st.w.out().WriteByte('[')
	st.links = append(st.links, streamLink{href: dest, open: len(st.open) - 1, start: st.curLen()})
	st.syncEscMode()
}

func (st *streamMD) handleStreamImage(attrs []nethtml.Attribute) {
	alt, hasAlt := attrVal(attrs, "alt")
	src, hasSrc := attrVal(attrs, "src")
	if !hasAlt || !hasSrc {
		return
	}
	altMD := mdImageAlt(alt)
	dest := mdLinkDest(src)
	if st.inCell() {
		altMD = strings.ReplaceAll(altMD, "|", `\|`)
		dest = strings.ReplaceAll(dest, "|", "%7C")
	}
	out := st.w.out()
	out.WriteString("![")
	out.WriteString(altMD)
	out.WriteString("](")
	out.WriteString(dest)
	out.WriteByte(')')
}

func streamHeadingLevel(tag string) int {
	if len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6' {
		return int(tag[1] - '0')
	}
	return 0
}

func (st *streamMD) oneLineStart() int {
	if n := len(st.links); n > 0 {
		return st.links[n-1].start
	}
	if tbl := st.curTable(); tbl != nil && tbl.cellOpen >= 0 {
		return tbl.cellStart
	}
	return 0
}

func (st *streamMD) handleTableStart(tag string) bool {
	if tag == "table" {
		st.w.itemLead = false
		st.w.listClosed = false
		st.w.b.WriteByte('\n')
		st.tables = append(st.tables, streamTable{
			open:        len(st.open) - 1,
			firstRow:    true,
			rowOpen:     -1,
			cellOpen:    -1,
			captionOpen: -1,
		})
		return true
	}
	tbl := st.curTable()
	if tbl == nil {
		return false
	}
	switch tag {
	case "caption":
		tbl.captionOpen = len(st.open) - 1
	case "tr":
		tbl.rowOpen = len(st.open) - 1
		tbl.rowCells = 0
	case "td", "th":
		if tbl.rowCells == 0 {
			st.w.b.WriteString("| ")
		}
		tbl.rowCells++
		tbl.cellOpen = len(st.open) - 1
		tbl.cellStart = st.w.b.Len()
		st.w.stripLeadSpace = true
		st.syncEscMode()
	default:
		return false
	}
	return true
}

func (st *streamMD) handleBlockStart(tag string) {
	if isBlockBoundary(tag) {
		st.w.breakBoundary()
	}
	if st.w.oneLine {
		if isBlockBoundary(tag) && st.w.b.Len() > st.oneLineStart() {
			st.w.writeOneLineSep()
		}
		return
	}
	if st.handleTableStart(tag) {
		return
	}
	if level := streamHeadingLevel(tag); level > 0 {
		st.w.b.WriteByte('\n')
		for range level {
			st.w.b.WriteByte('#')
		}
		st.w.b.WriteByte(' ')
		return
	}
	st.handleFlowBlockStart(tag)
}

func (st *streamMD) handleFlowBlockStart(tag string) {
	switch tag {
	case "ul", "menu":
		st.w.open = append(st.w.open, openList{marker: "- "})
		st.w.listClosed = false
	case "ol":
		st.w.open = append(st.w.open, openList{marker: "1. "})
		st.w.listClosed = false
	case "li":
		st.w.writeListItemMarker()
	case "p":
		if !st.w.itemLead {
			st.w.b.WriteString("\n\n")
		}
	case "hr":
		st.w.b.WriteString("\n---\n")
	case "br", "dt":
		st.w.b.WriteByte('\n')
	case "dd":
		if st.afterDT {
			st.afterDT = false
			st.w.b.WriteString(": ")
			st.w.stripLeadSpace = true
		} else {
			st.w.b.WriteByte('\n')
		}
	default:
		if isBlockBoundary(tag) && !st.w.itemLead {
			st.w.b.WriteByte('\n')
		}
	}
}

func (st *streamMD) handleEnd(tag string) {
	switch tag {
	case "a":
		st.w.afterLink = true
	case "strong", "b":
		st.w.out().WriteString("**")
	case "em", "i":
		st.w.out().WriteByte('*')
	case "ul", "ol", "menu":
		st.w.breakBoundary()
		if len(st.w.open) > 0 {
			st.w.open = st.w.open[:len(st.w.open)-1]
		}
		st.w.listClosed = true
	case "li":
		st.w.breakBoundary()
		st.w.itemLead = false
	case "dt":
		st.w.breakBoundary()
		if !st.w.oneLine {
			st.afterDT = true
		}
	case "table":
		// Closed and emitted by syncTables during closeUntil.
	default:
		st.handleFlowEnd(tag)
	}
}

func (st *streamMD) handleFlowEnd(tag string) {
	if runEnds[tag] {
		st.w.startPendingSpace()
		return
	}
	if tag == "tr" || tag == "td" || tag == "th" || tag == "caption" {
		if len(st.tables) > 0 {
			return
		}
	}
	if !isBlockBoundary(tag) {
		return
	}
	st.w.breakBoundary()
	if !st.w.oneLine {
		st.flushAfterDT()
		st.w.b.WriteByte('\n')
	}
}
