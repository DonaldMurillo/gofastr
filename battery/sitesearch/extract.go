package sitesearch

import (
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

type openTag struct {
	a          atom.Atom
	name       string
	inHead     bool
	inTitle    bool
	ignored    bool
	skipped    bool
	headerSkip bool
	isMain     bool
	isHeading  bool
	isBlock    bool
}

type tagAttrs struct {
	id          string
	name        string
	content     string
	role        string
	skipped     bool
	ignored     bool
	hasPageMeta bool
}

func readTagAttrs(z *html.Tokenizer, a atom.Atom, hasAttr bool) tagAttrs {
	var out tagAttrs
	out.skipped = skipTags[a]
	out.ignored = a == atom.Template
	for hasAttr {
		var k, v []byte
		k, v, hasAttr = z.TagAttr()
		applyAttr(&out, k, v)
	}
	return out
}

func applyAttr(out *tagAttrs, k, v []byte) {
	switch string(k) {
	case "id":
		if out.id == "" {
			out.id = string(v)
		}
	case "name":
		if out.name == "" {
			out.name = string(v)
		}
	case "content":
		if out.content == "" {
			out.content = string(v)
		}
	case "hidden", "inert", "popover":
		out.skipped = true
	case IgnoreAttr:
		out.skipped = true
		out.ignored = true
	case "aria-hidden":
		if string(v) == "true" {
			out.skipped = true
		}
	case "role":
		if out.role == "" {
			out.role = string(v)
		}
		if out.role == "dialog" || out.role == "alertdialog" || out.role == "navigation" {
			out.skipped = true
		}
	case pageMetaAttr:
		out.hasPageMeta = true
	}
}

type streamExtractor struct {
	url    string
	hosted bool

	stack        []openTag
	headDepth    int
	titleDepth   int
	titleSeen    bool
	titleBuf     strings.Builder
	ignoredDepth int
	skipDepth    int
	headerDepth  int
	mainState    int // 0 = before main (collect body), 1 = inside main, 2 = after main

	bodyExt extractor
	mainExt extractor

	headingTag atom.Atom
	headingID  string
	headingBuf strings.Builder
}

func extractStream(url string, r io.Reader, hosted bool) (Page, bool, error) {
	s := streamExtractor{
		url:     url,
		hosted:  hosted,
		stack:   make([]openTag, 0, 32),
		bodyExt: extractor{page: Page{URL: url, Sections: []Section{{}}}},
		mainExt: extractor{page: Page{URL: url, Sections: []Section{{}}}},
	}
	z := html.NewTokenizer(r)
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != nil && err != io.EOF {
				return Page{}, false, err
			}
			return s.finish(), true, nil
		case html.TextToken:
			s.handleText(z.Text())
		case html.StartTagToken:
			if s.handleStartTag(z, false) {
				return Page{}, false, nil
			}
		case html.SelfClosingTagToken:
			if s.handleStartTag(z, true) {
				return Page{}, false, nil
			}
		case html.EndTagToken:
			rawName, _ := z.TagName()
			s.handleEndTag(rawName)
		}
	}
}

func (s *streamExtractor) activeExt() *extractor {
	if s.mainState == 1 {
		return &s.mainExt
	}
	if s.mainState == 0 && s.headDepth == 0 && s.headerDepth == 0 {
		return &s.bodyExt
	}
	return nil
}

func (s *streamExtractor) handleText(txt []byte) {
	if s.titleDepth > 0 {
		s.titleBuf.Write(txt)
		return
	}
	if s.skipDepth > 0 || s.mainState == 2 {
		return
	}
	if s.headingTag != 0 {
		s.headingBuf.Write(txt)
		return
	}
	if ext := s.activeExt(); ext != nil {
		ext.body.Write(txt)
	}
}

func (s *streamExtractor) handleStartTag(z *html.Tokenizer, selfClosing bool) (dropped bool) {
	rawName, hasAttr := z.TagName()
	a := atom.Lookup(rawName)
	attrs := readTagAttrs(z, a, hasAttr)

	if a == atom.Meta && s.isNoindexMeta(attrs) {
		return true
	}
	if a == atom.Body && s.headDepth > 0 {
		s.popToTag(atom.Head, "")
	}
	if voidTags[a] || (selfClosing && (s.skipDepth > 0 || a == atom.Svg || a == atom.Math)) {
		if blockTags[a] {
			s.writeBlockSpace()
		}
		return false
	}

	tag := openTag{a: a}
	if a == 0 {
		tag.name = string(rawName)
	}
	s.openElement(&tag, attrs)
	s.stack = append(s.stack, tag)
	return false
}

func (s *streamExtractor) isNoindexMeta(attrs tagAttrs) bool {
	if s.ignoredDepth > 0 || !strings.EqualFold(attrs.name, "robots") || !robotsNoindex(attrs.content) {
		return false
	}
	if !s.hosted {
		return true
	}
	return attrs.hasPageMeta || s.headDepth == 0
}

