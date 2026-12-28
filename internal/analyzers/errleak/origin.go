package errleak

import (
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

type rawJSONErr struct{}

func (*rawJSONErr) AFact()         {}
func (*rawJSONErr) String() string { return "rawJSONErr" }

type foreignErr struct{}

func (*foreignErr) AFact()         {}
func (*foreignErr) String() string { return "foreignErr" }

type origin uint8

const (
	fromJSON origin = 1 << iota
	fromForeign
	fromParam
)

type originCtx struct {
	pass   *analysis.Pass
	json   map[*types.Func]bool
	foreig map[*types.Func]bool
}

type fnOrigins struct {
	*originCtx
	fd     *ast.FuncDecl
	params map[types.Object]bool
	defs   *localflow.DefIndex
	busy   map[types.Object]bool
	args   map[types.Object]origin
}

func (c *originCtx) forFunc(fd *ast.FuncDecl) *fnOrigins {
	return &fnOrigins{
		originCtx: c,
		fd:        fd,
		params:    astx.ParamObjects(c.pass, fd.Type),
		defs:      localflow.Defs(c.pass, fd.Body),
		busy:      map[types.Object]bool{},
	}
}

func (f *fnOrigins) of(e ast.Expr, pos token.Pos) origin {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return f.identOrigin(x, pos)
	case *ast.CallExpr:
		return f.callOrigin(x, pos)
	case *ast.IndexExpr:
		return f.of(x.X, pos)
	case *ast.CompositeLit:
		return f.litOrigin(x, pos)
	}
	return 0
}

func (f *fnOrigins) identOrigin(id *ast.Ident, pos token.Pos) origin {
	obj := f.pass.TypesInfo.ObjectOf(id)
	if obj == nil || f.busy[obj] {
		return 0
	}
	best, ok := f.defs.LatestDefBefore(obj, pos)
	if !ok {
		if arg, has := f.args[obj]; has {
			return arg
		}
		if f.params[obj] {
			return fromParam
		}
		return 0
	}
	if best.Expr == nil {
		return 0
	}
	f.busy[obj] = true
	defer delete(f.busy, obj)
	return f.of(best.Expr, best.Pos)
}

func (f *fnOrigins) litOrigin(lit *ast.CompositeLit, pos token.Pos) origin {
	var combined origin
	for _, element := range lit.Elts {
		if entry, ok := element.(*ast.KeyValueExpr); ok {
			element = entry.Value
		}
		combined |= f.of(element, pos)
	}
	return combined
}

func (f *fnOrigins) callOrigin(call *ast.CallExpr, pos token.Pos) origin {
	fun := ast.Unparen(call.Fun)
	if lit, ok := fun.(*ast.FuncLit); ok {
		return f.litReturns(lit, call.Args, pos)
	}
	if fn := astx.Callee(f.pass, fun); fn != nil {
		return f.funcCallOrigin(fn.Origin(), call, pos)
	}
	if v, ok := calleeVarObj(f.pass, fun); ok {
		return f.varCallOrigin(v, call.Args, pos)
	}
	return 0
}

func calleeVarObj(pass *analysis.Pass, fun ast.Expr) (*types.Var, bool) {
	var obj types.Object
	switch x := fun.(type) {
	case *ast.Ident:
		obj = pass.TypesInfo.Uses[x]
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.Uses[x.Sel]
	case *ast.IndexExpr:
		return calleeVarObj(pass, x.X)
	}
	v, ok := obj.(*types.Var)
	if !ok {
		return nil, false
	}
	_, isSig := v.Type().Underlying().(*types.Signature)
	return v, isSig
}

func (f *fnOrigins) varCallOrigin(v *types.Var, args []ast.Expr, pos token.Pos) origin {
	ds := f.defs.All(v)
	if len(ds) == 0 || !allFuncLitDefs(ds) {
		return fromForeign
	}
	if f.busy[v] {
		return 0
	}
	f.busy[v] = true
	defer delete(f.busy, v)
	var o origin
	for _, d := range ds {
		o |= f.litReturns(ast.Unparen(d.Expr).(*ast.FuncLit), args, pos)
	}
	return o
}

func allFuncLitDefs(ds []localflow.Def) bool {
	for _, d := range ds {
		if d.Expr == nil {
			return false
		}
		if _, ok := ast.Unparen(d.Expr).(*ast.FuncLit); !ok {
			return false
		}
	}
	return true
}

