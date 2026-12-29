package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "routing",
		Doc:  "Discovers registered routes and checks pattern syntax, duplicates, and test coverage.",
		Rules: []string{
			contracts.RuleDuplicateRoute,
			contracts.RuleColonPathParam,
			contracts.RuleUntestedRoute,
			contracts.RuleStateAsRoute,
			contracts.RuleNonUppercaseVerb,
			contracts.RulePrefixSegmentBoundary,
		},
		Run: runRouting,
	})
}

var (
	canonicalMethods = map[string]bool{
		"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true,
		"DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true,
	}
	reColonParam  = regexp.MustCompile(`/:([A-Za-z_][A-Za-z0-9_]*)`)
	stateSegments = map[string]bool{
		"page": true, "sort": true, "sortby": true, "orderby": true, "filter": true,
		"tab": true, "perpage": true, "pagesize": true, "offset": true,
	}
)

func runRouting(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out := checkPrefixBoundary(p)
	table := Routes(p)
	if !table.Registered {
		return out, nil
	}
	out = append(out, checkMethodCase(p, table)...)
	out = append(out, checkColonParams(p, table)...)
	out = append(out, checkDuplicates(p, table)...)
	out = append(out, checkStateRoutes(p, table)...)
	out = append(out, checkUntested(p, table)...)
	return out, nil
}

func checkMethodCase(p *contracts.Pass, table *RouteTable) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if r.Screen || r.Method == "" || canonicalMethods[r.Method] {
			continue
		}
		upper := strings.ToUpper(r.Method)
		if !canonicalMethods[upper] {
			d := diag(p, contracts.RuleNonUppercaseVerb, r.File, r.Pos,
				fmt.Sprintf("route %s %s uses an unrecognised HTTP method", r.Method, r.Pattern))
			d.Evidence = map[string]string{"method": r.Method, "pattern": r.Pattern}
			out = append(out, d)
			continue
		}
		d := diag(p, contracts.RuleNonUppercaseVerb, r.File, r.Pos,
			fmt.Sprintf("route %q %s registers under a non-uppercase method: every real %s request will get 405", r.Method, r.Pattern, upper))
		d.Suggestion = fmt.Sprintf("change %q to %q", r.Method, upper)
		d.Evidence = map[string]string{"method": r.Method, "want": upper, "pattern": r.Pattern}
		d.Fix = replaceLiteralFix(p, r.File, r.Line, r.Method, upper, fmt.Sprintf("uppercase the method to %q", upper))
		out = append(out, d)
	}
	return out
}

func checkColonParams(p *contracts.Pass, table *RouteTable) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if r.Screen {
			continue
		}
		matches := reColonParam.FindAllStringSubmatch(r.RawPattern, -1)
		if len(matches) == 0 {
			continue
		}
		names := make([]string, 0, len(matches))
		braced := r.RawPattern
		for _, m := range matches {
			names = append(names, m[1])
			braced = strings.Replace(braced, "/:"+m[1], "/{"+m[1]+"}", 1)
		}
		d := diag(p, contracts.RuleColonPathParam, r.File, r.Pos, fmt.Sprintf(
			"route %s %s uses `:%s`: ServeMux matches that literally, so requests to a real value 404",
			r.Method, r.RawPattern, names[0]))
		d.Suggestion = fmt.Sprintf("write %q, and read the value with r.PathValue(%q)", braced, names[0])
		d.Evidence = map[string]string{"pattern": r.RawPattern, "want": braced, "params": strings.Join(names, ",")}
		out = append(out, d)
	}
	return out
}

func checkDuplicates(p *contracts.Pass, table *RouteTable) []contracts.Diagnostic {
	type site struct {
		file string
		line int
	}
	type routeKey struct{ pkg, method, pattern string }
	seen := map[routeKey][]site{}
	var order []routeKey
	byKey := map[routeKey]Route{}
	for _, r := range table.Routes {
		if r.Pattern == "" || strings.Contains(r.Pattern, "{$}") {
			continue
		}
		key := routeKey{r.Package, r.Method, r.Pattern}
		if _, ok := seen[key]; !ok {
			order = append(order, key)
			byKey[key] = r
		}
		seen[key] = append(seen[key], site{r.File, r.Line})
	}
	var out []contracts.Diagnostic
	for _, key := range order {
		sites := seen[key]
		if len(sites) < 2 {
			continue
		}
		first := byKey[key]
		others := make([]string, 0, len(sites)-1)
		for _, s := range sites[1:] {
			others = append(others, fmt.Sprintf("%s:%d", s.file, s.line))
		}
		route := first.Method + " " + first.Pattern
		d := diag(p, contracts.RuleDuplicateRoute, first.File, first.Pos,
			fmt.Sprintf("%s is registered %d times: also at %s", route, len(sites), strings.Join(others, ", ")))
		d.Evidence = map[string]string{"route": route, "sites": strings.Join(others, ",")}
		out = append(out, d)
	}
	return out
}

