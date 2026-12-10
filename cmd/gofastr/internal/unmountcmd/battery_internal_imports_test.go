package unmountcmd

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

// Batteries that already import a gofastr internal/ package, so unmount
// refuses them. Every other battery stays unmountable: a shared helper
// it needs is promoted to a stdlib-only core/ leaf (never imported from
// internal/, see framework/docs/content/unmount.md).
var batteriesImportingInternal = map[string]bool{
	"admin": true, "cache": true, "desktop": true, "email": true,
	"log": true, "rtc": true, "search": true, "semantic": true,
	"service": true, "sitesearch": true, "telemetry": true,
}

//gofastr:test-reads battery/
func TestUnmountableBatteriesImportNoInternal(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "battery")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	internal := project.GofastrModule + "/internal/"
	for _, e := range entries {
		if !e.IsDir() || batteriesImportingInternal[e.Name()] {
			continue
		}
		checkBatteryNoInternalImports(t, filepath.Join(root, e.Name()), e.Name(), internal)
	}
}

func checkBatteryNoInternalImports(t *testing.T, dir, name, internal string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		return checkFileNoInternalImports(t, path, name, internal)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkFileNoInternalImports(t *testing.T, path, name, internal string) error {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		return err
	}
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); strings.HasPrefix(p, internal) {
			t.Errorf("%s imports %s: battery/%s would stop being unmountable; promote the helper to a core/ leaf instead", path, p, name)
		}
	}
	return nil
}
