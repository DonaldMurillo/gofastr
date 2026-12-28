package wrapwriter

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

var latchSenders = map[string]bool{"Flush": true, "FlushError": true, "ReadFrom": true}

type methodIndex map[*types.Func]*ast.FuncDecl

func indexMethods(pass *analysis.Pass) methodIndex {
	out := methodIndex{}
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		if fd.Recv != nil && fn != nil {
			out[fn] = fd
		}
	})
	return out
}

func checkLatch(pass *analysis.Pass, name string, mset *types.MethodSet, methods methodIndex, recoverReads map[*types.Var]bool, reported map[ast.Node]bool) {
	checkSenders(pass, name, mset, methods, reported)
	checkReadFrom(pass, name, mset, methods, reported)
	checkEarlyLatch(pass, name, mset, methods, recoverReads, reported)
}

func checkSenders(pass *analysis.Pass, name string, mset *types.MethodSet, methods methodIndex, reported map[ast.Node]bool) {
	latches := latchFields(pass, mset, methods)
	if len(latches) == 0 {
		return
	}
	for i := range mset.Len() {
		fn, ok := mset.At(i).Obj().(*types.Func)
		if !ok || !latchSenders[fn.Name()] {
			continue
		}
		checkOneSender(pass, name, fn, latches, methods, reported)
	}
}

func checkOneSender(pass *analysis.Pass, name string, fn *types.Func, latches []*types.Var, methods methodIndex, reported map[ast.Node]bool) {
	fd := methods[fn]
	if fd == nil || reported[fd] || setsOwnFlag(pass, fd, methods, map[*ast.FuncDecl]bool{}) {
		return
	}
	var missing []string
	for _, v := range latches {
		if !sets(pass, fd, v, methods, map[*ast.FuncDecl]bool{}) {
			missing = append(missing, v.Name())
		}
	}
	if len(missing) > 0 {
		reported[fd] = true
		pass.Reportf(fd.Name.Pos(),
			"wrapwriter: %s.%s sends the response but leaves %s unset, which Write/WriteHeader latch; a WriteHeader after it (dropped by net/http) or a panic then records a status the client never got (latch it here, or call the method that does)",
			name, fn.Name(), strings.Join(missing, ", "))
	}
}

func checkReadFrom(pass *analysis.Pass, name string, mset *types.MethodSet, methods methodIndex, reported map[ast.Node]bool) {
	if mset.Lookup(nil, "ReadFrom") != nil {
		return
	}
	if wfd := passThroughWrite(pass, mset, methods); wfd != nil && !reported[wfd] {
		reported[wfd] = true
		pass.Reportf(wfd.Name.Pos(),
			"wrapwriter: %s forwards Write to the writer it wraps but declares no ReadFrom; io.Copy and http.ServeContent lose the connection's sendfile path behind it (forward ReadFrom with io.Copy(w.ResponseWriter, src), doing first what Write does)",
			name)
	}
}

func checkEarlyLatch(pass *analysis.Pass, name string, mset *types.MethodSet, methods methodIndex, recoverReads map[*types.Var]bool, reported map[ast.Node]bool) {
	fd := declared(mset, methods, "WriteHeader")
	if fd == nil {
		return
	}
	at := forwardIndex(pass, fd, "WriteHeader")
	if at < 0 {
		return
	}
	for _, st := range fd.Body.List[:at] {
		checkStmtEarlyLatch(pass, name, st, recoverReads, reported)
	}
}

func checkStmtEarlyLatch(pass *analysis.Pass, name string, st ast.Stmt, recoverReads map[*types.Var]bool, reported map[ast.Node]bool) {
	ast.Inspect(st, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, lhs := range as.Lhs {
			v := astx.FieldOf(pass, lhs)
			if v != nil && recoverReads[v] && isTrue(as.Rhs[i]) && !reported[lhs] {
				reported[lhs] = true
				pass.Reportf(lhs.Pos(),
					"wrapwriter: %s.WriteHeader sets %s before the forwarded WriteHeader returns, and a deferred recover reads it; net/http panics on an invalid code before sending anything, so that recover treats an unsent response as started (latch after the call returns)",
					name, v.Name())
			}
		}
		return true
	})
}

