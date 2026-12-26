package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type sharedFlat struct{ *FlatStore }

func (sharedFlat) sharedAcrossProcesses() {}

type listlessStore struct{ Store }

type ownerRecorder struct {
	search.Backend
	docs []search.Document
}

func (r *ownerRecorder) Index(ctx context.Context, d search.Document) error {
	r.docs = append(r.docs, d)
	return r.Backend.Index(ctx, d)
}

type panicReranker struct{}

func (panicReranker) Rerank(context.Context, string, []Hit) ([]Hit, error) { panic("reranker boom") }

type panicOnQueryEmbedder struct{ *StubEmbedder }

func (p panicOnQueryEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 1 && texts[0] == "boom" {
		panic("embedder boom")
	}
	return p.StubEmbedder.Embed(ctx, texts)
}

type scopeRoundTrip func(*http.Request) (*http.Response, error)

func (f scopeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func scopeOllama(body string, dim int) *OllamaEmbedder {
	return NewOllamaEmbedder(OllamaConfig{Dim: dim, Client: &http.Client{Transport: scopeRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}})
}

type scopePanicBackend struct{ search.Backend }

func (scopePanicBackend) Search(context.Context, search.Query) ([]search.Result, error) {
	panic("scope backend")
}

type recordingKeyword struct {
	mu    sync.Mutex
	texts []string
}

func (r *recordingKeyword) Index(context.Context, string, string) error { return nil }
func (r *recordingKeyword) Delete(context.Context, string) error        { return nil }
func (r *recordingKeyword) Search(_ context.Context, text string, _ int) ([]KeywordHit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.texts = append(r.texts, text)
	return nil, nil
}

func chunkMatches(c *Chunk, f Filter) bool { return newFilterMatcher(f).matches(c) }

func indexFiles(t *testing.T, dir string) []byte {
	t.Helper()
	var out []byte
	for _, name := range []string{"store.snap", "store.wal"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	return out
}

func eraseApp(t *testing.T) *framework.App {
	t.Helper()
	return framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)))
}

func storeResult(rep framework.EraseReport, name string) (framework.EraseTableResult, bool) {
	for _, r := range rep.Stores {
		if r.Name == name {
			return r, true
		}
	}
	return framework.EraseTableResult{}, false
}

func storeRegistered(name string) bool {
	return slices.ContainsFunc(datexport.AllStoreErasers(), func(e datexport.StoreEraser) bool { return e.Name == name })
}

func docOwners(t *testing.T, idx Index) []string {
	t.Helper()
	var got []string
	for _, h := range mustQueryHits(t, idx, Query{Text: "diary", K: 10}) {
		got = append(got, h.Chunk.DocID+":"+h.Chunk.Owner)
	}
	slices.Sort(got)
	return slices.Compact(got)
}

func TestEraseRewritesIndexFiles(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir})
	mustNoErr(t, idx.Add(ctx,
		Document{ID: "v1", Text: "victim snapshot diary", Owner: "victim"},
		Document{ID: "b1", Text: "bystander diary", Owner: "bystander"},
	))
	mustNoErr(t, idx.Snapshot())
	mustNoErr(t, idx.Add(ctx, Document{ID: "v2", Text: "victim wal diary", Owner: "victim"}))
	app := eraseApp(t)

	dry, err := app.EraseUserData(ctx, "victim", framework.WithEraseDryRun())
	mustNoErrf(t, err, "dry run")
	mustIf(t, !bytes.Contains(indexFiles(t, dir), []byte("victim wal diary")), "dry run removed victim text")
	rep, err := app.EraseUserData(ctx, "victim")
	mustNoErrf(t, err, "EraseUserData")

	files := indexFiles(t, dir)
	for _, text := range []string{"victim snapshot diary", "victim wal diary"} {
		mustLogIf(t, bytes.Contains(files, []byte(text)), "index files still hold %q", text)
	}
	mustLogIf(t, !bytes.Contains(files, []byte("bystander diary")), "bystander removed from snapshot")
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander"}), "index after erase: %v", docOwners(t, idx))
	got, ok := storeResult(rep, "semantic:"+dir)
	want, _ := storeResult(dry, "semantic:"+dir)
	mustLogIf(t, !ok || got.RowsAffected != 2 || want.RowsAffected != 2, "report=%+v dry=%+v", rep.Stores, dry.Stores)
}

