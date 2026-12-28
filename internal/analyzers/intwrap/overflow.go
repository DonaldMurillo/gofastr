package intwrap

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

var (
	maxNameRe    = regexp.MustCompile(`(?i)max|limit|cap|ceil`)
	offsetNameRe = regexp.MustCompile(`(?i)^(offset|skip)|(offset|skip)$`)
)

func checkOverflowArms(pass *analysis.Pass, fn *funcInfo, idx *pkgIndex) {
	r := newRoots(pass, fn, idx)
	usesBitsMul := bodyUsesBitsMul(pass, fn.body)
	offsetUses := offsetTargets(fn.body)
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op == token.MUL {
				checkDurationMul(pass, fn, r, x)
				if !usesBitsMul {
					checkOffsetMul(pass, fn, r, x, offsetUses)
				}
			}
		case *ast.CallExpr:
			checkSentinelPlus(pass, fn, r, x)
		}
		return true
	})
}

func bodyUsesBitsMul(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && strings.HasPrefix(astx.QualifiedFunc(pass, call.Fun), "math/bits.Mul") {
			found = true
		}
		return !found
	})
	return found
}

func checkDurationMul(pass *analysis.Pass, fn *funcInfo, r *roots, mul *ast.BinaryExpr) {
	for _, pair := range [][2]ast.Expr{{mul.X, mul.Y}, {mul.Y, mul.X}} {
		if checkDurationPair(pass, fn, r, mul, ast.Unparen(pair[0]), ast.Unparen(pair[1])) {
			return
		}
	}
}

func checkDurationPair(pass *analysis.Pass, fn *funcInfo, r *roots, mul *ast.BinaryExpr, conv, unit ast.Expr) bool {
	if !isTimeUnit(pass, unit) {
		return false
	}
	arg := durationConvArg(pass, conv)
	if arg == nil || !isSignedIntExpr(pass, arg) {
		return false
	}
	subj := unconvert(pass, arg)
	if isConst(pass, subj) || !r.rooted(subj, false) || upperBoundedBefore(pass, fn.body, subj, mul.Pos()) {
		return false
	}
	pass.Reportf(mul.Pos(),
		"time.Duration(%s) * %s with no upper bound on %s first: a large value wraps int64 (584 years reads as 290ms, -2^55 as 0); compare %s against max/unit and refuse or clamp before the multiply",
		types.ExprString(subj), types.ExprString(unit), types.ExprString(subj), types.ExprString(subj))
	return true
}

func durationConvArg(pass *analysis.Pass, e ast.Expr) ast.Expr {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() || !astx.IsNamed(types.Unalias(tv.Type), "time", "Duration") {
		return nil
	}
	return call.Args[0]
}

func checkSentinelPlus(pass *analysis.Pass, fn *funcInfo, r *roots, call *ast.CallExpr) {
	args, name := sentinelLimitArgs(pass, call)
	for _, a := range args {
		checkSentinelArg(pass, fn, r, a, name)
	}
}

func sentinelLimitArgs(pass *analysis.Pass, call *ast.CallExpr) ([]ast.Expr, string) {
	switch q := astx.QualifiedFunc(pass, call.Fun); q {
	case "io.LimitReader":
		if len(call.Args) == 2 {
			return call.Args[1:], "io.LimitReader"
		}
	case "io.CopyN", "net/http.MaxBytesReader":
		if len(call.Args) == 3 {
			return call.Args[2:], q[strings.LastIndex(q, "/")+1:]
		}
	}
	return nil, ""
}

func checkSentinelArg(pass *analysis.Pass, fn *funcInfo, r *roots, a ast.Expr, name string) {
	add, ok := ast.Unparen(a).(*ast.BinaryExpr)
	if !ok || add.Op != token.ADD {
		return
	}
	subj := sentinelAddSubject(pass, add)
	if subj == nil || !isSignedIntExpr(pass, subj) || isConst(pass, subj) || !r.rooted(subj, true) {
		return
	}
	if upperBoundedBefore(pass, fn.body, subj, add.Pos()) {
		return
	}
	pass.Reportf(add.Pos(),
		"%s to %s with no upper bound on %s: at math.MaxInt64 (no cap) the sum wraps negative and %s reads or allocates nothing; keep the cap when %s >= math.MaxInt64 and add only below it",
		types.ExprString(add), name, types.ExprString(subj), name, types.ExprString(subj))
}

