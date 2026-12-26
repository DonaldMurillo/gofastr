package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

//gofastr:test-reads core/i18n/cldr_langnames.bin.gz

func gunzip(t *testing.T, gz []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		_ = zr.Close()
		t.Fatal(err)
	}
	if err := zr.Close(); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEncodeLangNamesBinMatchesCheckedInFile(t *testing.T) {
	gotGZ, err := encodeLangNamesBin()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join("..", "..", "cldr_langnames.bin.gz")
	wantGZ, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	got := gunzip(t, gotGZ)
	want := gunzip(t, wantGZ)
	if !bytes.Equal(got, want) {
		t.Fatalf("encodeLangNamesBin() payload (%d B) differs from %s (%d B); run `go run ./core/i18n/internal/cldrgen` from the repo root", len(got), wantPath, len(want))
	}
}
