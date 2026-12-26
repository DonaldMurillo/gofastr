package primitives

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
)

// FuncSpan locates a named function, method, or class declaration by 1-based lines.
type FuncSpan struct {
	Name       string
	Start, End int
}

// IndexedSymbol is one source declaration indexed for Pass-1 grounding.
type IndexedSymbol struct {
	Name   string
	IsTest bool
}

// LanguageAdapter plugs language-specific source understanding into the
// primitives engine.
type LanguageAdapter interface {
	Name() string
	Extensions() []string
	IsTestFile(rel string) bool
	BlankComments(rel string, src []byte) []byte
	FuncSpans(rel string, src []byte) []FuncSpan
	IndexSymbols(rel string, src []byte) []IndexedSymbol
	APISurface(trigger string, src []byte) (string, bool)
}

// DefaultLanguages returns the built-in zero-dependency adapters for Go,
// JavaScript/TypeScript, Python, and Rust.
func DefaultLanguages() []LanguageAdapter {
	return []LanguageAdapter{GoAdapter(), JSAdapter(), PythonAdapter(), RustAdapter()}
}

func resolveAdapters(custom []LanguageAdapter) []LanguageAdapter {
	base := DefaultLanguages()
	if len(custom) == 0 {
		return base
	}
	return append(base, custom...)
}

func adapterForPath(adapters []LanguageAdapter, rel string) LanguageAdapter {
	ext := strings.ToLower(path.Ext(rel))
	if ext == "" {
		return nil
	}
	for i := len(adapters) - 1; i >= 0; i-- {
		if slices.Contains(adapters[i].Extensions(), ext) {
			return adapters[i]
		}
	}
	return nil
}

func isTestSourcePath(adapters []LanguageAdapter, rel string) bool {
	if ad := adapterForPath(adapters, rel); ad != nil {
		return ad.IsTestFile(rel)
	}
	return strings.HasSuffix(rel, "_test.go")
}

func enclosingSpanAt(spans []FuncSpan, line int) string {
	best := ""
	bestWidth := 0
	for _, sp := range spans {
		if line >= sp.Start && line <= sp.End {
			width := sp.End - sp.Start
			if best == "" || width < bestWidth {
				best = sp.Name
				bestWidth = width
			}
		}
	}
	return best
}

func patternTargetsComment(ad LanguageAdapter, pattern string) bool {
	switch ad.Name() {
	case "python":
		return strings.Contains(pattern, "#")
	case "go", "js", "rust":
		return strings.Contains(pattern, "//") || strings.Contains(pattern, "/*")
	default:
		return strings.Contains(pattern, "//") || strings.Contains(pattern, "/*") || strings.Contains(pattern, "#")
	}
}

type goAdapter struct{}

// GoAdapter returns the built-in Go LanguageAdapter backed by go/parser.
func GoAdapter() LanguageAdapter { return goAdapter{} }

func (goAdapter) Name() string               { return "go" }
func (goAdapter) Extensions() []string       { return []string{".go"} }
func (goAdapter) IsTestFile(rel string) bool { return strings.HasSuffix(rel, "_test.go") }

func (goAdapter) BlankComments(rel string, src []byte) []byte {
	return blankGoComments(rel, src)
}

func (goAdapter) FuncSpans(rel string, src []byte) []FuncSpan {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []FuncSpan
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fn.Name.Name
		if recv := recvTypeName(fn); recv != "" {
			name = recv + "." + name
		}
		out = append(out, FuncSpan{
			Name:  name,
			Start: fset.Position(fn.Pos()).Line,
			End:   fset.Position(fn.End()).Line,
		})
	}
	return out
}

func (goAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	if strings.HasSuffix(rel, "_test.go") {
		return goTestSymbols(f)
	}
	return goDeclSymbols(f)
}

func (goAdapter) APISurface(trigger string, src []byte) (string, bool) {
	switch trigger {
	case TriggerExportedAPI:
		return exportedAPISignature(src), true
	case TriggerStructField:
		return structFieldsSignature(src), true
	default:
		return "", false
	}
}

