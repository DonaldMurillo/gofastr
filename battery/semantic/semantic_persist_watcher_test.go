package semantic

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"math"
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

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type endlessReader struct{ n, fail int }

func (e *endlessReader) Read(p []byte) (int, error) {
	if e.n >= e.fail {
		return 0, errors.New("read past the cap")
	}
	for i := range p {
		p[i] = 'x'
	}
	e.n += len(p)
	return len(p), nil
}

type sizedInfo struct {
	os.FileInfo
	size int64
}

func (s sizedInfo) Size() int64 { return s.size }

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	mustNoErrf(t, os.WriteFile(path, []byte(content), 0o600), "write %s", path)
}

func captureSlog(t *testing.T) *syncBuffer {
	t.Helper()
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func mustOpenRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r := must(os.OpenRoot(dir))(t)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func walSize(t *testing.T, dir string) int64 {
	t.Helper()
	return must(os.Stat(filepath.Join(dir, "store.wal")))(t).Size()
}

func writeEdgeSnapshot(t *testing.T, header snapshotHeader, chunks ...Chunk) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot")
	f := must(os.Create(path))(t)
	enc := gob.NewEncoder(f)
	mustNoErr(t, enc.Encode(header))
	for _, c := range chunks {
		mustNoErr(t, enc.Encode(c))
	}
	mustNoErr(t, f.Close())
	return path
}

func writeTornWAL(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "store.wal")
	w := must(openWAL(path))(t)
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
		if err := dec.Decode(&e); errors.Is(err, io.EOF) {
			return ends
		} else {
			mustNoErrf(t, err, "decode wal record %d", len(ends))
		}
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

func assertSnapModelMismatch(t *testing.T, loadDim int, loadModel string) {
	t.Helper()
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir}))(t)
	addDocs(t, idx, doc("a", "alpha"))
	mustNoErr(t, idx.Snapshot())
	mustNoErr(t, idx.Close())
	_, ok := errors.AsType[*ModelMismatchError](NewFlatStore(loadDim, loadModel).LoadSnapshot(filepath.Join(dir, "store.snap")))
	mustIf(t, !ok, "want *ModelMismatchError for (%d, %q)", loadDim, loadModel)
}

func TestSnapshotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 1 << 20}))(t)
	addDocs(t, idx, doc("a", "alpha"), doc("b", "bravo charlie"), doc("c", "delta echo foxtrot golf"))
	snap := filepath.Join(dir, "store.snap")
	_, err := os.Stat(snap)
	mustIf(t, !errors.Is(err, os.ErrNotExist), "unexpected snapshot: %v", err)
	mustNoErr(t, idx.Snapshot())
	_, err = os.Stat(snap)
	mustNoErr(t, err)
	mustIf(t, walSize(t, dir) != 0, "WAL size = %d", walSize(t, dir))
	crash(idx)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustIf(t, idx2.Stats().Docs != 3, "Docs = %d", idx2.Stats().Docs)
	hits := mustQueryHits(t, idx2, Query{Text: "bravo", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "b", "hits = %+v", hits)
}

func TestWALReplayRecoversUnsnapshottedWrites(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 1 << 20}))(t)
	addDocs(t, idx, doc("x", "needle in haystack"), doc("y", "irrelevant document"))
	crash(idx)
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "unexpected snapshot: %v", err)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	hits := mustQueryHits(t, idx2, Query{Text: "needle haystack", K: 1})
	mustIf(t, idx2.Stats().Docs != 2 || len(hits) == 0 || hits[0].Chunk.DocID != "x", "stats=%+v hits=%+v", idx2.Stats(), hits)
}

func TestAutoSnapshotTruncatesWAL(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir, SnapshotEvery: 2})
	for _, id := range []string{"a", "b", "c", "d"} {
		addDocs(t, idx, doc(id, id))
	}
	mustIf(t, walSize(t, dir) > 4096, "WAL size = %d", walSize(t, dir))
}

