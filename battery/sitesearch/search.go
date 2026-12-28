package sitesearch

import (
	"cmp"
	"sort"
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

func recordTitleSlot(slots map[int]map[int]int64, pg int, ts titleSpan, whole bool) {
	sl := slots[pg]
	if sl == nil {
		sl = map[int]int64{}
		slots[pg] = sl
	}
	tFrom, tLen := int(ts.tFrom), int(ts.tLen)
	if whole {
		for s := tFrom; s < tFrom+tLen; s++ {
			sl[s] = 2
		}
		return
	}
	sl[tFrom] = max(sl[tFrom], 1)
}

func (idx *Index) scoreMatchedTerm(
	ti, qi int,
	mult int64,
	whole bool,
	matched []int,
	sums, best, perPage []int64,
	titled []bool,
	slots map[int]map[int]int64,
	qPages, tPages []int,
) ([]int, []int) {
	idf, data := idx.postBytes(ti)
	tspans := idx.titleSpansFor(ti)
	tPages = tPages[:0]
	var prev uint32
	for off := 0; off < len(data); {
		var pg32 uint32
		var sc uint16
		pg32, _, sc, off = nextPosting(data, off, prev)
		prev = pg32
		pg := int(pg32)
		if matched[pg] != qi {
			continue
		}
		v := int64(idf) * mult * int64(sc)
		if sums[pg] == 0 && best[pg] == 0 {
			tPages = append(tPages, pg)
		}
		sums[pg] += v
		best[pg] = max(best[pg], v)
	}
	for _, ts := range tspans {
		pg := int(ts.page)
		if matched[pg] != qi {
			continue
		}
		titled[pg] = true
		recordTitleSlot(slots, pg, ts, whole)
	}
	for _, pg := range tPages {
		if perPage[pg] == 0 {
			qPages = append(qPages, pg)
		}
		perPage[pg] = max(perPage[pg], best[pg]+(sums[pg]-best[pg])/4)
		sums[pg], best[pg] = 0, 0
	}
	return qPages, tPages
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
	n := len(idx.metas)
	pageScore := make([]int64, n)
	matched := make([]int, n)
	inTitle := make([]int, n)
	perPage := make([]int64, n)
	sums, best := make([]int64, n), make([]int64, n)
	titled := make([]bool, n)
	slots := map[int]map[int]int64{}
	matches := make([][]int, len(terms))
	var qPages, tPages []int
	for qi, qt := range terms {
		st, ger := stem(qt), gerund(qt)
		matches[qi] = idx.matching(qt, st, ger)
		qPages = qPages[:0]
		for _, ti := range matches[qi] {
			t := idx.keyAt(ti)
			mult := multiplier(t, qt, ger)
			whole := t == qt || t == st || t == ger
			qPages, tPages = idx.scoreMatchedTerm(ti, qi, mult, whole, matched, sums, best, perPage, titled, slots, qPages, tPages)
		}
		for _, pg := range qPages {
			pageScore[pg] += perPage[pg]
			matched[pg]++
			if titled[pg] {
				inTitle[pg]++
			}
			perPage[pg], titled[pg] = 0, false
		}
		if len(qPages) == 0 {
			return nil, 0
		}
	}
	order := idx.rankPages(n, len(terms), matched, inTitle, pageScore, slots)
	total := len(order)
	if limit <= 0 {
		return nil, total
	}
	start := min(offset, total)
	order = order[start : start+min(limit, total-start)]
	return idx.buildResults(order, terms, matches, pageScore), total
}

func (idx *Index) rankPages(n, numTerms int, matched, inTitle []int, pageScore []int64, slots map[int]map[int]int64) []int {
	var order []int
	for pg := range n {
		if matched[pg] != numTerms {
			continue
		}
		order = append(order, pg)
		if sn := int64(idx.titleN[pg]); inTitle[pg] == numTerms && sn > 0 {
			var pts int64
			for _, v := range slots[pg] {
				pts += v
			}
			pageScore[pg] += titleBonus * pts / (2 * sn)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		if c := cmp.Compare(pageScore[order[j]], pageScore[order[i]]); c != 0 {
			return c < 0
		}
		return order[i] < order[j]
	})
	return order
}

func (idx *Index) buildResults(order []int, terms []string, matches [][]int, pageScore []int64) []Result {
	secScore := idx.sectionScores(order, terms, matches)
	out := make([]Result, 0, len(order))
	for _, pg := range order {
		out = append(out, idx.buildPageResult(pg, terms, secScore, pageScore[pg]))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (idx *Index) buildPageResult(pg int, terms []string, secScore map[sectionKey]int64, score int64) Result {
	m := idx.metas[pg]
	secs := idx.pageSections(pg)
	r := Result{URL: m.url, Title: m.title, Group: m.group, Score: score}
	var hits []int
	for si, s := range secs {
		if si > 0 && s.ID != "" && secScore[sectionKey{pg, si}] > 0 {
			hits = append(hits, si)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		return cmp.Compare(secScore[sectionKey{pg, hits[j]}], secScore[sectionKey{pg, hits[i]}]) < 0
	})
	if len(hits) > maxSectionHits {
		hits = hits[:maxSectionHits]
	}
	for _, si := range hits {
		s := secs[si]
		r.Sections = append(r.Sections, SectionHit{ID: s.ID, Heading: s.Heading, Excerpt: excerpt(s.Text, terms)})
	}
	if len(secs) > 0 && (secScore[sectionKey{pg, 0}] > 0 || len(hits) == 0) {
		r.Excerpt = excerpt(secs[0].Text, terms)
	}
	return r
}

type sectionKey struct{ page, section int }

func multiplier(t, qt, ger string) int64 {
	if t == qt || t == ger {
		return 2
	}
	return 1
}

func (idx *Index) sectionScores(pages []int, terms []string, matches [][]int) map[sectionKey]int64 {
	want := make(map[int]struct{}, len(pages))
	maxPage := -1
	for _, pg := range pages {
		want[pg] = struct{}{}
		maxPage = max(maxPage, pg)
	}
	out := map[sectionKey]int64{}
	for qi, qt := range terms {
		ger := gerund(qt)
		per := map[sectionKey]int64{}
		for _, ti := range matches[qi] {
			idx.scoreTermSections(ti, qt, ger, maxPage, want, per)
		}
		for k, v := range per {
			out[k] += v
		}
	}
	return out
}

func (idx *Index) scoreTermSections(ti int, qt, ger string, maxPage int, want map[int]struct{}, per map[sectionKey]int64) {
	idf, data := idx.postBytes(ti)
	mult := multiplier(idx.keyAt(ti), qt, ger)
	var prev uint32
	for off := 0; off < len(data); {
		var pg32 uint32
		var sec, sc uint16
		pg32, sec, sc, off = nextPosting(data, off, prev)
		prev = pg32
		pg := int(pg32)
		if pg > maxPage {
			break
		}
		if _, ok := want[pg]; !ok {
			continue
		}
		k := sectionKey{pg, int(sec)}
		per[k] = max(per[k], int64(idf)*mult*int64(sc))
	}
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
