package upload_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

type stallReader struct {
	wroteFirst chan struct{}
	release    chan struct{}
	done1      bool
}

func (r *stallReader) Read(p []byte) (int, error) {
	if !r.done1 {
		r.done1 = true
		n := copy(p, "PARTIAL-")
		close(r.wroteFirst)
		return n, nil
	}
	<-r.release
	return 0, io.EOF
}

func TestSaveNotVisibleUntilComplete(t *testing.T) {
	store, ctx := teststorage.New(t, t.TempDir()), context.Background()
	r, done := &stallReader{wroteFirst: make(chan struct{}), release: make(chan struct{})}, make(chan error, 1)
	go func() { done <- store.Save(ctx, "avatars/u1.bin", r) }()
	select {
	case <-r.wroteFirst:
	case <-time.After(5 * time.Second):
		close(r.release)
		<-done
		t.Fatal("Save never delivered first chunk")
	}
	if rc, err := store.Get(ctx, "avatars/u1.bin"); err == nil {
		body, _ := io.ReadAll(rc)
		rc.Close()
		close(r.release)
		<-done
		if len(body) != 0 {
			t.Errorf("SECURITY: [upload-torn-read] Get returned %d byte(s) in flight", len(body))
		}
		return
	}
	close(r.release)
	if err := <-done; err != nil {
		t.Fatalf("Save: %v", err)
	}
	rc, err := store.Get(ctx, "avatars/u1.bin")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "PARTIAL-" {
		t.Fatalf("body = %q", body)
	}
}

