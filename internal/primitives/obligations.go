package primitives

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	ObligExtraTests = "extra_tests"
	ObligCoChange   = "co_change"
	ObligRunGen     = "run_gen"
	ObligManualGate = "manual_gate"

	TriggerAnyCode     = "any_code_changed"
	TriggerExportedAPI = "exported_api_changed"
	TriggerStructField = "struct_field_changed"

	SurfaceVisualBrowser = "visual_browser"
	SurfaceCrossOS       = "cross_os"
	SurfaceHardware      = "hardware"
)

// Obligation is a typed, executable on-change obligation declared on a primitive.
type Obligation struct {
	Kind        string
	When        string
	Targets     []Ref
	Command     string
	VerifiedBy  Ref
	Surface     string
	Instruction string
	Why         string
	Line        int
}

// ObligationViolation reports a co_change obligation whose trigger fired while
// none of its targets changed in the diff.
type ObligationViolation struct {
	Primitive string   `json:"primitive"`
	Kind      string   `json:"kind"`
	When      string   `json:"when"`
	Targets   []string `json:"targets"`
	Why       string   `json:"why"`
	TriggerBy []string `json:"triggered_by"`
}

// ManualGateNotice reports a subjective manual/visual/cross-OS gate for a
// changed primitive.
type ManualGateNotice struct {
	Primitive   string `json:"primitive"`
	Surface     string `json:"surface"`
	Instruction string `json:"instruction"`
}

func (l *linter) lintObligations(p *Primitive) {
	for _, ob := range p.Obligations {
		switch ob.Kind {
		case ObligExtraTests:
			l.lintExtraTestsOblig(ob)
		case ObligCoChange:
			l.lintCoChangeOblig(ob)
		case ObligRunGen:
			l.lintRunGenOblig(ob)
		case ObligManualGate:
			l.lintManualGateOblig(ob)
		default:
			l.errf(ob.Line, "obligation kind %q must be extra_tests, co_change, run_gen, or manual_gate", ob.Kind)
		}
	}
}

func (l *linter) lintExtraTestsOblig(ob Obligation) {
	if ob.Command != "" {
		for _, ref := range ob.Targets {
			files, err := l.expand(ref.Value)
			if err != nil {
				l.errf(ref.Line, "extra_tests target %q could not be read: %v", ref.Value, err)
			} else if len(files) == 0 {
				l.errf(ref.Line, "extra_tests target %q matches no file", ref.Value)
			}
		}
		return
	}
	if len(ob.Targets) == 0 {
		l.errf(ob.Line, "extra_tests obligation requires at least one target directory or command")
	}
	for _, ref := range ob.Targets {
		dir := strings.TrimSuffix(ref.Value, "/")
		if _, _, err := resolveGoPackage(l.c.fsys, dir); err != nil && !hasGoTestFiles(l.c.fsys, dir) {
			l.errf(ref.Line, "extra_tests target %v", err)
		}
	}
}

func hasGoTestFiles(fsys fs.FS, entry string) bool {
	if strings.ContainsAny(entry, "*?[]") {
		return false
	}
	files, err := fs.ReadDir(fsys, path.Clean(entry))
	if err != nil {
		return false
	}
	for _, f := range files {
		base := f.Name()
		if !f.IsDir() && strings.HasSuffix(base, "_test.go") && !strings.HasPrefix(base, ".") && !strings.HasPrefix(base, "_") {
			return true
		}
	}
	return false
}

func (l *linter) lintCoChangeOblig(ob Obligation) {
	if !slices.Contains([]string{TriggerAnyCode, TriggerExportedAPI, TriggerStructField}, ob.When) {
		l.errf(ob.Line, "co_change when %q must be any_code_changed, exported_api_changed, or struct_field_changed", ob.When)
	}
	if len(ob.Targets) == 0 {
		l.errf(ob.Line, "co_change obligation requires at least one target path")
	}
	for _, ref := range ob.Targets {
		files, err := l.expand(ref.Value)
		if err != nil {
			l.errf(ref.Line, "co_change target %q could not be read: %v", ref.Value, err)
		} else if len(files) == 0 {
			l.errf(ref.Line, "co_change target %q matches no file", ref.Value)
		}
	}
}

