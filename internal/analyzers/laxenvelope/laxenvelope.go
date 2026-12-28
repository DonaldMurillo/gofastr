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

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

var Analyzer = &analysis.Analyzer{
	Name:      "laxenvelope",
	Doc:       "forbids decoding a type lax (json.Unmarshal / json.Decoder.Decode) that is decoded strictly (UnmarshalStrict/DecodeStrict) elsewhere — in this package, or in any package of the module; plus the RawMessage one-level-down and CheckTopLevelKeys one-level-short shapes",
	Run:       run,
	FactTypes: []analysis.Fact{(*strictTypesFact)(nil)},
}

const (
	laxMsg          = "lax decode of %s, which this package also decodes strictly elsewhere: stdlib json keeps the last duplicate key and folds key case, so a first-occurrence parser reads a different request than this dispatcher runs — decode this site through the strict helper too"
	crossLaxMsg     = "lax decode of %s, which %s also decodes strictly (UnmarshalStrict/DecodeStrict): the no-ambiguity contract belongs to the type, not the package that happens to decode strictly — decode this site through the strict helper too"
	crossLaxManyMsg = "lax decode into %d types that other packages of this module decode strictly (UnmarshalStrict/DecodeStrict), starting with %s from %s: the no-ambiguity contract belongs to each type — decode this site through the strict helper too"
	rawMsg          = "lax decode of %s, a json.RawMessage field of %s, which this package decodes strictly as an envelope: the strict walk stopped at the envelope, so stdlib's last-key-wins runs on the payload one level down — walk these keys too (handler.CheckObjectKeys) or decode through the strict helper"
	topMsg          = "json.Unmarshal of %s after only handler.CheckTopLevelKeys in %s: the walk stopped one level short — the destination (or a call site's destination, via the any parameter) has nested objects whose duplicate and case-folded keys resolve last-wins; use handler.CheckObjectKeys, which walks every depth"
)

type strictTypesFact struct{ Types []string }

func (strictTypesFact) AFact()            {}
func (f *strictTypesFact) String() string { return "strict(" + strings.Join(f.Types, ", ") + ")" }

var indexOnce sync.Map

type strictIndex struct {
	strict map[string]string
}

type strictEntry struct {
	qualified string
	typ       types.Type
}

type closureEntry struct {
	types []types.Type
}

func run(pass *analysis.Pass) (any, error) {
	files := astx.ProdFiles(pass)
	strict := strictTypes(pass, files)
	cross := importCrossStrict(pass)
	exportStrictFact(pass, strict)
	litDecodes := closureLaxDecodes(pass, files)
	if hasUnresolvedCandidates(pass, files, strict, cross, litDecodes) {
		mergeModuleIndex(pass, files, cross)
	}
	reportLaxDecodes(pass, files, strict, cross, litDecodes)
	armB(pass, files, envelopeTypes(strict), rawFieldCredit(pass, files))
	armC(pass, files)
	return nil, nil
}

func importCrossStrict(pass *analysis.Pass) map[string]string {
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
	return cross
}

func exportStrictFact(pass *analysis.Pass, strict map[types.Type]bool) {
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

func mergeModuleIndex(pass *analysis.Pass, files []*ast.File, cross map[string]string) {
	idx := moduleIndex(pass, files)
	if idx == nil {
		return
	}
	for q, pkg := range idx.strict {
		if _, ok := cross[q]; !ok {
			cross[q] = pkg
		}
	}
}

func reportLaxDecodes(pass *analysis.Pass, files []*ast.File, strict map[types.Type]bool, cross map[string]string, litDecodes map[token.Pos]*closureEntry) {
	reported := map[token.Pos]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				reportOneLaxDecode(pass, call, strict, cross, litDecodes, reported)
			}
			return true
		})
	}
}

func reportOneLaxDecode(pass *analysis.Pass, call *ast.CallExpr, strict map[types.Type]bool, cross map[string]string, litDecodes map[token.Pos]*closureEntry, reported map[token.Pos]bool) {
	dst, lax := laxDecodeDst(pass, call)
	if !lax {
		return
	}
	if t, ok := dstType(pass, dst); ok {
		reportDirectLax(pass, call.Pos(), t, strict, cross, reported)
		return
	}
	if entry := litDecodes[call.Pos()]; entry != nil {
		if hits := collectStrictHits(pass, entry.types, strict, cross); len(hits) > 0 {
			reportCross(pass, call.Pos(), hits)
			reported[call.Pos()] = true
		}
	}
}

