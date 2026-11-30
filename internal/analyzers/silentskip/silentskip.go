// Package silentskip reports a loop that waits and retries past an error
// without reading it: an if err != nil whose block waits (a sleep, a
// timer, a select, a waiting helper), ends in continue, and never logs,
// wraps, counts or tests err. Every error, an outage included, then reads
// as an empty poll. Log the outage's onset, or test the expected case with
// errors.Is and handle the rest.
package silentskip

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

var Analyzer = &analysis.Analyzer{
	Name: "silentskip",
	Doc:  "report a loop that waits and retries past an error without reading it (no log, no wrap, no errors.Is, no count): an outage reads as an empty poll",
	Run:  run,
}

type checker struct {
	pass      *analysis.Pass
	closures  map[types.Object]*ast.FuncLit
	funcs     []waitCandidate
	waitFuncs map[*types.Func]bool
}

type waitCandidate struct {
	fn   *types.Func
	body *ast.BlockStmt
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{pass: pass, closures: map[types.Object]*ast.FuncLit{}, waitFuncs: map[*types.Func]bool{}}
	for _, f := range pass.Files {
		c.index(f)
	}
	c.resolve()
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ForStmt:
				c.checkLoop(x.Body)
			case *ast.RangeStmt:
				c.checkLoop(x.Body)
			}
			return true
		})
	}
	return nil, nil
}

func (c *checker) index(f *ast.File) {
	info := c.pass.TypesInfo
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Body != nil {
				if fn, ok := info.Defs[x.Name].(*types.Func); ok {
					c.funcs = append(c.funcs, waitCandidate{fn: fn, body: x.Body})
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				return true
			}
			for i, lhs := range x.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if lit, ok := ast.Unparen(x.Rhs[i]).(*ast.FuncLit); ok {
					if obj := info.ObjectOf(id); obj != nil {
						c.closures[obj] = lit
					}
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) != len(x.Values) {
				return true
			}
			for i, name := range x.Names {
				if lit, ok := ast.Unparen(x.Values[i]).(*ast.FuncLit); ok {
					if obj := info.ObjectOf(name); obj != nil {
						c.closures[obj] = lit
					}
				}
			}
		}
		return true
	})
}

func (c *checker) resolve() {
	for changed := true; changed; {
		changed = false
		for _, d := range c.funcs {
			if c.waitFuncs[d.fn] {
				continue
			}
			if c.waitsIn(d.body, true) {
				c.waitFuncs[d.fn] = true
				changed = true
			}
		}
	}
}

func (c *checker) checkLoop(body *ast.BlockStmt) {
	inspectOwn(body, func(ifs *ast.IfStmt) {
		errObj := c.nilCheckedErr(ifs.Cond)
		if errObj == nil || ifs.Else != nil {
			return
		}
		br, ok := lastStmt(ifs.Body).(*ast.BranchStmt)
		if !ok || br.Tok != token.CONTINUE {
			return
		}
		if !c.waitsIn(ifs.Body, true) || c.accounted(ifs.Body, errObj) {
			return
		}
		c.pass.Reportf(ifs.Pos(), "%s is waited out and retried with no trace: every error, an outage included, reads as an empty poll and nobody hears of it; log its onset, or test the expected case with errors.Is and handle the rest", errObj.Name())
	})
}

func inspectOwn(body *ast.BlockStmt, fn func(*ast.IfStmt)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.ForStmt, *ast.RangeStmt:
			return false
		case *ast.IfStmt:
			fn(x)
		}
		return true
	})
}

func (c *checker) nilCheckedErr(cond ast.Expr) types.Object {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.NEQ {
		return nil
	}
	x, y := ast.Unparen(bin.X), ast.Unparen(bin.Y)
	switch {
	case isNil(y):
		return c.errVar(x)
	case isNil(x):
		return c.errVar(y)
	}
	return nil
}

func isNil(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func (c *checker) errVar(e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	obj, ok := c.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || !types.Identical(obj.Type(), types.Universe.Lookup("error").Type()) {
		return nil
	}
	return obj
}

func lastStmt(b *ast.BlockStmt) ast.Stmt {
	if b == nil || len(b.List) == 0 {
		return nil
	}
	return b.List[len(b.List)-1]
}

func (c *checker) accounted(body *ast.BlockStmt, errObj types.Object) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if c.pass.TypesInfo.Uses[x] == errObj {
				found = true
			}
		case *ast.IncDecStmt:
			found = true
		case *ast.AssignStmt:
			if x.Tok == token.ADD_ASSIGN {
				found = true
			}
		case *ast.CallExpr:
			if c.isLogCall(x) {
				found = true
			}
		}
		return !found
	})
	return found
}

var logVerbs = []string{"print", "log", "warn", "error", "info", "debug", "note"}

func (c *checker) isLogCall(call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(c.pass.TypesInfo, call).(*types.Func)
	if !ok {
		return false
	}
	if p := fn.Pkg(); p != nil && (p.Path() == "log" || p.Path() == "log/slog") {
		return true
	}
	name := strings.ToLower(fn.Name())
	for _, v := range logVerbs {
		if strings.HasPrefix(name, v) {
			return true
		}
	}
	return false
}

func (c *checker) waitsIn(body *ast.BlockStmt, deep bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			found = true
		case *ast.UnaryExpr:
			if c.waitsRecv(x) {
				found = true
			}
		case *ast.CallExpr:
			if c.waits(x) {
				found = true
			} else if deep {
				if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
					if lit := c.closures[c.pass.TypesInfo.Uses[id]]; lit != nil && c.waitsIn(lit.Body, false) {
						found = true
					}
				}
				if fn := typeutil.StaticCallee(c.pass.TypesInfo, x); fn != nil && c.waitFuncs[fn.Origin()] {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func (c *checker) waitsRecv(e *ast.UnaryExpr) bool {
	if e.Op != token.ARROW {
		return false
	}
	sel, ok := ast.Unparen(e.X).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "C" {
		return false
	}
	t := c.pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		return false
	}
	named, ok := types.Unalias(astx.Deref(t)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "time" && (named.Obj().Name() == "Timer" || named.Obj().Name() == "Ticker")
}

func (c *checker) waits(call *ast.CallExpr) bool {
	fn := typeutil.StaticCallee(c.pass.TypesInfo, call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "time" {
		return false
	}
	switch fn.Name() {
	case "Sleep", "After", "Tick", "NewTimer", "NewTicker":
		return true
	}
	return false
}
