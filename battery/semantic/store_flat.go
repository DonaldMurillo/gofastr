package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/deepcopy"
)

type FlatStore struct {
	mu     sync.RWMutex
	dim    int
	model  string
	chunks []Chunk
	byDoc  map[string][]int
	byID   map[string]int
	docAt  []int
}

// NewFlatStore returns an empty store sized for vectors of dimension dim.
// It records dim and model to validate snapshots on load.
func NewFlatStore(dim int, model string) *FlatStore {
	return &FlatStore{
		dim:   dim,
		model: model,
		byDoc: make(map[string][]int),
		byID:  make(map[string]int),
	}
}

// Add stores copies of validated chunks with normalized vectors, all or none.
func (s *FlatStore) Add(_ context.Context, chunks []Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dim := s.dim
	if dim == 0 && len(chunks[0].Vec) > 0 {
		dim = len(chunks[0].Vec)
	}
	if dim == 0 {
		return errEmptyVector
	}
	for _, c := range chunks {
		if len(c.Vec) != dim {
			return errVecDim(dim, len(c.Vec))
		}
		if err := finiteVector(c.Vec); err != nil {
			return err
		}
	}
	if s.byDoc == nil {
		s.byDoc = make(map[string][]int)
	}
	if s.byID == nil {
		s.byID = make(map[string]int)
	}
	s.dim = dim
	for _, c := range chunks {
		c = cloneChunk(c)
		normalize(c.Vec)
		s.appendChunkLocked(c)
	}
	return nil
}

func (s *FlatStore) appendChunkLocked(c Chunk) {
	idx := len(s.chunks)
	s.chunks = append(s.chunks, c)
	s.byDoc[c.DocID] = append(s.byDoc[c.DocID], idx)
	s.docAt = append(s.docAt, len(s.byDoc[c.DocID])-1)
	if _, exists := s.byID[c.ID]; !exists {
		s.byID[c.ID] = idx
	}
}

// RemoveDoc deletes every chunk of docID in O(k) swap-remove operations. While
// any two chunks share an ID it keeps the chunks' order instead, so ChunkByID
// goes on returning the one stored first.
func (s *FlatStore) RemoveDoc(_ context.Context, docID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	positions, ok := s.byDoc[docID]
	if !ok || len(positions) == 0 {
		return nil
	}
	if len(s.byID) < len(s.chunks) {
		s.removeDocInOrderLocked(docID)
		return nil
	}
	delete(s.byDoc, docID)
	slices.Sort(positions)
	for i := len(positions) - 1; i >= 0; i-- {
		s.swapRemoveChunkLocked(positions[i])
	}
	return nil
}

func (s *FlatStore) removeDocInOrderLocked(docID string) {
	all := s.chunks
	s.chunks, s.docAt = all[:0], s.docAt[:0]
	clear(s.byDoc)
	clear(s.byID)
	for _, c := range all {
		if c.DocID != docID {
			s.appendChunkLocked(c)
		}
	}
	clear(all[len(s.chunks):])
}

func (s *FlatStore) swapRemoveChunkLocked(p int) {
	delete(s.byID, s.chunks[p].ID)
	last := len(s.chunks) - 1
	if p != last {
		s.relocateTailChunkLocked(last, p)
	}
	s.chunks[last] = Chunk{}
	s.chunks = s.chunks[:last]
	if len(s.docAt) > last {
		s.docAt = s.docAt[:last]
	}
}

func (s *FlatStore) relocateTailChunkLocked(last, dst int) {
	moved := s.chunks[last]
	s.chunks[dst] = moved
	if last < len(s.docAt) {
		j := s.docAt[last]
		if pos := s.byDoc[moved.DocID]; j >= 0 && j < len(pos) && pos[j] == last {
			pos[j] = dst
		}
		s.docAt[dst] = j
	}
	if idx, exists := s.byID[moved.ID]; exists && idx == last {
		s.byID[moved.ID] = dst
	}
}

type scoredIdx struct {
	idx   int
	score float64
	id    string
}

func worseHit(a, b scoredIdx) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	return a.id > b.id
}

func siftUpWorst(h []scoredIdx, i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !worseHit(h[i], h[p]) {
			return
		}
		h[i], h[p] = h[p], h[i]
		i = p
	}
}

func siftDownWorst(h []scoredIdx, i int) {
	n := len(h)
	for {
		l := 2*i + 1
		if l >= n {
			return
		}
		worst := l
		if r := l + 1; r < n && worseHit(h[r], h[l]) {
			worst = r
		}
		if !worseHit(h[worst], h[i]) {
			return
		}
		h[i], h[worst] = h[worst], h[i]
		i = worst
	}
}

