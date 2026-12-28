// Package nullarray reports a nil slice reaching a JSON field the wire schema
// requires to be an array: a slice field with no omitempty that carries
// //gofastr:required-array, set or left out of a composite literal with a value
// not proven non-nil, where it encodes as null. A marked field with omitempty is
// reported too. Build the value non-nil (a literal, make, a guard that rebinds
// nil) or route it through a helper whose every return is non-nil.
package nullarray

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name:      "nullarray",
	Doc:       "forbids a possibly-nil slice in a //gofastr:required-array JSON field, which encodes as null where the schema requires an array",
	Run:       run,
	FactTypes: []analysis.Fact{new(requiredArray), new(nonNilResult), new(passThrough)},
}

const marker = "//gofastr:required-array"

type requiredArray struct{}

func (*requiredArray) AFact()         {}
func (*requiredArray) String() string { return "requiredArray" }

type nonNilResult struct{}

func (*nonNilResult) AFact()         {}
func (*nonNilResult) String() string { return "nonNilResult" }

type passThrough struct{ Param int }

func (*passThrough) AFact()           {}
func (p *passThrough) String() string { return "passThrough(" + strconv.Itoa(p.Param) + ")" }

func run(pass *analysis.Pass) (any, error) {
	var files []*ast.File
	for _, f := range pass.Files {
		if !pathflow.IsTestFile(pass, f) {
			files = append(files, f)
		}
	}
	collectMarkers(pass, files)

	var decls []*ast.FuncDecl
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && fd.Type.Results != nil && fd.Type.Results.NumFields() >= 1 {
				decls = append(decls, fd)
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fd := range decls {
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok || pass.ImportObjectFact(fn, new(nonNilResult)) {
				continue
			}
			if _, isSlice := fn.Signature().Results().At(0).Type().Underlying().(*types.Slice); !isSlice {
				continue
			}
			if pass.ImportObjectFact(fn, new(passThrough)) {
				continue
			}
			ok, param := returnsNonNil(pass, fd)
			switch {
			case ok && param < 0:
				pass.ExportObjectFact(fn, new(nonNilResult))
				changed = true
			case ok:
				pass.ExportObjectFact(fn, &passThrough{Param: param})
				changed = true
			}
		}
	}

	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			checkBody(pass, fd.Body)
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, v := range vs.Values {
					ast.Inspect(v, func(n ast.Node) bool {
						if lit, ok := n.(*ast.FuncLit); ok && lit.Body != nil {
							checkBody(pass, lit.Body)
							return false
						}
						return true
					})
				}
			}
		}
	}
	empty := &ast.BlockStmt{}
	emptyReport := func(field types.Object, val ast.Expr) {
		if proven(pass, empty, val, val.Pos(), 0) {
			return
		}
		pass.Reportf(val.Pos(), "%s is a required JSON array, and this value may be nil, which encodes as null; a validating client rejects it. Guard it (if x == nil { x = []T{} }) or route it through a helper that never returns nil", field.Name())
	}
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, v := range vs.Values {
					ast.Inspect(v, func(n ast.Node) bool {
						if _, ok := n.(*ast.FuncLit); ok {
							return false
						}
						if cl, ok := n.(*ast.CompositeLit); ok {
							checkLit(pass, empty, cl, map[ast.Node]ast.Node{}, emptyReport)
						}
						return true
					})
				}
			}
		}
	}
	return nil, nil
}

func collectMarkers(pass *analysis.Pass, files []*ast.File) {
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok {
				return true
			}
			for _, fl := range st.Fields.List {
				if !hasMarker(fl.Doc) && !hasMarker(fl.Comment) {
					continue
				}
				t := pass.TypesInfo.TypeOf(fl.Type)
				if _, ok := t.Underlying().(*types.Slice); !ok {
					pass.Reportf(fl.Pos(), "%s marks a field that is not a slice", marker)
					continue
				}
				if fl.Tag != nil {
					if tag, err := strconv.Unquote(fl.Tag.Value); err == nil {
						if _, opts, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); strings.Contains(","+opts+",", ",omitempty,") {
							pass.Reportf(fl.Pos(), "%s field has omitempty: an empty slice is dropped from the object, which no more satisfies a required array than null does", marker)
						}
					}
				}
				for _, name := range fl.Names {
					if obj, ok := pass.TypesInfo.Defs[name].(*types.Var); ok {
						pass.ExportObjectFact(obj, new(requiredArray))
					}
				}
			}
			return true
		})
	}
}

