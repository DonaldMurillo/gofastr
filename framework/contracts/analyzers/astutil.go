// Package analyzers holds every detector behind `gofastr verify`; the
// rules they report live in the contracts catalog.
package analyzers

import (
	"go/ast"
	"go/token"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/internal/codetext"
)

type parsedFile struct {
	rel  string
	file *ast.File
}

func memoVal[T any](p *contracts.Pass, key string, fn func() T) T {
	v, _ := p.Memo(key, func() any { return fn() }).(T)
	return v
}

func pkgAppFiles(p *contracts.Pass, dir string) []parsedFile {
	var out []parsedFile
	for _, f := range p.AppFiles() {
		if path.Dir(f.Rel) == dir {
			if file, ok := p.AST(f.Rel); ok {
				out = append(out, parsedFile{f.Rel, file})
			}
		}
	}
	return out
}

func importAliases(f *ast.File) map[string]string {
	out := make(map[string]string, len(f.Imports))
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := path.Base(p)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias != "_" && alias != "." {
			out[alias] = p
		}
	}
	return out
}

func importAliasFor(f *ast.File, suffix string) string {
	found := ""
	for alias, ip := range importAliases(f) {
		if strings.HasSuffix(ip, suffix) {
			found = alias
		}
	}
	return found
}

func isUIImport(p string) bool {
	for _, root := range []string{"/core-ui", "/framework/ui", "/framework/uihost"} {
		if strings.Contains(p, root+"/") || strings.HasSuffix(p, root) {
			return true
		}
	}
	return false
}

func rendersUI(p *contracts.Pass) bool {
	return memoVal(p, "analyzers.rendersui", func() bool {
		for _, f := range p.AppFiles() {
			if file, ok := p.AST(f.Rel); ok && fileImportsUI(file) {
				return true
			}
		}
		return false
	})
}

func fileImportsUI(file *ast.File) bool {
	for _, imp := range file.Imports {
		if ip, err := strconv.Unquote(imp.Path.Value); err == nil && isUIImport(ip) {
			return true
		}
	}
	return false
}

func importsAny(f *ast.File, suffixes ...string) bool {
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, s := range suffixes {
			if p == s || strings.HasSuffix(p, "/"+s) {
				return true
			}
		}
	}
	return false
}

// inModule reports whether an import path is module or a package under it, a major version such as /v2 included.
func inModule(path, module string) bool {
	return path == module || strings.HasPrefix(path, module+"/")
}

func importsModule(f *ast.File, modules ...string) bool {
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err == nil && slices.ContainsFunc(modules, func(m string) bool { return inModule(p, m) }) {
			return true
		}
	}
	return false
}

func stringLit(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(v.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "", false
		}
		l, okL := stringLit(v.X)
		r, okR := stringLit(v.Y)
		if !okL || !okR {
			return "", false
		}
		return l + r, true
	case *ast.ParenExpr:
		return stringLit(v.X)
	}
	return "", false
}

func unparen(e ast.Expr) ast.Expr { return ast.Unparen(e) }

func selectorCall(n ast.Node) (ast.Expr, string, *ast.CallExpr, bool) {
	c, ok := n.(*ast.CallExpr)
	if !ok {
		return nil, "", nil, false
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, "", nil, false
	}
	return sel.X, sel.Sel.Name, c, true
}

func qualifiedCall(n ast.Node, aliases map[string]string, pkgSuffix, funcName string) (*ast.CallExpr, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok || method != funcName {
		return nil, false
	}
	ident, ok := recv.(*ast.Ident)
	if !ok {
		return nil, false
	}
	p, known := aliases[ident.Name]
	if !known || (p != pkgSuffix && !strings.HasSuffix(p, "/"+pkgSuffix)) {
		return nil, false
	}
	return call, true
}

