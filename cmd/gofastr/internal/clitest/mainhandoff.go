package clitest

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
)

// MainHandsOff returns an error unless the Go source src declares func
// main as the single statement framework.MainFunc(buildApp), so the
// setupexit analyzer checks every setup line from buildApp down.
func MainHandsOff(src []byte) error {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		return err
	}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != "main" {
			continue
		}
		if len(fd.Body.List) == 1 && isMainFuncCall(fd.Body.List[0]) {
			return nil
		}
		return errors.New("func main is not the single statement framework.MainFunc(buildApp)")
	}
	return errors.New("no func main")
}

func isMainFuncCall(stmt ast.Stmt) bool {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "MainFunc" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	arg, argOK := call.Args[0].(*ast.Ident)
	return ok && argOK && pkg.Name == "framework" && arg.Name == "buildApp"
}