func TestEraseReachesMemoryIndex(t *testing.T) {
	idx := openStubIndex(t, 16,
		Document{ID: "v1", Text: "victim diary", Owner: "victim"},
		Document{ID: "b1", Text: "bystander diary", Owner: "bystander"},
	)
	name := idx.(*index).eraseName
	mustIf(t, !storeRegistered(name), "in-memory index registered no store eraser")
	rep, err := eraseApp(t).EraseUserData(context.Background(), "victim")
	mustNoErr(t, err)
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander"}), "index after erase: %v", docOwners(t, idx))
	got, ok := storeResult(rep, name)
	mustLogIf(t, !ok || got.RowsAffected != 1, "report stores = %+v", rep.Stores)
	mustNoErr(t, idx.Close())
	mustLogIf(t, storeRegistered(name), "%s still registered after Close", name)
}

func TestIndexSkipsEraserItCannotRun(t *testing.T) {
	for _, st := range []Store{sharedFlat{NewFlatStore(16, "stub")}, listlessStore{NewFlatStore(16, "stub")}} {
		idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: st})
		mustLogIf(t, idx.(*index).eraseName != "", "index over %T registered store eraser %q", st, idx.(*index).eraseName)
	}
}

func TestReadOnlyIndexRegistersNoEraser(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(Options{Embedder: NewStubEmbedder(16), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, w.Close())
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, ReadOnly: true})
	mustLogIf(t, storeRegistered("semantic:"+dir), "read-only index registered a store eraser")
}

func TestClosedIndexLeavesErasure(t *testing.T) {
	dir := t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(16), Path: dir})
	mustNoErr(t, err)
	mustIf(t, !storeRegistered("semantic:"+dir), "store eraser missing after Open")
	mustNoErr(t, idx.Close())
	mustLogIf(t, storeRegistered("semantic:"+dir), "store eraser still registered after Close")
}

func TestEraseFinishesPendingReplace(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	kw := &flakyKeyword{MemoryKeyword: NewMemoryKeyword()}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: kw})
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "victim first diary", Owner: "victim"}))
	kw.fails = 1
	mustFail(t, idx.Add(ctx, Document{ID: "d", Text: "victim second diary", Owner: "victim"}), "failing keyword delete not reported")
	ix := idx.(*index)
	n, err := ix.eraseOwner(ctx, "victim", true)
	mustIf(t, err != nil || n != 1, "dry run = %d, %v", n, err)
	n, err = ix.eraseOwner(ctx, "victim", false)
	mustIf(t, err != nil || n != 1, "erase = %d, %v", n, err)
	mustLogIf(t, idx.Stats().Docs != 0, "Docs = %d after erase", idx.Stats().Docs)
	files := indexFiles(t, dir)
	for _, text := range []string{"victim first diary", "victim second diary"} {
		mustLogIf(t, bytes.Contains(files, []byte(text)), "index files still hold %q", text)
	}
}

func TestEraseRemovesPgVectorChunks(t *testing.T) {
	db := openPgVector(t)
	store := newPgStoreCfg(t, db, PgVectorConfig{Dim: 8, Model: "test", Table: "note_chunks"})
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: store})
	ctx := context.Background()
	mustNoErr(t, idx.Add(ctx,
		Document{ID: "v1", Text: "diary of the victim", Owner: "victim"},
		Document{ID: "b1", Text: "diary of the bystander", Owner: "bystander"},
		Document{ID: "n1", Text: "diary help page"},
	))
	mustIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander", "n1:", "v1:victim"}), "before erase: %v", docOwners(t, idx))
	_, err := framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "victim")
	mustNoErr(t, err)
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander", "n1:"}), "after erase: %v", docOwners(t, idx))
}

