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
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

var bg = context.Background()

func mustNoErr(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func mustNoErrf(tb testing.TB, err error, format string, args ...any) {
	tb.Helper()
	if err != nil {
		tb.Fatalf(format+": %v", append(args, err)...)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(tb testing.TB) T { tb.Helper(); mustNoErr(tb, err); return v }
}

func mustFail(tb testing.TB, err error, msg string) {
	tb.Helper()
	if err == nil {
		tb.Fatal(msg)
	}
}

func mustIf(tb testing.TB, bad bool, format string, args ...any) {
	tb.Helper()
	if bad {
		tb.Fatalf(format, args...)
	}
}

func mustLogIf(tb testing.TB, bad bool, format string, args ...any) {
	tb.Helper()
	if bad {
		tb.Errorf(format, args...)
	}
}

func doc(id, text string) Document { return Document{ID: id, Text: text} }

func addDocs(tb testing.TB, idx Index, docs ...Document) {
	tb.Helper()
	mustNoErr(tb, idx.Add(bg, docs...))
}

func openTestIndex(tb testing.TB, opts Options) Index {
	tb.Helper()
	idx := must(Open(opts))(tb)
	tb.Cleanup(func() { _ = idx.Close() })
	return idx
}

func openStubIndex(tb testing.TB, dim int, docs ...Document) Index {
	tb.Helper()
	idx := openTestIndex(tb, Options{Embedder: NewStubEmbedder(dim)})
	if len(docs) > 0 {
		addDocs(tb, idx, docs...)
	}
	return idx
}

func mustQueryHits(tb testing.TB, idx Index, q Query) []Hit {
	tb.Helper()
	return must(idx.Query(bg, q))(tb)
}

func hitDocIDs(hits []Hit) []string {
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.Chunk.DocID
	}
	return ids
}

func mustChunk(t *testing.T, ck Chunker, d Document) []Chunk {
	t.Helper()
	chunks, err := ck.Chunk(d)
	mustNoErrf(t, err, "Chunk %s", d.ID)
	return chunks
}

func textsOf(chunks []Chunk) []string {
	out := make([]string, len(chunks))
	for i, c := range chunks {
		out[i] = c.Text
	}
	return out
}

func assertMaxChunkRunes(t *testing.T, label string, chunks []Chunk, limit int) {
	t.Helper()
	mustIf(t, len(chunks) == 0, "%s: no chunks", label)
	for _, c := range chunks {
		n := utf8.RuneCountInString(c.Text)
		mustIf(t, n > limit, "%s: chunk of %d runes over %d", label, n, limit)
	}
}

type fnChunker func(Document) ([]Chunk, error)

func (f fnChunker) Chunk(d Document) ([]Chunk, error) { return f(d) }

type fnEmbedder struct {
	name string
	dim  int
	fn   func(context.Context, []string) ([][]float32, error)
}

func (e fnEmbedder) Name() string { return e.name }
func (e fnEmbedder) Dim() int     { return e.dim }
func (e fnEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return e.fn(ctx, texts)
}

type fnReranker func(context.Context, string, []Hit) ([]Hit, error)

func (f fnReranker) Rerank(ctx context.Context, q string, hits []Hit) ([]Hit, error) {
	return f(ctx, q, hits)
}

type hookKeyword struct {
	*MemoryKeyword
	onIndex  func(context.Context, string, string) error
	onDelete func(context.Context, string) error
	onSearch func(context.Context, string, int) ([]KeywordHit, error)
}

func (k *hookKeyword) Index(ctx context.Context, id, text string) error {
	if k.onIndex != nil {
		return k.onIndex(ctx, id, text)
	}
	return k.MemoryKeyword.Index(ctx, id, text)
}

func (k *hookKeyword) Delete(ctx context.Context, id string) error {
	if k.onDelete != nil {
		return k.onDelete(ctx, id)
	}
	return k.MemoryKeyword.Delete(ctx, id)
}

func (k *hookKeyword) Search(ctx context.Context, text string, top int) ([]KeywordHit, error) {
	if k.onSearch != nil {
		return k.onSearch(ctx, text, top)
	}
	return k.MemoryKeyword.Search(ctx, text, top)
}

func newFlakyKeyword(fails *int) *hookKeyword {
	mk := NewMemoryKeyword()
	fail := func(msg string) error {
		if *fails > 0 {
			*fails--
			return errors.New(msg)
		}
		return nil
	}
	return &hookKeyword{
		MemoryKeyword: mk,
		onDelete: func(ctx context.Context, id string) error {
			if err := fail("keyword delete refused"); err != nil {
				return err
			}
			return mk.Delete(ctx, id)
		},
		onIndex: func(ctx context.Context, id, text string) error {
			if err := fail("keyword index refused"); err != nil {
				return err
			}
			return mk.Index(ctx, id, text)
		},
	}
}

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

func keywordHits(t *testing.T, kw KeywordBackend, term string) int {
	t.Helper()
	return len(must(kw.Search(bg, term, 10))(t))
}

func newReplaceIndex(t *testing.T, store Store) (Index, *MemoryKeyword) {
	t.Helper()
	kw := NewMemoryKeyword()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: store, Keyword: kw})
	addDocs(t, idx, doc("d", "original needle"))
	return idx, kw
}

type hookStore struct {
	*FlatStore
	stats       atomic.Int64
	onRemoveDoc func(context.Context, string) error
}

