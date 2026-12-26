package static_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/static"
)

func extGet(h http.Handler, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	return rr
}

func TestStatic_BlocksServerConfigFiles(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"index.html":     {Data: []byte("home")},
		"web.config":     {Data: []byte(`<?xml version="1.0"?>`)},
		"global.asax":    {Data: []byte(`<%@ Application %>`)},
		"app.config":     {Data: []byte(`<configuration/>`)},
		"machine.config": {Data: []byte(`<configuration/>`)},
	}
	h := static.Handler(static.Config{FS: fsys})
	for _, p := range []string{"/web.config", "/Web.Config", "/global.asax", "/app.config", "/machine.config"} {
		if rr := extGet(h, p); rr.Code != http.StatusNotFound {
			t.Errorf("SECURITY: [static] GET %s = %d, want 404", p, rr.Code)
		}
	}
}

func TestStatic_RefusesBackslashSeparatedHiddenFiles(t *testing.T) {
	t.Parallel()
	for _, p := range []string{`sub\.env`, `.git\config`, `sub\Web.Config`, `a/b\.htpasswd`} {
		if !static.Refuses(p) {
			t.Errorf("SECURITY: [static] Refuses(%q) = false, want true", p)
		}
	}
	if static.Refuses(`assets/app.js`) {
		t.Errorf("Refuses(assets/app.js) = true, want false")
	}
}

func TestStatic_NoSniffHeader(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<h1>home</h1>")},
		"a.js":       {Data: []byte("console.log(1)")},
		"a.css":      {Data: []byte("body{}")},
		"a.json":     {Data: []byte("{}")},
		"a.jpg":      {Data: []byte("\xff\xd8\xff\xe0")},
	}
	h := static.Handler(static.Config{FS: fsys})
	for _, p := range []string{"/", "/a.js", "/a.css", "/a.json", "/a.jpg"} {
		if got := extGet(h, p).Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("SECURITY: [static] GET %s missing nosniff (got %q)", p, got)
		}
	}
}

func writePatternedFile(t *testing.T, path string, size int) string {
	t.Helper()
	fout, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer fout.Close()
	block := make([]byte, 4096)
	for i := range block {
		block[i] = byte(i)
	}
	written := sha256.New()
	mw := io.MultiWriter(fout, written)
	for remaining := size; remaining > 0; {
		n := min(remaining, len(block))
		if _, err := mw.Write(block[:n]); err != nil {
			t.Fatalf("write: %v", err)
		}
		remaining -= n
	}
	return hex.EncodeToString(written.Sum(nil))
}

func TestStatic_ServesLargeFileUntruncated(t *testing.T) {
	const size = 40 << 20
	dir := t.TempDir()
	wantHash := writePatternedFile(t, dir+"/big.bin", size)
	rr := extGet(static.Handler(static.Config{FS: os.DirFS(dir)}), "/big.bin")
	if rr.Code != http.StatusOK {
		t.Fatalf("40MiB file returned %d, want 200", rr.Code)
	}
	if cl := rr.Header().Get("Content-Length"); cl != "41943040" {
		t.Errorf("Content-Length = %q, want 41943040", cl)
	}
	got := sha256.Sum256(rr.Body.Bytes())
	if hex.EncodeToString(got[:]) != wantHash {
		t.Errorf("40MiB body hash mismatch: got %x…, want %s", got[:4], wantHash)
	}
}

type errorReadFile struct{}
type errFileInfo struct{}
type errorReadFS struct{}

func (errorReadFile) Stat() (fs.FileInfo, error)        { return errFileInfo{}, nil }
func (errorReadFile) Read([]byte) (int, error)          { return 0, errors.New("simulated read failure") }
func (errorReadFile) Seek(int64, int) (int64, error)    { return 0, errors.New("simulated read failure") }
func (errorReadFile) Close() error                      { return nil }
func (errFileInfo) Name() string                        { return "boom.bin" }
func (errFileInfo) Size() int64                         { return 100 }
func (errFileInfo) Mode() fs.FileMode                   { return 0o644 }
func (errFileInfo) ModTime() time.Time                  { return time.Time{} }
func (errFileInfo) IsDir() bool                         { return false }
func (errFileInfo) Sys() any                            { return nil }
func (errorReadFS) Open(name string) (fs.File, error) {
	if name == "boom.bin" {
		return errorReadFile{}, nil
	}
	return nil, fs.ErrNotExist
}

func TestStatic_ReadErrorMapsTo500(t *testing.T) {
	if rr := extGet(static.Handler(static.Config{FS: errorReadFS{}}), "/boom.bin"); rr.Code != http.StatusInternalServerError {
		t.Errorf("non-ENOENT read error returned %d, want 500", rr.Code)
	}
}