func (f *fnOrigins) funcCallOrigin(fn *types.Func, call *ast.CallExpr, pos token.Pos) origin {
	if fn.Pkg() != nil {
		switch fn.Pkg().Path() {
		case "encoding/json":
			if fn.Name() == "Unmarshal" || fn.Name() == "Decode" {
				return fromJSON
			}
			return 0
		case "fmt":
			if fn.Name() == "Errorf" {
				return f.errorfOrigin(call, pos)
			}
		case "errors":
			if fn.Name() == "Join" {
				return f.combineArgsOrigin(call.Args, pos) &^ fromParam
			}
		}
	}
	return f.factOrigin(fn)
}

func (f *fnOrigins) errorfOrigin(call *ast.CallExpr, pos token.Pos) origin {
	if len(call.Args) == 0 {
		return 0
	}
	format, ok := astx.StringConstant(f.pass, call.Args[0])
	if !ok || !strings.Contains(format, "%w") {
		return 0
	}
	return f.combineArgsOrigin(call.Args[1:], pos) &^ fromParam
}

func (f *fnOrigins) combineArgsOrigin(args []ast.Expr, pos token.Pos) origin {
	var o origin
	for _, a := range args {
		o |= f.of(a, pos)
	}
	return o
}

func (f *fnOrigins) factOrigin(fn *types.Func) origin {
	var o origin
	if f.json[fn] || f.hasImportedJSON(fn) {
		o |= fromJSON
	}
	if f.foreig[fn] || f.hasImportedForeign(fn) {
		o |= fromForeign
	}
	return o
}

func (f *fnOrigins) hasImportedJSON(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Pkg() == f.pass.Pkg {
		return false
	}
	_, ok := facts.HasFact[rawJSONErr](f.pass, fn)
	return ok
}

func (f *fnOrigins) hasImportedForeign(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Pkg() == f.pass.Pkg {
		return false
	}
	_, ok := facts.HasFact[foreignErr](f.pass, fn)
	return ok
}

func (f *fnOrigins) litReturns(lit *ast.FuncLit, args []ast.Expr, pos token.Pos) origin {
	if lit == nil || lit.Body == nil {
		return 0
	}
	invocation := *f
	invocation.args = f.bindLitArgs(lit, args, pos)
	var o origin
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			o |= invocation.returnOrigin(ret, lit.Type.Results)
		}
		return true
	})
	return o
}

func (f *fnOrigins) bindLitArgs(lit *ast.FuncLit, args []ast.Expr, pos token.Pos) map[types.Object]origin {
	bound := make(map[types.Object]origin, len(f.args)+len(args))
	for obj, arg := range f.args {
		bound[obj] = arg
	}
	if lit.Type.Params == nil {
		return bound
	}
	idx := 0
	for _, field := range lit.Type.Params.List {
		idx = f.bindParamField(field, args, pos, idx, bound)
	}
	return bound
}

func (f *fnOrigins) bindParamField(field *ast.Field, args []ast.Expr, pos token.Pos, idx int, bound map[types.Object]origin) int {
	if len(field.Names) == 0 {
		return idx + 1
	}
	_, variadic := field.Type.(*ast.Ellipsis)
	for _, name := range field.Names {
		if idx < len(args) {
			o := f.of(args[idx], pos)
			if variadic {
				o |= f.combineArgsOrigin(args[idx+1:], pos)
			}
			bound[f.pass.TypesInfo.ObjectOf(name)] = o
		}
		idx++
	}
	return idx
}

func (f *fnOrigins) returnOrigin(ret *ast.ReturnStmt, results *ast.FieldList) origin {
	var o origin
	if len(ret.Results) == 0 && results != nil {
		for _, field := range results.List {
			for _, name := range field.Names {
				if astx.IsErrorType(f.pass.TypesInfo.TypeOf(name)) {
					o |= f.of(name, ret.Pos())
				}
			}
		}
		return o
	}
	for _, r := range ret.Results {
		if astx.IsErrorType(f.pass.TypesInfo.TypeOf(r)) {
			o |= f.of(r, ret.Pos())
		}
	}
	return o
}

func (f *fnOrigins) returnsOrigin() origin {
	var o origin
	ast.Inspect(f.fd.Body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			o |= f.returnOrigin(ret, nil)
		}
		return true
	})
	return o
}

