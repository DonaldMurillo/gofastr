package pathflow

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

// SymlinkResolved reports whether the sink's path is an EvalSymlinks
// result checked against its root before the sink.
func SymlinkResolved(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, body *ast.BlockStmt, sink ast.Node) bool {
	return resolvedContained(pass, pathArg, bound, body, sink)
}

// ContainedParent reports whether the sink's path is filepath.Join(dir,
// filepath.Base(x)) under a contained dir (for os.Mkdir only).
func ContainedParent(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, body *ast.BlockStmt, sink ast.Node) bool {
	call, ok := Resolve(pass, pathArg, bound, 0).(*ast.CallExpr)
	if !ok || astx.QualifiedFunc(pass, call.Fun) != "path/filepath.Join" || baseArg(pass, call, bound) == nil {
		return false
	}
	return resolvedContained(pass, call.Args[0], bound, body, sink)
}

func resolvedContained(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, body *ast.BlockStmt, sink ast.Node) bool {
	id, ok := ast.Unparen(pathArg).(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	call, ok := Resolve(pass, id, bound, 0).(*ast.CallExpr)
	if obj == nil || !ok || astx.QualifiedFunc(pass, call.Fun) != "path/filepath.EvalSymlinks" {
		return false
	}
	parents := dominance.Parents(body)
	if !dominance.Dominates(call, sink, parents, body) {
		return false
	}
	w := writeSitesIn(pass, body)
	if !holdsEvalCall(pass, obj, call, bound, w) {
		return false
	}
	resolved := map[types.Object]bool{obj: true}
	for o := range bound {
		if holdsEvalCall(pass, o, call, bound, w) {
			resolved[o] = true
		}
	}
	roots, joinObjs := joinRoots(pass, call, bound)
	return ContainmentChecked(pass, body, bound, resolved, roots, joinObjs, call.End(), sink)
}

func holdsEvalCall(pass *analysis.Pass, cur types.Object, call *ast.CallExpr, bound map[types.Object]ast.Expr, w *writeSites) bool {
	for range 8 {
		if w.addr[cur] {
			return false
		}
		b, ok := bound[cur]
		if !ok {
			return false
		}
		b = ast.Unparen(b)
		if b == call {
			return true
		}
		id, ok := b.(*ast.Ident)
		if !ok || len(w.local[cur]) != 1 || b.Pos() < call.End() {
			return false
		}
		cur = pass.TypesInfo.ObjectOf(id)
	}
	return false
}

func isPathCleaner(q string) bool {
	return q == "path/filepath.EvalSymlinks" || q == "path/filepath.Abs" || q == "path/filepath.Clean"
}

func rootKey(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr) string {
	for range 8 {
		e = ast.Unparen(Resolve(pass, e, bound, 0))
		c, ok := e.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 || !isPathCleaner(astx.QualifiedFunc(pass, c.Fun)) {
			break
		}
		e = c.Args[0]
	}
	return types.ExprString(e)
}

func joinRoots(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) (map[string]bool, map[types.Object]bool) {
	roots := map[string]bool{}
	objs := map[types.Object]bool{}
	if len(call.Args) != 1 {
		return roots, objs
	}
	note := func(e ast.Expr) {
		roots[rootKey(pass, e, bound)] = true
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				objs[obj] = true
			}
		}
	}
	e := call.Args[0]
	for range 8 {
		next, noted, cont := stepJoinRoot(pass, ast.Unparen(Resolve(pass, e, bound, 0)))
		if !cont {
			break
		}
		if noted {
			note(next)
		}
		e = next
	}
	return roots, objs
}

func stepJoinRoot(pass *analysis.Pass, e ast.Expr) (next ast.Expr, noted, cont bool) {
	if add, ok := e.(*ast.BinaryExpr); ok && add.Op == token.ADD {
		return leftmostAdd(add), true, true
	}
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return nil, false, false
	}
	q := astx.QualifiedFunc(pass, c.Fun)
	if len(c.Args) == 1 && (q == "path/filepath.Dir" || isPathCleaner(q)) {
		return c.Args[0], false, true
	}
	if q == "path/filepath.Join" && len(c.Args) >= 2 && hasNonConst(pass, c.Args[1:]) {
		return c.Args[0], true, true
	}
	return nil, false, false
}

func leftmostAdd(e ast.Expr) ast.Expr {
	for {
		b, ok := ast.Unparen(e).(*ast.BinaryExpr)
		if !ok || b.Op != token.ADD {
			return e
		}
		e = b.X
	}
}

