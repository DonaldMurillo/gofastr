package primitives

import (
	"bytes"
	"fmt"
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
	case CheckForbidCall, CheckRequireCall:
		return parseTargetArgs(spec, inner, validCallTarget, "call")
	case CheckForbidTypeAssert:
		return parseTargetArgs(spec, inner, validTypeTarget, "type")
	case CheckCallOrder:
		return parseRelationBody(spec, inner, "<", false, validCallTarget, validCallTarget)
	case CheckLockOrder:
		return parseRelationBody(spec, inner, "<", true, validLockTarget, validLockTarget)
	case CheckNoCallUnderLock:
		return parseRelationBody(spec, inner, "->", true, validLockTarget, validCallTarget)
	case CheckSymbolPin:
		return parseSymbolPinBody(spec, inner)
	case CheckForbidPattern:
		return parsePatternBody(spec, inner)
	case CheckFileParity:
		return parseParityBody(spec, inner)
	default:
		return fmt.Errorf("unknown check op %q (allowed: forbid_call, require_call, forbid_type_assert, call_order, lock_order, no_call_under_lock, symbol_pin, forbid_pattern, file_parity)", spec.Op)
	}
}

func parseTargetArgs(spec *CheckSpec, inner string, valid func(string) bool, kind string) error {
	spec.Args = splitTrimmed(inner, ",")
	if len(spec.Args) == 0 {
		return fmt.Errorf("check %s requires at least one target", spec.Op)
	}
	for _, arg := range spec.Args {
		if !valid(arg) {
			return fmt.Errorf("check %s: invalid %s target %q", spec.Op, kind, arg)
		}
	}
	return nil
}

func validCallTarget(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t\r\n()") {
		return false
	}
	return !strings.HasSuffix(s, ".")
}

func validTypeTarget(s string) bool {
	if s == "*" {
		return true
	}
	if s == "" || strings.HasPrefix(s, "*") || strings.ContainsAny(s, " \t\r\n()") {
		return false
	}
	return !strings.HasSuffix(s, ".")
}

func validLockTarget(s string) bool {
	if !validCallTarget(s) {
		return false
	}
	for _, suf := range []string{".Lock", ".RLock", ".Unlock", ".RUnlock", ".TryLock", ".TryRLock"} {
		if strings.HasSuffix(s, suf) {
			return false
		}
	}
	return true
}

func validSymbolTarget(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n().*")
}

func parseRelationBody(spec *CheckSpec, inner, sep string, allowMany bool, validLeft, validRight func(string) bool) error {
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
	if !validLeft(spec.First) {
		return fmt.Errorf("check %s: invalid left target %q", spec.Op, spec.First)
	}
	for _, rhs := range spec.Second {
		if !validRight(rhs) {
			return fmt.Errorf("check %s: invalid right target %q", spec.Op, rhs)
		}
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
	for _, arg := range spec.Args {
		if !validSymbolTarget(arg) {
			return fmt.Errorf("check symbol_pin: invalid symbol name %q", arg)
		}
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
	if spec.Op == CheckSymbolPin && spec.Func != "" {
		return fmt.Errorf("check symbol_pin does not accept func=")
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
		if spec.Func != "" {
			return 0, fmt.Errorf("check %s: duplicate func= modifier", spec.Op)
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
	byAlias  map[string]string
	dotPkgs  []string
	shadowed map[string]bool
}

type pkgVarInit struct {
	file    string
	expr    ast.Expr
	imports importAliases
}

type checkGoPkg struct {
	fset                  *token.FileSet
	modPath               string
	importPkgNames        map[string]string
	files                 map[string]*ast.File
	fileImports           map[string]importAliases
	funcsByDir            map[string]map[string][]*checkFuncInfo
	pkgVarsByDir          map[string]map[string][]pkgVarInit
	pkgDeclNamesByDir     map[string]map[string]bool
	structFieldsByDir     map[string]map[string]map[string]string
	structFieldOrderByDir map[string]map[string][]string
	structEmbedsByDir     map[string]map[string][]string
	typeAliasesByDir      map[string]map[string]string
	typeNamesByDir        map[string]map[string]bool
	ifaceNamesByDir       map[string]map[string]bool
	collectionTypesByDir  map[string]map[string]bool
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
		fset:                  token.NewFileSet(),
		modPath:               readGoModulePath(fsys),
		importPkgNames:        map[string]string{},
		files:                 map[string]*ast.File{},
		fileImports:           map[string]importAliases{},
		funcsByDir:            map[string]map[string][]*checkFuncInfo{},
		pkgVarsByDir:          map[string]map[string][]pkgVarInit{},
		pkgDeclNamesByDir:     map[string]map[string]bool{},
		structFieldsByDir:     map[string]map[string]map[string]string{},
		structFieldOrderByDir: map[string]map[string][]string{},
		structEmbedsByDir:     map[string]map[string][]string{},
		typeAliasesByDir:      map[string]map[string]string{},
		typeNamesByDir:        map[string]map[string]bool{},
		ifaceNamesByDir:       map[string]map[string]bool{},
		collectionTypesByDir:  map[string]map[string]bool{},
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
	p.initDirMaps(dir)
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

func (p *checkGoPkg) initDirMaps(dir string) {
	if p.funcsByDir[dir] == nil {
		p.funcsByDir[dir] = map[string][]*checkFuncInfo{}
	}
	if p.pkgVarsByDir[dir] == nil {
		p.pkgVarsByDir[dir] = map[string][]pkgVarInit{}
	}
	if p.pkgDeclNamesByDir[dir] == nil {
		p.pkgDeclNamesByDir[dir] = map[string]bool{}
	}
	if p.structFieldsByDir[dir] == nil {
		p.structFieldsByDir[dir] = map[string]map[string]string{}
	}
	if p.structFieldOrderByDir[dir] == nil {
		p.structFieldOrderByDir[dir] = map[string][]string{}
	}
	if p.structEmbedsByDir[dir] == nil {
		p.structEmbedsByDir[dir] = map[string][]string{}
	}
	if p.typeAliasesByDir[dir] == nil {
		p.typeAliasesByDir[dir] = map[string]string{}
	}
	if p.typeNamesByDir[dir] == nil {
		p.typeNamesByDir[dir] = map[string]bool{}
	}
	if p.ifaceNamesByDir[dir] == nil {
		p.ifaceNamesByDir[dir] = map[string]bool{}
	}
	if p.collectionTypesByDir[dir] == nil {
		p.collectionTypesByDir[dir] = map[string]bool{}
	}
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
	aliases := p.parseImportAliases(fsys, f)
	p.files[rel] = f
	p.fileImports[rel] = aliases
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				d.Body = &ast.BlockStmt{}
			}
			info := &checkFuncInfo{
				file:    rel,
				dir:     dir,
				recv:    recvTypeName(d),
				name:    d.Name.Name,
				decl:    d,
				imports: aliases,
			}
			p.funcsByDir[dir][info.name] = append(p.funcsByDir[dir][info.name], info)
			if info.recv == "" && info.name != "_" {
				p.pkgDeclNamesByDir[dir][info.name] = true
			}
		case *ast.GenDecl:
			p.recordPkgDeclNames(dir, d)
			p.recordPkgVarInits(dir, rel, d, aliases)
			p.recordPkgTypeDecls(dir, d)
		}
	}
	return nil
}

func (p *checkGoPkg) recordPkgDeclNames(dir string, d *ast.GenDecl) {
	if d.Tok != token.VAR && d.Tok != token.CONST && d.Tok != token.TYPE {
		return
	}
	for _, sp := range d.Specs {
		p.recordPkgSpecNames(dir, sp)
	}
}

func (p *checkGoPkg) recordPkgSpecNames(dir string, sp ast.Spec) {
	switch s := sp.(type) {
	case *ast.ValueSpec:
		for _, nm := range s.Names {
			if nm.Name != "_" {
				p.pkgDeclNamesByDir[dir][nm.Name] = true
			}
		}
	case *ast.TypeSpec:
		if s.Name != nil && s.Name.Name != "_" {
			p.pkgDeclNamesByDir[dir][s.Name.Name] = true
		}
	}
}

func (p *checkGoPkg) isPkgBuiltinShadowed(dir string, imp importAliases, name string) bool {
	if p != nil && p.pkgDeclNamesByDir[dir][name] {
		return true
	}
	_, isImp := imp.byAlias[name]
	return isImp
}

func (p *checkGoPkg) isPkgFalseShadowed(dir string, imp importAliases) bool {
	return p.isPkgBuiltinShadowed(dir, imp, "false")
}

func (p *checkGoPkg) recordPkgTypeDecls(dir string, d *ast.GenDecl) {
	if d.Tok != token.TYPE {
		return
	}
	for _, sp := range d.Specs {
		ts, ok := sp.(*ast.TypeSpec)
		if !ok {
			continue
		}
		p.typeNamesByDir[dir][ts.Name.Name] = true
		if ts.Assign.IsValid() {
			if target := recvTypeFromExpr(ts.Type); target != "" {
				p.typeAliasesByDir[dir][ts.Name.Name] = target
			}
		}
		switch t := ts.Type.(type) {
		case *ast.InterfaceType:
			p.ifaceNamesByDir[dir][ts.Name.Name] = true
		case *ast.ArrayType, *ast.MapType:
			p.collectionTypesByDir[dir][ts.Name.Name] = true
		case *ast.StructType:
			if t.Fields != nil {
				p.recordStructFieldTypes(dir, ts.Name.Name, t.Fields)
			}
		}
	}
}

func compositeLitEltValue(elt ast.Expr) ast.Expr {
	if kv, ok := elt.(*ast.KeyValueExpr); ok {
		return kv.Value
	}
	return elt
}

func (p *checkGoPkg) isCollectionCompositeLit(dir string, lit *ast.CompositeLit) bool {
	if lit == nil {
		return false
	}
	if lit.Type == nil {
		return true
	}
	switch lit.Type.(type) {
	case *ast.ArrayType, *ast.MapType:
		return true
	}
	if p == nil {
		return false
	}
	name := recvTypeFromExpr(lit.Type)
	for range 8 {
		if name == "" {
			return false
		}
		if p.collectionTypesByDir[dir][name] {
			return true
		}
		next := p.typeAliasesByDir[dir][name]
		if next == "" || next == name {
			return false
		}
		name = next
	}
	return false
}

func (p *checkGoPkg) recordStructFieldTypes(dir, structName string, fl *ast.FieldList) {
	fields := p.structFieldsByDir[dir][structName]
	if fields == nil {
		fields = map[string]string{}
		p.structFieldsByDir[dir][structName] = fields
	}
	p.structFieldOrderByDir[dir][structName] = structFieldNamesFromFieldList(fl)
	for _, fld := range fl.List {
		tname := recvTypeFromExpr(fld.Type)
		if tname == "" {
			continue
		}
		if len(fld.Names) == 0 {
			fields[unqualifiedTypeName(tname)] = tname
			p.structEmbedsByDir[dir][structName] = append(p.structEmbedsByDir[dir][structName], tname)
			continue
		}
		for _, nm := range fld.Names {
			fields[nm.Name] = tname
		}
	}
}

func structFieldNamesFromFieldList(fl *ast.FieldList) []string {
	if fl == nil {
		return nil
	}
	var out []string
	for _, fld := range fl.List {
		if len(fld.Names) == 0 {
			out = append(out, unqualifiedTypeName(recvTypeFromExpr(fld.Type)))
			continue
		}
		for _, nm := range fld.Names {
			out = append(out, nm.Name)
		}
	}
	return out
}

func (p *checkGoPkg) structFieldNames(dir string, typ ast.Expr) []string {
	if st, ok := typ.(*ast.StructType); ok {
		return structFieldNamesFromFieldList(st.Fields)
	}
	if p == nil {
		return nil
	}
	name := recvTypeFromExpr(typ)
	for range 8 {
		if name == "" {
			return nil
		}
		if order := p.structFieldOrderByDir[dir][name]; len(order) > 0 {
			return order
		}
		next := p.typeAliasesByDir[dir][name]
		if next == "" || next == name {
			return nil
		}
		name = next
	}
	return nil
}

func evalStructLitFields(p *checkGoPkg, dir string, lit *ast.CompositeLit, evalElt func(ast.Expr) localVal) map[string]localVal {
	if lit == nil || len(lit.Elts) == 0 || (lit.Type != nil && p.isCollectionCompositeLit(dir, lit)) {
		return nil
	}
	var fieldNames []string
	if lit.Type != nil {
		fieldNames = p.structFieldNames(dir, lit.Type)
	}
	fields := map[string]localVal{}
	for idx, elt := range lit.Elts {
		if name, valExpr := structLitEltField(elt, idx, fieldNames); name != "" {
			fields[name] = evalElt(valExpr)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

func structLitEltField(elt ast.Expr, idx int, fieldNames []string) (string, ast.Expr) {
	if kv, ok := elt.(*ast.KeyValueExpr); ok {
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name != "_" {
			return id.Name, kv.Value
		}
		return "", nil
	}
	if idx < len(fieldNames) && fieldNames[idx] != "" && fieldNames[idx] != "_" {
		return fieldNames[idx], elt
	}
	return "", nil
}

func recvTypeFromExpr(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return recvTypeFromExpr(x.X)
	case *ast.ParenExpr:
		return recvTypeFromExpr(x.X)
	case *ast.IndexExpr:
		return recvTypeFromExpr(x.X)
	case *ast.IndexListExpr:
		return recvTypeFromExpr(x.X)
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			return pkg.Name + "." + x.Sel.Name
		}
		return "." + x.Sel.Name
	}
	return ""
}

func unqualifiedTypeName(tname string) string {
	if _, after, ok := strings.Cut(tname, "."); ok {
		return after
	}
	return tname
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

func (p *checkGoPkg) parseImportAliases(fsys fs.FS, f *ast.File) importAliases {
	out := importAliases{byAlias: map[string]string{}}
	var unaliased []string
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
		unaliased = append(unaliased, impPath)
	}
	if len(unaliased) == 0 {
		return out
	}
	var usedSels map[string]bool
	for _, impPath := range unaliased {
		name := p.resolveImportBindingName(fsys, f, impPath, &usedSels, out.byAlias)
		out.byAlias[name] = impPath
	}
	return out
}

func (p *checkGoPkg) resolveImportBindingName(fsys fs.FS, f *ast.File, impPath string, usedSels *map[string]bool, taken map[string]string) string {
	if inRepo := p.resolveInRepoPkgName(fsys, impPath); inRepo != "" {
		return inRepo
	}
	base := defaultImportName(impPath)
	if token.IsIdentifier(base) {
		return base
	}
	if s, ok := strings.CutPrefix(base, "go-"); ok && token.IsIdentifier(s) {
		return s
	}
	if s, ok := strings.CutSuffix(base, "-go"); ok && token.IsIdentifier(s) {
		return s
	}
	if *usedSels == nil {
		*usedSels = usedSelectorIdents([]ast.Node{f})
	}
	for _, cand := range nonIdentImportCandidates(base) {
		if (*usedSels)[cand] && taken[cand] == "" {
			return cand
		}
	}
	return base
}

func nonIdentImportCandidates(base string) []string {
	var out []string
	add := func(s string) {
		if token.IsIdentifier(s) && s != "go" && !isGoVersionTag(s) {
			out = append(out, s)
		}
	}
	add(strings.NewReplacer("-", "", ".", "").Replace(base))
	add(strings.NewReplacer("-", "_", ".", "_").Replace(base))
	parts := strings.FieldsFunc(base, func(r rune) bool { return r == '-' || r == '.' })
	for i := len(parts) - 1; i >= 0; i-- {
		add(parts[i])
	}
	return out
}

func readGoModulePath(fsys fs.FS) string {
	data, err := fs.ReadFile(fsys, "go.mod")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			if i := strings.Index(rest, "//"); i >= 0 {
				rest = rest[:i]
			}
			rest = strings.TrimSpace(rest)
			if unq, err := strconv.Unquote(rest); err == nil {
				return unq
			}
			return rest
		}
	}
	return ""
}

func (p *checkGoPkg) resolveInRepoPkgName(fsys fs.FS, impPath string) string {
	if p.modPath == "" {
		return ""
	}
	relDir, ok := inRepoImportDir(p.modPath, impPath)
	if !ok {
		return ""
	}
	if cached, found := p.importPkgNames[relDir]; found {
		return cached
	}
	name := readDirGoPackageName(fsys, relDir)
	p.importPkgNames[relDir] = name
	return name
}

func inRepoImportDir(modPath, impPath string) (string, bool) {
	if impPath == modPath {
		return ".", true
	}
	if rest, ok := strings.CutPrefix(impPath, modPath+"/"); ok {
		return rest, true
	}
	return "", false
}

func readDirGoPackageName(fsys fs.FS, dir string) string {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() || !isNonTestGoFile(e.Name()) {
			continue
		}
		rel := path.Join(dir, e.Name())
		src, err := fs.ReadFile(fsys, rel)
		if err != nil || extractGoFileBuildConstraint(rel, src) == "ignore" {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.PackageClauseOnly)
		if err == nil && f.Name != nil && f.Name.Name != "" {
			return f.Name.Name
		}
	}
	return ""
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
			if seen[f] || isExcludedPath(f, exclude) || (goOnly && !isNonTestGoFile(f)) {
				continue
			}
			seen[f] = true
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out, nil
}

func isNonTestGoFile(f string) bool {
	base := path.Base(f)
	return strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go") &&
		!strings.HasPrefix(base, ".") && !strings.HasPrefix(base, "_")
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

func filterShadowedImports(imp importAliases, isShadowed func(string) bool) importAliases {
	if len(imp.byAlias) == 0 {
		return imp
	}
	var filtered map[string]string
	var shadowed map[string]bool
	for alias := range imp.byAlias {
		if !isShadowed(alias) {
			continue
		}
		if filtered == nil {
			filtered = maps.Clone(imp.byAlias)
			shadowed = maps.Clone(imp.shadowed)
			if shadowed == nil {
				shadowed = map[string]bool{}
			}
		}
		delete(filtered, alias)
		shadowed[alias] = true
	}
	if filtered == nil {
		return imp
	}
	return importAliases{byAlias: filtered, dotPkgs: imp.dotPkgs, shadowed: shadowed}
}

func effectiveImports(imp importAliases, env *localEnv) importAliases {
	if env == nil {
		return imp
	}
	return filterShadowedImports(imp, func(alias string) bool {
		_, ok := env.lookupBindings(alias)
		return ok
	})
}

func effectiveImportsPtr(imp importAliases, env *localEnv) *importAliases {
	eff := effectiveImports(imp, env)
	return &eff
}

func effectiveImportsFromMap(imp importAliases, names map[string]bool) importAliases {
	if len(names) == 0 {
		return imp
	}
	return filterShadowedImports(imp, func(alias string) bool { return names[alias] })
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
			if imp.shadowed[id.Name] {
				return "", "", sel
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
		return matchesPkgPrefix(canonical, pkg) || matchesPkgPrefix(raw, pkg) || matchesDotPkgWildcard(call, imp, pkg)
	}
	if strings.HasPrefix(target, ".") {
		return sel == target
	}
	if canonical == target || raw == target {
		return true
	}
	return matchesUnqualifiedPkgCall(raw, canonical, imp, target)
}

func importPathMatchesShortPkg(impPath, pkg string) bool {
	if impPath == pkg || strings.HasSuffix(impPath, "/"+pkg) {
		return true
	}
	return !strings.Contains(pkg, "/") && (path.Base(impPath) == pkg || defaultImportName(impPath) == pkg)
}

func matchesDotPkgWildcard(call *ast.CallExpr, imp importAliases, pkg string) bool {
	if _, ok := unwrapCallFun(call.Fun).(*ast.Ident); !ok {
		return false
	}
	for _, dot := range imp.dotPkgs {
		if importPathMatchesShortPkg(dot, pkg) {
			return true
		}
	}
	return false
}

func matchesUnqualifiedPkgCall(raw, canonical string, imp importAliases, target string) bool {
	idx := strings.LastIndexByte(target, '.')
	if idx <= 0 || idx == len(target)-1 {
		return false
	}
	pkg, fn := target[:idx], target[idx+1:]
	if !strings.Contains(pkg, "/") {
		if cIdx := strings.LastIndexByte(canonical, '.'); cIdx > 0 && canonical[cIdx+1:] == fn && importPathMatchesShortPkg(canonical[:cIdx], pkg) {
			return true
		}
	}
	for _, dot := range imp.dotPkgs {
		if importPathMatchesShortPkg(dot, pkg) && raw == fn {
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
	return importPathMatchesShortPkg(canonical[:i], pkg)
}

func matchingTargetFuncs(pkg *checkGoPkg, targetFiles []string, name string) []*checkFuncInfo {
	wantRecv, wantName, hasRecv := strings.Cut(name, ".")
	if !hasRecv {
		wantRecv, wantName = "", name
	}
	var out []*checkFuncInfo
	for _, f := range targetFiles {
		dir := path.Dir(f)
		for _, info := range pkg.funcsByDir[dir][wantName] {
			if info.file != f {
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

func (p *checkGoPkg) samePkgCallbackArgs(dir string, call *ast.CallExpr) []*checkFuncInfo {
	var out []*checkFuncInfo
	for _, arg := range call.Args {
		if id, ok := unwrapCallFun(arg).(*ast.Ident); ok {
			for _, info := range p.funcsByDir[dir][id.Name] {
				if info.recv == "" {
					out = append(out, info)
				}
			}
		}
	}
	return out
}

func isDeadFalseIf(n ast.Node) bool {
	ifStmt, ok := n.(*ast.IfStmt)
	if !ok {
		return false
	}
	id, ok := ifStmt.Cond.(*ast.Ident)
	return ok && id.Name == "false"
}

func fieldListHasIdent(fl *ast.FieldList, name string) bool {
	if fl == nil {
		return false
	}
	for _, f := range fl.List {
		for _, nm := range f.Names {
			if nm.Name == name {
				return true
			}
		}
	}
	return false
}

func funcTypeShadowsIdent(ft *ast.FuncType, name string) bool {
	if ft == nil {
		return false
	}
	return fieldListHasIdent(ft.Params, name) || fieldListHasIdent(ft.Results, name)
}

func funcDeclShadowsIdent(decl *ast.FuncDecl, name string) bool {
	if decl == nil {
		return false
	}
	return fieldListHasIdent(decl.Recv, name) || funcTypeShadowsIdent(decl.Type, name)
}

func funcTypeShadowsFalse(ft *ast.FuncType) bool {
	return funcTypeShadowsIdent(ft, "false")
}

func funcDeclShadowsFalse(decl *ast.FuncDecl) bool {
	return funcDeclShadowsIdent(decl, "false")
}

func exprIsIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func stmtDeclaresIdent(stmt ast.Stmt, name string) bool {
	for ls, ok := stmt.(*ast.LabeledStmt); ok; ls, ok = stmt.(*ast.LabeledStmt) {
		stmt = ls.Stmt
	}
	switch s := stmt.(type) {
	case *ast.AssignStmt:
		return s.Tok == token.DEFINE && slices.ContainsFunc(s.Lhs, func(e ast.Expr) bool {
			return exprIsIdent(e, name)
		})
	case *ast.DeclStmt:
		return genDeclDeclaresIdent(s.Decl, name)
	}
	return false
}

func genDeclDeclaresIdent(decl ast.Decl, name string) bool {
	gd, ok := decl.(*ast.GenDecl)
	if !ok {
		return false
	}
	for _, sp := range gd.Specs {
		switch s := sp.(type) {
		case *ast.ValueSpec:
			if slices.ContainsFunc(s.Names, func(id *ast.Ident) bool { return id.Name == name }) {
				return true
			}
		case *ast.TypeSpec:
			if s.Name != nil && s.Name.Name == name {
				return true
			}
		}
	}
	return false
}

type liveNodeWalker struct {
	pkgFalse bool
	deadLits map[*ast.FuncLit]bool
	visit    func(n ast.Node, falseShadowed bool) bool
}

func (w *liveNodeWalker) walk(node ast.Node, fs bool) {
	if node == nil {
		return
	}
	if w.handleScoped(node, fs) {
		return
	}
	if !w.visit(node, fs) {
		return
	}
	ast.Inspect(node, func(child ast.Node) bool {
		if child == nil {
			return false
		}
		if child == node {
			return true
		}
		w.walk(child, fs)
		return false
	})
}

func (w *liveNodeWalker) handleScoped(node ast.Node, fs bool) bool {
	switch x := node.(type) {
	case *ast.FuncDecl:
		w.walk(x.Body, funcDeclShadowsFalse(x))
	case *ast.FuncLit:
		if !w.deadLits[x] {
			w.walk(x.Body, fs || funcTypeShadowsFalse(x.Type))
		}
	case *ast.BlockStmt:
		w.walkStmtList(x.List, fs)
	case *ast.IfStmt:
		w.walkIf(x, fs)
	case *ast.ForStmt:
		w.walkFor(x, fs)
	case *ast.RangeStmt:
		w.walkRange(x, fs)
	case *ast.SwitchStmt:
		w.walkSwitch(x.Init, x.Tag, x.Body, fs)
	case *ast.TypeSwitchStmt:
		w.walkTypeSwitch(x, fs)
	case *ast.CaseClause:
		for _, e := range x.List {
			w.walk(e, fs)
		}
		w.walkStmtList(x.Body, fs)
	case *ast.CommClause:
		w.walkCommClause(x, fs)
	default:
		return false
	}
	return true
}

func (w *liveNodeWalker) walkStmtList(stmts []ast.Stmt, fs bool) {
	for _, st := range stmts {
		w.walk(st, fs)
		if stmtDeclaresIdent(st, "false") {
			fs = true
		}
	}
}

func (w *liveNodeWalker) walkIf(x *ast.IfStmt, fs bool) {
	if x.Init != nil {
		w.walk(x.Init, fs)
		if stmtDeclaresIdent(x.Init, "false") {
			fs = true
		}
	}
	if isDeadFalseIf(x) && !fs && !w.pkgFalse {
		w.walk(x.Else, fs)
		return
	}
	w.walk(x.Cond, fs)
	w.walk(x.Body, fs)
	w.walk(x.Else, fs)
}

func (w *liveNodeWalker) walkFor(x *ast.ForStmt, fs bool) {
	if x.Init != nil {
		w.walk(x.Init, fs)
		if stmtDeclaresIdent(x.Init, "false") {
			fs = true
		}
	}
	w.walk(x.Cond, fs)
	w.walk(x.Post, fs)
	w.walk(x.Body, fs)
}

func (w *liveNodeWalker) walkRange(x *ast.RangeStmt, fs bool) {
	w.walk(x.X, fs)
	w.walk(x.Key, fs)
	w.walk(x.Value, fs)
	if x.Tok == token.DEFINE && (exprIsIdent(x.Key, "false") || exprIsIdent(x.Value, "false")) {
		fs = true
	}
	w.walk(x.Body, fs)
}

func (w *liveNodeWalker) walkSwitch(init ast.Stmt, tag ast.Expr, body *ast.BlockStmt, fs bool) {
	if init != nil {
		w.walk(init, fs)
		if stmtDeclaresIdent(init, "false") {
			fs = true
		}
	}
	w.walk(tag, fs)
	w.walk(body, fs)
}

func (w *liveNodeWalker) walkTypeSwitch(x *ast.TypeSwitchStmt, fs bool) {
	if x.Init != nil {
		w.walk(x.Init, fs)
		if stmtDeclaresIdent(x.Init, "false") {
			fs = true
		}
	}
	if x.Assign != nil {
		w.walk(x.Assign, fs)
		if stmtDeclaresIdent(x.Assign, "false") {
			fs = true
		}
	}
	w.walk(x.Body, fs)
}

func (w *liveNodeWalker) walkCommClause(x *ast.CommClause, fs bool) {
	if x.Comm != nil {
		w.walk(x.Comm, fs)
		if stmtDeclaresIdent(x.Comm, "false") {
			fs = true
		}
	}
	w.walkStmtList(x.Body, fs)
}

type callHit struct {
	file string
	line int
	call *ast.CallExpr
	imp  importAliases
}

func (p *checkGoPkg) walkLiveCalls(node ast.Node, file string, imp importAliases, fn func(callHit)) {
	p.walkCallsMode(node, file, imp, false, false, fn)
}

func (p *checkGoPkg) walkInvokedCalls(node ast.Node, file string, imp importAliases, fn func(callHit)) {
	p.walkCallsMode(node, file, imp, true, false, fn)
}

func (p *checkGoPkg) walkCallsMode(node ast.Node, file string, imp importAliases, skipDeadLit, falseShadowed bool, fn func(callHit)) {
	if node == nil {
		return
	}
	var deadLits map[*ast.FuncLit]bool
	if skipDeadLit {
		deadLits = collectDeadFuncLits(node)
	}
	w := &liveNodeWalker{
		pkgFalse: p.isPkgFalseShadowed(path.Dir(file), imp),
		deadLits: deadLits,
		visit: func(n ast.Node, _ bool) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				fn(callHit{file: file, line: p.fset.Position(call.Pos()).Line, call: call, imp: imp})
			}
			return true
		},
	}
	w.walk(node, falseShadowed)
}

type deadLitScan struct {
	dead      map[*ast.FuncLit]bool
	localLits map[string][]*ast.FuncLit
	aliases   map[string][]string
	skipNodes map[ast.Node]bool
	liveNames map[string]bool
}

func collectDeadFuncLits(node ast.Node) map[*ast.FuncLit]bool {
	s := &deadLitScan{
		dead:      map[*ast.FuncLit]bool{},
		localLits: map[string][]*ast.FuncLit{},
		aliases:   map[string][]string{},
		skipNodes: map[ast.Node]bool{},
		liveNames: map[string]bool{},
	}
	s.collectBindings(node)
	s.collectLiveUses(node)
	s.clearLiveLocalLits()
	return s.dead
}

func (s *deadLitScan) collectBindings(node ast.Node) {
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				s.recordAssignBindings(x.Lhs, x.Rhs, x.Tok == token.DEFINE)
			}
		case *ast.ValueSpec:
			s.recordValueSpecBindings(x.Names, x.Values)
		}
		return true
	})
}

func (s *deadLitScan) recordAssignBindings(lhs, rhs []ast.Expr, isDef bool) {
	for i := range lhs {
		id, ok := lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		if id.Name == "_" {
			s.recordDiscardRHS(rhs[i])
			continue
		}
		if !isDef && len(s.localLits[id.Name]) == 0 {
			continue
		}
		s.recordLocalBinding(id, rhs[i])
	}
}

func (s *deadLitScan) recordValueSpecBindings(names []*ast.Ident, vals []ast.Expr) {
	for i, nm := range names {
		if i >= len(vals) {
			continue
		}
		if nm.Name == "_" {
			s.recordDiscardRHS(vals[i])
			continue
		}
		s.recordLocalBinding(nm, vals[i])
	}
}

func (s *deadLitScan) recordDiscardRHS(rhs ast.Expr) {
	if fl, ok := unwrapCallFun(rhs).(*ast.FuncLit); ok {
		s.dead[fl] = true
		return
	}
	if id, ok := unwrapCallFun(rhs).(*ast.Ident); ok {
		s.skipNodes[id] = true
	}
}

func (s *deadLitScan) recordLocalBinding(lhs *ast.Ident, rhs ast.Expr) {
	if fl, ok := unwrapCallFun(rhs).(*ast.FuncLit); ok {
		s.dead[fl] = true
		s.localLits[lhs.Name] = append(s.localLits[lhs.Name], fl)
		s.skipNodes[lhs] = true
		return
	}
	if rid, ok := unwrapCallFun(rhs).(*ast.Ident); ok {
		s.aliases[lhs.Name] = append(s.aliases[lhs.Name], rid.Name)
		s.skipNodes[lhs] = true
		s.skipNodes[rid] = true
	}
}

func (s *deadLitScan) collectLiveUses(node ast.Node) {
	ast.Inspect(node, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			s.collectLiveUses(sel.X)
			return false
		}
		id, ok := n.(*ast.Ident)
		if ok && !s.skipNodes[id] {
			s.liveNames[id.Name] = true
		}
		return true
	})
}

func (s *deadLitScan) clearLiveLocalLits() {
	queue := slices.Collect(maps.Keys(s.liveNames))
	seen := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		for _, fl := range s.localLits[name] {
			delete(s.dead, fl)
		}
		queue = append(queue, s.aliases[name]...)
	}
}

func (p *checkGoPkg) collectTransitiveCalls(root *checkFuncInfo, visited map[*checkFuncInfo]bool, out *[]callHit) {
	p.collectTransitiveCallsMode(root, visited, map[ast.Expr]bool{}, false, out)
}

func (p *checkGoPkg) collectTransitiveCallsMode(root *checkFuncInfo, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, skipUninvoked bool, out *[]callHit) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	shadowed := collectFuncShadowedNames(root.decl)
	resolver := collectNodeRecvResolver(p, root, root.decl.Body)
	p.walkNodeTransitiveCalls(root, root.decl.Body, shadowed, funcDeclShadowsFalse(root.decl), resolver, visited, seenExpr, skipUninvoked, out)
}

func (p *checkGoPkg) walkNodeTransitiveCalls(owner *checkFuncInfo, node ast.Node, shadowed map[string]bool, falseShadowed bool, resolver recvTypeResolver, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, skipUninvoked bool, out *[]callHit) {
	dir := owner.dir
	p.walkCallsMode(node, owner.file, owner.imports, skipUninvoked, falseShadowed, func(h callHit) {
		*out = append(*out, h)
		callees, _ := resolver.samePkgCallees(h.call, h.imp, "")
		for _, helper := range callees {
			p.collectTransitiveCallsMode(helper, visited, seenExpr, skipUninvoked, out)
		}
		if !skipUninvoked {
			for _, cb := range p.samePkgCallbackArgs(dir, h.call) {
				p.collectTransitiveCallsMode(cb, visited, seenExpr, false, out)
			}
		}
		p.walkCallPkgVarInits(owner, h.call, visited, seenExpr, skipUninvoked, out)
	})
	if !skipUninvoked {
		p.walkLiveRefHelpers(owner, node, shadowed, falseShadowed, resolver,
			func(helper *checkFuncInfo) {
				p.collectTransitiveCallsMode(helper, visited, seenExpr, false, out)
			},
			func(pv pkgVarInit) {
				if !seenExpr[pv.expr] {
					seenExpr[pv.expr] = true
					p.walkPkgVarTransitiveCalls(owner, pv, visited, seenExpr, false, out)
				}
			},
		)
	}
}

func (p *checkGoPkg) walkCallPkgVarInits(owner *checkFuncInfo, call *ast.CallExpr, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, skipUninvoked bool, out *[]callHit) {
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok {
		return
	}
	for _, pv := range p.pkgVarsByDir[owner.dir][id.Name] {
		if seenExpr[pv.expr] {
			continue
		}
		seenExpr[pv.expr] = true
		p.walkPkgVarTransitiveCalls(owner, pv, visited, seenExpr, skipUninvoked, out)
	}
}

func (p *checkGoPkg) walkPkgVarTransitiveCalls(owner *checkFuncInfo, pv pkgVarInit, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, skipUninvoked bool, out *[]callHit) {
	target := ast.Node(pv.expr)
	falseShadowed := false
	if fl, ok := unwrapCallFun(pv.expr).(*ast.FuncLit); ok {
		target = fl.Body
		falseShadowed = funcTypeShadowsFalse(fl.Type)
	}
	pvFn := pkgVarFuncInfo(owner, pv)
	resolver := collectNodeRecvResolver(p, pvFn, target)
	p.walkNodeTransitiveCalls(pvFn, target, nil, falseShadowed, resolver, visited, seenExpr, skipUninvoked, out)
}

func collectFuncShadowedNames(decl *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	if decl == nil {
		return out
	}
	addFieldNames(decl.Recv, out)
	if decl.Type != nil {
		addFieldNames(decl.Type.Params, out)
		addFieldNames(decl.Type.Results, out)
	}
	if decl.Body != nil {
		collectLocalDeclaredNames(decl.Body, out)
	}
	return out
}

func addFieldNames(fl *ast.FieldList, out map[string]bool) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		for _, nm := range f.Names {
			out[nm.Name] = true
		}
	}
}

func collectLocalDeclaredNames(body *ast.BlockStmt, out map[string]bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		recordLocalDeclaredNode(n, out)
		return true
	})
}

func recordLocalDeclaredNode(n ast.Node, out map[string]bool) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		if x.Tok == token.DEFINE {
			for _, lhs := range x.Lhs {
				recordRangeIdent(lhs, out)
			}
		}
	case *ast.ValueSpec:
		for _, nm := range x.Names {
			recordRangeIdent(nm, out)
		}
	case *ast.RangeStmt:
		if x.Tok == token.DEFINE {
			recordRangeIdent(x.Key, out)
			recordRangeIdent(x.Value, out)
		}
	}
}

func recordRangeIdent(e ast.Expr, out map[string]bool) {
	if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
		out[id.Name] = true
	}
}

func (p *checkGoPkg) walkLiveRefHelpers(owner *checkFuncInfo, node ast.Node, shadowed map[string]bool, falseShadowed bool, resolver recvTypeResolver, onFunc func(*checkFuncInfo), onPkgVar func(pkgVarInit)) {
	if node == nil {
		return
	}
	var w *liveNodeWalker
	w = &liveNodeWalker{
		pkgFalse: p.isPkgFalseShadowed(owner.dir, owner.imports),
		visit: func(n ast.Node, fs bool) bool {
			return p.visitLiveRefHelperNode(owner, n, fs, w, shadowed, resolver, onFunc, onPkgVar)
		},
	}
	w.walk(node, falseShadowed)
}

func (p *checkGoPkg) visitLiveRefHelperNode(owner *checkFuncInfo, n ast.Node, fs bool, w *liveNodeWalker, shadowed map[string]bool, resolver recvTypeResolver, onFunc func(*checkFuncInfo), onPkgVar func(pkgVarInit)) bool {
	switch x := n.(type) {
	case *ast.KeyValueExpr:
		w.walk(x.Value, fs)
		return false
	case *ast.SelectorExpr:
		w.walk(x.X, fs)
		p.emitSelectorRefHelpers(owner.imports, x, resolver, onFunc)
		return false
	case *ast.Ident:
		p.emitIdentRefHelpers(owner.dir, x.Name, owner.imports, shadowed, onFunc, onPkgVar)
	}
	return true
}

func (p *checkGoPkg) emitSelectorRefHelpers(imp importAliases, sel *ast.SelectorExpr, resolver recvTypeResolver, onFunc func(*checkFuncInfo)) {
	if id, ok := sel.X.(*ast.Ident); ok {
		if _, isImp := imp.byAlias[id.Name]; isImp {
			return
		}
	}
	callees, _ := resolver.resolveMethodCallees(sel, "")
	for _, info := range callees {
		onFunc(info)
	}
}

func (p *checkGoPkg) emitIdentRefHelpers(dir, name string, imp importAliases, shadowed map[string]bool, onFunc func(*checkFuncInfo), onPkgVar func(pkgVarInit)) {
	if name == "" || name == "_" || shadowed[name] {
		return
	}
	if _, isImp := imp.byAlias[name]; isImp {
		return
	}
	for _, info := range p.funcsByDir[dir][name] {
		if info.recv == "" {
			onFunc(info)
		}
	}
	for _, pv := range p.pkgVarsByDir[dir][name] {
		onPkgVar(pv)
	}
}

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
			pkg.collectTransitiveIdentRefs(fn, map[*checkFuncInfo]bool{}, map[ast.Expr]bool{}, &refs)
		}
	} else {
		for _, f := range targetFiles {
			dir := path.Dir(f)
			pkg.walkLiveCalls(pkg.files[f], f, pkg.fileImports[f], func(h callHit) {
				hits = append(hits, h)
			})
			pkg.walkLiveValueRefs(pkg.files[f], dir, f, pkg.fileImports[f], nil, func(r identRefHit) {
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

func (p *checkGoPkg) hasSamePkgFunc(dir, name string) bool {
	for _, info := range p.funcsByDir[dir][name] {
		if info.recv == "" {
			return true
		}
	}
	return false
}

func (p *checkGoPkg) hasSamePkgCallable(dir, name string) bool {
	if p.hasSamePkgFunc(dir, name) {
		return true
	}
	for _, pv := range p.pkgVarsByDir[dir][name] {
		if _, isLit := pv.expr.(*ast.BasicLit); !isLit {
			return true
		}
	}
	return false
}

func collectFuncSigNames(decl *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	if decl == nil {
		return out
	}
	addFieldNames(decl.Recv, out)
	if decl.Type != nil {
		addFieldNames(decl.Type.Params, out)
		addFieldNames(decl.Type.Results, out)
	}
	return out
}

func mergeFuncLitSigNames(base map[string]bool, fl *ast.FuncLit) map[string]bool {
	out := cloneShadowed(base)
	if fl.Type != nil {
		addFieldNames(fl.Type.Params, out)
		addFieldNames(fl.Type.Results, out)
	}
	return out
}

func cloneShadowed(base map[string]bool) map[string]bool {
	out := maps.Clone(base)
	if out == nil {
		return map[string]bool{}
	}
	return out
}

type valueRefWalker struct {
	pkg      *checkGoPkg
	dir      string
	file     string
	imp      importAliases
	hasDot   bool
	callFuns map[ast.Node]bool
	fn       func(identRefHit)
}

func (p *checkGoPkg) walkLiveValueRefs(node ast.Node, dir, file string, imp importAliases, shadowed map[string]bool, fn func(identRefHit)) {
	if node == nil {
		return
	}
	callFuns := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			callFuns[unwrapCallFun(c.Fun)] = true
		}
		return true
	})
	w := &valueRefWalker{
		pkg:      p,
		dir:      dir,
		file:     file,
		imp:      imp,
		hasDot:   len(imp.dotPkgs) > 0,
		callFuns: callFuns,
		fn:       fn,
	}
	w.walkNode(node, cloneShadowed(shadowed))
}

func (w *valueRefWalker) walkNode(node ast.Node, shadowed map[string]bool) {
	if node == nil {
		return
	}
	if w.handleScopedNode(node, shadowed) {
		return
	}
	if w.handleLeafOrExprNode(node, shadowed) {
		return
	}
	ast.Inspect(node, func(child ast.Node) bool {
		if child == nil {
			return false
		}
		if child == node {
			return true
		}
		w.walkNode(child, shadowed)
		return false
	})
}

func (w *valueRefWalker) handleScopedNode(node ast.Node, shadowed map[string]bool) bool {
	switch x := node.(type) {
	case *ast.FuncDecl:
		w.walkBlock(x.Body, collectFuncSigNames(x))
	case *ast.FuncLit:
		w.walkBlock(x.Body, mergeFuncLitSigNames(shadowed, x))
	case *ast.BlockStmt:
		w.walkBlock(x, shadowed)
	case *ast.IfStmt:
		w.walkIf(x, shadowed)
	case *ast.ForStmt:
		scope := cloneShadowed(shadowed)
		w.walkNode(x.Init, scope)
		w.walkNode(x.Cond, scope)
		w.walkNode(x.Post, scope)
		w.walkBlock(x.Body, scope)
	case *ast.RangeStmt:
		w.walkRange(x, shadowed)
	case *ast.SwitchStmt:
		scope := cloneShadowed(shadowed)
		w.walkNode(x.Init, scope)
		w.walkNode(x.Tag, scope)
		w.walkBlock(x.Body, scope)
	case *ast.TypeSwitchStmt:
		scope := cloneShadowed(shadowed)
		w.walkNode(x.Init, scope)
		w.walkNode(x.Assign, scope)
		w.walkBlock(x.Body, scope)
	case *ast.CaseClause:
		for _, e := range x.List {
			w.walkNode(e, shadowed)
		}
		w.walkStmtList(x.Body, cloneShadowed(shadowed))
	case *ast.CommClause:
		scope := cloneShadowed(shadowed)
		w.walkNode(x.Comm, scope)
		w.walkStmtList(x.Body, scope)
	default:
		return false
	}
	return true
}

func (w *valueRefWalker) walkIf(x *ast.IfStmt, shadowed map[string]bool) {
	scope := cloneShadowed(shadowed)
	w.walkNode(x.Init, scope)
	if isDeadFalseIf(x) && !scope["false"] && !w.pkg.isPkgFalseShadowed(w.dir, w.imp) {
		w.walkNode(x.Else, scope)
		return
	}
	w.walkNode(x.Cond, scope)
	w.walkBlock(x.Body, scope)
	w.walkNode(x.Else, scope)
}

func (w *valueRefWalker) handleLeafOrExprNode(node ast.Node, shadowed map[string]bool) bool {
	switch x := node.(type) {
	case *ast.TypeSpec, *ast.ImportSpec, *ast.Field, *ast.BranchStmt:
		return true
	case *ast.LabeledStmt:
		w.walkNode(x.Stmt, shadowed)
	case *ast.KeyValueExpr:
		if _, isID := x.Key.(*ast.Ident); !isID {
			w.walkNode(x.Key, shadowed)
		}
		w.walkNode(x.Value, shadowed)
	case *ast.DeclStmt:
		w.walkDeclStmt(x, shadowed)
	case *ast.ValueSpec:
		for _, v := range x.Values {
			w.walkNode(v, shadowed)
		}
	case *ast.AssignStmt:
		w.walkAssign(x, shadowed)
	case *ast.SelectorExpr:
		if !w.callFuns[x] {
			w.fn(identRefHit{file: w.file, line: w.pkg.fset.Position(x.Pos()).Line, expr: x, imp: effectiveImportsFromMap(w.imp, shadowed)})
		}
		w.walkNode(x.X, shadowed)
	case *ast.Ident:
		w.emitIdentRef(x, shadowed)
	default:
		return false
	}
	return true
}

func (w *valueRefWalker) walkBlock(body *ast.BlockStmt, shadowed map[string]bool) {
	if body == nil {
		return
	}
	w.walkStmtList(body.List, cloneShadowed(shadowed))
}

func (w *valueRefWalker) walkStmtList(stmts []ast.Stmt, scope map[string]bool) {
	for _, st := range stmts {
		w.walkNode(st, scope)
	}
}

func (w *valueRefWalker) walkDeclStmt(x *ast.DeclStmt, scope map[string]bool) {
	gd, ok := x.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, sp := range gd.Specs {
		switch s := sp.(type) {
		case *ast.ValueSpec:
			for _, v := range s.Values {
				w.walkNode(v, scope)
			}
			for _, nm := range s.Names {
				recordRangeIdent(nm, scope)
			}
		case *ast.TypeSpec:
			recordRangeIdent(s.Name, scope)
		}
	}
}

func (w *valueRefWalker) walkRange(x *ast.RangeStmt, shadowed map[string]bool) {
	w.walkNode(x.X, shadowed)
	scope := cloneShadowed(shadowed)
	if x.Tok == token.DEFINE {
		recordRangeIdent(x.Key, scope)
		recordRangeIdent(x.Value, scope)
	} else {
		w.walkNonIdentLHS(x.Key, shadowed)
		w.walkNonIdentLHS(x.Value, shadowed)
	}
	w.walkBlock(x.Body, scope)
}

func (w *valueRefWalker) walkAssign(x *ast.AssignStmt, scope map[string]bool) {
	if x.Tok != token.DEFINE {
		for _, lhs := range x.Lhs {
			w.walkNonIdentLHS(lhs, scope)
		}
	}
	for _, rhs := range x.Rhs {
		w.walkNode(rhs, scope)
	}
	if x.Tok == token.DEFINE {
		for _, lhs := range x.Lhs {
			recordRangeIdent(lhs, scope)
		}
	}
}

func (w *valueRefWalker) walkNonIdentLHS(lhs ast.Expr, scope map[string]bool) {
	if lhs == nil {
		return
	}
	if _, isID := lhs.(*ast.Ident); !isID {
		w.walkNode(lhs, scope)
	}
}

func (w *valueRefWalker) emitIdentRef(x *ast.Ident, shadowed map[string]bool) {
	if w.callFuns[x] || shadowed[x.Name] {
		return
	}
	if _, isImp := w.imp.byAlias[x.Name]; isImp {
		return
	}
	if w.hasDot || w.pkg.hasSamePkgCallable(w.dir, x.Name) {
		w.fn(identRefHit{file: w.file, line: w.pkg.fset.Position(x.Pos()).Line, expr: x, imp: w.imp})
	}
}

func (p *checkGoPkg) collectTransitiveIdentRefs(root *checkFuncInfo, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, out *[]identRefHit) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	shadowed := collectFuncShadowedNames(root.decl)
	resolver := collectNodeRecvResolver(p, root, root.decl.Body)
	p.walkNodeTransitiveIdentRefs(root, root.decl.Body, shadowed, resolver, visited, seenExpr, out)
}

func (p *checkGoPkg) walkNodeTransitiveIdentRefs(owner *checkFuncInfo, node ast.Node, shadowed map[string]bool, resolver recvTypeResolver, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, out *[]identRefHit) {
	dir := owner.dir
	valShadowed := shadowed
	falseShadowed := false
	if owner.decl != nil && node == owner.decl.Body {
		valShadowed = collectFuncSigNames(owner.decl)
		falseShadowed = valShadowed["false"]
	}
	p.walkLiveValueRefs(node, dir, owner.file, owner.imports, valShadowed, func(r identRefHit) {
		*out = append(*out, r)
	})
	p.walkCallsMode(node, owner.file, owner.imports, false, falseShadowed, func(h callHit) {
		callees, _ := resolver.samePkgCallees(h.call, h.imp, "")
		for _, helper := range callees {
			p.collectTransitiveIdentRefs(helper, visited, seenExpr, out)
		}
		for _, cb := range p.samePkgCallbackArgs(dir, h.call) {
			p.collectTransitiveIdentRefs(cb, visited, seenExpr, out)
		}
		if id, ok := unwrapCallFun(h.call.Fun).(*ast.Ident); ok {
			for _, pv := range p.pkgVarsByDir[dir][id.Name] {
				p.walkPkgVarIdentRefs(owner, pv, visited, seenExpr, out)
			}
		}
	})
	p.walkLiveRefHelpers(owner, node, shadowed, falseShadowed, resolver,
		func(helper *checkFuncInfo) {
			p.collectTransitiveIdentRefs(helper, visited, seenExpr, out)
		},
		func(pv pkgVarInit) {
			p.walkPkgVarIdentRefs(owner, pv, visited, seenExpr, out)
		},
	)
}

func (p *checkGoPkg) walkPkgVarIdentRefs(owner *checkFuncInfo, pv pkgVarInit, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, out *[]identRefHit) {
	if seenExpr[pv.expr] {
		return
	}
	seenExpr[pv.expr] = true
	pvFn := pkgVarFuncInfo(owner, pv)
	resolver := collectNodeRecvResolver(p, pvFn, pv.expr)
	p.walkNodeTransitiveIdentRefs(pvFn, pv.expr, nil, resolver, visited, seenExpr, out)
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

func evalRequireCall(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	if spec.Func != "" {
		fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
		if len(fns) == 0 {
			return []string{fmt.Sprintf("target function %q not found", spec.Func)}
		}
		return evalRequireCallPerFunc(pkg, fns, spec.Args)
	}
	memo := map[requireMemoKey]requireMemoVal{}
	found := map[string]bool{}
	for _, fn := range allOrNamedFuncs(pkg, targetFiles, "") {
		w := newRequireCallWalker(pkg, fn, spec.Args, memo)
		w.walkBlockStmts(fn.decl.Body)
		addMissingKeys(found, w.found)
	}
	for _, f := range targetFiles {
		pkg.walkPkgInitRequiredCalls(f, spec.Args, found)
	}
	return missingRequiredTargetMsgs("", found, spec.Args)
}

func (p *checkGoPkg) walkPkgInitRequiredCalls(file string, targets []string, found map[string]bool) {
	f := p.files[file]
	if f == nil {
		return
	}
	imp := p.fileImports[file]
	for _, decl := range f.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok {
			p.walkInvokedCalls(gd, file, imp, func(h callHit) {
				for _, target := range targets {
					if callMatchesTarget(h.call, h.imp, target) {
						found[target] = true
					}
				}
			})
		}
	}
}

func evalRequireCallPerFunc(pkg *checkGoPkg, fns []*checkFuncInfo, targets []string) []string {
	memo := map[requireMemoKey]requireMemoVal{}
	var violations []string
	for _, fn := range fns {
		w := newRequireCallWalker(pkg, fn, targets, memo)
		w.walkBlockStmts(fn.decl.Body)
		label := fn.file + ": " + fn.name
		if fn.recv != "" {
			label = fn.file + ": " + fn.recv + "." + fn.name
		}
		violations = append(violations, missingRequiredTargetMsgs(label, w.found, targets)...)
	}
	return violations
}

func missingRequiredTargetMsgs(prefix string, found map[string]bool, targets []string) []string {
	var violations []string
	for _, target := range targets {
		if found[target] {
			continue
		}
		if prefix != "" {
			violations = append(violations, fmt.Sprintf("%s: required call %s not found", prefix, target))
		} else {
			violations = append(violations, fmt.Sprintf("required call %s not found", target))
		}
	}
	return violations
}

type requireMemoKey struct {
	helper *checkFuncInfo
	envKey string
}

type requireMemoVal struct {
	found     map[string]bool
	callerEnv *localEnv
	argOuts   helperArgOuts
}

type requireCallWalker struct {
	pkg         *checkGoPkg
	fn          *checkFuncInfo
	targets     []string
	env         *localEnv
	varTypes    map[string]string
	found       map[string]bool
	litStack    map[*ast.FuncLit]bool
	pkgVarStack map[ast.Expr]bool
	helperStack map[*checkFuncInfo]bool
	memo        map[requireMemoKey]requireMemoVal
	cycleMemo   map[requireMemoKey]requireMemoVal
	cycleHits   map[*checkFuncInfo]bool
}

func newRequireCallWalker(pkg *checkGoPkg, fn *checkFuncInfo, targets []string, memo map[requireMemoKey]requireMemoVal) *requireCallWalker {
	return &requireCallWalker{
		pkg:         pkg,
		fn:          fn,
		targets:     targets,
		env:         newEntryFuncEnv(fn),
		varTypes:    collectPkgVarTypes(pkg, fn.dir),
		found:       map[string]bool{},
		litStack:    map[*ast.FuncLit]bool{},
		pkgVarStack: map[ast.Expr]bool{},
		helperStack: map[*checkFuncInfo]bool{fn: true},
		memo:        memo,
		cycleMemo:   map[requireMemoKey]requireMemoVal{},
	}
}

func newEntryFuncEnv(fn *checkFuncInfo) *localEnv {
	env := newLocalEnv()
	if fn == nil || fn.decl == nil {
		return env
	}
	bindFieldListVals(env, fn.decl.Recv, nil)
	if fn.decl.Type != nil {
		bindFieldListVals(env, fn.decl.Type.Params, nil)
		bindFieldListVals(env, fn.decl.Type.Results, nil)
	}
	return env
}

func collectFuncVarTypes(pkg *checkGoPkg, fn *checkFuncInfo) map[string]string {
	out := collectPkgVarTypes(pkg, fn.dir)
	if fn.decl == nil {
		return out
	}
	addFieldTypes(fn.decl.Recv, out)
	if fn.decl.Type != nil {
		addFieldTypes(fn.decl.Type.Params, out)
		addFieldTypes(fn.decl.Type.Results, out)
	}
	return out
}

func collectPkgVarTypes(pkg *checkGoPkg, dir string) map[string]string {
	out := map[string]string{}
	if pkg == nil {
		return out
	}
	for _, rel := range slices.Sorted(maps.Keys(pkg.files)) {
		if path.Dir(rel) != dir {
			continue
		}
		collectFilePkgVarTypes(pkg.files[rel], pkg.isPkgBuiltinShadowed(dir, pkg.fileImports[rel], "new"), out)
	}
	return out
}

func collectFilePkgVarTypes(f *ast.File, newShadowed bool, out map[string]string) {
	if f == nil {
		return
	}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, sp := range gd.Specs {
			if vs, ok := sp.(*ast.ValueSpec); ok {
				recordPkgVarSpecTypes(vs, newShadowed, out)
			}
		}
	}
}

func recordPkgVarSpecTypes(vs *ast.ValueSpec, newShadowed bool, out map[string]string) {
	declType := recvTypeFromExpr(vs.Type)
	for i, nm := range vs.Names {
		if nm.Name == "_" {
			continue
		}
		if declType != "" && declType != "any" {
			out[nm.Name] = declType
			continue
		}
		if i < len(vs.Values) {
			if t := inferPkgVarInitType(vs.Values[i], newShadowed); t != "" {
				out[nm.Name] = t
			}
		}
	}
}

func inferPkgVarInitType(e ast.Expr, newShadowed bool) string {
	switch x := unwrapCallFun(e).(type) {
	case *ast.CompositeLit:
		return recvTypeFromExpr(x.Type)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return inferPkgVarInitType(x.X, newShadowed)
		}
	case *ast.CallExpr:
		if !newShadowed {
			if id, ok := unwrapCallFun(x.Fun).(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
				return recvTypeFromExpr(x.Args[0])
			}
		}
	}
	return ""
}

func addFieldTypes(fl *ast.FieldList, out map[string]string) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		tname := recvTypeFromExpr(f.Type)
		if tname == "" {
			continue
		}
		for _, nm := range f.Names {
			out[nm.Name] = tname
		}
	}
}

func (w *requireCallWalker) pushEnv() {
	if w.env == nil {
		w.env = newLocalEnv()
	}
	w.env.push()
}

func (w *requireCallWalker) popEnv() {
	if w.env != nil {
		w.env.pop()
	}
}

func (w *requireCallWalker) bindLocal(name string, val localVal, isDef bool) {
	if w.env == nil {
		w.env = newLocalEnv()
	}
	if isDef {
		w.env.declare(name, val)
		return
	}
	w.env.assign(name, val)
}

func (w *requireCallWalker) evalRHSBinding(rhs ast.Expr) localVal {
	return w.recvResolver().evalCallableVal(rhs)
}

func (w *requireCallWalker) walkBlock(block *ast.BlockStmt) {
	if block == nil {
		return
	}
	w.pushEnv()
	defer w.popEnv()
	w.walkBlockStmts(block)
}

func (w *requireCallWalker) walkBlockStmts(block *ast.BlockStmt) {
	if block == nil {
		return
	}
	for _, st := range block.List {
		w.walkStmt(st)
		if stmtTerminates(st, w.isBuiltinShadowed("panic")) {
			break
		}
	}
}

func (w *requireCallWalker) walkStmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		w.walkBlock(s)
	case *ast.IfStmt:
		w.walkIfStmt(s)
	case *ast.SwitchStmt:
		w.walkSwitchStmt(s.Init, s.Tag, s.Body)
	case *ast.TypeSwitchStmt:
		w.walkSwitchStmt(s.Init, s.Assign, s.Body)
	case *ast.SelectStmt:
		w.walkSwitchStmt(nil, nil, s.Body)
	case *ast.ForStmt:
		w.walkForStmt(s)
	case *ast.RangeStmt:
		w.walkRangeStmt(s)
	case *ast.DeferStmt:
		w.walkDeferOrGo(s.Call)
	case *ast.GoStmt:
		w.walkDeferOrGo(s.Call)
	case *ast.LabeledStmt:
		w.walkStmt(s.Stmt)
	default:
		w.walkLeafStmt(stmt)
	}
}

func (w *requireCallWalker) walkLeafStmt(stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		w.walkExpr(s.X)
	case *ast.AssignStmt:
		w.walkAssignStmt(s)
	case *ast.ReturnStmt:
		for _, res := range s.Results {
			w.walkExpr(res)
			w.walkEscapingLocalFunc(res)
		}
	case *ast.SendStmt:
		w.walkExpr(s.Chan)
		w.walkExpr(s.Value)
	case *ast.IncDecStmt:
		w.walkExpr(s.X)
	case *ast.DeclStmt:
		w.walkDeclStmt(s)
	}
}

func (w *requireCallWalker) walkAssignStmt(s *ast.AssignStmt) {
	w.walkExprs(s.Lhs)
	isDef := s.Tok == token.DEFINE
	if len(s.Lhs) == len(s.Rhs) && (s.Tok == token.DEFINE || s.Tok == token.ASSIGN) {
		w.walkParallelAssign(s.Lhs, s.Rhs, isDef)
		return
	}
	w.walkExprs(s.Rhs)
	var retTypes []string
	var retVals []localVal
	if len(s.Rhs) == 1 && (isDef || s.Tok == token.ASSIGN) {
		retTypes = w.inferCallReturnTypes(s.Rhs[0])
		if call, ok := unwrapCallFun(s.Rhs[0]).(*ast.CallExpr); ok {
			retVals = w.recvResolver().resolveCallReturnSlots(call)
		}
	}
	res := w.recvResolver()
	for i, lhs := range s.Lhs {
		var v localVal
		if i < len(retVals) {
			v = retVals[i]
		}
		assignLHSBinding(w.env, res, lhs, v, sliceTypeAt(retTypes, i), isDef)
	}
}

func (w *requireCallWalker) walkParallelAssign(lhsList, rhsList []ast.Expr, isDef bool) {
	vals := make([]localVal, len(rhsList))
	types := make([]string, len(rhsList))
	for i, rhs := range rhsList {
		_, lhsIsIdent := lhsList[i].(*ast.Ident)
		if !lhsIsIdent || !isFuncLitExpr(rhs) {
			w.walkExpr(rhs)
		}
		if !lhsIsIdent {
			w.walkEscapingLocalFunc(rhs)
		}
		vals[i] = w.evalRHSBinding(rhs)
		types[i] = w.inferExprType(rhs)
	}
	res := w.recvResolver()
	for i, lhs := range lhsList {
		assignLHSBinding(w.env, res, lhs, vals[i], types[i], isDef)
	}
}

func (w *requireCallWalker) walkDeclStmt(s *ast.DeclStmt) {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, sp := range gd.Specs {
		switch spec := sp.(type) {
		case *ast.ValueSpec:
			w.walkValueSpec(spec)
		case *ast.TypeSpec:
			if spec.Name != nil && spec.Name.Name != "_" {
				w.bindLocal(spec.Name.Name, localVal{}, true)
				setEnvVarType(w.env, spec.Name.Name, "", true)
			}
		}
	}
}

func (w *requireCallWalker) walkValueSpec(vs *ast.ValueSpec) {
	types := w.recvResolver().inferValueSpecTypes(vs)
	if len(vs.Values) == len(vs.Names) {
		vals := make([]localVal, len(vs.Values))
		for i, val := range vs.Values {
			if !isFuncLitExpr(val) {
				w.walkExpr(val)
			}
			vals[i] = w.evalRHSBinding(val)
		}
		for i, nm := range vs.Names {
			if nm.Name == "_" {
				continue
			}
			w.bindLocal(nm.Name, vals[i], true)
			setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
		}
		return
	}
	w.walkExprs(vs.Values)
	for i, nm := range vs.Names {
		if nm.Name == "_" {
			continue
		}
		w.bindLocal(nm.Name, localVal{}, true)
		setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
	}
}

func (w *requireCallWalker) isBuiltinShadowed(name string) bool {
	return w.env.isDeclared(name) || w.pkg.isPkgBuiltinShadowed(w.fn.dir, w.fn.imports, name)
}

func (w *requireCallWalker) walkIfStmt(s *ast.IfStmt) {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		w.walkStmt(s.Init)
	}
	if isDeadFalseIf(s) && !w.isBuiltinShadowed("false") {
		if s.Else != nil {
			w.walkStmt(s.Else)
		}
		return
	}
	w.walkExpr(s.Cond)
	postInitEnv := w.env.clone()
	panicShadowed := w.isBuiltinShadowed("panic")
	w.walkBlock(s.Body)
	thenEnv := w.env
	thenStops := stmtTerminates(s.Body, panicShadowed)
	w.env = postInitEnv
	if s.Else == nil {
		if !thenStops {
			w.env = mergeLocalEnvs([]*localEnv{thenEnv, postInitEnv})
		}
		return
	}
	w.walkStmt(s.Else)
	w.env = mergeIfElseEnv(thenEnv, w.env, thenStops, stmtTerminates(s.Else, panicShadowed))
}

func (w *requireCallWalker) walkSwitchStmt(init ast.Stmt, header ast.Node, body *ast.BlockStmt) {
	w.pushEnv()
	defer w.popEnv()
	if init != nil {
		w.walkStmt(init)
	}
	switch h := header.(type) {
	case ast.Expr:
		w.walkExpr(h)
	case ast.Stmt:
		w.walkStmt(h)
	}
	if body == nil {
		return
	}
	if hasCaseClauses(body) {
		w.walkCaseClauses(body)
		return
	}
	headerEnv := w.env.clone()
	var exitEnvs []*localEnv
	hasDef := false
	for _, st := range body.List {
		exitEnv, isDef := w.walkSwitchClause(st, headerEnv)
		hasDef = hasDef || isDef
		if exitEnv != nil {
			exitEnvs = append(exitEnvs, exitEnv)
		}
	}
	if !hasDef {
		exitEnvs = append(exitEnvs, headerEnv)
	}
	if len(exitEnvs) > 0 {
		w.env = mergeLocalEnvs(exitEnvs)
	} else {
		w.env = headerEnv
	}
}

func hasCaseClauses(body *ast.BlockStmt) bool {
	for _, st := range body.List {
		if _, ok := st.(*ast.CaseClause); ok {
			return true
		}
	}
	return false
}

type reqSwitchClause struct {
	cc  *ast.CaseClause
	env *localEnv
}

func (w *requireCallWalker) walkCaseClauses(body *ast.BlockStmt) {
	clauses, afterHeadersEnv, hasDef := w.evalReqSwitchHeaders(body)
	var exitEnvs []*localEnv
	var fallEnv *localEnv
	hasFall := false
	for _, item := range clauses {
		w.env = combineFallthroughEnv(item.env, fallEnv, hasFall)
		w.pushEnv()
		clausePanicShadowed := w.isBuiltinShadowed("panic")
		for _, sub := range item.cc.Body {
			w.walkStmt(sub)
			if stmtTerminates(sub, w.isBuiltinShadowed("panic")) {
				break
			}
		}
		w.popEnv()
		if clauseEndsWithFallthrough(item.cc.Body) {
			hasFall, fallEnv = true, w.env.clone()
			continue
		}
		hasFall, fallEnv = false, nil
		if clauseContinuesAfterSwitch(item.cc.Body, clausePanicShadowed) {
			exitEnvs = append(exitEnvs, w.env.clone())
		}
	}
	if !hasDef {
		exitEnvs = append(exitEnvs, afterHeadersEnv)
	}
	if len(exitEnvs) > 0 {
		w.env = mergeLocalEnvs(exitEnvs)
	} else {
		w.env = afterHeadersEnv
	}
}

func (w *requireCallWalker) evalReqSwitchHeaders(body *ast.BlockStmt) ([]reqSwitchClause, *localEnv, bool) {
	var clauses []reqSwitchClause
	defIdx := -1
	for _, st := range body.List {
		cc, ok := st.(*ast.CaseClause)
		if !ok {
			continue
		}
		idx := len(clauses)
		clauses = append(clauses, reqSwitchClause{cc: cc})
		if cc.List == nil {
			defIdx = idx
			continue
		}
		matchEnvs := make([]*localEnv, 0, len(cc.List))
		for _, e := range cc.List {
			w.walkExpr(e)
			matchEnvs = append(matchEnvs, w.env.clone())
		}
		clauses[idx].env = mergeLocalEnvs(matchEnvs)
	}
	afterEnv := w.env.clone()
	if defIdx >= 0 {
		clauses[defIdx].env = afterEnv.clone()
	}
	return clauses, afterEnv, defIdx >= 0
}

func (w *requireCallWalker) walkSwitchClause(st ast.Stmt, headerEnv *localEnv) (*localEnv, bool) {
	w.env = headerEnv.clone()
	w.pushEnv()
	stmts, isDef := w.walkClauseHeader(st)
	clausePanicShadowed := w.isBuiltinShadowed("panic")
	for _, sub := range stmts {
		w.walkStmt(sub)
		if stmtTerminates(sub, w.isBuiltinShadowed("panic")) {
			break
		}
	}
	w.popEnv()
	if clauseContinuesAfterSwitch(stmts, clausePanicShadowed) {
		return w.env.clone(), isDef
	}
	return nil, isDef
}

func (w *requireCallWalker) walkClauseHeader(stmt ast.Stmt) ([]ast.Stmt, bool) {
	switch c := stmt.(type) {
	case *ast.CaseClause:
		w.walkExprs(c.List)
		return c.Body, c.List == nil
	case *ast.CommClause:
		if c.Comm != nil {
			w.walkStmt(c.Comm)
		}
		return c.Body, c.Comm == nil
	}
	return nil, false
}

func (w *requireCallWalker) walkForStmt(s *ast.ForStmt) {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		w.walkStmt(s.Init)
	}
	if s.Cond != nil {
		w.walkExpr(s.Cond)
	}
	loopEnv := w.env.clone()
	for range maxCheckFixpointPasses {
		w.env = loopEnv.clone()
		w.walkBlock(s.Body)
		if s.Post != nil {
			w.walkStmt(s.Post)
		}
		if s.Cond != nil {
			w.walkExpr(s.Cond)
		}
		if !mergeEnvInto(loopEnv, w.env) {
			break
		}
	}
	w.env = loopEnv
}

const maxCheckFixpointPasses = 64

func (w *requireCallWalker) walkRangeStmt(s *ast.RangeStmt) {
	w.pushEnv()
	defer w.popEnv()
	if _, isLit := unwrapCallFun(s.X).(*ast.FuncLit); !isLit {
		w.walkExpr(s.X)
	}
	if iterTargets := w.recvResolver().resolveRangeIterTargets(s.X); len(iterTargets) > 0 {
		invoked := false
		spec := &rangeYieldSpec{stmt: s, invoked: &invoked}
		synth, captured := rangeIterCallAndCaptured(s, spec, w.evalRHSBinding)
		w.evalTargetsCall(synth, iterTargets, captured)
		if invoked {
			return
		}
	}
	loopEnv := w.env.clone()
	for range maxCheckFixpointPasses {
		w.env = loopEnv.clone()
		w.bindRangeVars(s)
		w.walkBlock(s.Body)
		if !mergeEnvInto(loopEnv, w.env) {
			break
		}
	}
	w.env = loopEnv
}

func unwrapRangeExpr(e ast.Expr) ast.Expr {
	for {
		e = unwrapCallFun(e)
		switch x := e.(type) {
		case *ast.SliceExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return e
			}
			e = x.X
		default:
			return e
		}
	}
}

func rangeElemLocalVal(env *localEnv, res recvTypeResolver, rangeExpr ast.Expr, evalRHS func(ast.Expr) localVal) localVal {
	if rangeExpr == nil || evalRHS == nil {
		return localVal{}
	}
	switch x := unwrapRangeExpr(rangeExpr).(type) {
	case *ast.Ident:
		if env != nil && env.isDeclared(x.Name) {
			return evalRHS(x)
		}
		if res.pkg != nil && res.fn != nil {
			if pv, ok := res.resolvePkgVarLocalVal(res.fn, x.Name, nil); ok {
				return pv
			}
		}
	case *ast.SelectorExpr:
		if fv, ok := res.lookupSelectorFieldVal(x, evalRHS); ok {
			return fv
		}
	case *ast.CallExpr, *ast.CompositeLit:
		return evalRHS(x)
	}
	return localVal{}
}

func bindRangeVarsInEnv(env *localEnv, res recvTypeResolver, s *ast.RangeStmt, evalRHS func(ast.Expr) localVal) {
	isDef := s.Tok == token.DEFINE
	if env == nil || (!isDef && s.Tok != token.ASSIGN) {
		return
	}
	bindOne := func(expr ast.Expr, val localVal) {
		if id, ok := expr.(*ast.Ident); ok && id.Name != "_" {
			if isDef {
				env.declare(id.Name, val)
			} else {
				env.assign(id.Name, val)
			}
			setEnvVarType(env, id.Name, "", isDef)
		}
	}
	bindOne(s.Key, localVal{})
	bindOne(s.Value, rangeElemLocalVal(env, res, s.X, evalRHS))
}

func (w *requireCallWalker) bindRangeVars(s *ast.RangeStmt) {
	if w.env == nil {
		w.env = newLocalEnv()
	}
	bindRangeVarsInEnv(w.env, w.recvResolver(), s, w.evalRHSBinding)
}

func (w *requireCallWalker) walkDeferOrGo(call *ast.CallExpr) {
	if call == nil {
		return
	}
	savedEnv := w.env.clone()
	w.walkCallExpr(call)
	w.env = savedEnv
}

func (w *requireCallWalker) walkExprs(exprs []ast.Expr) {
	for _, e := range exprs {
		w.walkExpr(e)
	}
}

func (w *requireCallWalker) walkExpr(e ast.Expr) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ast.CallExpr:
		w.walkCallExpr(x)
	case *ast.FuncLit:
		w.walkFuncLit(localTarget{fn: x}, nil, nil)
	case *ast.BinaryExpr:
		w.walkExpr(x.X)
		w.walkExpr(x.Y)
	case *ast.ParenExpr:
		w.walkExpr(x.X)
	case *ast.UnaryExpr:
		w.walkExpr(x.X)
	case *ast.StarExpr:
		w.walkExpr(x.X)
	case *ast.SelectorExpr:
		w.walkExpr(x.X)
	case *ast.TypeAssertExpr:
		w.walkExpr(x.X)
	case *ast.IndexExpr:
		w.walkExpr(x.X)
		w.walkExpr(x.Index)
	case *ast.IndexListExpr:
		w.walkExpr(x.X)
		w.walkExprs(x.Indices)
	case *ast.SliceExpr:
		w.walkExprs([]ast.Expr{x.X, x.Low, x.High, x.Max})
	case *ast.CompositeLit:
		w.walkExprs(x.Elts)
	case *ast.KeyValueExpr:
		w.walkExpr(x.Key)
		w.walkExpr(x.Value)
	case *ast.Ellipsis:
		w.walkExpr(x.Elt)
	}
}

func (w *requireCallWalker) walkEscapingLocalFunc(e ast.Expr) {
	id, ok := unwrapCallFun(e).(*ast.Ident)
	if !ok {
		return
	}
	targets, found := w.env.lookupBindings(id.Name)
	if !found {
		return
	}
	for _, tgt := range targets {
		if tgt.fn != nil {
			w.walkFuncLit(tgt, nil, nil)
		}
	}
}

func (w *requireCallWalker) walkCallExpr(call *ast.CallExpr) {
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		argVals := w.evalCallArgs(call.Args, true)
		w.walkFuncLit(localTarget{fn: fl}, call.Args, &callArgBindings{args: argVals})
		return
	}
	w.walkExpr(call.Fun)
	skipLits := w.callHasLocalOrPkgBody(call)
	argVals := w.evalCallArgs(call.Args, skipLits)
	captured := &callArgBindings{recv: w.evalCallRecv(call), args: argVals}
	if applyCollectionCopyCall(w.env, w.recvResolver(), call, w.evalRHSBinding, captured) {
		return
	}
	if !skipLits {
		for _, arg := range call.Args {
			w.walkEscapingLocalFunc(arg)
		}
	}
	w.visitCall(call, captured)
}

func (w *requireCallWalker) evalCallArgs(args []ast.Expr, skipLits bool) []localVal {
	if len(args) == 0 {
		return nil
	}
	if len(args) == 1 {
		if !(skipLits && isFuncLitExpr(args[0])) {
			w.walkExpr(args[0])
		}
		if call, ok := unwrapCallFun(args[0]).(*ast.CallExpr); ok {
			if slots := w.recvResolver().resolveCallReturnSlots(call); len(slots) > 1 {
				return slots
			}
		}
		return []localVal{w.evalRHSBinding(args[0])}
	}
	vals := make([]localVal, len(args))
	for i, arg := range args {
		if !(skipLits && isFuncLitExpr(arg)) {
			w.walkExpr(arg)
		}
		vals[i] = w.evalRHSBinding(arg)
	}
	return vals
}

func (w *requireCallWalker) evalCallRecv(call *ast.CallExpr) []localVal {
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok {
		return []localVal{w.evalRHSBinding(sel.X)}
	}
	return nil
}

func (w *requireCallWalker) callHasLocalOrPkgBody(call *ast.CallExpr) bool {
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok {
		if _, found := w.env.lookupBindings(id.Name); found {
			return true
		}
		if len(w.pkg.pkgVarsByDir[w.fn.dir][id.Name]) > 0 {
			return true
		}
	}
	callees, _ := w.samePkgRequireCallees(call, effectiveImports(w.fn.imports, w.env), "")
	return len(callees) > 0
}

func (w *requireCallWalker) visitCall(call *ast.CallExpr, captured *callArgBindings) {
	if targets, found := w.recvResolver().lookupIndirectCallTargets(call, func(lit *ast.CompositeLit) []localTarget {
		return w.evalRHSBinding(lit).targets
	}); found {
		w.evalTargetsCall(call, targets, captured)
		return
	}
	w.visitResolvedCall(call, effectiveImports(w.fn.imports, w.env), "", captured)
}

func (w *requireCallWalker) evalTargetsCall(call *ast.CallExpr, targets []localTarget, captured *callArgBindings) {
	if len(targets) == 0 {
		return
	}
	if len(targets) == 1 {
		w.evalSingleTarget(call, targets[0], captured)
		return
	}
	baseEnv := w.env.clone()
	envs := make([]*localEnv, 0, len(targets))
	for _, tgt := range targets {
		w.env = baseEnv.clone()
		w.evalSingleTarget(call, tgt, captured)
		envs = append(envs, w.env)
	}
	w.env = mergeLocalEnvs(envs)
}

func (w *requireCallWalker) evalSingleTarget(call *ast.CallExpr, tgt localTarget, captured *callArgBindings) {
	if tgt.unknown {
		return
	}
	if tgt.fn != nil {
		w.walkFuncLit(tgt, call.Args, captured)
		return
	}
	if tgt.expr == nil {
		return
	}
	synth := &ast.CallExpr{Fun: tgt.expr, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	imp := effectiveImports(w.fn.imports, w.env)
	if tgt.imp != nil {
		imp = *tgt.imp
	}
	nextCaptured := withTargetMethodExpr(captured, synth, tgt, w.evalCallRecv, func(args []ast.Expr) []localVal {
		return w.resolveFuncLitArgs(args, nil)
	})
	w.visitResolvedCall(synth, imp, tgt.recvType, nextCaptured)
}

func (w *requireCallWalker) walkFuncLit(tgt localTarget, args []ast.Expr, captured *callArgBindings) {
	fl := tgt.fn
	if fl == nil || fl.Body == nil || w.litStack[fl] {
		return
	}
	argVals := w.resolveFuncLitArgs(args, captured)
	prevEnv, prevFn := w.env, w.fn
	nextEnv, nextFn, argVals, swapped := prepareClosureScope(tgt, w.env, w.fn, argVals)
	if swapped {
		w.env, w.fn = nextEnv, nextFn
	}
	w.pushEnv()
	if fl.Type != nil {
		bindFieldListVals(w.env, fl.Type.Params, argVals)
		bindTopFrameParamAliases(w.env, fl.Type.Params)
		bindFieldListVals(w.env, fl.Type.Results, nil)
	}
	w.litStack[fl] = true
	if tgt.rangeYield != nil {
		*tgt.rangeYield.invoked = true
		assignRangeYieldArgs(w.env, tgt.rangeYield.stmt, argVals)
	}
	w.walkBlockStmts(fl.Body)
	delete(w.litStack, fl)
	paramOuts := extractFuncLitParamOuts(w.env, fl)
	w.popEnv()
	if swapped {
		updated := w.env
		w.env, w.fn = restoreClosureScope(tgt, prevEnv, updated), prevFn
		applySwappedClosurePkgVars(w.env, w.recvResolver(), updated)
	}
	applyFuncLitParamOuts(w.env, w.recvResolver(), fl, args, paramOuts)
}

func (w *requireCallWalker) resolveFuncLitArgs(args []ast.Expr, captured *callArgBindings) []localVal {
	if captured != nil {
		return captured.args
	}
	if len(args) == 0 {
		return nil
	}
	out := make([]localVal, len(args))
	for i, arg := range args {
		out[i] = w.evalRHSBinding(arg)
	}
	return out
}

func (w *requireCallWalker) visitResolvedCall(call *ast.CallExpr, imp importAliases, boundRecv string, captured *callArgBindings) {
	for _, target := range w.targets {
		if callMatchesTarget(call, imp, target) {
			w.found[target] = true
		}
	}
	callees, ambiguous := w.samePkgRequireCallees(call, imp, boundRecv)
	if len(callees) == 0 {
		w.visitPkgVarCallee(call, captured)
		return
	}
	if ambiguous {
		w.visitAmbiguousCallees(callees, call, captured)
		return
	}
	baseEnv := w.env
	var exitEnvs []*localEnv
	for _, helper := range callees {
		w.env = baseEnv.clone()
		res := w.evalHelperFound(helper, call, captured)
		addMissingKeys(w.found, res.found)
		if exitEnv := applyHelperExitEnv(baseEnv, w.recvResolver(), helper, call, captured, res.callerEnv, res.argOuts); exitEnv != nil {
			exitEnvs = append(exitEnvs, exitEnv)
		}
	}
	w.env = applyHelperCallerEnvs(baseEnv, exitEnvs)
}

func (w *requireCallWalker) visitAmbiguousCallees(callees []*checkFuncInfo, call *ast.CallExpr, captured *callArgBindings) {
	baseEnv := w.env
	var common map[string]bool
	var exitEnvs []*localEnv
	for _, helper := range callees {
		w.env = baseEnv.clone()
		res := w.evalHelperFound(helper, call, captured)
		if exitEnv := applyHelperExitEnv(baseEnv, w.recvResolver(), helper, call, captured, res.callerEnv, res.argOuts); exitEnv != nil {
			exitEnvs = append(exitEnvs, exitEnv)
		}
		if common == nil {
			common = cloneStringBoolMap(res.found)
			continue
		}
		for k := range common {
			if !res.found[k] {
				delete(common, k)
			}
		}
	}
	w.env = applyHelperCallerEnvs(baseEnv, exitEnvs)
	addMissingKeys(w.found, common)
}

func (w *requireCallWalker) evalHelperFound(helper *checkFuncInfo, call *ast.CallExpr, captured *callArgBindings) requireMemoVal {
	if helper.decl.Body == nil {
		return requireMemoVal{}
	}
	if w.helperStack[helper] {
		w.markCycleHit(helper)
		return requireMemoVal{}
	}
	return w.runHelperRequireCall(helper, call, captured)
}

func (w *requireCallWalker) markCycleHit(helper *checkFuncInfo) {
	if w.cycleHits == nil {
		w.cycleHits = map[*checkFuncInfo]bool{}
	}
	w.cycleHits[helper] = true
}

func (w *requireCallWalker) runHelperRequireCall(helper *checkFuncInfo, call *ast.CallExpr, captured *callArgBindings) requireMemoVal {
	subEnv := w.bindRequireHelperEnv(helper.decl, call, captured)
	key := requireMemoKey{helper: helper, envKey: helperEnvKey(subEnv)}
	if cached, ok := w.memo[key]; ok {
		return cached
	}
	if cached, ok := w.cycleMemo[key]; ok {
		return cached
	}
	w.helperStack[helper] = true
	sub := &requireCallWalker{
		pkg:         w.pkg,
		fn:          helper,
		targets:     w.targets,
		env:         subEnv,
		varTypes:    w.varTypes,
		found:       map[string]bool{},
		litStack:    w.litStack,
		pkgVarStack: w.pkgVarStack,
		helperStack: w.helperStack,
		memo:        w.memo,
		cycleMemo:   w.cycleMemo,
	}
	sub.walkBlockStmts(helper.decl.Body)
	delete(w.helperStack, helper)
	val := requireMemoVal{
		found:     cloneStringBoolMap(sub.found),
		callerEnv: sub.env.caller.clone(),
		argOuts:   extractHelperArgOuts(sub.env, helper.decl),
	}
	storeCycleAwareMemo(helper, key, val, w.memo, w.cycleMemo, sub.cycleHits, &w.cycleHits)
	return val
}

func (w *requireCallWalker) bindRequireHelperEnv(decl *ast.FuncDecl, call *ast.CallExpr, captured *callArgBindings) *localEnv {
	subEnv := newLocalEnv()
	if decl == nil {
		return subEnv
	}
	var rawRecv, rawArgs []localVal
	if captured != nil {
		rawRecv = captured.recv
		rawArgs = captured.args
	} else if call != nil {
		rawRecv = w.evalCallRecv(call)
		rawArgs = w.resolveFuncLitArgs(call.Args, nil)
	}
	rawRecv, rawArgs = splitHelperRecvArgs(decl, rawRecv, rawArgs, isMethodExprBinding(w.recvResolver(), call, captured))
	hasClosure := false
	if decl.Recv != nil {
		recv, hc := attachHelperClosureEnv(rawRecv, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(subEnv, decl.Recv, recv)
	}
	if decl.Type != nil {
		args, hc := attachHelperClosureEnv(rawArgs, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(subEnv, decl.Type.Params, args)
		bindFieldListVals(subEnv, decl.Type.Results, nil)
	}
	bindHelperParamAliases(subEnv, decl)
	seedHelperPkgVars(subEnv, w.env)
	if hasClosure && w.env != nil {
		subEnv.caller = w.env.clone()
	}
	return subEnv
}

func (w *requireCallWalker) visitPkgVarCallee(call *ast.CallExpr, captured *callArgBindings) {
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok {
		return
	}
	for _, pv := range w.pkg.pkgVarsByDir[w.fn.dir][id.Name] {
		if w.pkgVarStack[pv.expr] {
			continue
		}
		w.pkgVarStack[pv.expr] = true
		inner := unwrapCallFun(pv.expr)
		if fl, ok := inner.(*ast.FuncLit); ok {
			w.walkFuncLit(localTarget{fn: fl, closureHop: -1, closureFn: pkgVarFuncInfo(w.fn, pv)}, call.Args, captured)
		} else if isIdentOrSelector(inner) {
			synth := &ast.CallExpr{Fun: inner, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
			pvRes := recvTypeResolver{pkg: w.pkg, fn: pkgVarFuncInfo(w.fn, pv)}
			nextCaptured := &callArgBindings{
				args:            w.resolveFuncLitArgs(call.Args, captured),
				methodExprKnown: true,
				isMethodExpr:    pvRes.isMethodExprCall(synth),
			}
			if !nextCaptured.isMethodExpr {
				nextCaptured.recv = w.evalCallRecv(synth)
			}
			w.visitResolvedCall(synth, pv.imports, "", nextCaptured)
		}
		delete(w.pkgVarStack, pv.expr)
	}
}

func isIdentOrSelector(e ast.Expr) bool {
	if _, ok := e.(*ast.Ident); ok {
		return true
	}
	_, ok := e.(*ast.SelectorExpr)
	return ok
}

type recvTypeResolver struct {
	pkg      *checkGoPkg
	fn       *checkFuncInfo
	env      *localEnv
	varTypes map[string]string
}

func (w *requireCallWalker) recvResolver() recvTypeResolver {
	return recvTypeResolver{pkg: w.pkg, fn: w.fn, env: w.env, varTypes: w.varTypes}
}

func (w *requireCallWalker) samePkgRequireCallees(call *ast.CallExpr, imp importAliases, boundRecv string) ([]*checkFuncInfo, bool) {
	return w.recvResolver().samePkgCallees(call, imp, boundRecv)
}

func (w *requireCallWalker) inferExprType(e ast.Expr) string {
	return w.recvResolver().inferExprType(e)
}

func (w *requireCallWalker) inferCallReturnTypes(e ast.Expr) []string {
	return w.recvResolver().inferCallReturnTypes(e)
}

func (r recvTypeResolver) samePkgCallees(call *ast.CallExpr, imp importAliases, boundRecv string) ([]*checkFuncInfo, bool) {
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.Ident:
		var out []*checkFuncInfo
		for _, info := range r.pkg.funcsByDir[r.fn.dir][fn.Name] {
			if info.recv == "" {
				out = append(out, info)
			}
		}
		return out, false
	case *ast.SelectorExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			if _, isImp := imp.byAlias[id.Name]; isImp {
				return nil, false
			}
		}
		return r.resolveMethodCallees(fn, boundRecv)
	}
	return nil, false
}

func (r recvTypeResolver) resolvePkgTypeAlias(tname string) string {
	cur := tname
	for range 8 {
		if cur == "" || strings.Contains(cur, ".") {
			return cur
		}
		next, ok := r.pkg.typeAliasesByDir[r.fn.dir][cur]
		if !ok || next == "" || next == cur {
			return cur
		}
		cur = next
	}
	return cur
}

func (r recvTypeResolver) resolveMethodCallees(sel *ast.SelectorExpr, boundRecv string) ([]*checkFuncInfo, bool) {
	var methods []*checkFuncInfo
	for _, info := range r.pkg.funcsByDir[r.fn.dir][sel.Sel.Name] {
		if info.recv != "" {
			methods = append(methods, info)
		}
	}
	if len(methods) == 0 {
		return nil, false
	}
	recvType := boundRecv
	if recvType == "" {
		recvType = r.inferExprType(sel.X)
	}
	if recvType == "" {
		recvType, _ = r.methodExprType(sel.X)
	}
	if recvType == "" {
		return methods, len(methods) > 1
	}
	return r.lookupPromotedMethods(recvType, methods)
}

func (r recvTypeResolver) lookupPromotedMethods(recvType string, methods []*checkFuncInfo) ([]*checkFuncInfo, bool) {
	level := []string{r.resolvePkgTypeAlias(recvType)}
	visited := map[string]bool{}
	for len(level) > 0 {
		matched, hitIface, nextLevel := r.stepPromotedMethodLevel(level, methods, visited)
		if len(matched) > 0 {
			return matched, len(matched) > 1
		}
		if hitIface {
			return methods, len(methods) > 1
		}
		level = nextLevel
	}
	return nil, false
}

func (r recvTypeResolver) stepPromotedMethodLevel(level []string, methods []*checkFuncInfo, visited map[string]bool) ([]*checkFuncInfo, bool, []string) {
	var matched []*checkFuncInfo
	var nextLevel []string
	hitIface := false
	for _, raw := range level {
		t := r.resolvePkgTypeAlias(raw)
		if t == "" || visited[t] || strings.Contains(t, ".") {
			continue
		}
		visited[t] = true
		if r.pkg.ifaceNamesByDir[r.fn.dir][t] {
			hitIface = true
			continue
		}
		matched = appendRecvMethods(matched, methods, t)
		nextLevel = append(nextLevel, r.pkg.structEmbedsByDir[r.fn.dir][t]...)
	}
	return matched, hitIface, nextLevel
}

func appendRecvMethods(dst, methods []*checkFuncInfo, recv string) []*checkFuncInfo {
	for _, info := range methods {
		if info.recv == recv {
			dst = append(dst, info)
		}
	}
	return dst
}

func (r recvTypeResolver) lookupStructFieldType(owner, field string) string {
	level := []string{r.resolvePkgTypeAlias(owner)}
	visited := map[string]bool{}
	for len(level) > 0 {
		var nextLevel []string
		for _, raw := range level {
			t := r.resolvePkgTypeAlias(raw)
			if t == "" || visited[t] || strings.Contains(t, ".") {
				continue
			}
			visited[t] = true
			if ft := r.pkg.structFieldsByDir[r.fn.dir][t][field]; ft != "" {
				return ft
			}
			nextLevel = append(nextLevel, r.pkg.structEmbedsByDir[r.fn.dir][t]...)
		}
		level = nextLevel
	}
	return ""
}

func (r recvTypeResolver) inferExprType(e ast.Expr) string {
	switch x := unwrapCallFun(e).(type) {
	case *ast.CompositeLit:
		return recvTypeFromExpr(x.Type)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return r.inferExprType(x.X)
		}
	case *ast.StarExpr:
		return r.inferExprType(x.X)
	case *ast.TypeAssertExpr:
		return recvTypeFromExpr(x.Type)
	case *ast.Ident:
		if t, ok := r.env.lookupVarType(x.Name); ok {
			return t
		}
		return r.varTypes[x.Name]
	case *ast.SelectorExpr:
		if owner := r.inferExprType(x.X); owner != "" {
			return r.lookupStructFieldType(owner, x.Sel.Name)
		}
	case *ast.CallExpr:
		return r.inferCallExprType(x)
	}
	return ""
}

func (r recvTypeResolver) isBuiltinShadowed(name string) bool {
	if r.env.isDeclared(name) {
		return true
	}
	return r.fn != nil && r.pkg.isPkgBuiltinShadowed(r.fn.dir, r.fn.imports, name)
}

func (r recvTypeResolver) inferCallExprType(call *ast.CallExpr) string {
	if !r.isBuiltinShadowed("new") {
		if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok && id.Name == "new" && len(call.Args) == 1 {
			return recvTypeFromExpr(call.Args[0])
		}
	}
	if tname := recvTypeFromExpr(call.Fun); tname != "" && !strings.Contains(tname, ".") && r.pkg.typeNamesByDir[r.fn.dir][tname] {
		return tname
	}
	rets := r.inferCallReturnTypes(call)
	if len(rets) > 0 {
		return rets[0]
	}
	return ""
}

func (r recvTypeResolver) inferCallReturnTypes(e ast.Expr) []string {
	call, ok := unwrapCallFun(e).(*ast.CallExpr)
	if !ok {
		return nil
	}
	callees, ambiguous := r.samePkgCallees(call, effectiveImports(r.fn.imports, r.env), "")
	if ambiguous || len(callees) != 1 || callees[0].decl.Type == nil || callees[0].decl.Type.Results == nil {
		return nil
	}
	var out []string
	for _, f := range callees[0].decl.Type.Results.List {
		tname := recvTypeFromExpr(f.Type)
		n := max(1, len(f.Names))
		for range n {
			out = append(out, tname)
		}
	}
	return out
}

func (r recvTypeResolver) inferValueSpecTypes(vs *ast.ValueSpec) []string {
	out := make([]string, len(vs.Names))
	declType := recvTypeFromExpr(vs.Type)
	if declType == "any" {
		declType = ""
	}
	isIface := declType != "" && r.pkg != nil && r.fn != nil && r.pkg.ifaceNamesByDir[r.fn.dir][r.resolvePkgTypeAlias(declType)]
	if declType != "" && !isIface {
		for i := range out {
			out[i] = declType
		}
		return out
	}
	if len(vs.Values) == 1 && len(vs.Names) > 1 {
		rets := r.inferCallReturnTypes(vs.Values[0])
		fillValueSpecTypes(out, rets, declType)
		return out
	}
	for i := range out {
		if i < len(vs.Values) {
			out[i] = r.inferExprType(vs.Values[i])
		}
		if out[i] == "" {
			out[i] = declType
		}
	}
	return out
}

func fillValueSpecTypes(out, rets []string, fallback string) {
	for i := range out {
		out[i] = sliceTypeAt(rets, i)
		if out[i] == "" {
			out[i] = fallback
		}
	}
}

func collectNodeRecvResolver(pkg *checkGoPkg, fn *checkFuncInfo, node ast.Node) recvTypeResolver {
	types := collectFuncVarTypes(pkg, fn)
	ambiguous := map[string]bool{}
	r := recvTypeResolver{pkg: pkg, fn: fn, varTypes: types}
	if node == nil {
		return r
	}
	record := func(name, typ string) {
		recordConservativeVarType(types, ambiguous, name, typ)
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			recordValueSpecConservative(r, x, record)
		case *ast.AssignStmt:
			recordAssignConservative(r, x, record)
		case *ast.RangeStmt:
			recordRangeConservative(x, record)
		case *ast.FuncLit:
			if x.Type != nil {
				recordFieldListConservative(x.Type.Params, record)
				recordFieldListConservative(x.Type.Results, record)
			}
		}
		return true
	})
	return r
}

func recordConservativeVarType(types map[string]string, ambiguous map[string]bool, name, typ string) {
	if name == "" || name == "_" {
		return
	}
	if typ == "" {
		ambiguous[name] = true
		delete(types, name)
		return
	}
	if prev, ok := types[name]; ok && prev != typ {
		ambiguous[name] = true
		delete(types, name)
		return
	}
	if !ambiguous[name] {
		types[name] = typ
	}
}

func recordValueSpecConservative(r recvTypeResolver, vs *ast.ValueSpec, record func(string, string)) {
	declType := recvTypeFromExpr(vs.Type)
	if declType != "" && declType != "any" {
		for _, nm := range vs.Names {
			record(nm.Name, declType)
		}
		return
	}
	if len(vs.Values) == 1 && len(vs.Names) > 1 {
		rets := r.inferCallReturnTypes(vs.Values[0])
		for i, nm := range vs.Names {
			record(nm.Name, sliceTypeAt(rets, i))
		}
		return
	}
	for i, nm := range vs.Names {
		var typ string
		if i < len(vs.Values) {
			typ = r.inferExprType(vs.Values[i])
		}
		record(nm.Name, typ)
	}
}

func recordAssignConservative(r recvTypeResolver, s *ast.AssignStmt, record func(string, string)) {
	if s.Tok != token.DEFINE && s.Tok != token.ASSIGN {
		return
	}
	if len(s.Lhs) == len(s.Rhs) {
		for i, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				record(id.Name, r.inferExprType(s.Rhs[i]))
			}
		}
		return
	}
	var rets []string
	if len(s.Rhs) == 1 {
		rets = r.inferCallReturnTypes(s.Rhs[0])
	}
	for i, lhs := range s.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			record(id.Name, sliceTypeAt(rets, i))
		}
	}
}

func recordRangeConservative(s *ast.RangeStmt, record func(string, string)) {
	if s.Tok != token.DEFINE && s.Tok != token.ASSIGN {
		return
	}
	if id, ok := s.Key.(*ast.Ident); ok {
		record(id.Name, "")
	}
	if id, ok := s.Value.(*ast.Ident); ok {
		record(id.Name, "")
	}
}

func recordFieldListConservative(fl *ast.FieldList, record func(string, string)) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		tname := recvTypeFromExpr(f.Type)
		for _, nm := range f.Names {
			record(nm.Name, tname)
		}
	}
}

func sliceTypeAt(types []string, idx int) string {
	if idx >= 0 && idx < len(types) {
		return types[idx]
	}
	return ""
}

func evalForbidTypeAssert(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	hintsByDir := map[string]*pkgTypeHints{}
	hintsFor := func(file string) *pkgTypeHints {
		dir := path.Dir(file)
		if ph, ok := hintsByDir[dir]; ok {
			return ph
		}
		ph := collectPkgTypeHints(pkg, dir)
		hintsByDir[dir] = ph
		return ph
	}
	var violations []string
	if spec.Func != "" {
		fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
		if len(fns) == 0 {
			return []string{fmt.Sprintf("target function %q not found", spec.Func)}
		}
		visited := map[*checkFuncInfo]bool{}
		seenExpr := map[ast.Expr]bool{}
		var reachable []*checkFuncInfo
		var pkgExprs []pkgVarInit
		for _, fn := range fns {
			pkg.collectTransitiveFuncs(fn, visited, seenExpr, &reachable, &pkgExprs)
		}
		for _, fn := range reachable {
			violations = append(violations, checkTypeAssertsInNode(pkg.fset, fn.file, fn.decl, hintsFor(fn.file), spec.Args)...)
		}
		for _, pv := range pkgExprs {
			violations = append(violations, checkTypeAssertsInNode(pkg.fset, pv.file, pv.expr, hintsFor(pv.file), spec.Args)...)
		}
		return violations
	}
	for _, f := range targetFiles {
		violations = append(violations, checkTypeAssertsInFile(pkg.fset, f, pkg.files[f], hintsFor(f), spec.Args)...)
	}
	return violations
}

func (p *checkGoPkg) collectTransitiveFuncs(root *checkFuncInfo, visited map[*checkFuncInfo]bool, seenExpr map[ast.Expr]bool, out *[]*checkFuncInfo, exprs *[]pkgVarInit) {
	if root == nil || root.decl.Body == nil || visited[root] {
		return
	}
	visited[root] = true
	*out = append(*out, root)
	resolver := collectNodeRecvResolver(p, root, root.decl.Body)
	falseShadowed := funcDeclShadowsFalse(root.decl)
	p.walkCallsMode(root.decl.Body, root.file, root.imports, false, falseShadowed, func(h callHit) {
		callees, _ := resolver.samePkgCallees(h.call, h.imp, "")
		for _, helper := range callees {
			p.collectTransitiveFuncs(helper, visited, seenExpr, out, exprs)
		}
		for _, cb := range p.samePkgCallbackArgs(root.dir, h.call) {
			p.collectTransitiveFuncs(cb, visited, seenExpr, out, exprs)
		}
		p.collectCallPkgVarExprs(root.dir, h.call, seenExpr, exprs)
	})
	shadowed := collectFuncShadowedNames(root.decl)
	p.walkLiveRefHelpers(root, root.decl.Body, shadowed, falseShadowed, resolver,
		func(helper *checkFuncInfo) {
			p.collectTransitiveFuncs(helper, visited, seenExpr, out, exprs)
		},
		func(pv pkgVarInit) {
			if !seenExpr[pv.expr] {
				seenExpr[pv.expr] = true
				*exprs = append(*exprs, pv)
			}
		},
	)
}

func (p *checkGoPkg) collectCallPkgVarExprs(dir string, call *ast.CallExpr, seenExpr map[ast.Expr]bool, exprs *[]pkgVarInit) {
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok {
		return
	}
	for _, pv := range p.pkgVarsByDir[dir][id.Name] {
		if !seenExpr[pv.expr] {
			seenExpr[pv.expr] = true
			*exprs = append(*exprs, pv)
		}
	}
}

type typeHintKind uint8

const (
	hintPlain typeHintKind = iota
	hintSlice
	hintMap
	hintChan
	hintIter1
	hintIter2
)

type typeHintInfo struct {
	kind     typeHintKind
	base     string
	keyHint  *typeHintInfo
	elemHint *typeHintInfo
	results  []typeHintInfo
}

func (h typeHintInfo) isEmpty() bool {
	return h.kind == hintPlain && h.base == "" && h.keyHint == nil && h.elemHint == nil && len(h.results) == 0
}

func (h typeHintInfo) rangeValueHint(ph *pkgTypeHints) typeHintInfo {
	if h.elemHint != nil {
		return resolveNamedHint(*h.elemHint, ph)
	}
	if h.kind == hintPlain && h.base != "" {
		return typeHintInfo{base: h.base}
	}
	return typeHintInfo{}
}

func (h typeHintInfo) rangeKeyHint(ph *pkgTypeHints) typeHintInfo {
	if (h.kind == hintMap || h.kind == hintIter2) && h.keyHint != nil {
		return resolveNamedHint(*h.keyHint, ph)
	}
	return typeHintInfo{}
}

func (h typeHintInfo) rangeSingleHint(ph *pkgTypeHints) typeHintInfo {
	switch h.kind {
	case hintChan, hintIter1:
		if h.elemHint != nil {
			return resolveNamedHint(*h.elemHint, ph)
		}
	case hintMap, hintIter2:
		if h.keyHint != nil {
			return resolveNamedHint(*h.keyHint, ph)
		}
	}
	return typeHintInfo{}
}

type pkgTypeHints struct {
	vars          map[string]typeHintInfo
	namedTypes    map[string]typeHintInfo
	structFields  map[string]map[string]typeHintInfo
	structEmbeds  map[string][]string
	funcReturns   map[string][]typeHintInfo
	methodReturns map[string]map[string][]typeHintInfo
}

func newPkgTypeHints() *pkgTypeHints {
	return &pkgTypeHints{
		vars:          map[string]typeHintInfo{},
		namedTypes:    map[string]typeHintInfo{},
		structFields:  map[string]map[string]typeHintInfo{},
		structEmbeds:  map[string][]string{},
		funcReturns:   map[string][]typeHintInfo{},
		methodReturns: map[string]map[string][]typeHintInfo{},
	}
}

func collectPkgTypeHints(pkg *checkGoPkg, dir string) *pkgTypeHints {
	ph := newPkgTypeHints()
	if pkg == nil {
		return ph
	}
	var dirFiles []string
	for fp := range pkg.files {
		if path.Dir(fp) == dir {
			dirFiles = append(dirFiles, fp)
		}
	}
	slices.Sort(dirFiles)
	for _, fp := range dirFiles {
		collectFileDeclTypeHints(pkg.files[fp], ph)
	}
	for _, fp := range dirFiles {
		collectFileVarTypeHints(pkg.files[fp], ph)
	}
	return ph
}

func collectFileDeclTypeHints(f *ast.File, ph *pkgTypeHints) {
	if f == nil {
		return
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.TYPE {
				collectTypeDeclHints(d, ph)
			}
		case *ast.FuncDecl:
			collectFuncReturnHint(d, ph)
		}
	}
}

func collectTypeDeclHints(gd *ast.GenDecl, ph *pkgTypeHints) {
	for _, sp := range gd.Specs {
		ts, ok := sp.(*ast.TypeSpec)
		if !ok || ts.Name == nil {
			continue
		}
		if st, ok := ts.Type.(*ast.StructType); ok && st.Fields != nil {
			collectStructFieldHints(ts.Name.Name, st, ph)
			continue
		}
		if th := typeHintFromExpr(ts.Type); !th.isEmpty() {
			ph.namedTypes[ts.Name.Name] = th
		}
	}
}

func collectStructFieldHints(structName string, st *ast.StructType, ph *pkgTypeHints) {
	fields := ph.structFields[structName]
	if fields == nil {
		fields = map[string]typeHintInfo{}
		ph.structFields[structName] = fields
	}
	for _, fld := range st.Fields.List {
		th := typeHintFromExpr(fld.Type)
		if len(fld.Names) == 0 {
			if emb := baseIdentName(fld.Type); emb != "" {
				ph.structEmbeds[structName] = append(ph.structEmbeds[structName], emb)
				fields[emb] = th
			}
			continue
		}
		for _, nm := range fld.Names {
			fields[nm.Name] = th
		}
	}
}

func collectFuncReturnHint(d *ast.FuncDecl, ph *pkgTypeHints) {
	if d.Name == nil || d.Type == nil {
		return
	}
	rets := fieldListTypeHints(d.Type.Results)
	if len(rets) == 0 {
		return
	}
	if d.Recv != nil && len(d.Recv.List) > 0 {
		recv := baseIdentName(d.Recv.List[0].Type)
		if recv == "" {
			return
		}
		if ph.methodReturns[recv] == nil {
			ph.methodReturns[recv] = map[string][]typeHintInfo{}
		}
		ph.methodReturns[recv][d.Name.Name] = rets
		return
	}
	ph.funcReturns[d.Name.Name] = rets
}

func fieldListTypeHints(fl *ast.FieldList) []typeHintInfo {
	if fl == nil {
		return nil
	}
	var out []typeHintInfo
	for _, fld := range fl.List {
		th := typeHintFromExpr(fld.Type)
		n := max(1, len(fld.Names))
		for range n {
			out = append(out, th)
		}
	}
	return out
}

func collectFileVarTypeHints(f *ast.File, ph *pkgTypeHints) {
	if f == nil {
		return
	}
	rootScope := &hintScope{vars: ph.vars}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, sp := range gd.Specs {
			if vs, ok := sp.(*ast.ValueSpec); ok {
				collectValueSpecHints(vs, rootScope, ph)
			}
		}
	}
}

func lookupStructMap[V any](ph *pkgTypeHints, table map[string]map[string]V, structName, memberName string, depth int) (V, bool) {
	var zero V
	if ph == nil || structName == "" || depth > 4 {
		return zero, false
	}
	if v, ok := table[structName][memberName]; ok {
		return v, true
	}
	for _, emb := range ph.structEmbeds[structName] {
		if v, ok := lookupStructMap(ph, table, emb, memberName, depth+1); ok {
			return v, true
		}
	}
	return zero, false
}

func (ph *pkgTypeHints) lookupStructField(structName, fieldName string) (typeHintInfo, bool) {
	if ph == nil {
		return typeHintInfo{}, false
	}
	return lookupStructMap(ph, ph.structFields, structName, fieldName, 0)
}

func (ph *pkgTypeHints) lookupMethodReturns(structName, methodName string) ([]typeHintInfo, bool) {
	if ph == nil {
		return nil, false
	}
	return lookupStructMap(ph, ph.methodReturns, structName, methodName, 0)
}

func resolveNamedHint(h typeHintInfo, ph *pkgTypeHints) typeHintInfo {
	if ph == nil {
		return h
	}
	cur := h
	for range 4 {
		if cur.kind != hintPlain || cur.base == "" {
			break
		}
		next, ok := ph.namedTypes[cur.base]
		if !ok || next.isEmpty() {
			break
		}
		cur = next
	}
	return cur
}

func typeHintFromExpr(e ast.Expr) typeHintInfo {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return typeHintFromExpr(x.X)
	case *ast.StarExpr:
		return typeHintFromExpr(x.X)
	case *ast.Ellipsis:
		elem := typeHintFromExpr(x.Elt)
		return typeHintInfo{kind: hintSlice, base: elem.base, elemHint: &elem}
	case *ast.ArrayType:
		elem := typeHintFromExpr(x.Elt)
		return typeHintInfo{kind: hintSlice, base: elem.base, elemHint: &elem}
	case *ast.MapType:
		k := typeHintFromExpr(x.Key)
		v := typeHintFromExpr(x.Value)
		return typeHintInfo{kind: hintMap, base: v.base, keyHint: &k, elemHint: &v}
	case *ast.ChanType:
		v := typeHintFromExpr(x.Value)
		return typeHintInfo{kind: hintChan, base: v.base, elemHint: &v}
	case *ast.FuncType:
		if ih := funcTypeIterHint(x); !ih.isEmpty() {
			return ih
		}
		if res := fieldListTypeHints(x.Results); len(res) > 0 {
			return typeHintInfo{results: res}
		}
		return typeHintInfo{}
	case *ast.IndexExpr:
		if baseIdentName(x.X) == "Seq" {
			elem := typeHintFromExpr(x.Index)
			return typeHintInfo{kind: hintIter1, base: elem.base, elemHint: &elem}
		}
		return typeHintInfo{kind: hintPlain, base: baseIdentName(x.X)}
	case *ast.IndexListExpr:
		if baseIdentName(x.X) == "Seq2" && len(x.Indices) == 2 {
			k := typeHintFromExpr(x.Indices[0])
			v := typeHintFromExpr(x.Indices[1])
			return typeHintInfo{kind: hintIter2, base: v.base, keyHint: &k, elemHint: &v}
		}
		return typeHintInfo{kind: hintPlain, base: baseIdentName(x.X)}
	default:
		return typeHintInfo{kind: hintPlain, base: baseIdentName(e)}
	}
}

func funcTypeIterHint(ft *ast.FuncType) typeHintInfo {
	if ft == nil || ft.Params == nil || ft.Results != nil {
		return typeHintInfo{}
	}
	if len(ft.Params.List) != 1 {
		return typeHintInfo{}
	}
	yieldFn, ok := ft.Params.List[0].Type.(*ast.FuncType)
	if !ok || yieldFn.Params == nil {
		return typeHintInfo{}
	}
	paramTypes := fieldListTypeHints(yieldFn.Params)
	switch len(paramTypes) {
	case 1:
		elem := paramTypes[0]
		return typeHintInfo{kind: hintIter1, base: elem.base, elemHint: &elem}
	case 2:
		k, v := paramTypes[0], paramTypes[1]
		return typeHintInfo{kind: hintIter2, base: v.base, keyHint: &k, elemHint: &v}
	}
	return typeHintInfo{}
}

func checkTypeAssertsInFile(fset *token.FileSet, file string, f *ast.File, ph *pkgTypeHints, targets []string) []string {
	if f == nil {
		return nil
	}
	var violations []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			violations = append(violations, checkTypeAssertsInNode(fset, file, d, ph, targets)...)
		case *ast.GenDecl:
			violations = append(violations, checkTypeAssertsInNode(fset, file, d, ph, targets)...)
		}
	}
	return violations
}

type hintScope struct {
	parent *hintScope
	vars   map[string]typeHintInfo
}

func newHintScope(parent *hintScope) *hintScope {
	return &hintScope{parent: parent, vars: map[string]typeHintInfo{}}
}

func (s *hintScope) lookup(name string) (typeHintInfo, bool) {
	for cur := s; cur != nil; cur = cur.parent {
		if h, ok := cur.vars[name]; ok {
			return h, true
		}
	}
	return typeHintInfo{}, false
}

func (s *hintScope) declare(name string, th typeHintInfo) {
	if s == nil || name == "" || name == "_" {
		return
	}
	s.vars[name] = th
}

func (s *hintScope) assign(name string, th typeHintInfo) {
	if s == nil || name == "" || name == "_" {
		return
	}
	for cur := s; cur != nil; cur = cur.parent {
		prev, ok := cur.vars[name]
		if !ok {
			continue
		}
		if cur == s || prev.isEmpty() || prev.base == "any" {
			cur.vars[name] = th
		}
		return
	}
	s.vars[name] = th
}

type typeAssertWalker struct {
	fset       *token.FileSet
	file       string
	ph         *pkgTypeHints
	targets    []string
	violations []string
}

func checkTypeAssertsInNode(fset *token.FileSet, file string, root ast.Node, ph *pkgTypeHints, targets []string) []string {
	w := &typeAssertWalker{fset: fset, file: file, ph: ph, targets: targets}
	rootScope := newHintScope(nil)
	if ph != nil {
		for k, v := range ph.vars {
			rootScope.vars[k] = v
		}
	}
	w.walkNode(root, rootScope)
	return w.violations
}

func (w *typeAssertWalker) walkNode(n ast.Node, scope *hintScope) {
	if n == nil {
		return
	}
	switch x := n.(type) {
	case *ast.FuncDecl:
		w.walkFuncDecl(x, scope)
	case *ast.FuncLit:
		w.walkFuncLit(x, scope)
	case *ast.GenDecl:
		w.walkGenDecl(x, scope)
	case ast.Stmt:
		w.walkStmt(x, scope)
	case ast.Expr:
		w.walkExpr(x, scope)
	}
}

func (w *typeAssertWalker) walkFuncDecl(d *ast.FuncDecl, parent *hintScope) {
	fnScope := newHintScope(parent)
	bindFieldListHints(d.Recv, fnScope, w.ph)
	if d.Type != nil {
		bindFieldListHints(d.Type.Params, fnScope, w.ph)
		bindFieldListHints(d.Type.Results, fnScope, w.ph)
	}
	w.walkBlockBody(d.Body, fnScope)
}

func (w *typeAssertWalker) walkFuncLit(lit *ast.FuncLit, parent *hintScope) {
	fnScope := newHintScope(parent)
	if lit.Type != nil {
		bindFieldListHints(lit.Type.Params, fnScope, w.ph)
		bindFieldListHints(lit.Type.Results, fnScope, w.ph)
	}
	w.walkBlockBody(lit.Body, fnScope)
}

func bindFieldListHints(fl *ast.FieldList, scope *hintScope, ph *pkgTypeHints) {
	if fl == nil {
		return
	}
	for _, fld := range fl.List {
		th := resolveNamedHint(typeHintFromExpr(fld.Type), ph)
		for _, nm := range fld.Names {
			scope.declare(nm.Name, th)
		}
	}
}

func (w *typeAssertWalker) walkGenDecl(gd *ast.GenDecl, scope *hintScope) {
	for _, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, val := range vs.Values {
			w.walkExpr(val, scope)
		}
		collectValueSpecHints(vs, scope, w.ph)
	}
}

func (w *typeAssertWalker) walkBlockBody(b *ast.BlockStmt, scope *hintScope) {
	if b == nil {
		return
	}
	for _, stmt := range b.List {
		w.walkStmt(stmt, scope)
	}
}

func (w *typeAssertWalker) walkStmt(stmt ast.Stmt, scope *hintScope) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		w.walkBlockBody(s, newHintScope(scope))
	case *ast.DeclStmt:
		w.walkNode(s.Decl, scope)
	case *ast.AssignStmt:
		w.walkAssignStmt(s, scope)
	case *ast.IfStmt:
		w.walkIfStmt(s, scope)
	case *ast.ForStmt:
		w.walkForStmt(s, scope)
	case *ast.RangeStmt:
		w.walkRangeStmt(s, scope)
	case *ast.SwitchStmt:
		w.walkSwitchStmt(s, scope)
	case *ast.TypeSwitchStmt:
		w.walkTypeSwitchStmt(s, scope)
	case *ast.SelectStmt:
		w.walkSelectStmt(s, scope)
	default:
		w.walkSimpleStmt(s, scope)
	}
}

func (w *typeAssertWalker) walkSimpleStmt(stmt ast.Stmt, scope *hintScope) {
	switch s := stmt.(type) {
	case *ast.LabeledStmt:
		w.walkStmt(s.Stmt, scope)
	case *ast.ExprStmt:
		w.walkExpr(s.X, scope)
	case *ast.SendStmt:
		w.walkExpr(s.Chan, scope)
		w.walkExpr(s.Value, scope)
	case *ast.IncDecStmt:
		w.walkExpr(s.X, scope)
	case *ast.GoStmt:
		w.walkExpr(s.Call, scope)
	case *ast.DeferStmt:
		w.walkExpr(s.Call, scope)
	case *ast.ReturnStmt:
		for _, res := range s.Results {
			w.walkExpr(res, scope)
		}
	}
}

func (w *typeAssertWalker) walkAssignStmt(s *ast.AssignStmt, scope *hintScope) {
	for _, rhs := range s.Rhs {
		w.walkExpr(rhs, scope)
	}
	for _, lhs := range s.Lhs {
		w.walkExpr(lhs, scope)
	}
	propagateAssignHints(s, scope, w.ph)
}

func (w *typeAssertWalker) walkIfStmt(s *ast.IfStmt, parent *hintScope) {
	ifScope := newHintScope(parent)
	w.walkStmt(s.Init, ifScope)
	w.walkExpr(s.Cond, ifScope)
	w.walkBlockBody(s.Body, newHintScope(ifScope))
	w.walkStmt(s.Else, ifScope)
}

func (w *typeAssertWalker) walkForStmt(s *ast.ForStmt, parent *hintScope) {
	forScope := newHintScope(parent)
	w.walkStmt(s.Init, forScope)
	w.walkExpr(s.Cond, forScope)
	w.walkBlockBody(s.Body, newHintScope(forScope))
	w.walkStmt(s.Post, forScope)
}

func (w *typeAssertWalker) walkRangeStmt(s *ast.RangeStmt, parent *hintScope) {
	rScope := newHintScope(parent)
	w.walkExpr(s.X, rScope)
	propagateRangeHints(s, rScope, w.ph)
	w.walkBlockBody(s.Body, newHintScope(rScope))
}

func (w *typeAssertWalker) walkSwitchStmt(s *ast.SwitchStmt, parent *hintScope) {
	swScope := newHintScope(parent)
	w.walkStmt(s.Init, swScope)
	w.walkExpr(s.Tag, swScope)
	if s.Body == nil {
		return
	}
	for _, st := range s.Body.List {
		cc, ok := st.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, expr := range cc.List {
			w.walkExpr(expr, swScope)
		}
		caseScope := newHintScope(swScope)
		for _, bodyStmt := range cc.Body {
			w.walkStmt(bodyStmt, caseScope)
		}
	}
}

func (w *typeAssertWalker) walkTypeSwitchStmt(s *ast.TypeSwitchStmt, parent *hintScope) {
	swScope := newHintScope(parent)
	w.walkStmt(s.Init, swScope)
	w.violations = append(w.violations, typeSwitchCaseViolations(w.fset, w.file, s, w.targets)...)
	w.walkStmt(s.Assign, swScope)
	if s.Body == nil {
		return
	}
	bindName := typeSwitchAssignIdent(s.Assign)
	for _, st := range s.Body.List {
		cc, ok := st.(*ast.CaseClause)
		if !ok {
			continue
		}
		caseScope := newHintScope(swScope)
		if bindName != "" && len(cc.List) == 1 {
			caseScope.declare(bindName, resolveNamedHint(typeHintFromExpr(cc.List[0]), w.ph))
		}
		for _, bodyStmt := range cc.Body {
			w.walkStmt(bodyStmt, caseScope)
		}
	}
}

func typeSwitchAssignIdent(assign ast.Stmt) string {
	as, ok := assign.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != 1 {
		return ""
	}
	if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
		return id.Name
	}
	return ""
}

func (w *typeAssertWalker) walkSelectStmt(s *ast.SelectStmt, parent *hintScope) {
	if s.Body == nil {
		return
	}
	for _, st := range s.Body.List {
		cc, ok := st.(*ast.CommClause)
		if !ok {
			continue
		}
		clauseScope := newHintScope(parent)
		w.walkStmt(cc.Comm, clauseScope)
		for _, bodyStmt := range cc.Body {
			w.walkStmt(bodyStmt, clauseScope)
		}
	}
}

func (w *typeAssertWalker) walkExpr(e ast.Expr, scope *hintScope) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			w.walkFuncLit(x, scope)
			return false
		case *ast.TypeAssertExpr:
			if typeAssertMatches(x, scope, w.ph, w.targets) {
				line := w.fset.Position(x.Pos()).Line
				w.violations = append(w.violations, fmt.Sprintf("%s:%d: forbidden type assertion", w.file, line))
			}
			w.walkExpr(x.X, scope)
			return false
		}
		return true
	})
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

func collectValueSpecHints(x *ast.ValueSpec, scope *hintScope, ph *pkgTypeHints) {
	th := resolveNamedHint(typeHintFromExpr(x.Type), ph)
	if !th.isEmpty() && th.base != "any" {
		for _, nm := range x.Names {
			scope.declare(nm.Name, th)
		}
		return
	}
	if len(x.Values) == 1 && len(x.Names) > 1 {
		bindMultiResultNames(x.Names, x.Values[0], scope, ph)
		return
	}
	for i, nm := range x.Names {
		if i < len(x.Values) {
			assignExprHint(nm.Name, x.Values[i], scope, scope.declare, ph)
		} else {
			scope.declare(nm.Name, th)
		}
	}
}

func bindMultiResultNames(names []*ast.Ident, rhs ast.Expr, scope *hintScope, ph *pkgTypeHints) {
	rhsHints := evalExprTypeHints(rhs, scope, ph)
	for i, nm := range names {
		if nm.Name == "_" {
			continue
		}
		if len(rhsHints) > 1 {
			if i < len(rhsHints) {
				scope.declare(nm.Name, rhsHints[i])
			}
			continue
		}
		if len(rhsHints) == 1 {
			scope.declare(nm.Name, rhsHints[0])
		}
	}
}

func propagateAssignHints(a *ast.AssignStmt, scope *hintScope, ph *pkgTypeHints) {
	bind := scope.assign
	if a.Tok == token.DEFINE {
		bind = scope.declare
	}
	if len(a.Rhs) == 1 && len(a.Lhs) > 1 {
		bindMultiResultLhs(a.Lhs, a.Rhs[0], scope, bind, ph)
		return
	}
	if len(a.Lhs) != len(a.Rhs) {
		return
	}
	vals := make([]typeHintInfo, len(a.Rhs))
	for i, rhs := range a.Rhs {
		vals[i] = evalAssignRhsHint(rhs, scope, ph)
	}
	for i, lhs := range a.Lhs {
		bindIdentWith(lhs, vals[i], bind)
	}
}

func bindMultiResultLhs(lhsList []ast.Expr, rhs ast.Expr, scope *hintScope, bind func(string, typeHintInfo), ph *pkgTypeHints) {
	rhsHints := evalExprTypeHints(rhs, scope, ph)
	if len(rhsHints) > 1 {
		for i, lhs := range lhsList {
			if i < len(rhsHints) {
				bindIdentWith(lhs, rhsHints[i], bind)
			}
		}
		return
	}
	if len(rhsHints) == 1 {
		for _, lhs := range lhsList {
			bindIdentWith(lhs, rhsHints[0], bind)
		}
	}
}

func bindIdentWith(expr ast.Expr, th typeHintInfo, bind func(string, typeHintInfo)) {
	if th.isEmpty() {
		return
	}
	if id, ok := expr.(*ast.Ident); ok && id.Name != "_" {
		bind(id.Name, th)
	}
}

func propagateRangeHints(r *ast.RangeStmt, scope *hintScope, ph *pkgTypeHints) {
	coll := evalExprTypeHint(r.X, scope, ph)
	if coll.isEmpty() {
		return
	}
	bind := scope.assign
	if r.Tok == token.DEFINE {
		bind = scope.declare
	}
	if r.Value != nil {
		bindIdentWith(r.Value, coll.rangeValueHint(ph), bind)
		bindIdentWith(r.Key, coll.rangeKeyHint(ph), bind)
		return
	}
	bindIdentWith(r.Key, coll.rangeSingleHint(ph), bind)
}

func evalAssignRhsHint(rhs ast.Expr, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	if th := evalExprTypeHint(rhs, scope, ph); !th.isEmpty() {
		return th
	}
	for _, nm := range exprAllTargetNames(rhs) {
		if h, ok := scope.lookup(nm); ok && !h.isEmpty() {
			return h
		}
	}
	return typeHintInfo{}
}

func assignExprHint(dst string, rhs ast.Expr, scope *hintScope, bind func(string, typeHintInfo), ph *pkgTypeHints) {
	if th := evalAssignRhsHint(rhs, scope, ph); !th.isEmpty() {
		bind(dst, th)
	}
}

func evalExprTypeHints(e ast.Expr, scope *hintScope, ph *pkgTypeHints) []typeHintInfo {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return evalExprTypeHints(x.X, scope, ph)
	case *ast.CallExpr:
		return evalCallTypeHints(x, scope, ph)
	case *ast.IndexExpr:
		return []typeHintInfo{evalIndexTypeHint(x, scope, ph), {base: "bool"}}
	case *ast.TypeAssertExpr:
		return []typeHintInfo{resolveNamedHint(typeHintFromExpr(x.Type), ph), {base: "bool"}}
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return []typeHintInfo{evalChanRecvTypeHint(x.X, scope, ph), {base: "bool"}}
		}
	}
	if h := evalExprTypeHint(e, scope, ph); !h.isEmpty() {
		return []typeHintInfo{h}
	}
	return nil
}

func evalExprTypeHint(e ast.Expr, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return evalExprTypeHint(x.X, scope, ph)
	case *ast.StarExpr:
		return evalExprTypeHint(x.X, scope, ph)
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return evalChanRecvTypeHint(x.X, scope, ph)
		}
		return evalExprTypeHint(x.X, scope, ph)
	case *ast.SliceExpr:
		return evalExprTypeHint(x.X, scope, ph)
	case *ast.Ident:
		return evalIdentTypeHint(x.Name, scope, ph)
	case *ast.SelectorExpr:
		return evalSelectorTypeHint(x, scope, ph)
	case *ast.IndexExpr:
		return evalIndexTypeHint(x, scope, ph)
	case *ast.CompositeLit:
		return evalCompositeLitTypeHint(x, scope, ph)
	case *ast.FuncLit:
		return typeHintFromExpr(x.Type)
	case *ast.CallExpr:
		if hs := evalCallTypeHints(x, scope, ph); len(hs) > 0 {
			return hs[0]
		}
	}
	return typeHintInfo{}
}

func evalChanRecvTypeHint(chExpr ast.Expr, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	ch := evalExprTypeHint(chExpr, scope, ph)
	if ch.elemHint != nil {
		return resolveNamedHint(*ch.elemHint, ph)
	}
	return ch
}

func evalIdentTypeHint(name string, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	if h, ok := scope.lookup(name); ok && !h.isEmpty() {
		return resolveNamedHint(h, ph)
	}
	if ph != nil {
		if h, ok := ph.vars[name]; ok && !h.isEmpty() {
			return resolveNamedHint(h, ph)
		}
	}
	return typeHintInfo{}
}

func evalSelectorTypeHint(sel *ast.SelectorExpr, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	recv := evalExprTypeHint(sel.X, scope, ph)
	if fh, ok := ph.lookupStructField(recv.base, sel.Sel.Name); ok {
		return resolveNamedHint(fh, ph)
	}
	if h, ok := scope.lookup(sel.Sel.Name); ok && !h.isEmpty() {
		return resolveNamedHint(h, ph)
	}
	return typeHintInfo{base: sel.Sel.Name}
}

func evalIndexTypeHint(idx *ast.IndexExpr, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	coll := evalExprTypeHint(idx.X, scope, ph)
	if coll.elemHint != nil {
		return resolveNamedHint(*coll.elemHint, ph)
	}
	return coll
}

func evalCompositeLitTypeHint(lit *ast.CompositeLit, scope *hintScope, ph *pkgTypeHints) typeHintInfo {
	var th typeHintInfo
	if lit.Type != nil {
		th = resolveNamedHint(typeHintFromExpr(lit.Type), ph)
		if th.base != "" && th.base != "any" {
			return th
		}
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		if h := evalExprTypeHint(elt, scope, ph); !h.isEmpty() && h.base != "any" {
			if th.kind == hintSlice || th.kind == hintMap {
				th.base = h.base
				th.elemHint = &h
				return th
			}
			return h
		}
	}
	return th
}

func evalCallTypeHints(call *ast.CallExpr, scope *hintScope, ph *pkgTypeHints) []typeHintInfo {
	if h, ok := evalBuiltinCallTypeHint(call, scope, ph); ok {
		return []typeHintInfo{h}
	}
	if hs, ok := evalDeclaredCallTypeHints(call, scope, ph); ok {
		return hs
	}
	if fnHint := evalExprTypeHint(call.Fun, scope, ph); len(fnHint.results) > 0 {
		return resolveHintSlice(fnHint.results, ph)
	}
	for _, arg := range call.Args {
		if h := evalExprTypeHint(arg, scope, ph); !h.isEmpty() {
			return []typeHintInfo{h}
		}
	}
	if src := callExprTargetName(call); src != "" {
		if h := evalIdentTypeHint(src, scope, ph); !h.isEmpty() {
			return []typeHintInfo{h}
		}
		return []typeHintInfo{{base: src}}
	}
	return nil
}

func resolveHintSlice(hs []typeHintInfo, ph *pkgTypeHints) []typeHintInfo {
	out := make([]typeHintInfo, len(hs))
	for i, h := range hs {
		out[i] = resolveNamedHint(h, ph)
	}
	return out
}

func evalBuiltinCallTypeHint(call *ast.CallExpr, scope *hintScope, ph *pkgTypeHints) (typeHintInfo, bool) {
	if len(call.Args) == 0 {
		return typeHintInfo{}, false
	}
	if _, isIface := call.Fun.(*ast.InterfaceType); isIface {
		return evalExprTypeHint(call.Args[0], scope, ph), true
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return typeHintInfo{}, false
	}
	switch id.Name {
	case "make":
		return resolveNamedHint(typeHintFromExpr(call.Args[0]), ph), true
	case "append":
		return evalExprTypeHint(call.Args[0], scope, ph), true
	case "any":
		return evalExprTypeHint(call.Args[0], scope, ph), true
	}
	return typeHintInfo{}, false
}

func evalDeclaredCallTypeHints(call *ast.CallExpr, scope *hintScope, ph *pkgTypeHints) ([]typeHintInfo, bool) {
	if ph == nil {
		return nil, false
	}
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if rts, ok := ph.funcReturns[fn.Name]; ok {
			return resolveHintSlice(rts, ph), true
		}
	case *ast.SelectorExpr:
		recv := evalExprTypeHint(fn.X, scope, ph)
		if rts, ok := ph.lookupMethodReturns(recv.base, fn.Sel.Name); ok {
			return resolveHintSlice(rts, ph), true
		}
	}
	return nil, false
}

func hintTextMatchesTarget(s, w string) bool {
	return s != "" && (strings.EqualFold(s, w) || strings.Contains(strings.ToLower(s), w))
}

func identMatchesAssertTarget(ident, w string, scope *hintScope) bool {
	if h, ok := scope.lookup(ident); ok && h.base != "" && h.base != "any" {
		return hintTextMatchesTarget(h.base, w)
	}
	return hintTextMatchesTarget(ident, w)
}

func typeAssertMatches(ta *ast.TypeAssertExpr, scope *hintScope, ph *pkgTypeHints, targets []string) bool {
	if slices.Contains(targets, "*") || typeExprMatchesTarget(ta.Type, targets) {
		return true
	}
	exprHint := evalExprTypeHint(ta.X, scope, ph)
	names := exprAllTargetNames(ta.X)
	for _, want := range targets {
		w := targetBaseName(want)
		if hintTextMatchesTarget(exprHint.base, w) {
			return true
		}
		for _, ident := range names {
			if identMatchesAssertTarget(ident, w, scope) {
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
	case *ast.UnaryExpr:
		return exprTargetName(x.X)
	case *ast.StarExpr:
		return exprTargetName(x.X)
	case *ast.IndexExpr:
		return exprTargetName(x.X)
	case *ast.CompositeLit:
		return compositeLitTargetName(x)
	case *ast.CallExpr:
		return callExprTargetName(x)
	}
	return ""
}

func compositeLitTargetName(lit *ast.CompositeLit) string {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		if name := exprTargetName(elt); name != "" {
			return name
		}
	}
	return ""
}

func callExprTargetName(call *ast.CallExpr) string {
	if len(call.Args) == 1 {
		if _, isIface := call.Fun.(*ast.InterfaceType); isIface || exprTargetName(call.Fun) == "any" {
			return exprTargetName(call.Args[0])
		}
	}
	return exprTargetName(call.Fun)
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

func evalCallOrder(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	if spec.Func == "" {
		return []string{"call_order requires func=<FuncName>"}
	}
	if len(spec.Second) == 0 {
		return []string{"call_order requires a right-hand target"}
	}
	fns := matchingTargetFuncs(pkg, targetFiles, spec.Func)
	if len(fns) == 0 {
		return []string{fmt.Sprintf("target function %q not found", spec.Func)}
	}
	memo := map[callOrderMemoKey]callOrderMemoVal{}
	var violations []string
	for _, fn := range fns {
		w := &callOrderWalker{
			pkg:         pkg,
			fn:          fn,
			first:       spec.First,
			second:      spec.Second[0],
			env:         newEntryFuncEnv(fn),
			varTypes:    collectPkgVarTypes(pkg, fn.dir),
			litStack:    map[*ast.FuncLit]bool{},
			pkgVarStack: map[ast.Expr]bool{},
			seenMsg:     map[string]bool{},
			helperStack: map[*checkFuncInfo]bool{fn: true},
			memo:        memo,
			cycleMemo:   map[callOrderMemoKey]callOrderMemoVal{},
		}
		w.walkFuncExitSeen(fn.decl.Body, false, true)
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

type callOrderMemoKey struct {
	helper *checkFuncInfo
	seen   bool
	sync   bool
	envKey string
}

type callOrderMemoVal struct {
	exitSeen   bool
	sawFirst   bool
	sawSecond  bool
	violations []string
	callerEnv  *localEnv
	argOuts    helperArgOuts
}

type callOrderDefer struct {
	call      *ast.CallExpr
	fl        *ast.FuncLit
	targets   []localTarget
	boundRecv string
	imp       importAliases
	captured  *callArgBindings
	maybe     bool
}

type callOrderDeferStack struct {
	items []callOrderDefer
}

func (d *callOrderDeferStack) clone() *callOrderDeferStack {
	if d == nil || len(d.items) == 0 {
		return &callOrderDeferStack{}
	}
	return &callOrderDeferStack{items: slices.Clone(d.items)}
}

func (d *callOrderDeferStack) appendMaybe(src *callOrderDeferStack, baseLen int) {
	if src == nil || len(src.items) <= baseLen {
		return
	}
	for _, item := range src.items[baseLen:] {
		item.maybe = true
		d.items = append(d.items, item)
	}
}

type orderBranchTarget struct {
	label        string
	isLoop       bool
	hasBreak     bool
	breakAllSeen bool
	breakEnvs    []*localEnv
	breakDefs    []*callOrderDeferStack
	hasCont      bool
	contAllSeen  bool
	contEnvs     []*localEnv
}

type orderGotoState struct {
	allSeen bool
	envs    []*localEnv
	defs    []*callOrderDeferStack
}

type callOrderWalker struct {
	pkg            *checkGoPkg
	fn             *checkFuncInfo
	first          string
	second         string
	env            *localEnv
	varTypes       map[string]string
	defers         *callOrderDeferStack
	targets        []*orderBranchTarget
	gotoLabels     map[string]*orderGotoState
	visitedLabels  map[string]bool
	hasBackGoto    bool
	litStack       map[*ast.FuncLit]bool
	pkgVarStack    map[ast.Expr]bool
	sawFirst       bool
	sawSecond      bool
	hasReturn      bool
	returnAllSeen  bool
	returnEnv      *localEnv
	returnEnvDepth int
	seenMsg        map[string]bool
	helperStack    map[*checkFuncInfo]bool
	memo           map[callOrderMemoKey]callOrderMemoVal
	cycleMemo      map[callOrderMemoKey]callOrderMemoVal
	cycleHits      map[*checkFuncInfo]bool
	violations     []string
}

func (w *callOrderWalker) recvResolver() recvTypeResolver {
	return recvTypeResolver{pkg: w.pkg, fn: w.fn, env: w.env, varTypes: w.varTypes}
}

func (w *callOrderWalker) isBuiltinShadowed(name string) bool {
	return w.env.isDeclared(name) || w.pkg.isPkgBuiltinShadowed(w.fn.dir, w.fn.imports, name)
}

func (w *callOrderWalker) pushOrderTarget(label string, isLoop bool) *orderBranchTarget {
	t := &orderBranchTarget{
		label:        label,
		isLoop:       isLoop,
		breakAllSeen: true,
		contAllSeen:  true,
	}
	w.targets = append(w.targets, t)
	return t
}

func (w *callOrderWalker) popOrderTarget() {
	if len(w.targets) > 0 {
		w.targets = w.targets[:len(w.targets)-1]
	}
}

func (w *callOrderWalker) findOrderTarget(tok token.Token, label string) *orderBranchTarget {
	for i := len(w.targets) - 1; i >= 0; i-- {
		t := w.targets[i]
		if tok == token.CONTINUE && !t.isLoop {
			continue
		}
		if label == "" || t.label == label {
			return t
		}
	}
	return nil
}

func (w *callOrderWalker) recordOrderBranch(s *ast.BranchStmt, seen bool) {
	label := ""
	if s.Label != nil {
		label = s.Label.Name
	}
	switch s.Tok {
	case token.BREAK:
		if t := w.findOrderTarget(token.BREAK, label); t != nil {
			t.hasBreak = true
			if !seen {
				t.breakAllSeen = false
			}
			t.breakEnvs = append(t.breakEnvs, w.env.clone())
			t.breakDefs = append(t.breakDefs, w.defers.clone())
		}
	case token.CONTINUE:
		if t := w.findOrderTarget(token.CONTINUE, label); t != nil {
			t.hasCont = true
			if !seen {
				t.contAllSeen = false
			}
			t.contEnvs = append(t.contEnvs, w.env.clone())
		}
	case token.GOTO:
		if label != "" {
			w.recordOrderGoto(label, seen)
		}
	}
}

func (w *callOrderWalker) recordOrderGoto(label string, seen bool) {
	if w.gotoLabels == nil {
		w.gotoLabels = map[string]*orderGotoState{}
	}
	st, ok := w.gotoLabels[label]
	grew := !ok
	if !ok {
		st = &orderGotoState{allSeen: true}
		w.gotoLabels[label] = st
	}
	if !seen && st.allSeen {
		st.allSeen = false
		grew = true
	}
	if len(st.envs) == 0 {
		st.envs = []*localEnv{w.env.clone()}
		grew = true
	} else if mergeEnvInto(st.envs[0], w.env) {
		grew = true
	}
	if len(st.defs) == 0 {
		st.defs = []*callOrderDeferStack{w.defers.clone()}
	} else {
		st.defs[0].appendMaybe(w.defers, 0)
	}
	if w.visitedLabels[label] && grew {
		w.hasBackGoto = true
	}
}

func (w *callOrderWalker) ensureEnv() {
	if w.env == nil {
		w.env = newLocalEnv()
	}
}

func (w *callOrderWalker) pushEnv() {
	w.ensureEnv()
	w.env.push()
}

func (w *callOrderWalker) popEnv() {
	if w.env != nil {
		w.env.pop()
	}
}

func (w *callOrderWalker) bindLocal(name string, val localVal, isDef bool) {
	w.ensureEnv()
	if isDef {
		w.env.declare(name, val)
		return
	}
	w.env.assign(name, val)
}

func (w *callOrderWalker) evalRHSBinding(rhs ast.Expr) localVal {
	return w.recvResolver().evalCallableVal(rhs)
}

func (w *callOrderWalker) addViolation(msg string) {
	if !w.seenMsg[msg] {
		w.seenMsg[msg] = true
		w.violations = append(w.violations, msg)
	}
}

func (w *callOrderWalker) walkFuncExitSeen(body *ast.BlockStmt, seen, sync bool) bool {
	if body == nil {
		return seen
	}
	w.ensureEnv()
	baseDepth := w.env.depth()
	w.pushEnv()
	prevHasRet, prevRetAll, prevRetEnv, prevRetDepth := w.hasReturn, w.returnAllSeen, w.returnEnv, w.returnEnvDepth
	prevDefers, prevTargets := w.defers, w.targets
	prevGotos, prevVisited, prevBack := w.gotoLabels, w.visitedLabels, w.hasBackGoto
	entryEnv := w.env.clone()
	w.gotoLabels, w.visitedLabels, w.hasBackGoto = nil, nil, false
	fallSeen, exited := w.runFuncBodyPass(body, seen, sync)
	for range maxCheckFixpointPasses {
		if !w.hasBackGoto {
			break
		}
		w.visitedLabels, w.hasBackGoto = nil, false
		w.env = entryEnv.clone()
		fallSeen, exited = w.runFuncBodyPass(body, seen, sync)
	}
	if w.hasBackGoto {
		w.addOrderNonConvergenceViolation(body.Pos(), "call_order goto analysis did not converge")
	}
	fallsThrough := !exited
	if fallsThrough {
		fallSeen = w.runDefersAtExit(fallSeen, sync)
	}
	hasRet, retAll, retEnv := w.hasReturn, w.returnAllSeen, w.returnEnv
	w.hasReturn, w.returnAllSeen, w.returnEnv, w.returnEnvDepth = prevHasRet, prevRetAll, prevRetEnv, prevRetDepth
	w.defers, w.targets = prevDefers, prevTargets
	w.gotoLabels, w.visitedLabels, w.hasBackGoto = prevGotos, prevVisited, prevBack
	w.env = finalizeExitEnv(w.env, retEnv, baseDepth, fallsThrough)
	if !fallsThrough && !hasRet {
		return false
	}
	res := true
	if fallsThrough {
		res = res && fallSeen
	}
	if hasRet {
		res = res && retAll
	}
	return res
}

func (w *callOrderWalker) runFuncBodyPass(body *ast.BlockStmt, seen, sync bool) (bool, bool) {
	w.hasReturn, w.returnAllSeen, w.returnEnv, w.returnEnvDepth = false, true, nil, w.env.depth()-1
	w.defers, w.targets = &callOrderDeferStack{}, nil
	return w.walkStmtList(body.List, seen, sync)
}

func (w *callOrderWalker) runDefersAtExit(seen, sync bool) bool {
	if w.defers == nil || len(w.defers.items) == 0 {
		return seen
	}
	cur := seen
	for i := len(w.defers.items) - 1; i >= 0; i-- {
		dc := w.defers.items[i]
		stepSync := sync && !dc.maybe
		next := w.execDeferredOrderCall(dc, cur, stepSync)
		if !dc.maybe {
			cur = next
		}
	}
	return cur
}

func (w *callOrderWalker) recordOrderPanic(seen, sync bool) {
	savedEnv := w.env.clone()
	afterDef := w.runDefersAtExit(seen, sync)
	if w.callOrderDefersHaveRecover() {
		w.recordOrderReturnState(afterDef)
	}
	w.env = savedEnv
}

func (w *callOrderWalker) recordOrderReturnState(seen bool) {
	w.hasReturn = true
	if !seen {
		w.returnAllSeen = false
	}
	if w.env != nil && w.returnEnvDepth > 0 {
		w.returnEnv = mergeOptionalEnv(w.returnEnv, w.env.cloneTruncated(w.returnEnvDepth))
	}
}

func (w *callOrderWalker) callOrderDefersHaveRecover() bool {
	if w.defers == nil {
		return false
	}
	r := w.recvResolver()
	for _, dc := range w.defers.items {
		if r.deferredCallMayRecover(dc.call, dc.imp, dc.boundRecv, dc.targets, dc.fl) {
			return true
		}
	}
	return false
}

func (w *callOrderWalker) execDeferredOrderCall(dc callOrderDefer, seen, sync bool) bool {
	if dc.fl != nil {
		return w.walkFuncLitSeen(localTarget{fn: dc.fl}, dc.call.Args, dc.captured, seen, sync)
	}
	if len(dc.targets) > 0 {
		return w.evalTargetsCall(dc.call, dc.targets, dc.captured, seen, sync)
	}
	if applyCollectionCopyCall(w.env, w.recvResolver(), dc.call, w.evalRHSBinding, dc.captured) {
		return seen
	}
	return w.visitResolvedCall(dc.call, dc.call.Pos(), dc.imp, dc.boundRecv, dc.captured, seen, sync)
}

func (w *callOrderWalker) walkBlock(block *ast.BlockStmt, seen, sync bool) bool {
	res, _ := w.walkBlockExited(block, seen, sync)
	return res
}

func (w *callOrderWalker) walkBlockExited(block *ast.BlockStmt, seen, sync bool) (bool, bool) {
	if block == nil {
		return seen, false
	}
	w.pushEnv()
	defer w.popEnv()
	return w.walkStmtList(block.List, seen, sync)
}

func (w *callOrderWalker) walkStmtList(stmts []ast.Stmt, seen, sync bool) (bool, bool) {
	cur := seen
	reachable := true
	for _, st := range stmts {
		if !reachable {
			nextCur, resumed := w.resumeAtGotoLabel(st)
			if !resumed {
				continue
			}
			cur = nextCur
			reachable = true
		}
		var exited bool
		cur, exited = w.walkLabeledOrderStmtExited("", st, cur, sync)
		if exited {
			reachable = false
		}
	}
	return cur, !reachable
}

func (w *callOrderWalker) resumeAtGotoLabel(st ast.Stmt) (bool, bool) {
	names := chainedLabeledNames(st)
	if len(names) == 0 {
		return false, false
	}
	var states []*orderGotoState
	for _, name := range names {
		if gs := w.gotoLabels[name]; gs != nil {
			states = append(states, gs)
		}
	}
	if len(states) == 0 {
		return false, false
	}
	allSeen := true
	var envs []*localEnv
	var defs []*callOrderDeferStack
	for _, gs := range states {
		allSeen = allSeen && gs.allSeen
		envs = append(envs, gs.envs...)
		defs = append(defs, gs.defs...)
	}
	if len(envs) > 0 {
		w.env = mergeLocalEnvs(envs)
	}
	w.defers = mergeOrderGotoOnlyDefers(defs)
	return allSeen, true
}

func (w *callOrderWalker) enterOrderLabel(label string, seen bool) bool {
	if w.visitedLabels == nil {
		w.visitedLabels = map[string]bool{}
	}
	w.visitedLabels[label] = true
	gs := w.gotoLabels[label]
	if gs == nil {
		return seen
	}
	if !gs.allSeen {
		seen = false
	}
	if len(gs.envs) > 0 {
		allEnvs := make([]*localEnv, 0, len(gs.envs)+1)
		if w.env != nil {
			allEnvs = append(allEnvs, w.env)
		}
		allEnvs = append(allEnvs, gs.envs...)
		w.env = mergeLocalEnvs(allEnvs)
	}
	w.defers = mergeOrderGotoFallDefers(w.defers, gs.defs)
	return seen
}

func mergeOrderGotoFallDefers(cur *callOrderDeferStack, defs []*callOrderDeferStack) *callOrderDeferStack {
	if cur == nil {
		return mergeOrderGotoOnlyDefers(defs)
	}
	out := cur.clone()
	minLen := len(out.items)
	for _, d := range defs {
		if d == nil {
			minLen = 0
			break
		}
		if len(d.items) < minLen {
			minLen = len(d.items)
		}
	}
	for i := minLen; i < len(out.items); i++ {
		out.items[i].maybe = true
	}
	for _, d := range defs {
		out.appendMaybe(d, minLen)
	}
	return out
}

func mergeOrderGotoOnlyDefers(defs []*callOrderDeferStack) *callOrderDeferStack {
	if len(defs) == 0 || defs[0] == nil {
		return &callOrderDeferStack{}
	}
	return mergeOrderGotoFallDefers(defs[0], defs[1:])
}

func (w *callOrderWalker) walkStmt(stmt ast.Stmt, seen, sync bool) bool {
	res, _ := w.walkLabeledOrderStmtExited("", stmt, seen, sync)
	return res
}

func (w *callOrderWalker) walkLabeledOrderStmtExited(label string, stmt ast.Stmt, seen, sync bool) (bool, bool) {
	if stmt == nil {
		return seen, false
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return w.walkBlockExited(s, seen, sync)
	case *ast.IfStmt:
		return w.walkIfStmtExited(s, seen, sync)
	case *ast.LabeledStmt:
		seen = w.enterOrderLabel(s.Label.Name, seen)
		return w.walkLabeledOrderStmtExited(s.Label.Name, s.Stmt, seen, sync)
	default:
		return w.walkLabeledOrderStmt(label, stmt, seen, sync), stmtExitsFlow(stmt, w.isBuiltinShadowed("panic"))
	}
}

func (w *callOrderWalker) walkLabeledOrderStmt(label string, stmt ast.Stmt, seen, sync bool) bool {
	switch s := stmt.(type) {
	case *ast.SwitchStmt:
		return w.walkSwitchStmt(label, s.Init, s.Tag, s.Body, seen, sync)
	case *ast.TypeSwitchStmt:
		return w.walkSwitchStmt(label, s.Init, s.Assign, s.Body, seen, sync)
	case *ast.SelectStmt:
		return w.walkSelectStmt(label, s.Body, seen, sync)
	case *ast.ForStmt:
		return w.walkForStmt(label, s, seen, sync)
	case *ast.RangeStmt:
		return w.walkRangeStmt(label, s, seen, sync)
	case *ast.DeferStmt:
		return w.walkDeferStmt(s.Call, seen, sync)
	case *ast.GoStmt:
		return w.walkGoStmt(s.Call, seen, sync)
	default:
		return w.walkLeafStmt(stmt, seen, sync)
	}
}

func (w *callOrderWalker) walkLeafStmt(stmt ast.Stmt, seen, sync bool) bool {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		seen = w.walkExpr(s.X, seen, sync)
		if isPanicCall(s.X) && !w.isBuiltinShadowed("panic") {
			w.recordOrderPanic(seen, sync)
		}
		return seen
	case *ast.AssignStmt:
		return w.walkAssignStmt(s, seen, sync)
	case *ast.ReturnStmt:
		seen = w.walkExprs(s.Results, seen, sync)
		savedEnv := w.env.clone()
		seen = w.runDefersAtExit(seen, sync)
		w.recordOrderReturnState(seen)
		w.env = savedEnv
		return seen
	case *ast.BranchStmt:
		w.recordOrderBranch(s, seen)
		return seen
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

func (w *callOrderWalker) walkAssignStmt(s *ast.AssignStmt, seen, sync bool) bool {
	w.ensureEnv()
	seen = w.walkExprs(s.Lhs, seen, sync)
	isDef := s.Tok == token.DEFINE
	if len(s.Lhs) == len(s.Rhs) && (s.Tok == token.DEFINE || s.Tok == token.ASSIGN) {
		return w.walkParallelAssign(s.Lhs, s.Rhs, isDef, seen, sync)
	}
	seen = w.walkExprs(s.Rhs, seen, sync)
	var retTypes []string
	var retVals []localVal
	if len(s.Rhs) == 1 && (isDef || s.Tok == token.ASSIGN) {
		retTypes = w.recvResolver().inferCallReturnTypes(s.Rhs[0])
		if call, ok := unwrapCallFun(s.Rhs[0]).(*ast.CallExpr); ok {
			retVals = w.recvResolver().resolveCallReturnSlots(call)
		}
	}
	res := w.recvResolver()
	for i, lhs := range s.Lhs {
		var v localVal
		if i < len(retVals) {
			v = retVals[i]
		}
		assignLHSBinding(w.env, res, lhs, v, sliceTypeAt(retTypes, i), isDef)
	}
	return seen
}

func (w *callOrderWalker) walkParallelAssign(lhsList, rhsList []ast.Expr, isDef, seen, sync bool) bool {
	vals := make([]localVal, len(rhsList))
	types := make([]string, len(rhsList))
	for i, rhs := range rhsList {
		if !isFuncLitExpr(rhs) {
			seen = w.walkExpr(rhs, seen, sync)
		}
		vals[i] = w.evalRHSBinding(rhs)
		types[i] = w.recvResolver().inferExprType(rhs)
	}
	res := w.recvResolver()
	for i, lhs := range lhsList {
		assignLHSBinding(w.env, res, lhs, vals[i], types[i], isDef)
	}
	return seen
}

func isFuncLitExpr(e ast.Expr) bool {
	_, ok := unwrapCallFun(e).(*ast.FuncLit)
	return ok
}

func (w *callOrderWalker) walkDeclStmt(s *ast.DeclStmt, seen, sync bool) bool {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return seen
	}
	w.ensureEnv()
	for _, sp := range gd.Specs {
		switch spec := sp.(type) {
		case *ast.ValueSpec:
			seen = w.walkValueSpec(spec, seen, sync)
		case *ast.TypeSpec:
			if spec.Name != nil && spec.Name.Name != "_" {
				w.bindLocal(spec.Name.Name, localVal{}, true)
				setEnvVarType(w.env, spec.Name.Name, "", true)
			}
		}
	}
	return seen
}

func (w *callOrderWalker) walkValueSpec(vs *ast.ValueSpec, seen, sync bool) bool {
	types := w.recvResolver().inferValueSpecTypes(vs)
	if len(vs.Values) == len(vs.Names) {
		vals := make([]localVal, len(vs.Values))
		for i, val := range vs.Values {
			if !isFuncLitExpr(val) {
				seen = w.walkExpr(val, seen, sync)
			}
			vals[i] = w.evalRHSBinding(val)
		}
		for i, nm := range vs.Names {
			w.bindLocal(nm.Name, vals[i], true)
			setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
		}
		return seen
	}
	seen = w.walkExprs(vs.Values, seen, sync)
	for i, nm := range vs.Names {
		w.bindLocal(nm.Name, localVal{}, true)
		setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
	}
	return seen
}

func (w *callOrderWalker) walkDeferStmt(call *ast.CallExpr, seen, sync bool) bool {
	if call == nil {
		return seen
	}
	fl, isLit := unwrapCallFun(call.Fun).(*ast.FuncLit)
	if !isLit {
		seen = w.walkExpr(call.Fun, seen, sync)
	}
	skipLits := isLit || w.callHasLocalOrPkgBody(call)
	var argVals []localVal
	argVals, seen = w.evalCallArgs(call.Args, skipLits, seen, sync)
	captured := w.captureCallBindings(call, argVals)
	targets, boundRecv := w.captureDeferTarget(call, isLit)
	if w.defers == nil {
		w.defers = &callOrderDeferStack{}
	}
	w.defers.items = append(w.defers.items, callOrderDefer{
		call:      call,
		fl:        fl,
		targets:   targets,
		boundRecv: boundRecv,
		imp:       effectiveImports(w.fn.imports, w.env),
		captured:  captured,
	})
	return seen
}

func (w *callOrderWalker) captureCallBindings(call *ast.CallExpr, argVals []localVal) *callArgBindings {
	isME := w.recvResolver().isMethodExprCall(call)
	cb := &callArgBindings{
		args:            argVals,
		methodExprKnown: true,
		isMethodExpr:    isME,
	}
	if !isME {
		cb.recv = w.evalCallRecv(call)
	}
	return cb
}

func (w *callOrderWalker) captureDeferTarget(call *ast.CallExpr, isLit bool) ([]localTarget, string) {
	if isLit {
		return nil, ""
	}
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.Ident:
		if found, ok := w.env.lookupBindings(fn.Name); ok {
			return slices.Clone(found), ""
		}
	case *ast.SelectorExpr:
		res := w.recvResolver()
		if targets := res.lookupSelectorCallTargets(fn); len(targets) > 0 {
			return targets, ""
		}
		if t := res.inferExprType(fn.X); t != "" {
			return nil, t
		}
		t, _ := res.methodExprType(fn.X)
		return nil, t
	}
	return nil, ""
}

func (w *callOrderWalker) walkGoStmt(call *ast.CallExpr, seen, sync bool) bool {
	if call == nil {
		return seen
	}
	fl, isLit := unwrapCallFun(call.Fun).(*ast.FuncLit)
	if !isLit {
		seen = w.walkExpr(call.Fun, seen, sync)
	}
	skipLits := isLit || w.callHasLocalOrPkgBody(call)
	var argVals []localVal
	argVals, seen = w.evalCallArgs(call.Args, skipLits, seen, sync)
	captured := w.captureCallBindings(call, argVals)
	savedEnv := w.env.clone()
	savedDefers := w.defers
	w.defers = &callOrderDeferStack{}
	if isLit {
		w.walkFuncLitSeen(localTarget{fn: fl}, call.Args, captured, seen, false)
	} else {
		w.visitCall(call, captured, seen, false)
	}
	w.env = savedEnv
	w.defers = savedDefers
	return seen
}

func (w *callOrderWalker) walkIfStmtExited(s *ast.IfStmt, seen, sync bool) (bool, bool) {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		seen = w.walkStmt(s.Init, seen, sync)
	}
	if isDeadFalseIf(s) && !w.isBuiltinShadowed("false") {
		if s.Else != nil {
			return w.walkLabeledOrderStmtExited("", s.Else, seen, sync)
		}
		return seen, false
	}
	trueSeen, falseSeen := w.walkCondExpr(s.Cond, seen, sync)
	postInitEnv := w.env.clone()
	baseDef := w.defers.clone()
	baseLen := len(baseDef.items)
	w.defers = baseDef.clone()
	thenSeen, thenStops := w.walkBlockExited(s.Body, trueSeen, sync)
	thenEnv, thenDef := w.env, w.defers
	w.env = postInitEnv
	w.defers = baseDef.clone()
	if s.Else == nil {
		if thenStops {
			w.defers = baseDef
			return falseSeen, false
		}
		w.env = mergeLocalEnvs([]*localEnv{thenEnv, postInitEnv})
		baseDef.appendMaybe(thenDef, baseLen)
		w.defers = baseDef
		return thenSeen && falseSeen, false
	}
	elseSeen, elseStops := w.walkLabeledOrderStmtExited("", s.Else, falseSeen, sync)
	elseEnv, elseDef := w.env, w.defers
	w.env = mergeIfElseEnv(thenEnv, elseEnv, thenStops, elseStops)
	w.defers = mergeOrderIfDefers(baseDef, thenDef, elseDef, baseLen, thenStops, elseStops)
	return mergeIfSeen(trueSeen && falseSeen, thenSeen, elseSeen, thenStops, elseStops), thenStops && elseStops
}

func mergeOrderIfDefers(baseDef, thenDef, elseDef *callOrderDeferStack, baseLen int, thenStops, elseStops bool) *callOrderDeferStack {
	switch {
	case thenStops && !elseStops:
		return elseDef
	case elseStops && !thenStops:
		return thenDef
	case !thenStops && !elseStops:
		baseDef.appendMaybe(thenDef, baseLen)
		baseDef.appendMaybe(elseDef, baseLen)
		return baseDef
	default:
		return baseDef
	}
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

func (w *callOrderWalker) walkSwitchStmt(label string, init ast.Stmt, header ast.Node, body *ast.BlockStmt, seen, sync bool) bool {
	w.pushEnv()
	defer w.popEnv()
	if init != nil {
		seen = w.walkStmt(init, seen, sync)
	}
	switch h := header.(type) {
	case ast.Expr:
		seen = w.walkExpr(h, seen, sync)
	case ast.Stmt:
		seen = w.walkStmt(h, seen, sync)
	}
	return w.walkClauses(label, body, header == nil, seen, sync)
}

type orderSwitchClause struct {
	cc   *ast.CaseClause
	seen bool
	env  *localEnv
	defs *callOrderDeferStack
}

func (w *callOrderWalker) walkClauses(label string, body *ast.BlockStmt, tagless, seen, sync bool) bool {
	if body == nil {
		return seen
	}
	target := w.pushOrderTarget(label, false)
	defer w.popOrderTarget()
	preHeaderDef := w.defers.clone()
	preHeaderLen := len(preHeaderDef.items)
	clauses, afterHeaders, afterHeadersEnv, afterHeadersDef, hasDefault := w.evalOrderSwitchHeaders(body, tagless, seen, sync)
	st := &switchOrderState{preHeaderDef: preHeaderDef, preHeaderLen: preHeaderLen, hasDefault: hasDefault, allSeen: true, fallSeen: afterHeaders}
	for _, item := range clauses {
		w.walkOneSwitchClause(item, st, sync)
	}
	w.finalizeSwitchState(st, target, afterHeadersEnv, afterHeadersDef)
	if st.hasDefault && st.allSeen {
		return true
	}
	return afterHeaders
}

func (w *callOrderWalker) evalOrderSwitchHeaders(body *ast.BlockStmt, tagless, seen, sync bool) ([]orderSwitchClause, bool, *localEnv, *callOrderDeferStack, bool) {
	var clauses []orderSwitchClause
	cur := seen
	defIdx := -1
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		idx := len(clauses)
		clauses = append(clauses, orderSwitchClause{cc: cc})
		if cc.List == nil {
			defIdx = idx
			continue
		}
		entrySeen, nextCur, entryEnv, entryDef := w.evalOrderCaseExprs(cc.List, tagless, cur, sync)
		clauses[idx].seen, clauses[idx].env, clauses[idx].defs = entrySeen, entryEnv, entryDef
		cur = nextCur
	}
	afterEnv := w.env.clone()
	afterDef := w.defers.clone()
	if defIdx >= 0 {
		clauses[defIdx].seen = cur
		clauses[defIdx].env = afterEnv.clone()
		clauses[defIdx].defs = afterDef.clone()
	}
	return clauses, cur, afterEnv, afterDef, defIdx >= 0
}

func (w *callOrderWalker) evalOrderCaseExprs(list []ast.Expr, tagless, cur, sync bool) (bool, bool, *localEnv, *callOrderDeferStack) {
	if len(list) == 0 {
		return cur, cur, w.env.clone(), w.defers.clone()
	}
	matchEnvs := make([]*localEnv, 0, len(list))
	matchDefs := make([]*callOrderDeferStack, 0, len(list))
	if tagless {
		entry := true
		step := cur
		for _, e := range list {
			t, f := w.walkCondExpr(e, step, sync)
			entry = entry && t
			matchEnvs = append(matchEnvs, w.env.clone())
			matchDefs = append(matchDefs, w.defers.clone())
			step = f
		}
		return entry, step, mergeLocalEnvs(matchEnvs), mergeOrderCaseDefers(matchDefs)
	}
	firstSeen := w.walkExpr(list[0], cur, sync)
	matchEnvs = append(matchEnvs, w.env.clone())
	matchDefs = append(matchDefs, w.defers.clone())
	step := firstSeen
	for _, e := range list[1:] {
		step = w.walkExpr(e, step, sync)
		matchEnvs = append(matchEnvs, w.env.clone())
		matchDefs = append(matchDefs, w.defers.clone())
	}
	return firstSeen, step, mergeLocalEnvs(matchEnvs), mergeOrderCaseDefers(matchDefs)
}

func mergeOrderCaseDefers(defs []*callOrderDeferStack) *callOrderDeferStack {
	if len(defs) == 0 {
		return &callOrderDeferStack{}
	}
	out := defs[0].clone()
	baseLen := len(out.items)
	for _, d := range defs[1:] {
		out.appendMaybe(d, baseLen)
	}
	return out
}

func (w *callOrderWalker) finalizeSwitchState(st *switchOrderState, target *orderBranchTarget, afterHeadersEnv *localEnv, afterHeadersDef *callOrderDeferStack) {
	if target != nil && target.hasBreak {
		st.exitEnvs = append(st.exitEnvs, target.breakEnvs...)
		st.exitDefs = append(st.exitDefs, target.breakDefs...)
		if !target.breakAllSeen {
			st.allSeen = false
		}
	}
	if !st.hasDefault {
		st.exitEnvs = append(st.exitEnvs, afterHeadersEnv)
		st.exitDefs = append(st.exitDefs, afterHeadersDef)
	}
	if len(st.exitEnvs) > 0 {
		w.env = mergeLocalEnvs(st.exitEnvs)
	} else {
		w.env = afterHeadersEnv
	}
	mergedDef := st.preHeaderDef.clone()
	for _, d := range st.exitDefs {
		mergedDef.appendMaybe(d, st.preHeaderLen)
	}
	w.defers = mergedDef
}

type switchOrderState struct {
	preHeaderDef *callOrderDeferStack
	preHeaderLen int
	exitEnvs     []*localEnv
	exitDefs     []*callOrderDeferStack
	fallEnv      *localEnv
	fallDef      *callOrderDeferStack
	hasDefault   bool
	allSeen      bool
	hasFall      bool
	fallSeen     bool
}

func (w *callOrderWalker) walkOneSwitchClause(item orderSwitchClause, st *switchOrderState, sync bool) {
	w.env = combineFallthroughEnv(item.env, st.fallEnv, st.hasFall)
	w.defers = combineFallthroughOrderDefers(item.defs, st.preHeaderDef, st.fallDef, st.hasFall)
	w.pushEnv()
	cur := item.seen
	if st.hasFall {
		cur = item.seen && st.fallSeen
	}
	cur, exited := w.walkStmtList(item.cc.Body, cur, sync)
	w.popEnv()
	if clauseEndsWithFallthrough(item.cc.Body) {
		st.hasFall, st.fallSeen, st.fallEnv, st.fallDef = true, cur, w.env.clone(), w.defers.clone()
		return
	}
	st.hasFall, st.fallEnv, st.fallDef = false, nil, nil
	if exited {
		return
	}
	st.exitEnvs = append(st.exitEnvs, w.env.clone())
	st.exitDefs = append(st.exitDefs, w.defers.clone())
	if !cur {
		st.allSeen = false
	}
}

func (w *callOrderWalker) walkSelectStmt(label string, body *ast.BlockStmt, seen, sync bool) bool {
	if body == nil {
		return seen
	}
	w.pushEnv()
	defer w.popEnv()
	target := w.pushOrderTarget(label, false)
	defer w.popOrderTarget()
	var clauses []*ast.CommClause
	for _, stmt := range body.List {
		if cc, ok := stmt.(*ast.CommClause); ok {
			clauses = append(clauses, cc)
			seen = w.walkSelectCommOperands(cc.Comm, seen, sync)
		}
	}
	headerEnv := w.env.clone()
	baseDef := w.defers.clone()
	baseLen := len(baseDef.items)
	st := &switchOrderState{preHeaderDef: baseDef, preHeaderLen: baseLen, hasDefault: len(clauses) > 0, allSeen: true}
	for _, cc := range clauses {
		w.walkOneSelectClause(cc, seen, headerEnv, baseDef, st, sync)
	}
	w.finalizeSwitchState(st, target, headerEnv, baseDef)
	if st.hasDefault && st.allSeen {
		return true
	}
	return seen
}

func (w *callOrderWalker) walkSelectCommOperands(comm ast.Stmt, seen, sync bool) bool {
	switch c := comm.(type) {
	case *ast.SendStmt:
		seen = w.walkExpr(c.Chan, seen, sync)
		return w.walkExpr(c.Value, seen, sync)
	case *ast.ExprStmt:
		return w.walkExpr(c.X, seen, sync)
	case *ast.AssignStmt:
		return w.walkExprs(c.Rhs, seen, sync)
	}
	return seen
}

func (w *callOrderWalker) walkOneSelectClause(cc *ast.CommClause, seen bool, headerEnv *localEnv, baseDef *callOrderDeferStack, st *switchOrderState, sync bool) {
	w.env = headerEnv.clone()
	w.defers = baseDef.clone()
	w.pushEnv()
	cur := seen
	if assign, ok := cc.Comm.(*ast.AssignStmt); ok {
		cur = w.walkSelectAssignLHS(assign, cur, sync)
	}
	cur, exited := w.walkStmtList(cc.Body, cur, sync)
	w.popEnv()
	if exited {
		return
	}
	st.exitEnvs = append(st.exitEnvs, w.env.clone())
	st.exitDefs = append(st.exitDefs, w.defers.clone())
	if !cur {
		st.allSeen = false
	}
}

func (w *callOrderWalker) walkSelectAssignLHS(assign *ast.AssignStmt, seen, sync bool) bool {
	seen = w.walkExprs(assign.Lhs, seen, sync)
	isDef := assign.Tok == token.DEFINE
	for _, lhs := range assign.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			w.bindLocal(id.Name, localVal{}, isDef)
			setEnvVarType(w.env, id.Name, "", isDef)
		}
	}
	return seen
}

func combineFallthroughOrderDefers(ownDef, preHeaderDef, fallDef *callOrderDeferStack, hasFall bool) *callOrderDeferStack {
	if !hasFall || fallDef == nil {
		return ownDef.clone()
	}
	out := preHeaderDef.clone()
	baseLen := len(out.items)
	out.appendMaybe(ownDef, baseLen)
	out.appendMaybe(fallDef, baseLen)
	return out
}

func clauseEndsWithFallthrough(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	br, ok := stmts[len(stmts)-1].(*ast.BranchStmt)
	return ok && br.Tok == token.FALLTHROUGH
}

func clauseContinuesAfterSwitch(stmts []ast.Stmt, panicShadowed bool) bool {
	if len(stmts) == 0 {
		return true
	}
	if clauseHasSwitchBreak(stmts) {
		return true
	}
	return !blockTerminates(stmts, panicShadowed)
}

func clauseHasSwitchBreak(stmts []ast.Stmt) bool {
	found := false
	for _, st := range stmts {
		ast.Inspect(st, func(n ast.Node) bool {
			if found {
				return false
			}
			switch x := n.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.FuncLit:
				return false
			case *ast.BranchStmt:
				if x.Tok == token.BREAK || x.Tok == token.GOTO {
					found = true
					return false
				}
			}
			return true
		})
	}
	return found
}

func (w *callOrderWalker) walkForStmt(label string, s *ast.ForStmt, seen, sync bool) bool {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		seen = w.walkStmt(s.Init, seen, sync)
	}
	bodySeen, exitSeen := seen, seen
	if s.Cond != nil {
		bodySeen, exitSeen = w.walkCondExpr(s.Cond, seen, sync)
	}
	target := w.pushOrderTarget(label, true)
	defer w.popOrderTarget()
	w.walkOrderLoopBackEdges(target, s.Pos(), bodySeen, s.Cond == nil, func(iterSeen bool) (bool, *localEnv, bool) {
		return w.walkForIter(target, s, iterSeen, &exitSeen, sync)
	})
	if s.Cond == nil && target.hasBreak {
		return seen || target.breakAllSeen
	}
	if s.Cond != nil {
		return exitSeen && (!target.hasBreak || target.breakAllSeen)
	}
	return seen
}

func (w *callOrderWalker) walkForIter(target *orderBranchTarget, s *ast.ForStmt, iterSeen bool, exitSeen *bool, sync bool) (bool, *localEnv, bool) {
	postSeen, postEnv, reachesPost := w.walkLoopBodyPostSeen(target, s.Body, iterSeen, sync)
	if !reachesPost {
		return iterSeen, nil, false
	}
	w.env = postEnv
	if s.Post != nil {
		postSeen = w.walkStmt(s.Post, postSeen, sync)
	}
	if s.Cond != nil {
		var nextExit bool
		postSeen, nextExit = w.walkCondExpr(s.Cond, postSeen, sync)
		*exitSeen = *exitSeen && nextExit
	}
	return postSeen, w.env.clone(), true
}

func (w *callOrderWalker) walkOrderLoopBackEdges(target *orderBranchTarget, loopPos token.Pos, seen, infinite bool, runIter func(iterSeen bool) (bool, *localEnv, bool)) {
	entryEnv := w.env.clone()
	baseDef := w.defers.clone()
	baseLen := len(baseDef.items)
	w.env = entryEnv.clone()
	w.defers = baseDef.clone()
	backSeen, backEnv, reachesBack := runIter(seen)
	allDefs := []*callOrderDeferStack{w.defers}
	if reachesBack {
		allDefs = w.runOrderBackEdgeFixpoint(loopPos, baseDef, backSeen, backEnv, allDefs, runIter)
	}
	w.finalizeOrderLoopState(target, entryEnv, backEnv, reachesBack, infinite, baseDef, baseLen, allDefs)
}

func (w *callOrderWalker) runOrderBackEdgeFixpoint(loopPos token.Pos, baseDef *callOrderDeferStack, backSeen bool, backEnv *localEnv, allDefs []*callOrderDeferStack, runIter func(iterSeen bool) (bool, *localEnv, bool)) []*callOrderDeferStack {
	converged := false
	for range maxCheckFixpointPasses {
		w.env = backEnv.clone()
		w.defers = baseDef.clone()
		nextSeen, nextEnv, nextReaches := runIter(backSeen)
		allDefs = append(allDefs, w.defers)
		if !nextReaches {
			converged = true
			break
		}
		prevSeen := backSeen
		backSeen = backSeen && nextSeen
		if !mergeEnvInto(backEnv, nextEnv) && backSeen == prevSeen {
			converged = true
			break
		}
	}
	if !converged {
		w.addOrderNonConvergenceViolation(loopPos, "call_order loop analysis did not converge")
	}
	return allDefs
}

func (w *callOrderWalker) addOrderNonConvergenceViolation(pos token.Pos, detail string) {
	if w.fn == nil || w.pkg == nil || w.pkg.fset == nil {
		return
	}
	line := w.pkg.fset.Position(pos).Line
	w.addViolation(fmt.Sprintf("%s:%d: %s", w.fn.file, line, detail))
}

func (w *callOrderWalker) finalizeOrderLoopState(target *orderBranchTarget, entryEnv, backEnv *localEnv, reachesBack, infinite bool, baseDef *callOrderDeferStack, baseLen int, allDefs []*callOrderDeferStack) {
	var exitEnvs []*localEnv
	if !(infinite && target.hasBreak && len(target.breakEnvs) > 0) {
		exitEnvs = append(exitEnvs, entryEnv)
		if reachesBack && backEnv != nil {
			exitEnvs = append(exitEnvs, backEnv)
		}
	}
	if target.hasBreak {
		exitEnvs = append(exitEnvs, target.breakEnvs...)
		allDefs = append(allDefs, target.breakDefs...)
	}
	w.env = mergeLocalEnvs(exitEnvs)
	for _, d := range allDefs {
		baseDef.appendMaybe(d, baseLen)
	}
	w.defers = baseDef
}

func (w *callOrderWalker) walkLoopBodyPostSeen(target *orderBranchTarget, body *ast.BlockStmt, seen, sync bool) (bool, *localEnv, bool) {
	target.hasCont, target.contAllSeen, target.contEnvs = false, true, nil
	bodySeen, bodyExited := w.walkBlockExited(body, seen, sync)
	fallsThrough := !bodyExited
	if !fallsThrough && !target.hasCont {
		return seen, nil, false
	}
	postSeen := true
	var postEnvs []*localEnv
	if fallsThrough {
		postSeen = postSeen && bodySeen
		postEnvs = append(postEnvs, w.env.clone())
	}
	if target.hasCont {
		postSeen = postSeen && target.contAllSeen
		postEnvs = append(postEnvs, target.contEnvs...)
	}
	return postSeen, mergeLocalEnvs(postEnvs), true
}

func (w *callOrderWalker) walkRangeStmt(label string, s *ast.RangeStmt, seen, sync bool) bool {
	w.pushEnv()
	defer w.popEnv()
	if _, isLit := unwrapCallFun(s.X).(*ast.FuncLit); !isLit {
		seen = w.walkExpr(s.X, seen, sync)
	}
	if iterTargets := w.recvResolver().resolveRangeIterTargets(s.X); len(iterTargets) > 0 {
		invoked := false
		spec := &rangeYieldSpec{stmt: s, label: label, invoked: &invoked, orderDefs: w.defers}
		synth, captured := rangeIterCallAndCaptured(s, spec, w.evalRHSBinding)
		seen = w.evalTargetsCall(synth, iterTargets, captured, seen, sync)
		if invoked {
			return seen
		}
	}
	target := w.pushOrderTarget(label, true)
	defer w.popOrderTarget()
	w.walkOrderLoopBackEdges(target, s.Pos(), seen, false, func(iterSeen bool) (bool, *localEnv, bool) {
		w.bindRangeVars(s)
		return w.walkLoopBodyPostSeen(target, s.Body, iterSeen, sync)
	})
	return seen
}

func (w *callOrderWalker) bindRangeVars(s *ast.RangeStmt) {
	w.ensureEnv()
	bindRangeVarsInEnv(w.env, w.recvResolver(), s, w.evalRHSBinding)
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
		w.walkFuncExitSeen(x.Body, seen, false)
		return seen
	case *ast.BinaryExpr:
		return w.walkBinaryExpr(x, seen, sync)
	default:
		return w.walkSubExpr(e, seen, sync)
	}
}

func (w *callOrderWalker) walkBinaryExpr(x *ast.BinaryExpr, seen, sync bool) bool {
	if x.Op == token.LAND || x.Op == token.LOR {
		t, f, _ := w.walkBinaryCondExpr(x, seen, sync)
		return t && f
	}
	seen = w.walkExpr(x.X, seen, sync)
	return w.walkExpr(x.Y, seen, sync)
}

func (w *callOrderWalker) walkCondExpr(e ast.Expr, seen, sync bool) (bool, bool) {
	if e == nil {
		return seen, seen
	}
	switch x := unwrapCallFun(e).(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			t, f := w.walkCondExpr(x.X, seen, sync)
			return f, t
		}
	case *ast.BinaryExpr:
		if t, f, ok := w.walkBinaryCondExpr(x, seen, sync); ok {
			return t, f
		}
	}
	after := w.walkExpr(e, seen, sync)
	return after, after
}

func (w *callOrderWalker) walkBinaryCondExpr(x *ast.BinaryExpr, seen, sync bool) (bool, bool, bool) {
	switch x.Op {
	case token.LAND:
		lt, lf := w.walkCondExpr(x.X, seen, sync)
		rt, rf := w.walkShortCircuitRHS(x.Y, lt, sync)
		return rt, lf && rf, true
	case token.LOR:
		lt, lf := w.walkCondExpr(x.X, seen, sync)
		rt, rf := w.walkShortCircuitRHS(x.Y, lf, sync)
		return lt && rt, rf, true
	case token.EQL, token.NEQ:
		other, val, ok := boolCompareParts(x.X, x.Y, w.isBuiltinShadowed)
		if !ok {
			return false, false, false
		}
		t, f := w.walkCondExpr(other, seen, sync)
		if (x.Op == token.EQL) == val {
			return t, f, true
		}
		return f, t, true
	}
	return false, false, false
}

func (w *callOrderWalker) walkShortCircuitRHS(rhs ast.Expr, rhsSeen, sync bool) (bool, bool) {
	baseEnv := w.env.clone()
	rt, rf := w.walkCondExpr(rhs, rhsSeen, sync)
	w.env = mergeLocalEnvs([]*localEnv{baseEnv, w.env})
	return rt, rf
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
		argVals, nextSeen := w.evalCallArgs(call.Args, true, seen, sync)
		captured := &callArgBindings{args: argVals}
		return w.walkFuncLitSeen(localTarget{fn: fl}, call.Args, captured, nextSeen, sync)
	}
	seen = w.walkExpr(call.Fun, seen, sync)
	skipLits := w.callHasLocalOrPkgBody(call)
	argVals, seen := w.evalCallArgs(call.Args, skipLits, seen, sync)
	captured := &callArgBindings{recv: w.evalCallRecv(call), args: argVals}
	if applyCollectionCopyCall(w.env, w.recvResolver(), call, w.evalRHSBinding, captured) {
		return seen
	}
	return w.visitCall(call, captured, seen, sync)
}

func (w *callOrderWalker) evalCallArgs(args []ast.Expr, skipFuncLits, seen, sync bool) ([]localVal, bool) {
	if len(args) == 0 {
		return nil, seen
	}
	if len(args) == 1 {
		if !(skipFuncLits && isFuncLitExpr(args[0])) {
			seen = w.walkExpr(args[0], seen, sync)
		}
		if call, ok := unwrapCallFun(args[0]).(*ast.CallExpr); ok {
			if slots := w.recvResolver().resolveCallReturnSlots(call); len(slots) > 1 {
				return slots, seen
			}
		}
		return []localVal{w.evalRHSBinding(args[0])}, seen
	}
	vals := make([]localVal, len(args))
	for i, arg := range args {
		if !(skipFuncLits && isFuncLitExpr(arg)) {
			seen = w.walkExpr(arg, seen, sync)
		}
		vals[i] = w.evalRHSBinding(arg)
	}
	return vals, seen
}

func (w *callOrderWalker) evalCallRecv(call *ast.CallExpr) []localVal {
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok {
		return []localVal{w.evalRHSBinding(sel.X)}
	}
	return nil
}

func (w *callOrderWalker) callHasLocalOrPkgBody(call *ast.CallExpr) bool {
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok {
		if _, found := w.env.lookupBindings(id.Name); found {
			return true
		}
		if len(w.pkg.pkgVarsByDir[w.fn.dir][id.Name]) > 0 {
			return true
		}
	}
	callees, _ := w.recvResolver().samePkgCallees(call, effectiveImports(w.fn.imports, w.env), "")
	return len(callees) > 0
}

func (w *callOrderWalker) visitCall(call *ast.CallExpr, captured *callArgBindings, seen, sync bool) bool {
	if targets, found := w.recvResolver().lookupIndirectCallTargets(call, func(lit *ast.CompositeLit) []localTarget {
		return w.evalRHSBinding(lit).targets
	}); found {
		return w.evalTargetsCall(call, targets, captured, seen, sync)
	}
	return w.visitResolvedCall(call, call.Pos(), effectiveImports(w.fn.imports, w.env), "", captured, seen, sync)
}

func (w *callOrderWalker) evalTargetsCall(call *ast.CallExpr, targets []localTarget, captured *callArgBindings, seen, sync bool) bool {
	if len(targets) == 0 {
		return seen
	}
	if len(targets) == 1 {
		return w.evalSingleTarget(call, targets[0], captured, seen, sync)
	}
	baseEnv := w.env.clone()
	allSeen := true
	envs := make([]*localEnv, 0, len(targets))
	for _, tgt := range targets {
		w.env = baseEnv.clone()
		if !w.evalSingleTarget(call, tgt, captured, seen, sync) {
			allSeen = false
		}
		envs = append(envs, w.env)
	}
	w.env = mergeLocalEnvs(envs)
	if !sync {
		return seen
	}
	return seen || allSeen
}

func (w *callOrderWalker) evalSingleTarget(call *ast.CallExpr, tgt localTarget, captured *callArgBindings, seen, sync bool) bool {
	if tgt.unknown {
		return seen
	}
	if tgt.fn != nil {
		return w.walkFuncLitSeen(tgt, call.Args, captured, seen, sync)
	}
	if tgt.expr == nil {
		return seen
	}
	synth := &ast.CallExpr{Fun: tgt.expr, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	imp := effectiveImports(w.fn.imports, w.env)
	if tgt.imp != nil {
		imp = *tgt.imp
	}
	nextCaptured := withTargetMethodExpr(captured, synth, tgt, w.evalCallRecv, func(args []ast.Expr) []localVal {
		return w.callArgVals(args, nil)
	})
	return w.visitResolvedCall(synth, call.Pos(), imp, tgt.recvType, nextCaptured, seen, sync)
}

func (w *callOrderWalker) walkFuncLitSeen(tgt localTarget, args []ast.Expr, captured *callArgBindings, seen, sync bool) bool {
	fl := tgt.fn
	if fl == nil || fl.Body == nil || w.litStack[fl] {
		return seen
	}
	if w.litStack == nil {
		w.litStack = map[*ast.FuncLit]bool{}
	}
	argVals := w.callArgVals(args, captured)
	prevEnv, prevFn := w.env, w.fn
	nextEnv, nextFn, argVals, swapped := prepareClosureScope(tgt, w.env, w.fn, argVals)
	if swapped {
		w.env, w.fn = nextEnv, nextFn
	}
	w.pushEnv()
	if fl.Type != nil {
		bindFieldListVals(w.env, fl.Type.Params, argVals)
		bindTopFrameParamAliases(w.env, fl.Type.Params)
		bindFieldListVals(w.env, fl.Type.Results, nil)
	}
	w.litStack[fl] = true
	var exitSeen bool
	if tgt.rangeYield != nil {
		exitSeen = w.walkRangeYieldSeen(tgt.rangeYield, argVals, seen, sync)
	} else {
		exitSeen = w.walkFuncExitSeen(fl.Body, seen, sync)
	}
	delete(w.litStack, fl)
	paramOuts := extractFuncLitParamOuts(w.env, fl)
	w.popEnv()
	if swapped {
		updated := w.env
		w.env, w.fn = restoreClosureScope(tgt, prevEnv, updated), prevFn
		applySwappedClosurePkgVars(w.env, w.recvResolver(), updated)
	}
	applyFuncLitParamOuts(w.env, w.recvResolver(), fl, args, paramOuts)
	if !sync {
		return seen
	}
	return seen || exitSeen
}

func (w *callOrderWalker) walkRangeYieldSeen(spec *rangeYieldSpec, argVals []localVal, seen, sync bool) bool {
	*spec.invoked = true
	assignRangeYieldArgs(w.env, spec.stmt, argVals)
	prevDefers := w.defers
	if spec.orderDefs != nil {
		w.defers = spec.orderDefs
	}
	defer func() { w.defers = prevDefers }()
	target := w.pushOrderTarget(spec.label, true)
	defer w.popOrderTarget()
	postSeen, stopped := w.walkBlockExited(spec.stmt.Body, seen, sync)
	return combineRangeYieldSeen(postSeen, stopped, target, seen)
}

func combineRangeYieldSeen(postSeen, stopped bool, target *orderBranchTarget, fallback bool) bool {
	hasExit := false
	out := true
	if !stopped {
		hasExit = true
		out = out && postSeen
	}
	if target.hasCont {
		hasExit = true
		out = out && target.contAllSeen
	}
	if target.hasBreak {
		hasExit = true
		out = out && target.breakAllSeen
	}
	if !hasExit {
		return fallback
	}
	return out
}

func (w *callOrderWalker) callArgVals(args []ast.Expr, captured *callArgBindings) []localVal {
	if captured != nil {
		return captured.args
	}
	if len(args) == 0 {
		return nil
	}
	out := make([]localVal, len(args))
	for i, arg := range args {
		out[i] = w.evalRHSBinding(arg)
	}
	return out
}

func (w *callOrderWalker) visitResolvedCall(call *ast.CallExpr, callPos token.Pos, imp importAliases, boundRecv string, captured *callArgBindings, seen, sync bool) bool {
	if w.second != "" && callMatchesTarget(call, imp, w.second) {
		w.sawSecond = true
		if !seen {
			line := w.pkg.fset.Position(callPos).Line
			w.addViolation(fmt.Sprintf("%s:%d: %s calls %s before %s", w.fn.file, line, w.fn.name, w.second, w.first))
		}
		return seen
	}
	if callMatchesTarget(call, imp, w.first) {
		if sync {
			w.sawFirst = true
			return true
		}
		return seen
	}
	return w.visitHelperCallees(call, callPos, imp, boundRecv, captured, seen, sync)
}

func (w *callOrderWalker) visitHelperCallees(call *ast.CallExpr, callPos token.Pos, imp importAliases, boundRecv string, captured *callArgBindings, seen, sync bool) bool {
	callees, _ := w.recvResolver().samePkgCallees(call, imp, boundRecv)
	if len(callees) == 0 {
		return w.visitPkgVarCallee(call, callPos, captured, seen, sync)
	}
	baseEnv := w.env
	var exitEnvs []*localEnv
	allSeen := true
	for _, helper := range callees {
		if helper.decl.Body == nil {
			allSeen = false
			continue
		}
		if w.helperStack[helper] {
			w.markCycleHit(helper)
			allSeen = false
			continue
		}
		w.env = baseEnv.clone()
		res := w.runHelperCallOrder(helper, call, captured, seen, sync)
		w.mergeHelperCallOrder(res)
		if exitEnv := applyHelperExitEnv(baseEnv, w.recvResolver(), helper, call, captured, res.callerEnv, res.argOuts); exitEnv != nil {
			exitEnvs = append(exitEnvs, exitEnv)
		}
		if !res.exitSeen {
			allSeen = false
		}
	}
	w.env = applyHelperCallerEnvs(baseEnv, exitEnvs)
	if !sync {
		return seen
	}
	return seen || allSeen
}

func (w *callOrderWalker) visitPkgVarCallee(call *ast.CallExpr, callPos token.Pos, captured *callArgBindings, seen, sync bool) bool {
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok {
		return seen
	}
	pvs := w.pkg.pkgVarsByDir[w.fn.dir][id.Name]
	if len(pvs) == 0 {
		return seen
	}
	if w.pkgVarStack == nil {
		w.pkgVarStack = map[ast.Expr]bool{}
	}
	allSeen := true
	for _, pv := range pvs {
		if w.pkgVarStack[pv.expr] {
			allSeen = false
			continue
		}
		w.pkgVarStack[pv.expr] = true
		if !w.evalPkgVarTarget(call, callPos, pv, captured, seen, sync) {
			allSeen = false
		}
		delete(w.pkgVarStack, pv.expr)
	}
	if !sync {
		return seen
	}
	return seen || allSeen
}

func (w *callOrderWalker) evalPkgVarTarget(call *ast.CallExpr, callPos token.Pos, pv pkgVarInit, captured *callArgBindings, seen, sync bool) bool {
	inner := unwrapCallFun(pv.expr)
	if fl, ok := inner.(*ast.FuncLit); ok {
		tgt := localTarget{fn: fl, closureHop: -1, closureFn: pkgVarFuncInfo(w.fn, pv)}
		return w.walkFuncLitSeen(tgt, call.Args, captured, seen, sync)
	}
	if !isIdentOrSelector(inner) {
		return seen
	}
	synth := &ast.CallExpr{Fun: inner, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	pvRes := recvTypeResolver{pkg: w.pkg, fn: pkgVarFuncInfo(w.fn, pv)}
	nextCaptured := &callArgBindings{
		args:            w.callArgVals(call.Args, captured),
		methodExprKnown: true,
		isMethodExpr:    pvRes.isMethodExprCall(synth),
	}
	if !nextCaptured.isMethodExpr {
		nextCaptured.recv = w.evalCallRecv(synth)
	}
	return w.visitResolvedCall(synth, callPos, pv.imports, "", nextCaptured, seen, sync)
}

func (w *callOrderWalker) mergeHelperCallOrder(res callOrderMemoVal) {
	if res.sawFirst {
		w.sawFirst = true
	}
	if res.sawSecond {
		w.sawSecond = true
	}
	for _, v := range res.violations {
		w.addViolation(v)
	}
}

func (w *callOrderWalker) markCycleHit(helper *checkFuncInfo) {
	if w.cycleHits == nil {
		w.cycleHits = map[*checkFuncInfo]bool{}
	}
	w.cycleHits[helper] = true
}

func (w *callOrderWalker) runHelperCallOrder(helper *checkFuncInfo, call *ast.CallExpr, captured *callArgBindings, seen, sync bool) callOrderMemoVal {
	subEnv := w.bindHelperEnv(helper.decl, call, captured)
	key := callOrderMemoKey{
		helper: helper,
		seen:   seen,
		sync:   sync,
		envKey: helperEnvKey(subEnv),
	}
	if cached, ok := w.memo[key]; ok {
		return cached
	}
	if cached, ok := w.cycleMemo[key]; ok {
		return cached
	}
	w.helperStack[helper] = true
	sub := &callOrderWalker{
		pkg:         w.pkg,
		fn:          helper,
		first:       w.first,
		second:      w.second,
		env:         subEnv,
		varTypes:    w.varTypes,
		litStack:    w.litStack,
		pkgVarStack: w.pkgVarStack,
		seenMsg:     map[string]bool{},
		helperStack: w.helperStack,
		memo:        w.memo,
		cycleMemo:   w.cycleMemo,
	}
	exitSeen := sub.walkFuncExitSeen(helper.decl.Body, seen, sync)
	delete(w.helperStack, helper)
	val := callOrderMemoVal{
		exitSeen:   exitSeen,
		sawFirst:   sub.sawFirst,
		sawSecond:  sub.sawSecond,
		violations: slices.Clone(sub.violations),
		callerEnv:  sub.env.caller.clone(),
		argOuts:    extractHelperArgOuts(sub.env, helper.decl),
	}
	storeCycleAwareMemo(helper, key, val, w.memo, w.cycleMemo, sub.cycleHits, &w.cycleHits)
	return val
}

func (w *callOrderWalker) bindHelperEnv(decl *ast.FuncDecl, call *ast.CallExpr, captured *callArgBindings) *localEnv {
	env := newLocalEnv()
	if decl == nil || call == nil {
		return env
	}
	var rawRecv []localVal
	if captured != nil {
		rawRecv = captured.recv
	} else {
		rawRecv = w.evalCallRecv(call)
	}
	rawArgs := w.callArgVals(call.Args, captured)
	rawRecv, rawArgs = splitHelperRecvArgs(decl, rawRecv, rawArgs, isMethodExprBinding(w.recvResolver(), call, captured))
	hasClosure := false
	if decl.Recv != nil {
		recv, hc := attachHelperClosureEnv(rawRecv, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(env, decl.Recv, recv)
	}
	if decl.Type != nil {
		args, hc := attachHelperClosureEnv(rawArgs, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(env, decl.Type.Params, args)
		bindFieldListVals(env, decl.Type.Results, nil)
	}
	bindHelperParamAliases(env, decl)
	seedHelperPkgVars(env, w.env)
	if hasClosure && w.env != nil {
		env.caller = w.env.clone()
	}
	return env
}

func evalLockOrder(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	return evalLockRule(pkg, targetFiles, spec.Func, append([]string{spec.First}, spec.Second...), func(fn *checkFuncInfo) *lockWalker {
		return &lockWalker{pkg: pkg, fn: fn, orderFirst: spec.First, orderAfter: spec.Second}
	})
}

func evalNoCallUnderLock(pkg *checkGoPkg, targetFiles []string, spec CheckSpec) []string {
	return evalLockRule(pkg, targetFiles, spec.Func, []string{spec.First}, func(fn *checkFuncInfo) *lockWalker {
		return &lockWalker{pkg: pkg, fn: fn, heldLock: spec.First, forbidCalls: spec.Second}
	})
}

func evalLockRule(pkg *checkGoPkg, targetFiles []string, funcName string, locks []string, makeWalker func(*checkFuncInfo) *lockWalker) []string {
	fns := allOrNamedFuncs(pkg, targetFiles, funcName)
	if funcName != "" && len(fns) == 0 {
		return []string{fmt.Sprintf("target function %q not found", funcName)}
	}
	memo := map[helperMemoKey]helperMemoVal{}
	seen := map[string]bool{}
	taken := map[string]bool{}
	for _, lock := range locks {
		taken[lock] = false
	}
	var violations []string
	for _, fn := range fns {
		w := makeWalker(fn)
		w.taken = taken
		w.env = newEntryFuncEnv(fn)
		w.varTypes = collectPkgVarTypes(pkg, fn.dir)
		w.pkgVarStack = map[ast.Expr]bool{}
		w.memo = memo
		w.cycleMemo = map[helperMemoKey]helperMemoVal{}
		w.walkFuncExitLocks(fn.decl.Body, map[string]int{}, map[*checkFuncInfo]bool{fn: true})
		for _, v := range w.violations {
			if !seen[v] {
				seen[v] = true
				violations = append(violations, v)
			}
		}
	}
	for _, lock := range locks {
		if !taken[lock] {
			violations = append(violations, fmt.Sprintf("lock %s is never taken in the check scope, so nothing is checked: name the lock the code takes", lock))
		}
	}
	return violations
}

func (w *lockWalker) noteTaken(name string) {
	for lock := range w.taken {
		if lockMatches(name, lock) {
			w.taken[lock] = true
		}
	}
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

type helperMemoKey struct {
	helper  *checkFuncInfo
	heldKey string
	envKey  string
}

type helperMemoVal struct {
	exit       map[string]int
	violations []string
	callerEnv  *localEnv
	argOuts    helperArgOuts
}

type lockGotoState struct {
	held map[string]int
	envs []*localEnv
	defs []*deferStack
}

type lockWalker struct {
	pkg            *checkGoPkg
	fn             *checkFuncInfo
	orderFirst     string
	orderAfter     []string
	heldLock       string
	forbidCalls    []string
	taken          map[string]bool
	env            *localEnv
	varTypes       map[string]string
	targets        []*branchTarget
	gotoLabels     map[string]*lockGotoState
	visitedLabels  map[string]bool
	hasBackGoto    bool
	litStack       map[*ast.FuncLit]bool
	pkgVarStack    map[ast.Expr]bool
	memo           map[helperMemoKey]helperMemoVal
	cycleMemo      map[helperMemoKey]helperMemoVal
	cycleHits      map[*checkFuncInfo]bool
	returnHeld     map[string]int
	returnEnv      *localEnv
	returnEnvDepth int
	violations     []string
}

func (w *lockWalker) recvResolver() recvTypeResolver {
	return recvTypeResolver{pkg: w.pkg, fn: w.fn, env: w.env, varTypes: w.varTypes}
}

func (w *lockWalker) isBuiltinShadowed(name string) bool {
	return w.env.isDeclared(name) || w.pkg.isPkgBuiltinShadowed(w.fn.dir, w.fn.imports, name)
}

type rangeYieldSpec struct {
	stmt       *ast.RangeStmt
	label      string
	invoked    *bool
	lockDefers *deferStack
	orderDefs  *callOrderDeferStack
}

type localTarget struct {
	fn           *ast.FuncLit
	closureHop   int
	closureEnv   *localEnv
	closureFn    *checkFuncInfo
	rangeYield   *rangeYieldSpec
	expr         ast.Expr
	imp          *importAliases
	recvType     string
	lockOps      []string
	isUnlock     bool
	isRead       bool
	isMethodExpr bool
	unknown      bool
}

type localVal struct {
	targets     []localTarget
	lockAliases []string
	tryLocks    []string
	aliasKeys   []string
	fields      map[string]localVal
}

type callArgBindings struct {
	recv            []localVal
	args            []localVal
	methodExprKnown bool
	isMethodExpr    bool
}

func (r recvTypeResolver) methodExprType(e ast.Expr) (string, bool) {
	inner := unwrapCallFun(e)
	if star, ok := inner.(*ast.StarExpr); ok {
		inner = unwrapCallFun(star.X)
	}
	switch x := inner.(type) {
	case *ast.IndexExpr:
		inner = unwrapCallFun(x.X)
	case *ast.IndexListExpr:
		inner = unwrapCallFun(x.X)
	}
	switch x := inner.(type) {
	case *ast.Ident:
		if r.env.isDeclared(x.Name) {
			return "", false
		}
		if r.pkg.typeNamesByDir[r.fn.dir][x.Name] {
			return x.Name, true
		}
	case *ast.StructType, *ast.InterfaceType:
		return "", true
	}
	return "", false
}

func (r recvTypeResolver) isMethodExprSelector(sel *ast.SelectorExpr) bool {
	if sel == nil {
		return false
	}
	_, ok := r.methodExprType(sel.X)
	return ok
}

func (r recvTypeResolver) isMethodExprCall(call *ast.CallExpr) bool {
	if call == nil {
		return false
	}
	sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr)
	return ok && r.isMethodExprSelector(sel)
}

func (r recvTypeResolver) isLockTypeMethodExpr(sel *ast.SelectorExpr) bool {
	if sel == nil {
		return false
	}
	switch sel.Sel.Name {
	case "Lock", "Unlock", "RLock", "RUnlock", "TryLock", "TryRLock":
	default:
		return false
	}
	if r.isMethodExprSelector(sel) {
		return true
	}
	star, ok := unwrapCallFun(sel.X).(*ast.StarExpr)
	if !ok {
		return false
	}
	innerSel, ok := unwrapCallFun(star.X).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return isImportedPkgSelector(innerSel, effectiveImports(r.fn.imports, r.env))
}

func isMethodExprBinding(res recvTypeResolver, call *ast.CallExpr, captured *callArgBindings) bool {
	if captured != nil && captured.methodExprKnown {
		return captured.isMethodExpr
	}
	return res.isMethodExprCall(call)
}

func splitHelperRecvArgs(decl *ast.FuncDecl, recv, args []localVal, isMethodExpr bool) ([]localVal, []localVal) {
	if decl == nil || decl.Recv == nil || !isMethodExpr {
		return recv, args
	}
	if len(args) == 0 {
		return nil, nil
	}
	return args[:1], args[1:]
}

func withTargetMethodExpr(captured *callArgBindings, synth *ast.CallExpr, tgt localTarget, evalRecv func(*ast.CallExpr) []localVal, evalArgs func([]ast.Expr) []localVal) *callArgBindings {
	var cb callArgBindings
	if captured != nil {
		cb = *captured
	} else {
		cb.args = evalArgs(synth.Args)
	}
	cb.methodExprKnown = true
	cb.isMethodExpr = tgt.isMethodExpr
	if !tgt.isMethodExpr && len(cb.recv) == 0 && evalRecv != nil {
		cb.recv = evalRecv(synth)
	}
	return &cb
}

func (r recvTypeResolver) evalCallableRHS(rhs ast.Expr) []localTarget {
	return r.evalCallableVal(rhs).targets
}

func (r recvTypeResolver) evalCallableVal(rhs ast.Expr) localVal {
	inner := unwrapCallFun(rhs)
	switch x := inner.(type) {
	case *ast.FuncLit:
		return localVal{targets: []localTarget{{fn: x}}}
	case *ast.Ident:
		return r.evalCallableIdentVal(x)
	case *ast.SelectorExpr:
		return r.evalCallableSelectorVal(x)
	case *ast.CallExpr:
		return r.evalCallableCallVal(x)
	case *ast.SliceExpr:
		return r.evalCallableVal(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return r.attachPtrAliasKeys(x.X, r.evalCallableVal(x.X))
		}
	case *ast.StarExpr:
		return r.evalCallableVal(x.X)
	case *ast.CompositeLit:
		return r.evalCallableCompositeVal(x)
	}
	return localVal{}
}

func (r recvTypeResolver) evalCallableIdentVal(id *ast.Ident) localVal {
	if isBuiltinBoolOrNil(id.Name) && !r.isBuiltinShadowed(id.Name) {
		return localVal{}
	}
	val := localVal{
		fields:    r.env.lookupStructFields(id.Name),
		aliasKeys: r.lookupIdentAliasKeys(id.Name),
	}
	if targets, found := r.env.lookupBindings(id.Name); found {
		val.targets = slices.Clone(targets)
		return val
	}
	val.targets = []localTarget{{expr: id, imp: effectiveImportsPtr(r.fn.imports, r.env)}}
	return val
}

func (r recvTypeResolver) evalCallableSelectorVal(sel *ast.SelectorExpr) localVal {
	if fv, ok := r.lookupSelectorFieldVal(sel, r.evalCallableVal); ok {
		return fv
	}
	recvType := r.inferExprType(sel.X)
	isME := false
	if recvType == "" {
		recvType, isME = r.methodExprType(sel.X)
	}
	return localVal{targets: []localTarget{{expr: sel, imp: effectiveImportsPtr(r.fn.imports, r.env), recvType: recvType, isMethodExpr: isME}}}
}

func (r recvTypeResolver) evalCallableCallVal(call *ast.CallExpr) localVal {
	imp := effectiveImports(r.fn.imports, r.env)
	if isCollectionPassthroughCall(call, imp, r.isBuiltinShadowed) {
		var out localVal
		for _, arg := range call.Args {
			out = mergeLocalVal(out, evalCollectionArgVal(r.env, r, arg, r.evalCallableVal))
		}
		if isFreshCollectionCloneCall(call, imp) {
			out.aliasKeys = nil
		}
		return out
	}
	if slots := r.resolveCallReturnSlots(call); len(slots) > 0 {
		return slots[0]
	}
	return localVal{}
}

func (r recvTypeResolver) evalCallableCompositeVal(lit *ast.CompositeLit) localVal {
	var out localVal
	if r.pkg.isCollectionCompositeLit(r.fn.dir, lit) {
		for _, elt := range lit.Elts {
			out = mergeLocalVal(out, r.evalCallableVal(compositeLitEltValue(elt)))
		}
	}
	out.aliasKeys = nil
	if fields := evalStructLitFields(r.pkg, r.fn.dir, lit, r.evalCallableVal); len(fields) > 0 {
		out = mergeLocalVal(out, localVal{fields: fields})
	}
	return out
}

func (r recvTypeResolver) lookupIndirectCallTargets(call *ast.CallExpr, evalComposite func(*ast.CompositeLit) []localTarget) ([]localTarget, bool) {
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.Ident:
		if targets, found := r.env.lookupBindings(fn.Name); found {
			return targets, true
		}
		targets := r.resolvePkgVarIterTargets(r.fn, fn.Name, nil)
		return targets, len(targets) > 0
	case *ast.SelectorExpr:
		targets := r.lookupSelectorCallTargets(fn)
		return targets, len(targets) > 0
	case *ast.CallExpr:
		targets := r.resolveCallReturnTargets(fn)
		return targets, len(targets) > 0
	case *ast.StarExpr:
		targets := concreteLocalTargets(r.evalCallableVal(fn.X).targets)
		return targets, len(targets) > 0
	case *ast.CompositeLit:
		if evalComposite != nil {
			targets := evalComposite(fn)
			return targets, len(targets) > 0
		}
	}
	return nil, false
}

func (r recvTypeResolver) lookupSelectorCallTargets(sel *ast.SelectorExpr) []localTarget {
	fv, ok := r.lookupSelectorFieldVal(sel, r.evalCallableVal)
	if !ok {
		return nil
	}
	return concreteLocalTargets(fv.targets)
}

func (r recvTypeResolver) lookupSelectorFieldVal(sel *ast.SelectorExpr, evalBase func(ast.Expr) localVal) (localVal, bool) {
	if sel == nil {
		return localVal{}, false
	}
	if root, fieldPath, _, ok := selectorFieldPath(sel); ok {
		if fv, found := r.env.lookupFieldVal(root, fieldPath); found {
			return fv, true
		}
		if !r.env.isDeclared(root) {
			if fv, found := r.resolvePkgVarFieldVal(r.fn, root, fieldPath, nil); found {
				fv.aliasKeys = appendUniqueString(fv.aliasKeys, "pkg:"+root+"."+fieldPath)
				return fv, true
			}
		}
		return localVal{}, false
	}
	if evalBase == nil {
		return localVal{}, false
	}
	base := evalBase(sel.X)
	if fv, ok := lookupLocalValField(base, sel.Sel.Name); ok {
		return fv, true
	}
	return localVal{}, false
}

func concreteLocalTargets(targets []localTarget) []localTarget {
	var out []localTarget
	for _, t := range targets {
		if !t.unknown {
			out = append(out, t)
		}
	}
	return out
}

func lookupLocalValField(v localVal, fieldPath string) (localVal, bool) {
	if len(v.fields) == 0 || fieldPath == "" {
		return localVal{}, false
	}
	fv, ok := v.fields[fieldPath]
	prefix := fieldPath + "."
	var sub map[string]localVal
	for k, sv := range v.fields {
		if rest, cut := strings.CutPrefix(k, prefix); cut {
			if sub == nil {
				sub = map[string]localVal{}
			}
			sub[rest] = sv
		}
	}
	if len(sub) > 0 {
		fv = mergeLocalVal(fv, localVal{fields: sub})
		ok = true
	}
	return fv, ok
}

func unwrapSelectorBase(e ast.Expr) (ast.Expr, bool) {
	indexed := false
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			indexed = true
			e = x.X
		case *ast.IndexListExpr:
			indexed = true
			e = x.X
		default:
			return e, indexed
		}
	}
}

func selectorFieldPath(sel *ast.SelectorExpr) (string, string, bool, bool) {
	if sel == nil {
		return "", "", false, false
	}
	parts := []string{sel.Sel.Name}
	cur, indexed := unwrapSelectorBase(sel.X)
	for {
		switch x := cur.(type) {
		case *ast.Ident:
			slices.Reverse(parts)
			return x.Name, strings.Join(parts, "."), indexed, true
		case *ast.SelectorExpr:
			parts = append(parts, x.Sel.Name)
			next, idx := unwrapSelectorBase(x.X)
			indexed = indexed || idx
			cur = next
		default:
			return "", "", false, false
		}
	}
}

func (r recvTypeResolver) resolveRangeIterTargets(expr ast.Expr) []localTarget {
	if expr == nil {
		return nil
	}
	inner := unwrapCallFun(expr)
	switch x := inner.(type) {
	case *ast.FuncLit:
		return []localTarget{{fn: x}}
	case *ast.Ident:
		return r.resolveIdentRangeIterTargets(x)
	case *ast.SelectorExpr:
		return r.resolveSelectorRangeIterTargets(x)
	case *ast.CallExpr:
		return r.resolveCallReturnTargets(x)
	}
	return nil
}

func (r recvTypeResolver) resolveIdentRangeIterTargets(id *ast.Ident) []localTarget {
	if typ, ok := r.env.lookupVarType(id.Name); ok && typ == "[]" {
		return nil
	}
	if targets, found := r.env.lookupBindings(id.Name); found {
		return r.filterCallableIterTargets(targets)
	}
	if r.env.isDeclared(id.Name) {
		return nil
	}
	if r.pkg.hasSamePkgFunc(r.fn.dir, id.Name) {
		if r.anySamePkgFuncMatchesIter(id.Name) {
			return []localTarget{{expr: id, imp: effectiveImportsPtr(r.fn.imports, r.env)}}
		}
		return nil
	}
	return r.resolvePkgVarIterTargets(r.fn, id.Name, nil)
}

func funcTypeMayBeRangeIter(ft *ast.FuncType) bool {
	if ft == nil || len(fieldListParams(ft.Params)) != 1 {
		return false
	}
	return len(fieldListParams(ft.Results)) == 0
}

func (r recvTypeResolver) anySamePkgFuncMatchesIter(name string) bool {
	for _, fn := range r.pkg.funcsByDir[r.fn.dir][name] {
		if fn.recv == "" && fn.decl != nil && funcTypeMayBeRangeIter(fn.decl.Type) {
			return true
		}
	}
	return false
}

func anyCalleeMatchesIter(callees []*checkFuncInfo) bool {
	for _, c := range callees {
		if c.decl != nil && funcTypeMayBeRangeIter(c.decl.Type) {
			return true
		}
	}
	return false
}

func (r recvTypeResolver) resolveSelectorRangeIterTargets(sel *ast.SelectorExpr) []localTarget {
	if targets := r.lookupSelectorCallTargets(sel); len(targets) > 0 {
		return r.filterCallableIterTargets(targets)
	}
	imp := effectiveImports(r.fn.imports, r.env)
	if callees, _ := r.samePkgCallees(&ast.CallExpr{Fun: sel}, imp, ""); len(callees) > 0 {
		if anyCalleeMatchesIter(callees) {
			return []localTarget{{expr: sel, imp: effectiveImportsPtr(r.fn.imports, r.env), recvType: r.inferExprType(sel.X)}}
		}
		return nil
	}
	if isImportedPkgSelector(sel, imp) {
		return []localTarget{{expr: sel, imp: effectiveImportsPtr(r.fn.imports, r.env)}}
	}
	return nil
}

func (r recvTypeResolver) filterCallableIterTargets(targets []localTarget) []localTarget {
	var out []localTarget
	for _, tgt := range targets {
		if tgt.unknown {
			continue
		}
		if tgt.fn != nil {
			if funcTypeMayBeRangeIter(tgt.fn.Type) {
				out = append(out, tgt)
			}
			continue
		}
		if tgt.expr == nil {
			continue
		}
		out = append(out, r.resolveBoundExprIterTargets(tgt)...)
	}
	return out
}

func (r recvTypeResolver) resolveBoundExprIterTargets(tgt localTarget) []localTarget {
	imp := effectiveImports(r.fn.imports, r.env)
	if tgt.imp != nil {
		imp = *tgt.imp
	}
	switch x := unwrapCallFun(tgt.expr).(type) {
	case *ast.Ident:
		if r.pkg.hasSamePkgFunc(r.fn.dir, x.Name) {
			if r.anySamePkgFuncMatchesIter(x.Name) {
				return []localTarget{tgt}
			}
			return nil
		}
		return r.resolvePkgVarIterTargets(r.fn, x.Name, nil)
	case *ast.SelectorExpr:
		if callees, _ := r.samePkgCallees(&ast.CallExpr{Fun: x}, imp, tgt.recvType); len(callees) > 0 {
			if anyCalleeMatchesIter(callees) {
				return []localTarget{tgt}
			}
			return nil
		}
		if isImportedPkgSelector(x, imp) {
			return []localTarget{tgt}
		}
	}
	return nil
}

func (r recvTypeResolver) resolvePkgVarIterTargets(owner *checkFuncInfo, name string, seen map[string]bool) []localTarget {
	pvs := r.pkg.pkgVarsByDir[owner.dir][name]
	if len(pvs) == 0 || seen[name] {
		return nil
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	seen[name] = true
	var out []localTarget
	for _, pv := range pvs {
		pvFn := pkgVarFuncInfo(owner, pv)
		pvRes := recvTypeResolver{pkg: r.pkg, fn: pvFn}
		out = append(out, pvRes.resolvePkgVarExprIterTargets(pvFn, pv.expr, seen)...)
	}
	return out
}

func (r recvTypeResolver) resolvePkgVarExprIterTargets(pvFn *checkFuncInfo, expr ast.Expr, seen map[string]bool) []localTarget {
	switch x := unwrapCallFun(expr).(type) {
	case *ast.FuncLit:
		return []localTarget{{fn: x, closureHop: -1, closureFn: pvFn}}
	case *ast.Ident:
		if r.pkg.hasSamePkgFunc(pvFn.dir, x.Name) {
			return []localTarget{{expr: x, imp: &pvFn.imports}}
		}
		return r.resolvePkgVarIterTargets(pvFn, x.Name, seen)
	case *ast.SelectorExpr:
		if tgt, ok := r.selectorTarget(x, &pvFn.imports); ok {
			return []localTarget{tgt}
		}
	case *ast.CallExpr:
		return r.resolveCallReturnTargetsSeen(x, seen)
	case *ast.CompositeLit:
		if r.pkg.isCollectionCompositeLit(pvFn.dir, x) {
			var out []localTarget
			for _, elt := range x.Elts {
				out = append(out, r.resolvePkgVarExprIterTargets(pvFn, compositeLitEltValue(elt), seen)...)
			}
			return out
		}
	}
	return nil
}

func (r recvTypeResolver) selectorTarget(x *ast.SelectorExpr, imp *importAliases) (localTarget, bool) {
	if r.isLockTypeMethodExpr(x) {
		return localTarget{expr: x, imp: imp, isMethodExpr: true}, true
	}
	recvType := r.inferExprType(x.X)
	isME := false
	if recvType == "" {
		recvType, isME = r.methodExprType(x.X)
	}
	if callees, _ := r.samePkgCallees(&ast.CallExpr{Fun: x}, *imp, recvType); len(callees) > 0 || isImportedPkgSelector(x, *imp) {
		return localTarget{expr: x, imp: imp, recvType: recvType, isMethodExpr: isME}, true
	}
	return localTarget{}, false
}

func (r recvTypeResolver) resolveCallReturnTargets(call *ast.CallExpr) []localTarget {
	return r.resolveCallReturnTargetsSeen(call, nil)
}

func (r recvTypeResolver) resolveCallReturnTargetsSeen(call *ast.CallExpr, seen map[string]bool) []localTarget {
	slots := r.resolveCallReturnSlotsSeen(call, seen)
	if len(slots) == 0 {
		return nil
	}
	return slots[0].targets
}

func (r recvTypeResolver) resolveCallReturnSlots(call *ast.CallExpr) []localVal {
	return r.resolveCallReturnSlotsSeen(call, nil)
}

func (r recvTypeResolver) resolveCallReturnSlotsSeen(call *ast.CallExpr, seen map[string]bool) []localVal {
	if call == nil || len(seen) >= 12 {
		return nil
	}
	imp := effectiveImports(r.fn.imports, r.env)
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		return r.funcLitReturnedSlots(r.fn, fl, r.env, call.Args, seen)
	}
	var out []localVal
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok {
		if targets, found := r.env.lookupBindings(id.Name); found {
			for _, tgt := range targets {
				out = mergeLocalValSlots(out, r.targetReturnedSlots(call, tgt, seen))
			}
			return out
		}
	}
	callees, _ := r.samePkgCallees(call, imp, "")
	for _, callee := range callees {
		out = mergeLocalValSlots(out, r.calleeReturnedSlots(callee, call.Args, seen))
	}
	return out
}

func cloneSeenWithKey(seen map[string]bool, key string) (map[string]bool, bool) {
	if seen[key] {
		return nil, false
	}
	next := make(map[string]bool, len(seen)+1)
	for k, v := range seen {
		next[k] = v
	}
	next[key] = true
	return next, true
}

func (r recvTypeResolver) evalSlotArgVals(args []ast.Expr, seen map[string]bool) []localVal {
	if len(args) == 0 {
		return nil
	}
	if len(args) == 1 {
		if call, ok := unwrapCallFun(args[0]).(*ast.CallExpr); ok {
			if slots := r.resolveCallReturnSlotsSeen(call, seen); len(slots) > 1 {
				return slots
			}
		}
	}
	out := make([]localVal, len(args))
	for i, arg := range args {
		out[i] = r.returnExprLocalVal(r.fn, arg, r.env, seen)
	}
	return out
}

func (r recvTypeResolver) funcLitReturnedSlots(owner *checkFuncInfo, fl *ast.FuncLit, closureEnv *localEnv, args []ast.Expr, seen map[string]bool) []localVal {
	if fl == nil || fl.Body == nil {
		return nil
	}
	nextSeen, ok := cloneSeenWithKey(seen, fmt.Sprintf("lit:%p", fl))
	if !ok {
		return nil
	}
	subEnv := newLocalEnv()
	if closureEnv != nil {
		subEnv = closureEnv.clone()
	}
	subEnv.push()
	if fl.Type != nil {
		bindFieldListVals(subEnv, fl.Type.Params, r.evalSlotArgVals(args, nextSeen))
	}
	var results *ast.FieldList
	if fl.Type != nil {
		results = fl.Type.Results
	}
	return r.bodyReturnedSlots(owner, results, fl.Body, subEnv, nextSeen)
}

func (r recvTypeResolver) targetReturnedSlots(call *ast.CallExpr, tgt localTarget, seen map[string]bool) []localVal {
	if tgt.fn != nil {
		owner := r.fn
		if tgt.closureFn != nil {
			owner = tgt.closureFn
		}
		return r.funcLitReturnedSlots(owner, tgt.fn, tgt.closureEnv, call.Args, seen)
	}
	if tgt.expr == nil {
		return nil
	}
	imp := effectiveImports(r.fn.imports, r.env)
	if tgt.imp != nil {
		imp = *tgt.imp
	}
	synth := &ast.CallExpr{Fun: tgt.expr, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	callees, _ := r.samePkgCallees(synth, imp, tgt.recvType)
	var out []localVal
	for _, callee := range callees {
		out = mergeLocalValSlots(out, r.calleeReturnedSlots(callee, call.Args, seen))
	}
	return out
}

func (r recvTypeResolver) calleeReturnedSlots(callee *checkFuncInfo, args []ast.Expr, seen map[string]bool) []localVal {
	if callee == nil || callee.decl == nil || callee.decl.Body == nil {
		return nil
	}
	nextSeen, ok := cloneSeenWithKey(seen, fmt.Sprintf("fn:%p", callee))
	if !ok {
		return nil
	}
	subEnv := calleeSigEnv(callee)
	if callee.decl.Type != nil {
		bindFieldListVals(subEnv, callee.decl.Type.Params, r.evalSlotArgVals(args, nextSeen))
	}
	var results *ast.FieldList
	if callee.decl.Type != nil {
		results = callee.decl.Type.Results
	}
	return r.bodyReturnedSlots(callee, results, callee.decl.Body, subEnv, nextSeen)
}

func (r recvTypeResolver) bodyReturnedSlots(owner *checkFuncInfo, results *ast.FieldList, body *ast.BlockStmt, sigEnv *localEnv, seen map[string]bool) []localVal {
	rets := collectFuncReturns(body)
	if len(rets) == 0 {
		return nil
	}
	if sigEnv == nil {
		sigEnv = newLocalEnv()
	}
	subRes := recvTypeResolver{pkg: r.pkg, fn: owner, env: sigEnv}
	nResults := len(fieldListParams(results))
	var out []localVal
	for _, ret := range rets {
		out = mergeLocalValSlots(out, subRes.evalReturnStmtSlots(owner, nResults, ret, sigEnv, seen))
	}
	return out
}

func (r recvTypeResolver) evalReturnStmtSlots(owner *checkFuncInfo, nResults int, ret *ast.ReturnStmt, sigEnv *localEnv, seen map[string]bool) []localVal {
	if len(ret.Results) == 0 {
		return nil
	}
	if len(ret.Results) == 1 {
		if nResults > 1 {
			if innerCall, ok := unwrapCallFun(ret.Results[0]).(*ast.CallExpr); ok {
				return r.resolveCallReturnSlotsSeen(innerCall, seen)
			}
		}
		return []localVal{r.returnExprLocalVal(owner, ret.Results[0], sigEnv, seen)}
	}
	row := make([]localVal, len(ret.Results))
	for i, expr := range ret.Results {
		row[i] = r.returnExprLocalVal(owner, expr, sigEnv, seen)
	}
	return row
}

func (r recvTypeResolver) returnExprLocalVal(owner *checkFuncInfo, expr ast.Expr, sigEnv *localEnv, seen map[string]bool) localVal {
	val := localVal{lockAliases: returnExprLockAliases(expr, sigEnv)}
	switch x := unwrapCallFun(expr).(type) {
	case *ast.FuncLit:
		val.targets = []localTarget{{fn: x, closureEnv: sigEnv.clone(), closureFn: owner}}
	case *ast.Ident:
		val.targets = r.returnIdentTargets(owner, x, sigEnv, seen)
		val.fields = sigEnv.lookupStructFields(x.Name)
	case *ast.SelectorExpr:
		if fv, ok := r.lookupSelectorFieldVal(x, func(e ast.Expr) localVal {
			return r.returnExprLocalVal(owner, e, sigEnv, seen)
		}); ok {
			return mergeLocalVal(val, fv)
		}
		if tgt, ok := r.selectorTarget(x, &owner.imports); ok {
			val.targets = []localTarget{tgt}
		}
	case *ast.CallExpr:
		return r.returnCallExprLocalVal(owner, x, sigEnv, seen, val)
	case *ast.SliceExpr:
		val = mergeLocalVal(val, r.returnExprLocalVal(owner, x.X, sigEnv, seen))
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			val = mergeLocalVal(val, r.returnExprLocalVal(owner, x.X, sigEnv, seen))
		}
	case *ast.CompositeLit:
		val = mergeLocalVal(val, r.returnCompositeLitVal(owner, x, sigEnv, seen))
	}
	return val
}

func (r recvTypeResolver) returnCallExprLocalVal(owner *checkFuncInfo, x *ast.CallExpr, sigEnv *localEnv, seen map[string]bool, val localVal) localVal {
	if isCollectionPassthroughCall(x, effectiveImports(owner.imports, sigEnv), func(nm string) bool {
		return sigEnv.isDeclared(nm) || r.pkg.isPkgBuiltinShadowed(owner.dir, owner.imports, nm)
	}) {
		for _, arg := range x.Args {
			val = mergeLocalVal(val, r.returnExprLocalVal(owner, arg, sigEnv, seen))
		}
		return val
	}
	if slots := r.resolveCallReturnSlotsSeen(x, seen); len(slots) > 0 {
		val = mergeLocalVal(val, slots[0])
	}
	return val
}

func (r recvTypeResolver) resolvePkgVarLocalVal(owner *checkFuncInfo, name string, seen map[string]bool) (localVal, bool) {
	pvs := r.pkg.pkgVarsByDir[owner.dir][name]
	if len(pvs) == 0 || seen[name] {
		return localVal{}, false
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	seen[name] = true
	var out localVal
	for _, pv := range pvs {
		pvFn := pkgVarFuncInfo(owner, pv)
		pvRes := recvTypeResolver{pkg: r.pkg, fn: pvFn}
		out = mergeLocalVal(out, pvRes.returnExprLocalVal(pvFn, pv.expr, nil, seen))
	}
	return out, true
}

func (r recvTypeResolver) resolvePkgVarFieldVal(owner *checkFuncInfo, name, fieldPath string, seen map[string]bool) (localVal, bool) {
	v, ok := r.resolvePkgVarLocalVal(owner, name, seen)
	if !ok {
		return localVal{}, false
	}
	return lookupLocalValField(v, fieldPath)
}

func returnExprLockAliases(expr ast.Expr, sigEnv *localEnv) []string {
	raw := lockArgName(expr)
	if raw == "" || isBuiltinBoolOrNil(raw) {
		return nil
	}
	if sigEnv != nil {
		if aliases, ok := sigEnv.lookupLockAliases(raw); ok && len(aliases) > 0 {
			return slices.Clone(aliases)
		}
	}
	return []string{raw}
}

func (r recvTypeResolver) returnCompositeLitVal(owner *checkFuncInfo, lit *ast.CompositeLit, sigEnv *localEnv, seen map[string]bool) localVal {
	var out localVal
	if r.pkg.isCollectionCompositeLit(owner.dir, lit) {
		for _, elt := range lit.Elts {
			out = mergeLocalVal(out, r.returnExprLocalVal(owner, compositeLitEltValue(elt), sigEnv, seen))
		}
	}
	if fields := evalStructLitFields(r.pkg, owner.dir, lit, func(e ast.Expr) localVal {
		return r.returnExprLocalVal(owner, e, sigEnv, seen)
	}); len(fields) > 0 {
		out = mergeLocalVal(out, localVal{fields: fields})
	}
	return out
}

func (r recvTypeResolver) returnIdentTargets(owner *checkFuncInfo, id *ast.Ident, sigEnv *localEnv, seen map[string]bool) []localTarget {
	if isBuiltinBoolOrNil(id.Name) {
		return nil
	}
	if sigEnv != nil {
		if targets, found := sigEnv.lookupBindings(id.Name); found {
			return slices.Clone(targets)
		}
	}
	if r.pkg.hasSamePkgFunc(owner.dir, id.Name) {
		return []localTarget{{expr: id, imp: &owner.imports}}
	}
	return r.resolvePkgVarIterTargets(owner, id.Name, seen)
}

func collectFuncReturns(body *ast.BlockStmt) []*ast.ReturnStmt {
	if body == nil {
		return nil
	}
	var out []*ast.ReturnStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			out = append(out, ret)
			return false
		}
		return true
	})
	return out
}

func calleeSigEnv(fn *checkFuncInfo) *localEnv {
	env := newLocalEnv()
	if fn == nil || fn.decl == nil {
		return env
	}
	seedFieldListTypes(env, fn.decl.Recv)
	if fn.decl.Type != nil {
		seedFieldListTypes(env, fn.decl.Type.Params)
		seedFieldListTypes(env, fn.decl.Type.Results)
	}
	return env
}

func seedFieldListTypes(env *localEnv, fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, f := range fields.List {
		tname := recvTypeFromExpr(f.Type)
		for _, nm := range f.Names {
			if nm.Name == "_" {
				continue
			}
			env.declare(nm.Name, localVal{})
			setEnvVarType(env, nm.Name, tname, true)
		}
	}
}

func isImportedPkgSelector(sel *ast.SelectorExpr, imp importAliases) bool {
	if sel == nil {
		return false
	}
	id, ok := unwrapCallFun(sel.X).(*ast.Ident)
	if !ok {
		return false
	}
	_, isImp := imp.byAlias[id.Name]
	return isImp
}

func rangeYieldFuncLit(s *ast.RangeStmt) *ast.FuncLit {
	var fields []*ast.Field
	if s.Tok == token.DEFINE {
		if id, ok := s.Key.(*ast.Ident); ok && id.Name != "_" {
			fields = append(fields, &ast.Field{Names: []*ast.Ident{id}})
		}
		if id, ok := s.Value.(*ast.Ident); ok && id.Name != "_" {
			fields = append(fields, &ast.Field{Names: []*ast.Ident{id}})
		}
	}
	return &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{List: fields}},
		Body: s.Body,
	}
}

func rangeIterCallAndCaptured(s *ast.RangeStmt, spec *rangeYieldSpec, evalRecv func(ast.Expr) localVal) (*ast.CallExpr, *callArgBindings) {
	yieldFL := rangeYieldFuncLit(s)
	yieldTarget := localTarget{fn: yieldFL, rangeYield: spec}
	synth := &ast.CallExpr{Fun: s.X, Lparen: s.X.Pos(), Args: []ast.Expr{yieldFL}, Rparen: s.X.End()}
	captured := &callArgBindings{args: []localVal{{targets: []localTarget{yieldTarget}}}}
	if sel, ok := unwrapCallFun(s.X).(*ast.SelectorExpr); ok && evalRecv != nil {
		captured.recv = []localVal{evalRecv(sel.X)}
	}
	return synth, captured
}

func assignRangeYieldArgs(env *localEnv, s *ast.RangeStmt, argVals []localVal) {
	if env == nil || s == nil || s.Tok != token.ASSIGN {
		return
	}
	for i, expr := range []ast.Expr{s.Key, s.Value} {
		id, ok := expr.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		var val localVal
		if i < len(argVals) {
			val = argVals[i]
		}
		env.assign(id.Name, val)
		setEnvVarType(env, id.Name, "", false)
	}
}

type localFrame struct {
	declared    map[string]bool
	bindings    map[string][]localTarget
	lockAliases map[string][]string
	tryVars     map[string][]string
	aliasKeys   map[string][]string
	varTypes    map[string]string
}

type localEnv struct {
	frames []localFrame
	caller *localEnv
}

func newLocalFrame() localFrame {
	return localFrame{
		declared:    map[string]bool{},
		bindings:    map[string][]localTarget{},
		lockAliases: map[string][]string{},
		tryVars:     map[string][]string{},
		aliasKeys:   map[string][]string{},
		varTypes:    map[string]string{},
	}
}

func newLocalEnv() *localEnv {
	return &localEnv{frames: []localFrame{newLocalFrame()}}
}

func (e *localEnv) depth() int {
	if e == nil {
		return 0
	}
	return len(e.frames)
}

func (e *localEnv) push() {
	e.frames = append(e.frames, newLocalFrame())
}

func (e *localEnv) pop() {
	if len(e.frames) > 1 {
		e.frames = e.frames[:len(e.frames)-1]
	}
}

func (e *localEnv) clone() *localEnv {
	if e == nil {
		return nil
	}
	return e.cloneTruncated(len(e.frames))
}

func (e *localEnv) cloneTruncated(depth int) *localEnv {
	if e == nil {
		return nil
	}
	n := min(depth, len(e.frames))
	frames := make([]localFrame, n)
	for i := range n {
		frames[i] = cloneLocalFrame(e.frames[i])
	}
	var caller *localEnv
	if e.caller != nil {
		caller = e.caller.clone()
	}
	return &localEnv{frames: frames, caller: caller}
}

func (e *localEnv) ancestor(hop int) *localEnv {
	cur := e
	for range hop {
		if cur == nil {
			return nil
		}
		cur = cur.caller
	}
	return cur
}

func (e *localEnv) setAncestor(hop int, updated *localEnv) {
	if e == nil || hop <= 0 {
		return
	}
	cur := e
	for range hop - 1 {
		if cur == nil {
			return
		}
		cur = cur.caller
	}
	if cur != nil {
		cur.caller = updated
	}
}

func cloneLocalFrame(src localFrame) localFrame {
	dst := newLocalFrame()
	for k, v := range src.declared {
		dst.declared[k] = v
	}
	for k, v := range src.bindings {
		dst.bindings[k] = slices.Clone(v)
	}
	for k, v := range src.lockAliases {
		dst.lockAliases[k] = slices.Clone(v)
	}
	for k, v := range src.tryVars {
		dst.tryVars[k] = slices.Clone(v)
	}
	for k, v := range src.aliasKeys {
		dst.aliasKeys[k] = slices.Clone(v)
	}
	for k, v := range src.varTypes {
		dst.varTypes[k] = v
	}
	return dst
}

func (e *localEnv) frameIdxForAssign(name string) int {
	for i := len(e.frames) - 1; i > 0; i-- {
		if e.frames[i].declared[name] {
			return i
		}
	}
	return 0
}

func (e *localEnv) frameForAssign(name string) *localFrame {
	return &e.frames[e.frameIdxForAssign(name)]
}

func (e *localEnv) declare(name string, val localVal) {
	if name == "" || name == "_" {
		return
	}
	f := &e.frames[len(e.frames)-1]
	f.declared[name] = true
	setFrameBinding(f, name, val)
}

func (e *localEnv) assign(name string, val localVal) {
	if name == "" || name == "_" {
		return
	}
	fi := e.frameIdxForAssign(name)
	setFrameBinding(&e.frames[fi], name, val)
	e.propagatePtrDeref(fi, name, val)
}

func (e *localEnv) mergeAssign(name string, val localVal) {
	if e == nil || name == "" || name == "_" {
		return
	}
	fi := e.frameIdxForAssign(name)
	f := &e.frames[fi]
	cur := readFrameBinding(f, name)
	setFrameBinding(f, name, mergeLocalVal(cur, val))
	e.propagateToAliases(fi, name, val)
}

func (e *localEnv) assignField(root, fieldPath string, val localVal) {
	if e == nil || root == "" || root == "_" || fieldPath == "" {
		return
	}
	fi := e.frameIdxForAssign(root)
	f := &e.frames[fi]
	key := root + "." + fieldPath
	setFrameBinding(f, key, val)
	e.propagatePtrField(fi, root, fieldPath, val)
	e.propagatePtrDeref(fi, key, val)
}

func (e *localEnv) mergeField(root, fieldPath string, val localVal) {
	if e == nil || root == "" || root == "_" || fieldPath == "" {
		return
	}
	fi := e.frameIdxForAssign(root)
	f := &e.frames[fi]
	key := root + "." + fieldPath
	cur := readFrameBinding(f, key)
	setFrameBinding(f, key, mergeLocalVal(cur, val))
	e.propagateToAliases(fi, key, val)
	e.propagateToAliases(fi, root, localVal{fields: map[string]localVal{fieldPath: clearLocalValAliasKeys(val)}})
	e.propagatePtrField(fi, root, fieldPath, val)
}

func assignLHSBinding(env *localEnv, res recvTypeResolver, lhs ast.Expr, val localVal, typ string, isDef bool) {
	if env == nil || lhs == nil {
		return
	}
	switch x := lhs.(type) {
	case *ast.ParenExpr:
		assignLHSBinding(env, res, x.X, val, typ, isDef)
	case *ast.Ident:
		if x.Name == "_" {
			return
		}
		if isDef {
			env.declare(x.Name, val)
		} else {
			env.assign(x.Name, val)
		}
		setEnvVarType(env, x.Name, typ, isDef)
	case *ast.SelectorExpr:
		if root, fieldPath, indexed, ok := selectorFieldPath(x); ok && root != "_" {
			if indexed {
				mergeSelectorFieldBinding(env, res, root, fieldPath, val)
				return
			}
			env.assignField(root, fieldPath, val)
		}
	case *ast.IndexExpr:
		assignIndexedLHSBinding(env, res, x, val)
	case *ast.StarExpr:
		assignDerefLHSBinding(env, res, x.X, val)
	}
}

func assignDerefLHSBinding(env *localEnv, res recvTypeResolver, base ast.Expr, val localVal) {
	if env == nil || base == nil {
		return
	}
	switch x := unwrapCallFun(base).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return
		}
		fi := env.frameIdxForAssign(x.Name)
		cur := readFrameBinding(&env.frames[fi], x.Name)
		setFrameBinding(&env.frames[fi], x.Name, mergeLocalVal(cur, clearLocalValAliasKeys(val)))
		env.propagatePtrDeref(fi, x.Name, val)
	case *ast.SelectorExpr:
		if root, fieldPath, _, ok := selectorFieldPath(x); ok && root != "_" {
			fi := env.frameIdxForAssign(root)
			key := root + "." + fieldPath
			cur := readFrameBinding(&env.frames[fi], key)
			setFrameBinding(&env.frames[fi], key, mergeLocalVal(cur, clearLocalValAliasKeys(val)))
			env.propagatePtrDeref(fi, key, val)
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			assignLHSBinding(env, res, x.X, val, "", false)
		}
	case *ast.StarExpr:
		assignDerefLHSBinding(env, res, x.X, val)
	}
}

func mergeSelectorFieldBinding(env *localEnv, res recvTypeResolver, root, fieldPath string, val localVal) {
	if !env.isDeclared(root) && res.pkg != nil && res.fn != nil {
		if pkgVal, found := res.resolvePkgVarFieldVal(res.fn, root, fieldPath, nil); found {
			val = mergeLocalVal(pkgVal, val)
		}
	}
	env.mergeField(root, fieldPath, val)
}

func assignIndexedLHSBinding(env *localEnv, res recvTypeResolver, idx *ast.IndexExpr, val localVal) {
	mergeCollectionTarget(env, res, idx.X, val)
}

func mergeCollectionTarget(env *localEnv, res recvTypeResolver, dst ast.Expr, val localVal) {
	if env == nil || dst == nil {
		return
	}
	switch base := unwrapCopyDst(dst).(type) {
	case *ast.Ident:
		if base.Name == "_" {
			return
		}
		if !env.isDeclared(base.Name) && res.pkg != nil && res.fn != nil {
			if pv, ok := res.resolvePkgVarLocalVal(res.fn, base.Name, nil); ok {
				val = mergeLocalVal(pv, val)
			}
		}
		env.mergeAssign(base.Name, val)
	case *ast.SelectorExpr:
		if root, fieldPath, _, ok := selectorFieldPath(base); ok && root != "_" {
			mergeSelectorFieldBinding(env, res, root, fieldPath, val)
		}
	}
}

func unwrapCopyDst(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.SliceExpr:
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

func evalCollectionArgVal(env *localEnv, res recvTypeResolver, arg ast.Expr, evalRHS func(ast.Expr) localVal) localVal {
	if id, ok := unwrapCopyDst(arg).(*ast.Ident); ok && !env.isDeclared(id.Name) && res.pkg != nil && res.fn != nil {
		if pv, ok := res.resolvePkgVarLocalVal(res.fn, id.Name, nil); ok {
			return pv
		}
	}
	if evalRHS != nil {
		return evalRHS(arg)
	}
	return localVal{}
}

func evalCopySrcVal(env *localEnv, res recvTypeResolver, src ast.Expr, evalRHS func(ast.Expr) localVal, captured *callArgBindings) localVal {
	if captured != nil && len(captured.args) >= 2 {
		return evalCollectionArgVal(env, res, src, func(ast.Expr) localVal { return captured.args[1] })
	}
	return evalCollectionArgVal(env, res, src, evalRHS)
}

func applyCollectionCopyCall(env *localEnv, res recvTypeResolver, call *ast.CallExpr, evalRHS func(ast.Expr) localVal, captured *callArgBindings) bool {
	if env == nil || call == nil || len(call.Args) != 2 || res.fn == nil {
		return false
	}
	imp := effectiveImports(res.fn.imports, env)
	if !isBuiltinCall(call, "copy", res.isBuiltinShadowed) && !isStdlibCall(call, imp, "maps", "Copy") {
		return false
	}
	srcVal := evalCopySrcVal(env, res, call.Args[1], evalRHS, captured)
	mergeCollectionTarget(env, res, call.Args[0], srcVal)
	return true
}

func isBuiltinCall(call *ast.CallExpr, name string, isShadowed func(string) bool) bool {
	if call == nil {
		return false
	}
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	return isShadowed == nil || !isShadowed(name)
}

func isStdlibCall(call *ast.CallExpr, imp importAliases, pkgPath string, names ...string) bool {
	if call == nil {
		return false
	}
	sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr)
	if !ok || !slices.Contains(names, sel.Sel.Name) {
		return false
	}
	id, ok := unwrapCallFun(sel.X).(*ast.Ident)
	return ok && imp.byAlias[id.Name] == pkgPath
}

func isCollectionPassthroughCall(call *ast.CallExpr, imp importAliases, isShadowed func(string) bool) bool {
	if isBuiltinCall(call, "append", isShadowed) {
		return true
	}
	return isStdlibCall(call, imp, "slices", "Clone", "Concat", "Clip", "Grow") ||
		isStdlibCall(call, imp, "maps", "Clone")
}

func isFreshCollectionCloneCall(call *ast.CallExpr, imp importAliases) bool {
	return isStdlibCall(call, imp, "slices", "Clone", "Concat") ||
		isStdlibCall(call, imp, "maps", "Clone")
}

func (e *localEnv) declareType(name, typ string) {
	if e == nil || name == "" || name == "_" {
		return
	}
	f := &e.frames[len(e.frames)-1]
	f.declared[name] = true
	f.varTypes[name] = typ
}

func (e *localEnv) assignType(name, typ string) {
	if e == nil || name == "" || name == "_" {
		return
	}
	f := e.frameForAssign(name)
	f.varTypes[name] = typ
}

func setEnvVarType(env *localEnv, name, typ string, isDef bool) {
	if env == nil {
		return
	}
	if isDef {
		env.declareType(name, typ)
		return
	}
	env.assignType(name, typ)
}

func (e *localEnv) lookupVarType(name string) (string, bool) {
	if e == nil {
		return "", false
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		if t, ok := e.frames[i].varTypes[name]; ok {
			return t, true
		}
		if e.frames[i].declared[name] {
			return "", true
		}
	}
	return "", false
}

func (e *localEnv) isDeclared(name string) bool {
	if e == nil {
		return false
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		if e.frames[i].declared[name] {
			return true
		}
	}
	return false
}

func setFrameBinding(f *localFrame, name string, val localVal) {
	clearFrameFieldPrefix(f, name+".")
	writeSingleFrameBinding(f, name, val)
	writeFrameFieldBindings(f, name, val.fields, 0)
}

func writeSingleFrameBinding(f *localFrame, name string, val localVal) {
	delete(f.tryVars, name)
	if len(val.tryLocks) > 0 {
		f.tryVars[name] = slices.Clone(val.tryLocks)
	}
	delete(f.lockAliases, name)
	if len(val.lockAliases) > 0 && !(len(val.lockAliases) == 1 && val.lockAliases[0] == name) {
		f.lockAliases[name] = slices.Clone(val.lockAliases)
	}
	delete(f.aliasKeys, name)
	if len(val.aliasKeys) > 0 {
		f.aliasKeys[name] = slices.Clone(val.aliasKeys)
	}
	if len(val.targets) > 0 {
		f.bindings[name] = slices.Clone(val.targets)
		return
	}
	f.bindings[name] = []localTarget{{unknown: true}}
}

func clearFrameFieldPrefix(f *localFrame, prefix string) {
	deleteMapPrefix(f.bindings, prefix)
	deleteMapPrefix(f.lockAliases, prefix)
	deleteMapPrefix(f.tryVars, prefix)
	deleteMapPrefix(f.aliasKeys, prefix)
}

func deleteMapPrefix[V any](m map[string]V, prefix string) {
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			delete(m, k)
		}
	}
}

func writeFrameFieldBindings(f *localFrame, base string, fields map[string]localVal, depth int) {
	if len(fields) == 0 || depth >= 6 {
		return
	}
	for fieldPath, fv := range fields {
		if fieldPath == "" {
			continue
		}
		key := base + "." + fieldPath
		writeSingleFrameBinding(f, key, fv)
		writeFrameFieldBindings(f, key, fv.fields, depth+1)
	}
}

func readFrameBinding(f *localFrame, key string) localVal {
	return localVal{
		targets:     slices.Clone(f.bindings[key]),
		lockAliases: slices.Clone(f.lockAliases[key]),
		tryLocks:    slices.Clone(f.tryVars[key]),
		aliasKeys:   slices.Clone(f.aliasKeys[key]),
		fields:      collectFrameStructFields(nil, -1, f, key+"."),
	}
}

func collectFrameStructFields(e *localEnv, frameIdx int, f *localFrame, prefix string) map[string]localVal {
	var fields map[string]localVal
	addKey := func(k string) {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok || rest == "" {
			return
		}
		if fields == nil {
			fields = map[string]localVal{}
		}
		if _, seen := fields[rest]; seen {
			return
		}
		ak := slices.Clone(f.aliasKeys[k])
		if e != nil && frameIdx >= 0 {
			ak = appendUniqueString(ak, e.ownAliasKey(frameIdx, k))
		}
		fields[rest] = localVal{
			targets:     slices.Clone(f.bindings[k]),
			lockAliases: slices.Clone(f.lockAliases[k]),
			tryLocks:    slices.Clone(f.tryVars[k]),
			aliasKeys:   ak,
		}
	}
	for k := range f.bindings {
		addKey(k)
	}
	for k := range f.lockAliases {
		addKey(k)
	}
	for k := range f.tryVars {
		addKey(k)
	}
	for k := range f.aliasKeys {
		addKey(k)
	}
	return fields
}

func (e *localEnv) lookupStructFields(root string) map[string]localVal {
	if e == nil || root == "" {
		return nil
	}
	prefix := root + "."
	for i := len(e.frames) - 1; i >= 0; i-- {
		fields := collectFrameStructFields(e, i, &e.frames[i], prefix)
		if len(fields) > 0 || e.frames[i].declared[root] {
			return fields
		}
	}
	return nil
}

func (e *localEnv) lookupFieldVal(root, fieldPath string) (localVal, bool) {
	if e == nil || root == "" || fieldPath == "" {
		return localVal{}, false
	}
	key := root + "." + fieldPath
	for i := len(e.frames) - 1; i >= 0; i-- {
		f := &e.frames[i]
		_, hasBind := f.bindings[key]
		_, hasLock := f.lockAliases[key]
		_, hasTry := f.tryVars[key]
		_, hasAlias := f.aliasKeys[key]
		sub := collectFrameStructFields(e, i, f, key+".")
		if hasBind || hasLock || hasTry || hasAlias || len(sub) > 0 {
			ak := appendUniqueString(slices.Clone(f.aliasKeys[key]), e.ownAliasKey(i, key))
			return localVal{
				targets:     slices.Clone(f.bindings[key]),
				lockAliases: slices.Clone(f.lockAliases[key]),
				tryLocks:    slices.Clone(f.tryVars[key]),
				aliasKeys:   ak,
				fields:      sub,
			}, true
		}
		if f.declared[root] {
			return localVal{}, false
		}
	}
	return localVal{}, false
}

func appendUniqueString(dst []string, s string) []string {
	if s == "" || slices.Contains(dst, s) {
		return dst
	}
	return append(dst, s)
}

func (e *localEnv) ownAliasKey(fi int, key string) string {
	root := key
	if dot := strings.IndexByte(key, '.'); dot >= 0 {
		root = key[:dot]
	}
	if !e.frames[fi].declared[root] {
		return "pkg:" + key
	}
	return strconv.Itoa(fi) + ":" + key
}

func (e *localEnv) lookupDeclaredAliasKeys(name string) ([]string, bool) {
	if e == nil || name == "" || name == "_" {
		return nil, false
	}
	root := name
	if dot := strings.IndexByte(name, '.'); dot >= 0 {
		root = name[:dot]
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		f := &e.frames[i]
		if f.declared[root] {
			ak := appendUniqueString(slices.Clone(f.aliasKeys[name]), e.ownAliasKey(i, name))
			return ak, true
		}
	}
	return nil, false
}

func (r recvTypeResolver) lookupIdentAliasKeys(name string) []string {
	if ak, ok := r.env.lookupDeclaredAliasKeys(name); ok {
		return ak
	}
	if r.pkg != nil && r.fn != nil && len(r.pkg.pkgVarsByDir[r.fn.dir][name]) > 0 {
		return []string{"pkg:" + name}
	}
	return nil
}

func (r recvTypeResolver) attachPtrAliasKeys(expr ast.Expr, val localVal) localVal {
	var target string
	switch x := unwrapCallFun(expr).(type) {
	case *ast.Ident:
		target = x.Name
	case *ast.SelectorExpr:
		if root, fieldPath, _, ok := selectorFieldPath(x); ok {
			target = root + "." + fieldPath
		}
	}
	if target == "" || target == "_" {
		return val
	}
	for _, ak := range r.lookupIdentAliasKeys(target) {
		if strings.HasPrefix(ak, "ptr:") {
			val.aliasKeys = appendUniqueString(val.aliasKeys, ak)
			continue
		}
		val.aliasKeys = appendUniqueString(val.aliasKeys, "ptr:"+ak)
	}
	return val
}

func (e *localEnv) aliasKeySet(fi int, key string, ptrOnly bool) map[string]bool {
	keys := map[string]bool{}
	own := e.ownAliasKey(fi, key)
	if ptrOnly {
		keys["ptr:"+own] = true
	} else {
		keys[own] = true
	}
	for _, ak := range e.frames[fi].aliasKeys[key] {
		if ptrOnly == strings.HasPrefix(ak, "ptr:") {
			keys[ak] = true
		}
	}
	return keys
}

func (e *localEnv) frameMatchingAliasKeys(fi int, keys map[string]bool, ptrOnly, allowFields bool) []string {
	f := &e.frames[fi]
	seen := map[string]bool{}
	var out []string
	check := func(k string) {
		if seen[k] || (!allowFields && strings.Contains(k, ".")) {
			return
		}
		seen[k] = true
		own := e.ownAliasKey(fi, k)
		if ptrOnly {
			own = "ptr:" + own
		}
		if keys[own] || slices.ContainsFunc(f.aliasKeys[k], func(ak string) bool { return keys[ak] }) {
			out = append(out, k)
		}
	}
	for k := range f.declared {
		check(k)
	}
	for k := range f.bindings {
		check(k)
	}
	for k := range f.aliasKeys {
		check(k)
	}
	return out
}

func (e *localEnv) propagateToAliases(fi int, key string, val localVal) {
	e.propagateMatchingAliases(fi, key, val, false, "pkg:")
}

func (e *localEnv) propagatePtrDeref(fi int, key string, val localVal) {
	e.propagateMatchingAliases(fi, key, val, true, "ptr:pkg:")
}

func (e *localEnv) propagateMatchingAliases(fi int, key string, val localVal, ptrOnly bool, pkgPrefix string) {
	keys := e.aliasKeySet(fi, key, ptrOnly)
	prop := clearLocalValAliasKeys(val)
	for j := range e.frames {
		for _, k := range e.frameMatchingAliasKeys(j, keys, ptrOnly, true) {
			if j == fi && k == key {
				continue
			}
			cur := readFrameBinding(&e.frames[j], k)
			setFrameBinding(&e.frames[j], k, mergeLocalVal(cur, prop))
		}
	}
	for ak := range keys {
		pkgKey, ok := strings.CutPrefix(ak, pkgPrefix)
		if !ok || pkgKey == "" || (fi == 0 && pkgKey == key) {
			continue
		}
		if _, exists := e.frames[0].bindings[pkgKey]; exists {
			continue
		}
		cur := readFrameBinding(&e.frames[0], pkgKey)
		setFrameBinding(&e.frames[0], pkgKey, mergeLocalVal(cur, prop))
	}
}

func (e *localEnv) propagatePtrField(fi int, root, fieldPath string, val localVal) {
	keys := e.aliasKeySet(fi, root, true)
	prop := clearLocalValAliasKeys(val)
	for j := range e.frames {
		for _, otherRoot := range e.frameMatchingAliasKeys(j, keys, true, false) {
			if j == fi && otherRoot == root {
				continue
			}
			dstKey := otherRoot + "." + fieldPath
			cur := readFrameBinding(&e.frames[j], dstKey)
			setFrameBinding(&e.frames[j], dstKey, mergeLocalVal(cur, prop))
		}
	}
	for ak := range keys {
		pkgRoot, ok := strings.CutPrefix(ak, "ptr:pkg:")
		if !ok || pkgRoot == "" || (fi == 0 && pkgRoot == root) {
			continue
		}
		dstKey := pkgRoot + "." + fieldPath
		cur := readFrameBinding(&e.frames[0], dstKey)
		setFrameBinding(&e.frames[0], dstKey, mergeLocalVal(cur, prop))
	}
}

func (e *localEnv) lookupBindings(name string) ([]localTarget, bool) {
	if e == nil {
		return nil, false
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		if t, ok := e.frames[i].bindings[name]; ok {
			return t, true
		}
		if e.frames[i].declared[name] {
			return nil, false
		}
	}
	return nil, false
}

func (e *localEnv) lookupLockAliases(name string) ([]string, bool) {
	if e == nil {
		return nil, false
	}
	root := name
	if dot := strings.IndexByte(name, '.'); dot >= 0 {
		root = name[:dot]
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		if a, ok := e.frames[i].lockAliases[name]; ok {
			return a, true
		}
		if e.frames[i].declared[root] {
			return nil, false
		}
	}
	return nil, false
}

func (e *localEnv) lookupTryVar(name string) []string {
	if e == nil {
		return nil
	}
	for i := len(e.frames) - 1; i >= 0; i-- {
		if v, ok := e.frames[i].tryVars[name]; ok {
			return v
		}
		if e.frames[i].declared[name] {
			return nil
		}
	}
	return nil
}

func sameTarget(a, b localTarget) bool {
	if a.unknown || b.unknown {
		return a.unknown && b.unknown
	}
	if a.fn != nil || b.fn != nil {
		return sameFuncLitTarget(a, b)
	}
	if len(a.lockOps) > 0 || len(b.lockOps) > 0 {
		return a.isUnlock == b.isUnlock && a.isRead == b.isRead && slices.Equal(a.lockOps, b.lockOps)
	}
	if a.expr == nil || b.expr == nil {
		return a.expr == b.expr
	}
	if a.recvType != b.recvType || a.isMethodExpr != b.isMethodExpr {
		return false
	}
	if a.imp != b.imp && localTargetKey(a) != localTargetKey(b) {
		return false
	}
	return a.expr == b.expr || sameCallableExpr(a.expr, b.expr)
}

func sameFuncLitTarget(a, b localTarget) bool {
	if a.fn != b.fn || a.closureHop != b.closureHop {
		return false
	}
	return envMemoKey(a.closureEnv) == envMemoKey(b.closureEnv)
}

func sameCallableExpr(a, b ast.Expr) bool {
	a, b = unwrapCallFun(a), unwrapCallFun(b)
	switch x := a.(type) {
	case *ast.Ident:
		y, ok := b.(*ast.Ident)
		return ok && x.Name == y.Name
	case *ast.SelectorExpr:
		y, ok := b.(*ast.SelectorExpr)
		return ok && x.Sel.Name == y.Sel.Name && sameCallableExpr(x.X, y.X)
	}
	return false
}

func appendUnique[T any](dst, src []T, eq func(T, T) bool) ([]T, bool) {
	changed := false
	for _, item := range src {
		if !slices.ContainsFunc(dst, func(existing T) bool { return eq(existing, item) }) {
			dst = append(dst, item)
			changed = true
		}
	}
	return dst, changed
}

func mergeSetMap[T any](dst, src map[string][]T, unknown T, eq func(T, T) bool) bool {
	changed := false
	for name, srcVals := range src {
		dstVals, ok := dst[name]
		if !ok {
			merged, _ := appendUnique([]T{unknown}, srcVals, eq)
			dst[name] = merged
			changed = true
			continue
		}
		if merged, added := appendUnique(dstVals, srcVals, eq); added {
			dst[name] = merged
			changed = true
		}
	}
	for name, dstVals := range dst {
		if _, ok := src[name]; ok {
			continue
		}
		if merged, added := appendUnique(dstVals, []T{unknown}, eq); added {
			dst[name] = merged
			changed = true
		}
	}
	return changed
}

func mergeLocalEnvs(envs []*localEnv) *localEnv {
	if len(envs) == 0 {
		return nil
	}
	out := envs[0].clone()
	for _, other := range envs[1:] {
		mergeEnvInto(out, other)
	}
	return out
}

func mergeEnvInto(dst, src *localEnv) bool {
	if dst == nil || src == nil {
		return false
	}
	changed := false
	n := min(len(dst.frames), len(src.frames))
	for i := range n {
		if mergeFrameInto(&dst.frames[i], &src.frames[i]) {
			changed = true
		}
	}
	if dst.caller != nil && src.caller != nil && mergeEnvInto(dst.caller, src.caller) {
		changed = true
	}
	return changed
}

func mergeFrameInto(dst, src *localFrame) bool {
	changed := mergeSetMap(dst.bindings, src.bindings, localTarget{unknown: true}, sameTarget)
	if mergeSetMap(dst.lockAliases, src.lockAliases, "", func(a, b string) bool { return a == b }) {
		changed = true
	}
	if mergeStringSetMap(dst.aliasKeys, src.aliasKeys) {
		changed = true
	}
	if mergeVarTypesMap(dst.varTypes, src.varTypes) {
		changed = true
	}
	for name, locks := range dst.tryVars {
		if !slices.Equal(src.tryVars[name], locks) {
			delete(dst.tryVars, name)
			changed = true
		}
	}
	return changed
}

func mergeStringSetMap(dst, src map[string][]string) bool {
	changed := false
	for k, vals := range src {
		cur := dst[k]
		for _, v := range vals {
			if !slices.Contains(cur, v) {
				cur = append(cur, v)
				changed = true
			}
		}
		if len(cur) > 0 {
			dst[k] = cur
		}
	}
	return changed
}

func mergeVarTypesMap(dst, src map[string]string) bool {
	changed := false
	for name, srcType := range src {
		dstType, ok := dst[name]
		if !ok {
			dst[name] = ""
			changed = true
			continue
		}
		if dstType != "" && dstType != srcType {
			dst[name] = ""
			changed = true
		}
	}
	for name, dstType := range dst {
		if _, ok := src[name]; !ok && dstType != "" {
			dst[name] = ""
			changed = true
		}
	}
	return changed
}

func mergeIfElseEnv(thenEnv, elseEnv *localEnv, thenStops, elseStops bool) *localEnv {
	switch {
	case thenStops && !elseStops:
		return elseEnv
	case elseStops && !thenStops:
		return thenEnv
	case !thenStops && !elseStops:
		return mergeLocalEnvs([]*localEnv{thenEnv, elseEnv})
	}
	return elseEnv
}

type branchTarget struct {
	label        string
	isLoop       bool
	envDepth     int
	breakHeld    map[string]int
	breakEnv     *localEnv
	breakEnvGrew bool
	continueHeld map[string]int
	continueEnv  *localEnv
	fallHeld     map[string]int
	fallDef      *deferStack
	fallEnv      *localEnv
	hasBreak     bool
	hasContinue  bool
	hasFall      bool
}

type deferredCall struct {
	call      *ast.CallExpr
	targets   []localTarget
	boundRecv string
	imp       importAliases
	args      *callArgBindings
	lockOps   []string
	lockOp    string
	unlock    bool
	isRead    bool
	maybe     bool
}

type deferStack struct {
	items []deferredCall
}

func (d *deferStack) clone() *deferStack {
	if d == nil || len(d.items) == 0 {
		return &deferStack{}
	}
	return &deferStack{items: slices.Clone(d.items)}
}

func (d *deferStack) replace(src *deferStack) {
	if src == nil {
		d.items = nil
		return
	}
	d.items = slices.Clone(src.items)
}

func (d *deferStack) appendMaybe(src *deferStack, baseLen int) {
	if src == nil || len(src.items) <= baseLen {
		return
	}
	for _, item := range src.items[baseLen:] {
		item.maybe = true
		d.items = append(d.items, item)
	}
}

func (w *lockWalker) ensureEnv() {
	if w.env == nil {
		w.env = newLocalEnv()
	}
}

func (w *lockWalker) pushEnv() {
	w.ensureEnv()
	w.env.push()
}

func (w *lockWalker) popEnv() {
	if w.env != nil {
		w.env.pop()
	}
}

func (w *lockWalker) pushTarget(label string, isLoop bool) *branchTarget {
	w.ensureEnv()
	t := &branchTarget{
		label:        label,
		isLoop:       isLoop,
		envDepth:     w.env.depth(),
		breakHeld:    map[string]int{},
		continueHeld: map[string]int{},
		fallHeld:     map[string]int{},
	}
	w.targets = append(w.targets, t)
	return t
}

func (w *lockWalker) popTarget() {
	if len(w.targets) > 0 {
		w.targets = w.targets[:len(w.targets)-1]
	}
}

func (w *lockWalker) recordBranch(s *ast.BranchStmt, held map[string]int, defers *deferStack) {
	if s.Tok == token.FALLTHROUGH {
		if t := w.findBranchTarget(token.FALLTHROUGH, ""); t != nil {
			t.hasFall = true
			mergeLockMap(t.fallHeld, held)
			t.fallDef = defers.clone()
			t.fallEnv = mergeOptionalEnv(t.fallEnv, w.env.cloneTruncated(t.envDepth))
		}
		return
	}
	if s.Tok == token.GOTO {
		if s.Label != nil {
			w.recordLockGoto(s.Label.Name, held, defers)
		}
		return
	}
	if s.Tok != token.BREAK && s.Tok != token.CONTINUE {
		return
	}
	lbl := ""
	if s.Label != nil {
		lbl = s.Label.Name
	}
	t := w.findBranchTarget(s.Tok, lbl)
	if t == nil {
		return
	}
	snap := w.env.cloneTruncated(t.envDepth)
	if s.Tok == token.BREAK {
		t.hasBreak = true
		mergeLockMap(t.breakHeld, held)
		if t.breakEnv == nil {
			t.breakEnv = snap
			t.breakEnvGrew = true
		} else if mergeEnvInto(t.breakEnv, snap) {
			t.breakEnvGrew = true
		}
		return
	}
	t.hasContinue = true
	mergeLockMap(t.continueHeld, held)
	t.continueEnv = mergeOptionalEnv(t.continueEnv, snap)
}

func (w *lockWalker) recordLockGoto(label string, held map[string]int, defers *deferStack) {
	if w.gotoLabels == nil {
		w.gotoLabels = map[string]*lockGotoState{}
	}
	st, ok := w.gotoLabels[label]
	grew := !ok
	if !ok {
		st = &lockGotoState{held: map[string]int{}}
		w.gotoLabels[label] = st
	}
	prevSum := lockMapSum(st.held)
	mergeLockMap(st.held, held)
	if lockMapSum(st.held) != prevSum {
		grew = true
	}
	if len(st.envs) == 0 {
		st.envs = []*localEnv{w.env.clone()}
		grew = true
	} else if mergeEnvInto(st.envs[0], w.env) {
		grew = true
	}
	if len(st.defs) == 0 {
		st.defs = []*deferStack{defers.clone()}
	} else {
		st.defs[0].appendMaybe(defers, 0)
	}
	if w.visitedLabels[label] && grew {
		w.hasBackGoto = true
	}
}

func (w *lockWalker) addLockNonConvergenceViolation(pos token.Pos, detail string) {
	if w.fn == nil || w.pkg == nil || w.pkg.fset == nil {
		return
	}
	line := w.pkg.fset.Position(pos).Line
	msg := fmt.Sprintf("%s:%d: %s", w.fn.file, line, detail)
	if !slices.Contains(w.violations, msg) {
		w.violations = append(w.violations, msg)
	}
}

func mergeOptionalEnv(dst, src *localEnv) *localEnv {
	if src == nil {
		return dst
	}
	if dst == nil {
		return src
	}
	mergeEnvInto(dst, src)
	return dst
}

func (w *lockWalker) findBranchTarget(tok token.Token, label string) *branchTarget {
	for i := len(w.targets) - 1; i >= 0; i-- {
		t := w.targets[i]
		if tok == token.CONTINUE && !t.isLoop {
			continue
		}
		if tok == token.FALLTHROUGH && t.isLoop {
			continue
		}
		if label == "" || t.label == label {
			return t
		}
	}
	return nil
}

func (w *lockWalker) walkFuncExitLocks(body *ast.BlockStmt, held map[string]int, stack map[*checkFuncInfo]bool) map[string]int {
	w.ensureEnv()
	baseDepth := w.env.depth()
	w.pushEnv()
	prevRet, prevRetEnv, prevRetDepth := w.returnHeld, w.returnEnv, w.returnEnvDepth
	prevTargets := w.targets
	prevGotos, prevVisited, prevBack := w.gotoLabels, w.visitedLabels, w.hasBackGoto
	entryEnv := w.env.clone()
	w.gotoLabels, w.visitedLabels, w.hasBackGoto = nil, nil, false
	after, subDef, ret, exited := w.runLockBodyPass(body, held, baseDepth, stack)
	for range maxCheckFixpointPasses {
		if !w.hasBackGoto {
			break
		}
		w.visitedLabels, w.hasBackGoto = nil, false
		w.env = entryEnv.clone()
		after, subDef, ret, exited = w.runLockBodyPass(body, held, baseDepth, stack)
	}
	if w.hasBackGoto {
		w.addLockNonConvergenceViolation(body.Pos(), "lock goto analysis did not converge")
	}
	fallsThrough := !exited
	exit := cloneLockMap(ret)
	if fallsThrough {
		afterDef := w.runDefersAtExit(after, subDef, stack)
		mergeLockMap(exit, afterDef)
	}
	retEnv := w.returnEnv
	w.returnHeld, w.returnEnv, w.returnEnvDepth = prevRet, prevRetEnv, prevRetDepth
	w.targets = prevTargets
	w.gotoLabels, w.visitedLabels, w.hasBackGoto = prevGotos, prevVisited, prevBack
	w.env = finalizeExitEnv(w.env, retEnv, baseDepth, fallsThrough)
	return exit
}

func (w *lockWalker) runLockBodyPass(body *ast.BlockStmt, held map[string]int, baseDepth int, stack map[*checkFuncInfo]bool) (map[string]int, *deferStack, map[string]int, bool) {
	ret := map[string]int{}
	w.returnHeld, w.returnEnv, w.returnEnvDepth = ret, nil, baseDepth
	w.targets = nil
	subDef := &deferStack{}
	after, exited := w.walkBlockStmtsExited(body, held, subDef, stack)
	return after, subDef, ret, exited
}

func finalizeExitEnv(cur, retEnv *localEnv, baseDepth int, fallsThrough bool) *localEnv {
	fallEnv := cur.cloneTruncated(baseDepth)
	if fallsThrough {
		return mergeOptionalEnv(fallEnv, retEnv)
	}
	if retEnv != nil {
		return retEnv
	}
	return fallEnv
}

func (w *lockWalker) recordReturnLocks(held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	savedEnv := w.env.clone()
	afterDef := w.runDefersAtExit(held, defers, stack)
	if w.returnHeld != nil {
		mergeLockMap(w.returnHeld, afterDef)
	}
	if w.env != nil && w.returnEnvDepth > 0 {
		w.returnEnv = mergeOptionalEnv(w.returnEnv, w.env.cloneTruncated(w.returnEnvDepth))
	}
	w.env = savedEnv
}

func (w *lockWalker) recordPanicLocks(held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	savedEnv := w.env.clone()
	afterDef := w.runDefersAtExit(held, defers, stack)
	if w.returnHeld != nil && w.deferStackHasRecover(defers) {
		mergeLockMap(w.returnHeld, afterDef)
		if w.env != nil && w.returnEnvDepth > 0 {
			w.returnEnv = mergeOptionalEnv(w.returnEnv, w.env.cloneTruncated(w.returnEnvDepth))
		}
	}
	w.env = savedEnv
}

func (w *lockWalker) deferStackHasRecover(defers *deferStack) bool {
	if defers == nil {
		return false
	}
	r := w.recvResolver()
	for _, dc := range defers.items {
		if r.deferredCallMayRecover(dc.call, dc.imp, dc.boundRecv, dc.targets, nil) {
			return true
		}
	}
	return false
}

func isPanicCall(e ast.Expr) bool {
	call, ok := unwrapCallFun(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	return ok && id.Name == "panic"
}

func nodeContainsRecover(node ast.Node, shadowed bool) bool {
	if node == nil || shadowed {
		return false
	}
	switch x := node.(type) {
	case *ast.FuncDecl:
		return nodeContainsRecover(x.Body, funcDeclShadowsIdent(x, "recover"))
	case *ast.FuncLit:
		return nodeContainsRecover(x.Body, funcTypeShadowsIdent(x.Type, "recover"))
	case *ast.BlockStmt:
		return stmtsContainRecover(x.List)
	case *ast.IfStmt:
		return nodeContainsRecover(x.Init, false) || (!stmtDeclaresIdent(x.Init, "recover") &&
			(nodeContainsRecover(x.Cond, false) || nodeContainsRecover(x.Body, false) || nodeContainsRecover(x.Else, false)))
	case *ast.CaseClause:
		return slices.ContainsFunc(x.List, func(e ast.Expr) bool { return nodeContainsRecover(e, false) }) || stmtsContainRecover(x.Body)
	case *ast.CommClause:
		return nodeContainsRecover(x.Comm, false) || (!stmtDeclaresIdent(x.Comm, "recover") && stmtsContainRecover(x.Body))
	case *ast.CallExpr:
		if id, ok := unwrapCallFun(x.Fun).(*ast.Ident); ok && id.Name == "recover" {
			return true
		}
	}
	return childContainsRecover(node)
}

func stmtsContainRecover(stmts []ast.Stmt) bool {
	for _, st := range stmts {
		if nodeContainsRecover(st, false) {
			return true
		}
		if stmtDeclaresIdent(st, "recover") {
			return false
		}
	}
	return false
}

func childContainsRecover(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(child ast.Node) bool {
		if found || child == nil {
			return false
		}
		if child == node {
			return true
		}
		if nodeContainsRecover(child, false) {
			found = true
		}
		return false
	})
	return found
}

func (r recvTypeResolver) deferredCallMayRecover(call *ast.CallExpr, imp importAliases, boundRecv string, targets []localTarget, fl *ast.FuncLit) bool {
	recShadowed := r.isBuiltinShadowed("recover")
	if (fl != nil && nodeContainsRecover(fl, recShadowed)) || (call != nil && nodeContainsRecover(call, recShadowed)) {
		return true
	}
	for _, t := range targets {
		if r.localTargetMayRecover(t, imp) {
			return true
		}
	}
	return call != nil && r.calleeBodyContainsRecover(call, imp, boundRecv)
}

func (r recvTypeResolver) localTargetMayRecover(t localTarget, imp importAliases) bool {
	if t.fn != nil && nodeContainsRecover(t.fn, r.targetRecoverShadowed(t)) {
		return true
	}
	if t.expr == nil {
		return false
	}
	if t.imp != nil {
		imp = *t.imp
	}
	return r.calleeBodyContainsRecover(&ast.CallExpr{Fun: t.expr}, imp, t.recvType)
}

func (r recvTypeResolver) targetRecoverShadowed(t localTarget) bool {
	fn := r.fn
	if t.closureFn != nil {
		fn = t.closureFn
	}
	if fn != nil && r.pkg.isPkgBuiltinShadowed(fn.dir, fn.imports, "recover") {
		return true
	}
	if t.closureHop > 0 {
		return r.env.ancestor(t.closureHop).isDeclared("recover")
	}
	if t.closureHop < 0 {
		return false
	}
	if t.closureEnv != nil {
		return t.closureEnv.isDeclared("recover")
	}
	return r.env.isDeclared("recover")
}

func (r recvTypeResolver) calleeBodyContainsRecover(call *ast.CallExpr, imp importAliases, boundRecv string) bool {
	callees, _ := r.samePkgCallees(call, imp, boundRecv)
	for _, fn := range callees {
		shadowed := funcDeclShadowsIdent(fn.decl, "recover") || r.pkg.isPkgBuiltinShadowed(fn.dir, fn.imports, "recover")
		if fn.decl.Body != nil && nodeContainsRecover(fn.decl.Body, shadowed) {
			return true
		}
	}
	if id, ok := unwrapCallFun(call.Fun).(*ast.Ident); ok {
		for _, pv := range r.pkg.pkgVarsByDir[r.fn.dir][id.Name] {
			shadowed := r.pkg.isPkgBuiltinShadowed(r.fn.dir, pv.imports, "recover")
			if pv.expr != nil && nodeContainsRecover(pv.expr, shadowed) {
				return true
			}
		}
	}
	return false
}

func (w *lockWalker) runDefersAtExit(held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) map[string]int {
	cur := cloneLockMap(held)
	if defers == nil {
		return cur
	}
	for i := len(defers.items) - 1; i >= 0; i-- {
		dc := defers.items[i]
		before := cloneLockMap(cur)
		w.execDeferredCall(dc, cur, stack)
		if dc.maybe {
			mergeLockMap(cur, before)
		}
	}
	return cur
}

func (w *lockWalker) execDeferredCall(dc deferredCall, held map[string]int, stack map[*checkFuncInfo]bool) {
	if len(dc.lockOps) > 0 {
		w.applyLockOps(dc.call, dc.lockOps, dc.unlock, dc.isRead, held)
		return
	}
	if len(dc.targets) > 0 {
		w.evalTargetsCall(dc.call, dc.targets, dc.args, held, stack)
		return
	}
	w.ensureEnv()
	if applyCollectionCopyCall(w.env, w.recvResolver(), dc.call, w.evalRHSBinding, dc.args) {
		return
	}
	h := callHit{file: w.fn.file, line: w.pkg.fset.Position(dc.call.Pos()).Line, call: dc.call, imp: dc.imp}
	w.checkCallWhileHeld(h, dc.boundRecv, dc.args, held, stack)
}

func (w *lockWalker) walkBlock(block *ast.BlockStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) map[string]int {
	after, _ := w.walkBlockExited(block, held, defers, stack)
	return after
}

func (w *lockWalker) walkBlockExited(block *ast.BlockStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, bool) {
	if block == nil {
		return held, false
	}
	w.pushEnv()
	defer w.popEnv()
	return w.walkBlockStmtsExited(block, held, defers, stack)
}

func (w *lockWalker) walkBlockStmtsExited(block *ast.BlockStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, bool) {
	if block == nil {
		return held, false
	}
	local := cloneLockMap(held)
	exited := w.walkLockStmtList(block.List, local, defers, stack)
	return local, exited
}

func (w *lockWalker) walkLockStmtList(stmts []ast.Stmt, local map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) bool {
	reachable := true
	for _, stmt := range stmts {
		if !reachable {
			if !w.resumeLockAtGotoLabel(stmt, local, defers) {
				continue
			}
			reachable = true
		}
		if w.walkLabeledOrStmtExited("", stmt, local, defers, stack) {
			reachable = false
		}
	}
	return !reachable
}

func chainedLabeledNames(st ast.Stmt) []string {
	ls, ok := st.(*ast.LabeledStmt)
	if !ok {
		return nil
	}
	var names []string
	for cur := ls; cur != nil; {
		names = append(names, cur.Label.Name)
		next, ok := cur.Stmt.(*ast.LabeledStmt)
		if !ok {
			break
		}
		cur = next
	}
	return names
}

func (w *lockWalker) resumeLockAtGotoLabel(st ast.Stmt, local map[string]int, defers *deferStack) bool {
	names := chainedLabeledNames(st)
	if len(names) == 0 {
		return false
	}
	resumedHeld := map[string]int{}
	var envs []*localEnv
	var defs []*deferStack
	found := false
	for _, name := range names {
		gs := w.gotoLabels[name]
		if gs == nil {
			continue
		}
		found = true
		mergeLockMap(resumedHeld, gs.held)
		envs = append(envs, gs.envs...)
		defs = append(defs, gs.defs...)
	}
	if !found {
		return false
	}
	replaceLockMap(local, resumedHeld)
	if len(envs) > 0 {
		w.env = mergeLocalEnvs(envs)
	}
	replaceLockGotoOnlyDefers(defers, defs)
	return true
}

func (w *lockWalker) enterLockLabel(label string, held map[string]int, defers *deferStack) {
	if w.visitedLabels == nil {
		w.visitedLabels = map[string]bool{}
	}
	w.visitedLabels[label] = true
	gs := w.gotoLabels[label]
	if gs == nil {
		return
	}
	mergeLockMap(held, gs.held)
	if len(gs.envs) > 0 {
		allEnvs := make([]*localEnv, 0, len(gs.envs)+1)
		if w.env != nil {
			allEnvs = append(allEnvs, w.env)
		}
		allEnvs = append(allEnvs, gs.envs...)
		w.env = mergeLocalEnvs(allEnvs)
	}
	mergeLockGotoFallDefers(defers, gs.defs)
}

func mergeLockGotoFallDefers(dst *deferStack, defs []*deferStack) {
	if dst == nil {
		return
	}
	minLen := len(dst.items)
	for _, d := range defs {
		if d == nil {
			minLen = 0
			break
		}
		if len(d.items) < minLen {
			minLen = len(d.items)
		}
	}
	for i := minLen; i < len(dst.items); i++ {
		dst.items[i].maybe = true
	}
	for _, d := range defs {
		dst.appendMaybe(d, minLen)
	}
}

func replaceLockGotoOnlyDefers(dst *deferStack, defs []*deferStack) {
	if dst == nil {
		return
	}
	if len(defs) == 0 || defs[0] == nil {
		dst.items = nil
		return
	}
	dst.replace(defs[0])
	mergeLockGotoFallDefers(dst, defs[1:])
}

func (w *lockWalker) walkStmt(stmt ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.walkLabeledOrStmtExited("", stmt, held, defers, stack)
}

func (w *lockWalker) walkLabeledOrStmtExited(label string, stmt ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) bool {
	if stmt == nil {
		return false
	}
	switch s := stmt.(type) {
	case *ast.LabeledStmt:
		w.enterLockLabel(s.Label.Name, held, defers)
		return w.walkLabeledOrStmtExited(s.Label.Name, s.Stmt, held, defers, stack)
	case *ast.BlockStmt:
		after, exited := w.walkBlockExited(s, held, defers, stack)
		if !exited {
			replaceLockMap(held, after)
		}
		return exited
	case *ast.IfStmt:
		return w.walkIfStmtExited(s, held, defers, stack)
	default:
		w.walkLabeledOrStmt(label, stmt, held, defers, stack)
		return stmtExitsFlow(stmt, w.isBuiltinShadowed("panic"))
	}
}

func (w *lockWalker) walkLabeledOrStmt(label string, stmt ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	switch s := stmt.(type) {
	case *ast.BranchStmt:
		w.recordBranch(s, held, defers)
	case *ast.ReturnStmt:
		for _, res := range s.Results {
			w.inspectExprCalls(res, held, defers, stack)
		}
		w.recordReturnLocks(held, defers, stack)
	case *ast.DeferStmt:
		w.walkDeferStmt(s, held, defers, stack)
	case *ast.GoStmt:
		w.walkGoStmt(s, held, defers, stack)
	case *ast.AssignStmt:
		w.walkAssignStmt(s, held, defers, stack)
	case *ast.DeclStmt:
		w.walkDeclStmt(s, held, defers, stack)
	case *ast.ExprStmt:
		w.handleCallEffects(s.X, held, defers, stack)
		if isPanicCall(s.X) && !w.isBuiltinShadowed("panic") {
			w.recordPanicLocks(held, defers, stack)
		}
	case *ast.ForStmt:
		w.walkForStmt(label, s, held, defers, stack)
	case *ast.RangeStmt:
		w.walkRangeStmt(label, s, held, defers, stack)
	case *ast.SwitchStmt:
		w.walkSwitchStmt(label, s.Init, s.Tag, s.Body, held, defers, stack)
	case *ast.TypeSwitchStmt:
		w.walkSwitchStmt(label, s.Init, s.Assign, s.Body, held, defers, stack)
	case *ast.SelectStmt:
		w.walkSelectClauses(label, s.Body, held, defers, stack)
	default:
		w.inspectExprCalls(stmt, held, defers, stack)
	}
}

func (w *lockWalker) walkForStmt(label string, s *ast.ForStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		w.walkStmt(s.Init, held, defers, stack)
	}
	w.walkLoopFixpoint(label, false, s.Cond, s.Body, s.Post, held, defers, stack)
}

func (w *lockWalker) walkRangeStmt(label string, s *ast.RangeStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.inspectExprCalls(s.X, held, defers, stack)
	w.pushEnv()
	defer w.popEnv()
	if iterTargets := w.recvResolver().resolveRangeIterTargets(s.X); len(iterTargets) > 0 {
		invoked := false
		spec := &rangeYieldSpec{stmt: s, label: label, invoked: &invoked, lockDefers: defers}
		synth, captured := rangeIterCallAndCaptured(s, spec, w.evalRHSBinding)
		w.evalTargetsCall(synth, iterTargets, captured, held, stack)
		if invoked {
			return
		}
	}
	if s.Tok == token.DEFINE {
		w.bindRangeIdents(s, true)
	}
	preEnv := w.env.clone()
	if s.Tok == token.ASSIGN {
		w.bindRangeIdents(s, false)
	}
	w.walkLoopFixpoint(label, true, nil, s.Body, nil, held, defers, stack)
	if s.Tok == token.ASSIGN {
		mergeEnvInto(w.env, preEnv)
	}
}

func (w *lockWalker) bindRangeIdents(s *ast.RangeStmt, isDef bool) {
	if id, ok := s.Key.(*ast.Ident); ok && id.Name != "_" {
		w.bindLocal(id.Name, localVal{}, isDef)
		setEnvVarType(w.env, id.Name, "", isDef)
	}
	if id, ok := s.Value.(*ast.Ident); ok && id.Name != "_" {
		w.bindLocal(id.Name, rangeElemLocalVal(w.env, w.recvResolver(), s.X, w.evalRHSBinding), isDef)
		setEnvVarType(w.env, id.Name, "", isDef)
	}
}

func (w *lockWalker) walkLoopFixpoint(label string, isRange bool, cond ast.Expr, body *ast.BlockStmt, post ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.ensureEnv()
	target := w.pushTarget(label, true)
	defer w.popTarget()
	baseLen := len(defers.items)
	entry := cloneLockMap(held)
	entryEnv := w.env.clone()
	condExit := map[string]int{}
	var lastDef *deferStack
	converged := false
	for range maxCheckFixpointPasses {
		prevBreaks := lockMapSum(target.breakHeld)
		prevExit := lockMapSum(condExit)
		target.breakEnvGrew = false
		loopDef := defers.clone()
		grew := w.walkLoopIter(target, cond, body, post, entry, entryEnv, condExit, loopDef, stack)
		lastDef = loopDef
		if !grew && lockMapSum(target.breakHeld) == prevBreaks && lockMapSum(condExit) == prevExit && !target.breakEnvGrew {
			converged = true
			break
		}
	}
	if !converged {
		w.addLockNonConvergenceViolation(body.Pos(), "lock loop analysis did not converge")
	}
	defers.appendMaybe(lastDef, baseLen)
	if cond == nil && !isRange && target.hasBreak {
		replaceLockMap(held, target.breakHeld)
		if target.breakEnv != nil {
			w.env = target.breakEnv
		}
		return
	}
	if cond != nil {
		replaceLockMap(held, condExit)
	} else {
		mergeEscapingLocks(held, entry, false)
	}
	w.env = entryEnv
	if target.hasBreak {
		mergeEscapingLocks(held, target.breakHeld, false)
		mergeEnvInto(w.env, target.breakEnv)
	}
}

func (w *lockWalker) walkLoopIter(target *branchTarget, cond ast.Expr, body *ast.BlockStmt, post ast.Stmt, entry map[string]int, entryEnv *localEnv, condExit map[string]int, loopDef *deferStack, stack map[*checkFuncInfo]bool) bool {
	bodyIn := cloneLockMap(entry)
	w.env = entryEnv.clone()
	if cond != nil {
		var exitHeld map[string]int
		bodyIn, exitHeld = w.evalCondExpr(cond, bodyIn, loopDef, stack)
		mergeLockMap(condExit, exitHeld)
	}
	after, bodyExited := w.walkBlockExited(body, bodyIn, loopDef, stack)
	grew := false
	if !bodyExited && w.advanceLoopTail(post, after, w.env, entry, entryEnv, loopDef, stack) {
		grew = true
	}
	if target.hasContinue {
		contEnv := entryEnv.clone()
		if target.continueEnv != nil {
			contEnv = target.continueEnv.clone()
		}
		if w.advanceLoopTail(post, cloneLockMap(target.continueHeld), contEnv, entry, entryEnv, loopDef, stack) {
			grew = true
		}
	}
	return grew
}

func (w *lockWalker) advanceLoopTail(post ast.Stmt, tailHeld map[string]int, tailEnv *localEnv, entry map[string]int, entryEnv *localEnv, loopDef *deferStack, stack map[*checkFuncInfo]bool) bool {
	w.env = tailEnv
	if post != nil {
		w.walkStmt(post, tailHeld, loopDef, stack)
	}
	grew := mergeLockMap(entry, tailHeld)
	if mergeEnvInto(entryEnv, w.env) {
		grew = true
	}
	return grew
}

func addMissingKeys(dst, src map[string]bool) bool {
	changed := false
	for k := range src {
		if !dst[k] {
			dst[k] = true
			changed = true
		}
	}
	return changed
}

func (w *lockWalker) walkSwitchStmt(label string, init ast.Stmt, header ast.Node, body *ast.BlockStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.pushEnv()
	defer w.popEnv()
	if init != nil {
		w.walkStmt(init, held, defers, stack)
	}
	switch h := header.(type) {
	case ast.Expr:
		w.inspectExprCalls(h, held, defers, stack)
	case ast.Stmt:
		w.walkStmt(h, held, defers, stack)
	}
	w.walkSwitchClauses(label, body, header == nil, held, defers, stack)
}

func (w *lockWalker) walkDeclStmt(s *ast.DeclStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	w.ensureEnv()
	for _, sp := range gd.Specs {
		switch spec := sp.(type) {
		case *ast.ValueSpec:
			w.walkValueSpec(spec, held, defers, stack)
		case *ast.TypeSpec:
			if spec.Name != nil && spec.Name.Name != "_" {
				w.bindLocal(spec.Name.Name, localVal{}, true)
				setEnvVarType(w.env, spec.Name.Name, "", true)
			}
		}
	}
}

func (w *lockWalker) walkValueSpec(vs *ast.ValueSpec, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	types := w.recvResolver().inferValueSpecTypes(vs)
	if len(vs.Values) == len(vs.Names) {
		vals := make([]localVal, len(vs.Values))
		for i, val := range vs.Values {
			if _, isLit := unwrapCallFun(val).(*ast.FuncLit); !isLit {
				w.inspectExprCalls(val, held, defers, stack)
			}
			vals[i] = w.evalRHSBinding(val)
		}
		for i, nm := range vs.Names {
			w.bindLocal(nm.Name, vals[i], true)
			setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
		}
		return
	}
	for _, val := range vs.Values {
		w.inspectExprCalls(val, held, defers, stack)
	}
	for i, nm := range vs.Names {
		w.bindLocal(nm.Name, localVal{}, true)
		setEnvVarType(w.env, nm.Name, sliceTypeAt(types, i), true)
	}
}

func (w *lockWalker) bindLocal(name string, val localVal, isDef bool) {
	w.ensureEnv()
	if isDef {
		w.env.declare(name, val)
		return
	}
	w.env.assign(name, val)
}

func (w *lockWalker) evalRHSBinding(rhs ast.Expr) localVal {
	var val localVal
	if raw := lockArgName(rhs); raw != "" && !(isBuiltinBoolOrNil(raw) && !w.isBuiltinShadowed(raw)) {
		val.lockAliases = w.resolveLockNames(raw)
	}
	if locks := w.tryLockRefs(rhs); len(locks) > 0 {
		val.tryLocks = locks
		return val
	}
	switch x := unwrapCallFun(rhs).(type) {
	case *ast.FuncLit:
		val.targets = []localTarget{{fn: x}}
	case *ast.Ident:
		return w.evalIdentBinding(x, val)
	case *ast.SelectorExpr:
		if fv, ok := w.recvResolver().lookupSelectorFieldVal(x, w.evalRHSBinding); ok {
			return mergeLocalVal(val, fv)
		}
		val.targets = []localTarget{w.selectorLocalTarget(x)}
	case *ast.CallExpr:
		return w.evalCallRHSBinding(x, val)
	case *ast.SliceExpr:
		return mergeLocalVal(val, w.evalRHSBinding(x.X))
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return mergeLocalVal(val, w.recvResolver().attachPtrAliasKeys(x.X, w.evalRHSBinding(x.X)))
		}
	case *ast.StarExpr:
		return mergeLocalVal(val, w.evalRHSBinding(x.X))
	case *ast.CompositeLit:
		return mergeLocalVal(val, w.evalCompositeLitBinding(x))
	}
	return val
}

func (w *lockWalker) evalCallRHSBinding(call *ast.CallExpr, val localVal) localVal {
	imp := effectiveImports(w.fn.imports, w.env)
	if isCollectionPassthroughCall(call, imp, w.isBuiltinShadowed) {
		res := w.recvResolver()
		for _, arg := range call.Args {
			val = mergeLocalVal(val, evalCollectionArgVal(w.env, res, arg, w.evalRHSBinding))
		}
		if isFreshCollectionCloneCall(call, imp) {
			val.aliasKeys = nil
		}
		return val
	}
	if slots := w.recvResolver().resolveCallReturnSlots(call); len(slots) > 0 {
		return mergeLocalVal(val, slots[0])
	}
	return val
}

func (w *lockWalker) evalIdentBinding(id *ast.Ident, val localVal) localVal {
	if isBuiltinBoolOrNil(id.Name) && !w.isBuiltinShadowed(id.Name) {
		return val
	}
	val.tryLocks = slices.Clone(w.env.lookupTryVar(id.Name))
	val.fields = w.env.lookupStructFields(id.Name)
	val.aliasKeys = w.recvResolver().lookupIdentAliasKeys(id.Name)
	if targets, found := w.env.lookupBindings(id.Name); found {
		val.targets = slices.Clone(targets)
		return val
	}
	val.targets = []localTarget{{expr: id, imp: effectiveImportsPtr(w.fn.imports, w.env)}}
	return val
}

func (w *lockWalker) evalCompositeLitBinding(lit *ast.CompositeLit) localVal {
	var out localVal
	if w.pkg.isCollectionCompositeLit(w.fn.dir, lit) {
		for _, elt := range lit.Elts {
			out = mergeLocalVal(out, w.evalRHSBinding(compositeLitEltValue(elt)))
		}
	}
	out.aliasKeys = nil
	if fields := evalStructLitFields(w.pkg, w.fn.dir, lit, w.evalRHSBinding); len(fields) > 0 {
		out = mergeLocalVal(out, localVal{fields: fields})
	}
	return out
}

func isBuiltinBoolOrNil(name string) bool {
	return name == "nil" || name == "true" || name == "false"
}

func (w *lockWalker) selectorLocalTarget(sel *ast.SelectorExpr) localTarget {
	imp := effectiveImportsPtr(w.fn.imports, w.env)
	res := w.recvResolver()
	if res.isLockTypeMethodExpr(sel) {
		return localTarget{expr: sel, imp: imp, isMethodExpr: true}
	}
	if raw, isUnlock, isRead, ok := lockMethodName(sel); ok {
		return localTarget{expr: sel, imp: imp, lockOps: w.resolveLockNames(raw), isUnlock: isUnlock, isRead: isRead}
	}
	recvType := res.inferExprType(sel.X)
	isME := false
	if recvType == "" {
		recvType, isME = res.methodExprType(sel.X)
	}
	return localTarget{expr: sel, imp: imp, recvType: recvType, isMethodExpr: isME}
}

func (w *lockWalker) walkAssignStmt(s *ast.AssignStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.ensureEnv()
	for _, lhs := range s.Lhs {
		w.inspectExprCalls(lhs, held, defers, stack)
	}
	isDef := s.Tok == token.DEFINE
	if len(s.Lhs) == len(s.Rhs) && (s.Tok == token.DEFINE || s.Tok == token.ASSIGN) {
		w.walkParallelAssign(s.Lhs, s.Rhs, isDef, held, defers, stack)
		return
	}
	for _, rhs := range s.Rhs {
		w.inspectExprCalls(rhs, held, defers, stack)
	}
	var retTypes []string
	var retVals []localVal
	if len(s.Rhs) == 1 && (isDef || s.Tok == token.ASSIGN) {
		retTypes = w.recvResolver().inferCallReturnTypes(s.Rhs[0])
		retVals = w.resolveMultiReturnSlots(s.Rhs[0])
	}
	res := w.recvResolver()
	for i, lhs := range s.Lhs {
		var v localVal
		if i < len(retVals) {
			v = retVals[i]
		}
		assignLHSBinding(w.env, res, lhs, v, sliceTypeAt(retTypes, i), isDef)
	}
}

func (w *lockWalker) walkParallelAssign(lhsList, rhsList []ast.Expr, isDef bool, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	vals := make([]localVal, len(rhsList))
	types := make([]string, len(rhsList))
	for i, rhs := range rhsList {
		if _, isLit := unwrapCallFun(rhs).(*ast.FuncLit); !isLit {
			w.inspectExprCalls(rhs, held, defers, stack)
		}
		vals[i] = w.evalRHSBinding(rhs)
		types[i] = w.recvResolver().inferExprType(rhs)
	}
	res := w.recvResolver()
	for i, lhs := range lhsList {
		assignLHSBinding(w.env, res, lhs, vals[i], types[i], isDef)
	}
}

func (w *lockWalker) walkGoStmt(s *ast.GoStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	fl, isLit := unwrapCallFun(s.Call.Fun).(*ast.FuncLit)
	if !isLit {
		w.inspectExprCalls(s.Call.Fun, held, defers, stack)
	}
	for _, arg := range s.Call.Args {
		w.inspectExprCalls(arg, held, defers, stack)
	}
	w.walkGoBody(s.Call, fl, isLit, stack)
}

func (w *lockWalker) walkGoBody(call *ast.CallExpr, fl *ast.FuncLit, isLit bool, stack map[*checkFuncInfo]bool) {
	savedEnv := w.env.clone()
	defer func() {
		w.env = savedEnv
	}()
	captured := w.captureCallArgs(call)
	asyncHeld := map[string]int{}
	if isLit {
		w.walkFuncLit(localTarget{fn: fl}, call.Args, captured, asyncHeld, stack)
		return
	}
	if targets, found := w.lookupCallFunTargets(call); found {
		w.evalTargetsCall(call, targets, captured, asyncHeld, stack)
		return
	}
	h := callHit{file: w.fn.file, line: w.pkg.fset.Position(call.Pos()).Line, call: call, imp: effectiveImports(w.fn.imports, w.env)}
	w.checkCallWhileHeld(h, "", captured, asyncHeld, stack)
}

func (w *lockWalker) walkFuncLit(tgt localTarget, args []ast.Expr, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) map[string]int {
	fl := tgt.fn
	if fl == nil || fl.Body == nil || w.litStack[fl] {
		return held
	}
	if w.litStack == nil {
		w.litStack = map[*ast.FuncLit]bool{}
	}
	w.ensureEnv()
	argVals := w.resolveCallArgVals(args, captured)
	prevEnv, prevFn := w.env, w.fn
	nextEnv, nextFn, argVals, swapped := prepareClosureScope(tgt, w.env, w.fn, argVals)
	if swapped {
		w.env, w.fn = nextEnv, nextFn
	}
	w.pushEnv()
	if fl.Type != nil {
		bindFieldListVals(w.env, fl.Type.Params, argVals)
		bindTopFrameParamAliases(w.env, fl.Type.Params)
		bindFieldListVals(w.env, fl.Type.Results, nil)
	}
	w.litStack[fl] = true
	var exit map[string]int
	if tgt.rangeYield != nil {
		exit = w.walkRangeYieldLocks(tgt.rangeYield, argVals, held, stack)
	} else {
		exit = w.walkFuncExitLocks(fl.Body, held, stack)
	}
	delete(w.litStack, fl)
	paramOuts := extractFuncLitParamOuts(w.env, fl)
	w.popEnv()
	if swapped {
		updated := w.env
		w.env, w.fn = restoreClosureScope(tgt, prevEnv, updated), prevFn
		applySwappedClosurePkgVars(w.env, w.recvResolver(), updated)
	}
	applyFuncLitParamOuts(w.env, w.recvResolver(), fl, args, paramOuts)
	return exit
}

func (w *lockWalker) walkRangeYieldLocks(spec *rangeYieldSpec, argVals []localVal, held map[string]int, stack map[*checkFuncInfo]bool) map[string]int {
	*spec.invoked = true
	assignRangeYieldArgs(w.env, spec.stmt, argVals)
	target := w.pushTarget(spec.label, true)
	defer w.popTarget()
	defers := spec.lockDefers
	if defers == nil {
		defers = &deferStack{}
	}
	cur, stopped := w.walkBlockExited(spec.stmt.Body, held, defers, stack)
	out := map[string]int{}
	if !stopped {
		mergeLockMap(out, cur)
	}
	if target.hasContinue {
		mergeLockMap(out, target.continueHeld)
	}
	if target.hasBreak {
		mergeLockMap(out, target.breakHeld)
	}
	if stopped && !target.hasContinue && !target.hasBreak {
		mergeLockMap(out, cur)
	}
	return out
}

func (w *lockWalker) captureCallArgs(call *ast.CallExpr) *callArgBindings {
	if call == nil {
		return nil
	}
	cb := callArgBindings{
		methodExprKnown: true,
		isMethodExpr:    w.recvResolver().isMethodExprCall(call),
	}
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok && !cb.isMethodExpr {
		cb.recv = []localVal{w.evalRHSBinding(sel.X)}
	}
	cb.args = w.evalArgVals(call.Args)
	return &cb
}

func (w *lockWalker) evalArgVals(args []ast.Expr) []localVal {
	if len(args) == 0 {
		return nil
	}
	if len(args) == 1 {
		if slots := w.resolveMultiReturnSlots(args[0]); len(slots) > 1 {
			return slots
		}
	}
	out := make([]localVal, len(args))
	for i, arg := range args {
		out[i] = w.evalRHSBinding(arg)
	}
	return out
}

func (w *lockWalker) resolveMultiReturnSlots(expr ast.Expr) []localVal {
	call, ok := unwrapCallFun(expr).(*ast.CallExpr)
	if !ok {
		return nil
	}
	slots := w.recvResolver().resolveCallReturnSlots(call)
	for i := range slots {
		if len(slots[i].lockAliases) == 0 {
			continue
		}
		var resolved []string
		for _, raw := range slots[i].lockAliases {
			for _, nm := range w.resolveLockNames(raw) {
				if !slices.Contains(resolved, nm) {
					resolved = append(resolved, nm)
				}
			}
		}
		slots[i].lockAliases = resolved
	}
	return slots
}

func (w *lockWalker) resolveCallArgVals(args []ast.Expr, captured *callArgBindings) []localVal {
	if captured != nil {
		return captured.args
	}
	return w.evalArgVals(args)
}

func (w *lockWalker) resolveRecvVals(call *ast.CallExpr, captured *callArgBindings) []localVal {
	if captured != nil {
		return captured.recv
	}
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok {
		return []localVal{w.evalRHSBinding(sel.X)}
	}
	return nil
}

type paramSpec struct {
	name string
	typ  ast.Expr
}

func fieldListParams(fl *ast.FieldList) []paramSpec {
	if fl == nil {
		return nil
	}
	var out []paramSpec
	for _, field := range fl.List {
		if len(field.Names) == 0 {
			out = append(out, paramSpec{typ: field.Type})
			continue
		}
		for _, nm := range field.Names {
			out = append(out, paramSpec{name: nm.Name, typ: field.Type})
		}
	}
	return out
}

func filterParamVal(typ ast.Expr, v localVal) localVal {
	v = clearLocalValAliasKeys(v)
	mayFn, mayLock, mayBool := classifyParamType(typ)
	if !mayFn {
		v.targets = nil
	}
	if !mayLock {
		v.lockAliases = nil
	}
	if !mayBool {
		v.tryLocks = nil
	}
	if !mayFn && !mayLock {
		v.fields = nil
	}
	return v
}

func clearLocalValAliasKeys(v localVal) localVal {
	v.aliasKeys = nil
	if len(v.fields) == 0 {
		return v
	}
	out := make(map[string]localVal, len(v.fields))
	for k, fv := range v.fields {
		out[k] = clearLocalValAliasKeys(fv)
	}
	v.fields = out
	return v
}

func classifyParamType(typ ast.Expr) (mayFn, mayLock, mayBool bool) {
	switch t := typ.(type) {
	case *ast.ParenExpr:
		return classifyParamType(t.X)
	case *ast.Ellipsis:
		return classifyParamType(t.Elt)
	case *ast.ArrayType:
		return classifyParamType(t.Elt)
	case *ast.MapType:
		return classifyParamType(t.Value)
	case *ast.FuncType:
		return true, false, false
	case *ast.StarExpr:
		mayFn, _, _ = classifyParamType(t.X)
		return mayFn, true, false
	case *ast.StructType:
		return false, true, false
	case *ast.ChanType:
		return false, false, false
	case *ast.Ident:
		return classifyIdentParamType(t.Name)
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && (id.Name == "context" || id.Name == "time") {
			return false, false, false
		}
		return true, true, false
	}
	return true, true, false
}

func classifyIdentParamType(name string) (mayFn, mayLock, mayBool bool) {
	if name == "bool" {
		return false, false, true
	}
	switch name {
	case "string", "error", "byte", "rune", "uintptr",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64", "complex64", "complex128":
		return false, false, false
	}
	return true, true, false
}

func mergeLocalVal(a, b localVal) localVal {
	out := localVal{
		targets:     slices.Clone(a.targets),
		lockAliases: slices.Clone(a.lockAliases),
		tryLocks:    slices.Clone(a.tryLocks),
		aliasKeys:   slices.Clone(a.aliasKeys),
		fields:      mergeLocalValFields(a.fields, b.fields),
	}
	for _, tgt := range b.targets {
		if !slices.ContainsFunc(out.targets, func(cur localTarget) bool { return sameTarget(cur, tgt) }) {
			out.targets = append(out.targets, tgt)
		}
	}
	for _, s := range b.lockAliases {
		out.lockAliases = appendUniqueString(out.lockAliases, s)
	}
	for _, s := range b.tryLocks {
		out.tryLocks = appendUniqueString(out.tryLocks, s)
	}
	for _, s := range b.aliasKeys {
		out.aliasKeys = appendUniqueString(out.aliasKeys, s)
	}
	return out
}

func mergeLocalValFields(a, b map[string]localVal) map[string]localVal {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]localVal, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if cur, ok := out[k]; ok {
			out[k] = mergeLocalVal(cur, v)
		} else {
			out[k] = v
		}
	}
	return out
}

func mergeLocalValSlots(dst, src []localVal) []localVal {
	if len(src) > len(dst) {
		grown := make([]localVal, len(src))
		copy(grown, dst)
		dst = grown
	}
	for i, v := range src {
		dst[i] = mergeLocalVal(dst[i], v)
	}
	return dst
}

func bindFieldListVals(env *localEnv, fl *ast.FieldList, vals []localVal) {
	if env == nil || fl == nil {
		return
	}
	for i, p := range fieldListParams(fl) {
		var v localVal
		_, isVariadic := p.typ.(*ast.Ellipsis)
		if isVariadic {
			for j := i; j < len(vals); j++ {
				v = mergeLocalVal(v, filterParamVal(p.typ, vals[j]))
			}
		} else if i < len(vals) {
			v = filterParamVal(p.typ, vals[i])
		}
		env.declare(p.name, v)
		tname := recvTypeFromExpr(p.typ)
		if tname == "any" {
			tname = ""
		}
		switch p.typ.(type) {
		case *ast.Ellipsis, *ast.ArrayType, *ast.MapType:
			tname = "[]"
		}
		env.declareType(p.name, tname)
	}
}

func (w *lockWalker) walkIfStmtExited(s *ast.IfStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) bool {
	w.pushEnv()
	defer w.popEnv()
	if s.Init != nil {
		w.walkStmt(s.Init, held, defers, stack)
	}
	if isDeadFalseIf(s) && !w.isBuiltinShadowed("false") {
		if s.Else != nil {
			return w.walkLabeledOrStmtExited("", s.Else, held, defers, stack)
		}
		return false
	}
	thenInput, elseHeld := w.evalCondExpr(s.Cond, held, defers, stack)
	baseLen := len(defers.items)
	postInitEnv := w.env.clone()
	thenDef := defers.clone()
	thenHeld, thenStops := w.walkBlockExited(s.Body, thenInput, thenDef, stack)
	thenEnv := w.env

	w.env = postInitEnv
	elseDef := defers.clone()
	elseStops := false
	if s.Else != nil {
		elseStops = w.walkLabeledOrStmtExited("", s.Else, elseHeld, elseDef, stack)
	}
	elseEnv := w.env
	w.env = mergeIfElseEnv(thenEnv, elseEnv, thenStops, elseStops)
	mergeIfElseLocks(held, thenHeld, elseHeld, thenStops, elseStops)
	mergeIfElseDefers(defers, baseLen, thenDef, elseDef, thenStops, elseStops)
	return thenStops && elseStops
}

func (w *lockWalker) evalCondExpr(e ast.Expr, inHeld map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, map[string]int) {
	switch x := unwrapCallFun(e).(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			t, f := w.evalCondExpr(x.X, inHeld, defers, stack)
			return f, t
		}
	case *ast.BinaryExpr:
		if t, f, ok := w.evalBinaryCondExpr(x, inHeld, defers, stack); ok {
			return t, f
		}
	case *ast.CallExpr:
		if names, isRead, ok := w.tryLockCallOps(x); ok {
			cur := cloneLockMap(inHeld)
			w.inspectCallSubExprs(x, cur, defers, stack)
			trueHeld := cloneLockMap(cur)
			w.applyLockOps(x, names, false, isRead, trueHeld)
			return trueHeld, cur
		}
	case *ast.Ident:
		if refs := w.env.lookupTryVar(x.Name); len(refs) > 0 {
			trueHeld := cloneLockMap(inHeld)
			applyTryLockRefs(trueHeld, refs)
			return trueHeld, cloneLockMap(inHeld)
		}
	}
	cur := cloneLockMap(inHeld)
	w.inspectExprCalls(e, cur, defers, stack)
	return cur, cloneLockMap(cur)
}

func (w *lockWalker) evalBinaryCondExpr(bin *ast.BinaryExpr, inHeld map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, map[string]int, bool) {
	switch bin.Op {
	case token.LAND:
		lt, lf := w.evalCondExpr(bin.X, inHeld, defers, stack)
		rt, rf := w.evalShortCircuitRHS(bin.Y, lt, defers, stack)
		return rt, unionLockMaps(lf, rf), true
	case token.LOR:
		lt, lf := w.evalCondExpr(bin.X, inHeld, defers, stack)
		rt, rf := w.evalShortCircuitRHS(bin.Y, lf, defers, stack)
		return unionLockMaps(lt, rt), rf, true
	case token.EQL, token.NEQ:
		other, val, ok := boolCompareParts(bin.X, bin.Y, w.isBuiltinShadowed)
		if !ok {
			xt, xf := w.evalCondExpr(bin.X, inHeld, defers, stack)
			yt, yf := w.evalCondExpr(bin.Y, unionLockMaps(xt, xf), defers, stack)
			merged := unionLockMaps(yt, yf)
			return merged, cloneLockMap(merged), true
		}
		t, f := w.evalCondExpr(other, inHeld, defers, stack)
		if (bin.Op == token.EQL) == val {
			return t, f, true
		}
		return f, t, true
	}
	return nil, nil, false
}

func (w *lockWalker) evalShortCircuitRHS(rhs ast.Expr, rhsIn map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, map[string]int) {
	baseLen := len(defers.items)
	rhsDef := defers.clone()
	baseEnv := w.env.clone()
	rt, rf := w.evalCondExpr(rhs, rhsIn, rhsDef, stack)
	defers.appendMaybe(rhsDef, baseLen)
	if baseEnv != nil {
		w.env = mergeLocalEnvs([]*localEnv{baseEnv, w.env})
	}
	return rt, rf
}

func (w *lockWalker) tryLockCallOps(call *ast.CallExpr) ([]string, bool, bool) {
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok && isTryLockName(sel.Sel.Name) && w.recvResolver().isLockTypeMethodExpr(sel) {
		return w.tryLockMethodExprOps(sel, call.Args)
	}
	if raw, isRead, ok := tryLockNameInExpr(call); ok {
		return w.resolveLockNames(raw), isRead, true
	}
	return w.tryLockBoundAliasOps(call)
}

func (w *lockWalker) tryLockBoundAliasOps(call *ast.CallExpr) ([]string, bool, bool) {
	id, ok := unwrapCallFun(call.Fun).(*ast.Ident)
	if !ok {
		return nil, false, false
	}
	targets, found := w.env.lookupBindings(id.Name)
	if !found || len(targets) != 1 || targets[0].expr == nil {
		return nil, false, false
	}
	sel, ok := unwrapCallFun(targets[0].expr).(*ast.SelectorExpr)
	if !ok || !isTryLockName(sel.Sel.Name) {
		return nil, false, false
	}
	if targets[0].isMethodExpr {
		return w.tryLockMethodExprOps(sel, call.Args)
	}
	if len(targets[0].lockOps) > 0 {
		return targets[0].lockOps, targets[0].isRead, true
	}
	return nil, false, false
}

func isTryLockName(name string) bool {
	return name == "TryLock" || name == "TryRLock"
}

func (w *lockWalker) tryLockMethodExprOps(sel *ast.SelectorExpr, args []ast.Expr) ([]string, bool, bool) {
	if len(args) != 1 {
		return nil, false, false
	}
	name := lockArgName(args[0])
	if name == "" {
		return nil, false, false
	}
	return w.resolveLockNames(name), sel.Sel.Name == "TryRLock", true
}

func applyTryLockRefs(held map[string]int, refs []string) {
	for _, ref := range refs {
		name, isRead := decodeTryLockRef(ref)
		if name != "" {
			acquireLockCount(held, name, isRead)
		}
	}
}

func acquireLockCount(held map[string]int, name string, isRead bool) {
	if isRead {
		if held[name] < saturatedLockDepth {
			held[name]++
		}
		return
	}
	if held[name] == 0 {
		held[name] = 1
	}
}

func releaseLockCount(held map[string]int, name string, isRead bool) {
	if isRead {
		if held[name] >= saturatedLockDepth {
			return
		}
		if held[name] > 1 {
			held[name]--
			return
		}
	}
	delete(held, name)
}

func encodeTryLockRef(name string, isRead bool) string {
	if isRead {
		return "R:" + name
	}
	return name
}

func decodeTryLockRef(ref string) (string, bool) {
	if rest, ok := strings.CutPrefix(ref, "R:"); ok {
		return rest, true
	}
	return ref, false
}

func boolCompareParts(x, y ast.Expr, isShadowed func(string) bool) (ast.Expr, bool, bool) {
	if v, ok := boolLiteralIdent(x, isShadowed); ok {
		return y, v, true
	}
	if v, ok := boolLiteralIdent(y, isShadowed); ok {
		return x, v, true
	}
	return nil, false, false
}

func boolLiteralIdent(e ast.Expr, isShadowed func(string) bool) (bool, bool) {
	id, ok := unwrapCallFun(e).(*ast.Ident)
	if !ok || (isShadowed != nil && isShadowed(id.Name)) {
		return false, false
	}
	if id.Name == "true" {
		return true, true
	}
	if id.Name == "false" {
		return false, true
	}
	return false, false
}

type unlockDeferKey struct {
	name   string
	isRead bool
}

func mergeIfElseDefers(dst *deferStack, baseLen int, thenDef, elseDef *deferStack, thenStops, elseStops bool) {
	switch {
	case thenStops && !elseStops:
		dst.replace(elseDef)
	case elseStops && !thenStops:
		dst.replace(thenDef)
	case !thenStops && !elseStops:
		mergeBranchDefers(dst, baseLen, []*deferStack{thenDef, elseDef}, true)
	}
}

func mergeBranchDefers(dst *deferStack, baseLen int, branches []*deferStack, exhaustive bool) {
	if len(branches) == 0 {
		return
	}
	if len(branches) == 1 && exhaustive {
		dst.replace(branches[0])
		return
	}
	var uncond map[unlockDeferKey]bool
	if exhaustive {
		uncond = commonUncondUnlockDefers(branches, baseLen)
	}
	emitted := map[unlockDeferKey]bool{}
	for _, b := range branches {
		appendMergedDefers(dst, b, baseLen, uncond, emitted)
	}
}

func appendMergedDefers(dst, branch *deferStack, baseLen int, uncond, emitted map[unlockDeferKey]bool) {
	if branch == nil || len(branch.items) <= baseLen {
		return
	}
	for _, item := range branch.items[baseLen:] {
		key := unlockDeferKey{name: item.lockOp, isRead: item.isRead}
		if item.unlock && !item.maybe && uncond[key] {
			if !emitted[key] {
				emitted[key] = true
				dst.items = append(dst.items, item)
			}
			continue
		}
		item.maybe = true
		dst.items = append(dst.items, item)
	}
}

func commonUncondUnlockDefers(branches []*deferStack, baseLen int) map[unlockDeferKey]bool {
	var common map[unlockDeferKey]bool
	for _, b := range branches {
		cur := uncondUnlockSet(b, baseLen)
		if common == nil {
			common = cur
			continue
		}
		for k := range common {
			if !cur[k] {
				delete(common, k)
			}
		}
	}
	return common
}

func uncondUnlockSet(b *deferStack, baseLen int) map[unlockDeferKey]bool {
	out := map[unlockDeferKey]bool{}
	if b == nil || len(b.items) <= baseLen {
		return out
	}
	for _, item := range b.items[baseLen:] {
		if item.unlock && !item.maybe && item.lockOp != "" {
			out[unlockDeferKey{name: item.lockOp, isRead: item.isRead}] = true
		}
	}
	return out
}

func tryLockNameInExpr(e ast.Expr) (string, bool, bool) {
	call, ok := unwrapCallFun(e).(*ast.CallExpr)
	if !ok {
		return "", false, false
	}
	sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "TryLock" && sel.Sel.Name != "TryRLock") {
		return "", false, false
	}
	name := lockExprName(sel.X)
	return name, sel.Sel.Name == "TryRLock", name != ""
}

const (
	maxLockDepth       = 8
	saturatedLockDepth = maxLockDepth + 1
)

func mergeIfElseLocks(held, thenHeld, elseHeld map[string]int, thenStops, elseStops bool) {
	switch {
	case thenStops && !elseStops:
		replaceLockMap(held, elseHeld)
	case elseStops && !thenStops:
		replaceLockMap(held, thenHeld)
	case !thenStops && !elseStops:
		replaceLockMap(held, unionLockMaps(thenHeld, elseHeld))
	}
}

func mergeEscapingLocks(outer, inner map[string]int, terminates bool) {
	if terminates {
		return
	}
	mergeLockMap(outer, inner)
}

func cloneLockMap(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		if v > 0 {
			out[k] = v
		}
	}
	return out
}

func mergeLockMap(dst, src map[string]int) bool {
	changed := false
	for k, v := range src {
		if v > dst[k] {
			dst[k] = v
			changed = true
		}
	}
	return changed
}

func replaceLockMap(dst, src map[string]int) {
	for k := range dst {
		delete(dst, k)
	}
	for k, v := range src {
		if v > 0 {
			dst[k] = v
		}
	}
}

func unionLockMaps(maps ...map[string]int) map[string]int {
	out := map[string]int{}
	for _, m := range maps {
		mergeLockMap(out, m)
	}
	return out
}

func lockMapSum(m map[string]int) int {
	sum := 0
	for _, v := range m {
		sum += v
	}
	return sum
}

func stmtTerminates(stmt ast.Stmt, panicShadowed bool) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.LabeledStmt:
		return stmtTerminates(s.Stmt, panicShadowed)
	case *ast.BlockStmt:
		return blockTerminates(s.List, panicShadowed)
	case *ast.IfStmt:
		if stmtDeclaresIdent(s.Init, "panic") {
			panicShadowed = true
		}
		return s.Else != nil && stmtTerminates(s.Body, panicShadowed) && stmtTerminates(s.Else, panicShadowed)
	case *ast.ExprStmt:
		return !panicShadowed && isPanicCall(s.X)
	}
	return false
}

func blockTerminates(stmts []ast.Stmt, panicShadowed bool) bool {
	for i, st := range stmts {
		if i == len(stmts)-1 {
			return stmtTerminates(st, panicShadowed)
		}
		if stmtDeclaresIdent(st, "panic") {
			panicShadowed = true
		}
	}
	return false
}

func stmtExitsFlow(stmt ast.Stmt, panicShadowed bool) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return s.Tok == token.BREAK || s.Tok == token.CONTINUE || s.Tok == token.GOTO || s.Tok == token.FALLTHROUGH
	case *ast.LabeledStmt:
		return stmtExitsFlow(s.Stmt, panicShadowed)
	case *ast.BlockStmt:
		return blockExitsFlow(s.List, panicShadowed)
	case *ast.IfStmt:
		if stmtDeclaresIdent(s.Init, "panic") {
			panicShadowed = true
		}
		return s.Else != nil && stmtExitsFlow(s.Body, panicShadowed) && stmtExitsFlow(s.Else, panicShadowed)
	case *ast.ExprStmt:
		return !panicShadowed && isPanicCall(s.X)
	}
	return false
}

func blockExitsFlow(stmts []ast.Stmt, panicShadowed bool) bool {
	for _, st := range stmts {
		if stmtExitsFlow(st, panicShadowed) {
			return true
		}
		if stmtDeclaresIdent(st, "panic") {
			panicShadowed = true
		}
	}
	return false
}

type lockSwitchClause struct {
	cc   *ast.CaseClause
	held map[string]int
	env  *localEnv
	def  *deferStack
}

func (w *lockWalker) walkSwitchClauses(label string, body *ast.BlockStmt, tagless bool, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	if body == nil {
		return
	}
	target := w.pushTarget(label, false)
	defer w.popTarget()
	preHeaderDef := defers.clone()
	baseLen := len(defers.items)
	clauses, curHeld, curDef, afterHeadersEnv, hasDef := w.evalSwitchHeaders(body, tagless, held, defers, stack)
	exitHeld := map[string]int{}
	anyExit := false
	var exitDefs []*deferStack
	var exitEnvs []*localEnv
	var fallHeld map[string]int
	var fallDef *deferStack
	var fallEnv *localEnv
	hasFall := false
	for _, item := range clauses {
		bodyIn, bodyDef := combineFallthroughInput(item.held, item.def, preHeaderDef, fallHeld, fallDef, hasFall)
		w.env = combineFallthroughEnv(item.env, fallEnv, hasFall)
		target.hasFall, target.fallHeld, target.fallDef, target.fallEnv = false, map[string]int{}, nil, nil
		cHeld, cDef, stops := w.walkClauseBody(item.cc.Body, bodyIn, bodyDef, stack)
		if !stops {
			mergeLockMap(exitHeld, cHeld)
			exitDefs = append(exitDefs, cDef)
			exitEnvs = append(exitEnvs, w.env.clone())
			anyExit = true
		}
		hasFall, fallHeld, fallDef, fallEnv = target.hasFall, target.fallHeld, target.fallDef, target.fallEnv
	}
	if !hasDef {
		mergeLockMap(exitHeld, curHeld)
		exitDefs = append(exitDefs, curDef)
		exitEnvs = append(exitEnvs, afterHeadersEnv.clone())
		anyExit = true
	}
	if target.hasBreak {
		mergeLockMap(exitHeld, target.breakHeld)
		anyExit = true
	}
	w.env = finalizeClauseEnv(exitEnvs, afterHeadersEnv, target)
	mergeBranchDefers(defers, baseLen, exitDefs, hasDef && !target.hasBreak)
	if anyExit {
		replaceLockMap(held, exitHeld)
	}
}

func combineFallthroughEnv(headerEnv, fallEnv *localEnv, hasFall bool) *localEnv {
	if !hasFall || fallEnv == nil {
		return headerEnv.clone()
	}
	return mergeLocalEnvs([]*localEnv{headerEnv, fallEnv})
}

func finalizeClauseEnv(exitEnvs []*localEnv, fallback *localEnv, target *branchTarget) *localEnv {
	if target.hasBreak && target.breakEnv != nil {
		exitEnvs = append(exitEnvs, target.breakEnv)
	}
	if len(exitEnvs) == 0 {
		return fallback
	}
	return mergeLocalEnvs(exitEnvs)
}

func (w *lockWalker) evalSwitchHeaders(body *ast.BlockStmt, tagless bool, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) ([]lockSwitchClause, map[string]int, *deferStack, *localEnv, bool) {
	curHeld := cloneLockMap(held)
	curDef := defers.clone()
	var clauses []lockSwitchClause
	defIdx := -1
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		idx := len(clauses)
		clauses = append(clauses, lockSwitchClause{cc: cc})
		if len(cc.List) == 0 {
			defIdx = idx
			continue
		}
		ownHeld, ownEnv, ownDef := w.evalCaseExprs(cc.List, tagless, curHeld, curDef, stack)
		clauses[idx].held, clauses[idx].env, clauses[idx].def = ownHeld, ownEnv, ownDef
	}
	afterEnv := w.env.clone()
	if defIdx >= 0 {
		clauses[defIdx].held = cloneLockMap(curHeld)
		clauses[defIdx].env = afterEnv.clone()
		clauses[defIdx].def = curDef.clone()
	}
	return clauses, curHeld, curDef, afterEnv, defIdx >= 0
}

func combineFallthroughInput(own map[string]int, ownDef, preHeaderDef *deferStack, fallHeld map[string]int, fallDef *deferStack, hasFall bool) (map[string]int, *deferStack) {
	bodyIn := cloneLockMap(own)
	if !hasFall || fallDef == nil {
		return bodyIn, ownDef.clone()
	}
	mergeLockMap(bodyIn, fallHeld)
	bodyDef := preHeaderDef.clone()
	mergeBranchDefers(bodyDef, len(preHeaderDef.items), []*deferStack{ownDef, fallDef}, true)
	return bodyIn, bodyDef
}

func (w *lockWalker) evalCaseExprs(exprs []ast.Expr, tagless bool, curHeld map[string]int, curDef *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, *localEnv, *deferStack) {
	bodyIn := map[string]int{}
	matchEnvs := make([]*localEnv, 0, len(exprs))
	matchDefs := make([]*deferStack, 0, len(exprs))
	for _, expr := range exprs {
		if tagless {
			matchHeld, nextCur := w.evalCondExpr(expr, curHeld, curDef, stack)
			mergeLockMap(bodyIn, matchHeld)
			replaceLockMap(curHeld, nextCur)
		} else {
			w.inspectExprCalls(expr, curHeld, curDef, stack)
			mergeLockMap(bodyIn, curHeld)
		}
		matchEnvs = append(matchEnvs, w.env.clone())
		matchDefs = append(matchDefs, curDef.clone())
	}
	return bodyIn, mergeLocalEnvs(matchEnvs), mergeLockCaseDefers(matchDefs)
}

func mergeLockCaseDefers(defs []*deferStack) *deferStack {
	if len(defs) == 0 {
		return &deferStack{}
	}
	out := defs[0].clone()
	baseLen := len(out.items)
	for _, d := range defs[1:] {
		out.appendMaybe(d, baseLen)
	}
	return out
}

func (w *lockWalker) walkSelectClauses(label string, body *ast.BlockStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	if body == nil {
		return
	}
	target := w.pushTarget(label, false)
	defer w.popTarget()
	for _, stmt := range body.List {
		if cc, ok := stmt.(*ast.CommClause); ok && cc.Comm != nil {
			w.inspectSelectCommOperands(cc.Comm, held, defers, stack)
		}
	}
	baseEnv := w.env.clone()
	baseLen := len(defers.items)
	exitHeld := map[string]int{}
	anyExit := false
	var exitDefs []*deferStack
	var exitEnvs []*localEnv
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CommClause)
		if !ok {
			continue
		}
		w.env = baseEnv.clone()
		cHeld, cDef, stops := w.walkSelectClause(cc, held, defers, stack)
		if !stops {
			mergeLockMap(exitHeld, cHeld)
			exitDefs = append(exitDefs, cDef)
			exitEnvs = append(exitEnvs, w.env.clone())
			anyExit = true
		}
	}
	if target.hasBreak {
		mergeLockMap(exitHeld, target.breakHeld)
		anyExit = true
	}
	w.env = finalizeClauseEnv(exitEnvs, baseEnv, target)
	mergeBranchDefers(defers, baseLen, exitDefs, !target.hasBreak)
	if anyExit {
		replaceLockMap(held, exitHeld)
	}
}

func (w *lockWalker) inspectSelectCommOperands(comm ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	switch c := comm.(type) {
	case *ast.SendStmt:
		w.inspectExprCalls(c.Chan, held, defers, stack)
		w.inspectExprCalls(c.Value, held, defers, stack)
	case *ast.AssignStmt:
		for _, rhs := range c.Rhs {
			w.inspectExprCalls(rhs, held, defers, stack)
		}
	default:
		w.inspectExprCalls(comm, held, defers, stack)
	}
}

func (w *lockWalker) walkSelectClause(cc *ast.CommClause, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, *deferStack, bool) {
	w.pushEnv()
	defer w.popEnv()
	local := cloneLockMap(held)
	clauseDef := defers.clone()
	if assign, ok := cc.Comm.(*ast.AssignStmt); ok {
		isDef := assign.Tok == token.DEFINE
		for _, lhs := range assign.Lhs {
			w.inspectExprCalls(lhs, local, clauseDef, stack)
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				w.bindLocal(id.Name, localVal{}, isDef)
				setEnvVarType(w.env, id.Name, "", isDef)
			}
		}
	}
	return w.walkClauseStmts(cc.Body, local, clauseDef, stack)
}

func (w *lockWalker) walkClauseBody(stmts []ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, *deferStack, bool) {
	w.pushEnv()
	defer w.popEnv()
	return w.walkClauseStmts(stmts, held, defers, stack)
}

func (w *lockWalker) walkClauseStmts(stmts []ast.Stmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) (map[string]int, *deferStack, bool) {
	local := cloneLockMap(held)
	clauseDef := defers.clone()
	stops := w.walkLockStmtList(stmts, local, clauseDef, stack)
	return local, clauseDef, stops
}

func (w *lockWalker) handleCallEffects(expr ast.Expr, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		w.inspectExprCalls(expr, held, defers, stack)
		return
	}
	if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
		w.runIIFEExpr(call, fl, held, defers, stack)
		return
	}
	if targets, found := w.lookupCallFunTargets(call); found {
		w.inspectCallSubExprs(call, held, defers, stack)
		w.evalTargetsCall(call, targets, nil, held, stack)
		return
	}
	if names, isUnlock, isRead := w.lockOps(call); len(names) > 0 {
		w.inspectCallSubExprs(call, held, defers, stack)
		w.applyLockOps(call, names, isUnlock, isRead, held)
		return
	}
	w.inspectExprCalls(call, held, defers, stack)
}

func (w *lockWalker) applyLockOps(call *ast.CallExpr, names []string, isUnlock, isRead bool, held map[string]int) {
	if isUnlock {
		if len(names) == 1 && names[0] != "" {
			w.applyLockOp(call, names[0], true, isRead, held)
		}
		return
	}
	for _, name := range names {
		if name != "" {
			w.applyLockOp(call, name, false, isRead, held)
		}
	}
}

func (w *lockWalker) applyLockOp(call *ast.CallExpr, name string, isUnlock, isRead bool, held map[string]int) {
	if isUnlock {
		releaseLockCount(held, name, isRead)
		return
	}
	w.noteTaken(name)
	if w.orderFirst != "" && matchesFirstLock(name, w.orderFirst, w.orderAfter) {
		for h, n := range held {
			if n > 0 && slices.ContainsFunc(w.orderAfter, func(after string) bool { return lockMatches(h, after) }) {
				line := w.pkg.fset.Position(call.Pos()).Line
				w.violations = append(w.violations, fmt.Sprintf("%s:%d: lock %s acquired while holding %s", w.fn.file, line, name, h))
			}
		}
	}
	acquireLockCount(held, name, isRead)
}

func matchesFirstLock(got, first string, after []string) bool {
	if !strings.Contains(first, ".") && slices.ContainsFunc(after, func(a string) bool { return strings.HasSuffix(a, "."+first) }) {
		return got == first
	}
	return lockMatches(got, first)
}

func (w *lockWalker) walkDeferStmt(s *ast.DeferStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.inspectCallSubExprs(s.Call, held, defers, stack)
	dc := w.captureDefer(s.Call)
	defers.items = append(defers.items, dc)
}

func (w *lockWalker) captureDefer(call *ast.CallExpr) deferredCall {
	dc := deferredCall{call: call, imp: effectiveImports(w.fn.imports, w.env), args: w.captureCallArgs(call)}
	if names, isUnlock, isRead := w.lockOps(call); len(names) > 0 {
		setDeferredLockOps(&dc, names, isUnlock, isRead)
		return dc
	}
	switch fn := unwrapCallFun(call.Fun).(type) {
	case *ast.FuncLit:
		dc.targets = []localTarget{{fn: fn}}
	case *ast.Ident:
		if targets, found := w.env.lookupBindings(fn.Name); found {
			w.setDeferredTargets(&dc, call, targets)
		}
	case *ast.SelectorExpr:
		if targets := w.recvResolver().lookupSelectorCallTargets(fn); len(targets) > 0 {
			w.setDeferredTargets(&dc, call, targets)
			return dc
		}
		dc.boundRecv = w.recvResolver().inferExprType(fn.X)
	case *ast.CompositeLit:
		dc.targets = w.evalCompositeLitBinding(fn).targets
	}
	return dc
}

func (w *lockWalker) setDeferredTargets(dc *deferredCall, call *ast.CallExpr, targets []localTarget) {
	if names, isUnlock, isRead := w.singleTargetLockOps(call, targets); len(names) > 0 {
		setDeferredLockOps(dc, names, isUnlock, isRead)
		return
	}
	dc.targets = slices.Clone(targets)
}

func setDeferredLockOps(dc *deferredCall, names []string, isUnlock, isRead bool) {
	dc.lockOps = slices.Clone(names)
	dc.unlock = isUnlock
	dc.isRead = isRead
	if len(names) == 1 && names[0] != "" {
		dc.lockOp = names[0]
	}
}

func (w *lockWalker) singleTargetLockOps(call *ast.CallExpr, targets []localTarget) ([]string, bool, bool) {
	if len(targets) != 1 {
		return nil, false, false
	}
	if len(targets[0].lockOps) > 0 {
		return targets[0].lockOps, targets[0].isUnlock, targets[0].isRead
	}
	if targets[0].expr == nil {
		return nil, false, false
	}
	synth := &ast.CallExpr{Fun: targets[0].expr, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	return w.lockOps(synth)
}

func (w *lockWalker) inspectExprCalls(node ast.Node, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if isDeadFalseIf(n) && !w.isBuiltinShadowed("false") && !stmtDeclaresIdent(n.(*ast.IfStmt).Init, "false") {
			w.inspectDeadFalseIf(n.(*ast.IfStmt), held, defers, stack)
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if bin, ok := n.(*ast.BinaryExpr); ok && (bin.Op == token.LAND || bin.Op == token.LOR) {
			w.inspectShortCircuit(bin, held, defers, stack)
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if fl, ok := unwrapCallFun(call.Fun).(*ast.FuncLit); ok {
			w.runIIFEExpr(call, fl, held, defers, stack)
			return false
		}
		w.inspectCallSubExprs(call, held, defers, stack)
		w.visitExprCall(call, held, stack)
		return false
	})
}

func (w *lockWalker) inspectShortCircuit(bin *ast.BinaryExpr, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	t, f := w.evalCondExpr(bin, held, defers, stack)
	replaceLockMap(held, unionLockMaps(t, f))
}

func (w *lockWalker) inspectCallSubExprs(call *ast.CallExpr, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	w.inspectExprCalls(call.Fun, held, defers, stack)
	for _, arg := range call.Args {
		w.inspectExprCalls(arg, held, defers, stack)
	}
}

func (w *lockWalker) inspectDeadFalseIf(ifStmt *ast.IfStmt, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	if ifStmt.Init != nil {
		w.inspectExprCalls(ifStmt.Init, held, defers, stack)
	}
	if ifStmt.Else != nil {
		w.inspectExprCalls(ifStmt.Else, held, defers, stack)
	}
}

func (w *lockWalker) runIIFEExpr(call *ast.CallExpr, fl *ast.FuncLit, held map[string]int, defers *deferStack, stack map[*checkFuncInfo]bool) {
	for _, arg := range call.Args {
		w.inspectExprCalls(arg, held, defers, stack)
	}
	replaceLockMap(held, w.walkFuncLit(localTarget{fn: fl}, call.Args, nil, held, stack))
}

func (w *lockWalker) lookupCallFunTargets(call *ast.CallExpr) ([]localTarget, bool) {
	return w.recvResolver().lookupIndirectCallTargets(call, func(lit *ast.CompositeLit) []localTarget {
		return w.evalCompositeLitBinding(lit).targets
	})
}

func (w *lockWalker) visitExprCall(call *ast.CallExpr, held map[string]int, stack map[*checkFuncInfo]bool) {
	if targets, found := w.lookupCallFunTargets(call); found {
		w.evalTargetsCall(call, targets, nil, held, stack)
		return
	}
	w.ensureEnv()
	if applyCollectionCopyCall(w.env, w.recvResolver(), call, w.evalRHSBinding, nil) {
		return
	}
	if names, isUnlock, isRead := w.lockOps(call); len(names) > 0 && !isUnlock {
		w.applyLockOps(call, names, false, isRead, cloneLockMap(held))
		return
	}
	h := callHit{file: w.fn.file, line: w.pkg.fset.Position(call.Pos()).Line, call: call, imp: effectiveImports(w.fn.imports, w.env)}
	w.checkCallWhileHeld(h, "", nil, held, stack)
}

func (w *lockWalker) evalTargetsCall(call *ast.CallExpr, targets []localTarget, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) {
	if len(targets) == 0 {
		return
	}
	if len(targets) == 1 {
		w.evalSingleTarget(call, targets[0], captured, held, stack)
		return
	}
	baseEnv := w.env.clone()
	union := map[string]int{}
	envs := make([]*localEnv, 0, len(targets))
	for _, tgt := range targets {
		w.env = baseEnv.clone()
		branchHeld := cloneLockMap(held)
		w.evalSingleTarget(call, tgt, captured, branchHeld, stack)
		mergeLockMap(union, branchHeld)
		envs = append(envs, w.env)
	}
	w.env = mergeLocalEnvs(envs)
	replaceLockMap(held, union)
}

func (w *lockWalker) evalSingleTarget(call *ast.CallExpr, tgt localTarget, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) {
	if tgt.unknown {
		return
	}
	if len(tgt.lockOps) > 0 {
		w.applyLockOps(call, tgt.lockOps, tgt.isUnlock, tgt.isRead, held)
		return
	}
	if tgt.fn != nil {
		replaceLockMap(held, w.walkFuncLit(tgt, call.Args, captured, held, stack))
		return
	}
	if tgt.expr == nil {
		return
	}
	synth := &ast.CallExpr{Fun: tgt.expr, Lparen: call.Lparen, Args: call.Args, Rparen: call.Rparen}
	if names, isUnlock, isRead := w.lockOps(synth); len(names) > 0 {
		w.applyLockOps(synth, names, isUnlock, isRead, held)
		return
	}
	imp := effectiveImports(w.fn.imports, w.env)
	if tgt.imp != nil {
		imp = *tgt.imp
	}
	h := callHit{file: w.fn.file, line: w.pkg.fset.Position(call.Pos()).Line, call: synth, imp: imp}
	nextCaptured := withTargetMethodExpr(captured, synth, tgt, func(c *ast.CallExpr) []localVal {
		return w.resolveRecvVals(c, nil)
	}, w.evalArgVals)
	w.checkCallWhileHeld(h, tgt.recvType, nextCaptured, held, stack)
}

func (w *lockWalker) checkCallWhileHeld(h callHit, boundRecv string, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) {
	w.recordForbiddenCallUnderLock(h, held)
	callees, _ := w.recvResolver().samePkgCallees(h.call, h.imp, boundRecv)
	if len(callees) == 0 {
		w.evalPkgVarLockCall(h, captured, held, stack)
		return
	}
	baseEnv := w.env
	var exitEnvs []*localEnv
	var union map[string]int
	for _, helper := range callees {
		if helper.decl.Body == nil {
			continue
		}
		if stack[helper] {
			w.markCycleHit(helper)
			continue
		}
		w.env = baseEnv.clone()
		exit, callerEnv, argOuts := w.runHelperLockCheck(helper, h.call, captured, cloneLockMap(held), stack)
		if exitEnv := applyHelperExitEnv(baseEnv, w.recvResolver(), helper, h.call, captured, callerEnv, argOuts); exitEnv != nil {
			exitEnvs = append(exitEnvs, exitEnv)
		}
		if union == nil {
			union = exit
			continue
		}
		mergeLockMap(union, exit)
	}
	w.env = applyHelperCallerEnvs(baseEnv, exitEnvs)
	if union != nil {
		replaceLockMap(held, union)
	}
}

func (w *lockWalker) evalPkgVarLockCall(h callHit, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) {
	id, ok := unwrapCallFun(h.call.Fun).(*ast.Ident)
	if !ok {
		return
	}
	pvs := w.pkg.pkgVarsByDir[w.fn.dir][id.Name]
	if len(pvs) == 0 {
		return
	}
	if w.pkgVarStack == nil {
		w.pkgVarStack = map[ast.Expr]bool{}
	}
	w.ensureEnv()
	baseEnv := w.env
	rawArgs := w.resolveCallArgVals(h.call.Args, captured)
	var union map[string]int
	var exitEnvs []*localEnv
	for _, pv := range pvs {
		if w.pkgVarStack[pv.expr] {
			continue
		}
		w.env = baseEnv.clone()
		w.pkgVarStack[pv.expr] = true
		branchHeld := w.evalSinglePkgVarLockCall(h, pv, rawArgs, cloneLockMap(held), stack)
		delete(w.pkgVarStack, pv.expr)
		exitEnvs = append(exitEnvs, w.env)
		if union == nil {
			union = branchHeld
			continue
		}
		mergeLockMap(union, branchHeld)
	}
	w.env = applyHelperCallerEnvs(baseEnv, exitEnvs)
	if union != nil {
		replaceLockMap(held, union)
	}
}

func (w *lockWalker) evalSinglePkgVarLockCall(h callHit, pv pkgVarInit, rawArgs []localVal, held map[string]int, stack map[*checkFuncInfo]bool) map[string]int {
	inner := unwrapCallFun(pv.expr)
	pvFn := pkgVarFuncInfo(w.fn, pv)
	if fl, ok := inner.(*ast.FuncLit); ok {
		tgt := localTarget{fn: fl, closureHop: -1, closureFn: pvFn}
		return w.walkFuncLit(tgt, h.call.Args, &callArgBindings{args: rawArgs}, held, stack)
	}
	if !isIdentOrSelector(inner) {
		return held
	}
	synth := &ast.CallExpr{Fun: inner, Lparen: h.call.Lparen, Args: h.call.Args, Rparen: h.call.Rparen}
	argVals, hasClosure := attachHelperClosureEnv(rawArgs, w.fn)
	prevEnv, prevFn := w.env, w.fn
	pkgEnv := newLocalEnv()
	if hasClosure && prevEnv != nil {
		pkgEnv.caller = prevEnv.clone()
	}
	w.env = pkgEnv
	w.fn = pvFn
	defer func() {
		updated := w.env
		w.env, w.fn = prevEnv, prevFn
		if hasClosure && updated != nil && updated.caller != nil {
			w.env = updated.caller
		}
	}()
	if names, isUnlock, isRead := w.lockOps(synth); len(names) > 0 {
		w.applyLockOps(synth, names, isUnlock, isRead, held)
		return held
	}
	pkgCaptured := &callArgBindings{
		args:            argVals,
		methodExprKnown: true,
		isMethodExpr:    w.recvResolver().isMethodExprCall(synth),
	}
	if sel, ok := inner.(*ast.SelectorExpr); ok && !pkgCaptured.isMethodExpr {
		pkgCaptured.recv = []localVal{w.evalRHSBinding(sel.X)}
	}
	synthHit := callHit{file: h.file, line: h.line, call: synth, imp: pv.imports}
	w.checkCallWhileHeld(synthHit, "", pkgCaptured, held, stack)
	return held
}

func (w *lockWalker) markCycleHit(helper *checkFuncInfo) {
	if w.cycleHits == nil {
		w.cycleHits = map[*checkFuncInfo]bool{}
	}
	w.cycleHits[helper] = true
}

func (w *lockWalker) recordForbiddenCallUnderLock(h callHit, held map[string]int) {
	if w.heldLock == "" || !hasHeldLock(held, w.heldLock) {
		return
	}
	for _, target := range w.forbidCalls {
		if callMatchesTarget(h.call, h.imp, target) {
			w.violations = append(w.violations, fmt.Sprintf("%s:%d: calls %s while holding %s", h.file, h.line, target, w.heldLock))
		}
	}
}

func (w *lockWalker) runHelperLockCheck(helper *checkFuncInfo, call *ast.CallExpr, captured *callArgBindings, held map[string]int, stack map[*checkFuncInfo]bool) (map[string]int, *localEnv, helperArgOuts) {
	subEnv := w.bindHelperEnv(helper.decl, call, captured)
	key := helperMemoKey{
		helper:  helper,
		heldKey: sortedLockCounts(held),
		envKey:  helperEnvKey(subEnv),
	}
	if cached, ok := w.lookupHelperMemo(key); ok {
		w.violations = append(w.violations, cached.violations...)
		return cloneLockMap(cached.exit), cached.callerEnv.clone(), cached.argOuts
	}
	stack[helper] = true
	sub := &lockWalker{
		pkg:         w.pkg,
		fn:          helper,
		orderFirst:  w.orderFirst,
		orderAfter:  w.orderAfter,
		heldLock:    w.heldLock,
		forbidCalls: w.forbidCalls,
		taken:       w.taken,
		env:         subEnv,
		varTypes:    w.varTypes,
		litStack:    w.litStack,
		pkgVarStack: w.pkgVarStack,
		memo:        w.memo,
		cycleMemo:   w.cycleMemo,
	}
	exit := sub.walkFuncExitLocks(helper.decl.Body, held, stack)
	w.violations = append(w.violations, sub.violations...)
	delete(stack, helper)
	callerEnv := sub.env.caller.clone()
	argOuts := extractHelperArgOuts(sub.env, helper.decl)
	w.storeHelperMemo(helper, key, exit, callerEnv, argOuts, sub)
	return exit, callerEnv, argOuts
}

func (w *lockWalker) lookupHelperMemo(key helperMemoKey) (helperMemoVal, bool) {
	if cached, ok := w.memo[key]; ok {
		return cached, true
	}
	if cached, ok := w.cycleMemo[key]; ok {
		return cached, true
	}
	return helperMemoVal{}, false
}

func (w *lockWalker) storeHelperMemo(helper *checkFuncInfo, key helperMemoKey, exit map[string]int, callerEnv *localEnv, argOuts helperArgOuts, sub *lockWalker) {
	val := helperMemoVal{
		exit:       cloneLockMap(exit),
		violations: slices.Clone(sub.violations),
		callerEnv:  callerEnv.clone(),
		argOuts:    argOuts,
	}
	storeCycleAwareMemo(helper, key, val, w.memo, w.cycleMemo, sub.cycleHits, &w.cycleHits)
}

func storeCycleAwareMemo[K comparable, V any](helper *checkFuncInfo, key K, val V, memo, cycleMemo map[K]V, subHits map[*checkFuncInfo]bool, parentHits *map[*checkFuncInfo]bool) {
	closedSelf := subHits[helper]
	delete(subHits, helper)
	if closedSelf {
		clear(cycleMemo)
	}
	if len(subHits) == 0 {
		if memo != nil {
			memo[key] = val
		}
		return
	}
	if *parentHits == nil {
		*parentHits = map[*checkFuncInfo]bool{}
	}
	for hit := range subHits {
		(*parentHits)[hit] = true
	}
	if cycleMemo != nil {
		cycleMemo[key] = val
	}
}

func sortedLockCounts(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v > 0 {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(m[k]))
	}
	return b.String()
}

func frameMemoKey(f localFrame) string {
	if len(f.bindings) == 0 && len(f.lockAliases) == 0 && len(f.tryVars) == 0 && len(f.varTypes) == 0 {
		return ""
	}
	var b strings.Builder
	writeBindingsKey(&b, f.bindings)
	writeStringSliceMapKey(&b, "L:", f.lockAliases)
	writeStringSliceMapKey(&b, "T:", f.tryVars)
	if vk := varTypesMemoKey(f.varTypes); vk != "" {
		b.WriteString("V:")
		b.WriteString(vk)
	}
	return b.String()
}

func helperEnvKey(env *localEnv) string {
	if env == nil || len(env.frames) == 0 {
		return ""
	}
	fk := frameMemoKey(env.frames[0])
	if env.caller == nil {
		return fk
	}
	return fk + "|C:" + envMemoKey(env.caller)
}

func applyHelperCallerEnvs(base *localEnv, updated []*localEnv) *localEnv {
	if len(updated) == 0 {
		return base
	}
	if len(updated) == 1 {
		return updated[0]
	}
	return mergeLocalEnvs(updated)
}

const helperParamShadowPrefix = "\x00param:"

type helperArgOuts struct {
	recv    []localVal
	params  []localVal
	pkgVars map[string]localVal
}

func bindHelperParamAliases(env *localEnv, decl *ast.FuncDecl) {
	if env == nil || decl == nil || len(env.frames) == 0 {
		return
	}
	bindFieldListParamAliases(&env.frames[0], 0, decl.Recv)
	if decl.Type != nil {
		bindFieldListParamAliases(&env.frames[0], 0, decl.Type.Params)
	}
}

func bindTopFrameParamAliases(env *localEnv, fl *ast.FieldList) {
	if env == nil || fl == nil || len(env.frames) == 0 {
		return
	}
	idx := len(env.frames) - 1
	bindFieldListParamAliases(&env.frames[idx], idx, fl)
}

func bindFieldListParamAliases(f *localFrame, frameIdx int, fl *ast.FieldList) {
	for _, p := range fieldListParams(fl) {
		if p.name == "" || p.name == "_" {
			continue
		}
		shadow := helperParamShadowPrefix + p.name
		key := "param:" + strconv.Itoa(frameIdx) + ":" + p.name
		f.aliasKeys[p.name] = appendUniqueString(f.aliasKeys[p.name], key)
		f.aliasKeys[shadow] = appendUniqueString(f.aliasKeys[shadow], key)
		if isPtrParamType(p.typ) {
			ptrKey := "ptr:" + key
			f.aliasKeys[p.name] = appendUniqueString(f.aliasKeys[p.name], ptrKey)
			f.aliasKeys[shadow] = appendUniqueString(f.aliasKeys[shadow], ptrKey)
		}
		bindParamFieldAliases(f, frameIdx, p.name, shadow)
	}
}

func bindParamFieldAliases(f *localFrame, frameIdx int, paramName, shadow string) {
	prefix := paramName + "."
	keys := make([]string, 0)
	for k := range f.bindings {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	for k := range f.lockAliases {
		if strings.HasPrefix(k, prefix) && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		rest := strings.TrimPrefix(k, prefix)
		ak := "param:" + strconv.Itoa(frameIdx) + ":" + k
		f.aliasKeys[k] = appendUniqueString(f.aliasKeys[k], ak)
		f.aliasKeys[shadow+"."+rest] = appendUniqueString(f.aliasKeys[shadow+"."+rest], ak)
	}
}

func isPtrParamType(typ ast.Expr) bool {
	for {
		switch t := typ.(type) {
		case *ast.ParenExpr:
			typ = t.X
		case *ast.Ellipsis:
			typ = t.Elt
		case *ast.StarExpr:
			return true
		default:
			return false
		}
	}
}

func extractHelperArgOuts(env *localEnv, decl *ast.FuncDecl) helperArgOuts {
	if env == nil || decl == nil || len(env.frames) == 0 {
		return helperArgOuts{}
	}
	f := &env.frames[0]
	var out helperArgOuts
	out.recv = extractFieldListOuts(f, decl.Recv)
	if decl.Type != nil {
		out.params = extractFieldListOuts(f, decl.Type.Params)
	}
	out.pkgVars = extractFramePkgVars(f)
	return out
}

func extractFramePkgVars(f *localFrame) map[string]localVal {
	if f == nil {
		return nil
	}
	var out map[string]localVal
	add := func(k string) {
		if strings.HasPrefix(k, helperParamShadowPrefix) {
			return
		}
		root, _, _ := strings.Cut(k, ".")
		if f.declared[root] {
			return
		}
		if _, seen := out[k]; seen {
			return
		}
		v := localVal{
			targets:     concreteLocalTargets(f.bindings[k]),
			lockAliases: slices.Clone(f.lockAliases[k]),
			tryLocks:    slices.Clone(f.tryVars[k]),
		}
		if isEmptyLocalVal(v) {
			return
		}
		if out == nil {
			out = map[string]localVal{}
		}
		out[k] = v
	}
	for k := range f.bindings {
		add(k)
	}
	for k := range f.lockAliases {
		add(k)
	}
	for k := range f.tryVars {
		add(k)
	}
	return out
}

func seedHelperPkgVars(subEnv, callerEnv *localEnv) {
	if subEnv == nil || callerEnv == nil || len(subEnv.frames) == 0 || len(callerEnv.frames) == 0 {
		return
	}
	pkgVars := extractFramePkgVars(&callerEnv.frames[0])
	if len(pkgVars) == 0 {
		return
	}
	dst := &subEnv.frames[0]
	for k, v := range pkgVars {
		root, _, _ := strings.Cut(k, ".")
		if dst.declared[root] {
			continue
		}
		writeSingleFrameBinding(dst, k, v)
	}
}

func applyHelperPkgVars(env *localEnv, res recvTypeResolver, pkgVars map[string]localVal) {
	if env == nil || len(pkgVars) == 0 {
		return
	}
	for k, v := range pkgVars {
		root, fieldPath, hasDot := strings.Cut(k, ".")
		if env.isDeclared(root) {
			continue
		}
		if hasDot {
			mergeSelectorFieldBinding(env, res, root, fieldPath, v)
			continue
		}
		env.mergeAssign(k, v)
	}
}

func applySwappedClosurePkgVars(env *localEnv, res recvTypeResolver, updated *localEnv) {
	if env == nil || updated == nil || len(updated.frames) == 0 {
		return
	}
	applyHelperPkgVars(env, res, extractFramePkgVars(&updated.frames[0]))
}

func extractFuncLitParamOuts(env *localEnv, fl *ast.FuncLit) []localVal {
	if env == nil || fl == nil || fl.Type == nil || len(env.frames) == 0 {
		return nil
	}
	return extractFieldListOuts(&env.frames[len(env.frames)-1], fl.Type.Params)
}

func extractFieldListOuts(f *localFrame, fl *ast.FieldList) []localVal {
	params := fieldListParams(fl)
	if len(params) == 0 {
		return nil
	}
	outs := make([]localVal, len(params))
	anyNonEmpty := false
	for i, p := range params {
		if p.name == "" || p.name == "_" {
			continue
		}
		v := clearLocalValAliasKeys(readFrameBinding(f, helperParamShadowPrefix+p.name))
		v.targets = concreteLocalTargets(v.targets)
		if !isEmptyLocalVal(v) {
			outs[i] = v
			anyNonEmpty = true
		}
	}
	if !anyNonEmpty {
		return nil
	}
	return outs
}

func isEmptyLocalVal(v localVal) bool {
	return len(v.targets) == 0 && len(v.lockAliases) == 0 && len(v.tryLocks) == 0 && len(v.fields) == 0
}

func applyHelperExitEnv(base *localEnv, res recvTypeResolver, helper *checkFuncInfo, call *ast.CallExpr, captured *callArgBindings, callerEnv *localEnv, outs helperArgOuts) *localEnv {
	hasArgOuts := len(outs.recv) > 0 || len(outs.params) > 0
	hasPkgOuts := len(outs.pkgVars) > 0
	if callerEnv == nil && !hasArgOuts && !hasPkgOuts {
		return nil
	}
	env := callerEnv.clone()
	if env == nil {
		if base != nil {
			env = base.clone()
		} else {
			env = newLocalEnv()
		}
	}
	applyHelperPkgVars(env, res, outs.pkgVars)
	if !hasArgOuts || helper == nil || helper.decl == nil || call == nil {
		return env
	}
	recvExpr, argExprs := splitHelperRecvArgExprs(helper.decl, call, isMethodExprBinding(res, call, captured))
	if len(outs.recv) > 0 && recvExpr != nil {
		applyHelperArgOut(env, res, recvExpr, outs.recv[0])
	}
	if helper.decl.Type != nil {
		applyFieldListArgOuts(env, res, helper.decl.Type.Params, argExprs, outs.params)
	}
	return env
}

func applyFuncLitParamOuts(env *localEnv, res recvTypeResolver, fl *ast.FuncLit, args []ast.Expr, outs []localVal) {
	if env == nil || fl == nil || fl.Type == nil || len(outs) == 0 {
		return
	}
	applyFieldListArgOuts(env, res, fl.Type.Params, args, outs)
}

func applyFieldListArgOuts(env *localEnv, res recvTypeResolver, fl *ast.FieldList, argExprs []ast.Expr, outs []localVal) {
	for i, p := range fieldListParams(fl) {
		if i >= len(outs) || isEmptyLocalVal(outs[i]) {
			continue
		}
		if _, isVariadic := p.typ.(*ast.Ellipsis); isVariadic {
			for j := i; j < len(argExprs); j++ {
				applyHelperArgOut(env, res, argExprs[j], outs[i])
			}
			continue
		}
		if i < len(argExprs) {
			applyHelperArgOut(env, res, argExprs[i], outs[i])
		}
	}
}

func splitHelperRecvArgExprs(decl *ast.FuncDecl, call *ast.CallExpr, isMethodExpr bool) (ast.Expr, []ast.Expr) {
	if decl == nil || call == nil {
		return nil, nil
	}
	if decl.Recv != nil && isMethodExpr {
		if len(call.Args) == 0 {
			return nil, nil
		}
		return call.Args[0], call.Args[1:]
	}
	var recvExpr ast.Expr
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok {
		recvExpr = sel.X
	}
	return recvExpr, call.Args
}

func unwrapArgOutTarget(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return e
			}
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return e
		}
	}
}

func applyHelperArgOut(env *localEnv, res recvTypeResolver, argExpr ast.Expr, out localVal) {
	if env == nil || argExpr == nil || isEmptyLocalVal(out) {
		return
	}
	target := unwrapArgOutTarget(argExpr)
	if len(out.targets) > 0 || len(out.lockAliases) > 0 || len(out.tryLocks) > 0 {
		mergeCollectionTarget(env, res, target, localVal{
			targets:     out.targets,
			lockAliases: out.lockAliases,
			tryLocks:    out.tryLocks,
		})
	}
	if len(out.fields) > 0 {
		applyHelperArgFields(env, res, target, out.fields)
	}
}

func applyHelperArgFields(env *localEnv, res recvTypeResolver, target ast.Expr, fields map[string]localVal) {
	switch x := target.(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return
		}
		for fieldPath, fv := range fields {
			mergeSelectorFieldBinding(env, res, x.Name, fieldPath, fv)
		}
	case *ast.SelectorExpr:
		if root, basePath, _, ok := selectorFieldPath(x); ok && root != "_" {
			for fieldPath, fv := range fields {
				mergeSelectorFieldBinding(env, res, root, basePath+"."+fieldPath, fv)
			}
		}
	default:
		mergeCollectionTarget(env, res, target, localVal{fields: fields})
	}
}

func writeBindingsKey(b *strings.Builder, m map[string][]localTarget) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k, targets := range m {
		if len(targets) == 1 && targets[0].unknown {
			continue
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString("B:")
		b.WriteString(k)
		b.WriteByte('=')
		for i, t := range m[k] {
			if i > 0 {
				b.WriteByte('|')
			}
			b.WriteString(localTargetKey(t))
		}
		b.WriteByte(';')
	}
}

func localTargetKey(t localTarget) string {
	if t.unknown {
		return "?"
	}
	if t.fn != nil {
		return funcLitTargetKey(t)
	}
	if len(t.lockOps) > 0 {
		return fmt.Sprintf("op:%t:%t:%s", t.isUnlock, t.isRead, strings.Join(t.lockOps, ","))
	}
	prefix := "ex:"
	if t.isMethodExpr {
		prefix = "me:"
	}
	if impKey := importedTargetKey(t); impKey != "" {
		return prefix + impKey
	}
	if t.recvType != "" {
		return prefix + t.recvType + ":" + lockExprName(t.expr)
	}
	return prefix + lockExprName(t.expr)
}

func importedTargetKey(t localTarget) string {
	if t.imp == nil {
		return ""
	}
	sel, ok := unwrapCallFun(t.expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	if pkgPath, ok := t.imp.byAlias[id.Name]; ok {
		return pkgPath + "." + sel.Sel.Name
	}
	return ""
}

func funcLitTargetKey(t localTarget) string {
	var b strings.Builder
	fmt.Fprintf(&b, "fn:%p@%d", t.fn, t.closureHop)
	if ek := envMemoKey(t.closureEnv); ek != "" {
		b.WriteByte('[')
		b.WriteString(ek)
		b.WriteByte(']')
	}
	return b.String()
}

func envMemoKey(env *localEnv) string {
	if env == nil {
		return ""
	}
	var b strings.Builder
	for i, f := range env.frames {
		fk := frameMemoKey(f)
		if fk == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('/')
		}
		fmt.Fprintf(&b, "%d:%s", i, fk)
	}
	if env.caller != nil {
		if ck := envMemoKey(env.caller); ck != "" {
			b.WriteString("^(")
			b.WriteString(ck)
			b.WriteByte(')')
		}
	}
	return b.String()
}

func varTypesMemoKey(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(';')
	}
	return b.String()
}

func attachHelperClosureEnv(vals []localVal, owner *checkFuncInfo) ([]localVal, bool) {
	if len(vals) == 0 {
		return vals, false
	}
	out := make([]localVal, len(vals))
	hasClosure := false
	for i, v := range vals {
		var hc bool
		out[i], hc = attachValHelperClosureEnv(v, owner)
		hasClosure = hasClosure || hc
	}
	return out, hasClosure
}

func attachValHelperClosureEnv(v localVal, owner *checkFuncInfo) (localVal, bool) {
	if len(v.targets) == 0 {
		return v, false
	}
	var cloned []localTarget
	hasClosure := false
	for i, t := range v.targets {
		if t.fn == nil || t.closureHop < 0 || t.closureEnv != nil {
			continue
		}
		if cloned == nil {
			cloned = slices.Clone(v.targets)
		}
		hasClosure = true
		cloned[i].closureHop = t.closureHop + 1
		if t.closureHop == 0 {
			cloned[i].closureFn = owner
		}
	}
	if cloned != nil {
		v.targets = cloned
	}
	return v, hasClosure
}

func prepareClosureScope(tgt localTarget, curEnv *localEnv, curFn *checkFuncInfo, argVals []localVal) (*localEnv, *checkFuncInfo, []localVal, bool) {
	nextFn := curFn
	if tgt.closureFn != nil {
		nextFn = tgt.closureFn
	}
	if tgt.closureHop > 0 {
		hopEnv := curEnv.ancestor(tgt.closureHop)
		if hopEnv == nil {
			return curEnv, curFn, argVals, false
		}
		return hopEnv, nextFn, attachClosureEnv(argVals, curEnv, curFn), true
	}
	if tgt.closureHop < 0 {
		args, hasClosure := attachHelperClosureEnv(argVals, curFn)
		pkgEnv := newLocalEnv()
		if hasClosure && curEnv != nil {
			pkgEnv.caller = curEnv.clone()
		}
		return pkgEnv, nextFn, args, true
	}
	if tgt.closureEnv != nil {
		return tgt.closureEnv.clone(), nextFn, attachClosureEnv(argVals, curEnv, curFn), true
	}
	return curEnv, curFn, argVals, false
}

func restoreClosureScope(tgt localTarget, prevEnv, updated *localEnv) *localEnv {
	if tgt.closureHop > 0 {
		prevEnv.setAncestor(tgt.closureHop, updated)
		return prevEnv
	}
	if tgt.closureHop < 0 && updated != nil && updated.caller != nil {
		return updated.caller
	}
	return prevEnv
}

func attachClosureEnv(vals []localVal, env *localEnv, owner *checkFuncInfo) []localVal {
	if len(vals) == 0 || env == nil {
		return vals
	}
	out := make([]localVal, len(vals))
	for i, v := range vals {
		out[i] = attachValClosureEnv(v, env, owner)
	}
	return out
}

func attachValClosureEnv(v localVal, env *localEnv, owner *checkFuncInfo) localVal {
	if len(v.targets) == 0 {
		return v
	}
	var cloned []localTarget
	for i, t := range v.targets {
		if t.fn == nil || t.closureEnv != nil || t.closureHop != 0 {
			continue
		}
		if cloned == nil {
			cloned = slices.Clone(v.targets)
		}
		cloned[i].closureEnv = env.clone()
		cloned[i].closureFn = owner
	}
	if cloned != nil {
		v.targets = cloned
	}
	return v
}

func pkgVarFuncInfo(caller *checkFuncInfo, pv pkgVarInit) *checkFuncInfo {
	return &checkFuncInfo{
		dir:     caller.dir,
		file:    pv.file,
		name:    caller.name,
		imports: pv.imports,
	}
}

func writeStringSliceMapKey(b *strings.Builder, prefix string, m map[string][]string) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString(prefix)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strings.Join(m[k], ","))
		b.WriteByte(';')
	}
}

func (w *lockWalker) bindHelperEnv(decl *ast.FuncDecl, call *ast.CallExpr, captured *callArgBindings) *localEnv {
	env := newLocalEnv()
	if decl == nil || call == nil {
		return env
	}
	rawRecv := w.resolveRecvVals(call, captured)
	rawArgs := w.resolveCallArgVals(call.Args, captured)
	rawRecv, rawArgs = splitHelperRecvArgs(decl, rawRecv, rawArgs, isMethodExprBinding(w.recvResolver(), call, captured))
	hasClosure := false
	if decl.Recv != nil {
		recv, hc := attachHelperClosureEnv(rawRecv, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(env, decl.Recv, recv)
	}
	if decl.Type != nil {
		args, hc := attachHelperClosureEnv(rawArgs, w.fn)
		hasClosure = hasClosure || hc
		bindFieldListVals(env, decl.Type.Params, args)
		bindFieldListVals(env, decl.Type.Results, nil)
	}
	bindHelperParamAliases(env, decl)
	seedHelperPkgVars(env, w.env)
	if hasClosure && w.env != nil {
		env.caller = w.env.clone()
	}
	return env
}

func (w *lockWalker) resolveLockNames(raw string) []string {
	if raw == "" {
		return nil
	}
	if aliases, ok := w.env.lookupLockAliases(raw); ok {
		return slices.Clone(aliases)
	}
	if head, rest, ok := strings.Cut(raw, "."); ok {
		if aliases, ok := w.env.lookupLockAliases(head); ok {
			out := make([]string, 0, len(aliases))
			for _, a := range aliases {
				if a == "" {
					out = append(out, "")
					continue
				}
				out = append(out, a+"."+rest)
			}
			return out
		}
	}
	return []string{raw}
}

func (w *lockWalker) lockOps(call *ast.CallExpr) ([]string, bool, bool) {
	if sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr); ok && w.recvResolver().isLockTypeMethodExpr(sel) {
		if len(call.Args) != 1 {
			return nil, false, false
		}
		_, isUnlock, isRead, ok := lockMethodName(sel)
		if !ok {
			return nil, false, false
		}
		name := lockArgName(call.Args[0])
		if name == "" {
			return nil, false, false
		}
		return w.resolveLockNames(name), isUnlock, isRead
	}
	name, isUnlock, isRead := lockOpName(call)
	if name == "" {
		return nil, false, false
	}
	return w.resolveLockNames(name), isUnlock, isRead
}

func (w *lockWalker) tryLockRefs(e ast.Expr) []string {
	call, ok := unwrapCallFun(e).(*ast.CallExpr)
	if !ok {
		return nil
	}
	names, isRead, ok := w.tryLockCallOps(call)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n != "" {
			w.noteTaken(n)
			out = append(out, encodeTryLockRef(n, isRead))
		}
	}
	return out
}

func lockArgName(e ast.Expr) string {
	for {
		switch x := unwrapCallFun(e).(type) {
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				e = x.X
				continue
			}
			return ""
		case *ast.StarExpr:
			e = x.X
			continue
		default:
			return lockExprName(x)
		}
	}
}

func lockOpName(call *ast.CallExpr) (lockName string, isUnlock bool, isRead bool) {
	sel, ok := unwrapCallFun(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", false, false
	}
	name, unlock, read, _ := lockMethodName(sel)
	return name, unlock, read
}

func lockMethodName(sel *ast.SelectorExpr) (string, bool, bool, bool) {
	switch sel.Sel.Name {
	case "Lock", "TryLock":
		name := lockExprName(sel.X)
		return name, false, false, name != ""
	case "RLock", "TryRLock":
		name := lockExprName(sel.X)
		return name, false, true, name != ""
	case "Unlock":
		name := lockExprName(sel.X)
		return name, true, false, name != ""
	case "RUnlock":
		name := lockExprName(sel.X)
		return name, true, true, name != ""
	}
	return "", false, false, false
}

func lockExprName(e ast.Expr) string {
	switch x := unwrapCallFun(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return lockExprName(x.X)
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

func hasHeldLock(held map[string]int, want string) bool {
	for h, n := range held {
		if n > 0 && lockMatches(h, want) {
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
	if file == nil {
		return
	}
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

func evalForbidPattern(fsys fs.FS, spec CheckSpec, scope []string, langs []LanguageAdapter) []string {
	if _, err := regexp.Compile(spec.Pattern); err != nil {
		return []string{err.Error()}
	}
	re, err := regexp.Compile("(?m)" + spec.Pattern)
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
	matchedAnyFunc := spec.Func == ""
	for _, f := range files {
		src, err := fs.ReadFile(fsys, f)
		if err != nil {
			violations = append(violations, fmt.Sprintf("read %s: %v", f, err))
			continue
		}
		fileViolations, hitFunc := scanForbidPatternFile(f, src, spec, re, langs)
		matchedAnyFunc = matchedAnyFunc || hitFunc
		violations = append(violations, fileViolations...)
	}
	if !matchedAnyFunc {
		return append(violations, fmt.Sprintf("target function %q not found", spec.Func))
	}
	return violations
}

func scanForbidPatternFile(f string, src []byte, spec CheckSpec, re *regexp.Regexp, langs []LanguageAdapter) ([]string, bool) {
	ad := adapterForPath(langs, f)
	scan := src
	if ad != nil && !patternTargetsComment(ad, spec.Pattern) {
		scan = ad.BlankComments(f, src)
	}
	spans, hitFunc := matchingFuncSpans(ad, f, src, spec.Func)
	if !hitFunc {
		return nil, false
	}
	text := strings.ReplaceAll(string(scan), "\r\n", "\n")
	matches := re.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return nil, hitFunc
	}
	lineStarts := lineStartOffsets(text)
	seenLine := map[int]bool{}
	var violations []string
	for _, m := range matches {
		startLine := offsetToLine(lineStarts, m[0])
		endOff := m[0]
		if m[1] > m[0] {
			endOff = m[1] - 1
		}
		endLine := offsetToLine(lineStarts, endOff)
		if spec.Func != "" && !matchInFuncSpans(spans, startLine, endLine) {
			continue
		}
		if !seenLine[startLine] {
			seenLine[startLine] = true
			violations = append(violations, fmt.Sprintf("%s:%d: forbidden pattern %q", f, startLine, spec.Pattern))
		}
	}
	return violations, hitFunc
}

func lineStartOffsets(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func offsetToLine(lineStarts []int, off int) int {
	idx, exact := slices.BinarySearch(lineStarts, off)
	if exact {
		return idx + 1
	}
	return idx
}

func matchingFuncSpans(ad LanguageAdapter, f string, src []byte, target string) ([]FuncSpan, bool) {
	if target == "" {
		return nil, true
	}
	if ad == nil {
		return nil, false
	}
	var spans []FuncSpan
	for _, sp := range ad.FuncSpans(f, src) {
		if funcSpanMatchesTarget(sp.Name, target) {
			spans = append(spans, sp)
		}
	}
	return spans, len(spans) > 0
}

func funcSpanMatchesTarget(spanName, want string) bool {
	if spanName == want {
		return true
	}
	if !strings.Contains(want, ".") {
		if _, after, ok := strings.Cut(spanName, "."); ok && after == want {
			return true
		}
	}
	return false
}

func matchInFuncSpans(spans []FuncSpan, startLine, endLine int) bool {
	for _, sp := range spans {
		if startLine >= sp.Start && endLine <= sp.End {
			return true
		}
	}
	return false
}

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