func summarize(pass *analysis.Pass, decls []*ast.FuncDecl) *originCtx {
	c := &originCtx{pass: pass, json: map[*types.Func]bool{}, foreig: map[*types.Func]bool{}}
	facts.Fixpoint(16, func() bool {
		changed := false
		for _, fd := range decls {
			if c.summarizeOne(fd) {
				changed = true
			}
		}
		return changed
	})
	if astx.IsStdlib(pass) {
		return c
	}
	exportBoolFacts(pass, c.json, func() *rawJSONErr { return &rawJSONErr{} })
	exportBoolFacts(pass, c.foreig, func() *foreignErr { return &foreignErr{} })
	return c
}

func (c *originCtx) summarizeOne(fd *ast.FuncDecl) bool {
	fn, ok := c.pass.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok {
		return false
	}
	o := c.forFunc(fd).returnsOrigin()
	changed := false
	if o&fromJSON != 0 && !c.json[fn] {
		c.json[fn], changed = true, true
	}
	if o&fromForeign != 0 && !c.foreig[fn] {
		c.foreig[fn], changed = true, true
	}
	return changed
}

func exportBoolFacts[F analysis.Fact](pass *analysis.Pass, set map[*types.Func]bool, makeFact func() F) {
	items := make(map[*types.Func]F, len(set))
	for fn := range set {
		items[fn] = makeFact()
	}
	facts.ExportSorted(pass, items)
}

func errorTexts(pass *analysis.Pass, e ast.Node) iter.Seq2[*ast.CallExpr, ast.Expr] {
	return func(yield func(*ast.CallExpr, ast.Expr) bool) {
		for n := range ast.Preorder(e) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			for _, target := range callErrorTextArgs(pass, call) {
				if !yield(call, target) {
					return
				}
			}
		}
	}
}

func callErrorTextArgs(pass *analysis.Pass, call *ast.CallExpr) []ast.Expr {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if sel.Sel.Name == "Error" && len(call.Args) == 0 && astx.IsErrorType(pass.TypesInfo.TypeOf(sel.X)) {
		return []ast.Expr{sel.X}
	}
	args := fmtErrorArgs(pass, sel, call.Args)
	var out []ast.Expr
	for _, arg := range args {
		if astx.IsErrorType(pass.TypesInfo.TypeOf(arg)) {
			out = append(out, arg)
		}
	}
	return out
}

func fmtErrorArgs(pass *analysis.Pass, sel *ast.SelectorExpr, args []ast.Expr) []ast.Expr {
	switch astx.QualifiedFunc(pass, sel) {
	case "fmt.Sprint", "fmt.Sprintln":
		return args
	case "fmt.Sprintf":
		if len(args) >= 2 {
			if format, ok := astx.StringConstant(pass, args[0]); ok {
				return formattedTextArgs(format, args[1:])
			}
		}
	}
	return nil
}

func formattedTextArgs(format string, args []ast.Expr) []ast.Expr {
	var text []ast.Expr
	next := 0
	reordered := false
	for d := range astx.FormatDirectives(format, len(args)) {
		next = d.NextArg
		reordered = reordered || d.Indexed
		if !d.Invalid && d.Arg < len(args) && strings.ContainsRune("vsq", d.Verb) {
			text = append(text, args[d.Arg])
		}
	}
	if !reordered {
		text = append(text, args[next:]...)
	}
	return text
}

var rpcCodeName = regexp.MustCompile(`^(Err|Code)[A-Z]\w*$`)

func hasStatusArg(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		if n, ok := astx.IntConst(pass, a); ok && astx.IsIntType(pass.TypesInfo.TypeOf(a)) && n >= 400 && n <= 599 {
			return true
		}
	}
	return false
}

func hasRPCCodeArg(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		name := astx.CalleeName(ast.Unparen(a))
		if name == "" || !rpcCodeName.MatchString(name) {
			continue
		}
		if _, ok := astx.IntConst(pass, a); ok && astx.IsIntType(pass.TypesInfo.TypeOf(a)) {
			return true
		}
	}
	return false
}

func codeMessageStruct(t types.Type) bool {
	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	var code, message bool
	for i := range s.NumFields() {
		switch s.Field(i).Name() {
		case "Code":
			code = true
		case "Message":
			message = true
		}
	}
	return code && message
}

const decodeMsg = "sends encoding/json's error text to the client: it names the server's Go types and struct fields (cannot unmarshal number into Go struct field T.ids of type string); answer handler.JSONErrorDetail(err), the JSON path and type as a phrase"

