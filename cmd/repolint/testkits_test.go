package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// testKits are the packages only test code may import, so none links into
// a shipped binary. except lists directories whose non-test files may
// import the kit: another test kit, or the kit's own subpackages.
var testKits = []struct{ path, except string }{
	{"cmd/gofastr/internal/clitest", "cmd/gofastr/internal/clitest/"},
	{"framework/internal/jpegtest", ""},
	{"framework/internal/layouttest", ""},
	{"framework/internal/ownertest", "framework/internal/pmtestkit/"},
	{"framework/internal/pmtestkit", ""},
	{"framework/internal/pngtest", ""},
	{"framework/internal/wstest", ""},
	{"internal/handlertest", ""},
	{"internal/linuxbundle/linuxbundletest", ""},
	{"internal/outputtest", "cmd/gofastr/internal/clitest/"},
	{"internal/servertest", ""},
	{"internal/sqltest", ""},
	{"internal/streamtest", ""},
	{"internal/treetest", ""},
	{"internal/winversion/winversiontest", ""},
}

const modulePath = "github.com/DonaldMurillo/gofastr/"

//gofastr:test-reads *.go
func TestTestKitsAreImportedOnlyByTests(t *testing.T) {
	root := filepath.Join("..", "..")
	kits := map[string]string{}
	for _, k := range testKits {
		kits[modulePath+k.path] = k.except
	}
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "node_modules" || name == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		checked++
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if except, ok := kits[p]; ok && (except == "" || !strings.HasPrefix(rel, except)) {
				t.Errorf("%s imports the test kit %s outside a _test.go file", rel, strings.TrimPrefix(p, modulePath))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 1000 {
		t.Fatalf("checked %d non-test Go files: the walk missed the tree", checked)
	}
	for _, k := range testKits {
		if m, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(k.path), "*.go")); len(m) == 0 {
			t.Errorf("test kit %s has no Go files: the table names a package that moved", k.path)
		}
	}
}
