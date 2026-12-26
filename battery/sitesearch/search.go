package sitesearch

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Result is one page that matched a query.
type Result struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Group string `json:"group,omitempty"`
	// Excerpt is the page's opening around its first hit.
	Excerpt []Segment `json:"excerpt,omitempty"`
	// Sections are the page's best-matching headed sections, most relevant
	// first, at most maxSectionHits.
	Sections []SectionHit `json:"sections,omitempty"`
	Score    int64        `json:"score"`
}

// SectionHit is one headed section of a result page that matched.
type SectionHit struct {
	ID      string    `json:"id,omitempty"`
	Heading string    `json:"heading"`
	Excerpt []Segment `json:"excerpt"`
}

// Segment is one run of excerpt text; Hit marks a run that matched a
// query term.
type Segment struct {
	Text string `json:"t"`
	Hit  bool   `json:"h,omitempty"`
}

const maxSectionHits = 3

// Search runs q against the index and returns at most limit pages, best
// first.
func (idx *Index) Search(q string, limit int) []Result {
	if limit <= 0 {
		return nil
	}
	out, _ := idx.SearchPage(q, 0, limit)
	return out
}

func (idx *Index) recordTitleSlot(slots map[int]map[int]int64, titled []bool, pg int, postingIdx uint32, whole bool) {
	tf, tl, ok := idx.titleSpanAt(postingIdx)
	if !ok || tl == 0 {
		return
	}
	titled[pg] = true
	sl := slots[pg]
	if sl == nil {
		sl = map[int]int64{}
		slots[pg] = sl
	}
	tFrom := int(tf)
	if whole {
		for s := tFrom; s < tFrom+int(tl); s++ {
			sl[s] = 2
		}
		return
	}
	sl[tFrom] = max(sl[tFrom], 1)
}

type searchState struct {
	pageScore []int64
	matched   []int
	inTitle   []int
	perPage   []int64
	sums      []int64
	best      []int64
	titled    []bool
	slots     map[int]map[int]int64
	qPages    []int
	tPages    []int
}

func newSearchState(n int) *searchState {
	return &searchState{
		pageScore: make([]int64, n),
		matched:   make([]int, n),
		inTitle:   make([]int, n),
		perPage:   make([]int64, n),
		sums:      make([]int64, n),
		best:      make([]int64, n),
		titled:    make([]bool, n),
		slots:     map[int]map[int]int64{},
	}
}

func (idx *Index) scoreTermPostingList(st *searchState, qi, ti int, qt, stemWord, ger string) {
	t := idx.keys[ti]
	e := idx.entries[ti]
	mult := multiplier(t, qt, ger)
	whole := t == qt || t == stemWord || t == ger
	st.tPages = st.tPages[:0]
	for pi, p := range idx.postingsOf(e) {
		pg := int(p.page)
		if st.matched[pg] != qi {
			continue
		}
		v := int64(e.idf) * mult * int64(p.score)
		if st.sums[pg] == 0 && st.best[pg] == 0 {
			st.tPages = append(st.tPages, pg)
		}
		st.sums[pg] += v
		st.best[pg] = max(st.best[pg], v)
		if p.hasTitle != 0 {
			idx.recordTitleSlot(st.slots, st.titled, pg, e.off+uint32(pi), whole)
		}
	}
	for _, pg := range st.tPages {
		if st.perPage[pg] == 0 {
			st.qPages = append(st.qPages, pg)
		}
		st.perPage[pg] = max(st.perPage[pg], st.best[pg]+(st.sums[pg]-st.best[pg])/4)
		st.sums[pg], st.best[pg] = 0, 0
	}
}

func (idx *Index) scoreQueryTerm(st *searchState, qi int, qt string, matches []int) bool {
	stemWord, ger := stem(qt), gerund(qt)
	st.qPages = st.qPages[:0]
	for _, ti := range matches {
		idx.scoreTermPostingList(st, qi, ti, qt, stemWord, ger)
	}
	for _, pg := range st.qPages {
		st.pageScore[pg] += st.perPage[pg]
		st.matched[pg]++
		if st.titled[pg] {
			st.inTitle[pg]++
		}
		st.perPage[pg], st.titled[pg] = 0, false
	}
	return len(st.qPages) > 0
}

func (idx *Index) collectMatchedPages(st *searchState, termCount int) []int {
	var order []int
	for pg := range len(idx.pages) {
		if st.matched[pg] != termCount {
			continue
		}
		order = append(order, pg)
		if sn := int64(idx.titleN[pg]); st.inTitle[pg] == termCount && sn > 0 {
			st.pageScore[pg] += titleBonus * sumSlotPoints(st.slots[pg]) / (2 * sn)
		}
	}
	return order
}

func sumSlotPoints(slots map[int]int64) int64 {
	var pts int64
	for _, v := range slots {
		pts += v
	}
	return pts
}

func (idx *Index) buildSearchResult(pg int, score int64, terms []string, secScore map[sectionKey]int64) Result {
	p := idx.pages[pg]
	texts := idx.pageTexts(pg)
	r := Result{URL: p.URL, Title: p.Title, Group: p.Group, Score: score}
	var hits []int
	for si, s := range p.Sections {
		if si > 0 && s.ID != "" && secScore[sectionKey{pg, si}] > 0 {
			hits = append(hits, si)
		}
	}
	slices.SortStableFunc(hits, func(a, b int) int {
		return cmp.Compare(secScore[sectionKey{pg, b}], secScore[sectionKey{pg, a}])
	})
	if len(hits) > maxSectionHits {
		hits = hits[:maxSectionHits]
	}
	for _, si := range hits {
		s := p.Sections[si]
		r.Sections = append(r.Sections, SectionHit{ID: s.ID, Heading: s.Heading, Excerpt: excerpt(texts[si], terms)})
	}
	if secScore[sectionKey{pg, 0}] > 0 || len(hits) == 0 {
		r.Excerpt = excerpt(texts[0], terms)
	}
	return r
}