func sentinelAddSubject(pass *analysis.Pass, add *ast.BinaryExpr) ast.Expr {
	x, y := ast.Unparen(add.X), ast.Unparen(add.Y)
	if posConst(pass, y) {
		return x
	}
	if posConst(pass, x) {
		return add.Y
	}
	return nil
}

func posConst(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.Int && constant.Sign(tv.Value) > 0
}

func checkOffsetMul(pass *analysis.Pass, fn *funcInfo, r *roots, mul *ast.BinaryExpr, offsetUses map[ast.Expr]bool) {
	a, b := ast.Unparen(mul.X), ast.Unparen(mul.Y)
	if !isSignedIntExpr(pass, a) || !isSignedIntExpr(pass, b) || isConst(pass, a) || isConst(pass, b) {
		return
	}
	if !isMinusOne(pass, a) && !isMinusOne(pass, b) && !offsetUses[mul] {
		return
	}
	ops := []ast.Expr{operandOf(pass, a), operandOf(pass, b)}
	if divisionPrecheck(pass, fn.body, ops, mul.Pos()) {
		return
	}
	if !anyUnboundedRoot(pass, fn.body, r, ops, mul.Pos()) {
		return
	}
	pass.Reportf(mul.Pos(),
		"offset %s with no overflow pre-check: a large page or limit wraps int and the skip lands inside the cap (?page=MaxInt64 served page 1); check %s > math.MaxInt/%s first (pagination.OffsetForPage), or use math/bits.Mul",
		types.ExprString(mul), types.ExprString(ops[0]), types.ExprString(ops[1]))
}

func anyUnboundedRoot(pass *analysis.Pass, body *ast.BlockStmt, r *roots, ops []ast.Expr, pos token.Pos) bool {
	for _, op := range ops {
		if r.rooted(op, false) && !upperBoundedBefore(pass, body, op, pos) {
			return true
		}
	}
	return false
}

func operandOf(pass *analysis.Pass, e ast.Expr) ast.Expr {
	if isMinusOne(pass, e) {
		return ast.Unparen(e.(*ast.BinaryExpr).X)
	}
	return e
}

func isMinusOne(pass *analysis.Pass, e ast.Expr) bool {
	bin, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || bin.Op != token.SUB {
		return false
	}
	n, ok := astx.IntConst(pass, bin.Y)
	return ok && n == 1
}

func offsetTargets(body *ast.BlockStmt) map[ast.Expr]bool {
	out := map[ast.Expr]bool{}
	mark := func(name string, e ast.Expr) {
		if offsetNameRe.MatchString(name) {
			if bin, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && bin.Op == token.MUL {
				out[bin] = true
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		scanOffsetTarget(n, mark)
		return true
	})
	return out
}

func scanOffsetTarget(n ast.Node, mark func(string, ast.Expr)) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		if len(x.Lhs) == len(x.Rhs) {
			for i, l := range x.Lhs {
				mark(lastName(l), x.Rhs[i])
			}
		}
	case *ast.ValueSpec:
		for i, v := range x.Values {
			if i < len(x.Names) {
				mark(x.Names[i].Name, v)
			}
		}
	case *ast.KeyValueExpr:
		mark(lastName(x.Key), x.Value)
	case *ast.CallExpr:
		for _, a := range x.Args {
			mark(lastName(x.Fun), a)
		}
	}
}

func lastName(e ast.Expr) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return strings.Trim(x.Value, "\"`")
		}
	}
	return ""
}

func divisionPrecheck(pass *analysis.Pass, body *ast.BlockStmt, ops []ast.Expr, pos token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found || n == nil || n.Pos() >= pos {
			return !found
		}
		if bin, ok := n.(*ast.BinaryExpr); ok && astx.IsComparison(bin.Op) && dividesByAny(pass, bin, ops) {
			found = true
		}
		return !found
	})
	return found
}

