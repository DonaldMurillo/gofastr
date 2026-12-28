package uinoderender

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestRendererCoversEveryComponentKind(t *testing.T) {
	sc := parseUIPackage(t)
	f, err := parser.ParseFile(token.NewFileSet(), "renderer.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "renderNode" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if cc, ok := n.(*ast.CaseClause); ok {
				for _, e := range cc.List {
					if sel, ok := e.(*ast.SelectorExpr); ok {
						cases[sel.Sel.Name] = true
					}
				}
			}
			return true
		})
	}
	if len(cases) == 0 {
		t.Fatal("renderNode has no case per component kind")
	}
	for comp, wire := range sc.wireNames {
		if strings.HasPrefix(comp, "Comp") && !cases[comp] {
			t.Errorf("component %s (= %q) validates but renderNode has no case for it", comp, wire)
		}
	}
	for comp := range cases {
		if _, ok := sc.decoders[comp]; !ok {
			t.Errorf("renderNode handles %s, which componentDecoders does not accept", comp)
		}
	}
}
