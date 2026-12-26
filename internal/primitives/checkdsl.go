package primitives

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	CheckForbidCall       = "forbid_call"
	CheckRequireCall      = "require_call"
	CheckForbidTypeAssert = "forbid_type_assert"
	CheckCallOrder        = "call_order"
	CheckLockOrder        = "lock_order"
	CheckNoCallUnderLock  = "no_call_under_lock"
	CheckSymbolPin        = "symbol_pin"
	CheckForbidPattern    = "forbid_pattern"
	CheckFileParity       = "file_parity"
)

// CheckSpec is a parsed declarative structural check expression from an
// invariant's `enforced_by: - check:` entry.
type CheckSpec struct {
	Op         string
	Args       []string
	First      string
	Second     []string
	SymbolKind string
	Pattern    string
	ParityA    string
	ParityB    string
	In         []string
	Func       string
	Exclude    []string
}

// ParseCheckSpec parses one canonical `check:` expression into a CheckSpec.
func ParseCheckSpec(raw string) (CheckSpec, error) {
	s := strings.TrimSpace(raw)
	openIdx := strings.IndexByte(s, '(')
	if openIdx <= 0 {
		return CheckSpec{}, fmt.Errorf("check %q must start with <op>(...)", raw)
	}
	op := strings.TrimSpace(s[:openIdx])
	closeIdx := matchingParen(s, openIdx)
	if closeIdx < 0 {
		return CheckSpec{}, fmt.Errorf("check %q has unbalanced parentheses", raw)
	}
	inner := strings.TrimSpace(s[openIdx+1 : closeIdx])
	rest := strings.TrimSpace(s[closeIdx+1:])
	spec := CheckSpec{Op: op}
	if err := parseCheckBody(&spec, inner); err != nil {
		return CheckSpec{}, err
	}
	if err := parseCheckModifiers(&spec, rest); err != nil {
		return CheckSpec{}, err
	}
	return spec, nil
}

