package dev

//gofastr:test-reads framework/dev/livereload.js framework/dev/layoutlayer.js

import (
	"bytes"
	"os"
	"testing"
)

// TestDevScriptsGzipParity ensures the embedded gzipped dev scripts stay
// byte-for-byte identical to their source JS files in framework/dev/.
func TestDevScriptsGzipParity(t *testing.T) {
	cases := []struct {
		file string
		got  []byte
	}{
		{"livereload.js", []byte(liveReloadJS())},
		{"layoutlayer.js", layoutLayerJS()},
	}
	for _, tc := range cases {
		want, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		if !bytes.Equal(tc.got, want) {
			t.Errorf("%s.gz does not match %s (got %d bytes, want %d bytes); regenerate the .gz archive", tc.file, tc.file, len(tc.got), len(want))
		}
	}
}
