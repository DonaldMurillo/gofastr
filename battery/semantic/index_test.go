package semantic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func crash(idx Index) {
	in := idx.(*index)
	if in.wal != nil {
		_ = in.wal.close()
		in.wal = nil
	}
	if in.lock != nil {
		_ = in.lock.Close()
		in.lock = nil
	}
}

func openAt(t *testing.T, dir string, readOnly bool) (Index, error) {
	t.Helper()
	return Open(Options{Embedder: NewStubEmbedder(16), Path: dir, ReadOnly: readOnly})
}

func keywordHits(t *testing.T, kw *MemoryKeyword, term string) int {
	t.Helper()
	hits, err := kw.Search(context.Background(), term, 10)
	mustNoErr(t, err)
	return len(hits)
}

func newReplaceIndex(t *testing.T, store Store) (Index, *MemoryKeyword) {
	t.Helper()
	kw := NewMemoryKeyword()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: store, Keyword: kw})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "d", Text: "original needle"}))
	return idx, kw
}

type statsCountingStore struct {
	*FlatStore
	stats atomic.Int64
}

func (s *statsCountingStore) Stats() Stats { s.stats.Add(1); return s.FlatStore.Stats() }

type cancelOnRemoveStore struct {
	*FlatStore
	cancel context.CancelFunc
}

func (s *cancelOnRemoveStore) RemoveDoc(ctx context.Context, id string) error {
	s.cancel()
	return s.FlatStore.RemoveDoc(ctx, id)
}

type metaKind string

type failingRemove struct {
	Index
	fails, calls int
}

func (f *failingRemove) Remove(ctx context.Context, ids ...string) error {
	f.calls++
	if f.fails > 0 {
		f.fails--
		return errors.New("remove refused")
	}
	return f.Index.Remove(ctx, ids...)
}

type flakyKeyword struct {
	*MemoryKeyword
	fails int
}

func (k *flakyKeyword) Delete(ctx context.Context, id string) error {
	if k.fails > 0 {
		k.fails--
		return errors.New("keyword delete refused")
	}
	return k.MemoryKeyword.Delete(ctx, id)
}

func (k *flakyKeyword) Index(ctx context.Context, id, text string) error {
	if k.fails > 0 {
		k.fails--
		return errors.New("keyword index refused")
	}
	return k.MemoryKeyword.Index(ctx, id, text)
}

type blockingReplacer struct {
	*FlatStore
	entered chan struct{}
}

func (b *blockingReplacer) replaceDocs(ctx context.Context, _ string, _ []string, _ []Chunk) error {
	close(b.entered)
	<-ctx.Done()
	return ctx.Err()
}

type committingReplacer struct {
	*FlatStore
	cancel context.CancelFunc
}

func (c *committingReplacer) replaceDocs(ctx context.Context, _ string, docIDs []string, chunks []Chunk) error {
	for _, id := range docIDs {
		if err := c.RemoveDoc(ctx, id); err != nil {
			return err
		}
	}
	if err := c.FlatStore.Add(ctx, chunks); err != nil {
		return err
	}
	c.cancel()
	return nil
}

type countingKeyword struct {
	*MemoryKeyword
	indexed int
}

func (k *countingKeyword) Index(ctx context.Context, id, text string) error {
	k.indexed++
	return k.MemoryKeyword.Index(ctx, id, text)
}

func TestRoundTrip(t *testing.T) {
	idx := openStubIndex(t, 128,
		Document{ID: "go-routing", Source: "router.go", Text: "GoFastr routes HTTP requests through a tree-based router with middleware."},
		Document{ID: "py-pandas", Source: "data.py", Text: "Pandas DataFrames provide tabular data manipulation in Python."},
		Document{ID: "go-cache", Source: "cache.go", Text: "The cache battery offers memory and Redis backends for GoFastr apps."},
	)
	st := idx.Stats()
	mustIf(t, st.Docs != 3 || st.Chunks < 3, "Stats = %+v, want Docs=3 Chunks>=3", st)
	hits := mustQueryHits(t, idx, Query{Text: "gofastr router middleware", K: 3})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "go-routing" || hits[0].Reason != "vec" || hits[0].Chunk.Vec != nil, "top hit = %+v", hits)
}