func reportDirectLax(pass *analysis.Pass, pos token.Pos, t types.Type, strict map[types.Type]bool, cross map[string]string, reported map[token.Pos]bool) {
	if strict[t] {
		if !reported[pos] {
			reported[pos] = true
			pass.Reportf(pos, laxMsg, typeLabel(pass, t))
		}
		return
	}
	if q, ok := qualifiedName(t, pass.Pkg); ok {
		if srcPkg, isCross := cross[q]; isCross {
			reportCross(pass, pos, []strictEntry{{srcPkg, t}})
			reported[pos] = true
		}
	}
}

func collectStrictHits(pass *analysis.Pass, ts []types.Type, strict map[types.Type]bool, cross map[string]string) []strictEntry {
	var hits []strictEntry
	for _, t := range ts {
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
	return hits
}

func hasUnresolvedCandidates(pass *analysis.Pass, files []*ast.File, strict map[types.Type]bool, cross map[string]string, litDecodes map[token.Pos]*closureEntry) bool {
	if len(files) == 0 {
		return false
	}
	_, modPath, _ := moduleRoot(filepath.Dir(pass.Fset.Position(files[0].Pos()).Filename))
	unresolved := func(t types.Type) bool {
		if strict[t] || modPath == "" {
			return false
		}
		q, ok := qualifiedName(t, pass.Pkg)
		return ok && (q == modPath || strings.HasPrefix(q, modPath+"/")) && cross[q] == ""
	}
	for _, f := range files {
		if fileHasUnresolved(pass, f, unresolved, litDecodes) {
			return true
		}
	}
	return false
}

func fileHasUnresolved(pass *analysis.Pass, f *ast.File, unresolved func(types.Type) bool, litDecodes map[token.Pos]*closureEntry) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if found || !ok {
			return !found
		}
		dst, lax := laxDecodeDst(pass, call)
		if !lax {
			return true
		}
		if t, ok := dstType(pass, dst); ok {
			found = unresolved(t)
		} else if entry := litDecodes[call.Pos()]; entry != nil {
			found = slices.ContainsFunc(entry.types, unresolved)
		}
		return !found
	})
	return found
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

func qualifiedName(t types.Type, self *types.Package) (string, bool) {
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil || named.Obj().Pkg() == self {
		return "", false
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name(), true
}

func closureLaxDecodes(pass *analysis.Pass, files []*ast.File) map[token.Pos]*closureEntry {
	out := map[token.Pos]*closureEntry{}
	for _, f := range files {
		for v, lit := range collectBoundFuncLits(pass, f) {
			decodeArg := closureDecodeArgs(pass, lit)
			if len(decodeArg) == 0 {
				continue
			}
			entry := collectClosureCallTypes(pass, f, v, decodeArg)
			if len(entry.types) > 0 {
				for pos := range decodeArg {
					out[pos] = entry
				}
			}
		}
	}
	return out
}

func collectBoundFuncLits(pass *analysis.Pass, f *ast.File) map[*types.Var]*ast.FuncLit {
	lits := map[*types.Var]*ast.FuncLit{}
	ast.Inspect(f, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		id, ok1 := assign.Lhs[0].(*ast.Ident)
		lit, ok2 := assign.Rhs[0].(*ast.FuncLit)
		if ok1 && ok2 {
			if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
				lits[v] = lit
			}
		}
		return true
	})
	return lits
}

func closureDecodeArgs(pass *analysis.Pass, lit *ast.FuncLit) map[token.Pos]int {
	params := astx.ParamIndexes(pass, lit.Type)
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
		if id, ok := dst.(*ast.Ident); ok {
			if idx, ok := params[pass.TypesInfo.ObjectOf(id)]; ok {
				decodeArg[call.Pos()] = idx
			}
		}
		return true
	})
	return decodeArg
}

func collectClosureCallTypes(pass *analysis.Pass, f *ast.File, v *types.Var, decodeArg map[token.Pos]int) *closureEntry {
	entry := &closureEntry{}
	seen := map[types.Type]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || pass.TypesInfo.ObjectOf(id) != v {
			return true
		}
		for _, idx := range decodeArg {
			if idx < len(call.Args) {
				if t, ok := dstType(pass, call.Args[idx]); ok && !seen[t] {
					seen[t] = true
					entry.types = append(entry.types, t)
				}
			}
		}
		return true
	})
	return entry
}