func (s *hookStore) Stats() Stats { s.stats.Add(1); return s.FlatStore.Stats() }
func (s *hookStore) RemoveDoc(ctx context.Context, id string) error {
	if s.onRemoveDoc != nil {
		return s.onRemoveDoc(ctx, id)
	}
	return s.FlatStore.RemoveDoc(ctx, id)
}

type hookReplacer struct {
	*FlatStore
	fn func(context.Context, string, []string, []Chunk) error
}

func (r *hookReplacer) replaceDocs(ctx context.Context, m string, ids []string, cs []Chunk) error {
	return r.fn(ctx, m, ids, cs)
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

// --- Chunker tests ---

func TestFallbackPathHonorsMaxRunes(t *testing.T) {
	l := &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(32, 0)}
	for _, d := range []Document{
		{ID: "txt", Source: "notes.txt", Text: strings.Repeat("abcdefghij", 10)},
		{ID: "go", Source: "broken.go", Text: "package x\nfunc (" + strings.Repeat("y", 90)},
	} {
		assertMaxChunkRunes(t, d.ID, mustChunk(t, l, d), 16)
	}
}

func TestEmptyFallbackDropsSection(t *testing.T) {
	l := &LangAware{MaxRunes: 40, Fallback: fnChunker(func(Document) ([]Chunk, error) { return nil, nil })}
	chunks := mustChunk(t, l, Document{ID: "d", Source: "doc.md", Text: "# Short\nkept section\n# Long\n" + strings.Repeat("boilerplate ", 20)})
	mustIf(t, len(chunks) != 1 || !strings.Contains(chunks[0].Text, "kept section"), "got %d chunks: %+v", len(chunks), chunks)
}

func TestLangAwareDefaultConfigurationConcurrent(t *testing.T) {
	l, start := &LangAware{}, make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { <-start; _, _ = l.Chunk(doc("doc", "content")) })
	}
	close(start)
	wg.Wait()
}

func TestLangAwareSplitsGoTopLevelDecls(t *testing.T) {
	src := "package demo\n\n// Add returns a+b.\nfunc Add(a, b int) int { return a + b }\n\n// Sub returns a-b.\nfunc Sub(a, b int) int { return a - b }\n\ntype Point struct {\n\tX, Y int\n}\n"
	chunks := mustChunk(t, NewLangAware(), Document{ID: "demo", Source: "demo.go", Text: src})
	mustIf(t, len(chunks) < 3, "got %d chunks, want >=3", len(chunks))
	joined := strings.Join(textsOf(chunks), "\n---\n")
	mustIf(t, !strings.Contains(joined, "func Add") || !strings.Contains(joined, "type Point"), "missing decls:\n%s", joined)
}

func TestLangAwareFallsBackOnParseError(t *testing.T) {
	mustIf(t, len(mustChunk(t, NewLangAware(), Document{ID: "broken", Source: "broken.go", Text: "this is not valid go but the chunker should not panic"})) == 0, "no chunks")
}

func TestLangAwareSplitsMarkdownByHeading(t *testing.T) {
	src := "Preamble line before any heading.\n\n# Intro\nSome intro content.\n\n## Subsection\nMore content.\n\n# Conclusion\nThe end.\n"
	mustIf(t, len(mustChunk(t, NewLangAware(), Document{ID: "doc1", Source: "guide.md", Text: src})) < 3, "want >=3 chunks")
}

func TestLangAwareReChunksOverlongStructuralChunks(t *testing.T) {
	src := "package big\n\nfunc Big() {\n" + strings.Repeat("println(\"x\")\n", 200) + "}\n"
	chunks := mustChunk(t, &LangAware{MaxRunes: 64, Fallback: NewFixedWindow(80, 10)}, Document{ID: "big", Source: "big.go", Text: src})
	mustIf(t, len(chunks) < 2, "got %d chunks", len(chunks))
	assertMaxChunkRunes(t, "big", chunks, 80)
}

func TestLangAwareRejectsInvalidUTF8InMarkdown(t *testing.T) {
	_, err := NewLangAware().Chunk(Document{ID: "doc", Source: "notes.md", Text: "# Heading\n\xff"})
	mustFail(t, err, "accepted invalid UTF-8")
}

func TestLangAwareNonpositiveCapUsesDefault(t *testing.T) {
	body := "# Heading\n" + strings.Repeat("a", 700)
	chunks := mustChunk(t, &LangAware{MaxRunes: -1}, Document{ID: "doc", Source: "notes.md", Text: body})
	mustIf(t, len(chunks) != 1 || chunks[0].Text != body, "got %d chunks", len(chunks))
}

func TestLangAwareEmptyCodeLanguageFallsBackToExtension(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "main.go", Text: "package main\nfunc a() {}\nfunc b() {}\n", Metadata: map[string]any{"kind": "code", "lang": ""}})
	mustIf(t, len(chunks) != 2, "got %d chunks, want 2", len(chunks))
}

func TestFixedWindowAllocatesWhatItEmits(t *testing.T) {
	for _, shape := range []struct{ runes, size, overlap int }{
		{10, 10, 9}, {11, 10, 9}, {11, 10, 0}, {20, 10, 0}, {21, 10, 0}, {100, 7, 3}, {100, 99, 98}, {1 << 20, 1<<20 - 1, 1<<20 - 2},
	} {
		for _, letter := range []string{"a", "é"} {
			got := must(NewFixedWindow(shape.size, shape.overlap).Chunk(doc("d", strings.Repeat(letter, shape.runes))))(t)
			mustLogIf(t, cap(got) != len(got), "%+v of %q: %d chunks in a buffer of %d", shape, letter, len(got), cap(got))
		}
	}
}