func TestReindexIsIdempotent(t *testing.T) {
	idx := openStubIndex(t, 64)
	doc := Document{ID: "doc1", Text: "hello world from gofastr"}
	for i := range 3 {
		mustNoErrf(t, idx.Add(context.Background(), doc), "Add iter %d", i)
	}
	mustIf(t, idx.Stats().Chunks != 1, "reindexed doc produced %d chunks, want 1", idx.Stats().Chunks)
}

func TestRemove(t *testing.T) {
	idx := openStubIndex(t, 64,
		Document{ID: "a", Text: "alpha bravo charlie"},
		Document{ID: "b", Text: "delta echo foxtrot"},
	)
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d, want 2", idx.Stats().Docs)
	mustNoErr(t, idx.Remove(context.Background(), "a"))
	mustIf(t, idx.Stats().Docs != 1 || idx.Stats().Chunks != 1, "after remove Stats = %+v", idx.Stats())
	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "alpha", K: 5}))
	mustIf(t, slices.Contains(docs, "a"), "removed doc still appears: %v", docs)
}

func TestFilterBySource(t *testing.T) {
	idx := openStubIndex(t, 64,
		Document{ID: "a", Source: "a.go", Text: "shared keyword needle one"},
		Document{ID: "b", Source: "b.go", Text: "shared keyword needle two"},
	)
	hits := mustQueryHits(t, idx, Query{Text: "shared keyword", K: 10, Filter: Filter{Source: "b.go"}})
	mustIf(t, len(hits) == 0, "no hits with source filter")
	for _, h := range hits {
		mustIf(t, h.Chunk.Source != "b.go", "filter leaked source=%q", h.Chunk.Source)
	}
}

func TestFilterByMetadata(t *testing.T) {
	idx := openStubIndex(t, 64,
		Document{ID: "code1", Text: "fn add a b", Metadata: map[string]any{"kind": "code", "lang": "go"}},
		Document{ID: "doc1", Text: "user-facing fn description", Metadata: map[string]any{"kind": "doc"}},
	)
	for _, h := range mustQueryHits(t, idx, Query{Text: "fn", K: 10, Filter: Filter{Kind: "code"}}) {
		mustIf(t, h.Chunk.Metadata["kind"] != "code", "kind filter leaked: %+v", h.Chunk.Metadata)
	}
	for _, h := range mustQueryHits(t, idx, Query{Text: "fn", K: 10, Filter: Filter{MetaMatch: map[string]any{"lang": "go"}}}) {
		mustIf(t, h.Chunk.Metadata["lang"] != "go", "meta filter leaked: %+v", h.Chunk.Metadata)
	}
}

func TestChunkerSplitsLongDocs(t *testing.T) {
	ck := NewFixedWindow(50, 10)
	doc := Document{ID: "long", Text: strings.Repeat("abcdefghij", 30)}
	chunks := mustChunk(t, ck, doc)
	mustIf(t, len(chunks) < 5, "expected >=5 chunks, got %d", len(chunks))
	assertMaxChunkRunes(t, "long", chunks, 50)
	again := mustChunk(t, ck, doc)
	for i, c := range chunks {
		mustIf(t, c.DocID != "long" || c.ID != again[i].ID, "chunk %d unstable or wrong doc: %+v", i, c)
	}
}

func TestOpenRequiresEmbedder(t *testing.T) {
	_, err := Open(Options{})
	mustFail(t, err, "Open with no Embedder should error")
}

func TestEmptyQueryReturnsNoHits(t *testing.T) {
	idx := openStubIndex(t, 64, Document{ID: "a", Text: "anything"})
	hits := mustQueryHits(t, idx, Query{Text: ""})
	mustIf(t, len(hits) != 0, "empty query returned %d hits, want 0", len(hits))
}

func TestStubEmbedderRejectsCanceledBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := NewStubEmbedder(16).Embed(ctx, []string{"hello"})
	mustIf(t, err != context.Canceled, "Embed error = %v, want context.Canceled", err)
}

