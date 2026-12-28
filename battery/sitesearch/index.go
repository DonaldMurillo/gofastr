package sitesearch

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"sort"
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
	metas      []pageMeta
	pageBlob   []byte
	pageOff    []uint32
	titleN     []uint16
	keyArena   string
	keyOff     []uint32
	entries    []termEntry
	postData   []byte
	titleBits  []uint64
	titleSpans []titleSpan
}

type pageMeta struct {
	url   string
	title string
	group string
}

type termEntry struct {
	idf     int32
	postOff uint32
}

type titleSpan struct {
	termIdx uint32
	postIdx uint32
	page    uint32
	tFrom   uint16
	tLen    uint16
}

type rawPosting struct {
	termID  uint32
	page    uint32
	section uint16
	score   uint16
}

type rawTitle struct {
	termID  uint32
	postIdx uint32
	page    uint32
	tFrom   uint16
	tLen    uint16
}

type rawPostVal struct {
	page    uint32
	section uint16
	score   uint16
}

type indexBuilder struct {
	termID    map[string]uint32
	termStrs  []string
	counts    []uint32
	df        []uint32
	raw       []rawPosting
	rawTitles []rawTitle

	secBuf bytes.Buffer
	flw    *flate.Writer

	seenURL  map[string]bool
	seenBody map[[32]byte]bool
	seen     map[uint32]bool
	scores   map[string]int
	tf       map[string]int
	wordSeen map[string]bool
}

func newIndexBuilder() *indexBuilder {
	return &indexBuilder{
		termID:   map[string]uint32{},
		seenURL:  map[string]bool{},
		seenBody: map[[32]byte]bool{},
		seen:     map[uint32]bool{},
		scores:   map[string]int{},
		tf:       map[string]int{},
		wordSeen: map[string]bool{},
	}
}

func (b *indexBuilder) intern(t string) uint32 {
	if id, ok := b.termID[t]; ok {
		return id
	}
	// Detach from the caller's full page text buffer so indexing streams
	// without pinning untruncated section strings across pages.
	t = strings.Clone(t)
	id := uint32(len(b.termStrs))
	b.termID[t] = id
	b.termStrs = append(b.termStrs, t)
	b.counts = append(b.counts, 0)
	b.df = append(b.df, 0)
	return id
}

func (b *indexBuilder) finish(idx *Index) {
	b.seenURL, b.seenBody, b.seen = nil, nil, nil
	b.scores, b.tf, b.wordSeen = nil, nil, nil
	b.termID, b.flw = nil, nil
	b.secBuf = bytes.Buffer{}

	packMetas(idx.metas)
	if len(idx.pageOff) == len(idx.metas) {
		idx.pageOff = append(idx.pageOff, uint32(len(idx.pageBlob)))
	}
	idx.pageBlob = bytes.Clone(idx.pageBlob)
	numTerms := len(b.termStrs)
	if numTerms == 0 {
		return
	}
	order, oldToNew := b.sortTerms()
	b.buildKeys(idx, order)
	b.termStrs = nil
	b.buildPostings(idx, order)
	b.counts, b.df = nil, nil
	b.buildTitleSpans(idx, oldToNew)
	b.rawTitles = nil
}

func (b *indexBuilder) sortTerms() ([]uint32, []uint32) {
	numTerms := len(b.termStrs)
	order := make([]uint32, numTerms)
	for i := range order {
		order[i] = uint32(i)
	}
	sort.Slice(order, func(i, j int) bool {
		return b.termStrs[order[i]] < b.termStrs[order[j]]
	})
	oldToNew := make([]uint32, numTerms)
	for si, oldID := range order {
		oldToNew[oldID] = uint32(si)
	}
	return order, oldToNew
}

