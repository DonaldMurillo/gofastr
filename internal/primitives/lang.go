package primitives

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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
	stripped := strings.ReplaceAll(pattern, "://", "")
	switch ad.Name() {
	case "python":
		return patternTargetsHashComment(pattern)
	case "go", "js", "rust":
		return strings.Contains(stripped, "//") || strings.Contains(stripped, "/*")
	default:
		return strings.Contains(stripped, "//") || strings.Contains(stripped, "/*") || patternTargetsHashComment(pattern)
	}
}

var reHexColorHash = regexp.MustCompile(`#(?:\\?[0-9a-fA-F]{3,8}|\[[0-9a-fA-F\\-]+\])`)

func patternTargetsHashComment(pattern string) bool {
	cleaned := reHexColorHash.ReplaceAllString(pattern, "")
	return strings.Contains(cleaned, "#")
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

type cStyleScanner struct {
	out          []byte
	opts         cCommentOpts
	blankStrings bool
	noCloseBrkAt int
	js           jsASIState
}

func blankCStyleComments(src []byte, opts cCommentOpts) []byte {
	s := cStyleScanner{out: slices.Clone(src), opts: opts, noCloseBrkAt: -1}
	s.scanRange(0, len(s.out))
	return s.out
}

func blankCStyleStructure(src []byte, opts cCommentOpts) []byte {
	s := cStyleScanner{out: slices.Clone(src), opts: opts, blankStrings: true, noCloseBrkAt: -1}
	s.scanRange(0, len(s.out))
	return s.out
}

func (s *cStyleScanner) scanRange(start, end int) {
	s.js.regexAllowed = true
	for i := start; i < end; {
		i = s.step(i)
	}
}

func (s *cStyleScanner) step(i int) int {
	if s.opts.rustRawStrings {
		if next, ok := skipRustRawString(s.out, i); ok {
			return s.finishStringSpan(i, next)
		}
	}
	switch s.out[i] {
	case '"':
		return s.finishStringSpan(i, skipQuoted(s.out, i, '"'))
	case '`':
		if s.opts.backtickStrings {
			end := s.scanJSTemplate(i)
			s.js.stepLiteral()
			return end
		}
	case '\'':
		return s.stepSingleQuote(i)
	case '/':
		return s.stepSlash(i)
	}
	if s.opts.jsRegexLiterals && !isSpaceByte(s.out[i]) {
		return s.js.stepToken(s.out, i)
	}
	return i + 1
}

func (s *cStyleScanner) finishStringSpan(start, end int) int {
	s.js.stepLiteral()
	if s.blankStrings {
		blankSpanKeepNewlines(s.out, start, end)
	}
	return end
}

func (s *cStyleScanner) stepSingleQuote(i int) int {
	if s.opts.rustLifetimes && !isRustCharLit(s.out, i) {
		return i + 1
	}
	return s.finishStringSpan(i, skipQuoted(s.out, i, '\''))
}

func (s *cStyleScanner) blankByte(i int) {
	if s.blankStrings && s.out[i] != '\n' {
		s.out[i] = ' '
	}
}

func (s *cStyleScanner) scanJSTemplate(start int) int {
	s.blankByte(start)
	for i := start + 1; i < len(s.out); {
		switch s.out[i] {
		case '\\':
			i = s.advanceTemplateEscape(i)
		case '`':
			s.blankByte(i)
			return i + 1
		case '$':
			if i+1 < len(s.out) && s.out[i+1] == '{' {
				s.blankByte(i)
				s.blankByte(i + 1)
				i = s.scanTemplateExpr(i + 2)
				continue
			}
			s.blankByte(i)
			i++
		default:
			s.blankByte(i)
			i++
		}
	}
	return len(s.out)
}

func (s *cStyleScanner) advanceTemplateEscape(i int) int {
	s.blankByte(i)
	if i+1 < len(s.out) {
		s.blankByte(i + 1)
		return i + 2
	}
	return i + 1
}

func (s *cStyleScanner) scanTemplateExpr(start int) int {
	s.js.stepByte('{')
	depth := 1
	for i := start; i < len(s.out); {
		switch s.out[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				s.blankByte(i)
				return i + 1
			}
		}
		i = s.step(i)
	}
	return len(s.out)
}

func (s *cStyleScanner) stepSlash(i int) int {
	if i+1 < len(s.out) {
		if s.out[i+1] == '/' {
			return blankLineComment(s.out, i)
		}
		if s.out[i+1] == '*' {
			return blankBlockComment(s.out, i, s.opts.nestedBlock)
		}
	}
	if s.opts.jsRegexLiterals {
		if s.js.regexAllowed {
			if next, ok := s.skipJSRegex(i); ok {
				return s.finishStringSpan(i, next)
			}
		}
		s.js.stepByte('/')
	}
	return i + 1
}

func (s *cStyleScanner) skipJSRegex(start int) (int, bool) {
	inClass := false
	for i := start + 1; i < len(s.out); i++ {
		switch s.out[i] {
		case '\n':
			s.noteUnclosedRegexClass(inClass, i)
			return 0, false
		case '\\':
			i++
		case '[':
			if i < s.noCloseBrkAt {
				return 0, false
			}
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				return i + 1, true
			}
		}
	}
	s.noteUnclosedRegexClass(inClass, len(s.out))
	return 0, false
}

func (s *cStyleScanner) noteUnclosedRegexClass(inClass bool, pos int) {
	if inClass {
		s.noCloseBrkAt = pos
	}
}

func blankSpanKeepNewlines(b []byte, start, end int) {
	for i := start; i < end && i < len(b); i++ {
		if b[i] != '\n' {
			b[i] = ' '
		}
	}
}

