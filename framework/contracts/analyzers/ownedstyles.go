package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const (
	kitUIImport  = "github.com/DonaldMurillo/gofastr/framework/ui"
	coreAppImprt = "github.com/DonaldMurillo/gofastr/core-ui/app"
)

type ownedSheet struct {
	rel     string // the CSS file, pass-relative
	dir     string // its directory
	name    string // owner name: the file stem
	kind    ownstyle.Kind
	src     string
	sheet   *ownstyle.Stylesheet
	model   *ownstyle.SheetModel
	varName string
	methods map[string]string
}

func isOwnedStylePath(rel string) bool {
	return strings.HasSuffix(rel, ".style.css") && !inTestdataPath(rel)
}

func isTokensFilePath(rel string) bool {
	return strings.HasSuffix(rel, ".tokens.css") && !inTestdataPath(rel)
}

var ownedStyleTokens = sync.OnceValue(func() map[string]string {
	t := style.DefaultTheme()
	t.DarkColors = style.DefaultDarkColors()
	return style.ThemeToTokens(t)
})

func collectOwnedSheets(p *contracts.Pass) []*ownedSheet {
	var out []*ownedSheet
	for _, f := range p.StyleFiles() {
		if !isOwnedStylePath(f.Rel) {
			continue
		}
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		name := strings.TrimSuffix(path.Base(f.Rel), ".style.css")
		sheet, _ := ownstyle.Parse(string(body)) // parse errors: gen refuses, 1814 reports the missing Go
		model, _ := ownstyle.Model(sheet)
		s := &ownedSheet{
			rel: f.Rel, dir: path.Dir(f.Rel), name: name, kind: styleKindFor(f.Rel),
			src: string(body), sheet: sheet, model: model,
		}
		readGeneratedHandle(p, s)
		out = append(out, s)
	}
	return out
}

func readGeneratedHandle(p *contracts.Pass, s *ownedSheet) {
	file, ok := p.AST(path.Join(s.dir, ownstyle.GeneratedFileName(s.name)))
	if !ok {
		return
	}
	handleType, varName := findGeneratedHandleVar(file, s.name)
	if handleType == "" {
		return
	}
	s.varName = varName
	s.methods = collectHandleMethods(file, handleType)
}

func findGeneratedHandleVar(file *ast.File, sheetName string) (handleType, varName string) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			if ht, vn, matched := matchHandleVarSpec(spec, sheetName); matched {
				handleType, varName = ht, vn
			}
		}
	}
	return handleType, varName
}

func matchHandleVarSpec(spec ast.Spec, sheetName string) (string, string, bool) {
	vs, ok := spec.(*ast.ValueSpec)
	if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
		return "", "", false
	}
	lit, ok := vs.Values[0].(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return "", "", false
	}
	_, method, call, ok := selectorCall(lit.Elts[0])
	if !ok || method != "Must" || len(call.Args) < 1 {
		return "", "", false
	}
	if name, ok := stringLit(call.Args[0]); !ok || name != sheetName {
		return "", "", false
	}
	id, ok := lit.Type.(*ast.Ident)
	if !ok {
		return "", "", false
	}
	return id.Name, vs.Names[0].Name, true
}

func collectHandleMethods(file *ast.File, handleType string) map[string]string {
	methods := map[string]string{}
	withs := map[string]bool{}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || !hasIdentRecv(fd, handleType) {
			continue
		}
		if base, isWith := strings.CutSuffix(fd.Name.Name, "With"); isWith && base != "" {
			withs[base] = true
		} else if class, ok := singleReturnString(fd.Body); ok {
			methods[fd.Name.Name] = class
		}
	}
	for base := range withs {
		if class, known := methods[base]; known {
			methods[base+"With"] = class
		}
	}
	return methods
}

func hasIdentRecv(fd *ast.FuncDecl, handleType string) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	id, ok := fd.Recv.List[0].Type.(*ast.Ident)
	return ok && id.Name == handleType
}

func singleReturnString(body *ast.BlockStmt) (string, bool) {
	if body == nil || len(body.List) != 1 {
		return "", false
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return "", false
	}
	return stringLit(ret.Results[0])
}