func hasNonConst(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		if tv, ok := pass.TypesInfo.Types[a]; !ok || tv.Value == nil {
			return true
		}
	}
	return false
}

const (
	forceFalse = -1
	forceTrue  = 1
	dotdotBit  = 1
	parentBit  = 2
)

type cover struct {
	force int
	parts map[*ast.CallExpr]int
}

type containCtx struct {
	pass         *analysis.Pass
	body         *ast.BlockStmt
	parents      map[ast.Node]ast.Node
	bound        map[types.Object]ast.Expr
	objs         map[types.Object]bool
	roots        map[string]bool
	joinObjs     map[types.Object]bool
	after        token.Pos
	sink         ast.Node
	sep          string
	parentPrefix string
	defs         *localflow.DefIndex
	w            *writeSites
}

// ContainmentChecked reports whether body tests one of objs against its
// root, after the resolution at after and before sink, in an if that
// refuses an outside path.
func ContainmentChecked(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, objs map[types.Object]bool, roots map[string]bool, joinObjs map[types.Object]bool, after token.Pos, sink ast.Node) bool {
	if body == nil {
		return false
	}
	sep := targetSeparator(pass)
	cc := &containCtx{
		pass:         pass,
		body:         body,
		parents:      dominance.Parents(body),
		bound:        bound,
		objs:         objs,
		roots:        roots,
		joinObjs:     joinObjs,
		after:        after,
		sink:         sink,
		sep:          sep,
		parentPrefix: ".." + sep,
		defs:         localflow.Defs(pass, body),
		w:            writeSitesIn(pass, body),
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok || found {
			return !found
		}
		if cc.ifRefusesOutside(ifs) {
			found = true
			return false
		}
		return true
	})
	return found
}

func (cc *containCtx) ifRefusesOutside(ifs *ast.IfStmt) bool {
	f := cc.settle(cc.outsideForces(ifs.Cond, 0))
	switch {
	case f == forceTrue && refuses(ifs.Body) && !cc.holds(ifs.Body):
		return true
	case f == forceFalse && cc.holds(ifs.Body):
		return true
	case f == forceFalse && !cc.holds(ifs.Body) && !cc.holds(ifs.Else):
		eb, ok := ifs.Else.(*ast.BlockStmt)
		return ok && refuses(eb)
	}
	return false
}

func (cc *containCtx) holds(b ast.Node) bool {
	return b != nil && cc.sink != nil && b.Pos() <= cc.sink.Pos() && cc.sink.End() <= b.End()
}

func (cc *containCtx) writesBefore(sites []token.Pos, at token.Pos) int {
	n := 0
	for _, p := range sites {
		if p < at || cc.w.loopCarried(p, at, cc.after-1) {
			n++
		}
	}
	return n
}

func (cc *containCtx) identStable(obj types.Object, at token.Pos) (outer, ok bool) {
	if obj == nil || cc.w.addr[obj] {
		return false, false
	}
	outer = obj.Pos() < cc.body.Pos() || obj.Pos() > cc.body.End()
	values := cc.writesBefore(cc.w.local[obj], at)
	if outer {
		values++
	}
	return outer, values <= 1
}

func (cc *containCtx) stable(e ast.Expr, at token.Pos) bool {
	for range 8 {
		next, nextAt, done, ok := cc.stepStable(ast.Unparen(e), at)
		if done {
			return ok
		}
		e, at = next, nextAt
	}
	return true
}

func (cc *containCtx) stepStable(e ast.Expr, at token.Pos) (ast.Expr, token.Pos, bool, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		return cc.stepStableIdent(x, at)
	case *ast.SelectorExpr:
		return nil, 0, true, cc.stableSelector(x, at)
	case *ast.CallExpr:
		if len(x.Args) == 1 && isPathCleaner(astx.QualifiedFunc(cc.pass, x.Fun)) {
			return x.Args[0], at, false, false
		}
	}
	return nil, 0, true, true
}

func (cc *containCtx) stepStableIdent(x *ast.Ident, at token.Pos) (ast.Expr, token.Pos, bool, bool) {
	obj := cc.pass.TypesInfo.ObjectOf(x)
	outer, ok := cc.identStable(obj, at)
	if !ok {
		return nil, 0, true, false
	}
	b, has := cc.bound[obj]
	if !has || b.Pos() >= at {
		return nil, 0, true, outer
	}
	nextAt := b.Pos()
	if cc.after > nextAt && !cc.joinObjs[obj] {
		nextAt = cc.after
	}
	return b, nextAt, false, false
}

