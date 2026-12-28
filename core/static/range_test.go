package static

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

func rangeBody() []byte {
	b := make([]byte, 1000)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

func rangeHandlers(t *testing.T) map[string]http.Handler {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "clip.mp4"), rangeBody(), 0o600); err != nil {
		t.Fatal(err)
	}
	mem := fstest.MapFS{"clip.mp4": {Data: rangeBody(), ModTime: time.Unix(1_700_000_000, 0)}}
	return map[string]http.Handler{"disk": Handler(Config{FS: os.DirFS(dir)}), "memory": Handler(Config{FS: mem})}
}

func serveWith(h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func serveWithMulti(h http.Handler, method, target string, hdr http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, vals := range hdr {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertRange206(t *testing.T, h http.Handler, rng, contentRange string, want []byte) {
	t.Helper()
	rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": rng})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range %s: status %d, want 206", rng, rec.Code)
	}
	if rec.Header().Get("Content-Range") != contentRange || rec.Header().Get("Content-Length") != strconv.Itoa(len(want)) {
		t.Errorf("Range %s: headers CR=%q CL=%q", rng, rec.Header().Get("Content-Range"), rec.Header().Get("Content-Length"))
	}
	if !bytes.Equal(rec.Body.Bytes(), want) || rec.Header().Get("Content-Type") != "video/mp4" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("Range %s: body/type/nosniff mismatch", rng)
	}
}

func TestRangeAnswers206(t *testing.T) {
	body := rangeBody()
	cases := []struct {
		rng, contentRange string
		want              []byte
	}{
		{"bytes=0-99", "bytes 0-99/1000", body[:100]},
		{"bytes=900-", "bytes 900-999/1000", body[900:]},
		{"bytes=-10", "bytes 990-999/1000", body[990:]},
	}
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				assertRange206(t, h, tc.rng, tc.contentRange, tc.want)
			}
		})
	}
}

func TestFullGETAdvertisesRanges(t *testing.T) {
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			rec := doGet(h, "/clip.mp4")
			if rec.Code != http.StatusOK || rec.Header().Get("Accept-Ranges") != "bytes" || rec.Header().Get("Content-Length") != "1000" || !bytes.Equal(rec.Body.Bytes(), rangeBody()) {
				t.Fatalf("full GET mismatch: %d AR=%q CL=%q", rec.Code, rec.Header().Get("Accept-Ranges"), rec.Header().Get("Content-Length"))
			}
		})
	}
}

func TestUnsatisfiableRangeIs416(t *testing.T) {
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=5000-6000"})
			if rec.Code != http.StatusRequestedRangeNotSatisfiable || rec.Header().Get("Content-Range") != "bytes */1000" {
				t.Fatalf("got %d CR=%q, want 416 bytes */1000", rec.Code, rec.Header().Get("Content-Range"))
			}
		})
	}
}

func TestMultiRangeIsMultipart(t *testing.T) {
	re := regexp.MustCompile(`^multipart/byteranges; boundary=`)
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=0-9,100-109"})
			if rec.Code != http.StatusPartialContent || !re.MatchString(rec.Header().Get("Content-Type")) {
				t.Fatalf("got %d CT=%q", rec.Code, rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestIfRangeResumesOnlyUnchanged(t *testing.T) {
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			etag := doGet(h, "/clip.mp4").Header().Get("ETag")
			if etag == "" {
				t.Fatal("no ETag")
			}
			if rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=500-", "If-Range": etag}); rec.Code != http.StatusPartialContent {
				t.Errorf("current If-Range: %d, want 206", rec.Code)
			}
			if rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=500-", "If-Range": `"stale"`}); rec.Code != http.StatusOK || rec.Body.Len() != 1000 {
				t.Errorf("stale If-Range: %d len=%d", rec.Code, rec.Body.Len())
			}
		})
	}
}

func TestHeadIgnoresRange(t *testing.T) {
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			for _, hdr := range []map[string]string{nil, {"Range": "bytes=0-99"}} {
				rec := serveWith(h, http.MethodHead, "/clip.mp4", hdr)
				if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "1000" || rec.Header().Get("Content-Range") != "" {
					t.Errorf("HEAD %v: %d len=%d CL=%q CR=%q", hdr, rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"), rec.Header().Get("Content-Range"))
				}
			}
		})
	}
}

