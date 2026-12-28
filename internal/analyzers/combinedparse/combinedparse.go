// Package combinedparse reports a command's merged stdout and stderr
// (CombinedOutput, or one buffer set as both Stdout and Stderr) that
// reaches a parser, a comparison with a non-empty constant, a switch, a
// non-error return or a struct field: a warning on stderr then changes
// the value. Read stdout alone and keep stderr for the error.
package combinedparse

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "combinedparse",
	Doc:  "report merged stdout+stderr (CombinedOutput, or one buffer on both streams) parsed, compared or returned as a value: a warning on stderr breaks the parse",
	Run:  run,
}

var parsers = map[string]bool{}

func init() {
	for _, pkg := range []string{"strings", "bytes"} {
		for _, fn := range []string{"Fields", "FieldsFunc", "FieldsSeq", "FieldsFuncSeq", "Split", "SplitN", "SplitAfter", "SplitAfterN", "SplitSeq", "SplitAfterSeq", "Lines", "Cut", "CutPrefix", "CutSuffix", "HasPrefix", "HasSuffix", "EqualFold"} {
			parsers[pkg+"."+fn] = true
		}
	}
	for _, fn := range []string{"Atoi", "ParseInt", "ParseUint", "ParseFloat", "ParseBool", "Unquote"} {
		parsers["strconv."+fn] = true
	}
	parsers["encoding/json.Unmarshal"] = true
	parsers["encoding/json.NewDecoder"] = true
	parsers["bufio.NewScanner"] = true
	parsers["bufio.NewReader"] = true
	for _, fn := range []string{"Find", "FindAll", "FindAllIndex", "FindAllString", "FindAllStringIndex", "FindAllStringSubmatch", "FindAllSubmatch", "FindIndex", "FindString", "FindStringIndex", "FindStringSubmatch", "FindSubmatch", "Match", "MatchString", "ReplaceAll", "ReplaceAllString", "Split"} {
		parsers["(*regexp.Regexp)."+fn] = true
	}
}

var passthrough = map[string]bool{
	"strings.TrimSpace": true, "strings.Trim": true, "strings.TrimLeft": true, "strings.TrimRight": true,
	"strings.TrimPrefix": true, "strings.TrimSuffix": true, "strings.ToLower": true, "strings.ToUpper": true,
	"bytes.TrimSpace": true, "bytes.Trim": true, "bytes.TrimLeft": true, "bytes.TrimRight": true,
	"bytes.TrimPrefix": true, "bytes.TrimSuffix": true, "bytes.ToLower": true, "bytes.ToUpper": true,
	"strings.NewReader": true, "bytes.NewReader": true, "bytes.NewBuffer": true, "bytes.NewBufferString": true,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					checkFunc(pass, d.Type, d.Body)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, v := range vs.Values {
							if lit, ok := ast.Unparen(v).(*ast.FuncLit); ok {
								checkFunc(pass, lit.Type, lit.Body)
							}
						}
					}
				}
			}
		}
	}
	return nil, nil
}

type checker struct {
	pass     *analysis.Pass
	tainted  map[types.Object]bool
	merged   map[bufKey]bool
	reported map[int]bool
}

func checkFunc(pass *analysis.Pass, ft *ast.FuncType, body *ast.BlockStmt) {
	c := &checker{pass: pass, tainted: map[types.Object]bool{}, merged: map[bufKey]bool{}, reported: map[int]bool{}}
	c.findMergedBuffers(body)
	for range 2 {
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				c.propagate(x.Lhs, x.Rhs)
			case *ast.ValueSpec:
				lhs := make([]ast.Expr, len(x.Names))
				for i, id := range x.Names {
					lhs[i] = id
				}
				c.propagate(lhs, x.Values)
			}
			return true
		})
	}
	if len(c.tainted) == 0 && len(c.merged) == 0 {
		return
	}
	c.findSinks(ft, body)
}

func (c *checker) findMergedBuffers(body *ast.BlockStmt) {
	stdout := map[types.Object]bufKey{}
	stderr := map[types.Object]bufKey{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, lhs := range as.Lhs {
			sel, ok := lhs.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Stdout" && sel.Sel.Name != "Stderr") || !c.isCmd(sel.X) {
				continue
			}
			cmd := c.objOf(sel.X)
			buf := c.bufferOf(as.Rhs[i])
			if rs, ok := ast.Unparen(as.Rhs[i]).(*ast.SelectorExpr); ok && c.isCmd(rs.X) && c.objOf(rs.X) == cmd {
				switch rs.Sel.Name {
				case "Stdout":
					buf = stdout[cmd]
				case "Stderr":
					buf = stderr[cmd]
				}
			}
			if cmd == nil || buf == (bufKey{}) {
				continue
			}
			if sel.Sel.Name == "Stdout" {
				stdout[cmd] = buf
			} else {
				stderr[cmd] = buf
			}
		}
		return true
	})
	for cmd, buf := range stdout {
		if stderr[cmd] == buf {
			c.merged[buf] = true
		}
	}
}

func (c *checker) isCmd(x ast.Expr) bool {
	t := c.pass.TypesInfo.TypeOf(x)
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "os/exec" && n.Obj().Name() == "Cmd"
}

func (c *checker) objOf(x ast.Expr) types.Object {
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		return c.pass.TypesInfo.ObjectOf(e)
	case *ast.SelectorExpr:
		return c.pass.TypesInfo.ObjectOf(e.Sel)
	}
	return nil
}

type bufKey struct{ root, field types.Object }