func matchingParen(s string, open int) int {
	depth := 0
	inQuote := byte(0)
	escaped := false
	for i := open; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuote != 0 {
			if c == '\\' && inQuote == '"' {
				escaped = true
			} else if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			inQuote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func parseCheckBody(spec *CheckSpec, inner string) error {
	if inner == "" {
		return fmt.Errorf("check %s requires arguments inside (...)", spec.Op)
	}
	switch spec.Op {
	case CheckForbidCall, CheckRequireCall, CheckForbidTypeAssert:
		spec.Args = splitTrimmed(inner, ",")
		if len(spec.Args) == 0 {
			return fmt.Errorf("check %s requires at least one target", spec.Op)
		}
	case CheckCallOrder:
		return parseRelationBody(spec, inner, "<", false)
	case CheckLockOrder:
		return parseRelationBody(spec, inner, "<", true)
	case CheckNoCallUnderLock:
		return parseRelationBody(spec, inner, "->", true)
	case CheckSymbolPin:
		return parseSymbolPinBody(spec, inner)
	case CheckForbidPattern:
		return parsePatternBody(spec, inner)
	case CheckFileParity:
		return parseParityBody(spec, inner)
	default:
		return fmt.Errorf("unknown check op %q (allowed: forbid_call, require_call, forbid_type_assert, call_order, lock_order, no_call_under_lock, symbol_pin, forbid_pattern, file_parity)", spec.Op)
	}
	return nil
}

func parseRelationBody(spec *CheckSpec, inner, sep string, allowMany bool) error {
	left, right, ok := strings.Cut(inner, sep)
	if !ok {
		return fmt.Errorf("check %s requires %q separator", spec.Op, sep)
	}
	spec.First = strings.TrimSpace(left)
	spec.Second = splitTrimmed(right, ",")
	if spec.First == "" || len(spec.Second) == 0 {
		return fmt.Errorf("check %s requires non-empty operands around %q", spec.Op, sep)
	}
	if !allowMany && len(spec.Second) != 1 {
		return fmt.Errorf("check %s takes exactly one right-hand target", spec.Op)
	}
	return nil
}

func parseSymbolPinBody(spec *CheckSpec, inner string) error {
	kind, rest, ok := strings.Cut(inner, ":")
	if !ok {
		return fmt.Errorf("check symbol_pin requires <var|const|type|func>: <names...>")
	}
	spec.SymbolKind = strings.TrimSpace(kind)
	if !slices.Contains([]string{"var", "const", "type", "func"}, spec.SymbolKind) {
		return fmt.Errorf("check symbol_pin kind %q must be var, const, type, or func", spec.SymbolKind)
	}
	spec.Args = splitTrimmed(rest, ",")
	if len(spec.Args) == 0 {
		return fmt.Errorf("check symbol_pin requires at least one symbol name")
	}
	return nil
}

func parsePatternBody(spec *CheckSpec, inner string) error {
	pat, err := unquotePattern(inner)
	if err != nil {
		return fmt.Errorf("check forbid_pattern invalid quoted regex: %w", err)
	}
	if pat == "" {
		return fmt.Errorf("check forbid_pattern requires a non-empty regular expression")
	}
	if _, err := regexp.Compile(pat); err != nil {
		return fmt.Errorf("check forbid_pattern invalid regex %q: %w", pat, err)
	}
	spec.Pattern = pat
	return nil
}

func unquotePattern(raw string) (string, error) {
	if len(raw) >= 2 && ((raw[0] == '`' && raw[len(raw)-1] == '`') || (raw[0] == '\'' && raw[len(raw)-1] == '\'')) {
		return raw[1 : len(raw)-1], nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		body := raw[1 : len(raw)-1]
		var b strings.Builder
		b.Grow(len(body))
		for i := 0; i < len(body); i++ {
			if body[i] == '\\' && i+1 < len(body) && (body[i+1] == '"' || body[i+1] == '\\') {
				b.WriteByte(body[i+1])
				i++
				continue
			}
			b.WriteByte(body[i])
		}
		return b.String(), nil
	}
	if strings.HasPrefix(raw, `"`) || strings.HasPrefix(raw, "`") || strings.HasPrefix(raw, "'") {
		return "", fmt.Errorf("unterminated quote in %q", raw)
	}
	return raw, nil
}

func parseParityBody(spec *CheckSpec, inner string) error {
	a, b, ok := strings.Cut(inner, "==")
	if !ok {
		return fmt.Errorf("check file_parity requires <pathA> == <pathB>")
	}
	spec.ParityA = strings.TrimSpace(a)
	spec.ParityB = strings.TrimSpace(b)
	if spec.ParityA == "" || spec.ParityB == "" {
		return fmt.Errorf("check file_parity requires two file paths")
	}
	return nil
}

func parseCheckModifiers(spec *CheckSpec, rest string) error {
	if rest == "" {
		return nil
	}
	tokens := strings.Fields(rest)
	for i := 0; i < len(tokens); {
		next, err := applyCheckModifier(spec, tokens, i)
		if err != nil {
			return err
		}
		i = next
	}
	if spec.Op == CheckFileParity && (len(spec.In) > 0 || spec.Func != "" || len(spec.Exclude) > 0) {
		return fmt.Errorf("check file_parity does not accept in, func=, or exclude=")
	}
	return nil
}

func applyCheckModifier(spec *CheckSpec, tokens []string, i int) (int, error) {
	tok := tokens[i]
	switch {
	case tok == "in":
		paths, next := collectPathArgs(tokens, i+1)
		if len(paths) == 0 {
			return 0, fmt.Errorf("check %s: 'in' requires at least one path", spec.Op)
		}
		spec.In = append(spec.In, paths...)
		return next, nil
	case strings.HasPrefix(tok, "func="):
		val := strings.TrimPrefix(tok, "func=")
		if val == "" {
			return 0, fmt.Errorf("check %s: func= requires a function name", spec.Op)
		}
		spec.Func = val
		return i + 1, nil
	case strings.HasPrefix(tok, "exclude="):
		ex := splitTrimmed(strings.TrimPrefix(tok, "exclude="), ",")
		if len(ex) == 0 {
			return 0, fmt.Errorf("check %s: exclude= requires at least one path", spec.Op)
		}
		spec.Exclude = append(spec.Exclude, ex...)
		return i + 1, nil
	default:
		return 0, fmt.Errorf("check %s: unexpected token %q", spec.Op, tok)
	}
}

func collectPathArgs(tokens []string, start int) ([]string, int) {
	var out []string
	i := start
	for i < len(tokens) {
		t := tokens[i]
		if t == "in" || strings.HasPrefix(t, "func=") || strings.HasPrefix(t, "exclude=") {
			break
		}
		for _, part := range splitTrimmed(t, ",") {
			out = append(out, part)
		}
		i++
	}
	return out, i
}

func splitTrimmed(s, sep string) []string {
	var out []string
	for part := range strings.SplitSeq(s, sep) {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (l *linter) lintCheckEnforcer(e Enforcer, p *Primitive, inv Invariant) {
	spec, err := ParseCheckSpec(e.Ref)
	if err != nil {
		l.errf(e.Line, "%v", err)
		return
	}
	if spec.Op == CheckFileParity {
		l.lintFileParity(e.Line, spec)
		return
	}
	scope := spec.In
	for _, ref := range spec.In {
		l.verifyCheckPath(e.Line, "in", ref)
	}
	for _, ref := range spec.Exclude {
		l.verifyCheckPath(e.Line, "exclude", ref)
	}
	if len(scope) == 0 {
		scope = defaultCheckScope(p, inv)
	}
	if len(scope) == 0 {
		l.errf(e.Line, "check %s has no target paths: add 'in <path>'", spec.Op)
		return
	}
	for _, msg := range EvaluateCheckWithLanguages(l.c.fsys, spec, scope, l.c.languages) {
		l.errf(e.Line, "check %s failed: %s", spec.Op, msg)
	}
}

func (l *linter) verifyCheckPath(line int, label, ref string) {
	files, err := l.expand(ref)
	if err != nil {
		l.errf(line, "check %s %q could not be read: %v", label, ref, err)
		return
	}
	if len(files) == 0 {
		l.errf(line, "check %s %q matches no file", label, ref)
	}
}

func (l *linter) lintFileParity(line int, spec CheckSpec) {
	if !l.isFile(spec.ParityA) {
		l.errf(line, "check file_parity: %q is not a file", spec.ParityA)
		return
	}
	if !l.isFile(spec.ParityB) {
		l.errf(line, "check file_parity: %q is not a file", spec.ParityB)
		return
	}
	for _, msg := range evalFileParity(l.c.fsys, spec) {
		l.errf(line, "check file_parity failed: %s", msg)
	}
}

func defaultCheckScope(p *Primitive, inv Invariant) []string {
	var out []string
	if p != nil {
		for _, r := range p.Code {
			out = append(out, r.Value)
		}
	}
	for _, r := range inv.Applies {
		out = append(out, r.Value)
	}
	return out
}

// EvaluateCheck runs a parsed CheckSpec against files in fsys using the default
// language adapters and returns any violation messages.
func EvaluateCheck(fsys fs.FS, spec CheckSpec, defaultScope []string) []string {
	return EvaluateCheckWithLanguages(fsys, spec, defaultScope, DefaultLanguages())
}

// EvaluateCheckWithLanguages runs a parsed CheckSpec against files in fsys using
// the supplied language adapters for comment blanking on polyglot checks.
func EvaluateCheckWithLanguages(fsys fs.FS, spec CheckSpec, defaultScope []string, langs []LanguageAdapter) []string {
	if spec.Op == CheckFileParity {
		return evalFileParity(fsys, spec)
	}
	scope := spec.In
	if len(scope) == 0 {
		scope = defaultScope
	}
	if spec.Op == CheckForbidPattern {
		return evalForbidPattern(fsys, spec, scope, langs)
	}
	pkg, targetFiles, err := loadCheckGoScope(fsys, scope, spec.Exclude)
	if err != nil {
		return []string{err.Error()}
	}
	if len(targetFiles) == 0 {
		return []string{"no production Go files in check scope"}
	}
	return dispatchGoCheck(pkg, targetFiles, spec)
}

func dispatchGoCheck(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	switch spec.Op {
	case CheckForbidCall:
		return evalForbidCall(pkg, targetFiles, spec)
	case CheckRequireCall:
		return evalRequireCall(pkg, targetFiles, spec)
	case CheckForbidTypeAssert:
		return evalForbidTypeAssert(pkg, targetFiles, spec)
	case CheckCallOrder:
		return evalCallOrder(pkg, targetFiles, spec)
	case CheckLockOrder:
		return evalLockOrder(pkg, targetFiles, spec)
	case CheckNoCallUnderLock:
		return evalNoCallUnderLock(pkg, targetFiles, spec)
	case CheckSymbolPin:
		return evalSymbolPin(pkg, targetFiles, spec)
	default:
		return []string{fmt.Sprintf("unsupported check op %q", spec.Op)}
	}
}

type checkFuncInfo struct {
	file    string
	dir     string
	recv    string
	name    string
	decl    *ast.FuncDecl
	imports importAliases
}

type importAliases struct {
	byAlias map[string]string // alias -> full import path
	dotPkgs []string
}

type pkgVarInit struct {
	file    string
	expr    ast.Expr
	imports importAliases
}

type checkGoPkg struct {
	fset         *token.FileSet
	files        map[string]*ast.File
	fileImports  map[string]importAliases
	funcsByDir   map[string]map[string][]*checkFuncInfo
	pkgVarsByDir map[string]map[string][]pkgVarInit
}

func loadCheckGoScope(fsys fs.FS, scope, exclude []string) (*checkGoPkg, []string, error) {
	targetFiles, err := expandCheckFiles(fsys, scope, exclude, true)
	if err != nil {
		return nil, nil, err
	}
	dirs := map[string]bool{}
	for _, f := range targetFiles {
		dirs[path.Dir(f)] = true
	}
	pkg := &checkGoPkg{
		fset:         token.NewFileSet(),
		files:        map[string]*ast.File{},
		fileImports:  map[string]importAliases{},
		funcsByDir:   map[string]map[string][]*checkFuncInfo{},
		pkgVarsByDir: map[string]map[string][]pkgVarInit{},
	}
	for dir := range dirs {
		if err := pkg.loadDir(fsys, dir); err != nil {
			return nil, nil, err
		}
	}
	return pkg, targetFiles, nil
}

func (p *checkGoPkg) loadDir(fsys fs.FS, dir string) error {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}
	if p.funcsByDir[dir] == nil {
		p.funcsByDir[dir] = map[string][]*checkFuncInfo{}
	}
	if p.pkgVarsByDir[dir] == nil {
		p.pkgVarsByDir[dir] = map[string][]pkgVarInit{}
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		rel := path.Join(dir, name)
		if err := p.loadFile(fsys, dir, rel); err != nil {
			return err
		}
	}
	return nil
}

func (p *checkGoPkg) loadFile(fsys fs.FS, dir, rel string) error {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(p.fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse %s: %w", rel, err)
	}
	aliases := parseImportAliases(f)
	p.files[rel] = f
	p.fileImports[rel] = aliases
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			info := &checkFuncInfo{
				file:    rel,
				dir:     dir,
				recv:    recvTypeName(d),
				name:    d.Name.Name,
				decl:    d,
				imports: aliases,
			}
			p.funcsByDir[dir][info.name] = append(p.funcsByDir[dir][info.name], info)
		case *ast.GenDecl:
			p.recordPkgVarInits(dir, rel, d, aliases)
		}
	}
	return nil
}

func (p *checkGoPkg) recordPkgVarInits(dir, rel string, d *ast.GenDecl, aliases importAliases) {
	if d.Tok != token.VAR {
		return
	}
	for _, sp := range d.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, nm := range vs.Names {
			if i < len(vs.Values) {
				p.pkgVarsByDir[dir][nm.Name] = append(p.pkgVarsByDir[dir][nm.Name], pkgVarInit{
					file:    rel,
					expr:    vs.Values[i],
					imports: aliases,
				})
			}
		}
	}
}