func hasMarker(cg *ast.CommentGroup) bool {
	if cg == nil {
		return false
	}
	for _, c := range cg.List {
		if c.Text == marker || strings.HasPrefix(c.Text, marker+" ") {
			return true
		}
	}
	return false
}

func isRequired(pass *analysis.Pass, obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok || !v.IsField() {
		return false
	}
	return pass.ImportObjectFact(v.Origin(), new(requiredArray))
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt) {
	report := func(field types.Object, val ast.Expr) {
		if proven(pass, body, val, val.Pos(), 0) {
			return
		}
		pass.Reportf(val.Pos(), "%s is a required JSON array, and this value may be nil, which encodes as null; a validating client rejects it. Guard it (if x == nil { x = []T{} }) or route it through a helper that never returns nil", field.Name())
	}
	parents := dominance.Parents(body)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			checkLit(pass, body, x, parents, report)
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				return true
			}
			for i, l := range x.Lhs {
				sel, ok := l.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if obj := pass.TypesInfo.ObjectOf(sel.Sel); obj != nil && isRequired(pass, obj) {
					report(obj, x.Rhs[i])
				}
			}
		}
		return true
	})
}

func checkLit(pass *analysis.Pass, body *ast.BlockStmt, x *ast.CompositeLit, parents map[ast.Node]ast.Node, report func(types.Object, ast.Expr)) {
	t := pass.TypesInfo.TypeOf(x)
	if t == nil {
		return
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	set := map[types.Object]bool{}
	for i, el := range x.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			id, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				set[obj] = true
				if isRequired(pass, obj) {
					report(obj, kv.Value)
				}
			}
			continue
		}
		if i < st.NumFields() {
			f := st.Field(i)
			set[f] = true
			if isRequired(pass, f) {
				report(f, el)
			}
		}
	}
	for i := range st.NumFields() {
		f := st.Field(i)
		if !isRequired(pass, f) || set[f] {
			continue
		}
		if returnedWithErr(pass, x, parents) || laterFilled(pass, body, x, f, parents) {
			continue
		}
		pass.Reportf(x.Pos(), "%s is a required JSON array, and this literal leaves it nil, which encodes as null; a validating client rejects it. Set it here, guard it, or route it through a helper that never returns nil", f.Name())
	}
}

func returnedWithErr(pass *analysis.Pass, lit *ast.CompositeLit, parents map[ast.Node]ast.Node) bool {
	p := parents[lit]
	if u, ok := p.(*ast.UnaryExpr); ok && u.Op == token.AND {
		p = parents[u]
	}
	rs, ok := p.(*ast.ReturnStmt)
	if !ok {
		return false
	}
	errType := types.Universe.Lookup("error").Type()
	for _, r := range rs.Results {
		if r == lit || isNilLit(r) {
			continue
		}
		if t := pass.TypesInfo.TypeOf(r); t != nil && types.Identical(t, errType) {
			return true
		}
	}
	return false
}