func TestRangeWithMatchingETagIs304(t *testing.T) {
	for name, h := range rangeHandlers(t) {
		t.Run(name, func(t *testing.T) {
			etag := doGet(h, "/clip.mp4").Header().Get("ETag")
			if rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=0-9", "If-None-Match": etag}); rec.Code != http.StatusNotModified {
				t.Errorf("status %d, want 304", rec.Code)
			}
		})
	}
}

func TestNotFoundPageIgnoresRange(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"404.html": {Data: []byte("<h1>gone</h1>")}}, NotFoundFile: "404.html"})
	for _, hdr := range []map[string]string{
		{"Range": "bytes=0-3"},
		{"If-Match": `"nope"`},
		{"If-Unmodified-Since": "Mon, 02 Jan 2006 15:04:05 GMT"},
	} {
		rec := serveWith(h, http.MethodGet, "/missing.mp4", hdr)
		if rec.Code != http.StatusNotFound || rec.Body.String() != "<h1>gone</h1>" || rec.Header().Get("Accept-Ranges") != "" {
			t.Errorf("%v: %d %q AR=%q", hdr, rec.Code, rec.Body.String(), rec.Header().Get("Accept-Ranges"))
		}
	}
}

type bigFile struct {
	size, off, read int64
	modTime         time.Time
	laterMod        time.Time
	hold            chan struct{}
	seeked          bool
}

type bigInfo struct {
	size    int64
	modTime time.Time
}

func (i bigInfo) Name() string                { return "big.mp4" }
func (i bigInfo) Size() int64                 { return i.size }
func (i bigInfo) Mode() fs.FileMode           { return 0o644 }
func (i bigInfo) ModTime() time.Time          { return i.modTime }
func (i bigInfo) IsDir() bool                 { return false }
func (i bigInfo) Sys() any                    { return nil }
func (f *bigFile) Stat() (fs.FileInfo, error) { return bigInfo{f.size, f.modTime}, nil }
func (f *bigFile) Close() error               { return nil }

func (f *bigFile) Read(p []byte) (int, error) {
	if f.hold != nil && !f.seeked {
		<-f.hold
	}
	if f.off >= f.size {
		if !f.laterMod.IsZero() {
			f.modTime = f.laterMod
		}
		return 0, io.EOF
	}
	n := min(int64(len(p)), f.size-f.off)
	clear(p[:n])
	f.off += n
	f.read += n
	return int(n), nil
}

func (f *bigFile) Seek(off int64, whence int) (int64, error) {
	f.seeked = true
	switch whence {
	case io.SeekStart:
		f.off = off
	case io.SeekCurrent:
		f.off += off
	case io.SeekEnd:
		f.off = f.size + off
	}
	return f.off, nil
}

type bigFS struct {
	size    int64
	modTime time.Time
	hold    chan struct{}
	mu      *sync.Mutex
	opened  *[]*bigFile
}

func newBigFS(size int64, mod time.Time) bigFS {
	return bigFS{size: size, modTime: mod, hold: make(chan struct{}), mu: &sync.Mutex{}, opened: &[]*bigFile{}}
}

func (b bigFS) Open(name string) (fs.File, error) {
	if name != "big.mp4" {
		return nil, fs.ErrNotExist
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	f := &bigFile{size: b.size, modTime: b.modTime, hold: b.hold}
	*b.opened = append(*b.opened, f)
	return f, nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func pollETag(h http.Handler, path string) string {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if etag := serveWith(h, http.MethodHead, path, nil).Header().Get("ETag"); etag != "" {
			return etag
		}
	}
	return ""
}

func TestLargeFileHashesOffRequest(t *testing.T) {
	size := int64(largeFileETagThreshold + 1)
	fsys := newBigFS(size, time.Unix(1_700_000_000, 0))
	h := Handler(Config{FS: fsys})

	rec := serveWith(h, http.MethodGet, "/big.mp4", map[string]string{"Range": "bytes=0-99"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status %d, want 206", rec.Code)
	}
	fsys.mu.Lock()
	first := (*fsys.opened)[0]
	fsys.mu.Unlock()
	if first.read > 100 || rec.Header().Get("ETag") != "" {
		t.Errorf("read=%d ETag=%q before background hash", first.read, rec.Header().Get("ETag"))
	}
	if r := serveWith(h, http.MethodGet, "/big.mp4", map[string]string{"Range": "bytes=0-9", "If-Range": `"guess"`}); r.Code != http.StatusOK {
		t.Errorf("If-Range while hashing: %d, want 200", r.Code)
	}
	close(fsys.hold)
	want, _ := hashETag(io.LimitReader(zeroReader{}, size))
	etag := pollETag(h, "/big.mp4")
	if etag != want {
		t.Fatalf("ETag = %q, want %s", etag, want)
	}
	if r := serveWith(h, http.MethodGet, "/big.mp4", map[string]string{"Range": "bytes=10-19", "If-Range": etag}); r.Code != http.StatusPartialContent {
		t.Errorf("If-Range with content hash: %d, want 206", r.Code)
	}
}

func waitIdle(t *testing.T, c *digestCache) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		busy := false
		c.inflight.Range(func(any, any) bool { busy = true; return false })
		if !busy {
			return
		}
	}
	t.Fatal("background hash still running after 10s")
}