func TestPgVectorAddsOwnerColumn(t *testing.T) {
	db := openPgVector(t)
	if _, err := db.Exec(`CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		t.Skipf("pgvector unavailable: %v", err)
	}
	_, err := db.Exec(`CREATE TABLE embed_chunks (id TEXT PRIMARY KEY, doc_id TEXT NOT NULL,
		source TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '',
		offset_start INTEGER NOT NULL DEFAULT 0, offset_end INTEGER NOT NULL DEFAULT 0,
		meta JSONB NOT NULL DEFAULT '{}', embedding vector(8) NOT NULL)`)
	mustNoErr(t, err)
	store := newPgStoreCfg(t, db, PgVectorConfig{Dim: 8, Model: "test"})
	mustNoErr(t, store.EnsureSchema(context.Background()))
	_, err = db.Exec(`SELECT owner FROM embed_chunks`)
	mustLogIf(t, err != nil, "owner column missing: %v", err)
}

func TestFlatStoreKeepsOwner(t *testing.T) {
	path := t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(8), Path: path})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "v1", Text: "diary", Owner: "victim"}))
	mustNoErr(t, idx.Snapshot())
	_ = idx.Close()
	idx = openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Path: path})
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"v1:victim"}), "after reload: %v", docOwners(t, idx))
}

func TestKeywordCopyKeepsOwner(t *testing.T) {
	rec := &ownerRecorder{Backend: search.NewMemory()}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Keyword: WrapSearchBackend(rec)})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "v1", Text: "diary", Owner: "victim"}))
	mustIf(t, len(rec.docs) == 0, "nothing reached the keyword backend")
	for _, d := range rec.docs {
		mustLogIf(t, d.Owner != "victim", "keyword copy %q has owner %q", d.ID, d.Owner)
	}
}

func TestSemanticRedMetaPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	w := NewWatcher(nil, WatchOptions{MetadataFunc: func(string) map[string]any { panic("boom \x1b]0;pwned \u202e and \u009bCSI") }})
	_ = w.safeMetadata("/tmp/red-probe.md")
	got := sink.Get("panic")
	mustIf(t, got == "", "MetadataFunc panic never reached slog sink (attrs=%v)", sink.Attrs())
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		mustLogIf(t, strings.Contains(got, bad), "recovered panic reached slog unscrubbed (%q in %q)", bad, got)
	}
	mustLogIf(t, !strings.Contains(got, "boom") || !strings.Contains(got, "pwned"), "visible panic text lost: %q", got)
}

func TestQueryMetaMatchHugeExponentIsCheap(t *testing.T) {
	idx := openStubIndex(t, 16)
	docs := make([]Document, 2000)
	for i := range docs {
		docs[i] = Document{ID: fmt.Sprint("d", i), Text: "hello world", Metadata: map[string]any{"n": json.Number("1e131000")}}
	}
	mustNoErr(t, idx.Add(context.Background(), docs...))
	h, start := Handler(idx, WithInsecureDisabledAuth()), time.Now()
	for body, want := range map[string]int{
		`{"text":"hello","filter":{"meta_match":{"n":1e999999}}}`:  http.StatusBadRequest,
		`{"text":"hello","filter":{"meta_match":{"n":1e-999999}}}`: http.StatusBadRequest,
		`{"text":"hello","filter":{"meta_match":{"n":1e131071}}}`:  http.StatusOK,
		`{"text":"hello","filter":{"meta_match":{"n":7}}}`:         http.StatusOK,
	} {
		rec := serveReq(h, http.MethodPost, "/query", body, "application/json", "")
		mustLogIf(t, rec.Code != want, "%s: status %d, want %d (%s)", body, rec.Code, want, rec.Body)
	}
	mustIf(t, time.Since(start) > 5*time.Second, "filtered queries over 2000 chunks took %v", time.Since(start))
}

func TestMetaMatchNumbersCompareByValue(t *testing.T) {
	c := Chunk{Metadata: map[string]any{"n": json.Number("50.0e-1"), "z": 0, "big": json.Number("9007199254740993")}}
	for _, tc := range []struct {
		key  string
		want any
		ok   bool
	}{
		{"n", 5, true}, {"n", json.Number("0.5e1"), true}, {"n", json.Number("-5"), false}, {"n", 5.5, false},
		{"z", json.Number("-0.00e7"), true}, {"z", 1, false},
		{"big", json.Number("9007199254740993"), true}, {"big", json.Number("9007199254740992"), false},
		{"n", json.Number("1e99999999999999999999"), false},
	} {
		got := chunkMatches(&c, Filter{MetaMatch: map[string]any{tc.key: tc.want}})
		mustLogIf(t, got != tc.ok, "%s = %v: matched %v, want %v", tc.key, tc.want, got, tc.ok)
	}
}

func TestFlatStoreCandidatesHonorsCancel(t *testing.T) {
	s := NewFlatStore(2, "m")
	mustNoErr(t, s.Add(context.Background(), []Chunk{{ID: "a", DocID: "a", Vec: []float32{1, 0}}}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Candidates(ctx, []float32{1, 0}, Filter{}, 5)
	mustIf(t, !errors.Is(err, context.Canceled), "err = %v, want context.Canceled", err)
}

func TestQueryCallerFaultsAnswer400(t *testing.T) {
	idx := openStubIndex(t, 16, Document{ID: "a", Text: "hello world"})
	h := Handler(idx, WithInsecureDisabledAuth())
	for _, body := range []string{
		`{"text":"hello","mmr_lambda":2}`, `{"text":"hello","rerank":true}`,
		`{"text":"hel\u0000lo"}`, `{"text":"hello","filter":{"source":"a\u0000"}}`,
		`{"text":"hello","filter":{"kind":"a\u0000"}}`, `{"text":"hello","filter":{"meta_match":{"k":"a\u0000"}}}`,
		`{"text":"hello","filter":{"meta_match":{"k":1e200000}}}`,
	} {
		rec := serveReq(h, http.MethodPost, "/query", body, "application/json", "")
		mustLogIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"query_invalid"`), "%s: %d %s", body, rec.Code, rec.Body)
	}
	var invalid *InvalidQueryError
	_, err := idx.Query(context.Background(), Query{Text: "x", MMRLambda: 2})
	mustIf(t, !errors.As(err, &invalid), "Query err = %v, want *InvalidQueryError", err)
}

