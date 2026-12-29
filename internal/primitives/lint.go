package primitives

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Lint checks references and declared limits. It also checks north-star
// coverage, waiting twins and agent guides unless the project opts out.
func (c *Registry) Lint() []Finding {
	return c.lint(c.config.strict)
}

// LintStrict requires the full checks even when the project sets strict: false.
func (c *Registry) LintStrict() []Finding {
	return c.lint(true)
}

func (c *Registry) lint(strict bool) []Finding {
	l := c.newLinter()
	l.configuredSources()
	owners := map[string][]*Primitive{}
	for _, p := range c.Primitives {
		l.lintPrimitive(p, owners)
	}
	l.checkSharedOwnership(owners)
	l.checkGoOwners(owners)
	l.checkSourceOwners(owners)
	for _, ns := range c.NorthStars {
		l.northStar(ns)
	}
	if strict {
		l.strict()
	}
	slices.SortFunc(l.out, compareFindings)
	return l.out
}

func (c *Registry) newLinter() *linter {
	l := &linter{c: c, tests: map[string]map[string]bool{}}
	l.goLines = sync.OnceValues(func() (goLineCounts, error) { return countGoLines(c.fsys, c.config.directivePrefixes...) })
	l.comments = sync.OnceValues(func() (productionComments, error) {
		return scanProductionComments(c.fsys, c.config.directivePrefixes...)
	})
	l.markdown = sync.OnceValues(func() ([]string, error) { return markdownFiles(c.fsys) })
	return l
}

func (l *linter) lintPrimitive(p *Primitive, owners map[string][]*Primitive) {
	l.p = p
	l.file = p.File
	if parent := parentID(p.ID); parent != "" && l.c.byID[parent] == nil && !l.c.unparsed[parent] {
		l.errf(p.Line, "parent primitive %q has no %s", parent, PrimitiveFile)
	}
	l.lintCode(p, owners)
	for _, ref := range p.Docs {
		if !l.isFile(ref.Value) {
			l.errf(ref.Line, "docs %q is not a file", ref.Value)
		}
	}
	l.lintObligations(p)
	l.imports(p)
	for _, twin := range p.Twins {
		l.twin(twin)
	}
	l.invariants(p)
	l.decisions(p)
}

func (l *linter) lintCode(p *Primitive, owners map[string][]*Primitive) {
	if len(p.Code) == 0 {
		l.errf(p.Line, "missing code: a primitive owns at least one path")
		return
	}
	for _, ref := range p.Code {
		files, err := l.expand(ref.Value)
		if err != nil {
			l.errf(ref.Line, "code %q could not be read in full: %v", ref.Value, err)
		}
		if len(files) == 0 {
			l.errf(ref.Line, "code %q matches no file", ref.Value)
		}
		for _, f := range files {
			if !slices.Contains(owners[f], p) {
				owners[f] = append(owners[f], p)
			}
		}
	}
}

func (l *linter) checkSharedOwnership(owners map[string][]*Primitive) {
	for _, f := range slices.Sorted(maps.Keys(owners)) {
		ps := owners[f]
		for i, a := range ps {
			for _, b := range ps[i+1:] {
				if !related(a.ID, b.ID) {
					l.p = b
					l.file = b.File
					l.errf(b.Line, "%s is claimed by both %s and %s: a file has one owner chain", f, a.ID, b.ID)
				}
			}
		}
	}
}

func compareFindings(a, b Finding) int {
	if n := strings.Compare(a.File, b.File); n != 0 {
		return n
	}
	if a.Line != b.Line {
		return a.Line - b.Line
	}
	return strings.Compare(a.Msg, b.Msg)
}

func related(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}

type linter struct {
	c         *Registry
	p         *Primitive
	file      string
	out       []Finding
	tests     map[string]map[string]bool
	analyzers map[string]bool
	contracts map[string]bool
	goLines   func() (goLineCounts, error)
	comments  func() (productionComments, error)
	markdown  func() ([]string, error)
}

func (l *linter) errf(line int, format string, args ...any) {
	file := l.file
	if file == "" && l.p != nil {
		file = l.p.File
	}
	decoder{file: file, findings: &l.out}.errf(line, format, args...)
}

