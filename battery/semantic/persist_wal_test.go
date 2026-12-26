package semantic

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type unencodableMeta struct{ A int }

type renamedEmbedder struct {
	*StubEmbedder
	name string
}

func (e renamedEmbedder) Name() string { return e.name }

type snapDelayFlatStore struct {
	*FlatStore
	copied chan struct{}
	delay  time.Duration
	once   sync.Once
}

func (s *snapDelayFlatStore) Snapshot(path string) error {
	if err := s.FlatStore.Snapshot(path); err != nil {
		return err
	}
	s.once.Do(func() { close(s.copied) })
	time.Sleep(s.delay)
	return nil
}

func (s *snapDelayFlatStore) LoadSnapshot(path string) error { return s.FlatStore.LoadSnapshot(path) }

type slowRemoveStore struct {
	*FlatStore
	entered chan struct{}
	once    sync.Once
}

func (s *slowRemoveStore) RemoveDoc(ctx context.Context, docID string) error {
	s.once.Do(func() { close(s.entered) })
	time.Sleep(20 * time.Millisecond)
	return s.FlatStore.RemoveDoc(ctx, docID)
}

type edgeChangingEmbedder struct{ calls int }

func (*edgeChangingEmbedder) Dim() int     { return 2 }
func (*edgeChangingEmbedder) Name() string { return "changing" }
func (e *edgeChangingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	e.calls++
	if e.calls == 1 {
		return [][]float32{{1, 0}}, nil
	}
	return [][]float32{{1}}, nil
}

func walSize(t *testing.T, dir string) int64 {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, "store.wal"))
	mustNoErr(t, err)
	return fi.Size()
}

func writeEdgeSnapshot(t *testing.T, header snapshotHeader, chunks ...Chunk) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot")
	f, err := os.Create(path)
	mustNoErr(t, err)
	enc := gob.NewEncoder(f)
	mustNoErr(t, enc.Encode(header))
	for _, chunk := range chunks {
		mustNoErr(t, enc.Encode(chunk))
	}
	mustNoErr(t, f.Close())
	return path
}

func writeTornWAL(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "store.wal")
	w, err := openWAL(path)
	mustNoErr(t, err)
	mustNoErr(t, w.append(walEntry{Op: walOpAdd, Chunks: []Chunk{{ID: "one", DocID: "one", Text: "first", Vec: []float32{1, 0}}}}))
	first, _ := w.f.Stat()
	mustNoErr(t, w.append(walEntry{Op: walOpAdd, Chunks: []Chunk{{ID: "two", DocID: "two", Text: strings.Repeat("x", 100), Vec: []float32{1, 0}}}}))
	second, _ := w.f.Stat()
	_ = w.close()
	mustNoErr(t, os.Truncate(path, first.Size()+(second.Size()-first.Size())/2))
}

func walRecordEnds(t *testing.T, wal []byte) []int {
	t.Helper()
	r := bytes.NewReader(wal)
	dec := gob.NewDecoder(r)
	var ends []int
	for {
		var e walEntry
		err := dec.Decode(&e)
		if errors.Is(err, io.EOF) {
			return ends
		}
		mustNoErrf(t, err, "decode wal record %d", len(ends))
		ends = append(ends, len(wal)-r.Len())
	}
}

func docText(t *testing.T, idx Index, docID string) string {
	t.Helper()
	var parts []string
	for _, h := range mustQueryHits(t, idx, Query{Text: "version", K: 50}) {
		if h.Chunk.DocID == docID {
			parts = append(parts, h.Chunk.Text)
		}
	}
	return strings.Join(parts, " ")
}

