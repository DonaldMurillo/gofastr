package primitives

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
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
		if _, err := parseSafeToolCommand(ob.Command); err != nil {
			l.errf(ob.Line, "extra_tests command: %v", err)
		}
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

// ExtraTestCommands returns sorted command-based extra_tests obligations
// triggered by non-test changes in their owning primitives.
func (c *Registry) ExtraTestCommands(changed []string) []string {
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

// RunGenCheck is a targeted Go test verifying a run_gen obligation.
type RunGenCheck struct {
	Primitive string
	Command   string
	Dir       string
	TestName  string
}

// RunGenChecks returns targeted Go verification tests for run_gen obligations
// triggered by non-test changes in their owning primitives.
func (c *Registry) RunGenChecks(changed []string) []RunGenCheck {
	type runGenKey struct {
		dir, testName, command string
	}
	seen := map[runGenKey]bool{}
	var out []RunGenCheck
	for _, p := range c.changedCodePrimitives(changed) {
		for _, ob := range p.Obligations {
			chk, ok := runGenCheckFor(c.languages, p.ID, ob)
			if !ok {
				continue
			}
			key := runGenKey{dir: chk.Dir, testName: chk.TestName, command: chk.Command}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, chk)
		}
	}
	slices.SortFunc(out, func(a, b RunGenCheck) int {
		if d := strings.Compare(a.Dir, b.Dir); d != 0 {
			return d
		}
		if d := strings.Compare(a.TestName, b.TestName); d != 0 {
			return d
		}
		return strings.Compare(a.Command, b.Command)
	})
	return out
}

func runGenCheckFor(langs []LanguageAdapter, primID string, ob Obligation) (RunGenCheck, bool) {
	if ob.Kind != ObligRunGen || ob.VerifiedBy.Value == "" || isNonGoAdapterFile(langs, ob.VerifiedBy.Value) {
		return RunGenCheck{}, false
	}
	i := strings.LastIndex(ob.VerifiedBy.Value, ".")
	if i <= 0 || i >= len(ob.VerifiedBy.Value)-1 {
		return RunGenCheck{}, false
	}
	return RunGenCheck{
		Primitive: primID,
		Command:   ob.Command,
		Dir:       path.Clean(ob.VerifiedBy.Value[:i]),
		TestName:  ob.VerifiedBy.Value[i+1:],
	}, true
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
			triggers := matchingTriggerFiles(c.fsys, c.languages, ob.When, owned, changed, readBefore, readAfter)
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

func matchingTriggerFiles(fsys fs.FS, langs []LanguageAdapter, when string, files, allChanged []string, readBefore, readAfter func(string) ([]byte, error)) []string {
	if when == TriggerAnyCode {
		return files
	}
	changedSet := map[string]bool{}
	for _, f := range allChanged {
		changedSet[f] = true
	}
	var out []string
	goDirs := map[string][]string{}
	var goDirOrder []string
	for _, f := range files {
		ad := adapterForPath(langs, f)
		if ad == nil {
			continue
		}
		if when == TriggerExportedAPI && ad.Name() == "go" {
			dir := path.Dir(f)
			if _, ok := goDirs[dir]; !ok {
				goDirOrder = append(goDirOrder, dir)
			}
			goDirs[dir] = append(goDirs[dir], f)
			continue
		}
		if singleFileTriggerMatched(ad, when, f, readBefore, readAfter) {
			out = append(out, f)
		}
	}
	for _, dir := range goDirOrder {
		out = append(out, goPackageAPIChangedTriggers(fsys, dir, goDirs[dir], changedSet, readBefore, readAfter)...)
	}
	return out
}

func singleFileTriggerMatched(ad LanguageAdapter, when, f string, readBefore, readAfter func(string) ([]byte, error)) bool {
	before, err1 := safeReadFile(readBefore, f)
	after, err2 := safeReadFile(readAfter, f)
	if err1 != nil || err2 != nil {
		return true
	}
	beforeSurf, ok1 := ad.APISurface(when, before)
	afterSurf, ok2 := ad.APISurface(when, after)
	return (ok1 != ok2) || (ok1 && ok2 && beforeSurf != afterSurf)
}

func goPackageAPIChangedTriggers(fsys fs.FS, dir string, pkgFiles []string, changedSet map[string]bool, readBefore, readAfter func(string) ([]byte, error)) []string {
	pkgPaths := collectGoPackageFiles(fsys, dir, pkgFiles, changedSet)
	beforeMap, afterMap, err := loadGoPackageVersions(fsys, pkgPaths, changedSet, readBefore, readAfter)
	if err != nil {
		return pkgFiles
	}
	beforeSurf := exportedPackageAPISignature(beforeMap)
	afterSurf := exportedPackageAPISignature(afterMap)
	if beforeSurf == afterSurf {
		return nil
	}
	if len(pkgFiles) == 1 {
		return pkgFiles
	}
	var triggered []string
	for _, f := range pkgFiles {
		if fileAltersPackageAPI(f, beforeMap, afterMap, beforeSurf, afterSurf) {
			triggered = append(triggered, f)
		}
	}
	if len(triggered) == 0 {
		return pkgFiles
	}
	return triggered
}

func fileAltersPackageAPI(f string, beforeMap, afterMap map[string][]byte, beforeSurf, afterSurf string) bool {
	probeBefore := maps.Clone(beforeMap)
	probeBefore[f] = afterMap[f]
	if exportedPackageAPISignature(probeBefore) != beforeSurf {
		return true
	}
	probeAfter := maps.Clone(afterMap)
	probeAfter[f] = beforeMap[f]
	return exportedPackageAPISignature(probeAfter) != afterSurf
}

func collectGoPackageFiles(fsys fs.FS, dir string, pkgFiles []string, changedSet map[string]bool) []string {
	seen := map[string]bool{}
	for _, f := range pkgFiles {
		addNonTestGoFile(seen, f)
	}
	for f := range changedSet {
		if path.Dir(f) == dir {
			addNonTestGoFile(seen, f)
		}
	}
	addDirGoFiles(fsys, dir, seen)
	return slices.Sorted(maps.Keys(seen))
}

func addNonTestGoFile(seen map[string]bool, p string) {
	if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
		seen[p] = true
	}
}

