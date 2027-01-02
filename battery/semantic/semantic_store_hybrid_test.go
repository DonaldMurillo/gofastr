package semantic

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	_         snapshotter = (*FlatStore)(nil)
	_         chunkLister = (*FlatStore)(nil)
	chunkCols             = []string{"id", "doc_id", "source", "text", "offset_start", "offset_end", "meta", "embedding", "owner"}
)

func openPgVector(t *testing.T) *sql.DB { t.Helper(); return pgtest.DB(t) }

func TestTSQueryAnySkipsOversizeLexemes(t *testing.T) {
	maxTok := strings.Repeat("a", maxTSQueryLexemeBytes)
	overTok := strings.Repeat("b", maxTSQueryLexemeBytes+1)
	if got := tsqueryAny([]string{overTok}); got != "" {
		t.Fatalf("oversize-only tsquery = %q, want empty", got)
	}
	if got, want := tsqueryAny([]string{"alpha", overTok, maxTok}), "'alpha' | '"+maxTok+"'"; got != want {
		t.Fatalf("mixed tsquery = %q, want %q", got, want)
	}
}

func newPgStoreCfg(t *testing.T, db *sql.DB, cfg PgVectorConfig) *PgVectorStore {
	t.Helper()
	s := must(NewPgVector(db, cfg))(t)
	mustNoErr(t, s.EnsureSchema(bg))
	return s
}

func newPgStore(t *testing.T, dim int) *PgVectorStore {
	t.Helper()
	return newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: dim, Model: "test"})
}

func vec3(a, b, c float32) []float32 { return []float32{a, b, c} }
func approxEqual(a, b float64) bool  { return math.Abs(a-b) < 1e-4 }

func hitIDs(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Chunk.ID
	}
	return out
}

func cloneChunks(in []Chunk) []Chunk {
	out := make([]Chunk, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Vec = slices.Clone(in[i].Vec)
	}
	return out
}

func docTexts(t *testing.T, s *PgVectorStore, docID string) []string {
	t.Helper()
	var out []string
	for _, id := range must(s.ChunkIDsForDoc(docID))(t) {
		c, ok := s.ChunkByID(id)
		mustIf(t, !ok, "chunk %q not readable", id)
		out = append(out, c.Text)
	}
	slices.Sort(out)
	return out
}

func chunkTexts(t *testing.T, ch Chunker, d Document) []string {
	t.Helper()
	out := textsOf(mustChunk(t, ch, d))
	slices.Sort(out)
	return out
}

var pickEmbedder = fnEmbedder{name: "test", dim: 2, fn: func(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if strings.HasPrefix(text, "decoy") || text == "needle" {
			out[i] = []float32{1, 0}
		} else {
			out[i] = []float32{0, 1}
		}
	}
	return out, nil
}}

var scaledDirs = map[string][]float32{"query": {1, 0, 0}, "alpha": {1, 0, 0}, "alpha-ii": {0.99, 0.14, 0}, "gamma": {0.7, 0, 0.71}}

func newScaledEmbedder(scale float32) Embedder {
	return fnEmbedder{name: "scaled", dim: 3, fn: func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i, text := range texts {
			v := slices.Clone(scaledDirs[text])
			for j := range v {
				v[j] *= scale
			}
			out[i] = v
		}
		return out, nil
	}}
}

var lengthReranker = fnReranker(func(_ context.Context, _ string, hits []Hit) ([]Hit, error) {
	slices.SortStableFunc(hits, func(a, b Hit) int { return len(b.Chunk.Text) - len(a.Chunk.Text) })
	for i := range hits {
		hits[i].Score, hits[i].Reason = float64(len(hits[i].Chunk.Text)), "rerank"
	}
	return hits, nil
})

type droppingKeyword struct {
	KeywordBackend
	s *PgVectorStore
}

func (k droppingKeyword) Search(ctx context.Context, text string, top int) ([]KeywordHit, error) {
	hits, err := k.KeywordBackend.Search(ctx, text, top)
	if err == nil {
		_, err = k.s.db.ExecContext(ctx, "DROP TABLE "+k.s.quotedTable)
	}
	return hits, err
}

type hostKeyword struct{ *MemoryKeyword }

type bareStore struct{}

func (bareStore) Add(context.Context, []Chunk) error                                { return nil }
func (bareStore) RemoveDoc(context.Context, string) error                           { return nil }
func (bareStore) Candidates(context.Context, []float32, Filter, int) ([]Hit, error) { return nil, nil }
func (bareStore) Stats() Stats                                                      { return Stats{} }

var errChunkListing = errors.New("chunk listing unavailable")

type listingFailureStore struct {
	*FlatStore
	fail bool
}

func (s *listingFailureStore) ChunkIDsForDoc(id string) ([]string, error) {
	if s.fail {
		return nil, errChunkListing
	}
	return s.FlatStore.ChunkIDsForDoc(id)
}

type atomicListingFailureStore struct{ *listingFailureStore }

func (s *atomicListingFailureStore) replaceDocs(ctx context.Context, _ string, ids []string, cs []Chunk) error {
	for _, id := range ids {
		if err := s.FlatStore.RemoveDoc(ctx, id); err != nil {
			return err
		}
	}
	return s.FlatStore.Add(ctx, cs)
}

func mockedHybrid(t *testing.T) (*index, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	mustNoErr(t, err)
	t.Cleanup(func() { _ = db.Close() })
	s := must(NewPgVector(db, PgVectorConfig{Dim: 2, Model: "test"}))(t)
	mock.ExpectQuery(`AS distance`).WillReturnRows(sqlmock.NewRows(append(slices.Clone(chunkCols), "distance")))
	raw := sqlmock.NewRows([]string{"id", "score"})
	for i := range candidateWidth(1) {
		raw.AddRow(fmt.Sprintf("k%d", i), 1.0)
	}
	mock.ExpectQuery(`ts_rank`).WillReturnRows(raw)
	return &index{embedder: pickEmbedder, store: s, keyword: s.Keyword()}, mock
}

// --- Hybrid / Keyword / MMR / Rerank tests ---

func TestHybridFallsBackWithoutKeyword(t *testing.T) {
	mustIf(t, len(mustQueryHits(t, openStubIndex(t, 64, doc("a", "alpha bravo")), Query{Text: "alpha", K: 5, Hybrid: true})) == 0, "no hits")
}

func TestMemoryKeywordRanksExactMatchesFirst(t *testing.T) {
	kw := NewMemoryKeyword()
	for id, text := range map[string]string{
		"doc-a": "the quick brown fox jumps over the lazy dog",
		"doc-b": "a completely different sentence about cats",
		"doc-c": "fox news but only loosely about foxes",
	} {
		mustNoErr(t, kw.Index(bg, id, text))
	}
	hits := must(kw.Search(bg, "quick brown fox", 3))(t)
	mustIf(t, len(hits) == 0 || hits[0].ChunkID != "doc-a", "top hit = %+v", hits)
}

func TestHybridQueryBoostsExactTermMatches(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(128), Keyword: NewMemoryKeyword()})
	addDocs(t, idx, doc("exact", "quokka husbandry guidelines"), doc("decoy1", "general marsupial care notes"), doc("decoy2", "kangaroo handling protocol"))
	hits := mustQueryHits(t, idx, Query{Text: "quokka husbandry", K: 3, Hybrid: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "exact" || hits[0].Reason != "hybrid", "hits = %+v", hits)
}

func TestMMRReducesNearDuplicates(t *testing.T) {
	idx := openStubIndex(t, 128,
		doc("r1", "gofastr router middleware chain"), doc("r2", "gofastr router middleware chain duplicate"),
		doc("r3", "gofastr router middleware chain triplicate"), doc("c1", "gofastr caching memory backend"),
		doc("c2", "gofastr caching redis backend"),
	)
	_ = mustQueryHits(t, idx, Query{Text: "gofastr router caching", K: 3})
	mmrd := mustQueryHits(t, idx, Query{Text: "gofastr router caching", K: 3, MMRLambda: 0.4})
	mustIf(t, !slices.ContainsFunc(mmrd, func(h Hit) bool { return strings.HasPrefix(h.Chunk.DocID, "c") }), "no diverse hit: %+v", mmrd)
	for _, h := range mmrd {
		mustIf(t, h.Reason != "mmr", "reason = %q", h.Reason)
	}
}

func TestRerankWithoutProviderErrors(t *testing.T) {
	_, err := openStubIndex(t, 32, doc("a", "anything")).Query(bg, Query{Text: "anything", Rerank: true})
	mustFail(t, err, "expected reranker error")
}

func TestRerankerReordersResults(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Reranker: lengthReranker})
	addDocs(t, idx, doc("short", "go"), doc("medium", "go and gofastr"), doc("long", "go and gofastr and more text about routing and middleware"))
	hits := mustQueryHits(t, idx, Query{Text: "go gofastr routing", K: 3, Rerank: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "long" || hits[0].Reason != "rerank", "hits = %+v", hits)
}

func TestRerankCanChangeTopOne(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Reranker: lengthReranker})
	addDocs(t, idx, doc("exact", "zebra"), doc("long", "zebra grazing beside a long dusty road at noon"))
	vec := mustQueryHits(t, idx, Query{Text: "zebra", K: 1})
	rr := mustQueryHits(t, idx, Query{Text: "zebra", K: 1, Rerank: true})
	mustIf(t, len(vec) != 1 || vec[0].Chunk.DocID != "exact" || len(rr) != 1 || rr[0].Chunk.DocID != "long", "vec=%+v rr=%+v", vec, rr)
}

