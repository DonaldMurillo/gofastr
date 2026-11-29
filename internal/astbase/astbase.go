// Package astbase holds go/ast helpers that framework/contracts and
// internal/analyzers both need; it imports nothing but go/ast.
package astbase

import "go/ast"

// RecvBaseName returns the identifier of fd's T or *T receiver, or "" for
// none and for a generic receiver (see RecvBaseNameGeneric).
func RecvBaseName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	var t ast.Expr
	switch r := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		t = r.X
	case *ast.Ident:
		t = r
	default:
		return ""
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// RecvBaseNameGeneric returns the identifier at the base of fd's receiver
// type, unwrapping pointers, parentheses and type arguments, or "".
func RecvBaseNameGeneric(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	return recvBaseIdent(fd.Recv.List[0].Type)
}

func recvBaseIdent(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return recvBaseIdent(v.X)
	case *ast.ParenExpr:
		return recvBaseIdent(v.X)
	case *ast.IndexExpr:
		return recvBaseIdent(v.X)
	case *ast.IndexListExpr:
		return recvBaseIdent(v.X)
	}
	return ""
}
