package sitesearch

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	weightTitle   = 20
	weightHeading = 6
	weightBody    = 1
	tfCap         = 3
)

const titleBonus = 1_000_000

const excerptRunes = 2000

// Index is a built search index over a set of pages.
type Index struct {
	pages       []Page
	titleN      []uint16
	keys        []string
	entries     []termEntry
	postings    []posting
	titleSpans  []titleSpan
	textZlib    []byte
	pageTextOff []uint32
}

type termEntry struct {
	idf   int32
	off   uint32
	count uint32
}

type posting struct {
	page     uint32
	section  uint16
	score    uint8
	hasTitle uint8
}

type titleSpan struct {
	postIdx uint32
	tFrom   uint16
	tLen    uint16
}

type rawPosting struct {
	tid   uint32
	p     posting
	tFrom uint16
	tLen  uint16
}

func (idx *Index) postingsOf(e termEntry) []posting {
	return idx.postings[e.off : e.off+e.count]
}

func (idx *Index) titleSpanAt(postIdx uint32) (uint16, uint16, bool) {
	i, ok := slices.BinarySearchFunc(idx.titleSpans, postIdx, func(ts titleSpan, target uint32) int {
		return cmp.Compare(ts.postIdx, target)
	})
	if !ok {
		return 0, 0, false
	}
	ts := idx.titleSpans[i]
	return ts.tFrom, ts.tLen, true
}

func (idx *Index) pageTexts(pg int) []string {
	n := len(idx.pages[pg].Sections)
	if n == 0 {
		return nil
	}
	if pg+1 >= len(idx.pageTextOff) {
		return make([]string, n)
	}
	start, end := idx.pageTextOff[pg], idx.pageTextOff[pg+1]
	if start == end {
		return make([]string, n)
	}
	zr, err := zlib.NewReader(bytes.NewReader(idx.textZlib[start:end]))
	if err != nil {
		return make([]string, n)
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		return make([]string, n)
	}
	packed := string(raw)
	out := make([]string, n)
	pos := 0
	for i := range n {
		if pos >= len(packed) {
			break
		}
		l, m := binary.Uvarint(raw[pos:])
		if m <= 0 {
			break
		}
		pos += m
		endPos := pos + int(l)
		if endPos > len(packed) {
			break
		}
		out[i] = packed[pos:endPos]
		pos = endPos
	}
	return out
}

func titleSlots(title string) (map[string][2]int, int) {
	spans := map[string][2]int{}
	keep := func(t string, from, n int) {
		if old, ok := spans[t]; !ok || n > old[1] {
			spans[t] = [2]int{from, n}
		}
	}
	n := 0
	seen := map[string]bool{}
	for _, word := range sourceWords(title) {
		terms := indexTerms(word)
		key := strings.Join(terms, "\x00")
		if len(terms) == 0 || seen[key] {
			continue
		}
		seen[key] = true
		lower := strings.ToLower(word)
		whole := terms[0] == lower
		parts := terms
		if whole {
			parts = terms[1:]
		}
		width := max(1, len(parts))
		if whole {
			keep(lower, n, width)
		}
		for i, part := range parts {
			keep(part, n+i, 1)
		}
		n += width
	}
	return spans, n
}

func sitePath(u string) bool {
	return strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") &&
		!strings.ContainsFunc(u, func(r rune) bool { return r == '\\' || r < ' ' || r == 0x7f })
}

type indexBuilder struct {
	termID   map[string]uint32
	rawKeys  []string
	counts   []uint32
	df       []uint32
	raw      []rawPosting
	scores   map[string]int
	tf       map[string]int
	wordSeen map[string]bool
	pageSeen map[uint32]struct{}
}

func newIndexBuilder() *indexBuilder {
	return &indexBuilder{
		termID:   map[string]uint32{},
		scores:   map[string]int{},
		tf:       map[string]int{},
		wordSeen: map[string]bool{},
		pageSeen: map[uint32]struct{}{},
	}
}

func (b *indexBuilder) intern(t string) uint32 {
	if id, ok := b.termID[t]; ok {
		return id
	}
	id := uint32(len(b.rawKeys))
	b.termID[t] = id
	b.rawKeys = append(b.rawKeys, t)
	b.counts = append(b.counts, 0)
	b.df = append(b.df, 0)
	return id
}

