// Package laxenvelope reports a lax decode (json.Unmarshal, json.Decoder.Decode)
// of a type that is decoded strictly (UnmarshalStrict, DecodeStrict) in this
// package or anywhere in the module, a lax decode of a json.RawMessage field of
// a strictly decoded envelope, and handler.CheckTopLevelKeys followed by a
// json.Unmarshal into a destination with nested objects. Decode the site through
// the strict helper, or walk every depth with handler.CheckObjectKeys.
package laxenvelope

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name:      "laxenvelope",
	Doc:       "forbids decoding a type lax (json.Unmarshal / json.Decoder.Decode) that is decoded strictly (UnmarshalStrict/DecodeStrict) elsewhere — in this package, or in any package of the module; plus the RawMessage one-level-down and CheckTopLevelKeys one-level-short shapes",
	Run:       run,
	FactTypes: []analysis.Fact{(*strictTypesFact)(nil)},
}

const laxMsg = "lax decode of %s, which this package also decodes strictly elsewhere: stdlib json keeps the last duplicate key and folds key case, so a first-occurrence parser reads a different request than this dispatcher runs — decode this site through the strict helper too"

const crossLaxMsg = "lax decode of %s, which %s also decodes strictly (UnmarshalStrict/DecodeStrict): the no-ambiguity contract belongs to the type, not the package that happens to decode strictly — decode this site through the strict helper too"

const crossLaxManyMsg = "lax decode into %d types that other packages of this module decode strictly (UnmarshalStrict/DecodeStrict), starting with %s from %s: the no-ambiguity contract belongs to each type — decode this site through the strict helper too"

const rawMsg = "lax decode of %s, a json.RawMessage field of %s, which this package decodes strictly as an envelope: the strict walk stopped at the envelope, so stdlib's last-key-wins runs on the payload one level down — walk these keys too (handler.CheckObjectKeys) or decode through the strict helper"

const topMsg = "json.Unmarshal of %s after only handler.CheckTopLevelKeys in %s: the walk stopped one level short — the destination (or a call site's destination, via the any parameter) has nested objects whose duplicate and case-folded keys resolve last-wins; use handler.CheckObjectKeys, which walks every depth"

type strictTypesFact struct{ Types []string }

func (strictTypesFact) AFact() {}

func (f *strictTypesFact) String() string { return "strict(" + strings.Join(f.Types, ", ") + ")" }

var (
	indexOnce sync.Map
)

type strictIndex struct {
	strict map[string]string
}

func run(pass *analysis.Pass) (any, error) {
	files := prodFiles(pass)

	strict := strictTypes(pass, files)
	envelopes := envelopeTypes(strict)
	rawCredit := rawFieldCredit(pass, files)

	cross := map[string]string{}
	pkgFacts := pass.AllPackageFacts()
	slices.SortFunc(pkgFacts, func(x, y analysis.PackageFact) int {
		return strings.Compare(x.Package.Path(), y.Package.Path())
	})
	for _, pf := range pkgFacts {
		fact, ok := pf.Fact.(*strictTypesFact)
		if !ok || pf.Package == pass.Pkg {
			continue
		}
		for _, q := range fact.Types {
			if _, ok := cross[q]; !ok {
				cross[q] = pf.Package.Path()
			}
		}
	}

	if len(strict) > 0 {
		var qs []string
		for t := range strict {
			if q, ok := qualifiedName(t, nil); ok {
				qs = append(qs, q)
			}
		}
		if len(qs) > 0 {
			slices.Sort(qs)
			pass.ExportPackageFact(&strictTypesFact{Types: qs})
		}
	}

	litDecodes := closureLaxDecodes(pass, files)

	if hasUnresolvedCandidates(pass, files, strict, cross, litDecodes) {
		if idx := moduleIndex(pass, files); idx != nil {
			for q, pkg := range idx.strict {
				if _, ok := cross[q]; !ok {
					cross[q] = pkg
				}
			}
		}
	}

	reported := map[token.Pos]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}

			if dst, lax := laxDecodeDst(pass, call); lax {
				if t, ok := dstType(pass, dst); ok {
					if strict[t] {
						if !reported[call.Pos()] {
							reported[call.Pos()] = true
							pass.Reportf(call.Pos(), laxMsg, typeLabel(pass, t))
						}
						return true
					}
					if q, ok := qualifiedName(t, pass.Pkg); ok {
						if srcPkg, isCross := cross[q]; isCross {
							reportCross(pass, call.Pos(), []strictEntry{{srcPkg, t}})
							reported[call.Pos()] = true
						}
					}
					return true
				}
				if entry, ok := litDecodes[call.Pos()]; ok {
					var hits []strictEntry
					for _, t := range entry.types {
						if strict[t] {
							hits = append(hits, strictEntry{"", t})
							continue
						}
						if q, ok := qualifiedName(t, pass.Pkg); ok {
							if srcPkg, ok := cross[q]; ok {
								hits = append(hits, strictEntry{srcPkg, t})
							}
						}
					}
					if len(hits) > 0 {
						reportCross(pass, call.Pos(), hits)
						reported[call.Pos()] = true
					}
				}
				return true
			}
			return true
		})
	}

	armB(pass, files, envelopes, rawCredit)
	armC(pass, files)
	return nil, nil
}

