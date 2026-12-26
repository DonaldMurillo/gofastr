package semantic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

var (
	_ snapshotter = (*FlatStore)(nil)
	_ chunkLister = (*FlatStore)(nil)
)

func openPgVector(t *testing.T) *sql.DB { t.Helper(); return pgtest.DB(t) }

func newPgStoreCfg(t *testing.T, db *sql.DB, cfg PgVectorConfig) *PgVectorStore {
	t.Helper()
	s, err := NewPgVector(db, cfg)
	mustNoErrf(t, err, "NewPgVector")
	mustNoErrf(t, s.EnsureSchema(context.Background()), "EnsureSchema")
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
	ids, err := s.ChunkIDsForDoc(docID)
	mustNoErrf(t, err, "list chunks for %s", docID)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		c, ok := s.ChunkByID(id)
		mustIf(t, !ok, "chunk %q listed but not readable", id)
		out = append(out, c.Text)
	}
	slices.Sort(out)
	return out
}

func chunkTexts(t *testing.T, ch Chunker, doc Document) []string {
	t.Helper()
	cs, err := ch.Chunk(doc)
	mustNoErr(t, err)
	out := textsOf(cs)
	slices.Sort(out)
	return out
}

type hostKeyword struct{ *MemoryKeyword }

type bareStore struct{}

func (bareStore) Add(context.Context, []Chunk) error                                { return nil }
func (bareStore) RemoveDoc(context.Context, string) error                           { return nil }
func (bareStore) Candidates(context.Context, []float32, Filter, int) ([]Hit, error) { return nil, nil }
func (bareStore) Stats() Stats                                                      { return Stats{} }

type fakeKeyword struct{}

func (fakeKeyword) Index(context.Context, string, string) error               { return nil }
func (fakeKeyword) Delete(context.Context, string) error                      { return nil }
func (fakeKeyword) Search(context.Context, string, int) ([]KeywordHit, error) { return nil, nil }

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

func (s *atomicListingFailureStore) replaceDocs(ctx context.Context, _ string, ids []string, chunks []Chunk) error {
	for _, id := range ids {
		if err := s.FlatStore.RemoveDoc(ctx, id); err != nil {
			return err
		}
	}
	return s.FlatStore.Add(ctx, chunks)
}

type shiftEmbedder struct{ grow bool }

func (e *shiftEmbedder) Name() string { return "shift" }
func (e *shiftEmbedder) Dim() int     { return 0 }
func (e *shiftEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	if e.grow {
		for i := range out {
			out[i] = []float32{1, 0, 0}
		}
	}
	return out, nil
}

func TestOpen_FailsClosedOnPathWithoutSnapshotter(t *testing.T) {
	_, err := Open(Options{Embedder: NewStubEmbedder(8), Store: bareStore{}, Path: t.TempDir()})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "cannot persist"), "err = %v", err)
}

func TestOpen_FailsClosedOnKeywordWithoutChunkLister(t *testing.T) {
	_, err := Open(Options{Embedder: NewStubEmbedder(8), Store: bareStore{}, Keyword: fakeKeyword{}})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "cannot list chunks"), "err = %v", err)
}

func TestOpen_FlatStoreSatisfiesAll(t *testing.T) {
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Path: t.TempDir(), Keyword: fakeKeyword{}})
}

func TestEmptyVectorIsRefused(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testEmptyVectorIsRefused(t, "") })
	t.Run("persisted", func(t *testing.T) { testEmptyVectorIsRefused(t, t.TempDir()) })
}

func testEmptyVectorIsRefused(t *testing.T, path string) {
	ctx, emb := context.Background(), &shiftEmbedder{}
	idx := openTestIndex(t, Options{Embedder: emb, Path: path})
	mustLogIf(t, idx.Add(ctx, Document{ID: "empty", Text: "first document"}) == nil, "Index.Add stored an empty vector")
	emb.grow = true
	mustNoErr(t, idx.Add(ctx, Document{ID: "full", Text: "second document"}))
	func() {
		defer func() { mustIf(t, recover() != nil, "Query panicked") }()
		_ = mustQueryHits(t, idx, Query{Text: "document"})
	}()
	s := NewFlatStore(0, "m")
	mustLogIf(t, s.Add(ctx, []Chunk{{ID: "a", DocID: "a"}}) == nil, "FlatStore.Add stored an empty vector")
	mustLogIf(t, s.Stats().Chunks != 0, "refused batch left %d chunks", s.Stats().Chunks)
}