func checkDecode(pass *analysis.Pass, c *originCtx, fd *ast.FuncDecl, reported map[*ast.CallExpr]bool) {
	f := c.forFunc(fd)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if !reported[x] && (hasStatusArg(pass, x.Args) || hasRPCCodeArg(pass, x.Args)) {
				reportDecodeArgs(pass, f, x.Args)
			}
		case *ast.CompositeLit:
			checkDecodeLit(pass, f, x)
		}
		return true
	})
}

func checkDecodeLit(pass *analysis.Pass, f *fnOrigins, lit *ast.CompositeLit) {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil || !codeMessageStruct(t) {
		return
	}
	for field, val := range astx.StructLitFields(pass, lit) {
		if field.Name() == "Message" {
			reportDecodeArgs(pass, f, []ast.Expr{val})
		}
	}
}

func reportDecodeArgs(pass *analysis.Pass, f *fnOrigins, args []ast.Expr) {
	for _, a := range args {
		for _, x := range errorTexts(pass, a) {
			if f.of(x, x.Pos())&fromJSON != 0 {
				pass.Reportf(x.Pos(), decodeMsg)
				return
			}
		}
	}
}

func errorTypeOf(t types.Type) *types.Named {
	n, ok := types.Unalias(astx.Deref(t)).(*types.Named)
	if !ok {
		return nil
	}
	if _, isStruct := n.Underlying().(*types.Struct); !isStruct {
		return nil
	}
	if astx.IsErrorType(n) || astx.IsErrorType(types.NewPointer(n)) {
		return n
	}
	return nil
}

func carriedErrorType(t types.Type) *types.Named {
	if n := errorTypeOf(t); n != nil {
		return n
	}
	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for i := range s.NumFields() {
		if n := errorTypeOf(s.Field(i).Type()); n != nil {
			return n
		}
	}
	return nil
}

func checkRewrap(pass *analysis.Pass, c *originCtx, fd *ast.FuncDecl) {
	f := c.forFunc(fd)
	parents := dominance.Parents(fd.Body)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if t := errorTypeOf(pass.TypesInfo.TypeOf(x)); t != nil {
				reportRewrap(pass, f, parents, t, litValues(x))
			}
		case *ast.CallExpr:
			if t := callErrorType(pass, x); t != nil {
				reportRewrap(pass, f, parents, t, x.Args)
			}
		}
		return true
	})
}

func litValues(lit *ast.CompositeLit) []ast.Expr {
	vals := make([]ast.Expr, 0, len(lit.Elts))
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			vals = append(vals, kv.Value)
		} else {
			vals = append(vals, el)
		}
	}
	return vals
}

func callErrorType(pass *analysis.Pass, call *ast.CallExpr) *types.Named {
	tv, ok := pass.TypesInfo.Types[call]
	if !ok || tv.IsType() {
		return nil
	}
	if _, isTuple := tv.Type.(*types.Tuple); isTuple {
		return nil
	}
	return carriedErrorType(tv.Type)
}

func reportRewrap(pass *analysis.Pass, f *fnOrigins, parents map[ast.Node]ast.Node, t *types.Named, args []ast.Expr) {
	for _, a := range args {
		for _, x := range errorTexts(pass, a) {
			if shouldReportRewrap(pass, f, parents, t, x) {
				pass.Reportf(x.Pos(), "rebuilds a *%s from an error's text: an error that already is a *%s loses its code and fields (a gate's own refusal answered -32602); pass it through first: if e, ok := errors.AsType[*%s](err); ok { return e }",
					t.Obj().Name(), t.Obj().Name(), t.Obj().Name())
				return
			}
		}
	}
}

func shouldReportRewrap(pass *analysis.Pass, f *fnOrigins, parents map[ast.Node]ast.Node, t *types.Named, x ast.Expr) bool {
	if _, isIface := pass.TypesInfo.Types[x].Type.Underlying().(*types.Interface); !isIface {
		return false
	}
	if f.of(x, x.Pos())&(fromForeign|fromParam) == 0 {
		return false
	}
	return !f.preservesTypedError(t, x, parents)
}

type preserveChecker struct {
	f       *fnOrigins
	t       *types.Named
	ptr     *types.Pointer
	err     ast.Expr
	parents map[ast.Node]ast.Node
}

func (f *fnOrigins) preservesTypedError(t *types.Named, err ast.Expr, parents map[ast.Node]ast.Node) bool {
	pc := &preserveChecker{f: f, t: t, ptr: types.NewPointer(t), err: err, parents: parents}
	return pc.prefixPreserves() || pc.enclosingPreserves()
}

