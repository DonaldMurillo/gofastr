// Package needstest checks that a package of handlers can reach nothing its rows do not name.
package needstest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/DonaldMurillo/gofastr/"

// Allowed is what Sealed lets a package import. Nothing here opens a database, a file, a connection or the environment.
var Allowed = []string{
	"bytes", "cmp", "context", "encoding/base64", "encoding/hex", "encoding/json", "errors", "fmt", "iter", "maps",
	"math", "math/big", "regexp", "slices", "sort", "strconv", "strings", "time", "unicode", "unicode/utf8",
	module + "core/i18n", module + "core/schema", module + "framework/crud", module + "framework/experimental/needs",
}

// environment names what an allowed package still reads from the server's environment or files.
var environment = map[string][]string{
	module + "core/i18n": {"EnvLocale"},
	"time":               {"LoadLocation", "Local"},
}

// Sealed fails t for each non-test import of the package under test that is not in Allowed or extra, and for i18n.EnvLocale,
// time.LoadLocation and time.Local, which extra can hold too.
func Sealed(t testing.TB, extra ...string) {
	t.Helper()
	for _, refused := range imports(t, ".") {
		if !slices.Contains(Allowed, refused) && !slices.Contains(extra, refused) {
			t.Errorf("this package uses %s, so its functions can reach what their rows do not name", refused)
		}
	}
}

func imports(t testing.TB, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range files {
		if !strings.HasSuffix(name, "_test.go") {
			out = append(out, importsOf(t, name)...)
		}
	}
	if len(out) == 0 {
		t.Fatal("found no import to check")
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func importsOf(t testing.TB, name string) (out []string) {
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, path)
		for _, name := range environment[path] {
			if uses(file, localName(spec, path), name) {
				out = append(out, path+"."+name)
			}
		}
	}
	return out
}

func localName(spec *ast.ImportSpec, path string) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	return path[strings.LastIndexByte(path, '/')+1:]
}

// uses reports whether file names pkg.name. After a dot import any name like it counts.
func uses(file *ast.File, pkg, name string) (found bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			of, ok := n.X.(*ast.Ident)
			found = found || ok && of.Name == pkg && n.Sel.Name == name
		case *ast.Ident:
			found = found || pkg == "." && n.Name == name
		}
		return !found
	})
	return found
}