func TestSnapshotRoundTrip(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 1 << 20})
	mustNoErrf(t, err, "Open")
	mustNoErrf(t, idx.Add(ctx,
		Document{ID: "a", Text: "alpha"},
		Document{ID: "b", Text: "bravo charlie"},
		Document{ID: "c", Text: "delta echo foxtrot golf"},
	), "Add")
	snap := filepath.Join(dir, "store.snap")
	_, err = os.Stat(snap)
	mustIf(t, !errors.Is(err, os.ErrNotExist), "expected no snapshot before Snapshot: stat error = %v", err)
	mustNoErrf(t, idx.Snapshot(), "Snapshot")
	_, err = os.Stat(snap)
	mustNoErrf(t, err, "snapshot file missing")
	mustIf(t, walSize(t, dir) != 0, "WAL size after Snapshot = %d, want 0", walSize(t, dir))
	crash(idx)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustIf(t, idx2.Stats().Docs != 3, "after reopen Docs = %d, want 3", idx2.Stats().Docs)
	hits := mustQueryHits(t, idx2, Query{Text: "bravo", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "b", "top hit after reopen = %+v, want doc=b", hits)
}

func TestWALReplayRecoversUnsnapshottedWrites(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 1 << 20})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "x", Text: "needle in haystack"}, Document{ID: "y", Text: "irrelevant document"}))
	crash(idx)
	_, err = os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "expected no snapshot before WAL replay: %v", err)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustIf(t, idx2.Stats().Docs != 2, "after reopen Docs = %d, want 2 (WAL replay)", idx2.Stats().Docs)
	hits := mustQueryHits(t, idx2, Query{Text: "needle haystack", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "x", "WAL-replayed doc not queryable: %+v", hits)
}

func TestAutoSnapshotTruncatesWAL(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 2})
	for _, id := range []string{"a", "b", "c", "d"} {
		mustNoErrf(t, idx.Add(context.Background(), Document{ID: id, Text: id}), "Add %s", id)
	}
	mustIf(t, walSize(t, dir) > 4096, "WAL not truncated by auto-snapshot: %d bytes", walSize(t, dir))
}

func TestLoadSnapshotRefusesModelMismatch(t *testing.T) {
	dir := t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "alpha"}))
	mustNoErr(t, idx.Snapshot())
	mustNoErr(t, idx.Close())
	err = NewFlatStore(128, "stub-fnv-bow").LoadSnapshot(filepath.Join(dir, "store.snap"))
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "err type = %T (%v), want *ModelMismatchError", err, err)
}

func TestNestedMetadataPersists(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	meta := map[string]any{"cfg": map[string]any{"x": 1}, "tags": []any{"a", "b"}}
	mustNoErrf(t, idx.Add(ctx, Document{ID: "d", Text: "alpha", Metadata: meta}), "Add nested metadata")
	mustNoErr(t, idx.Close())

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	hits := mustQueryHits(t, idx2, Query{Text: "alpha", K: 1})
	mustIf(t, len(hits) != 1, "Query after reopen: %v", hits)
	cfg, ok := hits[0].Chunk.Metadata["cfg"].(map[string]any)
	mustIf(t, !ok || cfg["x"] != 1, "metadata after reopen = %#v", hits[0].Chunk.Metadata)
}

func TestFailedReplaceKeepsOldDoc(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: "alpha"}))
	mustFail(t, idx.Add(ctx, Document{ID: "d", Text: "beta", Metadata: map[string]any{"v": unencodableMeta{A: 1}}}), "Add with unencodable metadata succeeded")
	mustIf(t, idx.Stats().Chunks != 1, "chunks after failed replace = %d, want 1", idx.Stats().Chunks)
	mustNoErr(t, idx.Close())

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	hits := mustQueryHits(t, idx2, Query{Text: "alpha", K: 1})
	mustIf(t, len(hits) != 1 || hits[0].Chunk.Text != "alpha", "old doc after reopen: %v", hits)
}

func TestWALReplayRefusesOtherModel(t *testing.T) {
	dir := t.TempDir()
	idx, err := Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(64), "model-a"}, Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "d", Text: "alpha"}))
	crash(idx)
	_, err = os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "snapshot exists before reopen: %v", err)
	_, err = Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(64), "model-b"}, Path: dir})
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "reopen with model-b: err = %v, want *ModelMismatchError", err)
}

