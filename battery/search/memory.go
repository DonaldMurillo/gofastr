package search

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/deepcopy"
)

// Memory is an in-memory search backend suitable for tests and small
// examples.
type Memory struct {
	mu            sync.RWMutex
	docs          map[string]uint32
	slots         []memSlot
	postings      map[string][]memPosting
	termDF        map[string]int
	plainVocab    []string
	compoundVocab []string
	vocabDirty    bool
	deadOps       int

	closeOnce       sync.Once
	unregisterErase func()
}

type memSlot struct {
	doc  Document
	tf   map[string]int
	live bool
}

type memPosting struct {
	slot  uint32
	count int
}

// NewMemory creates an empty in-memory search index and registers its
// store eraser.
func NewMemory() *Memory {
	m := &Memory{
		docs:     make(map[string]uint32),
		postings: make(map[string][]memPosting),
		termDF:   make(map[string]int),
	}
	_, m.unregisterErase = datexport.RegisterStoreEraser(datexport.StoreEraser{
		Name:   "search:memory",
		Source: "search",
		Erase:  m.eraseOwner,
	})
	return m
}

// Close unregisters the index's store eraser, so an erasure no longer
// reaches it.
func (m *Memory) Close() error {
	m.closeOnce.Do(m.unregisterErase)
	return nil
}

func (m *Memory) removeSlotLocked(id string, slot uint32) {
	s := &m.slots[slot]
	if !s.live {
		return
	}
	for term := range s.tf {
		m.termDF[term]--
		if m.termDF[term] <= 0 {
			delete(m.termDF, term)
			delete(m.postings, term)
			m.vocabDirty = true
		}
	}
	*s = memSlot{}
	delete(m.docs, id)
	m.deadOps++
}

func (m *Memory) maybeCompactLocked() {
	if m.deadOps < 64 || m.deadOps <= len(m.docs) {
		return
	}
	remap, newSlots := m.compactSlotsLocked()
	m.compactPostingsLocked(remap)
	m.slots = newSlots
	m.deadOps = 0
}

func (m *Memory) compactSlotsLocked() ([]uint32, []memSlot) {
	remap := make([]uint32, len(m.slots))
	newSlots := make([]memSlot, 0, len(m.docs))
	for oldSlot := range m.slots {
		if !m.slots[oldSlot].live {
			continue
		}
		ns := uint32(len(newSlots))
		remap[oldSlot] = ns
		s := m.slots[oldSlot]
		newSlots = append(newSlots, s)
		m.docs[s.doc.ID] = ns
	}
	return remap, newSlots
}

func (m *Memory) compactPostingsLocked(remap []uint32) {
	for term, plist := range m.postings {
		kept := plist[:0]
		for _, p := range plist {
			if m.slots[p.slot].live {
				p.slot = remap[p.slot]
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(m.postings, term)
			m.vocabDirty = true
			continue
		}
		if cap(kept) > len(kept)*2 {
			kept = slices.Clone(kept)
		}
		m.postings[term] = kept
	}
}

func (m *Memory) rebuildVocabLocked() {
	if !m.vocabDirty {
		return
	}
	m.plainVocab = m.plainVocab[:0]
	m.compoundVocab = m.compoundVocab[:0]
	for term := range m.termDF {
		if strings.ContainsAny(term, "-_") {
			m.compoundVocab = append(m.compoundVocab, term)
		} else {
			m.plainVocab = append(m.plainVocab, term)
		}
	}
	slices.Sort(m.plainVocab)
	slices.Sort(m.compoundVocab)
	m.vocabDirty = false
}

func (m *Memory) eraseOwner(ctx context.Context, owner string, dryRun bool) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if owner == "" {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, slot := range m.docs {
		if m.slots[slot].doc.Owner != owner {
			continue
		}
		n++
		if !dryRun {
			m.removeSlotLocked(id, slot)
		}
	}
	if !dryRun && n > 0 {
		m.maybeCompactLocked()
	}
	return n, nil
}

// Index inserts or replaces a document.
func (m *Memory) Index(ctx context.Context, doc Document) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := marshalFields(doc.Fields); err != nil {
		return err
	}
	doc.Fields = deepcopy.Value(doc.Fields).(map[string]any)
	words := docWords(doc.Text + " " + fieldsText(doc.Fields))
	tf := make(map[string]int, len(words))
	for _, w := range words {
		tf[w]++
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if priorSlot, ok := m.docs[doc.ID]; ok {
		m.removeSlotLocked(doc.ID, priorSlot)
	}
	slot := uint32(len(m.slots))
	m.slots = append(m.slots, memSlot{doc: doc, tf: tf, live: true})
	m.docs[doc.ID] = slot
	for term, count := range tf {
		if m.termDF[term] == 0 {
			m.vocabDirty = true
		}
		m.termDF[term]++
		m.postings[term] = append(m.postings[term], memPosting{slot: slot, count: count})
	}
	m.maybeCompactLocked()
	return nil
}

// Delete removes a document by ID.
func (m *Memory) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if slot, ok := m.docs[id]; ok {
		m.removeSlotLocked(id, slot)
		m.maybeCompactLocked()
	}
	return nil
}