func TestSnapshotOfEmptyVectorsIsRefused(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "m", ChunkCount: 1}, Chunk{ID: "a", DocID: "a"})
	s := NewFlatStore(0, "m")
	mustFail(t, s.LoadSnapshot(path), "loaded a snapshot of empty vectors")
}

func runChunkListingFailureCase(t *testing.T, mode string, remove bool) {
	t.Helper()
	store := &listingFailureStore{FlatStore: NewFlatStore(4, "stub-4")}
	kw := NewMemoryKeyword()
	opts := Options{Embedder: NewStubEmbedder(4), Store: store, Keyword: kw}
	if mode == "wal" {
		opts.Path = t.TempDir()
	} else if mode == "atomic" {
		opts.Store = &atomicListingFailureStore{store}
	}
	idx := openTestIndex(t, opts)
	ctx := context.Background()
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "original needle"}))
	var walBefore []byte
	if opts.Path != "" {
		var err error
		walBefore, err = os.ReadFile(filepath.Join(opts.Path, "store.wal"))
		mustNoErr(t, err)
	}
	store.fail = true
	var mutErr error
	if remove {
		mutErr = idx.Remove(ctx, "d")
	} else {
		mutErr = idx.Add(ctx, Document{ID: "d", Text: "replacement"})
	}
	mustIf(t, !errors.Is(mutErr, errChunkListing), "mutation = %v, want listing error", mutErr)
	store.fail = false
	ids, err := store.ChunkIDsForDoc("d")
	mustIf(t, err != nil || len(ids) == 0 || keywordHits(t, kw, "needle") == 0, "failed listing changed document or keyword entries")
	if opts.Path != "" {
		after, err := os.ReadFile(filepath.Join(opts.Path, "store.wal"))
		mustIf(t, err != nil || string(after) != string(walBefore), "refused mutation changed WAL: %v", err)
	}
}

func TestChunkListingFailurePreservesDocument(t *testing.T) {
	for _, mode := range []string{"memory", "wal", "atomic"} {
		for _, remove := range []bool{false, true} {
			name := mode + "/replace"
			if remove {
				name = mode + "/remove"
			}
			t.Run(name, func(t *testing.T) { runChunkListingFailureCase(t, mode, remove) })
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
			s, err := NewPgVector(db, PgVectorConfig{Dim: 3, Model: "test"})
			mustNoErr(t, err)
			mock.ExpectQuery("SELECT id").WithArgs("d").WillReturnRows(tc.rows).RowsWillBeClosed()
			ids, err := s.ChunkIDsForDoc("d")
			mustIf(t, err == nil || ids != nil, "incomplete listing = %v, %v", ids, err)
			mustIf(t, tc.wantCause && !errors.Is(err, rowErr), "listing error lost cause: %v", err)
			mustNoErr(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPgVectorCaseKeptTableRefused(t *testing.T) {
	db := pgtest.DB(t)
	_, err := db.Exec(`CREATE TABLE "Chunks" (id TEXT PRIMARY KEY)`)
	mustNoErr(t, err)
	s, err := NewPgVector(db, PgVectorConfig{Table: "Chunks", Dim: 3})
	mustNoErr(t, err)
	err = s.EnsureSchema(context.Background())
	mustIf(t, err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Chunks" RENAME TO "chunks"`), "err = %v", err)
}

func TestPgVectorAddIsAllOrNothing(t *testing.T) {
	for name, bad := range map[string]Chunk{
		"meta":   {ID: "bad", DocID: "d", Text: "b", Vec: vec3(0, 1, 0), Metadata: map[string]any{"x": math.NaN()}},
		"vector": {ID: "bad", DocID: "d", Text: "b", Vec: vec3(0, 1, float32(math.NaN()))},
	} {
		t.Run(name, func(t *testing.T) {
			store := newPgStore(t, 3)
			mustFail(t, store.Add(context.Background(), []Chunk{{ID: "ok", DocID: "d", Text: "a", Vec: vec3(1, 0, 0)}, bad}), "unstorable chunk accepted")
			_, ok := store.ChunkByID("ok")
			mustIf(t, ok, "rejected batch left its first chunk stored")
		})
	}
}

func TestPgVectorMetaKeepsBigIntegers(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{{ID: "a", DocID: "d1", Text: "alpha", Vec: vec3(1, 0, 0), Metadata: map[string]any{"row_id": int64(9007199254740993), "page": 4}}}))
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{}, 10)
	mustIf(t, err != nil || len(hits) != 1, "Candidates = %v, %v", hits, err)
	c, ok := s.ChunkByID("a")
	mustIf(t, !ok, "ChunkByID missed the chunk")
	for name, meta := range map[string]map[string]any{"Candidates": hits[0].Chunk.Metadata, "ChunkByID": c.Metadata} {
		mustLogIf(t, fmt.Sprint(meta["row_id"]) != "9007199254740993", "%s row_id = %v", name, meta["row_id"])
		mustLogIf(t, meta["page"] != float64(4), "%s page = %T %v", name, meta["page"], meta["page"])
	}
}

func TestPgVectorAddHonorsContext(t *testing.T) {
	store := newPgStore(t, 3)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := store.Add(ctx, []Chunk{{ID: "cancelled-write", DocID: "doc-1", Text: "must not persist", Vec: vec3(1, 0, 0)}})
	mustIf(t, !errors.Is(err, context.Canceled), "Add returned %v, want context.Canceled", err)
	_, ok := store.ChunkByID("cancelled-write")
	mustIf(t, ok, "Add persisted a chunk after context cancellation")
}

func TestPgVectorAddCandidates(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "a", DocID: "d1", Text: "alpha", Vec: vec3(1, 0, 0)},
		{ID: "b", DocID: "d2", Text: "beta", Vec: vec3(0, 1, 0)},
		{ID: "c", DocID: "d3", Text: "gamma", Vec: vec3(0.70710677, 0.70710677, 0)},
	}))
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{}, 10)
	mustNoErr(t, err)
	mustIf(t, !slices.Equal(hitIDs(hits), []string{"a", "c", "b"}), "order = %v, want [a c b]", hitIDs(hits))
	mustLogIf(t, !approxEqual(hits[0].Score, 1.0), "top score = %v, want 1.0", hits[0].Score)
	mustLogIf(t, len(hits[0].Chunk.Vec) != 3, "top hit Vec len = %d, want 3", len(hits[0].Chunk.Vec))
	mustLogIf(t, hits[0].Reason != "vec", "Reason = %q, want vec", hits[0].Reason)
}