func checkOwnedStyles(p *contracts.Pass) []contracts.Diagnostic {
	sheets := collectOwnedSheets(p)
	inputs := make([]SheetInput, len(sheets))
	for i, s := range sheets {
		inputs[i] = SheetInput{Path: s.rel, Src: s.src}
	}
	tokensFiles := collectStyleInputs(p, p.StyleFiles(), isTokensFilePath)
	checks := CheckStylePrograms(p, inputs, tokensFiles)
	out := checkExemptStyleMedia(p, tokensFiles)
	out = append(out, renderTokenFindings(checks.Groups)...)
	if len(sheets) == 0 {
		return out
	}
	out = append(out, renderSheetFindings(sheets, checks.SheetFindings)...)
	out = append(out, renderRepeatedLiterals(checks.RepeatedLiterals)...)
	out = append(out, checkUpstreamCandidates(sheets)...)
	out = append(out, renderDuplicateStyleNames(checks.DuplicateNames)...)
	idx := newHandleIndex(p, sheets)
	out = append(out, checkKitRootStyles(p, idx, sheets)...)
	out = append(out, checkOwnedHandleLeaks(p, idx)...)
	return out
}

func collectStyleInputs(p *contracts.Pass, files []contracts.SourceFile, match func(string) bool) []SheetInput {
	var out []SheetInput
	for _, f := range files {
		if match(f.Rel) {
			if body, ok := p.Source(f.Rel); ok {
				out = append(out, SheetInput{Path: f.Rel, Src: string(body)})
			}
		}
	}
	return out
}

func renderTokenFindings(groups []StyleGroup) []contracts.Diagnostic {
	seen := map[ownstyle.FileDiagnostic]bool{}
	var out []contracts.Diagnostic
	for _, g := range groups {
		for _, d := range g.TokenFindings {
			if strings.HasPrefix(d.Diag.Rule, "GOFASTR") && !seen[d] {
				seen[d] = true
				out = append(out, contracts.Diagnostic{
					RuleID: d.Diag.Rule, File: d.File, Line: d.Diag.Line, Column: d.Diag.Col, Message: d.Diag.Message,
				})
			}
		}
	}
	return out
}

func renderSheetFindings(sheets []*ownedSheet, findings map[string][]ownstyle.Diagnostic) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, s := range sheets {
		for _, d := range findings[s.rel] {
			if d.Rule == ownstyle.RuleInvalidMedia {
				out = append(out, invalidMediaDiagnostic(s.rel, d))
			} else if strings.HasPrefix(d.Rule, "GOFASTR") {
				out = append(out, contracts.Diagnostic{
					RuleID: d.Rule, File: s.rel, Line: d.Line, Column: d.Col, Message: d.Message,
				})
			}
		}
	}
	return out
}

func checkExemptStyleMedia(p *contracts.Pass, tokensFiles []SheetInput) []contracts.Diagnostic {
	inputs := collectStyleInputs(p, p.ExemptStyleFiles(), isOwnedStylePath)
	if len(inputs) == 0 {
		return nil
	}
	groups := OwnedStyleGroups(p, inputs, tokensFiles)
	sources := make(map[string]string, len(inputs))
	for _, input := range inputs {
		sources[input.Path] = input.Src
	}
	var out []contracts.Diagnostic
	for file, findings := range sheetFindings(groups, sources) {
		for _, d := range findings {
			if d.Rule == ownstyle.RuleInvalidMedia {
				out = append(out, invalidMediaDiagnostic(file, d))
			}
		}
	}
	return out
}

func invalidMediaDiagnostic(file string, d ownstyle.Diagnostic) contracts.Diagnostic {
	return contracts.Diagnostic{
		RuleID:     contracts.RuleStaleStyleSource,
		File:       file,
		Line:       d.Line,
		Column:     d.Col,
		Message:    d.Message,
		Suggestion: "Fix the custom media query and rerun `gofastr gen styles`.",
		Unwaivable: true,
	}
}

func checkUpstreamCandidates(sheets []*ownedSheet) []contracts.Diagnostic {
	out := make([]contracts.Diagnostic, 0, len(sheets))
	for _, s := range sheets {
		n := len(s.model.ClassNames())
		noun := "classes"
		if n == 1 {
			noun = "class"
		}
		owner := "scoped owner"
		if s.kind == ownstyle.KindApp {
			owner = "the app owner"
		}
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleUpstreamCandidate, File: s.rel, Line: 1,
			Message: fmt.Sprintf("owned style %q (%s) declares %d %s; if another app would want them, they belong in framework/ui",
				s.name, owner, n, noun),
		})
	}
	return out
}

type handleIndex struct {
	byDir    map[string]map[string]*ownedSheet // dir → var name → sheet
	pkgName  map[string]string                 // dir → Go package name of its generated files
	dirOfImp map[string]string                 // import path → dir
}