func parseImportAliases(f *ast.File) importAliases {
	out := importAliases{byAlias: map[string]string{}}
	for _, spec := range f.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name != nil {
			if spec.Name.Name == "." {
				out.dotPkgs = append(out.dotPkgs, impPath)
				continue
			}
			if spec.Name.Name != "_" {
				out.byAlias[spec.Name.Name] = impPath
			}
			continue
		}
		out.byAlias[path.Base(impPath)] = impPath
	}
	return out
}

func recvTypeName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	return baseIdentName(fn.Recv.List[0].Type)
}

func baseIdentName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return baseIdentName(x.X)
	case *ast.ParenExpr:
		return baseIdentName(x.X)
	case *ast.ArrayType:
		return baseIdentName(x.Elt)
	case *ast.MapType:
		return baseIdentName(x.Value)
	case *ast.ChanType:
		return baseIdentName(x.Value)
	case *ast.IndexExpr:
		return baseIdentName(x.X)
	case *ast.IndexListExpr:
		return baseIdentName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	}
	return ""
}

func expandCheckFiles(fsys fs.FS, scope, exclude []string, goOnly bool) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, entry := range scope {
		files, err := expandScopeEntry(fsys, entry)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if seen[f] || isExcludedPath(f, exclude) {
				continue
			}
			if goOnly && (!strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go")) {
				continue
			}
			seen[f] = true
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out, nil
}

func expandScopeEntry(fsys fs.FS, entry string) ([]string, error) {
	var out []string
	if dir, ok := strings.CutSuffix(entry, "/"); ok {
		err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && p != dir && skipProseDir(d.Name()) {
				return fs.SkipDir
			}
			if !d.IsDir() {
				out = append(out, p)
			}
			return nil
		})
		return out, err
	}
	matches, err := fs.Glob(fsys, entry)
	for _, m := range matches {
		if info, statErr := fs.Stat(fsys, m); statErr == nil && !info.IsDir() {
			out = append(out, m)
		}
	}
	return out, err
}

func isExcludedPath(file string, exclude []string) bool {
	for _, ex := range exclude {
		if matchesPath(ex, file) {
			return true
		}
	}
	return false
}

// --- Callee resolution with import-alias & dot-import support ---

func unwrapCallFun(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
}

func resolveCallNames(call *ast.CallExpr, imp importAliases) (raw string, canonical string, sel string) {
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.Ident:
		if len(imp.dotPkgs) == 1 {
			return fn.Name, imp.dotPkgs[0] + "." + fn.Name, fn.Name
		}
		return fn.Name, fn.Name, fn.Name
	case *ast.SelectorExpr:
		sel = "." + fn.Sel.Name
		if id, ok := unwrapCallFun(fn.X).(*ast.Ident); ok {
			raw = id.Name + "." + fn.Sel.Name
			if full, isImp := imp.byAlias[id.Name]; isImp {
				return raw, full + "." + fn.Sel.Name, sel
			}
			return raw, raw, sel
		}
		if inner, ok := unwrapCallFun(fn.X).(*ast.SelectorExpr); ok {
			raw = inner.Sel.Name + "." + fn.Sel.Name
			return raw, raw, sel
		}
		return sel, sel, sel
	}
	return "", "", ""
}

func callMatchesTarget(call *ast.CallExpr, imp importAliases, target string) bool {
	raw, canonical, sel := resolveCallNames(call, imp)
	if raw == "" && canonical == "" && sel == "" {
		return false
	}
	if pkg, ok := strings.CutSuffix(target, ".*"); ok {
		return matchesPkgPrefix(canonical, pkg) || matchesPkgPrefix(raw, pkg)
	}
	if strings.HasPrefix(target, ".") {
		return sel == target
	}
	if canonical == target || raw == target {
		return true
	}
	return matchesUnqualifiedPkgCall(raw, canonical, imp, target)
}

func matchesUnqualifiedPkgCall(raw, canonical string, imp importAliases, target string) bool {
	pkg, fn, ok := strings.Cut(target, ".")
	if !ok || strings.Contains(pkg, "/") {
		return false
	}
	if strings.HasSuffix(canonical, "/"+pkg+"."+fn) || canonical == pkg+"."+fn {
		return true
	}
	for _, dot := range imp.dotPkgs {
		if (dot == pkg || path.Base(dot) == pkg) && raw == fn {
			return true
		}
	}
	return false
}

func matchesPkgPrefix(canonical, pkg string) bool {
	i := strings.LastIndexByte(canonical, '.')
	if i <= 0 {
		return false
	}
	prefix := canonical[:i]
	return prefix == pkg || strings.HasSuffix(prefix, "/"+pkg)
}

func matchingTargetFuncs(pkg *checkGoPkg, targetFiles []string, name string) []*checkFuncInfo {
	wantRecv, wantName, hasRecv := strings.Cut(name, ".")
	if !hasRecv {
		wantRecv, wantName = "", name
	}
	fileSet := map[string]bool{}
	for _, f := range targetFiles {
		fileSet[f] = true
	}
	var out []*checkFuncInfo
	for _, f := range targetFiles {
		dir := path.Dir(f)
		for _, info := range pkg.funcsByDir[dir][wantName] {
			if !fileSet[info.file] {
				continue
			}
			if wantRecv != "" && info.recv != wantRecv {
				continue
			}
			out = append(out, info)
		}
	}
	return out
}

func (p *checkGoPkg) samePkgCallees(dir string, call *ast.CallExpr, imp importAliases) []*checkFuncInfo {
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.Ident:
		return p.funcsByDir[dir][fn.Name]
	case *ast.SelectorExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			if _, isImp := imp.byAlias[id.Name]; isImp {
				return nil
			}
		}
		var methods []*checkFuncInfo
		for _, info := range p.funcsByDir[dir][fn.Sel.Name] {
			if info.recv != "" {
				methods = append(methods, info)
			}
		}
		return methods
	}
	return nil
}

func isDeadFalseIf(n ast.Node) bool {
	ifStmt, ok := n.(*ast.IfStmt)
	if !ok {
		return false
	}
	id, ok := ifStmt.Cond.(*ast.Ident)
	return ok && id.Name == "false"
}

type callHit struct {
	file string
	line int
	call *ast.CallExpr
	imp  importAliases
}

func (p *checkGoPkg) walkLiveCalls(node ast.Node, file string, imp importAliases, fn func(callHit)) {
	ast.Inspect(node, func(n ast.Node) bool {
		if isDeadFalseIf(n) {
			ifStmt := n.(*ast.IfStmt)
			if ifStmt.Else != nil {
				p.walkLiveCalls(ifStmt.Else, file, imp, fn)
			}
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			fn(callHit{file: file, line: p.fset.Position(call.Pos()).Line, call: call, imp: imp})
		}
		return true
	})
}