func hasUnresolvedCandidates(pass *analysis.Pass, files []*ast.File, strict map[types.Type]bool, cross map[string]string, litDecodes map[token.Pos]*closureEntry) bool {
	if len(files) == 0 {
		return false
	}
	_, modPath, _ := moduleRoot(filepath.Dir(pass.Fset.Position(files[0].Pos()).Filename))
	inModule := func(q string) bool {
		return modPath != "" && (q == modPath || strings.HasPrefix(q, modPath+"/"))
	}
	unresolved := func(t types.Type) bool {
		if strict[t] {
			return false
		}
		q, ok := qualifiedName(t, pass.Pkg)
		return ok && inModule(q) && cross[q] == ""
	}
	for _, f := range files {
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			if found {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			dst, lax := laxDecodeDst(pass, call)
			if !lax {
				return true
			}
			if t, ok := dstType(pass, dst); ok {
				if unresolved(t) {
					found = true
					return false
				}
				return true
			}
			if entry, ok := litDecodes[call.Pos()]; ok {
				for _, t := range entry.types {
					if unresolved(t) {
						found = true
						return false
					}
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

type strictEntry struct {
	qualified string
	typ       types.Type
}

func reportCross(pass *analysis.Pass, pos token.Pos, hits []strictEntry) {
	if len(hits) == 1 {
		h := hits[0]
		if h.qualified == "" {
			pass.Reportf(pos, laxMsg, typeLabel(pass, h.typ))
			return
		}
		pass.Reportf(pos, crossLaxMsg, typeLabel(pass, h.typ), h.qualified)
		return
	}
	first := hits[0]
	pass.Reportf(pos, crossLaxManyMsg, len(hits), typeLabel(pass, first.typ), first.qualified)
}

func prodFiles(pass *analysis.Pass) []*ast.File {
	var out []*ast.File
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func qualifiedName(t types.Type, self *types.Package) (string, bool) {
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return "", false
	}
	if named.Obj().Pkg() == self {
		return "", false
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name(), true
}

type closureEntry struct {
	types []types.Type
}

func closureLaxDecodes(pass *analysis.Pass, files []*ast.File) map[token.Pos]*closureEntry {
	out := map[token.Pos]*closureEntry{}
	for _, f := range files {
		lits := map[*types.Var]*ast.FuncLit{}
		ast.Inspect(f, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			id, ok := assign.Lhs[0].(*ast.Ident)
			if !ok {
				return true
			}
			lit, ok := assign.Rhs[0].(*ast.FuncLit)
			if !ok {
				return true
			}
			if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
				lits[v] = lit
			}
			return true
		})
		if len(lits) == 0 {
			continue
		}
		for v, lit := range lits {
			params := map[types.Object]bool{}
			for _, field := range lit.Type.Params.List {
				for _, name := range field.Names {
					if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
						params[obj] = true
					}
				}
			}
			decodeArg := map[token.Pos]int{}
			ast.Inspect(lit.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				dst, lax := laxDecodeDst(pass, call)
				if !lax {
					return true
				}
				id, ok := dst.(*ast.Ident)
				if !ok {
					return true
				}
				obj := pass.TypesInfo.ObjectOf(id)
				if !params[obj] {
					return true
				}
				idx := 0
				for _, field := range lit.Type.Params.List {
					for _, name := range field.Names {
						if pass.TypesInfo.ObjectOf(name) == obj {
							decodeArg[call.Pos()] = idx
						}
						idx++
					}
				}
				return true
			})
			if len(decodeArg) == 0 {
				continue
			}
			entry := &closureEntry{}
			seen := map[types.Type]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if pass.TypesInfo.ObjectOf(id) != v {
					return true
				}
				for _, idx := range decodeArg {
					if idx >= len(call.Args) {
						continue
					}
					if t, ok := dstType(pass, call.Args[idx]); ok && !seen[t] {
						seen[t] = true
						entry.types = append(entry.types, t)
					}
				}
				return true
			})
			for pos := range decodeArg {
				if len(entry.types) > 0 {
					out[pos] = entry
				}
			}
		}
	}
	return out
}

