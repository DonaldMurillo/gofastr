// Package intwrap reports signed-integer wraps that slip past range checks:
// an unsigned value unboxed from an any converted to a signed int (A), its
// negation inside an abs (B), a *float64 bound converted to an int (C), a
// caller's value multiplied into a time.Duration (D), limit+1 handed to
// io.LimitReader, io.CopyN or http.MaxBytesReader (E), and page offset
// arithmetic (F), each with no bound compared first. Compare against the
// target's maximum (or math.MinInt64) before the conversion or arithmetic.
package intwrap

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"math"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "intwrap",
	Doc:  "forbids unsigned→signed conversion, MinInt negation, a caller's count multiplied into a time.Duration, a limit+1 sentinel at a reader, and (page-1)*limit offset math without a bound check first; wrapped values read negative or tiny and slip past the guards after them",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	idx := newPkgIndex(pass)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fi := range funcInfos(pass, f) {
			checkOverflowArms(pass, fi, idx)
			parents := dominance.Parents(fi.body)
			abs := isAbsFunc(fi)
			anyVars := unboundedSources(pass, fi.body)
			boundLocals := floatBoundLocals(pass, fi.body)
			ast.Inspect(fi.body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					checkUnsignedConv(pass, x, parents, fi.body, anyVars)
					checkFloatBoundConv(pass, x, parents, fi.body, boundLocals)
				case *ast.UnaryExpr:
					if abs && x.Op == token.SUB {
						checkAbsNeg(pass, x, parents, fi.body, anyVars)
					}
				}
				return true
			})
		}
	}
	return nil, nil
}

type funcInfo struct {
	name string
	ft   *ast.FuncType
	recv *ast.FieldList
	body *ast.BlockStmt
	obj  *types.Func
	doc  *ast.CommentGroup
}

func funcInfos(pass *analysis.Pass, f *ast.File) []*funcInfo {
	var out []*funcInfo
	for _, d := range f.Decls {
		switch decl := d.(type) {
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			obj, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
			out = append(out, &funcInfo{name: decl.Name.Name, ft: decl.Type, recv: decl.Recv, body: decl.Body, obj: obj, doc: decl.Doc})
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						break
					}
					lit, ok := ast.Unparen(vs.Values[i]).(*ast.FuncLit)
					if !ok || lit.Body == nil {
						continue
					}
					out = append(out, &funcInfo{name: name.Name, ft: lit.Type, body: lit.Body, doc: vs.Doc})
				}
			}
		}
	}
	return out
}

func checkUnsignedConv(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node, body *ast.BlockStmt, anyVars map[types.Object]bool) {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || len(call.Args) != 1 {
		return
	}
	tv, ok := pass.TypesInfo.Types[id]
	if !ok || !tv.IsType() {
		return
	}
	target, ok := tv.Type.(*types.Basic)
	if !ok {
		return
	}
	var tgtWidth int64
	switch target.Kind() {
	case types.Int:
		tgtWidth = 64
	case types.Int32:
		tgtWidth = 32
	case types.Int64:
		tgtWidth = 64
	default:
		return
	}
	arg, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return
	}
	obj := pass.TypesInfo.ObjectOf(arg)
	if obj == nil {
		return
	}
	if !anyVars[obj] {
		return
	}
	src, ok := pass.TypesInfo.TypeOf(arg).Underlying().(*types.Basic)
	if !ok || src.Info()&types.IsUnsigned == 0 {
		return
	}
	width := srcWidth(src)
	if width < 32 || tgtWidth > width {
		return
	}
	if dominatingBound(pass, call, parents, body, subjectOf(pass, arg), boundMax, targetMax(target)) {
		return
	}
	pass.Reportf(call.Pos(),
		"conversion %s → %s without a dominating bound check: out-of-range values wrap negative and slip past Max-only guards; compare against math.Max%s first",
		src.Name(), target.Name(), maxSuffix(tgtWidth))
}

func checkFloatBoundConv(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node, body *ast.BlockStmt, boundLocals map[types.Object]bool) {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || len(call.Args) != 1 {
		return
	}
	tv, ok := pass.TypesInfo.Types[id]
	if !ok || !tv.IsType() {
		return
	}
	target, ok := tv.Type.(*types.Basic)
	if !ok {
		return
	}
	switch target.Kind() {
	case types.Int, types.Int32, types.Int64:
	default:
		return
	}
	arg := ast.Unparen(call.Args[0])
	var subj subject
	switch {
	case isFloatBoundDeref(pass, arg):
		subj = subjectOf(pass, arg)
	case isRounding(pass, arg) && isFloatBoundDeref(pass, ast.Unparen(arg.(*ast.CallExpr).Args[0])):
		subj = subjectOf(pass, ast.Unparen(arg.(*ast.CallExpr).Args[0]))
	default:
		aid, ok := arg.(*ast.Ident)
		if !ok || !boundLocals[pass.TypesInfo.ObjectOf(aid)] {
			return
		}
		subj = subjectOf(pass, aid)
	}
	if subj.str == "" {
		return
	}
	if dominatingBound(pass, call, parents, body, subj, boundFloatMax, targetMax(target)) {
		return
	}
	pass.Reportf(call.Pos(),
		"conversion of float bound %s to %s without an upper-bound check: a finite value past the int range converts to an implementation-defined int (MinInt64 on amd64), so a large Max turns negative; compare against math.MaxInt32 first and omit or clamp",
		subj.str, target.Name())
}

