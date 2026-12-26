package semantic

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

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
	r, err := os.OpenRoot(dir)
	mustNoErr(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestWatcherIndexesAndRemoves(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.go"), "package a; func Hello() {}")
	mustWrite(t, filepath.Join(dir, "readme.md"), "# Project\nHello world")
	mustWrite(t, filepath.Join(dir, "junk.bin"), "binary garbage")
	mustNoErr(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755))
	mustWrite(t, filepath.Join(dir, "node_modules", "skip.md"), "do not index")

	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{IncludeExts: []string{".go", ".md"}, PollInterval: -1})
	mustNoErrf(t, w.ScanOnce(ctx, dir), "ScanOnce")
	mustIf(t, idx.Stats().Docs != 2, "after initial scan Docs = %d, want 2", idx.Stats().Docs)

	mustNoErr(t, os.Remove(filepath.Join(dir, "a.go")))
	future := time.Now().Add(2 * time.Second)
	readme := filepath.Join(dir, "readme.md")
	mustWrite(t, readme, "# Project\nUpdated content")
	_ = os.Chtimes(readme, future, future)

	mustNoErrf(t, w.ScanOnce(ctx, dir), "rescan")
	mustIf(t, idx.Stats().Docs != 1, "after rescan Docs = %d, want 1", idx.Stats().Docs)
	hits := mustQueryHits(t, idx, Query{Text: "Updated content", K: 1})
	mustIf(t, len(hits) == 0, "updated content not queryable")
}

func TestWatcherMetadataFuncPanicIndexesWithNilMetadata(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	file := filepath.Join(dir, "a.go")
	mustWrite(t, file, "package a; func Hello() {}")
	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{IncludeExts: []string{".go"}, PollInterval: -1})
	mustNoErrf(t, w.ScanOnce(ctx, dir), "ScanOnce")
	hits := mustQueryHits(t, idx, Query{Text: "Hello", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.Metadata["kind"] != "code", "control scan hits = %+v, want kind=code", hits)

	buf := captureSlog(t)
	w.opts.MetadataFunc = func(string) map[string]any { panic("metadata boom") }
	future := time.Now().Add(2 * time.Second)
	mustWrite(t, file, "package a; func HelloAgain() {}")
	_ = os.Chtimes(file, future, future)
	mustNoErrf(t, w.ScanOnce(ctx, dir), "ScanOnce must survive a panicking MetadataFunc")
	mustIf(t, idx.Stats().Docs != 1, "after panicking rescan Docs = %d, want 1", idx.Stats().Docs)
	hits = mustQueryHits(t, idx, Query{Text: "HelloAgain", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.Metadata != nil, "re-indexed hits = %+v, want nil metadata", hits)
	mustIf(t, !strings.Contains(buf.String(), "metadata boom"), "panicking MetadataFunc not logged; log = %q", buf.String())
}

func TestWatcherRunCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x.go"), "package x")
	w := NewWatcher(openStubIndex(t, 32), WatchOptions{IncludeExts: []string{".go"}, PollInterval: 50 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx, dir) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		mustIf(t, err != context.Canceled, "Run err = %v, want context.Canceled", err)
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop after cancel")
	}
}

func TestReadLimitedAtMaxInt64ReadsTheFile(t *testing.T) {
	data, skip, err := readLimited(strings.NewReader("hello"), math.MaxInt64)
	mustIf(t, err != nil || skip || string(data) != "hello", "readLimited(MaxInt64) = %q, skip %v, err %v", data, skip, err)
	_, over, _ := readLimited(strings.NewReader("hello"), 4)
	mustIf(t, !over, "readLimited(4) of 5 bytes did not report the overflow")
}

func TestPollIntervalDocMatchesDefaults(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "watcher.go", nil, parser.ParseComments)
	mustNoErr(t, err)
	var comment string
	ast.Inspect(source, func(node ast.Node) bool {
		if field, ok := node.(*ast.Field); ok && len(field.Names) == 1 && field.Names[0].Name == "PollInterval" {
			comment = field.Doc.Text()
		}
		return true
	})
	mustIf(t, strings.Contains(comment, "<= 0") || !strings.Contains(comment, "negative") || !strings.Contains(comment, "0") || !strings.Contains(comment, "2 seconds"),
		"PollInterval documentation must distinguish zero-default from negative-disabled:\n%s", comment)
	for _, interval := range []time.Duration{0, -1, -time.Second, 37 * time.Millisecond} {
		want := interval
		if want == 0 {
			want = 2 * time.Second
		}
		got := NewWatcher(nil, WatchOptions{PollInterval: interval}).opts.PollInterval
		mustIf(t, got != want, "PollInterval %s normalized to %s, want %s", interval, got, want)
	}
}

