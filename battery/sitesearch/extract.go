package sitesearch

import (
	"bytes"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Page is one searchable document: a rendered route, or an entry a Source
// adds that no route renders.
type Page struct {
	// URL is the root-relative path the result links to ("/docs/forms").
	URL string
	// Title is the page's name in results.
	Title string
	// Group labels the result's kind ("Docs", "Components"); see
	// Config.Groups.
	Group string
	// Sections are the page's parts in document order.
	Sections []Section
}

// Section is one part of a Page.
type Section struct {
	// ID is the heading's fragment id, without the #; empty for the opening
	// and for a heading without one.
	ID string
	// Heading is the heading's text; empty for the opening.
	Heading string
	// Text is the section's body text, whitespace collapsed.
	Text string
}

var skipTags = map[atom.Atom]bool{
	atom.Nav: true, atom.Aside: true, atom.Footer: true,
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Dialog: true, atom.Svg: true, atom.Button: true, atom.Select: true,
	atom.Textarea: true, atom.Input: true, atom.Object: true, atom.Iframe: true,
}

var blockTags = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Li: true, atom.Ul: true, atom.Ol: true,
	atom.Dl: true, atom.Dt: true, atom.Dd: true, atom.Pre: true, atom.Blockquote: true,
	atom.Table: true, atom.Tr: true, atom.Td: true, atom.Th: true, atom.Section: true,
	atom.Article: true, atom.Figure: true, atom.Figcaption: true, atom.Br: true,
	atom.Hr: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
	atom.H5: true, atom.H6: true, atom.Summary: true, atom.Details: true,
	atom.Address: true, atom.Fieldset: true, atom.Form: true, atom.Legend: true,
	atom.Caption: true, atom.Hgroup: true, atom.Main: true, atom.Header: true,
	atom.Menu: true, atom.Thead: true, atom.Tbody: true, atom.Tfoot: true,
}

var voidTags = map[atom.Atom]bool{
	atom.Area: true, atom.Base: true, atom.Br: true, atom.Col: true,
	atom.Embed: true, atom.Hr: true, atom.Img: true, atom.Input: true,
	atom.Link: true, atom.Meta: true, atom.Param: true, atom.Source: true,
	atom.Track: true, atom.Wbr: true,
}

// IgnoreAttr marks an element whose text stays out of the index, the way
// <nav> and <aside> do: a live demo, a changelog widget, sample output.
const IgnoreAttr = "data-search-ignore"

const pageMetaAttr = "data-cui-page-meta"

// Extract reads a rendered HTML page into a Page for url.
func Extract(url string, r io.Reader) (Page, bool, error) {
	return extractStream(url, r, false)
}

func extractHosted(url string, r io.Reader) (Page, bool, error) {
	return extractStream(url, r, true)
}

type collapsedBuf struct {
	b         strings.Builder
	hasText   bool
	needSpace bool
}

func (c *collapsedBuf) reset() {
	c.b.Reset()
	c.hasText = false
	c.needSpace = false
}

func (c *collapsedBuf) sep() {
	if c.hasText {
		c.needSpace = true
	}
}

func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func (c *collapsedBuf) writeChunk(chunk []byte) {
	if c.needSpace {
		c.b.WriteByte(' ')
		c.needSpace = false
	}
	c.b.Write(chunk)
	c.hasText = true
}

func (c *collapsedBuf) writeBytes(p []byte) {
	for i := 0; i < len(p); {
		if b := p[i]; b < utf8.RuneSelf {
			if isASCIISpace(b) {
				c.sep()
				i++
				continue
			}
			start := i
			for i++; i < len(p) && p[i] < utf8.RuneSelf && p[i] > ' '; i++ {
			}
			c.writeChunk(p[start:i])
			continue
		}
		r, size := utf8.DecodeRune(p[i:])
		if unicode.IsSpace(r) {
			c.sep()
		} else {
			c.writeChunk(p[i : i+size])
		}
		i += size
	}
}

func (c *collapsedBuf) take() string {
	s := c.b.String()
	c.reset()
	return s
}

type elemFrame struct {
	tag       atom.Atom
	customTag string
	skip      bool
	ignored   bool
	isHead    bool
	isMain    bool
	isTitle   bool
	isHeading atom.Atom
	bodyHdr   bool
	block     bool
}

type tagAttrs struct {
	skip        bool
	ignored     bool
	isMainRole  bool
	hasPageMeta bool
	id          string
	metaRobots  bool
	metaNoindex bool
}