func TestLoadSnapshotRefusesModelMismatch(t *testing.T) {
	assertSnapModelMismatch(t, 128, "stub-fnv-bow")
}

func TestLoadSnapshotRefusesAnotherModelOfTheSameDim(t *testing.T) {
	assertSnapModelMismatch(t, 64, "another-model")
}

func TestNestedMetadataPersists(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir}))(t)
	addDocs(t, idx, Document{ID: "d", Text: "alpha", Metadata: map[string]any{"cfg": map[string]any{"x": 1}, "tags": []any{"a", "b"}}})
	mustNoErr(t, idx.Close())

	hits := mustQueryHits(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir}), Query{Text: "alpha", K: 1})
	mustIf(t, len(hits) != 1, "hits = %v", hits)
	cfg, ok := hits[0].Chunk.Metadata["cfg"].(map[string]any)
	mustIf(t, !ok || cfg["x"] != 1, "meta = %#v", hits[0].Chunk.Metadata)
}

func TestFailedReplaceKeepsOldDoc(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: dir}))(t)
	addDocs(t, idx, doc("d", "alpha"))
	mustFail(t, idx.Add(bg, Document{ID: "d", Text: "beta", Metadata: map[string]any{"v": unencodableMeta{A: 1}}}), "unencodable meta succeeded")
	mustIf(t, idx.Stats().Chunks != 1, "chunks = %d", idx.Stats().Chunks)
	mustNoErr(t, idx.Close())
	hits := mustQueryHits(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir}), Query{Text: "alpha", K: 1})
	mustIf(t, len(hits) != 1 || hits[0].Chunk.Text != "alpha", "hits = %v", hits)
}

func TestWALReplayRefusesOtherModel(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(64), "model-a"}, Path: dir}))(t)
	addDocs(t, idx, doc("d", "alpha"))
	crash(idx)
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, !errors.Is(err, os.ErrNotExist), "snapshot exists: %v", err)
	_, err = Open(Options{Embedder: renamedEmbedder{NewStubEmbedder(64), "model-b"}, Path: dir})
	_, ok := errors.AsType[*ModelMismatchError](err)
	mustIf(t, !ok, "err = %v, want *ModelMismatchError", err)
}

func TestSnapshotVsConcurrentAddKeepsWrite(t *testing.T) {
	dir, emb := t.TempDir(), NewStubEmbedder(64)
	store := &snapDelayFlatStore{FlatStore: NewFlatStore(emb.Dim(), emb.Name()), copied: make(chan struct{}), delay: 50 * time.Millisecond}
	idx := must(Open(Options{Embedder: emb, Path: dir, Store: store}))(t)
	addDocs(t, idx, doc("seed", "seed content"))
	snapErr := make(chan error, 1)
	go func() { snapErr <- idx.Snapshot() }()
	<-store.copied
	addDocs(t, idx, doc("racy", "racy must survive"))
	mustNoErr(t, <-snapErr)
	crash(idx)

	idx2 := openTestIndex(t, Options{Embedder: NewStubEmbedder(64), Path: dir})
	mustIf(t, !slices.Contains(hitDocIDs(mustQueryHits(t, idx2, Query{Text: "racy", K: 10})), "racy"), "concurrent write lost")
}

func TestCloseConcurrentWithMutationsNoRace(t *testing.T) {
	for range 5 {
		idx := must(Open(Options{Embedder: NewStubEmbedder(64), Path: t.TempDir()}))(t)
		var wg sync.WaitGroup
		for g := range 4 {
			wg.Go(func() {
				for j := range 30 {
					_ = idx.Add(bg, doc(fmt.Sprintf("g%d-%d", g, j), "t"))
				}
			})
		}
		time.Sleep(2 * time.Millisecond)
		_ = idx.Close()
		wg.Wait()
	}
}