func TestRerankerErrorPropagates(t *testing.T) {
	want := errors.New("rerank exploded")
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Reranker: fnReranker(func(context.Context, string, []Hit) ([]Hit, error) { return nil, want })})
	addDocs(t, idx, doc("a", "anything"))
	_, err := idx.Query(bg, Query{Text: "anything", Rerank: true})
	mustIf(t, !errors.Is(err, want), "err = %v", err)
}

func TestFuseKeepsTheVectorHitAndOrdersTies(t *testing.T) {
	out := fuseRRF([]Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}}, []Hit{{Chunk: Chunk{ID: "a"}}, {Chunk: Chunk{ID: "b"}}})
	mustIf(t, out[0].Chunk.ID != "a" || out[0].Chunk.Vec == nil, "lost vector: %+v", out[0])
	for range 50 {
		tied := fuseRRF([]Hit{{Chunk: Chunk{ID: "b"}}}, []Hit{{Chunk: Chunk{ID: "a"}}})
		mustIf(t, tied[0].Chunk.ID != "a" || tied[1].Chunk.ID != "b", "tied = %+v", tied)
	}
}

func TestMMRKeepsAKeywordOnlyHitsScore(t *testing.T) {
	out := mmr([]float32{1, 0}, []Hit{{Chunk: Chunk{ID: "kw"}, Score: 0.9}, {Chunk: Chunk{ID: "vec", Vec: []float32{0.1, 0.995}}, Score: 0.1}}, 0.1, 2)
	mustLogIf(t, out[0].Chunk.ID != "kw", "first pick = %s", out[0].Chunk.ID)
}

func TestMMRNegativeSimilarityRanks(t *testing.T) {
	hit := func(id string, x, y float32) Hit { return Hit{Chunk: Chunk{ID: id, DocID: id, Vec: []float32{x, y}}} }
	got := hitDocIDs(mmr([]float32{1, 0}, []Hit{hit("A", 0.6, 0.8), hit("C", 0.8, -0.6), hit("B", -0.6, -0.8)}, 1, 3))
	mustLogIf(t, !slices.Equal(got, []string{"A", "B", "C"}), "order = %v", got)
}

func TestMMRIgnoresQueryVectorLength(t *testing.T) {
	order := func(scale float32) []string {
		idx := openTestIndex(t, Options{Embedder: newScaledEmbedder(scale)})
		for _, id := range []string{"alpha", "alpha-ii", "gamma"} {
			addDocs(t, idx, doc(id, id))
		}
		return hitDocIDs(mustQueryHits(t, idx, Query{Text: "query", K: 2, MMRLambda: 0.6}))
	}
	unit, long := order(1), order(10)
	mustIf(t, !slices.Equal(unit, []string{"alpha", "gamma"}), "unit = %v", unit)
	mustLogIf(t, !slices.Equal(long, unit), "long = %v != %v", long, unit)
}

func TestHybridQueryReportsAFailedKeywordRead(t *testing.T) {
	lost := errors.New("connection lost while reading")
	lookup := func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery { return m.ExpectQuery(`WHERE id = ANY`) }
	noRows := func() *sqlmock.Rows { return sqlmock.NewRows(chunkCols) }
	for name, expect := range map[string]func(sqlmock.Sqlmock){
		"lookup refused": func(m sqlmock.Sqlmock) { lookup(m).WillReturnError(lost) },
		"row lost": func(m sqlmock.Sqlmock) {
			lookup(m).WillReturnRows(noRows().AddRow("k0", "d", "public", "needle", 0, 6, "{}", "[1,0]", "").RowError(0, lost))
		},
		"count refused": func(m sqlmock.Sqlmock) {
			lookup(m).WillReturnRows(noRows())
			m.ExpectQuery(`COUNT`).WillReturnError(lost)
		},
	} {
		t.Run(name, func(t *testing.T) {
			idx, mock := mockedHybrid(t)
			expect(mock)
			hits, err := idx.Query(bg, Query{Text: "needle", K: 1, Hybrid: true, Filter: Filter{Source: "public"}})
			mustLogIf(t, !errors.Is(err, lost) || mock.ExpectationsWereMet() != nil, "hits=%v err=%v", hits, err)
		})
	}
}

func TestPgHybridQueryReportsAFailedLookup(t *testing.T) {
	s := newPgStore(t, 2)
	idx := openTestIndex(t, Options{Embedder: pickEmbedder, Store: s, Keyword: droppingKeyword{s.Keyword(), s}})
	addDocs(t, idx, doc("target", "filler needle"))
	hits, err := idx.Query(bg, Query{Text: "needle", K: 1, Hybrid: true})
	mustLogIf(t, err == nil, "hits=%v without error", hits)
}

func TestHybridKeywordScopesBeforeCut(t *testing.T) {
	docs := make([]Document, 0, 100)
	for i := range 49 {
		docs = append(docs, Document{ID: fmt.Sprintf("decoy-%02d", i), Source: "public", Text: "decoy"})
	}
	docs = append(docs, Document{ID: "target", Source: "public", Text: "needle filler"})
	for i := range 50 {
		docs = append(docs, Document{ID: fmt.Sprintf("private-%02d", i), Source: "private", Text: "needle needle"})
	}
	for name, mk := range map[string]func(*testing.T) Store{
		"flat":     func(*testing.T) Store { return nil },
		"pgvector": func(t *testing.T) Store { return newPgStore(t, 2) },
	} {
		t.Run(name, func(t *testing.T) {
			store := mk(t)
			var kw KeywordBackend = NewMemoryKeyword()
			if pg, ok := store.(*PgVectorStore); ok {
				kw = pg.Keyword()
			}
			idx := openTestIndex(t, Options{Embedder: pickEmbedder, Store: store, Keyword: kw})
			addDocs(t, idx, docs...)
			hits := mustQueryHits(t, idx, Query{Text: "needle", K: 1, Hybrid: true, Filter: Filter{Source: "public"}})
			mustIf(t, len(hits) != 1 || hits[0].Chunk.DocID != "target", "top hit = %+v", hits)
		})
	}
}

func TestKeywordSearchPanicIsAnError(t *testing.T) {
	kw := &hookKeyword{MemoryKeyword: NewMemoryKeyword(), onSearch: func(context.Context, string, int) ([]KeywordHit, error) { panic("backend bug") }}
	_, err := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Keyword: kw}).Query(bg, Query{Text: "x", Hybrid: true})
	mustFail(t, err, "panicking search returned nil")
}

func TestKeywordRebuiltOnOpenFlat(t *testing.T) {
	store, emb := NewFlatStore(8, "stub-fnv-bow"), NewStubEmbedder(8)
	addDocs(t, openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: NewMemoryKeyword()}), doc("a", "quokka husbandry guidelines"))
	kw := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: kw})
	mustIf(t, keywordHits(t, kw, "quokka") != 1, "keyword index not rebuilt")
}

func TestMemoryKeywordSearchIsLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("indexes 20k docs")
	}
	kw := NewMemoryKeyword()
	for i := range 20000 {
		mustNoErr(t, kw.Index(bg, fmt.Sprintf("c%d", i), fmt.Sprintf("shared term number %d", i)))
	}
	start := time.Now()
	hits := must(kw.Search(bg, "shared term", 10))(t)
	mustIf(t, time.Since(start) > time.Second || len(hits) != 10, "took %v, hits=%d", time.Since(start), len(hits))
}

func TestMemoryKeywordTotalLenTracks(t *testing.T) {
	kw := NewMemoryKeyword()
	_ = kw.Index(bg, "a", "one two three")
	_ = kw.Index(bg, "b", "four five")
	_ = kw.Index(bg, "a", "six")
	_ = kw.Delete(bg, "b")
	_ = kw.Delete(bg, "missing")
	mustIf(t, kw.totalLen != 1, "totalLen = %d", kw.totalLen)
}

func TestMemoryKeywordEmptyIDIsLive(t *testing.T) {
	kw := NewMemoryKeyword()
	mustNoErr(t, kw.Index(bg, "", "quokka"))
	for i := range 70 {
		mustNoErr(t, kw.Index(bg, "churn", fmt.Sprintf("wombat v%d", i)))
	}
	mustIf(t, len(kw.docIDs) > 66, "no compaction ran: %d slots", len(kw.docIDs))
	mustIf(t, keywordHits(t, kw, "quokka") != 1, "the document with the empty id was lost")
	mustIf(t, keywordHits(t, kw, "wombat") != 1, "replaced documents still match")
	mustNoErr(t, kw.Index(bg, "", "numbat"))
	mustIf(t, keywordHits(t, kw, "quokka") != 0 || keywordHits(t, kw, "numbat") != 1, "re-indexing the empty id kept the old text")
	mustNoErr(t, kw.Delete(bg, ""))
	mustIf(t, keywordHits(t, kw, "numbat") != 0, "the deleted empty id still matches")
}

