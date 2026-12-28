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

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/condguard"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
)

var Analyzer = &analysis.Analyzer{
	Name: "intwrap",
	Doc:  "forbids unsigned→signed conversion, MinInt negation, a caller's count multiplied into a time.Duration, a limit+1 sentinel at a reader, and (page-1)*limit offset math without a bound check first; wrapped values read negative or tiny and slip past the guards after them",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	idx := newPkgIndex(pass)
	for _, f := range astx.ProdFiles(pass) {
		for _, fi := range funcInfos(pass, f) {
			checkFunc(pass, fi, idx)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fi *funcInfo, idx *pkgIndex) {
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
			if decl.Body != nil {
				obj, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
				out = append(out, &funcInfo{name: decl.Name.Name, ft: decl.Type, recv: decl.Recv, body: decl.Body, obj: obj, doc: decl.Doc})
			}
		case *ast.GenDecl:
			out = append(out, genDeclFuncInfos(decl)...)
		}
	}
	return out
}

func genDeclFuncInfos(decl *ast.GenDecl) []*funcInfo {
	var out []*funcInfo
	for _, spec := range decl.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			if i >= len(vs.Values) {
				break
			}
			if lit, ok := ast.Unparen(vs.Values[i]).(*ast.FuncLit); ok && lit.Body != nil {
				out = append(out, &funcInfo{name: name.Name, ft: lit.Type, body: lit.Body, doc: vs.Doc})
			}
		}
	}
	return out
}

func signedTargetConv(pass *analysis.Pass, call *ast.CallExpr) (*types.Basic, int64, bool) {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || len(call.Args) != 1 {
		return nil, 0, false
	}
	tv, ok := pass.TypesInfo.Types[id]
	if !ok || !tv.IsType() {
		return nil, 0, false
	}
	target, ok := tv.Type.(*types.Basic)
	if !ok {
		return nil, 0, false
	}
	switch target.Kind() {
	case types.Int, types.Int64:
		return target, 64, true
	case types.Int32:
		return target, 32, true
	}
	return nil, 0, false
}

func checkUnsignedConv(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node, body *ast.BlockStmt, anyVars map[types.Object]bool) {
	target, tgtWidth, ok := signedTargetConv(pass, call)
	if !ok {
		return
	}
	arg, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return
	}
	obj := pass.TypesInfo.ObjectOf(arg)
	if obj == nil || !anyVars[obj] {
		return
	}
	src, ok := pass.TypesInfo.TypeOf(arg).Underlying().(*types.Basic)
	if !ok || src.Info()&types.IsUnsigned == 0 {
		return
	}
	if width := srcWidth(src); width < 32 || tgtWidth > width {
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
	target, _, ok := signedTargetConv(pass, call)
	if !ok {
		return
	}
	subj := floatBoundSubject(pass, ast.Unparen(call.Args[0]), boundLocals)
	if subj.str == "" || dominatingBound(pass, call, parents, body, subj, boundFloatMax, targetMax(target)) {
		return
	}
	pass.Reportf(call.Pos(),
		"conversion of float bound %s to %s without an upper-bound check: a finite value past the int range converts to an implementation-defined int (MinInt64 on amd64), so a large Max turns negative; compare against math.MaxInt32 first and omit or clamp",
		subj.str, target.Name())
}

func floatBoundSubject(pass *analysis.Pass, arg ast.Expr, boundLocals map[types.Object]bool) subject {
	if deref := floatBoundExpr(pass, arg); deref != nil {
		return subjectOf(pass, deref)
	}
	if aid, ok := arg.(*ast.Ident); ok && boundLocals[pass.TypesInfo.ObjectOf(aid)] {
		return subjectOf(pass, aid)
	}
	return subject{}
}

func floatBoundExpr(pass *analysis.Pass, e ast.Expr) ast.Expr {
	if isFloatBoundDeref(pass, e) {
		return e
	}
	if isRounding(pass, e) {
		inner := ast.Unparen(e.(*ast.CallExpr).Args[0])
		if isFloatBoundDeref(pass, inner) {
			return inner
		}
	}
	return nil
}

