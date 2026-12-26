package semantic

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var chunkCols = []string{"id", "doc_id", "source", "text", "offset_start", "offset_end", "meta", "embedding", "owner"}

type pickEmbedder struct{}

func (pickEmbedder) Dim() int     { return 2 }
func (pickEmbedder) Name() string { return "test" }
func (pickEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if strings.HasPrefix(text, "decoy") || text == "needle" {
			out[i] = []float32{1, 0}
		} else {
			out[i] = []float32{0, 1}
		}
	}
	return out, nil
}

type scaledEmbedder struct{ scale float32 }

var scaledDirections = map[string][]float32{
	"query": {1, 0, 0}, "alpha": {1, 0, 0}, "alpha-ii": {0.99, 0.14, 0}, "gamma": {0.7, 0, 0.71},
}

func (e scaledEmbedder) Name() string { return "scaled" }
func (e scaledEmbedder) Dim() int     { return 3 }
func (e scaledEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		v := slices.Clone(scaledDirections[text])
		for j := range v {
			v[j] *= e.scale
		}
		out[i] = v
	}
	return out, nil
}

type lengthReranker struct{}

func (lengthReranker) Rerank(_ context.Context, _ string, hits []Hit) ([]Hit, error) {
	slices.SortStableFunc(hits, func(a, b Hit) int { return len(b.Chunk.Text) - len(a.Chunk.Text) })
	for i := range hits {
		hits[i].Score, hits[i].Reason = float64(len(hits[i].Chunk.Text)), "rerank"
	}
	return hits, nil
}

type errReranker struct{ err error }

func (e errReranker) Rerank(context.Context, string, []Hit) ([]Hit, error) { return nil, e.err }

type panickySearch struct{ *MemoryKeyword }

func (panickySearch) Search(context.Context, string, int) ([]KeywordHit, error) { panic("backend bug") }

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

func mockedHybrid(t *testing.T) (*index, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	mustNoErr(t, err)
	t.Cleanup(func() { _ = db.Close() })
	s, err := NewPgVector(db, PgVectorConfig{Dim: 2, Model: "test"})
	mustNoErr(t, err)
	mock.ExpectQuery(`AS distance`).WillReturnRows(sqlmock.NewRows(append(slices.Clone(chunkCols), "distance")))
	raw := sqlmock.NewRows([]string{"id", "score"})
	for i := range candidateWidth(1) {
		raw.AddRow(fmt.Sprintf("k%d", i), 1.0)
	}
	mock.ExpectQuery(`ts_rank`).WillReturnRows(raw)
	return &index{embedder: pickEmbedder{}, store: s, keyword: s.Keyword()}, mock
}

func TestHybridFallsBackWithoutKeyword(t *testing.T) {
	idx := openStubIndex(t, 64, Document{ID: "a", Text: "alpha bravo"})
	hits := mustQueryHits(t, idx, Query{Text: "alpha", K: 5, Hybrid: true})
	mustIf(t, len(hits) == 0, "no hits")
}

func TestMemoryKeywordRanksExactMatchesFirst(t *testing.T) {
	ctx := context.Background()
	kw := NewMemoryKeyword()
	for id, text := range map[string]string{
		"doc-a": "the quick brown fox jumps over the lazy dog",
		"doc-b": "a completely different sentence about cats",
		"doc-c": "fox news but only loosely about foxes",
	} {
		mustNoErr(t, kw.Index(ctx, id, text))
	}
	hits, err := kw.Search(ctx, "quick brown fox", 3)
	mustNoErrf(t, err, "Search")
	mustIf(t, len(hits) == 0 || hits[0].ChunkID != "doc-a", "top hit = %+v, want doc-a", hits)
}

func TestHybridQueryBoostsExactTermMatches(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(128), Keyword: NewMemoryKeyword()})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "exact", Text: "quokka husbandry guidelines"},
		Document{ID: "decoy1", Text: "general marsupial care notes"},
		Document{ID: "decoy2", Text: "kangaroo handling protocol"},
	))
	hits := mustQueryHits(t, idx, Query{Text: "quokka husbandry", K: 3, Hybrid: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "exact", "top hit = %+v, want exact", hits)
	mustIf(t, hits[0].Reason != "hybrid", "reason = %q, want hybrid", hits[0].Reason)
}