func (a *tagAttrs) applyAttr(tag atom.Atom, k, v []byte, metaNameRobots *bool, metaContent *[]byte) {
	switch string(k) {
	case IgnoreAttr:
		a.ignored = true
		a.skip = true
	case "hidden", "inert", "popover":
		a.skip = true
	case "aria-hidden":
		if string(v) == "true" {
			a.skip = true
		}
	case "role":
		a.applyRoleAttr(string(v))
	case "id":
		if tag == atom.H2 || tag == atom.H3 {
			a.id = string(v)
		}
	case pageMetaAttr:
		if tag == atom.Meta {
			a.hasPageMeta = true
		}
	case "name":
		if tag == atom.Meta && bytes.EqualFold(v, []byte("robots")) {
			*metaNameRobots = true
		}
	case "content":
		if tag == atom.Meta {
			*metaContent = append((*metaContent)[:0], v...)
		}
	}
}

func (a *tagAttrs) applyRoleAttr(role string) {
	switch role {
	case "dialog", "alertdialog", "navigation":
		a.skip = true
	case "main":
		a.isMainRole = true
	}
}

func readTagAttrs(z *html.Tokenizer, tag atom.Atom, hasAttr bool) tagAttrs {
	var a tagAttrs
	a.ignored = tag == atom.Template
	a.skip = skipTags[tag]
	var metaNameRobots bool
	var metaContent []byte
	for hasAttr {
		var k, v []byte
		k, v, hasAttr = z.TagAttr()
		a.applyAttr(tag, k, v, &metaNameRobots, &metaContent)
	}
	if metaNameRobots {
		a.metaRobots = true
		a.metaNoindex = robotsNoindex(string(metaContent))
	}
	return a
}

type streamExtractor struct {
	hosted      bool
	page        Page
	body        collapsedBuf
	heading     collapsedBuf
	docTitle    collapsedBuf
	hasTitle    bool
	inTitle     bool
	hasMain     bool
	inMain      bool
	mainDone    bool
	noindex     bool
	skipDepth   int
	ignoreDepth int
	headDepth   int
	bodyHdrSkip int
	headingKind atom.Atom
	captureHead bool
	stack       []elemFrame
}

func extractStream(url string, r io.Reader, hosted bool) (Page, bool, error) {
	z := html.NewTokenizer(r)
	x := streamExtractor{
		hosted: hosted,
		page:   Page{URL: url, Sections: []Section{{}}},
		stack:  make([]elemFrame, 0, 32),
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if err := z.Err(); err != nil && err != io.EOF {
				return Page{}, false, err
			}
			return x.finish(), !x.noindex, nil
		case html.StartTagToken:
			x.onStart(z, false)
			if x.noindex {
				return Page{}, false, nil
			}
		case html.SelfClosingTagToken:
			x.onStart(z, true)
			if x.noindex {
				return Page{}, false, nil
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			x.onEnd(atom.Lookup(name), name)
		case html.TextToken:
			x.onText(z.Text())
		}
	}
}

func (x *streamExtractor) finish() Page {
	for len(x.stack) > 0 {
		x.popFrame()
	}
	x.flushSection()
	if x.page.Title == "" && x.hasTitle {
		x.page.Title = x.docTitle.take()
	}
	return x.page
}

func (x *streamExtractor) recording() bool {
	if x.mainDone || x.skipDepth > 0 {
		return false
	}
	if x.hasMain {
		return x.inMain
	}
	return x.headDepth == 0 && x.bodyHdrSkip == 0
}

func (x *streamExtractor) flushSection() {
	if !x.body.hasText {
		return
	}
	last := &x.page.Sections[len(x.page.Sections)-1]
	txt := x.body.take()
	if last.Text == "" {
		last.Text = txt
	} else {
		last.Text += " " + txt
	}
}

func (x *streamExtractor) onStart(z *html.Tokenizer, selfClosing bool) {
	name, hasAttr := z.TagName()
	tag := atom.Lookup(name)
	a := readTagAttrs(z, tag, hasAttr)

	if tag == atom.Meta {
		if a.metaRobots && a.metaNoindex && x.ignoreDepth == 0 && (!x.hosted || a.hasPageMeta || x.headDepth == 0) {
			x.noindex = true
		}
		return
	}
	if selfClosing || voidTags[tag] {
		if blockTags[tag] {
			x.writeBlockSep()
		}
		return
	}
	if tag == atom.Body && x.headDepth > 0 {
		x.onEnd(atom.Head, nil)
	}
	x.closeImplicit(tag)
	x.pushElemFrame(tag, name, a)
}

func (x *streamExtractor) pushElemFrame(tag atom.Atom, name []byte, a tagAttrs) {
	frame := elemFrame{
		tag:     tag,
		skip:    a.skip,
		ignored: a.ignored,
		isHead:  tag == atom.Head,
		block:   blockTags[tag],
	}
	if tag == 0 {
		frame.customTag = string(name)
	}
	if tag == atom.Title && !x.hasTitle && !x.inTitle {
		frame.isTitle = true
		x.inTitle = true
	}
	if !x.hasMain && x.skipDepth == 0 && !a.skip && (tag == atom.Main || a.isMainRole) {
		x.hasMain = true
		x.inMain = true
		frame.isMain = true
		x.resetToMain()
	}
	if !x.hasMain && x.headDepth == 0 && tag == atom.Header {
		frame.bodyHdr = true
		x.bodyHdrSkip++
	}
	x.applyFrameDepths(&frame, tag, a.id)
	x.stack = append(x.stack, frame)
}