func (b *indexBuilder) buildKeys(idx *Index, order []uint32) {
	totalKeyBytes := 0
	for _, oldID := range order {
		totalKeyBytes += len(b.termStrs[oldID])
	}
	var keyArena strings.Builder
	keyArena.Grow(totalKeyBytes)
	idx.keyOff = make([]uint32, len(order)+1)
	for si, oldID := range order {
		idx.keyOff[si] = uint32(keyArena.Len())
		keyArena.WriteString(b.termStrs[oldID])
	}
	idx.keyOff[len(order)] = uint32(keyArena.Len())
	idx.keyArena = keyArena.String()
}

func (b *indexBuilder) buildPostings(idx *Index, order []uint32) {
	numTerms := len(order)
	writePos := make([]uint32, numTerms)
	var total uint32
	for _, oldID := range order {
		writePos[oldID] = total
		total += b.counts[oldID]
	}
	grouped := make([]rawPostVal, total)
	for _, rp := range b.raw {
		pos := writePos[rp.termID]
		grouped[pos] = rawPostVal{page: rp.page, section: rp.section, score: rp.score}
		writePos[rp.termID] = pos + 1
	}
	b.raw = nil
	writePos = nil

	idx.entries = make([]termEntry, numTerms+1)
	postData := make([]byte, 0, int(total)*3)
	n := float64(len(idx.metas))
	var gOff uint32
	for si, oldID := range order {
		cnt := b.counts[oldID]
		idx.entries[si] = termEntry{
			idf:     int32(math.Round(100 * math.Log(1+n/float64(b.df[oldID])))),
			postOff: uint32(len(postData)),
		}
		var prev uint32
		for _, p := range grouped[gOff : gOff+cnt] {
			postData = binary.AppendUvarint(postData, uint64(p.page-prev))
			prev = p.page
			postData = binary.AppendUvarint(postData, uint64(p.section))
			postData = binary.AppendUvarint(postData, uint64(p.score))
		}
		gOff += cnt
	}
	grouped = nil
	idx.entries[numTerms] = termEntry{postOff: uint32(len(postData))}
	if cap(postData)-len(postData) > len(postData)/8 {
		idx.postData = bytes.Clone(postData)
	} else {
		idx.postData = postData[:len(postData):len(postData)]
	}
}

func (b *indexBuilder) buildTitleSpans(idx *Index, oldToNew []uint32) {
	if len(b.rawTitles) == 0 {
		return
	}
	idx.titleBits = make([]uint64, (len(oldToNew)+63)/64)
	spans := make([]titleSpan, len(b.rawTitles))
	for i, rt := range b.rawTitles {
		ti := oldToNew[rt.termID]
		idx.titleBits[ti>>6] |= 1 << (ti & 63)
		spans[i] = titleSpan{
			termIdx: ti,
			postIdx: rt.postIdx,
			page:    rt.page,
			tFrom:   rt.tFrom,
			tLen:    rt.tLen,
		}
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].termIdx != spans[j].termIdx {
			return spans[i].termIdx < spans[j].termIdx
		}
		return spans[i].postIdx < spans[j].postIdx
	})
	idx.titleSpans = spans
}

func packMetas(metas []pageMeta) {
	total := 0
	for i := range metas {
		m := &metas[i]
		total += len(m.url) + len(m.title) + len(m.group)
	}
	if total == 0 {
		return
	}
	var buf strings.Builder
	buf.Grow(total)
	for i := range metas {
		m := &metas[i]
		buf.WriteString(m.url)
		buf.WriteString(m.title)
		buf.WriteString(m.group)
	}
	arena := buf.String()
	off := 0
	take := func(s string) string {
		if len(s) == 0 {
			return ""
		}
		out := arena[off : off+len(s)]
		off += len(s)
		return out
	}
	for i := range metas {
		m := &metas[i]
		m.url = take(m.url)
		m.title = take(m.title)
		m.group = take(m.group)
	}
}