func goTestSymbols(f *ast.File) []IndexedSymbol {
	var out []IndexedSymbol
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if nm := fn.Name.Name; isTestName(nm) || isFuzzName(nm) {
			out = append(out, IndexedSymbol{Name: nm, IsTest: true})
		}
	}
	return out
}

func goDeclSymbols(f *ast.File) []IndexedSymbol {
	pkgName := f.Name.Name
	var out []IndexedSymbol
	add := func(name string) { out = append(out, IndexedSymbol{Name: name}) }
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			nm := d.Name.Name
			add(nm)
			add(pkgName + "." + nm)
			if recv := recvTypeName(d); recv != "" {
				add(recv + "." + nm)
			}
		case *ast.GenDecl:
			out = append(out, goGenDeclSymbols(d, pkgName)...)
		}
	}
	return out
}

func goGenDeclSymbols(d *ast.GenDecl, pkgName string) []IndexedSymbol {
	var out []IndexedSymbol
	add := func(name string) { out = append(out, IndexedSymbol{Name: name}) }
	for _, sp := range d.Specs {
		switch s := sp.(type) {
		case *ast.TypeSpec:
			nm := s.Name.Name
			add(nm)
			add(pkgName + "." + nm)
			out = append(out, goStructFieldSymbols(s)...)
		case *ast.ValueSpec:
			for _, nm := range s.Names {
				add(nm.Name)
				add(pkgName + "." + nm.Name)
			}
		}
	}
	return out
}

func goStructFieldSymbols(s *ast.TypeSpec) []IndexedSymbol {
	st, ok := s.Type.(*ast.StructType)
	if !ok || st.Fields == nil {
		return nil
	}
	var out []IndexedSymbol
	for _, fld := range st.Fields.List {
		for _, fn := range fld.Names {
			out = append(out, IndexedSymbol{Name: s.Name.Name + "." + fn.Name})
		}
	}
	return out
}

type cCommentOpts struct {
	backtickStrings bool
	jsRegexLiterals bool
	nestedBlock     bool
	rustLifetimes   bool
	rustRawStrings  bool
}

var (
	jsCommentOpts   = cCommentOpts{backtickStrings: true, jsRegexLiterals: true}
	rustCommentOpts = cCommentOpts{nestedBlock: true, rustLifetimes: true, rustRawStrings: true}
)

func blankCStyleComments(src []byte, opts cCommentOpts) []byte {
	out := slices.Clone(src)
	for i := 0; i < len(out); {
		i = stepCStyleToken(out, i, opts)
	}
	return out
}

func stepCStyleToken(out []byte, i int, opts cCommentOpts) int {
	if opts.rustRawStrings {
		if next, ok := skipRustRawString(out, i); ok {
			return next
		}
	}
	c := out[i]
	if c == '"' || (c == '`' && opts.backtickStrings) {
		return skipQuoted(out, i, c)
	}
	if c == '\'' {
		if opts.rustLifetimes && !isRustCharLit(out, i) {
			return i + 1
		}
		return skipQuoted(out, i, '\'')
	}
	if c == '/' {
		return stepSlashToken(out, i, opts)
	}
	return i + 1
}

func stepSlashToken(out []byte, i int, opts cCommentOpts) int {
	if i+1 < len(out) {
		if out[i+1] == '/' {
			return blankLineComment(out, i)
		}
		if out[i+1] == '*' {
			return blankBlockComment(out, i, opts.nestedBlock)
		}
	}
	if opts.jsRegexLiterals {
		if next, ok := skipJSRegexLit(out, i); ok {
			return next
		}
	}
	return i + 1
}

func skipRustRawString(b []byte, start int) (int, bool) {
	pos := start
	if b[pos] == 'b' && pos+1 < len(b) && b[pos+1] == 'r' {
		pos++
	}
	if b[pos] != 'r' || (start > 0 && isIdentByte(b[start-1])) {
		return 0, false
	}
	j := pos + 1
	for j < len(b) && b[j] == '#' {
		j++
	}
	if j >= len(b) || b[j] != '"' {
		return 0, false
	}
	hashes := j - (pos + 1)
	return scanRustRawEnd(b, j+1, hashes), true
}

