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
)

var maxNameRe = regexp.MustCompile(`(?i)max|limit|cap|ceil`)

var offsetNameRe = regexp.MustCompile(`(?i)^(offset|skip)|(offset|skip)$`)

func checkOverflowArms(pass *analysis.Pass, fn *funcInfo, idx *pkgIndex) {
	r := newRoots(pass, fn, idx)
	usesBitsMul := false
	ast.Inspect(fn.body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if q := pkgFunc(pass, call.Fun); strings.HasPrefix(q, "math/bits.Mul") {
				usesBitsMul = true
			}
		}
		return true
	})
	offsetUses := offsetTargets(pass, fn.body)
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.MUL {
				return true
			}
			checkDurationMul(pass, fn, r, x)
			if !usesBitsMul {
				checkOffsetMul(pass, fn, r, x, offsetUses)
			}
		case *ast.CallExpr:
			checkSentinelPlus(pass, fn, r, x)
		}
		return true
	})
}

func checkDurationMul(pass *analysis.Pass, fn *funcInfo, r *roots, mul *ast.BinaryExpr) {
	for _, pair := range [][2]ast.Expr{{mul.X, mul.Y}, {mul.Y, mul.X}} {
		conv, unit := ast.Unparen(pair[0]), ast.Unparen(pair[1])
		if !isTimeUnit(pass, unit) {
			continue
		}
		call, ok := conv.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			continue
		}
		if tv, ok := pass.TypesInfo.Types[call.Fun]; !ok || !tv.IsType() || !isDuration(tv.Type) {
			continue
		}
		subj := unconvert(pass, call.Args[0])
		if !isSignedIntExpr(pass, call.Args[0]) || isConst(pass, subj) {
			continue
		}
		if !r.rooted(subj, false) {
			continue
		}
		if upperBoundedBefore(pass, fn.body, subj, mul.Pos()) {
			continue
		}
		pass.Reportf(mul.Pos(),
			"time.Duration(%s) * %s with no upper bound on %s first: a large value wraps int64 (584 years reads as 290ms, -2^55 as 0); compare %s against max/unit and refuse or clamp before the multiply",
			types.ExprString(subj), types.ExprString(unit), types.ExprString(subj), types.ExprString(subj))
		return
	}
}

func checkSentinelPlus(pass *analysis.Pass, fn *funcInfo, r *roots, call *ast.CallExpr) {
	var args []ast.Expr
	name := ""
	switch q := pkgFunc(pass, call.Fun); q {
	case "io.LimitReader":
		if len(call.Args) == 2 {
			args, name = call.Args[1:], "io.LimitReader"
		}
	case "io.CopyN", "net/http.MaxBytesReader":
		if len(call.Args) == 3 {
			args, name = call.Args[2:], q[strings.LastIndex(q, "/")+1:]
		}
	}
	for _, a := range args {
		add, ok := ast.Unparen(a).(*ast.BinaryExpr)
		if !ok || add.Op != token.ADD {
			continue
		}
		subj, k := ast.Unparen(add.X), ast.Unparen(add.Y)
		if !posConst(pass, k) {
			if posConst(pass, subj) {
				subj, k = add.Y, add.X
			} else {
				continue
			}
		}
		if !isSignedIntExpr(pass, subj) || isConst(pass, subj) || !r.rooted(subj, true) {
			continue
		}
		if upperBoundedBefore(pass, fn.body, subj, add.Pos()) {
			continue
		}
		pass.Reportf(add.Pos(),
			"%s to %s with no upper bound on %s: at math.MaxInt64 (no cap) the sum wraps negative and %s reads or allocates nothing; keep the cap when %s >= math.MaxInt64 and add only below it",
			types.ExprString(add), name, types.ExprString(subj), name, types.ExprString(subj))
	}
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
	unbounded := false
	for _, op := range ops {
		if r.rooted(op, false) && !upperBoundedBefore(pass, fn.body, op, mul.Pos()) {
			unbounded = true
		}
	}
	if !unbounded {
		return
	}
	pass.Reportf(mul.Pos(),
		"offset %s with no overflow pre-check: a large page or limit wraps int and the skip lands inside the cap (?page=MaxInt64 served page 1); check %s > math.MaxInt/%s first (pagination.OffsetForPage), or use math/bits.Mul",
		types.ExprString(mul), types.ExprString(ops[0]), types.ExprString(ops[1]))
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
	tv, ok := pass.TypesInfo.Types[bin.Y]
	return ok && tv.Value != nil && constant.Compare(tv.Value, token.EQL, constant.MakeInt64(1))
}

func offsetTargets(pass *analysis.Pass, body *ast.BlockStmt) map[ast.Expr]bool {
	out := map[ast.Expr]bool{}
	mark := func(name string, e ast.Expr) {
		if offsetNameRe.MatchString(name) {
			if bin, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && bin.Op == token.MUL {
				out[bin] = true
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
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
		return true
	})
	return out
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
		bin, ok := n.(*ast.BinaryExpr)
		if !ok || !isComparison(bin.Op) {
			return true
		}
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
		return true
	})
	return found
}

func upperBoundedBefore(pass *analysis.Pass, body *ast.BlockStmt, subj ast.Expr, pos token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		if n.Pos() >= pos {
			return false
		}
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
			for i, l := range as.Lhs {
				if sameExpr(pass, l, subj) && isBuiltinCall(pass, as.Rhs[i], "min") {
					found = true
				}
			}
		}
		bin, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		switch bin.Op {
		case token.LSS, token.LEQ, token.GTR, token.GEQ:
		default:
			return true
		}
		if sameExpr(pass, bin.X, subj) && isUpperBound(pass, bin.Y) ||
			sameExpr(pass, bin.Y, subj) && isUpperBound(pass, bin.X) {
			found = true
		}
		return true
	})
	return found
}