func newHandleIndex(p *contracts.Pass, sheets []*ownedSheet) *handleIndex {
	idx := &handleIndex{
		byDir: map[string]map[string]*ownedSheet{}, pkgName: map[string]string{}, dirOfImp: map[string]string{},
	}
	for _, s := range sheets {
		if s.varName == "" {
			continue
		}
		if idx.byDir[s.dir] == nil {
			idx.byDir[s.dir] = map[string]*ownedSheet{}
		}
		idx.byDir[s.dir][s.varName] = s
		if file, ok := p.AST(path.Join(s.dir, ownstyle.GeneratedFileName(s.name))); ok {
			idx.pkgName[s.dir] = file.Name.Name
		}
	}
	for _, f := range p.Files() {
		dir := path.Dir(f.Rel)
		if _, has := idx.byDir[dir]; has && f.Package != "" {
			idx.dirOfImp[f.Package] = dir
		}
	}
	return idx
}

type fileScope struct {
	rel     string
	dir     string
	styles  map[string]string // local import name → dir holding handles
	kitUI   map[string]bool   // local names bound to framework/ui
	coreApp map[string]bool   // local names bound to core-ui/app
}

func (idx *handleIndex) scope(rel string, file *ast.File) *fileScope {
	fs := &fileScope{
		rel: rel, dir: path.Dir(rel),
		styles: map[string]string{}, kitUI: map[string]bool{}, coreApp: map[string]bool{},
	}
	for _, imp := range file.Imports {
		idx.bindImport(fs, imp)
	}
	return fs
}

func (idx *handleIndex) bindImport(fs *fileScope, imp *ast.ImportSpec) {
	ip, err := strconv.Unquote(imp.Path.Value)
	if err != nil {
		return
	}
	local := ""
	if imp.Name != nil {
		local = imp.Name.Name
		if local == "_" || local == "." {
			return
		}
	}
	if ip == kitUIImport {
		fs.kitUI[orDefault(local, "ui")] = true
	} else if ip == coreAppImprt {
		fs.coreApp[orDefault(local, "app")] = true
	}
	if dir, ok := idx.dirOfImp[ip]; ok {
		if name := orDefault(local, idx.pkgName[dir]); name != "" {
			fs.styles[name] = dir
		}
	}
}

func orDefault(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func (idx *handleIndex) resolve(fs *fileScope, e ast.Expr) *ownedSheet {
	switch x := e.(type) {
	case *ast.Ident:
		return idx.byDir[fs.dir][x.Name]
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if dir, imported := fs.styles[pkg.Name]; imported {
				return idx.byDir[dir][x.Sel.Name]
			}
		}
	}
	return nil
}

func (fs *fileScope) kitComponent(e ast.Expr) (string, bool) {
	recv, method, _, ok := selectorCall(e)
	if !ok {
		return "", false
	}
	pkg, ok := recv.(*ast.Ident)
	if !ok || !fs.kitUI[pkg.Name] {
		return "", false
	}
	return pkg.Name + "." + method, true
}

type kitRootCollector struct {
	p     *contracts.Pass
	idx   *handleIndex
	roots map[*ownedSheet][]ownstyle.KitRoot
}

func (c *kitRootCollector) add(s *ownedSheet, r ownstyle.KitRoot) {
	for _, have := range c.roots[s] {
		if have.Scope == r.Scope && have.Class == r.Class {
			return
		}
	}
	c.roots[s] = append(c.roots[s], r)
}

func (c *kitRootCollector) inspectFile(rel string, file *ast.File) {
	fs := c.idx.scope(rel, file)
	if len(fs.kitUI) == 0 {
		return
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			c.inspectComposite(fs, x)
		case *ast.CallExpr:
			c.inspectScopeCall(fs, x)
		}
		return true
	})
}

func (c *kitRootCollector) inspectComposite(fs *fileScope, x *ast.CompositeLit) {
	typ, ok := x.Type.(*ast.SelectorExpr)
	if !ok {
		return
	}
	pkg, ok := typ.X.(*ast.Ident)
	if !ok || !fs.kitUI[pkg.Name] {
		return
	}
	comp := pkg.Name + "." + strings.TrimSuffix(typ.Sel.Name, "Config")
	eachKeyValue(x, func(k string, kv *ast.KeyValueExpr) {
		if k == "Class" {
			c.inspectClassExpr(fs, comp, kv.Value)
		}
	})
}

func (c *kitRootCollector) inspectClassExpr(fs *fileScope, comp string, val ast.Expr) {
	ast.Inspect(val, func(m ast.Node) bool {
		recv, method, call, ok := selectorCall(m)
		if !ok {
			return true
		}
		s := c.idx.resolve(fs, recv)
		if s == nil {
			return true
		}
		if class, known := s.methods[method]; known {
			via := fmt.Sprintf("passed to %s's Class at %s:%d", comp, fs.rel, c.p.Position(call.Pos()).Line)
			c.add(s, ownstyle.KitRoot{Scope: class == "", Class: class, Via: via})
		}
		return true
	})
}