func assertKeyNotFoundEverywhere(t *testing.T, s *upload.LocalStorage, key string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Get(ctx, key); !errors.Is(err, upload.ErrNotFound) {
		t.Errorf("Get(%q) = %v, want ErrNotFound", key, err)
	}
	if _, err := s.GetRange(ctx, key); !errors.Is(err, upload.ErrNotFound) {
		t.Errorf("GetRange(%q) = %v, want ErrNotFound", key, err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/"+key, nil)
	req.SetPathValue("key", key)
	upload.ServeHandler(s)(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /%s = %d, want 404", key, rec.Code)
	}
}

func TestDirectoryKeyIsNotAnObject(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := upload.NewLocalStorage(dir)
	t.Cleanup(func() { s.Close() })
	if err := s.Save(ctx, "uploads/posts/a.png", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploads", "uploads/posts"} {
		assertKeyNotFoundEverywhere(t, s, key)
		if ok, err := s.Exists(ctx, key); ok || err != nil {
			t.Errorf("Exists(%q) = %v, %v", key, ok, err)
		}
	}
	if err := s.Save(ctx, "uploads/empty/b.png", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "uploads/empty/b.png"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploads/empty", "uploads/posts"} {
		if err := s.Delete(ctx, key); err != nil {
			t.Errorf("Delete(%q) = %v", key, err)
		}
		if fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil || !fi.IsDir() {
			t.Errorf("Delete(%q) removed prefix: %v", key, err)
		}
	}
}

func TestKeyUnderAFileIsNotFound(t *testing.T) {
	s := upload.NewLocalStorage(t.TempDir())
	t.Cleanup(func() { s.Close() })
	if err := s.Save(context.Background(), "uploads/photo.jpg", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploads/photo.jpg/x", "uploads/photo.jpg/thumbs/x"} {
		assertKeyNotFoundEverywhere(t, s, key)
	}
}

func TestFoldedReadRefused(t *testing.T) {
	base, ctx := t.TempDir(), context.Background()
	ls := teststorage.New(t, base)
	if err := ls.Save(ctx, "TenantA/report.txt", strings.NewReader("tenant-a secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "tenanta", "report.txt")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	const key = "tenanta/report.txt"
	if rc, err := ls.Get(ctx, key); !errors.Is(err, upload.ErrInvalidKey) {
		if err == nil {
			rc.Close()
		}
		t.Errorf("Get(%q) = %v, want ErrInvalidKey", key, err)
	}
	if f, err := ls.GetRange(ctx, key); !errors.Is(err, upload.ErrInvalidKey) {
		if err == nil {
			f.Close()
		}
		t.Errorf("GetRange(%q) = %v, want ErrInvalidKey", key, err)
	}
	if ok, err := ls.Exists(ctx, key); !errors.Is(err, upload.ErrInvalidKey) {
		t.Errorf("Exists(%q) = %v, %v", key, ok, err)
	}
	if ok, err := ls.Exists(ctx, "TenantA/report.txt"); err != nil || !ok {
		t.Errorf("stored Exists = %v, %v", ok, err)
	}
	if ok, err := ls.Exists(ctx, "TenantB/report.txt"); err != nil || ok {
		t.Errorf("absent Exists = %v, %v", ok, err)
	}
}

func TestLocalAliasKeysRefused(t *testing.T) {
	t.Parallel()
	ls, ctx := teststorage.New(t, t.TempDir()), context.Background()
	if err := ls.Save(ctx, "a/b.png", strings.NewReader("owner")); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"a//b.png", "a/./b.png", "./a/b.png", "a/b.png/", "/a/b.png", "//a/b.png", "."} {
		if !errors.Is(ls.Delete(ctx, alias), upload.ErrInvalidKey) ||
			!errors.Is(func() error { _, err := ls.Get(ctx, alias); return err }(), upload.ErrInvalidKey) ||
			!errors.Is(func() error { _, err := ls.GetRange(ctx, alias); return err }(), upload.ErrInvalidKey) ||
			!errors.Is(func() error { _, err := ls.Exists(ctx, alias); return err }(), upload.ErrInvalidKey) ||
			!errors.Is(ls.Save(ctx, alias, strings.NewReader("other")), upload.ErrInvalidKey) {
			t.Errorf("alias %q not refused across all ops", alias)
		}
	}
	if ok, err := ls.Exists(ctx, "a/b.png"); err != nil || !ok {
		t.Errorf("a/b.png = %v, %v", ok, err)
	}
}

func TestLocalFoldedDeleteRefused(t *testing.T) {
	t.Parallel()
	base, ctx := t.TempDir(), context.Background()
	ls := teststorage.New(t, base)
	if err := ls.Save(ctx, "a/b.png", strings.NewReader("owner")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "A", "b.png")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	if err := ls.Delete(ctx, "A/b.png"); !errors.Is(err, upload.ErrInvalidKey) {
		t.Errorf("Delete(A/b.png) = %v", err)
	}
	if ok, err := ls.Exists(ctx, "a/b.png"); err != nil || !ok {
		t.Errorf("a/b.png = %v, %v", ok, err)
	}
	if err := ls.Delete(ctx, "a/b.png"); err != nil {
		t.Errorf("Delete(a/b.png) = %v", err)
	}
}

func TestMintedKeysAreClean(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"report.pdf", "../../etc/passwd", "/abs/x.png", "a//b.png", ".hidden", "", "./.", "dir/"} {
		if key := upload.UniqueFilename(name); filepath.ToSlash(filepath.Clean(key)) != key || strings.HasPrefix(key, "/") {
			t.Errorf("UniqueFilename(%q) = %q, not clean", name, key)
		}
	}
}

func checkFoldedKeysNoAlias(t *testing.T, ls *upload.LocalStorage, keyA, keyB string) {
	t.Helper()
	ctx := context.Background()
	if err := ls.Save(ctx, keyA, strings.NewReader("USER-A-SECRET-CONTENT")); err != nil {
		t.Fatalf("save %q: %v", keyA, err)
	}
	mustOK(t, ls.Save(ctx, keyB, strings.NewReader("USER-B-CONTENT")))
	rc, err := ls.Get(ctx, keyA)
	if err != nil {
		t.Fatalf("get %q: %v", keyA, err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(data) != "USER-A-SECRET-CONTENT" {
		t.Errorf("SECURITY: [upload-keyfold] %q changed %q to %q (%v)", keyB, keyA, data, err)
	}
}

func TestFoldedKeysDoNotAlias(t *testing.T) {
	base := t.TempDir()
	ls := teststorage.New(t, base)
	mustOK(t, os.WriteFile(filepath.Join(base, "red-probe-A"), []byte("x"), 0o600))
	_, errCase := os.Stat(filepath.Join(base, "red-probe-a"))
	mustOK(t, os.WriteFile(filepath.Join(base, "caf\u00e9-red.txt"), []byte("x"), 0o600))
	_, errNorm := os.Stat(filepath.Join(base, "cafe\u0301-red.txt"))
	if errCase != nil && errNorm != nil {
		t.Skip("filesystem is case- and normalization-sensitive")
	}
	shapes := []struct{ name, keyA, keyB string }{
		{"case-fold-leaf", "TenantA/report.txt", "tenanta/report.txt"},
		{"case-fold-directory", "tenants/Alpha/f.bin", "tenants/alpha/f.bin"},
	}
	if errNorm == nil {
		shapes = append(shapes, struct{ name, keyA, keyB string }{"normalization-fold-leaf", "tenants/caf\u00e9.txt", "tenants/cafe\u0301.txt"})
	}
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) { checkFoldedKeysNoAlias(t, ls, sh.keyA, sh.keyB) })
	}
}

func TestStoredKeyStripsInvisibleChars(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rune
	}{{"rlo-override", '\u202E'}, {"zero-width-space", '\u200B'}, {"bom", '\uFEFF'}, {"lrm-mark", '\u200E'}} {
		if key := upload.UniqueFilename("inv" + string(tc.r) + "1ce.exe.pdf"); strings.ContainsRune(key, tc.r) {
			t.Errorf("SECURITY: kept %s in %q", tc.name, key)
		}
	}
}