func (l *linter) lintRunGenOblig(ob Obligation) {
	if ob.Command == "" {
		l.errf(ob.Line, "run_gen obligation requires command")
	}
	if ob.VerifiedBy.Value == "" {
		l.errf(ob.Line, "run_gen obligation requires verified_by (<package dir>.<TestName> or test file)")
		return
	}
	if isNonGoAdapterFile(l.c.languages, ob.VerifiedBy.Value) {
		if !l.isFile(ob.VerifiedBy.Value) {
			l.errf(ob.VerifiedBy.Line, "run_gen verified_by %q is not a file", ob.VerifiedBy.Value)
		} else if !isTestSourcePath(l.c.languages, ob.VerifiedBy.Value) {
			l.errf(ob.VerifiedBy.Line, "run_gen verified_by %q must name a test file", ob.VerifiedBy.Value)
		}
		return
	}
	l.checkGoTestRef(Enforcer{Kind: KindTest, Ref: ob.VerifiedBy.Value, Line: ob.VerifiedBy.Line}, false)
}

func isNonGoAdapterFile(langs []LanguageAdapter, ref string) bool {
	ad := adapterForPath(langs, ref)
	return ad != nil && ad.Name() != "go"
}

func (l *linter) lintManualGateOblig(ob Obligation) {
	if !slices.Contains([]string{SurfaceVisualBrowser, SurfaceCrossOS, SurfaceHardware}, ob.Surface) {
		l.errf(ob.Line, "manual_gate surface %q must be visual_browser, cross_os, or hardware", ob.Surface)
	}
	if ob.Instruction == "" {
		l.errf(ob.Line, "manual_gate obligation requires instruction")
	}
}

// ExtraTestPackages returns repo-relative Go package directories that must be
// vetted and tested in addition to the directly changed packages, collected from
// extra_tests and run_gen.verified_by obligations of changed primitives.
func (c *Registry) ExtraTestPackages(changed []string) []string {
	dirs := map[string]bool{}
	for _, p := range c.changedCodePrimitives(changed) {
		for _, ob := range p.Obligations {
			collectObligTestDirs(c.languages, ob, dirs)
		}
	}
	return slices.Sorted(maps.Keys(dirs))
}