func TestCandidatesCopiesOnlyReturnedHits(t *testing.T) {
	const n = 500
	s := NewFlatStore(4, "m")
	chunks := make([]Chunk, n)
	for i := range chunks {
		chunks[i] = Chunk{ID: fmt.Sprintf("c%d", i), DocID: fmt.Sprintf("d%d", i), Metadata: map[string]any{"k": i}, Vec: []float32{1, float32(i), 0, 0}}
	}
	mustNoErr(t, s.Add(context.Background(), chunks))
	q := []float32{1, 0, 0, 0}
	allocs := testing.AllocsPerRun(5, func() {
		_, err := s.Candidates(context.Background(), q, Filter{}, 1)
		mustNoErr(t, err)
	})
	mustIf(t, allocs > n/10, "Candidates(top=1) over %d chunks made %.0f allocs", n, allocs)
}

func TestAddDoesNotCallStatsPerWrite(t *testing.T) {
	store := &statsCountingStore{FlatStore: NewFlatStore(4, "stub-4")}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: store})
	before := store.stats.Load()
	for i := range 5 {
		mustNoErr(t, idx.Add(context.Background(), Document{ID: fmt.Sprintf("d%d", i), Text: "content"}))
	}
	mustIf(t, store.stats.Load()-before != 0, "5 Adds made %d Stats calls", store.stats.Load()-before)
}

func TestCanceledReplaceLeavesOriginal(t *testing.T) {
	store := NewFlatStore(4, "stub-4")
	idx, kw := newReplaceIndex(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mustFail(t, idx.Add(ctx, Document{ID: "d", Text: "replacement"}), "replacement under canceled context succeeded")
	ids, _ := store.ChunkIDsForDoc("d")
	mustIf(t, len(ids) == 0, "canceled replacement deleted original document")
	mustIf(t, keywordHits(t, kw, "needle") == 0, "canceled replacement dropped original keyword entries")
}

func TestCancelMidReplaceStaysConsistent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &cancelOnRemoveStore{FlatStore: NewFlatStore(4, "stub-4"), cancel: func() {}}
	idx, kw := newReplaceIndex(t, store)
	store.cancel = cancel
	_ = idx.Add(ctx, Document{ID: "d", Text: "replacement"})
	ids, _ := store.ChunkIDsForDoc("d")
	vectors, oldKW, newKW := len(ids) > 0, keywordHits(t, kw, "needle") > 0, keywordHits(t, kw, "replacement") > 0
	mustIf(t, oldKW, "keyword index kept replaced text (vectors: %v)", vectors)
	mustIf(t, vectors != newKW, "vectors %v != replacement keyword entries %v", vectors, newKW)
}

func TestClosedIndexRefusesWrites(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Close())
	mustLogIf(t, !errors.Is(idx.Add(ctx, Document{ID: "late", Text: "after close"}), ErrClosed), "Add after Close != ErrClosed")
	mustLogIf(t, !errors.Is(idx.Remove(ctx, "late"), ErrClosed), "Remove after Close != ErrClosed")
	mustLogIf(t, !errors.Is(idx.Snapshot(), ErrClosed), "Snapshot after Close != ErrClosed")

	next, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, next.Add(ctx, Document{ID: "kept", Text: "the next writer"}))
	mustNoErr(t, next.Close())
	mustLogIf(t, idx.Close() != nil, "second Close != nil")

	reopened := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustIf(t, reopened.Stats().Docs != 1, "reopened Docs = %d, want 1", reopened.Stats().Docs)
}