func isNilLit(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func laterFilled(pass *analysis.Pass, body *ast.BlockStmt, lit *ast.CompositeLit, f *types.Var, parents map[ast.Node]ast.Node) bool {
	p := parents[lit]
	if u, ok := p.(*ast.UnaryExpr); ok && u.Op == token.AND {
		p = parents[u]
	}
	as, ok := p.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != len(as.Rhs) {
		return false
	}
	var target types.Object
	for i, r := range as.Rhs {
		if r == lit && i < len(as.Lhs) {
			if id, ok := as.Lhs[i].(*ast.Ident); ok {
				target = pass.TypesInfo.ObjectOf(id)
			}
		}
	}
	if target == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, l := range st.Lhs {
			sel, ok := l.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); ok &&
				pass.TypesInfo.Uses[id] == target &&
				pass.TypesInfo.ObjectOf(sel.Sel) == f {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func proven(pass *analysis.Pass, body *ast.BlockStmt, e ast.Expr, pos token.Pos, depth int) bool {
	if depth > 8 {
		return false
	}
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.CompositeLit:
		return true
	case *ast.SliceExpr:
		if t := pass.TypesInfo.TypeOf(x.X); t != nil {
			if _, isArr := t.Underlying().(*types.Array); isArr {
				return true
			}
			if p, ok := t.Underlying().(*types.Pointer); ok {
				if _, isArr := p.Elem().Underlying().(*types.Array); isArr {
					return true
				}
			}
		}
		return proven(pass, body, x.X, pos, depth+1)
	case *ast.CallExpr:
		if tv, ok := pass.TypesInfo.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
			return proven(pass, body, x.Args[0], pos, depth+1)
		}
		if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
			if b, ok := pass.TypesInfo.Uses[id].(*types.Builtin); ok {
				switch b.Name() {
				case "make":
					return true
				case "append":
					if len(x.Args) >= 2 && !x.Ellipsis.IsValid() {
						return true
					}
					return len(x.Args) >= 1 && proven(pass, body, x.Args[0], pos, depth+1)
				}
				return false
			}
		}
		var id *ast.Ident
		switch f := ast.Unparen(x.Fun).(type) {
		case *ast.Ident:
			id = f
		case *ast.SelectorExpr:
			id = f.Sel
		case *ast.IndexExpr:
			if g, ok := f.X.(*ast.Ident); ok {
				id = g
			}
		}
		if id != nil {
			if fn, ok := pass.TypesInfo.Uses[id].(*types.Func); ok {
				if pass.ImportObjectFact(fn.Origin(), new(nonNilResult)) {
					return true
				}
				var pt passThrough
				if pass.ImportObjectFact(fn.Origin(), &pt) && pt.Param < len(x.Args) {
					return proven(pass, body, x.Args[pt.Param], pos, depth+1)
				}
			}
		}
		return false
	case *ast.SelectorExpr:
		return fieldInitialized(pass, body, x, pos, depth)
	case *ast.Ident:
		obj, ok := pass.TypesInfo.Uses[x].(*types.Var)
		if !ok || obj.IsField() || obj.Parent() == pass.Pkg.Scope() {
			return false
		}
		if guarded(pass, body, obj, pos, depth) || insideNonEmpty(pass, body, obj, pos) {
			return true
		}
		return allAssignsProven(pass, body, obj, pos, depth)
	}
	return false
}

func fieldInitialized(pass *analysis.Pass, body *ast.BlockStmt, field *ast.SelectorExpr, pos token.Pos, depth int) bool {
	receiver, ok := ast.Unparen(field.X).(*ast.Ident)
	if !ok {
		return false
	}
	object := pass.TypesInfo.ObjectOf(receiver)
	dominating := map[ast.Node]bool{}
	ast.Inspect(body, func(node ast.Node) bool {
		if node != nil && node.Pos() <= pos && pos < node.End() {
			var statements []ast.Stmt
			switch block := node.(type) {
			case *ast.BlockStmt:
				statements = block.List
			case *ast.CaseClause:
				statements = block.Body
			case *ast.CommClause:
				statements = block.Body
			}
			for _, statement := range statements {
				dominating[statement] = true
				if declaration, ok := statement.(*ast.DeclStmt); ok {
					if general, ok := declaration.Decl.(*ast.GenDecl); ok {
						for _, specification := range general.Specs {
							dominating[specification] = true
						}
					}
				}
			}
		}
		return true
	})
	sameField := func(expression ast.Expr) bool {
		selected, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok || pass.TypesInfo.ObjectOf(selected.Sel) != pass.TypesInfo.ObjectOf(field.Sel) {
			return false
		}
		base, ok := ast.Unparen(selected.X).(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(base) == object
	}
	initialized := false
	apply := func(node ast.Node, value ast.Expr, whole bool) {
		if whole {
			value = initializedField(pass, value, field.Sel.Name)
		}
		safe := value != nil && proven(pass, body, value, node.Pos(), depth+1)
		if !safe {
			initialized = false
		} else if dominating[node] {
			initialized = true
		}
	}
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil || node.Pos() >= pos {
			return false
		}
		switch statement := node.(type) {
		case *ast.IfStmt:
			if dominating[statement] && statement.End() <= pos && statement.Else == nil {
				if condition, ok := ast.Unparen(statement.Cond).(*ast.BinaryExpr); ok && condition.Op == token.EQL {
					for _, operands := range [][2]ast.Expr{{condition.X, condition.Y}, {condition.Y, condition.X}} {
						if value := pass.TypesInfo.Types[operands[1]]; value.IsNil() && sameField(operands[0]) &&
							fieldInitialized(pass, statement.Body, field, statement.Body.End()-1, depth+1) {
							initialized = true
							return false
						}
					}
				}
			}
		case *ast.ValueSpec:
			for index, name := range statement.Names {
				if pass.TypesInfo.ObjectOf(name) == object {
					var value ast.Expr
					if index < len(statement.Values) {
						value = statement.Values[index]
					}
					apply(statement, value, true)
				}
			}
		case *ast.AssignStmt:
			for index, target := range statement.Lhs {
				whole := false
				switch target := target.(type) {
				case *ast.Ident:
					if pass.TypesInfo.ObjectOf(target) != object {
						continue
					}
					whole = true
				case *ast.SelectorExpr:
					if !sameField(target) {
						continue
					}
				default:
					continue
				}
				var value ast.Expr
				if len(statement.Lhs) == len(statement.Rhs) {
					value = statement.Rhs[index]
				}
				apply(statement, value, whole)
			}
		}
		return true
	})
	return initialized
}