func TestMemoryKeywordKeepsSmallIDF(t *testing.T) {
	kw := NewMemoryKeyword()
	mustNoErr(t, kw.Index(bg, "a", "rare most"))
	mustNoErr(t, kw.Index(bg, "b", "rare many"))
	mustNoErr(t, kw.Index(bg, "c", "most most"))
	for i := range 29998 {
		mustNoErr(t, kw.Index(bg, strconv.Itoa(i), "most many"))
	}
	hits := must(kw.Search(bg, "rare most many", 2))(t)
	mustIf(t, len(hits) != 2 || hits[0].ChunkID != "b", "hits = %+v, want b first: fewer documents hold its second term", hits)
}

func TestMemoryKeywordSearchResult(t *testing.T) {
	kw := NewMemoryKeyword()
	total := 0.0
	for docs := 1.0; docs <= 40; docs++ {
		mustNoErr(t, kw.Index(bg, fmt.Sprint(docs), strings.Repeat("the ", int(docs))))
		total += docs
		for _, h := range must(kw.Search(bg, "the", 50))(t) {
			n := must(strconv.ParseFloat(h.ChunkID, 64))(t)
			want := 0.0001 * (n / (n + 0.5 + 1.5*n/(total/docs)))
			mustLogIf(t, h.Score != want, "%v of %v documents scored %b, want %b", n, docs, h.Score, want)
		}
	}
	none := must(kw.Search(bg, "missing", 5))(t)
	mustIf(t, none == nil || len(none) != 0, "no match = %#v, want an empty list", none)
}

func TestHybridIndexWithoutChunkIDs(t *testing.T) {
	noID := fnChunker(func(d Document) ([]Chunk, error) { return []Chunk{{DocID: d.ID, Text: d.Text}}, nil })
	emb := NewStubEmbedder(8)
	vec := must(emb.Embed(bg, []string{"hello world"}))(t)[0]
	stored := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: emb.Name(), Dim: 8, ChunkCount: 1},
		Chunk{DocID: "old", Text: "hello world", Vec: vec})
	dir := t.TempDir()
	mustNoErr(t, os.Rename(stored, filepath.Join(dir, "store.snap")))

	idx := openTestIndex(t, Options{Embedder: emb, Chunker: noID, Keyword: NewMemoryKeyword(), Path: dir})
	hits := mustQueryHits(t, idx, Query{Text: "hello", Hybrid: true})
	mustIf(t, !slices.Equal(hitDocIDs(hits), []string{"old"}), "stored index: hits %v", hitDocIDs(hits))

	fresh := openTestIndex(t, Options{Embedder: emb, Chunker: noID, Keyword: NewMemoryKeyword()})
	addDocs(t, fresh, doc("new", "hello again"))
	hits = mustQueryHits(t, fresh, Query{Text: "hello", Hybrid: true})
	mustIf(t, !slices.Equal(hitDocIDs(hits), []string{"new"}), "new index: hits %v", hitDocIDs(hits))
}

func openSQLiteKeyword(t *testing.T) KeywordBackend {
	t.Helper()
	fts := must(search.NewSQLiteFTS(sqltest.OpenMemory(t), search.SQLiteFTSConfig{}))(t)
	if err := fts.EnsureSchema(bg); err != nil {
		t.Skipf("FTS5 unavailable: %v", err)
	}
	return WrapSearchBackend(fts)
}

func TestHybridFindsSubscriptTerm(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) KeywordBackend{
		"memory": func(*testing.T) KeywordBackend { return NewMemoryKeyword() },
		"sqlite": openSQLiteKeyword,
	} {
		t.Run(name, func(t *testing.T) {
			kw := mk(t)
			idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Keyword: kw})
			addDocs(t, idx, doc("water", "H₂O"), doc("decoy1", "quarterly revenue forecast"), doc("decoy2", "garden irrigation schedule"))
			mustIf(t, len(must(kw.Search(bg, "H₂O", 5))(t)) == 0, "keyword leg missed H₂O")
			hits := mustQueryHits(t, idx, Query{Text: "H₂O", K: 1, Hybrid: true})
			mustIf(t, len(hits) != 1 || hits[0].Chunk.DocID != "water", "hits = %+v", hits)
		})
	}
}

func TestKeywordCapKeepsSubscriptWhole(t *testing.T) {
	words := make([]string, 0, maxKeywordQueryTerms)
	for i := range maxKeywordQueryTerms - 1 {
		words = append(words, "w"+strings.Repeat("x", i+1))
	}
	q := strings.Join(words, " ") + " H₂O"
	mustIf(t, boundedKeywordText(q) != q, "H₂O clipped")
}

func TestMemoryKeywordSubscriptIsOneTerm(t *testing.T) {
	kw := NewMemoryKeyword()
	mustNoErr(t, kw.Index(bg, "letters", "o and h"))
	mustNoErr(t, kw.Index(bg, "water", "h₂o"))
	hits := must(kw.Search(bg, "H₂O", 5))(t)
	mustIf(t, len(hits) != 1 || hits[0].ChunkID != "water", "hits = %+v", hits)
}

// --- Store & PgVector tests ---

func assertOpenErrSubstr(t *testing.T, opts Options, substr string) {
	t.Helper()
	_, err := Open(opts)
	mustIf(t, err == nil || !strings.Contains(err.Error(), substr), "err = %v, want %q", err, substr)
}

func TestOpen_FailsClosedOnPathWithoutSnapshotter(t *testing.T) {
	assertOpenErrSubstr(t, Options{Embedder: NewStubEmbedder(8), Store: bareStore{}, Path: t.TempDir()}, "cannot persist")
}

func TestOpen_FailsClosedOnKeywordWithoutChunkLister(t *testing.T) {
	assertOpenErrSubstr(t, Options{Embedder: NewStubEmbedder(8), Store: bareStore{}, Keyword: NewMemoryKeyword()}, "cannot list chunks")
}

func TestOpen_FlatStoreSatisfiesAll(t *testing.T) {
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Path: t.TempDir(), Keyword: NewMemoryKeyword()})
}

func TestEmptyVectorIsRefused(t *testing.T) {
	for name, mkPath := range map[string]func(*testing.T) string{"memory": func(*testing.T) string { return "" }, "persisted": (*testing.T).TempDir} {
		t.Run(name, func(t *testing.T) {
			grow := false
			emb := fnEmbedder{name: "shift", dim: 0, fn: func(_ context.Context, texts []string) ([][]float32, error) {
				out := make([][]float32, len(texts))
				if grow {
					for i := range out {
						out[i] = []float32{1, 0, 0}
					}
				}
				return out, nil
			}}
			idx := openTestIndex(t, Options{Embedder: emb, Path: mkPath(t)})
			mustLogIf(t, idx.Add(bg, doc("empty", "first document")) == nil, "stored empty vector")
			grow = true
			addDocs(t, idx, doc("full", "second document"))
			func() {
				defer func() { mustIf(t, recover() != nil, "Query panicked") }()
				_ = mustQueryHits(t, idx, Query{Text: "document"})
			}()
			s := NewFlatStore(0, "m")
			mustLogIf(t, s.Add(bg, []Chunk{{ID: "a", DocID: "a"}}) == nil || s.Stats().Chunks != 0, "FlatStore stored empty vector")
		})
	}
}

func TestSnapshotOfEmptyVectorsIsRefused(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "m", ChunkCount: 1}, Chunk{ID: "a", DocID: "a"})
	mustFail(t, NewFlatStore(0, "m").LoadSnapshot(path), "loaded empty vectors")
}

func runChunkListingFailureCase(t *testing.T, mode string, remove bool) {
	t.Helper()
	store, kw := &listingFailureStore{FlatStore: NewFlatStore(4, "stub-4")}, NewMemoryKeyword()
	opts := Options{Embedder: NewStubEmbedder(4), Store: store, Keyword: kw}
	if mode == "wal" {
		opts.Path = t.TempDir()
	} else if mode == "atomic" {
		opts.Store = &atomicListingFailureStore{store}
	}
	idx := openTestIndex(t, opts)
	addDocs(t, idx, doc("d", "original needle"))
	var walBefore []byte
	if opts.Path != "" {
		walBefore = must(os.ReadFile(filepath.Join(opts.Path, "store.wal")))(t)
	}
	store.fail = true
	mutErr := idx.Add(bg, doc("d", "replacement"))
	if remove {
		mutErr = idx.Remove(bg, "d")
	}
	mustIf(t, !errors.Is(mutErr, errChunkListing), "err = %v", mutErr)
	store.fail = false
	ids, err := store.ChunkIDsForDoc("d")
	mustIf(t, err != nil || len(ids) == 0 || keywordHits(t, kw, "needle") == 0, "mutation altered doc")
	if opts.Path != "" {
		mustIf(t, string(must(os.ReadFile(filepath.Join(opts.Path, "store.wal")))(t)) != string(walBefore), "WAL changed")
	}
}

func TestChunkListingFailurePreservesDocument(t *testing.T) {
	for _, mode := range []string{"memory", "wal", "atomic"} {
		for _, remove := range []bool{false, true} {
			op := "replace"
			if remove {
				op = "remove"
			}
			t.Run(mode+"/"+op, func(t *testing.T) { runChunkListingFailureCase(t, mode, remove) })
		}
	}
}