func TestQueryRecoversBackendPanics(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: panicOnQueryEmbedder{NewStubEmbedder(16)}, Reranker: panicReranker{}})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "hello world"}))
	for _, q := range []Query{{Text: "boom"}, {Text: "hello", Rerank: true}} {
		hits, err := idx.Query(context.Background(), q)
		mustLogIf(t, err == nil || !strings.Contains(err.Error(), "panicked") || hits != nil, "Query(%+v) = %v, %v", q, hits, err)
	}
}

func TestWatcherSkipsDirectoryDeletedMidWalk(t *testing.T) {
	root := t.TempDir()
	mustNoErr(t, os.MkdirAll(filepath.Join(root, "zdir"), 0o755))
	mustWrite(t, filepath.Join(root, "a.txt"), "alpha")
	mustWrite(t, filepath.Join(root, "zdir", "b.txt"), "beta")
	idx := openStubIndex(t, 16)
	w := NewWatcher(idx, WatchOptions{PollInterval: -1, MetadataFunc: func(string) map[string]any {
		_ = os.RemoveAll(filepath.Join(root, "zdir"))
		return nil
	}})
	mustNoErr(t, w.ScanOnce(context.Background(), root))
	mustIf(t, idx.Stats().Docs != 1, "docs = %d, want 1", idx.Stats().Docs)
	mustFail(t, w.ScanOnce(context.Background(), filepath.Join(root, "missing")), "missing root must fail scan")
}

func TestMMRFullDiversityPrefersDistinct(t *testing.T) {
	hits := []Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "dup", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "b", Vec: []float32{0, 1}}}}
	got := mmr([]float32{1, 0}, hits, 1, 2)
	mustIf(t, len(got) != 2 || got[1].Chunk.ID != "b", "%v", got)
}

func TestMMRAccountsForNegativeSimilarity(t *testing.T) {
	hits := []Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "orthogonal", Vec: []float32{0, 1}}}, {Chunk: Chunk{ID: "opposite", Vec: []float32{-1, 0}}}}
	got := mmr([]float32{1, 0}, hits, 0.9, 2)
	mustIf(t, len(got) != 2 || got[1].Chunk.ID != "opposite", "%v", got)
}

func TestQueryRejectsInvalidMMRLambda(t *testing.T) {
	idx := openStubIndex(t, 8)
	for _, v := range []float64{math.NaN(), math.Inf(1), -0.1, 1.1} {
		_, err := idx.Query(context.Background(), Query{Text: "q", MMRLambda: v})
		mustLogIf(t, err == nil, "accepted invalid lambda %v", v)
	}
}

func TestKeywordDuplicateTermsDoNotChangeRank(t *testing.T) {
	ctx, m := context.Background(), NewMemoryKeyword()
	mustNoErr(t, m.Index(ctx, "a", "alpha"))
	mustNoErr(t, m.Index(ctx, "b", "beta"))
	one, _ := m.Search(ctx, "alpha beta", 2)
	two, _ := m.Search(ctx, "alpha beta beta", 2)
	mustIf(t, !slices.Equal(one, two), "duplicate query term altered rank: %v %v", one, two)
}

func TestOllamaRejectsInconsistentDimensions(t *testing.T) {
	for _, e := range []*OllamaEmbedder{scopeOllama(`{"embeddings":[[1],[1,0]]}`, 0), scopeOllama(`{"embeddings":[[1],[1]]}`, 2)} {
		_, err := e.Embed(context.Background(), []string{"a", "b"})
		mustFail(t, err, "accepted incompatible dimensions")
	}
}