func isFloatBoundDeref(pass *analysis.Pass, e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	t := pass.TypesInfo.TypeOf(star)
	b, ok := t.(*types.Basic)
	return ok && (b.Kind() == types.Float64 || b.Kind() == types.Float32)
}

func isRounding(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := pass.TypesInfo.Uses[pkg].(*types.PkgName)
	if !ok || pn.Imported().Path() != "math" {
		return false
	}
	switch sel.Sel.Name {
	case "Ceil", "Floor", "Round", "Trunc", "RoundToEven":
		return true
	}
	return false
}

func floatBoundLocals(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, rhs := range as.Rhs {
			rhs = ast.Unparen(rhs)
			if !isFloatBoundDeref(pass, rhs) && !(isRounding(pass, rhs) && isFloatBoundDeref(pass, ast.Unparen(rhs.(*ast.CallExpr).Args[0]))) {
				continue
			}
			if id, ok := as.Lhs[i].(*ast.Ident); ok {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					out[obj] = true
				}
			}
		}
		return true
	})
	return out
}

func checkAbsNeg(pass *analysis.Pass, un *ast.UnaryExpr, parents map[ast.Node]ast.Node, body *ast.BlockStmt, anyVars map[types.Object]bool) {
	if tv, ok := pass.TypesInfo.Types[un.X]; ok && tv.Value != nil {
		return
	}
	t := pass.TypesInfo.TypeOf(un.X)
	if t == nil {
		return
	}
	b, ok := t.Underlying().(*types.Basic)
	if !ok || b.Info()&types.IsInteger == 0 || b.Info()&types.IsUnsigned != 0 {
		return
	}
	subj := subjectOf(pass, un.X)
	if subj.str == "" || subj.obj == nil || !anyVars[subj.obj] {
		return
	}
	if dominatingBound(pass, un, parents, body, subj, boundMin, math.MaxInt64) {
		return
	}
	pass.Reportf(un.Pos(),
		"negation of %s in an abs without a MinInt check: -MinInt wraps back negative, so abs returns a negative; compare against math.MinInt64 first and saturate",
		subj.str)
}

type subject struct {
	obj types.Object
	str string
}

func subjectOf(pass *analysis.Pass, e ast.Expr) subject {
	switch x := e.(type) {
	case *ast.Ident:
		return subject{obj: pass.TypesInfo.ObjectOf(x), str: types.ExprString(x)}
	case *ast.SelectorExpr, *ast.StarExpr:
		return subject{str: types.ExprString(x)}
	default:
		return subject{}
	}
}

func matchesSubject(pass *analysis.Pass, e ast.Expr, s subject) bool {
	e = unwrapWidening(pass, e)
	switch x := e.(type) {
	case *ast.Ident:
		return s.obj != nil && pass.TypesInfo.ObjectOf(x) == s.obj
	case *ast.SelectorExpr, *ast.StarExpr:
		return s.str != "" && types.ExprString(x) == s.str
	}
	return false
}

func unwrapWidening(pass *analysis.Pass, e ast.Expr) ast.Expr {
	e = ast.Unparen(e)
	for {
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return e
		}
		tv, ok := pass.TypesInfo.Types[call.Fun]
		if !ok || !tv.IsType() {
			return e
		}
		to, ok1 := tv.Type.Underlying().(*types.Basic)
		from, ok2 := pass.TypesInfo.TypeOf(call.Args[0]).Underlying().(*types.Basic)
		if !ok1 || !ok2 || to.Info()&types.IsInteger == 0 || from.Info()&types.IsInteger == 0 {
			return e
		}
		if to.Info()&types.IsUnsigned != from.Info()&types.IsUnsigned {
			return e
		}
		if pass.TypesSizes.Sizeof(to) < intWidth(pass, from) {
			return e
		}
		e = ast.Unparen(call.Args[0])
	}
}