// SearchPage is Search from the offset-th result on: at most limit
// results past the first offset, and how many pages matched in all, so a
// results page can count them and page through.
func (idx *Index) SearchPage(q string, offset, limit int) ([]Result, int) {
	terms := queryTerms(q)
	if len(terms) == 0 {
		return nil, 0
	}
	offset = max(offset, 0)
	st := newSearchState(len(idx.pages))
	matches := make([][]int, len(terms))
	for qi, qt := range terms {
		matches[qi] = idx.matching(qt, stem(qt), gerund(qt))
		if !idx.scoreQueryTerm(st, qi, qt, matches[qi]) {
			return nil, 0
		}
	}
	order := idx.collectMatchedPages(st, len(terms))
	total := len(order)
	if limit <= 0 {
		return nil, total
	}
	slices.SortFunc(order, func(a, b int) int {
		if c := cmp.Compare(st.pageScore[b], st.pageScore[a]); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	start := min(offset, total)
	order = order[start : start+min(limit, total-start)]
	secScore := idx.sectionScores(order, terms, matches)
	out := make([]Result, 0, len(order))
	for _, pg := range order {
		out = append(out, idx.buildSearchResult(pg, st.pageScore[pg], terms, secScore))
	}
	if len(out) == 0 {
		return nil, total
	}
	return out, total
}

type sectionKey struct{ page, section int }

func multiplier(t, qt, ger string) int64 {
	if t == qt || t == ger {
		return 2
	}
	return 1
}

func (idx *Index) sectionScores(pages []int, terms []string, matches [][]int) map[sectionKey]int64 {
	out := map[sectionKey]int64{}
	for qi, qt := range terms {
		ger := gerund(qt)
		per := map[sectionKey]int64{}
		for _, ti := range matches[qi] {
			t := idx.keys[ti]
			e := idx.entries[ti]
			ps := idx.postingsOf(e)
			mult := multiplier(t, qt, ger)
			for _, pg := range pages {
				target := uint32(pg)
				i, _ := slices.BinarySearchFunc(ps, target, func(p posting, target uint32) int { return cmp.Compare(p.page, target) })
				for ; i < len(ps) && ps[i].page == target; i++ {
					p := ps[i]
					k := sectionKey{pg, int(p.section)}
					per[k] = max(per[k], int64(e.idf)*mult*int64(p.score))
				}
			}
		}
		for k, v := range per {
			out[k] += v
		}
	}
	return out
}

func stem(q string) string {
	rs := []rune(q)
	if len(rs) < 4 || rs[len(rs)-1] != 's' || rs[len(rs)-2] == 's' {
		return ""
	}
	return string(rs[:len(rs)-1])
}

func gerund(q string) string {
	rs := []rune(q)
	if len(rs) < 4 || stem(q) != "" || strings.HasSuffix(q, "ing") {
		return ""
	}
	if n := len(rs); rs[n-1] == 'e' && rs[n-2] != 'e' {
		return string(rs[:n-1]) + "ing"
	}
	return q + "ing"
}

const (
	excerptLead  = 40
	excerptWidth = 160
)

func excerpt(text string, terms []string) []Segment {
	rs := []rune(text)
	var hits []token
	anchor := -1
	for _, t := range scan(text) {
		hit, whole := false, false
		for _, q := range terms {
			st, ger := stem(q), gerund(q)
			if t.word == q || prefixes(q) && strings.HasPrefix(t.word, q) || st != "" && strings.HasPrefix(t.word, st) || ger != "" && t.word == ger {
				hit = true
				whole = whole || t.word == q || t.word == st || t.word == ger
			}
		}
		if !hit {
			continue
		}
		if anchor < 0 && whole {
			anchor = len(hits)
		}
		hits = append(hits, t)
	}
	if anchor < 0 && len(hits) > 0 {
		anchor = 0
	}
	start := 0
	if anchor >= 0 && hits[anchor].start > excerptLead {
		a := hits[anchor].start
		start = a - excerptLead
		if i := indexRune(rs[start:a], ' '); i >= 0 {
			start += i + 1
		} else {
			start = a
		}
	}
	end := min(len(rs), start+excerptWidth)
	if end < len(rs) {
		from := start
		if anchor >= 0 {
			from = min(hits[anchor].end, end)
		}
		if i := lastIndexRune(rs[from:end], ' '); i >= 0 {
			end = from + i
		}
	}
	var segs []Segment
	plain := func(s string) {
		if s == "" {
			return
		}
		if n := len(segs); n > 0 && !segs[n-1].Hit {
			segs[n-1].Text += s
			return
		}
		segs = append(segs, Segment{Text: s})
	}
	if start > 0 {
		plain("…")
	}
	at := start
	for _, h := range hits {
		if h.start < start || h.end > end {
			continue
		}
		plain(string(rs[at:h.start]))
		segs = append(segs, Segment{Text: string(rs[h.start:h.end]), Hit: true})
		at = h.end
	}
	plain(string(rs[at:end]))
	if end < len(rs) {
		plain("…")
	}
	return segs
}

func indexRune(rs []rune, r rune) int {
	for i, c := range rs {
		if c == r {
			return i
		}
	}
	return -1
}

func lastIndexRune(rs []rune, r rune) int {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i] == r {
			return i
		}
	}
	return -1
}

func prefixes(q string) bool { return utf8.RuneCountInString(q) >= minPrefixRunes }
