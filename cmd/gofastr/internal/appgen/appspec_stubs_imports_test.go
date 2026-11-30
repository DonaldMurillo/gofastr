package appgen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

// stubs.go imports a package only when a stub it emits uses it, so a spec whose every stub of a kind is skipped still compiles.
func TestStubsImportOnlyWhatTheEmittedStubsUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		bp   appspec.AppSpec
	}{
		{"only a skipped hook", appspec.AppSpec{Hooks: []appspec.AppSpecHook{{ID: "bad", Entity: "posts", When: "before_create", Handler: "os.Exit"}}}},
		{"only a skipped middleware", appspec.AppSpec{Middleware: []appspec.AppSpecNamedStub{{Name: "2bad"}}}},
		{"only a skipped plugin", appspec.AppSpec{Plugins: []appspec.AppSpecNamedStub{{Name: "9bad"}}}},
		{"a skipped and a kept stub of each kind", appspec.AppSpec{
			Hooks:      []appspec.AppSpecHook{{ID: "bad", Handler: "os.Exit"}, {ID: "good", Handler: "auditPost"}},
			Middleware: []appspec.AppSpecNamedStub{{Name: "2bad"}, {Name: "audit"}},
			Plugins:    []appspec.AppSpecNamedStub{{Name: "9bad"}, {Name: "metrics"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := RenderAppSpecStubs(tc.bp)
			f, err := parser.ParseFile(token.NewFileSet(), "stubs.go", src, 0)
			if err != nil {
				t.Fatalf("stubs.go does not parse: %v\n%s", err, src)
			}
			used := map[string]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok {
						used[id.Name] = true
					}
				}
				return true
			})
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if name := path.Base(p); !used[name] {
					t.Errorf("stubs.go imports %s and does not use it, so it does not compile:\n%s", p, src)
				}
			}
		})
	}
}