func TestOllamaRejectsEmptyEmbeddings(t *testing.T) {
	_, err := scopeOllama(`{"embeddings":[[]]}`, 0).Embed(context.Background(), []string{"a"})
	mustFail(t, err, "accepted empty embedding")
}

func TestOllamaResponseCapDetectsExtraBytes(t *testing.T) {
	_, err := scopeOllama(`{"embeddings":[[1]]}`+strings.Repeat(" ", 10<<20), 0).Embed(context.Background(), []string{"a"})
	mustFail(t, err, "response cap silently discarded extra bytes")
}

func TestKeywordTermCapHandlesUnicodeWhitespace(t *testing.T) {
	got := boundedKeywordText(strings.Repeat("x\u2003", 80))
	mustIf(t, len(strings.Fields(got)) > 64, "unicode whitespace bypassed keyword cap")
}

func TestKeywordTermCapCountsTokens(t *testing.T) {
	parts := make([]string, 1000)
	for i := range parts {
		parts[i] = fmt.Sprintf("a%d", i)
	}
	n := len(keywordTokens(boundedKeywordText(strings.Join(parts, ","))))
	mustIf(t, n > maxKeywordQueryTerms, "comma-joined query kept %d terms past cap %d", n, maxKeywordQueryTerms)
}

func TestSearchAdapterContainsSearchPanic(t *testing.T) {
	defer func() { mustIf(t, recover() != nil, "panic escaped") }()
	_, err := WrapSearchBackend(scopePanicBackend{}).Search(context.Background(), "q", 1)
	mustFail(t, err, "expected error")
}

func TestMemoryKeywordHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := NewMemoryKeyword()
	mustLogIf(t, !errors.Is(m.Index(ctx, "a", "x"), context.Canceled), "index not canceled")
	mustLogIf(t, !errors.Is(m.Delete(ctx, "a"), context.Canceled), "delete not canceled")
	_, err := m.Search(ctx, "x", 1)
	mustLogIf(t, !errors.Is(err, context.Canceled), "search not canceled")
}

func TestQueryClampsK(t *testing.T) {
	idx := openStubIndex(t, 64, Document{ID: "a", Text: "alpha bravo charlie"}, Document{ID: "b", Text: "delta echo foxtrot"})
	for _, k := range []int{1_000_000_000, 1 << 30, 100_000_000} {
		mustIf(t, candidateWidth(k) > maxQueryK*4, "candidateWidth(%d) = %d not clamped", k, candidateWidth(k))
		hits := mustQueryHits(t, idx, Query{Text: "alpha", K: k})
		mustIf(t, len(hits) > 2, "Query k=%d returned %d hits", k, len(hits))
	}
	mustIf(t, len(mustQueryHits(t, idx, Query{Text: "alpha", K: 1})) != 1, "Query k=1 != 1 hit")
}

func TestCandidatesCapBoundedByCorpus(t *testing.T) {
	ctx, s := context.Background(), NewFlatStore(4, "stub")
	mustNoErr(t, s.Add(ctx, []Chunk{{ID: "c1", DocID: "a", Vec: []float32{1, 0, 0, 0}}, {ID: "c2", DocID: "b", Vec: []float32{0, 1, 0, 0}}}))
	hits, err := s.Candidates(ctx, []float32{1, 0, 0, 0}, Filter{}, 1<<30)
	mustNoErr(t, err)
	mustIf(t, len(hits) > 2, "Candidates returned %d hits", len(hits))
}

func minChunkDuration(t *testing.T, ck Chunker, n int) time.Duration {
	t.Helper()
	d, best := Document{ID: "t", Text: strings.Repeat("a", n)}, time.Duration(1<<63-1)
	for range 3 {
		start := time.Now()
		_ = mustChunk(t, ck, d)
		if dur := time.Since(start); dur < best {
			best = dur
		}
	}
	return best
}

func TestChunkLinearTime(t *testing.T) {
	ck := NewFixedWindow(512, 64)
	doc := Document{ID: "off", Text: strings.Repeat("héllo ", 2000)}
	for i, c := range mustChunk(t, ck, doc) {
		mustIf(t, c.Offset[0] < 0 || c.Offset[1] > len(doc.Text) || c.Offset[0] > c.Offset[1] || doc.Text[c.Offset[0]:c.Offset[1]] != c.Text, "chunk %d bad offsets %v", i, c.Offset)
	}
	const base = 200_000
	t1, t2 := minChunkDuration(t, ck, base), minChunkDuration(t, ck, base*4)
	mustIf(t, t2 > t1*8 && t2 > 50*time.Millisecond, "Chunk scaling looks quadratic: %v vs %v", t2, t1)
}