// Candidates returns up to top chunks by cosine similarity to qv inside
// filter.
func (s *FlatStore) Candidates(ctx context.Context, qv []float32, filter Filter, top int) ([]Hit, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := finiteVector(qv); err != nil {
		return nil, err
	}
	if s.dim != 0 && len(qv) != s.dim {
		return nil, errVecDim(s.dim, len(qv))
	}
	top = defaultTop(top)
	var qStack [256]float32
	q := qStack[:0]
	if len(qv) <= len(qStack) {
		q = qStack[:len(qv)]
	} else {
		q = make([]float32, len(qv))
	}
	copy(q, qv)
	normalize(q)

	var hStack [64]scoredIdx
	heap, err := s.scanCandidatesLocked(ctx, q, newFilterMatcher(filter), top, hStack[:0])
	if err != nil {
		return nil, err
	}
	return s.drainTopKHitsLocked(heap), nil
}

func (s *FlatStore) scanCandidatesLocked(ctx context.Context, q []float32, match *filterMatcher, top int, hStack []scoredIdx) ([]scoredIdx, error) {
	k := min(top, len(s.chunks))
	heap := hStack
	if k > cap(hStack) {
		heap = make([]scoredIdx, 0, k)
	}
	for i := range s.chunks {
		if i&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c := &s.chunks[i]
		if !match.matches(c) {
			continue
		}
		heap = pushTopKCandidate(heap, top, scoredIdx{idx: i, score: float64(dot(q, c.Vec)), id: c.ID})
	}
	return heap, nil
}

func pushTopKCandidate(heap []scoredIdx, top int, cand scoredIdx) []scoredIdx {
	if len(heap) < top {
		heap = append(heap, cand)
		siftUpWorst(heap, len(heap)-1)
		return heap
	}
	if worseHit(heap[0], cand) {
		heap[0] = cand
		siftDownWorst(heap, 0)
	}
	return heap
}

func (s *FlatStore) drainTopKHitsLocked(heap []scoredIdx) []Hit {
	hits := make([]Hit, len(heap))
	for i := len(heap) - 1; i >= 0; i-- {
		worst := heap[0]
		hits[i] = Hit{
			Chunk:  cloneChunk(s.chunks[worst.idx]),
			Score:  worst.score,
			Reason: "vec",
		}
		last := len(heap) - 1
		heap[0] = heap[last]
		heap = heap[:last]
		if len(heap) > 0 {
			siftDownWorst(heap, 0)
		}
	}
	return hits
}

// Stats returns a snapshot of store state.
func (s *FlatStore) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Stats{
		Docs:   len(s.byDoc),
		Chunks: len(s.chunks),
		Dim:    s.dim,
		Model:  s.model,
	}
}

// ChunkIDsForDoc returns the IDs of every chunk of docID.
func (s *FlatStore) ChunkIDsForDoc(docID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	positions := s.byDoc[docID]
	out := make([]string, 0, len(positions))
	for _, p := range positions {
		out = append(out, s.chunks[p].ID)
	}
	return out, nil
}

// ChunkByID returns the chunk with the given ID in O(1).
func (s *FlatStore) ChunkByID(id string) (Chunk, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if idx, ok := s.byID[id]; ok && idx < len(s.chunks) && s.chunks[idx].ID == id {
		return cloneChunk(s.chunks[idx]), true
	}
	return Chunk{}, false
}

// AllChunks returns a copy of every stored chunk.
func (s *FlatStore) AllChunks() []Chunk {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Chunk, len(s.chunks))
	for i, c := range s.chunks {
		out[i] = cloneChunk(c)
	}
	return out
}

type filterMatcher struct {
	source, kind string
	wants        []metaWant
}

type metaWant struct {
	key   string
	raw   any
	json  any
	num   canonNumber
	isNum bool
	ok    bool
}

func newFilterMatcher(f Filter) *filterMatcher {
	m := &filterMatcher{source: f.Source, kind: f.Kind}
	if len(f.MetaMatch) == 0 {
		return m
	}
	m.wants = make([]metaWant, 0, len(f.MetaMatch))
	for k, want := range f.MetaMatch {
		w := metaWant{key: k, raw: want}
		if cn, ok := canonFromAny(want); ok {
			w.num, w.isNum, w.json, w.ok = cn, true, cn, true
		} else if v, ok := asJSONValue(want); ok {
			w.json, w.ok = canonJSON(v), true
			if cn, isCN := w.json.(canonNumber); isCN && cn.ok {
				w.num, w.isNum = cn, true
			}
		}
		m.wants = append(m.wants, w)
	}
	return m
}

func (m *filterMatcher) matches(c *Chunk) bool {
	if m.source != "" && c.Source != m.source {
		return false
	}
	if m.kind != "" {
		got, _ := c.Metadata["kind"].(string)
		if got != m.kind {
			return false
		}
	}
	for i := range m.wants {
		w := &m.wants[i]
		got, ok := c.Metadata[w.key]
		if !ok || !w.equals(got) {
			return false
		}
	}
	return true
}

func scalarEquals(want, got any) (equal, decided bool) {
	switch wv := want.(type) {
	case string:
		if gv, ok := got.(string); ok {
			return gv == wv, true
		}
		return false, plainScalar(got)
	case bool:
		if gv, ok := got.(bool); ok {
			return gv == wv, true
		}
		return false, plainScalar(got)
	case nil:
		return got == nil, got == nil || plainScalar(got)
	}
	return false, false
}