func TestLoadSnapshotRefusesAnotherModelOfTheSameDim(t *testing.T) {
	dir := t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "a", Text: "alpha"}))
	mustNoErr(t, idx.Snapshot())
	mustNoErr(t, idx.Close())
	err = NewFlatStore(64, "another-model").LoadSnapshot(filepath.Join(dir, "store.snap"))
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "a snapshot of another model with the same dimension loaded: %v", err)
}

func TestSnapshotVsConcurrentAddKeepsWrite(t *testing.T) {
	ctx, dir, emb := context.Background(), t.TempDir(), NewStubEmbedder(64)
	store := &snapDelayFlatStore{FlatStore: NewFlatStore(emb.Dim(), emb.Name()), copied: make(chan struct{}), delay: 50 * time.Millisecond}
	idx, err := Open(Options{Embedder: emb, Path: dir, Store: store, SnapshotEvery: 0})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "seed", Text: "seed content"}))
	snapErr := make(chan error, 1)
	go func() { snapErr <- idx.Snapshot() }()
	<-store.copied
	mustNoErr(t, idx.Add(ctx, Document{ID: "racy", Text: "racy must survive"}))
	mustNoErr(t, <-snapErr)
	crash(idx)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 0})
	docs := hitDocIDs(mustQueryHits(t, idx2, Query{Text: "racy", K: 10}))
	mustIf(t, !slices.Contains(docs, "racy"), "concurrent write lost across snapshot/WAL truncate")
}

func TestCloseConcurrentWithMutationsNoRace(t *testing.T) {
	ctx := context.Background()
	for range 5 {
		idx, err := Open(Options{Embedder: NewStubEmbedder(64), Path: t.TempDir(), SnapshotEvery: 0})
		mustNoErr(t, err)
		var wg sync.WaitGroup
		for g := range 4 {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for j := range 30 {
					_ = idx.Add(ctx, Document{ID: fmt.Sprintf("g%d-%d", g, j), Text: "t"})
				}
			}(g)
		}
		time.Sleep(2 * time.Millisecond)
		_ = idx.Close()
		wg.Wait()
	}
}

func TestConcurrentReplaceKeepsOneVersion(t *testing.T) {
	ctx, emb := context.Background(), NewStubEmbedder(64)
	store := &slowRemoveStore{FlatStore: NewFlatStore(emb.Dim(), emb.Name()), entered: make(chan struct{})}
	idx := openTestIndex(t, Options{Embedder: emb, Store: store, Chunker: NewFixedWindow(4, 0)})
	errs := make(chan error, 2)
	go func() { errs <- idx.Add(ctx, Document{ID: "x", Text: "other"}, Document{ID: "d", Text: "aaaa"}) }()
	<-store.entered
	go func() { errs <- idx.Add(ctx, Document{ID: "d", Text: "bbbbbbbbbbbb"}) }()
	mustNoErr(t, <-errs)
	mustNoErr(t, <-errs)

	ids, err := store.ChunkIDsForDoc("d")
	mustNoErr(t, err)
	var texts []string
	for _, id := range ids {
		c, _ := store.ChunkByID(id)
		texts = append(texts, c.Text)
	}
	got := strings.Join(texts, "")
	mustIf(t, got != "aaaa" && got != "bbbbbbbbbbbb", "doc d holds chunks %q, a mix of two versions", texts)
}

func TestSnapshotRejectsNegativeCountWithoutPanic(t *testing.T) {
	defer func() { mustLogIf(t, recover() != nil, "negative snapshot count panicked") }()
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: -1})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "negative count accepted")
}

func TestSnapshotRejectsTruncatedChunkList(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 2}, Chunk{ID: "one", Vec: []float32{1, 0}})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "snapshot with missing second chunk accepted")
}

