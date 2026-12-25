package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

//gofastr:test-reads core/i18n/cldr_langnames.bin.gz

func TestEncodeLangNamesBinMatchesCheckedInFile(t *testing.T) {
	got, err := encodeLangNamesBin()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join("..", "..", "cldr_langnames.bin.gz")
	want, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("encodeLangNamesBin() output (%d B) differs from %s (%d B)", len(got), wantPath, len(want))
	}
}
