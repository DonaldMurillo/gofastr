// Package discardmutator reports a discarded security-state mutation (a
// Delete, Revoke, Mark*, Burn, Purge, Invalidate, Expire or Reset on a
// store, session, token, verifier, manager, registry or cache) followed
// by a success response: a failed mutation is then acknowledged as done.
// Check the result and answer the failure.
package discardmutator

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

const Doc = "report discarded security-state mutations (store Delete/Revoke/Mark*/Burn/Purge/Invalidate/Expire/Reset) followed by a success response"

var Analyzer = &analysis.Analyzer{
	Name: "discardmutator",
	Doc:  Doc,
	Run:  run,
}

var receiverRe = regexp.MustCompile(`(?i)(store|session|token|verifier|manager|registry|cache)`)

func run(pass *analysis.Pass) (any, error) {
	rw := responseWriterIface(pass)
	for _, b := range astx.AllBodies(pass.Files...) {
		scanBody(pass, b, rw)
	}
	return nil, nil
}

type discardSite struct {
	pos  token.Pos
	what string
}

func scanBody(pass *analysis.Pass, body *ast.BlockStmt, rw *types.Interface) {
	var discards []discardSite
	var writes []token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		switch st := n.(type) {
		case *ast.AssignStmt:
			if !allBlank(st) {
				return true
			}
			for _, rhs := range st.Rhs {
				if what, ok := mutatorCall(pass, rhs); ok {
					discards = append(discards, discardSite{pos: st.Pos(), what: what})
				}
			}
		case *ast.ExprStmt:
			call, ok := st.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			if what, ok := mutatorCall(pass, st.X); ok && callReturnsValue(pass, call) {
				discards = append(discards, discardSite{pos: st.Pos(), what: what})
			}
		case *ast.CallExpr:
			if successWrite(pass, st, rw) {
				writes = append(writes, st.Pos())
			}
		}
		return true
	})
	for _, d := range discards {
		for _, w := range writes {
			if w > d.pos {
				pass.Reportf(d.pos, "discardmutator: discarded result of %s is followed by a success response; a failed mutation would be acknowledged as success", d.what)
				break
			}
		}
	}
}

func allBlank(st *ast.AssignStmt) bool {
	if len(st.Lhs) == 0 {
		return false
	}
	for _, lhs := range st.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name != "_" {
			return false
		}
	}
	return true
}

func mutatorCall(pass *analysis.Pass, e ast.Expr) (string, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if !isMutator(sel.Sel.Name) {
		return "", false
	}
	text := types.ExprString(sel.X)
	if !receiverRe.MatchString(text) {
		return "", false
	}
	return text + "." + sel.Sel.Name, true
}

func isMutator(name string) bool {
	switch name {
	case "Delete", "Revoke", "Burn", "Purge", "Invalidate", "Expire", "Reset":
		return true
	}
	return strings.HasPrefix(name, "Mark")
}

func callReturnsValue(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn := callee(pass, call)
	if fn == nil {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Results().Len() > 0
}

func callee(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fn, ok := pass.TypesInfo.Uses[fun].(*types.Func); ok {
			return fn
		}
	case *ast.SelectorExpr:
		if fn, ok := pass.TypesInfo.Uses[fun.Sel].(*types.Func); ok {
			return fn
		}
	}
	return nil
}

func successWrite(pass *analysis.Pass, call *ast.CallExpr, rw *types.Interface) bool {
	if fn := callee(pass, call); fn != nil && fn.Pkg() != nil &&
		fn.Pkg().Path() == "net/http" && fn.Name() == "Redirect" {
		if len(call.Args) == 4 && implementsRW(pass.TypesInfo.TypeOf(call.Args[0]), rw) {
			return successCode(pass, call.Args[3])
		}
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !implementsRW(pass.TypesInfo.TypeOf(sel.X), rw) {
		return false
	}
	switch sel.Sel.Name {
	case "WriteHeader":
		return len(call.Args) == 1 && successCode(pass, call.Args[0])
	case "Write":
		return len(call.Args) == 1
	}
	return false
}

func successCode(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	v, ok := constant.Int64Val(tv.Value)
	return ok && v >= 200 && v <= 399
}

func responseWriterIface(pass *analysis.Pass) *types.Interface {
	for _, imp := range pass.Pkg.Imports() {
		if imp.Path() != "net/http" {
			continue
		}
		tn, ok := imp.Scope().Lookup("ResponseWriter").(*types.TypeName)
		if !ok {
			continue
		}
		if it, ok := tn.Type().Underlying().(*types.Interface); ok {
			return it
		}
	}
	return nil
}

func implementsRW(t types.Type, rw *types.Interface) bool {
	if t == nil || rw == nil {
		return false
	}
	if types.Implements(t, rw) {
		return true
	}
	if _, ok := t.(*types.Interface); ok {
		return false
	}
	return types.Implements(types.NewPointer(t), rw)
}
