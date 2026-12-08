package packages_test

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The local state is laid over the package with go list -overlay, so nothing is written here.
func TestFSShipsNoDotOrUnderscoreEntry(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub")
	if err := os.WriteFile(stub, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(wd, ".gofastr", "state.json"): stub,
		filepath.Join(wd, "_draft", "notes.txt"):    stub,
	}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "list", "-overlay", overlayPath, "-f", `{{join .EmbedFiles "\n"}}`, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	files := strings.Fields(string(out))
	if len(files) == 0 {
		t.Fatal("FS embeds nothing")
	}
	for _, f := range files {
		if strings.HasPrefix(f, ".") || strings.HasPrefix(f, "_") {
			t.Errorf("FS embeds %s, local state that must not ship in the binary", f)
		}
	}
}

// TestShippedPackagesImportNoInternal: gofastr generate package copies
// these files into an app's own module, where an import of this module's
// internal packages does not compile, test files included.
func TestShippedPackagesImportNoInternal(t *testing.T) {
	checked := 0
	err := fs.WalkDir(os.DirFS("."), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || !strings.Contains(path, "/") {
			return err
		}
		checked++
		for _, imp := range internalImports(t, path) {
			t.Errorf("%s imports %s, which an app's copy cannot import", path, imp)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("found no shipped Go file, so this test checks nothing")
	}
}

// internalImports returns path's imports of an internal package of this module.
func internalImports(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, imp := range f.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		if strings.HasPrefix(p, "github.com/DonaldMurillo/gofastr/") && (strings.Contains(p, "/internal/") || strings.HasSuffix(p, "/internal")) {
			bad = append(bad, p)
		}
	}
	return bad
}