func isFloatBoundDeref(pass *analysis.Pass, e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	b, ok := pass.TypesInfo.TypeOf(star).(*types.Basic)
	return ok && (b.Kind() == types.Float64 || b.Kind() == types.Float32)
}

func isRounding(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "math.Ceil", "math.Floor", "math.Round", "math.Trunc", "math.RoundToEven":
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
			if floatBoundExpr(pass, ast.Unparen(rhs)) == nil {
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
	if isConst(pass, un.X) || !isSignedIntExpr(pass, un.X) {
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
		inner := wideningInner(pass, e)
		if inner == nil {
			return e
		}
		e = ast.Unparen(inner)
	}
}

func wideningInner(pass *analysis.Pass, e ast.Expr) ast.Expr {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() {
		return nil
	}
	to, ok1 := tv.Type.Underlying().(*types.Basic)
	from, ok2 := pass.TypesInfo.TypeOf(call.Args[0]).Underlying().(*types.Basic)
	if !ok1 || !ok2 || to.Info()&types.IsInteger == 0 || from.Info()&types.IsInteger == 0 {
		return nil
	}
	if to.Info()&types.IsUnsigned != from.Info()&types.IsUnsigned || pass.TypesSizes.Sizeof(to) < intWidth(pass, from) {
		return nil
	}
	return call.Args[0]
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
	prefix := dominance.Prefix(node, parents, body)
	lastAssign := lastSubjectRebind(pass, prefix, subj)
	if prefixBounds(pass, prefix, lastAssign, subj, family, tgtMax) {
		return true
	}
	for _, cond := range dominance.EnclosingIfConds(node, parents, body) {
		if cond.Pos() >= lastAssign && condBounds(pass, cond, subj, family, tgtMax, true) {
			return true
		}
	}
	return false
}

func lastSubjectRebind(pass *analysis.Pass, prefix [][]ast.Stmt, subj subject) token.Pos {
	last := token.NoPos
	for _, stmts := range prefix {
		for _, st := range stmts {
			if p := subjectRebindPos(pass, st, subj); p > last {
				last = p
			}
		}
	}
	return last
}

func prefixBounds(pass *analysis.Pass, prefix [][]ast.Stmt, after token.Pos, subj subject, family string, tgtMax int64) bool {
	for _, stmts := range prefix {
		for _, st := range stmts {
			if st.Pos() <= after {
				continue
			}
			iff := dominance.IfStmtOf(st)
			if iff != nil && dominance.Diverges(iff.Body) && condBounds(pass, iff.Cond, subj, family, tgtMax, false) {
				return true
			}
		}
	}
	return false
}

func subjectRebindPos(pass *analysis.Pass, st ast.Stmt, subj subject) token.Pos {
	as, ok := st.(*ast.AssignStmt)
	if !ok || subj.obj == nil {
		return token.NoPos
	}
	for _, l := range as.Lhs {
		if id, ok := l.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == subj.obj {
			return as.Pos()
		}
	}
	return token.NoPos
}

func condBounds(pass *analysis.Pass, cond ast.Expr, subj subject, family string, tgtMax int64, holds bool) bool {
	return condguard.Holds(cond, holds, func(e ast.Expr, want bool) bool {
		bin, ok := e.(*ast.BinaryExpr)
		return ok && comparisonBounds(pass, bin, subj, family, tgtMax, want)
	})
}

func comparisonBounds(pass *analysis.Pass, bin *ast.BinaryExpr, subj subject, family string, tgtMax int64, holds bool) bool {
	if !astx.IsComparison(bin.Op) {
		return false
	}
	other, op, ok := matchComparisonSubject(pass, bin, subj)
	if !ok {
		return false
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

func matchComparisonSubject(pass *analysis.Pass, bin *ast.BinaryExpr, subj subject) (ast.Expr, token.Token, bool) {
	if matchesSubject(pass, bin.X, subj) {
		return bin.Y, bin.Op, true
	}
	if matchesSubject(pass, bin.Y, subj) {
		return bin.X, condguard.FlipOp(bin.Op), true
	}
	return nil, 0, false
}

func floatComparisonBounds(pass *analysis.Pass, op token.Token, bound ast.Expr, tgtMax int64, holds bool) bool {
	v := pass.TypesInfo.Types[bound].Value
	if v == nil || (v.Kind() != constant.Int && v.Kind() != constant.Float) {
		return false
	}
	limit := constant.BinaryOp(constant.MakeInt64(tgtMax), token.ADD, constant.MakeInt64(1))
	if !holds {
		if op != token.GEQ && op != token.GTR && op != token.NEQ {
			return false
		}
		op = condguard.NegateOp(op)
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
	i, ok := astx.IntConst(pass, e)
	return ok && i == math.MinInt64
}

func isMathBound(pass *analysis.Pass, e ast.Expr, family string, tgtMax int64) bool {
	q := astx.QualifiedFunc(pass, e)
	if family == boundMax {
		return q == "math.MaxInt32" || ((q == "math.MaxInt" || q == "math.MaxInt64") && tgtMax >= math.MaxInt64)
	}
	return q == "math.MinInt" || q == "math.MinInt64"
}

func isBoundLiteral(pass *analysis.Pass, e ast.Expr, family string, tgtMax int64) bool {
	i, ok := astx.IntConst(pass, e)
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
	if strings.Contains(strings.ToLower(fn.name), "abs") {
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
		if obj := anyAssertLHS(pass, n); obj != nil {
			out[obj] = true
		}
		return true
	})
	return out
}

func anyAssertLHS(pass *analysis.Pass, n ast.Node) types.Object {
	st, ok := n.(*ast.AssignStmt)
	if !ok || len(st.Lhs) != 2 || len(st.Rhs) != 1 {
		return nil
	}
	ta, ok := st.Rhs[0].(*ast.TypeAssertExpr)
	if !ok || ta.Type == nil || !astx.IsEmptyInterface(pass.TypesInfo.TypeOf(ta.X)) {
		return nil
	}
	id, ok := st.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return pass.TypesInfo.ObjectOf(id)
}

func anySwitchVars(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSwitchStmt); ok {
			recordAnyTypeSwitch(pass, ts, out)
		}
		return true
	})
	return out
}

