package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "security",
		Doc:  "Injection, CSRF, cookie attributes, committed secrets, reflected proxy headers, raw body and frame decodes, cross-site predicate copies, URL-attribute escaping, Vary writes, queue SQL safety, dialect twin drift, erase/export coverage, inline DDL constraints, status-update stamps, and primary keys that accept NULL.",
		Rules: []string{
			contracts.RuleSQLStringConcat,
			contracts.RuleFormWithoutCSRF,
			contracts.RuleHTMLConcat,
			contracts.RuleInsecureCookie,
			contracts.RuleHardcodedSecret,
			contracts.RuleForwardedProtoEnum,
			contracts.RuleRawJSONBodyDecode,
			contracts.RuleAbsoluteAttempts,
			contracts.RuleUnfencedClaim,
			contracts.RuleFoldedKey,
			contracts.RuleFetchMetadata,
			contracts.RuleURLAttrEscape,
			contracts.RuleVarySet,
			contracts.RuleDialectDrift,
			contracts.RuleEraseCover,
			contracts.RuleDDLConstraint,
			contracts.RuleSettleStamp,
			contracts.RuleNullableKey,
		},
		Run: runSecurity,
	})
	contracts.Register(&contracts.Analyzer{
		Name:  "data",
		Doc:   "Persistence-layer correctness: discarded write results.",
		Rules: []string{contracts.RuleIgnoredExec},
		Run:   runData,
	})
}

var fileSecurityRules = []func(*contracts.Pass, string, *ast.File) []contracts.Diagnostic{
	ruleForwardedProto,
	ruleRawJSONBody,
	ruleAbsoluteAttempts,
	ruleUnfencedClaim,
	ruleFoldedKey,
	ruleFetchMetadata,
	ruleURLAttrEscape,
	ruleVarySet,
	ruleDialectDrift,
	ruleEraseCover,
	ruleDDLConstraint,
	ruleSettleStamp,
	ruleNullableKey,
}

func runSecurity(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		file, _ := p.AST(f.Rel)
		src := newLintSource(f.Rel, string(body), p.FileSet(), file)
		out = append(out, sharedSecurityRules(src)...)
		if file == nil {
			continue
		}
		out = append(out, ruleInsecureCookie(p, src)...)
		out = append(out, ruleHardcodedSecret(p, src)...)
		for _, fn := range fileSecurityRules {
			out = append(out, fn(p, f.Rel, file)...)
		}
	}
	return out, nil
}

func sharedSecurityRules(src lintSource) []contracts.Diagnostic {
	waivers := sqlWaiverSpans(src)
	sql := ruleSQLConcat(src, waivers)
	html := ruleHTMLConcat(src)
	out := append(ruleFormCSRF(src), sql...)
	out = append(out, html...)
	if src.file != nil {
		out = append(out, ruleSQLConcatAST(src, sql, waivers)...)
		out = append(out, ruleHTMLBuiltAST(src, html)...)
	}
	return out
}

// GOFASTR1401: SQL built by concatenation.

var (
	sqlVerb            = `(?:SELECT\s|INSERT\s+(?:(?:OR\s+\w+|IGNORE)\s+)?INTO\s|UPDATE\s|DELETE\s+FROM\s)`
	reSQLConcatLiteral = regexp.MustCompile(`(?i)"[^"]*\b` + sqlVerb + `[^"]*"\s*\+\s*\w+`)
	reSQLSprintf       = regexp.MustCompile(`(?i)fmt\.S?(?:print|printf)\(\s*"[^"]*\b(?:` + sqlVerb + `|WHERE\s|HAVING\s)[^"]*%[sv]`)
	reSQLBuilderConcat = regexp.MustCompile(`\.(?:Where|Having|OrderBy|GroupBy)\(\s*"[^"]*"\s*\+\s*\w+`)
	// A value inside SQL quotes; an escaped %%s is a literal, not a directive.
	reSQLQuotedInterp = regexp.MustCompile(`'"\s*\+\s*\w+|'%[sv]|(?:^|[^%])%[sv]'`)
	reSQLVerbText     = regexp.MustCompile(`(?i)\b` + sqlVerb)
)

// taintMarkers advertise request-derived data; an unquoted interpolation without one is a dynamic identifier and stays quiet.
var taintMarkers = []string{
	"userinput", "user_input", "request.", "req.", "form.",
	"params", "queryparam", "query_param", "filtervalue",
	"filter_value", "rawvalue", "raw_value", "r.url.query",
	"pathvalue", "formvalue",
}

func hasSQLTaint(text, exprLower string) bool {
	if reSQLQuotedInterp.MatchString(text) {
		return true
	}
	for _, marker := range taintMarkers {
		if strings.Contains(exprLower, marker) {
			return true
		}
	}
	return false
}

func maskSpans(body string, spans []sourceSpan) string {
	if len(spans) == 0 {
		return body
	}
	masked := []byte(body)
	for _, span := range spans {
		for i := span.start; i < span.end; i++ {
			if masked[i] != '\n' {
				masked[i] = ' '
			}
		}
	}
	return string(masked)
}

func inSpans(offset int, spans []sourceSpan) bool {
	for _, span := range spans {
		if span.start <= offset && offset < span.end {
			return true
		}
	}
	return false
}

func ruleSQLConcat(src lintSource, waivers []sourceSpan) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	body := maskSpans(src.body, waivers)
	for i, line := range strings.Split(stripComments(body), "\n") {
		if !reSQLConcatLiteral.MatchString(line) && !reSQLSprintf.MatchString(line) && !reSQLBuilderConcat.MatchString(line) {
			continue
		}
		if !hasSQLTaint(line, strings.ToLower(line)) {
			continue
		}
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleSQLStringConcat, File: src.rel, Line: i + 1,
			Message: "request-derived value concatenated into a SQL statement",
			Snippet: strings.TrimSpace(src.lines[min(i, len(src.lines)-1)]),
		})
	}
	return out
}

var sqlCallNames = map[string]bool{
	"Query": true, "QueryRow": true, "QueryContext": true, "QueryRowContext": true,
	"Exec": true, "ExecContext": true,
	"Where": true, "Having": true, "OrderBy": true, "GroupBy": true,
}

func linesSeen(diags []contracts.Diagnostic) map[int]bool {
	seen := make(map[int]bool, len(diags))
	for _, d := range diags {
		seen[d.Line] = true
	}
	return seen
}

func anyLineSeen(seen map[int]bool, start, end, maxLine int) bool {
	for ln := start; ln <= end && ln <= maxLine; ln++ {
		if seen[ln] {
			return true
		}
	}
	return false
}

// ruleSQLConcatAST covers what the line scan cannot see: raw-string literals and concatenations split across lines.
func ruleSQLConcatAST(src lintSource, already []contracts.Diagnostic, waivers []sourceSpan) []contracts.Diagnostic {
	seen := linesSeen(already)
	var out []contracts.Diagnostic
	ast.Inspect(src.file, func(n ast.Node) bool {
		_, method, call, ok := selectorCall(n)
		if !ok || len(call.Args) == 0 || !sqlCallNames[method] {
			return true
		}
		if inSpans(src.fset.PositionFor(call.Pos(), false).Offset, waivers) {
			return true
		}
		for _, arg := range call.Args {
			if d, ok := sqlConcatArgDiag(src, arg, seen); ok {
				out = append(out, d)
			}
		}
		return true
	})
	return out
}