func TestPgVectorRankingParity(t *testing.T) {
	ctx, flat, pg := context.Background(), NewFlatStore(3, "test"), newPgStore(t, 3)
	chunks := []Chunk{
		{ID: "k1", DocID: "doc", Text: "one", Vec: vec3(1, 0, 0)},
		{ID: "k2", DocID: "doc", Text: "two", Vec: vec3(0, 1, 0)},
		{ID: "k3", DocID: "doc", Text: "three", Vec: vec3(0.70710677, 0.70710677, 0)},
		{ID: "k4", DocID: "doc", Text: "four", Vec: vec3(0.6, 0.8, 0)},
		{ID: "k5", DocID: "doc", Text: "five", Vec: vec3(0, 0, 1)},
	}
	mustNoErr(t, flat.Add(ctx, cloneChunks(chunks)))
	mustNoErr(t, pg.Add(ctx, cloneChunks(chunks)))
	qv := vec3(0.9, 0.4, 0.05)
	flatHits, err := flat.Candidates(ctx, qv, Filter{}, 10)
	mustNoErr(t, err)
	pgHits, err := pg.Candidates(ctx, qv, Filter{}, 10)
	mustNoErr(t, err)
	mustIf(t, !slices.Equal(hitIDs(flatHits), hitIDs(pgHits)), "flat=%v pg=%v", hitIDs(flatHits), hitIDs(pgHits))
	for i := range flatHits {
		mustIf(t, !approxEqual(flatHits[i].Score, pgHits[i].Score), "rank %d: flat=%v pg=%v", i, flatHits[i].Score, pgHits[i].Score)
	}
}

func TestPgVectorRemoveDoc(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "a1", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0)},
		{ID: "a2", DocID: "d1", Text: "y", Vec: vec3(0, 1, 0)},
		{ID: "b1", DocID: "d2", Text: "z", Vec: vec3(0, 0, 1)},
	}))
	mustIf(t, s.Stats().Chunks != 3, "before remove chunks=%d", s.Stats().Chunks)
	mustNoErr(t, s.RemoveDoc(ctx, "d1"))
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{}, 10)
	mustNoErr(t, err)
	mustIf(t, !slices.Equal(hitIDs(hits), []string{"b1"}), "after remove d1: got %v", hitIDs(hits))
	mustLogIf(t, s.Stats().Docs != 1, "after remove docs=%d", s.Stats().Docs)
}