func (b *indexBuilder) appendCompressedSections(idx *Index, sections []Section) {
	idx.pageOff = append(idx.pageOff, uint32(len(idx.pageBlob)))
	b.secBuf.Reset()
	if b.flw == nil {
		b.flw, _ = flate.NewWriter(&b.secBuf, flate.BestSpeed)
	} else {
		b.flw.Reset(&b.secBuf)
	}
	var tmp [binary.MaxVarintLen64]byte
	writeUVarint := func(v uint64) {
		n := binary.PutUvarint(tmp[:], v)
		_, _ = b.flw.Write(tmp[:n])
	}
	writeStr := func(s string) {
		writeUVarint(uint64(len(s)))
		if len(s) > 0 {
			_, _ = io.WriteString(b.flw, s)
		}
	}
	writeUVarint(uint64(len(sections)))
	for _, s := range sections {
		writeStr(s.ID)
		writeStr(s.Heading)
		writeStr(capRunes(s.Text, excerptRunes))
	}
	_ = b.flw.Close()
	idx.pageBlob = append(idx.pageBlob, b.secBuf.Bytes()...)
}

func (idx *Index) pageSections(pg int) []Section {
	blob := idx.pageBlob[idx.pageOff[pg]:idx.pageOff[pg+1]]
	r := flate.NewReader(bytes.NewReader(blob))
	raw, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || len(raw) == 0 {
		return nil
	}
	n, k := binary.Uvarint(raw)
	if k <= 0 {
		return nil
	}
	raw = raw[k:]
	arena := string(raw)
	out := make([]Section, 0, n)
	off := 0
	readStr := func() string {
		ln, m := binary.Uvarint(raw[off:])
		if m <= 0 || int(ln) > len(raw)-off-m {
			off = len(raw)
			return ""
		}
		start := off + m
		off = start + int(ln)
		return arena[start:off]
	}
	for range n {
		id := readStr()
		heading := readStr()
		text := readStr()
		out = append(out, Section{ID: id, Heading: heading, Text: text})
	}
	return out
}

func (idx *Index) page(pg int) Page {
	m := idx.metas[pg]
	return Page{URL: m.url, Title: m.title, Group: m.group, Sections: idx.pageSections(pg)}
}

func (idx *Index) keyAt(ti int) string {
	return idx.keyArena[idx.keyOff[ti]:idx.keyOff[ti+1]]
}

func (idx *Index) numTerms() int {
	if len(idx.entries) == 0 {
		return 0
	}
	return len(idx.entries) - 1
}

func (idx *Index) postBytes(ti int) (int32, []byte) {
	e := idx.entries[ti]
	end := idx.entries[ti+1].postOff
	return e.idf, idx.postData[e.postOff:end]
}

func nextPosting(data []byte, off int, prevPage uint32) (page uint32, section uint16, score uint16, nextOff int) {
	dp, n1 := binary.Uvarint(data[off:])
	off += n1
	sec, n2 := binary.Uvarint(data[off:])
	off += n2
	sc, n3 := binary.Uvarint(data[off:])
	off += n3
	return prevPage + uint32(dp), uint16(sec), uint16(sc), off
}

func (idx *Index) titleSpansFor(ti int) []titleSpan {
	if len(idx.titleBits) == 0 || (idx.titleBits[ti>>6]&(1<<(ti&63))) == 0 {
		return nil
	}
	t := uint32(ti)
	start := sort.Search(len(idx.titleSpans), func(i int) bool { return idx.titleSpans[i].termIdx >= t })
	end := start
	for end < len(idx.titleSpans) && idx.titleSpans[end].termIdx == t {
		end++
	}
	return idx.titleSpans[start:end]
}

func clampUint16(v int) uint16 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(v)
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