func declared(mset *types.MethodSet, methods methodIndex, name string) *ast.FuncDecl {
	sel := mset.Lookup(nil, name)
	if sel == nil {
		return nil
	}
	fn, _ := sel.Obj().(*types.Func)
	return methods[fn]
}

func recoverReadFields(pass *analysis.Pass) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	for body := range astx.DeferredBodies(pass, func(f *ast.File) bool { return !astx.IsTestFile(pass, f) }) {
		if !callsRecover(pass, body) {
			continue
		}
		ast.Inspect(body, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				if v := astx.FieldOf(pass, s); v != nil {
					out[v] = true
				}
			}
			return true
		})
	}
	return out
}

func callsRecover(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && astx.IsBuiltin(pass, call, "recover") {
			found = true
		}
		return !found
	})
	return found
}

func forwardIndex(pass *analysis.Pass, fd *ast.FuncDecl, method string) int {
	for i, st := range fd.Body.List {
		if stmtForwards(pass, st, method) {
			return i
		}
	}
	return -1
}

func stmtForwards(pass *analysis.Pass, st ast.Stmt, method string) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.BlockStmt:
			return false
		case *ast.CallExpr:
			if isWriterForwardCall(pass, x, method) {
				found = true
			}
		}
		return !found
	})
	return found
}

func isWriterForwardCall(pass *analysis.Pass, call *ast.CallExpr, method string) bool {
	s, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || s.Sel.Name != method {
		return false
	}
	inner, ok := ast.Unparen(s.X).(*ast.SelectorExpr)
	return ok && isWriterField(pass, inner)
}

func observing(pass *analysis.Pass, fd *ast.FuncDecl) bool {
	return forwardIndex(pass, fd, "Write") >= 0 || forwardIndex(pass, fd, "WriteHeader") >= 0
}

func latchFields(pass *analysis.Pass, mset *types.MethodSet, methods methodIndex) []*types.Var {
	var out []*types.Var
	seen := map[*types.Var]bool{}
	for _, name := range []string{"WriteHeader", "Write"} {
		fd := declared(mset, methods, name)
		if fd == nil || !observing(pass, fd) {
			continue
		}
		collectLatches(pass, fd, methods, map[*ast.FuncDecl]bool{}, func(v *types.Var) {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		})
	}
	return out
}

func collectLatches(pass *analysis.Pass, fd *ast.FuncDecl, methods methodIndex, seen map[*ast.FuncDecl]bool, add func(*types.Var)) {
	if seen[fd] {
		return
	}
	seen[fd] = true
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			collectAssignLatches(pass, x, add)
		case *ast.CallExpr:
			if callee := calledMethod(pass, x, methods); callee != nil {
				collectLatches(pass, callee, methods, seen, add)
			}
		}
		return true
	})
}

func collectAssignLatches(pass *analysis.Pass, as *ast.AssignStmt, add func(*types.Var)) {
	if len(as.Lhs) != len(as.Rhs) {
		return
	}
	for i, lhs := range as.Lhs {
		v := astx.FieldOf(pass, lhs)
		if v != nil && isLatchValue(pass, v, as.Rhs[i]) {
			add(v)
		}
	}
}

func isLatchValue(pass *analysis.Pass, v *types.Var, rhs ast.Expr) bool {
	if astx.IsBoolType(v.Type()) {
		return isTrue(rhs)
	}
	if astx.IsIntType(v.Type()) {
		tv, ok := pass.TypesInfo.Types[rhs]
		return ok && tv.Value != nil
	}
	return false
}

func setsOwnFlag(pass *analysis.Pass, fd *ast.FuncDecl, methods methodIndex, seen map[*ast.FuncDecl]bool) bool {
	recv := receiverObj(pass, fd)
	if recv == nil || seen[fd] {
		return false
	}
	seen[fd] = true
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if assignSetsRecvTrue(pass, x, recv) {
				found = true
			}
		case *ast.CallExpr:
			if callSetsOwnFlag(pass, x, recv, methods, seen) {
				found = true
			}
		}
		return !found
	})
	return found
}