func (cc *containCtx) stableSelector(x *ast.SelectorExpr, at token.Pos) bool {
	key := types.ExprString(x)
	if cc.w.addrSel[key] || cc.writesBefore(cc.w.sel[key], at) > 0 {
		return false
	}
	if base, ok := ast.Unparen(x.X).(*ast.Ident); ok {
		_, ok := cc.identStable(cc.pass.TypesInfo.ObjectOf(base), at)
		return ok
	}
	return true
}

func (cc *containCtx) rootOperand(e ast.Expr, at token.Pos) bool {
	return cc.stable(e, at) && cc.roots[rootKey(cc.pass, e, cc.bound)]
}

func (cc *containCtx) target(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && cc.objs[cc.pass.TypesInfo.ObjectOf(id)]
}

func (cc *containCtx) isContain(c *ast.CallExpr) bool {
	if c.Pos() < cc.after || len(c.Args) != 2 {
		return false
	}
	switch astx.QualifiedFunc(cc.pass, c.Fun) {
	case "path/filepath.Rel":
		return cc.rootOperand(c.Args[0], c.Pos()) && cc.target(c.Args[1])
	case "strings.HasPrefix", "strings.CutPrefix":
		return cc.isPrefixContain(c)
	}
	return false
}

func (cc *containCtx) isPrefixContain(c *ast.CallExpr) bool {
	if !cc.target(c.Args[0]) || !cc.stable(c.Args[1], c.Pos()) {
		return false
	}
	add, ok := ast.Unparen(Resolve(cc.pass, c.Args[1], cc.bound, 0)).(*ast.BinaryExpr)
	if !ok || add.Op != token.ADD || !cc.rootOperand(add.X, c.Pos()) {
		return false
	}
	s, ok := astx.StringConstant(cc.pass, add.Y)
	return ok && s == cc.sep
}

func isPrefixCall(pass *analysis.Pass, c *ast.CallExpr) bool {
	fn := astx.QualifiedFunc(pass, c.Fun)
	return fn == "strings.HasPrefix" || fn == "strings.CutPrefix"
}

func (cc *containCtx) relOf(e ast.Expr) *ast.CallExpr {
	for range 8 {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			break
		}
		obj := cc.pass.TypesInfo.ObjectOf(id)
		b, ok := cc.bound[obj]
		if !ok || cc.defs.Count(obj) > 1 {
			return nil
		}
		e = b
	}
	r, ok := ast.Unparen(e).(*ast.CallExpr)
	if ok && astx.QualifiedFunc(cc.pass, r.Fun) == "path/filepath.Rel" && cc.isContain(r) {
		return r
	}
	return nil
}

func (cc *containCtx) settle(c cover) int {
	if c.force != 0 {
		return c.force
	}
	for call, bits := range c.parts {
		if bits == dotdotBit|parentBit && relErrRefused(cc.pass, cc.body, cc.parents, call, cc.sink) {
			return forceTrue
		}
	}
	return 0
}

func (cc *containCtx) outsideForces(e ast.Expr, depth int) cover {
	if depth > 6 {
		return cover{}
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return cover{force: -cc.settle(cc.outsideForces(x.X, depth+1))}
		}
	case *ast.BinaryExpr:
		return cc.outsideBinary(x, depth)
	case *ast.Ident:
		return cc.outsideIdent(x)
	case *ast.CallExpr:
		return cc.outsideCall(x)
	}
	return cover{}
}

func (cc *containCtx) outsideBinary(x *ast.BinaryExpr, depth int) cover {
	if x.Op == token.EQL {
		return cc.outsideEqDotDot(x)
	}
	l, r := cc.outsideForces(x.X, depth+1), cc.outsideForces(x.Y, depth+1)
	switch x.Op {
	case token.LOR:
		return combineOrCover(l, r)
	case token.LAND:
		return cc.combineAndCover(l, r)
	}
	return cover{}
}

func (cc *containCtx) outsideEqDotDot(x *ast.BinaryExpr) cover {
	if !dominance.Dominates(x, cc.sink, cc.parents, cc.body) {
		return cover{}
	}
	for _, pair := range [][2]ast.Expr{{x.X, x.Y}, {x.Y, x.X}} {
		if s, ok := astx.StringConstant(cc.pass, pair[1]); ok && s == ".." {
			if r := cc.relOf(pair[0]); r != nil {
				return cover{parts: map[*ast.CallExpr]int{r: dotdotBit}}
			}
		}
	}
	return cover{}
}