func TestHybridKeywordQueryTermsBounded(t *testing.T) {
	rec := &recordingKeyword{}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Keyword: rec})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "alpha bravo charlie delta"}))
	var b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&b, "tok%d ", i)
	}
	_ = mustQueryHits(t, idx, Query{Text: b.String(), K: 5, Hybrid: true})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	mustIf(t, len(rec.texts) != 1, "keyword backend saw %d queries", len(rec.texts))
	mustLogIf(t, len(strings.Fields(rec.texts[0])) > 64, "hybrid keyword leg received %d tokens (>64)", len(strings.Fields(rec.texts[0])))
}

func TestHybridFilterHoldsOnKeywordLeg(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Keyword: NewMemoryKeyword()})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "in-scope", Source: "public", Text: "garnet syndicate ledger"},
		Document{ID: "out-of-scope", Source: "private", Text: "garnet syndicate ledger"},
	))
	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "garnet", K: 10, Hybrid: true, Filter: Filter{Source: "public"}}))
	mustLogIf(t, !slices.Contains(docs, "in-scope"), "in-scope chunk absent: %v", docs)
	mustLogIf(t, slices.Contains(docs, "out-of-scope"), "out-of-scope chunk surfaced: %v", docs)
}

func TestIndexRouteRefusesUnstorableText(t *testing.T) {
	idx := openStubIndex(t, 4)
	h := Handler(idx, WithInsecureDisabledAuth())
	for name, document := range map[string]string{
		"id": `{"id":"a\u0000b","text":"ok"}`, "text": `{"id":"a","text":"a\u0000b"}`,
		"source": `{"id":"a","text":"ok","source":"a\u0000b"}`, "owner": `{"id":"a","text":"ok","owner":"a\u0000b"}`,
		"metadata": `{"id":"a","text":"ok","metadata":{"tag":"a\u0000b"}}`, "kind": `{"id":"a","text":"ok","metadata":{"kind":"a\u0000b"}}`,
		"nested map": `{"id":"a","text":"ok","metadata":{"nested":{"tag":"a\u0000b"}}}`, "nested slice": `{"id":"a","text":"ok","metadata":{"nested":[{"tag":"a\u0000b"}]}}`,
		"metadata key": `{"id":"a","text":"ok","metadata":{"a\u0000b":"ok"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := serveReq(h, http.MethodPost, "/index", `{"documents":[`+document+`]}`, "application/json", "")
			mustIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"document_invalid_text"`), "status %d body %s", rec.Code, rec.Body)
			mustIf(t, idx.Stats().Chunks != 0, "refused doc stored: %+v", idx.Stats())
		})
	}
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "valid", Text: "café\n東京", Metadata: map[string]any{"tags": []any{"go", 42, nil}}}))
}

func assertInvalidTextRefusal(t *testing.T, err error, wantField string) {
	t.Helper()
	var refusal *InvalidDocumentTextError
	mustIf(t, !errors.As(err, &refusal) || refusal.Field != wantField, "err = %v, want typed %s refusal", err, wantField)
}

func TestAddRefusesUnstorableText(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, bad := range []string{"a\x00b", "a\xffb", "\xed\xa0\x80"} {
		for _, tc := range []struct {
			field    string
			document Document
		}{
			{"id", Document{ID: bad, Text: "ok"}}, {"text", Document{ID: "a", Text: bad}},
			{"source", Document{ID: "a", Text: "ok", Source: bad}}, {"owner", Document{ID: "a", Text: "ok", Owner: bad}},
			{"metadata", Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(`"` + strings.ReplaceAll(bad, "\x00", `\u0000`) + `"`)}}},
		} {
			assertInvalidTextRefusal(t, idx.Add(context.Background(), Document{ID: "valid", Text: "ok"}, tc.document), tc.field)
			mustIf(t, idx.Stats().Chunks != 0, "refused batch partly stored: %+v", idx.Stats())
		}
	}
}

func TestIndexOwnedRefusesUnstorableText(t *testing.T) {
	backend := &ownerRecorder{Backend: search.NewMemory()}
	adapter := WrapSearchBackend(backend).(OwnedKeywordBackend)
	for _, bad := range []string{"a\x00b", "a\xffb", "\xed\xa0\x80"} {
		for _, values := range [][3]string{{bad, "owner", "ok"}, {"a", bad, "ok"}, {"a", "owner", bad}} {
			var refusal *InvalidDocumentTextError
			err := adapter.IndexOwned(context.Background(), values[0], values[1], values[2])
			mustIf(t, !errors.As(err, &refusal) || len(backend.docs) != 0, "IndexOwned(%q): %v, stored %d", values, err, len(backend.docs))
		}
	}
}