func TestConcurrentReplaceKeepsOneVersion(t *testing.T) {
	emb, entered := NewStubEmbedder(64), make(chan struct{})
	var once sync.Once
	fs := NewFlatStore(emb.Dim(), emb.Name())
	store := &hookStore{FlatStore: fs, onRemoveDoc: func(ctx context.Context, id string) error {
		once.Do(func() { close(entered) })
		time.Sleep(20 * time.Millisecond)
		return fs.RemoveDoc(ctx, id)
	}}
	idx := openTestIndex(t, Options{Embedder: emb, Store: store, Chunker: NewFixedWindow(4, 0)})
	errs := make(chan error, 2)
	go func() { errs <- idx.Add(bg, doc("x", "other"), doc("d", "aaaa")) }()
	<-entered
	go func() { errs <- idx.Add(bg, doc("d", "bbbbbbbbbbbb")) }()
	mustNoErr(t, <-errs)
	mustNoErr(t, <-errs)

	var texts []string
	for _, id := range must(store.ChunkIDsForDoc("d"))(t) {
		c, _ := store.ChunkByID(id)
		texts = append(texts, c.Text)
	}
	got := strings.Join(texts, "")
	mustIf(t, got != "aaaa" && got != "bbbbbbbbbbbb", "mixed versions: %q", texts)
}

func TestSnapshotRejectsNegativeCountWithoutPanic(t *testing.T) {
	defer func() { mustLogIf(t, recover() != nil, "panicked") }()
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: -1})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "negative count accepted")
}

func TestSnapshotRejectsTruncatedChunkList(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 2}, Chunk{ID: "one", Vec: []float32{1, 0}})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "truncated chunk list accepted")
}

func TestFailedSnapshotLoadDoesNotAdoptDimension(t *testing.T) {
	s := NewFlatStore(0, "model")
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 1})
	f := must(os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600))(t)
	_, _ = f.Write([]byte("not a gob chunk"))
	_ = f.Close()
	mustFail(t, s.LoadSnapshot(path), "malformed chunk accepted")
	mustIf(t, s.Stats().Dim != 0, "Dim = %d", s.Stats().Dim)
}

func TestSnapshotRejectsVectorDimensionMismatch(t *testing.T) {
	path := writeEdgeSnapshot(t, snapshotHeader{Version: snapshotVersion, Model: "model", Dim: 2, ChunkCount: 1}, Chunk{ID: "one", Vec: []float32{1}})
	mustFail(t, NewFlatStore(2, "model").LoadSnapshot(path), "dim mismatch loaded")
}

func TestRemoveDocReleasesBackingReferences(t *testing.T) {
	s := NewFlatStore(2, "model")
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "private", DocID: "doc", Text: "private content", Vec: []float32{1, 0}}}))
	mustNoErr(t, s.RemoveDoc(bg, "doc"))
	for _, c := range s.chunks[:cap(s.chunks)] {
		mustIf(t, c.ID != "" || c.Text != "" || c.Vec != nil, "backing array retained deleted doc")
	}
}

func TestSnapshotConcurrentWritersUseSeparateTemps(t *testing.T) {
	s := NewFlatStore(2, "model")
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "doc", DocID: "doc", Text: strings.Repeat("x", 10000), Vec: []float32{1, 0}}}))
	path, errs := filepath.Join(t.TempDir(), "snapshot"), make(chan error, 16)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { errs <- s.Snapshot(path) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		mustLogIf(t, err != nil, "concurrent snapshot failed: %v", err)
	}
	mustNoErr(t, s.LoadSnapshot(path))
}

func TestIndexBadEmbeddingPreservesPriorDocument(t *testing.T) {
	calls := 0
	emb := fnEmbedder{name: "changing", dim: 2, fn: func(context.Context, []string) ([][]float32, error) {
		calls++
		if calls == 1 {
			return [][]float32{{1, 0}}, nil
		}
		return [][]float32{{1}}, nil
	}}
	idx := openTestIndex(t, Options{Embedder: emb})
	addDocs(t, idx, doc("doc", "original"))
	mustFail(t, idx.Add(bg, doc("doc", "replacement")), "bad embedding accepted")
	mustIf(t, idx.Stats().Chunks != 1, "original erased")
}