func (b *indexBuilder) indexPage(pi uint32, p Page, spans map[string][2]int) {
	clear(b.pageSeen)
	for si, s := range p.Sections {
		clear(b.scores)
		if si == 0 {
			addFieldWith(b.scores, b.tf, b.wordSeen, p.Title, weightTitle)
		}
		addFieldWith(b.scores, b.tf, b.wordSeen, s.Heading, weightHeading)
		addFieldWith(b.scores, b.tf, b.wordSeen, s.Text, weightBody)
		for _, t := range slices.Sorted(maps.Keys(b.scores)) {
			b.recordSectionTerm(pi, si, t, b.scores[t], spans)
		}
	}
}

func (b *indexBuilder) recordSectionTerm(pi uint32, si int, t string, score int, spans map[string][2]int) {
	tid := b.intern(t)
	rp := rawPosting{
		tid: tid,
		p: posting{
			page:    pi,
			section: uint16(min(si, math.MaxUint16)),
			score:   uint8(min(score, math.MaxUint8)),
		},
	}
	if sp, ok := spans[t]; ok && si == 0 {
		if tLen := uint16(min(sp[1], math.MaxUint16)); tLen > 0 {
			rp.p.hasTitle = 1
			rp.tFrom = uint16(min(sp[0], math.MaxUint16))
			rp.tLen = tLen
		}
	}
	b.raw = append(b.raw, rp)
	b.counts[tid]++
	if _, ok := b.pageSeen[tid]; !ok {
		b.pageSeen[tid] = struct{}{}
		b.df[tid]++
	}
}

func (b *indexBuilder) finalize(numPages int) ([]string, []termEntry, []posting, []titleSpan) {
	b.termID = nil
	b.scores = nil
	b.tf = nil
	b.wordSeen = nil
	b.pageSeen = nil
	m := len(b.rawKeys)
	if m == 0 {
		b.raw = nil
		return nil, nil, nil, nil
	}
	order := make([]int, m)
	totalLen := 0
	for i, k := range b.rawKeys {
		order[i] = i
		totalLen += len(k)
	}
	slices.SortFunc(order, func(a, c int) int {
		return cmp.Compare(b.rawKeys[a], b.rawKeys[c])
	})

	var arena strings.Builder
	arena.Grow(totalLen)
	for _, oldID := range order {
		arena.WriteString(b.rawKeys[oldID])
	}
	packed := arena.String()

	keys := make([]string, m)
	entries := make([]termEntry, m)
	remap := make([]uint32, m)
	writePos := make([]uint32, m)

	n := float64(numPages)
	pos := 0
	var off uint32
	for newID, oldID := range order {
		k := b.rawKeys[oldID]
		keys[newID] = packed[pos : pos+len(k)]
		pos += len(k)
		cnt := b.counts[oldID]
		entries[newID] = termEntry{
			idf:   int32(math.Round(100 * math.Log(1+n/float64(b.df[oldID])))),
			off:   off,
			count: cnt,
		}
		remap[oldID] = uint32(newID)
		writePos[newID] = off
		off += cnt
	}
	b.rawKeys = nil
	b.counts = nil
	b.df = nil
	order = nil

	postings := make([]posting, len(b.raw))
	var tSpans []titleSpan
	for _, rp := range b.raw {
		dst := remap[rp.tid]
		idx := writePos[dst]
		postings[idx] = rp.p
		if rp.p.hasTitle != 0 {
			tSpans = append(tSpans, titleSpan{postIdx: idx, tFrom: rp.tFrom, tLen: rp.tLen})
		}
		writePos[dst]++
	}
	b.raw = nil
	slices.SortFunc(tSpans, func(a, c titleSpan) int {
		return cmp.Compare(a.postIdx, c.postIdx)
	})
	return keys, entries, postings, slices.Clip(tSpans)
}

func appendCompressedPageTexts(dst *bytes.Buffer, zw *zlib.Writer, sections []Section) {
	hasText := false
	for _, s := range sections {
		if s.Text != "" {
			hasText = true
			break
		}
	}
	if !hasText {
		return
	}
	zw.Reset(dst)
	var vbuf [binary.MaxVarintLen64]byte
	for _, s := range sections {
		capped := capRunes(s.Text, excerptRunes)
		n := binary.PutUvarint(vbuf[:], uint64(len(capped)))
		_, _ = zw.Write(vbuf[:n])
		_, _ = io.WriteString(zw, capped)
	}
	_ = zw.Close()
}