func (c *Registry) extraTestCommands(changed []string) []string {
	cmds := map[string]bool{}
	for _, p := range c.changedCodePrimitives(changed) {
		for _, ob := range p.Obligations {
			if ob.Kind == ObligExtraTests && ob.Command != "" {
				cmds[ob.Command] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(cmds))
}

func collectObligTestDirs(langs []LanguageAdapter, ob Obligation, dirs map[string]bool) {
	if ob.Kind == ObligExtraTests {
		if ob.Command != "" {
			return
		}
		for _, ref := range ob.Targets {
			dirs[path.Clean(strings.TrimSuffix(ref.Value, "/"))] = true
		}
		return
	}
	if ob.Kind == ObligRunGen && ob.VerifiedBy.Value != "" && !isNonGoAdapterFile(langs, ob.VerifiedBy.Value) {
		if i := strings.LastIndex(ob.VerifiedBy.Value, "."); i > 0 {
			dirs[path.Clean(ob.VerifiedBy.Value[:i])] = true
		}
	}
}

// ManualGates returns the subjective manual_gate obligations whose owning
// primitive had non-test code changed.
func (c *Registry) ManualGates(changed []string) []ManualGateNotice {
	var out []ManualGateNotice
	for _, p := range c.changedCodePrimitives(changed) {
		for _, ob := range p.Obligations {
			if ob.Kind == ObligManualGate {
				out = append(out, ManualGateNotice{
					Primitive:   p.ID,
					Surface:     ob.Surface,
					Instruction: ob.Instruction,
				})
			}
		}
	}
	return out
}

// EvaluateCoChange checks every co_change obligation whose owning primitive has
// changed code files, using language-adapter API surface inspection for
// exported_api_changed and struct_field_changed triggers.
func (c *Registry) EvaluateCoChange(changed []string, readBefore, readAfter func(string) ([]byte, error)) []ObligationViolation {
	var violations []ObligationViolation
	for _, p := range c.changedCodePrimitives(changed) {
		owned := ownedChangedCode(c, p, changed)
		for _, ob := range p.Obligations {
			if ob.Kind != ObligCoChange || coChangeSatisfied(ob.Targets, changed) {
				continue
			}
			triggers := matchingTriggerFiles(c.languages, ob.When, owned, readBefore, readAfter)
			if len(triggers) == 0 {
				continue
			}
			violations = append(violations, ObligationViolation{
				Primitive: p.ID,
				Kind:      ob.Kind,
				When:      ob.When,
				Targets:   refValues(ob.Targets),
				Why:       ob.Why,
				TriggerBy: triggers,
			})
		}
	}
	return violations
}

func (c *Registry) changedCodePrimitives(changed []string) []*Primitive {
	seen := map[string]bool{}
	var out []*Primitive
	for _, f := range changed {
		if isTestSourcePath(c.languages, f) {
			continue
		}
		for _, p := range c.Chain(f) {
			if !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b *Primitive) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func ownedChangedCode(c *Registry, p *Primitive, changed []string) []string {
	var out []string
	for _, f := range changed {
		if !isTestSourcePath(c.languages, f) && slices.Contains(c.Chain(f), p) {
			out = append(out, f)
		}
	}
	return out
}

func coChangeSatisfied(targets []Ref, changed []string) bool {
	for _, f := range changed {
		if matchAny(targets, f) {
			return true
		}
	}
	return false
}

func refValues(refs []Ref) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Value
	}
	return out
}

func matchingTriggerFiles(langs []LanguageAdapter, when string, files []string, readBefore, readAfter func(string) ([]byte, error)) []string {
	if when == TriggerAnyCode {
		return files
	}
	var out []string
	for _, f := range files {
		ad := adapterForPath(langs, f)
		if ad == nil {
			continue
		}
		before, err1 := safeReadFile(readBefore, f)
		after, err2 := safeReadFile(readAfter, f)
		if err1 != nil || err2 != nil {
			out = append(out, f)
			continue
		}
		beforeSurf, ok1 := ad.APISurface(when, before)
		afterSurf, ok2 := ad.APISurface(when, after)
		if (ok1 != ok2) || (ok1 && ok2 && beforeSurf != afterSurf) {
			out = append(out, f)
		}
	}
	return out
}

func safeReadFile(fn func(string) ([]byte, error), file string) ([]byte, error) {
	if fn == nil {
		return nil, nil
	}
	data, err := fn(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return data, nil
}

func exportedAPISignature(src []byte) string {
	if len(src) == 0 {
		return ""
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return string(src)
	}
	var items []string
	var nodes []ast.Node
	for _, decl := range f.Decls {
		ls, ns := exportedDeclItems(fset, decl)
		items = append(items, ls...)
		nodes = append(nodes, ns...)
	}
	refLines, refNodes := referencedUnexportedDecls(fset, f, nodes)
	items = append(items, refLines...)
	nodes = append(nodes, refNodes...)
	items = append(items, referencedExportImports(f, nodes)...)
	slices.Sort(items)
	return strings.Join(items, "\n")
}

func exportedDeclItems(fset *token.FileSet, decl ast.Decl) ([]string, []ast.Node) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if !d.Name.IsExported() {
			return nil, nil
		}
		stub := &ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type}
		return []string{"func:" + formatASTNode(fset, stub)}, []ast.Node{stub}
	case *ast.GenDecl:
		return exportedGenDeclItems(fset, d)
	}
	return nil, nil
}

func exportedGenDeclItems(fset *token.FileSet, d *ast.GenDecl) ([]string, []ast.Node) {
	var out []string
	var nodes []ast.Node
	var prevType ast.Expr
	var prevVals []ast.Expr
	for idx, sp := range d.Specs {
		switch s := sp.(type) {
		case *ast.TypeSpec:
			if s.Name.IsExported() {
				out = append(out, exportedTypeSpecLine(fset, s))
				nodes = append(nodes, s)
			}
		case *ast.ValueSpec:
			effType, effVals := effectiveConstSpec(d.Tok, s, prevType, prevVals)
			if d.Tok == token.CONST && len(s.Values) > 0 {
				prevType, prevVals = s.Type, s.Values
			}
			ls, ns := exportedValueSpecItems(fset, d.Tok, idx, s, effType, effVals)
			out = append(out, ls...)
			nodes = append(nodes, ns...)
		}
	}
	return out, nodes
}

func effectiveConstSpec(tok token.Token, s *ast.ValueSpec, prevType ast.Expr, prevVals []ast.Expr) (ast.Expr, []ast.Expr) {
	if tok == token.CONST && len(s.Values) == 0 && s.Type == nil {
		return prevType, prevVals
	}
	return s.Type, s.Values
}