func runRacedWatcherCase(t *testing.T, mutate func(*testing.T, string)) {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	path := filepath.Join(dir, "doc.md")
	mustWrite(t, path, "small")
	info, err := os.Stat(path)
	mustNoErr(t, err)
	idx := openStubIndex(t, 64, Document{ID: pathDocID(path), Source: path, Text: "stale-old-text"})
	mutate(t, path)
	w := NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1})
	mustNoErrf(t, w.upsert(ctx, mustOpenRoot(t, dir), "doc.md", path, info), "upsert")
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d; the earlier document stayed searchable", idx.Stats().Docs)
}

func TestFreshWatcherDropsRacedFile(t *testing.T) {
	cases := map[string]func(*testing.T, string){
		"deleted": func(t *testing.T, p string) { mustNoErr(t, os.Remove(p)) },
		"grown":   func(t *testing.T, p string) { mustWrite(t, p, strings.Repeat("x", 4096)) },
	}
	for name, mutate := range cases {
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
	mustIf(t, err != nil || !skip || strings.Contains(string(data), "outside-secret-token"),
		"read through a link out of the root: data %q skip %v err %v", data, skip, err)
}

func TestReadLimitedStopsPastTheCap(t *testing.T) {
	const limit = 1024
	src := &endlessReader{fail: 4 * limit}
	data, skip, err := readLimited(src, limit)
	mustIf(t, err != nil || !skip || data != nil, "data %d bytes, skip %v, err %v; want a skip", len(data), skip, err)
	mustIf(t, src.n > limit+1, "read %d bytes; want at most %d", src.n, limit+1)
}

func TestScanOnceAcceptsFileRoot(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "README.md")
	mustWrite(t, file, "readme body")
	mustWrite(t, filepath.Join(dir, "other.md"), "not named")
	idx := openStubIndex(t, 64)
	mustNoErrf(t, NewWatcher(idx, WatchOptions{PollInterval: -1}).ScanOnce(context.Background(), file), "ScanOnce(file)")
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d, want 1 (the named file only)", idx.Stats().Docs)
}

func TestUnderRootRefusesSiblingPrefix(t *testing.T) {
	root := filepath.FromSlash("/srv/docs")
	for p, want := range map[string]bool{
		"/srv/docs/a.md": true, "/srv/docs/sub/b.md": true,
		"/srv/docs-old/a.md": false, "/srv/docsx": false,
		"/srv/a.md": false, "/srv/docs/../etc/a.md": false,
	} {
		got := underAnyRoot(filepath.Clean(filepath.FromSlash(p)), []string{root})
		mustLogIf(t, got != want, "underAnyRoot(%q) = %v, want %v", p, got, want)
	}
}

func TestWatcherRestartDropsDeletedFiles(t *testing.T) {
	ctx := context.Background()
	abs := func(p string) string { a, err := filepath.Abs(p); mustNoErr(t, err); return a }
	root, other, data := abs(t.TempDir()), abs(t.TempDir()), t.TempDir()
	aPath, bPath := filepath.Join(root, "a.md"), filepath.Join(other, "b.md")
	mustWrite(t, aPath, "needle")
	mustWrite(t, bPath, "needle")
	emb := NewStubEmbedder(16)
	scan := func(idx Index, roots ...string) {
		mustNoErr(t, NewWatcher(idx, WatchOptions{PollInterval: -1}).ScanOnce(ctx, roots...))
	}

	idx, err := Open(Options{Embedder: emb, Path: data})
	mustNoErr(t, err)
	scan(idx, root)
	scan(idx, other)
	mustNoErr(t, idx.Add(ctx, Document{ID: "manual", Source: filepath.Join(root, "manual.md"), Text: "needle"}))
	mustNoErr(t, idx.Close())

	mustNoErr(t, os.Remove(aPath))
	mustNoErr(t, os.Remove(bPath))
	idx = openTestIndex(t, Options{Embedder: emb, Path: data})
	scan(idx, root)

	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "needle", K: 10}))
	mustIf(t, slices.Contains(docs, pathDocID(aPath)), "docs = %v: deleted a.md still indexed", docs)
	mustIf(t, !slices.Contains(docs, pathDocID(bPath)), "docs = %v: b.md outside root was removed", docs)
	mustIf(t, !slices.Contains(docs, "manual"), "docs = %v: manual doc was removed", docs)
}

