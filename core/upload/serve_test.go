package upload

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func mountServe(t *testing.T, storage Storage) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/uploads/{key...}", ServeHandler(storage))
	return mux
}

func saveKey(t *testing.T, storage Storage, key, content string) {
	t.Helper()
	if err := storage.Save(context.Background(), key, strings.NewReader(content)); err != nil {
		t.Fatalf("Save(%q): %v", key, err)
	}
}

type truncatedStorage struct {
	nopStorage
	data string
}

func (s truncatedStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(s.data), iotest.ErrReader(io.ErrUnexpectedEOF))), nil
}

type nonSeekableStorage struct{ data string }

func (n nonSeekableStorage) Save(context.Context, string, io.Reader) error { return nil }
func (n nonSeekableStorage) Delete(context.Context, string) error          { return nil }
func (n nonSeekableStorage) Exists(context.Context, string) (bool, error)  { return true, nil }
func (n nonSeekableStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(n.data)), nil
}

func localServeHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	body := strings.Repeat("abcdefghij", 10)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return ServeHandler(newTestLocalStorage(t, dir)), body
}

func TestServeHandlerTruncatedStream(t *testing.T) {
	t.Run("during sniff", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mountServe(t, truncatedStorage{data: "partial"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/file", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d", rec.Code)
		}
	})
	t.Run("after headers", func(t *testing.T) {
		rec, data := httptest.NewRecorder(), strings.Repeat("a", 1024)
		defer func() {
			if v := recover(); v != http.ErrAbortHandler || rec.Body.String() != data {
				t.Fatalf("recover=%v len=%d", v, rec.Body.Len())
			}
		}()
		mountServe(t, truncatedStorage{data: data}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/file", nil))
	})
}

func TestServeHandlerBlocksTraversal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseDir, secretDir := filepath.Join(root, "uploads"), filepath.Join(root, "secrets")
	_ = os.MkdirAll(baseDir, 0o750)
	_ = os.MkdirAll(secretDir, 0o750)
	secret := "TRAVERSAL_SECRET_" + filepath.Base(root)
	_ = os.WriteFile(filepath.Join(secretDir, "secret.txt"), []byte(secret), 0o600)
	storage := newTestLocalStorage(t, baseDir)
	saveKey(t, storage, "users/avatar/a.png", "png-body")
	for _, key := range []string{"../secrets/secret.txt", "..\\secrets\\secret.txt", "..%2f..%2fsecrets/secret.txt", "/etc/passwd"} {
		req := httptest.NewRequest(http.MethodGet, "/uploads/x", nil)
		req.SetPathValue("key", key)
		rr := httptest.NewRecorder()
		ServeHandler(storage).ServeHTTP(rr, req)
		if rr.Code < 400 || rr.Code >= 500 || strings.Contains(rr.Body.String(), secret) {
			t.Errorf("key=%q status=%d", key, rr.Code)
		}
	}
}

func TestServeHandlerMissingKey404(t *testing.T) {
	t.Parallel()
	rr := httptest.NewRecorder()
	mountServe(t, newTestLocalStorage(t, t.TempDir())).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/does-not-exist.png", nil))
	if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), t.TempDir()) {
		t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
	}
}

func TestServeHandlerSniffsContentType(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	saveKey(t, storage, "img/a.png", "\x89PNG\r\n\x1a\n"+strings.Repeat("\x00", 64))
	rr := httptest.NewRecorder()
	mountServe(t, storage).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/img/a.png", nil))
	if rr.Code != http.StatusOK || !strings.HasPrefix(rr.Header().Get("Content-Type"), "image/png") ||
		rr.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Contains(rr.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("unexpected response: %d %v", rr.Code, rr.Header())
	}
}

func TestServeHandlerNeutralizesHTML(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	saveKey(t, storage, "evil.html", "<html><body><script>alert('xss')</script></body></html>")
	saveKey(t, storage, "evil.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	h := mountServe(t, storage)
	for _, p := range []string{"/uploads/evil.html", "/uploads/evil.svg"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(rr.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %d %v", p, rr.Code, rr.Header())
		}
	}
}

func TestServeHandlerMethodNotAllowed(t *testing.T) {
	t.Parallel()
	h := ServeHandler(newTestLocalStorage(t, t.TempDir()))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(method, "/uploads/x", nil))
		if rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d Allow=%q", method, rr.Code, rr.Header().Get("Allow"))
		}
	}
}