func strictTypes(pass *analysis.Pass, files []*ast.File) map[types.Type]bool {
	strict := map[types.Type]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if dst, ok := strictDecodeDst(pass, call); ok {
					if t, ok := dstType(pass, dst); ok {
						strict[t] = true
					}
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
		return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "encoding/json" && obj.Name() == "RawMessage"
	}
	return astx.IsNamed(types.Unalias(t), "encoding/json", "RawMessage")
}

func rawFieldCredit(pass *analysis.Pass, files []*ast.File) map[string]bool {
	credit := map[string]bool{}
	for _, f := range files {
		dropped := astx.DiscardedCalls(f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 1 || dropped[call] {
				return true
			}
			if fn := astx.Callee(pass, call.Fun); fn == nil || fn.Name() != "CheckObjectKeys" {
				return true
			}
			if named, field, ok := selectorNamedField(pass, call.Args[0]); ok {
				credit[named.Obj().Name()+"."+field] = true
			}
			return true
		})
	}
	return credit
}

func selectorNamedField(pass *analysis.Pass, e ast.Expr) (*types.Named, string, bool) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	named, ok := types.Unalias(astx.DerefAll(pass.TypesInfo.TypeOf(sel.X))).(*types.Named)
	return named, sel.Sel.Name, ok
}

func strictDecodeDst(pass *analysis.Pass, call *ast.CallExpr) (ast.Expr, bool) {
	if len(call.Args) < 2 {
		return nil, false
	}
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || (fn.Name() != "UnmarshalStrict" && fn.Name() != "DecodeStrict") {
		return nil, false
	}
	if len(call.Args) == 2 {
		return call.Args[1], true
	}
	sig := fn.Signature()
	if !sig.Variadic() || sig.Params().Len() != 3 {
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
			if call, ok := n.(*ast.CallExpr); ok {
				checkArmBCall(pass, call, envelopes, credit)
			}
			return true
		})
	}
}

func checkArmBCall(pass *analysis.Pass, call *ast.CallExpr, envelopes map[types.Type]map[string]bool, credit map[string]bool) {
	if len(call.Args) != 2 {
		return
	}
	dst, lax := laxDecodeDst(pass, call)
	if !lax {
		return
	}
	named, field, ok := selectorNamedField(pass, call.Args[0])
	if !ok || !envelopes[named][field] || credit[named.Obj().Name()+"."+field] {
		return
	}
	if compositeDst(pass, dst) {
		pass.Reportf(call.Pos(), rawMsg, field, typeLabel(pass, named))
	}
}

func compositeDst(pass *analysis.Pass, dst ast.Expr) bool {
	t := astx.DerefAll(pass.TypesInfo.TypeOf(dst))
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Interface, *types.Struct, *types.Map, *types.Slice, *types.Array:
		return true
	}
	return false
}

func armC(pass *analysis.Pass, files []*ast.File) {
	callSites := collectPkgCallSites(pass, files)
	for _, f := range files {
		dropped := astx.DiscardedCalls(f)
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				checkArmCFunc(pass, fd, dropped, callSites)
			}
		}
	}
}

func collectPkgCallSites(pass *analysis.Pass, files []*ast.File) map[*types.Func][]*ast.CallExpr {
	callSites := map[*types.Func][]*ast.CallExpr{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if fn := astx.Callee(pass, call.Fun); fn != nil && fn.Pkg() == pass.Pkg {
					callSites[fn] = append(callSites[fn], call)
				}
			}
			return true
		})
	}
	return callSites
}

func checkArmCFunc(pass *analysis.Pass, fd *ast.FuncDecl, dropped map[*ast.CallExpr]bool, callSites map[*types.Func][]*ast.CallExpr) {
	checks := map[types.Object]token.Pos{}
	covered := map[types.Object]bool{}
	unmarshals := map[types.Object][]ast.Expr{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			recordArmCCall(pass, call, dropped, checks, covered, unmarshals)
		}
		return true
	})
	for obj, dsts := range unmarshals {
		checkPos, checked := checks[obj]
		if !checked || covered[obj] {
			continue
		}
		if slices.ContainsFunc(dsts, func(dst ast.Expr) bool { return nestedDestination(pass, dst, callSites) }) {
			pass.Reportf(checkPos, topMsg, obj.Name(), fd.Name.Name)
		}
	}
}