func TestFailedSnapshotLoadDoesNotAdoptDimension(t *testing.T) {
	s := NewFlatStore(0, "model")
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 1})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	mustNoErr(t, err)
	_, _ = f.Write([]byte("not a gob chunk"))
	_ = f.Close()
	mustFail(t, s.LoadSnapshot(path), "malformed chunk accepted")
	mustIf(t, s.Stats().Dim != 0, "failed load changed dimension to %d", s.Stats().Dim)
}

func TestSnapshotRejectsVectorDimensionMismatch(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 1}, Chunk{ID: "one", Vec: []float32{1}})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "snapshot loaded vector that makes Candidates panic")
}

func TestRemoveDocReleasesBackingReferences(t *testing.T) {
	s := NewFlatStore(2, "model")
	mustNoErr(t, s.Add(context.Background(), []Chunk{{ID: "private", DocID: "doc", Text: "private content", Vec: []float32{1, 0}}}))
	mustNoErr(t, s.RemoveDoc(context.Background(), "doc"))
	for _, c := range s.chunks[:cap(s.chunks)] {
		mustIf(t, c.ID != "" || c.Text != "" || c.Vec != nil, "deleted document retained in backing array")
	}
}

func TestSnapshotConcurrentWritersUseSeparateTemps(t *testing.T) {
	s := NewFlatStore(2, "model")
	mustNoErr(t, s.Add(context.Background(), []Chunk{{ID: "doc", DocID: "doc", Text: strings.Repeat("x", 10000), Vec: []float32{1, 0}}}))
	path := filepath.Join(t.TempDir(), "snapshot")
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.Snapshot(path) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		mustLogIf(t, err != nil, "concurrent snapshot failed: %v", err)
	}
	mustNoErrf(t, s.LoadSnapshot(path), "concurrent writers corrupted snapshot")
}

func TestIndexBadEmbeddingPreservesPriorDocument(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: &edgeChangingEmbedder{}})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "doc", Text: "original"}))
	mustFail(t, idx.Add(context.Background(), Document{ID: "doc", Text: "replacement"}), "bad embedding accepted")
	mustIf(t, idx.Stats().Chunks != 1, "failed replacement erased original document")
}

func TestEmptyDocumentReplacesPriorContent(t *testing.T) {
	idx := openStubIndex(t, 2, Document{ID: "doc", Text: "original"})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "doc", Text: ""}))
	mustIf(t, idx.Stats().Chunks != 0, "empty replacement still indexes old content")
}

func TestRepeatedCrashReplayDoesNotDuplicateGobTypes(t *testing.T) {
	dir := t.TempDir()
	for i := range 3 {
		idx, err := Open(Options{Embedder: NewStubEmbedder(2), Path: dir})
		mustNoErrf(t, err, "reopen %d", i)
		mustNoErr(t, idx.Add(context.Background(), Document{ID: strings.Repeat("x", i+1), Text: "content"}))
		crash(idx)
	}
}

func TestZeroSnapshotEveryUsesDefault(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	for range 500 {
		mustNoErr(t, idx.Add(context.Background(), Document{ID: "doc", Text: "content"}))
	}
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustNoErrf(t, err, "zero SnapshotEvery never compacted the WAL")
}

func TestWALReplayRemovesKeywordEntries(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	idx, err := Open(Options{Embedder: NewStubEmbedder(2), Keyword: NewMemoryKeyword(), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "doc", Text: "unique needle"}))
	mustNoErr(t, idx.Remove(ctx, "doc"))
	crash(idx)

	keyword := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Keyword: keyword, Path: dir})
	hits, err := keyword.Search(ctx, "needle", 10)
	mustNoErr(t, err)
	mustIf(t, len(hits) != 0, "deleted document survived in replayed keyword index: %+v", hits)
}

func TestWALReplayRecoversTornLastRecord(t *testing.T) {
	dir := t.TempDir()
	writeTornWAL(t, dir)
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	mustIf(t, idx.Stats().Docs != 1, "durable prefix lost: %+v", idx.Stats())
}

