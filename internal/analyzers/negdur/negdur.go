// Package negdur reports a caller-supplied time.Duration whose zero test puts
// negative and zero on the same arm: if d <= 0 substituting an extending
// default, a d > 0 no-expiry decision in a function that also defaults d == 0,
// and a d > 0 guard that arms expiry with no negative rejection in scope. Reject
// or clamp negatives (d < 0) before special-casing zero.
package negdur

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "negdur",
	Doc:  "forbids time.Duration zero-tests that fold a negative lifetime onto the default or no-expiry arm (d <= 0 → default; d == 0 then d > 0 → hasExpiry; a bare > 0/!= 0 expiry decision with no rejection in scope); reject d < 0 or clamp to zero/expired first — receiver fields and config/options-typed fields are developer configuration and stay quiet",
	Run:  run,
}

var defaultRe = regexp.MustCompile(`(?i)default|fallback|standard|normal`)

var sentinelRe = regexp.MustCompile(`(?i)disabled|disabl|off$|never|forever|unlimited|noexp|sentinel|infinite`)

var expiryRe = regexp.MustCompile(`(?i)expir|ttl|deadline|timeout|lifetime`)

var armExpiryRe = regexp.MustCompile(`(?i)expir|deadline`)

var configRe = regexp.MustCompile(`(?i)config|options|opts$|settings|prefs$`)

func run(pass *analysis.Pass) (any, error) {
	duration, hasDuration := durationType(pass)
	if !hasDuration {
		return nil, nil
	}
	var funcs []*ast.FuncDecl
	funcByObj := map[types.Object]*ast.FuncDecl{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			funcs = append(funcs, fn)
			if fn.Recv == nil {
				if obj := pass.TypesInfo.ObjectOf(fn.Name); obj != nil {
					funcByObj[obj] = fn
				}
			}
		}
	}
	rejectsOf := map[*ast.FuncDecl]map[int]map[string]bool{}
	for _, fn := range funcs {
		if r := paramRejects(pass, fn, duration); len(r) > 0 {
			rejectsOf[fn] = r
		}
	}
	pkg := &pkgCtx{funcByObj: funcByObj, rejectsOf: rejectsOf}
	for _, fn := range funcs {
		checkFunc(pass, fn, duration, pkg)
	}
	return nil, nil
}

type pkgCtx struct {
	funcByObj map[types.Object]*ast.FuncDecl
	rejectsOf map[*ast.FuncDecl]map[int]map[string]bool
}

type dstate struct {
	name        string
	negRejected bool
	zeroDefault bool
}

type cmpclass int

const (
	cmpNone cmpclass = iota
	cmpZeroOrLess
	cmpEqualZero
	cmpPositive
	cmpNegReject
)

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, duration types.Type, pkg *pkgCtx) {
	fc := newFuncCtx(pass, fn, duration, pkg)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if key, name, c, _ := fc.classify(x); c == cmpNegReject {
				fc.state(key, name).negRejected = true
			}
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if key, name, ok := fc.resolveKey(lhs); ok && fc.clampsToZero(x) {
					fc.state(key, name).negRejected = true
				}
			}
		}
		return true
	})

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if ifst, ok := n.(*ast.IfStmt); ok {
			checkIf(fc, ifst)
		}
		return true
	})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			checkKeyValue(fc, x)
		case *ast.IfStmt:
			checkDecisionIf(fc, x)
		}
		return true
	})
}

func newFuncCtx(pass *analysis.Pass, fn *ast.FuncDecl, duration types.Type, pkg *pkgCtx) *funcCtx {
	fc := &funcCtx{
		pass:       pass,
		fn:         fn,
		params:     map[types.Object]bool{},
		paramIndex: map[string]int{},
		duration:   duration,
		states:     map[string]*dstate{},
		allBound:   allBindings(pass, fn.Body),
		pkg:        pkg,
	}
	idx := 0
	if fn.Type.Params != nil {
		for _, f := range fn.Type.Params.List {
			for _, name := range f.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					fc.params[obj] = true
					fc.paramIndex[fmt.Sprintf("%p", obj)] = idx
				}
				idx++
			}
			if len(f.Names) == 0 {
				idx++
			}
		}
	}
	return fc
}