func TestMMRReducesNearDuplicates(t *testing.T) {
	idx := openStubIndex(t, 128,
		Document{ID: "r1", Text: "gofastr router middleware chain"},
		Document{ID: "r2", Text: "gofastr router middleware chain duplicate"},
		Document{ID: "r3", Text: "gofastr router middleware chain triplicate"},
		Document{ID: "c1", Text: "gofastr caching memory backend"},
		Document{ID: "c2", Text: "gofastr caching redis backend"},
	)
	plain := mustQueryHits(t, idx, Query{Text: "gofastr router caching", K: 3})
	mmrd := mustQueryHits(t, idx, Query{Text: "gofastr router caching", K: 3, MMRLambda: 0.4})
	hasCache := slices.ContainsFunc(mmrd, func(h Hit) bool { return strings.HasPrefix(h.Chunk.DocID, "c") })
	mustIf(t, !hasCache, "MMR didn't surface diverse content: %+v", mmrd)
	for _, h := range mmrd {
		mustIf(t, h.Reason != "mmr", "MMR hit reason = %q, want mmr (plain=%+v)", h.Reason, plain)
	}
}

func TestRerankWithoutProviderErrors(t *testing.T) {
	idx := openStubIndex(t, 32, Document{ID: "a", Text: "anything"})
	_, err := idx.Query(context.Background(), Query{Text: "anything", Rerank: true})
	mustFail(t, err, "expected error when Rerank=true without a Reranker")
}

func TestRerankerReordersResults(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Reranker: lengthReranker{}})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "short", Text: "go"},
		Document{ID: "medium", Text: "go and gofastr"},
		Document{ID: "long", Text: "go and gofastr and more text about routing and middleware"},
	))
	hits := mustQueryHits(t, idx, Query{Text: "go gofastr routing", K: 3, Rerank: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "long" || hits[0].Reason != "rerank", "rerank top = %+v, want long/rerank", hits)
}

func TestRerankCanChangeTopOne(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Reranker: lengthReranker{}})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "exact", Text: "zebra"},
		Document{ID: "long", Text: "zebra grazing beside a long dusty road at noon"},
	))
	vec := mustQueryHits(t, idx, Query{Text: "zebra", K: 1})
	mustIf(t, len(vec) != 1 || vec[0].Chunk.DocID != "exact", "vector top-1 = %+v, want exact", vec)
	rr := mustQueryHits(t, idx, Query{Text: "zebra", K: 1, Rerank: true})
	mustIf(t, len(rr) != 1 || rr[0].Chunk.DocID != "long", "reranked top-1 = %+v, want long", rr)
}

func TestRerankerErrorPropagates(t *testing.T) {
	want := errors.New("rerank exploded")
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Reranker: errReranker{err: want}})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "anything"}))
	_, err := idx.Query(context.Background(), Query{Text: "anything", Rerank: true})
	mustIf(t, !errors.Is(err, want), "err = %v, want wrapping %v", err, want)
}

func TestFuseKeepsTheVectorHitAndOrdersTies(t *testing.T) {
	vec := []Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}}
	kw := []Hit{{Chunk: Chunk{ID: "a"}}, {Chunk: Chunk{ID: "b"}}}
	out := fuseRRF(vec, kw)
	mustIf(t, out[0].Chunk.ID != "a" || out[0].Chunk.Vec == nil, "the fused hit lost the vector MMR needs: %+v", out[0])
	for range 50 {
		tied := fuseRRF([]Hit{{Chunk: Chunk{ID: "b"}}}, []Hit{{Chunk: Chunk{ID: "a"}}})
		mustIf(t, tied[0].Chunk.ID != "a" || tied[1].Chunk.ID != "b", "hits tied on score fused as %s, %s; want ordered by id", tied[0].Chunk.ID, tied[1].Chunk.ID)
	}
}

func TestMMRKeepsAKeywordOnlyHitsScore(t *testing.T) {
	hits := []Hit{
		{Chunk: Chunk{ID: "kw"}, Score: 0.9},
		{Chunk: Chunk{ID: "vec", Vec: []float32{0.1, 0.995}}, Score: 0.1},
	}
	out := mmr([]float32{1, 0}, hits, 0.1, 2)
	mustLogIf(t, out[0].Chunk.ID != "kw", "a keyword-only hit with no vector lost its relevance: first pick %s", out[0].Chunk.ID)
}