func scanRustRawEnd(b []byte, start, hashes int) int {
	for i := start; i < len(b); i++ {
		if b[i] == '"' && hasTrailingHashes(b, i+1, hashes) {
			return i + 1 + hashes
		}
	}
	return len(b)
}

func hasTrailingHashes(b []byte, start, count int) bool {
	if start+count > len(b) {
		return false
	}
	for k := 0; k < count; k++ {
		if b[start+k] != '#' {
			return false
		}
	}
	return true
}

func skipJSRegexLit(b []byte, start int) (int, bool) {
	if !canStartJSRegex(b, start) {
		return 0, false
	}
	inClass := false
	for i := start + 1; i < len(b); i++ {
		c := b[i]
		if c == '\n' {
			return 0, false
		}
		if c == '\\' {
			i++
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			return i + 1, true
		}
	}
	return 0, false
}

var jsRegexPrevKeywords = []string{
	"return", "throw", "case", "in", "of", "typeof", "void", "delete", "await", "yield", "new",
}

func canStartJSRegex(b []byte, pos int) bool {
	i := pos - 1
	for i >= 0 && (b[i] == ' ' || b[i] == '\t') {
		i--
	}
	if i < 0 || b[i] == '\n' {
		return true
	}
	if strings.ContainsRune("=(,[{:;!&|?+-*%^~<>", rune(b[i])) {
		return true
	}
	end := i + 1
	for i >= 0 && isIdentByte(b[i]) {
		i--
	}
	return slices.Contains(jsRegexPrevKeywords, string(b[i+1:end]))
}

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func skipQuoted(b []byte, start int, quote byte) int {
	for i := start + 1; i < len(b); i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == quote {
			return i + 1
		}
	}
	return len(b)
}

func isRustCharLit(b []byte, start int) bool {
	if start+2 >= len(b) {
		return false
	}
	if b[start+1] == '\\' {
		for j := start + 2; j < min(len(b), start+10); j++ {
			if b[j] == '\'' {
				return true
			}
		}
		return false
	}
	return b[start+2] == '\''
}

func blankLineComment(b []byte, start int) int {
	i := start
	for i < len(b) && b[i] != '\n' {
		b[i] = ' '
		i++
	}
	return i
}

func blankBlockComment(b []byte, start int, nested bool) int {
	b[start], b[start+1] = ' ', ' '
	depth := 1
	i := start + 2
	for i < len(b) && depth > 0 {
		if nested && b[i] == '/' && i+1 < len(b) && b[i+1] == '*' {
			b[i], b[i+1] = ' ', ' '
			depth++
			i += 2
			continue
		}
		if b[i] == '*' && i+1 < len(b) && b[i+1] == '/' {
			b[i], b[i+1] = ' ', ' '
			depth--
			i += 2
			continue
		}
		if b[i] != '\n' {
			b[i] = ' '
		}
		i++
	}
	return i
}

func blankHashComments(src []byte) []byte {
	out := slices.Clone(src)
	i := 0
	for i < len(out) {
		c := out[i]
		if c == '"' || c == '\'' {
			if i+2 < len(out) && out[i+1] == c && out[i+2] == c {
				i = skipTripleQuoted(out, i, c)
			} else {
				i = skipQuoted(out, i, c)
			}
			continue
		}
		if c == '#' {
			i = blankLineComment(out, i)
			continue
		}
		i++
	}
	return out
}

func skipTripleQuoted(b []byte, start int, quote byte) int {
	for i := start + 3; i < len(b); i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == quote && i+2 < len(b) && b[i+1] == quote && b[i+2] == quote {
			return i + 3
		}
	}
	return len(b)
}

func splitLines(src []byte) []string {
	return strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
}

func findBraceOpen(lines []string, start int, opts cCommentOpts) (int, bool) {
	for i := start; i < len(lines); i++ {
		if open, stop := scanLineBraceOpen([]byte(lines[i]), opts); open || stop {
			return i, open
		}
	}
	return -1, false
}

func scanLineBraceOpen(b []byte, opts cCommentOpts) (open, stop bool) {
	for j := 0; j < len(b); {
		if next, ok := skipCodeString(b, j, opts); ok {
			j = next
			continue
		}
		if b[j] == '{' {
			return true, false
		}
		if b[j] == ';' {
			return false, true
		}
		j++
	}
	return false, false
}