func skipRustRawString(b []byte, start int) (int, bool) {
	pos := start
	if (b[pos] == 'b' || b[pos] == 'c') && pos+1 < len(b) && b[pos+1] == 'r' {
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

var jsRegexPrevKeywords = []string{
	"return", "throw", "case", "in", "of", "typeof", "void", "delete",
	"await", "yield", "new", "else", "do", "export", "default",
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
		for j := start + 2; j < min(len(b), start+12); j++ {
			if b[j] == '\'' {
				return true
			}
			if b[j] == '\n' {
				return false
			}
		}
		return false
	}
	if b[start+1] == '\'' || b[start+1] == '\n' {
		return false
	}
	_, size := utf8.DecodeRune(b[start+1:])
	return start+1+size < len(b) && b[start+1+size] == '\''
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
	end, _ := scanBlockComment(b, start+2, 1, nested)
	blankSpanKeepNewlines(b, start, end)
	return end
}

func scanBlockComment(b []byte, at, depth int, nested bool) (int, int) {
	for i := at; i+1 < len(b); i++ {
		switch {
		case b[i] == '*' && b[i+1] == '/':
			depth--
			if depth == 0 {
				return i + 2, 0
			}
			i++
		case nested && b[i] == '/' && b[i+1] == '*':
			depth++
			i++
		}
	}
	return len(b), depth
}

func blankHashComments(src []byte) []byte {
	return scanPythonText(src, false)
}

func blankPythonStructure(src []byte) []byte {
	return scanPythonText(src, true)
}

func scanPythonText(src []byte, blankStrings bool) []byte {
	out := slices.Clone(src)
	for i := 0; i < len(out); {
		c := out[i]
		if c == '"' || c == '\'' {
			i = scanPythonQuoted(out, i, c, blankStrings)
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

func scanPythonQuoted(out []byte, i int, quote byte, blankStrings bool) int {
	width := 1
	if i+2 < len(out) && out[i+1] == quote && out[i+2] == quote {
		width = 3
	}
	var next int
	switch {
	case isPythonFString(out, i):
		next = scanPythonFString(out, i+width, out[i:i+width])
	case width == 3:
		next = skipTripleQuoted(out, i, quote)
	default:
		next = skipQuoted(out, i, quote)
	}
	if blankStrings {
		end := next
		if end >= i+2*width && bytes.HasSuffix(out[:end], out[i:i+width]) {
			end -= width
		}
		blankSpanKeepNewlines(out, i+width, end)
	}
	return next
}

func isPythonFString(src []byte, quote int) bool {
	start := quote
	for start > 0 && isIdentByte(src[start-1]) {
		start--
	}
	switch strings.ToLower(string(src[start:quote])) {
	case "f", "fr", "rf":
		return true
	}
	return false
}

func scanPythonFString(out []byte, start int, delim []byte) int {
	for i := start; i < len(out); i++ {
		switch {
		case bytes.HasPrefix(out[i:], delim):
			return i + len(delim)
		case out[i] == '\\' && i+1 < len(out) && out[i+1] != '{':
			i++
		case out[i] == '{' || out[i] == '}':
			if i+1 < len(out) && out[i+1] == out[i] {
				i++
			} else if out[i] == '{' {
				i = scanPythonField(out, i+1) - 1
			}
		}
	}
	return len(out)
}

func scanPythonField(out []byte, start int) int {
	depth := 0
	for i := start; i < len(out); i++ {
		switch out[i] {
		case '"', '\'':
			i = scanPythonQuoted(out, i, out[i], false) - 1
		case '#':
			i = blankLineComment(out, i) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return i + 1
			}
			depth--
		case ':':
			if depth == 0 {
				return scanPythonFormat(out, i+1)
			}
		}
	}
	return len(out)
}

func scanPythonFormat(out []byte, start int) int {
	for i := start; i < len(out); i++ {
		switch out[i] {
		case '{':
			i = scanPythonField(out, i+1) - 1
		case '}':
			return i + 1
		}
	}
	return len(out)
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

func findBraceOpen(structLines []string, start int) (int, bool) {
	paren, bracket := 0, 0
	for i := start; i < len(structLines); i++ {
		if i > start && paren == 0 && bracket == 0 && looksLikeNewDecl(structLines[i]) {
			return -1, false
		}
		foundBrace, foundSemi := scanBraceOpenLine(structLines[i], &paren, &bracket)
		if foundBrace {
			return i, true
		}
		if foundSemi {
			return -1, false
		}
	}
	return -1, false
}

func scanBraceOpenLine(line string, paren, bracket *int) (foundBrace, foundSemi bool) {
	for j := 0; j < len(line); j++ {
		ch := line[j]
		if *paren == 0 && *bracket == 0 {
			if ch == '{' {
				return true, false
			}
			if ch == ';' {
				return false, true
			}
		}
		updateParenBracket(ch, paren, bracket)
	}
	return false, false
}

func updateParenBracket(ch byte, paren, bracket *int) {
	switch ch {
	case '(':
		*paren++
	case ')':
		*paren = max(0, *paren-1)
	case '[':
		*bracket++
	case ']':
		*bracket = max(0, *bracket-1)
	}
}

func looksLikeNewDecl(line string) bool {
	s := strings.TrimSpace(line)
	for _, pref := range []string{
		"import ", "import{", "import*", "export ", "export{", "export*",
		"module.exports", "exports.", "exports[",
		"declare ", "abstract ", "function ", "function*", "async function ", "async function*", "class ",
		"interface ", "type ", "enum ", "namespace ", "module ", "const ", "let ", "var ",
		"pub ", "pub(", "use ", "fn ", "async fn ", "unsafe fn ", "safe fn ", "default ",
		"const fn ", "extern ", "unsafe extern ", "static ", "struct ", "union ", "trait ", "unsafe trait ",
		"impl ", "impl<", "unsafe impl ", "mod ", "macro_rules!", "#[", "#![",
	} {
		if strings.HasPrefix(s, pref) {
			return true
		}
	}
	return false
}

func braceBlockEnd(structLines []string, startIdx int) int {
	return braceBlockEndAt(structLines, startIdx, 0)
}

func braceBlockEndAt(structLines []string, startIdx, startCol int) int {
	end, _ := braceBlockEndPosAt(structLines, startIdx, startCol)
	return end
}

func braceBlockEndPosAt(structLines []string, startIdx, startCol int) (int, int) {
	depth := 0
	opened := false
	for i := startIdx; i < len(structLines); i++ {
		col := 0
		if i == startIdx && startCol > 0 {
			col = startCol
		}
		for j := col; j < len(structLines[i]); j++ {
			switch structLines[i][j] {
			case '{':
				depth++
				opened = true
			case '}':
				depth--
				if opened && depth <= 0 {
					return i + 1, j
				}
			}
		}
	}
	return startIdx + 1, -1
}

func collectSigHeader(lines, structLines []string, start int, stopChar byte) (string, int) {
	mode := apiSpaceRust
	if stopChar == ':' {
		mode = apiSpacePy
	}
	var chunks []string
	paren, bracket := 0, 0
	for i := start; i < len(lines); i++ {
		chunk, done := scanHeaderLine(lines[i], structLines[i], stopChar, &paren, &bracket)
		chunks = append(chunks, chunk)
		if done {
			return normalizeBlockLinesMode(chunks, mode), i
		}
		if paren == 0 && bracket == 0 && !headerContinuesNextLine(structLines, i, stopChar) {
			return normalizeBlockLinesMode(chunks, mode), i
		}
	}
	return normalizeBlockLinesMode(chunks, mode), len(lines) - 1
}

func headerContinuesNextLine(structLines []string, i int, stopChar byte) bool {
	if i+1 >= len(structLines) {
		return false
	}
	cur := strings.TrimSpace(structLines[i])
	if strings.HasSuffix(cur, ";") {
		return false
	}
	next := strings.TrimSpace(structLines[i+1])
	if next == "" || looksLikeNewDecl(next) {
		return false
	}
	if stopChar == '{' && (strings.HasPrefix(next, "->") || strings.HasPrefix(next, "where ") || next == "where" || strings.HasPrefix(next, "{") || strings.HasPrefix(next, "|") || strings.HasPrefix(next, "&") || strings.HasPrefix(next, ">")) {
		return true
	}
	for _, suf := range []string{"->", "=>", "where", ",", "|", "&", ":", "=", "<"} {
		if strings.HasSuffix(cur, suf) {
			return true
		}
	}
	return false
}

func scanHeaderLine(raw, structural string, stopChar byte, paren, bracket *int) (string, bool) {
	n := min(len(raw), len(structural))
	for j := 0; j < n; j++ {
		ch := structural[j]
		if *paren == 0 && *bracket == 0 {
			if ch == ';' && stopChar != ':' {
				return raw[:j+1], true
			}
			if ch == stopChar {
				if stopChar == ':' {
					return raw[:j+1], true
				}
				return raw[:j], true
			}
		}
		updateParenBracket(ch, paren, bracket)
	}
	return raw, false
}

type jsHeaderState struct {
	paren     int
	bracket   int
	angle     int
	typeBrace int
	inType    bool
	seenTopEq bool
	prevTok   string
}

func (s *jsHeaderState) atTop() bool {
	return s.paren == 0 && s.bracket == 0 && s.angle == 0 && s.typeBrace == 0
}

func collectJSSigHeader(lines, structLines []string, start int) (string, int, int) {
	header, endIdx, bodyCol, _ := collectJSSigHeaderPos(lines, structLines, start)
	return header, endIdx, bodyCol
}

func collectJSSigHeaderPos(lines, structLines []string, start int) (string, int, int, int) {
	var chunks []string
	var st jsHeaderState
	for i := start; i < len(lines); i++ {
		chunk, bodyCol, done := scanJSHeaderLine(lines[i], structLines[i], &st)
		chunks = append(chunks, chunk)
		if done {
			nextCol := -1
			if bodyCol < 0 {
				nextCol = len(chunk)
			}
			return normalizeBlockLinesMode(chunks, apiSpaceJS), i, bodyCol, nextCol
		}
		if st.atTop() && !headerContinuesNextLine(structLines, i, '{') {
			return normalizeBlockLinesMode(chunks, apiSpaceJS), i, -1, -1
		}
	}
	return normalizeBlockLinesMode(chunks, apiSpaceJS), len(lines) - 1, -1, -1
}

func scanJSHeaderLine(raw, structural string, st *jsHeaderState) (string, int, bool) {
	n := min(len(raw), len(structural))
	for j := 0; j < n; j++ {
		ch := structural[j]
		if ch == ' ' || ch == '\t' || ch == '\r' {
			continue
		}
		if next, ok := st.consumeWord(structural, j, n); ok {
			j = next
			continue
		}
		if ch == '=' && j+1 < n && structural[j+1] == '>' {
			st.stepArrow()
			j++
			continue
		}
		if bodyCol, stop := st.stepPunct(structural, j); stop {
			return jsHeaderStopChunk(raw, j, bodyCol), bodyCol, true
		}
	}
	return raw, -1, false
}

func (s *jsHeaderState) consumeWord(structural string, j, n int) (int, bool) {
	if !isJSWordByte(structural[j]) {
		return j, false
	}
	end := j + 1
	for end < n && isJSWordByte(structural[end]) {
		end++
	}
	s.setTopTok(structural[j:end])
	return end - 1, true
}

func jsHeaderStopChunk(raw string, j, bodyCol int) string {
	if bodyCol >= 0 {
		return raw[:j]
	}
	return raw[:j+1]
}

func (s *jsHeaderState) stepArrow() {
	if !s.atTop() {
		return
	}
	if s.inType && !s.seenTopEq {
		s.prevTok = "type=>"
		return
	}
	s.inType = false
	s.prevTok = "=>"
}

func (s *jsHeaderState) stepPunct(structural string, j int) (int, bool) {
	switch ch := structural[j]; ch {
	case '(':
		s.paren++
	case ')':
		if s.paren > 0 {
			s.paren--
		}
		s.setTopTok(")")
	case '[':
		s.bracket++
	case ']':
		if s.bracket > 0 {
			s.bracket--
		}
		s.setTopTok("]")
	case '<':
		if s.canOpenAngle() {
			s.angle++
		}
	case '>':
		if s.paren == 0 && s.bracket == 0 && s.typeBrace == 0 && s.angle > 0 {
			s.angle--
		}
		s.setTopTok(">")
	case ';':
		if s.atTop() {
			return -1, true
		}
	case '{':
		return s.stepOpenBrace(j)
	case '}':
		if s.typeBrace > 0 {
			s.typeBrace--
			s.setTopTok("}")
		}
	default:
		s.stepTopSymbol(structural, j, ch)
	}
	return -1, false
}

func (s *jsHeaderState) setTopTok(tok string) {
	if s.atTop() {
		s.prevTok = tok
	}
}

func (s *jsHeaderState) canOpenAngle() bool {
	if s.paren != 0 || s.bracket != 0 || s.typeBrace != 0 {
		return false
	}
	return !s.seenTopEq || s.inType || s.prevTok == "=" || s.prevTok == "async"
}

func (s *jsHeaderState) stepOpenBrace(j int) (int, bool) {
	if s.typeBrace > 0 {
		s.typeBrace++
		return -1, false
	}
	if !s.atTop() {
		return -1, false
	}
	if s.isTypeLiteralBrace() {
		s.typeBrace = 1
		return -1, false
	}
	return j, true
}

func (s *jsHeaderState) stepTopSymbol(structural string, j int, ch byte) {
	if !s.atTop() {
		return
	}
	if ch == ':' {
		s.inType = true
		s.prevTok = ":"
		return
	}
	if ch == '=' && !isArrowOrCompareEq(structural, j) {
		s.seenTopEq = true
		s.inType = false
		s.prevTok = "="
		return
	}
	s.prevTok = string(ch)
}

func (s *jsHeaderState) isTypeLiteralBrace() bool {
	if s.prevTok == ":" {
		return true
	}
	if !s.inType {
		return false
	}
	switch s.prevTok {
	case "|", "&", "?", "type=>", "is", "readonly", "keyof":
		return true
	}
	return false
}

func isJSWordByte(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '$'
}

var (
	reJSFunc               = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:declare\s+)?(?:async\s+)?function(?:\s*\*\s*|\s+)([A-Za-z_$][A-Za-z0-9_$]*)\s*[<(]`)
	reJSVarDecl            = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)\b(.*)$`)
	reJSDestructVar        = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const|let|var)\b\s*[\{\[]`)
	reJSVarDeclPrefix      = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const|let|var)\b\s*`)
	reJSIdentArrow         = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*\s*=>`)
	reJSClass              = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:declare\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSAnonDefaultClass   = regexp.MustCompile(`^\s*export\s+default\s+(?:abstract\s+)?class(?:\s*(?:<|\{)|\s+(?:extends|implements)\b)`)
	jsMemberNamePat        = `[A-Za-z_$][A-Za-z0-9_$]*|\[(?:[^\[\]\n]|\[[^\[\]\n]*\])+\]|"(?:[^"\n\\]|\\.)*"|'(?:[^'\n\\]|\\.)*'|0[xXbBoO][0-9A-Fa-f_]+|[0-9][0-9_]*(?:\.[0-9_]+)?(?:[eE][+-]?[0-9_]+)?n?`
	reJSMethodHead         = regexp.MustCompile(`^\s*(?:(?:public|protected|private|readonly|static|async|override|abstract|declare|get|set)\s+)*(?:\*\s*)?(` + jsMemberNamePat + `)`)
	reJSPrivate            = regexp.MustCompile(`^\s*(?:(?:static|readonly|declare|override|abstract|accessor|async|get|set)\s+)*(?:private\b|(?:\*\s*)?#)`)
	reJSPrivateMethodHead  = regexp.MustCompile(`^\s*(?:(?:static|async|get|set)\s+)*(?:\*\s*)?(#[A-Za-z_$][A-Za-z0-9_$]*)`)
	reJSStaticBlock        = regexp.MustCompile(`^\s*static\s*\{`)
	reJSClassProp          = regexp.MustCompile(`^\s*(?:(?:public|protected|private|readonly|static|declare|override|abstract|accessor)\s+)*(` + jsMemberNamePat + `)\s*[?!]?\s*(?::|=|;|$)`)
	reJSPrivateClassProp   = regexp.MustCompile(`^\s*(?:(?:static|readonly|declare|override|abstract|accessor)\s+)*(#[A-Za-z_$][A-Za-z0-9_$]*)\s*[?!]?\s*(?::|=|;|$)`)
	reJSPrivateDotRef      = regexp.MustCompile(`(?:\?\.\s*|\.\s*)(#?[A-Za-z_$][A-Za-z0-9_$]*)`)
	reJSPrivateHashRef     = regexp.MustCompile(`#[A-Za-z_$][A-Za-z0-9_$]*`)
	reJSPrivateBrkRef      = regexp.MustCompile(`\[\s*(?:"([^"\n\\]+)"|'([^'\n\\]+)')\s*\]`)
	reJSPrivateDestruct    = regexp.MustCompile(`\{([^{}\n]+)\}\s*=`)
	reJSCtorParamProp      = regexp.MustCompile(`\b(?:private|protected|public|readonly)\s+(?:readonly\s+)?([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSType               = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:interface|type)\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSInterface          = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s`)
	reJSTypeUnfinished     = regexp.MustCompile(`(?:[=|&?:]|=>|\b(?:type|extends|keyof|typeof|readonly|infer|unique|asserts|is|new|abstract))\s*$`)
	reJSTypeGoesOn         = regexp.MustCompile(`^(?:[=|&?:.]|extends\b|is\b)`)
	reJSEnum               = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSNamespace          = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:namespace|module)\s+([A-Za-z_$][A-Za-z0-9_$.]*)\b`)
	reJSGlobalAugment      = regexp.MustCompile(`^\s*(?:export\s+)?declare\s+global\b`)
	reJSModuleAugment      = regexp.MustCompile(`^\s*(?:export\s+)?declare\s+module\b`)
	reJSDeclare            = regexp.MustCompile(`^\s*(?:export\s+)?declare\b`)
	reJSImport             = regexp.MustCompile(`^\s*import(?:\s+|\{|\*)`)
	reJSExport             = regexp.MustCompile(`^\s*export(?:\s+|\{|\*)`)
	reJSCJSExport          = regexp.MustCompile(`^\s*(?:module\.exports(?:\s*\.\s*[A-Za-z_$][A-Za-z0-9_$]*|\s*\[[^\]]+\])?|exports(?:\s*\.\s*[A-Za-z_$][A-Za-z0-9_$]*|\s*\[[^\]]+\]))\s*=(?:[^=]|$)`)
	reJSCJSRequireDestruct = regexp.MustCompile(`^\s*(?:const|let|var)\s*\{`)
	reJSCJSClassRHS        = regexp.MustCompile(`^class(?:\s+([A-Za-z_$][A-Za-z0-9_$]*))?\b`)
	reJSBarrel             = regexp.MustCompile(`^\s*export\s*(?:type\s*)?(?:\{|\*)`)
	reJSExportDefaultIdent = regexp.MustCompile(`^\s*export\s+default\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:;|$)`)
	reJSTest               = regexp.MustCompile(`(?:\.(?:test|spec)\.(?:[cm]?[jt]s|tsx|jsx)$)`)
	reJSMemberModPrefix    = regexp.MustCompile(`^(?:public|protected|private|static|readonly|abstract|override|declare|async)\b|^\*`)
	jsMethodSkip           = []string{"if", "for", "while", "switch", "catch", "return", "new", "super", "function"}
)

type jsAdapter struct{}

// JSAdapter returns the built-in JavaScript/TypeScript LanguageAdapter.
func JSAdapter() LanguageAdapter { return jsAdapter{} }

func (jsAdapter) Name() string { return "js" }
func (jsAdapter) Extensions() []string {
	return []string{".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".tsx", ".jsx"}
}

func (jsAdapter) IsTestFile(rel string) bool {
	return strings.HasPrefix(rel, "__tests__/") || strings.Contains(rel, "/__tests__/") || reJSTest.MatchString(rel)
}

func (jsAdapter) BlankComments(_ string, src []byte) []byte {
	return blankCStyleComments(src, jsCommentOpts)
}

func (a jsAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	lines := splitLines(a.BlankComments("", src))
	structLines := splitLines(blankCStyleStructure(src, jsCommentOpts))
	var out []FuncSpan
	curClass := ""
	classEnd, methodEnd := 0, 0
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		if lineNo > classEnd {
			curClass = ""
		}
		if m := reJSClass.FindStringSubmatch(structLines[i]); m != nil {
			curClass = m[1]
			classEnd = jsDeclBlockEnd(lines, structLines, i)
			methodEnd = 0
			out = append(out, FuncSpan{Name: curClass, Start: lineNo, End: classEnd})
			continue
		}
		if sp, ok := jsNonClassSpan(lines, structLines, i, curClass, &methodEnd); ok {
			out = append(out, sp)
		}
	}
	return out
}

func jsNonClassSpan(lines, structLines []string, i int, curClass string, methodEnd *int) (FuncSpan, bool) {
	lineNo := i + 1
	if nm, end, ok := jsArrowSpan(lines, structLines, i); ok {
		return FuncSpan{Name: nm, Start: lineNo, End: end}, true
	}
	classForMethod := ""
	if curClass != "" && lineNo > *methodEnd {
		classForMethod = curClass
	}
	nm := jsSpanName(structLines[i], classForMethod)
	if nm == "" {
		return FuncSpan{}, false
	}
	end := jsDeclBlockEnd(lines, structLines, i)
	if classForMethod != "" && strings.HasPrefix(nm, curClass+".") {
		*methodEnd = end
	}
	return FuncSpan{Name: nm, Start: lineNo, End: end}, true
}

func jsDeclBlockEnd(lines, structLines []string, i int) int {
	_, openIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
	if bodyCol >= 0 {
		return braceBlockEndAt(structLines, openIdx, bodyCol)
	}
	return i + 1
}

func splitJSVarInit(line string) (name, rhs string, ok bool) {
	m := reJSVarDecl.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	rest := m[2]
	depth := 0
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case '=':
			if depth == 0 && !isArrowOrCompareEq(rest, i) {
				val := strings.TrimSpace(rest[i+1:])
				val = strings.TrimSpace(strings.TrimPrefix(val, "async"))
				return m[1], val, true
			}
		}
	}
	return "", "", false
}

func isArrowOrCompareEq(s string, i int) bool {
	if i+1 < len(s) && (s[i+1] == '>' || s[i+1] == '=') {
		return true
	}
	if i > 0 && (s[i-1] == '!' || s[i-1] == '<' || s[i-1] == '>' || s[i-1] == '=') {
		return true
	}
	return false
}

func jsArrowSpan(lines, structLines []string, i int) (string, int, bool) {
	name, rhs, ok := splitJSVarInit(structLines[i])
	if !ok {
		return "", 0, false
	}
	rhs = stripLeadingAngleGroup(rhs)
	if reJSIdentArrow.MatchString(rhs) {
		return name, jsArrowEnd(structLines, i), true
	}
	if !strings.HasPrefix(rhs, "(") {
		return "", 0, false
	}
	header, endIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
	if !strings.Contains(header, "=>") {
		return "", 0, false
	}
	if bodyCol >= 0 {
		return name, braceBlockEndAt(structLines, endIdx, bodyCol), true
	}
	return name, jsArrowEnd(structLines, endIdx), true
}

func jsArrowEnd(structLines []string, headerEnd int) int {
	if strings.Contains(structLines[headerEnd], "{") {
		return braceBlockEnd(structLines, headerEnd)
	}
	if headerEnd+1 < len(structLines) && strings.HasPrefix(strings.TrimSpace(structLines[headerEnd+1]), "{") {
		return braceBlockEnd(structLines, headerEnd+1)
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
	nm := jsMemberMethodName(line)
	if slices.Contains(jsMethodSkip, nm) {
		return ""
	}
	return nm
}

// jsMemberMethodName names the method a class or object member starts, which
// may be a reserved word: `static for(x)`.
func jsMemberMethodName(line string) string {
	return jsMatchMethodHead(reJSMethodHead, line)
}

func jsIsPrivateMethod(line string) bool {
	return jsMatchMethodHead(reJSPrivateMethodHead, line) != ""
}

func jsMatchMethodHead(re *regexp.Regexp, line string) string {
	loc := re.FindStringSubmatchIndex(line)
	if loc == nil {
		return ""
	}
	rest := strings.TrimSpace(line[loc[1]:])
	if strings.HasPrefix(rest, "?(") || strings.HasPrefix(rest, "?<") {
		rest = rest[1:]
	}
	if strings.HasPrefix(rest, "<") {
		after, closed := stripLeadingAngleGroupChecked(rest)
		if !closed {
			return line[loc[2]:loc[3]]
		}
		rest = after
	}
	if !strings.HasPrefix(rest, "(") {
		return ""
	}
	return line[loc[2]:loc[3]]
}

func (a jsAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	return indexSpanAndTypeSymbols(a, rel, src, reJSType, jsCommentOpts)
}

func (a jsAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := splitLines(a.BlankComments("", src))
	structLines := splitLines(blankCStyleStructure(src, jsCommentOpts))
	switch trigger {
	case TriggerExportedAPI:
		return jsExportedSurface(lines, structLines), true
	case TriggerStructField:
		return jsTypeFieldsSurface(lines, structLines), true
	default:
		return "", false
	}
}

var (
	reJSIdentToken   = regexp.MustCompile(`\b[A-Za-z_$][A-Za-z0-9_$]*\b`)
	reJSTypeofIdent  = regexp.MustCompile(`\btypeof\s+([A-Za-z_$][A-Za-z0-9_$]*)\b`)
	reJSExportPrefix = regexp.MustCompile(`^\s*export\s+(?:default\s+)?`)
)

type jsSurfaceState struct {
	lines          []string
	structLines    []string
	out            []string
	exportedLocals []string
	localDecls     map[string][]string
	localTypeDecls map[string][]string
	localImports   map[string][]string
	depth          int
	ambient        bool
	globalScript   bool
}

func jsExportedSurface(lines, structLines []string) string {
	lines, structLines = expandJSInlineTopStmts(lines, structLines)
	out := jsExportedSurfaceItemsMode(lines, structLines, false, !jsIsExternalModule(structLines))
	out = groupOrderedItems(out, jsOverloadGroupKey)
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func groupOrderedItems(items []string, keyFn func(string) string) []string {
	groups := map[string][]string{}
	order := make([]string, 0, len(items))
	var out []string
	for _, item := range items {
		key := keyFn(item)
		if key == "" {
			out = append(out, item)
			continue
		}
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], item)
	}
	for _, key := range order {
		out = append(out, strings.Join(groups[key], "\n"))
	}
	return out
}

func jsOverloadGroupKey(item string) string {
	scope, rest := splitJSQualPrefix(item)
	if m := reJSFunc.FindStringSubmatch(rest); m != nil {
		return scope + "func:" + m[1]
	}
	if reJSInterface.MatchString(rest) {
		if m := reJSType.FindStringSubmatch(rest); m != nil {
			return scope + "iface:" + m[1]
		}
	}
	if scope != "" {
		if key := jsMethodOverloadKey(rest); key != "" {
			return scope + key
		}
	}
	return ""
}

func jsMethodOverloadKey(rest string) string {
	if reJSClass.MatchString(rest) || reJSType.MatchString(rest) || reJSEnum.MatchString(rest) ||
		reJSNamespace.MatchString(rest) || reJSVarDecl.MatchString(rest) {
		return ""
	}
	s := strings.TrimSpace(rest)
	isStatic := false
	for {
		m := reJSMemberModPrefix.FindStringIndex(s)
		if m == nil {
			break
		}
		if strings.TrimSpace(s[:m[1]]) == "static" {
			isStatic = true
		}
		s = strings.TrimSpace(s[m[1]:])
	}
	if strings.HasPrefix(s, "get ") || strings.HasPrefix(s, "set ") {
		return ""
	}
	nm := jsMatchMethodHead(reJSPrivateMethodHead, s)
	if nm == "" {
		nm = jsMemberMethodName(s)
	}
	if nm == "" {
		return ""
	}
	if isStatic {
		return "static:" + nm
	}
	return "method:" + nm
}

func jsExportedSurfaceItems(lines, structLines []string, ambient bool) []string {
	lines, structLines = expandJSInlineTopStmts(lines, structLines)
	return jsExportedSurfaceItemsMode(lines, structLines, ambient, false)
}

func jsExportedSurfaceItemsMode(lines, structLines []string, ambient, globalScript bool) []string {
	st := &jsSurfaceState{
		lines:          lines,
		structLines:    structLines,
		localDecls:     map[string][]string{},
		localTypeDecls: map[string][]string{},
		localImports:   map[string][]string{},
		ambient:        ambient,
		globalScript:   globalScript,
	}
	for i := 0; i < len(lines); i++ {
		i = st.stepLine(i)
	}
	return appendReferencedDecls(st.out, st.exportedLocals, st.localDecls, st.localImports, func(item string, enqueue func(string)) {
		scanJSItemRefs(item, st.localDecls, st.localTypeDecls, st.localImports, enqueue)
	})
}

func jsIsExternalModule(structLines []string) bool {
	depth := 0
	for i := 0; i < len(structLines); i++ {
		if depth == 0 {
			check := structLines[i]
			if strings.HasPrefix(strings.TrimSpace(check), "@") {
				endIdx, col := skipJSDecoratorsAt(structLines, i)
				i = endIdx
				if col >= len(structLines[i]) {
					continue
				}
				check = structLines[i][col:]
			}
			if reJSImport.MatchString(check) || reJSExport.MatchString(check) || reJSCJSExport.MatchString(check) {
				return true
			}
		}
		depth = updateBraceDepth(depth, structLines[i])
	}
	return false
}

func (st *jsSurfaceState) stepLine(i int) int {
	if st.depth != 0 {
		st.depth = updateBraceDepth(st.depth, st.structLines[i])
		return i
	}
	sline := st.structLines[i]
	if reJSImport.MatchString(sline) {
		return recordJSImportBindings(st.lines, st.structLines, i, st.localDecls, st.localTypeDecls, st.localImports)
	}
	if reJSCJSRequireDestruct.MatchString(sline) {
		if nextIdx, ok := recordJSCJSRequireDestruct(st.lines, st.structLines, i, st.localImports); ok {
			return nextIdx
		}
	}
	return st.stepDecl(i, sline)
}

func (st *jsSurfaceState) stepDecl(i int, sline string) int {
	if strings.HasPrefix(strings.TrimSpace(sline), "@") {
		endIdx, col := skipJSDecoratorsAt(st.structLines, i)
		if col >= len(st.structLines[endIdx]) {
			return endIdx
		}
		pad := strings.Repeat(" ", col)
		if col < len(st.lines[endIdx]) {
			st.lines[endIdx] = pad + st.lines[endIdx][col:]
		}
		st.structLines[endIdx] = pad + st.structLines[endIdx][col:]
		return st.stepDecl(endIdx, st.structLines[endIdx])
	}
	if nextIdx, ok := st.stepExportWithDecorators(i, sline); ok {
		return nextIdx
	}
	if isJSAugmentDecl(sline) {
		items, nextIdx := jsAugmentBlockSurface(st.lines, st.structLines, i)
		st.out = append(st.out, items...)
		return nextIdx
	}
	if reJSExport.MatchString(sline) || ((st.ambient || st.globalScript) && jsAmbientDeclStarts(sline)) {
		items, locals, nextIdx := jsExportStmtSurface(st.lines, st.structLines, i, st.ambient)
		st.out = append(st.out, items...)
		st.exportedLocals = append(st.exportedLocals, locals...)
		return nextIdx
	}
	if reJSCJSExport.MatchString(sline) {
		items, locals, nextIdx := jsCJSExportSurface(st.lines, st.structLines, i)
		st.out = append(st.out, items...)
		st.exportedLocals = append(st.exportedLocals, locals...)
		return nextIdx
	}
	if nextIdx, ok := st.recordLocalDecl(i, sline); ok {
		return nextIdx
	}
	st.depth = updateBraceDepth(st.depth, sline)
	return i
}

func isJSAugmentDecl(sline string) bool {
	if reJSGlobalAugment.MatchString(sline) {
		return true
	}
	return reJSModuleAugment.MatchString(sline) && !reJSNamespace.MatchString(sline)
}

func jsAugmentBlockSurface(lines, structLines []string, i int) ([]string, int) {
	header, openIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
	if bodyCol < 0 {
		stmt, endIdx := collectStatementUntilSemiOrClose(lines, structLines, i)
		return []string{stmt}, endIdx
	}
	prefix := jsAugmentScopePrefix(header)
	items, end := jsExportedNamespaceSurface(lines, structLines, header, openIdx, bodyCol, prefix, true)
	return items, end - 1
}

func jsAugmentScopePrefix(header string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(header), "export "))
	if reJSGlobalAugment.MatchString(s) {
		return "global"
	}
	return s
}

func (st *jsSurfaceState) stepExportWithDecorators(i int, sline string) (int, bool) {
	loc := reJSExportPrefix.FindStringSubmatchIndex(sline)
	if loc == nil {
		return i, false
	}
	restStart := loc[1]
	if restStart >= len(sline) || sline[restStart] != '@' {
		return i, false
	}
	prefix := sline[:restStart]
	endIdx, col := skipJSDecoratorsFrom(st.structLines, i, restStart)
	if col >= len(st.structLines[endIdx]) {
		if endIdx+1 < len(st.lines) {
			st.lines[endIdx+1] = prefix + strings.TrimLeft(st.lines[endIdx+1], " \t")
			st.structLines[endIdx+1] = prefix + strings.TrimLeft(st.structLines[endIdx+1], " \t")
		}
		return endIdx, true
	}
	st.lines[endIdx] = prefix + st.lines[endIdx][col:]
	st.structLines[endIdx] = prefix + st.structLines[endIdx][col:]
	return st.stepDecl(endIdx, st.structLines[endIdx]), true
}

func (st *jsSurfaceState) recordLocalDecl(i int, sline string) (int, bool) {
	if reJSDestructVar.MatchString(sline) {
		items, nextIdx := jsValueDeclSurface(st.lines, st.structLines, i)
		for _, item := range items {
			for _, nm := range extractJSVarDeclNames(item) {
				st.localDecls[nm] = append(st.localDecls[nm], item)
			}
		}
		return nextIdx, true
	}
	name, items, isType, nextIdx, ok := jsLocalDeclSurface(st.lines, st.structLines, i)
	if !ok {
		return i, false
	}
	if !isType && len(items) > 1 && reJSVarDecl.MatchString(sline) {
		for _, item := range items {
			for _, nm := range extractJSVarDeclNames(item) {
				st.localDecls[nm] = append(st.localDecls[nm], item)
			}
		}
		return nextIdx, true
	}
	st.localDecls[name] = append(st.localDecls[name], items...)
	if isType {
		st.localTypeDecls[name] = append(st.localTypeDecls[name], items...)
	}
	return nextIdx, true
}

func jsAmbientDeclStarts(sline string) bool {
	if strings.TrimSpace(sline) == "" {
		return false
	}
	if isJSAugmentDecl(sline) || reJSNamespace.MatchString(sline) || reJSDestructVar.MatchString(sline) {
		return true
	}
	nm, _ := jsTopLevelDeclInfo(sline)
	return nm != ""
}

func jsCJSExportSurface(lines, structLines []string, i int) ([]string, []string, int) {
	eqIdx := strings.IndexByte(structLines[i], '=')
	lhs := strings.TrimSpace(lines[i][:eqIdx])
	rhsStruct := strings.TrimSpace(structLines[i][eqIdx+1:])
	header, endIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
	if bodyCol >= 0 {
		if m := reJSCJSClassRHS.FindStringSubmatch(rhsStruct); m != nil {
			className := m[1]
			if className == "" {
				className = lhs
			}
			items, end := jsExportedClassSurface(lines, structLines, header, endIdx, bodyCol, className)
			return items, nil, end - 1
		}
		if strings.HasPrefix(rhsStruct, "{") {
			end := braceBlockEndAt(structLines, endIdx, bodyCol)
			items, locals := jsCJSObjectSurface(lhs, lines, structLines, endIdx, bodyCol, end)
			return items, locals, end - 1
		}
		bodyEnd, closeCol := braceBlockEndPosAt(structLines, endIdx, bodyCol)
		nextIdx := max(endIdx, bodyEnd-1)
		if jsHeaderHasExplicitReturn(jsSliceHeaderRange(structLines, i, endIdx, bodyCol)) {
			return []string{header}, nil, nextIdx
		}
		return []string{jsSliceBlockBody(lines, i, bodyEnd, closeCol)}, nil, nextIdx
	}
	stmt, stmtEnd := collectStatementUntilSemiOrClose(lines, structLines, i)
	var locals []string
	if _, rhs, ok := strings.Cut(stmt, "="); ok {
		if root := jsCJSIdentRoot(strings.TrimSuffix(strings.TrimSpace(rhs), ";")); root != "" {
			locals = append(locals, root)
		}
	}
	return []string{stmt}, locals, stmtEnd
}

func jsCJSObjectSurface(lhs string, lines, structLines []string, openIdx, bodyCol, end int) ([]string, []string) {
	rawJoined := strings.Join(lines[openIdx:end], "\n")
	structJoined := strings.Join(structLines[openIdx:end], "\n")
	closeIdx := strings.LastIndexByte(structJoined, '}')
	if bodyCol < 0 || closeIdx <= bodyCol || closeIdx > len(rawJoined) {
		return nil, nil
	}
	rawInner := rawJoined[bodyCol+1 : closeIdx]
	structInner := structJoined[bodyCol+1 : closeIdx]
	var items, locals []string
	for _, span := range splitTopLevelCommaSpans(structInner) {
		item, local := jsCJSObjectMember(lhs, rawInner[span[0]:span[1]], structInner[span[0]:span[1]])
		if item != "" {
			items = append(items, item)
		}
		if local != "" {
			locals = append(locals, local)
		}
	}
	return items, locals
}

func jsCJSObjectMember(lhs, rawM, structM string) (string, string) {
	rawM, structM = trimAlignedPair(rawM, structM)
	if structM == "" {
		return "", ""
	}
	if strings.HasPrefix(structM, "...") {
		ident := strings.TrimSpace(structM[3:])
		return lhs + "." + normalizeBlockLines([]string{rawM}), jsCJSIdentRoot(ident)
	}
	if jsMatchesClassMethod(rawM, structM) {
		var st jsHeaderState
		chunk, bodyCol, _ := scanJSHeaderLine(rawM, structM, &st)
		if bodyCol >= 0 && !jsClassMethodHasExplicitReturn(structM[:bodyCol]) {
			return lhs + "." + normalizeBlockLines([]string{rawM}), ""
		}
		return lhs + "." + normalizeBlockLines([]string{chunk}), ""
	}
	if colon := findTopLevelColon(structM); colon >= 0 {
		key := normalizeBlockLines([]string{rawM[:colon]})
		rawVal, structVal := trimAlignedPair(rawM[colon+1:], structM[colon+1:])
		if sig, ok := jsCJSFuncValueSig(rawVal, structVal); ok {
			return lhs + "." + key + ": " + sig, ""
		}
		return lhs + "." + key + ": " + normalizeBlockLines([]string{rawVal}), jsCJSIdentRoot(structVal)
	}
	if isJSIdent(structM) {
		return lhs + "." + structM, structM
	}
	return lhs + "." + normalizeBlockLines([]string{rawM}), ""
}

func jsCJSFuncValueSig(rawVal, structVal string) (string, bool) {
	var st jsHeaderState
	chunk, bodyCol, _ := scanJSHeaderLine(rawVal, structVal, &st)
	if bodyCol < 0 {
		return jsStripTypedExprArrow(rawVal, structVal)
	}
	structHead := structVal[:bodyCol]
	if !strings.Contains(structHead, "=>") && !strings.Contains(structHead, "function") {
		return "", false
	}
	if !jsFuncHeadHasReturnType(structHead) {
		return normalizeBlockLines([]string{rawVal}), true
	}
	return normalizeBlockLines([]string{chunk}), true
}

func trimAlignedPair(raw, structural string) (string, string) {
	n := min(len(raw), len(structural))
	start := 0
	for start < n && isSpaceByte(raw[start]) {
		start++
	}
	end := n
	for end > start && isSpaceByte(raw[end-1]) {
		end--
	}
	return raw[start:end], structural[start:end]
}

func splitTopLevelCommaSpans(s string) [][2]int {
	var spans [][2]int
	paren, bracket, brace := 0, 0, 0
	start := 0
	for i := 0; i < len(s); i++ {
		if paren == 0 && bracket == 0 && brace == 0 && s[i] == ',' {
			spans = append(spans, [2]int{start, i})
			start = i + 1
			continue
		}
		updateRustDelims(s[i], &paren, &bracket, &brace)
	}
	if start < len(s) {
		spans = append(spans, [2]int{start, len(s)})
	}
	return spans
}

func findTopLevelColon(s string) int {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		if paren == 0 && bracket == 0 && brace == 0 && s[i] == ':' {
			return i
		}
		updateRustDelims(s[i], &paren, &bracket, &brace)
	}
	return -1
}

func jsCJSIdentRoot(expr string) string {
	s := strings.TrimSpace(expr)
	if isJSIdent(s) {
		return s
	}
	if dot := strings.IndexByte(s, '.'); dot > 0 && isJSIdent(s[:dot]) {
		return s[:dot]
	}
	return ""
}

func recordJSCJSRequireDestruct(lines, structLines []string, i int, localImports map[string][]string) (int, bool) {
	stmt, endIdx := collectStatementUntilSemiOrClose(lines, structLines, i)
	open := strings.IndexByte(stmt, '{')
	closeIdx := strings.IndexByte(stmt, '}')
	if open < 0 || closeIdx <= open {
		return i, false
	}
	after := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt[closeIdx+1:]), ";"))
	if !strings.HasPrefix(after, "=") {
		return i, false
	}
	rhs := strings.TrimSpace(after[1:])
	if !strings.HasPrefix(rhs, "require(") && !strings.HasPrefix(rhs, "require ") {
		return i, false
	}
	for _, spec := range splitTopLevelComma(stmt[open+1 : closeIdx]) {
		body, _, _ := strings.Cut(spec, "=")
		body = strings.TrimSpace(body)
		local := body
		if _, right, ok := strings.Cut(body, ":"); ok {
			local = strings.TrimSpace(right)
		}
		if isJSIdent(local) {
			localImports[local] = append(localImports[local], "const { "+body+" } = "+rhs)
		}
	}
	return endIdx, true
}

func appendReferencedDecls(
	out, seedNames []string,
	localDecls, leafDecls map[string][]string,
	scanRefs func(item string, enqueue func(string)),
) []string {
	seen := map[string]bool{}
	var queue []string
	enqueue := func(nm string) {
		if nm != "" && !seen[nm] {
			seen[nm] = true
			queue = append(queue, nm)
		}
	}
	for _, nm := range seedNames {
		enqueue(nm)
	}
	for _, item := range out {
		scanRefs(item, enqueue)
	}
	for len(queue) > 0 {
		nm := queue[0]
		queue = queue[1:]
		out = append(out, leafDecls[nm]...)
		for _, item := range localDecls[nm] {
			out = append(out, item)
			scanRefs(item, enqueue)
		}
	}
	return out
}

func scanJSItemRefs(item string, localDecls, localTypeDecls, localImports map[string][]string, enqueue func(string)) {
	for _, m := range reJSTypeofIdent.FindAllStringSubmatch(item, -1) {
		if _, ok := localDecls[m[1]]; ok {
			enqueue(m[1])
		} else if _, ok := localImports[m[1]]; ok {
			enqueue(m[1])
		}
	}
	for _, idx := range reJSIdentToken.FindAllStringIndex(item, -1) {
		if idx[0] > 0 && item[idx[0]-1] == '.' {
			continue
		}
		tok := item[idx[0]:idx[1]]
		if _, ok := localTypeDecls[tok]; ok {
			enqueue(tok)
		} else if _, ok := localImports[tok]; ok {
			enqueue(tok)
		}
	}
	scanJSValueRefs(item, localDecls, enqueue)
}

func scanJSValueRefs(item string, localDecls map[string][]string, enqueue func(string)) {
	unqual := stripJSQualPrefix(item)
	if reJSType.MatchString(unqual) {
		for _, expr := range jsTypeComputedKeyExprs(item) {
			enqueueJSValueIdents(expr, localDecls, enqueue)
		}
		return
	}
	var exprs []string
	if reJSEnum.MatchString(unqual) {
		exprs = jsEnumValueExprs(item)
	} else {
		exprs = append([]string{jsItemValueExpr(item), jsComputedMemberKeyExpr(item), jsItemBodyExpr(item)}, jsTypeComputedKeyExprs(item)...)
	}
	for _, expr := range exprs {
		enqueueJSValueIdents(expr, localDecls, enqueue)
	}
}

func jsTypeComputedKeyExprs(item string) []string {
	if !strings.Contains(item, "[") || !strings.Contains(item, "{") {
		return nil
	}
	structItem := string(blankCStyleStructure([]byte(item), jsCommentOpts))
	n := min(len(item), len(structItem))
	braceDepth := 0
	var out []string
	for i := 0; i < n; i++ {
		switch structItem[i] {
		case '{':
			braceDepth++
		case '}':
			braceDepth = max(0, braceDepth-1)
		case '[':
			if braceDepth > 0 {
				if expr := jsComputedTypeKeyAt(item[:n], structItem[:n], i); expr != "" {
					out = append(out, expr)
				}
			}
		}
	}
	return out
}

func jsComputedTypeKeyAt(item, structItem string, i int) string {
	if !jsCanStartComputedTypeKey(structItem, i) {
		return ""
	}
	closeIdx, ok := matchBalancedBracket(structItem, i)
	if !ok || !jsFollowedByMemberTail(structItem, closeIdx+1) {
		return ""
	}
	if !jsIsComputedTypeKey(structItem[i+1 : closeIdx]) {
		return ""
	}
	return item[i+1 : closeIdx]
}

func jsCanStartComputedTypeKey(s string, pos int) bool {
	if jsPrecededByMemberStart(s, pos) {
		return true
	}
	if pos == 0 || !isSpaceByte(s[pos-1]) {
		return false
	}
	return !jsHasOpenTernaryBefore(s, pos)
}

func jsPrecededByMemberStart(s string, pos int) bool {
	j := pos - 1
	for j >= 0 && isSpaceByte(s[j]) {
		j--
	}
	if j < 0 {
		return false
	}
	if s[j] == '{' || s[j] == ';' || s[j] == ',' {
		return true
	}
	if !isJSWordByte(s[j]) {
		return false
	}
	start := j
	for start > 0 && isJSWordByte(s[start-1]) {
		start--
	}
	switch s[start : j+1] {
	case "readonly", "get", "set", "static", "public", "protected", "override", "abstract", "declare", "accessor", "async":
		return jsPrecededByMemberStart(s, start)
	}
	return false
}

func jsHasOpenTernaryBefore(s string, pos int) bool {
	paren, bracket, brace := 0, 0, 0
	for i := pos - 1; i >= 0; i-- {
		ch := s[i]
		if paren == 0 && bracket == 0 && brace == 0 {
			if ch == '{' || ch == ';' || ch == ',' {
				return false
			}
			if ch == '?' {
				return true
			}
		}
		switch ch {
		case ')':
			paren++
		case '(':
			paren = max(0, paren-1)
		case ']':
			bracket++
		case '[':
			bracket = max(0, bracket-1)
		case '}':
			brace++
		case '{':
			brace = max(0, brace-1)
		}
	}
	return false
}

func jsFollowedByMemberTail(s string, pos int) bool {
	for pos < len(s) && isSpaceByte(s[pos]) {
		pos++
	}
	if pos >= len(s) {
		return false
	}
	switch s[pos] {
	case ':', '(', '<':
		return true
	case '?':
		pos++
		for pos < len(s) && isSpaceByte(s[pos]) {
			pos++
		}
		return pos < len(s) && (s[pos] == ':' || s[pos] == '(' || s[pos] == '<')
	}
	return false
}

func jsIsComputedTypeKey(innerStruct string) bool {
	s := strings.TrimSpace(innerStruct)
	if s == "" || findTopLevelColon(s) >= 0 {
		return false
	}
	return !jsHasTopLevelIn(s)
}

func jsHasTopLevelIn(s string) bool {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		if paren == 0 && bracket == 0 && brace == 0 && strings.HasPrefix(s[i:], "in") {
			prevOK := i == 0 || !isJSWordByte(s[i-1])
			nextOK := i+2 >= len(s) || !isJSWordByte(s[i+2])
			if prevOK && nextOK {
				return true
			}
		}
		updateRustDelims(s[i], &paren, &bracket, &brace)
	}
	return false
}

func stripJSQualPrefix(item string) string {
	_, rest := splitJSQualPrefix(item)
	return rest
}

func splitJSQualPrefix(item string) (string, string) {
	s := strings.TrimSpace(item)
	var scope strings.Builder
	for {
		if strings.HasPrefix(s, "declare module ") {
			if rest, ok := stripJSDeclareModulePrefix(s); ok {
				prefix := strings.TrimSpace(s[:len(s)-len(rest)])
				scope.WriteString(prefix)
				s = rest
				continue
			}
		}
		dot := strings.IndexByte(s, '.')
		if dot <= 0 || !isJSIdent(s[:dot]) {
			return scope.String(), s
		}
		scope.WriteString(s[:dot+1])
		s = strings.TrimSpace(s[dot+1:])
	}
}

func stripJSDeclareModulePrefix(s string) (string, bool) {
	pos := len("declare module ")
	for pos < len(s) && isSpaceByte(s[pos]) {
		pos++
	}
	if pos >= len(s) || (s[pos] != '"' && s[pos] != '\'') {
		return "", false
	}
	end := skipQuoted([]byte(s), pos, s[pos])
	if end >= len(s) || s[end] != '.' {
		return "", false
	}
	return strings.TrimSpace(s[end+1:]), true
}

func enqueueJSValueIdents(expr string, localDecls map[string][]string, enqueue func(string)) {
	if expr == "" {
		return
	}
	for _, idx := range reJSIdentToken.FindAllStringIndex(expr, -1) {
		if idx[0] > 0 && expr[idx[0]-1] == '.' {
			continue
		}
		tok := expr[idx[0]:idx[1]]
		if _, ok := localDecls[tok]; ok {
			enqueue(tok)
		}
	}
}

func jsEnumValueExprs(item string) []string {
	structItem := string(blankCStyleStructure([]byte(item), jsCommentOpts))
	open := strings.IndexByte(structItem, '{')
	closeIdx := strings.LastIndexByte(structItem, '}')
	if open < 0 || closeIdx <= open || closeIdx > len(item) {
		return nil
	}
	rawInner := item[open+1 : closeIdx]
	structInner := structItem[open+1 : closeIdx]
	var out []string
	for _, span := range splitTopLevelCommaSpans(structInner) {
		rawM, structM := trimAlignedPair(rawInner[span[0]:span[1]], structInner[span[0]:span[1]])
		if structM == "" {
			continue
		}
		if eq := findJSTopLevelAssign(structM); eq >= 0 {
			out = append(out, rawM[eq+1:])
		}
	}
	return out
}

func jsItemBodyExpr(item string) string {
	if !strings.Contains(item, "{") || reJSClass.MatchString(item) {
		return ""
	}
	structItem := string(blankCStyleStructure([]byte(item), jsCommentOpts))
	var st jsHeaderState
	_, bodyCol, _ := scanJSHeaderLine(item, structItem, &st)
	if bodyCol < 0 || bodyCol >= len(item) {
		return ""
	}
	return item[bodyCol:]
}

func jsComputedMemberKeyExpr(item string) string {
	rest := stripJSQualPrefix(item)
	if rest == strings.TrimSpace(item) {
		return ""
	}
	name := jsClassMethodName(rest)
	if name == "" {
		if m := reJSClassProp.FindStringSubmatch(rest); m != nil {
			name = m[1]
		}
	}
	if !strings.HasPrefix(name, "[") {
		return ""
	}
	inner := name[1 : len(name)-1]
	if findTopLevelColon(inner) < 0 {
		return inner
	}
	return ""
}

func jsItemValueExpr(item string) string {
	trimmed := strings.TrimSpace(item)
	if rest, ok := strings.CutPrefix(trimmed, "export default "); ok {
		if !reJSClass.MatchString(trimmed) && !reJSFunc.MatchString(trimmed) {
			return rest
		}
	}
	for i := 0; i < len(item); i++ {
		if item[i] == '=' && !isArrowOrCompareEq(item, i) {
			return item[i+1:]
		}
	}
	return ""
}

type jsImportBinding struct {
	name    string
	surface string
	leaf    bool
}

func recordJSImportBindings(lines, structLines []string, i int, localDecls, localTypeDecls, localImports map[string][]string) int {
	stmt, endIdx := collectStatementUntilSemiOrClose(lines, structLines, i)
	for _, b := range parseJSImportStmt(stmt) {
		if b.leaf {
			localImports[b.name] = append(localImports[b.name], b.surface)
			continue
		}
		localDecls[b.name] = append(localDecls[b.name], b.surface)
		localTypeDecls[b.name] = append(localTypeDecls[b.name], b.surface)
	}
	return endIdx
}

func parseJSImportStmt(stmt string) []jsImportBinding {
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if !strings.HasPrefix(rest, "import") {
		return nil
	}
	rest = strings.TrimSpace(rest[len("import"):])
	rest, stmtType := stripJSTypePrefix(rest)
	if clause, source, ok := findJSImportFrom(rest); ok {
		var out []jsImportBinding
		for _, part := range splitTopLevelComma(clause) {
			out = append(out, parseJSImportPart(part, source, stmtType)...)
		}
		return out
	}
	return parseJSImportEquals(rest, stmtType)
}

func stripJSTypePrefix(rest string) (string, bool) {
	if !strings.HasPrefix(rest, "type ") && !strings.HasPrefix(rest, "type\t") {
		return rest, false
	}
	after := strings.TrimSpace(rest[4:])
	if after == "" || after[0] == ',' || after[0] == '=' || isJSFromKeyword(after, 0) {
		return rest, false
	}
	if fields := strings.Fields(after); len(fields) == 2 && fields[0] == "as" {
		return rest, false
	}
	return after, true
}

func jsImportPrefix(isType bool) string {
	if isType {
		return "import type "
	}
	return "import "
}

func parseJSImportPart(part, source string, stmtType bool) []jsImportBinding {
	p := strings.TrimSpace(part)
	if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
		var out []jsImportBinding
		for _, spec := range splitTopLevelComma(p[1 : len(p)-1]) {
			if b, ok := parseJSNamedImportSpec(spec, source, stmtType); ok {
				out = append(out, b)
			}
		}
		return out
	}
	if strings.HasPrefix(p, "*") {
		if idx := strings.Index(p, " as "); idx >= 0 {
			local := strings.TrimSpace(p[idx+4:])
			if isJSIdent(local) {
				return []jsImportBinding{{name: local, surface: jsImportPrefix(stmtType) + "* as " + local + " " + source, leaf: true}}
			}
		}
		return nil
	}
	if isJSIdent(p) {
		return []jsImportBinding{{name: p, surface: jsImportPrefix(stmtType) + p + " " + source, leaf: true}}
	}
	return nil
}

func parseJSNamedImportSpec(spec, source string, stmtType bool) (jsImportBinding, bool) {
	body, specType := stripJSTypePrefix(strings.TrimSpace(spec))
	if body == "" {
		return jsImportBinding{}, false
	}
	local := body
	if idx := strings.LastIndex(body, " as "); idx >= 0 {
		local = strings.TrimSpace(body[idx+4:])
	}
	if !isJSIdent(local) {
		return jsImportBinding{}, false
	}
	return jsImportBinding{
		name:    local,
		surface: jsImportPrefix(stmtType || specType) + "{ " + body + " } " + source,
		leaf:    true,
	}, true
}

func parseJSImportEquals(rest string, stmtType bool) []jsImportBinding {
	left, right, ok := strings.Cut(rest, "=")
	if !ok {
		return nil
	}
	local := strings.TrimSpace(left)
	rhs := strings.TrimSpace(right)
	if !isJSIdent(local) || rhs == "" {
		return nil
	}
	return []jsImportBinding{{
		name:    local,
		surface: jsImportPrefix(stmtType) + local + " = " + rhs,
		leaf:    strings.HasPrefix(rhs, "require(") || strings.HasPrefix(rhs, "require "),
	}}
}

func findJSImportFrom(s string) (string, string, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			i = skipQuotedStr(s, i)
		case '{':
			depth++
		case '}':
			depth = max(0, depth-1)
		default:
			if depth == 0 && isJSFromKeyword(s, i) {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:]), true
			}
		}
	}
	return "", "", false
}

func isJSFromKeyword(s string, i int) bool {
	if i+4 > len(s) || s[i:i+4] != "from" {
		return false
	}
	if i > 0 && isJSWordByte(s[i-1]) {
		return false
	}
	j := i + 4
	if j < len(s) && isJSWordByte(s[j]) {
		return false
	}
	for j < len(s) && isSpaceByte(s[j]) {
		j++
	}
	return j < len(s) && (s[j] == '\'' || s[j] == '"')
}

func skipQuotedStr(s string, start int) int {
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			return i
		}
	}
	return len(s) - 1
}

func splitTopLevelComma(s string) []string {
	var parts []string
	paren, bracket, brace := 0, 0, 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			i = skipQuotedStr(s, i)
		case ',':
			if paren == 0 && bracket == 0 && brace == 0 {
				if part := strings.TrimSpace(s[start:i]); part != "" {
					parts = append(parts, part)
				}
				start = i + 1
			}
		default:
			updateRustDelims(s[i], &paren, &bracket, &brace)
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func updateBraceDepth(depth int, sline string) int {
	for j := 0; j < len(sline); j++ {
		switch sline[j] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth
}

func jsExportStmtSurface(lines, structLines []string, i int, ambient bool) ([]string, []string, int) {
	sline := structLines[i]
	if reJSBarrel.MatchString(sline) {
		stmt, endIdx := collectStatementUntilSemiOrClose(lines, structLines, i)
		return []string{stmt}, parseJSLocalExportNames(stmt), endIdx
	}
	if m := reJSExportDefaultIdent.FindStringSubmatch(sline); m != nil && !slices.Contains(jsMethodSkip, m[1]) {
		stmt, endIdx := collectStatementUntilSemiOrClose(lines, structLines, i)
		return []string{stmt}, []string{m[1]}, endIdx
	}
	items, nextIdx := jsDeclSurface(lines, structLines, i, ambient)
	return items, nil, nextIdx
}

func jsLocalDeclSurface(lines, structLines []string, i int) (string, []string, bool, int, bool) {
	name, isType := jsTopLevelDeclInfo(structLines[i])
	if name == "" {
		return "", nil, false, i, false
	}
	items, nextIdx := jsDeclSurface(lines, structLines, i, false)
	return name, items, isType, nextIdx, true
}

func jsTopLevelDeclInfo(sline string) (string, bool) {
	for _, re := range []*regexp.Regexp{reJSClass, reJSType, reJSEnum} {
		if m := re.FindStringSubmatch(sline); m != nil {
			return m[1], true
		}
	}
	if m := reJSNamespace.FindStringSubmatch(sline); m != nil {
		root, _, _ := strings.Cut(m[1], ".")
		return root, true
	}
	for _, re := range []*regexp.Regexp{reJSFunc, reJSVarDecl} {
		if m := re.FindStringSubmatch(sline); m != nil {
			return m[1], false
		}
	}
	return "", false
}

func jsDeclClassName(sline string) (string, bool) {
	if reJSAnonDefaultClass.MatchString(sline) {
		return "default", true
	}
	if m := reJSClass.FindStringSubmatch(sline); m != nil && m[1] != "extends" && m[1] != "implements" {
		return m[1], true
	}
	return "", false
}

func jsDeclSurface(lines, structLines []string, i int, ambient bool) ([]string, int) {
	sline := structLines[i]
	if m := reJSNamespace.FindStringSubmatch(sline); m != nil {
		header, openIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
		if bodyCol >= 0 {
			nsAmbient := ambient || reJSDeclare.MatchString(sline)
			items, end := jsExportedNamespaceSurface(lines, structLines, header, openIdx, bodyCol, m[1], nsAmbient)
			return items, end - 1
		}
	}
	if className, ok := jsDeclClassName(sline); ok {
		header, openIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
		if bodyCol >= 0 {
			items, end := jsExportedClassSurface(lines, structLines, header, openIdx, bodyCol, className)
			return items, end - 1
		}
	}
	if reJSType.MatchString(sline) || reJSEnum.MatchString(sline) {
		if item, end, ok := collectTypeSurface(lines, structLines, i); ok {
			return []string{item}, end - 1
		}
	}
	return jsValueDeclSurface(lines, structLines, i)
}

func jsExportedNamespaceSurface(lines, structLines []string, header string, openIdx, bodyCol int, nsName string, ambient bool) ([]string, int) {
	end, closeCol := braceBlockEndPosAt(structLines, openIdx, bodyCol)
	out := []string{header}
	bodyLines, structBody := jsNamespaceBodyLines(lines, structLines, openIdx, bodyCol, end, closeCol)
	for _, item := range jsExportedSurfaceItems(bodyLines, structBody, ambient) {
		out = append(out, nsName+"."+item)
	}
	return out, end
}

func jsNamespaceBodyLines(lines, structLines []string, openIdx, bodyCol, end, closeCol int) ([]string, []string) {
	if end == openIdx+1 {
		if closeCol <= bodyCol || closeCol > len(lines[openIdx]) || closeCol > len(structLines[openIdx]) {
			return nil, nil
		}
		return splitJSInlineTopStmts(lines[openIdx][bodyCol+1:closeCol], structLines[openIdx][bodyCol+1:closeCol])
	}
	var rawOut, structOut []string
	if n := min(len(lines[openIdx]), len(structLines[openIdx])); bodyCol+1 < n {
		openRaw, openStruct := lines[openIdx][bodyCol+1:n], structLines[openIdx][bodyCol+1:n]
		if strings.TrimSpace(openRaw) != "" {
			rawOut = append(rawOut, openRaw)
			structOut = append(structOut, openStruct)
		}
	}
	for j := openIdx + 1; j < end-1; j++ {
		rawOut = append(rawOut, lines[j])
		structOut = append(structOut, structLines[j])
	}
	if closeCol > 0 && end-1 < len(lines) {
		limit := min(closeCol, len(lines[end-1]), len(structLines[end-1]))
		if strings.TrimSpace(lines[end-1][:limit]) != "" {
			rawOut = append(rawOut, lines[end-1][:limit])
			structOut = append(structOut, structLines[end-1][:limit])
		}
	}
	return expandJSInlineTopStmts(rawOut, structOut)
}

func expandJSInlineTopStmts(lines, structLines []string) ([]string, []string) {
	var rawOut, structOut []string
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(lines) && i < len(structLines); i++ {
		rParts, sParts := splitJSLineTopStmts(lines[i], structLines[i], &paren, &bracket, &brace, false)
		rawOut = append(rawOut, rParts...)
		structOut = append(structOut, sParts...)
	}
	return rawOut, structOut
}

func splitJSInlineTopStmts(rawBody, structBody string) ([]string, []string) {
	paren, bracket, brace := 0, 0, 0
	return splitJSLineTopStmts(rawBody, structBody, &paren, &bracket, &brace, true)
}

func splitJSLineTopStmts(rawLine, structLine string, paren, bracket, brace *int, trimSingle bool) ([]string, []string) {
	n := min(len(rawLine), len(structLine))
	var rawOut, structOut []string
	start := 0
	for j := 0; j < n; j++ {
		ch := structLine[j]
		updateRustDelims(ch, paren, bracket, brace)
		if *paren != 0 || *bracket != 0 || *brace != 0 {
			continue
		}
		if isJSInlineStmtBreak(ch, structLine[j+1:n]) {
			rawPart, structPart := trimAlignedPair(rawLine[start:j+1], structLine[start:j+1])
			if rawPart != "" {
				rawOut = append(rawOut, rawPart)
				structOut = append(structOut, structPart)
			}
			start = j + 1
		}
	}
	if start == 0 && !trimSingle {
		return []string{rawLine}, []string{structLine}
	}
	if rawPart, structPart := trimAlignedPair(rawLine[start:n], structLine[start:n]); rawPart != "" {
		rawOut = append(rawOut, rawPart)
		structOut = append(structOut, structPart)
	}
	return rawOut, structOut
}

func isJSInlineStmtBreak(ch byte, rest string) bool {
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" {
		return false
	}
	return ch == ';' || (ch == '}' && looksLikeNewDecl(trimmed))
}

func jsValueDeclSurface(lines, structLines []string, i int) ([]string, int) {
	if items, stmtEnd, ok := jsMultiVarDeclSurface(lines, structLines, i); ok {
		return items, stmtEnd
	}
	sline := structLines[i]
	if reJSDestructVar.MatchString(sline) {
		stmt, stmtEnd := collectStatementUntilSemiOrClose(lines, structLines, i)
		return []string{stmt}, stmtEnd
	}
	header, endIdx, bodyCol := collectJSSigHeader(lines, structLines, i)
	nextIdx := endIdx
	if bodyCol >= 0 {
		if reJSVarDecl.MatchString(sline) && !strings.Contains(header, "=>") && !strings.Contains(header, "function") {
			stmt, stmtEnd := collectStatementUntilSemiOrClose(lines, structLines, i)
			return []string{stmt}, stmtEnd
		}
		bodyEnd, closeCol := braceBlockEndPosAt(structLines, endIdx, bodyCol)
		nextIdx = max(endIdx, bodyEnd-1)
		if !jsHeaderHasExplicitReturn(jsSliceHeaderRange(structLines, i, endIdx, bodyCol)) {
			return []string{jsSliceBlockBody(lines, i, bodyEnd, closeCol)}, nextIdx
		}
	}
	if !reJSFunc.MatchString(sline) {
		if stripped, ok := jsStripTypedExprArrowLines(lines[i:endIdx+1], structLines[i:endIdx+1]); ok {
			if bodyCol < 0 {
				_, stmtEnd := collectStatementUntilSemiOrClose(lines, structLines, i)
				nextIdx = max(nextIdx, stmtEnd)
			}
			return []string{stripped}, nextIdx
		}
	}
	return []string{header}, nextIdx
}

func jsMultiVarDeclSurface(lines, structLines []string, i int) ([]string, int, bool) {
	if !reJSVarDecl.MatchString(structLines[i]) && !reJSDestructVar.MatchString(structLines[i]) {
		return nil, i, false
	}
	_, stmtEnd := collectStatementUntilSemiOrClose(lines, structLines, i)
	rawStmt := strings.Join(lines[i:stmtEnd+1], "\n")
	structStmt := strings.Join(structLines[i:stmtEnd+1], "\n")
	loc := reJSVarDeclPrefix.FindStringIndex(structStmt)
	if loc == nil || loc[1] > len(rawStmt) {
		return nil, i, false
	}
	prefix := normalizeAPISpace(rawStmt[:loc[1]], apiSpaceJS)
	rawRest, structRest := trimAlignedPair(rawStmt[loc[1]:], structStmt[loc[1]:])
	if strings.HasSuffix(structRest, ";") {
		rawRest = rawRest[:len(rawRest)-1]
		structRest = structRest[:len(structRest)-1]
	}
	spans := splitJSVarDeclaratorSpans(structRest)
	if len(spans) <= 1 {
		return nil, i, false
	}
	var out []string
	for _, sp := range spans {
		rawD, structD := trimAlignedPair(rawRest[sp[0]:sp[1]], structRest[sp[0]:sp[1]])
		if structD == "" {
			continue
		}
		out = append(out, jsSingleVarDeclaratorSurface(prefix, rawD, structD))
	}
	return out, stmtEnd, true
}

func extractJSVarDeclNames(stmt string) []string {
	loc := reJSVarDeclPrefix.FindStringIndex(stmt)
	if loc == nil {
		return nil
	}
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt[loc[1]:]), ";"))
	lhs := rest
	if eq := findJSTopLevelAssign(rest); eq >= 0 {
		lhs = strings.TrimSpace(rest[:eq])
	}
	if col := findTopLevelColon(lhs); col >= 0 {
		lhs = strings.TrimSpace(lhs[:col])
	}
	var out []string
	collectJSBindingPatternNames(lhs, &out)
	return out
}

func findJSTopLevelAssign(s string) int {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuotedStr(s, i)
		case '=':
			if paren == 0 && bracket == 0 && brace == 0 && (i+1 >= len(s) || (s[i+1] != '>' && s[i+1] != '=')) {
				return i
			}
		default:
			updateRustDelims(s[i], &paren, &bracket, &brace)
		}
	}
	return -1
}

func collectJSBindingPatternNames(pattern string, out *[]string) {
	p := strings.TrimSpace(pattern)
	p = strings.TrimSpace(strings.TrimPrefix(p, "..."))
	if eq := findJSTopLevelAssign(p); eq >= 0 {
		p = strings.TrimSpace(p[:eq])
	}
	if p == "" {
		return
	}
	if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
		collectJSObjectPatternNames(p[1:len(p)-1], out)
		return
	}
	if strings.HasPrefix(p, "[") && strings.HasSuffix(p, "]") {
		for _, part := range splitTopLevelComma(p[1 : len(p)-1]) {
			collectJSBindingPatternNames(part, out)
		}
		return
	}
	if isJSIdent(p) {
		*out = append(*out, p)
	}
}

func collectJSObjectPatternNames(inner string, out *[]string) {
	for _, entry := range splitTopLevelComma(inner) {
		e := strings.TrimSpace(entry)
		if strings.HasPrefix(e, "...") {
			collectJSBindingPatternNames(e[3:], out)
			continue
		}
		if eq := findJSTopLevelAssign(e); eq >= 0 {
			e = strings.TrimSpace(e[:eq])
		}
		if col := findTopLevelColon(e); col >= 0 {
			collectJSBindingPatternNames(e[col+1:], out)
			continue
		}
		if isJSIdent(e) {
			*out = append(*out, e)
		}
	}
}

func splitJSVarDeclaratorSpans(s string) [][2]int {
	var spans [][2]int
	var st jsHeaderState
	brace := 0
	start := 0
	for j := 0; j < len(s); j++ {
		if isSpaceByte(s[j]) {
			continue
		}
		if next, ok := st.consumeWord(s, j, len(s)); ok {
			j = next
			continue
		}
		if isJSArrowAt(s, j, len(s)) {
			st.stepArrow()
			j++
			continue
		}
		if brace == 0 && st.atTop() && s[j] == ',' {
			spans = append(spans, [2]int{start, j})
			start = j + 1
			st = jsHeaderState{}
			continue
		}
		stepJSVarDeclDelim(&st, &brace, s, j)
	}
	if start < len(s) {
		spans = append(spans, [2]int{start, len(s)})
	}
	return spans
}

func stepJSVarDeclDelim(st *jsHeaderState, brace *int, s string, j int) {
	switch s[j] {
	case '{':
		if st.atTop() && *brace == 0 && st.isTypeLiteralBrace() {
			st.stepPunct(s, j)
			return
		}
		*brace++
	case '}':
		if *brace > 0 {
			*brace--
			return
		}
		st.stepPunct(s, j)
	default:
		if *brace == 0 {
			st.stepPunct(s, j)
		}
	}
}

func jsSingleVarDeclaratorSurface(prefix, rawD, structD string) string {
	fullRaw := prefix + " " + rawD
	fullStruct := prefix + " " + structD
	var st jsHeaderState
	chunk, bodyCol, _ := scanJSHeaderLine(fullRaw, fullStruct, &st)
	if bodyCol >= 0 && jsStructHasFuncExpr(fullStruct[:bodyCol]) {
		if stripped, ok := jsStripTypedExprArrow(fullRaw[:bodyCol], fullStruct[:bodyCol]); ok {
			return stripped
		}
		if jsHeaderHasExplicitReturn(fullStruct[:bodyCol]) {
			return normalizeBlockLines([]string{chunk})
		}
		return normalizeBlockLines([]string{fullRaw})
	}
	if stripped, ok := jsStripTypedExprArrow(fullRaw, fullStruct); ok {
		return stripped
	}
	return normalizeBlockLines([]string{fullRaw})
}

func jsStripTypedExprArrowLines(lines, structLines []string) (string, bool) {
	return jsStripTypedExprArrow(strings.Join(lines, " "), strings.Join(structLines, " "))
}

type jsTypedArrowState struct {
	jsHeaderState
	lhsTyped  bool
	inVarType bool
	inRetType bool
	ternary   int
}

func jsStripTypedExprArrow(raw, structural string) (string, bool) {
	n := min(len(raw), len(structural))
	var st jsTypedArrowState
	for j := 0; j < n; j++ {
		if isSpaceByte(structural[j]) {
			continue
		}
		if next, ok := st.consumeWord(structural, j, n); ok {
			if st.atTop() && st.prevTok == "function" {
				return "", false
			}
			j = next
			continue
		}
		if isJSArrowAt(structural, j, n) {
			if st.canCutTypedArrow() {
				return normalizeBlockLines([]string{raw[:j+2]}), true
			}
			st.stepArrow()
			j++
			continue
		}
		st.stepTypedPunct(structural, j)
	}
	return "", false
}

func isJSArrowAt(s string, j, n int) bool {
	return s[j] == '=' && j+1 < n && s[j+1] == '>'
}

func (s *jsTypedArrowState) canCutTypedArrow() bool {
	return s.atTop() && !s.inVarType && (s.inRetType || s.lhsTyped)
}

func (s *jsTypedArrowState) stepTypedPunct(structural string, j int) {
	if s.atTop() {
		if s.stepTopTypedPunct(structural, j) {
			return
		}
	}
	s.stepPunct(structural, j)
}

func (s *jsTypedArrowState) stepTopTypedPunct(structural string, j int) bool {
	switch structural[j] {
	case '?':
		if !s.inType && nextNonSpaceByte(structural, j+1) != ':' {
			s.ternary++
		}
	case ':':
		if s.ternary > 0 {
			s.ternary--
			s.prevTok = ":"
			return true
		}
		if s.prevTok == ")" {
			s.inRetType = true
		} else if !s.seenTopEq {
			s.inVarType = true
		}
	case '=':
		if !isArrowOrCompareEq(structural, j) {
			s.lhsTyped = s.lhsTyped || s.inVarType
			s.inVarType = false
			s.inRetType = false
		}
	}
	return false
}

func nextNonSpaceByte(s string, start int) byte {
	for i := start; i < len(s); i++ {
		if !isSpaceByte(s[i]) {
			return s[i]
		}
	}
	return 0
}

func parseJSLocalExportNames(stmt string) []string {
	open := strings.IndexByte(stmt, '{')
	close := strings.LastIndexByte(stmt, '}')
	if open < 0 || close <= open {
		return nil
	}
	after := strings.TrimSpace(stmt[close+1:])
	if after == "from" || strings.HasPrefix(after, "from ") || strings.HasPrefix(after, "from\"") || strings.HasPrefix(after, "from'") {
		return nil
	}
	var names []string
	for part := range strings.SplitSeq(stmt[open+1:close], ",") {
		if nm := jsLocalExportSpecName(part); nm != "" {
			names = append(names, nm)
		}
	}
	return names
}

func jsLocalExportSpecName(part string) string {
	p := strings.TrimSpace(part)
	p = strings.TrimSpace(strings.TrimPrefix(p, "type "))
	fields := strings.Fields(p)
	if len(fields) == 0 || !isJSIdent(fields[0]) {
		return ""
	}
	return fields[0]
}

func isJSIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isJSWordByte(s[i]) {
			return false
		}
	}
	return s[0] < '0' || s[0] > '9'
}

func collectTypeSurface(lines, structLines []string, start int) (string, int, bool) {
	if reJSType.MatchString(structLines[start]) {
		end, _ := jsTypeSpan(structLines, start)
		return normalizeBlockLines(lines[start:end]), end, true
	}
	if openIdx, ok := findBraceOpen(structLines, start); ok {
		end := braceBlockEnd(structLines, openIdx)
		return normalizeBlockLines(lines[start:end]), end, true
	}
	return "", 0, false
}

// jsTypeSpan scans the interface or type alias whose head is on line start and
// returns the line after its last and the braces open at its top level, as
// {line, column}.
func jsTypeSpan(structLines []string, start int) (end int, opens [][2]int) {
	scan := jsTypeScan{alias: !reJSInterface.MatchString(structLines[start])}
	for i := start; i < len(structLines); i++ {
		if scan.line(structLines[i], i) || scan.depth == 0 && !jsTypeContinues(structLines, i, scan.alias) {
			return i + 1, scan.opens
		}
	}
	return len(structLines), scan.opens
}

type jsTypeScan struct {
	alias bool
	depth int
	opens [][2]int
}

// line reads one line and reports whether the declaration ends on it.
func (s *jsTypeScan) line(line string, at int) bool {
	for j := 0; j < len(line); j++ {
		if line[j] == '{' && s.depth == 0 {
			s.opens = append(s.opens, [2]int{at, j})
		}
		s.depth += jsTypeBracket(line, j)
		if s.depth < 0 {
			return true
		}
		if s.depth == 0 && (line[j] == ';' || line[j] == '}' && !s.alias) {
			return true
		}
	}
	return false
}

// jsTypeBracket is +1 where line[j] opens a bracket and -1 where it closes one.
// In a type, every < and > but the one in => is a bracket.
func jsTypeBracket(line string, j int) int {
	switch line[j] {
	case '{', '(', '[', '<':
		return 1
	case '}', ')', ']':
		return -1
	case '>':
		if j == 0 || line[j-1] != '=' {
			return -1
		}
	}
	return 0
}

func jsTypeContinues(structLines []string, i int, alias bool) bool {
	next := ""
	for j := i + 1; j < len(structLines) && next == ""; j++ {
		next = strings.TrimSpace(structLines[j])
	}
	if next == "" {
		return false
	}
	if !alias {
		return !looksLikeNewDecl(next)
	}
	return reJSTypeUnfinished.MatchString(structLines[i]) || reJSTypeGoesOn.MatchString(next)
}

func collectStatementUntilSemiOrClose(lines, structLines []string, start int) (string, int) {
	return collectStatementUntilMode(lines, structLines, start, apiSpaceJS, func(_, next string) bool {
		return looksLikeNewDecl(next) || strings.TrimSpace(next) == ""
	})
}

func collectRustStatementUntilSemiOrClose(lines, structLines []string, start int) (string, int) {
	return collectStatementUntilMode(lines, structLines, start, apiSpaceRust, func(_, next string) bool {
		return looksLikeNewDecl(next) || strings.TrimSpace(next) == ""
	})
}

func collectStatementUntilMode(lines, structLines []string, start int, mode apiSpaceMode, stopBefore func(cur, next string) bool) (string, int) {
	stmt, endIdx, _ := collectStatementUntilModePos(lines, structLines, start, mode, stopBefore)
	return stmt, endIdx
}

func collectStatementUntilModePos(lines, structLines []string, start int, mode apiSpaceMode, stopBefore func(cur, next string) bool) (string, int, int) {
	paren, bracket, brace := 0, 0, 0
	for i := start; i < len(lines); i++ {
		for j := 0; j < len(structLines[i]); j++ {
			ch := structLines[i][j]
			if paren == 0 && bracket == 0 && brace == 0 && ch == ';' {
				endCol := min(j+1, len(lines[i]))
				return normalizeBlockLinesMode(sliceLinePrefix(lines[start:i+1], endCol), mode), i, endCol
			}
			updateRustDelims(ch, &paren, &bracket, &brace)
		}
		if paren == 0 && bracket == 0 && brace == 0 && (i+1 >= len(lines) || stopBefore(structLines[i], structLines[i+1])) {
			return normalizeBlockLinesMode(lines[start:i+1], mode), i, -1
		}
	}
	return normalizeBlockLinesMode(lines[start:], mode), len(lines) - 1, -1
}

func sliceLinePrefix(seg []string, endCol int) []string {
	if endCol < 0 || len(seg) == 0 {
		return seg
	}
	last := len(seg) - 1
	if endCol >= len(seg[last]) {
		return seg
	}
	out := slices.Clone(seg)
	out[last] = out[last][:endCol]
	return out
}

type jsClassMember struct {
	item      string
	privNames []string
}

func jsExportedClassSurface(lines, structLines []string, header string, openIdx, bodyCol int, className string) ([]string, int) {
	end, closeCol := braceBlockEndPosAt(structLines, openIdx, bodyCol)
	out := []string{header}
	if end == openIdx+1 {
		members := jsInlineClassMembers(lines[openIdx], structLines[openIdx], bodyCol, closeCol, className)
		return appendJSClassMembers(out, members, className), end
	}
	var members []jsClassMember
	lineIdx, col := openIdx, bodyCol+1
	for lineIdx < end {
		stepMembers, nextLine, nextCol := jsClassBodyStep(lines, structLines, lineIdx, col, end, closeCol, className)
		members = append(members, stepMembers...)
		if nextLine < lineIdx || (nextLine == lineIdx && nextCol <= col) {
			lineIdx, col = lineIdx+1, 0
			continue
		}
		lineIdx, col = nextLine, nextCol
	}
	return appendJSClassMembers(out, members, className), end
}

func appendJSClassMembers(out []string, members []jsClassMember, className string) []string {
	privDecls := map[string][]string{}
	for _, m := range members {
		if m.item == "" {
			continue
		}
		if len(m.privNames) == 0 {
			out = append(out, m.item)
			continue
		}
		for _, nm := range m.privNames {
			privDecls[nm] = append(privDecls[nm], m.item)
		}
	}
	if len(privDecls) == 0 {
		return out
	}
	return appendReferencedDecls(out, nil, privDecls, nil, func(item string, enqueue func(string)) {
		scanJSClassPrivRefs(item, className, privDecls, enqueue)
	})
}

func scanJSClassPrivRefs(item, className string, privDecls map[string][]string, enqueue func(string)) {
	prefix := className + "."
	rest, ok := strings.CutPrefix(item, prefix)
	if !ok {
		return
	}
	structRest := string(blankCStyleStructure([]byte(rest), jsCommentOpts))
	for _, nm := range reJSPrivateHashRef.FindAllString(structRest, -1) {
		if _, ok := privDecls[nm]; ok {
			enqueue(nm)
		}
	}
	scanJSClassReceiverRefs(rest, structRest, className, privDecls, enqueue)
	for _, expr := range []string{jsItemBodyExpr(item), jsItemValueExpr(item), jsComputedMemberKeyExpr(item)} {
		if expr == "" {
			continue
		}
		scanJSClassExprPrivRefs(expr, privDecls, enqueue)
	}
}

func scanJSClassReceiverRefs(raw, structural, className string, privDecls map[string][]string, enqueue func(string)) {
	n := min(len(raw), len(structural))
	for _, idx := range reJSIdentToken.FindAllStringIndex(structural[:n], -1) {
		if idx[0] > 0 && structural[idx[0]-1] == '.' {
			continue
		}
		tok := structural[idx[0]:idx[1]]
		if tok != "this" && (className == "" || className == "default" || tok != className) {
			continue
		}
		if nm := readJSReceiverMember(raw[:n], structural[:n], idx[1]); nm != "" {
			if _, ok := privDecls[nm]; ok {
				enqueue(nm)
			}
		}
	}
}

func skipJSSpaces(s string, pos int) int {
	for pos < len(s) && isSpaceByte(s[pos]) {
		pos++
	}
	return pos
}

func readJSReceiverMember(raw, structural string, pos int) string {
	pos = skipJSSpaces(structural, pos)
	if pos >= len(structural) {
		return ""
	}
	if structural[pos] == '[' {
		return readJSBracketStringKey(raw[pos:])
	}
	if strings.HasPrefix(structural[pos:], "?.") {
		pos += 2
	} else if structural[pos] == '.' {
		pos++
	} else {
		return ""
	}
	pos = skipJSSpaces(structural, pos)
	if pos < len(structural) && structural[pos] == '[' {
		return readJSBracketStringKey(raw[pos:])
	}
	return readJSMemberIdent(structural, pos)
}

func readJSMemberIdent(s string, pos int) string {
	start := pos
	if pos < len(s) && s[pos] == '#' {
		pos++
	}
	for pos < len(s) && isJSWordByte(s[pos]) {
		pos++
	}
	if pos == start || (pos == start+1 && s[start] == '#') {
		return ""
	}
	return s[start:pos]
}

func readJSBracketStringKey(raw string) string {
	m := reJSPrivateBrkRef.FindStringSubmatchIndex(raw)
	if m == nil || m[0] != 0 {
		return ""
	}
	if m[2] >= 0 {
		return raw[m[2]:m[3]]
	}
	if m[4] >= 0 {
		return raw[m[4]:m[5]]
	}
	return ""
}

func scanJSClassExprPrivRefs(expr string, privDecls map[string][]string, enqueue func(string)) {
	structExpr := string(blankCStyleStructure([]byte(expr), jsCommentOpts))
	for _, m := range reJSPrivateDotRef.FindAllStringSubmatch(structExpr, -1) {
		if _, ok := privDecls[m[1]]; ok {
			enqueue(m[1])
		}
	}
	for _, m := range reJSPrivateBrkRef.FindAllStringSubmatch(expr, -1) {
		nm := m[1]
		if nm == "" {
			nm = m[2]
		}
		if _, ok := privDecls[nm]; ok {
			enqueue(nm)
		}
	}
	for _, m := range reJSPrivateDestruct.FindAllStringSubmatch(structExpr, -1) {
		for _, nm := range extractJSDestructPropKeys(m[1]) {
			if _, ok := privDecls[nm]; ok {
				enqueue(nm)
			}
		}
	}
}

func extractJSDestructPropKeys(inner string) []string {
	var out []string
	for _, entry := range splitTopLevelComma(inner) {
		e := strings.TrimSpace(entry)
		if e == "" || strings.HasPrefix(e, "...") {
			continue
		}
		if col := findTopLevelColon(e); col >= 0 {
			e = strings.TrimSpace(e[:col])
		} else if eq := findJSTopLevelAssign(e); eq >= 0 {
			e = strings.TrimSpace(e[:eq])
		}
		if isJSIdent(e) {
			out = append(out, e)
		}
	}
	return out
}

func jsClassMemberPrivNames(rawHead, structHead string, isMethod bool) []string {
	if !reJSPrivate.MatchString(structHead) {
		return nil
	}
	if isMethod {
		if nm := jsMatchMethodHead(reJSPrivateMethodHead, structHead); nm != "" {
			return []string{nm}
		}
		nm := jsMemberMethodName(structHead)
		if nm == "" {
			nm = jsMemberMethodName(rawHead)
		}
		if nm == "constructor" {
			names := []string{"constructor"}
			for _, m := range reJSCtorParamProp.FindAllStringSubmatch(rawHead, -1) {
				names = append(names, m[1])
			}
			return names
		}
		return jsNormalizePrivMemberName(nm)
	}
	if m := reJSPrivateClassProp.FindStringSubmatch(structHead); m != nil {
		return []string{m[1]}
	}
	if m := reJSClassProp.FindStringSubmatch(structHead); m != nil {
		return jsNormalizePrivMemberName(m[1])
	}
	if m := reJSClassProp.FindStringSubmatch(rawHead); m != nil {
		return jsNormalizePrivMemberName(m[1])
	}
	return nil
}

func jsNormalizePrivMemberName(nm string) []string {
	if nm == "" {
		return nil
	}
	if len(nm) >= 2 && ((nm[0] == '"' && nm[len(nm)-1] == '"') || (nm[0] == '\'' && nm[len(nm)-1] == '\'')) {
		return []string{nm[1 : len(nm)-1]}
	}
	return []string{nm}
}

func jsClassLineLimit(lines, structLines []string, lineIdx, end, closeCol int) int {
	limit := min(len(lines[lineIdx]), len(structLines[lineIdx]))
	if lineIdx == end-1 && closeCol >= 0 && closeCol < limit {
		return closeCol
	}
	return limit
}

func jsClassMultilineStep(lines, structLines []string, lineIdx, col, end, closeCol int, className string) (jsClassMember, int, int) {
	mLines, mStruct := jsMaskedClassSlice(lines, structLines, lineIdx, col, end, closeCol)
	m, relNext, nextCol := jsClassMemberSurface(mLines, mStruct, 0, className)
	if nextCol >= 0 {
		return m, lineIdx + relNext, nextCol
	}
	return m, lineIdx + relNext + 1, 0
}

func jsClassBodyStep(lines, structLines []string, lineIdx, col, end, closeCol int, className string) ([]jsClassMember, int, int) {
	limit := jsClassLineLimit(lines, structLines, lineIdx, end, closeCol)
	if col >= limit {
		return nil, lineIdx + 1, 0
	}
	rawTail := lines[lineIdx][col:limit]
	structTail := structLines[lineIdx][col:limit]
	var out []jsClassMember
	for pos := 0; pos < len(rawTail); {
		pos = skipJSSpaceAndSemi(rawTail, pos)
		if pos >= len(rawTail) {
			break
		}
		member, nextPos, complete := nextJSInlineMember(rawTail, structTail, pos)
		if !complete {
			m, nextLine, nextCol := jsClassMultilineStep(lines, structLines, lineIdx, col+pos, end, closeCol, className)
			if m.item != "" {
				out = append(out, m)
			}
			return out, nextLine, nextCol
		}
		if member.item != "" {
			member.item = className + "." + member.item
			out = append(out, member)
		}
		if nextPos <= pos {
			break
		}
		pos = nextPos
	}
	return out, lineIdx + 1, 0
}

func jsMaskedClassSlice(lines, structLines []string, openIdx, col, end, closeCol int) ([]string, []string) {
	n := end - openIdx
	mLines := make([]string, n)
	mStruct := make([]string, n)
	copy(mLines, lines[openIdx:end])
	copy(mStruct, structLines[openIdx:end])
	pad := strings.Repeat(" ", col)
	mLines[0] = pad + mLines[0][col:]
	mStruct[0] = pad + mStruct[0][col:]
	if closeCol >= 0 {
		last := n - 1
		if closeCol <= len(mLines[last]) {
			mLines[last] = mLines[last][:closeCol]
		}
		if closeCol <= len(mStruct[last]) {
			mStruct[last] = mStruct[last][:closeCol]
		}
	}
	return mLines, mStruct
}

func jsInlineClassMembers(line, sline string, open, closeCol int, className string) []jsClassMember {
	if closeCol < 0 {
		closeCol = strings.LastIndexByte(sline, '}')
	}
	if open < 0 || closeCol <= open || closeCol > len(line) || closeCol > len(sline) {
		return nil
	}
	return jsInlineClassMembersRange(line[open+1:closeCol], sline[open+1:closeCol], className)
}

func jsInlineClassMembersRange(rawBody, structBody, className string) []jsClassMember {
	var out []jsClassMember
	for pos := 0; pos < len(rawBody); {
		pos = skipJSSpaceAndSemi(rawBody, pos)
		if pos >= len(rawBody) {
			break
		}
		member, nextPos, _ := nextJSInlineMember(rawBody, structBody, pos)
		if member.item != "" {
			member.item = className + "." + member.item
			out = append(out, member)
		}
		if nextPos <= pos {
			break
		}
		pos = nextPos
	}
	return out
}

func skipJSSpaceAndSemi(s string, pos int) int {
	for pos < len(s) && (isSpaceByte(s[pos]) || s[pos] == ';') {
		pos++
	}
	return pos
}

func jsMatchesClassMethod(raw, structural string) bool {
	return jsMemberMethodName(structural) != "" || jsMemberMethodName(raw) != ""
}

func jsMatchesClassProp(raw, structural string) bool {
	return reJSClassProp.MatchString(structural) || reJSClassProp.MatchString(raw) || reJSPrivateClassProp.MatchString(structural)
}

func nextJSInlineMember(rawBody, structBody string, pos int) (jsClassMember, int, bool) {
	if structBody[pos] == '@' {
		afterDec, openP, openB, openBr := consumeJSDecoratorsInLine(structBody, pos)
		if openP > 0 || openB > 0 || openBr > 0 {
			return jsClassMember{}, pos, false
		}
		if afterDec >= len(structBody) {
			return jsClassMember{}, afterDec, true
		}
		pos = afterDec
	}
	rawRest := rawBody[pos:]
	structRest := structBody[pos:]
	if reJSStaticBlock.MatchString(structRest) {
		if braceIdx := strings.IndexByte(structRest, '{'); braceIdx >= 0 {
			end, closed := skipBalancedBracesChecked(structRest, braceIdx)
			return jsClassMember{}, pos + end, closed
		}
	}
	if jsMatchesClassMethod(rawRest, structRest) || jsIsPrivateMethod(structRest) {
		return jsInlineMethodMember(rawRest, structRest, pos, len(structBody))
	}
	if jsMatchesClassProp(rawRest, structRest) {
		return jsInlineClassPropMember(rawRest, structRest, pos)
	}
	end, closed := skipJSInlineUnknown(structRest)
	return jsClassMember{}, pos + end, closed
}

func jsInlineMethodMember(rawRest, structRest string, pos, endPos int) (jsClassMember, int, bool) {
	var st jsHeaderState
	chunk, bodyCol, done := scanJSHeaderLine(rawRest, structRest, &st)
	nextPos, complete := endPos, false
	bodyEnd := 0
	if bodyCol >= 0 {
		end, closed := skipBalancedBracesChecked(structRest, bodyCol)
		bodyEnd = end
		nextPos, complete = pos+end, closed
	} else if done {
		nextPos, complete = pos+len(chunk), true
	}
	privNames := jsClassMemberPrivNames(chunk, structRest, true)
	if bodyCol >= 0 && !jsClassMethodHasExplicitReturn(structRest[:bodyCol]) {
		return jsClassMember{item: normalizeBlockLines([]string{rawRest[:bodyEnd]}), privNames: privNames}, nextPos, complete
	}
	return jsClassMember{item: normalizeBlockLines([]string{chunk}), privNames: privNames}, nextPos, complete
}

func jsInlineClassPropMember(rawRest, structRest string, pos int) (jsClassMember, int, bool) {
	var st jsHeaderState
	chunk, bodyCol, _ := scanJSHeaderLine(rawRest, structRest, &st)
	privNames := jsClassMemberPrivNames(rawRest, structRest, false)
	if bodyCol >= 0 && jsStructHasFuncExpr(structRest[:bodyCol]) {
		end, closed := skipBalancedBracesChecked(structRest, bodyCol)
		if stripped, ok := jsStripTypedExprArrow(rawRest[:bodyCol], structRest[:bodyCol]); ok {
			return jsClassMember{item: stripped, privNames: privNames}, pos + end, closed
		}
		if jsHeaderHasExplicitReturn(structRest[:bodyCol]) {
			return jsClassMember{item: normalizeBlockLines([]string{chunk}), privNames: privNames}, pos + end, closed
		}
		return jsClassMember{item: normalizeBlockLines([]string{rawRest[:end]}), privNames: privNames}, pos + end, closed
	}
	end, hasSemi := findJSInlineStmtEnd(structRest)
	if stripped, ok := jsStripTypedExprArrow(rawRest[:end], structRest[:end]); ok {
		return jsClassMember{item: stripped, privNames: privNames}, pos + end, hasSemi
	}
	return jsClassMember{item: normalizeBlockLines([]string{rawRest[:end]}), privNames: privNames}, pos + end, hasSemi
}

func jsStructHasFuncExpr(s string) bool {
	return strings.Contains(s, "=>") || strings.Contains(s, "function")
}

func jsStructRangeHasFuncExpr(structLines []string, start, end, bodyCol int) bool {
	for idx := start; idx <= end; idx++ {
		seg := structLines[idx]
		if idx == end && bodyCol >= 0 && bodyCol <= len(seg) {
			seg = seg[:bodyCol]
		}
		if jsStructHasFuncExpr(seg) {
			return true
		}
	}
	return false
}

func findJSInlineStmtEnd(s string) (int, bool) {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		if paren == 0 && bracket == 0 && brace == 0 && s[i] == ';' {
			return i + 1, true
		}
		updateRustDelims(s[i], &paren, &bracket, &brace)
	}
	return len(s), false
}

func skipJSInlineUnknown(s string) (int, bool) {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		if paren == 0 && bracket == 0 && brace == 0 {
			if s[i] == ';' {
				return i + 1, true
			}
			if s[i] == '{' {
				return skipBalancedBracesChecked(s, i)
			}
		}
		updateRustDelims(s[i], &paren, &bracket, &brace)
	}
	return len(s), false
}

func skipJSDecoratorsAt(structLines []string, start int) (int, int) {
	return skipJSDecoratorsFrom(structLines, start, 0)
}

func skipJSDecoratorsFrom(structLines []string, start, startCol int) (int, int) {
	i := start
	col := startCol
	for i < len(structLines) {
		s := structLines[i]
		for col < len(s) && isSpaceByte(s[col]) {
			col++
		}
		if col >= len(s) || s[col] != '@' {
			return i, col
		}
		nextCol, p, b, br := consumeJSDecoratorsInLine(s, col)
		if p == 0 && b == 0 && br == 0 {
			return i, nextCol
		}
		i, col = finishMultilineJSDecorator(structLines, i+1, p, b, br)
		i, col = consumeMultilineDecoratorPostfix(structLines, i, col)
	}
	return len(structLines) - 1, len(structLines[len(structLines)-1])
}

func consumeMultilineDecoratorPostfix(structLines []string, i, col int) (int, int) {
	if i >= len(structLines) {
		return i, col
	}
	s := structLines[i]
	if col < len(s) && s[col] == '<' {
		if end, ok := scanBalancedAngle(s, col); ok {
			col = end
		}
	}
	if col < len(s) && s[col] == '(' {
		end, p, b, br := scanJSBalancedParen(s, col)
		if p == 0 && b == 0 && br == 0 {
			return i, end
		}
		return finishMultilineJSDecorator(structLines, i+1, p, b, br)
	}
	return i, col
}

func finishMultilineJSDecorator(structLines []string, start, p, b, br int) (int, int) {
	for i := start; i < len(structLines); i++ {
		s := structLines[i]
		for j := 0; j < len(s); j++ {
			updateRustDelims(s[j], &p, &b, &br)
			if p == 0 && b == 0 && br == 0 {
				return i, j + 1
			}
		}
	}
	return len(structLines) - 1, len(structLines[len(structLines)-1])
}

func consumeJSDecoratorsInLine(s string, pos int) (int, int, int, int) {
	for pos < len(s) {
		for pos < len(s) && isSpaceByte(s[pos]) {
			pos++
		}
		if pos >= len(s) || s[pos] != '@' {
			return pos, 0, 0, 0
		}
		nextPos, p, b, br := consumeOneJSDecorator(s, pos)
		if p > 0 || b > 0 || br > 0 {
			return nextPos, p, b, br
		}
		if nextPos <= pos {
			return len(s), 0, 0, 0
		}
		pos = nextPos
	}
	return pos, 0, 0, 0
}

func consumeOneJSDecorator(s string, pos int) (int, int, int, int) {
	p := pos + 1
	for p < len(s) && isSpaceByte(s[p]) {
		p++
	}
	if p >= len(s) {
		return p, 0, 0, 0
	}
	if s[p] == '(' {
		end, op, ob, obr := scanJSBalancedParen(s, p)
		if op > 0 || ob > 0 || obr > 0 {
			return end, op, ob, obr
		}
		p = end
	} else {
		p = scanJSDecoratorChain(s, p)
	}
	if p < len(s) && s[p] == '<' {
		if end, ok := scanBalancedAngle(s, p); ok {
			p = end
		}
	}
	if p < len(s) && s[p] == '(' {
		return scanJSBalancedParen(s, p)
	}
	return p, 0, 0, 0
}

func scanJSDecoratorChain(s string, p int) int {
	for p < len(s) && (isJSIdentByte(s[p]) || s[p] == '.') {
		p++
	}
	return p
}

func isJSIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func scanJSBalancedParen(s string, start int) (int, int, int, int) {
	p, b, br := 0, 0, 0
	for i := start; i < len(s); i++ {
		updateRustDelims(s[i], &p, &b, &br)
		if p == 0 && b == 0 && br == 0 {
			return i + 1, 0, 0, 0
		}
	}
	return len(s), p, b, br
}

func scanBalancedAngle[T string | []byte](s T, start int) (int, bool) {
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '<':
			depth++
		case '>':
			if i > start && s[i-1] == '=' {
				continue
			}
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return start, false
}

func jsNextColAfterBrace(closeCol int) int {
	if closeCol < 0 {
		return -1
	}
	return closeCol + 1
}

func jsClassMemberSurface(lines, structLines []string, j int, className string) (jsClassMember, int, int) {
	rawLine := lines[j]
	sline := structLines[j]
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" {
		return jsClassMember{}, j, -1
	}
	if strings.HasPrefix(trimmed, "@") {
		endIdx, col := skipJSDecoratorsAt(structLines, j)
		if col >= len(structLines[endIdx]) {
			return jsClassMember{}, endIdx, -1
		}
		mLines, mStruct := jsMaskedClassSlice(lines, structLines, endIdx, col, len(lines), -1)
		member, relNext, nextCol := jsClassMemberSurface(mLines, mStruct, 0, className)
		return member, endIdx + relNext, nextCol
	}
	if jsMatchesClassMethod(rawLine, sline) || jsIsPrivateMethod(sline) {
		return jsClassCallableSurface(lines, structLines, j, className)
	}
	if reJSStaticBlock.MatchString(sline) {
		bodyEnd, closeCol := braceBlockEndPosAt(structLines, j, strings.IndexByte(sline, '{'))
		return jsClassMember{}, max(j, bodyEnd-1), jsNextColAfterBrace(closeCol)
	}
	if jsMatchesClassProp(rawLine, sline) {
		return jsClassPropSurface(lines, structLines, j, className)
	}
	return jsClassMember{}, j, -1
}

func jsClassCallableSurface(lines, structLines []string, j int, className string) (jsClassMember, int, int) {
	mHeader, endIdx, bodyCol, nextCol := collectJSSigHeaderPos(lines, structLines, j)
	next := endIdx
	bodyEnd, closeCol := endIdx+1, -1
	if bodyCol >= 0 {
		bodyEnd, closeCol = braceBlockEndPosAt(structLines, endIdx, bodyCol)
		if bodyEnd > endIdx+1 {
			next = bodyEnd - 1
		}
		nextCol = jsNextColAfterBrace(closeCol)
	}
	privNames := jsClassMemberPrivNames(mHeader, structLines[j], true)
	if bodyCol >= 0 && !jsClassMethodHasExplicitReturn(jsSliceHeaderRange(structLines, j, endIdx, bodyCol)) {
		return jsClassMember{item: className + "." + jsSliceBlockBody(lines, j, bodyEnd, closeCol), privNames: privNames}, next, nextCol
	}
	return jsClassMember{item: className + "." + mHeader, privNames: privNames}, next, nextCol
}

func jsClassPropSurface(lines, structLines []string, j int, className string) (jsClassMember, int, int) {
	header, endIdx, bodyCol := collectJSSigHeader(lines, structLines, j)
	privNames := jsClassMemberPrivNames(lines[j], structLines[j], false)
	if bodyCol >= 0 && jsStructRangeHasFuncExpr(structLines, j, endIdx, bodyCol) {
		bodyEnd, closeCol := braceBlockEndPosAt(structLines, endIdx, bodyCol)
		next := max(endIdx, bodyEnd-1)
		nextCol := jsNextColAfterBrace(closeCol)
		if stripped, ok := jsStripTypedExprArrowLines(lines[j:endIdx+1], structLines[j:endIdx+1]); ok {
			return jsClassMember{item: className + "." + stripped, privNames: privNames}, next, nextCol
		}
		if jsHeaderHasExplicitReturn(jsSliceHeaderRange(structLines, j, endIdx, bodyCol)) {
			return jsClassMember{item: className + "." + header, privNames: privNames}, next, nextCol
		}
		return jsClassMember{item: className + "." + jsSliceBlockBody(lines, j, bodyEnd, closeCol), privNames: privNames}, next, nextCol
	}
	prop, propEnd, nextCol := collectStatementUntilModePos(lines, structLines, j, apiSpaceJS, jsClassPropStopsBefore)
	propRaw := sliceLinePrefix(lines[j:propEnd+1], nextCol)
	propStruct := sliceLinePrefix(structLines[j:propEnd+1], nextCol)
	if stripped, ok := jsStripTypedExprArrowLines(propRaw, propStruct); ok {
		return jsClassMember{item: className + "." + stripped, privNames: privNames}, propEnd, nextCol
	}
	return jsClassMember{item: className + "." + prop, privNames: privNames}, propEnd, nextCol
}

func jsSliceHeaderRange(structLines []string, start, end, bodyCol int) string {
	parts := make([]string, 0, end-start+1)
	for idx := start; idx <= end && idx < len(structLines); idx++ {
		seg := structLines[idx]
		if idx == end && bodyCol >= 0 && bodyCol <= len(seg) {
			seg = seg[:bodyCol]
		}
		parts = append(parts, seg)
	}
	return strings.Join(parts, "\n")
}

func jsSliceBlockBody(lines []string, start, bodyEnd, closeCol int) string {
	return sliceBlockBodyMode(lines, start, bodyEnd, closeCol, apiSpaceJS)
}

func sliceBlockBodyMode(lines []string, start, bodyEnd, closeCol int, mode apiSpaceMode) string {
	if bodyEnd <= start || bodyEnd > len(lines) {
		return normalizeBlockLinesMode(lines[start:], mode)
	}
	parts := make([]string, 0, bodyEnd-start)
	for idx := start; idx < bodyEnd; idx++ {
		seg := lines[idx]
		if idx == bodyEnd-1 && closeCol >= 0 && closeCol < len(seg) {
			seg = seg[:closeCol+1]
		}
		parts = append(parts, seg)
	}
	return normalizeBlockLinesMode(parts, mode)
}

func jsHeaderHasExplicitReturn(structHead string) bool {
	if eq := findJSTopLevelAssign(structHead); eq >= 0 {
		if findTopLevelColon(structHead[:eq]) >= 0 {
			return true
		}
		return jsFuncHeadHasReturnType(structHead[eq+1:])
	}
	return jsFuncHeadHasReturnType(structHead)
}

func jsClassMethodHasExplicitReturn(structHead string) bool {
	return jsIsConstructorOrSetter(structHead) || jsFuncHeadHasReturnType(structHead)
}

func jsIsConstructorOrSetter(structHead string) bool {
	s := strings.TrimSpace(structHead)
	for {
		m := reJSMemberModPrefix.FindStringIndex(s)
		if m == nil {
			break
		}
		s = strings.TrimSpace(s[m[1]:])
	}
	if strings.HasPrefix(s, "constructor") {
		rest := s[len("constructor"):]
		return rest == "" || isSpaceByte(rest[0]) || rest[0] == '(' || rest[0] == '<'
	}
	if strings.HasPrefix(s, "set") && len(s) > 3 && isSpaceByte(s[3]) {
		rest := strings.TrimSpace(s[3:])
		return rest != "" && rest[0] != '(' && rest[0] != '<'
	}
	return false
}

type jsHeadDepth struct {
	paren      int
	bracket    int
	angle      int
	brace      int
	paramClose int
}

func (d *jsHeadDepth) atTop() bool {
	return d.paren == 0 && d.bracket == 0 && d.angle == 0 && d.brace == 0
}

func (d *jsHeadDepth) step(s string, i int) {
	ch := s[i]
	if ch == '>' && i > 0 && s[i-1] == '=' {
		return
	}
	switch ch {
	case '(':
		d.paren++
	case ')':
		if d.paramClose < 0 && d.paren == 1 && d.bracket == 0 && d.angle == 0 && d.brace == 0 {
			d.paramClose = i
		}
		d.paren = max(0, d.paren-1)
	case '[':
		d.bracket++
	case ']':
		d.bracket = max(0, d.bracket-1)
	case '<':
		if d.paren == 0 && d.bracket == 0 && d.brace == 0 {
			d.angle++
		}
	case '>':
		if d.paren == 0 && d.bracket == 0 && d.brace == 0 && d.angle > 0 {
			d.angle--
		}
	case '{':
		d.brace++
	case '}':
		d.brace = max(0, d.brace-1)
	}
}

func jsFuncHeadHasReturnType(structHead string) bool {
	d := jsHeadDepth{paramClose: -1}
	stop := len(structHead)
	for i := 0; i < len(structHead); i++ {
		if d.atTop() && isJSArrowAt(structHead, i, len(structHead)) {
			stop = i
			break
		}
		d.step(structHead, i)
	}
	if d.paramClose < 0 || d.paramClose >= stop {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(structHead[d.paramClose+1:stop]), ":")
}

func jsClassPropStopsBefore(cur, next string) bool {
	trimmedNext := strings.TrimSpace(next)
	if trimmedNext == "" || strings.HasPrefix(trimmedNext, "}") || looksLikeNewDecl(next) {
		return true
	}
	trimmedCur := strings.TrimSpace(cur)
	for _, suf := range []string{"=", ":", ",", "|", "&", "=>", "?"} {
		if strings.HasSuffix(trimmedCur, suf) {
			return false
		}
	}
	return strings.HasPrefix(trimmedNext, "@") ||
		jsClassMethodName(next) != "" ||
		jsIsPrivateMethod(next) ||
		reJSStaticBlock.MatchString(next) ||
		reJSClassProp.MatchString(next) ||
		reJSPrivateClassProp.MatchString(next)
}

var (
	rePyDefHead       = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)`)
	rePyClass         = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	rePyField         = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*:\s*([^=#]+)`)
	rePyPubVar        = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*|__all__)\s*(?::[^=]+(?:=.*)?|=(?:[^=].*|$))`)
	rePyDunderAllAug  = regexp.MustCompile(`^__all__\s*(?:\+=|\.(?:append|extend)\s*\()`)
	rePySlotsAug      = regexp.MustCompile(`^__slots__\s*(?:\+=|\.(?:append|extend)\s*\()`)
	rePyPrivVar       = regexp.MustCompile(`^(_[A-Za-z0-9_]*)\s*(?::[^=]+(?:=.*)?|=(?:[^=].*|$))`)
	rePyTypeAliasHead = regexp.MustCompile(`^type\s+([A-Za-z_][A-Za-z0-9_]*)`)
	rePyFromImport    = regexp.MustCompile(`^\s*from\s+(\.+[A-Za-z0-9_.]*|[A-Za-z_][A-Za-z0-9_.]*)\s+import\s+(.+)$`)
	rePyImport        = regexp.MustCompile(`^\s*import\s+(.+)$`)
	rePyImportStart   = regexp.MustCompile(`^\s*(?:from\s+(?:\.|[A-Za-z_])|import\s+)`)
	rePyTypeChecking  = regexp.MustCompile(`^if\s+(?:typing\.)?TYPE_CHECKING\s*:`)
	rePyMainGuard     = regexp.MustCompile(`^if\s+__name__\s*==\s*(?:"__main__"|'__main__')\s*:`)
	rePyHardSuite     = regexp.MustCompile(`^(?:(?:if|elif|with|async\s+with)(?:\s|\()|except(?:\s*\*|\s|:)|(?:else|try|finally)\s*:)`)
	rePySoftSuite     = regexp.MustCompile(`^(?:match|case)(?:\s+[^=:]|\s*\()`)
	rePyDottedIdent   = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*\b`)
	pyKWSkip          = []string{
		"try", "finally", "else", "except", "pass", "return", "raise",
		"yield", "break", "continue", "del", "assert", "import", "from",
		"if", "elif", "for", "while", "with", "class", "def",
	}
)

func matchPyDef(line string) (indent, name string, ok bool) {
	loc := rePyDefHead.FindStringSubmatchIndex(line)
	if loc == nil {
		return "", "", false
	}
	rest := strings.TrimSpace(line[loc[1]:])
	if strings.HasPrefix(rest, "[") {
		after, closed := stripLeadingBracketGroupChecked(rest)
		if !closed {
			return line[loc[2]:loc[3]], line[loc[4]:loc[5]], true
		}
		rest = after
	}
	if !strings.HasPrefix(rest, "(") {
		return "", "", false
	}
	return line[loc[2]:loc[3]], line[loc[4]:loc[5]], true
}

func matchPyTypeAlias(line string) (string, bool) {
	loc := rePyTypeAliasHead.FindStringSubmatchIndex(line)
	if loc == nil {
		return "", false
	}
	rest := strings.TrimSpace(line[loc[1]:])
	if strings.HasPrefix(rest, "[") {
		after, closed := stripLeadingBracketGroupChecked(rest)
		if !closed {
			return line[loc[2]:loc[3]], true
		}
		rest = after
	}
	if !strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "==") {
		return "", false
	}
	return line[loc[2]:loc[3]], true
}

func stripLeadingBracketGroupChecked(s string) (string, bool) {
	if !strings.HasPrefix(s, "[") {
		return s, false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return s, false
}

type pyAdapter struct{}

// PythonAdapter returns the built-in Python LanguageAdapter.
func PythonAdapter() LanguageAdapter { return pyAdapter{} }

func (pyAdapter) Name() string         { return "python" }
func (pyAdapter) Extensions() []string { return []string{".py", ".pyi"} }

func (pyAdapter) IsTestFile(rel string) bool {
	base := path.Base(rel)
	return strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || strings.HasSuffix(base, "_test.pyi")
}

func (pyAdapter) BlankComments(_ string, src []byte) []byte {
	return blankHashComments(src)
}

func pyHeaderAndEnd(lines, structLines []string, start, baseIndent int) (string, int, int) {
	header, headerEnd := collectSigHeader(lines, structLines, start, ':')
	return header, headerEnd, pyBlockEnd(structLines, headerEnd, baseIndent)
}

func (a pyAdapter) FuncSpans(_ string, src []byte) []FuncSpan {
	return a.funcSpans(src, splitLines(blankPythonStructure(src)), false)
}

func (a pyAdapter) funcSpans(src []byte, structLines []string, forTests bool) []FuncSpan {
	lines := splitLines(a.BlankComments("", src))
	var out, classes []FuncSpan
	for i := 0; i < len(lines); i++ {
		line := structLines[i]
		var prefix string
		classes, prefix = pyClassScope(classes, i)
		if m := rePyClass.FindStringSubmatch(line); m != nil {
			_, headerEnd, end := pyHeaderAndEnd(lines, structLines, i, len(m[1]))
			class := FuncSpan{Name: m[2], Start: i + 1, End: end}
			if forTests {
				class.Name = prefix + class.Name
			}
			out, classes = append(out, class), append(classes, class)
			i = headerEnd
			continue
		}
		if defIndent, nm, ok := matchPyDef(line); ok {
			_, headerEnd, end := pyHeaderAndEnd(lines, structLines, i, len(defIndent))
			out = append(out, FuncSpan{Name: prefix + nm, Start: i + 1, End: end})
			i = headerEnd
			if forTests {
				i = end - 1
			}
		}
	}
	return out
}

func pyClassScope(classes []FuncSpan, line int) ([]FuncSpan, string) {
	for len(classes) > 0 && line >= classes[len(classes)-1].End {
		classes = classes[:len(classes)-1]
	}
	if len(classes) == 0 {
		return classes, ""
	}
	return classes, classes[len(classes)-1].Name + "."
}

func (a pyAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	spans := a.FuncSpans(rel, src)
	isTest := a.IsTestFile(rel)
	var out []IndexedSymbol
	for _, sp := range spans {
		if isTest {
			base := sp.Name
			if idx := strings.LastIndexByte(base, '.'); idx >= 0 {
				base = base[idx+1:]
			}
			if strings.HasPrefix(base, "test_") {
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
	structLines := splitLines(blankPythonStructure(src))
	switch trigger {
	case TriggerExportedAPI:
		return pyExportedSurface(lines, structLines), true
	case TriggerStructField:
		return pyClassFieldsSurface(lines, structLines), true
	default:
		return "", false
	}
}

type pySurfaceState struct {
	lines            []string
	structLines      []string
	out              []string
	barrelCandidates []string
	localDecls       map[string][]string
	localImports     map[string][]string
	importAliases    map[string]string
	pendingDecs      []string
	condStack        []string
	hasNonImportCode bool
}

func pyExportedSurface(lines, structLines []string) string {
	st := &pySurfaceState{
		lines:         lines,
		structLines:   structLines,
		localDecls:    map[string][]string{},
		localImports:  map[string][]string{},
		importAliases: map[string]string{},
	}
	st.walkBlock(0, len(lines), 0)
	if !st.hasNonImportCode {
		st.out = append(st.out, st.barrelCandidates...)
	}
	st.out = appendReferencedDecls(st.out, nil, st.localDecls, st.localImports, func(item string, enqueue func(string)) {
		scanPyItemRefs(item, st.localDecls, st.localImports, enqueue)
	})
	st.out = groupOrderedItems(st.out, pyOverloadGroupKey)
	slices.Sort(st.out)
	return strings.Join(st.out, "\n")
}

func pyOverloadGroupKey(item string) string {
	cond, rest := splitPyCondPrefix(item)
	scope, rest := splitPyClassPrefix(rest)
	decs, rest := stripPyItemDecorators(rest)
	for _, dec := range decs {
		if isPyAccessorDecorator(dec) {
			return ""
		}
	}
	m := rePyDefHead.FindStringSubmatch(rest)
	if m == nil {
		return ""
	}
	return cond + scope + "def:" + m[2]
}

func splitPyClassPrefix(item string) (string, string) {
	s := strings.TrimSpace(item)
	var scope strings.Builder
	for {
		dot := strings.IndexByte(s, '.')
		if dot <= 0 || !isPyTargetIdent(s[:dot]) {
			return scope.String(), s
		}
		scope.WriteString(s[:dot+1])
		s = strings.TrimSpace(s[dot+1:])
	}
}

func stripPyItemDecorators(s string) ([]string, string) {
	var decs []string
	cur := strings.TrimSpace(s)
	for {
		dec, next, ok := skipPyDecoratorToken(cur)
		if !ok {
			return decs, cur
		}
		decs = append(decs, dec)
		cur = next
	}
}

func skipPyDecoratorToken(s string) (string, string, bool) {
	if !strings.HasPrefix(s, "@") {
		return "", s, false
	}
	i := 1
	for i < len(s) && (isIdentByte(s[i]) || s[i] == '.') {
		i++
	}
	if i < len(s) && s[i] == '(' {
		i = skipPyBalancedParen(s, i)
	}
	return s[:i], strings.TrimSpace(s[i:]), true
}

func skipPyBalancedParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			i = skipQuoted([]byte(s), i, s[i]) - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func isPyAccessorDecorator(dec string) bool {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(dec), "@"))
	if idx := strings.IndexByte(s, '('); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return strings.HasSuffix(s, ".setter") || strings.HasSuffix(s, ".deleter") || strings.HasSuffix(s, ".getter")
}

func (st *pySurfaceState) walkBlock(start, end, baseIndent int) {
	savedDecs := st.pendingDecs
	st.pendingDecs = nil
	defer func() { st.pendingDecs = savedDecs }()
	var branchChain []string
	for i := start; i < end; i++ {
		i = st.stepLine(i, end, baseIndent, &branchChain)
	}
}

func (st *pySurfaceState) stepLine(i, end, baseIndent int, branchChain *[]string) int {
	line := st.structLines[i]
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || leadingSpaces(line) != baseIndent {
		return i
	}
	if strings.HasPrefix(trimmed, "@") {
		dec, endIdx := collectPyBalancedStmt(st.lines, st.structLines, i)
		if isPyAPIDecorator(dec, st.importAliases) {
			st.pendingDecs = append(st.pendingDecs, dec)
		}
		st.hasNonImportCode = true
		return endIdx
	}
	decs := st.pendingDecs
	st.pendingDecs = nil
	if rePyTypeChecking.MatchString(trimmed) {
		*branchChain = pyStartSpecialIfChain(st.lines, st.structLines, i, end)
		return pyCollectTypeCheckingBlock(st.lines, st.structLines, i, end, baseIndent, st.localDecls, st.localImports, st.importAliases)
	}
	if rePyMainGuard.MatchString(strings.TrimSpace(st.lines[i])) {
		*branchChain = pyStartSpecialIfChain(st.lines, st.structLines, i, end)
		st.hasNonImportCode = true
		return pySkipBlockEnd(st.structLines, i, end, baseIndent)
	}
	if headerEnd, colonCol, ok := matchPySuiteHeader(st.structLines, i, end); ok {
		cond, nextChain := pyNextSuiteCond(*branchChain, pySuiteGuardHeader(st.lines, i, headerEnd, colonCol))
		*branchChain = nextChain
		return st.walkSuite(end, baseIndent, headerEnd, colonCol, cond)
	}
	*branchChain = nil
	if !isPyDefOrClassLine(line) {
		if rawParts, structParts, endIdx, ok := splitPySimpleStmt(st.lines, st.structLines, i); ok {
			st.walkSimpleParts(rawParts, structParts)
			return endIdx
		}
	}
	if rePyImportStart.MatchString(trimmed) {
		stmt, endIdx := collectPyBalancedStmt(st.lines, st.structLines, i)
		reexports, barrel := parsePyImportStmt(stmt, st.localImports, st.importAliases, true)
		st.out = append(st.out, prefixPyCondItems(st.condStack, reexports)...)
		st.barrelCandidates = append(st.barrelCandidates, prefixPyCondItems(st.condStack, barrel)...)
		return endIdx
	}
	if !isPyDocstringStart(trimmed) {
		st.hasNonImportCode = true
	}
	items, nextIdx := pyTopLevelItemSurface(st.lines, st.structLines, i, end, baseIndent, decs, st.condStack, st.localDecls, st.importAliases)
	st.out = append(st.out, prefixPyCondItems(st.condStack, items)...)
	return nextIdx
}

func isPyDefOrClassLine(line string) bool {
	if _, _, ok := matchPyDef(line); ok {
		return true
	}
	return rePyClass.MatchString(line)
}

func (st *pySurfaceState) walkSimpleParts(rawParts, structParts []string) {
	for k := range rawParts {
		st.runChildBlock(strings.Split(rawParts[k], "\n"), strings.Split(structParts[k], "\n"), st.condStack)
	}
}

func (st *pySurfaceState) runChildBlock(rawLines, structLines, conds []string) {
	child := &pySurfaceState{
		lines:         rawLines,
		structLines:   structLines,
		localDecls:    st.localDecls,
		localImports:  st.localImports,
		importAliases: st.importAliases,
		condStack:     conds,
	}
	child.walkBlock(0, len(rawLines), 0)
	st.out = append(st.out, child.out...)
	st.barrelCandidates = append(st.barrelCandidates, child.barrelCandidates...)
	st.hasNonImportCode = st.hasNonImportCode || child.hasNonImportCode
}

func (st *pySurfaceState) walkSuite(end, baseIndent, headerEnd, colonCol int, cond string) int {
	nextConds := append(slices.Clone(st.condStack), cond)
	if rawInline, structInline, ok := pySuiteInlineLines(st.lines, st.structLines, headerEnd, colonCol); ok {
		st.runChildBlock(rawInline, structInline, nextConds)
		return headerEnd
	}
	blockEnd := min(end, pyBlockEnd(st.structLines, headerEnd, baseIndent))
	if childIndent := pyFirstChildIndent(st.structLines, headerEnd+1, blockEnd); childIndent > baseIndent {
		saved := st.condStack
		st.condStack = nextConds
		st.walkBlock(headerEnd+1, blockEnd, childIndent)
		st.condStack = saved
	}
	return max(headerEnd, blockEnd-1)
}

func pyStartSpecialIfChain(lines, structLines []string, start, limit int) []string {
	if headerEnd, colonCol, ok := pySuiteHeaderColon(structLines, start, limit); ok {
		return []string{pySuiteGuardHeader(lines, start, headerEnd, colonCol)}
	}
	return nil
}

func pySuiteGuardHeader(lines []string, start, headerEnd, colonCol int) string {
	seg := sliceLinePrefix(lines[start:headerEnd+1], colonCol+1)
	return normalizeBlockLinesMode(seg, apiSpacePy)
}

func pyNextSuiteCond(chain []string, header string) (string, []string) {
	switch pySuiteKeyword(header) {
	case "elif", "else", "except", "finally", "case":
		if len(chain) > 0 {
			nextChain := append(slices.Clone(chain), header)
			return strings.Join(nextChain, " | "), nextChain
		}
		return header, []string{header}
	case "if", "try", "match":
		return header, []string{header}
	default:
		return header, nil
	}
}

func pySuiteKeyword(header string) string {
	fields := strings.Fields(header)
	if len(fields) == 0 {
		return ""
	}
	return strings.TrimSuffix(fields[0], ":")
}

func prefixPyCond(conds []string, item string) string {
	if len(conds) == 0 || item == "" {
		return item
	}
	return "[" + strings.Join(conds, " -> ") + "] " + item
}

func prefixPyCondItems(conds, items []string) []string {
	if len(conds) == 0 || len(items) == 0 {
		return items
	}
	out := make([]string, len(items))
	for idx, it := range items {
		out[idx] = prefixPyCond(conds, it)
	}
	return out
}

func stripPyCondPrefix(item string) string {
	_, rest := splitPyCondPrefix(item)
	return rest
}

func splitPyCondPrefix(item string) (string, string) {
	s := item
	var prefix strings.Builder
	for strings.HasPrefix(s, "[") {
		end := strings.Index(s, "] ")
		if end < 0 {
			break
		}
		prefix.WriteString(s[:end+2])
		s = s[end+2:]
	}
	return prefix.String(), s
}

func pySkipBlockEnd(structLines []string, i, end, baseIndent int) int {
	headerEnd, _, ok := pySuiteHeaderColon(structLines, i, end)
	if !ok {
		return i
	}
	blockEnd := min(end, pyBlockEnd(structLines, headerEnd, baseIndent))
	return max(headerEnd, blockEnd-1)
}

func matchPySuiteHeader(structLines []string, start, limit int) (int, int, bool) {
	trimmed := strings.TrimSpace(structLines[start])
	if !rePyHardSuite.MatchString(trimmed) && !rePySoftSuite.MatchString(trimmed) {
		return start, -1, false
	}
	return pySuiteHeaderColon(structLines, start, limit)
}

func pySuiteHeaderColon(structLines []string, start, limit int) (int, int, bool) {
	paren, bracket, brace := 0, 0, 0
	for i := start; i < limit && i < len(structLines); i++ {
		sline := structLines[i]
		for j := 0; j < len(sline); j++ {
			ch := sline[j]
			if paren == 0 && bracket == 0 && brace == 0 && ch == ':' {
				return i, j, true
			}
			updateRustDelims(ch, &paren, &bracket, &brace)
		}
		if paren == 0 && bracket == 0 && brace == 0 && !strings.HasSuffix(strings.TrimRight(sline, " \t\r"), `\`) {
			return i, -1, false
		}
	}
	return start, -1, false
}

func pySuiteInlineLines(lines, structLines []string, headerEnd, colonCol int) ([]string, []string, bool) {
	if colonCol < 0 || headerEnd >= len(lines) || headerEnd >= len(structLines) {
		return nil, nil, false
	}
	n := min(len(lines[headerEnd]), len(structLines[headerEnd]))
	if colonCol+1 >= n {
		return nil, nil, false
	}
	rawTail, structTail := lines[headerEnd][colonCol+1:n], structLines[headerEnd][colonCol+1:n]
	if strings.TrimSpace(structTail) == "" {
		return nil, nil, false
	}
	rawOut, structOut := splitPyInlineSuite(rawTail, structTail)
	return rawOut, structOut, len(rawOut) > 0
}

func pyFirstChildIndent(structLines []string, start, end int) int {
	for j := start; j < end && j < len(structLines); j++ {
		if strings.TrimSpace(structLines[j]) != "" {
			return leadingSpaces(structLines[j])
		}
	}
	return -1
}

func isPyDocstringStart(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, `"`) || strings.HasPrefix(trimmed, `'`)
}

func pyTopLevelItemSurface(lines, structLines []string, i, limit, baseIndent int, decs, conds []string, localDecls map[string][]string, aliases map[string]string) ([]string, int) {
	line := structLines[i]
	if _, name, ok := matchPyDef(line); ok {
		header, headerEnd, end := pyHeaderAndEnd(lines, structLines, i, baseIndent)
		next := max(headerEnd, min(end, limit)-1)
		entry := prefixPyDecorators(decs, header)
		if strings.HasPrefix(name, "_") {
			localDecls[name] = append(localDecls[name], prefixPyCond(conds, entry))
			return nil, next
		}
		return []string{entry}, next
	}
	if m := rePyClass.FindStringSubmatch(line); m != nil {
		header, headerEnd, end := pyHeaderAndEnd(lines, structLines, i, baseIndent)
		end = min(end, limit)
		next := max(headerEnd, end-1)
		bodyLines, structBody := pyClassBodyLines(lines, structLines, i, headerEnd, end)
		items := pyClassSurfaceItems(m[2], prefixPyDecorators(decs, header), decs, bodyLines, structBody, aliases)
		if strings.HasPrefix(m[2], "_") {
			localDecls[m[2]] = append(localDecls[m[2]], prefixPyCondItems(conds, items)...)
			return nil, next
		}
		return items, next
	}
	return pyTopLevelVarSurface(lines, structLines, i, conds, localDecls, aliases)
}

func pyClassBodyLines(lines, structLines []string, startIdx, headerEnd, end int) ([]string, []string) {
	if colonCol := findPyHeaderColon(structLines, startIdx, headerEnd); colonCol >= 0 {
		n := min(len(lines[headerEnd]), len(structLines[headerEnd]))
		if colonCol+1 < n {
			rawTail, structTail := lines[headerEnd][colonCol+1:n], structLines[headerEnd][colonCol+1:n]
			if strings.TrimSpace(structTail) != "" {
				return splitPyInlineSuite(rawTail, structTail)
			}
		}
	}
	return lines[headerEnd+1 : end], structLines[headerEnd+1 : end]
}

func findPyHeaderColon(structLines []string, startIdx, headerEnd int) int {
	paren, bracket := 0, 0
	for i := startIdx; i <= headerEnd && i < len(structLines); i++ {
		sline := structLines[i]
		for j := 0; j < len(sline); j++ {
			switch sline[j] {
			case '(':
				paren++
			case ')':
				paren = max(0, paren-1)
			case '[':
				bracket++
			case ']':
				bracket = max(0, bracket-1)
			case ':':
				if paren == 0 && bracket == 0 && i == headerEnd {
					return j
				}
			}
		}
	}
	return -1
}

func splitPyInlineSuite(rawTail, structTail string) ([]string, []string) {
	n := min(len(rawTail), len(structTail))
	var rawOut, structOut []string
	paren, bracket, brace := 0, 0, 0
	start := 0
	for j := 0; j < n; j++ {
		ch := structTail[j]
		if paren == 0 && bracket == 0 && brace == 0 && ch == ';' {
			if r, s := trimAlignedPair(rawTail[start:j], structTail[start:j]); s != "" {
				rawOut = append(rawOut, r)
				structOut = append(structOut, s)
			}
			start = j + 1
			continue
		}
		updateRustDelims(ch, &paren, &bracket, &brace)
	}
	if r, s := trimAlignedPair(rawTail[start:n], structTail[start:n]); s != "" {
		rawOut = append(rawOut, r)
		structOut = append(structOut, s)
	}
	return rawOut, structOut
}

func pyClassSurfaceItems(name, headerItem string, decs, bodyLines, structBody []string, aliases map[string]string) []string {
	var out []string
	out = append(out, headerItem)
	out = append(out, pyClassPublicMembers(name, bodyLines, structBody, aliases)...)
	typedDict := isPyTypedDictClass(headerItem, aliases)
	if typedDict && aliases != nil {
		aliases[name] = "typing.TypedDict"
	}
	var initOrder []string
	privDecls := map[string][]string{}
	opts := pyFieldOpts{
		publicOnly:      true,
		includeDefaults: true,
		dataclassInit:   isPyDataclassWithInit(decs, structBody, aliases),
		enumMembers:     isPyEnumClass(headerItem, aliases),
		typedDict:       typedDict,
		aliases:         aliases,
		privDecls:       privDecls,
	}
	if opts.dataclassInit {
		opts.initOrder = &initOrder
	}
	fields := pyBodyFields(name, bodyLines, structBody, opts)
	out = append(out, fields...)
	if len(initOrder) > 0 {
		out = append(out, name+".__dataclass_init__("+strings.Join(initOrder, "; ")+")")
	}
	if len(fields) > 1 && (opts.enumMembers || isPyNamedTupleClass(headerItem, aliases) || pyFieldsUseAuto(fields, aliases)) {
		out = append(out, name+".__ordered_fields__("+strings.Join(fields, "; ")+")")
	}
	if len(privDecls) > 0 {
		out = appendReferencedDecls(out, nil, privDecls, nil, func(item string, enqueue func(string)) {
			scanPyClassPrivRefs(item, name, privDecls, enqueue)
		})
	}
	return out
}

func scanPyClassPrivRefs(item, className string, privDecls map[string][]string, enqueue func(string)) {
	scanPyItemRefs(item, privDecls, nil, enqueue)
	prefix := className + "."
	for _, tok := range rePyDottedIdent.FindAllString(item, -1) {
		rest, ok := strings.CutPrefix(tok, prefix)
		if !ok {
			continue
		}
		if dot := strings.IndexByte(rest, '.'); dot >= 0 {
			rest = rest[:dot]
		}
		if _, ok := privDecls[rest]; ok {
			enqueue(rest)
		}
	}
}

func pyClassHeaderBases(headerItem string) []string {
	classLine := headerItem
	if idx := strings.LastIndexByte(classLine, '\n'); idx >= 0 {
		classLine = classLine[idx+1:]
	}
	if idx := strings.Index(classLine, "class "); idx >= 0 {
		classLine = classLine[idx:]
	}
	open := strings.IndexByte(classLine, '(')
	closeIdx := strings.LastIndexByte(classLine, ')')
	if open < 0 || closeIdx <= open {
		return nil
	}
	return splitTopLevelComma(classLine[open+1 : closeIdx])
}

func isPyEnumClass(headerItem string, aliases map[string]string) bool {
	for _, rawBase := range pyClassHeaderBases(headerItem) {
		base := strings.TrimSpace(rawBase)
		if lhs, rhs, ok := strings.Cut(base, "="); ok {
			if strings.TrimSpace(lhs) == "metaclass" && isPyEnumMetaName(strings.TrimSpace(rhs), aliases) {
				return true
			}
			continue
		}
		if isPyEnumBaseName(base, aliases) {
			return true
		}
	}
	return false
}

func pyClassHasBase(headerItem string, aliases map[string]string, targets ...string) bool {
	for _, rawBase := range pyClassHeaderBases(headerItem) {
		base := strings.TrimSpace(rawBase)
		if strings.Contains(base, "=") {
			continue
		}
		if idx := strings.IndexByte(base, '['); idx >= 0 {
			base = strings.TrimSpace(base[:idx])
		}
		if slices.Contains(targets, resolvePyDecoratorName(base, aliases)) {
			return true
		}
	}
	return false
}

func isPyNamedTupleClass(headerItem string, aliases map[string]string) bool {
	return pyClassHasBase(headerItem, aliases, "NamedTuple", "typing.NamedTuple")
}

func isPyTypedDictClass(headerItem string, aliases map[string]string) bool {
	return pyClassHasBase(headerItem, aliases, "TypedDict", "typing.TypedDict", "typing_extensions.TypedDict")
}

func pyFieldsUseAuto(fields []string, aliases map[string]string) bool {
	for _, field := range fields {
		_, rhs, ok := strings.Cut(stripPyCondPrefix(field), "=")
		if !ok {
			continue
		}
		if pyExprCallsAuto(rhs, aliases) {
			return true
		}
	}
	return false
}

func pyExprCallsAuto(rhs string, aliases map[string]string) bool {
	for _, loc := range rePyDottedIdent.FindAllStringIndex(rhs, -1) {
		end := loc[1]
		for end < len(rhs) && isSpaceByte(rhs[end]) {
			end++
		}
		if end >= len(rhs) || rhs[end] != '(' {
			continue
		}
		switch resolvePyDecoratorName(rhs[loc[0]:loc[1]], aliases) {
		case "auto", "enum.auto":
			return true
		}
	}
	return false
}

func isPyEnumBaseName(name string, aliases map[string]string) bool {
	switch resolvePyDecoratorName(name, aliases) {
	case "Enum", "IntEnum", "StrEnum", "Flag", "IntFlag", "ReprEnum",
		"enum.Enum", "enum.IntEnum", "enum.StrEnum", "enum.Flag", "enum.IntFlag", "enum.ReprEnum":
		return true
	}
	return false
}

func isPyEnumMetaName(name string, aliases map[string]string) bool {
	switch resolvePyDecoratorName(name, aliases) {
	case "EnumType", "EnumMeta", "enum.EnumType", "enum.EnumMeta":
		return true
	}
	return false
}

func pyTopLevelVarSurface(lines, structLines []string, i int, conds []string, localDecls map[string][]string, aliases map[string]string) ([]string, int) {
	line := strings.TrimSpace(structLines[i])
	if name, ok := matchPyTypeAlias(line); ok {
		stmt, endIdx := collectPyBalancedStmt(lines, structLines, i)
		if strings.HasPrefix(name, "_") {
			localDecls[name] = append(localDecls[name], prefixPyCond(conds, stmt))
			return nil, endIdx
		}
		return []string{stmt}, endIdx
	}
	if rePyDunderAllAug.MatchString(line) {
		stmt, endIdx := collectPyBalancedStmt(lines, structLines, i)
		return []string{stmt}, endIdx
	}
	if isPyAssignStart(line) {
		stmt, structStmt, endIdx := collectPyBalancedStmtPair(lines, structLines, i)
		if pub, priv, ok := parsePyAssignTargets(structStmt); ok {
			recordPyAssignAliases(stmt, structStmt, aliases)
			if len(pub) > 0 {
				return []string{stmt}, endIdx
			}
			prefixed := prefixPyCond(conds, stmt)
			for _, name := range priv {
				localDecls[name] = append(localDecls[name], prefixed)
			}
			return nil, endIdx
		}
	}
	if isPyPublicTopLevelVar(line) {
		stmt, endIdx := collectPyBalancedStmt(lines, structLines, i)
		recordPyVarAlias(stmt, aliases)
		return []string{stmt}, endIdx
	}
	if m := rePyPrivVar.FindStringSubmatch(line); m != nil {
		stmt, endIdx := collectPyBalancedStmt(lines, structLines, i)
		recordPyVarAlias(stmt, aliases)
		localDecls[m[1]] = append(localDecls[m[1]], prefixPyCond(conds, stmt))
		return nil, endIdx
	}
	return nil, i
}

func isPyAssignStart(line string) bool {
	if line == "" {
		return false
	}
	ch := line[0]
	return ch == '(' || ch == '[' || ch == '*' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func parsePyAssignTargets(structStmt string) ([]string, []string, bool) {
	eqPos := findPyTopLevelAssigns(structStmt)
	if len(eqPos) == 0 {
		return nil, nil, false
	}
	var names []string
	start := 0
	for _, pos := range eqPos {
		if !collectPyTargetNames(structStmt[start:pos], &names) {
			return nil, nil, false
		}
		start = pos + 1
	}
	if len(names) == 0 {
		return nil, nil, false
	}
	var pub, priv []string
	for _, name := range names {
		if name == "__all__" || !strings.HasPrefix(name, "_") {
			pub = append(pub, name)
		} else {
			priv = append(priv, name)
		}
	}
	return pub, priv, true
}

func findPyTopLevelAssigns(s string) []int {
	paren, bracket, brace := 0, 0, 0
	var out []int
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if paren == 0 && bracket == 0 && brace == 0 && ch == '=' && isPyBareAssignEq(s, i) {
			out = append(out, i)
			continue
		}
		updateRustDelims(ch, &paren, &bracket, &brace)
	}
	return out
}

func isPyBareAssignEq(s string, i int) bool {
	if i+1 < len(s) && s[i+1] == '=' {
		return false
	}
	if i == 0 {
		return false
	}
	switch s[i-1] {
	case '!', '<', '>', ':', '+', '-', '*', '/', '%', '&', '|', '^', '@', '=':
		return false
	}
	return true
}

func collectPyTargetNames(seg string, out *[]string) bool {
	s := strings.TrimSpace(seg)
	if s == "" {
		return false
	}
	for {
		inner, stripped := stripOuterPyGroup(s)
		if !stripped {
			break
		}
		s = strings.TrimSpace(inner)
	}
	parts := splitTopLevelComma(s)
	if len(parts) == 1 {
		return collectSinglePyTarget(parts[0], out)
	}
	sawAny := false
	for idx, raw := range parts {
		elem := strings.TrimSpace(raw)
		if elem == "" {
			if idx == len(parts)-1 && sawAny {
				return true
			}
			return false
		}
		sawAny = true
		if !collectSinglePyTarget(elem, out) {
			return false
		}
	}
	return sawAny
}

func collectSinglePyTarget(raw string, out *[]string) bool {
	elem := strings.TrimSpace(raw)
	if strings.HasPrefix(elem, "*") {
		elem = strings.TrimSpace(elem[1:])
	}
	if elem == "" {
		return false
	}
	if elem[0] == '(' || elem[0] == '[' {
		return collectPyTargetNames(elem, out)
	}
	if isPyTargetIdent(elem) {
		*out = append(*out, elem)
		return true
	}
	return isPyAttrOrSubscriptTarget(elem)
}

func isPyTargetIdent(s string) bool {
	if !isRustIdent(s) || slices.Contains(pyKWSkip, s) {
		return false
	}
	switch s {
	case "True", "False", "None", "and", "or", "not", "in", "is", "as", "async", "await", "lambda", "global", "nonlocal":
		return false
	}
	return true
}

func isPyAttrOrSubscriptTarget(s string) bool {
	if !strings.ContainsAny(s, ".[") {
		return false
	}
	end := 0
	for end < len(s) && (isRustIdentChar(s[end])) {
		end++
	}
	if end == 0 || !isPyTargetIdent(s[:end]) {
		return false
	}
	return scanPyTargetSuffix(s[end:])
}

func scanPyTargetSuffix(rest string) bool {
	for i := 0; i < len(rest); {
		switch rest[i] {
		case ' ', '\t':
			i++
		case '.':
			next, ok := scanPyDotAttr(rest, i)
			if !ok {
				return false
			}
			i = next
		case '[':
			closeIdx, ok := matchBalancedBracket(rest, i)
			if !ok {
				return false
			}
			i = closeIdx + 1
		default:
			return false
		}
	}
	return true
}

func scanPyDotAttr(rest string, dot int) (int, bool) {
	i := dot + 1
	for i < len(rest) && isSpaceByte(rest[i]) {
		i++
	}
	start := i
	for i < len(rest) && isRustIdentChar(rest[i]) {
		i++
	}
	return i, i > start && isPyTargetIdent(rest[start:i])
}

func matchBalancedBracket(s string, open int) (int, bool) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return -1, false
}

func isRustIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func stripOuterPyGroup(s string) (string, bool) {
	if len(s) < 2 {
		return s, false
	}
	open, closeCh := s[0], byte(0)
	if open == '(' {
		closeCh = ')'
	} else if open == '[' {
		closeCh = ']'
	} else {
		return s, false
	}
	if s[len(s)-1] != closeCh {
		return s, false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == open {
			depth++
		} else if s[i] == closeCh {
			depth--
			if depth == 0 {
				return s[1 : len(s)-1], i == len(s)-1
			}
		}
	}
	return s, false
}

func recordPyAssignAliases(stmt, structStmt string, aliases map[string]string) {
	if aliases == nil {
		return
	}
	eqPos := findPyTopLevelAssigns(structStmt)
	if len(eqPos) == 0 {
		return
	}
	lastEq := eqPos[len(eqPos)-1]
	rawEqPos := findPyTopLevelAssigns(stmt)
	if len(rawEqPos) != len(eqPos) {
		recordPyVarAlias(stmt, aliases)
		return
	}
	rhs := strings.TrimSpace(stmt[rawEqPos[len(rawEqPos)-1]+1:])
	if isPyDottedName(rhs) {
		var names []string
		start := 0
		for _, pos := range eqPos {
			collectPyTargetNames(structStmt[start:pos], &names)
			start = pos + 1
		}
		for _, name := range names {
			aliases[name] = rhs
		}
		return
	}
	if len(eqPos) == 1 {
		recordPyUnpackPairAliases(structStmt[:lastEq], rhs, aliases)
	}
}

func recordPyUnpackPairAliases(lhs, rhs string, aliases map[string]string) {
	var names []string
	if !collectPyTargetNames(lhs, &names) || len(names) == 0 {
		return
	}
	r := strings.TrimSpace(rhs)
	if inner, ok := stripOuterPyGroup(r); ok {
		r = inner
	}
	vals := splitTopLevelComma(r)
	if len(vals) != len(names) {
		return
	}
	for idx, name := range names {
		target := strings.TrimSpace(vals[idx])
		if isPyDottedName(target) {
			aliases[name] = target
		}
	}
}

func recordPyVarAlias(stmt string, aliases map[string]string) {
	if aliases == nil {
		return
	}
	lhs, rhs, ok := strings.Cut(stmt, "=")
	if !ok || strings.HasPrefix(rhs, "=") {
		return
	}
	lhs, _, _ = strings.Cut(lhs, ":")
	name := strings.TrimSpace(lhs)
	target := strings.TrimSpace(rhs)
	if isRustIdent(name) && isPyDottedName(target) {
		aliases[name] = target
	}
}

func isPyDottedName(s string) bool {
	if s == "" {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !isRustIdent(part) {
			return false
		}
	}
	return true
}

func pyCollectTypeCheckingBlock(lines, structLines []string, i, limit, baseIndent int, localDecls, localImports map[string][]string, aliases map[string]string) int {
	headerEnd, colonCol, _ := pySuiteHeaderColon(structLines, i, limit)
	var walk func(raw, st []string, start, end, blockIndent int)
	walk = func(raw, st []string, start, end, blockIndent int) {
		for j := start; j < end; j++ {
			trimmed := strings.TrimSpace(st[j])
			if trimmed == "" || leadingSpaces(st[j]) != blockIndent {
				continue
			}
			if subHeaderEnd, subColonCol, ok := matchPySuiteHeader(st, j, end); ok {
				j = walkPySuiteBody(raw, st, end, blockIndent, subHeaderEnd, subColonCol, walk)
				continue
			}
			if rawParts, structParts, endIdx, ok := splitPySimpleStmt(raw, st, j); ok {
				walkPySimpleParts(rawParts, structParts, walk)
				j = endIdx
				continue
			}
			if rePyImportStart.MatchString(trimmed) {
				stmt, endIdx := collectPyBalancedStmt(raw, st, j)
				parsePyImportStmt(stmt, localImports, aliases, false)
				j = endIdx
				continue
			}
			j = recordPyBlockBindings(raw, st, j, trimmed, localDecls)
		}
	}
	return walkPySuiteBody(lines, structLines, limit, baseIndent, headerEnd, colonCol, walk)
}

func walkPySimpleParts(rawParts, structParts []string, walk func(raw, st []string, start, end, indent int)) {
	for k := range rawParts {
		pRaw, pSt := strings.Split(rawParts[k], "\n"), strings.Split(structParts[k], "\n")
		walk(pRaw, pSt, 0, len(pRaw), 0)
	}
}

func recordPyBlockBindings(raw, st []string, j int, trimmed string, localDecls map[string][]string) int {
	names, stmt, endIdx := pyBlockBindingStmt(raw, st, j, trimmed)
	for _, nm := range names {
		localDecls[nm] = append(localDecls[nm], stmt)
	}
	return endIdx
}

func pyBlockBindingStmt(raw, st []string, j int, trimmed string) ([]string, string, int) {
	if name, ok := matchPyTypeAlias(trimmed); ok {
		stmt, endIdx := collectPyBalancedStmt(raw, st, j)
		return []string{name}, stmt, endIdx
	}
	if isPyAssignStart(trimmed) {
		stmt, structStmt, endIdx := collectPyBalancedStmtPair(raw, st, j)
		if pub, priv, ok := parsePyAssignTargets(structStmt); ok {
			return append(pub, priv...), stmt, endIdx
		}
	}
	if nm := pyBlockBindingName(trimmed); nm != "" {
		stmt, endIdx := collectPyBalancedStmt(raw, st, j)
		return []string{nm}, stmt, endIdx
	}
	return nil, "", j
}

func pyBlockBindingName(trimmed string) string {
	if m := rePyPrivVar.FindStringSubmatch(trimmed); m != nil {
		return m[1]
	}
	if m := rePyPubVar.FindStringSubmatch(trimmed); m != nil && !slices.Contains(pyKWSkip, m[1]) {
		return m[1]
	}
	return ""
}

func scanPyItemRefs(item string, localDecls, localImports map[string][]string, enqueue func(string)) {
	for _, tok := range rePyDottedIdent.FindAllString(item, -1) {
		for cur := tok; cur != ""; {
			if _, ok := localDecls[cur]; ok {
				enqueue(cur)
			} else if _, ok := localImports[cur]; ok {
				enqueue(cur)
			}
			idx := strings.LastIndexByte(cur, '.')
			if idx < 0 {
				break
			}
			cur = cur[:idx]
		}
	}
}

func parsePyImportStmt(stmt string, localImports map[string][]string, aliases map[string]string, allowReexports bool) ([]string, []string) {
	cleaned := strings.ReplaceAll(stmt, `\`, " ")
	if m := rePyFromImport.FindStringSubmatch(cleaned); m != nil {
		return parsePyFromImportItems(m[1], m[2], localImports, aliases, allowReexports)
	}
	if m := rePyImport.FindStringSubmatch(cleaned); m != nil {
		return parsePyPlainImportItems(m[1], localImports, aliases, allowReexports)
	}
	return nil, nil
}

func parsePyFromImportItems(mod, rawItems string, localImports map[string][]string, aliases map[string]string, allowReexports bool) ([]string, []string) {
	items := strings.TrimSpace(rawItems)
	if strings.HasPrefix(items, "(") && strings.HasSuffix(items, ")") {
		items = items[1 : len(items)-1]
	}
	var reexports, barrel []string
	for part := range strings.SplitSeq(items, ",") {
		p := strings.TrimSpace(part)
		if p == "*" && allowReexports {
			reexports = append(reexports, "from "+mod+" import *")
			continue
		}
		if local, target, entry, explicit, ok := parsePyFromImportSpec(mod, p); ok {
			if aliases != nil {
				aliases[local] = target
			}
			recordPyImportBinding(local, entry, explicit, allowReexports, mod != "__future__", localImports, &reexports, &barrel)
		}
	}
	return reexports, barrel
}

func parsePyFromImportSpec(mod, p string) (local, target, entry string, explicit, ok bool) {
	if p == "" || p == "*" {
		return "", "", "", false, false
	}
	orig, alias, hasAlias := strings.Cut(p, " as ")
	orig = strings.TrimSpace(orig)
	alias = strings.TrimSpace(alias)
	if !isRustIdent(orig) {
		return "", "", "", false, false
	}
	target = mod + "." + orig
	if !hasAlias {
		return orig, target, "from " + mod + " import " + orig, false, true
	}
	if !isRustIdent(alias) {
		return "", "", "", false, false
	}
	return alias, target, "from " + mod + " import " + orig + " as " + alias, orig == alias, true
}

func parsePyPlainImportItems(rawItems string, localImports map[string][]string, aliases map[string]string, allowReexports bool) ([]string, []string) {
	var reexports, barrel []string
	for part := range strings.SplitSeq(rawItems, ",") {
		if local, target, entry, explicit, ok := parsePyPlainImportSpec(strings.TrimSpace(part)); ok {
			if aliases != nil {
				aliases[local] = target
			}
			recordPyImportBinding(local, entry, explicit, allowReexports, true, localImports, &reexports, &barrel)
		}
	}
	return reexports, barrel
}

func parsePyPlainImportSpec(p string) (local, target, entry string, explicit, ok bool) {
	if p == "" {
		return "", "", "", false, false
	}
	mod, alias, hasAlias := strings.Cut(p, " as ")
	mod = strings.TrimSpace(mod)
	alias = strings.TrimSpace(alias)
	if mod == "" {
		return "", "", "", false, false
	}
	if !hasAlias {
		return mod, mod, "import " + mod, false, true
	}
	if !isRustIdent(alias) {
		return "", "", "", false, false
	}
	return alias, mod, "import " + mod + " as " + alias, mod == alias, true
}

func recordPyImportBinding(local, entry string, explicit, allowReexports, allowBarrel bool, localImports map[string][]string, reexports, barrel *[]string) {
	isPub := !strings.HasPrefix(local, "_")
	if allowReexports && explicit && isPub {
		*reexports = append(*reexports, entry)
		return
	}
	localImports[local] = append(localImports[local], entry)
	if allowReexports && allowBarrel && isPub {
		*barrel = append(*barrel, entry)
	}
}

func isPyPublicTopLevelVar(line string) bool {
	if _, ok := matchPyTypeAlias(line); ok {
		return true
	}
	m := rePyPubVar.FindStringSubmatch(line)
	return m != nil && !slices.Contains(pyKWSkip, m[1])
}

func walkPySuiteBody(lines, structLines []string, end, baseIndent, headerEnd, colonCol int, walkRange func(raw, st []string, start, end, indent int)) int {
	if rawInline, structInline, ok := pySuiteInlineLines(lines, structLines, headerEnd, colonCol); ok {
		walkRange(rawInline, structInline, 0, len(rawInline), 0)
		return headerEnd
	}
	subEnd := min(end, pyBlockEnd(structLines, headerEnd, baseIndent))
	if childIndent := pyFirstChildIndent(structLines, headerEnd+1, subEnd); childIndent > baseIndent {
		walkRange(lines, structLines, headerEnd+1, subEnd, childIndent)
	}
	return max(headerEnd, subEnd-1)
}

func pyClassPublicMembers(className string, bodyLines, structBody []string, aliases map[string]string) []string {
	return pyClassMembersRange(className, bodyLines, structBody, 0, len(bodyLines), -1, aliases)
}

func pyClassMembersRange(className string, raw, st []string, start, end, memberIndent int, aliases map[string]string) []string {
	var out, pendingDecs, branchChain []string
	for i := start; i < end; i++ {
		trimmed := strings.TrimSpace(st[i])
		if trimmed == "" {
			continue
		}
		ind := leadingSpaces(st[i])
		if memberIndent < 0 {
			memberIndent = ind
		}
		if ind != memberIndent {
			continue
		}
		if strings.HasPrefix(trimmed, "@") {
			i = pyCollectClassDec(raw, st, i, aliases, &pendingDecs)
			continue
		}
		decs := pendingDecs
		pendingDecs = nil
		if headerEnd, colonCol, ok := matchPySuiteHeader(st, i, end); ok {
			var cond string
			cond, branchChain = pyNextSuiteCond(branchChain, pySuiteGuardHeader(raw, i, headerEnd, colonCol))
			var sub []string
			i = walkPySuiteBody(raw, st, end, memberIndent, headerEnd, colonCol, func(subRaw, subSt []string, s, e, ind int) {
				sub = append(sub, pyClassMembersRange(className, subRaw, subSt, s, e, ind, aliases)...)
			})
			out = append(out, prefixPyCondItems([]string{cond}, sub)...)
			continue
		}
		branchChain = nil
		items, nextIdx := pyClassMemberAt(className, raw, st, i, end, memberIndent, decs, aliases)
		out = append(out, items...)
		i = nextIdx
	}
	return out
}

func pyCollectClassDec(raw, st []string, i int, aliases map[string]string, pending *[]string) int {
	dec, endIdx := collectPyBalancedStmt(raw, st, i)
	if isPyAPIDecorator(dec, aliases) {
		*pending = append(*pending, dec)
	}
	return endIdx
}

func pyClassMemberAt(className string, bodyLines, structBody []string, i, limit, memberIndent int, decs []string, aliases map[string]string) ([]string, int) {
	if _, name, ok := matchPyDef(structBody[i]); ok {
		header, headerEnd, end := pyHeaderAndEnd(bodyLines, structBody, i, memberIndent)
		next := max(headerEnd, min(end, limit)-1)
		if !isPyPublicMethod(name) {
			return nil, next
		}
		return []string{className + "." + prefixPyDecorators(decs, header)}, next
	}
	if m := rePyClass.FindStringSubmatch(structBody[i]); m != nil {
		header, headerEnd, end := pyHeaderAndEnd(bodyLines, structBody, i, memberIndent)
		end = min(end, limit)
		next := max(headerEnd, end-1)
		if strings.HasPrefix(m[2], "_") {
			return nil, next
		}
		qual := className + "." + m[2]
		subRaw, subStruct := pyClassBodyLines(bodyLines, structBody, i, headerEnd, end)
		nested := pyClassSurfaceItems(qual, className+"."+prefixPyDecorators(decs, header), decs, subRaw, subStruct, aliases)
		return nested, next
	}
	return nil, i
}

func collectPyBalancedStmt(lines, structLines []string, startIdx int) (string, int) {
	stmt, _, endIdx := collectPyBalancedStmtPair(lines, structLines, startIdx)
	return stmt, endIdx
}

func collectPyBalancedStmtPair(lines, structLines []string, startIdx int) (string, string, int) {
	endIdx := pyBalancedStmtEnd(structLines, startIdx)
	return normalizeBlockLinesMode(lines[startIdx:endIdx+1], apiSpacePy),
		normalizeBlockLinesMode(structLines[startIdx:endIdx+1], apiSpacePy),
		endIdx
}

func pyBalancedStmtEnd(structLines []string, startIdx int) int {
	depth := 0
	var quote byte
	triple := false
	endIdx := startIdx
	for j := startIdx; j < len(structLines); j++ {
		endIdx = j
		depth, quote, triple = scanPyLineBalance(structLines[j], depth, quote, triple)
		if depth == 0 && quote == 0 && !strings.HasSuffix(strings.TrimRight(structLines[j], " \t\r"), `\`) {
			break
		}
	}
	return endIdx
}

func splitPySimpleStmt(lines, structLines []string, startIdx int) ([]string, []string, int, bool) {
	endIdx := pyBalancedStmtEnd(structLines, startIdx)
	structJoined := strings.Join(structLines[startIdx:endIdx+1], "\n")
	if !hasPyTopLevelSemi(structJoined) {
		return nil, nil, endIdx, false
	}
	rawJoined := strings.Join(lines[startIdx:endIdx+1], "\n")
	rawParts, structParts := splitPyInlineSuite(rawJoined, structJoined)
	return rawParts, structParts, endIdx, true
}

func hasPyTopLevelSemi(s string) bool {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if paren == 0 && bracket == 0 && brace == 0 && ch == ';' {
			return true
		}
		updateRustDelims(ch, &paren, &bracket, &brace)
	}
	return false
}

func scanPyLineBalance(line string, depth int, quote byte, triple bool) (int, byte, bool) {
	for k := 0; k < len(line); k++ {
		if quote != 0 {
			k, quote, triple = advancePyQuote(line, k, quote, triple)
			continue
		}
		if line[k] == '"' || line[k] == '\'' {
			k, quote, triple = openPyQuote(line, k)
			continue
		}
		depth = max(0, depth+pyDelimDelta(line[k]))
	}
	if !triple && !strings.HasSuffix(strings.TrimRight(line, "\r"), `\`) {
		quote = 0
	}
	return depth, quote, triple
}

func openPyQuote(line string, k int) (int, byte, bool) {
	c := line[k]
	if k+2 < len(line) && line[k+1] == c && line[k+2] == c {
		return k + 2, c, true
	}
	return k, c, false
}

func pyDelimDelta(c byte) int {
	switch c {
	case '(', '[', '{':
		return 1
	case ')', ']', '}':
		return -1
	default:
		return 0
	}
}

func advancePyQuote(line string, k int, quote byte, triple bool) (int, byte, bool) {
	if line[k] == '\\' {
		return k + 1, quote, triple
	}
	if triple {
		if line[k] == quote && k+2 < len(line) && line[k+1] == quote && line[k+2] == quote {
			return k + 2, 0, false
		}
		return k, quote, triple
	}
	if line[k] == quote {
		return k, 0, false
	}
	return k, quote, triple
}

func resolvePyDecoratorName(name string, aliases map[string]string) string {
	if len(aliases) == 0 {
		return name
	}
	cur := name
	for range 8 {
		if target, ok := aliases[cur]; ok && target != "" && target != cur {
			cur = target
			continue
		}
		head, tail, hasDot := strings.Cut(cur, ".")
		if !hasDot {
			break
		}
		if target, ok := aliases[head]; ok && target != "" && target != head {
			cur = target + "." + tail
			continue
		}
		break
	}
	return cur
}

func isPyAPIDecorator(dec string, aliases map[string]string) bool {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(dec), "@"))
	if idx := strings.IndexByte(s, '('); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = resolvePyDecoratorName(s, aliases)
	switch s {
	case "classmethod", "staticmethod", "property",
		"cached_property", "functools.cached_property",
		"abstractmethod", "abc.abstractmethod",
		"overload", "typing.overload", "typing_extensions.overload",
		"override", "typing.override", "typing_extensions.override",
		"final", "typing.final", "typing_extensions.final",
		"dataclass", "dataclasses.dataclass",
		"contextmanager", "contextlib.contextmanager",
		"asynccontextmanager", "contextlib.asynccontextmanager",
		"deprecated", "warnings.deprecated", "typing_extensions.deprecated":
		return true
	}
	return strings.HasSuffix(s, ".setter") || strings.HasSuffix(s, ".deleter") || strings.HasSuffix(s, ".getter")
}

func prefixPyDecorators(decs []string, header string) string {
	if len(decs) == 0 {
		return header
	}
	return strings.Join(decs, " ") + " " + header
}

func isPyPublicMethod(name string) bool {
	return !strings.HasPrefix(name, "_") || (strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"))
}

func pyClassFieldsSurface(lines, structLines []string) string {
	out := pyClassFieldsRange(lines, structLines, 0, len(lines), 0)
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func pyClassFieldsRange(raw, st []string, start, end, baseIndent int) []string {
	var out []string
	for i := start; i < end; i++ {
		trimmed := strings.TrimSpace(st[i])
		if trimmed == "" || leadingSpaces(st[i]) != baseIndent {
			continue
		}
		items, nextIdx := pyClassFieldsStep(raw, st, i, end, baseIndent)
		out = append(out, items...)
		i = nextIdx
	}
	return out
}

func pyClassFieldsStep(raw, st []string, i, end, baseIndent int) ([]string, int) {
	if _, _, ok := matchPyDef(st[i]); ok {
		_, headerEnd, blockEnd := pyHeaderAndEnd(raw, st, i, baseIndent)
		return nil, max(headerEnd, min(blockEnd, end)-1)
	}
	if rePyMainGuard.MatchString(strings.TrimSpace(raw[i])) {
		return nil, pySkipBlockEnd(st, i, end, baseIndent)
	}
	if headerEnd, colonCol, ok := matchPySuiteHeader(st, i, end); ok {
		var out []string
		next := walkPySuiteBody(raw, st, end, baseIndent, headerEnd, colonCol, func(subRaw, subSt []string, s, e, ind int) {
			out = append(out, pyClassFieldsRange(subRaw, subSt, s, e, ind)...)
		})
		return out, next
	}
	m := rePyClass.FindStringSubmatch(st[i])
	if m == nil {
		return nil, i
	}
	_, headerEnd, blockEnd := pyHeaderAndEnd(raw, st, i, baseIndent)
	blockEnd = min(blockEnd, end)
	bodyLines, structBody := pyClassBodyLines(raw, st, i, headerEnd, blockEnd)
	var out []string
	if fields := pyBodyFields(m[2], bodyLines, structBody, pyFieldOpts{}); len(fields) > 0 {
		out = append(out, strings.Join(fields, "\n"))
	}
	if childIndent := pyFirstChildIndent(structBody, 0, len(structBody)); childIndent >= 0 {
		out = append(out, pyClassFieldsRange(bodyLines, structBody, 0, len(bodyLines), childIndent)...)
	}
	return out, max(headerEnd, blockEnd-1)
}

type pyFieldOpts struct {
	publicOnly      bool
	includeDefaults bool
	dataclassInit   bool
	enumMembers     bool
	typedDict       bool
	aliases         map[string]string
	initOrder       *[]string
	privDecls       map[string][]string
	conds           []string
}

func pyBodyFields(className string, bodyLines, structBody []string, opts pyFieldOpts) []string {
	return pyBodyFieldsRange(className, bodyLines, structBody, 0, len(structBody), -1, opts)
}

func pyBodyFieldsRange(className string, raw, st []string, start, end, fieldIndent int, opts pyFieldOpts) []string {
	var out, branchChain []string
	for i := start; i < end; i++ {
		trimmed := strings.TrimSpace(st[i])
		if trimmed == "" {
			continue
		}
		ind := leadingSpaces(st[i])
		if fieldIndent < 0 {
			fieldIndent = ind
		}
		if ind != fieldIndent {
			continue
		}
		items, nextIdx := pyBodyFieldsStep(className, raw, st, i, end, fieldIndent, trimmed, opts, &branchChain)
		out = append(out, items...)
		i = nextIdx
	}
	return out
}

func pyBodyFieldsStep(className string, raw, st []string, i, end, fieldIndent int, trimmed string, opts pyFieldOpts, branchChain *[]string) ([]string, int) {
	if strings.HasPrefix(trimmed, "@") {
		_, next := collectPyBalancedStmt(raw, st, i)
		return nil, next
	}
	if _, _, ok := matchPyDef(st[i]); ok || rePyClass.MatchString(st[i]) {
		*branchChain = nil
		_, headerEnd, blockEnd := pyHeaderAndEnd(raw, st, i, fieldIndent)
		return nil, max(headerEnd, min(blockEnd, end)-1)
	}
	if headerEnd, colonCol, ok := matchPySuiteHeader(st, i, end); ok {
		cond, nextChain := pyNextSuiteCond(*branchChain, pySuiteGuardHeader(raw, i, headerEnd, colonCol))
		*branchChain = nextChain
		childOpts := opts
		childOpts.conds = append(slices.Clone(opts.conds), cond)
		var sub []string
		next := walkPySuiteBody(raw, st, end, fieldIndent, headerEnd, colonCol, func(subRaw, subSt []string, s, e, ind int) {
			sub = append(sub, pyBodyFieldsRange(className, subRaw, subSt, s, e, ind, childOpts)...)
		})
		return prefixPyCondItems([]string{cond}, sub), next
	}
	*branchChain = nil
	if rawParts, structParts, endIdx, ok := splitPySimpleStmt(raw, st, i); ok {
		var out []string
		for k := range rawParts {
			pRaw, pSt := strings.Split(rawParts[k], "\n"), strings.Split(structParts[k], "\n")
			out = append(out, pyBodyFieldsRange(className, pRaw, pSt, 0, len(pSt), 0, opts)...)
		}
		return out, endIdx
	}
	entry, nextIdx := pyBodyFieldEntry(className, raw, st, i, trimmed, opts)
	if entry == "" {
		return nil, nextIdx
	}
	return []string{entry}, nextIdx
}

func pyBodyFieldEntry(className string, bodyLines, structBody []string, i int, trimmed string, opts pyFieldOpts) (string, int) {
	if fm := rePyField.FindStringSubmatch(trimmed); fm != nil && !slices.Contains(pyKWSkip, fm[1]) {
		return pyAnnotatedFieldEntry(className, bodyLines, structBody, i, fm, opts)
	}
	if opts.includeDefaults {
		if entry, endIdx, ok := pyClassAssignFieldEntry(className, bodyLines, structBody, i, trimmed, opts); ok {
			return entry, endIdx
		}
		return "", i
	}
	if entry, endIdx, ok := pyClassSlotAssignEntry(className, bodyLines, structBody, i, trimmed); ok {
		return entry, endIdx
	}
	return "", i
}

func pyClassSlotAssignEntry(className string, bodyLines, structBody []string, i int, trimmed string) (string, int, bool) {
	if rePySlotsAug.MatchString(trimmed) {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		return className + "." + stmt, endIdx, true
	}
	if !isPyAssignStart(trimmed) {
		return "", i, false
	}
	stmt, structStmt, endIdx := collectPyBalancedStmtPair(bodyLines, structBody, i)
	if _, priv, ok := parsePyAssignTargets(structStmt); ok && hasPyPublicClassDunder(priv) {
		return className + "." + stmt, endIdx, true
	}
	return "", i, false
}

func pyClassAssignFieldEntry(className string, bodyLines, structBody []string, i int, trimmed string, opts pyFieldOpts) (string, int, bool) {
	if rePySlotsAug.MatchString(trimmed) {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		return className + "." + stmt, endIdx, true
	}
	if isPyAssignStart(trimmed) {
		stmt, structStmt, endIdx := collectPyBalancedStmtPair(bodyLines, structBody, i)
		if pub, priv, ok := parsePyAssignTargets(structStmt); ok {
			if len(pub) > 0 || pyClassKeepsPrivTargets(opts, priv) {
				return className + "." + stmt, endIdx, true
			}
			recordPyClassPrivDecl(opts, className, stmt, priv...)
			return "", endIdx, true
		}
	}
	if m := rePyPubVar.FindStringSubmatch(trimmed); m != nil && !slices.Contains(pyKWSkip, m[1]) {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		return className + "." + stmt, endIdx, true
	}
	if m := rePyPrivVar.FindStringSubmatch(trimmed); m != nil {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		if pyClassKeepsPrivName(opts, m[1]) {
			return className + "." + stmt, endIdx, true
		}
		recordPyClassPrivDecl(opts, className, stmt, m[1])
		return "", endIdx, true
	}
	return "", i, false
}

func pyClassKeepsPrivTargets(opts pyFieldOpts, priv []string) bool {
	return hasPyPublicClassDunder(priv) || (opts.enumMembers && hasPyEnumPrivTarget(priv))
}

func pyClassKeepsPrivName(opts pyFieldOpts, name string) bool {
	return isPyPublicClassDunder(name) || (opts.enumMembers && !strings.HasSuffix(name, "_"))
}

func recordPyClassPrivDecl(opts pyFieldOpts, className, stmt string, names ...string) {
	if opts.privDecls == nil {
		return
	}
	entry := prefixPyCond(opts.conds, className+"."+stmt)
	for _, nm := range names {
		opts.privDecls[nm] = append(opts.privDecls[nm], entry)
	}
}

func isPyPublicClassDunder(name string) bool {
	return name == "__slots__" || name == "__match_args__"
}

func hasPyPublicClassDunder(priv []string) bool {
	for _, name := range priv {
		if isPyPublicClassDunder(name) {
			return true
		}
	}
	return false
}

func hasPyEnumPrivTarget(priv []string) bool {
	for _, name := range priv {
		if !strings.HasSuffix(name, "_") {
			return true
		}
	}
	return false
}

func pyAnnotatedFieldEntry(className string, bodyLines, structBody []string, i int, fm []string, opts pyFieldOpts) (string, int) {
	if opts.publicOnly && strings.HasPrefix(fm[1], "_") {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		isEnum := opts.enumMembers && !strings.HasSuffix(fm[1], "_") && strings.Contains(stmt, "=")
		isDC := isPyDataclassInitField(opts, stmt)
		isDunder := isPyPublicClassDunder(fm[1])
		_, rest, _ := strings.Cut(stmt, ":")
		fieldSig := fm[1] + ":" + normalizeAPISpace(rest, apiSpacePy)
		if !opts.typedDict && !isDC && !isEnum && !isDunder {
			recordPyClassPrivDecl(opts, className, fieldSig, fm[1])
			return "", endIdx
		}
		if isDC {
			recordPyDataclassInitField(opts, fieldSig)
		}
		return className + "." + fieldSig, endIdx
	}
	if opts.includeDefaults {
		stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
		_, rest, _ := strings.Cut(stmt, ":")
		fieldSig := fm[1] + ":" + normalizeAPISpace(rest, apiSpacePy)
		if isPyDataclassInitField(opts, stmt) {
			recordPyDataclassInitField(opts, fieldSig)
		}
		return className + "." + fieldSig, endIdx
	}
	stmt, endIdx := collectPyBalancedStmt(bodyLines, structBody, i)
	if isPyPublicClassDunder(fm[1]) {
		_, rest, _ := strings.Cut(stmt, ":")
		return className + "." + fm[1] + ":" + normalizeAPISpace(rest, apiSpacePy), endIdx
	}
	return className + "." + fm[1] + ":" + pyFieldAnnotationWithoutDefault(stmt), endIdx
}

func pyFieldAnnotationWithoutDefault(stmt string) string {
	_, rest, ok := strings.Cut(stmt, ":")
	if !ok {
		return normalizeAPISpace(stmt, apiSpacePy)
	}
	paren, bracket, brace := 0, 0, 0
	var quote byte
	triple := false
	for k := 0; k < len(rest); k++ {
		if quote != 0 {
			k, quote, triple = advancePyQuote(rest, k, quote, triple)
			continue
		}
		if rest[k] == '"' || rest[k] == '\'' {
			k, quote, triple = openPyQuote(rest, k)
			continue
		}
		if paren == 0 && bracket == 0 && brace == 0 && rest[k] == '=' && isPyBareAssignEq(rest, k) {
			rest = rest[:k]
			break
		}
		updateRustDelims(rest[k], &paren, &bracket, &brace)
	}
	return normalizeAPISpace(rest, apiSpacePy)
}

func recordPyDataclassInitField(opts pyFieldOpts, fieldSig string) {
	if opts.initOrder != nil {
		*opts.initOrder = append(*opts.initOrder, fieldSig)
	}
}

func isPyDataclassWithInit(decs, structBody []string, aliases map[string]string) bool {
	hasDC := false
	for _, dec := range decs {
		name, args := splitPyDecoratorCall(dec)
		resolved := resolvePyDecoratorName(name, aliases)
		if resolved != "dataclass" && resolved != "dataclasses.dataclass" {
			continue
		}
		if pyCallHasFalseKwarg(args, "init") {
			return false
		}
		hasDC = true
	}
	return hasDC && !pyClassDefinesInit(structBody)
}

func splitPyDecoratorCall(dec string) (string, string) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(dec), "@"))
	if idx := strings.IndexByte(s, '('); idx >= 0 {
		return strings.TrimSpace(s[:idx]), s[idx:]
	}
	return s, ""
}

func pyClassDefinesInit(structBody []string) bool {
	fieldIndent := -1
	for _, line := range structBody {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ind := leadingSpaces(line)
		if fieldIndent < 0 {
			fieldIndent = ind
		}
		if ind != fieldIndent {
			continue
		}
		if _, name, ok := matchPyDef(line); ok && name == "__init__" {
			return true
		}
	}
	return false
}

func isPyDataclassInitField(opts pyFieldOpts, stmt string) bool {
	if !opts.dataclassInit {
		return false
	}
	ann, rhs, hasEq := splitPyFieldStmt(stmt)
	if isPyClassVarType(ann, opts.aliases) {
		return false
	}
	if hasEq && isPyFieldInitFalse(rhs, opts.aliases) {
		return false
	}
	return true
}

func splitPyFieldStmt(stmt string) (string, string, bool) {
	_, afterColon, ok := strings.Cut(stmt, ":")
	if !ok {
		return "", "", false
	}
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(afterColon); i++ {
		switch afterColon[i] {
		case '"', '\'':
			i = skipPyQuotedEnd(afterColon, i)
		case '=':
			if paren == 0 && bracket == 0 && brace == 0 && (i+1 >= len(afterColon) || afterColon[i+1] != '=') {
				return strings.TrimSpace(afterColon[:i]), strings.TrimSpace(afterColon[i+1:]), true
			}
		default:
			updateRustDelims(afterColon[i], &paren, &bracket, &brace)
		}
	}
	return strings.TrimSpace(afterColon), "", false
}

func isPyClassVarType(ann string, aliases map[string]string) bool {
	s := strings.TrimSpace(ann)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if idx := strings.IndexByte(s, '['); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	resolved := resolvePyDecoratorName(s, aliases)
	return resolved == "ClassVar" || resolved == "typing.ClassVar" || resolved == "typing_extensions.ClassVar"
}

func isPyFieldInitFalse(rhs string, aliases map[string]string) bool {
	s := strings.TrimSpace(rhs)
	idx := strings.IndexByte(s, '(')
	if idx <= 0 {
		return false
	}
	callee := resolvePyDecoratorName(strings.TrimSpace(s[:idx]), aliases)
	if callee != "field" && callee != "dataclasses.field" {
		return false
	}
	return pyCallHasFalseKwarg(s[idx:], "init")
}

func pyCallHasFalseKwarg(args, key string) bool {
	inner := strings.TrimSpace(args)
	if !strings.HasPrefix(inner, "(") || !strings.HasSuffix(inner, ")") {
		return false
	}
	for _, part := range splitPyTopLevelComma(inner[1 : len(inner)-1]) {
		k, v, ok := strings.Cut(part, "=")
		if ok && strings.TrimSpace(k) == key && strings.TrimSpace(v) == "False" {
			return true
		}
	}
	return false
}

func splitPyTopLevelComma(s string) []string {
	var parts []string
	paren, bracket, brace, start := 0, 0, 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"', '\'':
			i = skipPyQuotedEnd(s, i)
		case ',':
			if paren == 0 && bracket == 0 && brace == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		default:
			updateRustDelims(s[i], &paren, &bracket, &brace)
		}
	}
	return append(parts, s[start:])
}

func skipPyQuotedEnd(s string, i int) int {
	b := []byte(s)
	if i+2 < len(b) && b[i+1] == b[i] && b[i+2] == b[i] {
		return skipTripleQuoted(b, i, b[i]) - 1
	}
	return skipQuoted(b, i, b[i]) - 1
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && (line[n] == ' ' || line[n] == '\t') {
		n++
	}
	return n
}

func pyBlockEnd(structLines []string, startIdx, baseIndent int) int {
	last := startIdx + 1
	var open pyOpen
	open.scan(structLines[startIdx])
	for i := startIdx + 1; i < len(structLines); i++ {
		continues := open.quote != "" || open.depth > 0
		open.scan(structLines[i])
		if strings.TrimSpace(structLines[i]) == "" {
			continue
		}
		if !continues && leadingSpaces(structLines[i]) <= baseIndent {
			break
		}
		last = i + 1
	}
	return last
}

// pyOpen is what is still open where a line of blankPythonStructure text ends:
// a line that starts inside a bracket or a triple-quoted string has no indent.
type pyOpen struct {
	depth int
	quote string
}

func (o *pyOpen) scan(line string) {
	for j := 0; j < len(line); {
		if o.quote != "" {
			at := strings.Index(line[j:], o.quote)
			if at < 0 {
				return
			}
			j += at + len(o.quote)
			o.quote = ""
			continue
		}
		switch ch := line[j]; ch {
		case '(', '[', '{':
			o.depth++
		case ')', ']', '}':
			o.depth = max(0, o.depth-1)
		case '"', '\'':
			o.quote = string(ch)
			if triple := strings.Repeat(o.quote, 3); strings.HasPrefix(line[j:], triple) {
				o.quote = triple
			}
			j += len(o.quote)
			continue
		}
		j++
	}
	if len(o.quote) == 1 {
		o.quote = ""
	}
}

var (
	reRsFn         = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+(?:"[^"]*"\s+)?)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsType       = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|union|trait|type|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsFieldBlock = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|union)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPubTrait   = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+(?:unsafe\s+)?trait\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPubOrAssoc = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|type)\s+`)
	reRsPubUse     = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+use\b`)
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
	structLines := splitLines(blankCStyleStructure(src, rustCommentOpts))
	var out []FuncSpan
	curImpl := ""
	implEnd := 0
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		if lineNo > implEnd {
			curImpl = ""
		}
		if target, openIdx, ok := rustImplHeader(lines, structLines, i); ok {
			curImpl = target
			implEnd = braceBlockEnd(structLines, openIdx)
			i = openIdx
			continue
		}
		if m := reRsFn.FindStringSubmatch(structLines[i]); m != nil {
			nm := m[1]
			if curImpl != "" {
				nm = curImpl + "." + nm
			}
			end := lineNo
			if openIdx, ok := findBraceOpen(structLines, i); ok {
				end = braceBlockEnd(structLines, openIdx)
			}
			out = append(out, FuncSpan{Name: nm, Start: lineNo, End: end})
		}
	}
	return out
}

func rustImplHeader(lines, structLines []string, i int) (string, int, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(structLines[i]), "unsafe "))
	if !strings.HasPrefix(s, "impl") || (len(s) > 4 && isIdentByte(s[4])) {
		return "", 0, false
	}
	openIdx, ok := findBraceOpen(structLines, i)
	if !ok {
		return "", 0, false
	}
	target := rustImplTarget(normalizeBlockLinesMode(lines[i:openIdx+1], apiSpaceRust))
	return target, openIdx, target != ""
}

func rustImplTarget(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimSpace(strings.TrimPrefix(s, "unsafe "))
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
	s = stripRustRefPrefix(s)
	if idx := strings.IndexByte(s, '<'); idx >= 0 {
		s = s[:idx]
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
	after, _ := stripLeadingAngleGroupChecked(s)
	return after
}

func stripLeadingAngleGroupChecked(s string) (string, bool) {
	if !strings.HasPrefix(s, "<") {
		return s, false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '<' {
			depth++
		} else if s[i] == '>' && (i == 0 || (s[i-1] != '-' && s[i-1] != '=')) {
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return s, false
}

func splitTopLevelFor(s string) (string, bool) {
	_, after, ok := splitTopLevelForBoth(s)
	return after, ok
}

func splitTopLevelForBoth(s string) (string, string, bool) {
	depth := 0
	for i := 0; i+5 <= len(s); i++ {
		if s[i] == '<' {
			depth++
		} else if s[i] == '>' && (i == 0 || (s[i-1] != '-' && s[i-1] != '=')) {
			if depth > 0 {
				depth--
			}
		} else if depth == 0 && s[i:i+5] == " for " {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+5:]), true
		}
	}
	return "", "", false
}

func (a rustAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	return indexSpanAndTypeSymbols(a, rel, src, reRsType, rustCommentOpts)
}

func indexSpanAndTypeSymbols(a LanguageAdapter, rel string, src []byte, typeRe *regexp.Regexp, opts cCommentOpts) []IndexedSymbol {
	if a.IsTestFile(rel) {
		return nil
	}
	structLines := splitLines(blankCStyleStructure(src, opts))
	var out []IndexedSymbol
	for _, sp := range a.FuncSpans(rel, src) {
		out = append(out, IndexedSymbol{Name: sp.Name})
	}
	for _, line := range structLines {
		if m := typeRe.FindStringSubmatch(line); m != nil {
			out = append(out, IndexedSymbol{Name: m[1]})
		}
	}
	return out
}

func (a rustAdapter) APISurface(trigger string, src []byte) (string, bool) {
	lines := splitLines(a.BlankComments("", src))
	structLines := splitLines(blankCStyleStructure(src, rustCommentOpts))
	lines, structLines = expandJSInlineTopStmts(lines, structLines)
	switch trigger {
	case TriggerExportedAPI:
		return rustExportedSurface(lines, structLines), true
	case TriggerStructField:
		return rustFieldsSurface(lines, structLines), true
	default:
		return "", false
	}
}

var (
	reRsPrivType         = regexp.MustCompile(`^\s*(?:struct|enum|union|type)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivTypeAlias    = regexp.MustCompile(`^\s*type\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivConst        = regexp.MustCompile(`^\s*const\s+([A-Za-z_][A-Za-z0-9_]*)\s*:`)
	reRsPrivConstFn      = regexp.MustCompile(`^\s*const\s+(?:unsafe\s+)?(?:extern\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsAnyConstFn       = regexp.MustCompile(`^\s*(?:pub(?:\s*\([^)]*\))?\s+)?const\s+(?:unsafe\s+)?(?:extern\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsFnDeclName       = regexp.MustCompile(`\bfn\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivStructEnum   = regexp.MustCompile(`^\s*(?:struct|enum|union)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivTrait        = regexp.MustCompile(`^\s*(?:unsafe\s+)?trait\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivMod          = regexp.MustCompile(`^\s*mod\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsPrivUse          = regexp.MustCompile(`^\s*use\b`)
	reRsPubValueOrType   = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+(?:type|const|static)\s+`)
	reRsPubItemName      = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+(?:(?:default|const|async|unsafe|safe)\s+)*(?:extern\s+)?(?:struct|enum|union|trait|fn|type|const|static(?:\s+mut)?|mod)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsExternBlockStart = regexp.MustCompile(`^\s*(?:unsafe\s+)?extern(?:\s+"[^"]*")?\s*(?:\{|$)`)
	reRsExternHeader     = regexp.MustCompile(`^(?:unsafe\s+)?extern(?:\s+"[^"]*")?$`)
	reRsAssocItem        = regexp.MustCompile(`^\s*(?:type|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	reRsIdentToken       = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*\b`)
	reRsQualPath         = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*(?:::[A-Za-z_][A-Za-z0-9_]*)+\b`)
	reRsTurbofish        = regexp.MustCompile(`::<[^<>{};()]+>`)
)

func collectRustPrivateDecls(structLines []string) (map[string]bool, map[string]bool) {
	privTypes := map[string]bool{}
	privTraits := map[string]bool{}
	depth := 0
	for _, line := range structLines {
		if depth == 0 && !reRsPub.MatchString(line) {
			if m := reRsPrivType.FindStringSubmatch(line); m != nil {
				privTypes[m[1]] = true
			} else if m := reRsPrivTrait.FindStringSubmatch(line); m != nil {
				privTraits[m[1]] = true
			}
		}
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth < 0 {
			depth = 0
		}
	}
	return privTypes, privTraits
}

type rustSurfaceState struct {
	lines          []string
	structLines    []string
	modPath        string
	isPubMod       bool
	privTypes      map[string]bool
	privTraits     map[string]bool
	out            *[]string
	localDecls     map[string][]string
	modExports     map[string][]string
	modGlobTargets map[string][]string
	innerAttrs     []string
	pendingAttrs   []string
	depth          int
}

func rustExportedSurface(lines, structLines []string) string {
	out := rustExportedSurfaceItems(lines, structLines)
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func rustExportedSurfaceItems(lines, structLines []string) []string {
	items, _ := rustExportedSurfaceItemsWithInner(lines, structLines)
	return items
}

func rustExportedSurfaceItemsWithInner(lines, structLines []string) ([]string, []string) {
	privTypes, privTraits := collectRustPrivateDecls(structLines)
	var out []string
	st := &rustSurfaceState{
		lines:          lines,
		structLines:    structLines,
		privTypes:      privTypes,
		privTraits:     privTraits,
		out:            &out,
		localDecls:     map[string][]string{},
		modExports:     map[string][]string{},
		modGlobTargets: map[string][]string{},
	}
	for i := 0; i < len(lines); i++ {
		i = st.stepLine(i)
	}
	res := appendReferencedDecls(out, nil, st.localDecls, nil, func(item string, enqueue func(string)) {
		scanRustItemRefs(item, st.localDecls, st.modExports, st.modGlobTargets, enqueue)
	})
	return prefixRustAttrsList(st.innerAttrs, res), st.innerAttrs
}

func (st *rustSurfaceState) indexPrivateMod(modPath string, bodyLines, structBody, outerAttrs []string) {
	if _, exists := st.modExports[modPath]; !exists {
		st.modExports[modPath] = nil
	}
	privTypes, privTraits := collectRustPrivateDecls(structBody)
	child := &rustSurfaceState{
		lines:          bodyLines,
		structLines:    structBody,
		modPath:        modPath,
		privTypes:      privTypes,
		privTraits:     privTraits,
		out:            st.out,
		localDecls:     st.localDecls,
		modExports:     st.modExports,
		modGlobTargets: st.modGlobTargets,
		innerAttrs:     slices.Clone(outerAttrs),
	}
	for i := 0; i < len(bodyLines); i++ {
		i = child.stepLine(i)
	}
}

func (st *rustSurfaceState) stepLine(i int) int {
	if st.depth != 0 {
		st.depth = updateBraceDepth(st.depth, st.structLines[i])
		return i
	}
	trimmed := strings.TrimSpace(st.structLines[i])
	if trimmed == "" {
		return i
	}
	if strings.HasPrefix(trimmed, "#![") {
		return st.stepInnerAttrLine(i)
	}
	if strings.HasPrefix(trimmed, "#[") {
		if nextIdx, ok := st.stepInlineAttrDecl(i); ok {
			return nextIdx
		}
		attr, endIdx := collectRustAttr(st.lines, st.structLines, i)
		if isRustAPIAttr(attr) {
			st.pendingAttrs = append(st.pendingAttrs, attr)
		}
		return endIdx
	}
	attrs := st.scopedAttrs(st.pendingAttrs)
	st.pendingAttrs = nil
	return st.stepDecl(i, attrs)
}

func (st *rustSurfaceState) scopedAttrs(attrs []string) []string {
	if st.modPath == "" {
		return attrs
	}
	return combineRustAttrs(st.innerAttrs, attrs)
}

func (st *rustSurfaceState) stepInnerAttrLine(i int) int {
	lineInner, restRaw, restStruct := splitLeadingRustInnerAttrs(st.lines[i], st.structLines[i])
	if restStruct != "" && !strings.HasPrefix(restStruct, "#![") {
		st.innerAttrs = append(st.innerAttrs, lineInner...)
		origRaw, origStruct := st.lines[i], st.structLines[i]
		st.lines[i], st.structLines[i] = restRaw, restStruct
		nextIdx := st.stepLine(i)
		st.lines[i], st.structLines[i] = origRaw, origStruct
		return nextIdx
	}
	attr, endIdx := collectRustAttr(st.lines, st.structLines, i)
	if isRustAPIAttr(attr) {
		st.innerAttrs = append(st.innerAttrs, attr)
	}
	return endIdx
}

func (st *rustSurfaceState) stepInlineAttrDecl(i int) (int, bool) {
	lineAttrs, restRaw, restStruct := splitLeadingRustAttrs(st.lines[i], st.structLines[i])
	if restStruct == "" || strings.HasPrefix(restStruct, "#[") {
		return i, false
	}
	attrs := st.scopedAttrs(append(st.pendingAttrs, lineAttrs...))
	st.pendingAttrs = nil
	origRaw, origStruct := st.lines[i], st.structLines[i]
	st.lines[i], st.structLines[i] = restRaw, restStruct
	nextIdx := st.stepDecl(i, attrs)
	st.lines[i], st.structLines[i] = origRaw, origStruct
	return nextIdx, true
}

func (st *rustSurfaceState) stepDecl(i int, attrs []string) int {
	if nextIdx, ok := st.stepTopLevelSpecial(i, attrs); ok {
		return nextIdx
	}
	if reRsPub.MatchString(st.structLines[i]) {
		return st.stepPubDecl(i, attrs)
	}
	if nextIdx, ok := st.recordPrivateDecl(i, attrs); ok {
		return nextIdx
	}
	st.depth = updateBraceDepth(st.depth, st.structLines[i])
	return i
}

func (st *rustSurfaceState) isPrivateMod() bool {
	return st.modPath != "" && !st.isPubMod
}

func (st *rustSurfaceState) stepPubDecl(i int, attrs []string) int {
	if st.isPrivateMod() {
		return st.stepPrivateModPubDecl(i, attrs)
	}
	sline := st.structLines[i]
	if m := reRsPubMod.FindStringSubmatch(sline); m != nil {
		return st.stepPubModDecl(i, m[1], attrs)
	}
	if m := reRsAnyConstFn.FindStringSubmatch(sline); m != nil {
		items, _ := rustPubItemSurface(st.lines, st.structLines, i, "", attrs, len(st.structLines))
		*st.out = append(*st.out, prefixRustModItems(st.modPath, items)...)
		bodyItem, nextIdx := rustConstFnBodySurface(st.lines, st.structLines, i, attrs)
		st.addPrivateDecl(m[1], bodyItem)
		return nextIdx
	}
	items, nextIdx := rustPubItemSurface(st.lines, st.structLines, i, "", attrs, len(st.structLines))
	*st.out = append(*st.out, prefixRustModItems(st.modPath, items)...)
	return nextIdx
}

func (st *rustSurfaceState) stepPubModDecl(i int, modName string, attrs []string) int {
	openIdx, ok := findBraceOpen(st.structLines, i)
	if !ok {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		*st.out = append(*st.out, prefixRustModItems(st.modPath, []string{prefixRustAttrs(attrs, stmt)})...)
		return endIdx
	}
	header, _ := collectSigHeader(st.lines, st.structLines, i, '{')
	bodyCol := strings.IndexByte(st.structLines[openIdx], '{')
	end, closeCol := braceBlockEndPosAt(st.structLines, openIdx, bodyCol)
	bodyLines, structBody := jsNamespaceBodyLines(st.lines, st.structLines, openIdx, bodyCol, end, closeCol)
	subPath := joinRustModPath(st.modPath, modName)
	if _, exists := st.modExports[subPath]; !exists {
		st.modExports[subPath] = nil
	}
	privTypes, privTraits := collectRustPrivateDecls(structBody)
	var modOut []string
	child := &rustSurfaceState{
		lines:          bodyLines,
		structLines:    structBody,
		modPath:        subPath,
		isPubMod:       true,
		privTypes:      privTypes,
		privTraits:     privTraits,
		out:            &modOut,
		localDecls:     st.localDecls,
		modExports:     st.modExports,
		modGlobTargets: st.modGlobTargets,
		innerAttrs:     slices.Clone(attrs),
	}
	for j := 0; j < len(bodyLines); j++ {
		j = child.stepLine(j)
	}
	*st.out = append(*st.out, prefixRustModItems(st.modPath, []string{prefixRustAttrs(child.innerAttrs, header)})...)
	*st.out = append(*st.out, modOut...)
	return end - 1
}

func (st *rustSurfaceState) stepPrivateModPubDecl(i int, attrs []string) int {
	sline := st.structLines[i]
	if m := reRsPubMod.FindStringSubmatch(sline); m != nil {
		return st.recordPrivateModPubSubmod(i, m[1], attrs)
	}
	if reRsPubUse.MatchString(sline) {
		return st.recordPrivateModPubUse(i, attrs)
	}
	if m := reRsAnyConstFn.FindStringSubmatch(sline); m != nil {
		bodyItem, nextIdx := rustConstFnBodySurface(st.lines, st.structLines, i, attrs)
		st.recordModExport(m[1], prefixRustModItems(st.modPath, []string{bodyItem}))
		return nextIdx
	}
	items, nextIdx := rustPubItemSurface(st.lines, st.structLines, i, "", attrs, len(st.structLines))
	name := ""
	if m := reRsPubItemName.FindStringSubmatch(sline); m != nil {
		name = m[1]
	}
	st.recordModExport(name, prefixRustModItems(st.modPath, items))
	return nextIdx
}

func (st *rustSurfaceState) recordPrivateModPubSubmod(i int, subName string, attrs []string) int {
	subPath := joinRustModPath(st.modPath, subName)
	openIdx, ok := findBraceOpen(st.structLines, i)
	if !ok {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		st.recordModExport(subName, []string{st.modPath + "::" + prefixRustAttrs(attrs, stmt)})
		return endIdx
	}
	header, _ := collectSigHeader(st.lines, st.structLines, i, '{')
	bodyCol := strings.IndexByte(st.structLines[openIdx], '{')
	end, closeCol := braceBlockEndPosAt(st.structLines, openIdx, bodyCol)
	bodyLines, structBody := jsNamespaceBodyLines(st.lines, st.structLines, openIdx, bodyCol, end, closeCol)
	st.indexPrivateMod(subPath, bodyLines, structBody, attrs)
	st.recordModExport(subName, []string{st.modPath + "::" + prefixRustAttrs(attrs, header)})
	return end - 1
}

func (st *rustSurfaceState) recordPrivateModPubUse(i int, attrs []string) int {
	stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
	prefixed := st.modPath + "::" + prefixRustAttrs(attrs, stmt)
	bindings, globs := parseRustPubUseExports(stmt)
	for _, nm := range bindings {
		st.recordModExport(nm, []string{prefixed})
	}
	for _, globMod := range globs {
		targetMod := resolveRustModPath(st.modPath, globMod)
		st.modGlobTargets[st.modPath] = append(st.modGlobTargets[st.modPath], targetMod)
		st.recordModExport("*", []string{prefixed})
	}
	return endIdx
}

func (st *rustSurfaceState) recordModExport(name string, items []string) {
	if len(items) == 0 {
		return
	}
	if name == "" {
		name = "*"
	}
	key := joinRustModPath(st.modPath, name)
	st.localDecls[key] = append(st.localDecls[key], items...)
	st.modExports[st.modPath] = append(st.modExports[st.modPath], key)
}

func (st *rustSurfaceState) stepTopLevelSpecial(i int, attrs []string) (int, bool) {
	if _, openIdx, ok := rustImplHeader(st.lines, st.structLines, i); ok {
		return st.stepImplBlock(i, openIdx, attrs), true
	}
	if header, openIdx, ok := rustExternBlockHeader(st.lines, st.structLines, i); ok {
		return st.stepExternBlock(openIdx, header, attrs), true
	}
	if rustHasMacroExportAttr(attrs) {
		if m := reRsMacroRules.FindStringSubmatch(st.structLines[i]); m != nil {
			items, nextIdx := rustMacroExportSurface(st.lines, st.structLines, i, m[1], attrs)
			*st.out = append(*st.out, prefixRustModItems(st.modPath, items)...)
			return nextIdx, true
		}
	}
	return i, false
}

func rustExternBlockHeader(lines, structLines []string, startIdx int) (string, int, bool) {
	if !reRsExternBlockStart.MatchString(structLines[startIdx]) {
		return "", startIdx, false
	}
	openIdx, ok := findBraceOpen(structLines, startIdx)
	if !ok {
		return "", startIdx, false
	}
	structHeader, _ := collectSigHeader(structLines, structLines, startIdx, '{')
	if !reRsExternHeader.MatchString(structHeader) {
		return "", startIdx, false
	}
	rawHeader, _ := collectSigHeader(lines, structLines, startIdx, '{')
	return rawHeader, openIdx, true
}

func (st *rustSurfaceState) stepExternBlock(openIdx int, header string, blockAttrs []string) int {
	bodyCol := strings.IndexByte(st.structLines[openIdx], '{')
	end, closeCol := braceBlockEndPosAt(st.structLines, openIdx, bodyCol)
	bodyLines, structBody := jsNamespaceBodyLines(st.lines, st.structLines, openIdx, bodyCol, end, closeCol)
	blockPrefix := prefixRustAttrs(blockAttrs, header) + "::"
	walkRustBlockMembers(bodyLines, structBody, func(j int, attrs []string) int {
		return st.stepExternMemberLine(bodyLines, structBody, j, blockPrefix, attrs)
	})
	return end - 1
}

func (st *rustSurfaceState) stepExternMemberLine(bodyLines, structBody []string, j int, blockPrefix string, attrs []string) int {
	stmt, endIdx := collectRustStatementUntilSemiOrClose(bodyLines, structBody, j)
	if !reRsPub.MatchString(structBody[j]) {
		return endIdx
	}
	entry := blockPrefix + prefixRustAttrs(attrs, stmt)
	if !st.isPrivateMod() {
		*st.out = append(*st.out, prefixRustModItems(st.modPath, []string{entry})...)
		return endIdx
	}
	name := ""
	if m := reRsPubItemName.FindStringSubmatch(structBody[j]); m != nil {
		name = m[1]
	}
	st.recordModExport(name, prefixRustModItems(st.modPath, []string{entry}))
	return endIdx
}

func (st *rustSurfaceState) stepImplBlock(startIdx, openIdx int, attrs []string) int {
	items, constMembers, target, implType, endIdx := rustImplBlockSurface(st.lines, st.structLines, startIdx, openIdx, st.privTypes, st.privTraits, st.isPrivateMod())
	if implType != "" {
		for _, cm := range constMembers {
			st.addPrivateDecl(implType+"::"+cm.name, prefixRustAttrs(attrs, cm.item))
		}
	}
	if len(items) == 0 {
		return endIdx
	}
	prefixed := prefixRustModItems(st.modPath, prefixRustAttrsList(attrs, items))
	if target != "" {
		key := joinRustModPath(st.modPath, target)
		st.localDecls[key] = append(st.localDecls[key], prefixed...)
		return endIdx
	}
	*st.out = append(*st.out, prefixed...)
	return endIdx
}

var reRsMacroRules = regexp.MustCompile(`^\s*macro_rules!\s*([A-Za-z_][A-Za-z0-9_]*)\b`)

func rustMacroExportSurface(lines, structLines []string, startIdx int, name string, attrs []string) ([]string, int) {
	out := []string{prefixRustAttrs(attrs, "macro_rules! "+name)}
	openIdx, openCol, openCh := findRustMacroOpen(structLines, startIdx)
	if openIdx < 0 {
		return out, startIdx
	}
	end, closeCol := rustDelimBlockEndPos(structLines, openIdx, openCol, openCh)
	rawInner, structInner := rustSliceBetween(lines, structLines, openIdx, openCol, end-1, closeCol)
	out = append(out, rustMacroMatchers(name, rawInner, structInner)...)
	return out, end - 1
}

func findRustMacroOpen(structLines []string, startIdx int) (int, int, byte) {
	for i := startIdx; i < len(structLines) && i <= startIdx+2; i++ {
		for j := 0; j < len(structLines[i]); j++ {
			switch ch := structLines[i][j]; ch {
			case '{', '(', '[':
				return i, j, ch
			}
		}
	}
	return -1, -1, 0
}

func rustDelimBlockEndPos(structLines []string, startIdx, startCol int, openCh byte) (int, int) {
	closeCh := rustMatchingDelim(openCh)
	depth := 0
	opened := false
	for i := startIdx; i < len(structLines); i++ {
		col := 0
		if i == startIdx && startCol > 0 {
			col = startCol
		}
		for j := col; j < len(structLines[i]); j++ {
			switch structLines[i][j] {
			case openCh:
				depth++
				opened = true
			case closeCh:
				depth--
				if opened && depth <= 0 {
					return i + 1, j
				}
			}
		}
	}
	return startIdx + 1, -1
}

func rustMatchingDelim(openCh byte) byte {
	switch openCh {
	case '(':
		return ')'
	case '[':
		return ']'
	default:
		return '}'
	}
}

func rustSliceBetween(lines, structLines []string, openIdx, openCol, closeIdx, closeCol int) (string, string) {
	if openIdx == closeIdx {
		if closeCol <= openCol || closeCol > len(lines[openIdx]) || closeCol > len(structLines[openIdx]) {
			return "", ""
		}
		return lines[openIdx][openCol+1 : closeCol], structLines[openIdx][openCol+1 : closeCol]
	}
	var rawParts, structParts []string
	rawParts = append(rawParts, lines[openIdx][openCol+1:])
	structParts = append(structParts, structLines[openIdx][openCol+1:])
	for i := openIdx + 1; i < closeIdx; i++ {
		rawParts = append(rawParts, lines[i])
		structParts = append(structParts, structLines[i])
	}
	if closeIdx < len(lines) && closeCol >= 0 {
		limit := min(closeCol, len(lines[closeIdx]), len(structLines[closeIdx]))
		rawParts = append(rawParts, lines[closeIdx][:limit])
		structParts = append(structParts, structLines[closeIdx][:limit])
	}
	return strings.Join(rawParts, "\n"), strings.Join(structParts, "\n")
}

func rustMacroMatchers(name, rawInner, structInner string) []string {
	n := min(len(rawInner), len(structInner))
	var out []string
	for pos := 0; pos < n; {
		pos = skipJSSpaceAndSemi(structInner, pos)
		if pos >= n {
			break
		}
		end := skipBalancedRustDelim(structInner, pos)
		if end <= pos {
			break
		}
		out = append(out, name+"."+normalizeAPISpace(rawInner[pos:end], apiSpaceRust))
		pos = skipJSSpaceAndSemi(structInner, end)
		if !isJSArrowAt(structInner, pos, n) {
			break
		}
		pos = skipJSSpaceAndSemi(structInner, pos+2)
		next := skipBalancedRustDelim(structInner, pos)
		if next <= pos {
			break
		}
		pos = next
	}
	return out
}

func skipBalancedRustDelim(s string, start int) int {
	if start >= len(s) {
		return start
	}
	openCh := s[start]
	if openCh != '(' && openCh != '[' && openCh != '{' {
		return start
	}
	closeCh := rustMatchingDelim(openCh)
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == openCh {
			depth++
		} else if s[i] == closeCh {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func (st *rustSurfaceState) recordPrivateDecl(i int, attrs []string) (int, bool) {
	sline := st.structLines[i]
	if m := reRsPrivMod.FindStringSubmatch(sline); m != nil {
		return st.recordPrivateModDecl(i, m[1], attrs), true
	}
	if reRsPrivUse.MatchString(sline) {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		parseRustUseBindings(stmt, attrs, st.modPath, st.localDecls)
		return endIdx, true
	}
	if m := reRsPrivTypeAlias.FindStringSubmatch(sline); m != nil {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		st.addPrivateDecl(m[1], prefixRustAttrs(attrs, stmt))
		return endIdx, true
	}
	if m := reRsPrivConstFn.FindStringSubmatch(sline); m != nil {
		item, nextIdx := rustConstFnBodySurface(st.lines, st.structLines, i, attrs)
		st.addPrivateDecl(m[1], item)
		return nextIdx, true
	}
	if m := reRsPrivConst.FindStringSubmatch(sline); m != nil {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		st.addPrivateDecl(m[1], prefixRustAttrs(attrs, stmt))
		return endIdx, true
	}
	if m := reRsPrivStructEnum.FindStringSubmatch(sline); m != nil {
		item, nextIdx := rustStructEnumSurface(st.lines, st.structLines, i, "", attrs)
		st.addPrivateDecl(m[1], item)
		return nextIdx, true
	}
	if m := reRsPrivTrait.FindStringSubmatch(sline); m != nil {
		items, nextIdx := rustTraitDeclSurface(st.lines, st.structLines, i, "", attrs)
		for _, item := range items {
			st.addPrivateDecl(m[1], item)
		}
		return nextIdx, true
	}
	return i, false
}

func (st *rustSurfaceState) addPrivateDecl(name, item string) {
	key := joinRustModPath(st.modPath, name)
	if st.modPath != "" {
		item = st.modPath + "::" + item
	}
	st.localDecls[key] = append(st.localDecls[key], item)
}

func (st *rustSurfaceState) recordPrivateModDecl(i int, modName string, attrs []string) int {
	openIdx, ok := findBraceOpen(st.structLines, i)
	if !ok {
		_, endIdx := collectRustStatementUntilSemiOrClose(st.lines, st.structLines, i)
		return endIdx
	}
	bodyCol := strings.IndexByte(st.structLines[openIdx], '{')
	end, closeCol := braceBlockEndPosAt(st.structLines, openIdx, bodyCol)
	bodyLines, structBody := jsNamespaceBodyLines(st.lines, st.structLines, openIdx, bodyCol, end, closeCol)
	st.indexPrivateMod(joinRustModPath(st.modPath, modName), bodyLines, structBody, attrs)
	return end - 1
}

func prefixRustModItems(modPath string, items []string) []string {
	if modPath == "" || len(items) == 0 {
		return items
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = modPath + "::" + item
	}
	return out
}

func joinRustModPath(modPath, name string) string {
	if modPath == "" {
		return name
	}
	return modPath + "::" + name
}

func splitRustModPrefix(item string, modExports map[string][]string) (string, string) {
	cur := item
	var parts []string
	for {
		seg, rest, ok := strings.Cut(cur, "::")
		if !ok || !isRustIdent(seg) {
			break
		}
		cand := seg
		if len(parts) > 0 {
			cand = strings.Join(parts, "::") + "::" + seg
		}
		if _, isMod := modExports[cand]; !isMod {
			break
		}
		parts = append(parts, seg)
		cur = rest
	}
	return strings.Join(parts, "::"), cur
}

func scanRustItemRefs(item string, localDecls, modExports, modGlobTargets map[string][]string, enqueue func(string)) {
	modPath, body := splitRustModPrefix(item, modExports)
	_, _, declBody := splitLeadingRustAttrs(body, body)
	if reRsPubUse.MatchString(declBody) || reRsPrivUse.MatchString(declBody) {
		scanRustUseRefs(modPath, declBody, localDecls, modExports, modGlobTargets, enqueue)
		return
	}
	scanRustQualPaths(modPath, rustImplItemTargetType(declBody), body, localDecls, modExports, modGlobTargets, enqueue)
	scanRustBareTokens(modPath, body, localDecls, enqueue)
}

func rustImplItemTargetType(declBody string) string {
	implHead, _, ok := strings.Cut(declBody, "::")
	if !ok {
		return ""
	}
	if !strings.HasPrefix(implHead, "impl ") && !strings.HasPrefix(implHead, "impl<") && !strings.HasPrefix(implHead, "unsafe impl") {
		return ""
	}
	name, ok := rustUnqualifiedIdent(rustImplClauseParts(implHead))
	if !ok {
		return ""
	}
	return name
}

func rustFnDeclNameSpan(body string) (int, int) {
	if strings.Contains(body, "{") {
		return -1, -1
	}
	loc := reRsFnDeclName.FindStringSubmatchIndex(body)
	if loc == nil {
		return -1, -1
	}
	return loc[2], loc[3]
}

func scanRustUseRefs(modPath, stmt string, localDecls, modExports, modGlobTargets map[string][]string, enqueue func(string)) {
	for _, target := range parseRustUseTargets(stmt) {
		resolved := resolveRustModPath(modPath, target)
		enqueueRustPath(resolved, localDecls, modExports, modGlobTargets, enqueue)
	}
}

func scanRustQualPaths(modPath, selfType, body string, localDecls, modExports, modGlobTargets map[string][]string, enqueue func(string)) {
	scanBody := reRsTurbofish.ReplaceAllString(body, "")
	for _, rawPath := range reRsQualPath.FindAllString(scanBody, -1) {
		if selfType != "" && strings.HasPrefix(rawPath, "Self::") {
			rawPath = selfType + rawPath[len("Self"):]
		}
		resolved := resolveRustModPath(modPath, rawPath)
		if enqueueRustPath(resolved, localDecls, modExports, modGlobTargets, enqueue) {
			continue
		}
		if idx := strings.LastIndex(resolved, "::"); idx > 0 {
			parent := resolved[:idx]
			if _, ok := localDecls[parent]; ok {
				if _, isMod := modExports[parent]; !isMod {
					enqueue(parent)
				}
			}
		}
	}
}

func scanRustBareTokens(modPath, body string, localDecls map[string][]string, enqueue func(string)) {
	skipStart, skipEnd := rustFnDeclNameSpan(body)
	for _, idx := range reRsIdentToken.FindAllStringIndex(body, -1) {
		if idx[0] == skipStart && idx[1] == skipEnd {
			continue
		}
		tok := body[idx[0]:idx[1]]
		if isRustNonSelfPathMember(body, idx[0]) {
			continue
		}
		if modPath != "" && isRustSuperPrefixed(body, idx[0]) {
			continue
		}
		key := joinRustModPath(modPath, tok)
		if _, ok := localDecls[key]; ok {
			enqueue(key)
		}
	}
}

func isRustSuperPrefixed(item string, start int) bool {
	if start < len("super::") || item[start-2:start] != "::" {
		return false
	}
	prev := start - 2
	n := len("super")
	return prev >= n && item[prev-n:prev] == "super" && (prev == n || !isIdentByte(item[prev-n-1]))
}

func enqueueRustPath(resolved string, localDecls, modExports, modGlobTargets map[string][]string, enqueue func(string)) bool {
	if resolved == "" {
		return false
	}
	if strings.HasSuffix(resolved, "::*") {
		return enqueueRustModAll(strings.TrimSuffix(resolved, "::*"), modExports, modGlobTargets, enqueue, map[string]bool{})
	}
	found := false
	if _, ok := localDecls[resolved]; ok {
		enqueue(resolved)
		found = true
	}
	if _, ok := modExports[resolved]; ok {
		enqueueRustModAll(resolved, modExports, modGlobTargets, enqueue, map[string]bool{})
		found = true
	}
	if found {
		return true
	}
	if idx := strings.LastIndex(resolved, "::"); idx > 0 {
		return enqueueRustViaGlobs(resolved[:idx], resolved[idx+2:], localDecls, modExports, modGlobTargets, enqueue)
	}
	return false
}

func enqueueRustModAll(modPath string, modExports, modGlobTargets map[string][]string, enqueue func(string), visited map[string]bool) bool {
	if modPath == "" || visited[modPath] {
		return false
	}
	visited[modPath] = true
	keys, ok := modExports[modPath]
	if !ok {
		return false
	}
	for _, k := range keys {
		enqueue(k)
		if _, isSubMod := modExports[k]; isSubMod {
			enqueueRustModAll(k, modExports, modGlobTargets, enqueue, visited)
		}
	}
	for _, g := range modGlobTargets[modPath] {
		enqueueRustModAll(g, modExports, modGlobTargets, enqueue, visited)
	}
	return true
}

func enqueueRustViaGlobs(parentMod, sym string, localDecls, modExports, modGlobTargets map[string][]string, enqueue func(string)) bool {
	queue := slices.Clone(modGlobTargets[parentMod])
	seen := map[string]bool{parentMod: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seen[cur] {
			continue
		}
		seen[cur] = true
		cand := joinRustModPath(cur, sym)
		if _, ok := localDecls[cand]; ok {
			enqueue(cand)
			return true
		}
		if _, ok := modExports[cand]; ok {
			enqueueRustModAll(cand, modExports, modGlobTargets, enqueue, map[string]bool{})
			return true
		}
		queue = append(queue, modGlobTargets[cur]...)
	}
	return false
}

func resolveRustModPath(modPath, rawPath string) string {
	segs := strings.Split(strings.TrimPrefix(strings.TrimSpace(rawPath), "::"), "::")
	var base []string
	if modPath != "" {
		base = strings.Split(modPath, "::")
	}
	i := 0
	if len(segs) > 0 && segs[0] == "crate" {
		base = nil
		i = 1
	}
	for i < len(segs) {
		switch segs[i] {
		case "", "self":
			i++
		case "super":
			if len(base) > 0 {
				base = base[:len(base)-1]
			}
			i++
		default:
			return strings.Join(append(base, segs[i:]...), "::")
		}
	}
	return strings.Join(base, "::")
}

func isRustNonSelfPathMember(item string, start int) bool {
	if start < 2 || item[start-2:start] != "::" {
		return false
	}
	prev := start - 2
	for _, kw := range []string{"self", "super"} {
		n := len(kw)
		if prev >= n && item[prev-n:prev] == kw && (prev == n || !isIdentByte(item[prev-n-1])) {
			return false
		}
	}
	return true
}

func stripRustUseKeyword(stmt string) (string, bool) {
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if m := reRsPubUse.FindStringIndex(rest); m != nil {
		return strings.TrimSpace(rest[m[1]:]), true
	}
	if strings.HasPrefix(rest, "use") && (len(rest) == 3 || isSpaceByte(rest[3])) {
		return strings.TrimSpace(rest[3:]), true
	}
	return "", false
}

func walkRustUseTree(prefix, tree string, visit func(full, alias string, hasAlias bool)) {
	t := strings.TrimSpace(tree)
	if t == "" {
		return
	}
	if open := strings.IndexByte(t, '{'); open >= 0 {
		if closeIdx := strings.LastIndexByte(t, '}'); closeIdx > open {
			subPrefix := joinRustUsePath(prefix, strings.TrimSuffix(strings.TrimSpace(t[:open]), "::"))
			for _, part := range splitTopLevelComma(t[open+1 : closeIdx]) {
				walkRustUseTree(subPrefix, part, visit)
			}
			return
		}
	}
	pathPart, alias, hasAlias := strings.Cut(t, " as ")
	full := joinRustUsePath(prefix, strings.TrimSpace(pathPart))
	visit(full, strings.TrimSpace(alias), hasAlias)
}

func parseRustUseTargets(stmt string) []string {
	rest, ok := stripRustUseKeyword(stmt)
	if !ok {
		return nil
	}
	var targets []string
	walkRustUseTree("", rest, func(full, _ string, _ bool) {
		if full != "" {
			targets = append(targets, full)
		}
	})
	return targets
}

func parseRustPubUseExports(stmt string) (bindings, globs []string) {
	rest, ok := stripRustUseKeyword(stmt)
	if !ok {
		return nil, nil
	}
	walkRustUseTree("", rest, func(full, alias string, hasAlias bool) {
		if strings.HasSuffix(full, "::*") {
			globs = append(globs, strings.TrimSuffix(full, "::*"))
			return
		}
		if local := rustUseBindingName(full, alias, hasAlias); local != "" {
			bindings = append(bindings, local)
		}
	})
	return bindings, globs
}

func parseRustUseBindings(stmt string, attrs []string, modPath string, localDecls map[string][]string) {
	rest, ok := stripRustUseKeyword(stmt)
	if !ok {
		return
	}
	walkRustUseTree("", rest, func(full, alias string, hasAlias bool) {
		local := rustUseBindingName(full, alias, hasAlias)
		if local == "" {
			return
		}
		entry := "use " + full
		if hasAlias {
			entry += " as " + local
		}
		item := prefixRustAttrs(attrs, entry)
		if modPath != "" {
			item = modPath + "::" + item
		}
		key := joinRustModPath(modPath, local)
		localDecls[key] = append(localDecls[key], item)
	})
}

func joinRustUsePath(prefix, seg string) string {
	seg = strings.TrimSpace(seg)
	if seg == "" || seg == "self" {
		return prefix
	}
	if prefix == "" {
		return seg
	}
	return prefix + "::" + strings.TrimPrefix(seg, "::")
}

func rustUseBindingName(full, alias string, hasAlias bool) string {
	if hasAlias {
		if alias == "_" || !isRustIdent(alias) {
			return ""
		}
		return alias
	}
	seg := full
	if idx := strings.LastIndex(seg, "::"); idx >= 0 {
		seg = seg[idx+2:]
	}
	if seg == "*" || seg == "self" || seg == "super" || seg == "crate" || !isRustIdent(seg) {
		return ""
	}
	return seg
}

func isRustIdent(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isIdentByte(s[i]) {
			return false
		}
	}
	return true
}

func collectRustAttr(lines, structLines []string, startIdx int) (string, int) {
	depth := 0
	endIdx := startIdx
	for j := startIdx; j < len(structLines); j++ {
		endIdx = j
		for k := 0; k < len(structLines[j]); k++ {
			switch structLines[j][k] {
			case '[':
				depth++
			case ']':
				if depth > 0 {
					depth--
				}
			}
		}
		if depth == 0 {
			break
		}
	}
	return normalizeBlockLinesMode(lines[startIdx:endIdx+1], apiSpaceRust), endIdx
}

func rustAttrName(attr string) string {
	s := strings.TrimSpace(attr)
	prefixLen := 2
	if strings.HasPrefix(s, "#![") {
		prefixLen = 3
	} else if !strings.HasPrefix(s, "#[") {
		return ""
	}
	if !strings.HasSuffix(s, "]") {
		return ""
	}
	name := strings.TrimSpace(s[prefixLen : len(s)-1])
	if idx := strings.IndexAny(name, "(="); idx >= 0 {
		name = strings.TrimSpace(name[:idx])
	}
	return name
}

func isRustAPIAttr(attr string) bool {
	switch rustAttrName(attr) {
	case "derive", "non_exhaustive", "repr", "must_use", "deprecated", "cfg", "cfg_attr", "serde", "macro_export",
		"link", "link_name", "no_mangle", "export_name", "no_std", "no_core":
		return true
	}
	return false
}

func rustHasMacroExportAttr(attrs []string) bool {
	for _, a := range attrs {
		nm := rustAttrName(a)
		if nm == "macro_export" || (nm == "cfg_attr" && strings.Contains(a, "macro_export")) {
			return true
		}
	}
	return false
}

func combineRustAttrs(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

func prefixRustAttrs(attrs []string, item string) string {
	if len(attrs) == 0 {
		return item
	}
	return strings.Join(attrs, " ") + " " + item
}

func prefixRustAttrsList(attrs, items []string) []string {
	if len(attrs) == 0 || len(items) == 0 {
		return items
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = prefixRustAttrs(attrs, item)
	}
	return out
}

func rustImplBlockSurface(lines, structLines []string, startIdx, openIdx int, privTypes, privTraits map[string]bool, inPrivMod bool) ([]string, []rustNamedItem, string, string, int) {
	implHeader, _ := collectSigHeader(lines, structLines, startIdx, '{')
	openCol := strings.IndexByte(structLines[openIdx], '{')
	end, closeCol := braceBlockEndPosAt(structLines, openIdx, openCol)
	if isTrait, isPublic, target := classifyRustTraitImpl(implHeader, privTypes, privTraits, inPrivMod); isTrait {
		var items []string
		if isPublic || target != "" {
			items = rustTraitBlockSurface(implHeader, lines, structLines, openIdx, openCol, end, closeCol)
		}
		return items, nil, target, "", end - 1
	}
	items, constMembers := rustInherentImplBlockItems(implHeader, lines, structLines, openIdx, openCol, end, closeCol)
	implType, _ := rustUnqualifiedIdent(rustImplClauseParts(implHeader))
	target := rustInherentImplTarget(implHeader, privTypes, inPrivMod)
	return items, constMembers, target, implType, end - 1
}

func rustImplClauseParts(implHeader string) string {
	s := strings.TrimSpace(implHeader)
	s = strings.TrimSpace(strings.TrimPrefix(s, "unsafe "))
	s = strings.TrimSpace(strings.TrimPrefix(s, "impl"))
	s = stripLeadingAngleGroup(s)
	if idx := strings.Index(s, " where "); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func classifyRustTraitImpl(implHeader string, privTypes, privTraits map[string]bool, inPrivMod bool) (isTrait, isPublic bool, attachTarget string) {
	traitPart, targetPart, ok := splitTopLevelForBoth(rustImplClauseParts(implHeader))
	if !ok {
		return false, false, ""
	}
	if localName, unqualified := rustUnqualifiedIdent(traitPart); unqualified && privTraits[localName] {
		return true, false, ""
	}
	if localName, unqualified := rustUnqualifiedIdent(targetPart); unqualified && (inPrivMod || privTypes[localName]) {
		return true, false, localName
	}
	return true, true, ""
}

func rustInherentImplTarget(implHeader string, privTypes map[string]bool, inPrivMod bool) string {
	if localName, unqualified := rustUnqualifiedIdent(rustImplClauseParts(implHeader)); unqualified && (inPrivMod || privTypes[localName]) {
		return localName
	}
	return ""
}

func rustUnqualifiedIdent(expr string) (string, bool) {
	s := strings.TrimSpace(expr)
	s = strings.TrimSpace(strings.TrimPrefix(s, "!"))
	s = stripRustRefPrefix(s)
	if idx := strings.IndexByte(s, '<'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if strings.Contains(s, "::") {
		return "", false
	}
	if m := reRsIdent.FindStringSubmatch(s); m != nil {
		return m[1], true
	}
	return "", false
}

func stripRustRefPrefix(s string) string {
	for {
		s = strings.TrimSpace(s)
		switch {
		case strings.HasPrefix(s, "&"):
			s = strings.TrimSpace(s[1:])
			if strings.HasPrefix(s, "'") {
				if sp := strings.IndexAny(s, " \t"); sp >= 0 {
					s = strings.TrimSpace(s[sp+1:])
				}
			}
			s = strings.TrimSpace(strings.TrimPrefix(s, "mut "))
		case strings.HasPrefix(s, "*const "):
			s = strings.TrimSpace(strings.TrimPrefix(s, "*const "))
		case strings.HasPrefix(s, "*mut "):
			s = strings.TrimSpace(strings.TrimPrefix(s, "*mut "))
		default:
			return s
		}
	}
}

func walkRustBlockMembers(lines, structLines []string, handle func(j int, attrs []string) int) {
	var innerAttrs, pendingAttrs []string
	for j := 0; j < len(structLines); j++ {
		trimmed := strings.TrimSpace(structLines[j])
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#![") {
			j = stepRustBlockInnerAttr(lines, structLines, j, &innerAttrs, &pendingAttrs, handle)
			continue
		}
		if strings.HasPrefix(trimmed, "#[") {
			j = stepRustBlockOuterAttr(lines, structLines, j, innerAttrs, &pendingAttrs, handle)
			continue
		}
		attrs := combineRustAttrs(innerAttrs, pendingAttrs)
		pendingAttrs = nil
		j = handle(j, attrs)
	}
}

func stepRustBlockInnerAttr(lines, structLines []string, j int, innerAttrs, pendingAttrs *[]string, handle func(int, []string) int) int {
	lineInner, restRaw, restStruct := splitLeadingRustInnerAttrs(lines[j], structLines[j])
	if restStruct != "" && !strings.HasPrefix(restStruct, "#![") {
		*innerAttrs = append(*innerAttrs, lineInner...)
		origRaw, origStruct := lines[j], structLines[j]
		lines[j], structLines[j] = restRaw, restStruct
		var nextIdx int
		if strings.HasPrefix(restStruct, "#[") {
			nextIdx = stepRustBlockOuterAttr(lines, structLines, j, *innerAttrs, pendingAttrs, handle)
		} else {
			attrs := combineRustAttrs(*innerAttrs, *pendingAttrs)
			*pendingAttrs = nil
			nextIdx = handle(j, attrs)
		}
		lines[j], structLines[j] = origRaw, origStruct
		return nextIdx
	}
	attr, endIdx := collectRustAttr(lines, structLines, j)
	if isRustAPIAttr(attr) {
		*innerAttrs = append(*innerAttrs, attr)
	}
	return endIdx
}

func stepRustBlockOuterAttr(lines, structLines []string, j int, innerAttrs []string, pendingAttrs *[]string, handle func(int, []string) int) int {
	lineAttrs, restRaw, restStruct := splitLeadingRustAttrs(lines[j], structLines[j])
	if restStruct != "" && !strings.HasPrefix(restStruct, "#[") {
		attrs := combineRustAttrs(innerAttrs, append(*pendingAttrs, lineAttrs...))
		*pendingAttrs = nil
		origRaw, origStruct := lines[j], structLines[j]
		lines[j], structLines[j] = restRaw, restStruct
		nextIdx := handle(j, attrs)
		lines[j], structLines[j] = origRaw, origStruct
		return nextIdx
	}
	attr, endIdx := collectRustAttr(lines, structLines, j)
	if isRustAPIAttr(attr) {
		*pendingAttrs = append(*pendingAttrs, attr)
	}
	return endIdx
}

func rustTraitBlockSurface(blockHeader string, lines, structLines []string, openIdx, openCol, end, closeCol int) []string {
	out := []string{blockHeader}
	if end == openIdx+1 {
		return append(out, rustInlineBlockItems(blockHeader, lines[openIdx], structLines[openIdx], false)...)
	}
	bodyLines, structBody := jsNamespaceBodyLines(lines, structLines, openIdx, openCol, end, closeCol)
	walkRustBlockMembers(bodyLines, structBody, func(j int, attrs []string) int {
		if reRsAssocItem.MatchString(structBody[j]) {
			stmt, nextIdx := collectRustStatementUntilSemiOrClose(bodyLines, structBody, j)
			out = append(out, blockHeader+"::"+prefixRustAttrs(attrs, stmt))
			return nextIdx
		}
		if reRsFn.MatchString(structBody[j]) {
			header, sigEnd := collectSigHeader(bodyLines, structBody, j, '{')
			out = append(out, blockHeader+"::"+prefixRustAttrs(attrs, header))
			return skipRustBlockAfter(structBody, sigEnd, len(structBody))
		}
		return skipRustBlockAfter(structBody, j, len(structBody))
	})
	return out
}

type rustNamedItem struct {
	name string
	item string
}

func rustConstFnBodySurface(lines, structLines []string, i int, attrs []string) (string, int) {
	if openIdx, ok := findBraceOpen(structLines, i); ok {
		openCol := strings.IndexByte(structLines[openIdx], '{')
		end, closeCol := braceBlockEndPosAt(structLines, openIdx, openCol)
		return prefixRustAttrs(attrs, sliceBlockBodyMode(lines, i, end, closeCol, apiSpaceRust)), end - 1
	}
	stmt, endIdx := collectRustStatementUntilSemiOrClose(lines, structLines, i)
	return prefixRustAttrs(attrs, stmt), endIdx
}

func rustInherentImplBlockItems(implHeader string, lines, structLines []string, openIdx, openCol, end, closeCol int) ([]string, []rustNamedItem) {
	bodyLines, structBody := jsNamespaceBodyLines(lines, structLines, openIdx, openCol, end, closeCol)
	var out []string
	var constMembers []rustNamedItem
	walkRustBlockMembers(bodyLines, structBody, func(j int, attrs []string) int {
		if m := reRsAnyConstFn.FindStringSubmatch(structBody[j]); m != nil {
			bodyItem, nextIdx := rustConstFnBodySurface(bodyLines, structBody, j, attrs)
			constMembers = append(constMembers, rustNamedItem{name: m[1], item: implHeader + "::" + bodyItem})
			if reRsPub.MatchString(structBody[j]) {
				items, _ := rustPubItemSurface(bodyLines, structBody, j, implHeader, attrs, len(structBody))
				out = append(out, items...)
			}
			return nextIdx
		}
		if m := reRsPrivConst.FindStringSubmatch(structBody[j]); m != nil {
			stmt, nextIdx := collectRustStatementUntilSemiOrClose(bodyLines, structBody, j)
			constMembers = append(constMembers, rustNamedItem{name: m[1], item: implHeader + "::" + prefixRustAttrs(attrs, stmt)})
			return nextIdx
		}
		if reRsPub.MatchString(structBody[j]) {
			items, nextIdx := rustPubItemSurface(bodyLines, structBody, j, implHeader, attrs, len(structBody))
			out = append(out, items...)
			return nextIdx
		}
		return skipRustBlockAfter(structBody, j, len(structBody))
	})
	return out, constMembers
}

func skipRustBlockAfter(structLines []string, start, limit int) int {
	if fnOpen, ok := findBraceOpen(structLines, start); ok && fnOpen < limit {
		return braceBlockEnd(structLines, fnOpen) - 1
	}
	return start
}

func rustTraitDeclSurface(lines, structLines []string, i int, prefix string, attrs []string) ([]string, int) {
	traitHeader, sigEnd := collectSigHeader(lines, structLines, i, '{')
	header := prefixRustAttrs(attrs, prefix+traitHeader)
	if openIdx, ok := findBraceOpen(structLines, sigEnd); ok {
		openCol := strings.IndexByte(structLines[openIdx], '{')
		end, closeCol := braceBlockEndPosAt(structLines, openIdx, openCol)
		return rustTraitBlockSurface(header, lines, structLines, openIdx, openCol, end, closeCol), end - 1
	}
	return []string{header}, sigEnd
}

func rustStructEnumSurface(lines, structLines []string, i int, prefix string, attrs []string) (string, int) {
	if openIdx, ok := findBraceOpen(structLines, i); ok {
		end := braceBlockEnd(structLines, openIdx)
		return prefixRustAttrs(attrs, prefix+normalizeBlockLinesMode(lines[i:end], apiSpaceRust)), end - 1
	}
	stmt, endIdx := collectRustStatementUntilSemiOrClose(lines, structLines, i)
	return prefixRustAttrs(attrs, prefix+stmt), endIdx
}

var reRsPubMod = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+mod\s+([A-Za-z_][A-Za-z0-9_]*)\b`)

func rustPubItemSurface(lines, structLines []string, i int, curImpl string, attrs []string, limit int) ([]string, int) {
	prefix := ""
	if curImpl != "" {
		prefix = curImpl + "::"
	}
	sline := structLines[i]
	if reRsPubUse.MatchString(sline) || (reRsPubValueOrType.MatchString(sline) && !reRsFn.MatchString(sline)) {
		stmt, endIdx := collectRustStatementUntilSemiOrClose(lines, structLines, i)
		return []string{prefixRustAttrs(attrs, prefix+stmt)}, endIdx
	}
	if reRsPubTrait.MatchString(sline) {
		return rustTraitDeclSurface(lines, structLines, i, prefix, attrs)
	}
	if reRsFieldBlock.MatchString(sline) {
		item, endIdx := rustStructEnumSurface(lines, structLines, i, prefix, attrs)
		return []string{item}, endIdx
	}
	header, endIdx := collectSigHeader(lines, structLines, i, '{')
	nextIdx := endIdx
	if reRsFn.MatchString(sline) {
		nextIdx = skipRustBlockAfter(structLines, endIdx, limit)
	}
	return []string{prefixRustAttrs(attrs, prefix+header)}, nextIdx
}

type rustInlineItem struct {
	raw        string
	structural string
}

func rustInlineBlockItems(blockHeader, rawLine, structLine string, pubOnly bool) []string {
	open := strings.IndexByte(structLine, '{')
	closeIdx := strings.LastIndexByte(structLine, '}')
	if open < 0 || closeIdx <= open {
		return nil
	}
	rawBody := strings.TrimSpace(rawLine[open+1 : closeIdx])
	structBody := strings.TrimSpace(structLine[open+1 : closeIdx])
	innerAttrs, rawBody, structBody := splitLeadingRustInnerAttrs(rawBody, structBody)
	var out []string
	for _, item := range splitRustInlineItems(rawBody, structBody) {
		attrs, bodyRaw, bodyStruct := splitLeadingRustAttrs(item.raw, item.structural)
		if bodyStruct == "" {
			continue
		}
		if pubOnly {
			if !reRsPub.MatchString(bodyStruct) {
				continue
			}
		} else if !reRsAssocItem.MatchString(bodyStruct) && !reRsFn.MatchString(bodyStruct) {
			continue
		}
		norm := normalizeAPISpace(bodyRaw, apiSpaceRust)
		if norm != "" {
			out = append(out, blockHeader+"::"+prefixRustAttrs(combineRustAttrs(innerAttrs, attrs), norm))
		}
	}
	return out
}

func splitRustInlineItems(rawBody, structBody string) []rustInlineItem {
	var out []rustInlineItem
	n := len(structBody)
	for pos := 0; pos < n; {
		for pos < n && isSpaceByte(structBody[pos]) {
			pos++
		}
		if pos >= n {
			break
		}
		item, nextPos := nextRustInlineItem(rawBody, structBody, pos)
		if item.raw != "" {
			out = append(out, item)
		}
		if nextPos <= pos {
			break
		}
		pos = nextPos
	}
	return out
}

func nextRustInlineItem(rawBody, structBody string, start int) (rustInlineItem, int) {
	n := len(structBody)
	paren, bracket, brace := 0, 0, 0
	for i := start; i < n; i++ {
		c := structBody[i]
		if paren == 0 && bracket == 0 && brace == 0 {
			if c == ';' {
				return rustInlineItem{
					raw:        strings.TrimSpace(rawBody[start : i+1]),
					structural: strings.TrimSpace(structBody[start : i+1]),
				}, i + 1
			}
			if c == '{' && !rustInlineStartsWithAssoc(structBody[start:i]) {
				end := skipBalancedBraces(structBody, i)
				return rustInlineItem{
					raw:        strings.TrimSpace(rawBody[start:i]),
					structural: strings.TrimSpace(structBody[start:i]),
				}, end
			}
		}
		updateRustDelims(c, &paren, &bracket, &brace)
	}
	return rustInlineItem{
		raw:        strings.TrimSpace(rawBody[start:]),
		structural: strings.TrimSpace(structBody[start:]),
	}, n
}

func updateRustDelims(c byte, paren, bracket, brace *int) {
	switch c {
	case '(':
		*paren++
	case ')':
		*paren = max(0, *paren-1)
	case '[':
		*bracket++
	case ']':
		*bracket = max(0, *bracket-1)
	case '{':
		*brace++
	case '}':
		*brace = max(0, *brace-1)
	}
}

func skipBalancedBraces(s string, openIdx int) int {
	end, _ := skipBalancedBracesChecked(s, openIdx)
	return end
}

func skipBalancedBracesChecked(s string, openIdx int) (int, bool) {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		if s[i] == '{' {
			depth++
		} else if s[i] == '}' {
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return len(s), false
}

func splitLeadingRustAttrs(raw, structural string) ([]string, string, string) {
	return splitLeadingRustPrefixAttrs(raw, structural, "#[")
}

func splitLeadingRustInnerAttrs(raw, structural string) ([]string, string, string) {
	return splitLeadingRustPrefixAttrs(raw, structural, "#![")
}

func splitLeadingRustPrefixAttrs(raw, structural, prefix string) ([]string, string, string) {
	var attrs []string
	for {
		trimmed := strings.TrimLeft(structural, " \t")
		lead := len(structural) - len(trimmed)
		raw = raw[lead:]
		structural = trimmed
		if !strings.HasPrefix(structural, prefix) {
			return attrs, strings.TrimSpace(raw), strings.TrimSpace(structural)
		}
		end := findRustAttrEnd(structural)
		if end < 0 {
			return attrs, strings.TrimSpace(raw), strings.TrimSpace(structural)
		}
		attr := normalizeAPISpace(raw[:end], apiSpaceRust)
		if isRustAPIAttr(attr) {
			attrs = append(attrs, attr)
		}
		raw = raw[end:]
		structural = structural[end:]
	}
}

func findRustAttrEnd(s string) int {
	depth := 0
	for i := 1; i < len(s); i++ {
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func rustInlineStartsWithAssoc(prefix string) bool {
	_, _, rest := splitLeadingRustAttrs(prefix, prefix)
	return reRsPubOrAssoc.MatchString(rest)
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// jsTypeFieldsSurface lists the fields of every interface and type alias.
func jsTypeFieldsSurface(lines, structLines []string) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		m := reJSType.FindStringSubmatch(structLines[i])
		if m == nil {
			continue
		}
		end, opens := jsTypeSpan(structLines, i)
		for _, open := range opens {
			endLine, endCol := braceBlockEndPosAt(structLines, open[0], open[1])
			if entries := extractBraceFieldEntries(m[1], lines, open[0], open[1], endLine, endCol, apiSpaceJS); len(entries) > 0 {
				out = append(out, strings.Join(entries, "\n"))
			}
		}
		i = max(i, end-1)
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func rustFieldsSurface(lines, structLines []string) string {
	var out []string
	for i := 0; i < len(lines); i++ {
		m := reRsFieldBlock.FindStringSubmatch(structLines[i])
		if m == nil {
			continue
		}
		if strings.Contains(structLines[i], "(") && !strings.Contains(structLines[i], "{") {
			header, endIdx := collectSigHeader(lines, structLines, i, ';')
			out = append(out, m[1]+"."+header)
			i = endIdx
			continue
		}
		if strings.Contains(structLines[i], "=") && !strings.Contains(structLines[i], "{") && !strings.HasSuffix(strings.TrimSpace(structLines[i]), "=") {
			continue
		}
		openIdx, ok := findBraceOpen(structLines, i)
		if !ok {
			continue
		}
		openCol := strings.IndexByte(structLines[openIdx], '{')
		end, closeCol := braceBlockEndPosAt(structLines, openIdx, openCol)
		if entries := extractBraceFieldEntries(m[1], lines, openIdx, openCol, end, closeCol, apiSpaceRust); len(entries) > 0 {
			out = append(out, strings.Join(entries, "\n"))
		}
		i = end - 1
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func extractBraceFieldEntries(name string, lines []string, openIdx, openCol, end, closeCol int, mode apiSpaceMode) []string {
	var out []string
	if openIdx == end-1 {
		line := lines[openIdx]
		r := closeCol
		if r < 0 || r > len(line) {
			r = strings.LastIndexByte(line, '}')
		}
		if openCol >= 0 && r > openCol {
			out = appendBraceFieldEntry(out, name, line[openCol+1:r], mode)
		}
		return out
	}
	if openCol >= 0 && openCol+1 < len(lines[openIdx]) {
		out = appendBraceFieldEntry(out, name, lines[openIdx][openCol+1:], mode)
	}
	for _, bodyLine := range lines[openIdx+1 : max(openIdx+1, end-1)] {
		out = appendBraceFieldEntry(out, name, bodyLine, mode)
	}
	if end-1 > openIdx && end-1 < len(lines) {
		lastLine := lines[end-1]
		if closeCol >= 0 && closeCol < len(lastLine) {
			lastLine = lastLine[:closeCol]
		}
		out = appendBraceFieldEntry(out, name, lastLine, mode)
	}
	return out
}

func appendBraceFieldEntry(out []string, name, raw string, mode apiSpaceMode) []string {
	if fld := normalizeAPISpace(raw, mode); fld != "" {
		return append(out, name+"."+fld)
	}
	return out
}

type apiSpaceMode uint8

const (
	apiSpaceJS apiSpaceMode = iota
	apiSpacePy
	apiSpaceRust
)

func normalizeBlockLines(lines []string) string {
	return normalizeBlockLinesMode(lines, apiSpaceJS)
}

func normalizeBlockLinesMode(lines []string, mode apiSpaceMode) string {
	return normalizeAPISpace(strings.Join(lines, "\n"), mode)
}

type jsASIState struct {
	prevWord     string
	prevAfterDot bool
	prevExprEnd  bool
	afterDot     bool
	parenIsCond  []bool
	regexAllowed bool
}

func (s *jsASIState) needsSemiBefore(b []byte, i int) bool {
	if !s.prevAfterDot {
		switch s.prevWord {
		case "return", "throw", "break", "continue", "yield":
			return !isJSASITerminator(b[i])
		case "async":
			return isJSWordByte(b[i]) || b[i] == '*'
		}
	}
	return s.prevExprEnd && isJSUpdateOpAt(b, i)
}

func (s *jsASIState) stepLiteral() {
	s.prevWord = ""
	s.prevAfterDot = false
	s.prevExprEnd = true
	s.regexAllowed = false
	s.afterDot = false
}

func (s *jsASIState) stepWord(word string) {
	s.prevWord = word
	s.prevAfterDot = s.afterDot
	s.prevExprEnd = s.afterDot || !isJSNonExprEndKeyword(word)
	s.regexAllowed = !s.afterDot && slices.Contains(jsRegexPrevKeywords, word)
	s.afterDot = false
}

func (s *jsASIState) stepByte(ch byte) {
	if ch == '(' {
		s.parenIsCond = append(s.parenIsCond, !s.prevAfterDot && isJSStmtCondKeyword(s.prevWord))
	}
	exprEnd := ch == ']'
	if ch == ')' {
		exprEnd = true
		if n := len(s.parenIsCond); n > 0 {
			exprEnd = !s.parenIsCond[n-1]
			s.parenIsCond = s.parenIsCond[:n-1]
		}
	}
	s.prevWord = ""
	s.prevAfterDot = false
	s.prevExprEnd = exprEnd
	s.regexAllowed = !exprEnd && ch != '}' && ch != '.'
	s.afterDot = ch == '.'
}

func isJSASITerminator(ch byte) bool {
	return ch == ';' || ch == '}' || ch == ')' || ch == ',' || ch == ':'
}

func isJSUpdateOpAt(b []byte, i int) bool {
	return i+1 < len(b) && ((b[i] == '+' && b[i+1] == '+') || (b[i] == '-' && b[i+1] == '-'))
}

func isJSStmtCondKeyword(word string) bool {
	return word == "if" || word == "while" || word == "for" || word == "with"
}

func isJSNonExprEndKeyword(word string) bool {
	switch word {
	case "if", "else", "for", "while", "do", "switch", "case", "default",
		"try", "catch", "finally", "with", "in", "of", "instanceof",
		"typeof", "void", "delete", "new", "await", "export", "import",
		"const", "let", "var", "return", "throw", "break", "continue",
		"yield", "async", "function", "class", "extends":
		return true
	}
	return false
}

func normalizeAPISpace(s string, mode apiSpaceMode) string {
	b := []byte(s)
	var out strings.Builder
	out.Grow(len(b))
	asi := jsASIState{regexAllowed: true}
	for i := 0; i < len(b); {
		next, sawNL := skipAPISpaceRun(b, i)
		if next > i {
			i = next
			if i >= len(b) {
				break
			}
			if out.Len() > 0 {
				writeAPISpace(&out, b, i, mode, sawNL, &asi)
			}
		}
		i = writeNextAPIToken(&out, b, i, mode, &asi)
	}
	return out.String()
}

func skipAPISpaceRun(b []byte, i int) (int, bool) {
	sawNL := false
	for i < len(b) && isSpaceByte(b[i]) {
		if b[i] == '\n' || b[i] == '\r' {
			sawNL = true
		}
		i++
	}
	return i, sawNL
}

func writeAPISpace(out *strings.Builder, b []byte, i int, mode apiSpaceMode, sawNL bool, asi *jsASIState) {
	if mode == apiSpaceJS && sawNL && asi.needsSemiBefore(b, i) {
		out.WriteString("; ")
		return
	}
	out.WriteByte(' ')
}

func writeNextAPIToken(out *strings.Builder, b []byte, i int, mode apiSpaceMode, asi *jsASIState) int {
	if next, ok := skipAPILiteral(b, i, mode, asi.regexAllowed); ok {
		out.Write(b[i:next])
		asi.stepLiteral()
		return next
	}
	if mode != apiSpaceJS {
		out.WriteByte(b[i])
		return i + 1
	}
	next := asi.stepToken(b, i)
	out.Write(b[i:next])
	return next
}

func jsWordEnd(b []byte, i int) int {
	for i < len(b) {
		if isJSWordByte(b[i]) {
			i++
			continue
		}
		if b[i] < utf8.RuneSelf {
			break
		}
		r, size := utf8.DecodeRune(b[i:])
		if !unicode.In(r, unicode.L, unicode.Nl, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Start, unicode.Other_ID_Continue) {
			break
		}
		i += size
	}
	return i
}

func (s *jsASIState) stepToken(b []byte, i int) int {
	if j := jsWordEnd(b, i); j > i {
		s.stepWord(string(b[i:j]))
		return j
	}
	if isJSUpdateOpAt(b, i) {
		s.stepLiteral()
		return i + 2
	}
	s.stepByte(b[i])
	if b[i] == '<' && i+1 < len(b) && b[i+1] == '/' {
		s.regexAllowed = false
	}
	return i + 1
}

func skipAPILiteral(b []byte, i int, mode apiSpaceMode, regexAllowed bool) (int, bool) {
	if mode == apiSpaceRust {
		if next, ok := skipRustRawString(b, i); ok {
			return next, true
		}
	}
	switch b[i] {
	case '"':
		if mode == apiSpacePy && i+2 < len(b) && b[i+1] == '"' && b[i+2] == '"' {
			return skipTripleQuoted(b, i, '"'), true
		}
		return skipQuoted(b, i, '"'), true
	case '\'':
		return skipAPISingleQuote(b, i, mode)
	case '`':
		if mode == apiSpaceJS {
			sc := cStyleScanner{out: b, opts: jsCommentOpts, noCloseBrkAt: -1}
			return sc.scanJSTemplate(i), true
		}
	case '/':
		if mode == apiSpaceJS && regexAllowed {
			sc := cStyleScanner{out: b, opts: jsCommentOpts, noCloseBrkAt: -1}
			return sc.skipJSRegex(i)
		}
	}
	return 0, false
}

func skipAPISingleQuote(b []byte, i int, mode apiSpaceMode) (int, bool) {
	if mode == apiSpaceRust {
		if !isRustCharLit(b, i) {
			return 0, false
		}
		return skipQuoted(b, i, '\''), true
	}
	if mode == apiSpacePy && i+2 < len(b) && b[i+1] == '\'' && b[i+2] == '\'' {
		return skipTripleQuoted(b, i, '\''), true
	}
	return skipQuoted(b, i, '\''), true
}
