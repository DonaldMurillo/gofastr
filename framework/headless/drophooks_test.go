//gofastr:test-reads /framework/ /core-ui/ /battery/ /examples/
package headless

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDropHooksHaveOneWriter keeps the drop module's hook attributes
// written in upload.go alone: FileUpload, ui.FileDropzone and any other
// drop root take them from DropHooks, DropListHooks and DropStatusHooks.
func TestDropHooksHaveOneWriter(t *testing.T) {
	own := filepath.Join("..", "headless", "upload.go")
	for _, dir := range []string{"..", filepath.Join("..", "..", "core-ui"), filepath.Join("..", "..", "battery"), filepath.Join("..", "..", "examples")} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || path == own {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), `"data-hui-drop`) {
				t.Errorf("%s writes a data-hui-drop hook itself; take it from headless.DropHooks, DropListHooks or DropStatusHooks", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("the hooks' writer moved: %v", err)
	}
}