func exprText(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return exprText(v.X) + "." + v.Sel.Name
	case *ast.CallExpr:
		return exprText(v.Fun) + "(…)"
	case *ast.BasicLit:
		return v.Value
	case *ast.StarExpr:
		return "*" + exprText(v.X)
	case *ast.IndexExpr:
		return exprText(v.X) + "[…]"
	case *ast.ParenExpr:
		return "(" + exprText(v.X) + ")"
	}
	return "?"
}

func isRequestHandler(fn *ast.FuncType) bool {
	if fn == nil || fn.Params == nil {
		return false
	}
	sawWriter, sawRequest := false, false
	for _, p := range fn.Params.List {
		switch t := p.Type.(type) {
		case *ast.SelectorExpr:
			sawWriter = sawWriter || t.Sel.Name == "ResponseWriter"
		case *ast.StarExpr:
			if sel, ok := t.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Request" {
				sawRequest = true
			}
		}
	}
	return sawWriter && sawRequest
}

func diag(p *contracts.Pass, ruleID, file string, pos token.Pos, msg string) contracts.Diagnostic {
	position := p.Position(pos)
	return contracts.Diagnostic{
		RuleID:  ruleID,
		File:    file,
		Line:    position.Line,
		Column:  position.Column,
		Message: msg,
		Snippet: p.Line(file, position.Line),
	}
}

func legacyCommentLines(fset *token.FileSet, file *ast.File) map[int][]string {
	if file == nil {
		return nil
	}
	var comments map[int][]string
	for _, group := range file.Comments {
		for _, c := range group.List {
			if comments == nil {
				comments = make(map[int][]string)
			}
			line := fset.PositionFor(c.Pos(), false).Line
			for i, text := range strings.Split(c.Text, "\n") {
				comments[line+i] = append(comments[line+i], text)
			}
		}
	}
	return comments
}