func braceBlockEnd(lines []string, startIdx int, opts cCommentOpts) int {
	depth := 0
	opened := false
	for i := startIdx; i < len(lines); i++ {
		if scanLineBraces([]byte(lines[i]), opts, &depth, &opened) {
			return i + 1
		}
	}
	return startIdx + 1
}

func scanLineBraces(b []byte, opts cCommentOpts, depth *int, opened *bool) bool {
	for j := 0; j < len(b); {
		if next, ok := skipCodeString(b, j, opts); ok {
			j = next
			continue
		}
		switch b[j] {
		case '{':
			*depth++
			*opened = true
		case '}':
			*depth--
			if *opened && *depth <= 0 {
				return true
			}
		}
		j++
	}
	return false
}

func skipCodeString(b []byte, j int, opts cCommentOpts) (int, bool) {
	if opts.rustRawStrings {
		if next, ok := skipRustRawString(b, j); ok {
			return next, true
		}
	}
	c := b[j]
	if c == '"' || (c == '`' && opts.backtickStrings) {
		return skipQuoted(b, j, c), true
	}
	if c == '\'' {
		if opts.rustLifetimes && !isRustCharLit(b, j) {
			return 0, false
		}
		return skipQuoted(b, j, '\''), true
	}
	if c == '/' && opts.jsRegexLiterals {
		return skipJSRegexLit(b, j)
	}
	return 0, false
}

func collectSigHeader(lines []string, start int, stopChar byte, opts cCommentOpts) (string, int) {
	var parts []string
	paren := 0
	for i := start; i < len(lines); i++ {
		chunk, done := scanHeaderLine([]byte(lines[i]), stopChar, opts, &paren)
		if norm := strings.Join(strings.Fields(chunk), " "); norm != "" {
			parts = append(parts, norm)
		}
		if done || paren <= 0 {
			return strings.Join(parts, " "), i
		}
	}
	return strings.Join(parts, " "), len(lines) - 1
}

func scanHeaderLine(b []byte, stopChar byte, opts cCommentOpts, paren *int) (string, bool) {
	for j := 0; j < len(b); {
		if next, ok := skipCodeString(b, j, opts); ok {
			j = next
			continue
		}
		switch b[j] {
		case '(':
			*paren++
		case ')':
			*paren--
		case stopChar:
			if *paren <= 0 {
				if stopChar == ':' {
					return string(b[:j+1]), true
				}
				return string(b[:j]), true
			}
		}
		j++
	}
	return string(b), false
}