func TestIndexDeployShapeWarnings(t *testing.T) {
	inMemory := openStubIndex(t, 16)
	onDisk := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: filepath.Join(t.TempDir(), "idx")})
	shared := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: sharedFlat{NewFlatStore(16, "stub")}})
	for _, tc := range []struct {
		name  string
		ix    Index
		shape deploy.Shape
		want  int
	}{
		{"memory, one persistent replica", inMemory, deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, 0},
		{"memory, replicas", inMemory, deploy.Shape{Replicas: 2}, 1},
		{"memory, scale to zero", inMemory, deploy.Shape{ScaleToZero: true}, 1},
		{"path, ephemeral", onDisk, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 1},
		{"path, scale to zero on a persistent disk", onDisk, deploy.Shape{ScaleToZero: true, Disk: deploy.Persistent}, 0},
		{"memory, replicas scaled to zero", inMemory, deploy.Shape{Replicas: 2, ScaleToZero: true}, 2},
		{"memory, ephemeral", inMemory, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 0},
		{"path, replicas on a shared disk", onDisk, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 2},
		{"memory, replicas on a shared disk", inMemory, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 1},
		{"path, replicas on a persistent disk", onDisk, deploy.Shape{Replicas: 2, Disk: deploy.Persistent}, 1},
		{"shared store", shared, deploy.Shape{Replicas: 2, ScaleToZero: true, Disk: deploy.Ephemeral}, 0},
	} {
		got := NewPlugin(tc.ix).CheckDeployShape(tc.shape)
		mustLogIf(t, len(got) != tc.want, "%s: %+v, want %d warnings", tc.name, got, tc.want)
		for _, f := range got {
			mustLogIf(t, f.Refuse, "%s: semantic findings only warn: %+v", tc.name, f)
		}
	}
}

func TestTokenLockoutNumbers(t *testing.T) {
	start := time.Now()
	fail := func(n int, apart time.Duration) (*authFailLimiter, time.Time) {
		l, now := newAuthFailLimiter(), start
		for i := range n {
			if i > 0 {
				now = now.Add(apart)
			}
			l.recordFailure("ip", now)
		}
		return l, now
	}
	blocked := func(l *authFailLimiter, at time.Time) bool { b, _ := l.checkBlocked("ip", at); return b }
	l9, now9 := fail(9, time.Second)
	mustLogIf(t, blocked(l9, now9), "9 failures locked caller out")
	l, now := fail(10, 99*time.Second)
	mustLogIf(t, !blocked(l, now) || !blocked(l, now.Add(30*time.Minute-time.Second)), "10 failures in 15m did not lock out 30m")
	mustLogIf(t, blocked(l, now.Add(30*time.Minute+time.Second)), "lockout outlived 30m")
	lSlow, nowSlow := fail(10, 101*time.Second)
	mustLogIf(t, blocked(lSlow, nowSlow), "10 failures over >15m locked caller out")
}

func assertLastDuplicateWins(t *testing.T, store Store) {
	t.Helper()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: store})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "a", Text: "stale words"},
		Document{ID: "a", Text: "stale words"},
		Document{ID: "a", Text: "fresh words"},
	))
	mustIf(t, idx.Stats().Chunks != 1, "Stats().Chunks = %d, want 1", idx.Stats().Chunks)
	hits := mustQueryHits(t, idx, Query{Text: "words", K: 5})
	mustIf(t, len(hits) != 1 || hits[0].Chunk.Text != "fresh words", "hits = %+v, want only last write", hits)
}

func TestLastDuplicateWinsFlat(t *testing.T) {
	assertLastDuplicateWins(t, NewFlatStore(8, "stub-fnv-bow"))
}
func TestLastDuplicateWinsPgVector(t *testing.T) { assertLastDuplicateWins(t, newPgStore(t, 8)) }

func TestFlatAddFailureLeavesStoreUnchanged(t *testing.T) {
	s := NewFlatStore(0, "model")
	mustFail(t, s.Add(context.Background(), []Chunk{{ID: "a", DocID: "doc", Vec: []float32{1, 0}}, {ID: "b", DocID: "doc", Vec: []float32{1}}}), "dimension mismatch accepted")
	mustIf(t, s.Stats().Chunks != 0 || s.Stats().Dim != 0, "failed batch changed store: %+v", s.Stats())
}

func TestFlatStoreOwnsVectorsAndMetadata(t *testing.T) {
	s := NewFlatStore(2, "model")
	c := Chunk{ID: "a", DocID: "doc", Vec: []float32{1, 0}, Metadata: map[string]any{"kind": "code"}}
	mustNoErr(t, s.Add(context.Background(), []Chunk{c}))
	c.Vec[0], c.Metadata["kind"] = 0, "changed"
	got, _ := s.ChunkByID("a")
	mustLogIf(t, got.Vec[0] != 1 || got.Metadata["kind"] != "code", "caller altered stored chunk: %+v", got)
	got.Vec[1], got.Metadata["kind"] = 1, "changed again"
	again, _ := s.ChunkByID("a")
	mustLogIf(t, again.Vec[1] != 0 || again.Metadata["kind"] != "code", "reader altered stored chunk: %+v", again)
}