func addDirGoFiles(fsys fs.FS, dir string, seen map[string]bool) {
	if fsys == nil {
		return
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			addNonTestGoFile(seen, path.Join(dir, e.Name()))
		}
	}
}

func loadGoPackageVersions(fsys fs.FS, paths []string, changedSet map[string]bool, readBefore, readAfter func(string) ([]byte, error)) (map[string][]byte, map[string][]byte, error) {
	beforeMap := make(map[string][]byte, len(paths))
	afterMap := make(map[string][]byte, len(paths))
	for _, p := range paths {
		b, err1 := readPkgFileVersion(fsys, p, changedSet[p], readBefore)
		a, err2 := readPkgFileVersion(fsys, p, changedSet[p], readAfter)
		if err1 != nil || err2 != nil {
			return nil, nil, errors.Join(err1, err2)
		}
		beforeMap[p] = b
		afterMap[p] = a
	}
	return beforeMap, afterMap, nil
}

func readPkgFileVersion(fsys fs.FS, file string, isChanged bool, reader func(string) ([]byte, error)) ([]byte, error) {
	data, err := safeReadFile(reader, file)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 && !isChanged && fsys != nil {
		if disk, derr := fs.ReadFile(fsys, file); derr == nil {
			return disk, nil
		}
	}
	return data, nil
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
	return exportedPackageAPISignature(map[string][]byte{"file.go": src})
}

func exportedPackageAPISignature(files map[string][]byte) string {
	if len(files) == 0 {
		return ""
	}
	fset := token.NewFileSet()
	var items []string
	var seeds []ast.Node
	var parsed []*ast.File
	pkgNames := map[string]bool{}
	nodesByFile := map[*ast.File][]ast.Node{}
	buildByFile := map[*ast.File]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		src := files[name]
		if len(src) == 0 {
			continue
		}
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			items = append(items, "raw:"+name+":"+string(src))
			continue
		}
		parsed = append(parsed, f)
		bc := extractGoFileBuildConstraint(name, src)
		buildByFile[f] = bc
		if f.Name != nil && f.Name.Name != "" {
			pkgNames[f.Name.Name] = true
		}
		for _, decl := range f.Decls {
			ls, ns := exportedDeclItems(fset, decl)
			items = appendPrefixedItems(items, bc, ls)
			seeds = append(seeds, ns...)
			nodesByFile[f] = append(nodesByFile[f], ns...)
		}
	}
	unexported := indexPackageUnexportedDecls(fset, parsed)
	pkgDecls := indexPackageDeclNames(parsed)
	items = append(items, referencedUnexportedDecls(unexported, seeds, nodesByFile, buildByFile)...)
	for _, f := range parsed {
		items = appendPrefixedItems(items, buildByFile[f], referencedExportImports(f, nodesByFile[f], pkgDecls))
	}
	if len(items) > 0 {
		for name := range pkgNames {
			items = append(items, "pkg:"+name)
		}
	}
	slices.Sort(items)
	return strings.Join(items, "\n")
}