func commentLineHasMarker(comments map[int][]string, line int, markers []string) bool {
	for _, comment := range comments[line] {
		lower := strings.ToLower(comment)
		for _, marker := range markers {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

func hasLegacyAnnotation(lines []string, comments map[int][]string, lineNo int, markers ...string) bool {
	if lineNo < 1 || lineNo > len(lines) {
		return false
	}
	if commentLineHasMarker(comments, lineNo, markers) {
		return true
	}
	for i, seen := lineNo-2, 0; i >= 0 && seen < 4; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		seen++
		if commentLineHasMarker(comments, i+1, markers) {
			return true
		}
		if trimmed == "}" || strings.HasPrefix(trimmed, "func ") {
			break
		}
	}
	return false
}

func stripComments(src string) string       { return codetext.Strip(src, false) }
func stripScriptComments(src string) string { return codetext.Strip(src, true) }

type sourceSpan struct{ start, end int }

func sqlWaiverSpans(src lintSource) []sourceSpan {
	if src.file == nil || !strings.Contains(strings.ToLower(src.body), "safe-sql:") {
		return nil
	}
	targets := sqlWaiverTargets(src.file)
	var spans []sourceSpan
	for _, group := range src.file.Comments {
		for _, comment := range group.List {
			if !sqlWaiverHasReason(comment.Text) {
				continue
			}
			for _, stmt := range sqlWaiverStatement(targets, comment, src).parts {
				if !containsFuncLiteral(stmt) {
					s, e := src.fset.PositionFor(stmt.Pos(), false), src.fset.PositionFor(stmt.End(), false)
					spans = append(spans, sourceSpan{s.Offset, e.Offset})
				}
			}
		}
	}
	return spans
}

func sqlWaiverHasReason(comment string) bool {
	text := strings.TrimPrefix(comment, "//")
	if body, ok := strings.CutPrefix(text, "/*"); ok {
		text = strings.TrimSuffix(body, "*/")
	}
	text = strings.TrimSpace(text)
	const marker = "safe-sql:"
	return len(text) >= len(marker) && strings.EqualFold(text[:len(marker)], marker) &&
		strings.TrimSpace(text[len(marker):]) != ""
}

type sqlWaiverTarget struct {
	start, end   token.Pos
	parts        []ast.Node
	trailingOnly bool
}

func isWaiverLeafStmt(n ast.Node) bool {
	switch n.(type) {
	case *ast.AssignStmt, *ast.ExprStmt, *ast.ReturnStmt, *ast.SendStmt, *ast.GoStmt, *ast.DeferStmt, *ast.DeclStmt:
		return true
	}
	return false
}

func appendHeaderWaiver(targets *[]sqlWaiverTarget, n ast.Node, body *ast.BlockStmt, parts ...ast.Node) {
	target := sqlWaiverTarget{start: n.Pos(), end: body.Lbrace + 1}
	for _, part := range parts {
		if part != nil {
			target.parts = append(target.parts, part)
			*targets = append(*targets, sqlWaiverTarget{start: part.Pos(), end: part.End(), parts: []ast.Node{part}})
		}
	}
	if len(target.parts) != 0 {
		*targets = append(*targets, target)
	}
}

func sqlWaiverTargets(file *ast.File) []sqlWaiverTarget {
	var targets []sqlWaiverTarget
	for n := range ast.Preorder(file) {
		switch n := n.(type) {
		case *ast.IfStmt:
			appendHeaderWaiver(&targets, n, n.Body, n.Init, n.Cond)
		case *ast.SwitchStmt:
			appendHeaderWaiver(&targets, n, n.Body, n.Init, n.Tag)
		case *ast.TypeSwitchStmt:
			appendHeaderWaiver(&targets, n, n.Body, n.Init, n.Assign)
		case *ast.ForStmt:
			appendHeaderWaiver(&targets, n, n.Body, n.Init, n.Cond, n.Post)
		case *ast.RangeStmt:
			appendHeaderWaiver(&targets, n, n.Body, n.Key, n.Value, n.X)
		default:
			appendLeafOrDeclWaiver(&targets, n)
		}
	}
	return targets
}

func appendLeafOrDeclWaiver(targets *[]sqlWaiverTarget, n ast.Node) {
	switch n := n.(type) {
	case *ast.FuncDecl:
		if n.Body != nil && len(n.Body.List) == 1 && isWaiverLeafStmt(n.Body.List[0]) {
			*targets = append(*targets, sqlWaiverTarget{n.Pos(), n.End(), []ast.Node{n.Body.List[0]}, true})
		}
	case *ast.GenDecl:
		if len(n.Specs) == 1 {
			if spec, ok := n.Specs[0].(*ast.ValueSpec); ok {
				*targets = append(*targets, sqlWaiverTarget{start: n.Pos(), end: n.End(), parts: []ast.Node{spec}})
			}
		}
	case *ast.ValueSpec:
		*targets = append(*targets, sqlWaiverTarget{start: n.Pos(), end: n.End(), parts: []ast.Node{n}})
	default:
		if isWaiverLeafStmt(n) {
			*targets = append(*targets, sqlWaiverTarget{start: n.Pos(), end: n.End(), parts: []ast.Node{n}})
		}
	}
}

func isPkgSelector(e ast.Expr, alias string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == alias
}

func sqlWaiverMatchesTarget(target sqlWaiverTarget, cStart, cEnd token.Position, lineStart int, standalone bool, src lintSource) bool {
	start := src.fset.PositionFor(target.start, false)
	end := src.fset.PositionFor(target.end, false)
	trailing := end.Line == cStart.Line && end.Offset <= cStart.Offset &&
		strings.TrimSpace(src.body[end.Offset:cStart.Offset]) == ""
	if target.trailingOnly {
		return trailing && start.Line == end.Line
	}
	preceding := standalone && cEnd.Line+1 == start.Line && cEnd.Offset <= start.Offset &&
		strings.TrimSpace(src.body[cEnd.Offset:start.Offset]) == ""
	inside := start.Offset < cStart.Offset && cEnd.Offset <= end.Offset && !standalone &&
		strings.TrimSpace(src.body[max(lineStart, start.Offset):cStart.Offset]) != ""
	return trailing || preceding || inside
}

func sqlWaiverStatement(targets []sqlWaiverTarget, comment *ast.Comment, src lintSource) sqlWaiverTarget {
	cStart := src.fset.PositionFor(comment.Pos(), false)
	cEnd := src.fset.PositionFor(comment.End(), false)
	lineStart := cStart.Offset - cStart.Column + 1
	standalone := strings.TrimSpace(src.body[lineStart:cStart.Offset]) == ""
	var best sqlWaiverTarget
	for _, target := range targets {
		if !sqlWaiverMatchesTarget(target, cStart, cEnd, lineStart, standalone, src) {
			continue
		}
		if target.start > best.start || target.start == best.start && target.end < best.end {
			best = target
		}
	}
	return best
}

func containsFuncLiteral(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(child ast.Node) bool {
		if _, ok := child.(*ast.FuncLit); ok {
			found = true
		}
		return !found
	})
	return found
}

// --- Shared SQL / AST helpers used across SQL/DDL analyzers ---

func eachKeyValue(lit *ast.CompositeLit, fn func(name string, kv *ast.KeyValueExpr)) {
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok {
				fn(k.Name, kv)
			}
		}
	}
}