func strictTypes(pass *analysis.Pass, files []*ast.File) map[types.Type]bool {
	strict := map[types.Type]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if dst, ok := strictDecodeDst(pass, call); ok {
				if t, ok := dstType(pass, dst); ok {
					strict[t] = true
				}
			}
			return true
		})
	}
	return strict
}

func envelopeTypes(strict map[types.Type]bool) map[types.Type]map[string]bool {
	out := map[types.Type]map[string]bool{}
	for t := range strict {
		named, ok := types.Unalias(t).(*types.Named)
		if !ok {
			continue
		}
		s, ok := named.Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for i := range s.NumFields() {
			if isRawMessage(s.Field(i).Type()) {
				if out[t] == nil {
					out[t] = map[string]bool{}
				}
				out[t][s.Field(i).Name()] = true
			}
		}
	}
	return out
}

func isRawMessage(t types.Type) bool {
	if alias, ok := t.(*types.Alias); ok {
		obj := alias.Obj()
		return obj != nil && obj.Pkg() != nil &&
			obj.Pkg().Path() == "encoding/json" && obj.Name() == "RawMessage"
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj() != nil && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == "encoding/json" && named.Obj().Name() == "RawMessage"
}

func rawFieldCredit(pass *analysis.Pass, files []*ast.File) map[string]bool {
	credit := map[string]bool{}
	for _, f := range files {
		dropped := discardedCalls(f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 1 || dropped[call] {
				return true
			}
			fn, ok := astx.CalleeFunc(pass, call.Fun)
			if !ok || fn.Name() != "CheckObjectKeys" {
				return true
			}
			sel, ok := call.Args[0].(*ast.SelectorExpr)
			if !ok {
				return true
			}
			base := pass.TypesInfo.TypeOf(sel.X)
			if base == nil {
				return true
			}
			if p, ok := base.(*types.Pointer); ok {
				base = p.Elem()
			}
			named, ok := types.Unalias(base).(*types.Named)
			if !ok {
				return true
			}
			credit[named.Obj().Name()+"."+sel.Sel.Name] = true
			return true
		})
	}
	return credit
}

func discardedCalls(f *ast.File) map[*ast.CallExpr]bool {
	out := map[*ast.CallExpr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ExprStmt:
			if c, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
				out[c] = true
			}
		case *ast.GoStmt:
			out[s.Call] = true
		case *ast.DeferStmt:
			out[s.Call] = true
		case *ast.AssignStmt:
			if len(s.Rhs) != 1 {
				return true
			}
			c, ok := ast.Unparen(s.Rhs[0]).(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, l := range s.Lhs {
				if id, ok := l.(*ast.Ident); !ok || id.Name != "_" {
					return true
				}
			}
			out[c] = true
		}
		return true
	})
	return out
}