func appendPrefixedItems(items []string, bc string, ls []string) []string {
	for _, l := range ls {
		items = append(items, prefixGoBuildConstraint(bc, l))
	}
	return items
}

func prefixGoBuildConstraint(bc, line string) string {
	if bc == "" {
		return line
	}
	return "build[" + bc + "]:" + line
}

func extractGoFileBuildConstraint(name string, src []byte) string {
	hdr, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments)
	var commentExpr constraint.Expr
	var rawComment string
	if err == nil {
		commentExpr, rawComment = parseGoHeaderBuildConstraint(hdr)
	}
	fileExpr := goFilenameBuildConstraint(name)
	if rawComment != "" {
		if fileExpr != nil {
			return rawComment + " && " + fileExpr.String()
		}
		return rawComment
	}
	combined := andBuildExpr(commentExpr, fileExpr)
	if combined == nil {
		return ""
	}
	return combined.String()
}

func parseGoHeaderBuildConstraint(hdr *ast.File) (constraint.Expr, string) {
	var goBuildLines []string
	var plusExpr constraint.Expr
	sawBlock := false
	for _, cg := range hdr.Comments {
		if cg.Pos() >= hdr.Package {
			continue
		}
		collectHeaderBuildComments(cg, cg != hdr.Doc, &goBuildLines, &plusExpr, &sawBlock)
	}
	if len(goBuildLines) == 1 {
		if expr, err := constraint.Parse(goBuildLines[0]); err == nil {
			return expr, ""
		}
		return nil, "raw:" + goBuildLines[0]
	}
	if len(goBuildLines) > 1 {
		return nil, "raw:" + strings.Join(goBuildLines, ";")
	}
	return plusExpr, ""
}

func collectHeaderBuildComments(cg *ast.CommentGroup, allowPlus bool, goBuildLines *[]string, plusExpr *constraint.Expr, sawBlock *bool) {
	for _, c := range cg.List {
		if strings.HasPrefix(c.Text, "/*") {
			*sawBlock = true
			continue
		}
		if constraint.IsGoBuild(c.Text) {
			*goBuildLines = append(*goBuildLines, strings.TrimSpace(c.Text))
			continue
		}
		if !*sawBlock && allowPlus && constraint.IsPlusBuild(c.Text) {
			if expr, err := constraint.Parse(c.Text); err == nil {
				*plusExpr = andBuildExpr(*plusExpr, expr)
			}
		}
	}
}

func andBuildExpr(a, b constraint.Expr) constraint.Expr {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &constraint.AndExpr{X: a, Y: b}
}

func goFilenameBuildConstraint(name string) constraint.Expr {
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))
	base, _, _ = strings.Cut(base, ".")
	i := strings.Index(base, "_")
	if i < 0 {
		return nil
	}
	parts := strings.Split(base[i:], "_")
	if n := len(parts); n > 0 && parts[n-1] == "test" {
		parts = parts[:n-1]
	}
	n := len(parts)
	if n >= 2 && knownGoOS[parts[n-2]] && knownGoArch[parts[n-1]] {
		return &constraint.AndExpr{
			X: &constraint.TagExpr{Tag: parts[n-2]},
			Y: &constraint.TagExpr{Tag: parts[n-1]},
		}
	}
	if n >= 1 && (knownGoOS[parts[n-1]] || knownGoArch[parts[n-1]]) {
		return &constraint.TagExpr{Tag: parts[n-1]}
	}
	return nil
}

var knownGoOS = map[string]bool{
	"aix": true, "android": true, "darwin": true, "dragonfly": true,
	"freebsd": true, "hurd": true, "illumos": true, "ios": true,
	"js": true, "linux": true, "nacl": true, "netbsd": true,
	"openbsd": true, "plan9": true, "solaris": true, "wasip1": true,
	"windows": true, "zos": true,
}