func TestFixedWindowNegativeOverlapDoesNotSkipText(t *testing.T) {
	chunks := mustChunk(t, &FixedWindow{Size: 3, Overlap: -1}, doc("example", "abcdef"))
	mustIf(t, len(chunks) != 2 || chunks[0].Text != "abc" || chunks[1].Text != "def", "got %+v", chunks)
	odd := mustChunk(t, NewFixedWindow(3, 0), doc("odd", "abcdefg"))
	mustIf(t, len(odd) != 3 || odd[0].Text != "abc" || odd[1].Text != "def" || odd[2].Text != "g", "got %+v", odd)
}

func TestFixedWindowRejectsInvalidUTF8Offsets(t *testing.T) {
	d := doc("doc", "a\xffbc")
	chunks, err := NewFixedWindow(2, 0).Chunk(d)
	if err != nil {
		return
	}
	for _, c := range chunks {
		mustIf(t, c.Offset[1] > len(d.Text) || d.Text[c.Offset[0]:c.Offset[1]] != c.Text, "bad offsets: %+v", c)
	}
}

func TestStructuralFallbackErrorsAreReturned(t *testing.T) {
	_, err := (&LangAware{MaxRunes: 5, Fallback: fnChunker(func(Document) ([]Chunk, error) { return nil, errors.New("fallback refused") })}).Chunk(Document{ID: "doc", Source: "text.md", Text: "# Heading\nlarge content"})
	mustFail(t, err, "failed fallback shipped oversized chunk")
}

func TestStructuralSubchunkIDsUseGlobalOffsets(t *testing.T) {
	chunks := mustChunk(t, &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(8, 0)}, Document{ID: "doc", Source: "text.md", Text: "# First\n" + strings.Repeat("a", 40) + "\n# Second\n" + strings.Repeat("b", 40)})
	seen := map[string]bool{}
	for _, c := range chunks {
		mustIf(t, seen[c.ID], "duplicate subchunk ID %s", c.ID)
		seen[c.ID] = true
		mustLogIf(t, c.ID != chunkID(c.DocID, c.Offset[0], c.Offset[1]), "ID mismatch: %+v", c)
	}
}

func TestGoChunksIncludeDocComments(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "source.go", Text: "package p\n\n// Hello explains the important behavior.\nfunc Hello() {}\n"})
	mustIf(t, len(chunks) != 1 || !strings.Contains(chunks[0].Text, "Hello explains"), "doc comment lost: %+v", chunks)
}

func TestExplicitChunkKindOverridesExtension(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "code.txt", Metadata: map[string]any{"kind": "go"}, Text: "package p\nfunc A(){}\nfunc B(){}\n"})
	mustIf(t, len(chunks) != 2, "explicit Go kind ignored: %+v", chunks)
}

func TestMarkdownFencesDoNotCreateSections(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "source.md", Text: "# Heading\n```sh\n# a shell comment\necho hello\n```\n"})
	mustIf(t, len(chunks) != 1, "fence split section: %+v", chunks)
}

func TestStructuralMaxRunesIsHardCap(t *testing.T) {
	assertMaxChunkRunes(t, "doc", mustChunk(t, &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(32, 0)}, Document{ID: "doc", Source: "source.md", Text: "# Heading\n" + strings.Repeat("x", 100)}), 16)
}

// --- Index tests ---

func TestRoundTrip(t *testing.T) {
	idx := openStubIndex(t, 128,
		Document{ID: "go-routing", Source: "router.go", Text: "GoFastr routes HTTP requests through a tree-based router with middleware."},
		Document{ID: "py-pandas", Source: "data.py", Text: "Pandas DataFrames provide tabular data manipulation in Python."},
		Document{ID: "go-cache", Source: "cache.go", Text: "The cache battery offers memory and Redis backends for GoFastr apps."},
	)
	st := idx.Stats()
	mustIf(t, st.Docs != 3 || st.Chunks < 3, "Stats = %+v", st)
	hits := mustQueryHits(t, idx, Query{Text: "gofastr router middleware", K: 3})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "go-routing" || hits[0].Reason != "vec" || hits[0].Chunk.Vec != nil, "top hit = %+v", hits)
}

func TestReindexIsIdempotent(t *testing.T) {
	idx, d := openStubIndex(t, 64), doc("doc1", "hello world from gofastr")
	for i := range 3 {
		mustNoErrf(t, idx.Add(bg, d), "Add iter %d", i)
	}
	mustIf(t, idx.Stats().Chunks != 1, "chunks = %d, want 1", idx.Stats().Chunks)
}

func TestRemove(t *testing.T) {
	idx := openStubIndex(t, 64, doc("a", "alpha bravo charlie"), doc("b", "delta echo foxtrot"))
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d", idx.Stats().Docs)
	mustNoErr(t, idx.Remove(bg, "a"))
	mustIf(t, idx.Stats().Docs != 1 || idx.Stats().Chunks != 1, "Stats = %+v", idx.Stats())
	mustIf(t, slices.Contains(hitDocIDs(mustQueryHits(t, idx, Query{Text: "alpha", K: 5})), "a"), "removed doc appeared")
}