func (w *metaWant) equals(got any) bool {
	if eq, decided := scalarEquals(w.raw, got); decided {
		return eq
	}
	if w.isNum {
		if gn, ok := canonFromAny(got); ok {
			return gn == w.num
		}
		if plainScalar(got) {
			return false
		}
	}
	if reflect.DeepEqual(got, w.raw) {
		return true
	}
	if !w.ok || (plainScalar(got) && plainScalar(w.raw)) {
		return false
	}
	g, ok := asJSONValue(got)
	return ok && jsonValueEqual(g, w.json)
}

func canonFromAny(v any) (canonNumber, bool) {
	var buf [32]byte
	switch x := v.(type) {
	case int:
		return canonOf(json.Number(strconv.AppendInt(buf[:0], int64(x), 10))), true
	case int8:
		return canonOf(json.Number(strconv.AppendInt(buf[:0], int64(x), 10))), true
	case int16:
		return canonOf(json.Number(strconv.AppendInt(buf[:0], int64(x), 10))), true
	case int32:
		return canonOf(json.Number(strconv.AppendInt(buf[:0], int64(x), 10))), true
	case int64:
		return canonOf(json.Number(strconv.AppendInt(buf[:0], x, 10))), true
	case uint:
		return canonOf(json.Number(strconv.AppendUint(buf[:0], uint64(x), 10))), true
	case uint8:
		return canonOf(json.Number(strconv.AppendUint(buf[:0], uint64(x), 10))), true
	case uint16:
		return canonOf(json.Number(strconv.AppendUint(buf[:0], uint64(x), 10))), true
	case uint32:
		return canonOf(json.Number(strconv.AppendUint(buf[:0], uint64(x), 10))), true
	case uint64:
		return canonOf(json.Number(strconv.AppendUint(buf[:0], x, 10))), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return canonNumber{}, false
		}
		return canonOf(json.Number(strconv.AppendFloat(buf[:0], x, 'g', -1, 64))), true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return canonNumber{}, false
		}
		return canonOf(json.Number(strconv.AppendFloat(buf[:0], f, 'g', -1, 32))), true
	case json.Number:
		if !validJSONNumber(string(x)) {
			return canonNumber{}, false
		}
		c := canonOf(x)
		return c, c.ok
	}
	return canonNumber{}, false
}

// validJSONNumber reports whether json.Marshal takes s as a json.Number; it
// writes an empty one as 0.
func validJSONNumber(s string) bool {
	if s == "" {
		return true
	}
	return (s[0] == '-' || '0' <= s[0] && s[0] <= '9') && json.Valid([]byte(s))
}

func asJSONValue(v any) (any, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	return out, dec.Decode(&out) == nil
}

type canonNumber struct {
	neg    bool
	digits string
	exp    int64
	ok     bool
}

func canonOf(literal json.Number) canonNumber {
	s := string(literal)
	neg := strings.HasPrefix(s, "-")
	mantissa, expText, hasExp := strings.Cut(strings.ToLower(strings.TrimPrefix(s, "-")), "e")
	var exp int64
	if hasExp {
		parsed, err := strconv.ParseInt(expText, 10, 64)
		if err != nil {
			return canonNumber{}
		}
		exp = parsed
	}
	integer, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(integer+fraction, "0")
	exp -= int64(len(fraction))
	trimmed := strings.TrimRight(digits, "0")
	exp += int64(len(digits) - len(trimmed))
	if trimmed == "" {
		return canonNumber{ok: true}
	}
	return canonNumber{neg: neg, digits: trimmed, exp: exp, ok: true}
}

func canonJSON(v any) any {
	switch x := v.(type) {
	case json.Number:
		return canonOf(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = canonJSON(x[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = canonJSON(e)
		}
		return out
	}
	return v
}

func jsonValueEqual(a, b any) bool {
	switch av := a.(type) {
	case json.Number:
		bv, ok := b.(canonNumber)
		return ok && bv.ok && canonOf(av) == bv
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !jsonValueEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, x := range av {
			y, ok := bv[k]
			if !ok || !jsonValueEqual(x, y) {
				return false
			}
		}
		return true
	}
	return a == b
}

func plainScalar(v any) bool {
	switch v.(type) {
	case nil, string, bool:
		return true
	}
	return false
}

func normalize(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	norm := math.Sqrt(sum)
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func errVecDim(want, got int) error {
	return &dimError{want: want, got: got}
}

type dimError struct{ want, got int }

func (e *dimError) Error() string {
	return "semantic: vector dimension mismatch (want " + strconv.Itoa(e.want) + ", got " + strconv.Itoa(e.got) + ")"
}

var _ Store = (*FlatStore)(nil)

func cloneChunk(c Chunk) Chunk {
	c.Vec = slices.Clone(c.Vec)
	if c.Metadata != nil {
		c.Metadata = deepcopy.Map(c.Metadata)
	}
	return c
}

var errEmptyVector = errors.New("semantic: vector is empty")

func finiteVector(v []float32) error {
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return errors.New("semantic: vector coordinates must be finite")
		}
	}
	return nil
}