func TestEmptyDocumentReplacesPriorContent(t *testing.T) {
	idx := openStubIndex(t, 2, doc("doc", "original"))
	addDocs(t, idx, doc("doc", ""))
	mustIf(t, idx.Stats().Chunks != 0, "old content still indexed")
}

func TestRepeatedCrashReplayDoesNotDuplicateGobTypes(t *testing.T) {
	dir := t.TempDir()
	for i := range 3 {
		idx := must(Open(Options{Embedder: NewStubEmbedder(2), Path: dir}))(t)
		addDocs(t, idx, doc(strings.Repeat("x", i+1), "content"))
		crash(idx)
	}
}

func TestZeroSnapshotEveryUsesDefault(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	for range 500 {
		addDocs(t, idx, doc("doc", "content"))
	}
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustNoErr(t, err)
}

func TestWALReplayRemovesKeywordEntries(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(2), Keyword: NewMemoryKeyword(), Path: dir}))(t)
	addDocs(t, idx, doc("doc", "unique needle"))
	mustNoErr(t, idx.Remove(bg, "doc"))
	crash(idx)
	kw := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Keyword: kw, Path: dir})
	mustIf(t, keywordHits(t, kw, "needle") != 0, "deleted doc survived replay")
}

func TestWALReplayRecoversTornLastRecord(t *testing.T) {
	dir := t.TempDir()
	writeTornWAL(t, dir)
	mustIf(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir}).Stats().Docs != 1, "durable prefix lost")
}

func TestWALAppendAfterTornTail(t *testing.T) {
	dir := t.TempDir()
	writeTornWAL(t, dir)
	idx := must(Open(Options{Embedder: NewStubEmbedder(2), Path: dir}))(t)
	addDocs(t, idx, doc("three", "third"))
	crash(idx)
	docs := hitDocIDs(mustQueryHits(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir}), Query{Text: "third", K: 10}))
	slices.Sort(docs)
	mustIf(t, !slices.Equal(docs, []string{"one", "three"}), "docs = %v", docs)
}

func openFDCount(t *testing.T, targetPath string) int {
	t.Helper()
	n := 0
	for _, entry := range must(os.ReadDir("/proc/self/fd"))(t) {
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
	w := must(openWAL(path))(t)
	mustNoErr(t, w.append(walEntry{Op: "unknown"}))
	_ = w.close()
	before := openFDCount(t, path)
	for range 3 {
		_, err := Open(Options{Embedder: NewStubEmbedder(2), Path: dir})
		mustFail(t, err, "unknown WAL op accepted")
	}
	mustIf(t, openFDCount(t, path) != before, "leaked WAL descriptors")
}

func TestSnapshotSyncsDirBeforeWALCut(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, SnapshotEvery: 1 << 20})
	addDocs(t, idx, doc("d", "diary"))

	prev := syncDir
	t.Cleanup(func() { syncDir = prev })
	var synced []string
	var walAtSync int64
	syncDir = func(d string) error {
		synced, walAtSync = append(synced, d), walSize(t, dir)
		return errors.New("disk gone")
	}
	mustFail(t, idx.Snapshot(), "Snapshot succeeded over failed syncDir")
	mustIf(t, !slices.Equal(synced, []string{dir}) || walAtSync == 0 || walSize(t, dir) == 0, "synced=%q at=%d after=%d", synced, walAtSync, walSize(t, dir))

	syncDir = func(d string) error { walAtSync = walSize(t, dir); return prev(d) }
	mustNoErr(t, idx.Snapshot())
	mustIf(t, walAtSync == 0 || walSize(t, dir) != 0, "at=%d after=%d", walAtSync, walSize(t, dir))
}