func initializedField(pass *analysis.Pass, expression ast.Expr, name string) ast.Expr {
	if expression == nil {
		return nil
	}
	expression = ast.Unparen(expression)
	if pointer, ok := expression.(*ast.UnaryExpr); ok && pointer.Op == token.AND {
		expression = ast.Unparen(pointer.X)
	}
	literal, ok := expression.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	structure, ok := pass.TypesInfo.TypeOf(literal).Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for index, element := range literal.Elts {
		if keyed, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := keyed.Key.(*ast.Ident); ok && key.Name == name {
				return keyed.Value
			}
		} else if index < structure.NumFields() && structure.Field(index).Name() == name {
			return element
		}
	}
	return nil
}

func guarded(pass *analysis.Pass, body *ast.BlockStmt, obj *types.Var, pos token.Pos, depth int) bool {
	var guards []*ast.IfStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || pos < n.Pos() || pos >= n.End() {
			return false
		}
		var list []ast.Stmt
		switch b := n.(type) {
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		}
		for _, st := range list {
			if ifs, ok := st.(*ast.IfStmt); ok && ifs.End() <= pos {
				guards = append(guards, ifs)
			}
		}
		return true
	})
	lastAssign := token.NoPos
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || as.End() > pos {
			return true
		}
		for _, l := range as.Lhs {
			if id, ok := l.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj && as.Pos() > lastAssign {
				lastAssign = as.Pos()
			}
		}
		return true
	})
	found := false
	for _, ifs := range guards {
		if found || !nilTest(pass, ifs.Cond, obj) || len(ifs.Body.List) == 0 || ifs.End() <= lastAssign {
			continue
		}
		for _, st := range ifs.Body.List {
			switch a := st.(type) {
			case *ast.ReturnStmt:
				found = true
			case *ast.BranchStmt:
				found = true
			case *ast.AssignStmt:
				for i, l := range a.Lhs {
					if id, ok := l.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj && i < len(a.Rhs) &&
						proven(pass, body, a.Rhs[i], a.Pos(), depth+1) {
						found = true
					}
				}
			}
		}
	}
	return found
}

func insideNonEmpty(pass *analysis.Pass, body *ast.BlockStmt, obj *types.Var, pos token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok || found {
			return !found
		}
		if pos >= ifs.Body.Pos() && pos < ifs.Body.End() && nonEmptyTest(pass, ifs.Cond, obj) {
			found = true
		}
		return true
	})
	return found
}

func nonEmptyTest(pass *analysis.Pass, cond ast.Expr, obj *types.Var) bool {
	be, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if be.Op == token.LAND {
		return nonEmptyTest(pass, be.X, obj) || nonEmptyTest(pass, be.Y, obj)
	}
	if be.Op != token.NEQ && be.Op != token.GTR {
		return false
	}
	isObj := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && pass.TypesInfo.Uses[id] == obj
	}
	if call, ok := ast.Unparen(be.X).(*ast.CallExpr); ok && len(call.Args) == 1 {
		if fid, ok := call.Fun.(*ast.Ident); ok && fid.Name == "len" && isObj(call.Args[0]) {
			tv, ok := pass.TypesInfo.Types[be.Y]
			return ok && tv.Value != nil && tv.Value.String() == "0"
		}
	}
	if be.Op == token.NEQ && isObj(be.X) {
		tv, ok := pass.TypesInfo.Types[be.Y]
		return ok && tv.IsNil()
	}
	return false
}