func (l *linter) isFile(rel string) bool {
	info, err := fs.Stat(l.c.fsys, rel)
	return err == nil && !info.IsDir()
}

func (l *linter) expand(entry string) ([]string, error) {
	var out []string
	if dir, ok := strings.CutSuffix(entry, "/"); ok {
		var unread error
		_ = fs.WalkDir(l.c.fsys, dir, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				if unread == nil && !errors.Is(err, fs.ErrNotExist) {
					unread = err
				}
			case !d.IsDir() && matchesPath(entry, p):
				out = append(out, p)
			}
			return nil
		})
		return out, unread
	}
	matches, err := fs.Glob(l.c.fsys, entry)
	for _, m := range matches {
		if l.isFile(m) && matchesPath(entry, m) {
			out = append(out, m)
		}
	}
	return out, err
}

func (l *linter) imports(p *Primitive) {
	for _, rule := range p.Imports {
		if rule.Deny != "" {
			if _, _, err := resolveImportPackage(l.c.fsys, rule.Deny); err != nil {
				l.errf(rule.Line, "deny %v", err)
			}
		}
		if len(rule.From) == 0 {
			l.errf(rule.Line, "missing from: name the packages the ban applies to")
		}
		for _, from := range rule.From {
			if _, _, err := resolveImportPackage(l.c.fsys, from.Value); err != nil {
				l.errf(from.Line, "from %v", err)
			}
		}
	}
}

func (l *linter) twin(twin Twin) {
	if len(twin.Sites) < 2 {
		l.errf(twin.Line, "twins entry %q names fewer than two sites", twin.Job)
	}
	for _, site := range twin.Sites {
		if site.Path != "" && !l.isFile(site.Path) {
			l.errf(site.Line, "site %q is not a file", site.Path)
		}
	}
	switch twin.Status {
	case "":
	case TwinApart:
		if len(twin.Parity) == 0 {
			l.errf(twin.Line, "twins entry %q is kept apart but names no parity test: list the <package dir>.<TestName> that pins its sites together under parity", twin.Job)
		}
	default:
		l.errf(twin.Line, "status %q for twins entry %q must be apart, or be left out while the sites wait to be merged", twin.Status, twin.Job)
	}
	seen := map[string]bool{}
	for _, ref := range twin.Parity {
		if seen[ref.Value] {
			l.errf(ref.Line, "parity test %q is listed twice", ref.Value)
			continue
		}
		seen[ref.Value] = true
		l.enforcer(Enforcer{Kind: KindTest, Ref: ref.Value, Line: ref.Line})
	}
}

func (l *linter) invariants(p *Primitive) {
	seen := map[string]bool{}
	for _, inv := range p.Invariants {
		l.checkInvariantBase(p, inv, seen)
		l.checkInvariantApplies(p, inv)
	}
}

// checkInvariantBase checks an invariant of p, or of a north star if p is nil.
func (l *linter) checkInvariantBase(p *Primitive, inv Invariant, seen map[string]bool) {
	if seen[inv.ID] {
		l.errf(inv.Line, "invariant %q is declared twice", inv.ID)
	}
	seen[inv.ID] = true
	if len(inv.EnforcedBy) == 0 && inv.Judge == "" {
		l.errf(inv.Line, "invariant %q has no enforced_by and no judge: nothing would notice it break", inv.ID)
	}
	if inv.Judge != "" && !strings.HasSuffix(inv.Judge, "?") {
		l.errf(inv.Line, "judge for %q must be a yes/no question where yes means a violation", inv.ID)
	}
	if inv.Where != "" {
		l.checkInvariantWhere(inv)
	}
	for _, e := range inv.EnforcedBy {
		if e.Kind == KindCheck {
			l.lintCheckEnforcer(e, p, inv)
			continue
		}
		if isSourceCommentKind(e.Kind) {
			l.sourceCommentLimit(e, p, inv)
			continue
		}
		l.enforcer(e)
	}
}