func (b *indexBuilder) addPage(idx *Index, p Page) {
	if !sitePath(p.URL) || b.seenURL[p.URL] {
		return
	}
	// The title is indexed with the lead section, and search reads
	// Sections[0]; a page built with none gets an empty lead, as
	// extraction always gives one.
	if len(p.Sections) == 0 {
		p.Sections = []Section{{}}
	}
	body := bodyHash(p)
	if b.seenBody[body] {
		return
	}
	urlCopy := strings.Clone(p.URL)
	b.seenURL[urlCopy], b.seenBody[body] = true, true
	pi := uint32(len(idx.metas))
	clear(b.seen)
	spans, slots := titleSlots(p.Title)
	for si, s := range p.Sections {
		clear(b.scores)
		if si == 0 {
			addFieldScratch(b.scores, b.tf, b.wordSeen, p.Title, weightTitle)
		}
		addFieldScratch(b.scores, b.tf, b.wordSeen, s.Heading, weightHeading)
		addFieldScratch(b.scores, b.tf, b.wordSeen, s.Text, weightBody)
		b.addSection(pi, si, b.scores, spans, b.seen)
	}
	idx.metas = append(idx.metas, pageMeta{
		url:   urlCopy,
		title: strings.Clone(p.Title),
		group: strings.Clone(p.Group),
	})
	b.appendCompressedSections(idx, p.Sections)
	idx.titleN = append(idx.titleN, clampUint16(slots))
}

// Build indexes pages.
func Build(pages []Page) *Index {
	idx := &Index{}
	b := newIndexBuilder()
	for _, p := range pages {
		b.addPage(idx, p)
	}
	b.finish(idx)
	return idx
}

func (b *indexBuilder) addSection(pi uint32, si int, scores map[string]int, spans map[string][2]int, seen map[uint32]bool) {
	sec := clampUint16(si)
	for t, sc := range scores {
		id := b.intern(t)
		postIdx := b.counts[id]
		b.raw = append(b.raw, rawPosting{termID: id, page: pi, section: sec, score: clampUint16(sc)})
		if sp, ok := spans[t]; ok && si == 0 {
			b.rawTitles = append(b.rawTitles, rawTitle{
				termID:  id,
				postIdx: postIdx,
				page:    pi,
				tFrom:   clampUint16(sp[0]),
				tLen:    clampUint16(sp[1]),
			})
		}
		b.counts[id] = postIdx + 1
		if !seen[id] {
			seen[id] = true
			b.df[id]++
		}
	}
}

// Len reports how many pages the index holds.
func (idx *Index) Len() int { return len(idx.metas) }

func (idx *Index) lookupTerm(q string) (int, bool) {
	n := idx.numTerms()
	i := sort.Search(n, func(i int) bool { return idx.keyAt(i) >= q })
	return i, i < n && idx.keyAt(i) == q
}

func addField(scores map[string]int, text string, w int) {
	addFieldScratch(scores, map[string]int{}, map[string]bool{}, text, w)
}

func addFieldScratch(scores, tf map[string]int, seen map[string]bool, text string, w int) {
	if text == "" {
		return
	}
	clear(tf)
	forEachSourceWord(text, func(word string) {
		isASCII, simpleLower := asciiWordClass(word)
		if simpleLower {
			if len(word) >= minTermRunes {
				tf[word]++
			}
			return
		}
		if isASCII {
			addASCIIWordTerms(tf, seen, word)
			return
		}
		clear(seen)
		for _, t := range indexTerms(word) {
			if !seen[t] {
				tf[t]++
				seen[t] = true
			}
		}
	})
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
	if len(s) <= n || utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	cutByte := 0
	lastSpaceByte := -1
	for i, r := range s {
		if count == n-1 {
			cutByte = i
			break
		}
		if r == ' ' {
			lastSpaceByte = i
		}
		count++
	}
	if lastSpaceByte > 0 {
		cutByte = lastSpaceByte
	}
	return s[:cutByte] + "…"
}

func (idx *Index) matching(q, stem, gerund string) []int {
	if utf8.RuneCountInString(q) < minPrefixRunes {
		if i, ok := idx.lookupTerm(q); ok {
			return []int{i}
		}
		return nil
	}
	from := q
	if stem != "" {
		from = stem
	}
	n := idx.numTerms()
	i := sort.Search(n, func(i int) bool { return idx.keyAt(i) >= from })
	var out []int
	for ; i < n && strings.HasPrefix(idx.keyAt(i), from); i++ {
		out = append(out, i)
	}
	if gerund != "" && !strings.HasPrefix(gerund, from) {
		if gi, ok := idx.lookupTerm(gerund); ok {
			out = append(out, gi)
		}
	}
	return out
}
