// Package siblingresult reports a call site that binds a function's
// results and blanks one its doc comment marks must-use:
//
//	//gofastr:mustuse <result>...
//
// where each word is a result's declared name or its index. The mark
// reaches other packages as a fact, and a marker that names no result is
// itself reported. Read the result and act on it; a site that blanks it on
// purpose carries //gofastr:allow(siblingresult) <why>.
package siblingresult

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "siblingresult",
	Doc:       "report a call site that blanks a result its function's doc marks //gofastr:mustuse",
	Run:       run,
	FactTypes: []analysis.Fact{(*mustUse)(nil)},
}

type mustUse struct{ Index []int }

func (*mustUse) AFact() {}

func (f *mustUse) String() string { return fmt.Sprintf("mustUse%v", f.Index) }

const directive = "//gofastr:mustuse"

func run(pass *analysis.Pass) (any, error) {
	marks := collectMarks(pass)
	for _, fn := range slices.SortedFunc(maps.Keys(marks), func(a, b *types.Func) int { return int(a.Pos() - b.Pos()) }) {
		pass.ExportObjectFact(fn, &mustUse{Index: marks[fn]})
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var lhs, rhs []ast.Expr
			switch st := n.(type) {
			case *ast.AssignStmt:
				lhs, rhs = st.Lhs, st.Rhs
			case *ast.ValueSpec:
				for _, id := range st.Names {
					lhs = append(lhs, id)
				}
				rhs = st.Values
			default:
				return true
			}
			if len(rhs) != 1 {
				return true
			}
			call, ok := ast.Unparen(rhs[0]).(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := typeutil.StaticCallee(pass.TypesInfo, call)
			if fn == nil {
				return true
			}
			fn = fn.Origin()
			res := fn.Signature().Results()
			if res.Len() != len(lhs) || allBlank(lhs) {
				return true
			}
			idx := marks[fn]
			if fn.Pkg() != pass.Pkg {
				var fact mustUse
				if pass.ImportObjectFact(fn, &fact) {
					idx = fact.Index
				}
			}
			for _, i := range idx {
				if isBlank(lhs[i]) {
					pass.Reportf(call.Pos(), "%s's result %s is marked %s and this call blanks it: read it and act on it, the way the function's other callers do",
						fn.Name(), resultName(fn, i), directive)
				}
			}
			return true
		})
	}
	return nil, nil
}

func isBlank(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "_"
}

func allBlank(lhs []ast.Expr) bool {
	for _, l := range lhs {
		if !isBlank(l) {
			return false
		}
	}
	return true
}

func collectMarks(pass *analysis.Pass) map[*types.Func][]int {
	out := map[*types.Func][]int{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Doc == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			res := fn.Signature().Results()
			for _, c := range fd.Doc.List {
				rest, ok := strings.CutPrefix(c.Text, directive)
				if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
					continue
				}
				words := strings.Fields(rest)
				if len(words) == 0 {
					pass.Reportf(fd.Name.Pos(), "%s names no result of %s", directive, fn.Name())
				}
				for _, word := range words {
					idx := resultIndex(res, word)
					if idx < 0 {
						pass.Reportf(fd.Name.Pos(), "%s names %q, which is not a result of %s", directive, word, fn.Name())
						continue
					}
					if !slices.Contains(out[fn], idx) {
						out[fn] = append(out[fn], idx)
					}
				}
			}
		}
	}
	return out
}

func resultIndex(res *types.Tuple, word string) int {
	for i := range res.Len() {
		if res.At(i).Name() == word {
			return i
		}
	}
	if n, err := strconv.Atoi(word); err == nil && n >= 0 && n < res.Len() {
		return n
	}
	return -1
}

func resultName(fn *types.Func, i int) string {
	if n := fn.Signature().Results().At(i).Name(); n != "" && n != "_" {
		return n
	}
	return "#" + strconv.Itoa(i)
}