func combineOrCover(l, r cover) cover {
	if l.force == forceTrue || r.force == forceTrue {
		return cover{force: forceTrue}
	}
	parts := mergeCoverParts(l.parts, r.parts)
	if len(parts) > 0 {
		return cover{parts: parts}
	}
	if l.force == forceFalse && r.force == forceFalse {
		return cover{force: forceFalse}
	}
	return cover{}
}

func mergeCoverParts(a, b map[*ast.CallExpr]int) map[*ast.CallExpr]int {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := map[*ast.CallExpr]int{}
	for call, bits := range a {
		out[call] |= bits
	}
	for call, bits := range b {
		out[call] |= bits
	}
	return out
}

func (cc *containCtx) combineAndCover(l, r cover) cover {
	lf, rf := cc.settle(l), cc.settle(r)
	if lf == forceFalse || rf == forceFalse {
		return cover{force: forceFalse}
	}
	if lf == forceTrue && rf == forceTrue {
		return cover{force: forceTrue}
	}
	return cover{}
}

func (cc *containCtx) outsideIdent(x *ast.Ident) cover {
	obj := cc.pass.TypesInfo.ObjectOf(x)
	if obj == nil || !types.Identical(obj.Type(), types.Typ[types.Bool]) || !dominance.Dominates(x, cc.sink, cc.parents, cc.body) {
		return cover{}
	}
	if r, ok := Resolve(cc.pass, x, cc.bound, 0).(*ast.CallExpr); ok && isPrefixCall(cc.pass, r) && cc.isContain(r) &&
		dominance.Dominates(r, cc.sink, cc.parents, cc.body) {
		return cover{force: forceFalse}
	}
	return cover{}
}

func (cc *containCtx) outsideCall(x *ast.CallExpr) cover {
	if !dominance.Dominates(x, cc.sink, cc.parents, cc.body) {
		return cover{}
	}
	if isPrefixCall(cc.pass, x) && cc.isContain(x) {
		return cover{force: forceFalse}
	}
	if astx.QualifiedFunc(cc.pass, x.Fun) == "path/filepath.IsLocal" && len(x.Args) == 1 && cc.relOf(x.Args[0]) != nil {
		return cover{force: forceFalse}
	}
	if !isPrefixCall(cc.pass, x) || len(x.Args) != 2 {
		return cover{}
	}
	r := cc.relOf(x.Args[0])
	if r == nil {
		return cover{}
	}
	switch c, _ := astx.StringConstant(cc.pass, x.Args[1]); c {
	case "..":
		return cover{parts: map[*ast.CallExpr]int{r: dotdotBit | parentBit}}
	case cc.parentPrefix:
		return cover{parts: map[*ast.CallExpr]int{r: parentBit}}
	}
	return cover{}
}

func relErrRefused(pass *analysis.Pass, body *ast.BlockStmt, parents map[ast.Node]ast.Node, r *ast.CallExpr, sink ast.Node) bool {
	errObj, at := relErrBinding(pass, body, r)
	if errObj == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if found || !ok {
			return !found
		}
		if ifs.Cond.Pos() > at && hasErrNotNil(pass, ifs.Cond, errObj) && refuses(ifs.Body) &&
			!(ifs.Body.Pos() <= sink.Pos() && sink.End() <= ifs.Body.End()) &&
			dominance.Dominates(ifs.Cond, sink, parents, body) && !reassignedBetween(pass, body, errObj, at, ifs.Cond.Pos()) {
			found = true
		}
		return !found
	})
	return found
}

func relErrBinding(pass *analysis.Pass, body *ast.BlockStmt, r *ast.CallExpr) (types.Object, token.Pos) {
	var errObj types.Object
	var at token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Rhs) != 1 || len(st.Lhs) != 2 || ast.Unparen(st.Rhs[0]) != r {
			return errObj == nil
		}
		if obj := nonBlankIdentObj(pass, st.Lhs[1]); obj != nil {
			errObj, at = obj, st.End()
		}
		return false
	})
	return errObj, at
}