func eachIdentBinding(n ast.Node, fn func(name string, rhs ast.Expr)) {
	switch v := n.(type) {
	case *ast.AssignStmt:
		for i, lhs := range v.Lhs {
			if i < len(v.Rhs) {
				if id, ok := lhs.(*ast.Ident); ok {
					fn(id.Name, v.Rhs[i])
				}
			}
		}
	case *ast.ValueSpec:
		for i, name := range v.Names {
			if i < len(v.Values) {
				fn(name.Name, v.Values[i])
			}
		}
	}
}

func eachParam(fl *ast.FieldList, fn func(idx int, name string, typ ast.Expr)) {
	if fl == nil {
		return
	}
	i := 0
	for _, f := range fl.List {
		for _, n := range f.Names {
			fn(i, n.Name, f.Type)
			i++
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cutSemicolon(s string) string {
	if i := strings.IndexByte(s, ';'); i >= 0 {
		return s[:i]
	}
	return s
}

// skipSQLQuote returns the index of the quote that closes the one at i, or len(s) when none does.
// A doubled quote reads as a close and a reopen, which skips the same bytes.
func skipSQLQuote(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == s[i] {
			return j
		}
	}
	return len(s)
}

// skipSQLComment returns the last byte of the comment that starts at i, or i-1 when none does.
func skipSQLComment(s string, i int) int {
	const open = 2
	end := "\n"
	switch {
	case strings.HasPrefix(s[i:], "--"):
	case strings.HasPrefix(s[i:], "/*"):
		end = "*/"
	default:
		return i - 1
	}
	at := strings.Index(s[i+open:], end)
	if at < 0 {
		return len(s)
	}
	return i + open + at + len(end) - 1
}

// sqlSplitTop splits a column or SET list at the commas outside parentheses, quoted strings and identifiers, and comments.
// A comment comes back as spaces, so each item starts at its own first word and keeps its offset.
func sqlSplitTop(body string) []string {
	text := []byte(body)
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\'', '"':
			i = skipSQLQuote(body, i)
		case '-', '/':
			end := min(skipSQLComment(body, i), len(text)-1)
			for j := i; j <= end; j++ {
				if text[j] != '\n' {
					text[j] = ' '
				}
			}
			i = max(i, end)
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth <= 0 {
				out = append(out, string(text[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, string(text[start:]))
}

func sqlBalancedEnd(s string, open int) (int, bool) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func isSQLTableConstraint(word string) bool {
	switch strings.ToLower(word) {
	case "constraint", "primary", "check", "exclude", "unique", "foreign":
		return true
	}
	return false
}

func ecHoleIndex(s string) (int, int, bool) {
	if !strings.HasPrefix(s, ecHole) {
		return 0, 0, false
	}
	end := strings.Index(s[1:], ecHole)
	if end < 0 {
		return 0, 0, false
	}
	n, err := strconv.Atoi(s[1 : 1+end])
	return n, end + 2, err == nil
}