func TestFlatStoreRejectsNonFiniteVectors(t *testing.T) {
	for _, v := range []float32{float32(math.NaN()), float32(math.Inf(1))} {
		err := NewFlatStore(2, "model").Add(context.Background(), []Chunk{{ID: "a", Vec: []float32{v, 1}}})
		mustLogIf(t, err == nil, "accepted vector %v", v)
	}
}

func TestNormalizeTinyVectorStaysFinite(t *testing.T) {
	v := []float32{math.SmallestNonzeroFloat32, 0}
	normalize(v)
	mustIf(t, v[0] != 1 || v[1] != 0, "tiny normalized vector corrupted: %v", v)
}

func TestMetadataFilterSupportsStructuredValues(t *testing.T) {
	defer func() { mustLogIf(t, recover() != nil, "structured metadata comparison panicked") }()
	c := Chunk{Metadata: map[string]any{"tags": []any{"go", "test"}}}
	mustIf(t, !chunkMatches(&c, Filter{MetaMatch: map[string]any{"tags": []any{"go", "test"}}}), "equal structured metadata did not match")
}

func TestFixedWindowInvalidConfigReturnsError(t *testing.T) {
	for _, size := range []int{0, -1} {
		func() {
			defer func() { mustLogIf(t, recover() != nil, "size %d panicked", size) }()
			_, err := (&FixedWindow{Size: size}).Chunk(Document{ID: "doc", Text: "text"})
			mustLogIf(t, err == nil, "invalid window size %d accepted", size)
		}()
	}
}

func TestSecondWriterRefused(t *testing.T) {
	dir := t.TempDir()
	a, err := openAt(t, dir, false)
	mustNoErr(t, err)
	_, err = openAt(t, dir, false)
	mustIf(t, !errors.Is(err, ErrIndexLocked), "second writer Open = %v, want ErrIndexLocked", err)
	mustNoErr(t, a.Close())
	b, err := openAt(t, dir, false)
	mustNoErr(t, err)
	_ = b.Close()
}

func TestFailedOpenReleasesLock(t *testing.T) {
	dir := t.TempDir()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "store.snap"), []byte("not a snapshot"), 0o600))
	_, err := openAt(t, dir, false)
	mustFail(t, err, "Open of corrupt snapshot succeeded")
	mustNoErr(t, os.Remove(filepath.Join(dir, "store.snap")))
	idx, err := openAt(t, dir, false)
	mustNoErr(t, err)
	_ = idx.Close()
}

func assertReadOnlyMutationsRefused(t *testing.T, r Index) {
	t.Helper()
	ctx := context.Background()
	mustLogIf(t, !errors.Is(r.Add(ctx, Document{ID: "x", Text: "x"}), ErrReadOnly), "read-only Add != ErrReadOnly")
	mustLogIf(t, !errors.Is(r.Remove(ctx, "a"), ErrReadOnly), "read-only Remove != ErrReadOnly")
	mustLogIf(t, !errors.Is(r.Snapshot(), ErrReadOnly), "read-only Snapshot != ErrReadOnly")
}

func TestReadOnlyBesideWriter(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	w, err := openAt(t, dir, false)
	mustNoErr(t, err)
	mustNoErr(t, w.Add(ctx, Document{ID: "a", Text: "alpha"}))
	walPath := filepath.Join(dir, "store.wal")
	before, err := os.ReadFile(walPath)
	mustNoErr(t, err)

	r, err := openAt(t, dir, true)
	mustNoErrf(t, err, "read-only Open beside writer")
	mustLogIf(t, r.Stats().Docs != 1, "read-only Docs = %d, want 1", r.Stats().Docs)
	assertReadOnlyMutationsRefused(t, r)
	mustNoErr(t, r.Close())

	after, err := os.ReadFile(walPath)
	mustNoErr(t, err)
	mustIf(t, string(after) != string(before), "read-only open changed WAL: %d -> %d", len(before), len(after))
	_, err = os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "read-only Close wrote snapshot: %v", err)

	mustNoErr(t, w.Add(ctx, Document{ID: "b", Text: "beta"}))
	mustNoErr(t, w.Close())
	re, err := openAt(t, dir, false)
	mustNoErr(t, err)
	defer func() { _ = re.Close() }()
	mustIf(t, re.Stats().Docs != 2, "Docs after reopen = %d, want 2", re.Stats().Docs)
}