func (p *checkGoPkg) collectTransitiveCalls(root *checkFuncInfo, visited map[*checkFuncInfo]bool, out *[]callHit) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	p.walkLiveCalls(root.decl.Body, root.file, root.imports, func(h callHit) {
		*out = append(*out, h)
		for _, helper := range p.samePkgCallees(root.dir, h.call, h.imp) {
			p.collectTransitiveCalls(helper, visited, out)
		}
		if id, ok := h.call.Fun.(*ast.Ident); ok {
			for _, pv := range p.pkgVarsByDir[root.dir][id.Name] {
				p.walkLiveCalls(pv.expr, pv.file, pv.imports, func(vh callHit) {
					*out = append(*out, vh)
				})
			}
		}
	})
}

// --- Op 1: forbid_call ---

func evalForbidCall(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	var hits []callHit
	var refs []identRefHit
	if spec.Func != "" {
		fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
		if len(fns) == 0 {
			return []string{fmt.Sprintf("target function %q not found", spec.Func)}
		}
		for _, fn := range fns {
			pkg.collectTransitiveCalls(fn, map[*checkFuncInfo]bool{}, &hits)
			pkg.collectTransitiveIdentRefs(fn, map[*checkFuncInfo]bool{}, &refs)
		}
	} else {
		for _, f := range targetFiles {
			pkg.walkLiveCalls(pkg.files[f], f, pkg.fileImports[f], func(h callHit) {
				hits = append(hits, h)
			})
			pkg.walkLiveValueRefs(pkg.files[f], f, pkg.fileImports[f], func(r identRefHit) {
				refs = append(refs, r)
			})
		}
	}
	return collectForbidCallViolations(hits, refs, spec.Args)
}

type identRefHit struct {
	file string
	line int
	expr ast.Expr
	imp  importAliases
}

func (p *checkGoPkg) walkLiveValueRefs(node ast.Node, file string, imp importAliases, fn func(identRefHit)) {
	callFuns := map[ast.Node]bool{}
	hasDot := len(imp.dotPkgs) > 0
	ast.Inspect(node, func(n ast.Node) bool {
		if isDeadFalseIf(n) {
			if ifStmt := n.(*ast.IfStmt); ifStmt.Else != nil {
				p.walkLiveValueRefs(ifStmt.Else, file, imp, fn)
			}
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			callFuns[call.Fun] = true
		}
		p.emitValueRef(n, file, imp, hasDot, callFuns, fn)
		return true
	})
}

func (p *checkGoPkg) emitValueRef(n ast.Node, file string, imp importAliases, hasDot bool, callFuns map[ast.Node]bool, fn func(identRefHit)) {
	if callFuns[n] {
		return
	}
	switch x := n.(type) {
	case *ast.SelectorExpr:
		fn(identRefHit{file: file, line: p.fset.Position(x.Pos()).Line, expr: x, imp: imp})
	case *ast.Ident:
		if hasDot {
			fn(identRefHit{file: file, line: p.fset.Position(x.Pos()).Line, expr: x, imp: imp})
		}
	}
}

func (p *checkGoPkg) collectTransitiveIdentRefs(root *checkFuncInfo, visited map[*checkFuncInfo]bool, out *[]identRefHit) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	p.walkLiveValueRefs(root.decl.Body, root.file, root.imports, func(r identRefHit) {
		*out = append(*out, r)
	})
	p.walkLiveCalls(root.decl.Body, root.file, root.imports, func(h callHit) {
		for _, helper := range p.samePkgCallees(root.dir, h.call, h.imp) {
			p.collectTransitiveIdentRefs(helper, visited, out)
		}
		if id, ok := h.call.Fun.(*ast.Ident); ok {
			for _, pv := range p.pkgVarsByDir[root.dir][id.Name] {
				p.walkLiveValueRefs(pv.expr, pv.file, pv.imports, func(r identRefHit) {
					*out = append(*out, r)
				})
			}
		}
	})
}

func collectForbidCallViolations(hits []callHit, refs []identRefHit, targets []string) []string {
	seen := map[string]bool{}
	var violations []string
	add := func(msg string) {
		if !seen[msg] {
			seen[msg] = true
			violations = append(violations, msg)
		}
	}
	for _, h := range hits {
		for _, target := range targets {
			if callMatchesTarget(h.call, h.imp, target) {
				add(fmt.Sprintf("%s:%d: forbidden call %s", h.file, h.line, target))
			}
		}
	}
	for _, r := range refs {
		synth := &ast.CallExpr{Fun: r.expr}
		for _, target := range targets {
			if callMatchesTarget(synth, r.imp, target) {
				add(fmt.Sprintf("%s:%d: forbidden function reference %s", r.file, r.line, target))
			}
		}
	}
	return violations
}

// --- Op 2: require_call ---

func evalRequireCall(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	var hits []callHit
	if spec.Func != "" {
		fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
		if len(fns) == 0 {
			return []string{fmt.Sprintf("target function %q not found", spec.Func)}
		}
		for _, fn := range fns {
			pkg.collectTransitiveCalls(fn, map[*checkFuncInfo]bool{}, &hits)
		}
	} else {
		for _, f := range targetFiles {
			pkg.walkLiveCalls(pkg.files[f], f, pkg.fileImports[f], func(h callHit) {
				hits = append(hits, h)
			})
		}
	}
	var violations []string
	for _, target := range spec.Args {
		found := slices.ContainsFunc(hits, func(h callHit) bool {
			return callMatchesTarget(h.call, h.imp, target)
		})
		if !found {
			violations = append(violations, fmt.Sprintf("required call %s not found", target))
		}
	}
	return violations
}

// --- Op 3: forbid_type_assert ---

func evalForbidTypeAssert(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	var violations []string
	if spec.Func != "" {
		fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
		if len(fns) == 0 {
			return []string{fmt.Sprintf("target function %q not found", spec.Func)}
		}
		visited := map[*checkFuncInfo]bool{}
		var reachable []*checkFuncInfo
		for _, fn := range fns {
			pkg.collectTransitiveFuncs(fn, visited, &reachable)
		}
		for _, fn := range reachable {
			violations = append(violations, checkTypeAssertsInNode(pkg.fset, fn.file, fn.decl, spec.Args)...)
		}
		return violations
	}
	for _, f := range targetFiles {
		violations = append(violations, checkTypeAssertsInNode(pkg.fset, f, pkg.files[f], spec.Args)...)
	}
	return violations
}

func (p *checkGoPkg) collectTransitiveFuncs(root *checkFuncInfo, visited map[*checkFuncInfo]bool, out *[]*checkFuncInfo) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	*out = append(*out, root)
	p.walkLiveCalls(root.decl.Body, root.file, root.imports, func(h callHit) {
		for _, helper := range p.samePkgCallees(root.dir, h.call, h.imp) {
			p.collectTransitiveFuncs(helper, visited, out)
		}
	})
}

func checkTypeAssertsInNode(fset *token.FileSet, file string, root ast.Node, targets []string) []string {
	varTypes := collectVarTypeHints(root)
	var violations []string
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeAssertExpr:
			if typeAssertMatches(x, varTypes, targets) {
				line := fset.Position(x.Pos()).Line
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden type assertion", file, line))
			}
		case *ast.TypeSwitchStmt:
			violations = append(violations, typeSwitchCaseViolations(fset, file, x, targets)...)
		}
		return true
	})
	return violations
}

func typeSwitchCaseViolations(fset *token.FileSet, file string, ts *ast.TypeSwitchStmt, targets []string) []string {
	if ts.Body == nil || slices.Contains(targets, "*") {
		return nil
	}
	var out []string
	for _, stmt := range ts.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, typ := range cc.List {
			if typeExprMatchesTarget(typ, targets) {
				line := fset.Position(typ.Pos()).Line
				out = append(out, fmt.Sprintf("%s:%d: forbidden type assertion", file, line))
				break
			}
		}
	}
	return out
}