func (c *kitRootCollector) inspectScopeCall(fs *fileScope, x *ast.CallExpr) {
	recv, method, _, ok := selectorCall(x)
	if !ok || method != "Scope" || len(x.Args) != 1 {
		return
	}
	s := c.idx.resolve(fs, recv)
	if s == nil {
		return
	}
	if comp, isKit := fs.kitComponent(x.Args[0]); isKit {
		c.add(s, ownstyle.KitRoot{
			Scope: true,
			Via:   fmt.Sprintf("the sheet is scoped onto %s(…) at %s:%d", comp, fs.rel, c.p.Position(x.Pos()).Line),
		})
	}
}

func checkKitRootStyles(p *contracts.Pass, idx *handleIndex, sheets []*ownedSheet) []contracts.Diagnostic {
	col := &kitRootCollector{p: p, idx: idx, roots: map[*ownedSheet][]ownstyle.KitRoot{}}
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			col.inspectFile(f.Rel, file)
		}
	}
	var out []contracts.Diagnostic
	for _, s := range sheets {
		for _, d := range ownstyle.CheckKitRoots(s.sheet, col.roots[s]) {
			out = append(out, contracts.Diagnostic{
				RuleID: contracts.RuleKitRootStyle, File: s.rel, Line: d.Line, Column: d.Col, Message: d.Message,
			})
		}
	}
	return out
}

type handleUse struct {
	rel    string
	line   int
	col    int
	sheet  *ownedSheet
	method string
}

type handleLeakCollector struct {
	p        *contracts.Pass
	idx      *handleIndex
	attached map[*ownedSheet]map[string]string
	uses     []handleUse
}

func (c *handleLeakCollector) attach(fs *fileScope, s *ownedSheet, how string) {
	if s == nil || s.kind == ownstyle.KindApp {
		return
	}
	if c.attached[s] == nil {
		c.attached[s] = map[string]string{}
	}
	if _, seen := c.attached[s][fs.dir]; !seen {
		c.attached[s][fs.dir] = how
	}
}

func (c *handleLeakCollector) inspectFile(rel string, file *ast.File) {
	fs := c.idx.scope(rel, file)
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			c.inspectLayoutLit(fs, x)
		case *ast.CallExpr:
			if _, method, _, ok := selectorCall(x); ok && method == "WithStyle" && len(x.Args) == 1 {
				c.attach(fs, c.idx.resolve(fs, x.Args[0]), "Screen.WithStyle")
			}
		case *ast.SelectorExpr:
			if s := c.idx.resolve(fs, x.X); s != nil {
				pos := c.p.Position(x.Pos())
				c.uses = append(c.uses, handleUse{rel, pos.Line, pos.Column, s, x.Sel.Name})
			}
		}
		return true
	})
}

func (c *handleLeakCollector) inspectLayoutLit(fs *fileScope, x *ast.CompositeLit) {
	typ, ok := x.Type.(*ast.SelectorExpr)
	if !ok || typ.Sel.Name != "LayoutSpec" {
		return
	}
	if pkg, ok := typ.X.(*ast.Ident); !ok || !fs.coreApp[pkg.Name] {
		return
	}
	eachKeyValue(x, func(k string, kv *ast.KeyValueExpr) {
		if k == "Style" {
			c.attach(fs, c.idx.resolve(fs, kv.Value), "LayoutSpec.Style")
		}
	})
}

func checkOwnedHandleLeaks(p *contracts.Pass, idx *handleIndex) []contracts.Diagnostic {
	col := &handleLeakCollector{p: p, idx: idx, attached: map[*ownedSheet]map[string]string{}}
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			col.inspectFile(f.Rel, file)
		}
	}
	var out []contracts.Diagnostic
	for _, u := range col.uses {
		dirs := col.attached[u.sheet]
		useDir := path.Dir(u.rel)
		if len(dirs) == 0 || useDir == u.sheet.dir || dirs[useDir] != "" {
			continue
		}
		owners := slices.Sorted(maps.Keys(dirs))
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleOwnedHandleLeak, File: u.rel, Line: u.line, Column: u.col,
			Message: fmt.Sprintf("%s.%s: the %q style is attached by %s in %s, and its classes apply only inside that owner's root; give markup rendered here its own <name>.style.css",
				u.sheet.varName, u.method, u.sheet.name, dirs[owners[0]], strings.Join(owners, ", ")),
		})
	}
	return out
}