func strictDecodeDst(pass *analysis.Pass, call *ast.CallExpr) (ast.Expr, bool) {
	if len(call.Args) < 2 {
		return nil, false
	}
	fn, ok := astx.CalleeFunc(pass, call.Fun)
	if !ok || (fn.Name() != "UnmarshalStrict" && fn.Name() != "DecodeStrict") {
		return nil, false
	}
	if len(call.Args) == 2 {
		return call.Args[1], true
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || !sig.Variadic() || sig.Params().Len() != 3 {
		return nil, false
	}
	return call.Args[1], true
}

func armB(pass *analysis.Pass, files []*ast.File, envelopes map[types.Type]map[string]bool, credit map[string]bool) {
	if len(envelopes) == 0 {
		return
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			dst, lax := laxDecodeDst(pass, call)
			if !lax {
				return true
			}
			sel, ok := call.Args[0].(*ast.SelectorExpr)
			if !ok {
				return true
			}
			base := pass.TypesInfo.TypeOf(sel.X)
			if base == nil {
				return true
			}
			if p, ok := base.(*types.Pointer); ok {
				base = p.Elem()
			}
			named, ok := types.Unalias(base).(*types.Named)
			if !ok {
				return true
			}
			fields, ok := envelopes[named]
			if !ok || !fields[sel.Sel.Name] {
				return true
			}
			if credit[named.Obj().Name()+"."+sel.Sel.Name] {
				return true
			}
			if !compositeDst(pass, dst) {
				return true
			}
			pass.Reportf(call.Pos(), rawMsg, sel.Sel.Name, typeLabel(pass, named))
			return true
		})
	}
}

func compositeDst(pass *analysis.Pass, dst ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(dst)
	if t == nil {
		return false
	}
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	switch t.Underlying().(type) {
	case *types.Interface, *types.Struct, *types.Map, *types.Slice, *types.Array:
		return true
	}
	return false
}

func armC(pass *analysis.Pass, files []*ast.File) {
	callSites := map[*types.Func][]*ast.CallExpr{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fn, ok := astx.CalleeFunc(pass, call.Fun); ok && fn.Pkg() == pass.Pkg {
				callSites[fn] = append(callSites[fn], call)
			}
			return true
		})
	}
	for _, f := range files {
		dropped := discardedCalls(f)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			checks := map[types.Object]token.Pos{}
			covered := map[types.Object]bool{}
			unmarshals := map[types.Object][]ast.Expr{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fn, ok := astx.CalleeFunc(pass, call.Fun)
				if !ok {
					return true
				}
				switch fn.Name() {
				case "CheckTopLevelKeys", "CheckObjectKeys":
					if len(call.Args) < 1 {
						return true
					}
					id, ok := call.Args[0].(*ast.Ident)
					if !ok {
						return true
					}
					obj := pass.TypesInfo.ObjectOf(id)
					if obj == nil {
						return true
					}
					if fn.Name() == "CheckTopLevelKeys" {
						checks[obj] = call.Pos()
					} else if !dropped[call] {
						covered[obj] = true
					}
				case "Unmarshal":
					dst, lax := laxDecodeDst(pass, call)
					if !lax || len(call.Args) < 1 {
						return true
					}
					if fn := laxUnmarshalFunc(pass, call); fn == nil {
						return true
					}
					id, ok := call.Args[0].(*ast.Ident)
					if !ok {
						return true
					}
					obj := pass.TypesInfo.ObjectOf(id)
					if obj == nil {
						return true
					}
					unmarshals[obj] = append(unmarshals[obj], dst)
				}
				return true
			})
			for obj, dsts := range unmarshals {
				checkPos, checked := checks[obj]
				if !checked || covered[obj] {
					continue
				}
				for _, dst := range dsts {
					if nestedDestination(pass, dst, callSites) {
						pass.Reportf(checkPos, topMsg, obj.Name(), fd.Name.Name)
						break
					}
				}
			}
		}
	}
}

func laxUnmarshalFunc(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "encoding/json" || fn.Name() != "Unmarshal" {
		return nil
	}
	return fn
}

func nestedDestination(pass *analysis.Pass, dst ast.Expr, callSites map[*types.Func][]*ast.CallExpr) bool {
	if t := pass.TypesInfo.TypeOf(dst); t != nil {
		if nestedType(pass, t) {
			return true
		}
	}
	id, ok := dst.(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return false
	}
	for fn, sites := range callSites {
		if fn.Name() == "" || fn.Pkg() != pass.Pkg {
			continue
		}
		idx := -1
		params := fn.Signature().Params()
		for j := range params.Len() {
			if params.At(j) == obj {
				idx = j
			}
		}
		if idx < 0 {
			continue
		}
		for _, site := range sites {
			if idx < len(site.Args) {
				if t := pass.TypesInfo.TypeOf(site.Args[idx]); t != nil && nestedType(pass, t) {
					return true
				}
			}
		}
	}
	return false
}

