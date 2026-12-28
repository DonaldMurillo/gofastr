package scan

import (
	"fmt"
	"go/ast"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/buildoutput"
	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"golang.org/x/tools/go/packages"
)

// Run loads the app at root and runs every note's Find, with sinks the
// registry's MarkerSinks. It errors only when the scan cannot start; a
// package that does not type-check leaves TypeChecked false.
func Run(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*Result, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("scan: resolve root: %w", err)
	}
	moduleRoot, err := findModuleRoot(abs)
	if err != nil {
		return nil, err
	}
	appRoot, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("scan: open root: %w", err)
	}
	defer appRoot.Close()
	e := &engine{
		root:          abs,
		moduleRoot:    moduleRoot,
		appRoot:       appRoot,
		appFS:         appRoot.FS(),
		notes:         notes,
		sinks:         sinks,
		hits:          map[*upgrade.Note][]Hit{},
		goHitLines:    map[lineKey]bool{},
		shapeSites:    map[lineKey][]shapeSite{},
		broken:        map[string]bool{},
		pkgNames:      map[string]string{},
		loadOf:        map[*packages.Package]int{},
		declTypeCache: map[*types.Package]map[types.Object]*types.TypeName{},
		indexed:       []indexedPkg{},
		objUses:       map[types.Object][]objRef{},
		objDefs:       map[types.Object]objRef{},
	}
	e.buildIndexes()
	e.gomodFiles()
	pkgs, err := loadPackages(abs, moduleRoot)
	if err != nil {
		return nil, fmt.Errorf("scan: load %s: %w", abs, err)
	}
	e.moduleDirs = []string{moduleRoot}
	loads := []loadOutcome{{pkgs: pkgs, dir: moduleRoot, pattern: scanPattern(abs, moduleRoot)}}
	loads = e.loadNestedModules(loads)
	for _, lo := range loads {
		e.collectPkgNames(lo.pkgs)
		for _, p := range lo.pkgs {
			if e.scansPackage(p) {
				e.indexPackage(p, nil)
			}
		}
	}
	e.loadConfigurations(loads)
	for _, ip := range e.indexed {
		e.matchPackage(ip)
	}
	e.fileMatchers()
	e.configMatchers()
	return e.result(), nil
}

type engine struct {
	root       string // absolute
	moduleRoot string
	// moduleDirs is moduleRoot then every nested module directory.
	moduleDirs []string
	appRoot    *os.Root
	appFS      fs.FS
	notes      []*upgrade.Note
	sinks      upgrade.MarkerSinks

	hits          map[*upgrade.Note][]Hit
	pendingErrs   []Hit
	goHitLines    map[lineKey]bool
	shapeSites    map[lineKey][]shapeSite
	broken        map[string]bool
	pkgNames      map[string]string
	typesByLoad   []map[string]*types.Package
	loadOf        map[*packages.Package]int
	relCache      map[string]string
	declTypeCache map[*types.Package]map[types.Object]*types.TypeName
	indexed       []indexedPkg
	objUses       map[types.Object][]objRef
	objDefs       map[types.Object]objRef
	unscanned     []string
	report        map[string]bool
	propRes       map[string]*regexp.Regexp
	ifaceCache    map[ifaceKey]*ifaceWant

	symIndex     map[upgrade.Symbol][]*upgrade.Note
	shapeIndex   map[upgrade.Symbol][]shapeWant
	fieldWantIdx map[upgrade.Symbol][]fieldWant
	importExact  map[string][]*upgrade.Note
	importSub    []importWant
	strNotes     []*upgrade.Note
	cssNotes     []*upgrade.Note
	configNotes  []*upgrade.Note
	gomodNotes   []*upgrade.Note
	textWants    []textWant
}

type fieldWant struct {
	n  *upgrade.Note
	fm upgrade.FieldMatch
}

type shapeWant struct {
	n  *upgrade.Note
	re *regexp.Regexp
}

type importWant struct {
	prefix string
	n      *upgrade.Note
}

type textWant struct {
	n  *upgrade.Note
	tm upgrade.TextMatch
}