func TestWALReplaysLegacyRecords(t *testing.T) {
	dir := t.TempDir()
	w := must(openWAL(filepath.Join(dir, "store.wal")))(t)
	mk := func(id, text string) []Chunk {
		return []Chunk{{ID: id + "#0", DocID: id, Text: text, Vec: []float32{1, 0}}}
	}
	for _, e := range []walEntry{
		{Op: walOpAdd, Chunks: mk("d", "old text")},
		{Op: walOpAdd, Chunks: mk("gone", "removed text")},
		{Op: walOpRemove, DocID: "d"},
		{Op: walOpAdd, Chunks: mk("d", "new text")},
		{Op: walOpRemove, DocID: "gone"},
	} {
		mustNoErr(t, w.append(e))
	}
	_ = w.close()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(2), Path: dir})
	mustIf(t, docText(t, idx, "d") != "new text" || docText(t, idx, "gone") != "", "d=%q gone=%q", docText(t, idx, "d"), docText(t, idx, "gone"))
}

func TestWALReplaceSurvivesCrashPoints(t *testing.T) {
	const v1, v2 = "first version alpha", "second version bravo"
	emb, dir := NewStubEmbedder(16), t.TempDir()
	idx := must(Open(Options{Embedder: emb, Path: dir}))(t)
	addDocs(t, idx, doc("d", v1))
	addDocs(t, idx, doc("d", v2))
	_, err := os.Stat(filepath.Join(dir, "store.snap"))
	mustIf(t, err == nil, "unexpected mid-test snapshot")
	wal := must(os.ReadFile(filepath.Join(dir, "store.wal")))(t)
	_ = idx.Close()

	ends, stored := walRecordEnds(t, wal), false
	for k, end := range ends {
		crashDir := t.TempDir()
		mustNoErr(t, os.WriteFile(filepath.Join(crashDir, "store.wal"), wal[:end], 0o600))
		re := must(Open(Options{Embedder: emb, Path: crashDir}))(t)
		got := docText(t, re, "d")
		_ = re.Close()
		if got == v1 || got == v2 {
			stored = true
		} else {
			mustIf(t, got != "" || stored, "after %d/%d: doc d = %q", k+1, len(ends), got)
		}
	}
	mustIf(t, !stored, "no crash point reopened with doc")
}

func runFailedWALAppendArm(t *testing.T, arm string, inject func(*wal)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.wal")
	w := must(openWAL(path))(t)
	defer func() { _ = w.close() }()
	rec := func(d string) walEntry {
		return walEntry{Op: walOpReplace, DocIDs: []string{d}, Chunks: []Chunk{{ID: d + "#0", DocID: d, Text: d, Vec: []float32{1, 0}}}}
	}
	mustNoErr(t, w.append(rec("a")))
	st, _ := os.Stat(path)
	inject(w)
	mustFail(t, w.append(rec("b")), arm+": failed append succeeded")
	w.writeFn, w.syncFn = nil, nil
	now, _ := os.Stat(path)
	mustLogIf(t, now.Size() != st.Size(), "%s: size %d != %d", arm, now.Size(), st.Size())
	mustLogIf(t, w.append(rec("c")) == nil, "%s: append on broken stream succeeded", arm)
	mustNoErr(t, w.truncate())
	mustNoErr(t, w.append(rec("d")))
	var got []string
	mustNoErr(t, w.replay(func(e walEntry) error { got = append(got, e.DocIDs...); return nil }))
	mustLogIf(t, !slices.Equal(got, []string{"d"}), "%s: replay = %v", arm, got)
}

func TestWALFailedAppendCutsAndStops(t *testing.T) {
	runFailedWALAppendArm(t, "torn write", func(w *wal) {
		w.writeFn = func(f *os.File, p []byte) (int, error) { n, _ := f.Write(p[:len(p)/2]); return n, syscall.ENOSPC }
	})
	runFailedWALAppendArm(t, "failed sync", func(w *wal) { w.syncFn = func(*os.File) error { return syscall.EIO } })
}