func targetBaseName(want string) string {
	w := strings.ToLower(want)
	if _, after, ok := strings.Cut(w, "."); ok {
		return after
	}
	return w
}

func typeExprMatchesTarget(e ast.Expr, targets []string) bool {
	if e == nil {
		return false
	}
	name := baseIdentName(e)
	if name == "" {
		return false
	}
	for _, want := range targets {
		if strings.EqualFold(name, targetBaseName(want)) {
			return true
		}
	}
	return false
}

func collectVarTypeHints(root ast.Node) map[string]string {
	hints := map[string]string{}
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Field:
			tname := baseIdentName(x.Type)
			for _, nm := range x.Names {
				hints[nm.Name] = tname
			}
		case *ast.ValueSpec:
			collectValueSpecHints(x, hints)
		case *ast.AssignStmt:
			propagateAssignHints(x, hints)
		}
		return true
	})
	return hints
}

func collectValueSpecHints(x *ast.ValueSpec, hints map[string]string) {
	tname := baseIdentName(x.Type)
	for i, nm := range x.Names {
		if tname != "" && tname != "any" {
			hints[nm.Name] = tname
			continue
		}
		if i < len(x.Values) {
			if src := exprTargetName(x.Values[i]); src != "" {
				if hints[src] != "" {
					hints[nm.Name] = hints[src]
				} else {
					hints[nm.Name] = src
				}
			}
		}
	}
}

func propagateAssignHints(a *ast.AssignStmt, hints map[string]string) {
	if len(a.Lhs) != len(a.Rhs) {
		return
	}
	for i := range a.Lhs {
		lid, ok := a.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		if src := exprTargetName(a.Rhs[i]); src != "" {
			if hints[src] != "" {
				hints[lid.Name] = hints[src]
			} else {
				hints[lid.Name] = src
			}
		}
	}
}

func typeAssertMatches(ta *ast.TypeAssertExpr, varTypes map[string]string, targets []string) bool {
	if slices.Contains(targets, "*") || typeExprMatchesTarget(ta.Type, targets) {
		return true
	}
	names := exprAllTargetNames(ta.X)
	for _, want := range targets {
		w := targetBaseName(want)
		for _, ident := range names {
			hint := varTypes[ident]
			if strings.EqualFold(hint, w) || strings.Contains(strings.ToLower(hint), w) || strings.Contains(strings.ToLower(ident), w) {
				return true
			}
		}
	}
	return false
}

func exprTargetName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.ParenExpr:
		return exprTargetName(x.X)
	case *ast.IndexExpr:
		return exprTargetName(x.X)
	case *ast.CallExpr:
		if len(x.Args) == 1 {
			if fn := exprTargetName(x.Fun); fn == "any" || fn == "interface" {
				return exprTargetName(x.Args[0])
			}
		}
		return exprTargetName(x.Fun)
	}
	return ""
}

func exprAllTargetNames(e ast.Expr) []string {
	var out []string
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			out = append(out, x.Name)
		case *ast.SelectorExpr:
			out = append(out, x.Sel.Name)
		}
		return true
	})
	return out
}

// --- Op 4: call_order ---

func evalCallOrder(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
	if spec.Func == "" {
		return []string{"call_order requires func=<FuncName>"}
	}
	if len(fns) == 0 {
		return []string{fmt.Sprintf("target function %q not found", spec.Func)}
	}
	var violations []string
	for _, fn := range fns {
		w := &callOrderWalker{
			pkg:     pkg,
			fn:      fn,
			first:   spec.First,
			second:  spec.Second[0],
			seenMsg: map[string]bool{},
		}
		w.walkBlock(fn.decl.Body, false, true)
		switch {
		case len(w.violations) > 0:
			violations = append(violations, w.violations...)
		case !w.sawFirst:
			violations = append(violations, fmt.Sprintf("%s: %s never synchronously calls %s", fn.file, fn.name, spec.First))
		case !w.sawSecond:
			violations = append(violations, fmt.Sprintf("%s: %s never calls %s", fn.file, fn.name, spec.Second[0]))
		}
	}
	return violations
}

type callOrderWalker struct {
	pkg        *checkGoPkg
	fn         *checkFuncInfo
	first      string
	second     string
	sawFirst   bool
	sawSecond  bool
	seenMsg    map[string]bool
	violations []string
}

func (w *callOrderWalker) addViolation(msg string) {
	if !w.seenMsg[msg] {
		w.seenMsg[msg] = true
		w.violations = append(w.violations, msg)
	}
}

func (w *callOrderWalker) walkBlock(block *ast.BlockStmt, seen, sync bool) bool {
	if block == nil {
		return seen
	}
	cur := seen
	for _, st := range block.List {
		cur = w.walkStmt(st, cur, sync)
	}
	return cur
}

func (w *callOrderWalker) walkStmt(stmt ast.Stmt, seen, sync bool) bool {
	if stmt == nil {
		return seen
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return w.walkBlock(s, seen, sync)
	case *ast.IfStmt:
		return w.walkIfStmt(s, seen, sync)
	case *ast.SwitchStmt:
		return w.walkSwitchStmt(s.Init, s.Tag, s.Body, seen, sync)
	case *ast.TypeSwitchStmt:
		return w.walkSwitchStmt(s.Init, s.Assign, s.Body, seen, sync)
	case *ast.SelectStmt:
		return w.walkSwitchStmt(nil, nil, s.Body, seen, sync)
	case *ast.ForStmt:
		return w.walkForStmt(s, seen, sync)
	case *ast.RangeStmt:
		return w.walkRangeStmt(s, seen, sync)
	case *ast.DeferStmt:
		return w.walkDeferOrGo(s.Call, seen, sync)
	case *ast.GoStmt:
		return w.walkDeferOrGo(s.Call, seen, sync)
	case *ast.LabeledStmt:
		return w.walkStmt(s.Stmt, seen, sync)
	default:
		return w.walkLeafStmt(stmt, seen, sync)
	}
}

func (w *callOrderWalker) walkLeafStmt(stmt ast.Stmt, seen, sync bool) bool {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return w.walkExpr(s.X, seen, sync)
	case *ast.AssignStmt:
		seen = w.walkExprs(s.Lhs, seen, sync)
		return w.walkExprs(s.Rhs, seen, sync)
	case *ast.ReturnStmt:
		return w.walkExprs(s.Results, seen, sync)
	case *ast.SendStmt:
		seen = w.walkExpr(s.Chan, seen, sync)
		return w.walkExpr(s.Value, seen, sync)
	case *ast.IncDecStmt:
		return w.walkExpr(s.X, seen, sync)
	case *ast.DeclStmt:
		return w.walkDeclStmt(s, seen, sync)
	}
	return seen
}

func (w *callOrderWalker) walkDeclStmt(s *ast.DeclStmt, seen, sync bool) bool {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return seen
	}
	for _, sp := range gd.Specs {
		if vs, ok := sp.(*ast.ValueSpec); ok {
			seen = w.walkExprs(vs.Values, seen, sync)
		}
	}
	return seen
}

func (w *callOrderWalker) walkDeferOrGo(call *ast.CallExpr, seen, sync bool) bool {
	if call == nil {
		return seen
	}
	seen = w.walkExprs(call.Args, seen, sync)
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		w.walkBlock(fl.Body, seen, false)
		return seen
	}
	w.visitCall(call, seen, false)
	return seen
}