func (e *engine) buildIndexes() {
	e.symIndex = map[upgrade.Symbol][]*upgrade.Note{}
	e.shapeIndex = map[upgrade.Symbol][]shapeWant{}
	e.fieldWantIdx = map[upgrade.Symbol][]fieldWant{}
	e.importExact = map[string][]*upgrade.Note{}
	for _, n := range e.notes {
		f := n.Find
		for _, s := range f.Uses {
			e.symIndex[s] = append(e.symIndex[s], n)
		}
		for _, sm := range f.Shapes {
			e.shapeIndex[sm.Symbol] = append(e.shapeIndex[sm.Symbol], shapeWant{n, sm.Type})
		}
		for _, fm := range f.Fields {
			e.fieldWantIdx[fm.Field] = append(e.fieldWantIdx[fm.Field], fieldWant{n, fm})
		}
		for _, im := range f.Imports {
			if prefix, ok := strings.CutSuffix(im, "/..."); ok {
				e.importSub = append(e.importSub, importWant{prefix, n})
			} else {
				e.importExact[im] = append(e.importExact[im], n)
			}
		}
		if !f.Strings.Empty() {
			e.strNotes = append(e.strNotes, n)
		}
		if !f.CSS.Empty() {
			e.cssNotes = append(e.cssNotes, n)
		}
		if len(f.Config) > 0 {
			e.configNotes = append(e.configNotes, n)
		}
		if f.GoMod != nil {
			e.gomodNotes = append(e.gomodNotes, n)
		}
		for _, tm := range f.Text {
			e.textWants = append(e.textWants, textWant{n, tm})
		}
	}
}

func (e *engine) collectPkgNames(pkgs []*packages.Package) {
	for _, p := range pkgs {
		if p.Name != "" {
			e.pkgNames[p.PkgPath] = p.Name
		}
		for ipath, dep := range p.Imports {
			if dep.Name != "" {
				e.pkgNames[ipath] = dep.Name
			}
		}
	}
	load := len(e.typesByLoad)
	byPath := map[string]*types.Package{}
	e.typesByLoad = append(e.typesByLoad, byPath)
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		e.loadOf[p] = load
		if p.Types == nil {
			return
		}
		if _, seen := byPath[p.PkgPath]; !seen || p.ID == p.PkgPath {
			byPath[p.PkgPath] = p.Types
		}
	})
}

func (e *engine) indexPackage(p *packages.Package, report map[string]bool) {
	ip := indexedPkg{p: p, broken: len(p.TypeErrors) > 0 || len(p.Errors) > 0, report: report}
	if ip.broken && (report == nil || e.errorInReport(p, report)) {
		e.broken[p.PkgPath] = true
	}
	if p.TypesInfo == nil {
		return
	}
	ip.ctx = &pkgCtx{info: p.TypesInfo, parents: buildParents(p.Syntax)}
	for id, obj := range p.TypesInfo.Uses {
		e.objUses[obj] = append(e.objUses[obj], objRef{id, ip.ctx})
	}
	for id, obj := range p.TypesInfo.Defs {
		if obj != nil {
			e.objDefs[obj] = objRef{id, ip.ctx}
		}
	}
	e.indexed = append(e.indexed, ip)
}

func (e *engine) errorInReport(p *packages.Package, report map[string]bool) bool {
	for _, te := range p.TypeErrors {
		if report[p.Fset.Position(te.Pos).Filename] {
			return true
		}
	}
	dir := e.loadDir(p)
	for _, pe := range p.Errors {
		if echoed, ok := compilerEcho(pe.Msg, dir); ok {
			for _, er := range echoed {
				if report[er.pos.Filename] {
					return true
				}
			}
			continue
		}
		pos, ok := parsePos(pe.Pos)
		if !ok || pos.Filename == "" {
			return true
		}
		if !filepath.IsAbs(pos.Filename) {
			pos.Filename = filepath.Join(dir, pos.Filename)
		}
		if report[pos.Filename] {
			return true
		}
	}
	return false
}

func (e *engine) matchPackage(ip indexedPkg) {
	p := ip.p
	prev := e.report
	e.report = ip.report
	defer func() { e.report = prev }()
	if p.TypesInfo != nil {
		e.usesPackage(p)
		e.defsPackage(p)
		srcs := compiledSources(p)
		for i, f := range p.Syntax {
			if i >= len(srcs) {
				break
			}
			rel, ok := e.relToRoot(srcs[i])
			if !ok {
				continue
			}
			e.importsFile(rel, f, p)
			e.fieldsFile(rel, f, p)
			e.stringsFile(rel, f, p, ip.ctx)
		}
	}
	if ip.broken {
		e.fallbackPackage(p)
	}
}

type pkgCtx struct {
	info    *types.Info
	parents map[ast.Node]ast.Node
}

type objRef struct {
	id  *ast.Ident
	ctx *pkgCtx
}

type indexedPkg struct {
	p      *packages.Package
	ctx    *pkgCtx
	broken bool
	report map[string]bool
}

func (e *engine) scansPackage(p *packages.Package) bool {
	for _, f := range compiledSources(p) {
		if _, ok := e.relToRoot(f); ok {
			return true
		}
	}
	return false
}

