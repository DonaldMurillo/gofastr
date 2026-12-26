package ui

//gofastr:test-reads framework/ui/dictate.js framework/ui/dictate-audio.js framework/ui/dictate-ui.js

import (
	"os"
	"testing"
)

func TestDictateAssetsArchiveMatchesDisk(t *testing.T) {
	for _, tc := range []struct {
		file string
		got  string
	}{
		{"dictate.js", dictateJS},
		{"dictate-audio.js", dictateAudioJS},
		{"dictate-ui.js", dictateUIJS},
	} {
		want, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		if tc.got != string(want) {
			t.Errorf("%s differs from dictate_assets.tar.gz (got %d B, want %d B); run `go generate ./framework/ui`", tc.file, len(tc.got), len(want))
		}
	}
}