func (w *callOrderWalker) walkIfStmt(s *ast.IfStmt, seen, sync bool) bool {
	if s.Init != nil {
		seen = w.walkStmt(s.Init, seen, sync)
	}
	if isDeadFalseIf(s) {
		if s.Else != nil {
			return w.walkStmt(s.Else, seen, sync)
		}
		return seen
	}
	seen = w.walkExpr(s.Cond, seen, sync)
	thenSeen := w.walkBlock(s.Body, seen, sync)
	if s.Else == nil {
		return seen
	}
	elseSeen := w.walkStmt(s.Else, seen, sync)
	return mergeIfSeen(seen, thenSeen, elseSeen, stmtTerminates(s.Body), stmtTerminates(s.Else))
}

func mergeIfSeen(before, thenSeen, elseSeen, thenStops, elseStops bool) bool {
	switch {
	case thenStops && !elseStops:
		return elseSeen
	case elseStops && !thenStops:
		return thenSeen
	case !thenStops && !elseStops:
		return thenSeen && elseSeen
	default:
		return before
	}
}

func (w *callOrderWalker) walkSwitchStmt(init ast.Stmt, header ast.Node, body *ast.BlockStmt, seen, sync bool) bool {
	if init != nil {
		seen = w.walkStmt(init, seen, sync)
	}
	switch h := header.(type) {
	case ast.Expr:
		seen = w.walkExpr(h, seen, sync)
	case ast.Stmt:
		seen = w.walkStmt(h, seen, sync)
	}
	return w.walkClauses(body, seen, sync)
}

func (w *callOrderWalker) walkClauses(body *ast.BlockStmt, seen, sync bool) bool {
	if body == nil {
		return seen
	}
	hasDefault, allSeen := false, true
	for _, st := range body.List {
		stmts, isDef := clauseBodyAndDefault(st)
		hasDefault = hasDefault || isDef
		cur := seen
		for _, sub := range stmts {
			cur = w.walkStmt(sub, cur, sync)
		}
		if !(len(stmts) > 0 && stmtReturns(stmts[len(stmts)-1])) && !cur {
			allSeen = false
		}
	}
	if hasDefault && allSeen {
		return true
	}
	return seen
}

func clauseBodyAndDefault(stmt ast.Stmt) ([]ast.Stmt, bool) {
	switch c := stmt.(type) {
	case *ast.CaseClause:
		return c.Body, c.List == nil
	case *ast.CommClause:
		return c.Body, c.Comm == nil
	}
	return nil, false
}

func stmtReturns(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BlockStmt:
		return len(s.List) > 0 && stmtReturns(s.List[len(s.List)-1])
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	}
	return false
}

func (w *callOrderWalker) walkForStmt(s *ast.ForStmt, seen, sync bool) bool {
	if s.Init != nil {
		seen = w.walkStmt(s.Init, seen, sync)
	}
	if s.Cond != nil {
		seen = w.walkExpr(s.Cond, seen, sync)
	}
	w.walkBlock(s.Body, seen, sync)
	if s.Post != nil {
		w.walkStmt(s.Post, seen, sync)
	}
	return seen
}

func (w *callOrderWalker) walkRangeStmt(s *ast.RangeStmt, seen, sync bool) bool {
	seen = w.walkExpr(s.X, seen, sync)
	w.walkBlock(s.Body, seen, sync)
	return seen
}

func (w *callOrderWalker) walkExprs(exprs []ast.Expr, seen, sync bool) bool {
	for _, e := range exprs {
		seen = w.walkExpr(e, seen, sync)
	}
	return seen
}

func (w *callOrderWalker) walkExpr(e ast.Expr, seen, sync bool) bool {
	if e == nil {
		return seen
	}
	switch x := e.(type) {
	case *ast.CallExpr:
		return w.walkCallExpr(x, seen, sync)
	case *ast.FuncLit:
		w.walkBlock(x.Body, seen, false)
		return seen
	case *ast.BinaryExpr:
		seen = w.walkExpr(x.X, seen, sync)
		rhsSeen := w.walkExpr(x.Y, seen, sync)
		if x.Op == token.LAND || x.Op == token.LOR {
			return seen
		}
		return rhsSeen
	default:
		return w.walkSubExpr(e, seen, sync)
	}
}

func (w *callOrderWalker) walkSubExpr(e ast.Expr, seen, sync bool) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.walkExpr(x.X, seen, sync)
	case *ast.UnaryExpr:
		return w.walkExpr(x.X, seen, sync)
	case *ast.StarExpr:
		return w.walkExpr(x.X, seen, sync)
	case *ast.SelectorExpr:
		return w.walkExpr(x.X, seen, sync)
	case *ast.TypeAssertExpr:
		return w.walkExpr(x.X, seen, sync)
	case *ast.IndexExpr:
		seen = w.walkExpr(x.X, seen, sync)
		return w.walkExpr(x.Index, seen, sync)
	case *ast.IndexListExpr:
		seen = w.walkExpr(x.X, seen, sync)
		return w.walkExprs(x.Indices, seen, sync)
	case *ast.SliceExpr:
		return w.walkExprs([]ast.Expr{x.X, x.Low, x.High, x.Max}, seen, sync)
	case *ast.CompositeLit:
		return w.walkExprs(x.Elts, seen, sync)
	case *ast.KeyValueExpr:
		seen = w.walkExpr(x.Key, seen, sync)
		return w.walkExpr(x.Value, seen, sync)
	case *ast.Ellipsis:
		return w.walkExpr(x.Elt, seen, sync)
	}
	return seen
}

func (w *callOrderWalker) walkCallExpr(call *ast.CallExpr, seen, sync bool) bool {
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		seen = w.walkExprs(call.Args, seen, sync)
		return w.walkBlock(fl.Body, seen, sync)
	}
	seen = w.walkExpr(call.Fun, seen, sync)
	seen = w.walkExprs(call.Args, seen, sync)
	return w.visitCall(call, seen, sync)
}

func (w *callOrderWalker) visitCall(call *ast.CallExpr, seen, sync bool) bool {
	reachesSecond := w.pkg.callReachesTarget(w.fn, call, w.second)
	reachesFirst := sync && w.pkg.callReachesTarget(w.fn, call, w.first)
	if reachesSecond {
		w.sawSecond = true
		if !seen {
			line := w.pkg.fset.Position(call.Pos()).Line
			if reachesFirst {
				w.addViolation(fmt.Sprintf("%s: %s only reaches %s inside %s (line %d), not before it", w.fn.file, w.fn.name, w.first, w.second, line))
			} else {
				w.addViolation(fmt.Sprintf("%s:%d: %s calls %s before %s", w.fn.file, line, w.fn.name, w.second, w.first))
			}
		}
		return seen
	}
	if reachesFirst {
		w.sawFirst = true
		return true
	}
	return seen
}

func (p *checkGoPkg) callReachesTarget(fn *checkFuncInfo, call *ast.CallExpr, target string) bool {
	if callMatchesTarget(call, fn.imports, target) {
		return true
	}
	for _, helper := range p.samePkgCallees(fn.dir, call, fn.imports) {
		var sub []callHit
		p.collectTransitiveCalls(helper, map[*checkFuncInfo]bool{}, &sub)
		if slices.ContainsFunc(sub, func(sh callHit) bool { return callMatchesTarget(sh.call, sh.imp, target) }) {
			return true
		}
	}
	return false
}

// --- Op 5 & 6: lock_order and no_call_under_lock ---

func evalLockOrder(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	return evalLockRule(pkg, targetFiles, spec.Func, func(fn *checkFuncInfo) *lockWalker {
		return &lockWalker{pkg: pkg, fn: fn, orderFirst: spec.First, orderAfter: spec.Second}
	})
}