func checkSymlinkEscapeRefused(t *testing.T, store *upload.LocalStorage, key, note string) {
	t.Helper()
	ctx := context.Background()
	if rc, err := store.Get(ctx, key); err == nil {
		rc.Close()
		t.Errorf("SECURITY: Get(%q) escaped via %s", key, note)
	} else if !errors.Is(err, upload.ErrInvalidKey) {
		t.Errorf("Get(%q): %v", key, err)
	}
	if rs, err := store.GetRange(ctx, key); err == nil {
		rs.Close()
		t.Errorf("SECURITY: GetRange(%q) escaped via %s", key, note)
	} else if !errors.Is(err, upload.ErrInvalidKey) {
		t.Errorf("GetRange(%q): %v", key, err)
	}
	if ok, err := store.Exists(ctx, key); (err == nil && ok) || (err != nil && !errors.Is(err, upload.ErrInvalidKey)) {
		t.Errorf("Exists(%q) = %v, %v", key, ok, err)
	}
	if err := store.Delete(ctx, key); err == nil {
		t.Errorf("SECURITY: Delete(%q) escaped via %s", key, note)
	}
}

func TestLocalStorageRefusesSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink semantics required")
	}
	base, outside := t.TempDir(), t.TempDir()
	secret, leafSecret := filepath.Join(outside, "secret.txt"), filepath.Join(outside, "leaf-secret.txt")
	if err := errors.Join(
		os.WriteFile(secret, []byte("outside-secret"), 0o600),
		os.Symlink(outside, filepath.Join(base, "link")),
		os.WriteFile(leafSecret, []byte("leaf-outside"), 0o600),
		os.Symlink(leafSecret, filepath.Join(base, "leaf-link")),
	); err != nil {
		t.Fatal(err)
	}
	store, ctx := teststorage.New(t, base), context.Background()
	checkSymlinkEscapeRefused(t, store, "link/secret.txt", "symlinked directory")
	checkSymlinkEscapeRefused(t, store, "leaf-link", "symlinked leaf")
	for _, target := range []string{secret, leafSecret} {
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("outside target %s vanished", target)
		}
	}
	for _, key := range []string{"link/evil.txt", "leaf-link"} {
		if err := store.Save(ctx, key, strings.NewReader("escaped")); err == nil {
			t.Errorf("SECURITY: Save(%q) escaped", key)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
		t.Errorf("SECURITY: Save wrote outside root")
	}
}

func TestSanitize_StripsControlBytes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"file\rname.jpg": "filename.jpg", "file\nname.jpg": "filename.jpg",
		"file\tname.jpg": "filename.jpg", "file\x1bname.jpg": "filename.jpg", "safe.jpg": "safe.jpg",
	} {
		if got := upload.SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitize_NotHiddenAfterSanitize(t *testing.T) {
	t.Parallel()
	for _, in := range []string{". .", " . ", "...", " ... ", ".", "..", " ", "  "} {
		if got := upload.SanitizeFilename(in); got == "" || strings.HasPrefix(got, ".") {
			t.Errorf("SECURITY: SanitizeFilename(%q) = %q", in, got)
		}
	}
}

type errReader struct{ err error }

func (e *errReader) Read([]byte) (int, error) { return 0, e.err }

func TestLocalStorage_PartialWriteCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := teststorage.New(t, dir)
	r := io.MultiReader(bytes.NewReader(bytes.Repeat([]byte("a"), 1024)), &errReader{err: errors.New("disk full")})
	if s.Save(context.Background(), "torn/file.bin", r) == nil {
		t.Fatal("expected Save to fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "torn", "file.bin")); !os.IsNotExist(err) {
		t.Errorf("partial file left: %v", err)
	}
}

func TestLocalStorage_GetMissingScrubsPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := teststorage.New(t, dir)
	_, err := s.Get(context.Background(), "does/not/exist.bin")
	if !errors.Is(err, os.ErrNotExist) || !errors.Is(err, upload.ErrNotFound) || strings.Contains(err.Error(), dir) {
		t.Fatalf("Get missing err=%v", err)
	}
}

func TestDeleteExistsLeakNoAbsPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path semantics required")
	}
	t.Parallel()
	base, ctx := t.TempDir(), context.Background()
	store := teststorage.New(t, base)
	if err := os.WriteFile(filepath.Join(base, "notdir"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "notdir/f.txt"); err == nil || strings.Contains(err.Error(), base) {
		t.Fatalf("Delete err=%v", err)
	}
	if _, err := store.Exists(ctx, "notdir/f.txt"); err == nil || strings.Contains(err.Error(), base) {
		t.Fatalf("Exists err=%v", err)
	}
}

