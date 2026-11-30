// Package hookedread keeps framework/entityui and battery/admin on the hooked
// crud read. It reports a crud read (GetOne, ListAll, CountAll, SumAll,
// GroupCountAll, TypedQuery Find/First/Count/Exists) or write (CreateOne,
// UpdateOne, DeleteOne, UpsertOne, RestoreOne, PurgeOne, RunTransition, the
// Batch*Many calls) whose context is not crud.WithReadHooks(...), and every
// TypedQuery UpdateAll or DeleteAll. Read through the hooked reader, or through
// a function named *Unhooked for a stored-value job; write record by record
// under crud.WithReadHooks.
package hookedread

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "hookedread",
	Doc:  "report an entity screen reading crud rows without crud.WithReadHooks outside a named *Unhooked reader, or writing them without it",
	Run:  run,
}

var screenPackages = []string{"/framework/entityui", "/battery/admin"}

const crudPath = "/framework/crud"

var readMethods = map[string]map[string]bool{
	"CrudHandler": {"GetOne": true, "ListAll": true, "CountAll": true, "SumAll": true, "GroupCountAll": true},
	"TypedQuery":  {"Find": true, "First": true, "Count": true, "Exists": true},
}

var writeMethods = map[string]map[string]bool{
	"CrudHandler": {
		"CreateOne": true, "UpdateOne": true, "DeleteOne": true, "UpsertOne": true,
		"RestoreOne": true, "PurgeOne": true, "RunTransition": true,
		"BatchCreateMany": true, "BatchUpdateMany": true, "BatchDeleteMany": true,
	},
}

var hooklessWrites = map[string]map[string]bool{
	"TypedQuery": {"UpdateAll": true, "DeleteAll": true},
}

func inScope(path string) bool {
	for _, s := range screenPackages {
		if strings.HasSuffix(path, s) {
			return true
		}
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	if !inScope(pass.Pkg.Path()) {
		return nil, nil
	}
	for _, file := range pass.Files {
		if pathflow.InTestFile(pass, file) {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			unhooked := strings.HasSuffix(fn.Name.Name, "Unhooked")
			hooked := hookedLocals(pass, fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				name, write, ok := crudMethod(pass, call)
				if !ok || (unhooked && !write) {
					return true
				}
				if hooklessWrite(name) {
					pass.Reportf(call.Pos(), "%s writes every matching row with no read hooks, even under crud.WithReadHooks: "+
						"a screen writes record by record (UpdateOne, DeleteOne), which refuses a row a BeforeGet hook hides", name)
					return true
				}
				if isWithReadHooks(pass, call.Args[0]) {
					return true
				}
				if id, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok && hooked[pass.TypesInfo.Uses[id]] {
					return true
				}
				if write {
					pass.Reportf(call.Pos(), "%s writes without the read hooks: a screen writes under crud.WithReadHooks, "+
						"so a row a BeforeGet hook hides answers 404 as it does over HTTP", name)
					return true
				}
				pass.Reportf(call.Pos(), "%s reads stored values: a screen reads through the hooked reader (crud.WithReadHooks), "+
					"or through a function named *Unhooked for a prefill, a mask diff or an existence check", name)
				return true
			})
		}
	}
	return nil, nil
}

func crudMethod(pass *analysis.Pass, call *ast.CallExpr) (string, bool, bool) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", false, false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok {
		return "", false, false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", false, false
	}
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return "", false, false
	}
	obj := named.Origin().Obj()
	if obj.Pkg() == nil || !strings.HasSuffix(obj.Pkg().Path(), crudPath) {
		return "", false, false
	}
	name := obj.Name() + "." + fn.Name()
	switch {
	case readMethods[obj.Name()][fn.Name()]:
		return name, false, true
	case writeMethods[obj.Name()][fn.Name()], hooklessWrites[obj.Name()][fn.Name()]:
		return name, true, true
	}
	return "", false, false
}

func hooklessWrite(name string) bool {
	recv, method, _ := strings.Cut(name, ".")
	return hooklessWrites[recv][method]
}

func isWithReadHooks(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.Ident:
		id = f
	default:
		return false
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	return ok && fn.Name() == "WithReadHooks" && fn.Pkg() != nil && strings.HasSuffix(fn.Pkg().Path(), crudPath)
}

func hookedLocals(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	writes := map[types.Object]int{}
	hooked := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range as.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			obj := pass.TypesInfo.ObjectOf(id)
			if obj == nil {
				continue
			}
			writes[obj]++
			if len(as.Rhs) == len(as.Lhs) && isWithReadHooks(pass, as.Rhs[i]) {
				hooked[obj] = true
			}
		}
		return true
	})
	for obj := range hooked {
		if writes[obj] != 1 {
			delete(hooked, obj)
		}
	}
	return hooked
}