func evalNoCallUnderLock(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	return evalLockRule(pkg, targetFiles, spec.Func, func(fn *checkFuncInfo) *lockWalker {
		return &lockWalker{pkg: pkg, fn: fn, heldLock: spec.First, forbidCalls: spec.Second}
	})
}

func evalLockRule(pkg *checkGoPkg, targetFiles []string, funcName string, makeWalker func(*checkFuncInfo) *lockWalker) []string {
	fns := allOrNamedFuncs(pkg, targetFiles, funcName)
	if funcName != "" && len(fns) == 0 {
		return []string{fmt.Sprintf("target function %q not found", funcName)}
	}
	var violations []string
	for _, fn := range fns {
		w := makeWalker(fn)
		w.walkBlock(fn.decl.Body, map[string]bool{}, map[string]bool{}, map[*checkFuncInfo]bool{fn: true})
		violations = append(violations, w.violations...)
	}
	return violations
}

func allOrNamedFuncs(pkg *checkGoPkg, targetFiles []string, funcName string) []*checkFuncInfo {
	if funcName != "" {
		return matchingTargetFuncs(pkg, targetFiles, funcName)
	}
	fileSet := map[string]bool{}
	for _, f := range targetFiles {
		fileSet[f] = true
	}
	var out []*checkFuncInfo
	seen := map[*checkFuncInfo]bool{}
	for _, f := range targetFiles {
		for _, list := range pkg.funcsByDir[path.Dir(f)] {
			for _, info := range list {
				if fileSet[info.file] && !seen[info] && info.decl.Body != nil {
					seen[info] = true
					out = append(out, info)
				}
			}
		}
	}
	return out
}

type lockWalker struct {
	pkg         *checkGoPkg
	fn          *checkFuncInfo
	orderFirst  string
	orderAfter  []string
	heldLock    string
	forbidCalls []string
	localFns    map[string]*ast.FuncLit
	violations  []string
}

func (w *lockWalker) walkBlock(block *ast.BlockStmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) map[string]bool {
	if block == nil {
		return held
	}
	local := cloneStringBoolMap(held)
	for _, stmt := range block.List {
		w.walkStmt(stmt, local, deferred, stack)
	}
	return local
}

func (w *lockWalker) walkStmt(stmt ast.Stmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	switch s := stmt.(type) {
	case *ast.DeferStmt:
		if name, isUnlock := lockOpName(s.Call); isUnlock {
			deferred[name] = true
			return
		}
		w.inspectExprCalls(s.Call, held, deferred, stack)
	case *ast.GoStmt:
		w.walkGoStmt(s, held, deferred, stack)
	case *ast.AssignStmt:
		w.walkAssignStmt(s, held, deferred, stack)
	case *ast.ExprStmt:
		w.handleCallEffects(s.X, held, deferred, stack)
	case *ast.IfStmt:
		w.walkIfStmt(s, held, deferred, stack)
	case *ast.BlockStmt:
		after := w.walkBlock(s, held, deferred, stack)
		if !stmtTerminates(s) {
			replaceBoolMap(held, after)
		}
	case *ast.ForStmt:
		after := w.walkBlock(s.Body, held, deferred, stack)
		mergeEscapingLocks(held, after, deferred, false)
	case *ast.RangeStmt:
		after := w.walkBlock(s.Body, held, deferred, stack)
		mergeEscapingLocks(held, after, deferred, false)
	case *ast.SwitchStmt:
		w.walkClauseBlock(s.Body, held, deferred, stack)
	case *ast.TypeSwitchStmt:
		w.walkClauseBlock(s.Body, held, deferred, stack)
	case *ast.SelectStmt:
		w.walkClauseBlock(s.Body, held, deferred, stack)
	default:
		w.inspectExprCalls(stmt, held, deferred, stack)
	}
}

func (w *lockWalker) walkAssignStmt(s *ast.AssignStmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	if len(s.Lhs) == len(s.Rhs) {
		for i := range s.Lhs {
			id, okID := s.Lhs[i].(*ast.Ident)
			fl, okFL := s.Rhs[i].(*ast.FuncLit)
			if okID && okFL {
				if w.localFns == nil {
					w.localFns = map[string]*ast.FuncLit{}
				}
				w.localFns[id.Name] = fl
				continue
			}
			w.inspectExprCalls(s.Rhs[i], held, deferred, stack)
		}
		return
	}
	w.inspectExprCalls(s, held, deferred, stack)
}

func (w *lockWalker) walkGoStmt(s *ast.GoStmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	for _, arg := range s.Call.Args {
		w.inspectExprCalls(arg, held, deferred, stack)
	}
	if fl, ok := unwrapCallFun(s.Call.Fun).(*ast.FuncLit); ok {
		w.walkBlock(fl.Body, map[string]bool{}, map[string]bool{}, stack)
	}
}

func (w *lockWalker) walkIfStmt(s *ast.IfStmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	if s.Init != nil {
		w.walkStmt(s.Init, held, deferred, stack)
	}
	w.inspectExprCalls(s.Cond, held, deferred, stack)
	thenHeld := w.walkBlock(s.Body, held, deferred, stack)
	thenStops := stmtTerminates(s.Body)
	if s.Else == nil {
		mergeEscapingLocks(held, thenHeld, deferred, thenStops)
		return
	}
	elseHeld := cloneStringBoolMap(held)
	w.walkStmt(s.Else, elseHeld, deferred, stack)
	elseStops := stmtTerminates(s.Else)
	mergeIfElseLocks(held, thenHeld, elseHeld, deferred, thenStops, elseStops)
}

func mergeIfElseLocks(held, thenHeld, elseHeld, deferred map[string]bool, thenStops, elseStops bool) {
	switch {
	case thenStops && !elseStops:
		replaceBoolMap(held, elseHeld)
	case elseStops && !thenStops:
		replaceBoolMap(held, thenHeld)
	case !thenStops && !elseStops:
		for k := range held {
			if !thenHeld[k] && !elseHeld[k] {
				delete(held, k)
			}
		}
		mergeEscapingLocks(held, thenHeld, deferred, false)
		mergeEscapingLocks(held, elseHeld, deferred, false)
	}
}

func mergeEscapingLocks(outer, inner, deferred map[string]bool, terminates bool) {
	if terminates {
		return
	}
	for k := range inner {
		outer[k] = true
	}
	for k := range deferred {
		if inner[k] {
			outer[k] = true
		}
	}
}

func replaceBoolMap(dst, src map[string]bool) {
	for k := range dst {
		delete(dst, k)
	}
	for k, v := range src {
		dst[k] = v
	}
}

func stmtTerminates(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.BlockStmt:
		if len(s.List) == 0 {
			return false
		}
		return stmtTerminates(s.List[len(s.List)-1])
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	}
	return false
}

func (w *lockWalker) walkClauseBlock(body *ast.BlockStmt, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		stmts := clauseStmts(stmt)
		if stmts == nil {
			continue
		}
		local := cloneStringBoolMap(held)
		for _, sub := range stmts {
			w.walkStmt(sub, local, deferred, stack)
		}
		stops := len(stmts) > 0 && stmtTerminates(stmts[len(stmts)-1])
		mergeEscapingLocks(held, local, deferred, stops)
	}
}

func clauseStmts(stmt ast.Stmt) []ast.Stmt {
	switch c := stmt.(type) {
	case *ast.CaseClause:
		return c.Body
	case *ast.CommClause:
		return c.Body
	}
	return nil
}