func TestFilterBySource(t *testing.T) {
	idx := openStubIndex(t, 64,
		Document{ID: "a", Source: "a.go", Text: "shared keyword needle one"},
		Document{ID: "b", Source: "b.go", Text: "shared keyword needle two"},
	)
	hits := mustQueryHits(t, idx, Query{Text: "shared keyword", K: 10, Filter: Filter{Source: "b.go"}})
	mustIf(t, len(hits) == 0, "no hits")
	for _, h := range hits {
		mustIf(t, h.Chunk.Source != "b.go", "leaked source=%q", h.Chunk.Source)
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
	ck, d := NewFixedWindow(50, 10), doc("long", strings.Repeat("abcdefghij", 30))
	chunks := mustChunk(t, ck, d)
	mustIf(t, len(chunks) < 5, "got %d chunks", len(chunks))
	assertMaxChunkRunes(t, "long", chunks, 50)
	for i, c := range mustChunk(t, ck, d) {
		mustIf(t, c.DocID != "long" || c.ID != chunks[i].ID, "chunk %d mismatch", i)
	}
}

func TestOpenRequiresEmbedder(t *testing.T) {
	_, err := Open(Options{})
	mustFail(t, err, "Open without Embedder should error")
}

func TestEmptyQueryReturnsNoHits(t *testing.T) {
	mustIf(t, len(mustQueryHits(t, openStubIndex(t, 64, doc("a", "anything")), Query{Text: ""})) != 0, "want 0 hits")
}

func TestStubEmbedderRejectsCanceledBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := NewStubEmbedder(16).Embed(ctx, []string{"hello"})
	mustIf(t, err != context.Canceled, "err = %v", err)
}

func TestCandidatesCopiesOnlyReturnedHits(t *testing.T) {
	const n = 500
	s, chunks := NewFlatStore(4, "m"), make([]Chunk, n)
	for i := range chunks {
		chunks[i] = Chunk{ID: fmt.Sprintf("c%d", i), DocID: fmt.Sprintf("d%d", i), Metadata: map[string]any{"k": i}, Vec: []float32{1, float32(i), 0, 0}}
	}
	mustNoErr(t, s.Add(bg, chunks))
	q := []float32{1, 0, 0, 0}
	allocs := testing.AllocsPerRun(5, func() { _ = must(s.Candidates(bg, q, Filter{}, 1))(t) })
	mustIf(t, allocs > n/10, "Candidates made %.0f allocs", allocs)
}

func TestAddDoesNotCallStatsPerWrite(t *testing.T) {
	store := &hookStore{FlatStore: NewFlatStore(4, "stub-4")}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: store})
	before := store.stats.Load()
	for i := range 5 {
		addDocs(t, idx, doc(fmt.Sprintf("d%d", i), "content"))
	}
	mustIf(t, store.stats.Load()-before != 0, "made %d Stats calls", store.stats.Load()-before)
}

func TestCanceledReplaceLeavesOriginal(t *testing.T) {
	store := NewFlatStore(4, "stub-4")
	idx, kw := newReplaceIndex(t, store)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	mustFail(t, idx.Add(ctx, doc("d", "replacement")), "canceled replace succeeded")
	ids, _ := store.ChunkIDsForDoc("d")
	mustIf(t, len(ids) == 0 || keywordHits(t, kw, "needle") == 0, "canceled replace dropped original")
}

func TestCancelMidReplaceStaysConsistent(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	store := &hookStore{FlatStore: NewFlatStore(4, "stub-4")}
	idx, kw := newReplaceIndex(t, store)
	store.onRemoveDoc = func(ctx context.Context, id string) error { cancel(); return store.FlatStore.RemoveDoc(ctx, id) }
	_ = idx.Add(ctx, doc("d", "replacement"))
	ids, _ := store.ChunkIDsForDoc("d")
	vectors, oldKW, newKW := len(ids) > 0, keywordHits(t, kw, "needle") > 0, keywordHits(t, kw, "replacement") > 0
	mustIf(t, oldKW || vectors != newKW, "inconsistent: vectors=%v oldKW=%v newKW=%v", vectors, oldKW, newKW)
}

func TestClosedIndexRefusesWrites(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir}))(t)
	mustNoErr(t, idx.Close())
	mustLogIf(t, !errors.Is(idx.Add(bg, doc("late", "after close")), ErrClosed), "Add != ErrClosed")
	mustLogIf(t, !errors.Is(idx.Remove(bg, "late"), ErrClosed), "Remove != ErrClosed")
	mustLogIf(t, !errors.Is(idx.Snapshot(), ErrClosed), "Snapshot != ErrClosed")

	next := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir}))(t)
	addDocs(t, next, doc("kept", "the next writer"))
	mustNoErr(t, next.Close())
	mustLogIf(t, idx.Close() != nil, "second Close != nil")
	mustIf(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir}).Stats().Docs != 1, "want 1 doc")
}