func paramRejects(pass *analysis.Pass, fn *ast.FuncDecl, duration types.Type) map[int]map[string]bool {
	fc := newFuncCtx(pass, fn, duration, nil)
	out := map[int]map[string]bool{}
	record := func(e ast.Expr) {
		root, suffix, ok := fc.rootOfBase(e, 0)
		if !ok {
			return
		}
		idx, ok := fc.paramIndex[root]
		if !ok {
			return
		}
		if out[idx] == nil {
			out[idx] = map[string]bool{}
		}
		out[idx][suffix] = true
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if _, _, c, dur := fc.classify(x); c == cmpNegReject && dur != nil {
				record(dur)
			}
		case *ast.AssignStmt:
			if fc.clampsToZero(x) {
				for _, lhs := range x.Lhs {
					record(lhs)
				}
			}
		}
		return true
	})
	return out
}

func checkDecisionIf(fc *funcCtx, ifst *ast.IfStmt) {
	key, name, dur := "", "", ast.Expr(nil)
	ast.Inspect(ifst.Cond, func(n ast.Node) bool {
		if be, ok := n.(*ast.BinaryExpr); ok {
			if k, nm, c, d := fc.classify(be); c == cmpPositive {
				key, name, dur = k, nm, d
			}
		}
		return true
	})
	if key == "" || !fc.bodyArmsExpiry(ifst.Body, key) {
		return
	}
	fc.reportDecision(key, name, dur, ifst.Pos())
}

func (fc *funcCtx) bodyArmsExpiry(body *ast.BlockStmt, subjKey string) bool {
	armed := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if armExpiryRe.MatchString(exprName(lhs)) {
					armed = true
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "After" || sel.Sel.Name == "Add") {
				for _, arg := range x.Args {
					if k, _, ok := fc.resolveKey(arg); ok && k == subjKey {
						armed = true
					}
				}
			}
		}
		return true
	})
	return armed
}

func checkIf(fc *funcCtx, ifst *ast.IfStmt) {
	zeroKey, zeroName := "", ""
	eqKey, eqName := "", ""
	ast.Inspect(ifst.Cond, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		key, name, c, _ := fc.classify(be)
		switch c {
		case cmpZeroOrLess:
			zeroKey, zeroName = key, name
		case cmpEqualZero:
			eqKey, eqName = key, name
		}
		return true
	})
	if eqKey != "" {
		if substInBody(fc, ifst.Body, eqKey) == substExtending {
			fc.state(eqKey, eqName).zeroDefault = true
		}
	}
	if zeroKey == "" {
		return
	}
	if substInBody(fc, ifst.Body, zeroKey) != substExtending {
		return
	}
	fc.state(zeroKey, zeroName).zeroDefault = true
	if st := fc.state(zeroKey, zeroName); !st.negRejected {
		fc.pass.Reportf(ifst.Pos(),
			"%s <= 0 folds a NEGATIVE duration onto the default arm: a caller asking for -N silently gets the strongest setting instead of the weakest; reject %s < 0 (or clamp to zero/expired) before defaulting",
			st.name, st.name)
	}
}

func checkKeyValue(fc *funcCtx, kv *ast.KeyValueExpr) {
	be, ok := kv.Value.(*ast.BinaryExpr)
	if !ok || !expiryRe.MatchString(exprName(kv.Key)) {
		return
	}
	key, name, c, dur := fc.classify(be)
	if c != cmpPositive {
		return
	}
	fc.reportDecision(key, name, dur, be.Pos())
}

func (fc *funcCtx) reportDecision(key, name string, dur ast.Expr, pos token.Pos) {
	st := fc.state(key, name)
	if st.negRejected {
		return
	}
	if root, suffix, ok := fc.rootOfBase(dur, 0); ok && fc.delegatedReject(root, suffix) {
		return
	}
	if st.zeroDefault {
		fc.pass.Reportf(pos,
			"%s > 0 treats a NEGATIVE duration as no-expiry while 0 means default: a negative silently means forever; reject %s < 0 (or clamp to zero/expired) before the decision",
			name, name)
		return
	}
	fc.pass.Reportf(pos,
		"%s > 0 arms expiry with no negative rejection in scope: a NEGATIVE duration silently means no-expiry (forever); reject %s < 0 (or clamp to zero/expired) before the decision",
		name, name)
}

