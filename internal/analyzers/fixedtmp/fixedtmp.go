// Package fixedtmp reports a constant or pid-predictable path under the
// shared temp root reaching a create, mkdir, exec or build sink: a local
// co-user can pre-create the name or plant a symlink there (CWE-377).
// Mint the name with os.MkdirTemp or os.CreateTemp, or create it 0700
// and refuse a directory you do not own.
package fixedtmp

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "fixedtmp",
	Doc:  "forbids constant/pid-named paths under the shared temp root reaching create/mkdir/exec/build sinks: mint the name with os.MkdirTemp/os.CreateTemp, or create it 0700 and refuse a name you do not own",
	Run:  run,
}

type prov struct {
	expr ast.Expr
	fn   *ast.FuncDecl
}

type pkgCtx struct {
	funcs     map[string][]*ast.FuncDecl
	fieldProv map[string][]prov
}

func run(pass *analysis.Pass) (any, error) {
	ctx := &pkgCtx{
		funcs:     map[string][]*ast.FuncDecl{},
		fieldProv: map[string][]prov{},
	}
	var files []*ast.File
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		files = append(files, f)
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Body != nil {
				ctx.funcs[fn.Name.Name] = append(ctx.funcs[fn.Name.Name], fn)
			}
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			var fn *ast.FuncDecl
			var root ast.Node
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				fn, root = decl, decl.Body
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				root = decl
			default:
				continue
			}
			ast.Inspect(root, func(n ast.Node) bool {
				if lit, ok := n.(*ast.CompositeLit); ok {
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						ctx.fieldProv[key.Name] = append(ctx.fieldProv[key.Name], prov{expr: kv.Value, fn: fn})
					}
				}
				return true
			})
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFunc(pass, fn, ctx)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, ctx *pkgCtx) {
	bound := pathflow.Bindings(pass, fn.Body)
	hist := bindingHistory(pass, fn.Body)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			checkCall(pass, x, bound, hist, fn, ctx)
		case *ast.CompositeLit:
			if !isExecCmd(pass, x) {
				return true
			}
			for _, elt := range x.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || (key.Name != "Dir" && key.Name != "Path") {
					continue
				}
				if !tainted(pass, kv.Value, bound, hist, fn, ctx, 0) {
					continue
				}
				if key.Name == "Dir" {
					pass.Reportf(kv.Pos(),
						"exec Dir is a fixed path under the shared temp root (%s): a local co-user can pre-create the directory or plant a symlink and own the child's working directory (CWE-377); os.MkdirTemp per invocation (unique and 0700), or 0700 plus an ownership check",
						types.ExprString(kv.Value))
				} else {
					pass.Reportf(kv.Pos(),
						"exec/build reaches a fixed path under the shared temp root (%s): the name is guessable (pid-only at best), so a pre-planted symlink turns the build into an arbitrary clobber and the exec into the attacker's binary (CWE-377); build and exec a path minted with os.MkdirTemp/os.CreateTemp per process",
						types.ExprString(kv.Value))
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if sel, ok := x.Lhs[0].(*ast.SelectorExpr); ok && sel.Sel.Name == "Dir" {
					if tainted(pass, x.Rhs[0], bound, hist, fn, ctx, 0) {
						pass.Reportf(x.Pos(),
							"exec Dir is a fixed path under the shared temp root (%s): a local co-user can pre-create the directory or plant a symlink and own the child's working directory (CWE-377); os.MkdirTemp per invocation (unique and 0700), or 0700 plus an ownership check",
							types.ExprString(x.Rhs[0]))
					}
				}
			}
		}
		return true
	})
}

func checkCall(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, hist map[types.Object][]ast.Expr, fn *ast.FuncDecl, ctx *pkgCtx) {
	var pathExprs []ast.Expr
	kind := ""
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "os.Mkdir", "os.MkdirAll":
		pathExprs = []ast.Expr{pathflow.ArgAt(call, 0)}
		kind = "mkdir"
	case "os.Create", "os.WriteFile":
		pathExprs = []ast.Expr{pathflow.ArgAt(call, 0)}
		kind = "create"
	case "os.OpenFile":
		if pathflow.HasWriteFlag(pathflow.ArgAt(call, 1)) {
			pathExprs = []ast.Expr{pathflow.ArgAt(call, 0)}
			kind = "create"
		}
	case "os/exec.Command", "os/exec.CommandContext":
		pathExprs = call.Args
		kind = "exec"
	}
	for _, p := range pathExprs {
		if p == nil {
			continue
		}
		if !tainted(pass, p, bound, hist, fn, ctx, 0) {
			continue
		}
		switch kind {
		case "mkdir":
			pass.Reportf(call.Pos(),
				"mkdir on a fixed path under the shared temp root (%s): a local co-user can pre-create the name or plant a symlink and own what lands there (CWE-377); mint the name with os.MkdirTemp, or create it 0700 and refuse a directory you do not own",
				types.ExprString(p))
		case "create":
			pass.Reportf(call.Pos(),
				"file created at a fixed path under the shared temp root (%s): a local co-user can pre-create the name or plant a symlink and own what lands there (CWE-377); use os.CreateTemp, or 0700 plus an ownership check",
				types.ExprString(p))
		case "exec":
			pass.Reportf(call.Pos(),
				"exec/build reaches a fixed path under the shared temp root (%s): the name is guessable (pid-only at best), so a pre-planted symlink turns the build into an arbitrary clobber and the exec into the attacker's binary (CWE-377); build and exec a path minted with os.MkdirTemp/os.CreateTemp per process",
				types.ExprString(p))
		}
	}
}