func TestIndexDeployShapeWarnings(t *testing.T) {
	mem := openStubIndex(t, 16)
	disk := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: filepath.Join(t.TempDir(), "idx")})
	shared := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: sharedFlat{NewFlatStore(16, "stub")}})
	for _, tc := range []struct {
		name  string
		ix    Index
		shape deploy.Shape
		want  int
	}{
		{"mem/1/persist", mem, deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, 0},
		{"mem/2", mem, deploy.Shape{Replicas: 2}, 1},
		{"mem/s2z", mem, deploy.Shape{ScaleToZero: true}, 1},
		{"disk/1/eph", disk, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 1},
		{"disk/s2z/persist", disk, deploy.Shape{ScaleToZero: true, Disk: deploy.Persistent}, 0},
		{"mem/2/s2z", mem, deploy.Shape{Replicas: 2, ScaleToZero: true}, 2},
		{"mem/1/eph", mem, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 0},
		{"disk/2/shared", disk, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 2},
		{"mem/2/shared", mem, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 1},
		{"disk/2/persist", disk, deploy.Shape{Replicas: 2, Disk: deploy.Persistent}, 1},
		{"shared/all", shared, deploy.Shape{Replicas: 2, ScaleToZero: true, Disk: deploy.Ephemeral}, 0},
	} {
		got := NewPlugin(tc.ix).CheckDeployShape(tc.shape)
		mustLogIf(t, len(got) != tc.want, "%s: %+v, want %d", tc.name, got, tc.want)
		for _, f := range got {
			mustLogIf(t, f.Refuse, "%s: unexpected refuse: %+v", tc.name, f)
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
	mustLogIf(t, blocked(l9, now9), "9 failures locked out")
	l, now := fail(10, 99*time.Second)
	mustLogIf(t, !blocked(l, now) || !blocked(l, now.Add(30*time.Minute-time.Second)), "10 failures did not lock 30m")
	mustLogIf(t, blocked(l, now.Add(30*time.Minute+time.Second)), "lockout outlived 30m")
	lSlow, nowSlow := fail(10, 101*time.Second)
	mustLogIf(t, blocked(lSlow, nowSlow), "10 failures over >15m locked out")
}

func assertLastDuplicateWins(t *testing.T, store Store) {
	t.Helper()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: store})
	addDocs(t, idx, doc("a", "stale words"), doc("a", "stale words"), doc("a", "fresh words"))
	mustIf(t, idx.Stats().Chunks != 1, "Chunks = %d", idx.Stats().Chunks)
	hits := mustQueryHits(t, idx, Query{Text: "words", K: 5})
	mustIf(t, len(hits) != 1 || hits[0].Chunk.Text != "fresh words", "hits = %+v", hits)
}

func TestLastDuplicateWinsFlat(t *testing.T) {
	assertLastDuplicateWins(t, NewFlatStore(8, "stub-fnv-bow"))
}
func TestLastDuplicateWinsPgVector(t *testing.T) { assertLastDuplicateWins(t, newPgStore(t, 8)) }

func TestFlatAddFailureLeavesStoreUnchanged(t *testing.T) {
	s := NewFlatStore(0, "model")
	mustFail(t, s.Add(bg, []Chunk{{ID: "a", DocID: "doc", Vec: []float32{1, 0}}, {ID: "b", DocID: "doc", Vec: []float32{1}}}), "dim mismatch accepted")
	mustIf(t, s.Stats().Chunks != 0 || s.Stats().Dim != 0, "store changed: %+v", s.Stats())
}

func TestFlatStoreOwnsVectorsAndMetadata(t *testing.T) {
	s := NewFlatStore(2, "model")
	c := Chunk{ID: "a", DocID: "doc", Vec: []float32{1, 0}, Metadata: map[string]any{"kind": "code"}}
	mustNoErr(t, s.Add(bg, []Chunk{c}))
	c.Vec[0], c.Metadata["kind"] = 0, "changed"
	got, _ := s.ChunkByID("a")
	mustLogIf(t, got.Vec[0] != 1 || got.Metadata["kind"] != "code", "caller altered chunk: %+v", got)
	got.Vec[1], got.Metadata["kind"] = 1, "changed again"
	again, _ := s.ChunkByID("a")
	mustLogIf(t, again.Vec[1] != 0 || again.Metadata["kind"] != "code", "reader altered chunk: %+v", again)
}

func TestFlatStoreRejectsNonFiniteVectors(t *testing.T) {
	for _, v := range []float32{float32(math.NaN()), float32(math.Inf(1))} {
		mustLogIf(t, NewFlatStore(2, "model").Add(bg, []Chunk{{ID: "a", Vec: []float32{v, 1}}}) == nil, "accepted %v", v)
	}
}

func TestNormalizeTinyVectorStaysFinite(t *testing.T) {
	v := []float32{math.SmallestNonzeroFloat32, 0}
	normalize(v)
	mustIf(t, v[0] != 1 || v[1] != 0, "corrupted: %v", v)
}

func TestMetadataFilterSupportsStructuredValues(t *testing.T) {
	defer func() { mustLogIf(t, recover() != nil, "panicked") }()
	c := Chunk{Metadata: map[string]any{"tags": []any{"go", "test"}}}
	mustIf(t, !chunkMatches(&c, Filter{MetaMatch: map[string]any{"tags": []any{"go", "test"}}}), "no match")
}

func TestFixedWindowInvalidConfigReturnsError(t *testing.T) {
	for _, size := range []int{0, -1} {
		func() {
			defer func() { mustLogIf(t, recover() != nil, "size %d panicked", size) }()
			_, err := (&FixedWindow{Size: size}).Chunk(doc("doc", "text"))
			mustLogIf(t, err == nil, "size %d accepted", size)
		}()
	}
}

func TestSecondWriterRefused(t *testing.T) {
	dir := t.TempDir()
	a := must(openAt(t, dir, false))(t)
	_, err := openAt(t, dir, false)
	mustIf(t, !errors.Is(err, ErrIndexLocked), "err = %v, want ErrIndexLocked", err)
	mustNoErr(t, a.Close())
	_ = must(openAt(t, dir, false))(t).Close()
}

func TestFailedOpenReleasesLock(t *testing.T) {
	dir := t.TempDir()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "store.snap"), []byte("not a snapshot"), 0o600))
	_, err := openAt(t, dir, false)
	mustFail(t, err, "corrupt snapshot accepted")
	mustNoErr(t, os.Remove(filepath.Join(dir, "store.snap")))
	_ = must(openAt(t, dir, false))(t).Close()
}

