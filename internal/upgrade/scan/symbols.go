package scan

import (
	"go/ast"
	"go/constant"
	"go/types"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"golang.org/x/tools/go/packages"
)

func (e *engine) objectSymbols(obj types.Object) []upgrade.Symbol {
	var out []upgrade.Symbol
	switch o := obj.(type) {
	case *types.PkgName:
		return nil
	case *types.Func:
		orig := o.Origin()
		pkg := orig.Pkg()
		if pkg == nil {
			return nil
		}
		if recv := orig.Type().(*types.Signature).Recv(); recv != nil {
			if tn := recvTypeName(recv.Type()); tn != nil {
				out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: tn.Name(), Member: orig.Name()})
			}
			return out
		}
		out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: orig.Name()})
	case *types.Var:
		orig := o.Origin()
		pkg := orig.Pkg()
		if pkg == nil {
			return nil
		}
		if !orig.IsField() {
			out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: orig.Name()})
			return out
		}
		if tn := e.declaringTypeName(pkg, orig); tn != nil {
			out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: tn.Name(), Member: orig.Name()})
		}
	case *types.TypeName:
		if pkg := o.Pkg(); pkg != nil {
			out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: o.Name()})
		}
		if o.IsAlias() {
			if target, ok := types.Unalias(o.Type()).(*types.Named); ok {
				if tn := target.Obj(); tn != nil && tn != o {
					if pkg := tn.Pkg(); pkg != nil {
						out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: tn.Name()})
					}
				}
			}
		}
	default:
		if pkg := obj.Pkg(); pkg != nil {
			out = append(out, upgrade.Symbol{Pkg: pkg.Path(), Name: obj.Name()})
		}
	}
	return out
}

func recvTypeName(t types.Type) *types.TypeName {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Obj()
	}
	return nil
}

func (e *engine) declaringTypeName(pkg *types.Package, field *types.Var) *types.TypeName {
	idx, ok := e.declTypeCache[pkg]
	if !ok {
		idx = buildDeclIndex(pkg)
		e.declTypeCache[pkg] = idx
	}
	return idx[field]
}

func buildDeclIndex(pkg *types.Package) map[types.Object]*types.TypeName {
	idx := map[types.Object]*types.TypeName{}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok {
			continue
		}
		for i := range named.NumMethods() {
			idx[named.Method(i)] = tn
		}
		if st, ok := named.Underlying().(*types.Struct); ok {
			for i := range st.NumFields() {
				idx[st.Field(i)] = tn
			}
		}
	}
	return idx
}

func (e *engine) usesPackage(p *packages.Package) {
	if len(e.symIndex) == 0 && len(e.shapeIndex) == 0 {
		return
	}
	info := p.TypesInfo
	idents := make([]*ast.Ident, 0, len(info.Uses))
	for id := range info.Uses {
		idents = append(idents, id)
	}
	sort.Slice(idents, func(i, j int) bool { return idents[i].Pos() < idents[j].Pos() })
	for _, id := range idents {
		obj := info.Uses[id]
		if obj == nil {
			continue
		}
		for _, sym := range e.objectSymbols(obj) {
			notes := e.symIndex[sym]
			shapes := e.shapeIndex[sym]
			if len(notes) == 0 && len(shapes) == 0 {
				continue
			}
			pos := p.Fset.Position(id.Pos())
			rel, ok := e.relToRoot(pos.Filename)
			if !ok {
				continue
			}
			for _, n := range notes {
				e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: sym.String()})
			}
			for _, w := range shapes {
				ts := shapeString(obj.Type())
				if !w.re.MatchString(ts) {
					k := lineKey{rel, pos.Line}
					e.shapeSites[k] = append(e.shapeSites[k], shapeSite{n: w.n, sym: sym, col: pos.Column})
					continue
				}
				e.addGo(w.n, Hit{File: rel, Line: pos.Line, Col: pos.Column,
					Why: sym.String() + " shape " + ts})
			}
		}
	}
}

func shapeString(t types.Type) string {
	return types.TypeString(unaliasDeep(t), shapeTypeQual)
}

func shapeTypeQual(p *types.Package) string { return p.Name() }