func nestedType(pass *analysis.Pass, t types.Type) bool {
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	if isRawMessage(t) {
		return true
	}
	s, ok := types.Unalias(t).Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range s.NumFields() {
		ft := s.Field(i).Type()
		for {
			p, ok := ft.(*types.Pointer)
			if !ok {
				break
			}
			ft = p.Elem()
		}
		switch u := ft.Underlying().(type) {
		case *types.Interface, *types.Struct, *types.Map, *types.Slice, *types.Array:
			if _, isStruct := u.(*types.Struct); isStruct && implementsUnmarshaler(ft) {
				continue
			}
			if isRawMessage(ft) {
				return true
			}
			if sl, ok := u.(*types.Slice); ok && !compositeElem(pass, sl.Elem()) {
				continue
			}
			if ar, ok := u.(*types.Array); ok && !compositeElem(pass, ar.Elem()) {
				continue
			}
			return true
		}
	}
	return false
}

func compositeElem(pass *analysis.Pass, t types.Type) bool {
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	switch t.Underlying().(type) {
	case *types.Interface, *types.Struct, *types.Map:
		return true
	case *types.Slice, *types.Array:
		return compositeElem(pass, t.Underlying())
	}
	return false
}

func implementsUnmarshaler(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil {
		return false
	}
	ms := types.NewMethodSet(types.NewPointer(named))
	for i := range ms.Len() {
		m := ms.At(i).Obj()
		if m.Name() != "UnmarshalJSON" {
			continue
		}
		sig, ok := m.Type().(*types.Signature)
		if !ok {
			continue
		}
		if sig.Params().Len() == 1 && sig.Results().Len() == 1 &&
			sig.Params().At(0).Type().String() == "[]byte" &&
			sig.Results().At(0).Type().String() == "error" {
			return true
		}
	}
	return false
}

func moduleIndex(pass *analysis.Pass, files []*ast.File) *strictIndex {
	if len(files) == 0 {
		return nil
	}
	first := pass.Fset.Position(files[0].Pos()).Filename
	if strings.Contains(first, "/testdata/") {
		return nil
	}
	root, modPath, ok := moduleRoot(filepath.Dir(first))
	if !ok {
		return nil
	}
	if cached, ok := indexOnce.Load(root); ok {
		return cached.(*strictIndex)
	}
	idx := buildIndex(root, modPath)
	actual, _ := indexOnce.LoadOrStore(root, idx)
	return actual.(*strictIndex)
}

func moduleRoot(dir string) (root, modPath string, ok bool) {
	var data []byte
	root, ok, _ = ancestor.Find(dir, func(candidate string) (bool, error) {
		var err error
		data, err = os.ReadFile(filepath.Join(candidate, "go.mod"))
		return err == nil, nil
	})
	if !ok {
		return "", "", false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if rest, found := strings.CutPrefix(strings.TrimSpace(line), "module "); found {
			return root, strings.TrimSpace(rest), true
		}
	}
	return root, "", true
}

func buildIndex(root, modPath string) *strictIndex {
	idx := &strictIndex{strict: map[string]string{}}
	sourcewalk.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if path != root {
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || !strictKeyword(data) {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, data, 0)
		if perr != nil {
			return nil
		}
		collectStrictCalls(f, dirImportPath(root, modPath, filepath.Dir(path)), idx)
		return nil
	})
	return idx
}

func strictKeyword(data []byte) bool {
	return bytes.Contains(data, []byte("UnmarshalStrict")) || bytes.Contains(data, []byte("DecodeStrict"))
}

func dirImportPath(root, modPath, dir string) string {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." {
		return modPath
	}
	return modPath + "/" + filepath.ToSlash(rel)
}