func exportedTypeSpecLine(fset *token.FileSet, s *ast.TypeSpec) string {
	clean := &ast.TypeSpec{Name: s.Name, TypeParams: s.TypeParams, Assign: s.Assign, Type: s.Type}
	return "type:" + formatASTNode(fset, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{clean}})
}

func exportedValueSpecItems(fset *token.FileSet, tok token.Token, specIdx int, s *ast.ValueSpec, effType ast.Expr, effVals []ast.Expr) ([]string, []ast.Node) {
	var out []string
	var nodes []ast.Node
	if effType != nil {
		nodes = append(nodes, effType)
	}
	for i, nm := range s.Names {
		if !nm.IsExported() {
			continue
		}
		val, valNode := exportedValueRHS(fset, tok, specIdx, effType, effVals, i)
		if valNode != nil {
			nodes = append(nodes, valNode)
		}
		out = append(out, fmt.Sprintf("%s:%s:%s%s", tok, nm.Name, formatASTNode(fset, effType), val))
	}
	return out, nodes
}

func exportedValueRHS(fset *token.FileSet, tok token.Token, specIdx int, effType ast.Expr, effVals []ast.Expr, idx int) (string, ast.Node) {
	if idx >= len(effVals) {
		return "", nil
	}
	if tok == token.CONST {
		val := "=" + formatASTNode(fset, effVals[idx])
		if exprUsesIdent(effVals[idx], "iota") {
			val += fmt.Sprintf("@iota:%d", specIdx)
		}
		return val, effVals[idx]
	}
	if tok == token.VAR && effType == nil {
		return "=" + formatASTNode(fset, effVals[idx]), effVals[idx]
	}
	return "", nil
}

func exprUsesIdent(expr ast.Expr, name string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}

type unexportedDecl struct {
	line  string
	nodes []ast.Node
}

func referencedUnexportedDecls(fset *token.FileSet, f *ast.File, seeds []ast.Node) ([]string, []ast.Node) {
	unexported := indexUnexportedDecls(fset, f)
	if len(unexported) == 0 {
		return nil, nil
	}
	var queue []string
	for _, n := range seeds {
		collectDeclIdentRefs(n, unexported, &queue)
	}
	visited := map[string]bool{}
	var out []string
	var nodes []ast.Node
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if visited[name] {
			continue
		}
		visited[name] = true
		decl, ok := unexported[name]
		if !ok {
			continue
		}
		out = append(out, decl.line)
		nodes = append(nodes, decl.nodes...)
		for _, dn := range decl.nodes {
			collectDeclIdentRefs(dn, unexported, &queue)
		}
	}
	return out, nodes
}

func indexUnexportedDecls(fset *token.FileSet, f *ast.File) map[string]unexportedDecl {
	out := map[string]unexportedDecl{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		if gd.Tok == token.TYPE {
			indexUnexportedTypes(fset, gd, out)
		} else if gd.Tok == token.CONST {
			indexUnexportedConsts(fset, gd, out)
		}
	}
	return out
}

func indexUnexportedTypes(fset *token.FileSet, gd *ast.GenDecl, out map[string]unexportedDecl) {
	for _, sp := range gd.Specs {
		ts, ok := sp.(*ast.TypeSpec)
		if !ok || ts.Name.IsExported() {
			continue
		}
		clean := &ast.TypeSpec{Name: ts.Name, TypeParams: ts.TypeParams, Assign: ts.Assign, Type: ts.Type}
		out[ts.Name.Name] = unexportedDecl{
			line:  "ref-type:" + formatASTNode(fset, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{clean}}),
			nodes: []ast.Node{clean},
		}
	}
}

func indexUnexportedConsts(fset *token.FileSet, gd *ast.GenDecl, out map[string]unexportedDecl) {
	var prevType ast.Expr
	var prevVals []ast.Expr
	for idx, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		effType, effVals := effectiveConstSpec(token.CONST, vs, prevType, prevVals)
		if len(vs.Values) > 0 {
			prevType, prevVals = vs.Type, vs.Values
		}
		recordUnexportedConstSpec(fset, idx, vs, effType, effVals, out)
	}
}

