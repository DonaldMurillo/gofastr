package semantic

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
)

const rrfK = 60.0

func fuseRRF(vec, kw []Hit) []Hit {
	scores := make(map[string]float64, len(vec)+len(kw))
	chunks := make(map[string]Hit, len(vec)+len(kw))
	for rank, h := range vec {
		scores[h.Chunk.ID] += 1.0 / (rrfK + float64(rank+1))
		chunks[h.Chunk.ID] = h
	}
	for rank, h := range kw {
		scores[h.Chunk.ID] += 1.0 / (rrfK + float64(rank+1))
		if _, ok := chunks[h.Chunk.ID]; !ok {
			chunks[h.Chunk.ID] = h
		}
	}
	out := make([]Hit, 0, len(scores))
	for id, s := range scores {
		h := chunks[id]
		h.Score = s
		h.Reason = "hybrid"
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].Chunk.ID < out[j].Chunk.ID
		}
		return out[i].Score > out[j].Score
	})
	return out
}

// MemoryKeyword is a dependency-free in-process KeywordBackend scored with
// BM25-style weights.
type MemoryKeyword struct {
	mu       sync.RWMutex
	docByID  map[string]uint32
	docIDs   []string
	live     []bool     // false marks a deleted/replaced slot
	docLens  []int      // token count per slot
	docTerms [][]string // unique terms per slot for O(terms) delete
	postings map[string][]kwPosting
	totals   map[string]int // live document frequency per term
	totalLen int
	deadOps  int
}

type kwPosting struct {
	slot uint32
	tf   int
}

// NewMemoryKeyword returns an empty in-memory keyword backend.
func NewMemoryKeyword() *MemoryKeyword {
	return &MemoryKeyword{
		docByID:  make(map[string]uint32),
		postings: make(map[string][]kwPosting),
		totals:   make(map[string]int),
	}
}

func (m *MemoryKeyword) removeSlotLocked(id string, slot uint32) {
	for _, term := range m.docTerms[slot] {
		m.totals[term]--
		if m.totals[term] <= 0 {
			delete(m.totals, term)
			delete(m.postings, term)
		}
	}
	m.totalLen -= m.docLens[slot]
	m.docIDs[slot] = ""
	m.live[slot] = false
	m.docLens[slot] = 0
	m.docTerms[slot] = nil
	delete(m.docByID, id)
	m.deadOps++
}

func (m *MemoryKeyword) maybeCompactLocked() {
	if m.deadOps < 64 || m.deadOps <= len(m.docByID) {
		return
	}
	remap, newIDs, newLens, newTerms := m.compactSlotsLocked()
	m.compactPostingsLocked(remap)
	m.docIDs = newIDs
	m.live = slices.Repeat([]bool{true}, len(newIDs))
	m.docLens = newLens
	m.docTerms = newTerms
	m.deadOps = 0
}

func (m *MemoryKeyword) compactSlotsLocked() ([]uint32, []string, []int, [][]string) {
	live := len(m.docByID)
	remap := make([]uint32, len(m.docIDs))
	newIDs := make([]string, 0, live)
	newLens := make([]int, 0, live)
	newTerms := make([][]string, 0, live)
	for oldSlot, id := range m.docIDs {
		if !m.live[oldSlot] {
			continue
		}
		ns := uint32(len(newIDs))
		remap[oldSlot] = ns
		newIDs = append(newIDs, id)
		newLens = append(newLens, m.docLens[oldSlot])
		newTerms = append(newTerms, m.docTerms[oldSlot])
		m.docByID[id] = ns
	}
	return remap, newIDs, newLens, newTerms
}