func TestWALTornAppendKeepsRestart(t *testing.T) {
	dir := t.TempDir()
	openWALIdx := func() Index {
		return must(Open(Options{Embedder: NewStubEmbedder(8), Path: dir, SnapshotEvery: 1000}))(t)
	}
	idx, failed := openWALIdx(), false
	addDocs(t, idx, doc("a", "alpha version"))
	idx.(*index).wal.writeFn = func(f *os.File, p []byte) (int, error) {
		if failed {
			return f.Write(p)
		}
		failed = true
		n, _ := f.Write(p[:len(p)/2])
		return n, syscall.ENOSPC
	}
	mustFail(t, idx.Add(bg, doc("b", "bravo version")), "refused append succeeded")
	addDocs(t, idx, doc("c", "charlie version"))
	crash(idx)

	idx = openWALIdx()
	defer func() { _ = idx.Close() }()
	for id, want := range map[string]string{"a": "alpha version", "b": "", "c": "charlie version"} {
		mustLogIf(t, docText(t, idx, id) != want, "doc %s = %q, want %q", id, docText(t, idx, id), want)
	}
}

// --- Watcher tests ---

func TestWatcherIndexesAndRemoves(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), "package a; func Hello() {}")
	readme := filepath.Join(dir, "readme.md")
	mustWrite(t, readme, "# Project\nHello world")
	mustWrite(t, filepath.Join(dir, "junk.bin"), "binary garbage")
	mustNoErr(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755))
	mustWrite(t, filepath.Join(dir, "node_modules", "skip.md"), "do not index")

	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{IncludeExts: []string{".go", ".md"}, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d", idx.Stats().Docs)

	mustNoErr(t, os.Remove(filepath.Join(dir, "a.go")))
	future := time.Now().Add(2 * time.Second)
	mustWrite(t, readme, "# Project\nUpdated content")
	_ = os.Chtimes(readme, future, future)

	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 1 || len(mustQueryHits(t, idx, Query{Text: "Updated content", K: 1})) == 0, "rescan failed")
}

func TestWatcherMetadataFuncPanicIndexesWithNilMetadata(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.go")
	mustWrite(t, file, "package a; func Hello() {}")
	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{IncludeExts: []string{".go"}, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(bg, dir))
	hits := mustQueryHits(t, idx, Query{Text: "Hello", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.Metadata["kind"] != "code", "control hits = %+v", hits)

	buf := captureSlog(t)
	w.opts.MetadataFunc = func(string) map[string]any { panic("metadata boom") }
	future := time.Now().Add(2 * time.Second)
	mustWrite(t, file, "package a; func HelloAgain() {}")
	_ = os.Chtimes(file, future, future)
	mustNoErr(t, w.ScanOnce(bg, dir))
	hits = mustQueryHits(t, idx, Query{Text: "HelloAgain", K: 1})
	mustIf(t, idx.Stats().Docs != 1 || len(hits) == 0 || hits[0].Chunk.Metadata != nil || !strings.Contains(buf.String(), "metadata boom"),
		"docs=%d hits=%+v log=%q", idx.Stats().Docs, hits, buf.String())
}

func TestWatcherRunCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x.go"), "package x")
	w := NewWatcher(openStubIndex(t, 32), WatchOptions{IncludeExts: []string{".go"}, PollInterval: 50 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx, dir) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		mustIf(t, err != context.Canceled, "Run err = %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("watcher hung")
	}
}

func TestReadLimitedAtMaxInt64ReadsTheFile(t *testing.T) {
	data, skip, err := readLimited(strings.NewReader("hello"), math.MaxInt64)
	mustIf(t, err != nil || skip || string(data) != "hello", "got %q %v %v", data, skip, err)
	_, over, _ := readLimited(strings.NewReader("hello"), 4)
	mustIf(t, !over, "overflow not reported")
}

func TestPollIntervalDocMatchesDefaults(t *testing.T) {
	source := must(parser.ParseFile(token.NewFileSet(), "watcher.go", nil, parser.ParseComments))(t)
	var comment string
	ast.Inspect(source, func(node ast.Node) bool {
		if f, ok := node.(*ast.Field); ok && len(f.Names) == 1 && f.Names[0].Name == "PollInterval" {
			comment = f.Doc.Text()
		}
		return true
	})
	mustIf(t, strings.Contains(comment, "<= 0") || !strings.Contains(comment, "negative") || !strings.Contains(comment, "0") || !strings.Contains(comment, "2 seconds"),
		"bad PollInterval doc:\n%s", comment)
	for _, iv := range []time.Duration{0, -1, -time.Second, 37 * time.Millisecond} {
		want := iv
		if want == 0 {
			want = 2 * time.Second
		}
		mustIf(t, NewWatcher(nil, WatchOptions{PollInterval: iv}).opts.PollInterval != want, "iv=%s", iv)
	}
}

func runRacedWatcherCase(t *testing.T, mutate func(*testing.T, string)) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "doc.md")
	mustWrite(t, path, "small")
	info := must(os.Stat(path))(t)
	idx := openStubIndex(t, 64, Document{ID: pathDocID(path), Source: path, Text: "stale-old-text"})
	mutate(t, path)
	w := NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1})
	mustNoErr(t, w.upsert(bg, mustOpenRoot(t, dir), "doc.md", path, info))
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d", idx.Stats().Docs)
}