func sqlConcatArgDiag(src lintSource, arg ast.Expr, seen map[int]bool) (contracts.Diagnostic, bool) {
	text, isConcat := sqlConcatText(arg)
	if !isConcat || !reSQLVerbText.MatchString(text) {
		return contracts.Diagnostic{}, false
	}
	start, end := src.fset.Position(arg.Pos()), src.fset.Position(arg.End())
	if anyLineSeen(seen, start.Line, end.Line, len(src.lines)) {
		return contracts.Diagnostic{}, false
	}
	if !hasSQLTaint(text, strings.ToLower(src.body[start.Offset:end.Offset])) {
		return contracts.Diagnostic{}, false
	}
	return contracts.Diagnostic{
		RuleID: contracts.RuleSQLStringConcat, File: src.rel, Line: start.Line,
		Message: "request-derived value concatenated into a SQL statement",
		Snippet: strings.TrimSpace(src.lines[min(start.Line-1, len(src.lines)-1)]),
	}, true
}

// sqlConcatText renders e with each non-literal operand as %s; ok is false when e is no string concatenation.
func sqlConcatText(e ast.Expr) (string, bool) {
	var sb strings.Builder
	lit, concat := false, false
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		switch v := ast.Unparen(e).(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, err := strconv.Unquote(v.Value); err == nil {
					sb.WriteString(s)
					lit = true
					return
				}
			}
			sb.WriteString("%s")
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				concat = true
				walk(v.X)
				walk(v.Y)
				return
			}
			sb.WriteString("%s")
		default:
			sb.WriteString("%s")
		}
	}
	walk(e)
	return sb.String(), lit && concat
}

// GOFASTR1403: render.HTML on a concatenation.

var reRenderHTMLConcat = regexp.MustCompile(`render\.HTML\([^)]*\+[^)]*\)`)

func ruleHTMLConcat(src lintSource) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for i, line := range src.lines {
		if !reRenderHTMLConcat.MatchString(line) || hasLegacyAnnotation(src.lines, src.comments, i+1, "safe-html:") {
			continue
		}
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleHTMLConcat, File: src.rel, Line: i + 1,
			Message: "render.HTML receives a concatenated string: the interpolated half is not escaped",
			Snippet: strings.TrimSpace(line),
		})
	}
	return out
}

// ruleHTMLBuiltAST covers Sprintf/Sprint/Join builds, split or call-led concatenations and locals assigned such a build.
func ruleHTMLBuiltAST(src lintSource, already []contracts.Diagnostic) []contracts.Diagnostic {
	seen := linesSeen(already)
	aliases := importAliases(src.file)
	var out []contracts.Diagnostic
	for _, decl := range src.file.Decls {
		var locals map[string][]ast.Expr
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			locals = localAssignments(fn.Body)
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if d, ok := htmlBuiltCallDiag(src, n, aliases, locals, seen); ok {
				out = append(out, d)
			}
			return true
		})
	}
	return out
}

func htmlBuiltCallDiag(src lintSource, n ast.Node, aliases map[string]string, locals map[string][]ast.Expr, seen map[int]bool) (contracts.Diagnostic, bool) {
	call, ok := qualifiedCall(n, aliases, "core/render", "HTML")
	if !ok || len(call.Args) != 1 {
		return contracts.Diagnostic{}, false
	}
	how := htmlBuildOrLocal(call.Args[0], aliases, locals)
	if how == "" {
		return contracts.Diagnostic{}, false
	}
	line := src.fset.Position(call.Pos()).Line
	if seen[line] || hasLegacyAnnotation(src.lines, src.comments, line, "safe-html:") {
		return contracts.Diagnostic{}, false
	}
	seen[line] = true
	return src.diagnostic(contracts.RuleHTMLConcat, call.Pos(),
		"render.HTML receives a string built by "+how+": the interpolated value is not escaped"), true
}

func htmlBuildOrLocal(arg ast.Expr, aliases map[string]string, locals map[string][]ast.Expr) string {
	if how := htmlBuild(arg, aliases); how != "" {
		return how
	}
	id, ok := ast.Unparen(arg).(*ast.Ident)
	if !ok {
		return ""
	}
	for _, rhs := range locals[id.Name] {
		if b := htmlBuild(rhs, aliases); b != "" {
			return b + " (assigned to " + id.Name + ")"
		}
	}
	return ""
}

func localAssignments(body *ast.BlockStmt) map[string][]ast.Expr {
	locals := map[string][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			addAssignLocals(locals, v)
		case *ast.ValueSpec:
			addSpecLocals(locals, v)
		}
		return true
	})
	return locals
}

func addAssignLocals(locals map[string][]ast.Expr, v *ast.AssignStmt) {
	if len(v.Lhs) != len(v.Rhs) {
		return
	}
	for i, lhs := range v.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			locals[id.Name] = append(locals[id.Name], v.Rhs[i])
		}
	}
}

func addSpecLocals(locals map[string][]ast.Expr, v *ast.ValueSpec) {
	if len(v.Names) != len(v.Values) {
		return
	}
	for i, id := range v.Names {
		locals[id.Name] = append(locals[id.Name], v.Values[i])
	}
}

// isOSStdin reports whether v reads os's Stdin under any import
// spelling: the package name, an alias, or a suffixed path.
func isOSStdin(v *ast.SelectorExpr, aliases map[string]string) bool {
	if v.Sel == nil || v.Sel.Name != "Stdin" {
		return false
	}
	id, ok := v.X.(*ast.Ident)
	if !ok {
		return false
	}
	p := aliases[id.Name]
	return p == "os" || strings.HasSuffix(p, "/os") || id.Name == "os"
}

// htmlBuild names how e builds a string around a non-literal value, or "".
func htmlBuild(e ast.Expr, aliases map[string]string) string {
	e = ast.Unparen(e)
	if bin, ok := e.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
		if !constantString(bin) {
			return "concatenation"
		}
		return ""
	}
	if how := fmtBuildCall(e, aliases); how != "" {
		return how
	}
	return joinBuildCall(e, aliases)
}

func fmtBuildCall(e ast.Expr, aliases map[string]string) string {
	for _, fn := range []string{"Sprintf", "Sprint", "Sprintln"} {
		call, ok := qualifiedCall(e, aliases, "fmt", fn)
		if !ok {
			continue
		}
		for _, a := range call.Args {
			if _, lit := a.(*ast.BasicLit); !lit {
				return "fmt." + fn
			}
		}
	}
	return ""
}

func joinBuildCall(e ast.Expr, aliases map[string]string) string {
	call, ok := qualifiedCall(e, aliases, "strings", "Join")
	if !ok || len(call.Args) != 2 {
		return ""
	}
	if elems, isLit := ast.Unparen(call.Args[0]).(*ast.CompositeLit); isLit {
		for _, el := range elems.Elts {
			if !constantString(el) {
				return "strings.Join"
			}
		}
		if constantString(call.Args[1]) {
			return ""
		}
	}
	return "strings.Join"
}

func constantString(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.ParenExpr:
		return constantString(v.X)
	case *ast.BinaryExpr:
		return v.Op == token.ADD && constantString(v.X) && constantString(v.Y)
	}
	return false
}