func TestReadOnlyBesideWriter(t *testing.T) {
	dir := t.TempDir()
	w := must(openAt(t, dir, false))(t)
	addDocs(t, w, doc("a", "alpha"))
	walPath := filepath.Join(dir, "store.wal")
	before := must(os.ReadFile(walPath))(t)

	r := must(openAt(t, dir, true))(t)
	mustLogIf(t, r.Stats().Docs != 1, "Docs = %d", r.Stats().Docs)
	mustLogIf(t, !errors.Is(r.Add(bg, doc("x", "x")), ErrReadOnly), "Add != ErrReadOnly")
	mustLogIf(t, !errors.Is(r.Remove(bg, "a"), ErrReadOnly), "Remove != ErrReadOnly")
	mustLogIf(t, !errors.Is(r.Snapshot(), ErrReadOnly), "Snapshot != ErrReadOnly")
	mustNoErr(t, r.Close())

	after := must(os.ReadFile(walPath))(t)
	mustIf(t, string(after) != string(before), "WAL changed: %d -> %d", len(before), len(after))
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "snapshot created: %v", err)

	addDocs(t, w, doc("b", "beta"))
	mustNoErr(t, w.Close())
	re := must(openAt(t, dir, false))(t)
	defer func() { _ = re.Close() }()
	mustIf(t, re.Stats().Docs != 2, "Docs = %d", re.Stats().Docs)
}

func TestReadOnlyLeavesTornTail(t *testing.T) {
	src := t.TempDir()
	w := must(openAt(t, src, false))(t)
	defer func() { _ = w.Close() }()
	addDocs(t, w, doc("a", "alpha"))
	one := must(os.ReadFile(filepath.Join(src, "store.wal")))(t)
	addDocs(t, w, doc("b", "beta"))
	two := must(os.ReadFile(filepath.Join(src, "store.wal")))(t)
	torn := two[:len(one)+(len(two)-len(one))/2]

	dir := t.TempDir()
	walPath := filepath.Join(dir, "store.wal")
	mustNoErr(t, os.WriteFile(walPath, torn, 0o600))
	r := must(openAt(t, dir, true))(t)
	mustLogIf(t, r.Stats().Docs != 1, "Docs = %d", r.Stats().Docs)
	_ = r.Close()
	after, _ := os.ReadFile(walPath)
	mustIf(t, len(after) != len(torn), "WAL cut: %d -> %d", len(torn), len(after))
}

func TestReadOnlyEmptyDirCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	r := must(openAt(t, dir, true))(t)
	mustLogIf(t, r.Stats().Docs != 0, "Docs = %d", r.Stats().Docs)
	_ = r.Close()
	_, err := os.Stat(dir)
	mustIf(t, !errors.Is(err, os.ErrNotExist), "created %s: %v", dir, err)
}

func TestReadOnlyNeedsPath(t *testing.T) {
	_, err := Open(Options{Embedder: NewStubEmbedder(16), ReadOnly: true})
	mustFail(t, err, "ReadOnly without Path accepted")
}

func assertMetaMatchIsEquality(t *testing.T, s Store) {
	t.Helper()
	mustNoErr(t, s.Add(bg, []Chunk{
		{ID: "a", DocID: "d1", Text: "x", Vec: vec3(1, 0, 0), Metadata: map[string]any{"tenants": []any{"acme"}, "n": 5, "kind": "doc", "cfg": map[string]any{"n": 5}}},
		{ID: "b", DocID: "d2", Text: "y", Vec: vec3(0, 1, 0), Metadata: map[string]any{"tenants": []any{}, "n": 7}},
	}))
	for _, tc := range []struct {
		name  string
		match map[string]any
		want  []string
	}{
		{"empty array", map[string]any{"tenants": []any{}}, []string{"b"}},
		{"array eq", map[string]any{"tenants": []any{"acme"}}, []string{"a"}},
		{"float eq int", map[string]any{"n": 5.0}, []string{"a"}},
		{"int eq int", map[string]any{"n": 7}, []string{"b"}},
		{"null needs key", map[string]any{"missing": nil}, nil},
		{"number spelling", map[string]any{"n": json.Number("5.0")}, []string{"a"}},
		{"nested number", map[string]any{"cfg": map[string]any{"n": json.Number("5.0")}}, []string{"a"}},
		{"named string", map[string]any{"kind": metaKind("doc")}, []string{"a"}},
	} {
		got := hitIDs(must(s.Candidates(bg, vec3(1, 0, 0), Filter{MetaMatch: tc.match}, 10))(t))
		slices.Sort(got)
		mustLogIf(t, !slices.Equal(got, tc.want), "%s: got %v, want %v", tc.name, got, tc.want)
	}
}

func TestMetaMatchIsEqualityFlat(t *testing.T)     { assertMetaMatchIsEquality(t, NewFlatStore(3, "test")) }
func TestMetaMatchIsEqualityPgVector(t *testing.T) { assertMetaMatchIsEquality(t, newPgStore(t, 3)) }