func (pc *preserveChecker) object(e ast.Expr) types.Object {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok && id.Name != "_" {
		return pc.f.pass.TypesInfo.ObjectOf(id)
	}
	return nil
}

func (pc *preserveChecker) sameError(tested ast.Expr) bool {
	obj := pc.object(tested)
	if obj == nil || obj != pc.object(pc.err) {
		return false
	}
	for _, d := range pc.f.defs.All(obj) {
		if tested.Pos() < d.Pos && d.Pos < pc.err.Pos() {
			return false
		}
	}
	return true
}

func (pc *preserveChecker) isT(e ast.Expr) bool {
	tt := pc.f.pass.TypesInfo.TypeOf(e)
	return types.Identical(tt, pc.ptr) || types.Identical(tt, pc.t)
}

func (pc *preserveChecker) switchInput(sw *ast.TypeSwitchStmt) ast.Expr {
	var guard ast.Expr
	switch bind := sw.Assign.(type) {
	case *ast.ExprStmt:
		guard = bind.X
	case *ast.AssignStmt:
		guard = bind.Rhs[0]
	}
	if assertion, ok := ast.Unparen(guard).(*ast.TypeAssertExpr); ok && pc.sameError(assertion.X) {
		return assertion.X
	}
	return nil
}

func (pc *preserveChecker) asCall(e ast.Expr, name string) (*ast.CallExpr, bool) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) == 0 || !pc.sameError(call.Args[0]) {
		return nil, false
	}
	fn := typeutil.StaticCallee(pc.f.pass.TypesInfo, call)
	return call, fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == name
}

func (pc *preserveChecker) typedOnSuccess(iff *ast.IfStmt) (types.Object, bool) {
	cond, wantTrue := stripNot(iff.Cond)
	if call, ok := pc.asCall(cond, "As"); ok && len(call.Args) == 2 {
		if addr, ok := ast.Unparen(call.Args[1]).(*ast.UnaryExpr); ok && addr.Op == token.AND && pc.isT(addr.X) {
			return pc.object(addr.X), wantTrue
		}
	}
	return pc.verdictLookup(iff, cond, wantTrue)
}

func stripNot(e ast.Expr) (ast.Expr, bool) {
	cond, wantTrue := ast.Unparen(e), true
	for {
		not, ok := cond.(*ast.UnaryExpr)
		if !ok || not.Op != token.NOT {
			return cond, wantTrue
		}
		cond, wantTrue = ast.Unparen(not.X), !wantTrue
	}
}

func (pc *preserveChecker) verdictLookup(iff *ast.IfStmt, cond ast.Expr, wantTrue bool) (types.Object, bool) {
	verdict := pc.object(cond)
	if verdict == nil {
		return nil, false
	}
	lookup, result := pc.findVerdictAssign(iff, verdict, cond.Pos())
	if result == nil {
		return nil, false
	}
	if pc.lookupMatchesT(lookup) {
		return result, wantTrue
	}
	return nil, false
}

func (pc *preserveChecker) findVerdictAssign(iff *ast.IfStmt, verdict types.Object, condPos token.Pos) (ast.Expr, types.Object) {
	d, ok := pc.f.defs.LatestDefBefore(verdict, condPos)
	if !ok {
		return nil, nil
	}
	as, ok := d.Stmt.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 || len(as.Lhs) != 2 || pc.object(as.Lhs[1]) != verdict {
		return nil, nil
	}
	if as == iff.Init || statementPrecedes(as, iff, pc.f.fd.Body, pc.parents) {
		return as.Rhs[0], pc.object(as.Lhs[0])
	}
	return nil, nil
}

func (pc *preserveChecker) lookupMatchesT(lookup ast.Expr) bool {
	if assertion, ok := ast.Unparen(lookup).(*ast.TypeAssertExpr); ok {
		return assertion.Type != nil && pc.isT(assertion.Type) && pc.sameError(assertion.X)
	}
	if call, ok := pc.asCall(lookup, "AsType"); ok {
		tuple, ok := pc.f.pass.TypesInfo.TypeOf(call).(*types.Tuple)
		return ok && (types.Identical(tuple.At(0).Type(), pc.ptr) || types.Identical(tuple.At(0).Type(), pc.t))
	}
	return false
}

func (pc *preserveChecker) prefixPreserves() bool {
	for _, stmts := range dominance.Prefix(pc.err, pc.parents, pc.f.fd.Body) {
		for _, st := range stmts {
			if pc.prefixStmtPreserves(st) {
				return true
			}
		}
	}
	return false
}

