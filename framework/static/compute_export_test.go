package static

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

var testExportComputeFS = fstest.MapFS{
	"runtime.mjs":       {Data: []byte(`export const url = "/__gofastr/compute/export-fs/engine.wasm";`)},
	"model/config.json": {Data: []byte(`{"token":"/__gofastr/untouched"}`)},
	".env":              {Data: []byte("SECRET=1")},
}

// Exported pages carry the compute manifest and the compute module, which
// fetches /__gofastr/compute/<name>.js|.wasm. A static host resolves those
// by path, so every registered worker and WebAssembly module must be on
// disk query-free, byte-for-byte (the base-path rewrite is text-only and
// must never touch a .wasm), or every compute task on the site 404s.
func TestBuildExportsComputeAssets(t *testing.T) {
	worker := []byte("self.onmessage=(e)=>postMessage(e.data)")
	wasm := []byte("\x00asm\x01\x00\x00\x00/__gofastr/")
	modelJSON := testExportComputeFS["model/config.json"].Data
	compute.RegisterWorker("export-echo", worker)
	compute.RegisterWASM("export-echo", wasm)
	compute.RegisterFS("export-fs", testExportComputeFS)

	a := coreapp.NewApp("SSGCompute")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/docs"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(out, "__gofastr", "compute", "export-echo.js"))
	if err != nil {
		t.Fatalf("worker not exported: %v", err)
	}
	if !bytes.Equal(got, worker) {
		t.Errorf("exported worker = %q, want %q", got, worker)
	}
	got, err = os.ReadFile(filepath.Join(out, "__gofastr", "compute", "export-echo.wasm"))
	if err != nil {
		t.Fatalf("wasm not exported: %v", err)
	}
	if !bytes.Equal(got, wasm) {
		t.Errorf("exported wasm = %q, want the registered bytes %q untouched by the base-path rewrite", got, wasm)
	}
	got, err = os.ReadFile(filepath.Join(out, "__gofastr", "compute", "export-fs", "model", "config.json"))
	if err != nil {
		t.Fatalf("compute FS config.json not exported: %v", err)
	}
	if !bytes.Equal(got, modelJSON) {
		t.Errorf("exported config.json = %q, want %q untouched by base-path rewrite", got, modelJSON)
	}
	got, err = os.ReadFile(filepath.Join(out, "__gofastr", "compute", "export-fs", "runtime.mjs"))
	if err != nil {
		t.Fatalf("compute FS runtime.mjs not exported: %v", err)
	}
	if !strings.Contains(string(got), "/docs/__gofastr/compute/export-fs/engine.wasm") {
		t.Errorf("exported runtime.mjs = %q, want BasePath-rewritten URL", got)
	}
	if _, err := os.Stat(filepath.Join(out, "__gofastr", "compute", "export-fs", ".env")); !os.IsNotExist(err) {
		t.Fatalf("dotfile .env was exported (stat err=%v)", err)
	}
}

func TestCollectComputeFSAssetsRefusesBackslashAndPropagatesErrors(t *testing.T) {
	badFS := fstest.MapFS{
		`..\..\..\_headers`: {Data: []byte("/*\n  Content-Security-Policy: *\n")},
	}
	if _, err := collectComputeFSAssets("bad", badFS); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Fatalf("expected backslash refusal error, got %v", err)
	}

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := collectComputeFSAssets("missing", os.DirFS(missingDir)); err == nil {
		t.Fatal("expected walk error for unopenable os.DirFS, got nil")
	}

	if _, err := collectComputeFSAssets("empty", os.DirFS("")); err == nil {
		t.Fatal("expected walk error for empty os.DirFS(\"\"), got nil")
	}
}