var knownGoArch = map[string]bool{
	"386": true, "amd64": true, "amd64p32": true, "arm": true,
	"armbe": true, "arm64": true, "arm64be": true, "loong64": true,
	"mips": true, "mipsle": true, "mips64": true, "mips64le": true,
	"mips64p32": true, "mips64p32le": true, "ppc": true, "ppc64": true,
	"ppc64le": true, "riscv": true, "riscv64": true, "s390": true,
	"s390x": true, "sparc": true, "sparc64": true, "wasm": true,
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
	for i, nm := range s.Names {
		if !nm.IsExported() {
			continue
		}
		val, valNode := exportedValueRHS(fset, tok, specIdx, effType, effVals, len(s.Names), i)
		if valNode != nil {
			nodes = append(nodes, valNode)
		}
		out = append(out, fmt.Sprintf("%s:%s:%s%s", tok, nm.Name, formatASTNode(fset, effType), val))
	}
	if len(out) > 0 && effType != nil {
		nodes = append(nodes, effType)
	}
	return out, nodes
}

func exportedValueRHS(fset *token.FileSet, tok token.Token, specIdx int, effType ast.Expr, effVals []ast.Expr, numNames, idx int) (string, ast.Node) {
	if tok == token.VAR && effType == nil && len(effVals) == 1 && numNames > 1 {
		clean := stripFuncLitBodies(effVals[0])
		return fmt.Sprintf("=(%s)[%d]", formatASTNode(fset, clean), idx), clean
	}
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
		clean := stripFuncLitBodies(effVals[idx])
		return "=" + formatASTNode(fset, clean), clean
	}
	return "", nil
}

func stripFuncLitBodies(expr ast.Expr) ast.Expr {
	switch e := expr.(type) {
	case *ast.FuncLit:
		return &ast.FuncLit{Type: e.Type, Body: &ast.BlockStmt{}}
	case *ast.ParenExpr:
		return &ast.ParenExpr{X: stripFuncLitBodies(e.X)}
	case *ast.CallExpr:
		args := make([]ast.Expr, len(e.Args))
		for i, a := range e.Args {
			args[i] = stripFuncLitBodies(a)
		}
		return &ast.CallExpr{Fun: stripFuncLitBodies(e.Fun), Args: args, Ellipsis: e.Ellipsis}
	case *ast.CompositeLit:
		elts := make([]ast.Expr, len(e.Elts))
		for i, el := range e.Elts {
			elts[i] = stripFuncLitBodies(el)
		}
		return &ast.CompositeLit{Type: e.Type, Elts: elts, Incomplete: e.Incomplete}
	case *ast.KeyValueExpr:
		return &ast.KeyValueExpr{Key: stripFuncLitBodies(e.Key), Value: stripFuncLitBodies(e.Value)}
	case *ast.UnaryExpr:
		return &ast.UnaryExpr{Op: e.Op, X: stripFuncLitBodies(e.X)}
	case *ast.SelectorExpr:
		return &ast.SelectorExpr{X: stripFuncLitBodies(e.X), Sel: e.Sel}
	default:
		return expr
	}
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
	owner *ast.File
	line  string
	nodes []ast.Node
}

func referencedUnexportedDecls(unexported map[string][]unexportedDecl, seeds []ast.Node, nodesByFile map[*ast.File][]ast.Node, buildByFile map[*ast.File]string) []string {
	if len(unexported) == 0 {
		return nil
	}
	var queue []string
	for _, n := range seeds {
		collectDeclIdentRefs(n, unexported, &queue)
	}
	visited := map[string]bool{}
	var out []string
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if visited[name] {
			continue
		}
		visited[name] = true
		for _, decl := range unexported[name] {
			out = append(out, prefixGoBuildConstraint(buildByFile[decl.owner], decl.line))
			nodesByFile[decl.owner] = append(nodesByFile[decl.owner], decl.nodes...)
			for _, dn := range decl.nodes {
				collectDeclIdentRefs(dn, unexported, &queue)
			}
		}
	}
	return out
}

func indexPackageUnexportedDecls(fset *token.FileSet, files []*ast.File) map[string][]unexportedDecl {
	out := map[string][]unexportedDecl{}
	for _, f := range files {
		for _, decl := range f.Decls {
			indexUnexportedFileDecl(fset, f, decl, out)
		}
	}
	return out
}