func recordUnexportedConstSpec(fset *token.FileSet, specIdx int, vs *ast.ValueSpec, effType ast.Expr, effVals []ast.Expr, out map[string]unexportedDecl) {
	for i, nm := range vs.Names {
		if nm.Name == "_" || nm.IsExported() {
			continue
		}
		val, valNode := exportedValueRHS(fset, token.CONST, specIdx, effType, effVals, i)
		var ns []ast.Node
		if effType != nil {
			ns = append(ns, effType)
		}
		if valNode != nil {
			ns = append(ns, valNode)
		}
		out[nm.Name] = unexportedDecl{
			line:  fmt.Sprintf("ref-const:%s:%s%s", nm.Name, formatASTNode(fset, effType), val),
			nodes: ns,
		}
	}
}

func collectDeclIdentRefs(node ast.Node, unexported map[string]unexportedDecl, out *[]string) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		return visitDeclIdentNode(n, unexported, out)
	})
}

func visitDeclIdentNode(n ast.Node, unexported map[string]unexportedDecl, out *[]string) bool {
	switch x := n.(type) {
	case *ast.Field:
		collectExprDeclRefs(x.Type, unexported, out)
		return false
	case *ast.SelectorExpr:
		collectExprDeclRefs(x.X, unexported, out)
		return false
	case *ast.TypeSpec:
		collectFieldListDeclRefs(x.TypeParams, unexported, out)
		collectExprDeclRefs(x.Type, unexported, out)
		return false
	case *ast.FuncDecl:
		collectFieldListDeclRefs(x.Recv, unexported, out)
		collectExprDeclRefs(x.Type, unexported, out)
		return false
	case *ast.Ident:
		if _, ok := unexported[x.Name]; ok {
			*out = append(*out, x.Name)
		}
	}
	return true
}

func collectExprDeclRefs(e ast.Expr, unexported map[string]unexportedDecl, out *[]string) {
	if e != nil {
		collectDeclIdentRefs(e, unexported, out)
	}
}

func collectFieldListDeclRefs(fl *ast.FieldList, unexported map[string]unexportedDecl, out *[]string) {
	if fl != nil {
		collectDeclIdentRefs(fl, unexported, out)
	}
}

func referencedExportImports(f *ast.File, nodes []ast.Node) []string {
	byName, out := fileImportMap(f)
	for name := range usedSelectorIdents(nodes) {
		if impPath, ok := byName[name]; ok {
			out = append(out, "import:"+name+"="+impPath)
		}
	}
	return out
}

func fileImportMap(f *ast.File) (map[string]string, []string) {
	byName := map[string]string{}
	var dotImports []string
	for _, imp := range f.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if imp.Name == nil {
			byName[defaultImportName(impPath)] = impPath
			continue
		}
		switch imp.Name.Name {
		case "_":
		case ".":
			dotImports = append(dotImports, "import:.="+impPath)
		default:
			byName[imp.Name.Name] = impPath
		}
	}
	return byName, dotImports
}

func usedSelectorIdents(nodes []ast.Node) map[string]bool {
	used := map[string]bool{}
	for _, node := range nodes {
		ast.Inspect(node, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok {
					used[id.Name] = true
				}
			}
			return true
		})
	}
	return used
}

func defaultImportName(impPath string) string {
	base := path.Base(impPath)
	if len(base) >= 2 && base[0] == 'v' {
		if _, err := strconv.Atoi(base[1:]); err == nil {
			parent := path.Dir(impPath)
			if parent != "." && parent != "/" {
				return path.Base(parent)
			}
		}
	}
	return base
}

func structFieldsSignature(src []byte) string {
	if len(src) == 0 {
		return ""
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return string(src)
	}
	var items []string
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, sp := range gd.Specs {
			ts, ok := sp.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			items = append(items, structFieldLines(fset, ts.Name.Name, st)...)
		}
	}
	slices.Sort(items)
	return strings.Join(items, "\n")
}

func structFieldLines(fset *token.FileSet, typeName string, st *ast.StructType) []string {
	var out []string
	for _, fld := range st.Fields.List {
		tstr := formatASTNode(fset, fld.Type)
		tag := ""
		if fld.Tag != nil {
			tag = fld.Tag.Value
		}
		if len(fld.Names) == 0 {
			out = append(out, fmt.Sprintf("%s.<embed>:%s:%s", typeName, tstr, tag))
			continue
		}
		for _, nm := range fld.Names {
			out = append(out, fmt.Sprintf("%s.%s:%s:%s", typeName, nm.Name, tstr, tag))
		}
	}
	return out
}

func formatASTNode(fset *token.FileSet, n ast.Node) string {
	if n == nil {
		return ""
	}
	var buf bytes.Buffer
	_ = format.Node(&buf, fset, n)
	return buf.String()
}
