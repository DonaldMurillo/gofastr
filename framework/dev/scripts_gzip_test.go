package dev

//gofastr:test-reads framework/dev/layoutlayer.js framework/dev/livereload.js

import (
	"bytes"
	"os"
	"testing"
)

func TestDevScriptsGzipParity(t *testing.T) {
	for _, tc := range []struct {
		file string
		got  []byte
	}{
		{"layoutlayer.js", layoutLayerJS()},
		{"livereload.js", []byte(liveReloadJS())},
	} {
		want, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		if !bytes.Equal(tc.got, want) {
			t.Errorf("%s.gz differs from %s (got %d B, want %d B); run `go generate ./framework/dev`", tc.file, tc.file, len(tc.got), len(want))
		}
	}
}