func indexPackageDeclNames(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			recordDeclNames(decl, out)
		}
	}
	return out
}

func recordDeclNames(decl ast.Decl, out map[string]bool) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil && d.Name.Name != "_" {
			out[d.Name.Name] = true
		}
	case *ast.GenDecl:
		for _, sp := range d.Specs {
			recordSpecNames(sp, out)
		}
	}
}

func recordSpecNames(sp ast.Spec, out map[string]bool) {
	switch s := sp.(type) {
	case *ast.TypeSpec:
		out[s.Name.Name] = true
	case *ast.ValueSpec:
		for _, nm := range s.Names {
			if nm.Name != "_" {
				out[nm.Name] = true
			}
		}
	}
}

func indexUnexportedFileDecl(fset *token.FileSet, owner *ast.File, decl ast.Decl, out map[string][]unexportedDecl) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		indexUnexportedFuncDecl(fset, owner, d, out)
	case *ast.GenDecl:
		switch d.Tok {
		case token.TYPE:
			indexUnexportedTypes(fset, owner, d, out)
		case token.CONST:
			indexUnexportedConsts(fset, owner, d, out)
		case token.VAR:
			indexUnexportedVars(fset, owner, d, out)
		}
	}
}

func indexUnexportedFuncDecl(fset *token.FileSet, owner *ast.File, d *ast.FuncDecl, out map[string][]unexportedDecl) {
	if d.Name.IsExported() || d.Name.Name == "_" {
		return
	}
	if d.Recv == nil && d.Name.Name == "init" {
		return
	}
	stub := &ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type}
	if d.Recv == nil {
		out[d.Name.Name] = append(out[d.Name.Name], unexportedDecl{
			owner: owner,
			line:  "ref-func:" + formatASTNode(fset, stub),
			nodes: []ast.Node{stub},
		})
		return
	}
	entry := unexportedDecl{
		owner: owner,
		line:  "ref-method:" + formatASTNode(fset, stub),
		nodes: []ast.Node{stub},
	}
	if recv := recvBaseTypeName(d.Recv); recv != "" {
		recvKey := "method:" + recv + "." + d.Name.Name
		out[recvKey] = append(out[recvKey], entry)
	}
	fallbackKey := "method:" + d.Name.Name
	out[fallbackKey] = append(out[fallbackKey], entry)
}

func recvBaseTypeName(fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	return exprTypeName(fl.List[0].Type)
}

func exprTypeName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

func selectorReceiverTypeName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				e = x.X
				continue
			}
			return ""
		case *ast.CompositeLit:
			return exprTypeName(x.Type)
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
				return exprTypeName(x.Args[0])
			}
			return ""
		case *ast.StarExpr, *ast.IndexExpr, *ast.IndexListExpr:
			return exprTypeName(x)
		default:
			return ""
		}
	}
}

func indexUnexportedVars(fset *token.FileSet, owner *ast.File, gd *ast.GenDecl, out map[string][]unexportedDecl) {
	for idx, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		recordUnexportedValueSpec(fset, owner, token.VAR, idx, vs, vs.Type, vs.Values, out)
	}
}

func indexUnexportedTypes(fset *token.FileSet, owner *ast.File, gd *ast.GenDecl, out map[string][]unexportedDecl) {
	for _, sp := range gd.Specs {
		ts, ok := sp.(*ast.TypeSpec)
		if !ok || ts.Name.IsExported() {
			continue
		}
		clean := &ast.TypeSpec{Name: ts.Name, TypeParams: ts.TypeParams, Assign: ts.Assign, Type: ts.Type}
		out[ts.Name.Name] = append(out[ts.Name.Name], unexportedDecl{
			owner: owner,
			line:  "ref-type:" + formatASTNode(fset, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{clean}}),
			nodes: []ast.Node{clean},
		})
	}
}

func indexUnexportedConsts(fset *token.FileSet, owner *ast.File, gd *ast.GenDecl, out map[string][]unexportedDecl) {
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
		recordUnexportedValueSpec(fset, owner, token.CONST, idx, vs, effType, effVals, out)
	}
}

