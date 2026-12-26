package wasmhost

//gofastr:test-reads internal/wasmhost/vendor/sqlite3.wasm

import (
	"bytes"
	"os"
	"testing"
)

func TestSQLiteWasmGzipParity(t *testing.T) {
	want, err := os.ReadFile("vendor/sqlite3.wasm")
	if err != nil {
		t.Fatalf("read vendor/sqlite3.wasm: %v", err)
	}
	got := sqliteWasmBytes()
	if !bytes.Equal(got, want) {
		t.Fatalf("vendor/sqlite3.wasm.gz differs from vendor/sqlite3.wasm (got %d B, want %d B); run `go generate ./internal/wasmhost`", len(got), len(want))
	}
}