func TestReadOnlyLeavesTornTail(t *testing.T) {
	ctx, src := context.Background(), t.TempDir()
	w, err := openAt(t, src, false)
	mustNoErr(t, err)
	defer func() { _ = w.Close() }()
	mustNoErr(t, w.Add(ctx, Document{ID: "a", Text: "alpha"}))
	one, err := os.ReadFile(filepath.Join(src, "store.wal"))
	mustNoErr(t, err)
	mustNoErr(t, w.Add(ctx, Document{ID: "b", Text: "beta"}))
	two, err := os.ReadFile(filepath.Join(src, "store.wal"))
	mustNoErr(t, err)
	torn := two[:len(one)+(len(two)-len(one))/2]

	dir := t.TempDir()
	walPath := filepath.Join(dir, "store.wal")
	mustNoErr(t, os.WriteFile(walPath, torn, 0o600))
	r, err := openAt(t, dir, true)
	mustNoErr(t, err)
	mustLogIf(t, r.Stats().Docs != 1, "Docs = %d, want 1", r.Stats().Docs)
	_ = r.Close()
	after, _ := os.ReadFile(walPath)
	mustIf(t, len(after) != len(torn), "read-only open cut WAL: %d -> %d", len(torn), len(after))
}

func TestReadOnlyEmptyDirCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	r, err := openAt(t, dir, true)
	mustNoErr(t, err)
	mustLogIf(t, r.Stats().Docs != 0, "Docs = %d, want 0", r.Stats().Docs)
	_ = r.Close()
	_, err = os.Stat(dir)
	mustIf(t, !errors.Is(err, os.ErrNotExist), "read-only open created %s: %v", dir, err)
}

func TestReadOnlyNeedsPath(t *testing.T) {
	_, err := Open(Options{Embedder: NewStubEmbedder(16), ReadOnly: true})
	mustFail(t, err, "ReadOnly without Path was accepted")
}

func assertMetaMatchIsEquality(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	mustNoErr(t, s.Add(ctx, []Chunk{
		{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"tenants": []any{"acme"}, "n": 5, "kind": "doc", "cfg": map[string]any{"n": 5}}},
		{ID: "b", DocID: "d2", Text: "y", Vec: vec3(0, 1, 0), Metadata: map[string]any{"tenants": []any{}, "n": 7}},
	}))
	for _, tc := range []struct {
		name  string
		match map[string]any
		want  []string
	}{
		{"empty array is not a wildcard", map[string]any{"tenants": []any{}}, []string{"b"}},
		{"array equality", map[string]any{"tenants": []any{"acme"}}, []string{"a"}},
		{"json float equals go int", map[string]any{"n": 5.0}, []string{"a"}},
		{"go int equals go int", map[string]any{"n": 7}, []string{"b"}},
		{"null needs the key", map[string]any{"missing": nil}, nil},
		{"number spelling is not value", map[string]any{"n": json.Number("5.0")}, []string{"a"}},
		{"nested number spelling", map[string]any{"cfg": map[string]any{"n": json.Number("5.0")}}, []string{"a"}},
		{"named string type", map[string]any{"kind": metaKind("doc")}, []string{"a"}},
	} {
		hits, err := s.Candidates(ctx, vec3(1, 0, 0), Filter{MetaMatch: tc.match}, 10)
		mustNoErrf(t, err, "%s", tc.name)
		got := hitIDs(hits)
		slices.Sort(got)
		mustLogIf(t, !slices.Equal(got, tc.want), "%s: MetaMatch=%v matched %v, want %v", tc.name, tc.match, got, tc.want)
	}
}