func TestWALAppendAfterTornTail(t *testing.T) {
	dir := t.TempDir()
	writeTornWAL(t, dir)
	idx, err := Open(Options{Embedder: NewStubEmbedder(2), Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "three", Text: "third"}))
	crash(idx)

	idx = openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "third", K: 10}))
	slices.Sort(docs)
	mustIf(t, !slices.Equal(docs, []string{"one", "three"}), "docs after replay = %v, want [one three]", docs)
}

func openFDCount(t *testing.T, targetPath string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	mustNoErr(t, err)
	n := 0
	for _, entry := range entries {
		if target, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); target == targetPath {
			n++
		}
	}
	return n
}

func TestFailedOpenClosesWALFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux descriptor inspection")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "store.wal")
	w, err := openWAL(path)
	mustNoErr(t, err)
	mustNoErr(t, w.append(walEntry{Op: "unknown"}))
	_ = w.close()
	before := openFDCount(t, path)
	for range 3 {
		_, err := Open(Options{Embedder: NewStubEmbedder(2), Path: dir})
		mustFail(t, err, "unknown WAL operation accepted")
	}
	after := openFDCount(t, path)
	mustIf(t, after != before, "failed opens leaked %d WAL descriptors", after-before)
}

func TestSnapshotSyncsDirBeforeWALCut(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, SnapshotEvery: 1 << 20})
	mustNoErr(t, idx.Add(context.Background(), Document{ID: "d", Text: "diary"}))

	prev := syncDir
	t.Cleanup(func() { syncDir = prev })
	var synced []string
	var walAtSync int64
	syncDir = func(d string) error {
		synced = append(synced, d)
		walAtSync = walSize(t, dir)
		return errors.New("disk gone")
	}
	mustFail(t, idx.Snapshot(), "Snapshot reported success over a failed directory sync")
	mustIf(t, len(synced) != 1 || synced[0] != dir, "synced %q, want the index dir once", synced)
	mustIf(t, walAtSync == 0 || walSize(t, dir) == 0, "WAL must stay until sync succeeds: at=%d after=%d", walAtSync, walSize(t, dir))

	syncDir = func(d string) error { walAtSync = walSize(t, dir); return prev(d) }
	mustNoErr(t, idx.Snapshot())
	mustIf(t, walAtSync == 0, "the WAL was truncated before the directory sync")
	mustIf(t, walSize(t, dir) != 0, "WAL size %d after clean snapshot, want 0", walSize(t, dir))
}

func TestWALReplaysLegacyRecords(t *testing.T) {
	dir := t.TempDir()
	w, err := openWAL(filepath.Join(dir, "store.wal"))
	mustNoErr(t, err)
	chunk := func(doc, text string) []Chunk {
		return []Chunk{{ID: doc + "#0", DocID: doc, Text: text, Vec: []float32{1, 0}}}
	}
	for _, e := range []walEntry{
		{Op: walOpAdd, Chunks: chunk("d", "old text")},
		{Op: walOpAdd, Chunks: chunk("gone", "removed text")},
		{Op: walOpRemove, DocID: "d"},
		{Op: walOpAdd, Chunks: chunk("d", "new text")},
		{Op: walOpRemove, DocID: "gone"},
	} {
		mustNoErr(t, w.append(e))
	}
	_ = w.close()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	mustIf(t, docText(t, idx, "d") != "new text", "doc d = %q, want new text", docText(t, idx, "d"))
	mustIf(t, docText(t, idx, "gone") != "", "removed doc replayed as %q", docText(t, idx, "gone"))
}