type indexSession struct {
	idx      *Index
	b        *indexBuilder
	seenURL  map[string]bool
	seenBody map[[32]byte]bool
	textBuf  bytes.Buffer
	zw       *zlib.Writer
}

func newIndexSession(hint int) *indexSession {
	s := &indexSession{
		idx:      &Index{pageTextOff: []uint32{0}},
		b:        newIndexBuilder(),
		seenURL:  make(map[string]bool, hint),
		seenBody: make(map[[32]byte]bool, hint),
	}
	s.zw, _ = zlib.NewWriterLevel(&s.textBuf, zlib.DefaultCompression)
	return s
}

func (s *indexSession) addPage(p Page) {
	if !sitePath(p.URL) || s.seenURL[p.URL] {
		return
	}
	// The title is indexed with the lead section, and search reads
	// Sections[0]; a page built with none gets an empty lead, as
	// extraction always gives one.
	if len(p.Sections) == 0 {
		p.Sections = []Section{{}}
	}
	body := bodyHash(p)
	if s.seenBody[body] {
		return
	}
	s.seenURL[p.URL], s.seenBody[body] = true, true
	pi := uint32(len(s.idx.pages))
	spans, slots := titleSlots(p.Title)
	s.b.indexPage(pi, p, spans)

	appendCompressedPageTexts(&s.textBuf, s.zw, p.Sections)
	s.idx.pageTextOff = append(s.idx.pageTextOff, uint32(s.textBuf.Len()))

	kept := p
	kept.Sections = make([]Section, len(p.Sections))
	for i, sec := range p.Sections {
		kept.Sections[i] = Section{ID: sec.ID, Heading: sec.Heading}
	}
	s.idx.pages = append(s.idx.pages, kept)
	s.idx.titleN = append(s.idx.titleN, uint16(min(slots, math.MaxUint16)))
}

func (s *indexSession) finish() *Index {
	s.seenURL = nil
	s.seenBody = nil
	s.zw = nil
	s.idx.textZlib = bytes.Clone(s.textBuf.Bytes())
	s.textBuf = bytes.Buffer{}
	s.idx.pageTextOff = slices.Clip(s.idx.pageTextOff)
	s.idx.pages = slices.Clip(s.idx.pages)
	s.idx.titleN = slices.Clip(s.idx.titleN)
	s.idx.keys, s.idx.entries, s.idx.postings, s.idx.titleSpans = s.b.finalize(len(s.idx.pages))
	return s.idx
}

// Build indexes pages.
func Build(pages []Page) *Index {
	s := newIndexSession(len(pages))
	for _, p := range pages {
		s.addPage(p)
	}
	return s.finish()
}

// Len reports how many pages the index holds.
func (idx *Index) Len() int { return len(idx.pages) }

func addField(scores map[string]int, text string, w int) {
	addFieldWith(scores, map[string]int{}, map[string]bool{}, text, w)
}

func addFieldWith(scores, tf map[string]int, seen map[string]bool, text string, w int) {
	if text == "" {
		return
	}
	clear(tf)
	for _, word := range sourceWords(text) {
		clear(seen)
		for _, t := range indexTerms(word) {
			if !seen[t] {
				tf[t]++
				seen[t] = true
			}
		}
	}
	for t, c := range tf {
		scores[t] += w * min(c, tfCap)
	}
}

func bodyHash(p Page) [32]byte {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write(p.Title)
	for _, s := range p.Sections {
		write(s.ID)
		write(s.Heading)
		write(s.Text)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)[:n-1]
	if i := lastIndexRune(rs, ' '); i > 0 {
		rs = rs[:i]
	}
	return string(rs) + "…"
}

func (idx *Index) matching(q, stem, gerund string) []int {
	if utf8.RuneCountInString(q) < minPrefixRunes {
		if i, ok := slices.BinarySearch(idx.keys, q); ok {
			return []int{i}
		}
		return nil
	}
	from := q
	if stem != "" {
		from = stem
	}
	i, _ := slices.BinarySearch(idx.keys, from)
	var out []int
	for ; i < len(idx.keys) && strings.HasPrefix(idx.keys[i], from); i++ {
		out = append(out, i)
	}
	if gerund != "" && !strings.HasPrefix(gerund, from) {
		if gi, ok := slices.BinarySearch(idx.keys, gerund); ok {
			out = append(out, gi)
		}
	}
	return out
}