func assertPgFilterOne(t *testing.T, chunks []Chunk, f Filter, wantID string) {
	t.Helper()
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, chunks))
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), f, 10)
	mustNoErr(t, err)
	mustIf(t, !slices.Equal(hitIDs(hits), []string{wantID}), "filter %+v: got %v, want [%s]", f, hitIDs(hits), wantID)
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
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "a1", DocID: "d1", Source: "s", Text: "alpha", Offset: [2]int{0, 5}, Vec: vec3(1, 0, 0), Metadata: map[string]any{"k": "v"}},
		{ID: "a2", DocID: "d1", Source: "s", Text: "beta", Offset: [2]int{6, 10}, Vec: vec3(0, 1, 0)},
		{ID: "b1", DocID: "d2", Source: "s", Text: "gamma", Offset: [2]int{0, 5}, Vec: vec3(0, 0, 1)},
	}))
	ids, err := s.ChunkIDsForDoc("d1")
	mustNoErr(t, err)
	mustIf(t, !slices.Equal(ids, []string{"a1", "a2"}), "ChunkIDsForDoc(d1)=%v", ids)
	c, ok := s.ChunkByID("a1")
	mustIf(t, !ok, "ChunkByID(a1) not found")
	mustLogIf(t, c.DocID != "d1" || c.Text != "alpha" || c.Source != "s" || c.Offset != [2]int{0, 5}, "fields mismatch: %+v", c)
	mustLogIf(t, c.Metadata["k"] != "v", "Metadata[k] = %v", c.Metadata["k"])
	mustLogIf(t, len(c.Vec) != 3 || !approxEqual(float64(c.Vec[0]), 1), "Vec = %v", c.Vec)
	_, missing := s.ChunkByID("nope")
	mustLogIf(t, missing, "ChunkByID(nope) should be missing")
	mustIf(t, len(s.AllChunks()) != 3, "AllChunks len = %d, want 3", len(s.AllChunks()))
}

func TestPgVectorStats(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.Add(context.Background(), []Chunk{
		{ID: "a1", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0)},
		{ID: "a2", DocID: "d1", Text: "y", Vec: vec3(0, 1, 0)},
		{ID: "b1", DocID: "d2", Text: "z", Vec: vec3(0, 0, 1)},
	}))
	st := s.Stats()
	mustLogIf(t, st.Docs != 2 || st.Chunks != 3 || st.Dim != 3 || st.Model != "test", "stats = %+v", st)
}

func TestPgVectorEnsureSchemaIdempotent(t *testing.T) {
	s := newPgStore(t, 3)
	mustNoErr(t, s.EnsureSchema(context.Background()))
	mustNoErr(t, s.EnsureSchema(context.Background()))
}

func checkLongTableDocIndex(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	table := "v" + strings.Repeat("z", n-1)
	s := newPgStoreCfg(t, db, PgVectorConfig{Dim: 3, Table: table})
	if n < 63 {
		var idx string
		mustNoErr(t, db.QueryRow(`SELECT indexname FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%(doc_id)'`, table).Scan(&idx))
		for _, q := range []string{`DROP INDEX "` + idx + `"`, `CREATE INDEX "` + table + `_doc_id_idx" ON "` + table + `" (doc_id)`} {
			_, err := db.Exec(q)
			mustNoErr(t, err)
		}
		mustNoErr(t, s.EnsureSchema(context.Background()))
	}
	var count int
	mustNoErr(t, db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%(doc_id)'`, table).Scan(&count))
	mustLogIf(t, count != 1, "table name of %d bytes: %d doc_id indexes, want 1", n, count)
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
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "session", Source: "auth.md", Text: "how session middleware validates tokens"},
		Document{ID: "router", Source: "core.md", Text: "the router dispatches http handlers by path"},
		Document{ID: "cache", Source: "cache.md", Text: "in-memory cache eviction policies"},
	))
	hits := mustQueryHits(t, idx, Query{Text: "session token validation", K: 3, Hybrid: true, MMRLambda: 0.3})
	mustIf(t, len(hits) == 0, "hybrid query returned no hits")
	mustLogIf(t, len(hits[0].Chunk.Vec) != 0, "returned hit still carries Vec (len %d)", len(hits[0].Chunk.Vec))
}

func TestPgVectorOpenRejectsPath(t *testing.T) {
	emb := NewStubEmbedder(8)
	store, err := NewPgVector(openPgVector(t), PgVectorConfig{Dim: emb.Dim()})
	mustNoErr(t, err)
	_, err = Open(Options{Embedder: emb, Store: store, Path: "/tmp/embed-nope"})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "persist"), "err = %v", err)
}