func TestChunkListingRejectsIncompleteRows(t *testing.T) {
	rowErr := errors.New("connection lost while reading")
	for _, tc := range []struct {
		name      string
		rows      *sqlmock.Rows
		wantCause bool
	}{
		{"scan", sqlmock.NewRows([]string{"id"}).AddRow("first").AddRow(nil), false},
		{"next", sqlmock.NewRows([]string{"id"}).AddRow("first").AddRow("second").RowError(1, rowErr), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			mustNoErr(t, err)
			defer func() { _ = db.Close() }()
			s := must(NewPgVector(db, PgVectorConfig{Dim: 3, Model: "test"}))(t)
			mock.ExpectQuery("SELECT id").WithArgs("d").WillReturnRows(tc.rows).RowsWillBeClosed()
			ids, err := s.ChunkIDsForDoc("d")
			mustIf(t, err == nil || ids != nil || (tc.wantCause && !errors.Is(err, rowErr)), "ids=%v err=%v", ids, err)
			mustNoErr(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPgVectorCaseKeptTableRefused(t *testing.T) {
	db := pgtest.DB(t)
	_ = must(db.Exec(`CREATE TABLE "Chunks" (id TEXT PRIMARY KEY)`))(t)
	err := must(NewPgVector(db, PgVectorConfig{Table: "Chunks", Dim: 3}))(t).EnsureSchema(bg)
	mustIf(t, err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Chunks" RENAME TO "chunks"`), "err = %v", err)
}

func TestPgVectorAddIsAllOrNothing(t *testing.T) {
	for name, bad := range map[string]Chunk{
		"meta":   {ID: "bad", DocID: "d", Text: "b", Vec: vec3(0, 1, 0), Metadata: map[string]any{"x": math.NaN()}},
		"vector": {ID: "bad", DocID: "d", Text: "b", Vec: vec3(0, 1, float32(math.NaN()))},
	} {
		t.Run(name, func(t *testing.T) {
			store := newPgStore(t, 3)
			mustFail(t, store.Add(bg, []Chunk{{ID: "ok", DocID: "d", Text: "a", Vec: vec3(1, 0, 0)}, bad}), "accepted bad chunk")
			_, ok := store.ChunkByID("ok")
			mustIf(t, ok, "partial batch stored")
		})
	}
}

func TestPgVectorMetaKeepsBigIntegers(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "a", DocID: "d1", Text: "alpha", Vec: vec3(1, 0, 0), Metadata: map[string]any{"row_id": int64(9007199254740993), "page": 4}}}))
	hits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 10))(t)
	c, ok := s.ChunkByID("a")
	mustIf(t, len(hits) != 1 || !ok, "hits=%v ok=%v", hits, ok)
	for name, meta := range map[string]map[string]any{"Candidates": hits[0].Chunk.Metadata, "ChunkByID": c.Metadata} {
		mustLogIf(t, fmt.Sprint(meta["row_id"]) != "9007199254740993" || meta["page"] != float64(4), "%s meta=%v", name, meta)
	}
}

func TestPgVectorAddHonorsContext(t *testing.T) {
	store := newPgStore(t, 3)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	err := store.Add(ctx, []Chunk{{ID: "cancelled-write", DocID: "doc-1", Text: "must not persist", Vec: vec3(1, 0, 0)}})
	_, ok := store.ChunkByID("cancelled-write")
	mustIf(t, !errors.Is(err, context.Canceled) || ok, "err=%v ok=%v", err, ok)
}

func TestPgVectorAddCandidates(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "a", DocID: "d1", Text: "alpha", Vec: vec3(1, 0, 0)},
		{ID: "b", DocID: "d2", Text: "beta", Vec: vec3(0, 1, 0)},
		{ID: "c", DocID: "d3", Text: "gamma", Vec: vec3(0.70710677, 0.70710677, 0)},
	}))
	hits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 10))(t)
	mustIf(t, !slices.Equal(hitIDs(hits), []string{"a", "c", "b"}), "order = %v", hitIDs(hits))
	mustLogIf(t, !approxEqual(hits[0].Score, 1.0) || len(hits[0].Chunk.Vec) != 3 || hits[0].Reason != "vec", "top = %+v", hits[0])
}

func TestPgVectorRankingParity(t *testing.T) {
	flat, pg := NewFlatStore(3, "test"), newPgStore(t, 3)
	chunks := []Chunk{
		{ID: "k1", DocID: "doc", Text: "one", Vec: vec3(1, 0, 0)},
		{ID: "k2", DocID: "doc", Text: "two", Vec: vec3(0, 1, 0)},
		{ID: "k3", DocID: "doc", Text: "three", Vec: vec3(0.70710677, 0.70710677, 0)},
		{ID: "k4", DocID: "doc", Text: "four", Vec: vec3(0.6, 0.8, 0)},
		{ID: "k5", DocID: "doc", Text: "five", Vec: vec3(0, 0, 1)},
	}
	mustNoErr(t, flat.Add(bg, cloneChunks(chunks)))
	mustNoErr(t, pg.Add(bg, cloneChunks(chunks)))
	qv := vec3(0.9, 0.4, 0.05)
	flatHits, pgHits := must(flat.Candidates(bg, qv, Filter{}, 10))(t), must(pg.Candidates(bg, qv, Filter{}, 10))(t)
	mustIf(t, !slices.Equal(hitIDs(flatHits), hitIDs(pgHits)), "flat=%v pg=%v", hitIDs(flatHits), hitIDs(pgHits))
	emptyFlat, emptyPg := must(flat.Candidates(bg, qv, Filter{Source: "missing"}, 10))(t), must(pg.Candidates(bg, qv, Filter{Source: "missing"}, 10))(t)
	mustIf(t, emptyFlat == nil || emptyPg == nil || len(emptyFlat) != 0 || len(emptyPg) != 0, "empty hits nil: flat=%v pg=%v", emptyFlat, emptyPg)
	for i := range flatHits {
		mustIf(t, !approxEqual(flatHits[i].Score, pgHits[i].Score), "rank %d: %v vs %v", i, flatHits[i].Score, pgHits[i].Score)
	}
}

func TestPgVectorRemoveDoc(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "a1", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0)},
		{ID: "a2", DocID: "d1", Text: "y", Vec: vec3(0, 1, 0)},
		{ID: "b1", DocID: "d2", Text: "z", Vec: vec3(0, 0, 1)},
	}))
	mustIf(t, s.Stats().Chunks != 3, "chunks=%d", s.Stats().Chunks)
	mustNoErr(t, s.RemoveDoc(bg, "d1"))
	mustIf(t, !slices.Equal(hitIDs(must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 10))(t)), []string{"b1"}) || s.Stats().Docs != 1, "after remove failed")
}

func assertPgFilterOne(t *testing.T, chunks []Chunk, f Filter, wantID string) {
	t.Helper()
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, chunks))
	got := hitIDs(must(s.Candidates(bg, vec3(1, 0, 0), f, 10))(t))
	mustIf(t, !slices.Equal(got, []string{wantID}), "got %v, want [%s]", got, wantID)
}

func TestPgVectorFilterSource(t *testing.T) {
	assertPgFilterOne(t, []Chunk{
		{ID: "a", DocID: "d1", Source: "api", Text: "x", Vec: vec3(1, 0, 0)},
		{ID: "b", DocID: "d2", Source: "web", Text: "y", Vec: vec3(0.9, 0.43, 0)},
	}, Filter{Source: "api"}, "a")
}

func TestPgVectorFilterKind(t *testing.T) {
	assertPgFilterOne(t, []Chunk{
		{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"kind": "guide"}},
		{ID: "b", DocID: "d2", Text: "y", Vec: vec3(0.9, 0.43, 0), Metadata: map[string]any{"kind": "api"}},
	}, Filter{Kind: "guide"}, "a")
}

func TestPgVectorFilterMetaMatch(t *testing.T) {
	assertPgFilterOne(t, []Chunk{
		{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"tenant": "acme"}},
		{ID: "b", DocID: "d2", Text: "y", Vec: vec3(0.9, 0.43, 0), Metadata: map[string]any{"tenant": "globex"}},
	}, Filter{MetaMatch: map[string]any{"tenant": "globex"}}, "b")
}

func TestPgVectorChunkListerRoundTrip(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "a1", DocID: "d1", Source: "s", Text: "alpha", Offset: [2]int{0, 5}, Vec: vec3(1, 0, 0), Metadata: map[string]any{"k": "v"}},
		{ID: "a2", DocID: "d1", Source: "s", Text: "beta", Offset: [2]int{6, 10}, Vec: vec3(0, 1, 0)},
		{ID: "b1", DocID: "d2", Source: "s", Text: "gamma", Offset: [2]int{0, 5}, Vec: vec3(0, 0, 1)},
	}))
	mustIf(t, !slices.Equal(must(s.ChunkIDsForDoc("d1"))(t), []string{"a1", "a2"}), "ChunkIDsForDoc mismatch")
	c, ok := s.ChunkByID("a1")
	mustIf(t, !ok, "a1 missing")
	mustLogIf(t, c.DocID != "d1" || c.Text != "alpha" || c.Source != "s" || c.Offset != [2]int{0, 5} || c.Metadata["k"] != "v" || len(c.Vec) != 3 || !approxEqual(float64(c.Vec[0]), 1), "chunk = %+v", c)
	_, missing := s.ChunkByID("nope")
	mustLogIf(t, missing || len(s.AllChunks()) != 3, "missing=%v len=%d", missing, len(s.AllChunks()))
}