func TestBackgroundHashSkipsReplacedFile(t *testing.T) {
	mod := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		name            string
		bgMod, laterMod time.Time
		want            bool
	}{
		{"same revision is stored", mod, time.Time{}, true},
		{"replaced before the hash", mod.Add(time.Second), time.Time{}, false},
		{"replaced during the hash", mod, mod.Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newDigestCache()
			key := digestKey{name: "big.mp4", modTime: mod.UnixNano(), size: 1 << 10}
			f := &bigFile{size: 1 << 10, modTime: tc.bgMod, laterMod: tc.laterMod}
			c.hashInBackground(key, func() (fs.File, error) { return f, nil })
			waitIdle(t, c)
			if _, ok := c.done.Load(key); ok != tc.want {
				t.Errorf("digest stored = %v, want %v", ok, tc.want)
			}
			if tc.bgMod != mod && f.read != 0 {
				t.Errorf("read %d bytes of replaced file", f.read)
			}
		})
	}
}

func TestBackgroundHashRespectsSlots(t *testing.T) {
	c := newDigestCache()
	for range backgroundHashSlots {
		c.slots <- struct{}{}
	}
	opened := false
	c.hashInBackground(digestKey{name: "x"}, func() (fs.File, error) { opened = true; return nil, fs.ErrNotExist })
	time.Sleep(20 * time.Millisecond)
	if opened {
		t.Error("hash started with every slot busy")
	}
	if _, ok := c.inflight.Load(digestKey{name: "x"}); ok {
		t.Error("key left in flight with no hash running")
	}
}