// GOFASTR1402: POST form without a CSRF input.

var (
	reFormPOST   = regexp.MustCompile(`(?i)<form\b[^>]*method=["']?POST["']?`)
	reCSRFCall   = regexp.MustCompile(`\bCSRFInputFromCtx\s*\(`)
	reCSRFField  = regexp.MustCompile(`(?i)name=["']_csrf["']`)
	reCSRFExempt = regexp.MustCompile(`(?i)csrf-exempt:\s*\S`)
)

func ruleFormCSRF(src lintSource) []contracts.Diagnostic {
	stripped := stripComments(src.body)
	protections := len(reCSRFCall.FindAllString(stripped, -1)) +
		len(reCSRFField.FindAllString(stripped, -1)) +
		len(reCSRFExempt.FindAllString(src.body, -1))
	var formLines []int
	for i, line := range src.lines {
		if reFormPOST.MatchString(line) {
			formLines = append(formLines, i)
		}
	}
	if len(formLines) <= protections {
		return nil
	}
	var out []contracts.Diagnostic
	for _, idx := range formLines[:len(formLines)-protections] {
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleFormWithoutCSRF, File: src.rel, Line: idx + 1,
			Message:  fmt.Sprintf("this file renders %d POST form(s) but wires CSRF %d time(s)", len(formLines), protections),
			Snippet:  strings.TrimSpace(src.lines[idx]),
			Evidence: map[string]string{"forms": fmt.Sprint(len(formLines)), "protections": fmt.Sprint(protections)},
		})
	}
	return out
}

// GOFASTR1404: http.Cookie without security attributes.

func ruleInsecureCookie(p *contracts.Pass, src lintSource) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	aliases := importAliases(src.file)
	ast.Inspect(src.file, func(n ast.Node) bool {
		if lit, alias, ok := cookieLiteral(n, aliases); ok {
			out = append(out, insecureCookie(p, src, lit, alias)...)
		}
		return true
	})
	return out
}

func cookieLiteral(n ast.Node, aliases map[string]string) (lit *ast.CompositeLit, alias string, ok bool) {
	if lit, ok = n.(*ast.CompositeLit); !ok {
		return nil, "", false
	}
	sel, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Cookie" {
		return nil, "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || aliases[pkg.Name] != "net/http" {
		return nil, "", false
	}
	return lit, pkg.Name, true
}

func insecureCookie(p *contracts.Pass, src lintSource, lit *ast.CompositeLit, alias string) []contracts.Diagnostic {
	fields := cookieFields(lit)
	var missing []string
	for _, want := range []string{"HttpOnly", "Secure", "SameSite"} {
		if kv := fields[want]; kv == nil || isFalse(kv.Value) {
			missing = append(missing, want)
		}
	}
	if len(missing) == 0 || fields["Value"] == nil || deletesCookie(fields) ||
		hasLegacyAnnotation(src.lines, src.comments, p.Position(lit.Pos()).Line, "insecure-cookie:") {
		return nil
	}
	d := diag(p, contracts.RuleInsecureCookie, src.rel, lit.Pos(), fmt.Sprintf("cookie is missing %s", strings.Join(missing, ", ")))
	d.Evidence = map[string]string{"missing": strings.Join(missing, ",")}
	d.Fix = cookieFix(p, src.rel, lit, fields, missing, alias)
	return []contracts.Diagnostic{d}
}

func cookieFields(lit *ast.CompositeLit) map[string]*ast.KeyValueExpr {
	fields := map[string]*ast.KeyValueExpr{}
	eachKeyValue(lit, func(k string, kv *ast.KeyValueExpr) { fields[k] = kv })
	return fields
}

func isFalse(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "false"
}

func deletesCookie(fields map[string]*ast.KeyValueExpr) bool {
	maxAge := fields["MaxAge"]
	if maxAge == nil {
		return false
	}
	value, isLit := stringLit(fields["Value"].Value)
	unary, isUnary := maxAge.Value.(*ast.UnaryExpr)
	return isLit && value == "" && isUnary && unary.Op == token.SUB
}

// cookieFix sets an attribute written as false in place and adds the absent ones before the closing brace; Apply gofmts the result.
func cookieFix(p *contracts.Pass, rel string, lit *ast.CompositeLit, fields map[string]*ast.KeyValueExpr, missing []string, alias string) *contracts.SuggestedFix {
	src, ok := p.Source(rel)
	if !ok || !lit.Rbrace.IsValid() {
		return nil
	}
	values := map[string]string{"HttpOnly": "true", "Secure": "true", "SameSite": alias + ".SameSiteLaxMode"}
	var edits []contracts.TextEdit
	var absent strings.Builder
	for _, name := range missing {
		kv := fields[name]
		if kv == nil {
			absent.WriteString("\n" + name + ": " + values[name] + ",")
			continue
		}
		start, value, end := p.Position(kv.Pos()).Offset, p.Position(kv.Value.Pos()).Offset, p.Position(kv.End()).Offset
		edits = append(edits, contracts.TextEdit{
			File: rel, Start: start, End: end, Old: string(src[start:end]), New: string(src[start:value]) + values[name],
		})
	}
	if absent.Len() > 0 {
		tail := cookieTailEdit(p, rel, src, lit, absent.String())
		if tail == nil {
			return nil
		}
		edits = append(edits, *tail)
	}
	return &contracts.SuggestedFix{Description: fmt.Sprintf("add %s to the cookie", strings.Join(missing, ", ")), Edits: edits}
}

func cookieTailEdit(p *contracts.Pass, rel string, src []byte, lit *ast.CompositeLit, fields string) *contracts.TextEdit {
	start, end := p.Position(lit.Elts[len(lit.Elts)-1].End()).Offset, p.Position(lit.Rbrace).Offset+1
	if start <= 0 || start >= end || end > len(src) {
		return nil
	}
	tail := string(src[start:end])
	comma := ","
	if strings.Contains(stripComments(tail), ",") {
		comma = ""
	}
	return &contracts.TextEdit{File: rel, Start: start, End: end, Old: tail, New: strings.TrimSuffix(tail, "}") + comma + fields + "\n}"}
}

// GOFASTR1405: secret assigned from a literal.

