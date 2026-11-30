// Package recoverlog reports a recover() value that reaches a log sink, in
// the same function or through one same-package helper, without a
// control-byte scrub: the panicked-on bytes forge log lines and paint the
// terminal. Scrub at the sink with core/textsafe.Recovered.
package recoverlog

import (
	"go/ast"
	"go/types"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/logsink"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "recoverlog",
	Doc:  "report recover() values reaching log sinks without a control-byte scrub",
	Run:  run,
}

var scrubName = regexp.MustCompile(`(?i)scrub|sanitiz|strip|recovered`)

func run(pass *analysis.Pass) (any, error) {
	decls := map[types.Object]*ast.FuncDecl{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
				decls[obj] = fn
			}
		}
	}

	a := &analyzer{pass: pass, decls: decls, helperMemo: map[*ast.FuncDecl][]bool{}}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				a.checkFunc(d)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						if lit, ok := val.(*ast.FuncLit); ok && lit.Body != nil {
							a.checkBody(lit.Body)
						}
					}
				}
			}
		}
	}
	return nil, nil
}

type analyzer struct {
	pass       *analysis.Pass
	decls      map[types.Object]*ast.FuncDecl
	helperMemo map[*ast.FuncDecl][]bool
}

func (a *analyzer) checkFunc(fn *ast.FuncDecl) {
	if fn.Body == nil {
		return
	}
	a.checkBody(fn.Body)
}

func (a *analyzer) checkBody(body *ast.BlockStmt) {
	t := a.newTaint(body, nil)
	a.walk(t, body)
}

func (a *analyzer) walk(t *taint, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var obj *types.Func
		var name string
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			obj, _ = a.pass.TypesInfo.ObjectOf(fun).(*types.Func)
			name = fun.Name
		case *ast.SelectorExpr:
			obj, _ = a.pass.TypesInfo.ObjectOf(fun.Sel).(*types.Func)
			name = fun.Sel.Name
		}
		if obj != nil {
			if decl, ok := a.decls[obj]; ok {
				flags := a.helperParamFlags(decl)
				for i, arg := range call.Args {
					if i < len(flags) && flags[i] && t.tainted(arg) {
						a.pass.Reportf(call.Pos(),
							"recoverlog: recover() value passed to %s reaches its log sink unscrubbed; the panicked-on bytes forge log lines (scrub at the sink: textsafe.Recovered)",
							name)
						break
					}
				}
			}
		}
		for _, s := range logsink.Shapes {
			if !s.Matches(a.pass, call) {
				continue
			}
			for _, arg := range s.Args(call) {
				if t.tainted(arg) {
					a.pass.Reportf(call.Pos(),
						"recoverlog: recover() value reaches %s unscrubbed; the panicked-on bytes forge log lines in the operator tail (scrub at the sink: textsafe.Recovered)",
						s.Name)
					break
				}
			}
		}
		return true
	})
}

func (a *analyzer) helperParamFlags(fn *ast.FuncDecl) []bool {
	if flags, ok := a.helperMemo[fn]; ok {
		return flags
	}
	var names []*ast.Ident
	for _, field := range fn.Type.Params.List {
		names = append(names, field.Names...)
	}
	flags := make([]bool, len(names))
	for i, name := range names {
		obj, ok := a.pass.TypesInfo.Defs[name].(*types.Var)
		if !ok {
			continue
		}
		t := a.newTaint(fn.Body, map[*types.Var]bool{obj: true})
		flags[i] = a.bodySinksRaw(t, fn.Body)
	}
	a.helperMemo[fn] = flags
	return flags
}