func tainted(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, hist map[types.Object][]ast.Expr, fn *ast.FuncDecl, ctx *pkgCtx, depth int) bool {
	if depth > 3 {
		return false
	}
	e = pathflow.Resolve(pass, e, bound, 0)
	if sel, ok := e.(*ast.SelectorExpr); ok {
		for _, p := range ctx.fieldProv[sel.Sel.Name] {
			if tempRootedPredictable(pass, p.expr, p.fn, ctx, 0) {
				return true
			}
		}
	}
	if call, ok := e.(*ast.CallExpr); ok {
		if decl := pathflow.CalleeDecl(pass, call.Fun, ctx.funcs); decl != nil && decl.Body != nil {
			hBound := pathflow.Bindings(pass, decl.Body)
			hHist := bindingHistory(pass, decl.Body)
			found := false
			ast.Inspect(decl.Body, func(n ast.Node) bool {
				if _, literal := n.(*ast.FuncLit); literal {
					return false
				}
				if ret, ok := n.(*ast.ReturnStmt); ok {
					for _, r := range returnValues(decl, ret) {
						if tempRootedPredictableWith(pass, r, hBound, hHist, decl, ctx, 0) {
							found = true
							return false
						}
					}
				}
				return !found
			})
			if found {
				return true
			}
		}
	}
	return tempRootedPredictable(pass, e, fn, ctx, depth)
}

func tempRootedPredictable(pass *analysis.Pass, e ast.Expr, fn *ast.FuncDecl, ctx *pkgCtx, depth int) bool {
	var bound map[types.Object]ast.Expr
	var hist map[types.Object][]ast.Expr
	if fn != nil && fn.Body != nil {
		bound = pathflow.Bindings(pass, fn.Body)
		hist = bindingHistory(pass, fn.Body)
	}
	return tempRootedPredictableWith(pass, e, bound, hist, fn, ctx, depth)
}

func tempRootedPredictableWith(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, hist map[types.Object][]ast.Expr, fn *ast.FuncDecl, ctx *pkgCtx, depth int) bool {
	r := e
	for i := 0; r != nil && i < 8; i++ {
		if tempRootedShape(pass, r) {
			var tail []ast.Expr
			switch x := r.(type) {
			case *ast.CallExpr:
				tail = x.Args[1:]
				if pathflow.QualifiedFunc(pass, x.Fun) == "fmt.Sprintf" && len(x.Args) > 1 && isTempRootExpr(pass, x.Args[1]) {
					tail = x.Args[2:]
				}
			case *ast.BinaryExpr:
				ops := pathflow.ConcatOperands(x, nil)
				tail = ops[1:]
			}
			for _, t := range tail {
				if hasEntropy(pass, t, bound, hist, ctx, 0) {
					return false
				}
			}
			return true
		}
		id, ok := r.(*ast.Ident)
		if !ok {
			return false
		}
		b, ok := bound[pass.TypesInfo.ObjectOf(id)]
		if !ok {
			return false
		}
		r = b
	}
	return false
}

func tempRootedShape(pass *analysis.Pass, e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.CallExpr:
		switch pathflow.QualifiedFunc(pass, x.Fun) {
		case "path/filepath.Join", "path.Join":
			return len(x.Args) > 0 && isTempRootExpr(pass, x.Args[0])
		case "fmt.Sprintf":
			if len(x.Args) == 0 {
				return false
			}
			lit, ok := x.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return false
			}
			format, err := strconv.Unquote(lit.Value)
			if err != nil {
				return false
			}
			if strings.HasPrefix(format, "/tmp/") {
				return true
			}
			return strings.HasPrefix(format, "%s/") && len(x.Args) > 1 && isTempRootExpr(pass, x.Args[1])
		}
		return false
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return false
		}
		ops := pathflow.ConcatOperands(x, nil)
		return len(ops) > 1 && isTempRootExpr(pass, ops[0])
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return false
		}
		v, err := strconv.Unquote(x.Value)
		return err == nil && strings.HasPrefix(v, "/tmp/")
	}
	return false
}

func isExecCmd(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return false
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "os/exec" && named.Obj().Name() == "Cmd"
}

func isTempRootExpr(pass *analysis.Pass, e ast.Expr) bool {
	if call, ok := e.(*ast.CallExpr); ok && pathflow.QualifiedFunc(pass, call.Fun) == "os.TempDir" {
		return true
	}
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if v, err := strconv.Unquote(lit.Value); err == nil && (v == "/tmp" || strings.HasPrefix(v, "/tmp/")) {
			return true
		}
	}
	return false
}