func TestPgVectorOpenFailsUnreadableStore(t *testing.T) {
	store := newPgStore(t, 3)
	idx, err := Open(Options{Embedder: NewStubEmbedder(3), Store: store, Keyword: hostKeyword{NewMemoryKeyword()}})
	mustNoErr(t, err)
	_ = idx.Close()
	_, err = store.db.Exec(`ALTER TABLE embed_chunks RENAME COLUMN text TO body`)
	mustNoErr(t, err)
	idx, err = Open(Options{Embedder: NewStubEmbedder(3), Store: store, Keyword: hostKeyword{NewMemoryKeyword()}})
	if err == nil {
		_ = idx.Close()
		t.Fatal("Open over an unreadable store succeeded with an empty keyword index")
	}
}

func TestPgVectorHybridExactMetaFilter(t *testing.T) {
	emb := NewStubEmbedder(16)
	store := newPgStore(t, emb.Dim())
	idx := openTestIndex(t, Options{Embedder: emb, Store: store, Keyword: store.Keyword()})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "mine", Text: "zebra ledger", Metadata: map[string]any{"tenant": int64(1 << 53)}},
		Document{ID: "theirs", Text: "zebra ledger", Metadata: map[string]any{"tenant": int64(1<<53 + 1)}},
	))
	docs := hitDocIDs(mustQueryHits(t, idx, Query{
		Text: "zebra", K: 10, Hybrid: true,
		Filter: Filter{MetaMatch: map[string]any{"tenant": int64(1 << 53)}},
	}))
	mustIf(t, !slices.Equal(docs, []string{"mine"}), "tenant 2^53 hits = %v, want [mine]", docs)
}

func TestPgVectorKeywordSearchUsesGINIndex(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	chunks := make([]Chunk, 64)
	for i := range chunks {
		chunks[i] = Chunk{ID: fmt.Sprintf("k%03d", i), DocID: "d", Text: fmt.Sprintf("uncommon token %d filler words", i), Vec: vec3(1, 0, 0)}
	}
	mustNoErr(t, s.Add(ctx, chunks))
	var count int
	mustNoErr(t, s.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1`, keywordIndexName(s.table)).Scan(&count))
	mustIf(t, count != 1, "keyword GIN index %s not present", keywordIndexName(s.table))

	tx, err := s.db.BeginTx(ctx, nil)
	mustNoErr(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`)
	mustNoErr(t, err)
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`EXPLAIN SELECT id FROM %s WHERE to_tsvector('simple', text) @@ CAST($1 AS tsquery)`, s.quotedTable), "'token'")
	mustNoErr(t, err)
	defer func() { _ = rows.Close() }()
	var planLines []string
	for rows.Next() {
		var line string
		mustNoErr(t, rows.Scan(&line))
		planLines = append(planLines, line)
	}
	mustNoErr(t, rows.Err())
	plan := strings.Join(planLines, "\n")
	mustIf(t, !strings.Contains(plan, "Bitmap Index Scan") && !strings.Contains(plan, "Index Scan"), "plan does not use GIN index:\n%s", plan)
	mustIf(t, !strings.Contains(plan, keywordIndexName(s.table)), "plan scans different index:\n%s", plan)
}

func TestPgVectorChunkIDsForDocReturnsError(t *testing.T) {
	s := newPgStore(t, 3)
	_, err := s.ChunkIDsForDoc("d1")
	mustNoErr(t, err)
	_, err = s.db.Exec(`DROP TABLE ` + s.quotedTable)
	mustNoErr(t, err)
	ids, err := s.ChunkIDsForDoc("d1")
	mustIf(t, err == nil || len(ids) != 0, "ChunkIDsForDoc over dropped table = %v, %v", ids, err)
}

func TestIndexNamesQualifiedTableDistinct(t *testing.T) {
	q := strings.Repeat("s", 60) + ".t"
	mustIf(t, docIndexName(q) != "t_doc_id_idx", "doc index = %q", docIndexName(q))
	mustIf(t, keywordIndexName(q) != "t_kw_fts_idx", "kw index = %q", keywordIndexName(q))
}

func TestIndexNamesLongTableDistinct(t *testing.T) {
	for _, n := range []int{61, 62, 63} {
		table := strings.Repeat("t", n)
		doc, kw := docIndexName(table), keywordIndexName(table)
		mustIf(t, doc == kw || len(doc) > 63 || len(kw) > 63, "len %d: %q / %q", n, doc, kw)
	}
}