func TestWALReplaceSurvivesCrashPoints(t *testing.T) {
	const v1, v2 = "first version alpha", "second version bravo"
	ctx, emb, dir := context.Background(), NewStubEmbedder(16), t.TempDir()
	idx, err := Open(Options{Embedder: emb, Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: v1}))
	mustNoErr(t, idx.Add(ctx, Document{ID: "d", Text: v2}))
	_, err = os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, err == nil, "a snapshot was taken mid-test")
	wal, err := os.ReadFile(filepath.Join(dir, "store.wal"))
	mustNoErr(t, err)
	_ = idx.Close()

	ends := walRecordEnds(t, wal)
	stored := false
	for k, end := range ends {
		crashDir := t.TempDir()
		mustNoErr(t, os.WriteFile(filepath.Join(crashDir, "store.wal"), wal[:end], 0o600))
		re, err := Open(Options{Embedder: emb, Path: crashDir})
		mustNoErrf(t, err, "reopen after %d of %d records", k+1, len(ends))
		got := docText(t, re, "d")
		_ = re.Close()
		if got == v1 || got == v2 {
			stored = true
		} else {
			mustIf(t, got != "" || stored, "after %d/%d records, doc d = %q: replace torn", k+1, len(ends), got)
		}
	}
	mustIf(t, !stored, "no crash point reopened with the document")
}

func runFailedWALAppendArm(t *testing.T, arm string, inject func(*wal)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.wal")
	w, err := openWAL(path)
	mustNoErr(t, err)
	defer func() { _ = w.close() }()
	rec := func(doc string) walEntry {
		return walEntry{Op: walOpReplace, DocIDs: []string{doc}, Chunks: []Chunk{{ID: doc + "#0", DocID: doc, Text: doc, Vec: []float32{1, 0}}}}
	}
	mustNoErr(t, w.append(rec("a")))
	st, _ := os.Stat(path)
	inject(w)
	mustFail(t, w.append(rec("b")), arm+": failed append reported success")
	w.writeFn, w.syncFn = nil, nil
	now, _ := os.Stat(path)
	mustLogIf(t, now.Size() != st.Size(), "%s: WAL size %d after failed append, want %d", arm, now.Size(), st.Size())
	mustLogIf(t, w.append(rec("c")) == nil, "%s: append after failure went onto broken stream", arm)
	mustNoErr(t, w.truncate())
	mustNoErrf(t, w.append(rec("d")), "%s: truncate did not restart WAL", arm)
	var got []string
	mustNoErrf(t, w.replay(func(e walEntry) error { got = append(got, e.DocIDs...); return nil }), "%s: replay", arm)
	mustLogIf(t, !slices.Equal(got, []string{"d"}), "%s: replay holds %v, want [d]", arm, got)
}

func TestWALFailedAppendCutsAndStops(t *testing.T) {
	runFailedWALAppendArm(t, "torn write", func(w *wal) {
		w.writeFn = func(f *os.File, p []byte) (int, error) { n, _ := f.Write(p[:len(p)/2]); return n, syscall.ENOSPC }
	})
	runFailedWALAppendArm(t, "failed sync", func(w *wal) {
		w.syncFn = func(*os.File) error { return syscall.EIO }
	})
}

func TestWALTornAppendKeepsRestart(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	openAt := func() Index {
		idx, err := Open(Options{Embedder: NewStubEmbedder(8), Path: dir, SnapshotEvery: 1000})
		mustNoErrf(t, err, "open")
		return idx
	}
	idx := openAt()
	mustNoErr(t, idx.Add(ctx, Document{ID: "a", Text: "alpha version"}))
	failed := false
	idx.(*index).wal.writeFn = func(f *os.File, p []byte) (int, error) {
		if failed {
			return f.Write(p)
		}
		failed = true
		n, _ := f.Write(p[:len(p)/2])
		return n, syscall.ENOSPC
	}
	mustFail(t, idx.Add(ctx, Document{ID: "b", Text: "bravo version"}), "an append the disk refused reported success")
	mustNoErrf(t, idx.Add(ctx, Document{ID: "c", Text: "charlie version"}), "writing did not resume once the disk did")
	crash(idx)

	idx = openAt()
	defer func() { _ = idx.Close() }()
	for doc, want := range map[string]string{"a": "alpha version", "b": "", "c": "charlie version"} {
		mustLogIf(t, docText(t, idx, doc) != want, "after restart doc %s = %q, want %q", doc, docText(t, idx, doc), want)
	}
}
