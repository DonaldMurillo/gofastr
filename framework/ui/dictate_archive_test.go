package ui

//gofastr:test-reads framework/ui/dictate.js framework/ui/dictate-audio.js framework/ui/dictate-ui.js

import (
	"os"
	"testing"
)

func TestDictateAssetsArchiveMatchesDisk(t *testing.T) {
	for _, file := range []string{"dictate.js", "dictate-audio.js", "dictate-ui.js"} {
		got := dictateAssetsFS.MustString(file)
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got != string(want) {
			t.Errorf("%s differs from dictate_assets.tar.gz (got %d B, want %d B); run `go generate ./framework/ui`", file, len(got), len(want))
		}
	}
}