func TestPgVectorLongTableHasBothIndexes(t *testing.T) {
	for _, n := range []int{62, 63} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Table: strings.Repeat("t", n), Dim: 3, Model: "test"})
			mustNoErr(t, s.EnsureSchema(context.Background()))
			var count int
			err := s.db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND tablename=$1 AND indexname IN ($2,$3)`,
				s.table, docIndexName(s.table), keywordIndexName(s.table)).Scan(&count)
			mustIf(t, err != nil || count != 2, "table len %d: count=%d err=%v", n, count, err)
		})
	}
}

func TestPgVectorRefusesAnotherModel(t *testing.T) {
	ctx, store := context.Background(), newPgStore(t, 8)
	modelA, modelB := renamedEmbedder{NewStubEmbedder(8), "model-a"}, renamedEmbedder{NewStubEmbedder(8), "model-b"}
	idx := openTestIndex(t, Options{Embedder: modelA, Store: store})
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "alpha"}))
	_ = openTestIndex(t, Options{Embedder: modelA, Store: store})

	_, err := Open(Options{Embedder: modelB, Store: store})
	mm, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok || mm.SnapshotModel != "model-a" || mm.StoreModel != "model-b" || mm.SnapshotDim != 8, "mismatch = %+v (%v)", mm, err)

	mustNoErr(t, idx.Remove(ctx, "d"))
	idxB := openTestIndex(t, Options{Embedder: modelB, Store: store})
	_, ok = errors.AsType[*ModelMismatchError](idx.Add(ctx, Document{ID: "e", Text: "beta"}))
	mustIf(t, !ok, "model-a write into model-b table not refused")
	mustNoErr(t, idxB.Add(ctx, Document{ID: "d", Text: "alpha"}))
	_, ok = errors.AsType[*ModelMismatchError](idx.Add(ctx, Document{ID: "e", Text: "beta"}))
	mustIf(t, !ok, "model-a write beside model-b rows not refused")
	_, err = Open(Options{Embedder: modelA, Store: store})
	mustFail(t, err, "Open with model-a after rebind succeeded")
	mustNoErrf(t, idx.Remove(ctx, "d"), "model-a remove")
}

func TestPgVectorRefusesAnotherDim(t *testing.T) {
	store := newPgStore(t, 8)
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: store})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "d", Text: "alpha"}))
	wide, err := NewPgVector(store.db, PgVectorConfig{Dim: 16})
	mustNoErr(t, err)
	_, err = Open(Options{Embedder: NewStubEmbedder(16), Store: wide})
	mm, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok || mm.SnapshotDim != 8 || mm.StoreDim != 16, "err = %v", err)
}

func TestPgVectorModelPerTable(t *testing.T) {
	store := newPgStore(t, 8)
	other := newPgStoreCfg(t, store.db, PgVectorConfig{Dim: 8, Table: "other_chunks"})
	a := openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-a"}, Store: store})
	mustNoErr(t, a.Add(context.Background(), Document{ID: "d", Text: "alpha"}))
	_ = openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-b"}, Store: other})
}

func TestPgVectorModelFoldsTableName(t *testing.T) {
	store := newPgStore(t, 8)
	upper, err := NewPgVector(store.db, PgVectorConfig{Dim: 8, Table: "Embed_Chunks"})
	mustNoErr(t, err)
	a := openTestIndex(t, Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-a"}, Store: store})
	mustNoErr(t, a.Add(context.Background(), Document{ID: "d", Text: "alpha"}))
	_, err = Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(8), "model-b"}, Store: upper})
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "Open with model-b through Embed_Chunks: err = %v", err)
}

func TestPgVectorOpenNeedsSchema(t *testing.T) {
	store, err := NewPgVector(openPgVector(t), PgVectorConfig{Dim: 8})
	mustNoErr(t, err)
	_, err = Open(Options{Embedder: NewStubEmbedder(8), Store: store})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "EnsureSchema"), "err = %v", err)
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
			ctx := context.Background()
			mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "old zebra body"}))
			mustFail(t, idx.Add(ctx, bad), "replace with unstorable version succeeded")
			mustIf(t, !slices.Equal(docTexts(t, store, "d"), []string{"old zebra body"}), "doc d altered after failed replace")
			hits, err := kw.Search(ctx, "zebra", 5)
			mustNoErr(t, err)
			mustIf(t, len(hits) != 1, "keyword hits = %v, want 1", hits)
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
	dbB := pgtest.Replica(t, dbA)
	tableB := ""
	if qualified {
		var schema string
		mustNoErr(t, dbB.QueryRow(`SELECT current_schema()`).Scan(&schema))
		tableB = schema + ".embed_chunks"
	}
	sa := newPgStoreCfg(t, dbA, PgVectorConfig{Dim: emb.Dim()})
	sb := newPgStoreCfg(t, dbB, PgVectorConfig{Dim: emb.Dim(), Table: tableB})
	ch := NewFixedWindow(8, 0)
	idxA := openTestIndex(t, Options{Embedder: emb, Store: sa, Chunker: ch})
	idxB := openTestIndex(t, Options{Embedder: emb, Store: sb, Chunker: ch})
	ctx := context.Background()
	mustNoErr(t, idxA.Add(ctx, Document{ID: "doc", Text: "seed"}))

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
	vA, vB := Document{ID: "doc", Text: "alpha one alpha two alpha three"}, Document{ID: "doc", Text: "beta"}
	var wg sync.WaitGroup
	var errA, errB error
	wg.Add(2)
	go func() { defer wg.Done(); errA = idxA.Add(ctx, vA) }()
	go func() { defer wg.Done(); <-aPaused; errB = idxB.Add(ctx, vB) }()
	wg.Wait()
	mustIf(t, errA != nil || errB != nil, "replace errors: A=%v B=%v", errA, errB)
	got := docTexts(t, sa, "doc")
	mustIf(t, !slices.Equal(got, chunkTexts(t, ch, vA)) && !slices.Equal(got, chunkTexts(t, ch, vB)), "mixed versions: %q", got)
}

func TestPgVectorHostileTable(t *testing.T) {
	db := openPgVector(t)
	for _, name := range []string{"chunks; DROP TABLE embed_chunks; --", `embed"; --`, "bad name with spaces", "semicolon;table", "weird'name", "select*from"} {
		_, err := NewPgVector(db, PgVectorConfig{Table: name, Dim: 3})
		mustLogIf(t, err == nil, "NewPgVector(%q) unexpectedly succeeded", name)
	}
	_, err := NewPgVector(db, PgVectorConfig{Table: "embed_chunks", Dim: 3})
	mustNoErr(t, err)
}

