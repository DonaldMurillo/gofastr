package widget

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
)

func serveCompute(method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	ServeComputeAsset(rec, req)
	return rec
}

func TestServeComputeWorker(t *testing.T) {
	compute.RegisterWorker("route-worker", []byte("self.onmessage=function(){}"))
	asset, _ := compute.LookupWorker("route-worker")
	rec := serveCompute(http.MethodGet, "/__gofastr/compute/route-worker.js?v="+asset.Hash(), nil)
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != "application/javascript; charset=utf-8" ||
		rec.Header().Get("Content-Security-Policy") != "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'self'" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		rec.Body.String() != "self.onmessage=function(){}" {
		t.Fatalf("unexpected worker response: code=%d hdr=%v body=%q", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestServeComputeWASM(t *testing.T) {
	wasm := []byte("\x00asm\x01\x00\x00\x00")
	compute.RegisterWASM("route-wasm", wasm)
	asset, _ := compute.LookupWASM("route-wasm")
	rec := serveCompute(http.MethodGet, "/__gofastr/compute/route-wasm.wasm?v="+asset.Hash(), nil)
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != "application/wasm" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		rec.Body.String() != string(wasm) {
		t.Fatalf("unexpected wasm response: code=%d ct=%q cc=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
}

func TestServeComputeUnknown(t *testing.T) {
	for _, path := range []string{"/__gofastr/compute/missing.js", "/__gofastr/compute/missing.wasm", "/__gofastr/compute/nested/name.js", "/__gofastr/compute/name.txt"} {
		t.Run(path, func(t *testing.T) {
			if rec := serveCompute(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
				t.Fatalf("status=%d want 404", rec.Code)
			}
		})
	}
}

func TestComputeManifestScript(t *testing.T) {
	compute.RegisterWorker("manifest-pair", []byte("worker"))
	compute.RegisterWASM("manifest-pair", []byte("wasm"))
	script := ComputeManifestScript()
	if !strings.HasPrefix(script, `<script type="application/json" id="gofastr-compute-assets">`) {
		t.Fatalf("unexpected script: %q", script)
	}
	var manifest map[string]compute.Versions
	if err := json.Unmarshal([]byte(script[strings.IndexByte(script, '>')+1:strings.LastIndex(script, "</script>")]), &manifest); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	if entry := manifest["manifest-pair"]; entry.JS == "" || entry.WASM == "" || !strings.Contains(RuntimeModuleManifestScript(), script) {
		t.Fatalf("manifest mismatch: entry=%+v", entry)
	}
}

func TestComputeManifestEscapesClosingScript(t *testing.T) {
	script := computeManifestScript(map[string]compute.Versions{"x": {JS: "</script><script>alert(1)</script>"}})
	inner := script[strings.IndexByte(script, '>')+1 : strings.LastIndex(script, "</script>")]
	var got map[string]compute.Versions
	if strings.Contains(inner, "</") || json.Unmarshal([]byte(inner), &got) != nil || got["x"].JS != "</script><script>alert(1)</script>" {
		t.Fatalf("escaped manifest invalid: %q", inner)
	}
}

func TestServeComputeStaleVersionIsNotImmutable(t *testing.T) {
	compute.RegisterWorker("route-stale", []byte("self.onmessage=null"))
	asset, _ := compute.LookupWorker("route-stale")
	for _, q := range []string{"?v=0123456789abcdef", ""} {
		rec := serveCompute(http.MethodGet, "/__gofastr/compute/route-stale.js"+q, nil)
		if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("ETag") != `"`+asset.Hash()+`"` {
			t.Errorf("%q: cc=%q etag=%q", q, rec.Header().Get("Cache-Control"), rec.Header().Get("ETag"))
		}
	}
	rec := serveCompute(http.MethodGet, "/__gofastr/compute/route-stale.js", map[string]string{"If-None-Match": `"` + asset.Hash() + `"`})
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("304 mismatch: status=%d body=%d", rec.Code, rec.Body.Len())
	}
}

var testComputeFSAssets = fstest.MapFS{
	"worker.js":          {Data: []byte("self.onmessage = () => {};")},
	"runtime.mjs":        {Data: []byte("export const x = 1;")},
	"engine.wasm":        {Data: []byte("\x00asm\x01\x00\x00\x00")},
	"model/config.json":  {Data: []byte(`{"ok":true}`)},
	"model/weights.onnx": {Data: []byte("onnx-bytes")},
	"model/vocab.txt":    {Data: []byte("hello\n")},
	"pipe":               {Data: []byte("x"), Mode: fs.ModeNamedPipe},
	".env":               {Data: []byte("SECRET=1")},
	".git/config":        {Data: []byte("[core]")},
}

func TestServeComputeFS(t *testing.T) {
	compute.RegisterFS("fs-assets", testComputeFSAssets)
	for _, tc := range []struct {
		file, wantType string
		wantCSP        bool
	}{
		{"worker.js", "text/javascript; charset=utf-8", true},
		{"runtime.mjs", "text/javascript; charset=utf-8", true},
		{"engine.wasm", "application/wasm", false},
		{"model/config.json", "application/json", false},
		{"model/weights.onnx", "application/octet-stream", false},
		{"model/vocab.txt", "text/plain; charset=utf-8", false},
	} {
		assertComputeFSFile(t, tc.file, tc.wantType, tc.wantCSP)
	}
	if rec := serveCompute(http.MethodPost, "/__gofastr/compute/fs-assets/runtime.mjs", nil); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST status=%d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	for _, bad := range []string{
		"/__gofastr/compute/fs-assets/model", "/__gofastr/compute/fs-assets/model/",
		"/__gofastr/compute/fs-assets/runtime.mjs/.", "/__gofastr/compute/fs-assets/./runtime.mjs",
		"/__gofastr/compute/fs-assets/pipe", "/__gofastr/compute/fs-assets/../secret",
		"/__gofastr/compute/fs-assets/model\\config.json", "/__gofastr/compute/fs-assets/.env",
		"/__gofastr/compute/fs-assets/.git/config", "/__gofastr/compute/fs-assets/runtime.mjs::$DATA",
		"/__gofastr/compute/missing-fs/config.json",
	} {
		if rec := serveCompute(http.MethodGet, bad, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%q: status=%d want 404", bad, rec.Code)
		}
	}
}

func assertComputeFSFile(t *testing.T, file, wantType string, wantCSP bool) {
	t.Helper()
	rec := serveCompute(http.MethodGet, "/__gofastr/compute/fs-assets/"+file, nil)
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != wantType || rec.Header().Get("Cache-Control") != "no-cache" || len(etag) < 3 {
		t.Fatalf("%s: status=%d ct=%q cc=%q etag=%q", file, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), etag)
	}
	if wantCSP && rec.Header().Get("Content-Security-Policy") != computeWorkerCSP {
		t.Fatalf("%s: CSP=%q", file, rec.Header().Get("Content-Security-Policy"))
	}
	hash := strings.Trim(etag, `"`)
	if imm := serveCompute(http.MethodGet, "/__gofastr/compute/fs-assets/"+file+"?v="+hash, nil); imm.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("%s ?v= cc=%q", file, imm.Header().Get("Cache-Control"))
	}
	if stale := serveCompute(http.MethodGet, "/__gofastr/compute/fs-assets/"+file+"?v=stale", nil); stale.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("%s stale cc=%q", file, stale.Header().Get("Cache-Control"))
	}
	if rec304 := serveCompute(http.MethodGet, "/__gofastr/compute/fs-assets/"+file, map[string]string{"If-None-Match": etag}); rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("%s 304: status=%d body=%d", file, rec304.Code, rec304.Body.Len())
	}
}