func TestMetaMatchIsEqualityFlat(t *testing.T)     { assertMetaMatchIsEquality(t, NewFlatStore(3, "test")) }
func TestMetaMatchIsEqualityPgVector(t *testing.T) { assertMetaMatchIsEquality(t, newPgStore(t, 3)) }

func TestWatcherRetriesFailedRemove(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	p := filepath.Join(dir, "a.md")
	mustWrite(t, p, "needle")
	idx := openStubIndex(t, 16)
	fr := &failingRemove{Index: idx}
	w := NewWatcher(fr, WatchOptions{IncludeExts: []string{".md"}, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(ctx, dir))
	mustNoErr(t, os.Remove(p))
	fr.fails = 1
	mustFail(t, w.ScanOnce(ctx, dir), "failing Remove not reported")
	mustNoErr(t, w.ScanOnce(ctx, dir))
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d after retry, want 0", idx.Stats().Docs)
	fr.calls = 0
	mustNoErr(t, w.ScanOnce(ctx, dir))
	mustIf(t, fr.calls != 0, "scan after removal called Remove %d times", fr.calls)
}

func TestFlatStoreDeepCopiesMetadata(t *testing.T) {
	ctx, s := context.Background(), NewFlatStore(4, "m")
	tags, nested := []any{"a"}, map[string]any{"k": "v"}
	mustNoErr(t, s.Add(ctx, []Chunk{{ID: "c1", DocID: "d1", Vec: []float32{1, 0, 0, 0}, Metadata: map[string]any{"tags": tags, "nested": nested}}}))
	tags[0], nested["k"] = "caller", "caller"
	hits, err := s.Candidates(ctx, []float32{1, 0, 0, 0}, Filter{}, 1)
	mustIf(t, err != nil || len(hits) != 1, "candidates = %v, %v", hits, err)
	mustIf(t, hits[0].Chunk.Metadata["tags"].([]any)[0] != "a", "stored tags altered by caller")
	mustIf(t, hits[0].Chunk.Metadata["nested"].(map[string]any)["k"] != "v", "stored nested altered by caller")
	hits[0].Chunk.Metadata["nested"].(map[string]any)["k"] = "hit"
	again, _ := s.Candidates(ctx, []float32{1, 0, 0, 0}, Filter{}, 1)
	mustIf(t, again[0].Chunk.Metadata["nested"].(map[string]any)["k"] != "v", "stored nested altered by hit")
}

func halfAppliedIndex(t *testing.T, dir string, fails int) (Index, *flakyKeyword) {
	t.Helper()
	ctx, kw := context.Background(), &flakyKeyword{MemoryKeyword: NewMemoryKeyword()}
	idx, err := Open(Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: kw})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "first version"}))
	kw.fails = fails
	mustFail(t, idx.Add(ctx, Document{ID: "d", Text: "second version"}), "failing keyword delete not reported")
	return idx, kw
}

func reopenedDocs(t *testing.T, dir string) int {
	t.Helper()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: NewMemoryKeyword()})
	return idx.Stats().Docs
}

func TestHalfAppliedReplaceHealsOnSnapshot(t *testing.T) {
	dir := t.TempDir()
	idx, kw := halfAppliedIndex(t, dir, 1)
	mustNoErrf(t, idx.Close(), "Close")
	mustIf(t, reopenedDocs(t, dir) != 1, "Docs after reopen != 1")
	hits, _ := kw.MemoryKeyword.Search(context.Background(), "first", 10)
	mustIf(t, len(hits) != 0, "replaced chunk still in keyword index: %v", hits)
}

func TestHalfAppliedReplaceKeepsWAL(t *testing.T) {
	dir := t.TempDir()
	idx, _ := halfAppliedIndex(t, dir, 1<<30)
	mustLogIf(t, idx.Snapshot() == nil, "Snapshot succeeded over half-applied write")
	mustLogIf(t, idx.Close() == nil, "Close reported no error over half-applied write")
	mustIf(t, reopenedDocs(t, dir) != 1, "Docs after reopen != 1")
}

func TestHalfAppliedReplaceHealsBeforeNextWrite(t *testing.T) {
	dir := t.TempDir()
	idx, _ := halfAppliedIndex(t, dir, 1)
	mustNoErrf(t, idx.Add(context.Background(), Document{ID: "e", Text: "other"}), "next Add")
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d, want 2", idx.Stats().Docs)
	mustNoErrf(t, idx.Close(), "Close")
}