const maxQueryTerms = 64

// Search returns documents whose text or string fields hold every query
// term as a word, the last term as the start of a word: the terms and the
// words split the way the SQL backends split them (queryTerms), with no
// stemming.
func (m *Memory) Search(ctx context.Context, query Query) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateFieldEquals(query.FieldEquals); err != nil {
		return nil, err
	}

	terms := queryTerms(query.Text)
	if len(terms) == 0 && len(strings.Fields(query.Text)) > 0 {
		return nil, nil
	}

	if err := m.rLockFresh(ctx, len(terms) > 0); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()

	scored, err := m.searchLocked(ctx, query, terms)
	if err != nil || len(scored) == 0 {
		return nil, err
	}
	chosen := m.selectResultSlots(scored, query.Offset, query.Limit)
	if len(chosen) == 0 {
		return nil, nil
	}
	page := make([]Result, len(chosen))
	for i, c := range chosen {
		doc := m.slots[c.slot].doc
		doc.Fields = deepcopy.Value(doc.Fields).(map[string]any)
		page[i] = Result{Document: doc, Score: c.score}
	}
	return page, nil
}

// rLockFresh returns holding the read lock, with the vocabulary up to date if
// needVocab is set. On error it holds no lock.
func (m *Memory) rLockFresh(ctx context.Context, needVocab bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.mu.RLock()
		if !needVocab || !m.vocabDirty {
			return nil
		}
		m.mu.RUnlock()
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return err
		}
		m.rebuildVocabLocked()
		m.mu.Unlock()
	}
}

func (m *Memory) selectResultSlots(scored []memScoredSlot, rawOffset, limit int) []memScoredSlot {
	offset := max(rawOffset, 0)
	if offset >= len(scored) {
		return nil
	}
	if limit > 0 && offset+limit > offset && offset+limit < len(scored) {
		return topKScoredSlots(scored, m.slots, offset+limit)[offset:]
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score == scored[j].score {
			return m.slots[scored[i].slot].doc.ID < m.slots[scored[j].slot].doc.ID
		}
		return scored[i].score > scored[j].score
	})
	end := len(scored)
	if limit > 0 && offset+limit >= offset && offset+limit < end {
		end = offset + limit
	}
	return scored[offset:end]
}

type memScoredSlot struct {
	slot  uint32
	score float64
}

func worseMemSlot(a, b memScoredSlot, slots []memSlot) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	return slots[a.slot].doc.ID > slots[b.slot].doc.ID
}

func memSlotSiftUp(h []memScoredSlot, slots []memSlot, i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !worseMemSlot(h[i], h[p], slots) {
			return
		}
		h[i], h[p] = h[p], h[i]
		i = p
	}
}

func memSlotSiftDown(h []memScoredSlot, slots []memSlot, i int) {
	n := len(h)
	for {
		l := 2*i + 1
		if l >= n {
			return
		}
		w := l
		if r := l + 1; r < n && worseMemSlot(h[r], h[l], slots) {
			w = r
		}
		if !worseMemSlot(h[w], h[i], slots) {
			return
		}
		h[i], h[w] = h[w], h[i]
		i = w
	}
}

