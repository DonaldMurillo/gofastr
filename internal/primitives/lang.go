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
	nestedBlock     bool
	rustLifetimes   bool
}

func blankCStyleComments(src []byte, opts cCommentOpts) []byte {
	out := slices.Clone(src)
	for i := 0; i < len(out); {
		i = stepCStyleToken(out, i, opts)
	}
	return out
}

func stepCStyleToken(out []byte, i int, opts cCommentOpts) int {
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
	if c == '/' && i+1 < len(out) {
		if out[i+1] == '/' {
			return blankLineComment(out, i)
		}
		if out[i+1] == '*' {
			return blankBlockComment(out, i, opts.nestedBlock)
		}
	}
	return i + 1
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

func braceBlockEnd(lines []string, startIdx int) int {
	depth := 0
	opened := false
	for i := startIdx; i < len(lines); i++ {
		for j := 0; j < len(lines[i]); j++ {
			switch lines[i][j] {
			case '{':
				depth++
				opened = true
			case '}':
				depth--
				if opened && depth <= 0 {
					return i + 1
				}
			}
		}
	}
	return startIdx + 1
}

var (
	reJSFunc   = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*\(`)
	reJSArrow  = regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*=\s*(?:async\s+)?(?:\([^)]*\)|[A-Za-z_$][A-Za-z0-9_$]*)\s*=>`)
	reJSClass  = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSType   = regexp.MustCompile(`^\s*(?:export\s+)?(?:interface|type)\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSExport = regexp.MustCompile(`^\s*export\s+`)
	reJSTest   = regexp.MustCompile(`(?:\.(?:test|spec)\.(?:[cm]?js|tsx?|jsx)$)`)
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
	return blankCStyleComments(src, cCommentOpts{backtickStrings: true})
}

func (a jsAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
	var out []FuncSpan
	for i, line := range lines {
		if nm := jsDeclName(line); nm != "" {
			out = append(out, FuncSpan{Name: nm, Start: i + 1, End: braceBlockEnd(lines, i)})
		}
	}
	return out
}

func jsDeclName(line string) string {
	for _, re := range []*regexp.Regexp{reJSFunc, reJSArrow, reJSClass} {
		if m := re.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

func (a jsAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	if a.IsTestFile(rel) {
		return nil
	}
	lines := strings.Split(string(a.BlankComments(rel, src)), "\n")
	var out []IndexedSymbol
	for _, line := range lines {
		if nm := jsDeclName(line); nm != "" {
			out = append(out, IndexedSymbol{Name: nm})
			continue
		}
		if m := reJSType.FindStringSubmatch(line); m != nil {
			out = append(out, IndexedSymbol{Name: m[1]})
		}
	}
	return out
}

func (a jsAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
	switch trigger {
	case TriggerExportedAPI:
		return braceExportedSurface(lines, reJSExport, reJSType), true
	case TriggerStructField:
		return braceFieldsSurface(lines, reJSType), true
	default:
		return "", false
	}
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

func (a pyAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
	var out []FuncSpan
	curClass := ""
	classIndent := -1
	for i, line := range lines {
		indent := leadingSpaces(line)
		if strings.TrimSpace(line) != "" && indent <= classIndent {
			curClass = ""
			classIndent = -1
		}
		if m := rePyClass.FindStringSubmatch(line); m != nil {
			curClass = m[2]
			classIndent = len(m[1])
			out = append(out, FuncSpan{Name: curClass, Start: i + 1, End: pyBlockEnd(lines, i, classIndent)})
			continue
		}
		if m := rePyDef.FindStringSubmatch(line); m != nil {
			nm := m[2]
			if curClass != "" && len(m[1]) > classIndent {
				nm = curClass + "." + nm
			}
			out = append(out, FuncSpan{Name: nm, Start: i + 1, End: pyBlockEnd(lines, i, len(m[1]))})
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
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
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
	for _, line := range lines {
		if len(line) == 0 || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if m := rePyDef.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "_") {
			out = append(out, strings.Join(strings.Fields(line), " "))
		} else if m := rePyClass.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "_") {
			out = append(out, strings.Join(strings.Fields(line), " "))
		} else if m := rePyConst.FindStringSubmatch(line); m != nil {
			out = append(out, strings.Join(strings.Fields(line), " "))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func pyClassFieldsSurface(lines []string) string {
	var out []string
	for i, line := range lines {
		m := rePyClass.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		out = append(out, pyBodyFields(m[2], lines[i+1:pyBlockEnd(lines, i, len(m[1]))])...)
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
	reRsFn     = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsImpl   = regexp.MustCompile(`^\s*impl(?:<[^>]*>)?\s+(?:[A-Za-z0-9_:<>]+\s+for\s+)?([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsType   = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsStruct = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPub    = regexp.MustCompile(`^\s*pub\b`)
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
	return blankCStyleComments(src, cCommentOpts{nestedBlock: true, rustLifetimes: true})
}

func (a rustAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
	var out []FuncSpan
	curImpl := ""
	implEnd := 0
	for i, line := range lines {
		lineNo := i + 1
		if lineNo > implEnd {
			curImpl = ""
		}
		if m := reRsImpl.FindStringSubmatch(line); m != nil && strings.Contains(line, "{") {
			curImpl = m[1]
			implEnd = braceBlockEnd(lines, i)
			continue
		}
		if m := reRsFn.FindStringSubmatch(line); m != nil {
			nm := m[1]
			if curImpl != "" {
				nm = curImpl + "." + nm
			}
			out = append(out, FuncSpan{Name: nm, Start: lineNo, End: braceBlockEnd(lines, i)})
		}
	}
	return out
}

func (a rustAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	if a.IsTestFile(rel) {
		return nil
	}
	lines := strings.Split(string(a.BlankComments(rel, src)), "\n")
	var out []IndexedSymbol
	for _, sp := range a.FuncSpans(rel, src) {
		out = append(out, IndexedSymbol{Name: sp.Name})
	}
	for _, line := range lines {
		if m := reRsType.FindStringSubmatch(line); m != nil {
			out = append(out, IndexedSymbol{Name: m[1]})
		}
	}
	return out
}

func (a rustAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := strings.Split(string(a.BlankComments("", src)), "\n")
	switch trigger {
	case TriggerExportedAPI:
		return braceExportedSurface(lines, reRsPub, reRsStruct), true
	case TriggerStructField:
		return braceFieldsSurface(lines, reRsStruct), true
	default:
		return "", false
	}
}

func braceExportedSurface(lines []string, exportRe, fullBlockRe *regexp.Regexp) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		if !exportRe.MatchString(lines[i]) {
			continue
		}
		if fullBlockRe.MatchString(lines[i]) && strings.Contains(lines[i], "{") {
			end := braceBlockEnd(lines, i)
			out = append(out, normalizeBlockLines(lines[i:end]))
			i = end - 1
			continue
		}
		header := lines[i]
		if idx := strings.IndexByte(header, '{'); idx >= 0 {
			header = header[:idx]
		}
		out = append(out, strings.Join(strings.Fields(header), " "))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func braceFieldsSurface(lines []string, headRe *regexp.Regexp) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		m := headRe.FindStringSubmatch(lines[i])
		if m == nil || !strings.Contains(lines[i], "{") {
			continue
		}
		end := braceBlockEnd(lines, i)
		for _, bodyLine := range lines[i+1 : max(i+1, end-1)] {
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