func TestServeHandlerAnswersRangeRequest(t *testing.T) {
	h, body := localServeHandler(t)
	req := httptest.NewRequest("GET", "/big.bin", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != body[10:20] || rec.Header().Get("Content-Range") != "bytes 10-19/"+strconv.Itoa(len(body)) {
		t.Fatalf("status=%d body=%q cr=%q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
}

func TestServeHandlerAdvertisesAcceptRanges(t *testing.T) {
	h, _ := localServeHandler(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/big.bin", nil))
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Errorf("Accept-Ranges=%q", rec.Header().Get("Accept-Ranges"))
	}
}

func TestRangeServingKeepsScriptableGuard(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "x.svg"), []byte("<svg onload=alert(1)>"), 0o600)
	rec := httptest.NewRecorder()
	ServeHandler(newTestLocalStorage(t, dir)).ServeHTTP(rec, httptest.NewRequest("GET", "/x.svg", nil))
	if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Disposition") != "attachment" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func TestServeHandlerFallsBackWithoutRangeGetter(t *testing.T) {
	req := httptest.NewRequest("GET", "/k", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	ServeHandler(nonSeekableStorage{data: "hello world"}).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello world" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestLocalStorageImplementsRangeGetter(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "f.bin"), []byte("0123456789"), 0o600)
	var s Storage = newTestLocalStorage(t, dir)
	rg, ok := s.(RangeGetter)
	if !ok {
		t.Fatal("missing RangeGetter")
	}
	rs, err := rg.GetRange(context.Background(), "f.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	_, _ = rs.Seek(4, io.SeekStart)
	if got, _ := io.ReadAll(rs); string(got) != "456789" {
		t.Errorf("got %q", got)
	}
}

func TestGetRangeRejectsTraversal(t *testing.T) {
	if _, err := newTestLocalStorage(t, t.TempDir()).GetRange(context.Background(), "../../etc/passwd"); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestServeGuard_XMLNeutralization(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	cases := []struct{ name, key, body string }{
		{"xml document with stylesheet PI", "report.xml", `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`},
		{"xsl stylesheet emitting script", "style.xsl", `<xsl:stylesheet version="1.0" xmlns:xsl="http://www.w3.org/1999/XSL/Transform"><xsl:template match="/"><html><body><script>alert(1)</script></body></html></xsl:template></xsl:stylesheet>`},
		{"xml body behind benign extension", "notes.txt", `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`},
	}
	for _, tc := range cases {
		saveKey(t, storage, tc.key, tc.body)
	}
	h := mountServe(t, storage)
	for _, tc := range cases {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/"+tc.key, nil))
		if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(rr.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %d %v", tc.key, rr.Code, rr.Header())
		}
	}
}

func TestServeGuard_ExtCaseFolding(t *testing.T) {
	t.Parallel()
	for _, e := range []string{"HTML", "HTM", "XHTML", "SVG", "Svg"} {
		if ext("payload."+e) != strings.ToLower(e) || !scriptableExt("payload."+e) {
			t.Errorf("ext/scriptableExt failed for %s", e)
		}
	}
}

func TestServeGuardAppliesToHeadRequests(t *testing.T) {
	t.Parallel()
	local := newTestLocalStorage(t, t.TempDir())
	saveKey(t, local, "x.svg", "<svg onload=alert(1)>")
	saveKey(t, local, "y.html", "<html><script>alert(2)</script></html>")
	for _, sc := range []struct {
		name    string
		storage Storage
		key     string
	}{
		{"get path, sniff leg", nonSeekableStorage{data: "<html><script>alert(1)</script></html>"}, "y.html"},
		{"range path, sniff leg", local, "y.html"},
		{"range path, ext leg", local, "x.svg"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodHead, "/uploads/"+sc.key, nil)
			req.SetPathValue("key", sc.key)
			rec := httptest.NewRecorder()
			ServeHandler(sc.storage).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/octet-stream" ||
				rec.Header().Get("Content-Disposition") != "attachment" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Body.Len() != 0 {
				t.Fatalf("HEAD failed: %d len=%d hdr=%v", rec.Code, rec.Body.Len(), rec.Header())
			}
		})
	}
}

func assertServeDisposition(t *testing.T, store Storage, method, key string, wantAtt bool) {
	t.Helper()
	req := httptest.NewRequest(method, "/uploads/"+key, nil)
	req.SetPathValue("key", key)
	rec := httptest.NewRecorder()
	ServeHandler(store).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	ct, cd := rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition")
	if wantAtt {
		if ct != "application/octet-stream" || !strings.HasPrefix(cd, "attachment") {
			t.Errorf("ct=%q cd=%q", ct, cd)
		}
		return
	}
	if !strings.HasPrefix(ct, "image/png") || cd != "" {
		t.Errorf("happy PNG ct=%q cd=%q", ct, cd)
	}
}

func TestServeForcesDownloadDangerous(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, key, body  string
		wantAtt, localOK bool
	}{
		{"happy png inline", "photo.png", "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 32), false, true},
		{"svg body behind png ext", "avatar.png", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, true, true},
		{"zip archive", "bundle.zip", "PK\x03\x04" + strings.Repeat("\x00", 32), true, true},
		{"gzipped svg", "icon.svgz", "\x1f\x8b\x08\x00" + strings.Repeat("\x00", 32), true, true},
		{"executable extension", "script.js", "alert(document.domain);", true, true},
		{"pe binary behind bin ext", "tool.bin", "MZ\x90\x00\x03\x00\x00\x00\x04\x00", true, true},
		{"shtml extension", "page.shtml", "<!--#exec cmd=\"id\"-->", true, true},
		{"legacy trailing dot svg", "legacy.svg.", "<svg/>", true, false},
	}
	local := newTestLocalStorage(t, t.TempDir())
	for _, tc := range cases {
		if tc.localOK {
			saveKey(t, local, tc.key, tc.body)
		}
	}
	for _, tc := range cases {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(tc.name+"/"+method+"/stream", func(t *testing.T) {
				assertServeDisposition(t, nonSeekableStorage{data: tc.body}, method, tc.key, tc.wantAtt)
			})
			if tc.localOK {
				t.Run(tc.name+"/"+method+"/range", func(t *testing.T) {
					assertServeDisposition(t, local, method, tc.key, tc.wantAtt)
				})
			}
		}
	}
}