func (a *analyzer) bodySinksRaw(t *taint, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, s := range logsink.Shapes {
			if !s.Matches(a.pass, call) {
				continue
			}
			for _, arg := range s.Args(call) {
				if t.tainted(arg) {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

type taint struct {
	a     *analyzer
	bind  map[types.Object][]ast.Expr
	seeds map[*types.Var]bool
}

func (a *analyzer) newTaint(body *ast.BlockStmt, seeds map[*types.Var]bool) *taint {
	t := &taint{a: a, bind: map[types.Object][]ast.Expr{}, seeds: seeds}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			bindAssign(t, a.pass, x)
			return true
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if i >= len(x.Values) {
					continue
				}
				obj, ok := a.pass.TypesInfo.ObjectOf(id).(*types.Var)
				if !ok {
					continue
				}
				t.bind[obj] = append(t.bind[obj], x.Values[i])
			}
			return true
		}
		return true
	})
	return t
}

func bindAssign(t *taint, pass *analysis.Pass, assign *ast.AssignStmt) {
	if len(assign.Lhs) == len(assign.Rhs) {
		for i, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
			if !ok {
				continue
			}
			t.bind[obj] = append(t.bind[obj], assign.Rhs[i])
		}
		return
	}
	if len(assign.Lhs) > 1 && len(assign.Rhs) == 1 {
		for _, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
			if !ok {
				continue
			}
			t.bind[obj] = append(t.bind[obj], assign.Rhs[0])
		}
	}
}

func (t *taint) tainted(e ast.Expr) bool {
	return t.orig(e, map[types.Object]bool{}, 0)
}

func (t *taint) orig(e ast.Expr, seen map[types.Object]bool, depth int) bool {
	if depth > 24 {
		return false
	}
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := t.a.pass.TypesInfo.ObjectOf(e)
		if obj == nil || seen[obj] {
			return false
		}
		if v, ok := obj.(*types.Var); ok && t.seeds[v] {
			return true
		}
		seen[obj] = true
		for _, b := range t.bind[obj] {
			if t.orig(b, seen, depth+1) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		if astx.IsRecover(t.a.pass, e) {
			return true
		}
		if scrubNamed(e.Fun) {
			return false
		}
		if astx.PkgFuncName(t.a.pass, ast.Unparen(e.Fun)) == "fmt.Sprintf" && len(e.Args) > 0 {
			if lit, ok := e.Args[0].(*ast.BasicLit); ok && onlyQuoteOrTypeVerbs(lit.Value) {
				return false
			}
		}
		if t.a.callCarries(e) {
			for _, arg := range e.Args {
				if t.orig(arg, seen, depth+1) {
					return true
				}
			}
		}
		return false
	case *ast.SelectorExpr:
		return t.orig(e.X, seen, depth+1)
	case *ast.BinaryExpr:
		return t.orig(e.X, seen, depth+1) || t.orig(e.Y, seen, depth+1)
	case *ast.TypeAssertExpr:
		return t.orig(e.X, seen, depth+1)
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if t.orig(elt, seen, depth+1) {
				return true
			}
		}
		return false
	case *ast.KeyValueExpr:
		return t.orig(e.Value, seen, depth+1)
	case *ast.IndexExpr:
		return t.orig(e.X, seen, depth+1)
	case *ast.UnaryExpr:
		return t.orig(e.X, seen, depth+1)
	default:
		return false
	}
}

func onlyQuoteOrTypeVerbs(format string) bool {
	verbs := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0123456789.*[]", format[j]) >= 0 {
			j++
		}
		if j == len(format) {
			return false
		}
		switch format[j] {
		case '%':
		case 'q', 'T':
			verbs++
		default:
			return false
		}
		i = j
	}
	return verbs > 0
}

func (a *analyzer) callCarries(call *ast.CallExpr) bool {
	tv, ok := a.pass.TypesInfo.Types[call]
	if !ok {
		return false
	}
	return valueCarrying(tv.Type)
}

func valueCarrying(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Kind() == types.String
	case *types.Interface:
		return true
	case *types.Pointer:
		switch e := u.Elem().Underlying().(type) {
		case *types.Basic:
			return e.Kind() == types.String
		case *types.Interface:
			return true
		}
		return false
	default:
		return false
	}
}

func scrubNamed(fun ast.Expr) bool {
	var name string
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		name = f.Name
	case *ast.SelectorExpr:
		name = f.Sel.Name
	default:
		return false
	}
	return scrubName.MatchString(name)
}