func TestReplacerHonoursCancel(t *testing.T) {
	store := &blockingReplacer{FlatStore: NewFlatStore(16, "stub-fnv-bow"), entered: make(chan struct{})}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: store})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- idx.Add(ctx, Document{ID: "d", Text: "hello"}) }()
	<-store.entered
	cancel()
	select {
	case err := <-done:
		mustIf(t, !errors.Is(err, context.Canceled), "Add = %v, want context.Canceled", err)
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled replace kept waiting on the store")
	}
}

func TestReplacerCommitOutlivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &committingReplacer{FlatStore: NewFlatStore(16, "stub-fnv-bow"), cancel: cancel}
	kw := NewMemoryKeyword()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: store, Keyword: kw})
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "needle"}))
	mustIf(t, keywordHits(t, kw, "needle") != 1, "keyword hits != 1")
}

func TestWholeWriteNotReapplied(t *testing.T) {
	ctx, kw := context.Background(), &countingKeyword{MemoryKeyword: NewMemoryKeyword()}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: t.TempDir(), Keyword: kw})
	mustNoErr(t, idx.Add(ctx, Document{ID: "a", Text: "alpha"}))
	kw.indexed = 0
	mustNoErr(t, idx.Add(ctx, Document{ID: "b", Text: "beta"}))
	mustIf(t, kw.indexed != 1, "second Add indexed %d chunks, want 1", kw.indexed)
}

func synthChunk(i int) string {
	roots := []string{"router", "auth", "cache", "storage", "queue", "search", "semantic"}
	verbs := []string{"handles", "validates", "stores", "fetches", "emits", "indexes"}
	nouns := []string{"requests", "tokens", "sessions", "messages", "documents", "queries"}
	return fmt.Sprintf("the %s battery %s %d %s for gofastr applications and clients", roots[i%len(roots)], verbs[(i/3)%len(verbs)], i, nouns[(i/5)%len(nouns)])
}

func benchSetup(b *testing.B, n int, hybrid bool) (Index, context.Context) {
	b.Helper()
	ctx, opts := context.Background(), Options{Embedder: NewStubEmbedder(128)}
	if hybrid {
		opts.Keyword = NewMemoryKeyword()
	}
	idx := openTestIndex(b, opts)
	for i := range n {
		mustNoErr(b, idx.Add(ctx, Document{ID: fmt.Sprintf("doc-%d", i), Text: synthChunk(i)}))
	}
	return idx, ctx
}

func benchQuery(b *testing.B, sizes []int, hybrid bool, q Query) {
	b.Helper()
	for _, n := range sizes {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx, ctx := benchSetup(b, n, hybrid)
			b.ResetTimer()
			b.ReportAllocs()
			for b.Loop() {
				_, err := idx.Query(ctx, q)
				mustNoErr(b, err)
			}
		})
	}
}

func BenchmarkEmbed_Add(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx, ctx := benchSetup(b, n, false)
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = idx.Add(ctx, Document{ID: fmt.Sprintf("bench-%d", i+n), Text: synthChunk(i + n)})
			}
		})
	}
}

func BenchmarkEmbed_Query_VecOnly(b *testing.B) {
	benchQuery(b, []int{100, 1000, 10000}, false, Query{Text: "router middleware request", K: 10})
}

func BenchmarkEmbed_Query_Hybrid(b *testing.B) {
	benchQuery(b, []int{100, 1000, 10000}, true, Query{Text: "router middleware request", K: 10, Hybrid: true})
}

func BenchmarkEmbed_Query_MMR(b *testing.B) {
	benchQuery(b, []int{1000, 10000}, true, Query{Text: "router middleware request", K: 10, Hybrid: true, MMRLambda: 0.4})
}

func BenchmarkEmbed_Stub_Embed(b *testing.B) {
	emb, ctx := NewStubEmbedder(128), context.Background()
	text := strings.Repeat("alpha bravo charlie delta echo ", 16)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = emb.Embed(ctx, []string{text})
	}
}