func TestAddRefusesMarshaledMetadataNUL(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, raw := range []string{`{"tag":"a\u0000b"}`, `{"a\u0000b":"ok"}`, `["a\u0000b"]`, "\"a\xffb\""} {
		assertInvalidTextRefusal(t, idx.Add(context.Background(), Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(raw)}}), "metadata")
	}
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(`{"tag":"a\\u0000b"}`)}}))
}

func checkMetadataStoredJSONCase(t *testing.T, idx Index, name string, metadata map[string]any, refused, encoding bool) {
	t.Helper()
	err := idx.Add(context.Background(), Document{ID: name, Text: "ok", Metadata: metadata})
	var invalid *InvalidDocumentTextError
	if encoding {
		mustIf(t, err == nil || errors.As(err, &invalid) || !strings.Contains(err.Error(), "metadata cannot be encoded as JSON"), "Add: %v; want JSON encoding refusal", err)
		return
	}
	if refused {
		assertInvalidTextRefusal(t, err, "metadata")
		return
	}
	mustNoErr(t, err)
}

func TestAddMetadataMatchesStoredJSON(t *testing.T) {
	idx := openStubIndex(t, 4)
	raw := func(s string) map[string]any { return map[string]any{"raw": json.RawMessage(s)} }
	for _, tc := range []struct {
		name     string
		metadata map[string]any
		refused  bool
		encoding bool
	}{
		{"huge_number_and_nul", raw(`{"number":1e400,"text":"a\u0000b"}`), true, false},
		{"huge_number", raw(`{"number":1e400}`), false, false},
		{"omitted_field", map[string]any{"value": struct {
			Hidden  string `json:"-"`
			Visible string `json:"visible"`
		}{Hidden: "a\x00b", Visible: "ok"}}, false, false},
		{"encoding_failure", map[string]any{"value": make(chan int)}, true, true},
		{"nan_is_encoding_failure", map[string]any{"value": math.NaN()}, true, true},
		{"lone_high_surrogate", raw(`"\ud800"`), true, false},
		{"lone_low_surrogate", raw(`{"k":"a\udc00b"}`), true, false},
		{"high_then_text", raw(`"\ud800x"`), true, false},
		{"high_then_high", raw(`"\ud800\ud800"`), true, false},
		{"surrogate_key", raw(`{"\udfff":1}`), true, false},
		{"surrogate_pair", raw(`"\ud83d\ude00"`), false, false},
		{"escaped_backslash_u", raw(`"\\ud800"`), false, false},
		{"normalized_utf8", map[string]any{"value": "a\xffb"}, false, false},
		{"raw_kind_utf8", map[string]any{"kind": "a\xffb"}, true, false},
		{"raw_kind_nul", map[string]any{"kind": "a\x00b"}, true, false},
		{"valid_kind", map[string]any{"kind": "guide"}, false, false},
		{"duplicate_key_nul_first", raw(`{"x":"\u0000","x":"clean"}`), true, false},
		{"duplicate_key_nul_last", raw(`{"x":"clean","x":"\u0000"}`), true, false},
		{"nested_duplicate_key_nul", raw(`[{"x":"\u0000","x":"clean"}]`), true, false},
		{"duplicate_key_clean", raw(`{"x":"first","x":"clean"}`), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) { checkMetadataStoredJSONCase(t, idx, tc.name, tc.metadata, tc.refused, tc.encoding) })
	}
}