func hasEntropy(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, hist map[types.Object][]ast.Expr, ctx *pkgCtx, depth int) bool {
	if depth > 12 || e == nil {
		return false
	}
	found := false
	var walk func(ast.Expr)
	walk = func(x ast.Expr) {
		if found || x == nil {
			return
		}
		switch n := x.(type) {
		case *ast.CallExpr:
			q := pathflow.QualifiedFunc(pass, n.Fun)
			if q == "os.MkdirTemp" || q == "os.CreateTemp" ||
				strings.HasPrefix(q, "crypto/rand.") {
				found = true
				return
			}
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "TempDir" &&
				pathflow.QualifiedFunc(pass, n.Fun) != "os.TempDir" {
				found = true
				return
			}
			if decl := pathflow.CalleeDecl(pass, n.Fun, ctx.funcs); decl != nil && decl.Body != nil {
				helperHistory := bindingHistory(pass, decl.Body)
				for object, expressions := range hist {
					helperHistory[object] = expressions
				}
				argument := 0
				for _, field := range decl.Type.Params.List {
					for _, parameter := range field.Names {
						if argument < len(n.Args) {
							object := pass.TypesInfo.ObjectOf(parameter)
							helperHistory[object] = append(helperHistory[object], n.Args[argument])
						}
						argument++
					}
				}
				if returnedEntropy(pass, decl, helperHistory, ctx, depth+1) {
					found = true
				}
				return
			}
			for _, a := range n.Args {
				walk(a)
			}
		case *ast.Ident:
			if n.Name == "_" {
				return
			}
			obj := pass.TypesInfo.ObjectOf(n)
			if obj == nil {
				return
			}
			for _, expression := range hist[obj] {
				if hasEntropy(pass, expression, bound, hist, ctx, depth+1) {
					found = true
					return
				}
			}
		case *ast.SelectorExpr:
			for _, p := range ctx.fieldProv[n.Sel.Name] {
				var h map[types.Object][]ast.Expr
				if p.fn != nil && p.fn.Body != nil {
					h = bindingHistory(pass, p.fn.Body)
				}
				if hasEntropy(pass, p.expr, nil, h, ctx, depth+1) {
					found = true
					return
				}
			}
			walk(n.X)
		default:
			ast.Inspect(x, func(k ast.Node) bool {
				if found {
					return false
				}
				switch v := k.(type) {
				case *ast.CallExpr:
					walk(v)
				case *ast.Ident:
					walk(v)
				case *ast.SelectorExpr:
					walk(v)
				}
				return !found
			})
		}
	}
	walk(e)
	return found
}

func returnedEntropy(pass *analysis.Pass, function *ast.FuncDecl, history map[types.Object][]ast.Expr, ctx *pkgCtx, depth int) bool {
	found := false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		if found {
			return false
		}
		if _, literal := node.(*ast.FuncLit); literal {
			return false
		}
		if statement, ok := node.(*ast.ReturnStmt); ok {
			for _, result := range returnValues(function, statement) {
				if hasEntropy(pass, result, nil, history, ctx, depth) {
					found = true
					break
				}
			}
		}
		return !found
	})
	return found
}

func returnValues(function *ast.FuncDecl, statement *ast.ReturnStmt) []ast.Expr {
	if len(statement.Results) > 0 || function.Type.Results == nil {
		return statement.Results
	}
	var results []ast.Expr
	for _, field := range function.Type.Results.List {
		for _, name := range field.Names {
			results = append(results, name)
		}
	}
	return results
}

func bindingHistory(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object][]ast.Expr {
	hist := map[types.Object][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, literal := n.(*ast.FuncLit); literal {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && pathflow.QualifiedFunc(pass, call.Fun) == "crypto/rand.Read" && len(call.Args) == 1 {
			argument := call.Args[0]
			for {
				switch expression := ast.Unparen(argument).(type) {
				case *ast.SliceExpr:
					argument = expression.X
				case *ast.Ident:
					if object := pass.TypesInfo.ObjectOf(expression); object != nil {
						hist[object] = append(hist[object], call)
					}
					return true
				default:
					return true
				}
			}
		}
		if declaration, ok := n.(*ast.ValueSpec); ok {
			for index, name := range declaration.Names {
				if index < len(declaration.Values) {
					if object := pass.TypesInfo.ObjectOf(name); object != nil {
						hist[object] = append(hist[object], declaration.Values[index])
					}
				}
			}
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Rhs) != 1 {
			return true
		}
		if call, ok := st.Rhs[0].(*ast.CallExpr); ok && pathflow.QualifiedFunc(pass, call.Fun) == "crypto/rand.Read" {
			return true
		}
		for _, lhs := range st.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					hist[obj] = append(hist[obj], st.Rhs[0])
				}
			}
		}
		return true
	})
	return hist
}