func dividesByAny(pass *analysis.Pass, bin *ast.BinaryExpr, ops []ast.Expr) bool {
	found := false
	ast.Inspect(bin, func(m ast.Node) bool {
		q, ok := m.(*ast.BinaryExpr)
		if ok && q.Op == token.QUO {
			for _, op := range ops {
				if sameExpr(pass, q.Y, op) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func upperBoundedBefore(pass *analysis.Pass, body *ast.BlockStmt, subj ast.Expr, pos token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found || n == nil || n.Pos() >= pos {
			return false
		}
		if nodeBoundsSubject(pass, n, subj) {
			found = true
		}
		return !found
	})
	return found
}

func nodeBoundsSubject(pass *analysis.Pass, n ast.Node, subj ast.Expr) bool {
	switch x := n.(type) {
	case *ast.AssignStmt:
		return assignMinBounds(pass, x, subj)
	case *ast.BinaryExpr:
		if !astx.IsComparison(x.Op) || x.Op == token.EQL || x.Op == token.NEQ {
			return false
		}
		return (sameExpr(pass, x.X, subj) && isUpperBound(pass, x.Y)) ||
			(sameExpr(pass, x.Y, subj) && isUpperBound(pass, x.X))
	}
	return false
}

func assignMinBounds(pass *analysis.Pass, as *ast.AssignStmt, subj ast.Expr) bool {
	if len(as.Lhs) != len(as.Rhs) {
		return false
	}
	for i, l := range as.Lhs {
		if sameExpr(pass, l, subj) && astx.IsBuiltin(pass, as.Rhs[i], "min") {
			return true
		}
	}
	return false
}

func isUpperBound(pass *analysis.Pass, e ast.Expr) bool {
	e = unconvert(pass, e)
	if tv, ok := pass.TypesInfo.Types[e]; ok && tv.Value != nil {
		return constAboveOne(tv.Value)
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if maxNameRe.MatchString(x.Name) {
				found = true
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "len" || id.Name == "cap") {
				found = true
			}
		}
		return !found
	})
	return found
}

func constAboveOne(v constant.Value) bool {
	if iv := constant.ToInt(v); iv.Kind() == constant.Int {
		return constant.Compare(iv, token.GTR, constant.MakeInt64(1))
	}
	f, ok := constant.Float64Val(constant.ToFloat(v))
	return ok && f > 1
}

func sameExpr(pass *analysis.Pass, a, b ast.Expr) bool {
	a, b = unconvert(pass, a), unconvert(pass, b)
	if ia, ok := a.(*ast.Ident); ok {
		ib, ok := b.(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(ia) != nil && pass.TypesInfo.ObjectOf(ia) == pass.TypesInfo.ObjectOf(ib)
	}
	return types.ExprString(a) == types.ExprString(b)
}

func unconvert(pass *analysis.Pass, e ast.Expr) ast.Expr {
	for {
		e = ast.Unparen(e)
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return e
		}
		tv, ok := pass.TypesInfo.Types[call.Fun]
		if !ok || !tv.IsType() {
			return e
		}
		if _, ok := tv.Type.Underlying().(*types.Basic); !ok {
			return e
		}
		e = call.Args[0]
	}
}

func isConst(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	return ok && tv.Value != nil
}

func isSignedIntExpr(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0 && b.Info()&types.IsUnsigned == 0
}

func isTimeUnit(pass *analysis.Pass, e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	obj, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Const)
	if !ok || obj.Pkg() == nil || obj.Pkg().Path() != "time" {
		return false
	}
	switch obj.Name() {
	case "Microsecond", "Millisecond", "Second", "Minute", "Hour":
		return true
	}
	return false
}

type roots struct {
	pass   *analysis.Pass
	idx    *pkgIndex
	params map[types.Object]bool
	recv   types.Object
	locals map[types.Object][]ast.Expr
	parsed map[types.Object]bool
}