func recordUnexportedValueSpec(fset *token.FileSet, owner *ast.File, tok token.Token, specIdx int, vs *ast.ValueSpec, effType ast.Expr, effVals []ast.Expr, out map[string][]unexportedDecl) {
	for i, nm := range vs.Names {
		if nm.Name == "_" || nm.IsExported() {
			continue
		}
		val, valNode := exportedValueRHS(fset, tok, specIdx, effType, effVals, len(vs.Names), i)
		var ns []ast.Node
		if effType != nil {
			ns = append(ns, effType)
		}
		if valNode != nil {
			ns = append(ns, valNode)
		}
		out[nm.Name] = append(out[nm.Name], unexportedDecl{
			owner: owner,
			line:  fmt.Sprintf("ref-%s:%s:%s%s", tok, nm.Name, formatASTNode(fset, effType), val),
			nodes: ns,
		})
	}
}

func collectDeclIdentRefs(node ast.Node, unexported map[string][]unexportedDecl, out *[]string) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		return visitDeclIdentNode(n, unexported, out)
	})
}

func visitDeclIdentNode(n ast.Node, unexported map[string][]unexportedDecl, out *[]string) bool {
	switch x := n.(type) {
	case *ast.Field:
		collectExprDeclRefs(x.Type, unexported, out)
		return false
	case *ast.SelectorExpr:
		collectExprDeclRefs(x.X, unexported, out)
		collectSelectorMethodRef(x, unexported, out)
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

func collectSelectorMethodRef(sel *ast.SelectorExpr, unexported map[string][]unexportedDecl, out *[]string) {
	if sel.Sel.IsExported() {
		return
	}
	if recv := selectorReceiverTypeName(sel.X); recv != "" {
		recvKey := "method:" + recv + "." + sel.Sel.Name
		if _, ok := unexported[recvKey]; ok {
			*out = append(*out, recvKey)
			return
		}
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		recvKey := "method:" + id.Name + "." + sel.Sel.Name
		if _, ok := unexported[recvKey]; ok {
			*out = append(*out, recvKey)
			return
		}
	}
	fallbackKey := "method:" + sel.Sel.Name
	if _, ok := unexported[fallbackKey]; ok {
		*out = append(*out, fallbackKey)
	}
}

func collectExprDeclRefs(e ast.Expr, unexported map[string][]unexportedDecl, out *[]string) {
	if e != nil {
		collectDeclIdentRefs(e, unexported, out)
	}
}

func collectFieldListDeclRefs(fl *ast.FieldList, unexported map[string][]unexportedDecl, out *[]string) {
	if fl != nil {
		collectDeclIdentRefs(fl, unexported, out)
	}
}

func referencedExportImports(f *ast.File, nodes []ast.Node, pkgDecls map[string]bool) []string {
	byName, unaliased, out := fileImportMap(f)
	matchedUnaliased := map[string]bool{}
	unresolved := false
	for name := range usedSelectorIdents(nodes) {
		if impPath, ok := byName[name]; ok {
			out = append(out, "import:"+name+"="+impPath)
			matchedUnaliased[impPath] = true
			continue
		}
		if !pkgDecls[name] {
			unresolved = true
		}
	}
	if unresolved {
		for _, impPath := range unaliased {
			if !matchedUnaliased[impPath] {
				out = append(out, "import:?="+impPath)
			}
		}
	}
	return out
}

func fileImportMap(f *ast.File) (map[string]string, []string, []string) {
	byName := map[string]string{}
	var unaliased []string
	var dotImports []string
	for _, imp := range f.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if imp.Name == nil {
			byName[defaultImportName(impPath)] = impPath
			unaliased = append(unaliased, impPath)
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
	return byName, unaliased, dotImports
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
	if isGoVersionTag(base) {
		parent := path.Dir(impPath)
		if parent != "." && parent != "/" {
			base = path.Base(parent)
		}
	}
	if dot := strings.LastIndexByte(base, '.'); dot > 0 && isGoVersionTag(base[dot+1:]) {
		base = base[:dot]
	}
	return base
}

func isGoVersionTag(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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
			if entry := structSpecFieldEntry(fset, sp); entry != "" {
				items = append(items, entry)
			}
		}
	}
	slices.Sort(items)
	return strings.Join(items, "\n")
}

func structSpecFieldEntry(fset *token.FileSet, sp ast.Spec) string {
	ts, ok := sp.(*ast.TypeSpec)
	if !ok {
		return ""
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok || st.Fields == nil {
		return ""
	}
	fields := structFieldLines(fset, ts.Name.Name, st)
	return strings.Join(fields, "\n")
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