func TestPgVectorFilterNoInjection(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{{ID: "a", DocID: "d1", Source: "real", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"kind": "real"}}}))
	for _, val := range []string{"' OR '1'='1", "'; DROP TABLE embed_chunks; --", "%", "_", "x' UNION SELECT 1--"} {
		for field, f := range map[string]Filter{"Source": {Source: val}, "Kind": {Kind: val}} {
			hits, err := s.Candidates(ctx, vec3(1, 0, 0), f, 10)
			mustLogIf(t, err != nil || len(hits) != 0, "hostile %s=%q -> hits=%d err=%v", field, val, len(hits), err)
		}
	}
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{Source: "real"}, 10)
	mustNoErr(t, err)
	mustLogIf(t, len(hits) != 1, "Source=real returned %d hits", len(hits))
}

func TestPgVectorMetaMatchNoInjection(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"tenant": "acme"}}}))
	for _, m := range []map[string]any{
		{"tenant": "' OR '1'='1"}, {"tenant": "acme\" OR true"}, {"tenant OR true": "x"},
		{"tenant' IS NOT NULL OR meta -> 'tenant": "x"}, {"x'; DROP TABLE embed_chunks; --": "x"}, {"tenant": "acme'; --"},
	} {
		hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{MetaMatch: m}, 10)
		mustLogIf(t, err != nil || len(hits) != 0, "hostile MetaMatch=%v -> hits=%d err=%v", m, len(hits), err)
	}
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{MetaMatch: map[string]any{"tenant": "acme"}}, 10)
	mustNoErr(t, err)
	mustLogIf(t, len(hits) != 1, "MetaMatch tenant=acme returned %d hits", len(hits))
}

func TestPgVectorDimMismatch(t *testing.T) {
	s := newPgStore(t, 3)
	err := s.Add(context.Background(), []Chunk{{ID: "a", DocID: "d1", Text: "x", Vec: []float32{1, 0}}})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "dimension"), "expected dimension error, got %v", err)
}

func TestPgVectorConfiguredTableNames(t *testing.T) {
	for _, table := range []string{"Chunks", "excluded"} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			s := newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: 3, Model: "test", Table: table})
			c := Chunk{ID: "c1", DocID: "d1", Text: "first", Vec: vec3(1, 0, 0)}
			mustNoErr(t, s.Add(ctx, []Chunk{c}))
			c.Text = "second"
			mustNoErr(t, s.Add(ctx, []Chunk{c}))
			got, ok := s.ChunkByID("c1")
			mustLogIf(t, !ok || got.Text != "second", "chunk after upsert = %+v (%v)", got, ok)
			ids, err := s.ChunkIDsForDoc("d1")
			mustLogIf(t, err != nil || len(ids) != 1, "chunks for d1 = %v (%v)", ids, err)
		})
	}
}