func newRoots(pass *analysis.Pass, fn *funcInfo, idx *pkgIndex) *roots {
	r := &roots{pass: pass, idx: idx, params: map[types.Object]bool{}, locals: map[types.Object][]ast.Expr{}, parsed: map[types.Object]bool{}}
	for obj, i := range astx.ParamIndexes(pass, fn.ft) {
		if fn.obj == nil || !idx.constantOnly(fn.obj, i) {
			r.params[obj] = true
		}
	}
	if fn.recv != nil && len(fn.recv.List) == 1 && len(fn.recv.List[0].Names) == 1 {
		r.recv = pass.TypesInfo.ObjectOf(fn.recv.List[0].Names[0])
	}
	ast.Inspect(fn.body, func(n ast.Node) bool {
		r.recordBinding(n)
		return true
	})
	return r
}

func (r *roots) recordBinding(n ast.Node) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		r.recordAssign(x)
	case *ast.ValueSpec:
		for i, v := range x.Values {
			if i < len(x.Names) {
				if obj := r.pass.TypesInfo.ObjectOf(x.Names[i]); obj != nil {
					r.locals[obj] = append(r.locals[obj], v)
				}
			}
		}
	}
}

func (r *roots) recordAssign(x *ast.AssignStmt) {
	if len(x.Rhs) == 1 && len(x.Lhs) >= 1 {
		rhs := ast.Unparen(x.Rhs[0])
		if isParseCall(r.pass, rhs) || isExtraction(r.pass, rhs) {
			if obj := astIdentObj(r.pass, x.Lhs[0]); obj != nil {
				r.parsed[obj] = true
			}
		}
	}
	if len(x.Lhs) != len(x.Rhs) {
		return
	}
	for i, l := range x.Lhs {
		if obj := astIdentObj(r.pass, l); obj != nil {
			r.locals[obj] = append(r.locals[obj], x.Rhs[i])
		}
	}
}

func astIdentObj(pass *analysis.Pass, e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	return pass.TypesInfo.ObjectOf(id)
}

func (r *roots) rooted(e ast.Expr, withRecv bool) bool {
	return r.rootedDepth(e, withRecv, 0)
}

func (r *roots) rootedDepth(e ast.Expr, withRecv bool, depth int) bool {
	if depth > 8 {
		return false
	}
	e = unconvert(r.pass, e)
	switch x := e.(type) {
	case *ast.Ident:
		return r.identRooted(x, withRecv, depth)
	case *ast.SelectorExpr:
		return r.selectorRooted(x, withRecv, depth)
	case *ast.StarExpr:
		return r.rootedDepth(x.X, withRecv, depth+1)
	case *ast.IndexExpr, *ast.TypeAssertExpr:
		return isExtraction(r.pass, e)
	case *ast.BinaryExpr:
		return r.rootedDepth(x.X, withRecv, depth+1) || r.rootedDepth(x.Y, withRecv, depth+1)
	}
	return false
}

func (r *roots) identRooted(x *ast.Ident, withRecv bool, depth int) bool {
	obj := r.pass.TypesInfo.ObjectOf(x)
	if obj == nil {
		return false
	}
	if r.params[obj] || r.parsed[obj] || (withRecv && obj == r.recv) {
		return true
	}
	for _, rhs := range r.locals[obj] {
		if r.rootedDepth(rhs, withRecv, depth+1) {
			return true
		}
	}
	return false
}

func (r *roots) selectorRooted(x *ast.SelectorExpr, withRecv bool, depth int) bool {
	s, ok := r.pass.TypesInfo.Selections[x]
	if !ok || s.Kind() != types.FieldVal {
		return false
	}
	if hasJSONTag(s) {
		return true
	}
	if base, ok := ast.Unparen(x.X).(*ast.Ident); ok && withRecv && r.recv != nil && r.pass.TypesInfo.ObjectOf(base) == r.recv {
		return r.idx.nonConstField[s.Obj()]
	}
	return r.rootedDepth(x.X, withRecv, depth+1)
}