func (fc *funcCtx) delegatedReject(root, suffix string) bool {
	if fc.pkg == nil || root == "" {
		return false
	}
	validated := false
	ast.Inspect(fc.fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok {
			return true
		}
		obj := fc.pass.TypesInfo.ObjectOf(id)
		if obj == nil {
			return true
		}
		g, ok := fc.pkg.funcByObj[obj]
		if !ok {
			return true
		}
		rejects := fc.pkg.rejectsOf[g]
		for j, arg := range call.Args {
			r, s, ok := fc.rootOfBase(arg, 0)
			if !ok || r != root || !strings.HasPrefix(suffix, s) {
				continue
			}
			if rejects[j][strings.TrimPrefix(suffix, s)] {
				validated = true
			}
		}
		return true
	})
	return validated
}

type substKind int

const (
	substNone substKind = iota
	substExtending
	substOther
)

func substInBody(fc *funcCtx, body *ast.BlockStmt, key string) substKind {
	kind := substNone
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range st.Lhs {
			if i >= len(st.Rhs) {
				continue
			}
			if k, _, ok := fc.resolveKey(lhs); ok && k == key {
				switch fc.substKind(st.Rhs[i]) {
				case substExtending:
					kind = substExtending
				case substOther:
					if kind == substNone {
						kind = substOther
					}
				}
			}
		}
		return true
	})
	return kind
}

type funcCtx struct {
	pass       *analysis.Pass
	fn         *ast.FuncDecl
	params     map[types.Object]bool
	paramIndex map[string]int
	duration   types.Type
	states     map[string]*dstate
	allBound   map[types.Object][]ast.Expr
	pkg        *pkgCtx
}

func (fc *funcCtx) state(key, name string) *dstate {
	st, ok := fc.states[key]
	if !ok {
		st = &dstate{}
		fc.states[key] = st
	}
	if name != "" {
		st.name = name
	}
	return st
}

func (fc *funcCtx) classify(be *ast.BinaryExpr) (key, name string, c cmpclass, dur ast.Expr) {
	if v, ok := constInt(fc.pass, be.Y); ok {
		if k, n, ok := fc.resolveKey(be.X); ok {
			return k, n, classifyOp(be.Op, v), be.X
		}
	}
	if v, ok := constInt(fc.pass, be.X); ok {
		if k, n, ok := fc.resolveKey(be.Y); ok {
			return k, n, classifyOp(astx.FlipComparison(be.Op), v), be.Y
		}
	}
	return "", "", cmpNone, nil
}

func classifyOp(op token.Token, v int64) cmpclass {
	switch op {
	case token.LEQ:
		if v == 0 {
			return cmpZeroOrLess
		}
		if v < 0 {
			return cmpNegReject
		}
	case token.LSS:
		if v == 1 {
			return cmpZeroOrLess
		}
		if v <= 0 {
			return cmpNegReject
		}
	case token.EQL:
		if v == 0 {
			return cmpEqualZero
		}
	case token.GTR:
		if v == 0 {
			return cmpPositive
		}
	case token.GEQ:
		if v == 1 {
			return cmpPositive
		}
		if v == 0 {
			return cmpNegReject
		}
	case token.NEQ:
		if v == 0 {
			return cmpPositive
		}
	}
	return cmpNone
}

func (fc *funcCtx) substKind(e ast.Expr) substKind {
	if v, ok := constInt(fc.pass, e); ok {
		if v > 0 {
			return substExtending
		}
		return substOther
	}
	n := ""
	switch x := e.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		n = exprName(x)
	case *ast.CallExpr:
		n = exprName(x.Fun)
	}
	if defaultRe.MatchString(n) && !sentinelRe.MatchString(n) {
		return substExtending
	}
	return substOther
}