func intWidth(pass *analysis.Pass, b *types.Basic) int64 {
	switch b.Kind() {
	case types.Int, types.Uint, types.Uintptr:
		return 8
	}
	return pass.TypesSizes.Sizeof(b)
}

const (
	boundMax      = "max"
	boundMin      = "min"
	boundFloatMax = "floatmax"
)

func dominatingBound(pass *analysis.Pass, node ast.Node, parents map[ast.Node]ast.Node, body *ast.BlockStmt, subj subject, family string, tgtMax int64) bool {
	lastAssign := token.NoPos
	for _, stmts := range dominance.Prefix(node, parents, body) {
		for _, st := range stmts {
			if p := subjectRebindPos(pass, st, subj); p > lastAssign {
				lastAssign = p
			}
		}
	}
	for _, stmts := range dominance.Prefix(node, parents, body) {
		for _, st := range stmts {
			if st.Pos() <= lastAssign {
				continue
			}
			iff := dominance.IfStmtOf(st)
			if iff == nil || !dominance.Diverges(iff.Body) {
				continue
			}
			if condBounds(pass, iff.Cond, subj, family, tgtMax, false) {
				return true
			}
		}
	}
	for _, cond := range dominance.EnclosingIfConds(node, parents, body) {
		if cond.Pos() < lastAssign {
			continue
		}
		if condBounds(pass, cond, subj, family, tgtMax, true) {
			return true
		}
	}
	return false
}

func subjectRebindPos(pass *analysis.Pass, st ast.Stmt, subj subject) token.Pos {
	as, ok := st.(*ast.AssignStmt)
	if !ok {
		return token.NoPos
	}
	for _, l := range as.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok {
			continue
		}
		if subj.obj != nil && pass.TypesInfo.ObjectOf(id) == subj.obj {
			return as.Pos()
		}
	}
	return token.NoPos
}

func condBounds(pass *analysis.Pass, cond ast.Expr, subj subject, family string, tgtMax int64, holds bool) bool {
	switch x := cond.(type) {
	case *ast.ParenExpr:
		return condBounds(pass, x.X, subj, family, tgtMax, holds)
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return condBounds(pass, x.X, subj, family, tgtMax, !holds)
		}
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			if holds {
				return condBounds(pass, x.X, subj, family, tgtMax, true) || condBounds(pass, x.Y, subj, family, tgtMax, true)
			}
			return condBounds(pass, x.X, subj, family, tgtMax, false) && condBounds(pass, x.Y, subj, family, tgtMax, false)
		case token.LOR:
			if holds {
				return condBounds(pass, x.X, subj, family, tgtMax, true) && condBounds(pass, x.Y, subj, family, tgtMax, true)
			}
			return condBounds(pass, x.X, subj, family, tgtMax, false) || condBounds(pass, x.Y, subj, family, tgtMax, false)
		}
		return comparisonBounds(pass, x, subj, family, tgtMax, holds)
	}
	return false
}

func comparisonBounds(pass *analysis.Pass, bin *ast.BinaryExpr, subj subject, family string, tgtMax int64, holds bool) bool {
	if !isComparison(bin.Op) {
		return false
	}
	var other ast.Expr
	subjectOnLeft := matchesSubject(pass, bin.X, subj)
	switch {
	case subjectOnLeft:
		other = bin.Y
	case matchesSubject(pass, bin.Y, subj):
		other = bin.X
	default:
		return false
	}
	op := bin.Op
	if !subjectOnLeft {
		op = astx.FlipComparison(op)
	}
	if family == boundFloatMax {
		return floatComparisonBounds(pass, op, other, tgtMax, holds)
	}
	if !isMathBound(pass, other, family, tgtMax) && !isBoundLiteral(pass, other, family, tgtMax) {
		return false
	}
	whenTrue, whenFalse := boundSide(pass, op, other, family)
	if holds {
		return whenTrue
	}
	return whenFalse
}

func floatComparisonBounds(pass *analysis.Pass, op token.Token, bound ast.Expr, tgtMax int64, holds bool) bool {
	v := pass.TypesInfo.Types[bound].Value
	if v == nil || (v.Kind() != constant.Int && v.Kind() != constant.Float) {
		return false
	}
	limit := constant.BinaryOp(constant.MakeInt64(tgtMax), token.ADD, constant.MakeInt64(1))
	if !holds {
		switch op {
		case token.GEQ:
			op = token.LSS
		case token.GTR:
			op = token.LEQ
		case token.NEQ:
			op = token.EQL
		default:
			return false
		}
	}
	switch op {
	case token.LSS:
		return constant.Compare(v, token.LEQ, limit)
	case token.LEQ, token.EQL:
		return constant.Compare(v, token.LSS, limit)
	}
	return false
}