func (l *linter) checkInvariantWhere(inv Invariant) {
	if inv.Judge == "" {
		l.errf(inv.Line, "where for %q requires a judge question", inv.ID)
		return
	}
	if _, err := regexp.Compile(inv.Where); err != nil {
		l.errf(inv.Line, "where for %q is not a valid regular expression: %v", inv.ID, err)
	}
}

func (l *linter) checkInvariantApplies(p *Primitive, inv Invariant) {
	for _, ref := range inv.Applies {
		files, err := l.expand(ref.Value)
		if err != nil {
			l.errf(ref.Line, "applies %q could not be read in full: %v", ref.Value, err)
		}
		if len(files) == 0 {
			l.errf(ref.Line, "applies %q matches no file", ref.Value)
			continue
		}
		if !slices.ContainsFunc(files, func(f string) bool { return !slices.Contains(l.c.Chain(f), p) }) {
			l.errf(ref.Line, "applies %q matches only files %s owns: the rule is shown there already", ref.Value, p.ID)
		}
	}
}

func (l *linter) enforcer(e Enforcer) {
	switch e.Kind {
	case KindTest, KindExhaustive, KindModel:
		l.checkGoTestRef(e, false)
	case KindProperty:
		l.checkGoTestRef(e, true)
	case KindTestFile:
		l.checkTestFileRef(e)
	case KindMaxMarkdownFiles:
		l.markdownLimit(e)
	case KindMaxGoCommentPercent:
		l.commentLimit(e)
	case KindMaxAgentsLines:
		l.agentsLimit(e)
	case KindMaxGoCommentLines, KindMaxGoInternalCommentLines, KindMaxGoDocCommentLines:
		l.productionCommentLimit(e)
	case KindAnalyzer:
		l.checkAnalyzer(e)
	case KindContract:
		if l.contracts == nil {
			l.contracts, _ = catalogRuleIDs(l.c.fsys, l.c.config.catalog.Value)
		}
		if !l.contracts[e.Ref] {
			l.errf(e.Line, "contract rule %q is not in %s", e.Ref, l.c.config.catalog.Value)
		}
	}
}

func (l *linter) configuredSources() {
	cfg := l.c.config
	l.file = cfg.file
	if cfg.dir.Line != 0 {
		if info, err := fs.Stat(l.c.fsys, cfg.dir.Value); err != nil || !info.IsDir() {
			l.errf(cfg.dir.Line, "analyzer root %q is not a directory", cfg.dir.Value)
		}
	}
	var err error
	if cfg.suite.Line != 0 {
		if l.analyzers, err = analyzerImports(l.c.fsys, cfg); err != nil {
			l.errf(cfg.suite.Line, "cannot read analyzer suite %q: %v", cfg.suite.Value, err)
		}
	}
	if cfg.catalog.Line != 0 {
		if l.contracts, err = catalogRuleIDs(l.c.fsys, cfg.catalog.Value); err != nil {
			l.errf(cfg.catalog.Line, "cannot read contract catalog %q: %v", cfg.catalog.Value, err)
		}
	}
	l.lintConfigRefs(cfg)
}

func (l *linter) lintConfigRefs(cfg projectConfig) {
	for _, cr := range cfg.concepts {
		l.lintConceptRef(cr)
	}
	for _, pa := range cfg.pathAliases {
		l.lintConfigPaths(max(1, pa.Line), "path_alias", pa.Paths)
	}
}

func (l *linter) lintConceptRef(cr ConceptRule) {
	line := max(1, cr.Line)
	if cr.Rule != "" {
		owner, id, ok := strings.Cut(cr.Rule, "/")
		if !ok || !l.c.hasRule(owner, id) {
			l.errf(line, "concept %q rule %q does not name an invariant of a primitive or north star", cr.Effect, cr.Rule)
		}
	}
	for _, pid := range cr.Primitives {
		if l.c.Primitive(pid) == nil {
			l.errf(line, "concept %q primitive %q does not exist", cr.Effect, pid)
		}
	}
	l.lintConfigPaths(line, "concept "+strconv.Quote(cr.Effect), cr.Paths)
}