func (fc *funcCtx) clampsToZero(st *ast.AssignStmt) bool {
	if len(st.Lhs) != 1 || len(st.Rhs) != 1 {
		return false
	}
	call, ok := st.Rhs[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != "max" || len(call.Args) != 2 {
		return false
	}
	zero := func(e ast.Expr) bool {
		return fc.isDuration(e) && constIsZero(fc.pass, e)
	}
	dur := func(e ast.Expr) bool {
		_, _, ok := fc.resolveKey(e)
		return ok
	}
	return (dur(call.Args[0]) && zero(call.Args[1])) || (zero(call.Args[0]) && dur(call.Args[1]))
}

func (fc *funcCtx) resolveKey(e ast.Expr) (string, string, bool) {
	return fc.resolve(e, 0)
}

func (fc *funcCtx) resolve(e ast.Expr, depth int) (string, string, bool) {
	if depth > 6 {
		return "", "", false
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return fc.resolve(x.X, depth+1)
	case *ast.Ident:
		if !fc.isDuration(x) {
			return "", "", false
		}
		obj := fc.pass.TypesInfo.ObjectOf(x)
		if obj == nil {
			return "", "", false
		}
		key := fmt.Sprintf("%p", obj)
		if fc.params[obj] {
			return key, x.Name, true
		}
		if _, isVar := obj.(*types.Var); isVar {
			for _, b := range fc.allBound[obj] {
				if _, _, ok := fc.resolve(b, depth+1); ok {
					return key, x.Name, true
				}
			}
		}
		return "", "", false
	case *ast.SelectorExpr:
		if !fc.isDuration(x) {
			return "", "", false
		}
		if fc.isConfigTyped(x.X) {
			return "", "", false
		}
		if r, s, ok := fc.rootOfBase(x.X, depth+1); ok {
			return r + s + "." + x.Sel.Name, x.Sel.Name, true
		}
		return "", "", false
	}
	return "", "", false
}

func (fc *funcCtx) rootOfBase(e ast.Expr, depth int) (string, string, bool) {
	if depth > 6 {
		return "", "", false
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return fc.rootOfBase(x.X, depth+1)
	case *ast.Ident:
		obj := fc.pass.TypesInfo.ObjectOf(x)
		if obj == nil {
			return "", "", false
		}
		key := fmt.Sprintf("%p", obj)
		if fc.params[obj] {
			return key, "", true
		}
		if _, isVar := obj.(*types.Var); isVar {
			for _, b := range fc.allBound[obj] {
				if r, s, ok := fc.rootOfBase(b, depth+1); ok {
					return r, s, true
				}
			}
		}
		return "", "", false
	case *ast.SelectorExpr:
		if fc.isConfigTyped(x.X) {
			return "", "", false
		}
		if r, s, ok := fc.rootOfBase(x.X, depth+1); ok {
			return r, s + "." + x.Sel.Name, true
		}
		return "", "", false
	}
	return "", "", false
}

func (fc *funcCtx) isConfigTyped(e ast.Expr) bool {
	t := fc.pass.TypesInfo.TypeOf(e)
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	switch n := t.(type) {
	case *types.Named:
		return configRe.MatchString(n.Obj().Name())
	case *types.Alias:
		return configRe.MatchString(n.Obj().Name())
	}
	return false
}

func (fc *funcCtx) isDuration(e ast.Expr) bool {
	t := fc.pass.TypesInfo.TypeOf(e)
	return t != nil && types.Identical(t, fc.duration)
}

func durationType(pass *analysis.Pass) (types.Type, bool) {
	for _, imp := range pass.Pkg.Imports() {
		if imp.Name() == "time" {
			if obj := imp.Scope().Lookup("Duration"); obj != nil {
				return obj.Type(), true
			}
		}
	}
	return nil, false
}

func allBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object][]ast.Expr {
	m := map[types.Object][]ast.Expr{}
	add := func(id *ast.Ident, e ast.Expr) {
		if id == nil || id.Name == "_" {
			return
		}
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			m[obj] = append(m[obj], e)
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		switch {
		case len(st.Lhs) == len(st.Rhs):
			for i, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					add(id, st.Rhs[i])
				}
			}
		case len(st.Lhs) == 2 && len(st.Rhs) == 1:
			if id, ok := st.Lhs[0].(*ast.Ident); ok {
				add(id, st.Rhs[0])
			}
		}
		return true
	})
	return m
}

func constInt(pass *analysis.Pass, e ast.Expr) (int64, bool) {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return 0, false
	}
	switch tv.Value.Kind() {
	case constant.Int:
		return constant.Int64Val(tv.Value)
	case constant.Float:
		f, _ := constant.Float64Val(tv.Value)
		return int64(f), true
	}
	return 0, false
}

func constIsZero(pass *analysis.Pass, e ast.Expr) bool {
	v, ok := constInt(pass, e)
	return ok && v == 0
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.StarExpr:
		return exprName(x.X)
	case *ast.CallExpr:
		return exprName(x.Fun)
	case *ast.ParenExpr:
		return exprName(x.X)
	}
	return ""
}
