//go:build linux && (amd64 || arm64)

package linux

//gofastr:test-reads activation_linux.go
//gofastr:test-reads tray_variant_linux.go

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func parseFuncsByName(t *testing.T, filename string) map[string]*ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filename, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}

func hasDirective(fn *ast.FuncDecl, directive string) bool {
	if fn == nil || fn.Doc == nil {
		return false
	}
	for _, c := range fn.Doc.List {
		if c.Text == directive {
			return true
		}
	}
	return false
}

func isDirectUintptrUnsafePointer(expr ast.Expr) bool {
	conv, ok := expr.(*ast.CallExpr)
	if !ok || len(conv.Args) != 1 {
		return false
	}
	kind, ok := conv.Fun.(*ast.Ident)
	ptr, ptrOK := conv.Args[0].(*ast.CallExpr)
	if !ok || kind.Name != "uintptr" || !ptrOK || len(ptr.Args) != 1 {
		return false
	}
	sel, ok := ptr.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qual, ok := sel.X.(*ast.Ident)
	return ok && qual.Name == "unsafe" && sel.Sel.Name == "Pointer"
}

func matchDirectCallArg(call *ast.CallExpr, calleeName, firstLit string, argIdx int) (ast.Expr, bool) {
	if len(call.Args) <= argIdx {
		return nil, false
	}
	callee, ok := call.Fun.(*ast.Ident)
	if !ok || callee.Name != calleeName {
		return nil, false
	}
	if firstLit != "" {
		if name, ok := call.Args[0].(*ast.BasicLit); !ok || name.Value != firstLit {
			return nil, false
		}
		if lit, ok := call.Args[argIdx].(*ast.BasicLit); ok && lit.Value == "0" {
			return nil, false
		}
	}
	return call.Args[argIdx], true
}

func inspectDirectCallConversion(body *ast.BlockStmt, calleeName, firstLit string, argIdx int, onBad func()) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		arg, matched := matchDirectCallArg(call, calleeName, firstLit, argIdx)
		if !matched {
			return true
		}
		if isDirectUintptrUnsafePointer(arg) {
			found = true
		} else if onBad != nil {
			onBad()
		}
		return true
	})
	return found
}

func TestActivationPointerEscapeContract(t *testing.T) {
	funcs := parseFuncsByName(t, "activation_linux.go")
	for fn, directive := range map[string]string{
		"activationCall":       "//go:uintptrescapes",
		"activationStringCall": "//go:uintptrescapes",
		"activationCString":    "//go:noinline",
	} {
		if !hasDirective(funcs[fn], directive) {
			t.Errorf("%s must retain %s", fn, directive)
		}
	}
	tuple := funcs["activationTuple"]
	if tuple == nil {
		t.Fatal("activationTuple is missing")
	}
	found := inspectDirectCallConversion(tuple.Body, "activationCall", `"g_variant_new_tuple"`, 1, func() {
		t.Error("tuple backing pointer must use uintptr(unsafe.Pointer(...)) directly in annotated activationCall")
	})
	if !found {
		t.Error("no direct tuple backing-array conversion reaches annotated activationCall")
	}
}

func TestTrayPointerEscapeContract(t *testing.T) {
	funcs := parseFuncsByName(t, "tray_variant_linux.go")
	if !hasDirective(funcs["trayCall"], "//go:uintptrescapes") {
		t.Fatal("trayCall must retain //go:uintptrescapes")
	}
	for fn, idx := range map[string]int{"trayTuple": 1, "trayArray": 2, "trayBytes": 2} {
		decl := funcs[fn]
		if decl == nil {
			t.Fatalf("%s is missing", fn)
		}
		if !inspectDirectCallConversion(decl.Body, "trayCall", "", idx, nil) {
			t.Errorf("%s must convert its Go backing pointer directly inside annotated trayCall", fn)
		}
	}
}