func (w *lockWalker) handleCallEffects(expr ast.Expr, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		w.inspectExprCalls(expr, held, deferred, stack)
		return
	}
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		w.walkBlock(fl.Body, held, map[string]bool{}, stack)
		return
	}
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok && w.localFns != nil {
		if fl := w.localFns[id.Name]; fl != nil {
			w.walkBlock(fl.Body, held, map[string]bool{}, stack)
			return
		}
	}
	if name, kind := lockOpName(call); name != "" {
		w.applyLockOp(call, name, kind, held)
		return
	}
	w.inspectExprCalls(call, held, deferred, stack)
}

func (w *lockWalker) applyLockOp(call *ast.CallExpr, name string, isUnlock bool, held map[string]bool) {
	if isUnlock {
		delete(held, name)
		return
	}
	if w.orderFirst != "" && matchesFirstLock(name, w.orderFirst, w.orderAfter) {
		for h := range held {
			if slices.ContainsFunc(w.orderAfter, func(after string) bool { return lockMatches(h, after) }) {
				line := w.pkg.fset.Position(call.Pos()).Line
				w.violations = append(w.violations, fmt.Sprintf("%s:%d: lock %s acquired while holding %s", w.fn.file, line, name, h))
			}
		}
	}
	held[name] = true
}

func matchesFirstLock(got, first string, after []string) bool {
	if !strings.Contains(first, ".") && slices.ContainsFunc(after, func(a string) bool { return strings.HasSuffix(a, "."+first) }) {
		return got == first
	}
	return lockMatches(got, first)
}

func (w *lockWalker) inspectExprCalls(node ast.Node, held, deferred map[string]bool, stack map[*checkFuncInfo]bool) {
	if node == nil || len(held) == 0 {
		return
	}
	iife := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if isDeadFalseIf(n) {
			return false
		}
		if fl, ok := n.(*ast.FuncLit); ok && !iife[fl] {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
			iife[fl] = true
			w.walkBlock(fl.Body, held, map[string]bool{}, stack)
			return false
		}
		w.visitExprCall(call, held, stack)
		return true
	})
}

func (w *lockWalker) visitExprCall(call *ast.CallExpr, held map[string]bool, stack map[*checkFuncInfo]bool) {
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok && w.localFns != nil {
		if fl := w.localFns[id.Name]; fl != nil {
			w.walkBlock(fl.Body, held, map[string]bool{}, stack)
			return
		}
	}
	if name, isUnlock := lockOpName(call); name != "" && !isUnlock {
		w.applyLockOp(call, name, false, cloneStringBoolMap(held))
		return
	}
	h := callHit{file: w.fn.file, line: w.pkg.fset.Position(call.Pos()).Line, call: call, imp: w.fn.imports}
	w.checkCallWhileHeld(h, held, stack)
}

func (w *lockWalker) checkCallWhileHeld(h callHit, held map[string]bool, stack map[*checkFuncInfo]bool) {
	if w.heldLock != "" && hasHeldLock(held, w.heldLock) {
		for _, target := range w.forbidCalls {
			if callMatchesTarget(h.call, h.imp, target) {
				w.violations = append(w.violations, fmt.Sprintf("%s:%d: calls %s while holding %s", h.file, h.line, target, w.heldLock))
			}
		}
	}
	for _, helper := range w.pkg.samePkgCallees(w.fn.dir, h.call, h.imp) {
		if stack[helper] || helper.decl.Body == nil {
			continue
		}
		stack[helper] = true
		sub := &lockWalker{
			pkg:         w.pkg,
			fn:          helper,
			orderFirst:  w.orderFirst,
			orderAfter:  w.orderAfter,
			heldLock:    w.heldLock,
			forbidCalls: w.forbidCalls,
		}
		sub.walkBlock(helper.decl.Body, held, map[string]bool{}, stack)
		w.violations = append(w.violations, sub.violations...)
		delete(stack, helper)
	}
}

func lockOpName(call *ast.CallExpr) (lockName string, isUnlock bool) {
	sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	switch sel.Sel.Name {
	case "Lock", "RLock":
		return lockExprName(sel.X), false
	case "Unlock", "RUnlock":
		return lockExprName(sel.X), true
	}
	return "", false
}

func lockExprName(e ast.Expr) string {
	switch x := unwrapCallFun(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if left := lockExprName(x.X); left != "" {
			return left + "." + x.Sel.Name
		}
		return x.Sel.Name
	}
	return ""
}

func lockMatches(got, want string) bool {
	if got == want {
		return true
	}
	return strings.HasSuffix(got, "."+want)
}

func hasHeldLock(held map[string]bool, want string) bool {
	for h := range held {
		if lockMatches(h, want) {
			return true
		}
	}
	return false
}

func cloneStringBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// --- Op 7: symbol_pin ---

func evalSymbolPin(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	found := map[string]bool{}
	for _, f := range targetFiles {
		collectPinnedDecls(pkg.files[f], spec.SymbolKind, found)
	}
	var violations []string
	for _, want := range spec.Args {
		if !found[want] {
			violations = append(violations, fmt.Sprintf("pinned %s %q not found", spec.SymbolKind, want))
		}
	}
	return violations
}

func collectPinnedDecls(file *ast.File, kind string, found map[string]bool) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if kind == "func" && d.Recv == nil {
				found[d.Name.Name] = true
			}
		case *ast.GenDecl:
			collectGenDeclSymbols(d, kind, found)
		}
	}
}

func collectGenDeclSymbols(d *ast.GenDecl, kind string, found map[string]bool) {
	if (kind == "var" && d.Tok != token.VAR) ||
		(kind == "const" && d.Tok != token.CONST) ||
		(kind == "type" && d.Tok != token.TYPE) ||
		kind == "func" {
		return
	}
	for _, s := range d.Specs {
		switch sp := s.(type) {
		case *ast.ValueSpec:
			for _, nm := range sp.Names {
				found[nm.Name] = true
			}
		case *ast.TypeSpec:
			found[sp.Name.Name] = true
		}
	}
}

// --- Op 8: forbid_pattern ---

func evalForbidPattern(fsys fs.FS, spec CheckSpec, scope []string, langs []LanguageAdapter) []string {
	re, err := regexp.Compile(spec.Pattern)
	if err != nil {
		return []string{err.Error()}
	}
	files, err := expandCheckFiles(fsys, scope, spec.Exclude, false)
	if err != nil {
		return []string{err.Error()}
	}
	if len(files) == 0 {
		return []string{"no files in check scope"}
	}
	if len(langs) == 0 {
		langs = DefaultLanguages()
	}
	var violations []string
	for _, f := range files {
		src, err := fs.ReadFile(fsys, f)
		if err != nil {
			continue
		}
		scan := src
		if ad := adapterForPath(langs, f); ad != nil && !patternTargetsComment(ad, spec.Pattern) {
			scan = ad.BlankComments(f, src)
		}
		for idx, line := range strings.Split(string(scan), "\n") {
			if re.MatchString(strings.TrimSuffix(line, "\r")) {
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden pattern %q", f, idx+1, spec.Pattern))
			}
		}
	}
	return violations
}

// --- Op 9: file_parity ---

func evalFileParity(fsys fs.FS, spec CheckSpec) []string {
	a, errA := fs.ReadFile(fsys, spec.ParityA)
	if errA != nil {
		return []string{fmt.Sprintf("read %s: %v", spec.ParityA, errA)}
	}
	b, errB := fs.ReadFile(fsys, spec.ParityB)
	if errB != nil {
		return []string{fmt.Sprintf("read %s: %v", spec.ParityB, errB)}
	}
	if !bytes.Equal(a, b) {
		return []string{fmt.Sprintf("%s and %s differ in content", spec.ParityA, spec.ParityB)}
	}
	return nil
}