func TestIndexRouteRefusesOutOfRangeNumber(t *testing.T) {
	idx := openStubIndex(t, 4)
	rec := serveOpen(idx, http.MethodPost, "/index", `{"documents":[{"id":"a","text":"ok","metadata":{"n":1e200000}}]}`)
	mustIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"document_metadata_number_out_of_range"`), "status %d body %s", rec.Code, rec.Body)
	mustIf(t, idx.Stats().Chunks != 0, "refused document reached storage: %+v", idx.Stats())
}

func TestAddRefusesNumbersJSONBCannotHold(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, tc := range []struct {
		number  string
		refused bool
	}{
		{"1e400", false}, {"1e131071", false}, {"9.99e131071", false}, {"-1e131071", false},
		{"1e-16383", false}, {"1.5e-16382", false}, {"0e200000", false}, {"12.5", false},
		{"1e131072", true}, {"1e200000", true}, {"-1e131072", true}, {"0.5e131073", true},
		{"1e-16384", true}, {"1.5e-16383", true}, {"0.0000e-20000", true},
		{"1e99999999999999999999", true}, {"0e-99999999999999999999", true},
		{"0e1073741823", false}, {"0e1073741824", true},
	} {
		err := idx.Add(context.Background(), Document{ID: "n", Text: "ok", Metadata: map[string]any{"raw": json.RawMessage(`{"n":` + tc.number + `}`)}})
		var outOfRange *MetadataNumberRangeError
		mustLogIf(t, errors.As(err, &outOfRange) != tc.refused || (!tc.refused && err != nil), "Add(%s): %v; want refused=%v", tc.number, err, tc.refused)
	}
}

func TestAddValidatesOnlyLastDocumentPerID(t *testing.T) {
	idx := openStubIndex(t, 4)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "same", Text: "superseded\x00"}, Document{ID: "same", Text: "kept"}))
	mustIf(t, idx.Stats().Docs != 1, "docs=%d, want 1", idx.Stats().Docs)
}

func seedLegacyChunks(t *testing.T, mode, dir string, embedder Embedder, chunks []Chunk) {
	t.Helper()
	if mode == "snapshot" {
		store := NewFlatStore(4, embedder.Name())
		mustNoErr(t, store.Add(context.Background(), chunks))
		mustNoErr(t, store.Snapshot(filepath.Join(dir, "store.snap")))
		return
	}
	idx, err := Open(Options{Embedder: embedder, Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.(*index).wal.append(walEntry{Op: walOpAdd, Chunks: chunks, Model: embedder.Name()}))
	crash(idx)
}

func runLegacyKeywordReopenCase(t *testing.T, mode string) {
	t.Helper()
	dir, embedder := t.TempDir(), NewStubEmbedder(4)
	chunks := []Chunk{
		{ID: "bad:0", DocID: "bad", Text: "old\x00text", Vec: []float32{1, 0, 0, 0}},
		{ID: "good:0", DocID: "good", Text: "clean", Vec: []float32{0, 1, 0, 0}},
	}
	seedLegacyChunks(t, mode, dir, embedder, chunks)
	logs := captureSlog(t)
	backend := &ownerRecorder{Backend: search.NewMemory()}
	idx := openTestIndex(t, Options{Embedder: embedder, Path: dir, Keyword: WrapSearchBackend(backend)})
	mustIf(t, idx.Stats().Docs != 2, "docs=%d, want 2", idx.Stats().Docs)
	mustIf(t, len(backend.docs) == 0, "clean persisted chunk never indexed")
	mustIf(t, slices.ContainsFunc(backend.docs, func(d search.Document) bool { return d.ID == "bad:0" }), "invalid legacy chunk reached keyword backend")
	mustIf(t, !strings.Contains(logs.String(), "skipped stored chunk") || !strings.Contains(logs.String(), "document text"), "missing warning: %s", logs.String())
	mustFail(t, idx.Add(context.Background(), Document{ID: "new", Text: "live\x00text"}), "live Add accepted invalid text")
}

func TestOpenKeepsLegacyTextOutOfKeywordIndex(t *testing.T) {
	for _, mode := range []string{"snapshot", "wal"} {
		t.Run(mode, func(t *testing.T) { runLegacyKeywordReopenCase(t, mode) })
	}
}

func TestOpenKeepsLegacyTextInMemoryKeyword(t *testing.T) {
	dir, embedder := t.TempDir(), NewStubEmbedder(4)
	store := NewFlatStore(4, embedder.Name())
	mustNoErr(t, store.Add(context.Background(), []Chunk{{ID: "bad:0", DocID: "bad", Text: "legacy\x00zebra", Vec: []float32{1, 0, 0, 0}}}))
	mustNoErr(t, store.Snapshot(filepath.Join(dir, "store.snap")))
	keyword := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: embedder, Path: dir, Keyword: keyword})
	hits, err := keyword.Search(context.Background(), "zebra", 5)
	mustIf(t, err != nil || len(hits) != 1 || hits[0].ChunkID != "bad:0", "keyword hits=%v, %v", hits, err)
}

func TestAddRefusesNonStringKind(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, kind := range []any{5, true, json.RawMessage(`"go"`), nil} {
		assertInvalidTextRefusal(t, idx.Add(context.Background(), Document{ID: "a", Text: "ok", Metadata: map[string]any{"kind": kind}}), "metadata")
	}
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "ok", Metadata: map[string]any{"kind": "go"}}))
}