func TestFreshWatcherDropsRacedFile(t *testing.T) {
	for name, mutate := range map[string]func(*testing.T, string){
		"deleted": func(t *testing.T, p string) { mustNoErr(t, os.Remove(p)) },
		"grown":   func(t *testing.T, p string) { mustWrite(t, p, strings.Repeat("x", 4096)) },
	} {
		t.Run(name, func(t *testing.T) { runRacedWatcherCase(t, mutate) })
	}
}

func TestReadCappedRefusesLinkOut(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret.md"), "outside-secret-token")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(dir, "leak.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	data, skip, err := NewWatcher(nil, WatchOptions{PollInterval: -1}).readCapped(mustOpenRoot(t, dir), "leak.md")
	mustIf(t, err != nil || !skip || strings.Contains(string(data), "outside-secret-token"), "data=%q skip=%v err=%v", data, skip, err)
}

func TestReadLimitedStopsPastTheCap(t *testing.T) {
	const limit = 1024
	src := &endlessReader{fail: 4 * limit}
	data, skip, err := readLimited(src, limit)
	mustIf(t, err != nil || !skip || data != nil || src.n > limit+1, "n=%d skip=%v err=%v", src.n, skip, err)
}

func TestScanOnceAcceptsFileRoot(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "README.md")
	mustWrite(t, file, "readme body")
	mustWrite(t, filepath.Join(dir, "other.md"), "not named")
	idx := openStubIndex(t, 64)
	mustNoErr(t, NewWatcher(idx, WatchOptions{PollInterval: -1}).ScanOnce(bg, file))
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d", idx.Stats().Docs)
}

func TestUnderRootRefusesSiblingPrefix(t *testing.T) {
	root := filepath.FromSlash("/srv/docs")
	for p, want := range map[string]bool{
		"/srv/docs/a.md": true, "/srv/docs/sub/b.md": true,
		"/srv/docs-old/a.md": false, "/srv/docsx": false,
		"/srv/a.md": false, "/srv/docs/../etc/a.md": false,
	} {
		mustLogIf(t, underAnyRoot(filepath.Clean(filepath.FromSlash(p)), []string{root}) != want, "p=%q", p)
	}
}