var (
	reSecretName    = regexp.MustCompile(`(?i)(secret|password|passwd|api_?key|apikey|token|private_?key|credential|client_?secret)`)
	secretPrefixes  = []string{"sk_live_", "sk-live-", "sk-ant-", "ghp_", "gho_", "AKIA", "xoxb-", "xoxp-", "AIza"}
	reIdentifierish = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(?:[._-][A-Za-z0-9]+)*$`)
)

// looksLikeCredential is the entropy gate: long, and three character classes with a digit.
func looksLikeCredential(v string) bool {
	if len(v) < 16 || strings.ContainsAny(v, " \t/\\%<>{}()") || reIdentifierish.MatchString(v) {
		return false
	}
	var upper, lower, digit, symbol int
	for _, r := range v {
		switch {
		case r >= 'A' && r <= 'Z':
			upper++
		case r >= 'a' && r <= 'z':
			lower++
		case r >= '0' && r <= '9':
			digit++
		default:
			symbol++
		}
	}
	classes := 0
	for _, n := range []int{upper, lower, digit, symbol} {
		if n > 0 {
			classes++
		}
	}
	return classes >= 3 && digit > 0
}

func hasSecretPrefix(lit string) bool {
	for _, prefix := range secretPrefixes {
		if strings.HasPrefix(lit, prefix) {
			return true
		}
	}
	return false
}

func hardcodedSecretDiag(p *contracts.Pass, src lintSource, name string, value ast.Expr) (contracts.Diagnostic, bool) {
	lit, ok := stringLit(value)
	if !ok {
		return contracts.Diagnostic{}, false
	}
	if !hasSecretPrefix(lit) && (!reSecretName.MatchString(name) || !looksLikeCredential(lit)) {
		return contracts.Diagnostic{}, false
	}
	if hasLegacyAnnotation(src.lines, src.comments, p.Position(value.Pos()).Line, "not-a-secret:") {
		return contracts.Diagnostic{}, false
	}
	d := diag(p, contracts.RuleHardcodedSecret, src.rel, value.Pos(), fmt.Sprintf("%s is assigned a literal value", name))
	d.Evidence = map[string]string{"name": name, "length": fmt.Sprint(len(lit))}
	d.Snippet, d.RedactSnippet = "", true
	return d, true
}

func ruleHardcodedSecret(p *contracts.Pass, src lintSource) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	report := func(name string, value ast.Expr) {
		if d, ok := hardcodedSecretDiag(p, src, name, value); ok {
			out = append(out, d)
		}
	}
	ast.Inspect(src.file, func(n ast.Node) bool {
		eachIdentBinding(n, report)
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok {
				report(id.Name, kv.Value)
			}
		}
		return true
	})
	return out
}

// GOFASTR1406: X-Forwarded-Proto used as a scheme without an enum check.

func ruleForwardedProto(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		for _, get := range forwardedProtoGets(fn.body) {
			holders := assignedIdents(fn.body, get)
			if protoEnumChecked(fn.body, get, holders) || !reflectedScheme(fn.body, get, holders) {
				continue
			}
			d := diag(p, contracts.RuleForwardedProtoEnum, rel, get.Pos(),
				"X-Forwarded-Proto is request-controlled and is spliced into output as a scheme with no http/https enum check in this function: a forged value (https://evil.example/p, or https,http from a proxy chain) is reflected verbatim")
			d.Evidence = map[string]string{"header": "X-Forwarded-Proto"}
			out = append(out, d)
		}
	}
	return out
}

func forwardedProtoGets(body ast.Node) []*ast.CallExpr {
	var gets []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := forwardedProtoGet(n); ok {
			gets = append(gets, call)
		}
		return true
	})
	return gets
}

func forwardedProtoGet(n ast.Node) (*ast.CallExpr, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok || method != "Get" || len(call.Args) != 1 || !headerish(recv) {
		return nil, false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok {
		return nil, false
	}
	v, ok := stringLit(lit)
	return call, ok && strings.EqualFold(v, "x-forwarded-proto")
}

func protoEnumChecked(body ast.Node, call *ast.CallExpr, holders map[string]bool) bool {
	touches := func(e ast.Expr) bool { return exprTouches(e, call, holders) }
	checked := false
	ast.Inspect(body, func(n ast.Node) bool {
		if checked {
			return false
		}
		switch v := n.(type) {
		case *ast.BinaryExpr:
			checked = isSchemeCompare(v, touches)
		case *ast.CallExpr:
			checked = isSchemeEqualFold(v, touches)
		case *ast.SwitchStmt:
			checked = isSchemeSwitch(v, touches)
		}
		return !checked
	})
	return checked
}

func isSchemeCompare(v *ast.BinaryExpr, touches func(ast.Expr) bool) bool {
	if v.Op != token.EQL && v.Op != token.NEQ {
		return false
	}
	return isSchemeExpr(v.X) && touches(v.Y) || isSchemeExpr(v.Y) && touches(v.X)
}

func isSchemeEqualFold(v *ast.CallExpr, touches func(ast.Expr) bool) bool {
	_, method, _, ok := selectorCall(v)
	if !ok || !strings.EqualFold(method, "EqualFold") {
		return false
	}
	for i, a := range v.Args {
		if !isSchemeExpr(a) {
			continue
		}
		for j, b := range v.Args {
			if j != i && touches(b) {
				return true
			}
		}
	}
	return false
}

func isSchemeSwitch(v *ast.SwitchStmt, touches func(ast.Expr) bool) bool {
	if !touches(v.Tag) {
		return false
	}
	for _, cl := range v.Body.List {
		if cc, ok := cl.(*ast.CaseClause); ok {
			for _, e := range cc.List {
				if isSchemeExpr(e) {
					return true
				}
			}
		}
	}
	return false
}

func isSchemeExpr(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	v, ok := stringLit(lit)
	return ok && (v == "http" || v == "https")
}

var reSchemeVar = regexp.MustCompile(`(?i)scheme|proto`)

func assignedIdents(body ast.Node, call *ast.CallExpr) map[string]bool {
	holders := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != len(a.Rhs) {
			return true
		}
		for i, rhs := range a.Rhs {
			if rhs == call {
				if id, ok := a.Lhs[i].(*ast.Ident); ok {
					holders[id.Name] = true
				}
			}
		}
		return true
	})
	return holders
}

// reflectedScheme reports whether the header value reaches output as a scheme.
func reflectedScheme(body ast.Node, call *ast.CallExpr, holders map[string]bool) bool {
	touches := func(e ast.Expr) bool { return exprTouches(e, call, holders) }
	reflected := false
	ast.Inspect(body, func(n ast.Node) bool {
		if reflected {
			return false
		}
		switch v := n.(type) {
		case *ast.BinaryExpr:
			reflected = v.Op == token.ADD && (touches(v.X) || touches(v.Y))
		case *ast.AssignStmt:
			reflected = reflectedAssign(v, touches)
		case *ast.CallExpr:
			reflected = reflectedCall(v, touches)
		case *ast.CompositeLit:
			eachKeyValue(v, func(k string, kv *ast.KeyValueExpr) {
				reflected = reflected || (k == "Scheme" && touches(kv.Value))
			})
		}
		return !reflected
	})
	return reflected
}

func reflectedAssign(v *ast.AssignStmt, touches func(ast.Expr) bool) bool {
	for i, lhs := range v.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || !reSchemeVar.MatchString(id.Name) {
			continue
		}
		rhs := v.Rhs
		if len(rhs) == i {
			rhs = nil
		} else if len(rhs) == len(v.Lhs) {
			rhs = rhs[i : i+1]
		}
		for _, r := range rhs {
			if touches(r) {
				return true
			}
		}
	}
	return false
}

func anyExprTouches(args []ast.Expr, touches func(ast.Expr) bool) bool {
	for _, a := range args {
		if touches(a) {
			return true
		}
	}
	return false
}

func reflectedCall(v *ast.CallExpr, touches func(ast.Expr) bool) bool {
	if strings.Contains(strings.ToLower(exprText(v.Fun)), "url") && anyExprTouches(v.Args, touches) {
		return true
	}
	fun, ok := callFunName(v)
	if !ok || (fun != "Sprintf" && fun != "Fprintf") || len(v.Args) <= 1 {
		return false
	}
	lit, ok := v.Args[0].(*ast.BasicLit)
	if !ok {
		return false
	}
	f, ok := stringLit(lit)
	return ok && strings.Contains(f, "://") && anyExprTouches(v.Args[1:], touches)
}

func callFunName(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if fun.Sel != nil {
			return fun.Sel.Name, true
		}
	case *ast.Ident:
		return fun.Name, true
	}
	return "", false
}

func exprTouches(e ast.Expr, call *ast.CallExpr, holders map[string]bool) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return holders[v.Name]
	case *ast.CallExpr:
		if v == call {
			return true
		}
		for _, a := range v.Args {
			if exprTouches(a, call, holders) {
				return true
			}
		}
	case *ast.BinaryExpr:
		return exprTouches(v.X, call, holders) || exprTouches(v.Y, call, holders)
	case *ast.SelectorExpr:
		return exprTouches(v.X, call, holders)
	case *ast.ParenExpr:
		return exprTouches(v.X, call, holders)
	case *ast.UnaryExpr:
		return exprTouches(v.X, call, holders)
	case *ast.StarExpr:
		return exprTouches(v.X, call, holders)
	case *ast.IndexExpr:
		return exprTouches(v.X, call, holders)
	}
	return false
}

// GOFASTR1407: raw JSON decoding of a request body or client frame outside the binder.

const jsonexactPath = "github.com/DonaldMurillo/gofastr/internal/jsonexact"

func ruleRawJSONBody(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if rel == "core/handler" || strings.HasPrefix(rel, "core/handler/") {
		return nil
	}
	pkg := rawJSONPackageTaint(p, rel)
	aliases := importAliases(file)
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		reqs := httpRequestParamNames(fn.node, aliases)
		tainted := taintFromBody(fn.body, reqs, pkg.helpers, pkg.seedsFor(fn.node), pkg.fields, aliases, pkg)
		ast.Inspect(fn.body, func(n ast.Node) bool {
			if call, ok := rawJSONSinkCall(n, fn.body, aliases); ok {
				if k := exprFromRequestBody(call.Args[0], tainted, reqs, pkg.fields, aliases); k != 0 {
					out = append(out, rawJSONDiag(p, rel, call, k))
				}
			}
			return true
		})
	}
	return out
}

func rawJSONSinkCall(n ast.Node, body ast.Node, aliases map[string]string) (*ast.CallExpr, bool) {
	if call, ok := qualifiedCall(n, aliases, "encoding/json", "NewDecoder"); ok && len(call.Args) == 1 && !isKeyWalk(body, call, aliases) {
		return call, true
	}
	if call, ok := qualifiedCall(n, aliases, "encoding/json", "Unmarshal"); ok && len(call.Args) > 0 {
		return call, true
	}
	for _, name := range []string{"Unmarshal", "Decode"} {
		if call, ok := qualifiedCall(n, aliases, jsonexactPath, name); ok && len(call.Args) > 0 {
			return call, true
		}
	}
	return nil, false
}

func rawJSONDiag(p *contracts.Pass, rel string, call *ast.CallExpr, k taintKind) contracts.Diagnostic {
	const fix = "decode via handler.Bind or a strict top-level key walk (battery/auth decodeJSONLimitedStrict is the model)"
	source, msg := "request body",
		"request body decoded with encoding/json outside core/handler: stdlib keeps the last duplicate key and matches key case-insensitively, so a smuggled body can resolve by parser accident — "+fix
	switch {
	case k == taintFrame:
		source = "websocket frame"
		msg = "websocket frame decoded with encoding/json outside core/handler: stdlib keeps the last duplicate key and matches key case-insensitively, so a frame a first-read intermediary parsed one way dispatches another — " + fix
	case k&taintBody != 0 && k&taintFrame != 0:
		source = "request body or websocket frame"
		msg = "client-controlled JSON decoded with encoding/json outside core/handler: stdlib keeps the last duplicate key and matches key case-insensitively, so a smuggled body or frame can resolve by parser accident — " + fix
	}
	d := diag(p, contracts.RuleRawJSONBodyDecode, rel, call.Pos(), msg)
	d.Evidence = map[string]string{"source": source}
	return d
}

type funcScope struct {
	node ast.Node
	body *ast.BlockStmt
}

func functionsIn(file *ast.File) []*funcScope {
	var out []*funcScope
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncDecl:
			if v.Body != nil {
				out = append(out, &funcScope{node: v, body: v.Body})
			}
		case *ast.FuncLit:
			out = append(out, &funcScope{node: v, body: v.Body})
		}
		return true
	})
	return out
}

func funcTypeOf(fn ast.Node) *ast.FuncType {
	switch v := fn.(type) {
	case *ast.FuncDecl:
		return v.Type
	case *ast.FuncLit:
		return v.Type
	}
	return nil
}

func httpRequestParamNames(fn ast.Node, aliases map[string]string) map[string]bool {
	ft := funcTypeOf(fn)
	if ft == nil || ft.Params == nil {
		return nil
	}
	names := map[string]bool{}
	eachParam(ft.Params, func(_ int, name string, typ ast.Expr) {
		if isHTTPRequestPtr(typ, aliases) {
			names[name] = true
		}
	})
	return names
}

func isHTTPRequestPtr(typ ast.Expr, aliases map[string]string) bool {
	star, ok := typ.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Request" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && aliases[pkg.Name] == "net/http"
}

type taintKind uint8

const (
	taintBody taintKind = 1 << iota
	taintFrame
)

// rawJSONPkg is the package-wide taint context for one directory, computed once per pass.
type rawJSONPkg struct {
	files        map[string]*ast.File
	aliases      map[string]map[string]string
	helpers      map[string]bool
	paramTaint   map[*ast.FuncDecl]map[string]taintKind
	fields       map[string]taintKind
	structFields map[string]map[string]bool
	methodRecv   map[string][]string
	// sourceFields hold a client-controlled source directly; only they feed methodResultTaint.
	sourceFields map[string]bool
}

func (pkg *rawJSONPkg) seedsFor(node ast.Node) map[string]taintKind {
	if decl, ok := node.(*ast.FuncDecl); ok {
		return pkg.paramTaint[decl]
	}
	return nil
}

func rawJSONPackageTaint(p *contracts.Pass, rel string) *rawJSONPkg {
	dir := path.Dir(rel)
	return memoVal(p, "rawjsonbody.package:"+dir, func() *rawJSONPkg {
		pkg := &rawJSONPkg{
			files: map[string]*ast.File{}, aliases: map[string]map[string]string{},
			paramTaint: map[*ast.FuncDecl]map[string]taintKind{}, fields: map[string]taintKind{},
		}
		for _, pf := range pkgAppFiles(p, dir) {
			pkg.files[pf.rel] = pf.file
			pkg.aliases[pf.rel] = importAliases(pf.file)
		}
		pkg.indexTypes()
		seedSourceFields(pkg)
		seedScannerFields(pkg)
		pkg.helpers = packageBodyReaders(pkg)
		pkg.propagateFixpoint(packageCallTargets(pkg))
		return pkg
	})
}

func (pkg *rawJSONPkg) propagateFixpoint(targets map[string][]*ast.FuncDecl) {
	for changed := true; changed; {
		changed = false
		for fileRel, af := range pkg.files {
			aliases := pkg.aliases[fileRel]
			for _, fn := range functionsIn(af) {
				if pkg.propagateFunc(fn, aliases, targets) {
					changed = true
				}
			}
		}
	}
}

func (pkg *rawJSONPkg) propagateFunc(fn *funcScope, aliases map[string]string, targets map[string][]*ast.FuncDecl) bool {
	reqs := httpRequestParamNames(fn.node, aliases)
	tainted := taintFromBody(fn.body, reqs, pkg.helpers, pkg.seedsFor(fn.node), pkg.fields, aliases, pkg)
	changed := false
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			if pkg.propagateCallArgs(v, targets, tainted, reqs, aliases) {
				changed = true
			}
		case *ast.AssignStmt:
			if pkg.propagateFieldAssign(v, tainted, reqs, aliases) {
				changed = true
			}
		case *ast.CompositeLit:
			if pkg.propagateCompositeFields(v, tainted, reqs, aliases) {
				changed = true
			}
		}
		return true
	})
	return changed
}

func (pkg *rawJSONPkg) propagateCallArgs(call *ast.CallExpr, targets map[string][]*ast.FuncDecl, tainted map[string]taintKind, reqs map[string]bool, aliases map[string]string) bool {
	name, isMethod := callNameAndKind(call)
	if name == "" {
		return false
	}
	changed := false
	for _, decl := range targets[name] {
		if (decl.Recv != nil) == isMethod && decl.Type != nil && decl.Type.Params != nil {
			if pkg.taintTargetArgs(decl, call.Args, tainted, reqs, aliases) {
				changed = true
			}
		}
	}
	return changed
}

func (pkg *rawJSONPkg) taintTargetArgs(decl *ast.FuncDecl, args []ast.Expr, tainted map[string]taintKind, reqs map[string]bool, aliases map[string]string) bool {
	changed := false
	for i, arg := range args {
		if i >= len(decl.Type.Params.List) {
			break
		}
		if k := exprFromRequestBody(arg, tainted, reqs, pkg.fields, aliases); k != 0 {
			if pkg.taintParamGroup(decl, decl.Type.Params.List[i], k) {
				changed = true
			}
		}
	}
	return changed
}

func (pkg *rawJSONPkg) taintParamGroup(decl *ast.FuncDecl, group *ast.Field, k taintKind) bool {
	if pkg.paramTaint[decl] == nil {
		pkg.paramTaint[decl] = map[string]taintKind{}
	}
	changed := false
	for _, param := range group.Names {
		if pkg.paramTaint[decl][param.Name]&k != k {
			pkg.paramTaint[decl][param.Name] |= k
			changed = true
		}
	}
	return changed
}

func (pkg *rawJSONPkg) propagateFieldAssign(a *ast.AssignStmt, tainted map[string]taintKind, reqs map[string]bool, aliases map[string]string) bool {
	if len(a.Lhs) != len(a.Rhs) {
		return false
	}
	changed := false
	for i, lhs := range a.Lhs {
		sel, ok := lhs.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil {
			continue
		}
		if id, ok := sel.X.(*ast.Ident); ok && reqs[id.Name] && sel.Sel.Name == "Body" {
			continue
		}
		if k := exprFromRequestBody(a.Rhs[i], tainted, reqs, pkg.fields, aliases); k != 0 && pkg.fields[sel.Sel.Name]&k != k {
			pkg.fields[sel.Sel.Name] |= k
			changed = true
		}
	}
	return changed
}

func (pkg *rawJSONPkg) propagateCompositeFields(lit *ast.CompositeLit, tainted map[string]taintKind, reqs map[string]bool, aliases map[string]string) bool {
	changed := false
	eachKeyValue(lit, func(k string, kv *ast.KeyValueExpr) {
		if tk := exprFromRequestBody(kv.Value, tainted, reqs, pkg.fields, aliases); tk != 0 && pkg.fields[k]&tk != tk {
			pkg.fields[k] |= tk
			changed = true
		}
	})
	return changed
}

func callNameAndKind(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name, false
	case *ast.SelectorExpr:
		if fun.Sel != nil {
			return fun.Sel.Name, true
		}
	}
	return "", false
}

func packageCallTargets(pkg *rawJSONPkg) map[string][]*ast.FuncDecl {
	targets := map[string][]*ast.FuncDecl{}
	for _, af := range pkg.files {
		for _, fn := range functionsIn(af) {
			if decl, ok := fn.node.(*ast.FuncDecl); ok && decl.Name != nil {
				targets[decl.Name.Name] = append(targets[decl.Name.Name], decl)
			}
		}
	}
	return targets
}

// taintFromBody returns the locals holding client-controlled bytes, to a fixpoint.
func taintFromBody(body ast.Node, reqs map[string]bool, helpers map[string]bool, seeds map[string]taintKind, fields map[string]taintKind, aliases map[string]string, pkg *rawJSONPkg) map[string]taintKind {
	var assigns []*ast.AssignStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			assigns = append(assigns, a)
		}
		return true
	})
	tainted := make(map[string]taintKind, len(seeds))
	for name, k := range seeds {
		tainted[name] = k
	}
	for changed := true; changed; {
		changed = false
		for _, a := range assigns {
			if k := assignRHSTaint(a.Rhs, tainted, reqs, helpers, fields, aliases, pkg); k != 0 && taintAssignLHS(a.Lhs, k, tainted) {
				changed = true
			}
		}
	}
	return tainted
}

func taintAssignLHS(lhs []ast.Expr, k taintKind, tainted map[string]taintKind) bool {
	changed := false
	for _, e := range lhs {
		if id, ok := e.(*ast.Ident); ok && tainted[id.Name]&k != k {
			tainted[id.Name] |= k
			changed = true
		}
	}
	return changed
}

func assignRHSTaint(rhs []ast.Expr, tainted map[string]taintKind, reqs, helpers map[string]bool, fields map[string]taintKind, aliases map[string]string, pkg *rawJSONPkg) taintKind {
	var k taintKind
	for _, r := range rhs {
		k |= exprFromRequestBody(r, tainted, reqs, fields, aliases)
		if call, ok := r.(*ast.CallExpr); ok {
			if len(helpers) > 0 {
				k |= helperCallTainted(call, tainted, reqs, fields, helpers, aliases)
			}
			k |= frameReadKind(call, aliases)
			if pkg != nil {
				k |= pkg.methodResultTaint(call)
			}
		}
	}
	return k
}

func (pkg *rawJSONPkg) indexTypes() {
	pkg.structFields = map[string]map[string]bool{}
	pkg.methodRecv = map[string][]string{}
	pkg.sourceFields = map[string]bool{}
	for _, af := range pkg.files {
		pkg.indexFileTypes(af)
	}
}

func (pkg *rawJSONPkg) indexFileTypes(af *ast.File) {
	for _, decl := range af.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			pkg.indexStructSpecs(gen)
		}
	}
	for _, fn := range functionsIn(af) {
		if d, ok := fn.node.(*ast.FuncDecl); ok && d.Recv != nil && d.Name != nil && len(d.Recv.List) > 0 {
			if base := recvBaseName(d); base != "" {
				pkg.methodRecv[d.Name.Name] = append(pkg.methodRecv[d.Name.Name], base)
			}
		}
	}
}

func (pkg *rawJSONPkg) indexStructSpecs(gen *ast.GenDecl) {
	for _, spec := range gen.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok || ts.Name == nil {
			continue
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok || st.Fields == nil {
			continue
		}
		fields := map[string]bool{}
		eachParam(st.Fields, func(_ int, name string, _ ast.Expr) { fields[name] = true })
		pkg.structFields[ts.Name.Name] = fields
	}
}

func (pkg *rawJSONPkg) methodResultTaint(call *ast.CallExpr) taintKind {
	if len(pkg.sourceFields) == 0 || pkg.structFields == nil {
		return 0
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil {
		return 0
	}
	for _, recv := range pkg.methodRecv[sel.Sel.Name] {
		for field := range pkg.structFields[recv] {
			if pkg.sourceFields[field] {
				return taintFrame
			}
		}
	}
	return 0
}

func directSourceExpr(e ast.Expr, tainted map[string]bool, aliases map[string]string) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return tainted[v.Name]
	case *ast.CallExpr:
		return directSourceCall(v, tainted, aliases)
	case *ast.SelectorExpr:
		return isOSStdin(v, aliases)
	case *ast.ParenExpr:
		return directSourceExpr(v.X, tainted, aliases)
	case *ast.UnaryExpr:
		return directSourceExpr(v.X, tainted, aliases)
	}
	return false
}

func directSourceCall(v *ast.CallExpr, tainted map[string]bool, aliases map[string]string) bool {
	if frameReadKind(v, aliases) != 0 {
		return true
	}
	sel, ok := v.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || !readerWrapper[sel.Sel.Name] {
		return false
	}
	if directSourceExpr(sel.X, tainted, aliases) {
		return true
	}
	for _, a := range v.Args {
		if directSourceExpr(a, tainted, aliases) {
			return true
		}
	}
	return false
}

func visitFieldWrites(body ast.Node, fn func(field string, rhs ast.Expr)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range v.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel != nil && i < len(v.Rhs) {
					fn(sel.Sel.Name, v.Rhs[i])
				}
			}
		case *ast.CompositeLit:
			eachKeyValue(v, func(k string, kv *ast.KeyValueExpr) { fn(k, kv.Value) })
		}
		return true
	})
}

func seedSourceFields(pkg *rawJSONPkg) {
	for rel, af := range pkg.files {
		aliases := pkg.aliases[rel]
		for _, fn := range functionsIn(af) {
			tainted := directTaintedLocals(fn.body, aliases)
			visitFieldWrites(fn.body, func(field string, rhs ast.Expr) {
				if field != "" && directSourceExpr(rhs, tainted, aliases) {
					pkg.sourceFields[field] = true
				}
			})
		}
	}
}

func directTaintedLocals(body ast.Node, aliases map[string]string) map[string]bool {
	tainted := map[string]bool{}
	for changed := true; changed; {
		changed = false
		ast.Inspect(body, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok {
				eachIdentBinding(a, func(name string, rhs ast.Expr) {
					if !tainted[name] && directSourceExpr(rhs, tainted, aliases) {
						tainted[name], changed = true, true
					}
				})
			}
			return true
		})
	}
	return tainted
}

func seedScannerFields(pkg *rawJSONPkg) {
	for rel, af := range pkg.files {
		aliases := pkg.aliases[rel]
		for _, fn := range functionsIn(af) {
			fd, ok := fn.node.(*ast.FuncDecl)
			if !ok || fd.Type == nil || fd.Type.Params == nil {
				continue
			}
			scanners := transportScanners(fn.body, transportParams(fd.Type.Params, aliases))
			if len(scanners) == 0 {
				continue
			}
			visitFieldWrites(fn.body, func(field string, rhs ast.Expr) {
				if id, ok := rhs.(*ast.Ident); ok && field != "" && scanners[id.Name] {
					pkg.sourceFields[field] = true
					pkg.fields[field] |= taintFrame
				}
			})
		}
	}
}

func transportParams(params *ast.FieldList, aliases map[string]string) map[string]bool {
	transport := map[string]bool{}
	eachParam(params, func(_ int, name string, typ ast.Expr) {
		sel, ok := typ.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil {
			return
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return
		}
		if ip := aliases[pkgIdent.Name]; (ip == "io" || ip == "net") &&
			(sel.Sel.Name == "Reader" || sel.Sel.Name == "ReadCloser" || sel.Sel.Name == "Conn") {
			transport[name] = true
		}
	})
	return transport
}

func isTransportScannerCall(rhs ast.Expr, transport map[string]bool) bool {
	_, method, call, ok := selectorCall(rhs)
	if !ok || method != "NewScanner" || len(call.Args) == 0 {
		return false
	}
	id, ok := call.Args[0].(*ast.Ident)
	return ok && transport[id.Name]
}

func transportScanners(body ast.Node, transport map[string]bool) map[string]bool {
	if len(transport) == 0 {
		return nil
	}
	scanners := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			eachIdentBinding(a, func(name string, rhs ast.Expr) {
				if isTransportScannerCall(rhs, transport) {
					scanners[name] = true
				}
			})
		}
		return true
	})
	return scanners
}

func packageBodyReaders(pkg *rawJSONPkg) map[string]bool {
	out := map[string]bool{}
	for rel, af := range pkg.files {
		aliases := pkg.aliases[rel]
		for _, fn := range functionsIn(af) {
			decl, ok := fn.node.(*ast.FuncDecl)
			if !ok || decl.Name == nil || decl.Recv != nil {
				continue // methods are not bare-name callable
			}
			reqs := httpRequestParamNames(fn.node, aliases)
			if len(reqs) > 0 && returnsRequestBody(fn.body, reqs, aliases, pkg) {
				out[decl.Name.Name] = true
			}
		}
	}
	return out
}

func returnsRequestBody(body ast.Node, reqs map[string]bool, aliases map[string]string, pkg *rawJSONPkg) bool {
	tainted := taintFromBody(body, reqs, nil, nil, nil, aliases, pkg)
	derived := false
	ast.Inspect(body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, r := range ret.Results {
			if exprFromRequestBody(r, tainted, reqs, nil, aliases) != 0 {
				derived = true
				return false
			}
		}
		return true
	})
	return derived
}

func helperCallTainted(call *ast.CallExpr, tainted map[string]taintKind, reqs map[string]bool, fields map[string]taintKind, helpers map[string]bool, aliases map[string]string) taintKind {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || !helpers[id.Name] {
		return 0
	}
	for _, a := range call.Args {
		if k := exprFromRequestBody(a, tainted, reqs, fields, aliases); k != 0 {
			return k
		}
		if exprMentionsAny(a, reqs) {
			return taintBody
		}
	}
	return 0
}

func exprMentionsAny(e ast.Expr, names map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if arg, ok := n.(*ast.Ident); ok && names[arg.Name] {
			found = true
		}
		return !found
	})
	return found
}

// readerWrapper names the calls whose result is the same client bytes as their argument or receiver.
var (
	readerWrapper = map[string]bool{
		"ReadAll": true, "MaxBytesReader": true, "LimitReader": true, "NopCloser": true,
		"TeeReader": true, "NewReader": true, "NewScanner": true, "append": true, "TrimSpace": true, "Bytes": true,
	}
	wsFrameReads = map[string]bool{"readFrame": true}
)

func importsStream(aliases map[string]string) bool {
	for _, p := range aliases {
		if p == "core/stream" || strings.HasSuffix(p, "/core/stream") {
			return true
		}
	}
	return false
}

func frameReadKind(call *ast.CallExpr, aliases map[string]string) taintKind {
	name, selector := callNameAndKind(call)
	if name == "" {
		return 0
	}
	if wsFrameReads[name] {
		return taintFrame
	}
	if selector && len(call.Args) == 0 && (name == "StdoutPipe" || name == "Read" && importsStream(aliases)) {
		return taintFrame
	}
	return 0
}

// isKeyWalk reports whether this decoder only walks top-level keys (Token/More, Decode into json.RawMessage).
func isKeyWalk(body ast.Node, call *ast.CallExpr, aliases map[string]string) bool {
	decoders := assignedDecoderNames(body, call)
	if len(decoders) == 0 {
		return false
	}
	skips := rawMessageVars(body, aliases)
	walked, clean := false, true
	ast.Inspect(body, func(n ast.Node) bool {
		recv, method, use, ok := selectorCall(n)
		if !ok {
			return true
		}
		if id, ok := recv.(*ast.Ident); !ok || !decoders[id.Name] {
			return true
		}
		if method == "Token" || method == "More" || method == "Decode" && isRawMessageDecode(use, skips) {
			walked = true
		} else {
			clean = false
		}
		return true
	})
	return clean && walked
}

func assignedDecoderNames(body ast.Node, call *ast.CallExpr) map[string]bool {
	decoders := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		eachIdentBinding(n, func(name string, rhs ast.Expr) {
			if rhs == call {
				decoders[name] = true
			}
		})
		return true
	})
	return decoders
}

func rawMessageVars(body ast.Node, aliases map[string]string) map[string]bool {
	skips := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Values) > 0 || len(spec.Names) == 0 {
			return true
		}
		sel, ok := spec.Type.(*ast.SelectorExpr)
		if ok && sel.Sel != nil && sel.Sel.Name == "RawMessage" {
			if id, ok := sel.X.(*ast.Ident); ok && aliases[id.Name] == "encoding/json" {
				skips[spec.Names[0].Name] = true
			}
		}
		return true
	})
	return skips
}

func isRawMessageDecode(use *ast.CallExpr, skips map[string]bool) bool {
	if len(use.Args) != 1 {
		return false
	}
	arg := use.Args[0]
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	skip, ok := arg.(*ast.Ident)
	return ok && skips[skip.Name]
}

func exprFromRequestBody(e ast.Expr, tainted map[string]taintKind, reqs map[string]bool, fields map[string]taintKind, aliases map[string]string) taintKind {
	switch v := e.(type) {
	case *ast.Ident:
		return tainted[v.Name]
	case *ast.CallExpr:
		return callFromRequestBody(v, tainted, reqs, fields, aliases)
	case *ast.SelectorExpr:
		return selectorFromRequestBody(v, tainted, reqs, fields, aliases)
	case *ast.BinaryExpr:
		return exprFromRequestBody(v.X, tainted, reqs, fields, aliases) | exprFromRequestBody(v.Y, tainted, reqs, fields, aliases)
	case *ast.ParenExpr:
		return exprFromRequestBody(v.X, tainted, reqs, fields, aliases)
	case *ast.UnaryExpr:
		return exprFromRequestBody(v.X, tainted, reqs, fields, aliases)
	case *ast.StarExpr:
		return exprFromRequestBody(v.X, tainted, reqs, fields, aliases)
	case *ast.IndexExpr:
		return exprFromRequestBody(v.X, tainted, reqs, fields, aliases)
	case *ast.CompositeLit:
		return compositeFromRequestBody(v, tainted, reqs, fields, aliases)
	}
	return 0
}

func callFromRequestBody(v *ast.CallExpr, tainted map[string]taintKind, reqs map[string]bool, fields map[string]taintKind, aliases map[string]string) taintKind {
	name, isSel := callNameAndKind(v)
	if !readerWrapper[name] {
		return 0
	}
	var k taintKind
	if isSel {
		k = exprFromRequestBody(v.Fun.(*ast.SelectorExpr).X, tainted, reqs, fields, aliases)
	}
	for _, a := range v.Args {
		k |= exprFromRequestBody(a, tainted, reqs, fields, aliases)
	}
	return k
}

func selectorFromRequestBody(v *ast.SelectorExpr, tainted map[string]taintKind, reqs map[string]bool, fields map[string]taintKind, aliases map[string]string) taintKind {
	if id, ok := v.X.(*ast.Ident); ok && reqs[id.Name] && v.Sel != nil && v.Sel.Name == "Body" {
		return taintBody
	}
	if isOSStdin(v, aliases) {
		return taintFrame
	}
	if v.Sel != nil {
		if k := fields[v.Sel.Name]; k != 0 {
			return k
		}
	}
	return exprFromRequestBody(v.X, tainted, reqs, fields, aliases)
}

func compositeFromRequestBody(v *ast.CompositeLit, tainted map[string]taintKind, reqs map[string]bool, fields map[string]taintKind, aliases map[string]string) taintKind {
	var k taintKind
	for _, elt := range v.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			k |= exprFromRequestBody(kv.Value, tainted, reqs, fields, aliases)
		} else {
			k |= exprFromRequestBody(elt, tainted, reqs, fields, aliases)
		}
	}
	return k
}

// GOFASTR1601: discarded Exec result.

var reIgnoredExec = regexp.MustCompile(`(?:^|[\s;{])_,\s*_\s*=\s*\S+\.Exec(?:Context)?\b`)

func runData(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		file, _ := p.AST(f.Rel)
		out = append(out, ruleIgnoredExec(newLintSource(f.Rel, string(body), p.FileSet(), file))...)
	}
	return out, nil
}

func ruleIgnoredExec(src lintSource) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	flagged := map[int]bool{}
	report := func(lineNo int) {
		if flagged[lineNo] || hasLegacyAnnotation(src.lines, src.comments, lineNo, "best-effort", "ignore the error", "errors here") {
			return
		}
		flagged[lineNo] = true
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleIgnoredExec, File: src.rel, Line: lineNo,
			Message: "both the result and the error of this write are discarded",
			Snippet: strings.TrimSpace(src.lines[lineNo-1]),
		})
	}
	for i, line := range src.lines {
		if reIgnoredExec.MatchString(line) {
			report(i + 1)
		}
	}
	if src.file != nil {
		for _, pos := range bareExecStatements(src.file) {
			if line := src.fset.Position(pos).Line; line >= 1 && line <= len(src.lines) {
				report(line)
			}
		}
	}
	return out
}

func bareExecStatements(file *ast.File) []token.Pos {
	var out []token.Pos
	isExec := func(e ast.Expr) bool {
		_, method, _, ok := selectorCall(e)
		return ok && (method == "Exec" || method == "ExecContext")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ExprStmt:
			if isExec(s.X) {
				out = append(out, s.Pos())
			}
		case *ast.DeferStmt:
			if isExec(s.Call) {
				out = append(out, s.Pos())
			}
		case *ast.GoStmt:
			if isExec(s.Call) {
				out = append(out, s.Pos())
			}
		}
		return true
	})
	return out
}