func (s *streamExtractor) openElement(tag *openTag, attrs tagAttrs) {
	if tag.a == atom.Head {
		tag.inHead = true
		s.headDepth++
	}
	if tag.a == atom.Title && !s.titleSeen && s.titleDepth == 0 {
		tag.inTitle = true
		s.titleDepth++
	}
	if attrs.ignored {
		tag.ignored = true
		s.ignoredDepth++
	}
	if attrs.skipped {
		tag.skipped = true
		s.skipDepth++
		return
	}
	if s.skipDepth > 0 || s.mainState == 2 {
		return
	}
	s.openBodyElement(tag, attrs)
}

func (s *streamExtractor) openBodyElement(tag *openTag, attrs tagAttrs) {
	if s.mainState == 0 && (tag.a == atom.Main || attrs.role == "main") {
		tag.isMain = true
		s.mainState = 1
		s.headingTag = 0
		s.headingBuf.Reset()
		s.bodyExt = extractor{}
		return
	}
	if s.mainState == 0 && s.headDepth == 0 && tag.a == atom.Header {
		tag.headerSkip = true
		s.headerDepth++
		return
	}
	if s.headingTag == 0 && s.activeExt() != nil && (tag.a == atom.H1 || tag.a == atom.H2 || tag.a == atom.H3) {
		tag.isHeading = true
		s.headingTag = tag.a
		s.headingID = attrs.id
		s.headingBuf.Reset()
		return
	}
	if blockTags[tag.a] {
		tag.isBlock = true
		s.writeBlockSpace()
	}
}

func (s *streamExtractor) writeBlockSpace() {
	if s.skipDepth > 0 || s.mainState == 2 {
		return
	}
	if s.headingTag != 0 {
		s.headingBuf.WriteByte(' ')
		return
	}
	if ext := s.activeExt(); ext != nil {
		ext.body.WriteByte(' ')
	}
}

func (s *streamExtractor) handleEndTag(rawName []byte) {
	a := atom.Lookup(rawName)
	var name string
	if a == 0 {
		name = string(rawName)
	}
	s.popToTag(a, name)
}

func (s *streamExtractor) popToTag(a atom.Atom, name string) {
	idx := -1
	for i := len(s.stack) - 1; i >= 0; i-- {
		t := s.stack[i]
		if a != 0 && t.a == a || a == 0 && t.a == 0 && t.name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	for i := len(s.stack) - 1; i >= idx; i-- {
		s.closeElement(s.stack[i])
	}
	s.stack = s.stack[:idx]
}

func (s *streamExtractor) closeElement(tag openTag) {
	if tag.isBlock {
		s.writeBlockSpace()
	}
	if tag.isHeading {
		s.finishHeading()
	}
	if tag.headerSkip {
		s.headerDepth--
	}
	if tag.isMain {
		s.mainState = 2
	}
	if tag.skipped {
		s.skipDepth--
	}
	if tag.ignored {
		s.ignoredDepth--
	}
	if tag.inTitle {
		s.titleDepth--
		s.titleSeen = true
	}
	if tag.inHead {
		s.headDepth--
	}
}

func (s *streamExtractor) finishHeading() {
	ext := s.activeExt()
	tag := s.headingTag
	s.headingTag = 0
	if ext == nil {
		s.headingBuf.Reset()
		return
	}
	txt := collapse(s.headingBuf.String())
	s.headingBuf.Reset()
	if tag == atom.H1 {
		if ext.page.Title == "" {
			ext.page.Title = txt
		}
		return
	}
	ext.flush()
	ext.page.Sections = append(ext.page.Sections, Section{
		ID:      s.headingID,
		Heading: txt,
	})
}

func (s *streamExtractor) finish() Page {
	ext := &s.bodyExt
	if s.mainState > 0 {
		ext = &s.mainExt
	}
	if s.headingTag != 0 {
		s.finishHeading()
	}
	ext.flush()
	if ext.page.Title == "" && s.titleBuf.Len() > 0 {
		ext.page.Title = collapse(s.titleBuf.String())
	}
	return ext.page
}

type extractor struct {
	page Page
	body strings.Builder
}

func (x *extractor) flush() {
	if len(x.page.Sections) == 0 {
		return
	}
	last := &x.page.Sections[len(x.page.Sections)-1]
	if x.body.Len() == 0 {
		return
	}
	if last.Text == "" {
		last.Text = collapse(x.body.String())
	} else {
		last.Text = collapse(last.Text + " " + x.body.String())
	}
	x.body.Reset()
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

func isASCIIWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

func collapse(s string) string {
	if s == "" {
		return ""
	}
	buf := make([]byte, 0, min(len(s), 256))
	inSpace := true
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			i++
			buf, inSpace = appendCollapsedByte(buf, c, inSpace)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if unicode.IsSpace(r) {
			inSpace = true
			continue
		}
		if inSpace && len(buf) > 0 {
			buf = append(buf, ' ')
		}
		inSpace = false
		buf = utf8.AppendRune(buf, r)
	}
	return string(buf)
}

func appendCollapsedByte(buf []byte, c byte, inSpace bool) ([]byte, bool) {
	if isASCIIWS(c) {
		return buf, true
	}
	if inSpace && len(buf) > 0 {
		buf = append(buf, ' ')
	}
	return append(buf, c), false
}