func recordAnyTypeSwitch(pass *analysis.Pass, ts *ast.TypeSwitchStmt, out map[types.Object]bool) {
	switchName := anyTypeSwitchName(pass, ts)
	if switchName == "" {
		return
	}
	for _, cc := range ts.Body.List {
		clause, ok := cc.(*ast.CaseClause)
		if !ok || len(clause.List) != 1 {
			continue
		}
		if caseType := pass.TypesInfo.TypeOf(clause.List[0]); caseType != nil {
			collectTypedIdents(pass, clause, switchName, caseType, out)
		}
	}
}

func anyTypeSwitchName(pass *analysis.Pass, ts *ast.TypeSwitchStmt) string {
	assign, ok := ts.Assign.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) != 1 {
		return ""
	}
	ta, ok := assign.Rhs[0].(*ast.TypeAssertExpr)
	if !ok || ta.Type != nil || !astx.IsEmptyInterface(pass.TypesInfo.TypeOf(ta.X)) {
		return ""
	}
	id, ok := assign.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return ""
	}
	return id.Name
}

func collectTypedIdents(pass *analysis.Pass, clause *ast.CaseClause, name string, caseType types.Type, out map[types.Object]bool) {
	ast.Inspect(clause, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id.Name != name {
			return true
		}
		obj := pass.TypesInfo.ObjectOf(id)
		if obj != nil {
			if t := pass.TypesInfo.TypeOf(id); t != nil && types.Identical(t, caseType) {
				out[obj] = true
			}
		}
		return true
	})
}