func topKScoredSlots(items []memScoredSlot, slots []memSlot, k int) []memScoredSlot {
	h := make([]memScoredSlot, 0, k)
	for _, it := range items {
		if len(h) < k {
			h = append(h, it)
			memSlotSiftUp(h, slots, len(h)-1)
		} else if worseMemSlot(h[0], it, slots) {
			h[0] = it
			memSlotSiftDown(h, slots, 0)
		}
	}
	out := make([]memScoredSlot, len(h))
	for i := len(h) - 1; i >= 0; i-- {
		out[i] = h[0]
		last := len(h) - 1
		h[0] = h[last]
		h = h[:last]
		if len(h) > 0 {
			memSlotSiftDown(h, slots, 0)
		}
	}
	return out
}

func (m *Memory) slotMatchesFilter(s *memSlot, query Query) bool {
	if !s.live {
		return false
	}
	if query.Type != "" && s.doc.Type != query.Type {
		return false
	}
	return matchesFields(s.doc.Fields, query.FieldEquals)
}

func (m *Memory) searchLocked(ctx context.Context, query Query, terms []string) ([]memScoredSlot, error) {
	if len(m.docs) == 0 {
		return nil, nil
	}
	if len(terms) == 0 {
		return m.searchAllLocked(ctx, query)
	}
	if len(terms) == 1 {
		return m.searchSingleTermLocked(ctx, query, terms[0])
	}
	return m.searchMultiTermLocked(ctx, query, terms[:len(terms)-1], terms[len(terms)-1])
}

func (m *Memory) searchAllLocked(ctx context.Context, query Query) ([]memScoredSlot, error) {
	results := make([]memScoredSlot, 0, len(m.docs))
	i := 0
	for _, slot := range m.docs {
		if i&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		i++
		if m.slotMatchesFilter(&m.slots[slot], query) {
			results = append(results, memScoredSlot{slot: slot, score: 1})
		}
	}
	return results, nil
}

func (m *Memory) rarestTermIndexLocked(terms []string) (int, int) {
	seedIdx := 0
	seedLen := len(m.postings[terms[0]])
	if seedLen == 0 {
		return -1, 0
	}
	for i := 1; i < len(terms); i++ {
		n := len(m.postings[terms[i]])
		if n == 0 {
			return -1, 0
		}
		if n < seedLen {
			seedLen = n
			seedIdx = i
		}
	}
	return seedIdx, seedLen
}

func scoreExactTerms(tf map[string]int, exactTerms []string, skipIdx int) (float64, bool) {
	var sum float64
	for j, t := range exactTerms {
		if j == skipIdx {
			continue
		}
		c := tf[t]
		if c == 0 {
			return 0, false
		}
		sum += float64(c)
	}
	return sum, true
}

func (m *Memory) searchMultiTermLocked(ctx context.Context, query Query, exactTerms []string, lastTerm string) ([]memScoredSlot, error) {
	seedIdx, seedLen := m.rarestTermIndexLocked(exactTerms)
	if seedIdx < 0 {
		return nil, nil
	}
	prefixVocab := m.prefixTermsLocked(lastTerm)
	if len(prefixVocab) == 0 {
		return nil, nil
	}
	cands, err := m.seedExactCandidatesLocked(ctx, query, exactTerms, seedIdx, seedLen)
	if err != nil || len(cands) == 0 {
		return nil, err
	}
	return m.scorePrefixCandidatesLocked(ctx, cands, prefixVocab)
}

func (m *Memory) seedExactCandidatesLocked(ctx context.Context, query Query, exactTerms []string, seedIdx, seedLen int) ([]memScoredSlot, error) {
	cands := make([]memScoredSlot, 0, seedLen)
	for i, p := range m.postings[exactTerms[seedIdx]] {
		if i&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s := &m.slots[p.slot]
		if !m.slotMatchesFilter(s, query) {
			continue
		}
		extra, ok := scoreExactTerms(s.tf, exactTerms, seedIdx)
		if !ok {
			continue
		}
		cands = append(cands, memScoredSlot{slot: p.slot, score: float64(p.count) + extra})
	}
	return cands, nil
}