func reassignedBetween(pass *analysis.Pass, body *ast.BlockStmt, errObj types.Object, after, before token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if found || !ok || st.Pos() < after || st.Pos() >= before {
			return !found
		}
		for _, lhs := range st.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == errObj {
				found = true
			}
		}
		return !found
	})
	return found
}

func hasErrNotNil(pass *analysis.Pass, e ast.Expr, errObj types.Object) bool {
	x, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if x.Op == token.LOR {
		return hasErrNotNil(pass, x.X, errObj) || hasErrNotNil(pass, x.Y, errObj)
	}
	if x.Op != token.NEQ {
		return false
	}
	return (isObjIdent(pass, x.X, errObj) && isNilIdent(x.Y)) || (isNilIdent(x.X) && isObjIdent(pass, x.Y, errObj))
}

func isObjIdent(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == obj
}

func isNilIdent(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "nil"
}

type writeSites struct {
	local   map[types.Object][]token.Pos
	sel     map[string][]token.Pos
	addr    map[types.Object]bool
	addrSel map[string]bool
	loops   []ast.Node
}

func (w *writeSites) loopCarried(a, b, call token.Pos) bool {
	for _, l := range w.loops {
		in := func(p token.Pos) bool { return l.Pos() <= p && p < l.End() }
		if in(a) && in(b) && !in(call) {
			return true
		}
	}
	return false
}

func plainOperand(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		return plainOperand(x.X)
	}
	return false
}

func writeSitesIn(pass *analysis.Pass, body *ast.BlockStmt) *writeSites {
	w := &writeSites{
		local:   map[types.Object][]token.Pos{},
		sel:     map[string][]token.Pos{},
		addr:    map[types.Object]bool{},
		addrSel: map[string]bool{},
	}
	ast.Inspect(body, func(n ast.Node) bool {
		return w.visitNode(pass, n)
	})
	return w
}

func (w *writeSites) visitNode(pass *analysis.Pass, n ast.Node) bool {
	switch st := n.(type) {
	case *ast.AssignStmt:
		for _, e := range st.Lhs {
			w.recordLHS(pass, e, st.Pos())
		}
		return !isBlankAddrDiscard(st)
	case *ast.ValueSpec:
		for _, name := range st.Names {
			w.recordLHS(pass, name, st.Pos())
		}
	case *ast.ForStmt:
		w.loops = append(w.loops, st)
	case *ast.RangeStmt:
		w.loops = append(w.loops, st)
		w.recordLHS(pass, st.Key, st.Pos())
		w.recordLHS(pass, st.Value, st.Pos())
	case *ast.UnaryExpr:
		if st.Op == token.AND {
			w.recordAddr(pass, st.X)
		}
	}
	return true
}

func isBlankAddrDiscard(st *ast.AssignStmt) bool {
	if len(st.Lhs) != 1 || len(st.Rhs) != 1 {
		return false
	}
	id, ok := st.Lhs[0].(*ast.Ident)
	if !ok || id.Name != "_" {
		return false
	}
	u, ok := ast.Unparen(st.Rhs[0]).(*ast.UnaryExpr)
	return ok && u.Op == token.AND && plainOperand(u.X)
}

func (w *writeSites) recordLHS(pass *analysis.Pass, e ast.Expr, at token.Pos) {
	if e == nil {
		return
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if obj := nonBlankIdentObj(pass, x); obj != nil {
			w.local[obj] = append(w.local[obj], at)
		}
	case *ast.SelectorExpr:
		key := types.ExprString(x)
		w.sel[key] = append(w.sel[key], at)
	}
}

func (w *writeSites) recordAddr(pass *analysis.Pass, e ast.Expr) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(x); obj != nil {
			w.addr[obj] = true
		}
	case *ast.SelectorExpr:
		w.addrSel[types.ExprString(x)] = true
	}
}

func targetSeparator(pass *analysis.Pass) string {
	for _, imp := range pass.Pkg.Imports() {
		if imp.Path() != "path/filepath" {
			continue
		}
		if c, ok := imp.Scope().Lookup("Separator").(*types.Const); ok {
			if v, ok := constant.Int64Val(c.Val()); ok {
				return string(rune(v))
			}
		}
	}
	return "/"
}

func refuses(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	switch st := b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return st.Label == nil && (st.Tok == token.BREAK || st.Tok == token.CONTINUE)
	case *ast.ExprStmt:
		c, ok := st.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := c.Fun.(*ast.Ident)
		return ok && id.Name == "panic"
	}
	return false
}