func unaliasDeep(t types.Type) types.Type {
	switch t := t.(type) {
	case *types.Alias:
		return unaliasDeep(types.Unalias(t))
	case *types.Pointer:
		return types.NewPointer(unaliasDeep(t.Elem()))
	case *types.Slice:
		return types.NewSlice(unaliasDeep(t.Elem()))
	case *types.Array:
		return types.NewArray(unaliasDeep(t.Elem()), t.Len())
	case *types.Map:
		return types.NewMap(unaliasDeep(t.Key()), unaliasDeep(t.Elem()))
	case *types.Chan:
		return types.NewChan(t.Dir(), unaliasDeep(t.Elem()))
	case *types.Tuple:
		return unaliasTuple(t)
	case *types.Signature:
		if t.TypeParams().Len() > 0 || t.RecvTypeParams().Len() > 0 {
			return t
		}
		return types.NewSignatureType(nil, nil, nil, unaliasTuple(t.Params()), unaliasTuple(t.Results()), t.Variadic())
	}
	return t
}

func unaliasTuple(tp *types.Tuple) *types.Tuple {
	if tp == nil || tp.Len() == 0 {
		return tp
	}
	vars := make([]*types.Var, tp.Len())
	for i := range vars {
		v := tp.At(i)
		vars[i] = types.NewVar(v.Pos(), v.Pkg(), v.Name(), unaliasDeep(v.Type()))
	}
	return types.NewTuple(vars...)
}

func (e *engine) defsPackage(p *packages.Package) {
	if p.TypesInfo == nil {
		return
	}
	var wants []ifaceWant
	load := e.loadOf[p]
	seen := map[upgrade.Symbol]bool{}
	want := func(sym upgrade.Symbol) {
		if seen[sym] {
			return
		}
		seen[sym] = true
		if w := e.interfaceWant(sym, load); w != nil {
			wants = append(wants, *w)
		}
	}
	for _, n := range e.notes {
		for _, sym := range n.Find.Uses {
			want(sym)
		}
		for _, sm := range n.Find.Shapes {
			want(sm.Symbol)
		}
	}
	if len(wants) == 0 {
		return
	}
	info := p.TypesInfo
	ids := make([]*ast.Ident, 0, len(info.Defs))
	for id := range info.Defs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Pos() < ids[j].Pos() })
	for _, id := range ids {
		fn, ok := info.Defs[id].(*types.Func)
		if !ok {
			continue
		}
		sig, ok := fn.Type().(*types.Signature)
		if !ok || sig.Recv() == nil {
			continue
		}
		for _, w := range wants {
			if w.sym.Member != id.Name {
				continue
			}
			sws := e.shapeIndex[w.sym]
			impl := typeImplements(sig.Recv().Type(), w.iface)
			if !impl && (len(sws) == 0 || !typeImplements(sig.Recv().Type(), interfaceWithout(w.iface, w.sym.Member))) {
				continue
			}
			pos := p.Fset.Position(id.Pos())
			rel, ok := e.relToRoot(pos.Filename)
			if !ok {
				continue
			}
			if impl {
				for _, n := range e.symIndex[w.sym] {
					e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: w.sym.String()})
				}
			}
			if len(sws) > 0 {
				ts := shapeString(sig)
				for _, sw := range sws {
					if sw.re.MatchString(ts) {
						e.addGo(sw.n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: w.sym.String() + " shape " + ts})
					}
				}
			}
		}
	}
}

type ifaceWant struct {
	sym   upgrade.Symbol
	iface *types.Interface
}

type ifaceKey struct {
	sym  upgrade.Symbol
	load int
}

func (e *engine) interfaceWant(sym upgrade.Symbol, load int) *ifaceWant {
	if e.ifaceCache == nil {
		e.ifaceCache = map[ifaceKey]*ifaceWant{}
	}
	key := ifaceKey{sym, load}
	if w, ok := e.ifaceCache[key]; ok {
		return w
	}
	var w *ifaceWant
	if sym.Member != "" {
		if named := e.lookupNamed(sym, load); named != nil {
			if iface, ok := named.Underlying().(*types.Interface); ok {
				w = &ifaceWant{sym: sym, iface: iface}
			}
		}
	}
	e.ifaceCache[key] = w
	return w
}