func nilTest(pass *analysis.Pass, cond ast.Expr, obj *types.Var) bool {
	be, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if be.Op == token.LOR {
		return nilTest(pass, be.X, obj) || nilTest(pass, be.Y, obj)
	}
	if be.Op != token.EQL {
		return false
	}
	for _, pair := range [][2]ast.Expr{{be.X, be.Y}, {be.Y, be.X}} {
		lhs := ast.Unparen(pair[0])
		if call, ok := lhs.(*ast.CallExpr); ok && len(call.Args) == 1 {
			if fid, ok := call.Fun.(*ast.Ident); ok && fid.Name == "len" {
				if tv, ok := pass.TypesInfo.Types[pair[1]]; ok && tv.Value != nil && tv.Value.String() == "0" {
					lhs = ast.Unparen(call.Args[0])
				}
			}
		}
		id, ok := lhs.(*ast.Ident)
		if !ok || pass.TypesInfo.Uses[id] != obj {
			continue
		}
		if lhs != ast.Unparen(pair[0]) {
			return true
		}
		if tv, ok := pass.TypesInfo.Types[pair[1]]; ok && tv.IsNil() {
			return true
		}
	}
	return false
}

func allAssignsProven(pass *analysis.Pass, body *ast.BlockStmt, obj *types.Var, pos token.Pos, depth int) bool {
	declared := false
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		if !ok {
			return false
		}
		switch s := n.(type) {
		case *ast.ValueSpec:
			for i, id := range s.Names {
				if pass.TypesInfo.Defs[id] != obj {
					continue
				}
				declared = true
				if i >= len(s.Values) || !proven(pass, body, s.Values[i], s.Pos(), depth+1) {
					ok = false
				}
			}
		case *ast.AssignStmt:
			if s.Pos() > pos {
				return true
			}
			for i, l := range s.Lhs {
				id, isID := l.(*ast.Ident)
				if !isID || pass.TypesInfo.ObjectOf(id) != obj {
					continue
				}
				if s.Tok == token.DEFINE {
					declared = true
				}
				switch {
				case len(s.Lhs) == len(s.Rhs):
					if !proven(pass, body, s.Rhs[i], s.Pos(), depth+1) {
						ok = false
					}
				case len(s.Rhs) == 1 && i == 0:
					if !proven(pass, body, s.Rhs[0], s.Pos(), depth+1) {
						ok = false
					}
				default:
					ok = false
				}
			}
		case *ast.RangeStmt:
			for _, v := range []ast.Expr{s.Key, s.Value} {
				if id, isID := v.(*ast.Ident); isID && pass.TypesInfo.ObjectOf(id) == obj {
					ok = false
				}
			}
		case *ast.TypeSwitchStmt:
			for _, cc := range s.Body.List {
				if pass.TypesInfo.Implicits[cc] == obj {
					ok = false
				}
			}
		}
		return true
	})
	return declared && ok
}

func returnsNonNil(pass *analysis.Pass, fd *ast.FuncDecl) (bool, int) {
	params := map[types.Object]int{}
	i := 0
	for _, fl := range fd.Type.Params.List {
		if len(fl.Names) == 0 {
			i++
			continue
		}
		for _, n := range fl.Names {
			if obj := pass.TypesInfo.Defs[n]; obj != nil {
				params[obj] = i
			}
			i++
		}
	}
	param := -1
	ok := true
	sawReturn := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		r, isRet := n.(*ast.ReturnStmt)
		if !isRet || !ok {
			return ok
		}
		sawReturn = true
		if len(r.Results) == 0 {
			ok = false
			return false
		}
		if proven(pass, fd.Body, r.Results[0], r.Pos(), 0) {
			return true
		}
		if p, isParam := sliceOfParam(pass, r.Results[0], params); isParam && (param < 0 || param == p) {
			param = p
			return true
		}
		ok = false
		return true
	})
	return ok && sawReturn, param
}

func sliceOfParam(pass *analysis.Pass, e ast.Expr, params map[types.Object]int) (int, bool) {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.SliceExpr:
			e = x.X
		case *ast.Ident:
			p, ok := params[pass.TypesInfo.Uses[x]]
			return p, ok
		default:
			return 0, false
		}
	}
}