func conditionalHandlers(t *testing.T) map[string]http.Handler {
	t.Helper()
	mod := time.Unix(1_700_000_000, 500_000_000)
	dir := t.TempDir()
	p := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(p, rangeBody(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	mem := fstest.MapFS{"clip.mp4": {Data: rangeBody(), ModTime: mod}}
	return map[string]http.Handler{
		"disk":         Handler(Config{FS: os.DirFS(dir)}),
		"memory":       Handler(Config{FS: mem}),
		"non-seekable": Handler(Config{FS: nonSeekableFS{inner: mem}}),
	}
}

func TestPreconditionOrder(t *testing.T) {
	for name, h := range conditionalHandlers(t) {
		t.Run(name, func(t *testing.T) {
			full := doGet(h, "/clip.mp4")
			etag, lastMod := full.Header().Get("ETag"), full.Header().Get("Last-Modified")
			for _, tc := range []struct {
				name string
				hdr  map[string]string
				want int
			}{
				{"If-Match fails before If-None-Match", map[string]string{"If-Match": `"other"`, "If-None-Match": etag}, http.StatusPreconditionFailed},
				{"weak If-Match never matches", map[string]string{"If-Match": "W/" + etag}, http.StatusPreconditionFailed},
				{"If-Match current", map[string]string{"If-Match": etag}, http.StatusOK},
				{"If-Unmodified-Since past", map[string]string{"If-Unmodified-Since": "Mon, 02 Jan 2006 15:04:05 GMT"}, http.StatusPreconditionFailed},
				{"If-Unmodified-Since echoed", map[string]string{"If-Unmodified-Since": lastMod}, http.StatusOK},
				{"weak If-None-Match", map[string]string{"If-None-Match": "W/" + etag}, http.StatusNotModified},
				{"If-Modified-Since echoed", map[string]string{"If-Modified-Since": lastMod}, http.StatusNotModified},
			} {
				if got := serveWith(h, http.MethodGet, "/clip.mp4", tc.hdr).Code; got != tc.want {
					t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
				}
			}
		})
	}
}

func checkIfNoneMatchHelper(t *testing.T) {
	t.Helper()
	const etag = `"abc123"`
	for _, tc := range []struct {
		name string
		vals []string
		want bool
	}{
		{"split match", []string{`"other"`, etag}, true},
		{"split weak match", []string{`"other"`, "W/" + etag}, true},
		{"split blank first line", []string{"", etag}, true},
		{"split wildcard", []string{`"other"`, "*"}, true},
		{"split malformed before wildcard", []string{"junk", "*"}, false},
		{"split miss", []string{`"a"`, `"b"`}, false},
		{"split all blank", []string{"", ""}, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, v := range tc.vals {
			req.Header.Add("If-None-Match", v)
		}
		if got := IfNoneMatch(req, etag); got != tc.want {
			t.Errorf("%s: IfNoneMatch = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSplitETagPreconditionHeaders(t *testing.T) {
	past := "Mon, 02 Jan 2006 15:04:05 GMT"
	for name, h := range conditionalHandlers(t) {
		t.Run(name, func(t *testing.T) {
			full := doGet(h, "/clip.mp4")
			runSplitPreconditionCases(t, h, full.Header().Get("ETag"), full.Header().Get("Last-Modified"), past, name != "non-seekable")
		})
	}
	t.Run("IfNoneMatch helper", checkIfNoneMatchHelper)
}

func TestBlankETagPreconditionsFallBackToDates(t *testing.T) {
	for name, h := range conditionalHandlers(t) {
		t.Run(name, func(t *testing.T) {
			lastMod := doGet(h, "/clip.mp4").Header().Get("Last-Modified")
			for _, tc := range []struct {
				name string
				hdr  http.Header
				want int
			}{
				{"single blank If-Match", http.Header{"If-Match": {" \t"}}, http.StatusOK},
				{"blank If-Match with current date", http.Header{"If-Match": {" \t", " "}, "If-Unmodified-Since": {lastMod}}, http.StatusOK},
				{"blank If-Match with stale date", http.Header{"If-Match": {" \t"}, "If-Unmodified-Since": {"Mon, 02 Jan 2006 15:04:05 GMT"}}, http.StatusPreconditionFailed},
				{"single blank If-None-Match", http.Header{"If-None-Match": {" \t"}, "If-Modified-Since": {lastMod}}, http.StatusNotModified},
				{"multiple blank If-None-Match", http.Header{"If-None-Match": {" \t", " "}, "If-Modified-Since": {lastMod}}, http.StatusNotModified},
			} {
				if got := serveWithMulti(h, http.MethodGet, "/clip.mp4", tc.hdr).Code; got != tc.want {
					t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
				}
			}
		})
	}
}

func runSplitPreconditionCases(t *testing.T, h http.Handler, etag, lastMod, past string, seekable bool) {
	t.Helper()
	for _, tc := range []struct {
		name string
		hdr  http.Header
		want int
	}{
		{"If-Match split match", http.Header{"If-Match": {`"other"`, etag}}, http.StatusOK},
		{"If-Match blank then stale", http.Header{"If-Match": {"", `"other"`}}, http.StatusPreconditionFailed},
		{"If-Match blank then match", http.Header{"If-Match": {"", etag}}, http.StatusOK},
		{"If-Match split wildcard", http.Header{"If-Match": {`"other"`, "*"}}, http.StatusOK},
		{"If-Match malformed then wildcard", http.Header{"If-Match": {"junk", "*"}}, http.StatusPreconditionFailed},
		{"If-Match split beats unmodified-since", http.Header{"If-Match": {`"other"`, etag}, "If-Unmodified-Since": {past}}, http.StatusOK},
		{"If-Match all blank ignored", http.Header{"If-Match": {"", ""}}, http.StatusOK},
		{"If-None-Match split match", http.Header{"If-None-Match": {`"other"`, etag}}, http.StatusNotModified},
		{"If-None-Match split weak match", http.Header{"If-None-Match": {`"other"`, "W/" + etag}}, http.StatusNotModified},
		{"If-None-Match blank then match", http.Header{"If-None-Match": {"", etag}}, http.StatusNotModified},
		{"If-None-Match split wildcard", http.Header{"If-None-Match": {`"other"`, "*"}}, http.StatusNotModified},
		{"If-None-Match split miss beats modified-since", http.Header{"If-None-Match": {`"a"`, `"b"`}, "If-Modified-Since": {lastMod}}, http.StatusOK},
		{"If-None-Match all blank ignored", http.Header{"If-None-Match": {"", ""}}, http.StatusOK},
	} {
		if got := serveWithMulti(h, http.MethodGet, "/clip.mp4", tc.hdr).Code; got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
	if seekable {
		rec := serveWithMulti(h, http.MethodGet, "/clip.mp4", http.Header{"If-Match": {`"other"`, etag}, "Range": {"bytes=0-9"}})
		if rec.Code != http.StatusPartialContent || rec.Body.Len() != 10 {
			t.Errorf("If-Match split + Range: %d len=%d", rec.Code, rec.Body.Len())
		}
	}
}

type rewindOnlyFS struct{ inner fs.FS }
type rewindOnlyFile struct{ fs.File }

func (f rewindOnlyFile) Seek(off int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("rewind only")
	}
	return f.File.(io.Seeker).Seek(off, whence)
}
func (r rewindOnlyFS) Open(name string) (fs.File, error) {
	f, err := r.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return rewindOnlyFile{f}, nil
}

func TestUnseekableHandleServesFull(t *testing.T) {
	mem := fstest.MapFS{"clip.mp4": {Data: rangeBody()}}
	for name, fsys := range map[string]fs.FS{"no Seek": nonSeekableFS{inner: mem}, "rewind only": rewindOnlyFS{inner: mem}} {
		t.Run(name, func(t *testing.T) {
			rec := serveWith(Handler(Config{FS: fsys}), http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=0-99"})
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), rangeBody()) || rec.Header().Get("Accept-Ranges") != "" {
				t.Fatalf("status=%d len=%d AR=%q", rec.Code, rec.Body.Len(), rec.Header().Get("Accept-Ranges"))
			}
		})
	}
}

func TestRewriteKeepingModTimeNewETag(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("fileRevision is wired for linux and darwin")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "clip.mp4")
	mod := time.Unix(1_700_000_000, 0)
	writeTimed := func(b byte) {
		if err := os.WriteFile(p, bytes.Repeat([]byte{b}, 1000), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	writeTimed('A')
	h := Handler(Config{FS: os.DirFS(dir)})
	before := doGet(h, "/clip.mp4").Header().Get("ETag")
	writeTimed('B')
	rec := serveWith(h, http.MethodGet, "/clip.mp4", map[string]string{"Range": "bytes=500-", "If-Range": before})
	if rec.Header().Get("ETag") == before || rec.Code != http.StatusOK {
		t.Errorf("rewrite kept ETag or returned %d", rec.Code)
	}
}

func TestDigestRevisionSettled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ctime int64
		want  bool
	}{
		{"no disk revision", 0, true},
		{"old revision", time.Now().Add(-2 * time.Second).UnixNano(), true},
		{"current revision", time.Now().UnixNano(), false},
		{"future revision", time.Now().Add(time.Hour).UnixNano(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (digestKey{ctime: tc.ctime}).settled(); got != tc.want {
				t.Errorf("settled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEpochModTimeOmitsLastModified(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"epoch.txt": {Data: []byte("epoch"), ModTime: time.Unix(0, 0)}}})
	rec := doGet(h, "/epoch.txt")
	if rec.Code != http.StatusOK || rec.Header().Get("Last-Modified") != "" {
		t.Fatalf("status=%d LM=%q", rec.Code, rec.Header().Get("Last-Modified"))
	}
	if ims := serveWith(h, http.MethodGet, "/epoch.txt", map[string]string{"If-Modified-Since": time.Unix(0, 0).UTC().Format(http.TimeFormat)}); ims.Code != http.StatusOK {
		t.Errorf("IMS status = %d, want 200", ims.Code)
	}
}