func saveAndStatPerm(t *testing.T, key, rel string) os.FileMode {
	t.Helper()
	dir := t.TempDir()
	if err := teststorage.New(t, dir).Save(context.Background(), key, strings.NewReader("secret")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestLocalStorage_SaveRestrictsFilePermissions(t *testing.T) {
	requirePOSIXFileModes(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "tenant-a/private.txt", "tenant-a/private.txt"); perm&0o077 != 0 {
		t.Errorf("file perm = %#o", perm)
	}
}

func TestLocalStorage_SaveRestrictsDirectoryPermissions(t *testing.T) {
	requirePOSIXFileModes(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "tenant-a/nested/private.txt", "tenant-a/nested"); perm&0o077 != 0 {
		t.Errorf("dir perm = %#o", perm)
	}
}

func TestResolveUnderRootTerminatesAtVolumeRoot(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(filepath.VolumeName(base)+string(os.PathSeparator), "nonexistent-gofastr-dir-9f3a", "leaf")
	if vol := filepath.VolumeName(base); vol != "" {
		for letter := byte('Z'); letter >= 'D'; letter-- {
			root := string(letter) + `:\`
			if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
				outside = filepath.Join(root, "missing-dir", "leaf")
				break
			}
		}
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := upload.ResolveUnderRoot(base, outside)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, upload.ErrInvalidKey) {
			t.Fatalf("ResolveUnderRoot(%q, %q) = %v, want ErrInvalidKey", base, outside, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ResolveUnderRoot(%q, %q) hung walking past volume root", base, outside)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newJSONPost(target, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

type flakySaveStorage struct {
	upload.Storage
	failNext bool
}

func (f *flakySaveStorage) Save(ctx context.Context, key string, r io.Reader) error {
	if f.failNext {
		f.failNext = false
		return errors.New("transient storage failure")
	}
	return f.Storage.Save(ctx, key, r)
}

func chunkedReqStatus(t *testing.T, h http.Handler, req *http.Request, want int, label string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s: status=%d, want %d (body=%s)", label, rec.Code, want, rec.Body.String())
	}
	return rec
}

func chunkedPatchReq(id, offset, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPatch, "/api/chunked/"+id, strings.NewReader(body))
	req.Header.Set("Upload-Offset", offset)
	return req
}

func assertChunkedInitRejections(t *testing.T, up *upload.ChunkedUploader) {
	t.Helper()
	rec := chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked", strings.NewReader(`{"filename":"a.txt","size":1}`)), http.StatusUnsupportedMediaType, "missing json content-type")
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header: %q", rec.Header().Get("X-Content-Type-Options"))
	}
	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{"malformed id /complete", newJSONPost("/api/chunked/not-a-valid-id/complete", `{"filename":"a.txt","size":1}`), http.StatusNotFound},
		{"malformed id HEAD", httptest.NewRequest(http.MethodHead, "/api/chunked/bad-id", nil), http.StatusNotFound},
		{"trailing json", newJSONPost("/api/chunked", `{"filename":"a.txt","size":1}{"extra":true}`), http.StatusBadRequest},
		{"bad ext", newJSONPost("/api/chunked", `{"filename":"evil.exe","size":10}`), http.StatusBadRequest},
		{"oversized init", newJSONPost("/api/chunked", `{"filename":"big.txt","size":100}`), http.StatusRequestEntityTooLarge},
		{"bad declared mime", newJSONPost("/api/chunked", `{"filename":"a.txt","size":10,"contentType":"text/html"}`), http.StatusUnsupportedMediaType},
	} {
		chunkedReqStatus(t, up, tc.req, tc.want, tc.name)
	}
}

func assertChunkedRoundTripAndRetry(t *testing.T, up *upload.ChunkedUploader, store *flakySaveStorage, baseStore *upload.LocalStorage) {
	t.Helper()
	const payload = "hello chunked world!1234"
	rec := chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"notes.txt","size":24}`), http.StatusCreated, "init")
	if rec.Header().Get("Location") == "" {
		t.Fatalf("missing Location header")
	}
	var sess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	if sess.UploadID == "" || sess.Offset != 0 || sess.ChunkSize != 16 || sess.Complete {
		t.Fatalf("unexpected init session: %+v", sess)
	}

	rep := chunkedPatchReq(sess.UploadID, "0", payload[:12])
	rep.Header.Add("Upload-Offset", "0")
	chunkedReqStatus(t, up, rep, http.StatusBadRequest, "repeated Upload-Offset")

	rec = chunkedReqStatus(t, up, chunkedPatchReq(sess.UploadID, "0", payload[:12]), http.StatusOK, "patch 1")
	if rec.Header().Get("Upload-Offset") != "12" {
		t.Fatalf("patch 1 offset=%q, want 12", rec.Header().Get("Upload-Offset"))
	}
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked/"+sess.UploadID+"/complete", nil), http.StatusBadRequest, "premature complete")

	rec = chunkedReqStatus(t, up, chunkedPatchReq(sess.UploadID, "0", payload[12:]), http.StatusConflict, "mismatched offset")
	if rec.Header().Get("Upload-Offset") != "12" {
		t.Fatalf("conflict offset=%q, want 12", rec.Header().Get("Upload-Offset"))
	}
	rec = chunkedReqStatus(t, up, httptest.NewRequest(http.MethodHead, "/api/chunked/"+sess.UploadID, nil), http.StatusOK, "HEAD resume")
	if rec.Header().Get("Upload-Offset") != "12" {
		t.Fatalf("HEAD offset=%q, want 12", rec.Header().Get("Upload-Offset"))
	}

	rec = chunkedReqStatus(t, up, chunkedPatchReq(sess.UploadID, "12", payload[12:]), http.StatusOK, "patch 2")
	var afterPatch upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &afterPatch))
	if rec.Header().Get("Upload-Offset") != "24" || !afterPatch.Complete {
		t.Fatalf("patch 2 offset=%q complete=%v", rec.Header().Get("Upload-Offset"), afterPatch.Complete)
	}

	store.failNext = true
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked/"+sess.UploadID+"/complete", nil), http.StatusInternalServerError, "transient save error")
	rec = chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked/"+sess.UploadID+"/complete", nil), http.StatusOK, "retried complete")
	var meta upload.Metadata
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &meta))
	if meta.OriginalName != "notes.txt" || meta.Size != 24 || !strings.HasPrefix(meta.MimeType, "text/plain") {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	rc, err := baseStore.Get(context.Background(), meta.Key)
	mustOK(t, err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != payload {
		t.Fatalf("stored bytes = %q, want %q", got, payload)
	}
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked/"+sess.UploadID+"/complete", nil), http.StatusNotFound, "duplicate complete")
}

func assertChunkedZeroAndSniffRejections(t *testing.T, up *upload.ChunkedUploader) {
	t.Helper()
	rec := chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"empty.txt","size":0}`), http.StatusCreated, "zero-byte init")
	var zeroSess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &zeroSess))
	chunkedReqStatus(t, up, chunkedPatchReq(zeroSess.UploadID, "0", "non-empty"), http.StatusRequestEntityTooLarge, "patch into size=0")
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodDelete, "/api/chunked/"+zeroSess.UploadID, nil), http.StatusNoContent, "delete zero session")

	rec = chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"fake.txt","size":19}`), http.StatusCreated, "sniff init")
	var badSess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &badSess))
	chunkedReqStatus(t, up, chunkedPatchReq(badSess.UploadID, "0", "<html><script>1</script>"), http.StatusRequestEntityTooLarge, "over-total patch")
	chunkedReqStatus(t, up, chunkedPatchReq(badSess.UploadID, "0", "<html><body/></html>"[:19]), http.StatusOK, "html patch")
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodPost, "/api/chunked/"+badSess.UploadID+"/complete", nil), http.StatusUnsupportedMediaType, "sniffed html complete")
}