func recordArmCCall(pass *analysis.Pass, call *ast.CallExpr, dropped map[*ast.CallExpr]bool, checks map[types.Object]token.Pos, covered map[types.Object]bool, unmarshals map[types.Object][]ast.Expr) {
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || len(call.Args) < 1 {
		return
	}
	id, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return
	}
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return
	}
	switch fn.Name() {
	case "CheckTopLevelKeys":
		checks[obj] = call.Pos()
	case "CheckObjectKeys":
		if !dropped[call] {
			covered[obj] = true
		}
	case "Unmarshal":
		if dst, lax := laxDecodeDst(pass, call); lax && fn.Pkg() != nil && fn.Pkg().Path() == "encoding/json" {
			unmarshals[obj] = append(unmarshals[obj], dst)
		}
	}
}

func nestedDestination(pass *analysis.Pass, dst ast.Expr, callSites map[*types.Func][]*ast.CallExpr) bool {
	if t := pass.TypesInfo.TypeOf(dst); t != nil && nestedType(t) {
		return true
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
		if paramReceivesNested(pass, fn, sites, obj) {
			return true
		}
	}
	return false
}

func paramReceivesNested(pass *analysis.Pass, fn *types.Func, sites []*ast.CallExpr, obj types.Object) bool {
	if fn.Name() == "" || fn.Pkg() != pass.Pkg {
		return false
	}
	idx := paramPos(fn.Signature().Params(), obj)
	if idx < 0 {
		return false
	}
	for _, site := range sites {
		if idx < len(site.Args) {
			if t := pass.TypesInfo.TypeOf(site.Args[idx]); t != nil && nestedType(t) {
				return true
			}
		}
	}
	return false
}

func paramPos(params *types.Tuple, obj types.Object) int {
	for j := range params.Len() {
		if params.At(j) == obj {
			return j
		}
	}
	return -1
}

func nestedType(t types.Type) bool {
	t = astx.DerefAll(t)
	if isRawMessage(t) {
		return true
	}
	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range s.NumFields() {
		if fieldIsNested(s.Field(i).Type()) {
			return true
		}
	}
	return false
}

func fieldIsNested(ft types.Type) bool {
	ft = astx.DerefAll(ft)
	if isRawMessage(ft) {
		return true
	}
	switch u := ft.Underlying().(type) {
	case *types.Struct:
		return !implementsUnmarshaler(ft)
	case *types.Interface, *types.Map:
		return true
	case *types.Slice:
		return compositeElem(u.Elem())
	case *types.Array:
		return compositeElem(u.Elem())
	}
	return false
}

func compositeElem(t types.Type) bool {
	t = astx.DerefAll(t)
	switch u := t.Underlying().(type) {
	case *types.Interface, *types.Struct, *types.Map:
		return true
	case *types.Slice:
		return compositeElem(u.Elem())
	case *types.Array:
		return compositeElem(u.Elem())
	}
	return false
}

func implementsUnmarshaler(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil {
		return false
	}
	sel := types.NewMethodSet(types.NewPointer(named)).Lookup(nil, "UnmarshalJSON")
	if sel == nil {
		return false
	}
	sig, ok := sel.Obj().Type().(*types.Signature)
	return ok && sig.Params().Len() == 1 && sig.Results().Len() == 1 &&
		sig.Params().At(0).Type().String() == "[]byte" &&
		sig.Results().At(0).Type().String() == "error"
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
			return indexDirAction(root, path, d.Name())
		}
		indexFile(root, modPath, path, idx)
		return nil
	})
	return idx
}

func indexDirAction(root, path, name string) error {
	if path == root {
		return nil
	}
	if name == "testdata" {
		return fs.SkipDir
	}
	if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
		return fs.SkipDir
	}
	return nil
}

func indexFile(root, modPath, path string, idx *strictIndex) {
	if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || !strictKeyword(data) {
		return
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		return
	}
	collectStrictCalls(f, dirImportPath(root, modPath, filepath.Dir(path)), idx)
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

type strictCollector struct {
	imports map[string]string
	ownPath string
	idx     *strictIndex
	types_  map[string]string
	stack   []ast.Node
	saved   []map[string]string
}

func collectStrictCalls(f *ast.File, ownPath string, idx *strictIndex) {
	sc := &strictCollector{
		imports: fileImportMap(f),
		ownPath: ownPath,
		idx:     idx,
		types_:  map[string]string{},
	}
	ast.Inspect(f, sc.visit)
}

func fileImportMap(f *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := importLocalName(spec, path)
		if name != "_" && name != "." {
			imports[name] = path
		}
	}
	return imports
}