func (e *engine) lookupNamed(sym upgrade.Symbol, load int) *types.Named {
	if load >= len(e.typesByLoad) {
		return nil
	}
	pkg := e.typesByLoad[load][sym.Pkg]
	if pkg == nil {
		return nil
	}
	tn, ok := pkg.Scope().Lookup(sym.Name).(*types.TypeName)
	if !ok {
		return nil
	}
	named, ok := types.Unalias(tn.Type()).(*types.Named)
	if !ok {
		return nil
	}
	return named
}

func interfaceWithout(iface *types.Interface, member string) *types.Interface {
	var ms []*types.Func
	for i := 0; i < iface.NumMethods(); i++ {
		if m := iface.Method(i); m.Name() != member {
			ms = append(ms, m)
		}
	}
	return types.NewInterfaceType(ms, nil).Complete()
}

func typeImplements(t types.Type, iface *types.Interface) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if _, ok := t.(*types.Named); !ok {
		return false
	}
	return types.Implements(t, iface) || types.Implements(types.NewPointer(t), iface)
}

func (e *engine) fieldsFile(rel string, f *ast.File, p *packages.Package) {
	if len(e.fieldWantIdx) == 0 {
		return
	}
	info := p.TypesInfo
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			for _, elt := range x.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				id, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				obj := info.Uses[id]
				if obj == nil {
					continue
				}
				for _, sym := range e.objectSymbols(obj) {
					for _, w := range e.fieldWantIdx[sym] {
						e.fieldWantHit(rel, p, kv, w)
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if i >= len(x.Rhs) {
					break
				}
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					e.fieldAssignHit(rel, p, sel, x.Rhs[i])
				} else if ix, ok := lhs.(*ast.IndexExpr); ok {
					e.fieldIndexHit(rel, p, ix)
				}
			}
		}
		return true
	})
}

func (e *engine) fieldAssignHit(rel string, p *packages.Package, sel *ast.SelectorExpr, value ast.Expr) {
	obj := p.TypesInfo.Uses[sel.Sel]
	if obj == nil {
		return
	}
	for _, sym := range e.objectSymbols(obj) {
		for _, w := range e.fieldWantIdx[sym] {
			if !w.fm.Conditioned() {
				continue
			}
			e.fieldValueHit(rel, p, value, w)
		}
	}
}

func (e *engine) fieldIndexHit(rel string, p *packages.Package, ix *ast.IndexExpr) {
	sel, ok := ix.X.(*ast.SelectorExpr)
	if !ok {
		return
	}
	obj := p.TypesInfo.Uses[sel.Sel]
	if obj == nil {
		return
	}
	key, ok := constStringOf(p.TypesInfo, unparenExpr(ix.Index))
	if !ok {
		return
	}
	for _, sym := range e.objectSymbols(obj) {
		for _, w := range e.fieldWantIdx[sym] {
			if w.fm.Key == "" || !asciicase.EqualFold(key, w.fm.Key) {
				continue
			}
			pos := p.Fset.Position(unparenExpr(ix.Index).Pos())
			e.addGo(w.n, Hit{File: rel, Line: pos.Line, Col: pos.Column,
				Why: "field " + w.fm.Field.String() + " key " + w.fm.Key})
		}
	}
}

func (e *engine) fieldWantHit(rel string, p *packages.Package, kv *ast.KeyValueExpr, w fieldWant) {
	if w.fm.Conditioned() {
		e.fieldValueHit(rel, p, kv.Value, w)
		return
	}
	pos := p.Fset.Position(kv.Key.Pos())
	e.addGo(w.n, Hit{File: rel, Line: pos.Line, Col: pos.Column,
		Why: "field " + w.fm.Field.String()})
}