func compiledSources(p *packages.Package) []string {
	out := make([]string, len(p.CompiledGoFiles))
	own := make(map[string]bool, len(p.GoFiles))
	for _, f := range p.GoFiles {
		own[f] = true
	}
	for i, f := range p.CompiledGoFiles {
		out[i] = f
		if own[f] {
			continue
		}
		if i < len(p.Syntax) && p.Fset != nil {
			if pkg := p.Syntax[i].Package; pkg.IsValid() {
				if name := p.Fset.Position(pkg).Filename; name != "" {
					out[i] = name
				}
			}
		}
	}
	return out
}

func (e *engine) relToRoot(file string) (string, bool) {
	if e.report != nil && !e.report[file] {
		return "", false
	}
	if e.relCache == nil {
		e.relCache = map[string]string{}
	}
	if rel, ok := e.relCache[file]; ok {
		return rel, rel != ""
	}
	rel, ok := e.fileRel(file)
	e.relCache[file] = rel
	return rel, ok
}

func (e *engine) fileRel(file string) (string, bool) {
	rel, err := filepath.Rel(e.root, file)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func skipDir(name string) bool {
	switch name {
	case "vendor", "node_modules", "dist", "bin", "build", "tmp", "testdata":
		return true
	}
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func (e *engine) walkApp(visit func(rel string, read func() ([]byte, bool))) {
	e.walkAppSkip(visit, skipDir)
}

func (e *engine) walkAppSkip(visit func(rel string, read func() ([]byte, bool)), skip func(string) bool) {
	fs.WalkDir(e.appFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			e.noteUnscanned(path.Clean(p), "unreadable: "+err.Error())
			return nil
		}
		if d.IsDir() {
			if p != "." && (skip(d.Name()) || buildoutput.StaticExport(e.appFS, p)) {
				return fs.SkipDir
			}
			return nil
		}
		rel := path.Clean(p)
		visit(rel, func() ([]byte, bool) {
			b, err := e.readFile(rel)
			if err != nil {
				e.noteUnscanned(rel, "unreadable: "+err.Error())
			}
			return b, err == nil
		})
		return nil
	})
}

func (e *engine) fileMatchers() {
	if len(e.cssNotes) > 0 || len(e.textWants) > 0 {
		e.walkApp(func(rel string, read func() ([]byte, bool)) {
			if strings.HasSuffix(rel, ".css") {
				if src, ok := read(); ok {
					e.cssFile(rel, string(src))
				}
				return
			}
			e.textFile(rel, read)
		})
	}
}

func (e *engine) add(n *upgrade.Note, h Hit) {
	e.hits[n] = append(e.hits[n], h)
}

type lineKey struct {
	file string
	line int
}

type shapeSite struct {
	n   *upgrade.Note
	sym upgrade.Symbol
	col int
}

func (e *engine) addGo(n *upgrade.Note, h Hit) {
	e.add(n, h)
	e.goHitLines[lineKey{h.File, h.Line}] = true
}

func (e *engine) noteUnscanned(rel, reason string) {
	e.unscanned = append(e.unscanned, rel+" ("+reason+")")
}

func (e *engine) result() *Result {
	res := &Result{Hits: map[*upgrade.Note][]Hit{}, TypeChecked: len(e.broken) == 0}
	var unexplained []Hit
	for _, h := range e.pendingErrs {
		if !e.explainedByLine(h) && !e.explainedByShapeSite(h) {
			unexplained = append(unexplained, h)
		}
	}
	for n, hs := range e.hits {
		sortHits(hs)
		res.Hits[n] = dedupeHits(hs)
	}
	res.Broken = make([]string, 0, len(e.broken))
	for p := range e.broken {
		res.Broken = append(res.Broken, p)
	}
	sort.Strings(res.Broken)
	sortHits(unexplained)
	res.Unexplained = dedupeHits(unexplained)
	res.Unscanned = append([]string(nil), e.unscanned...)
	sort.Strings(res.Unscanned)
	return res
}

func sortHits(hs []Hit) {
	sort.Slice(hs, func(i, j int) bool {
		if hs[i].File != hs[j].File {
			return hs[i].File < hs[j].File
		}
		if hs[i].Line != hs[j].Line {
			return hs[i].Line < hs[j].Line
		}
		if hs[i].Col != hs[j].Col {
			return hs[i].Col < hs[j].Col
		}
		if hs[i].Why != hs[j].Why {
			return hs[i].Why < hs[j].Why
		}
		return hs[i].Err < hs[j].Err
	})
}

func dedupeHits(sorted []Hit) []Hit {
	out := sorted[:0]
	for i, h := range sorted {
		if i > 0 && sameMatch(h, sorted[i-1]) {
			continue
		}
		out = append(out, h)
	}
	return out
}

func sameMatch(a, b Hit) bool {
	return a.File == b.File && a.Line == b.Line && a.Col == b.Col && a.Why == b.Why
}