func (m *Memory) scorePrefixCandidatesLocked(ctx context.Context, cands []memScoredSlot, prefixVocab []string) ([]memScoredSlot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(prefixVocab) == 1 {
		return m.scoreSinglePrefixVocabLocked(cands, prefixVocab[0]), nil
	}
	candIdx := make(map[uint32]int, len(cands))
	for i, c := range cands {
		candIdx[c.slot] = i
	}
	prefixCounts := make([]int, len(cands))
	for i, vt := range prefixVocab {
		if i&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, p := range m.postings[vt] {
			if ci, ok := candIdx[p.slot]; ok {
				prefixCounts[ci] += p.count
			}
		}
	}
	kept := cands[:0]
	for i, c := range cands {
		if prefixCounts[i] > 0 {
			c.score += float64(prefixCounts[i])
			kept = append(kept, c)
		}
	}
	return kept, nil
}

func (m *Memory) scoreSinglePrefixVocabLocked(cands []memScoredSlot, vt string) []memScoredSlot {
	kept := cands[:0]
	for _, c := range cands {
		if cnt := m.slots[c.slot].tf[vt]; cnt > 0 {
			c.score += float64(cnt)
			kept = append(kept, c)
		}
	}
	return kept
}

func (m *Memory) searchSingleTermLocked(ctx context.Context, query Query, lastTerm string) ([]memScoredSlot, error) {
	prefixVocab := m.prefixTermsLocked(lastTerm)
	if len(prefixVocab) == 0 {
		return nil, nil
	}
	if len(prefixVocab) == 1 {
		return m.searchSinglePostingLocked(ctx, query, m.postings[prefixVocab[0]])
	}
	scores := make(map[uint32]int)
	for _, vt := range prefixVocab {
		if err := m.accumulatePostingScoresLocked(ctx, query, m.postings[vt], scores); err != nil {
			return nil, err
		}
	}
	if len(scores) == 0 {
		return nil, nil
	}
	results := make([]memScoredSlot, 0, len(scores))
	for slot, count := range scores {
		results = append(results, memScoredSlot{slot: slot, score: float64(count)})
	}
	return results, nil
}

func (m *Memory) searchSinglePostingLocked(ctx context.Context, query Query, plist []memPosting) ([]memScoredSlot, error) {
	results := make([]memScoredSlot, 0, len(plist))
	for i, p := range plist {
		if i&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if m.slotMatchesFilter(&m.slots[p.slot], query) {
			results = append(results, memScoredSlot{slot: p.slot, score: float64(p.count)})
		}
	}
	return results, nil
}

func (m *Memory) accumulatePostingScoresLocked(ctx context.Context, query Query, plist []memPosting, scores map[uint32]int) error {
	for i, p := range plist {
		if i&1023 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if m.slotMatchesFilter(&m.slots[p.slot], query) {
			scores[p.slot] += p.count
		}
	}
	return nil
}

func (m *Memory) prefixTermsLocked(prefix string) []string {
	vocab := m.plainVocab
	if strings.ContainsAny(prefix, "-_") {
		vocab = m.compoundVocab
	}
	lo, _ := slices.BinarySearch(vocab, prefix)
	hi := lo
	for hi < len(vocab) && strings.HasPrefix(vocab[hi], prefix) {
		hi++
	}
	return vocab[lo:hi]
}

func docWords(text string) []string {
	var words []string
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return !termRune(r) }) {
		w := sanitizeTsTerm(part)
		words = append(words, w)
		if strings.ContainsAny(w, "-_") {
			for _, sub := range strings.FieldsFunc(w, func(r rune) bool { return r == '-' || r == '_' }) {
				words = append(words, sub)
			}
		}
	}
	return words
}

func fieldsText(fields map[string]any) string {
	if len(fields) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if s, ok := fields[k].(string); ok {
			sb.WriteByte(' ')
			sb.WriteString(s)
		}
	}
	return sb.String()
}

func matchesFields(fields map[string]any, want map[string]string) bool {
	for k, v := range want {
		got, ok := fields[k].(string)
		if !ok || got != v {
			return false
		}
	}
	return true
}

// CheckDeployShape warns that the index lives in this process: each replica
// finds only what was indexed through it, and a stop loses it all.
func (m *Memory) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	fix := "Use search.NewPostgres or search.NewSQLiteFTS on the app's database."
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Problem: fmt.Sprintf("Each of the %d replicas keeps its own search.Memory index, so a document indexed through one is not found through the others.", shape.Replicas),
			Fix:     fix,
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Problem: "The search.Memory index is lost each time the host stops the idle app, until it is indexed again.",
			Fix:     fix,
		})
	}
	return out
}