func assignSetsRecvTrue(pass *analysis.Pass, as *ast.AssignStmt, recv types.Object) bool {
	if len(as.Lhs) != len(as.Rhs) {
		return false
	}
	for i, lhs := range as.Lhs {
		if s, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok && isTrue(as.Rhs[i]) && isObj(pass, s.X, recv) {
			return true
		}
	}
	return false
}

func callSetsOwnFlag(pass *analysis.Pass, call *ast.CallExpr, recv types.Object, methods methodIndex, seen map[*ast.FuncDecl]bool) bool {
	s, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !isObj(pass, s.X, recv) {
		return false
	}
	callee := calledMethod(pass, call, methods)
	return callee != nil && setsOwnFlag(pass, callee, methods, seen)
}

func sets(pass *analysis.Pass, fd *ast.FuncDecl, v *types.Var, methods methodIndex, seen map[*ast.FuncDecl]bool) bool {
	if seen[fd] {
		return false
	}
	seen[fd] = true
	recv := receiverObj(pass, fd)
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			found = assignTouchesField(pass, x, v)
		case *ast.CallExpr:
			found = callSetsField(pass, x, v, recv, methods, seen)
		}
		return !found
	})
	return found
}

func assignTouchesField(pass *analysis.Pass, as *ast.AssignStmt, v *types.Var) bool {
	for _, lhs := range as.Lhs {
		if astx.FieldOf(pass, lhs) == v {
			return true
		}
	}
	return false
}

func callSetsField(pass *analysis.Pass, call *ast.CallExpr, v *types.Var, recv types.Object, methods methodIndex, seen map[*ast.FuncDecl]bool) bool {
	if callee := calledMethod(pass, call, methods); callee != nil && sets(pass, callee, v, methods, seen) {
		return true
	}
	if recv == nil {
		return false
	}
	for _, a := range call.Args {
		if mentionsBare(pass, a, recv) {
			return true
		}
	}
	return false
}

func passThroughWrite(pass *analysis.Pass, mset *types.MethodSet, methods methodIndex) *ast.FuncDecl {
	fd := declared(mset, methods, "Write")
	if fd == nil || len(fd.Type.Params.List) != 1 || len(fd.Type.Params.List[0].Names) != 1 {
		return nil
	}
	param := pass.TypesInfo.Defs[fd.Type.Params.List[0].Names[0]]
	if param == nil {
		return nil
	}
	forwards, other := false, false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		s, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || s.Sel.Name != "Write" {
			return true
		}
		if isWriterForwardCall(pass, call, "Write") && len(call.Args) == 1 && isObj(pass, call.Args[0], param) {
			forwards = true
		} else {
			other = true
		}
		return true
	})
	if forwards && !other {
		return fd
	}
	return nil
}

func isWriterField(pass *analysis.Pass, e *ast.SelectorExpr) bool {
	v := astx.FieldOf(pass, e)
	if v == nil {
		return false
	}
	if _, ok := v.Type().Underlying().(*types.Interface); !ok {
		return false
	}
	return types.NewMethodSet(v.Type()).Lookup(nil, "WriteHeader") != nil
}

func calledMethod(pass *analysis.Pass, call *ast.CallExpr, methods methodIndex) *ast.FuncDecl {
	fn := astx.Callee(pass, call.Fun)
	if fn == nil {
		return nil
	}
	return methods[fn.Origin()]
}

func receiverObj(pass *analysis.Pass, fd *ast.FuncDecl) types.Object {
	if fd.Recv == nil || len(fd.Recv.List) != 1 || len(fd.Recv.List[0].Names) != 1 {
		return nil
	}
	return pass.TypesInfo.Defs[fd.Recv.List[0].Names[0]]
}

func mentionsBare(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if s, ok := n.(*ast.SelectorExpr); ok && isObj(pass, s.X, obj) {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && pass.TypesInfo.Uses[id] == obj {
			found = true
		}
		return !found
	})
	return found
}

func isObj(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && pass.TypesInfo.Uses[id] == obj
}

func isTrue(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "true"
}