func TestPgVectorZeroVectorRanksAtScoreZero(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "neg", DocID: "d1", Text: "opposite", Vec: vec3(-1, 0, 0)},
		{ID: "zero", DocID: "d2", Text: "empty", Vec: vec3(0, 0, 0)},
	}))
	hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{}, 1)
	mustNoErr(t, err)
	mustIf(t, len(hits) != 1 || hits[0].Chunk.ID != "zero", "top hit = %+v, want zero", hits)
}

func TestPgReplicasShareKeywordLeg(t *testing.T) {
	emb, dbA := NewStubEmbedder(8), openPgVector(t)
	sa := newPgStoreCfg(t, dbA, PgVectorConfig{Dim: emb.Dim()})
	sb := newPgStoreCfg(t, pgtest.Replica(t, dbA), PgVectorConfig{Dim: emb.Dim()})
	idxA := openTestIndex(t, Options{Embedder: emb, Store: sa, Keyword: sa.Keyword()})
	idxB := openTestIndex(t, Options{Embedder: emb, Store: sb, Keyword: sb.Keyword()})
	ctx := context.Background()
	mustNoErr(t, idxA.Add(ctx, Document{ID: "a", Text: "quokka husbandry guidelines"}))
	hits, err := sb.Keyword().Search(ctx, "Quokka", 5)
	mustNoErr(t, err)
	mustIf(t, len(hits) != 1, "replica B keyword hits = %v", hits)
	c, ok := sb.ChunkByID(hits[0].ChunkID)
	mustIf(t, !ok || c.DocID != "a", "replica B chunk %q != doc a", hits[0].ChunkID)
	got := mustQueryHits(t, idxB, Query{Text: "quokka", K: 5, Hybrid: true})
	mustIf(t, len(got) != 1 || got[0].Chunk.DocID != "a", "replica B hybrid hits = %v", hitIDs(got))

	mustNoErr(t, idxA.Remove(ctx, "a"))
	hits, err = sb.Keyword().Search(ctx, "quokka", 5)
	mustIf(t, err != nil || len(hits) != 0, "after remove replica B hits = %v (%v)", hits, err)
}

func TestPgKeywordSearchRanks(t *testing.T) {
	s, ctx := newPgStore(t, 3), context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "alpha", DocID: "d1", Text: "zebra grazing", Vec: vec3(1, 0, 0)},
		{ID: "both", DocID: "d2", Text: "zebra ledger, zebra crossing", Vec: vec3(0, 1, 0)},
		{ID: "none", DocID: "d3", Text: "giraffe", Vec: vec3(0, 0, 1)},
	}))
	kw := s.Keyword()
	hits, err := kw.Search(ctx, "ledger zebra zebra", 10)
	mustNoErr(t, err)
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	mustIf(t, !slices.Equal(ids, []string{"both", "alpha"}), "hits = %v, want [both alpha]", ids)
	h1, err := kw.Search(ctx, "ledger zebra", 1)
	mustIf(t, err != nil || len(h1) != 1, "top 1 = %v (%v)", h1, err)
	h0, err := kw.Search(ctx, "zebra", 0)
	mustIf(t, err != nil || len(h0) != 2, "top 0 = %v (%v)", h0, err)
	for _, q := range []string{"", "!!! ' | & :* <->", "o'"} {
		empty, err := kw.Search(ctx, q, 10)
		mustIf(t, err != nil || len(empty) != 0, "Search(%q) = %v (%v)", q, empty, err)
	}
}

func TestOpenRefusesLocalKeywordOnSharedStore(t *testing.T) {
	emb, s := NewStubEmbedder(3), newPgStore(t, 3)
	_, err := Open(Options{Embedder: emb, Store: s, Keyword: NewMemoryKeyword()})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "Keyword()"), "err = %v", err)
	other, err := NewPgVector(s.db, PgVectorConfig{Dim: 3, Table: "other_chunks"})
	mustNoErr(t, err)
	_, err = Open(Options{Embedder: emb, Store: s, Keyword: other.Keyword()})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "another store"), "err = %v", err)
	_ = openTestIndex(t, Options{Embedder: emb, Store: s, Keyword: s.Keyword()})
	_ = openTestIndex(t, Options{Embedder: emb, Keyword: NewMemoryKeyword()})
}

func TestPgKeywordOpenReadsNoRows(t *testing.T) {
	s := newPgStore(t, 3)
	_, err := s.db.Exec(`ALTER TABLE embed_chunks RENAME COLUMN text TO body`)
	mustNoErr(t, err)
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(3), Store: s, Keyword: s.Keyword()})
}