func checkStateRoutes(p *contracts.Pass, table *RouteTable) []contracts.Diagnostic {
	if !rendersUI(p) {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if seg, ok := firstStateSegment(r.Pattern); ok {
			d := diag(p, contracts.RuleStateAsRoute, r.File, r.Pos, fmt.Sprintf(
				"route %s %s puts %q in the path: that is in-page state, not navigation", r.Method, r.Pattern, seg))
			d.Evidence = map[string]string{"pattern": r.Pattern, "segment": seg}
			out = append(out, d)
		}
	}
	return out
}

func firstStateSegment(pattern string) (string, bool) {
	repl := strings.NewReplacer("-", "", "_", "")
	for seg := range strings.SplitSeq(strings.Trim(pattern, "/"), "/") {
		if strings.HasPrefix(seg, "{") {
			continue
		}
		if stateSegments[repl.Replace(strings.ToLower(strings.Trim(seg, "{}.")))] {
			return seg, true
		}
	}
	return "", false
}

func checkUntested(p *contracts.Pass, table *RouteTable) []contracts.Diagnostic {
	literals := testStringLiterals(p)
	if len(literals) == 0 {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if routeMentioned(r.Pattern, literals) {
			p.RecordCovered(contracts.RuleUntestedRoute, r.Method+" "+r.Pattern)
			continue
		}
		d := diag(p, contracts.RuleUntestedRoute, r.File, r.Pos, fmt.Sprintf("no test file mentions %s for %s", r.Pattern, r.Method))
		d.Suggestion = fmt.Sprintf("add a test that requests %s %s: framework.TestHarness(t, app) gives you an in-process client", r.Method, r.Pattern)
		d.Evidence = map[string]string{"pattern": r.Pattern, "method": r.Method}
		out = append(out, d)
	}
	return out
}

const testLiteralsKey = "analyzers.testliterals"

func testStringLiterals(p *contracts.Pass) []string {
	return memoVal(p, testLiteralsKey, func() []string {
		seen := map[string]bool{}
		for _, f := range p.TestFiles() {
			if file, ok := p.AST(f.Rel); ok {
				collectSlashStrings(file, seen)
			}
		}
		return sortedKeys(seen)
	})
}

func collectSlashStrings(file *ast.File, seen map[string]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		if expr, ok := n.(ast.Expr); ok {
			if s, litOK := stringLit(expr); litOK && strings.Contains(s, "/") {
				seen[s] = true
			}
		}
		return true
	})
}

func routeMentioned(pattern string, literals []string) bool {
	prefix := pattern
	if i := strings.IndexAny(pattern, "{:"); i >= 0 {
		prefix = pattern[:i]
	}
	prefix = strings.TrimSuffix(prefix, "/")
	for _, l := range literals {
		if prefix == "" {
			if l == "/" || strings.HasPrefix(l, "/?") {
				return true
			}
		} else if l == prefix || strings.Contains(l, prefix+"/") || strings.Contains(l, prefix+"?") || strings.HasSuffix(l, prefix) {
			return true
		}
	}
	return false
}

func replaceLiteralFix(p *contracts.Pass, rel string, line int, oldText, newText, description string) *contracts.SuggestedFix {
	body, ok := p.Source(rel)
	if !ok || line < 1 {
		return nil
	}
	lines := strings.Split(string(body), "\n")
	if line > len(lines) {
		return nil
	}
	offset := 0
	for i := 0; i < line-1; i++ {
		offset += len(lines[i]) + 1
	}
	target := `"` + oldText + `"`
	idx := strings.Index(lines[line-1], target)
	if idx < 0 || strings.Count(lines[line-1], target) != 1 {
		return nil
	}
	start := offset + idx
	return &contracts.SuggestedFix{
		Description: description,
		Edits:       []contracts.TextEdit{{File: rel, Start: start, End: start + len(target), Old: target, New: `"` + newText + `"`}},
	}
}

func checkPrefixBoundary(p *contracts.Pass) []contracts.Diagnostic {
	pkgLits := collectPkgConstLits(p)
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			out = append(out, checkFilePrefixBoundary(p, f.Rel, file, pkgLits[path.Dir(f.Rel)])...)
		}
	}
	return out
}