func (m *MemoryKeyword) compactPostingsLocked(remap []uint32) {
	for term, plist := range m.postings {
		kept := plist[:0]
		for _, p := range plist {
			if m.live[p.slot] {
				p.slot = remap[p.slot]
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(m.postings, term)
			continue
		}
		if cap(kept) > len(kept)*2 {
			kept = slices.Clone(kept)
		}
		m.postings[term] = kept
	}
}

// Index implements KeywordBackend; re-indexing an id replaces its entry.
func (m *MemoryKeyword) Index(ctx context.Context, id, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tokens := keywordTokens(text)
	tf := make(map[string]int, len(tokens))
	for _, t := range tokens {
		tf[t]++
	}
	terms := make([]string, 0, len(tf))
	for term := range tf {
		terms = append(terms, term)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if priorSlot, ok := m.docByID[id]; ok {
		m.removeSlotLocked(id, priorSlot)
	}
	slot := uint32(len(m.docIDs))
	m.docIDs = append(m.docIDs, id)
	m.live = append(m.live, true)
	m.docLens = append(m.docLens, len(tokens))
	m.docTerms = append(m.docTerms, terms)
	m.docByID[id] = slot
	m.totalLen += len(tokens)
	for term, count := range tf {
		m.totals[term]++
		m.postings[term] = append(m.postings[term], kwPosting{slot: slot, tf: count})
	}
	m.maybeCompactLocked()
	return nil
}

// Delete implements [KeywordBackend].
func (m *MemoryKeyword) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	slot, ok := m.docByID[id]
	if !ok {
		return nil
	}
	m.removeSlotLocked(id, slot)
	m.maybeCompactLocked()
	return nil
}

func uniqueKeywordTerms(text string) []string {
	terms := keywordTokens(text)
	seen := make(map[string]bool, len(terms))
	unique := terms[:0]
	for _, term := range terms {
		if !seen[term] {
			seen[term] = true
			unique = append(unique, term)
		}
	}
	return unique
}

// Search implements KeywordBackend; a document with no matching term is not
// returned.
func (m *MemoryKeyword) Search(ctx context.Context, text string, top int) ([]KeywordHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	top = defaultTop(top)
	terms := uniqueKeywordTerms(text)
	if len(terms) == 0 {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.docByID) == 0 {
		return nil, nil
	}
	scores, err := m.scoreTermsLocked(ctx, terms)
	if err != nil || len(scores) == 0 {
		return nil, err
	}
	return m.topKeywordHitsLocked(scores, top), nil
}

func (m *MemoryKeyword) scoreTermsLocked(ctx context.Context, terms []string) (map[uint32]float64, error) {
	totalDocs := float64(len(m.docByID))
	invAvg := 1.5 / avgLen(m)
	var scores map[uint32]float64
	for _, term := range terms {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		df := m.totals[term]
		plist := m.postings[term]
		if df == 0 || len(plist) == 0 {
			continue
		}
		if scores == nil {
			scores = make(map[uint32]float64, len(plist))
		}
		idf := max(logBase(totalDocs/float64(df)), 0.0001)
		if err := m.accumulateBM25Locked(ctx, plist, idf, invAvg, scores); err != nil {
			return nil, err
		}
	}
	return scores, nil
}

func (m *MemoryKeyword) accumulateBM25Locked(ctx context.Context, plist []kwPosting, idf, invAvg float64, scores map[uint32]float64) error {
	for i, p := range plist {
		if i&1023 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if !m.live[p.slot] {
			continue
		}
		tf := float64(p.tf)
		tfNorm := tf / (tf + 0.5 + float64(m.docLens[p.slot])*invAvg)
		scores[p.slot] += idf * tfNorm
	}
	return nil
}

func (m *MemoryKeyword) topKeywordHitsLocked(scores map[uint32]float64, top int) []KeywordHit {
	type scored struct {
		id    string
		score float64
	}
	hits := make([]scored, 0, len(scores))
	for slot, s := range scores {
		if s > 0 {
			hits = append(hits, scored{id: m.docIDs[slot], score: s})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score == hits[j].score {
			return hits[i].id < hits[j].id
		}
		return hits[i].score > hits[j].score
	})
	if len(hits) > top {
		hits = hits[:top]
	}
	out := make([]KeywordHit, len(hits))
	for i, h := range hits {
		out[i] = KeywordHit{ChunkID: h.id, Score: h.score}
	}
	return out
}

func avgLen(m *MemoryKeyword) float64 {
	if len(m.docByID) == 0 {
		return 1
	}
	avg := float64(m.totalLen) / float64(len(m.docByID))
	if avg < 1 {
		return 1
	}
	return avg
}

func keywordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

func keywordTokens(s string) []string {
	lower := strings.ToLower(s)
	return strings.FieldsFunc(lower, func(r rune) bool {
		return !keywordRune(r)
	})
}

func logBase(x float64) float64 {
	if x <= 1 {
		return 0
	}
	y := (x - 1) / (x + 1)
	y2 := y * y
	return 2 * y * (1 + y2/3 + y2*y2/5)
}

var _ KeywordBackend = (*MemoryKeyword)(nil)