func TestWatcherRetriesFailedRemove(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	mustWrite(t, p, "needle")
	idx := openStubIndex(t, 16)
	fr := &failingRemove{Index: idx}
	w := NewWatcher(fr, WatchOptions{IncludeExts: []string{".md"}, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustNoErr(t, os.Remove(p))
	fr.fails = 1
	mustFail(t, w.ScanOnce(bg, dir), "failing Remove not reported")
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d", idx.Stats().Docs)
	fr.calls = 0
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, fr.calls != 0, "called Remove %d times", fr.calls)
}

func TestFlatStoreDeepCopiesMetadata(t *testing.T) {
	s, tags, nested := NewFlatStore(4, "m"), []any{"a"}, map[string]any{"k": "v"}
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "c1", DocID: "d1", Vec: []float32{1, 0, 0, 0}, Metadata: map[string]any{"tags": tags, "nested": nested}}}))
	tags[0], nested["k"] = "caller", "caller"
	hits := must(s.Candidates(bg, []float32{1, 0, 0, 0}, Filter{}, 1))(t)
	mustIf(t, len(hits) != 1 || hits[0].Chunk.Metadata["tags"].([]any)[0] != "a" || hits[0].Chunk.Metadata["nested"].(map[string]any)["k"] != "v", "caller mutated store")
	hits[0].Chunk.Metadata["nested"].(map[string]any)["k"] = "hit"
	again, _ := s.Candidates(bg, []float32{1, 0, 0, 0}, Filter{}, 1)
	mustIf(t, again[0].Chunk.Metadata["nested"].(map[string]any)["k"] != "v", "hit mutated store")
}

func halfAppliedIndex(t *testing.T, dir string, n int) (Index, *hookKeyword) {
	t.Helper()
	fails := 0
	kw := newFlakyKeyword(&fails)
	idx := must(Open(Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: kw}))(t)
	addDocs(t, idx, doc("d", "first version"))
	fails = n
	mustFail(t, idx.Add(bg, doc("d", "second version")), "failing keyword delete not reported")
	return idx, kw
}

func reopenedDocs(t *testing.T, dir string) int {
	t.Helper()
	return openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: NewMemoryKeyword()}).Stats().Docs
}

func TestHalfAppliedReplaceHealsOnSnapshot(t *testing.T) {
	dir := t.TempDir()
	idx, kw := halfAppliedIndex(t, dir, 1)
	mustNoErr(t, idx.Close())
	mustIf(t, reopenedDocs(t, dir) != 1 || keywordHits(t, kw.MemoryKeyword, "first") != 0, "did not heal")
}

func TestHalfAppliedReplaceKeepsWAL(t *testing.T) {
	dir := t.TempDir()
	idx, _ := halfAppliedIndex(t, dir, 1<<30)
	mustLogIf(t, idx.Snapshot() == nil || idx.Close() == nil, "succeeded over half-applied write")
	mustIf(t, reopenedDocs(t, dir) != 1, "Docs != 1")
}

func TestHalfAppliedReplaceHealsBeforeNextWrite(t *testing.T) {
	idx, _ := halfAppliedIndex(t, t.TempDir(), 1)
	addDocs(t, idx, doc("e", "other"))
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d", idx.Stats().Docs)
	mustNoErr(t, idx.Close())
}

func TestReplacerHonoursCancel(t *testing.T) {
	entered := make(chan struct{})
	store := &hookReplacer{FlatStore: NewFlatStore(16, "stub-fnv-bow"), fn: func(ctx context.Context, _ string, _ []string, _ []Chunk) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: store})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- idx.Add(ctx, doc("d", "hello")) }()
	<-entered
	cancel()
	select {
	case err := <-done:
		mustIf(t, !errors.Is(err, context.Canceled), "Add = %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled replace hung")
	}
}

func TestReplacerCommitOutlivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	fs := NewFlatStore(16, "stub-fnv-bow")
	store := &hookReplacer{FlatStore: fs, fn: func(ctx context.Context, _ string, ids []string, cs []Chunk) error {
		for _, id := range ids {
			if err := fs.RemoveDoc(ctx, id); err != nil {
				return err
			}
		}
		if err := fs.Add(ctx, cs); err != nil {
			return err
		}
		cancel()
		return nil
	}}
	kw := NewMemoryKeyword()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: store, Keyword: kw})
	mustNoErr(t, idx.Add(ctx, doc("d", "needle")))
	mustIf(t, keywordHits(t, kw, "needle") != 1, "keyword hits != 1")
}

func TestWholeWriteNotReapplied(t *testing.T) {
	indexed, mk := 0, NewMemoryKeyword()
	kw := &hookKeyword{MemoryKeyword: mk, onIndex: func(ctx context.Context, id, text string) error {
		indexed++
		return mk.Index(ctx, id, text)
	}}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: t.TempDir(), Keyword: kw})
	addDocs(t, idx, doc("a", "alpha"))
	indexed = 0
	addDocs(t, idx, doc("b", "beta"))
	mustIf(t, indexed != 1, "indexed = %d, want 1", indexed)
}

func synthChunk(i int) string {
	roots := []string{"router", "auth", "cache", "storage", "queue", "search", "semantic"}
	verbs := []string{"handles", "validates", "stores", "fetches", "emits", "indexes"}
	nouns := []string{"requests", "tokens", "sessions", "messages", "documents", "queries"}
	return fmt.Sprintf("the %s battery %s %d %s for gofastr applications and clients", roots[i%len(roots)], verbs[(i/3)%len(verbs)], i, nouns[(i/5)%len(nouns)])
}

func benchSetup(b *testing.B, n int, hybrid bool) Index {
	b.Helper()
	opts := Options{Embedder: NewStubEmbedder(128)}
	if hybrid {
		opts.Keyword = NewMemoryKeyword()
	}
	idx := openTestIndex(b, opts)
	for i := range n {
		addDocs(b, idx, doc(fmt.Sprintf("doc-%d", i), synthChunk(i)))
	}
	return idx
}