func TestPgVectorStats(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "a1", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0)}, {ID: "a2", DocID: "d1", Text: "y", Vec: vec3(0, 1, 0)}, {ID: "b1", DocID: "d2", Text: "z", Vec: vec3(0, 0, 1)}}))
	st := s.Stats()
	mustLogIf(t, st.Docs != 2 || st.Chunks != 3 || st.Dim != 3 || st.Model != "test", "stats = %+v", st)
}

func TestPgVectorEnsureSchemaIdempotent(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.EnsureSchema(bg))
	mustNoErr(t, s.EnsureSchema(bg))
}

func checkLongTableDocIndex(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	table := "v" + strings.Repeat("z", n-1)
	s := newPgStoreCfg(t, db, PgVectorConfig{Dim: 3, Table: table})
	if n < 63 {
		var idx string
		mustNoErr(t, db.QueryRow(`SELECT indexname FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%(doc_id)'`, table).Scan(&idx))
		for _, q := range []string{`DROP INDEX "` + idx + `"`, `CREATE INDEX "` + table + `_doc_id_idx" ON "` + table + `" (doc_id)`} {
			_ = must(db.Exec(q))(t)
		}
		mustNoErr(t, s.EnsureSchema(bg))
	}
	var count int
	mustNoErr(t, db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%(doc_id)'`, table).Scan(&count))
	mustLogIf(t, count != 1, "len %d: %d doc_id indexes", n, count)
}

func TestPgVectorLongTableDocIndex(t *testing.T) {
	db := openPgVector(t)
	for _, n := range []int{58, 63} {
		checkLongTableDocIndex(t, db, n)
	}
}

func TestPgVectorHybridEndToEnd(t *testing.T) {
	emb := NewStubEmbedder(16)
	store := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: emb.Dim()})
	idx := openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: store.Keyword()})
	addDocs(t, idx,
		Document{ID: "session", Source: "auth.md", Text: "how session middleware validates tokens"},
		Document{ID: "router", Source: "core.md", Text: "the router dispatches http handlers by path"},
		Document{ID: "cache", Source: "cache.md", Text: "in-memory cache eviction policies"},
	)
	hits := mustQueryHits(t, idx, Query{Text: "session token validation", K: 3, Hybrid: true, MMRLambda: 0.3})
	mustIf(t, len(hits) == 0 || len(hits[0].Chunk.Vec) != 0, "hits = %+v", hits)
}

func TestPgVectorOpenRejectsPath(t *testing.T) {
	emb := NewStubEmbedder(8)
	store := must(NewPgVector(openPgVector(t), PgVectorConfig{Dim: emb.Dim()}))(t)
	assertOpenErrSubstr(t, Options{Embedder: emb, Store: store, Path: "/tmp/embed-nope"}, "persist")
}

func TestPgVectorOpenFailsUnreadableStore(t *testing.T) {
	store := newPgStore(t, 3)
	_ = must(Open(Options{Embedder: NewStubEmbedder(3), Store: store, Keyword: hostKeyword{NewMemoryKeyword()}}))(t).Close()
	_ = must(store.db.Exec(`ALTER TABLE embed_chunks RENAME COLUMN text TO body`))(t)
	if idx, err := Open(Options{Embedder: NewStubEmbedder(3), Store: store, Keyword: hostKeyword{NewMemoryKeyword()}}); err == nil {
		_ = idx.Close()
		t.Fatal("Open over unreadable store succeeded")
	}
}

func TestPgVectorHybridExactMetaFilter(t *testing.T) {
	emb := NewStubEmbedder(16)
	store := newPgStore(t, emb.Dim())
	idx := openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: store.Keyword()})
	addDocs(t, idx,
		Document{ID: "mine", Text: "zebra ledger", Metadata: map[string]any{"tenant": int64(1 << 53)}},
		Document{ID: "theirs", Text: "zebra ledger", Metadata: map[string]any{"tenant": int64(1<<53 + 1)}},
	)
	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "zebra", K: 10, Hybrid: true, Filter: Filter{MetaMatch: map[string]any{"tenant": int64(1 << 53)}}}))
	mustIf(t, !slices.Equal(docs, []string{"mine"}), "hits = %v", docs)
}

func TestPgVectorKeywordSearchUsesGINIndex(t *testing.T) {
	s, chunks := newPgStore(t, 3), make([]Chunk, 64)
	for i := range chunks {
		chunks[i] = Chunk{ID: fmt.Sprintf("k%03d", i), DocID: "d", Text: fmt.Sprintf("uncommon token %d filler words", i), Vec: vec3(1, 0, 0)}
	}
	mustNoErr(t, s.Add(bg, chunks))
	var count int
	mustNoErr(t, s.db.QueryRowContext(bg, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1`, keywordIndexName(s.table)).Scan(&count))
	mustIf(t, count != 1, "GIN index absent")

	tx := must(s.db.BeginTx(bg, nil))(t)
	defer func() { _ = tx.Rollback() }()
	_ = must(tx.ExecContext(bg, `SET LOCAL enable_seqscan = off`))(t)
	rows := must(tx.QueryContext(bg, fmt.Sprintf(`EXPLAIN SELECT id FROM %s WHERE to_tsvector('simple', text) @@ CAST($1 AS tsquery)`, s.quotedTable), "'token'"))(t)
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var line string
		mustNoErr(t, rows.Scan(&line))
		lines = append(lines, line)
	}
	mustNoErr(t, rows.Err())
	plan := strings.Join(lines, "\n")
	mustIf(t, (!strings.Contains(plan, "Bitmap Index Scan") && !strings.Contains(plan, "Index Scan")) || !strings.Contains(plan, keywordIndexName(s.table)), "plan:\n%s", plan)
}

func TestPgVectorChunkIDsForDocReturnsError(t *testing.T) {
	s := newPgStore(t, 3)
	_ = must(s.ChunkIDsForDoc("d1"))(t)
	_ = must(s.db.Exec(`DROP TABLE ` + s.quotedTable))(t)
	ids, err := s.ChunkIDsForDoc("d1")
	mustIf(t, err == nil || len(ids) != 0, "ids=%v err=%v", ids, err)
}

func TestIndexNamesQualifiedTableDistinct(t *testing.T) {
	q := strings.Repeat("s", 60) + ".t"
	mustIf(t, docIndexName(q) != "t_doc_id_idx" || keywordIndexName(q) != "t_kw_fts_idx", "%q / %q", docIndexName(q), keywordIndexName(q))
}

func TestIndexNamesLongTableDistinct(t *testing.T) {
	for _, n := range []int{61, 62, 63} {
		table := strings.Repeat("t", n)
		d, k := docIndexName(table), keywordIndexName(table)
		mustIf(t, d == k || len(d) > 63 || len(k) > 63, "len %d: %q / %q", n, d, k)
	}
}

func TestPgVectorLongTableHasBothIndexes(t *testing.T) {
	for _, n := range []int{62, 63} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Table: strings.Repeat("t", n), Dim: 3, Model: "test"})
			mustNoErr(t, s.EnsureSchema(bg))
			var count int
			err := s.db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND tablename=$1 AND indexname IN ($2,$3)`,
				s.table, docIndexName(s.table), keywordIndexName(s.table)).Scan(&count)
			mustIf(t, err != nil || count != 2, "count=%d err=%v", count, err)
		})
	}
}

func TestPgVectorRefusesAnotherModel(t *testing.T) {
	store := newPgStore(t, 8)
	modelA, modelB := renamedEmbedder{NewStubEmbedder(8), "model-a"}, renamedEmbedder{NewStubEmbedder(8), "model-b"}
	idx := openTestIndex(t, Options{Embedder: modelA, Store: store})
	addDocs(t, idx, doc("d", "alpha"))
	_ = openTestIndex(t, Options{Embedder: modelA, Store: store})

	_, err := Open(Options{Embedder: modelB, Store: store})
	mm, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok || mm.SnapshotModel != "model-a" || mm.StoreModel != "model-b" || mm.SnapshotDim != 8, "mm=%+v err=%v", mm, err)

	mustNoErr(t, idx.Remove(bg, "d"))
	idxB := openTestIndex(t, Options{Embedder: modelB, Store: store})
	_, ok = errors.AsType[*ModelMismatchError](idx.Add(bg, doc("e", "beta")))
	mustIf(t, !ok, "model-a write not refused")
	addDocs(t, idxB, doc("d", "alpha"))
	_, ok = errors.AsType[*ModelMismatchError](idx.Add(bg, doc("e", "beta")))
	mustIf(t, !ok, "model-a write beside model-b not refused")
	_, err = Open(Options{Embedder: modelA, Store: store})
	mustFail(t, err, "Open model-a after rebind succeeded")
	mustNoErr(t, idx.Remove(bg, "d"))
}

func TestPgVectorRefusesAnotherDim(t *testing.T) {
	store := newPgStore(t, 8)
	addDocs(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: store}), doc("d", "alpha"))
	wide := must(NewPgVector(store.db, PgVectorConfig{Dim: 16}))(t)
	_, err := Open(Options{Embedder: NewStubEmbedder(16), Store: wide})
	mm, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok || mm.SnapshotDim != 8 || mm.StoreDim != 16, "err = %v", err)
}

