// Package multipartparse reports (*http.Request).ParseForm in a function that
// accepts multipart/form-data (it compares a value with that constant, or calls
// a predicate that does) and never reads a multipart body. ParseForm never reads
// one, so every field arrives empty; call ParseMultipartForm for the multipart
// encoding.
package multipartparse

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "multipartparse",
	Doc:       "report ParseForm in a function that accepts multipart/form-data but never reads a multipart body",
	Run:       run,
	FactTypes: []analysis.Fact{(*acceptsMultipart)(nil), (*readsMultipart)(nil)},
}

type acceptsMultipart struct{}

func (*acceptsMultipart) AFact()         {}
func (*acceptsMultipart) String() string { return "acceptsMultipart" }

type readsMultipart struct{}

func (*readsMultipart) AFact()         {}
func (*readsMultipart) String() string { return "readsMultipart" }

const multipartType = "multipart/form-data"

type funcInfo struct {
	decl       *ast.FuncDecl
	obj        *types.Func
	compares   bool
	reads      bool
	parseForms []*ast.CallExpr
	callees    []*types.Func
}

func run(pass *analysis.Pass) (any, error) {
	var infos []*funcInfo
	byObj := map[*types.Func]*funcInfo{}
	for _, decl := range pathflow.FuncsWithBodies(pass) {
		obj, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
		if obj == nil {
			continue
		}
		fi := &funcInfo{decl: decl, obj: obj}
		scan(pass, decl.Body, fi)
		infos = append(infos, fi)
		byObj[obj] = fi
	}

	accepts := func(fn *types.Func) bool {
		if fi, ok := byObj[fn]; ok {
			return fi.compares && returnsBool(fn)
		}
		return pass.ImportObjectFact(fn, new(acceptsMultipart))
	}
	reads := map[*types.Func]bool{}
	for _, fi := range infos {
		if fi.reads {
			reads[fi.obj] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fi := range infos {
			if reads[fi.obj] {
				continue
			}
			for _, c := range fi.callees {
				if reads[c] || (byObj[c] == nil && pass.ImportObjectFact(c, new(readsMultipart))) {
					reads[fi.obj] = true
					changed = true
					break
				}
			}
		}
	}

	for _, fi := range infos {
		if fi.compares && returnsBool(fi.obj) {
			pass.ExportObjectFact(fi.obj, &acceptsMultipart{})
		}
		if reads[fi.obj] {
			pass.ExportObjectFact(fi.obj, &readsMultipart{})
		}
	}

	for _, fi := range infos {
		if len(fi.parseForms) == 0 || reads[fi.obj] {
			continue
		}
		accepted := fi.compares
		for _, c := range fi.callees {
			if !accepted && accepts(c) {
				accepted = true
			}
		}
		if !accepted {
			continue
		}
		for _, call := range fi.parseForms {
			pass.Reportf(call.Pos(),
				"multipartparse: %s accepts multipart/form-data but only calls ParseForm, which never reads a multipart body, so every field reads empty; call ParseMultipartForm for the multipart encoding",
				fi.decl.Name.Name)
		}
	}
	return nil, nil
}

func returnsBool(fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Results().Len() != 1 {
		return false
	}
	b, ok := sig.Results().At(0).Type().Underlying().(*types.Basic)
	return ok && b.Kind() == types.Bool
}

func scan(pass *analysis.Pass, body *ast.BlockStmt, fi *funcInfo) {
	parents := dominance.Parents(body)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if (x.Op == token.EQL || x.Op == token.NEQ) && (isMultipart(pass, x.X) || isMultipart(pass, x.Y)) {
				if !(x.Op == token.EQL && refuses(x, parents)) {
					fi.compares = true
				}
			}
		case *ast.CaseClause:
			for _, v := range x.List {
				if isMultipart(pass, v) && !(stmtsDiverge(x.Body) && !readsIn(x.Body)) {
					fi.compares = true
				}
			}
		case *ast.CallExpr:
			scanCall(pass, x, parents, fi)
		}
		return true
	})
}

func scanCall(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node, fi *funcInfo) {
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "strings.HasPrefix", "strings.EqualFold", "strings.Contains", "strings.HasSuffix":
		for _, a := range call.Args {
			if isMultipart(pass, a) && !refuses(call, parents) {
				fi.compares = true
			}
		}
		return
	case "mime/multipart.NewReader":
		fi.reads = true
		return
	}
	fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
	if !ok {
		return
	}
	if isRequestMethod(fn) {
		switch fn.Name() {
		case "ParseForm":
			fi.parseForms = append(fi.parseForms, call)
		case "ParseMultipartForm", "MultipartReader", "FormFile":
			fi.reads = true
		}
		return
	}
	fi.callees = append(fi.callees, fn.Origin())
}

func isRequestMethod(fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Recv() != nil && astx.IsNamed(astx.Deref(sig.Recv().Type()), "net/http", "Request")
}

func isMultipart(pass *analysis.Pass, e ast.Expr) bool {
	s, ok := astx.StringConstant(pass, e)
	return ok && s == multipartType
}

func refuses(e ast.Node, parents map[ast.Node]ast.Node) bool {
	cur := e
	for {
		p := parents[cur]
		if b, ok := p.(*ast.BinaryExpr); ok && b.Op == token.LAND {
			cur = p
			continue
		}
		if pe, ok := p.(*ast.ParenExpr); ok {
			cur = pe
			continue
		}
		iff, ok := p.(*ast.IfStmt)
		return ok && iff.Cond == cur && stmtsDiverge(iff.Body.List) && !parsesForm(iff.Body)
	}
}

func stmtsDiverge(stmts []ast.Stmt) bool {
	return len(stmts) > 0 && dominance.Diverges(stmts[len(stmts)-1])
}

func parsesForm(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "ParseMultipartForm", "MultipartReader", "FormFile", "ParseForm":
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func readsIn(stmts []ast.Stmt) bool {
	return parsesForm(&ast.BlockStmt{List: stmts})
}