func assertChunkedConcurrencyAndExpiry(t *testing.T, up *upload.ChunkedUploader, baseStore *upload.LocalStorage, stageDir string) {
	t.Helper()
	rec := chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"race.txt","size":10}`), http.StatusCreated, "race init")
	var raceSess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &raceSess))
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			up.ServeHTTP(httptest.NewRecorder(), chunkedPatchReq(raceSess.UploadID, "0", "0123456789"))
		}()
	}
	wg.Wait()
	chunkedReqStatus(t, up, httptest.NewRequest(http.MethodDelete, "/api/chunked/"+raceSess.UploadID, nil), http.StatusNoContent, "delete race session")

	shortDir := t.TempDir()
	shortUp := upload.NewChunkedUploader(upload.ChunkedConfig{
		MaxSize: 64, SessionTTL: 10 * time.Millisecond, TempDir: shortDir, Storage: baseStore,
	})
	rec = chunkedReqStatus(t, shortUp, newJSONPost("/api/chunked", `{"filename":"ttl.txt","size":5}`), http.StatusCreated, "ttl init")
	var ttlSess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &ttlSess))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ents, err := os.ReadDir(shortDir); err == nil && len(ents) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ents, err := os.ReadDir(shortDir); err != nil || len(ents) != 0 {
		t.Fatalf("expired staging file not reaped without another request: err=%v count=%d", err, len(ents))
	}
	chunkedReqStatus(t, shortUp, httptest.NewRequest(http.MethodHead, "/api/chunked/"+ttlSess.UploadID, nil), http.StatusNotFound, "expired session HEAD")
	_ = shortUp.Close()
	chunkedReqStatus(t, shortUp, newJSONPost("/api/chunked", `{"filename":"afterclose.txt","size":5}`), http.StatusServiceUnavailable, "post-Close init")
}

func TestChunkedUploaderRoundTripResumeAndSecurity(t *testing.T) {
	baseStore, stageDir := teststorage.New(t, t.TempDir()), t.TempDir()
	store := &flakySaveStorage{Storage: baseStore}
	up := upload.NewChunkedUploader(upload.ChunkedConfig{
		MaxSize: 64, ChunkSize: 16, MaxChunkSize: 32, MaxSessions: 4, SessionTTL: time.Hour,
		TempDir: stageDir, AllowedExts: []string{"txt"}, AllowedTypes: []string{"text/plain"}, Storage: store,
	})
	t.Cleanup(func() { _ = up.Close() })

	assertChunkedInitRejections(t, up)
	assertChunkedRoundTripAndRetry(t, up, store, baseStore)
	assertChunkedZeroAndSniffRejections(t, up)
	assertChunkedConcurrencyAndExpiry(t, up, baseStore, stageDir)

	entries, err := os.ReadDir(stageDir)
	mustOK(t, err)
	if len(entries) != 0 {
		t.Fatalf("staging dir leaked %d temp file(s)", len(entries))
	}
}

func TestPresignHandlerValidatesAndMintsUniqueKey(t *testing.T) {
	h := upload.PresignHandler(upload.PresignConfig{
		MaxSize:      1024,
		AllowedExts:  []string{"png", "jpg"},
		AllowedTypes: []string{"image/png", "image/jpeg"},
		KeyPrefix:    "uploads/avatars",
		Presign: func(_ context.Context, req upload.PresignRequest) (upload.PresignResult, error) {
			return upload.PresignResult{
				URL:     "https://s3.example.test/" + req.Key,
				Headers: map[string]string{"Content-Type": req.ContentType},
			}, nil
		},
	})
	rec := httptest.NewRecorder()
	h(rec, newJSONPost("/presign", `{"filename":"me.png","size":512,"contentType":"IMAGE/PNG; charset=binary"}`))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("valid presign status=%d nosniff=%q body=%s", rec.Code, rec.Header().Get("X-Content-Type-Options"), rec.Body.String())
	}
	var res upload.PresignResult
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &res))
	if res.Method != http.MethodPut || !strings.HasPrefix(res.Key, "uploads/avatars/me_") || !strings.HasSuffix(res.Key, ".png") || !strings.HasPrefix(res.URL, "https://s3.example.test/") {
		t.Fatalf("unexpected presign result: %+v", res)
	}
	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{"wrong method", httptest.NewRequest(http.MethodGet, "/presign", nil), http.StatusMethodNotAllowed},
		{"non-json content-type", httptest.NewRequest(http.MethodPost, "/presign", strings.NewReader(`{"filename":"me.png","size":10,"contentType":"image/png"}`)), http.StatusUnsupportedMediaType},
		{"empty filename", newJSONPost("/presign", `{"filename":"","size":10,"contentType":"image/png"}`), http.StatusBadRequest},
		{"negative size", newJSONPost("/presign", `{"filename":"me.png","size":-1,"contentType":"image/png"}`), http.StatusBadRequest},
		{"disallowed ext", newJSONPost("/presign", `{"filename":"me.svg","size":10,"contentType":"image/svg+xml"}`), http.StatusBadRequest},
		{"oversize", newJSONPost("/presign", `{"filename":"me.png","size":2048,"contentType":"image/png"}`), http.StatusRequestEntityTooLarge},
		{"disallowed mime", newJSONPost("/presign", `{"filename":"me.png","size":10,"contentType":"text/html"}`), http.StatusUnsupportedMediaType},
		{"empty mime fails closed when AllowedTypes set", newJSONPost("/presign", `{"filename":"me.png","size":10,"contentType":""}`), http.StatusUnsupportedMediaType},
		{"trailing json", newJSONPost("/presign", `{"filename":"me.png","size":10,"contentType":"image/png"}{}`), http.StatusBadRequest},
	} {
		rec = httptest.NewRecorder()
		h(rec, tc.req)
		if rec.Code != tc.want {
			t.Errorf("%s: status=%d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
		if tc.want == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
			t.Errorf("405 missing Allow: POST, got %q", rec.Header().Get("Allow"))
		}
	}

	// Invalid KeyPrefix and empty Presign URL fail closed with 500.
	badPrefix := upload.PresignHandler(upload.PresignConfig{
		KeyPrefix: "uploads/../secrets",
		Presign: func(_ context.Context, req upload.PresignRequest) (upload.PresignResult, error) {
			return upload.PresignResult{URL: "https://s3.example.test/" + req.Key}, nil
		},
	})
	rec = httptest.NewRecorder()
	badPrefix(rec, newJSONPost("/presign", `{"filename":"me.png","size":10}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("bad KeyPrefix status=%d, want 500", rec.Code)
	}
	emptyURL := upload.PresignHandler(upload.PresignConfig{
		Presign: func(_ context.Context, _ upload.PresignRequest) (upload.PresignResult, error) {
			return upload.PresignResult{}, nil
		},
	})
	rec = httptest.NewRecorder()
	emptyURL(rec, newJSONPost("/presign", `{"filename":"me.png","size":10}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("empty presign URL status=%d, want 500", rec.Code)
	}
}

func TestChunkedUploader_ClampsAdvertisedChunkSizeAndUnblocksHTTP1Patch(t *testing.T) {
	store := teststorage.New(t, t.TempDir())
	up := upload.NewChunkedUploader(upload.ChunkedConfig{
		Storage:      store,
		MaxSize:      1 << 20,
		MaxChunkSize: 64 << 10, // ChunkSize unset -> must clamp from 1 MiB default to 64 KiB
	})
	defer up.Close()

	// 1. Advertised ChunkSize must not exceed MaxChunkSize, and a full advertised chunk must succeed.
	rec := httptest.NewRecorder()
	up.ServeHTTP(rec, newJSONPost("/api/chunked", `{"filename":"data.bin","size":65536}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("init status=%d body=%s", rec.Code, rec.Body.String())
	}
	var sess upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	if sess.ChunkSize != 64<<10 {
		t.Fatalf("advertised ChunkSize=%d, want %d", sess.ChunkSize, 64<<10)
	}
	p := httptest.NewRequest(http.MethodPatch, "/api/chunked/"+sess.UploadID, bytes.NewReader(bytes.Repeat([]byte("A"), int(sess.ChunkSize))))
	p.Header.Set("Upload-Offset", "0")
	rec = httptest.NewRecorder()
	up.ServeHTTP(rec, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("advertised chunk PATCH status=%d, want 200", rec.Code)
	}

	// 2. Real HTTP/1.1 server: DELETE must promptly interrupt a stalled PATCH body read via SetReadDeadline.
	srv := httptest.NewServer(up)
	defer srv.Close()

	initResp, err := srv.Client().Post(srv.URL+"/api/chunked", "application/json", strings.NewReader(`{"filename":"slow.txt","size":1024}`))
	mustOK(t, err)
	var sess2 upload.ChunkedSession
	mustOK(t, json.NewDecoder(initResp.Body).Decode(&sess2))
	_ = initResp.Body.Close()

	pr, pw := io.Pipe()
	defer pw.Close()
	patchDone := make(chan struct{})
	go func() {
		defer close(patchDone)
		req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/chunked/"+sess2.UploadID, pr)
		req.Header.Set("Upload-Offset", "0")
		resp, err := srv.Client().Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	// Write a few bytes so the server definitely enters io.Copy on the HTTP/1.1 body, then stall.
	_, err = pw.Write([]byte("hello"))
	mustOK(t, err)
	time.Sleep(40 * time.Millisecond)

	delDone := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/chunked/"+sess2.UploadID, nil)
		resp, err := srv.Client().Do(req)
		if err != nil {
			delDone <- -1
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		delDone <- resp.StatusCode
	}()

	select {
	case code := <-delDone:
		if code != http.StatusNoContent {
			t.Fatalf("DELETE during stalled HTTP/1.1 PATCH status=%d, want 204", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DELETE deadlocked waiting on stalled HTTP/1.1 PATCH")
	}
	_ = pw.Close()
	select {
	case <-patchDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stalled HTTP/1.1 PATCH did not unwind after DELETE")
	}
}

func TestChunkedAndPresignEdgeCases(t *testing.T) {
	store := teststorage.New(t, t.TempDir())
	up := upload.NewChunkedUploader(upload.ChunkedConfig{
		MaxSize: 64, ChunkSize: 8, MaxChunkSize: 8, MaxSessions: 1, SessionTTL: time.Hour,
		TempDir: t.TempDir(), Storage: store,
	})
	defer up.Close()

	// ChunkedHandler wrapper + root path init + GET status + PathValue routing.
	h := upload.ChunkedHandler(upload.ChunkedConfig{MaxSize: 32, Storage: store})
	rec := httptest.NewRecorder()
	h(rec, newJSONPost("/", `{"filename":"root.txt","size":4}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("ChunkedHandler init status=%d", rec.Code)
	}

	// Negative size init, session cap (429), GET status, PathValue, 405s, bad offsets, oversized chunk, 404s.
	chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"neg.txt","size":-5}`), http.StatusBadRequest, "negative size")
	rec = chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"one.txt","size":16}`), http.StatusCreated, "slot 1")
	var s1 upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &s1))
	chunkedReqStatus(t, up, newJSONPost("/api/chunked", `{"filename":"two.txt","size":4}`), http.StatusTooManyRequests, "session cap")

	rec = chunkedReqStatus(t, up, httptest.NewRequest(http.MethodGet, "/api/chunked/"+s1.UploadID, nil), http.StatusOK, "GET status")
	if !strings.Contains(rec.Body.String(), s1.UploadID) {
		t.Fatalf("GET status body=%s", rec.Body.String())
	}

	pvReq := httptest.NewRequest(http.MethodHead, "/x", nil)
	pvReq.SetPathValue("id", s1.UploadID)
	chunkedReqStatus(t, up, pvReq, http.StatusOK, "PathValue valid")
	badPV := httptest.NewRequest(http.MethodHead, "/x", nil)
	badPV.SetPathValue("id", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")
	chunkedReqStatus(t, up, badPV, http.StatusNotFound, "PathValue non-hex")

	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{"405 collection", httptest.NewRequest(http.MethodPut, "/", nil), http.StatusMethodNotAllowed},
		{"405 complete", httptest.NewRequest(http.MethodGet, "/api/chunked/"+s1.UploadID+"/complete", nil), http.StatusMethodNotAllowed},
		{"405 item", httptest.NewRequest(http.MethodPut, "/api/chunked/"+s1.UploadID, nil), http.StatusMethodNotAllowed},
		{"bad offset header", chunkedPatchReq(s1.UploadID, "-1", "abcd"), http.StatusBadRequest},
		{"oversize chunk", chunkedPatchReq(s1.UploadID, "0", "0123456789"), http.StatusRequestEntityTooLarge},
		{"patch missing session", chunkedPatchReq("0123456789abcdef0123456789abcdef", "0", "a"), http.StatusNotFound},
		{"delete missing session", httptest.NewRequest(http.MethodDelete, "/api/chunked/0123456789abcdef0123456789abcdef", nil), http.StatusNotFound},
		{"complete missing session", httptest.NewRequest(http.MethodPost, "/api/chunked/0123456789abcdef0123456789abcdef/complete", nil), http.StatusNotFound},
	} {
		chunkedReqStatus(t, up, tc.req, tc.want, tc.name)
	}

	// Unwritable TempDir returns 500 and releases reserved slot.
	badTmp := upload.NewChunkedUploader(upload.ChunkedConfig{MaxSize: 32, TempDir: filepath.Join(t.TempDir(), "missing"), Storage: store})
	defer badTmp.Close()
	chunkedReqStatus(t, badTmp, newJSONPost("/api/chunked", `{"filename":"a.txt","size":1}`), http.StatusInternalServerError, "bad tempdir")

	// Strict JSON decode rejects duplicate keys and >1 MiB bodies (413), plus invalid media type.
	ph := upload.PresignHandler(upload.PresignConfig{
		MaxSize: 1024, AllowedTypes: []string{"image/png"},
		Presign: func(_ context.Context, req upload.PresignRequest) (upload.PresignResult, error) {
			return upload.PresignResult{URL: "https://s3.example.test/" + req.Key}, nil
		},
	})
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"duplicate key", `{"filename":"a.png","filename":"b.png","size":1,"contentType":"image/png"}`, http.StatusBadRequest},
		{"malformed mime", `{"filename":"a.png","size":1,"contentType":"not/a/valid/type"}`, http.StatusUnsupportedMediaType},
		{"oversize json", `{"filename":"` + strings.Repeat("a", 1<<20) + `","size":1}`, http.StatusRequestEntityTooLarge},
	} {
		rec = httptest.NewRecorder()
		ph(rec, newJSONPost("/presign", tc.body))
		if rec.Code != tc.want {
			t.Errorf("presign %s: status=%d, want %d", tc.name, rec.Code, tc.want)
		}
	}

	// Nil Presign callback fails closed with 500.
	rec = httptest.NewRecorder()
	upload.PresignHandler(upload.PresignConfig{})(rec, newJSONPost("/presign", `{"filename":"a.png","size":1}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil Presign status=%d, want 500", rec.Code)
	}

	// NewChunkedUploader panics without Storage, defaults MaxSize/MaxChunkSize, and completes 0-byte uploads.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("NewChunkedUploader(nil Storage) did not panic")
			}
		}()
		_ = upload.NewChunkedUploader(upload.ChunkedConfig{})
	}()
	defUp := upload.NewChunkedUploader(upload.ChunkedConfig{ChunkSize: upload.DefaultMaxChunkSize + 1, Storage: store})
	defer defUp.Close()
	rec = chunkedReqStatus(t, defUp, newJSONPost("/api/chunked", `{"filename":"zero.bin","size":0}`), http.StatusCreated, "zero init")
	var zs upload.ChunkedSession
	mustOK(t, json.Unmarshal(rec.Body.Bytes(), &zs))
	rec = chunkedReqStatus(t, defUp, httptest.NewRequest(http.MethodPost, "/api/chunked/"+zs.UploadID+"/complete", nil), http.StatusOK, "zero complete")
	if !strings.Contains(rec.Body.String(), `"size":0`) {
		t.Fatalf("zero complete body=%s", rec.Body.String())
	}

	// Expired session before reaper fires exercises checkAliveLocked on HEAD/PATCH/complete and reserveSessionSlot expiry sweep.
	expUp := upload.NewChunkedUploader(upload.ChunkedConfig{MaxSize: 32, SessionTTL: time.Nanosecond, Storage: store})
	defer expUp.Close()
	for _, tc := range []struct {
		name string
		call func(id string) *http.Request
	}{
		{"expired HEAD", func(id string) *http.Request { return httptest.NewRequest(http.MethodHead, "/api/chunked/"+id, nil) }},
		{"expired PATCH", func(id string) *http.Request { return chunkedPatchReq(id, "0", "a") }},
		{"expired complete", func(id string) *http.Request {
			return httptest.NewRequest(http.MethodPost, "/api/chunked/"+id+"/complete", nil)
		}},
	} {
		r1 := chunkedReqStatus(t, expUp, newJSONPost("/api/chunked", `{"filename":"e.txt","size":1}`), http.StatusCreated, tc.name+" init")
		var es upload.ChunkedSession
		mustOK(t, json.Unmarshal(r1.Body.Bytes(), &es))
		time.Sleep(time.Millisecond)
		chunkedReqStatus(t, expUp, tc.call(es.UploadID), http.StatusNotFound, tc.name)
	}
	_ = chunkedReqStatus(t, expUp, newJSONPost("/api/chunked", `{"filename":"e1.txt","size":1}`), http.StatusCreated, "sweep seed")
	time.Sleep(time.Millisecond)
	_ = chunkedReqStatus(t, expUp, newJSONPost("/api/chunked", `{"filename":"e2.txt","size":1}`), http.StatusCreated, "sweep reap")

	// Broken PATCH reader rolls back and answers 400.
	errPatch := httptest.NewRequest(http.MethodPatch, "/api/chunked/"+s1.UploadID, iotest.ErrReader(errors.New("drop")))
	errPatch.Header.Set("Upload-Offset", "0")
	chunkedReqStatus(t, up, errPatch, http.StatusBadRequest, "broken patch body")
}