func importLocalName(spec *ast.ImportSpec, path string) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	parts := strings.Split(path, "/")
	return parts[len(parts)-1]
}

func (sc *strictCollector) record(names []*ast.Ident, typ ast.Expr) {
	if typ == nil {
		return
	}
	q := qualifyTypeExpr(typ, sc.imports)
	for _, name := range names {
		if q == "" {
			delete(sc.types_, name.Name)
		} else {
			sc.types_[name.Name] = q
		}
	}
}

func (sc *strictCollector) recordFields(fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		sc.record(field.Names, field.Type)
	}
}

func (sc *strictCollector) visit(n ast.Node) bool {
	if n == nil {
		sc.pop()
		return true
	}
	sc.stack = append(sc.stack, n)
	switch v := n.(type) {
	case *ast.FuncDecl:
		clear(sc.types_)
		if v.Type != nil {
			sc.recordFields(v.Type.Params)
			sc.recordFields(v.Type.Results)
		}
	case *ast.FuncLit:
		sc.saved = append(sc.saved, sc.types_)
		sc.types_ = maps.Clone(sc.types_)
		if v.Type != nil {
			sc.recordFields(v.Type.Params)
		}
	case *ast.GenDecl:
		sc.visitGenDecl(v)
	case *ast.AssignStmt:
		sc.visitAssign(v)
	case *ast.CallExpr:
		sc.visitCall(v)
	}
	return true
}

func (sc *strictCollector) pop() {
	if _, ok := sc.stack[len(sc.stack)-1].(*ast.FuncLit); ok {
		sc.types_ = sc.saved[len(sc.saved)-1]
		sc.saved = sc.saved[:len(sc.saved)-1]
	}
	sc.stack = sc.stack[:len(sc.stack)-1]
}

func (sc *strictCollector) visitGenDecl(v *ast.GenDecl) {
	for _, spec := range v.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if vs.Type != nil {
			sc.record(vs.Names, vs.Type)
		} else if len(vs.Values) == 1 {
			if lit, ok := vs.Values[0].(*ast.CompositeLit); ok && lit.Type != nil {
				sc.record(vs.Names, lit.Type)
			}
		}
	}
}

func (sc *strictCollector) visitAssign(v *ast.AssignStmt) {
	for i, lhs := range v.Lhs {
		if i >= len(v.Rhs) {
			break
		}
		id, ok1 := lhs.(*ast.Ident)
		lit, ok2 := v.Rhs[i].(*ast.CompositeLit)
		if ok1 && ok2 && lit.Type != nil {
			sc.record([]*ast.Ident{id}, lit.Type)
		}
	}
}

func (sc *strictCollector) visitCall(v *ast.CallExpr) {
	sel, ok := v.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "UnmarshalStrict" && sel.Sel.Name != "DecodeStrict") {
		return
	}
	if len(v.Args) != 2 && (sel.Sel.Name != "UnmarshalStrict" || len(v.Args) < 2) {
		return
	}
	dst := v.Args[1]
	if u, ok := dst.(*ast.UnaryExpr); ok && u.Op == token.AND {
		dst = u.X
	}
	id, ok := dst.(*ast.Ident)
	if !ok {
		return
	}
	if q := sc.types_[id.Name]; q != "" {
		if _, exists := sc.idx.strict[q]; !exists {
			sc.idx.strict[q] = sc.ownPath
		}
	}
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
	if path, ok := imports[pkgID.Name]; ok {
		return path + "." + sel.Sel.Name
	}
	return ""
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
	if sel.Sel.Name == "Decode" && len(call.Args) == 1 && astx.IsNamedDeref(pass.TypesInfo.TypeOf(sel.X), "encoding/json", "Decoder") {
		return call.Args[0], true
	}
	return nil, false
}

func dstType(pass *analysis.Pass, arg ast.Expr) (types.Type, bool) {
	t := astx.DerefAll(pass.TypesInfo.TypeOf(arg))
	if t == nil {
		return nil, false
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