func (l *linter) lintConfigPaths(line int, label string, paths []string) {
	for _, p := range paths {
		clean := strings.TrimRight(p, "/")
		if !projectPath(clean) || !l.pathExists(clean) {
			l.errf(line, "%s path %q does not exist", label, p)
		}
	}
}

func (l *linter) pathExists(rel string) bool {
	if l.c.fsys == nil || !fs.ValidPath(rel) {
		return false
	}
	_, err := fs.Stat(l.c.fsys, rel)
	return err == nil
}

func (l *linter) checkAnalyzer(e Enforcer) {
	cfg := l.c.config
	if !projectPath(e.Ref) || e.Ref == "." {
		l.errf(e.Line, "analyzer %q must be a package relative to %s", e.Ref, cfg.dir.Value)
		return
	}
	if _, _, err := resolveGoPackage(l.c.fsys, path.Join(cfg.dir.Value, e.Ref)); err != nil {
		l.errf(e.Line, "analyzer %q has no package under %s", e.Ref, cfg.dir.Value)
		return
	}
	if l.analyzers == nil {
		l.analyzers, _ = analyzerImports(l.c.fsys, cfg)
	}
	if !l.analyzers[e.Ref] {
		l.errf(e.Line, "analyzer %q is not registered in %s", e.Ref, cfg.suite.Value)
	}
}

func analyzerImports(fsys fs.FS, cfg projectConfig) (map[string]bool, error) {
	imports := map[string]bool{}
	module, err := modulePath(fsys)
	if err != nil {
		return imports, err
	}
	file, err := parseGoFile(fsys, cfg.suite.Value, parser.ImportsOnly)
	if err != nil {
		return imports, err
	}
	prefix := path.Join(module, cfg.dir.Value) + "/"
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if name, ok := strings.CutPrefix(importPath, prefix); err == nil && ok {
			imports[name] = true
		}
	}
	return imports, nil
}

func catalogRuleIDs(fsys fs.FS, catalog string) (map[string]bool, error) {
	ids := map[string]bool{}
	file, err := parseGoFile(fsys, catalog, 0)
	if err != nil {
		return ids, err
	}
	for _, decl := range file.Decls {
		constants, ok := decl.(*ast.GenDecl)
		if ok && constants.Tok == token.CONST {
			recordRuleIDs(ids, constants)
		}
	}
	return ids, nil
}

func recordRuleIDs(ids map[string]bool, constants *ast.GenDecl) {
	for _, spec := range constants.Specs {
		for _, value := range spec.(*ast.ValueSpec).Values {
			lit, ok := value.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			if id, err := strconv.Unquote(lit.Value); err == nil {
				ids[id] = true
			}
		}
	}
}

func parseGoFile(fsys fs.FS, filename string, mode parser.Mode) (*ast.File, error) {
	src, err := fs.ReadFile(fsys, filename)
	if err != nil {
		return nil, err
	}
	return parser.ParseFile(token.NewFileSet(), filename, src, mode|parser.SkipObjectResolution)
}