var (
	reJSFunc       = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:<[^>]*>)?\s*\(`)
	reJSVarStart   = regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(.*)$`)
	reJSIdentArrow = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*\s*=>`)
	reJSClass      = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSMethod     = regexp.MustCompile(`^\s*(?:(?:public|protected|private|readonly|static|async|override|get|set)\s+)*([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:<[^>]*>)?\s*\(`)
	reJSPrivate    = regexp.MustCompile(`^\s*(?:private\b|#)`)
	reJSType       = regexp.MustCompile(`^\s*(?:export\s+)?(?:interface|type)\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSExport     = regexp.MustCompile(`^\s*export\s+`)
	reJSTest       = regexp.MustCompile(`(?:\.(?:test|spec)\.(?:[cm]?js|tsx?|jsx)$)`)
	jsMethodSkip   = []string{"if", "for", "while", "switch", "catch", "return", "new", "super", "function"}
)

type jsAdapter struct{}

// JSAdapter returns the built-in JavaScript/TypeScript LanguageAdapter.
func JSAdapter() LanguageAdapter { return jsAdapter{} }

func (jsAdapter) Name() string { return "js" }
func (jsAdapter) Extensions() []string {
	return []string{".js", ".mjs", ".cjs", ".ts", ".mts", ".tsx", ".jsx"}
}

func (jsAdapter) IsTestFile(rel string) bool {
	return strings.HasPrefix(rel, "__tests__/") || strings.Contains(rel, "/__tests__/") || reJSTest.MatchString(rel)
}

func (jsAdapter) BlankComments(_ string, src []byte) []byte {
	return blankCStyleComments(src, jsCommentOpts)
}

func (a jsAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := splitLines(a.BlankComments("", src))
	var out []FuncSpan
	curClass := ""
	classEnd, methodEnd := 0, 0
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		if lineNo > classEnd {
			curClass = ""
		}
		if m := reJSClass.FindStringSubmatch(lines[i]); m != nil {
			curClass = m[1]
			classEnd = jsDeclBlockEnd(lines, i)
			methodEnd = 0
			out = append(out, FuncSpan{Name: curClass, Start: lineNo, End: classEnd})
			continue
		}
		if sp, ok := jsNonClassSpan(lines, i, curClass, &methodEnd); ok {
			out = append(out, sp)
		}
	}
	return out
}

func jsNonClassSpan(lines []string, i int, curClass string, methodEnd *int) (FuncSpan, bool) {
	lineNo := i + 1
	if nm, end, ok := jsArrowSpan(lines, i); ok {
		return FuncSpan{Name: nm, Start: lineNo, End: end}, true
	}
	classForMethod := ""
	if curClass != "" && lineNo > *methodEnd {
		classForMethod = curClass
	}
	nm := jsSpanName(lines[i], classForMethod)
	if nm == "" {
		return FuncSpan{}, false
	}
	end := jsDeclBlockEnd(lines, i)
	if classForMethod != "" && strings.HasPrefix(nm, curClass+".") {
		*methodEnd = end
	}
	return FuncSpan{Name: nm, Start: lineNo, End: end}, true
}

func jsDeclBlockEnd(lines []string, i int) int {
	if openIdx, ok := findBraceOpen(lines, i, jsCommentOpts); ok {
		return braceBlockEnd(lines, openIdx, jsCommentOpts)
	}
	return i + 1
}

func jsArrowSpan(lines []string, i int) (string, int, bool) {
	m := reJSVarStart.FindStringSubmatch(lines[i])
	if m == nil {
		return "", 0, false
	}
	rhs := stripLeadingAngleGroup(strings.TrimSpace(m[2]))
	if reJSIdentArrow.MatchString(rhs) {
		return m[1], jsArrowEnd(lines, i), true
	}
	if !strings.HasPrefix(rhs, "(") {
		return "", 0, false
	}
	header, endIdx := collectSigHeader(lines, i, '{', jsCommentOpts)
	if !strings.Contains(header, "=>") {
		return "", 0, false
	}
	return m[1], jsArrowEnd(lines, endIdx), true
}

func jsArrowEnd(lines []string, headerEnd int) int {
	if openIdx, ok := findBraceOpen(lines, headerEnd, jsCommentOpts); ok {
		return braceBlockEnd(lines, openIdx, jsCommentOpts)
	}
	return headerEnd + 1
}

func jsSpanName(line, curClass string) string {
	if m := reJSFunc.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	if curClass != "" {
		if nm := jsClassMethodName(line); nm != "" {
			return curClass + "." + nm
		}
	}
	return ""
}

func jsClassMethodName(line string) string {
	m := reJSMethod.FindStringSubmatch(line)
	if m == nil || slices.Contains(jsMethodSkip, m[1]) {
		return ""
	}
	return m[1]
}

func (a jsAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	return indexSpanAndTypeSymbols(a, rel, src, reJSType)
}

func (a jsAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := splitLines(a.BlankComments("", src))
	switch trigger {
	case TriggerExportedAPI:
		return jsExportedSurface(lines), true
	case TriggerStructField:
		return braceFieldsSurface(lines, reJSType, jsCommentOpts), true
	default:
		return "", false
	}
}

func jsExportedSurface(lines []string) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		if !reJSExport.MatchString(lines[i]) {
			continue
		}
		if m := reJSClass.FindStringSubmatch(lines[i]); m != nil {
			if openIdx, ok := findBraceOpen(lines, i, jsCommentOpts); ok {
				items, end := jsExportedClassSurface(lines, i, openIdx, m[1])
				out = append(out, items...)
				i = end - 1
				continue
			}
		}
		if reJSType.MatchString(lines[i]) {
			if openIdx, ok := findBraceOpen(lines, i, jsCommentOpts); ok {
				end := braceBlockEnd(lines, openIdx, jsCommentOpts)
				out = append(out, normalizeBlockLines(lines[i:end]))
				i = end - 1
				continue
			}
		}
		header, endIdx := collectSigHeader(lines, i, '{', jsCommentOpts)
		out = append(out, header)
		i = endIdx
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func jsExportedClassSurface(lines []string, start, openIdx int, className string) ([]string, int) {
	end := braceBlockEnd(lines, openIdx, jsCommentOpts)
	header, _ := collectSigHeader(lines, start, '{', jsCommentOpts)
	out := []string{header}
	for j := openIdx + 1; j < end-1; j++ {
		if jsClassMethodName(lines[j]) == "" {
			continue
		}
		mHeader, endIdx := collectSigHeader(lines, j, '{', jsCommentOpts)
		if !reJSPrivate.MatchString(lines[j]) {
			out = append(out, className+"."+mHeader)
		}
		if bodyEnd := jsDeclBlockEnd(lines, j); bodyEnd > endIdx+1 {
			j = bodyEnd - 1
		} else {
			j = endIdx
		}
	}
	return out, end
}

var (
	rePyDef   = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	rePyClass = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	rePyField = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*:\s*([^=#]+)`)
	rePyConst = regexp.MustCompile(`^([A-Z][A-Z0-9_]*)\s*(?::[^=]+)?=\s*(.+)$`)
)

type pyAdapter struct{}

// PythonAdapter returns the built-in Python LanguageAdapter.
func PythonAdapter() LanguageAdapter { return pyAdapter{} }

func (pyAdapter) Name() string         { return "python" }
func (pyAdapter) Extensions() []string { return []string{".py"} }

func (pyAdapter) IsTestFile(rel string) bool {
	base := path.Base(rel)
	return strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py")
}

func (pyAdapter) BlankComments(_ string, src []byte) []byte {
	return blankHashComments(src)
}

func pyHeaderAndEnd(lines []string, start, baseIndent int) (string, int, int) {
	header, headerEnd := collectSigHeader(lines, start, ':', cCommentOpts{})
	return header, headerEnd, pyBlockEnd(lines, headerEnd, baseIndent)
}

func (a pyAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := splitLines(a.BlankComments("", src))
	var out []FuncSpan
	curClass := ""
	classIndent := -1
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		indent := leadingSpaces(line)
		if strings.TrimSpace(line) != "" && indent <= classIndent {
			curClass = ""
			classIndent = -1
		}
		if m := rePyClass.FindStringSubmatch(line); m != nil {
			curClass = m[2]
			classIndent = len(m[1])
			_, headerEnd, end := pyHeaderAndEnd(lines, i, classIndent)
			out = append(out, FuncSpan{Name: curClass, Start: i + 1, End: end})
			i = headerEnd
			continue
		}
		if m := rePyDef.FindStringSubmatch(line); m != nil {
			nm := m[2]
			if curClass != "" && len(m[1]) > classIndent {
				nm = curClass + "." + nm
			}
			_, headerEnd, end := pyHeaderAndEnd(lines, i, len(m[1]))
			out = append(out, FuncSpan{Name: nm, Start: i + 1, End: end})
			i = headerEnd
		}
	}
	return out
}

func (a pyAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	spans := a.FuncSpans(rel, src)
	isTest := a.IsTestFile(rel)
	var out []IndexedSymbol
	for _, sp := range spans {
		if isTest {
			if strings.HasPrefix(sp.Name, "test_") {
				out = append(out, IndexedSymbol{Name: sp.Name, IsTest: true})
			}
			continue
		}
		out = append(out, IndexedSymbol{Name: sp.Name})
	}
	return out
}

func (a pyAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := splitLines(a.BlankComments("", src))
	switch trigger {
	case TriggerExportedAPI:
		return pyExportedSurface(lines), true
	case TriggerStructField:
		return pyClassFieldsSurface(lines), true
	default:
		return "", false
	}
}

func pyExportedSurface(lines []string) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if len(line) == 0 || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if m := rePyDef.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "_") {
			header, endIdx := collectSigHeader(lines, i, ':', cCommentOpts{})
			out = append(out, header)
			i = endIdx
		} else if m := rePyClass.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "_") {
			header, headerEnd, end := pyHeaderAndEnd(lines, i, 0)
			out = append(out, header)
			out = append(out, pyClassPublicMethods(m[2], lines[headerEnd+1:end])...)
			i = headerEnd
		} else if rePyConst.MatchString(line) {
			out = append(out, strings.Join(strings.Fields(line), " "))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func pyClassPublicMethods(className string, bodyLines []string) []string {
	var out []string
	memberIndent := -1
	for i := 0; i < len(bodyLines); i++ {
		trimmed := strings.TrimSpace(bodyLines[i])
		if trimmed == "" {
			continue
		}
		ind := leadingSpaces(bodyLines[i])
		if memberIndent < 0 {
			memberIndent = ind
		}
		if ind != memberIndent {
			continue
		}
		if m := rePyDef.FindStringSubmatch(bodyLines[i]); m != nil && isPyPublicMethod(m[2]) {
			header, endIdx := collectSigHeader(bodyLines, i, ':', cCommentOpts{})
			out = append(out, className+"."+header)
			i = endIdx
		}
	}
	return out
}

func isPyPublicMethod(name string) bool {
	return !strings.HasPrefix(name, "_") || (strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"))
}

func pyClassFieldsSurface(lines []string) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		m := rePyClass.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		_, headerEnd, end := pyHeaderAndEnd(lines, i, len(m[1]))
		out = append(out, pyBodyFields(m[2], lines[headerEnd+1:end])...)
		i = headerEnd
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func pyBodyFields(className string, bodyLines []string) []string {
	var out []string
	fieldIndent := -1
	for _, body := range bodyLines {
		trimmed := strings.TrimSpace(body)
		if trimmed == "" {
			continue
		}
		ind := leadingSpaces(body)
		if fieldIndent < 0 {
			fieldIndent = ind
		}
		if ind != fieldIndent || strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "async def ") {
			continue
		}
		if fm := rePyField.FindStringSubmatch(trimmed); fm != nil {
			out = append(out, className+"."+fm[1]+":"+strings.TrimSpace(fm[2]))
		}
	}
	return out
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && (line[n] == ' ' || line[n] == '\t') {
		n++
	}
	return n
}

func pyBlockEnd(lines []string, startIdx, baseIndent int) int {
	last := startIdx + 1
	for i := startIdx + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if leadingSpaces(lines[i]) <= baseIndent {
			break
		}
		last = i + 1
	}
	return last
}