func TestWatcherRestartDropsDeletedFiles(t *testing.T) {
	abs := func(p string) string { return must(filepath.Abs(p))(t) }
	root, other, data := abs(t.TempDir()), abs(t.TempDir()), t.TempDir()
	aPath, bPath := filepath.Join(root, "a.md"), filepath.Join(other, "b.md")
	mustWrite(t, aPath, "needle")
	mustWrite(t, bPath, "needle")
	emb := NewStubEmbedder(16)
	scan := func(idx Index, roots ...string) {
		mustNoErr(t, NewWatcher(idx, WatchOptions{PollInterval: -1}).ScanOnce(bg, roots...))
	}

	idx := must(Open(Options{Embedder: emb, Path: data}))(t)
	scan(idx, root)
	scan(idx, other)
	addDocs(t, idx, Document{ID: "manual", Source: filepath.Join(root, "manual.md"), Text: "needle"})
	mustNoErr(t, idx.Close())

	mustNoErr(t, os.Remove(aPath))
	mustNoErr(t, os.Remove(bPath))
	idx = openTestIndex(t, Options{Embedder: emb, Path: data})
	scan(idx, root)

	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "needle", K: 10}))
	mustIf(t, slices.Contains(docs, pathDocID(aPath)) || !slices.Contains(docs, pathDocID(bPath)) || !slices.Contains(docs, "manual"), "docs = %v", docs)
}

func hasWarningLine(logs, s1, s2, s3 string) bool {
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, s1) && strings.Contains(line, s2) && strings.Contains(line, s3) {
			return true
		}
	}
	return false
}

func TestWatcherSkipsUnchunkableFile(t *testing.T) {
	logs, dir := captureSlog(t), t.TempDir()
	for name, body := range map[string]string{"a.md": "first file", "b.md": "caf\xe9 in latin-1", "c.md": "third file", "d.md": "a\x00b"} {
		mustWrite(t, filepath.Join(dir, name), body)
	}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: NewFlatStore(4, "stub-4")})
	w := NewWatcher(idx, WatchOptions{})
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 2, "Docs = %d", idx.Stats().Docs)
	for _, name := range []string{"b.md", "d.md"} {
		mustIf(t, !hasWarningLine(logs.String(), filepath.Join(dir, name), "skipped a file with invalid document text", "document text must be valid UTF-8"), "missing warning for %s", name)
	}
	mustWrite(t, filepath.Join(dir, "a.md"), "now \xff broken")
	future := time.Now().Add(time.Hour)
	mustNoErr(t, os.Chtimes(filepath.Join(dir, "a.md"), future, future))
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d", idx.Stats().Docs)
}

func TestWatcherSkipsSymlinkTargets(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret.md"), "outside-secret-token")
	mustWrite(t, filepath.Join(root, "ok.md"), "inside content")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "leak.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if runtime.GOOS != "windows" {
		mustNoErr(t, os.Symlink("/dev/zero", filepath.Join(root, "zero.md")))
	}
	idx := openStubIndex(t, 64)
	mustNoErr(t, NewWatcher(idx, WatchOptions{IncludeExts: []string{".md"}, PollInterval: -1}).ScanOnce(bg, root))
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d", idx.Stats().Docs)
	for _, h := range mustQueryHits(t, idx, Query{Text: "outside-secret-token", K: 5}) {
		mustIf(t, strings.Contains(h.Chunk.Text, "outside-secret-token"), "symlink indexed: %+v", h)
	}
}

func TestWatcherReadCapsAtMaxFileSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grew.md")
	mustWrite(t, path, "small")
	info := must(os.Stat(path))(t)
	mustWrite(t, path, strings.Repeat("x", 4096))
	idx := openStubIndex(t, 64)
	mustNoErr(t, NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1}).upsert(bg, mustOpenRoot(t, dir), "grew.md", path, info))
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d", idx.Stats().Docs)
}

func TestWatcherDropsFileGrownPastMax(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grew.md")
	mustWrite(t, path, "small-old-text")
	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(bg, dir))
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d", idx.Stats().Docs)
	info := must(os.Stat(path))(t)
	mustWrite(t, path, strings.Repeat("x", 4096))
	mustNoErr(t, w.upsert(bg, mustOpenRoot(t, dir), "grew.md", path, sizedInfo{FileInfo: info, size: 20}))
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d", idx.Stats().Docs)
}