func TestPgVectorModelPerTable(t *testing.T) {
	store := newPgStore(t, 8)
	other := newPgStoreCfg(t, store.db, PgVectorConfig{Dim: 8, Table: "other_chunks"})
	addDocs(t, openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-a"}, Store: store}), doc("d", "alpha"))
	_ = openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-b"}, Store: other})
}

func TestPgVectorModelFoldsTableName(t *testing.T) {
	store := newPgStore(t, 8)
	upper := must(NewPgVector(store.db, PgVectorConfig{Dim: 8, Table: "Embed_Chunks"}))(t)
	addDocs(t, openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-a"}, Store: store}), doc("d", "alpha"))
	_, err := Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-b"}, Store: upper})
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "err = %v", err)
}

func TestPgVectorOpenNeedsSchema(t *testing.T) {
	store := must(NewPgVector(openPgVector(t), PgVectorConfig{Dim: 8}))(t)
	assertOpenErrSubstr(t, Options{Embedder: NewStubEmbedder(8), Store: store}, "EnsureSchema")
}

func TestPgReplaceFailKeepsOldDoc(t *testing.T) {
	for name, bad := range map[string]Document{
		"nan metadata": {ID: "d", Text: "new body", Metadata: map[string]any{"x": math.NaN()}},
		"insert error": {ID: "d", Text: "new\x00body"},
	} {
		t.Run(name, func(t *testing.T) {
			emb := NewStubEmbedder(8)
			store := newPgStore(t, emb.Dim())
			kw := store.Keyword()
			idx := openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: kw})
			addDocs(t, idx, doc("d", "old zebra body"))
			mustFail(t, idx.Add(bg, bad), "unstorable replace succeeded")
			mustIf(t, !slices.Equal(docTexts(t, store, "d"), []string{"old zebra body"}) || keywordHits(t, kw, "zebra") != 1, "doc altered")
		})
	}
}

func TestPgReplaceSerializesReplicas(t *testing.T) {
	for _, tc := range []struct {
		name      string
		qualified bool
	}{{"same spelling", false}, {"schema-qualified spelling", true}} {
		t.Run(tc.name, func(t *testing.T) { replicaReplaceRace(t, tc.qualified) })
	}
}

func replicaReplaceRace(t *testing.T, qualified bool) {
	emb, dbA := NewStubEmbedder(8), openPgVector(t)
	dbB, tableB := pgtest.Replica(t, dbA), ""
	if qualified {
		var schema string
		mustNoErr(t, dbB.QueryRow(`SELECT current_schema()`).Scan(&schema))
		tableB = schema + ".embed_chunks"
	}
	sa, sb, ch := newPgStoreCfg(t, dbA, PgVectorConfig{Dim: emb.Dim()}), newPgStoreCfg(t, dbB, PgVectorConfig{Dim: emb.Dim(), Table: tableB}), NewFixedWindow(8, 0)
	idxA, idxB := openTestIndex(t, Options{Embedder: emb, Store: sa, Chunker: ch}), openTestIndex(t, Options{Embedder: emb, Store: sb, Chunker: ch})
	addDocs(t, idxA, doc("doc", "seed"))

	bDeleted, aPaused := make(chan struct{}), make(chan struct{})
	var bOnce, aOnce sync.Once
	sb.afterDelete = func() { bOnce.Do(func() { close(bDeleted) }) }
	sa.afterDelete = func() {
		aOnce.Do(func() {
			close(aPaused)
			select {
			case <-bDeleted:
			case <-time.After(time.Second):
			}
		})
	}
	vA, vB := doc("doc", "alpha one alpha two alpha three"), doc("doc", "beta")
	var errA, errB error
	var wg sync.WaitGroup
	wg.Go(func() { errA = idxA.Add(bg, vA) })
	wg.Go(func() { <-aPaused; errB = idxB.Add(bg, vB) })
	wg.Wait()
	mustIf(t, errA != nil || errB != nil, "A=%v B=%v", errA, errB)
	got := docTexts(t, sa, "doc")
	mustIf(t, !slices.Equal(got, chunkTexts(t, ch, vA)) && !slices.Equal(got, chunkTexts(t, ch, vB)), "mixed: %q", got)
}

func TestPgVectorHostileTable(t *testing.T) {
	db := openPgVector(t)
	for _, name := range []string{"chunks; DROP TABLE embed_chunks; --", `embed"; --`, "bad name with spaces", "semicolon;table", "weird'name", "select*from"} {
		_, err := NewPgVector(db, PgVectorConfig{Table: name, Dim: 3})
		mustLogIf(t, err == nil, "NewPgVector(%q) succeeded", name)
	}
	_ = must(NewPgVector(db, PgVectorConfig{Table: "embed_chunks", Dim: 3}))(t)
}

func TestPgVectorFilterNoInjection(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "a", DocID: "d1", Source: "real", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"kind": "real"}}}))
	for _, val := range []string{"' OR '1'='1", "'; DROP TABLE embed_chunks; --", "%", "_", "x' UNION SELECT 1--"} {
		for field, f := range map[string]Filter{"Source": {Source: val}, "Kind": {Kind: val}} {
			hits, err := s.Candidates(bg, vec3(1, 0, 0), f, 10)
			mustLogIf(t, err != nil || len(hits) != 0, "%s=%q -> %d %v", field, val, len(hits), err)
		}
	}
	mustLogIf(t, len(must(s.Candidates(bg, vec3(1, 0, 0), Filter{Source: "real"}, 10))(t)) != 1, "Source=real missed")
}

func TestPgVectorMetaMatchNoInjection(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"tenant": "acme"}}}))
	for _, m := range []map[string]any{
		{"tenant": "' OR '1'='1"}, {"tenant": "acme\" OR true"}, {"tenant OR true": "x"},
		{"tenant' IS NOT NULL OR meta -> 'tenant": "x"}, {"x'; DROP TABLE embed_chunks; --": "x"}, {"tenant": "acme'; --"},
	} {
		hits, err := s.Candidates(bg, vec3(1, 0, 0), Filter{MetaMatch: m}, 10)
		mustLogIf(t, err != nil || len(hits) != 0, "m=%v -> %d %v", m, len(hits), err)
	}
	mustLogIf(t, len(must(s.Candidates(bg, vec3(1, 0, 0), Filter{MetaMatch: map[string]any{"tenant": "acme"}}, 10))(t)) != 1, "tenant=acme missed")
}

func TestPgVectorDimMismatch(t *testing.T) {
	err := newPgStore(t, 3).Add(bg, []Chunk{{ID: "a", DocID: "d1", Text: "x", Vec: []float32{1, 0}}})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "dimension"), "err = %v", err)
}

func TestPgVectorConfiguredTableNames(t *testing.T) {
	for _, table := range []string{"Chunks", "excluded"} {
		t.Run(table, func(t *testing.T) {
			s := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: 3, Model: "test", Table: table})
			c := Chunk{ID: "c1", DocID: "d1", Text: "first", Vec: vec3(1, 0, 0)}
			mustNoErr(t, s.Add(bg, []Chunk{c}))
			c.Text = "second"
			mustNoErr(t, s.Add(bg, []Chunk{c}))
			got, ok := s.ChunkByID("c1")
			ids, err := s.ChunkIDsForDoc("d1")
			mustLogIf(t, !ok || got.Text != "second" || err != nil || len(ids) != 1, "got=%+v ids=%v err=%v", got, ids, err)
		})
	}
}

func TestPgVectorZeroVectorRanksAtScoreZero(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "neg", DocID: "d1", Text: "opposite", Vec: vec3(-1, 0, 0)}, {ID: "zero", DocID: "d2", Text: "empty", Vec: vec3(0, 0, 0)}}))
	hits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 1))(t)
	mustIf(t, len(hits) != 1 || hits[0].Chunk.ID != "zero", "hits = %+v", hits)
}

func TestPgReplicasShareKeywordLeg(t *testing.T) {
	emb, dbA := NewStubEmbedder(8), openPgVector(t)
	sa, sb := newPgStoreCfg(t, dbA, PgVectorConfig{Dim: emb.Dim()}), newPgStoreCfg(t, pgtest.Replica(t, dbA), PgVectorConfig{Dim: emb.Dim()})
	idxA, idxB := openTestIndex(t, Options{Embedder: emb, Store: sa, Keyword: sa.Keyword()}), openTestIndex(t, Options{Embedder: emb, Store: sb, Keyword: sb.Keyword()})
	addDocs(t, idxA, doc("a", "quokka husbandry guidelines"))
	hits := must(sb.Keyword().Search(bg, "Quokka", 5))(t)
	mustIf(t, len(hits) != 1, "hits = %v", hits)
	c, ok := sb.ChunkByID(hits[0].ChunkID)
	got := mustQueryHits(t, idxB, Query{Text: "quokka", K: 5, Hybrid: true})
	mustIf(t, !ok || c.DocID != "a" || len(got) != 1 || got[0].Chunk.DocID != "a", "replica B mismatch")
	mustNoErr(t, idxA.Remove(bg, "a"))
	mustIf(t, keywordHits(t, sb.Keyword(), "quokka") != 0, "after remove still hit")
}