func hasWarningLine(logs, substr1, substr2, substr3 string) bool {
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, substr1) && strings.Contains(line, substr2) && strings.Contains(line, substr3) {
			return true
		}
	}
	return false
}

func TestWatcherSkipsUnchunkableFile(t *testing.T) {
	logs := captureSlog(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.md"), "first file")
	mustWrite(t, filepath.Join(dir, "b.md"), "caf\xe9 in latin-1")
	mustWrite(t, filepath.Join(dir, "c.md"), "third file")
	mustWrite(t, filepath.Join(dir, "d.md"), "a\x00b")

	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Store: NewFlatStore(4, "stub-4")})
	w := NewWatcher(idx, WatchOptions{})
	mustNoErrf(t, w.ScanOnce(context.Background(), dir), "one unreadable file stopped the scan")
	mustIf(t, idx.Stats().Docs != 2, "indexed %d docs, want the 2 valid files", idx.Stats().Docs)
	for _, name := range []string{"b.md", "d.md"} {
		mustIf(t, !hasWarningLine(logs.String(), filepath.Join(dir, name), "skipped a file with invalid document text", "document text must be valid UTF-8"),
			"no refusal warning for %s: %s", name, logs.String())
	}
	mustWrite(t, filepath.Join(dir, "a.md"), "now \xff broken")
	future := time.Now().Add(time.Hour)
	mustNoErr(t, os.Chtimes(filepath.Join(dir, "a.md"), future, future))
	mustNoErr(t, w.ScanOnce(context.Background(), dir))
	mustIf(t, idx.Stats().Docs != 1, "indexed %d docs after a.md broke, want 1", idx.Stats().Docs)
}

func TestWatcherSkipsSymlinkTargets(t *testing.T) {
	ctx, root, outside := context.Background(), t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret.md"), "outside-secret-token")
	mustWrite(t, filepath.Join(root, "ok.md"), "inside content")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "leak.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if runtime.GOOS != "windows" {
		mustNoErr(t, os.Symlink("/dev/zero", filepath.Join(root, "zero.md")))
	}
	idx := openStubIndex(t, 64)
	mustNoErrf(t, NewWatcher(idx, WatchOptions{IncludeExts: []string{".md"}, PollInterval: -1}).ScanOnce(ctx, root), "ScanOnce")
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d, want 1 (only the regular file)", idx.Stats().Docs)
	for _, h := range mustQueryHits(t, idx, Query{Text: "outside-secret-token", K: 5}) {
		mustIf(t, strings.Contains(h.Chunk.Text, "outside-secret-token"), "file outside root indexed via symlink: %+v", h)
	}
}

func TestWatcherReadCapsAtMaxFileSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grew.md")
	mustWrite(t, path, "small")
	info, err := os.Stat(path)
	mustNoErr(t, err)
	mustWrite(t, path, strings.Repeat("x", 4096))
	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1})
	mustNoErrf(t, w.upsert(context.Background(), mustOpenRoot(t, dir), "grew.md", path, info), "upsert")
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d; a file past MaxFileSize at read time was indexed", idx.Stats().Docs)
}

func TestWatcherDropsFileGrownPastMax(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	path := filepath.Join(dir, "grew.md")
	mustWrite(t, path, "small-old-text")
	idx := openStubIndex(t, 64)
	w := NewWatcher(idx, WatchOptions{MaxFileSize: 1024, PollInterval: -1})
	mustNoErr(t, w.ScanOnce(ctx, dir))
	mustIf(t, idx.Stats().Docs != 1, "Docs = %d after first scan, want 1", idx.Stats().Docs)
	info, err := os.Stat(path)
	mustNoErr(t, err)
	mustWrite(t, path, strings.Repeat("x", 4096))
	mustNoErrf(t, w.upsert(ctx, mustOpenRoot(t, dir), "grew.md", path, sizedInfo{FileInfo: info, size: 20}), "upsert")
	mustIf(t, idx.Stats().Docs != 0, "Docs = %d; the old version stayed indexed", idx.Stats().Docs)
}