func boundSide(pass *analysis.Pass, op token.Token, bound ast.Expr, family string) (whenTrue, whenFalse bool) {
	if family == boundMax {
		switch op {
		case token.LSS, token.LEQ, token.EQL:
			return true, false
		case token.GTR, token.GEQ, token.NEQ:
			return false, true
		}
		return false, false
	}
	switch op {
	case token.GTR:
		return true, false
	case token.LEQ:
		return false, true
	case token.EQL:
		return false, isExactMinBound(pass, bound)
	}
	return false, false
}

func isExactMinBound(pass *analysis.Pass, e ast.Expr) bool {
	if isMathBound(pass, e, boundMin, math.MaxInt64) {
		return true
	}
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	i, ok := constant.Int64Val(tv.Value)
	return ok && i == math.MinInt64
}

func isMathBound(pass *analysis.Pass, e ast.Expr, family string, tgtMax int64) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := pass.TypesInfo.ObjectOf(x).(*types.PkgName)
	if !ok || pn.Imported().Path() != "math" {
		return false
	}
	if family == boundMax {
		switch sel.Sel.Name {
		case "MaxInt32":
			return true
		case "MaxInt", "MaxInt64":
			return tgtMax >= math.MaxInt64
		}
		return false
	}
	switch sel.Sel.Name {
	case "MinInt", "MinInt64":
		return true
	}
	return false
}

func isBoundLiteral(pass *analysis.Pass, e ast.Expr, family string, tgtMax int64) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	iv := constant.ToInt(tv.Value)
	if iv.Kind() != constant.Int {
		return false
	}
	i, ok := constant.Int64Val(iv)
	if !ok {
		return false
	}
	if family == boundMax {
		return i >= 0 && i <= tgtMax
	}
	return i <= -(1 << 31)
}

func targetMax(target *types.Basic) int64 {
	if target.Kind() == types.Int32 {
		return math.MaxInt32
	}
	return math.MaxInt64
}

func isAbsFunc(fn *funcInfo) bool {
	name := strings.ToLower(fn.name)
	if strings.Contains(name, "abs") {
		return true
	}
	return fn.doc != nil && strings.Contains(strings.ToLower(fn.doc.Text()), "abs")
}

func srcWidth(b *types.Basic) int64 {
	switch b.Kind() {
	case types.Uint8:
		return 8
	case types.Uint16:
		return 16
	case types.Uint32:
		return 32
	case types.Uint, types.Uint64:
		return 64
	default:
		return 0
	}
}

func maxSuffix(width int64) string {
	if width == 32 {
		return "Int32"
	}
	return "Int64"
}

func isComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
}

func unboundedSources(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := anySwitchVars(pass, body)
	for obj := range anyAssertVars(pass, body) {
		out[obj] = true
	}
	return out
}

func anyAssertVars(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Lhs) != 2 || len(st.Rhs) != 1 {
			return true
		}
		ta, ok := st.Rhs[0].(*ast.TypeAssertExpr)
		if !ok || ta.Type == nil {
			return true
		}
		if t := pass.TypesInfo.TypeOf(ta.X); t == nil {
			return true
		} else if iface, ok := t.Underlying().(*types.Interface); !ok || iface.NumMethods() != 0 {
			return true
		}
		if id, ok := st.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out[obj] = true
			}
		}
		return true
	})
	return out
}

func anySwitchVars(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			return true
		}
		assign, ok := ts.Assign.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 {
			return true
		}
		ta, ok := assign.Rhs[0].(*ast.TypeAssertExpr)
		if !ok || ta.Type != nil {
			return true
		}
		if t := pass.TypesInfo.TypeOf(ta.X); t == nil {
			return true
		} else if iface, ok := t.Underlying().(*types.Interface); !ok || iface.NumMethods() != 0 {
			return true
		}
		switchName := ""
		if lhs := assign.Lhs; len(lhs) == 1 {
			if id, ok := lhs[0].(*ast.Ident); ok && id.Name != "_" {
				switchName = id.Name
			}
		}
		if switchName == "" {
			return true
		}
		for _, cc := range ts.Body.List {
			clause, ok := cc.(*ast.CaseClause)
			if !ok || len(clause.List) != 1 {
				continue
			}
			caseType := pass.TypesInfo.TypeOf(clause.List[0])
			if caseType == nil {
				continue
			}
			ast.Inspect(clause, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || id.Name != switchName {
					return true
				}
				obj := pass.TypesInfo.ObjectOf(id)
				if obj == nil {
					return true
				}
				if t := pass.TypesInfo.TypeOf(id); t != nil && types.Identical(t, caseType) {
					out[obj] = true
				}
				return true
			})
		}
		return true
	})
	return out
}