func (c *checker) bufferOf(x ast.Expr) bufKey {
	x = ast.Unparen(x)
	if u, ok := x.(*ast.UnaryExpr); ok && u.Op == token.AND {
		x = ast.Unparen(u.X)
	}
	switch e := x.(type) {
	case *ast.Ident:
		if obj := c.pass.TypesInfo.ObjectOf(e); obj != nil {
			return bufKey{root: obj}
		}
	case *ast.SelectorExpr:
		field, isVar := c.pass.TypesInfo.ObjectOf(e.Sel).(*types.Var)
		if root := c.objOf(e.X); isVar && root != nil {
			return bufKey{root: root, field: field}
		}
	}
	return bufKey{}
}

func (c *checker) propagate(lhs, rhs []ast.Expr) {
	if len(rhs) == 1 && len(lhs) >= 1 {
		if c.isCombinedCall(rhs[0]) || (len(lhs) == 1 && c.taintedExpr(rhs[0])) {
			c.taint(lhs[0])
		}
		return
	}
	if len(lhs) != len(rhs) {
		return
	}
	for i := range lhs {
		if c.taintedExpr(rhs[i]) {
			c.taint(lhs[i])
		}
	}
}

func (c *checker) taint(x ast.Expr) {
	if id, ok := x.(*ast.Ident); ok && id.Name != "_" {
		if obj := c.pass.TypesInfo.ObjectOf(id); obj != nil {
			c.tainted[obj] = true
		}
	}
}

func (c *checker) isCombinedCall(x ast.Expr) bool {
	call, ok := ast.Unparen(x).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := c.callee(call)
	return fn != nil && fn.FullName() == "(*os/exec.Cmd).CombinedOutput"
}

func (c *checker) callee(call *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	return fn
}

func (c *checker) taintedExpr(x ast.Expr) bool {
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		return c.tainted[c.pass.TypesInfo.ObjectOf(e)]
	case *ast.SliceExpr:
		return c.taintedExpr(e.X)
	case *ast.BinaryExpr:
		return e.Op == token.ADD && (c.taintedExpr(e.X) || c.taintedExpr(e.Y))
	case *ast.CallExpr:
		if c.isCombinedCall(e) {
			return true
		}
		if tv, ok := c.pass.TypesInfo.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
			return c.taintedExpr(e.Args[0])
		}
		fn := c.callee(e)
		if fn == nil {
			return false
		}
		if sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok && (fn.Name() == "String" || fn.Name() == "Bytes") {
			if buf := c.bufferOf(sel.X); buf != (bufKey{}) && c.merged[buf] {
				return true
			}
		}
		if passthrough[fn.FullName()] && len(e.Args) > 0 {
			return c.taintedExpr(e.Args[0])
		}
	}
	return false
}

func (c *checker) findSinks(ft *ast.FuncType, body *ast.BlockStmt) {
	results := c.resultTypes(ft)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			c.findSinks(x.Type, x.Body)
			return false
		case *ast.CallExpr:
			fn := c.callee(x)
			if fn != nil && parsers[fn.FullName()] {
				for _, a := range x.Args {
					if c.taintedExpr(a) {
						c.report(x, "%s reads the merged stdout and stderr: a warning on stderr changes what it sees; read stdout alone (cmd.Output, or separate buffers) and keep stderr for the error", fn.Name())
						break
					}
				}
			}
		case *ast.BinaryExpr:
			if (x.Op == token.EQL || x.Op == token.NEQ) && c.comparesToText(x) {
				c.report(x, "merged stdout and stderr compared as a value: a warning on stderr changes the result; compare stdout alone")
			}
		case *ast.SwitchStmt:
			if x.Tag != nil && c.taintedExpr(x.Tag) {
				c.report(x.Tag, "merged stdout and stderr used as a switch value: a warning on stderr changes the result; switch on stdout alone")
			}
		case *ast.ReturnStmt:
			for i, r := range x.Results {
				if i < len(results) && !isError(results[i]) && c.taintedExpr(r) {
					c.report(r, "merged stdout and stderr returned as a value: the caller parses stderr warnings with it; return stdout alone and put stderr in the error")
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, lhs := range x.Lhs {
					if _, ok := lhs.(*ast.SelectorExpr); ok && c.taintedExpr(x.Rhs[i]) {
						c.report(x.Rhs[i], "merged stdout and stderr stored as a value: a warning on stderr is stored with it; store stdout alone")
					}
				}
			}
		}
		return true
	})
}

func (c *checker) comparesToText(be *ast.BinaryExpr) bool {
	for _, pair := range [][2]ast.Expr{{be.X, be.Y}, {be.Y, be.X}} {
		if !c.taintedExpr(pair[0]) {
			continue
		}
		tv, ok := c.pass.TypesInfo.Types[pair[1]]
		if ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) != "" {
			return true
		}
	}
	return false
}

func (c *checker) resultTypes(ft *ast.FuncType) []types.Type {
	var out []types.Type
	if ft.Results == nil {
		return nil
	}
	for _, f := range ft.Results.List {
		t := c.pass.TypesInfo.TypeOf(f.Type)
		n := max(len(f.Names), 1)
		for range n {
			out = append(out, t)
		}
	}
	return out
}

func isError(t types.Type) bool {
	return t != nil && types.Identical(t, types.Universe.Lookup("error").Type())
}

func (c *checker) report(n ast.Node, format string, args ...any) {
	line := c.pass.Fset.Position(n.Pos()).Line
	if c.reported[line] {
		return
	}
	c.reported[line] = true
	c.pass.Reportf(n.Pos(), format, args...)
}
