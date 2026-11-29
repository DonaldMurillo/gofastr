// Package nowaitdelay reports an exec.CommandContext child whose stdout is
// captured (Output, CombinedOutput, StdoutPipe, or a non-file Stdout) started
// with no WaitDelay set on it first. Cancellation kills only the direct child,
// and a grandchild holding the pipe keeps Wait blocked forever; set
// cmd.WaitDelay before the start, inline or in a same-package helper.
package nowaitdelay

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "nowaitdelay",
	Doc:  "report exec.CommandContext children with captured stdout started with no WaitDelay",
	Run:  run,
}

var startMethods = map[string]bool{
	"Start": true, "Run": true, "Output": true, "CombinedOutput": true,
}

var pipeMethods = map[string]bool{
	"Output": true, "CombinedOutput": true, "StdoutPipe": true,
}

func run(pass *analysis.Pass) (any, error) {
	helpers := waitDelayHelpers(pass)

	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					checkBody(pass, helpers, d.Body)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						if lit, ok := val.(*ast.FuncLit); ok && lit.Body != nil {
							checkBody(pass, helpers, lit.Body)
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func waitDelayHelpers(pass *analysis.Pass) map[types.Object]map[int]bool {
	helpers := map[types.Object]map[int]bool{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.Params == nil {
				continue
			}
			var params []*ast.Ident
			positions := map[*ast.Ident]int{}
			i := 0
			for _, field := range fn.Type.Params.List {
				if len(field.Names) == 0 {
					i++
					continue
				}
				for _, name := range field.Names {
					if isExecCmd(pass, field.Type) {
						params = append(params, name)
						positions[name] = i
					}
					i++
				}
			}
			if len(params) == 0 {
				continue
			}
			flagged := map[int]bool{}
			for _, name := range params {
				obj, ok := pass.TypesInfo.Defs[name].(*types.Var)
				if ok && assignsWaitDelayOn(pass, fn.Body, obj) {
					flagged[positions[name]] = true
				}
			}
			if len(flagged) == 0 {
				continue
			}
			if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
				helpers[obj] = flagged
			}
		}
	}
	return helpers
}

type cmdEvent struct {
	pos    token.Pos
	kind   eventKind
	obj    types.Object
	method string
}

type eventKind int

const (
	kindBound eventKind = iota
	kindUnbound
	kindWaitDelay
	kindHelper
	kindCapture
	kindStart
	kindChained
)

func checkBody(pass *analysis.Pass, helpers map[types.Object]map[int]bool, body *ast.BlockStmt) {
	var events []cmdEvent
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
				if !ok {
					continue
				}
				switch {
				case isCommandContextCall(pass, n.Rhs[i]):
					events = append(events, cmdEvent{pos: n.Pos(), kind: kindBound, obj: obj})
				case passesThrough(pass, n.Rhs[i], obj):
				default:
					events = append(events, cmdEvent{pos: n.Pos(), kind: kindUnbound, obj: obj})
				}
			}
			for i, lhs := range n.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Stdout" {
					continue
				}
				obj := localOf(pass, sel.X)
				if obj == nil {
					continue
				}
				if stdoutCaptures(pass, n.Rhs[i]) {
					events = append(events, cmdEvent{pos: n.Pos(), kind: kindCapture, obj: obj})
				}
			}
			for _, lhs := range n.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "WaitDelay" {
					continue
				}
				if obj := localOf(pass, sel.X); obj != nil {
					events = append(events, cmdEvent{pos: n.Pos(), kind: kindWaitDelay, obj: obj})
				}
			}
		case *ast.CallExpr:
			sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr)
			if !ok {
				if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
					if callee, ok := pass.TypesInfo.ObjectOf(id).(*types.Func); ok {
						if flagged, ok := helpers[callee]; ok {
							for i, arg := range n.Args {
								if !flagged[i] {
									continue
								}
								if obj := localOf(pass, arg); obj != nil {
									events = append(events, cmdEvent{pos: n.Pos(), kind: kindHelper, obj: obj})
								}
							}
						}
					}
				}
				return true
			}
			if isCommandContextCall(pass, sel.X) && pipeMethods[sel.Sel.Name] && startMethods[sel.Sel.Name] {
				events = append(events, cmdEvent{pos: n.Pos(), kind: kindChained, method: sel.Sel.Name})
				return true
			}
			obj := localOf(pass, sel.X)
			if obj == nil {
				return true
			}
			switch {
			case pipeMethods[sel.Sel.Name] && !startMethods[sel.Sel.Name]:
				events = append(events, cmdEvent{pos: n.Pos(), kind: kindCapture, obj: obj, method: sel.Sel.Name})
			case startMethods[sel.Sel.Name]:
				events = append(events, cmdEvent{pos: n.Pos(), kind: kindStart, obj: obj, method: sel.Sel.Name})
			}
		}
		return true
	})

	state := map[types.Object]*cmdState{}
	for _, ev := range events {
		switch ev.kind {
		case kindChained:
			pass.Reportf(ev.pos,
				"nowaitdelay: exec.CommandContext(...).%s captures stdout with no WaitDelay; after ctx cancel kills the child, a grandchild holding the inherited pipe blocks Wait forever (set cmd.WaitDelay)",
				ev.method)
			continue
		case kindBound:
			state[ev.obj] = &cmdState{bound: true}
		case kindUnbound:
			delete(state, ev.obj)
		case kindStart, kindCapture, kindWaitDelay, kindHelper:
			st := state[ev.obj]
			if st == nil {
				continue
			}
			switch ev.kind {
			case kindCapture:
				st.captured = true
			case kindWaitDelay, kindHelper:
				st.bounded = true
			case kindStart:
				if pipeMethods[ev.method] {
					st.captured = true
				}
				if st.captured && !st.bounded {
					pass.Reportf(ev.pos,
						"nowaitdelay: exec.CommandContext child with captured stdout starts with no WaitDelay; after ctx cancel kills the child, a grandchild holding the inherited pipe blocks Wait forever (set cmd.WaitDelay)")
				}
			}
		}
	}
}

type cmdState struct {
	bound    bool
	captured bool
	bounded  bool
}

func stdoutCaptures(pass *analysis.Pass, rhs ast.Expr) bool {
	if id, ok := rhs.(*ast.Ident); ok && id.Name == "nil" {
		return false
	}
	return !isOsFile(pass, rhs)
}

func passesThrough(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || !isExecCmd(pass, call) {
		return false
	}
	for _, arg := range call.Args {
		if localOf(pass, arg) == obj {
			return true
		}
	}
	return false
}

func localOf(pass *analysis.Pass, e ast.Expr) types.Object {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	if obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
		return obj
	}
	return nil
}

func isCommandContextCall(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "CommandContext" {
		return false
	}
	return pkgPathBehind(pass, sel.X) == "os/exec"
}

func pkgPathBehind(pass *analysis.Pass, e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	if !ok {
		return ""
	}
	return pkg.Imported().Path()
}

func isOsFile(pass *analysis.Pass, e ast.Expr) bool {
	return isPtrToNamed(pass, e, "os", "File")
}

func isExecCmd(pass *analysis.Pass, e ast.Expr) bool {
	return isPtrToNamed(pass, e, "os/exec", "Cmd")
}

func isPtrToNamed(pass *analysis.Pass, e ast.Expr, pkgPath, name string) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok {
		return false
	}
	p, ok := tv.Type.(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := p.Elem().(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkgPath && n.Obj().Name() == name
}

func assignsWaitDelayOn(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range assign.Lhs {
			sel, ok := lhs.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "WaitDelay" {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