func collectStrictCalls(f *ast.File, ownPath string, idx *strictIndex) {
	imports := map[string]string{}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		} else {
			parts := strings.Split(path, "/")
			name = parts[len(parts)-1]
		}
		if name != "_" && name != "." {
			imports[name] = path
		}
	}
	types_ := map[string]string{}
	record := func(names []*ast.Ident, typ ast.Expr) {
		if typ == nil {
			return
		}
		q := qualifyTypeExpr(typ, imports)
		for _, name := range names {
			if q == "" {
				delete(types_, name.Name)
			} else {
				types_[name.Name] = q
			}
		}
	}
	var stack []ast.Node
	var saved []map[string]string
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			if _, ok := stack[len(stack)-1].(*ast.FuncLit); ok {
				types_ = saved[len(saved)-1]
				saved = saved[:len(saved)-1]
			}
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch v := n.(type) {
		case *ast.FuncDecl:
			clear(types_)
			if v.Type != nil {
				for _, field := range v.Type.Params.List {
					record(field.Names, field.Type)
				}
				if v.Type.Results != nil {
					for _, field := range v.Type.Results.List {
						record(field.Names, field.Type)
					}
				}
			}
		case *ast.FuncLit:
			saved = append(saved, types_)
			types_ = maps.Clone(types_)
			if v.Type != nil {
				for _, field := range v.Type.Params.List {
					record(field.Names, field.Type)
				}
			}
		case *ast.GenDecl:
			for _, spec := range v.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if vs.Type != nil {
					record(vs.Names, vs.Type)
				} else if len(vs.Values) == 1 {
					if lit, ok := vs.Values[0].(*ast.CompositeLit); ok && lit.Type != nil {
						record(vs.Names, lit.Type)
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range v.Lhs {
				if i >= len(v.Rhs) {
					break
				}
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				lit, ok := v.Rhs[i].(*ast.CompositeLit)
				if !ok || lit.Type == nil {
					continue
				}
				record([]*ast.Ident{id}, lit.Type)
			}
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "UnmarshalStrict" && sel.Sel.Name != "DecodeStrict") {
				return true
			}
			if len(v.Args) != 2 && (sel.Sel.Name != "UnmarshalStrict" || len(v.Args) < 2) {
				return true
			}
			dst := v.Args[1]
			if u, ok := dst.(*ast.UnaryExpr); ok && u.Op == token.AND {
				dst = u.X
			}
			id, ok := dst.(*ast.Ident)
			if !ok {
				return true
			}
			if q, ok := types_[id.Name]; ok && q != "" {
				if _, exists := idx.strict[q]; !exists {
					idx.strict[q] = ownPath
				}
			}
		}
		return true
	})
}

func qualifyTypeExpr(e ast.Expr, imports map[string]string) string {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkgID, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	path, ok := imports[pkgID.Name]
	if !ok {
		return ""
	}
	return path + "." + sel.Sel.Name
}

func laxDecodeDst(pass *analysis.Pass, call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func); ok && len(call.Args) == 2 {
		if fn.Pkg() != nil && fn.Pkg().Path() == "encoding/json" && fn.Name() == "Unmarshal" {
			return call.Args[1], true
		}
		return nil, false
	}
	if sel.Sel.Name != "Decode" || len(call.Args) != 1 {
		return nil, false
	}
	recv, ok := pass.TypesInfo.Types[sel.X]
	if !ok || recv.Type == nil {
		return nil, false
	}
	if p, ok := recv.Type.(*types.Pointer); ok {
		if named, ok := p.Elem().(*types.Named); ok && named.Obj().Pkg() != nil &&
			named.Obj().Pkg().Path() == "encoding/json" && named.Obj().Name() == "Decoder" {
			return call.Args[0], true
		}
	}
	return nil, false
}

func dstType(pass *analysis.Pass, arg ast.Expr) (types.Type, bool) {
	t := pass.TypesInfo.TypeOf(arg)
	if t == nil {
		return nil, false
	}
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	switch t.(type) {
	case *types.Interface, *types.TypeParam:
		return nil, false
	}
	if _, ok := t.Underlying().(*types.Interface); ok {
		return nil, false
	}
	return t, true
}

func typeLabel(pass *analysis.Pass, t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string {
		if p == pass.Pkg {
			return ""
		}
		return p.Name()
	})
}