var computeDirFSTestSeq atomic.Uint64

func TestServeComputeFSConfinesDirFSAndRefreshesETag(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	secretPath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(subDir, "config.json")
	writeFileAt(t, cfgPath, `{"v":"aaa"}`, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	name := "dirfs-" + strconv.FormatUint(computeDirFSTestSeq.Add(1), 10)
	subFS, err := fs.Sub(os.DirFS(root), "sub")
	if err != nil {
		t.Fatal(err)
	}
	compute.RegisterFS(name, subFS)

	rec1 := serveCompute(http.MethodGet, "/__gofastr/compute/"+name+"/config.json", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial get=%d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if rec412 := serveCompute(http.MethodGet, "/__gofastr/compute/"+name+"/config.json", map[string]string{"If-Match": `"wrong"`, "If-None-Match": etag1}); rec412.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match mismatch=%d, want 412", rec412.Code)
	}
	writeFileAt(t, cfgPath, `{"v":"bbb"}`, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	if rec2 := serveCompute(http.MethodGet, "/__gofastr/compute/"+name+"/config.json", map[string]string{"If-None-Match": etag1}); rec2.Code != http.StatusOK || rec2.Header().Get("ETag") == etag1 || rec2.Body.String() != `{"v":"bbb"}` {
		t.Fatalf("replaced file: code=%d etag=%q body=%q", rec2.Code, rec2.Header().Get("ETag"), rec2.Body.String())
	}
	assertComputeFSSymlinkRefusal(t, root, subDir, outside, secretPath, name)
	emptyName := "empty-" + strconv.FormatUint(computeDirFSTestSeq.Add(1), 10)
	compute.RegisterFS(emptyName, os.DirFS(""))
	if rec := serveCompute(http.MethodGet, "/__gofastr/compute/"+emptyName+"/compute.go", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("empty DirFS served cwd: %d", rec.Code)
	}
}

func assertComputeNotServed(t *testing.T, path, secret string) {
	t.Helper()
	if rec := serveCompute(http.MethodGet, path, nil); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("%s escaped: status=%d body=%q", path, rec.Code, rec.Body.String())
	}
}

func assertComputeFSSymlinkRefusal(t *testing.T, root, subDir, outside, secretPath, name string) {
	t.Helper()
	if err := os.Symlink(secretPath, filepath.Join(subDir, "escape.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	assertComputeNotServed(t, "/__gofastr/compute/"+name+"/escape.txt", "top-secret")
	privDir := filepath.Join(root, "private")
	if err := os.MkdirAll(privDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privDir, "secret.txt"), []byte("sibling-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Symlink(filepath.Join("..", "private", "secret.txt"), filepath.Join(subDir, "sibling.txt")) == nil {
		assertComputeNotServed(t, "/__gofastr/compute/"+name+"/sibling.txt", "sibling-secret")
	}
	if os.Symlink(outside, filepath.Join(root, "sublink")) != nil {
		return
	}
	subEscFS, err := fs.Sub(os.DirFS(root), "sublink")
	if err != nil {
		t.Fatal(err)
	}
	escName := name + "-sub"
	if len(escName) > 64 {
		escName = escName[:64]
	}
	compute.RegisterFS(escName, subEscFS)
	assertComputeNotServed(t, "/__gofastr/compute/"+escName+"/secret.txt", "top-secret")
}

func writeFileAt(t *testing.T, path, content string, ts time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatal(err)
	}
}