func collectPkgConstLits(p *contracts.Pass) map[string]map[string]string {
	pkgLits := map[string]map[string]string{}
	conflicted := map[string]map[string]bool{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		dir := path.Dir(f.Rel)
		if pkgLits[dir] == nil {
			pkgLits[dir], conflicted[dir] = map[string]string{}, map[string]bool{}
		}
		mergePkgLits(pkgLits[dir], conflicted[dir], fileScopedLits(file))
	}
	return pkgLits
}

func mergePkgLits(dst map[string]string, conflicted map[string]bool, src map[string]string) {
	for name, val := range src {
		if conflicted[name] {
			continue // a third declaration cannot resurrect the name
		}
		if old, ok := dst[name]; ok && old != val {
			conflicted[name] = true
			delete(dst, name)
			continue
		}
		dst[name] = val
	}
}

func checkFilePrefixBoundary(p *contracts.Pass, rel string, file *ast.File, fileLits map[string]string) []contracts.Diagnostic {
	aliases := importAliases(file)
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		localLits := bodyScopedLits(fn, aliases)
		ast.Inspect(fn.body, func(n ast.Node) bool {
			call, ok := qualifiedCall(n, aliases, "strings", "HasPrefix")
			if !ok || len(call.Args) != 2 || !pathishExpr(call.Args[0]) ||
				!unboundedPrefix(call.Args[1], call.Args[0], localLits, fileLits, aliases) {
				return true
			}
			hay, needle := exprText(call.Args[0]), exprText(call.Args[1])
			d := diag(p, contracts.RulePrefixSegmentBoundary, rel, call.Pos(),
				fmt.Sprintf("HasPrefix(%s, %s) matches without a segment boundary: the prefix also matches longer siblings (\"cmd\" matches \"cmdline\") — compare equality or HasPrefix(%s, %s+\"/\")",
					hay, needle, hay, needle))
			d.Evidence = map[string]string{"haystack": hay, "prefix": needle}
			out = append(out, d)
			return true
		})
	}
	return out
}

func unboundedPrefix(e ast.Expr, haystack ast.Expr, local localLits, fileLits map[string]string, aliases map[string]string) bool {
	strong := strongPathExpr(haystack)
	switch v := e.(type) {
	case *ast.BasicLit:
		val, ok := stringLit(v)
		return ok && segmentPrefixCandidate(val, strong)
	case *ast.Ident:
		if val, ok := resolveLit(v.Name, local, fileLits); ok {
			return segmentPrefixCandidate(val, strong)
		}
		return true
	case *ast.BinaryExpr:
		return unboundedAddPrefix(v, local, fileLits, aliases)
	}
	return true
}

func unboundedAddPrefix(v *ast.BinaryExpr, local localLits, fileLits map[string]string, aliases map[string]string) bool {
	if v.Op != token.ADD {
		return true // arithmetic a prefix is not; treat as dynamic
	}
	chain := v
	for inner, ok := chain.Y.(*ast.BinaryExpr); ok; inner, ok = chain.Y.(*ast.BinaryExpr) {
		chain = inner
	}
	switch last := chain.Y.(type) {
	case *ast.BasicLit:
		if val, ok := stringLit(last); ok {
			return !strings.HasSuffix(val, "/")
		}
	case *ast.Ident:
		if val, ok := resolveLit(last.Name, local, fileLits); ok {
			return !strings.HasSuffix(val, "/")
		}
		if local.seps[last.Name] {
			return false // root+sep, sep := string(filepath.Separator)
		}
	case *ast.CallExpr:
		if separatorExpr(last, aliases) {
			return false // base+string(os.PathSeparator)
		}
	}
	return true
}

func separatorExpr(e ast.Expr, aliases map[string]string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	if fun, ok := call.Fun.(*ast.Ident); !ok || fun.Name != "string" {
		return false
	}
	sel, ok := call.Args[0].(*ast.SelectorExpr)
	if !ok || sel.Sel == nil {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return aliases[pkg.Name] == "os" && sel.Sel.Name == "PathSeparator" ||
		aliases[pkg.Name] == "path/filepath" && sel.Sel.Name == "Separator"
}

func resolveLit(name string, local localLits, fileLits map[string]string) (string, bool) {
	if local.dyn[name] {
		return "", false
	}
	if val, ok := local.vals[name]; ok {
		return val, true
	}
	val, ok := fileLits[name]
	return val, ok
}

func segmentPrefixCandidate(val string, strongHaystack bool) bool {
	if val == "" || strings.HasSuffix(val, "/") || strings.HasSuffix(val, ":") {
		return false
	}
	return strings.Contains(val, "/") || strongHaystack
}

func fileScopedLits(file *ast.File) map[string]string {
	lits := map[string]string{}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == 1 && len(vs.Names) == 1 {
				if val, ok := basicStringLit(vs.Values[0]); ok {
					lits[vs.Names[0].Name] = val
				}
			}
		}
	}
	return lits
}

