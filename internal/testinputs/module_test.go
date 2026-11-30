package testinputs

import (
	"path/filepath"
	"strings"
	"testing"
)

// internal/filelock builds from golang.org/x/sys, whose module-cache directory is never read.
func TestCommandSkipsOtherModules(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range Command(t, "github.com/DonaldMurillo/gofastr/internal/filelock") {
		if !strings.HasPrefix(p, root+string(filepath.Separator)) {
			t.Errorf("read %s, outside the main module", p)
		}
	}
}