func hasJSONTag(s *types.Selection) bool {
	t := s.Recv()
	path := s.Index()
	for i, idx := range path {
		t = astx.Deref(t.Underlying())
		st, ok := t.Underlying().(*types.Struct)
		if !ok || idx >= st.NumFields() {
			return false
		}
		if i == len(path)-1 {
			_, tagged := reflect.StructTag(st.Tag(idx)).Lookup("json")
			return tagged
		}
		t = st.Field(idx).Type()
	}
	return false
}

func isParseCall(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "strconv.Atoi", "strconv.ParseInt", "strconv.ParseUint", "strconv.ParseFloat":
		return true
	}
	return false
}

func isExtraction(pass *analysis.Pass, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.TypeAssertExpr:
		return astx.IsEmptyInterface(pass.TypesInfo.TypeOf(x.X))
	case *ast.IndexExpr:
		if t := pass.TypesInfo.TypeOf(x.X); t != nil {
			m, ok := t.Underlying().(*types.Map)
			if !ok {
				return false
			}
			elem, ok := m.Elem().Underlying().(*types.Interface)
			return ok && elem.NumMethods() == 0
		}
	}
	return false
}

type pkgIndex struct {
	calls         map[*types.Func][][]ast.Expr
	referenced    map[*types.Func]bool
	nonConstField map[types.Object]bool
	pass          *analysis.Pass
}

func newPkgIndex(pass *analysis.Pass) *pkgIndex {
	idx := &pkgIndex{
		calls:         map[*types.Func][][]ast.Expr{},
		referenced:    map[*types.Func]bool{},
		nonConstField: map[types.Object]bool{},
		pass:          pass,
	}
	callee := map[*ast.Ident]bool{}
	for _, f := range pass.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			idx.indexNode(n, callee)
			return true
		})
	}
	for id, obj := range pass.TypesInfo.Uses {
		if fn, ok := obj.(*types.Func); ok && fn.Pkg() == pass.Pkg && !callee[id] {
			idx.referenced[fn] = true
		}
	}
	return idx
}

func (idx *pkgIndex) indexNode(n ast.Node, callee map[*ast.Ident]bool) {
	switch x := n.(type) {
	case *ast.CallExpr:
		idx.indexCall(x, callee)
	case *ast.AssignStmt:
		idx.indexAssign(x)
	case *ast.KeyValueExpr:
		if key, ok := x.Key.(*ast.Ident); ok && !isConst(idx.pass, x.Value) {
			if v, ok := idx.pass.TypesInfo.Uses[key].(*types.Var); ok && v.IsField() {
				idx.nonConstField[v] = true
			}
		}
	}
}

func (idx *pkgIndex) indexCall(x *ast.CallExpr, callee map[*ast.Ident]bool) {
	var id *ast.Ident
	switch fun := ast.Unparen(x.Fun).(type) {
	case *ast.Ident:
		id = fun
	case *ast.SelectorExpr:
		id = fun.Sel
	}
	if id == nil {
		return
	}
	if fn, ok := idx.pass.TypesInfo.Uses[id].(*types.Func); ok && fn.Pkg() == idx.pass.Pkg {
		idx.calls[fn] = append(idx.calls[fn], x.Args)
		callee[id] = true
	}
}

func (idx *pkgIndex) indexAssign(x *ast.AssignStmt) {
	paired := len(x.Lhs) == len(x.Rhs)
	for i, l := range x.Lhs {
		sel, ok := ast.Unparen(l).(*ast.SelectorExpr)
		if !ok || (paired && isConst(idx.pass, x.Rhs[i])) {
			continue
		}
		if obj := idx.pass.TypesInfo.Uses[sel.Sel]; obj != nil {
			idx.nonConstField[obj] = true
		}
	}
}

func (idx *pkgIndex) constantOnly(fn *types.Func, i int) bool {
	if fn == nil || fn.Exported() || idx.referenced[fn] {
		return false
	}
	calls := idx.calls[fn]
	if len(calls) == 0 {
		return false
	}
	for _, args := range calls {
		if i >= len(args) || !isConst(idx.pass, args[i]) {
			return false
		}
	}
	return true
}