func benchQuery(b *testing.B, sizes []int, hybrid bool, q Query) {
	b.Helper()
	for _, n := range sizes {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx := benchSetup(b, n, hybrid)
			b.ResetTimer()
			b.ReportAllocs()
			for b.Loop() {
				_ = mustQueryHits(b, idx, q)
			}
		})
	}
}

func BenchmarkEmbed_Add(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx := benchSetup(b, n, false)
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = idx.Add(bg, doc(fmt.Sprintf("bench-%d", i+n), synthChunk(i+n)))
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
	emb, text := NewStubEmbedder(128), strings.Repeat("alpha bravo charlie delta echo ", 16)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = emb.Embed(bg, []string{text})
	}
}

func TestConstructorsClampTheirArguments(t *testing.T) {
	for _, c := range []struct{ size, overlap, wantSize, wantOverlap int }{
		{0, -3, 512, 0}, {10, 10, 10, 9}, {10, 25, 10, 9}, {10, 3, 10, 3},
	} {
		w := NewFixedWindow(c.size, c.overlap)
		mustLogIf(t, w.Size != c.wantSize || w.Overlap != c.wantOverlap, "NewFixedWindow(%d, %d) = %+v", c.size, c.overlap, *w)
	}
	mustLogIf(t, NewStubEmbedder(0).Dim() != 128 || NewStubEmbedder(-1).Dim() != 128 || NewStubEmbedder(7).Dim() != 7, "stub embedder dims not clamped to 128")
}

func TestMMRBoundsItsArgumentsAndPrefersUnlikeHits(t *testing.T) {
	hit := func(id string, x, y float32) Hit {
		return Hit{Chunk: Chunk{ID: id, Vec: []float32{x, y}}, Score: 0.5, Reason: "vec"}
	}
	hits, qv := []Hit{hit("a", 1, 0), hit("twin", 1, 0), hit("other", 0, 1)}, []float32{1, 0}
	mustIf(t, mmr(qv, hits, 0.5, 0) != nil || mmr(qv, nil, 0.5, 3) != nil, "mmr answered with no room or no hits")
	plain := mmr(qv, hits, 0, 9)
	mustIf(t, !slices.Equal(hitIDs(plain), []string{"a", "twin", "other"}) || plain[0].Reason != "vec", "lambda 0 reordered: %v", plain)
	plain[0].Score = 99
	mustIf(t, hits[0].Score != 0.5, "lambda 0 returned the caller's slice")
	diverse := mmr(qv, hits, 5, 9)
	mustIf(t, !slices.Equal(hitIDs(diverse), []string{"a", "other", "twin"}) || diverse[2].Score != -1 || diverse[1].Reason != "mmr", "lambda past 1 = %v", diverse)
	mustIf(t, len(mmr(qv, hits, 0.5, 2)) != 2, "k did not cap the picks")
}

func TestMetaMatchComparesJSONValues(t *testing.T) {
	c := &Chunk{Metadata: map[string]any{"tags": []string{"a", "b"}, "size": map[string]int{"w": 2, "h": 3}, "n": "3", "kind": metaKind("doc"), "one": 1, "bad": json.Number("01")}}
	for name, tc := range map[string]struct {
		want  map[string]any
		match bool
	}{
		"equal list":          {map[string]any{"tags": []any{"a", "b"}}, true},
		"reordered list":      {map[string]any{"tags": []any{"b", "a"}}, false},
		"shorter list":        {map[string]any{"tags": []any{"a"}}, false},
		"list against string": {map[string]any{"tags": "a"}, false},
		"equal map":           {map[string]any{"size": map[string]any{"w": 2, "h": 3}}, true},
		"map, another value":  {map[string]any{"size": map[string]any{"w": 2, "h": 4}}, false},
		"map, another key":    {map[string]any{"size": map[string]any{"w": 2, "d": 3}}, false},
		"smaller map":         {map[string]any{"size": map[string]any{"w": 2}}, false},
		"string, not number":  {map[string]any{"n": 3}, false},
		"another string":      {map[string]any{"n": "4"}, false},
		"named string":        {map[string]any{"kind": "doc"}, true},
		"no JSON form":        {map[string]any{"n": make(chan int)}, false},
		"invalid number":      {map[string]any{"one": json.Number("01")}, false},
		"on an invalid one":   {map[string]any{"bad": 1}, false},
		"absent key":          {map[string]any{"missing": nil}, false},
	} {
		mustLogIf(t, newFilterMatcher(Filter{MetaMatch: tc.want}).matches(c) != tc.match, "%s: match != %v", name, tc.match)
	}
}

func TestAuthFailLimiterShedsUnblockedKeysFirstAtTheCap(t *testing.T) {
	now, lowWater := time.Now(), authFailMaxKeys*9/10
	for _, blocked := range []int{10, authFailMaxKeys} {
		l := &authFailLimiter{states: make(map[string]*authFailState, authFailMaxKeys), lastSweep: now}
		for i := range authFailMaxKeys {
			st := &authFailState{attempts: []time.Time{now}}
			if i < blocked {
				st.blockedUntil = now.Add(time.Hour)
			}
			l.states[fmt.Sprint(i)] = st
		}
		l.recordFailure("newcomer", now)
		kept := 0
		for i := range 10 {
			if b, _ := l.checkBlocked(fmt.Sprint(i), now); b {
				kept++
			}
		}
		mustLogIf(t, len(l.states) != lowWater+1 || l.states["newcomer"] == nil, "%d blocked: %d keys left, want %d", blocked, len(l.states), lowWater+1)
		mustLogIf(t, blocked == 10 && kept != 10, "shed %d blocked keys while unblocked ones remained", 10-kept)
	}
}