func (pc *preserveChecker) prefixStmtPreserves(st ast.Stmt) bool {
	if iff := dominance.IfStmtOf(st); iff != nil {
		result, success := pc.typedOnSuccess(iff)
		arm := iff.Else
		if success {
			arm = iff.Body
		}
		return preservesOnReturn(pc.f.pass, arm, result)
	}
	sw, ok := st.(*ast.TypeSwitchStmt)
	if !ok {
		return false
	}
	return pc.typeSwitchPreserves(sw)
}

func (pc *preserveChecker) typeSwitchPreserves(sw *ast.TypeSwitchStmt) bool {
	input := pc.switchInput(sw)
	if input == nil {
		return false
	}
	for _, stmt := range sw.Body.List {
		cc := stmt.(*ast.CaseClause)
		result := pc.f.pass.TypesInfo.Implicits[cc]
		if result == nil {
			result = pc.object(input)
		}
		if slices.ContainsFunc(cc.List, pc.isT) && preservesOnReturn(pc.f.pass, &ast.BlockStmt{List: cc.Body}, result) {
			return true
		}
	}
	return false
}

func (pc *preserveChecker) enclosingPreserves() bool {
	for child, parent := ast.Node(pc.err), pc.parents[pc.err]; parent != nil; child, parent = parent, pc.parents[parent] {
		if pc.enclosingNodePreserves(child, parent) {
			return true
		}
	}
	return false
}

func (pc *preserveChecker) enclosingNodePreserves(child, parent ast.Node) bool {
	switch arm := parent.(type) {
	case *ast.IfStmt:
		if child == arm.Body || child == arm.Else {
			result, success := pc.typedOnSuccess(arm)
			return result != nil && success != (child == arm.Body)
		}
	case *ast.CaseClause:
		return pc.caseExcludesT(arm)
	}
	return false
}

func (pc *preserveChecker) caseExcludesT(arm *ast.CaseClause) bool {
	sw, ok := pc.parents[pc.parents[arm]].(*ast.TypeSwitchStmt)
	if !ok {
		return false
	}
	input := pc.switchInput(sw)
	if input == nil {
		return false
	}
	inputType := pc.f.pass.TypesInfo.TypeOf(input)
	excludes := func(candidate types.Type) bool {
		return !types.AssignableTo(candidate, inputType) || typeSwitchArm(pc.f.pass, sw, candidate) != arm
	}
	return excludes(pc.ptr) && excludes(pc.t)
}

func typeSwitchArm(pass *analysis.Pass, sw *ast.TypeSwitchStmt, dynamic types.Type) *ast.CaseClause {
	var fallback *ast.CaseClause
	for _, stmt := range sw.Body.List {
		arm := stmt.(*ast.CaseClause)
		if len(arm.List) == 0 {
			fallback = arm
		}
		for _, expr := range arm.List {
			if types.AssignableTo(dynamic, pass.TypesInfo.TypeOf(expr)) {
				return arm
			}
		}
	}
	return fallback
}

func statementPrecedes(want ast.Stmt, use ast.Node, body *ast.BlockStmt, parents map[ast.Node]ast.Node) bool {
	for _, stmts := range dominance.Prefix(use, parents, body) {
		if slices.Contains(stmts, want) {
			return true
		}
	}
	return false
}

func preservesOnReturn(pass *analysis.Pass, st ast.Stmt, result types.Object) bool {
	if result == nil || st == nil {
		return false
	}
	switch st := st.(type) {
	case *ast.ReturnStmt:
		return slices.ContainsFunc(st.Results, func(expr ast.Expr) bool { return carriesObj(pass, expr, result) })
	case *ast.BlockStmt:
		for _, stmt := range st.List {
			if dominance.Diverges(stmt) {
				return preservesOnReturn(pass, stmt, result)
			}
		}
	case *ast.IfStmt:
		return preservesOnReturn(pass, st.Body, result) && preservesOnReturn(pass, st.Else, result)
	}
	return false
}

func carriesObj(pass *analysis.Pass, expr ast.Expr, result types.Object) bool {
	switch ex := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return pass.TypesInfo.Uses[ex] == result
	case *ast.CompositeLit:
		return slices.ContainsFunc(ex.Elts, func(el ast.Expr) bool { return carriesObj(pass, el, result) })
	case *ast.KeyValueExpr:
		return carriesObj(pass, ex.Value, result)
	case *ast.UnaryExpr:
		return ex.Op == token.AND && carriesObj(pass, ex.X, result)
	}
	return false
}