func basicStringLit(e ast.Expr) (string, bool) {
	if lit, ok := e.(*ast.BasicLit); ok {
		return stringLit(lit)
	}
	return "", false
}

type localLits struct {
	vals map[string]string
	dyn  map[string]bool
	seps map[string]bool
}

type localLitTracker struct {
	res      localLits
	aliases  map[string]string
	isParam  map[string]bool
	sepEvery map[string]bool
	sepNever map[string]bool
}

func (t *localLitTracker) set(name, val string, literal bool) {
	if t.res.dyn[name] {
		return
	}
	if !literal || t.res.vals[name] != "" && t.res.vals[name] != val {
		t.res.dyn[name] = true
		delete(t.res.vals, name)
		return
	}
	t.res.vals[name] = val
}

func (t *localLitTracker) setSep(name string, rhs ast.Expr) {
	if t.isParam[name] {
		return
	}
	if rhs == nil || !separatorExpr(rhs, t.aliases) {
		t.sepNever[name] = true
		delete(t.sepEvery, name)
		return
	}
	if !t.sepNever[name] {
		t.sepEvery[name] = true
	}
}

func (t *localLitTracker) recordGenDecl(v *ast.GenDecl) {
	if v.Tok != token.CONST && v.Tok != token.VAR {
		return
	}
	for _, spec := range v.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		oneToOne := len(vs.Values) == 1 && len(vs.Names) == 1
		var val string
		var rhs ast.Expr
		literal := false
		if oneToOne {
			rhs = vs.Values[0]
			val, literal = basicStringLit(rhs)
		}
		for _, name := range vs.Names {
			t.set(name.Name, val, literal)
			t.setSep(name.Name, rhs)
		}
	}
}

func (t *localLitTracker) recordAssign(v *ast.AssignStmt) {
	oneToOne := len(v.Rhs) == 1 && len(v.Lhs) == 1
	var val string
	var rhs ast.Expr
	literal := false
	if oneToOne {
		rhs = v.Rhs[0]
		val, literal = basicStringLit(rhs)
	}
	for _, lhs := range v.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			t.set(id.Name, val, literal)
			t.setSep(id.Name, rhs)
		}
	}
}

func bodyScopedLits(fn *funcScope, aliases map[string]string) localLits {
	t := &localLitTracker{
		res:      localLits{vals: map[string]string{}, dyn: map[string]bool{}, seps: map[string]bool{}},
		aliases:  aliases,
		isParam:  map[string]bool{},
		sepEvery: map[string]bool{},
		sepNever: map[string]bool{},
	}
	if ft := funcTypeOf(fn.node); ft != nil {
		eachParam(ft.Params, func(_ int, name string, _ ast.Expr) {
			t.res.dyn[name], t.isParam[name] = true, true
		})
	}
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.GenDecl:
			t.recordGenDecl(v)
		case *ast.AssignStmt:
			t.recordAssign(v)
		}
		return true
	})
	for name := range t.sepEvery {
		t.res.seps[name] = true
	}
	return t.res
}

var rePathishName = regexp.MustCompile(`(?i)path|route|url|uri|dir`)

func pathishExpr(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			found = found || v.Name == "rel" || rePathishName.MatchString(v.Name)
		case *ast.SelectorExpr:
			found = found || (v.Sel != nil && v.Sel.Name == "URL")
		}
		return !found
	})
	return found
}

func strongPathExpr(e ast.Expr) bool {
	if e == nil {
		return false
	}
	if call, ok := e.(*ast.CallExpr); ok {
		return strongPathArgs(call.Args)
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if c, ok := n.(*ast.CallExpr); ok {
			found = strongPathArgs(c.Args)
			return false
		}
		if id, ok := n.(*ast.Ident); ok && (id.Name == "rel" || rePathishName.MatchString(id.Name)) {
			found = true
			return false
		}
		return true
	})
	return found
}

func strongPathArgs(args []ast.Expr) bool {
	for _, a := range args {
		if strongPathExpr(a) {
			return true
		}
	}
	return false
}