func TestPgKeywordSearchRanks(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "alpha", DocID: "d1", Text: "zebra grazing", Vec: vec3(1, 0, 0)},
		{ID: "both", DocID: "d2", Text: "zebra ledger, zebra crossing", Vec: vec3(0, 1, 0)},
		{ID: "none", DocID: "d3", Text: "giraffe", Vec: vec3(0, 0, 1)},
	}))
	kw := s.Keyword()
	hits := must(kw.Search(bg, "ledger zebra zebra", 10))(t)
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	mustIf(t, !slices.Equal(ids, []string{"both", "alpha"}), "hits = %v", ids)
	mustIf(t, len(must(kw.Search(bg, "ledger zebra", 1))(t)) != 1 || len(must(kw.Search(bg, "zebra", 0))(t)) != 2, "top limits failed")
	for _, q := range []string{"", "!!! ' | & :* <->", "o'"} {
		mustIf(t, len(must(kw.Search(bg, q, 10))(t)) != 0, "Search(%q) non-empty", q)
	}
}

func TestOpenRefusesLocalKeywordOnSharedStore(t *testing.T) {
	emb, s := NewStubEmbedder(3), newPgStore(t, 3)
	assertOpenErrSubstr(t, Options{Embedder: emb, Store: s, Keyword: NewMemoryKeyword()}, "Keyword()")
	other := must(NewPgVector(s.db, PgVectorConfig{Dim: 3, Table: "other_chunks"}))(t)
	assertOpenErrSubstr(t, Options{Embedder: emb, Store: s, Keyword: other.Keyword()}, "another store")
	_ = openTestIndex(t, Options{Embedder: emb, Store: s, Keyword: s.Keyword()})
	_ = openTestIndex(t, Options{Embedder: emb, Keyword: NewMemoryKeyword()})
}

func TestPgKeywordOpenReadsNoRows(t *testing.T) {
	s := newPgStore(t, 3)
	_ = must(s.db.Exec(`ALTER TABLE embed_chunks RENAME COLUMN text TO body`))(t)
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(3), Store: s, Keyword: s.Keyword()})
}

func TestPgKeywordSearchReportsCancelWhenEveryTermIsSkipped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (pgKeyword{}).Search(ctx, strings.Repeat("a", maxTSQueryLexemeBytes+1), 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("Search = %v, want context.Canceled", err)
	}
}

func TestOllamaEmbedderRefusesUnusableResponses(t *testing.T) {
	for _, c := range []struct {
		body, want string
		texts      []string
	}{
		{"not json", "decode ollama response", []string{"a"}},
		{`{"error":"model not found"}`, "semantic: ollama: model not found", []string{"a"}},
		{`{"embeddings":[[1,0]]}`, "returned 1 embeddings for 2 inputs", []string{"a", "b"}},
		{`{"embedding":[1,0]}`, "returned 0 embeddings for 2 inputs", []string{"a", "b"}},
	} {
		vecs, err := scopeOllama(c.body, 0).Embed(bg, c.texts)
		mustLogIf(t, vecs != nil || err == nil || !strings.Contains(err.Error(), c.want), "Embed(%s) = %v, %v; want %q", c.body, vecs, err, c.want)
	}
	vecs, err := scopeOllama("not json", 0).Embed(bg, nil)
	mustIf(t, vecs != nil || err != nil, "empty batch = %v, %v", vecs, err)
	for body, want := range map[string]string{`{"error":"down"}`: "semantic: ollama: down", `{"embeddings":[[0,0]]}`: "not L2-normalised"} {
		err := scopeOllama(body, 0).Probe(bg)
		mustLogIf(t, err == nil || !strings.Contains(err.Error(), want), "Probe(%s) = %v, want %q", body, err, want)
	}
}

func TestWrapSearchBackendIndexesDeletesAndContainsPanics(t *testing.T) {
	kw := WrapSearchBackend(search.NewMemory())
	mustNoErr(t, kw.Index(bg, "c1", "ledger entries"))
	mustIf(t, keywordHits(t, kw, "ledger") != 1, "indexed chunk not found")
	mustNoErr(t, kw.Delete(bg, "c1"))
	mustIf(t, keywordHits(t, kw, "ledger") != 0, "deleted chunk still found")
	broken := WrapSearchBackend(scopePanicBackend{})
	for name, err := range map[string]error{"Index": broken.Index(bg, "c1", "text"), "Delete": broken.Delete(bg, "c1")} {
		mustLogIf(t, err == nil || !strings.Contains(err.Error(), "keyword backend panicked"), "%s on a panicking backend = %v", name, err)
	}
	mustFail(t, kw.Index(bg, "c1", "bad \x00 text"), "NUL text indexed")
}

func TestPgVectorRowDecoding(t *testing.T) {
	for in, want := range map[string][]float32{"[1, 2.5,-3]": {1, 2.5, -3}, " [] ": nil, "[ ]": nil} {
		got, err := parseVector(in)
		mustLogIf(t, err != nil || !slices.Equal(got, want), "parseVector(%q) = %v, %v", in, got, err)
	}
	for in, want := range map[string]string{"1,2": "malformed vector", "[": "malformed vector", "[1,x]": `parse vector component "x"`} {
		got, err := parseVector(in)
		mustLogIf(t, got != nil || err == nil || !strings.Contains(err.Error(), want), "parseVector(%q) = %v, %v", in, got, err)
	}
	meta := map[string]any{"stale": true}
	mustNoErr(t, unmarshalMeta(nil, &meta))
	mustIf(t, meta != nil, "empty meta kept %v", meta)
	mustNoErr(t, unmarshalMeta([]byte(`{"lang":"go"}`), &meta))
	mustIf(t, meta["lang"] != "go", "meta = %v", meta)
	mustFail(t, unmarshalMeta([]byte(`[1]`), &meta), "array decoded as metadata")
	mustIf(t, meta != nil, "failed decode left %v", meta)
}

func TestPgVectorNamesWhatBlocksIt(t *testing.T) {
	db := openPgVector(t)
	for name, cfg := range map[string]PgVectorConfig{"semantic: nil db": {Dim: 3}, "Dim must be > 0 (got 0)": {}} {
		conn := db
		if cfg.Dim > 0 {
			conn = nil
		}
		_, err := NewPgVector(conn, cfg)
		mustLogIf(t, err == nil || !strings.Contains(err.Error(), name), "NewPgVector = %v, want %q", err, name)
	}
	s := must(NewPgVector(db, PgVectorConfig{Dim: 3, Model: "test"}))(t)
	chunk := []Chunk{{ID: "c", DocID: "d", Text: "t", Vec: vec3(1, 0, 0)}}
	missing := "table is missing: call PgVectorStore.EnsureSchema before Open"
	mustFailWith(t, s.bindModel(bg, "test"), missing)
	mustFailWith(t, s.replaceDocs(bg, "test", []string{"d"}, chunk), missing)
	mustNoErr(t, s.EnsureSchema(bg))
	mustFailWith(t, s.replaceDocs(bg, "test", []string{"d"}, chunk), "no embedding model is recorded for table embed_chunks")
	mustNoErr(t, s.replaceDocs(bg, "test", nil, nil))
	mustIf(t, s.Stats().Chunks != 0, "a refused replace wrote %d chunks", s.Stats().Chunks)
	gone, cancel := context.WithCancel(bg)
	cancel()
	_, candErr := s.Candidates(gone, vec3(1, 0, 0), Filter{}, 5)
	_, kwErr := s.Keyword().Search(gone, "ledger", 5)
	for want, err := range map[string]error{
		"semantic: begin add":               s.Add(gone, chunk),
		"semantic: begin replace":           s.RemoveDoc(gone, "d"),
		"semantic: check embedding model":   s.bindModel(gone, "test"),
		"semantic: pgvector candidates":     candErr,
		"semantic: pgvector keyword search": kwErr,
		"semantic: ":                        s.EnsureSchema(gone),
	} {
		mustFailWith(t, err, want)
		mustLogIf(t, !errors.Is(err, context.Canceled), "%s does not wrap the cancellation: %v", want, err)
	}
}

func mustFailWith(t *testing.T, err error, want string) {
	t.Helper()
	mustLogIf(t, err == nil || !strings.Contains(err.Error(), want), "err = %v, want %q", err, want)
}

func TestIndexNamesWhatItCannotDo(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: bareStore{}})
	mustIf(t, idx.Stats() != (Stats{Model: "stub-fnv-bow", Dim: 8}), "stats over a silent store = %+v", idx.Stats())
	_, err := idx.(*index).eraseOwner(bg, "u1", true)
	mustFailWith(t, err, "semantic: store semantic.bareStore cannot list its chunks")
	sources, err := idx.(*index).docSources(bg)
	mustIf(t, sources != nil || err != nil, "docSources over a store with no listing = %v, %v", sources, err)
	_, err = idx.Query(bg, Query{Text: "x", MMRLambda: 2})
	mustFailWith(t, err, "semantic: MMRLambda must be finite and between 0 and 1")
	refusing := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Chunker: fnChunker(func(Document) ([]Chunk, error) { return nil, errors.New("no parser") })})
	mustFailWith(t, refusing.Add(bg, doc("d1", "text")), `semantic: chunk doc "d1": no parser`)
	mustIf(t, refusing.Stats().Chunks != 0, "a refused document was stored")
	mustFailWith(t, NewWatcher(idx, WatchOptions{}).Run(bg), "Watcher.Run requires at least one root")
	mustFailWith(t, NewFlatStore(2, "m").Snapshot(""), "Snapshot path is required")
	for want, header := range map[string]snapshotHeader{
		"snapshot version 99, this build supports 1":    {Version: 99, Model: "m", Dim: 2, ChunkCount: 2},
		"snapshot contains more chunks than its header": {Version: snapshotVersion, Model: "m", Dim: 2, ChunkCount: 1},
	} {
		s := NewFlatStore(2, "m")
		mustFailWith(t, s.LoadSnapshot(writeEdgeSnapshot(t, header, Chunk{ID: "one", Vec: []float32{1, 0}}, Chunk{ID: "two", Vec: []float32{0, 1}})), want)
		mustLogIf(t, s.Stats().Chunks != 0, "%s: a refused snapshot loaded %d chunks", want, s.Stats().Chunks)
	}
	w := must(openWAL(filepath.Join(t.TempDir(), "store.wal")))(t)
	mustNoErr(t, w.close())
	for name, err := range map[string]error{"append": w.append(walEntry{DocID: "d"}), "truncate": w.truncate(), "replay": w.replay(func(walEntry) error { return nil })} {
		mustLogIf(t, err == nil || err.Error() != "semantic: WAL is closed", "%s on a closed WAL = %v", name, err)
	}
}