func (l *linter) checkGoTestRef(e Enforcer, allowFuzz bool) {
	i := strings.LastIndex(e.Ref, ".")
	if i < 0 {
		if allowFuzz {
			l.errf(e.Line, "%s %q must be <package dir>.<TestName|FuzzName>", e.Kind, e.Ref)
		} else {
			l.errf(e.Line, "%s %q must be <package dir>.<TestName>", e.Kind, e.Ref)
		}
		return
	}
	dir, name := e.Ref[:i], e.Ref[i+1:]
	if dir != path.Clean(dir) || strings.ContainsAny(dir, `*?[\`) {
		l.errf(e.Line, "%s %q must name a plain package directory", e.Kind, e.Ref)
		return
	}
	if !l.testsIn(dir)[name] {
		l.errf(e.Line, "%s %s does not exist in %s", e.Kind, name, dir)
		return
	}
	if !allowFuzz && !isTestName(name) {
		l.errf(e.Line, "%s %s is a Fuzz function; only property accepts Fuzz*", e.Kind, name)
	}
}

// checkTestFileRef checks a test in a language other than Go: the file is
// a test file of its language, and a test named after "::" is one the
// file declares and its runner runs.
func (l *linter) checkTestFileRef(e Enforcer) {
	file, name, named := strings.Cut(e.Ref, "::")
	ad := adapterForPath(l.c.languages, file)
	switch {
	case !fs.ValidPath(file) || file == ".":
		l.errf(e.Line, "%s %q must be <test file> or <test file>::<test name>", e.Kind, e.Ref)
	case ad != nil && ad.Name() == "go":
		l.errf(e.Line, "%s %q names a Go file: use test with <package dir>.<TestName>", e.Kind, e.Ref)
	case !l.isFile(file):
		l.errf(e.Line, "%s %s is not a file", e.Kind, file)
	case ad == nil || !ad.IsTestFile(file):
		l.errf(e.Line, "%s %s is not a test file of a language the registry reads", e.Kind, file)
	case named:
		l.checkTestFileName(e, ad, file, name)
	}
}

func (l *linter) checkTestFileName(e Enforcer, ad LanguageAdapter, file, name string) {
	lister, ok := ad.(TestLister)
	if !ok {
		l.errf(e.Line, "%s %q names a test, and tests in %s files cannot be listed: name the file alone", e.Kind, e.Ref, ad.Name())
		return
	}
	src, err := fs.ReadFile(l.c.fsys, file)
	if err != nil {
		l.errf(e.Line, "cannot read %s: %v", file, err)
		return
	}
	if name == "" || !namesTest(lister.TestNames(file, src), name) {
		l.errf(e.Line, "%s %q does not run in %s", e.Kind, name, file)
	}
}

func (l *linter) testsIn(dir string) map[string]bool {
	if names, ok := l.tests[dir]; ok {
		return names
	}
	names := map[string]bool{}
	files, _ := fs.Glob(l.c.fsys, path.Join(dir, "*_test.go"))
	for _, f := range files {
		if base := path.Base(f); strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
			continue
		}
		file, _ := parseGoFile(l.c.fsys, f, 0)
		if file == nil {
			continue
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && (isTestName(fn.Name.Name) || isFuzzName(fn.Name.Name)) {
				names[fn.Name.Name] = true
			}
		}
	}
	l.tests[dir] = names
	return names
}

func isTestName(name string) bool {
	return hasGoTestPrefix(name, "Test")
}

func isFuzzName(name string) bool {
	return hasGoTestPrefix(name, "Fuzz")
}

func hasGoTestPrefix(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

func (l *linter) decisions(p *Primitive) {
	ids := map[string]bool{}
	for _, d := range p.Decisions {
		if ids[d.ID] {
			l.errf(d.Line, "decision %q is declared twice", d.ID)
		}
		ids[d.ID] = true
	}
	for _, d := range p.Decisions {
		if d.Date != "" {
			if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
				l.errf(d.Line, "date %q for %q must be YYYY-MM-DD", d.Date, d.ID)
			}
		}
		switch d.Status {
		case StatusAccepted:
			if d.SupersededBy != "" {
				l.errf(d.Line, "decision %q is accepted but names superseded_by", d.ID)
			}
		case StatusSuperseded:
			if !ids[d.SupersededBy] || d.SupersededBy == d.ID {
				l.errf(d.Line, "decision %q is superseded: superseded_by must name another decision of this primitive", d.ID)
			}
		case "":
		default:
			l.errf(d.Line, "status %q for %q must be accepted or superseded", d.Status, d.ID)
		}
		for _, ref := range d.Upholds {
			if l.c.Invariant(p, ref.Value) == nil {
				l.errf(ref.Line, "upholds %q names no invariant (use <id>, or <primitive>/<id> for another primitive)", ref.Value)
			}
		}
	}
}

// Invariant resolves an invariant reference made from p: a bare id is
// p's own, <primitive>/<id> reaches another primitive.
func (c *Registry) Invariant(p *Primitive, ref string) *Invariant {
	if prim, id, ok := strings.Cut(ref, "/"); ok {
		p, ref = c.byID[prim], id
	}
	if p == nil {
		return nil
	}
	for i := range p.Invariants {
		if p.Invariants[i].ID == ref {
			return &p.Invariants[i]
		}
	}
	return nil
}