func (x *streamExtractor) applyFrameDepths(frame *elemFrame, tag atom.Atom, id string) {
	if frame.isHead {
		x.headDepth++
	}
	if frame.ignored {
		x.ignoreDepth++
	}
	if frame.skip {
		x.skipDepth++
	} else if !frame.isMain && !frame.bodyHdr {
		x.enterContentTag(frame, tag, id)
	}
}

func (x *streamExtractor) resetToMain() {
	x.page.Title = ""
	x.page.Sections = x.page.Sections[:1]
	x.page.Sections[0] = Section{}
	x.body.reset()
	x.heading.reset()
	x.headingKind = 0
	x.captureHead = false
}

func (x *streamExtractor) enterContentTag(frame *elemFrame, tag atom.Atom, id string) {
	if !x.recording() {
		return
	}
	if x.headingKind != 0 {
		if frame.block && x.captureHead {
			x.heading.sep()
		}
		return
	}
	switch tag {
	case atom.H1:
		frame.isHeading = atom.H1
		x.headingKind = atom.H1
		x.captureHead = x.page.Title == ""
		x.heading.reset()
	case atom.H2, atom.H3:
		x.flushSection()
		x.page.Sections = append(x.page.Sections, Section{ID: id})
		frame.isHeading = tag
		x.headingKind = tag
		x.captureHead = true
		x.heading.reset()
	default:
		if frame.block {
			x.body.sep()
		}
	}
}

func (x *streamExtractor) closeImplicit(tag atom.Atom) {
	if len(x.stack) == 0 {
		return
	}
	top := x.stack[len(x.stack)-1].tag
	switch {
	case top == atom.P && blockTags[tag]:
		x.popFrame()
	case isHeadingTag(top) && isHeadingTag(tag):
		x.popFrame()
	}
}

func isHeadingTag(t atom.Atom) bool {
	return t == atom.H1 || t == atom.H2 || t == atom.H3 || t == atom.H4 || t == atom.H5 || t == atom.H6
}

func (x *streamExtractor) onEnd(tag atom.Atom, rawName []byte) {
	idx := -1
	for i := len(x.stack) - 1; i >= 0; i-- {
		f := x.stack[i]
		if tag != 0 && f.tag == tag {
			idx = i
			break
		}
		if tag == 0 && f.tag == 0 && f.customTag == string(rawName) {
			idx = i
			break
		}
		if f.isMain || f.tag == atom.Body {
			break
		}
	}
	if idx < 0 {
		return
	}
	for len(x.stack) > idx {
		x.popFrame()
	}
}

func (x *streamExtractor) popFrame() {
	f := x.stack[len(x.stack)-1]
	x.stack = x.stack[:len(x.stack)-1]
	if f.isHeading != 0 {
		if x.captureHead {
			txt := x.heading.take()
			if f.isHeading == atom.H1 {
				x.page.Title = txt
			} else {
				x.page.Sections[len(x.page.Sections)-1].Heading = txt
			}
		}
		x.headingKind = 0
		x.captureHead = false
	} else if !f.skip && f.block {
		x.writeBlockSep()
	}
	if f.skip {
		x.skipDepth--
	}
	if f.ignored {
		x.ignoreDepth--
	}
	if f.isHead {
		x.headDepth--
	}
	if f.bodyHdr {
		x.bodyHdrSkip--
	}
	if f.isTitle {
		x.inTitle = false
		x.hasTitle = true
	}
	if f.isMain {
		x.inMain = false
		x.mainDone = true
	}
}

func (x *streamExtractor) writeBlockSep() {
	if !x.recording() {
		return
	}
	if x.headingKind != 0 {
		if x.captureHead {
			x.heading.sep()
		}
		return
	}
	x.body.sep()
}

func (x *streamExtractor) onText(text []byte) {
	if x.inTitle {
		x.docTitle.writeBytes(text)
		return
	}
	if !x.recording() {
		return
	}
	if x.headingKind != 0 {
		if x.captureHead {
			x.heading.writeBytes(text)
		}
		return
	}
	x.body.writeBytes(text)
}

func robotsNoindex(content string) bool {
	for d := range strings.SplitSeq(content, ",") {
		switch asciicase.Lower(strings.TrimSpace(d)) {
		case "noindex", "none":
			return true
		}
	}
	return false
}