func (e *engine) fieldValueHit(rel string, p *packages.Package, value ast.Expr, w fieldWant) {
	up := unparenExpr(value)
	switch {
	case w.fm.Key != "":
		info := p.TypesInfo
		cl, ok := up.(*ast.CompositeLit)
		if !ok {
			if init, ctx, followed := e.followVarExpr(p.TypesInfo, up); followed {
				cl, ok = init.(*ast.CompositeLit)
				info = ctx.info
			}
		}
		if !ok {
			return
		}
		for _, elt := range cl.Elts {
			ikv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := constStringOf(info, ikv.Key)
			if !ok || !asciicase.EqualFold(key, w.fm.Key) {
				continue
			}
			pos := p.Fset.Position(ikv.Key.Pos())
			keyRel, ok := e.relToRoot(pos.Filename)
			if !ok {
				continue
			}
			e.addGo(w.n, Hit{File: keyRel, Line: pos.Line, Col: pos.Column,
				Why: "field " + w.fm.Field.String() + " key " + w.fm.Key})
		}
	case w.fm.Value != nil || w.fm.Refused != "":
		tv := p.TypesInfo.Types[up]
		if tv.Value == nil {
			if init, ctx, followed := e.followVarExpr(p.TypesInfo, up); followed {
				tv = ctx.info.Types[init]
			}
		}
		if tv.Value == nil || tv.Value.Kind() != constant.String {
			return
		}
		v, why := constant.StringVal(tv.Value), " value"
		if w.fm.Refused != "" {
			if urlsafe.OK(v, upgrade.URLPolicies[w.fm.Refused]) {
				return
			}
			why = " refused by " + w.fm.Refused
		} else if !w.fm.Value.MatchString(v) {
			return
		}
		pos := p.Fset.Position(value.Pos())
		e.addGo(w.n, Hit{File: rel, Line: pos.Line, Col: pos.Column,
			Why: "field " + w.fm.Field.String() + why})
	}
}

func (e *engine) followVarExpr(info *types.Info, expr ast.Expr) (ast.Expr, *pkgCtx, bool) {
	var id *ast.Ident
	switch x := expr.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return nil, nil, false
	}
	obj := info.Uses[id]
	if obj == nil {
		return nil, nil, false
	}
	if e.varReassigned(obj) {
		return nil, nil, false
	}
	ref, ok := e.objDefs[obj]
	if !ok {
		return nil, nil, false
	}
	switch pv := ref.ctx.parents[ref.id].(type) {
	case *ast.ValueSpec:
		for i, name := range pv.Names {
			if name == ref.id && i < len(pv.Values) {
				return unparenExpr(pv.Values[i]), ref.ctx, true
			}
		}
	case *ast.AssignStmt:
		if len(pv.Lhs) != len(pv.Rhs) {
			return nil, nil, false
		}
		for i, lhs := range pv.Lhs {
			if lid, ok := lhs.(*ast.Ident); ok && lid == ref.id {
				return unparenExpr(pv.Rhs[i]), ref.ctx, true
			}
		}
	}
	return nil, nil, false
}

func (e *engine) varReassigned(obj types.Object) bool {
	for _, u := range e.objUses[obj] {
		var target ast.Expr = u.id
		if sel, ok := u.ctx.parents[u.id].(*ast.SelectorExpr); ok && sel.Sel == u.id {
			target = sel
		}
		as, ok := u.ctx.parents[target].(*ast.AssignStmt)
		if !ok {
			continue
		}
		for _, lhs := range as.Lhs {
			if lhs == target {
				return true
			}
		}
	}
	return false
}

func (e *engine) importsFile(rel string, f *ast.File, p *packages.Package) {
	if len(e.importExact) == 0 && len(e.importSub) == 0 {
		return
	}
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ImportSpec)
		if !ok {
			return true
		}
		ipath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return true
		}
		var notes []*upgrade.Note
		notes = append(notes, e.importExact[ipath]...)
		for _, w := range e.importSub {
			if ipath == w.prefix || strings.HasPrefix(ipath, w.prefix+"/") {
				notes = append(notes, w.n)
			}
		}
		if len(notes) == 0 {
			return true
		}
		pos := p.Fset.Position(spec.Path.Pos())
		for _, n := range notes {
			e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: "import " + ipath})
		}
		return true
	})
}

func (e *engine) isSinkField(obj types.Object) bool {
	for _, sym := range e.objectSymbols(obj) {
		for _, fs := range e.sinks.Fields {
			if sym == fs {
				return true
			}
		}
	}
	return false
}

func constStringOf(info *types.Info, expr ast.Expr) (string, bool) {
	tv, ok := info.Types[expr]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func unparenExpr(e ast.Expr) ast.Expr {
	for {
		if pe, ok := e.(*ast.ParenExpr); ok {
			e = pe.X
			continue
		}
		return e
	}
}