func TestMMRNegativeSimilarityRanks(t *testing.T) {
	hit := func(id string, x, y float32) Hit { return Hit{Chunk: Chunk{ID: id, DocID: id, Vec: []float32{x, y}}} }
	out := mmr([]float32{1, 0}, []Hit{hit("A", 0.6, 0.8), hit("C", 0.8, -0.6), hit("B", -0.6, -0.8)}, 1, 3)
	got := hitDocIDs(out)
	mustLogIf(t, !slices.Equal(got, []string{"A", "B", "C"}), "mmr order = %v, want [A B C]", got)
}

func TestMMRIgnoresQueryVectorLength(t *testing.T) {
	order := func(scale float32) []string {
		idx := openTestIndex(t, Options{Embedder: scaledEmbedder{scale: scale}})
		for _, id := range []string{"alpha", "alpha-ii", "gamma"} {
			mustNoErr(t, idx.Add(context.Background(), Document{ID: id, Text: id}))
		}
		return hitDocIDs(mustQueryHits(t, idx, Query{Text: "query", K: 2, MMRLambda: 0.6}))
	}
	unit, long := order(1), order(10)
	mustIf(t, !slices.Equal(unit, []string{"alpha", "gamma"}), "unit-length query picked %v, want [alpha gamma]", unit)
	mustLogIf(t, !slices.Equal(long, unit), "a query vector ten units long picked %v, a unit one %v", long, unit)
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
			hits, err := idx.Query(context.Background(), Query{Text: "needle", K: 1, Hybrid: true, Filter: Filter{Source: "public"}})
			mustLogIf(t, !errors.Is(err, lost), "Query = %v, %v; want the failed read", hits, err)
			mustLogIf(t, mock.ExpectationsWereMet() != nil, "mock expectations unmet")
		})
	}
}

func TestPgHybridQueryReportsAFailedLookup(t *testing.T) {
	s := newPgStore(t, 2)
	idx := openTestIndex(t, Options{Embedder: pickEmbedder{}, Store: s, Keyword: droppingKeyword{s.Keyword(), s}})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "target", Text: "filler needle"}))
	hits, err := idx.Query(context.Background(), Query{Text: "needle", K: 1, Hybrid: true})
	mustLogIf(t, err == nil, "Query = %v with no error, after the keyword hits could not be read", hits)
}

func makeScopedNeedleDocs() []Document {
	docs := make([]Document, 0, 100)
	for i := range 49 {
		docs = append(docs, Document{ID: fmt.Sprintf("decoy-%02d", i), Source: "public", Text: "decoy"})
	}
	docs = append(docs, Document{ID: "target", Source: "public", Text: "needle filler"})
	for i := range 50 {
		docs = append(docs, Document{ID: fmt.Sprintf("private-%02d", i), Source: "private", Text: "needle needle"})
	}
	return docs
}

func assertHybridKeywordScopesBeforeCut(t *testing.T, store Store) {
	t.Helper()
	var kw KeywordBackend = NewMemoryKeyword()
	if pg, ok := store.(*PgVectorStore); ok {
		kw = pg.Keyword()
	}
	idx := openTestIndex(t, Options{Embedder: pickEmbedder{}, Store: store, Keyword: kw})
	mustNoErr(t, idx.Add(context.Background(), makeScopedNeedleDocs()...))
	hits := mustQueryHits(t, idx, Query{Text: "needle", K: 1, Hybrid: true, Filter: Filter{Source: "public"}})
	mustIf(t, len(hits) != 1 || hits[0].Chunk.DocID != "target", "top hit = %+v, want target: out-of-scope keyword matches crowded it out", hits)
}

func TestHybridKeywordScopesBeforeCut(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) Store{
		"flat":     func(*testing.T) Store { return nil },
		"pgvector": func(t *testing.T) Store { return newPgStore(t, 2) },
	} {
		t.Run(name, func(t *testing.T) { assertHybridKeywordScopesBeforeCut(t, mk(t)) })
	}
}

func TestKeywordSearchPanicIsAnError(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Keyword: panickySearch{NewMemoryKeyword()}})
	_, err := idx.Query(context.Background(), Query{Text: "x", Hybrid: true})
	mustFail(t, err, "panicking keyword search returned no error")
}