var (
	reRsFn         = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsType       = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsAPIBlock   = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsFieldBlock = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsIdent      = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)`)
	reRsPub        = regexp.MustCompile(`^\s*pub\b`)
)

type rustAdapter struct{}

// RustAdapter returns the built-in Rust LanguageAdapter.
func RustAdapter() LanguageAdapter { return rustAdapter{} }

func (rustAdapter) Name() string         { return "rust" }
func (rustAdapter) Extensions() []string { return []string{".rs"} }

func (rustAdapter) IsTestFile(rel string) bool {
	return strings.HasSuffix(rel, "_test.rs") || strings.HasPrefix(rel, "tests/") || strings.Contains(rel, "/tests/")
}

func (rustAdapter) BlankComments(_ string, src []byte) []byte {
	return blankCStyleComments(src, rustCommentOpts)
}

func (a rustAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := splitLines(a.BlankComments("", src))
	var out []FuncSpan
	curImpl := ""
	implEnd := 0
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		if lineNo > implEnd {
			curImpl = ""
		}
		if target, openIdx, ok := rustImplHeader(lines, i); ok {
			curImpl = target
			implEnd = braceBlockEnd(lines, openIdx, rustCommentOpts)
			i = openIdx
			continue
		}
		if m := reRsFn.FindStringSubmatch(lines[i]); m != nil {
			nm := m[1]
			if curImpl != "" {
				nm = curImpl + "." + nm
			}
			end := lineNo
			if openIdx, ok := findBraceOpen(lines, i, rustCommentOpts); ok {
				end = braceBlockEnd(lines, openIdx, rustCommentOpts)
			}
			out = append(out, FuncSpan{Name: nm, Start: lineNo, End: end})
		}
	}
	return out
}

func rustImplHeader(lines []string, i int) (string, int, bool) {
	s := strings.TrimSpace(lines[i])
	if !strings.HasPrefix(s, "impl") || (len(s) > 4 && isIdentByte(s[4])) {
		return "", 0, false
	}
	openIdx, ok := findBraceOpen(lines, i, rustCommentOpts)
	if !ok {
		return "", 0, false
	}
	target := rustImplTarget(normalizeBlockLines(lines[i : openIdx+1]))
	return target, openIdx, target != ""
}

func rustImplTarget(line string) string {
	s := strings.TrimSpace(line)
	if !strings.HasPrefix(s, "impl") || (len(s) > 4 && isIdentByte(s[4])) {
		return ""
	}
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.Index(s, " where "); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "impl"))
	s = stripLeadingAngleGroup(s)
	if afterFor, ok := splitTopLevelFor(s); ok {
		s = afterFor
	}
	if idx := strings.LastIndex(s, "::"); idx >= 0 {
		s = s[idx+2:]
	}
	if m := reRsIdent.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return m[1]
	}
	return ""
}

func stripLeadingAngleGroup(s string) string {
	if !strings.HasPrefix(s, "<") {
		return s
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '<' {
			depth++
		} else if s[i] == '>' {
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[i+1:])
			}
		}
	}
	return s
}

func splitTopLevelFor(s string) (string, bool) {
	depth := 0
	for i := 0; i+5 <= len(s); i++ {
		if s[i] == '<' {
			depth++
		} else if s[i] == '>' {
			depth--
		} else if depth == 0 && s[i:i+5] == " for " {
			return strings.TrimSpace(s[i+5:]), true
		}
	}
	return "", false
}

func (a rustAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	return indexSpanAndTypeSymbols(a, rel, src, reRsType)
}

func indexSpanAndTypeSymbols(a LanguageAdapter, rel string, src []byte, typeRe *regexp.Regexp) []IndexedSymbol {
	if a.IsTestFile(rel) {
		return nil
	}
	lines := splitLines(a.BlankComments(rel, src))
	var out []IndexedSymbol
	for _, sp := range a.FuncSpans(rel, src) {
		out = append(out, IndexedSymbol{Name: sp.Name})
	}
	for _, line := range lines {
		if m := typeRe.FindStringSubmatch(line); m != nil {
			out = append(out, IndexedSymbol{Name: m[1]})
		}
	}
	return out
}

func (a rustAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := splitLines(a.BlankComments("", src))
	switch trigger {
	case TriggerExportedAPI:
		return braceExportedSurface(lines, reRsPub, reRsAPIBlock, rustCommentOpts), true
	case TriggerStructField:
		return braceFieldsSurface(lines, reRsFieldBlock, rustCommentOpts), true
	default:
		return "", false
	}
}

func braceExportedSurface(lines []string, exportRe, fullBlockRe *regexp.Regexp, opts cCommentOpts) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		if !exportRe.MatchString(lines[i]) {
			continue
		}
		if fullBlockRe.MatchString(lines[i]) {
			if openIdx, ok := findBraceOpen(lines, i, opts); ok {
				end := braceBlockEnd(lines, openIdx, opts)
				out = append(out, normalizeBlockLines(lines[i:end]))
				i = end - 1
				continue
			}
		}
		header, endIdx := collectSigHeader(lines, i, '{', opts)
		out = append(out, header)
		i = endIdx
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func braceFieldsSurface(lines []string, headRe *regexp.Regexp, opts cCommentOpts) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		m := headRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		openIdx, ok := findBraceOpen(lines, i, opts)
		if !ok {
			continue
		}
		end := braceBlockEnd(lines, openIdx, opts)
		for _, bodyLine := range lines[openIdx+1 : max(openIdx+1, end-1)] {
			if fld := strings.Join(strings.Fields(bodyLine), " "); fld != "" {
				out = append(out, m[1]+"."+fld)
			}
		}
		i = end - 1
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func normalizeBlockLines(lines []string) string {
	parts := make([]string, 0, len(lines))
	for _, l := range lines {
		if s := strings.Join(strings.Fields(l), " "); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}