func TestFlatStoreFastPathsAndKeywordCompaction(t *testing.T) {
	s := NewFlatStore(3, "test")
	chunks := make([]Chunk, 70)
	for i := range chunks {
		chunks[i] = Chunk{
			ID:    fmt.Sprintf("c%02d", i),
			DocID: fmt.Sprintf("d%02d", i),
			Text:  "body",
			Vec:   vec3(1, 0, 0),
			Metadata: map[string]any{
				"flag":   i%2 == 0,
				"i":      i,
				"i64":    int64(i),
				"u":      uint(i),
				"f32":    float32(i),
				"f64":    float64(i),
				"jnum":   json.Number(strconv.Itoa(i)),
				"nested": []int{i},
			},
		}
	}
	mustNoErr(t, s.Add(bg, chunks))
	hits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 68))(t)
	mustIf(t, len(hits) != 68, "top>64 len=%d want 68", len(hits))
	top5 := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 5))(t)
	mustIf(t, len(top5) != 5 || top5[0].Chunk.ID != "c00", "top5 tie-break got %v", hitIDs(top5))
	for _, f := range []Filter{
		{MetaMatch: map[string]any{"flag": true, "i": int64(4), "u": float64(4), "f32": uint64(4), "jnum": 4}},
		{MetaMatch: map[string]any{"i64": json.Number("4"), "f64": float32(4), "nested": []int{4}}},
		{MetaMatch: map[string]any{"i": int8(4), "i64": int16(4), "u": int32(4), "f32": uint8(4), "f64": uint16(4), "jnum": uint32(4)}},
	} {
		got := hitIDs(must(s.Candidates(bg, vec3(1, 0, 0), f, 5))(t))
		mustIf(t, !slices.Equal(got, []string{"c04"}), "filter %+v got %v", f, got)
	}
	mustIf(t, len(must(s.Candidates(bg, vec3(1, 0, 0), Filter{MetaMatch: map[string]any{"flag": nil}}, 5))(t)) != 0, "nil mismatch")
	emptyHits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{Source: "missing"}, 5))(t)
	mustIf(t, emptyHits == nil, "empty filter returned nil hits")
	mustNoErr(t, s.RemoveDoc(bg, "d00"))
	_, foundRemoved := s.ChunkByID("c00")
	gotMoved, foundMoved := s.ChunkByID("c69")
	mustIf(t, foundRemoved || !foundMoved || gotMoved.ID != "c69", "swap-remove byID mismatch")

	bigDim := make([]float32, 300)
	bigDim[0] = 1
	bigStore := NewFlatStore(300, "big")
	mustNoErr(t, bigStore.Add(bg, []Chunk{{ID: "b1", DocID: "bd", Text: "x", Vec: bigDim}}))
	mustIf(t, len(must(bigStore.Candidates(bg, bigDim, Filter{}, 2))(t)) != 1, "big dim query failed")

	kw := NewMemoryKeyword()
	mustIf(t, len(must(kw.Search(bg, "alpha", 5))(t)) != 0, "empty kw search")
	mustIf(t, len(must(kw.Search(bg, "   ", 5))(t)) != 0, "blank kw search")
	for i := range 80 {
		mustNoErr(t, kw.Index(bg, fmt.Sprintf("k%02d", i), "alpha beta"))
	}
	for i := range 68 {
		mustNoErr(t, kw.Delete(bg, fmt.Sprintf("k%02d", i)))
	}
	kh := must(kw.Search(bg, "alpha", 20))(t)
	mustIf(t, len(kh) != 12, "keyword hits after compaction = %d, want 12", len(kh))
	gone, cancel := context.WithCancel(bg)
	cancel()
	if _, err := kw.Search(gone, "alpha", 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("kw.Search cancelled = %v", err)
	}
	if _, err := s.Candidates(gone, vec3(1, 0, 0), Filter{}, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("s.Candidates cancelled = %v", err)
	}

	// Re-indexing a single document repeatedly must reclaim slot storage on compaction.
	kwReclaim := NewMemoryKeyword()
	for i := range 200 {
		mustNoErr(t, kwReclaim.Index(bg, "only", fmt.Sprintf("alpha version%d", i)))
	}
	if len(kwReclaim.docIDs) > 65 || len(kwReclaim.docLens) > 65 || len(kwReclaim.docTerms) > 65 {
		t.Fatalf("MemoryKeyword slots not reclaimed: docIDs=%d docLens=%d docTerms=%d",
			len(kwReclaim.docIDs), len(kwReclaim.docLens), len(kwReclaim.docTerms))
	}
	gotReclaim := must(kwReclaim.Search(bg, "alpha", 5))(t)
	if len(gotReclaim) != 1 || gotReclaim[0].ChunkID != "only" {
		t.Fatalf("MemoryKeyword after slot compaction = %+v, want [only]", gotReclaim)
	}
}

func TestPgVectorDeterministicTieBreakBeforeLimit(t *testing.T) {
	s := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: 3, Model: "test"})
	bg := context.Background()
	// Insert "b" before "a" with identical vectors so physical insertion order
	// favors "b"; LIMIT 1 must still pick "a" deterministically.
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "b", DocID: "d1", Text: "second", Vec: vec3(1, 0, 0)},
		{ID: "a", DocID: "d1", Text: "first", Vec: vec3(1, 0, 0)},
	}))
	hits := must(s.Candidates(bg, vec3(1, 0, 0), Filter{}, 1))(t)
	if len(hits) != 1 || hits[0].Chunk.ID != "a" {
		t.Fatalf("PgVector tied LIMIT 1 = %+v, want [a]", hits)
	}
}

func TestFlatStoreDuplicateChunkIDSurvivesRemoveDoc(t *testing.T) {
	s := NewFlatStore(3, "test")
	bg := context.Background()
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "dup", DocID: "d1", Text: "first", Vec: vec3(1, 0, 0)},
		{ID: "dup", DocID: "d2", Text: "second", Vec: vec3(0, 1, 0)},
	}))
	mustNoErr(t, s.RemoveDoc(bg, "d1"))
	got, ok := s.ChunkByID("dup")
	if !ok || got.DocID != "d2" || got.Text != "second" {
		t.Fatalf("ChunkByID after removing first duplicate = (%+v, %v), want d2/second", got, ok)
	}
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "other", DocID: "d3", Text: "other", Vec: vec3(0, 1, 0)},
		{ID: "dup", DocID: "d4", Text: "third", Vec: vec3(0, 1, 0)},
		{ID: "dup", DocID: "d5", Text: "fourth", Vec: vec3(0, 1, 0)},
	}))
	mustNoErr(t, s.RemoveDoc(bg, "d2"))
	got, _ = s.ChunkByID("dup")
	mustIf(t, got.Text != "third", "ChunkByID = %q, want the duplicate stored first", got.Text)
	mustNoErr(t, s.RemoveDoc(bg, "d4"))
	got, _ = s.ChunkByID("dup")
	mustIf(t, got.Text != "fourth" || s.Stats().Chunks != 2, "ChunkByID = %q with %+v", got.Text, s.Stats())
	wide := NewFlatStore(3, "test")
	var first, second []Chunk
	for i := range 40 {
		first = append(first, Chunk{ID: fmt.Sprintf("a%02d", i), DocID: "da", Text: "a", Vec: vec3(1, 0, 0)})
		second = append(second, Chunk{ID: fmt.Sprintf("b%02d", i), DocID: "db", Text: "b", Vec: vec3(0, 1, 0)})
	}
	mustNoErr(t, wide.Add(bg, first))
	mustNoErr(t, wide.Add(bg, second))
	mustNoErr(t, wide.RemoveDoc(bg, "da"))
	mustIf(t, len(wide.chunks) != 40, "remaining chunks=%d", len(wide.chunks))
	for i, p := range wide.byDoc["db"] {
		mustIf(t, p < 0 || p >= len(wide.chunks) || wide.chunks[p].DocID != "db" || wide.docAt[p] != i, "stale byDoc slot %d -> %d", i, p)
	}
	kept, found := wide.ChunkByID("b00")
	mustIf(t, !found || kept.DocID != "db", "lost remaining chunk")
}