func assertKeywordRebuiltOnOpen(t *testing.T, store Store) {
	t.Helper()
	ctx, emb := context.Background(), NewStubEmbedder(8)
	first := openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: NewMemoryKeyword()})
	mustNoErr(t, first.Add(ctx, Document{ID: "a", Text: "quokka husbandry guidelines"}))
	kw := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: kw})
	hits, err := kw.Search(ctx, "quokka", 5)
	mustNoErr(t, err)
	mustIf(t, len(hits) != 1, "second Open's keyword index holds %d hits for a stored term, want 1", len(hits))
}

func TestKeywordRebuiltOnOpenFlat(t *testing.T) {
	assertKeywordRebuiltOnOpen(t, NewFlatStore(8, "stub-fnv-bow"))
}

func TestMemoryKeywordSearchIsLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("indexes 20k docs")
	}
	ctx, kw := context.Background(), NewMemoryKeyword()
	for i := range 20000 {
		mustNoErr(t, kw.Index(ctx, fmt.Sprintf("c%d", i), fmt.Sprintf("shared term number %d", i)))
	}
	start := time.Now()
	hits, err := kw.Search(ctx, "shared term", 10)
	mustNoErr(t, err)
	mustIf(t, time.Since(start) > time.Second, "Search over 20k docs took %v, want well under 1s", time.Since(start))
	mustIf(t, len(hits) != 10, "got %d hits, want 10", len(hits))
}

func TestMemoryKeywordTotalLenTracks(t *testing.T) {
	ctx, kw := context.Background(), NewMemoryKeyword()
	_ = kw.Index(ctx, "a", "one two three")
	_ = kw.Index(ctx, "b", "four five")
	_ = kw.Index(ctx, "a", "six")
	_ = kw.Delete(ctx, "b")
	_ = kw.Delete(ctx, "missing")
	mustIf(t, kw.totalLen != 1, "totalLen = %d, want 1 (only doc a's one token)", kw.totalLen)
}

func openSQLiteKeyword(t *testing.T) KeywordBackend {
	t.Helper()
	fts, err := search.NewSQLiteFTS(sqltest.OpenMemory(t), search.SQLiteFTSConfig{})
	mustNoErr(t, err)
	if err := fts.EnsureSchema(context.Background()); err != nil {
		t.Skipf("FTS5 unavailable: %v", err)
	}
	return WrapSearchBackend(fts)
}

func indexSubscriptDocs(t *testing.T, kw KeywordBackend) Index {
	t.Helper()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Keyword: kw})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "water", Text: "H₂O"},
		Document{ID: "decoy1", Text: "quarterly revenue forecast"},
		Document{ID: "decoy2", Text: "garden irrigation schedule"},
	))
	return idx
}

func TestHybridFindsSubscriptTerm(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) KeywordBackend{
		"memory": func(*testing.T) KeywordBackend { return NewMemoryKeyword() },
		"sqlite": openSQLiteKeyword,
	} {
		t.Run(name, func(t *testing.T) {
			kw := mk(t)
			idx := indexSubscriptDocs(t, kw)
			kwHits, err := kw.Search(context.Background(), "H₂O", 5)
			mustNoErr(t, err)
			mustIf(t, len(kwHits) == 0, "keyword leg found nothing for H₂O")
			hits := mustQueryHits(t, idx, Query{Text: "H₂O", K: 1, Hybrid: true})
			mustIf(t, len(hits) != 1 || hits[0].Chunk.DocID != "water", "hybrid hits for H₂O = %+v, want water", hits)
		})
	}
}

func TestKeywordCapKeepsSubscriptWhole(t *testing.T) {
	words := make([]string, 0, maxKeywordQueryTerms)
	for i := range maxKeywordQueryTerms - 1 {
		words = append(words, "w"+strings.Repeat("x", i+1))
	}
	q := strings.Join(words, " ") + " H₂O"
	got := boundedKeywordText(q)
	mustIf(t, got != q, "bounded text ends %q, want the whole of H₂O kept", got[max(0, len(got)-12):])
}

func TestMemoryKeywordSubscriptIsOneTerm(t *testing.T) {
	ctx, kw := context.Background(), NewMemoryKeyword()
	mustNoErr(t, kw.Index(ctx, "letters", "o and h"))
	mustNoErr(t, kw.Index(ctx, "water", "h₂o"))
	hits, err := kw.Search(ctx, "H₂O", 5)
	mustNoErr(t, err)
	mustIf(t, len(hits) != 1 || hits[0].ChunkID != "water", "hits for H₂O = %+v, want only water", hits)
}