func isBuiltinCall(pass *analysis.Pass, e ast.Expr, name string) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := pass.TypesInfo.Uses[id].(*types.Builtin)
	return ok && b.Name() == name
}

func isUpperBound(pass *analysis.Pass, e ast.Expr) bool {
	e = unconvert(pass, e)
	if tv, ok := pass.TypesInfo.Types[e]; ok && tv.Value != nil {
		iv := constant.ToInt(tv.Value)
		if iv.Kind() == constant.Int {
			return constant.Compare(iv, token.GTR, constant.MakeInt64(1))
		}
		if f, ok := constant.Float64Val(constant.ToFloat(tv.Value)); ok {
			return f > 1
		}
		return false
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

func isDuration(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Duration"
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

func pkgFunc(pass *analysis.Pass, fun ast.Expr) string {
	sel, ok := ast.Unparen(fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		return ""
	}
	return fn.Pkg().Path() + "." + fn.Name()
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
	i := 0
	for _, f := range fn.ft.Params.List {
		for _, n := range f.Names {
			if obj := pass.TypesInfo.ObjectOf(n); obj != nil && (fn.obj == nil || !idx.constantOnly(fn.obj, i)) {
				r.params[obj] = true
			}
			i++
		}
		if len(f.Names) == 0 {
			i++
		}
	}
	if fn.recv != nil && len(fn.recv.List) == 1 && len(fn.recv.List[0].Names) == 1 {
		r.recv = pass.TypesInfo.ObjectOf(fn.recv.List[0].Names[0])
	}
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Rhs) == 1 && len(x.Lhs) >= 1 {
				rhs := ast.Unparen(x.Rhs[0])
				if isParseCall(pass, rhs) || isExtraction(pass, rhs) {
					if id, ok := x.Lhs[0].(*ast.Ident); ok {
						if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
							r.parsed[obj] = true
						}
					}
				}
			}
			if len(x.Lhs) == len(x.Rhs) {
				for i, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
							r.locals[obj] = append(r.locals[obj], x.Rhs[i])
						}
					}
				}
			}
		case *ast.ValueSpec:
			for i, v := range x.Values {
				if i < len(x.Names) {
					if obj := pass.TypesInfo.ObjectOf(x.Names[i]); obj != nil {
						r.locals[obj] = append(r.locals[obj], v)
					}
				}
			}
		}
		return true
	})
	return r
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
	case *ast.SelectorExpr:
		if s, ok := r.pass.TypesInfo.Selections[x]; ok && s.Kind() == types.FieldVal {
			if hasJSONTag(s) {
				return true
			}
			if base, ok := ast.Unparen(x.X).(*ast.Ident); ok && withRecv && r.recv != nil && r.pass.TypesInfo.ObjectOf(base) == r.recv {
				return r.idx.nonConstField[s.Obj()]
			}
			return r.rootedDepth(x.X, withRecv, depth+1)
		}
	case *ast.StarExpr:
		return r.rootedDepth(x.X, withRecv, depth+1)
	case *ast.IndexExpr, *ast.TypeAssertExpr:
		return isExtraction(r.pass, e)
	case *ast.BinaryExpr:
		return r.rootedDepth(x.X, withRecv, depth+1) || r.rootedDepth(x.Y, withRecv, depth+1)
	}
	return false
}

func hasJSONTag(s *types.Selection) bool {
	t := s.Recv()
	path := s.Index()
	for i, idx := range path {
		if p, ok := t.Underlying().(*types.Pointer); ok {
			t = p.Elem()
		}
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
	switch pkgFunc(pass, call.Fun) {
	case "strconv.Atoi", "strconv.ParseInt", "strconv.ParseUint", "strconv.ParseFloat":
		return true
	}
	return false
}

func isExtraction(pass *analysis.Pass, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.TypeAssertExpr:
		if t := pass.TypesInfo.TypeOf(x.X); t != nil {
			if iface, ok := t.Underlying().(*types.Interface); ok && iface.NumMethods() == 0 {
				return true
			}
		}
	case *ast.IndexExpr:
		if t := pass.TypesInfo.TypeOf(x.X); t != nil {
			if m, ok := t.Underlying().(*types.Map); ok {
				if iface, ok := m.Elem().Underlying().(*types.Interface); ok && iface.NumMethods() == 0 {
					return true
				}
			}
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
			switch x := n.(type) {
			case *ast.CallExpr:
				var id *ast.Ident
				switch fun := ast.Unparen(x.Fun).(type) {
				case *ast.Ident:
					id = fun
				case *ast.SelectorExpr:
					id = fun.Sel
				}
				if id != nil {
					if fn, ok := pass.TypesInfo.Uses[id].(*types.Func); ok && fn.Pkg() == pass.Pkg {
						idx.calls[fn] = append(idx.calls[fn], x.Args)
						callee[id] = true
					}
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for i, l := range x.Lhs {
						if sel, ok := ast.Unparen(l).(*ast.SelectorExpr); ok && !isConst(pass, x.Rhs[i]) {
							if obj := pass.TypesInfo.Uses[sel.Sel]; obj != nil {
								idx.nonConstField[obj] = true
							}
						}
					}
				} else {
					for _, l := range x.Lhs {
						if sel, ok := ast.Unparen(l).(*ast.SelectorExpr); ok {
							if obj := pass.TypesInfo.Uses[sel.Sel]; obj != nil {
								idx.nonConstField[obj] = true
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok && !isConst(pass, x.Value) {
					if v, ok := pass.TypesInfo.Uses[key].(*types.Var); ok && v.IsField() {
						idx.nonConstField[v] = true
					}
				}
			}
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
