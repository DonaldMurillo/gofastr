// Package emitident reports a name formatted into an identifier slot of
// emitted code (a Go declaration, SQL DDL, a CSS string, selector or
// custom property, a route path, a JS or TS declaration or object key)
// with no identifier gate in front of it: a name carrying quotes or
// operators changes what the emitted code does. Validate the name as an
// identifier, or quote it for the target grammar.
package emitident

import (
	"go/ast"
	"go/token"
	"go/types"
	"math"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "emitident",
	Doc:  "forbids fmt.Sprintf/Fprintf/Appendf formats that substitute an ungated name into an identifier slot of emitted code (Go declarations, SQL DDL, CSS string slots, route paths, JS/TS declarations and object keys); validate with an ident check or quote for the grammar",
	Run:  run,
}

var gateNameRe = regexp.MustCompile(`(?i)ident|quote|slug|sanit|safe|escape|type`)

var checkNameRe = regexp.MustCompile(`(?i)ident|quote|safe|validat`)

var treatedFieldRe = regexp.MustCompile(`(?i)quoted|sanit|escap`)

func isCheckCall(pass *analysis.Pass, fun ast.Expr) bool {
	if !checkNameRe.MatchString(astx.CalleeName(fun)) {
		return false
	}
	q := astx.QualifiedCallee(pass, fun)
	return !strings.HasPrefix(q, "strconv.") && !strings.HasPrefix(q, "strings.") && !strings.HasPrefix(q, "fmt.")
}

const maxDepth = 6

var fmtCalls = map[string]int{
	"fmt.Sprintf": 0,
	"fmt.Fprintf": 1,
	"fmt.Appendf": 1,
}

func run(pass *analysis.Pass) (any, error) {
	helperDecls := map[*types.Func]*ast.FuncDecl{}
	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
					helperDecls[fn] = fd
				}
			}
		}
	}

	memo := map[string]bool{}
	for _, f := range pass.Files {
		bound := bodyBindings(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isCheckCall(pass, call.Fun) {
				return true
			}
			for _, a := range call.Args {
				for field := range fieldRoots(pass, a, bound, helperDecls) {
					memo[field] = true
				}
			}
			return true
		})
	}

	paramGate := map[*types.Var]bool{}
	type siteCall struct {
		fn    *types.Func
		args  []ast.Expr
		bound map[types.Object]ast.Expr
	}
	var calls []siteCall
	for _, f := range pass.Files {
		bound := bodyBindings(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, ok := astx.CalleeFunc(pass, call.Fun)
			if !ok {
				return true
			}
			if _, isLocal := helperDecls[fn]; !isLocal {
				return true
			}
			calls = append(calls, siteCall{fn: fn, args: call.Args, bound: bound})
			return true
		})
	}
	for round := 0; round < 8; round++ {
		changed := false
		for _, c := range calls {
			sig, ok := c.fn.Type().(*types.Signature)
			if !ok {
				continue
			}
			params := sig.Params()
			for i := range c.args {
				if i >= params.Len() || paramGate[params.At(i)] {
					continue
				}
				g, fields := resolveArg(pass, c.args[i], c.bound, helperDecls, nil, memo, paramGate, 0)
				if g || allInMemo(fields, memo) {
					allGated := true
					for _, other := range calls {
						if other.fn != c.fn || len(other.args) <= i {
							continue
						}
						og, of := resolveArg(pass, other.args[i], other.bound, helperDecls, nil, memo, paramGate, 0)
						if !(og || allInMemo(of, memo)) {
							allGated = false
							break
						}
					}
					if allGated {
						paramGate[params.At(i)] = true
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	for _, f := range pass.Files {
		checkFile(pass, f, helperDecls, memo, paramGate)
	}
	return nil, nil
}

func checkFile(pass *analysis.Pass, f *ast.File, helperDecls map[*types.Func]*ast.FuncDecl, memo map[string]bool, paramGate map[*types.Var]bool) {
	bound := bodyBindings(pass, f)

	type guard struct {
		obj        types.Object
		st         *ast.IfStmt
		bodyIsFail bool
	}
	var processBody func(body *ast.BlockStmt)
	processBody = func(body *ast.BlockStmt) {
		var ifs []*ast.IfStmt
		var loops []ast.Node
		var emits []*ast.CallExpr
		ast.Inspect(body, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.FuncLit:
				processBody(e.Body)
				return false
			case *ast.IfStmt:
				ifs = append(ifs, e)
			case *ast.ForStmt, *ast.RangeStmt:
				loops = append(loops, e)
			case *ast.CallExpr:
				if _, ok := fmtCalls[astx.QualifiedCallee(pass, e.Fun)]; ok {
					emits = append(emits, e)
				}
			}
			return true
		})
		var guards []guard
		addGuards := func(call *ast.CallExpr, st *ast.IfStmt, bodyIsFail bool) {
			for _, a := range call.Args {
				if id, ok := a.(*ast.Ident); ok {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						guards = append(guards, guard{obj: obj, st: st, bodyIsFail: bodyIsFail})
					}
				}
			}
		}
		for _, st := range ifs {
			if st.Cond != nil {
				collectCondChecks(pass, st.Cond, 0, func(call *ast.CallExpr, neg int) {
					addGuards(call, st, neg%2 == 1)
				})
			}
			if st.Init != nil {
				ast.Inspect(st.Init, func(c ast.Node) bool {
					if call, ok := c.(*ast.CallExpr); ok && isCheckCall(pass, call.Fun) {
						addGuards(call, st, true)
					}
					return true
				})
			}
		}
		for _, emit := range emits {
			guarded := map[types.Object]bool{}
			for _, g := range guards {
				if g.bodyIsFail {
					if g.st.Else != nil && emit.Pos() >= g.st.Else.Pos() && emit.Pos() <= g.st.Else.End() {
						guarded[g.obj] = true
						continue
					}
					if emit.Pos() > g.st.End() {
						if bodyDiverges(pass, g.st.Body) {
							guarded[g.obj] = true
						} else if bodyContinues(g.st.Body) && sameLoopBody(loops, g.st, emit) {
							guarded[g.obj] = true
						}
					}
					continue
				}
				if emit.Pos() >= g.st.Body.Pos() && emit.Pos() <= g.st.Body.End() {
					guarded[g.obj] = true
				}
			}
			checkEmit(pass, emit, bound, helperDecls, guarded, memo, paramGate)
		}
	}
	for _, decl := range f.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
			processBody(fd.Body)
		}
	}
}

func collectCondChecks(pass *analysis.Pass, x ast.Expr, neg int, add func(call *ast.CallExpr, neg int)) {
	switch e := x.(type) {
	case *ast.ParenExpr:
		collectCondChecks(pass, e.X, neg, add)
	case *ast.UnaryExpr:
		n := neg
		if e.Op == token.NOT {
			n++
		}
		collectCondChecks(pass, e.X, n, add)
	case *ast.BinaryExpr:
		collectCondChecks(pass, e.X, neg, add)
		collectCondChecks(pass, e.Y, neg, add)
	}
	if call, ok := x.(*ast.CallExpr); ok && isCheckCall(pass, call.Fun) {
		add(call, neg)
	}
}

func bodyDiverges(pass *analysis.Pass, body *ast.BlockStmt) bool {
	for _, st := range body.List {
		switch s := st.(type) {
		case *ast.ReturnStmt:
			return true
		case *ast.ExprStmt:
			if call, ok := s.X.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
					return true
				}
				if astx.QualifiedCallee(pass, call.Fun) == "os.Exit" {
					return true
				}
			}
		}
	}
	return false
}

func bodyContinues(body *ast.BlockStmt) bool {
	for _, st := range body.List {
		if s, ok := st.(*ast.BranchStmt); ok && s.Tok == token.CONTINUE {
			return true
		}
	}
	return false
}

func sameLoopBody(loops []ast.Node, st *ast.IfStmt, emit *ast.CallExpr) bool {
	var innermost ast.Node
	for _, lp := range loops {
		if st.Pos() >= lp.Pos() && st.End() <= lp.End() {
			if innermost == nil || lp.End()-lp.Pos() < innermost.End()-innermost.Pos() {
				innermost = lp
			}
		}
	}
	if innermost == nil {
		return false
	}
	var body *ast.BlockStmt
	switch l := innermost.(type) {
	case *ast.ForStmt:
		body = l.Body
	case *ast.RangeStmt:
		body = l.Body
	}
	return body != nil && emit.Pos() >= body.Pos() && emit.End() <= body.End()
}

func checkEmit(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, helperDecls map[*types.Func]*ast.FuncDecl, guarded map[types.Object]bool, memo map[string]bool, paramGate map[*types.Var]bool) {
	formatIndex, ok := fmtCalls[astx.QualifiedCallee(pass, call.Fun)]
	if !ok || formatIndex >= len(call.Args) {
		return
	}
	format, ok := astx.StringConstant(pass, call.Args[formatIndex])
	if !ok {
		return
	}
	for _, s := range scanSlots(format, len(call.Args)-formatIndex-1) {
		argIndex := formatIndex + 1 + s.argIndex
		if argIndex >= len(call.Args) {
			break
		}
		if s.quoted {
			continue
		}
		gated, fields := resolveArg(pass, call.Args[argIndex], bound, helperDecls, guarded, memo, paramGate, 0)
		if gated || allInMemo(fields, memo) {
			continue
		}
		pass.Reportf(call.Pos(),
			"fmt format substitutes an ungated value into identifier slot %q of emitted code: a name carrying quotes, operators, or keywords changes what the emitted code does; validate it (isGoIdentifier/token.IsIdentifier) or quote it for that grammar",
			s.text)
		break
	}
}

type slot struct {
	argIndex int
	text     string
	quoted   bool
}

const identChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"

func scanSlots(format string, argCount int) []slot {
	var out []slot
	for d := range astx.FormatDirectives(format, argCount) {
		if d.Invalid || d.Verb != 's' && d.Verb != 'q' {
			continue
		}
		quoted := d.Verb == 'q'
		if text, ok := identSlotText(format, d.Start, quoted); ok {
			out = append(out, slot{argIndex: d.Arg, text: text, quoted: quoted})
		}
	}
	return out
}

func identSlotText(format string, i int, quoted bool) (string, bool) {
	lower := strings.ToLower(format)
	after := i + astx.FormatVerbLen(format, i)

	b := i
	for b > 0 && strings.IndexByte(identChars, format[b-1]) >= 0 {
		b--
	}

	j := after
	for j < len(format) && strings.IndexByte(identChars, format[j]) >= 0 {
		j++
	}
	for j < len(format) && (format[j] == ' ' || format[j] == '\t') {
		j++
	}
	if strings.HasPrefix(format[j:], ":=") {
		return format[b:min(j+2, len(format))], true
	}

	pb := b
	for pb > 0 && (format[pb-1] == ' ' || format[pb-1] == '\t') {
		pb--
	}
	for _, kw := range []string{"func", "type", "var", "const"} {
		kwStart := pb - len(kw)
		if kwStart >= 0 && strings.HasSuffix(lower[:pb], kw) && (kwStart == 0 || !isIdentByte(lower[kwStart-1])) {
			if kwStart == 0 {
				if declFollows(format, after, kw) {
					return kw + " " + format[b:after], true
				}
				continue
			}
			if strings.IndexByte("\n\t{;(:=", lower[kwStart-1]) >= 0 {
				return kw + " " + format[b:after], true
			}
		}
	}

	if !quoted {
		for _, phrase := range []string{
			"alter table ", "add column if not exists ", "add column ",
			"create table if not exists ", "create table ",
			"drop table if exists ", "drop table ",
			"create unique index ", "create index ", "drop index ",
			"create view ", "create trigger ",
			"insert or replace into ", "insert into ", "delete from ",
			"pragma table_info(",
		} {
			if slotAfterPhrase(lower, i, phrase) {
				return phrase + "%s", true
			}
		}
	}

	if !quoted && strings.Count(lower[:i], "'")%2 == 1 {
		q := strings.LastIndexByte(lower[:i], '\'')
		if q > 0 && cssStringOpen(lower[:q]) {
			return "'%s'", true
		}
	}

	if !quoted {
		if b > 0 && format[b-1] == '.' && (b == 1 || strings.IndexByte(" \t\n{\"'(:,", format[b-2]) >= 0) {
			j := after
			for j < len(format) && isIdentByte(format[j]) {
				j++
			}
			for j < len(format) && (format[j] == ' ' || format[j] == '\t') {
				j++
			}
			if j < len(format) && format[j] == '{' {
				return ".%s {", true
			}
		}
		if b >= 2 && format[b-1] == '-' && format[b-2] == '-' &&
			(b == 2 || strings.IndexByte(" \t\n{;\"(", format[b-3]) >= 0) {
			j := after
			for j < len(format) && isIdentByte(format[j]) {
				j++
			}
			if j < len(format) && format[j] == ':' {
				e := j + 1
				for e < len(format) && format[e] != '\n' {
					e++
				}
				if strings.LastIndexByte(format[j+1:e], ';') >= 0 {
					return "--%s:", true
				}
			}
		}
	}

	if !quoted && strings.Contains(lower, "/__gofastr/widget/") {
		return "/__gofastr/widget/%s", true
	}
	if !quoted && b == i {
		if q := strings.LastIndexByte(format[:i], '"'); q >= 0 && format[q+1] == '/' {
			if frag := format[q:i]; !strings.ContainsAny(frag, "?#") {
				return frag + "%s", true
			}
		}
	}

	if !quoted {
		if text, ok := jsIdentSlotText(format, i); ok {
			return text, true
		}
	}
	return "", false
}

var jsModifiers = map[string]bool{
	"export": true, "declare": true, "default": true, "async": true,
	"abstract": true, "public": true, "private": true, "protected": true,
	"static": true,
}

func jsIdentSlotText(format string, i int) (string, bool) {
	lower := strings.ToLower(format)
	w := strings.LastIndexByte(format[:i], '\n') + 1
	for w < i && (format[w] == ' ' || format[w] == '\t') {
		w++
	}

	mw := w
	var mods []string
	for {
		e := mw
		for e < len(format) && isIdentByte(format[e]) {
			e++
		}
		word := lower[mw:e]
		if !jsModifiers[word] {
			break
		}
		mods = append(mods, word)
		mw = e
		for mw < len(format) && (format[mw] == ' ' || format[mw] == '\t') {
			mw++
		}
	}
	if kw := jsKeywordAt(lower, mw); kw != "" {
		b := i
		for b > 0 && isIdentByte(format[b-1]) {
			b--
		}
		if end := mw + len(kw); end <= b && onlyBlank(format[end:b]) {
			if r := i + astx.FormatVerbLen(format, i); r < len(format) {
				r = skipIdent(format, r)
				if jsDeclEvidence(format, r, kw) {
					spelling := strings.Join(append(mods, kw), " ") + " %s"
					if kw == "readonly" {
						spelling += ":"
					}
					if kw == "function" {
						spelling += "("
					}
					return spelling, true
				}
			}
		}
	}

	k, sawVerb := w, false
	for k < len(format) {
		if k == i {
			sawVerb = true
			k += astx.FormatVerbLen(format, i)
			continue
		}
		if isIdentByte(format[k]) {
			k++
			continue
		}
		if format[k] == '%' {
			if l := astx.FormatVerbLen(format, k); l > 0 {
				k += l
				continue
			}
		}
		break
	}
	if !sawVerb {
		return "", false
	}
	if k < len(format) && format[k] == '?' {
		k++
	}
	if k >= len(format) || format[k] != ':' {
		return "", false
	}
	e := k
	for e < len(format) && format[e] != '\n' {
		e++
	}
	for e > k && (format[e-1] == ' ' || format[e-1] == '\t' || format[e-1] == '\r') {
		e--
	}
	if e > k && (format[e-1] == ';' || format[e-1] == ',') {
		return "%s:", true
	}
	return "", false
}

func jsKeywordAt(lower string, w int) string {
	for _, kw := range []string{"function", "interface", "readonly", "const", "class", "let", "type"} {
		if strings.HasPrefix(lower[w:], kw) {
			if n := w + len(kw); n >= len(lower) || !isIdentByte(lower[n]) {
				return kw
			}
		}
	}
	return ""
}

func jsDeclEvidence(format string, r int, kw string) bool {
	s := r
	for s < len(format) && (format[s] == ' ' || format[s] == '\t') {
		s++
	}
	if s >= len(format) {
		return false
	}
	switch kw {
	case "const", "let", "readonly":
		return format[s] == '=' || format[s] == ':' || (kw == "readonly" && format[s] == '?')
	case "function":
		if format[s] != '(' {
			return false
		}
		return strings.IndexByte(format[s:], '{') >= 0 || strings.IndexByte(format[s:], '\n') >= 0
	case "class", "interface":
		if format[s] == '{' {
			return true
		}
		if strings.HasPrefix(format[s:], "extends") && (s+7 >= len(format) || !isIdentByte(format[s+7])) {
			s += 7
			for s < len(format) && (format[s] == ' ' || format[s] == '\t') {
				s++
			}
			for s < len(format) && (isIdentByte(format[s]) || format[s] == '.') {
				s++
			}
			for s < len(format) && (format[s] == ' ' || format[s] == '\t') {
				s++
			}
			return s < len(format) && format[s] == '{'
		}
		return false
	case "type":
		if format[s] == '<' {
			d := s + 1
			for d < len(format) && format[d] != '>' && (isIdentByte(format[d]) || strings.IndexByte(", \t", format[d]) >= 0) {
				d++
			}
			if d < len(format) && format[d] == '>' {
				s = d + 1
				for s < len(format) && (format[s] == ' ' || format[s] == '\t') {
					s++
				}
			}
		}
		return s < len(format) && format[s] == '='
	}
	return false
}

func skipIdent(s string, i int) int {
	for i < len(s) && isIdentByte(s[i]) {
		i++
	}
	return i
}

func onlyBlank(s string) bool {
	for i := range s {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func declFollows(format string, after int, kw string) bool {
	rest := format[after:]
	spaces := 0
	for spaces < len(rest) && (rest[spaces] == ' ' || rest[spaces] == '\t') {
		spaces++
	}
	rest = rest[spaces:]
	switch kw {
	case "func":
		for len(rest) > 0 && isIdentByte(rest[0]) {
			rest = rest[1:]
		}
		return strings.HasPrefix(rest, "(") &&
			(strings.IndexByte(rest, '{') >= 0 || strings.IndexByte(rest, '\n') >= 0)
	case "type", "var", "const":
		typeKw := func(r string) bool {
			for _, t := range []string{"struct", "interface", "map", "func", "chan"} {
				if strings.HasPrefix(r, t) && (len(r) == len(t) || !isIdentByte(r[len(t)])) {
					return true
				}
			}
			return false
		}
		if typeKw(rest) {
			return true
		}
		for len(rest) > 0 && isIdentByte(rest[0]) {
			rest = rest[1:]
		}
		for len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
			rest = rest[1:]
		}
		if typeKw(rest) {
			return true
		}
		if kw == "const" {
			return strings.HasPrefix(rest, "=")
		}
		return strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "[") ||
			strings.HasPrefix(rest, "*") || (kw == "var" && strings.HasPrefix(rest, ":="))
	}
	return false
}

func cssStringOpen(before string) bool {
	j := len(before)
	for j > 0 && (before[j-1] == ' ' || before[j-1] == '\t') {
		j--
	}
	if j == 0 {
		return false
	}
	switch before[j-1] {
	case '(':
		return true
	case ':':
		n := 0
		for j--; j > 0 && isPropByte(before[j-1]); j-- {
			n++
		}
		return n > 0
	}
	return false
}

func isPropByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
}

func slotAfterPhrase(lower string, i int, phrase string) bool {
	start := 0
	for {
		p := strings.Index(lower[start:], phrase)
		if p < 0 {
			return false
		}
		p += start
		end := p + len(phrase)
		if end > i {
			return false
		}
		if gapOK(lower[end:i]) {
			return true
		}
		start = p + 1
	}
}

func gapOK(s string) bool {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	for ; i < len(s); i++ {
		if !isIdentByte(s[i]) {
			return false
		}
	}
	return true
}

func isIdentByte(c byte) bool { return strings.IndexByte(identChars, c) >= 0 }

func resolveArg(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, helperDecls map[*types.Func]*ast.FuncDecl, guarded map[types.Object]bool, memo map[string]bool, paramGate map[*types.Var]bool, depth int) (gated bool, fields map[string]bool) {
	fields = map[string]bool{}
	if depth > maxDepth {
		return false, fields
	}
	collect := func(sub map[string]bool) {
		for f := range sub {
			fields[f] = true
		}
	}
	switch e := x.(type) {
	case *ast.ParenExpr:
		return resolveArg(pass, e.X, bound, helperDecls, guarded, memo, paramGate, depth+1)
	case *ast.BasicLit:
		return true, fields
	case *ast.Ident:
		if tv, ok := pass.TypesInfo.Types[e]; ok && tv.Value != nil {
			return true, fields
		}
		obj := pass.TypesInfo.ObjectOf(e)
		if obj == nil {
			return false, fields
		}
		if guarded[obj] {
			return true, fields
		}
		if v, ok := obj.(*types.Var); ok && paramGate[v] {
			return true, fields
		}
		if src, ok := bound[obj]; ok {
			return resolveArg(pass, src, bound, helperDecls, guarded, memo, paramGate, depth+1)
		}
		return false, fields
	case *ast.SelectorExpr:
		_, sub := resolveArg(pass, e.X, bound, helperDecls, guarded, memo, paramGate, depth+1)
		collect(sub)
		fields[fieldKey(pass, e)] = true
		if treatedFieldRe.MatchString(e.Sel.Name) {
			return true, fields
		}
		if literalField(pass, e, bound, helperDecls, depth) {
			return true, fields
		}
		return false, fields
	case *ast.IndexExpr:
		return resolveArg(pass, e.X, bound, helperDecls, guarded, memo, paramGate, depth+1)
	case *ast.UnaryExpr:
		return resolveArg(pass, e.X, bound, helperDecls, guarded, memo, paramGate, depth+1)
	case *ast.CallExpr:
		q := astx.QualifiedCallee(pass, e.Fun)
		last := astx.CalleeName(e.Fun)
		if last != "" && gateNameRe.MatchString(last) {
			return true, fields
		}
		if q == "fmt.Sprintf" && len(e.Args) > 0 {
			if f, ok := astx.StringConstant(pass, e.Args[0]); ok && numericOnlyVerbs(f) {
				return true, fields
			}
		}
		if strings.HasPrefix(q, "strconv.") {
			return true, fields
		}
		if strings.HasPrefix(q, "strings.") {
			if quoteEscape(pass, q, e) {
				return true, fields
			}
			allGated := true
			for _, a := range e.Args {
				if isFuncTyped(pass, a) {
					if n := astx.CalleeName(a); n != "" && gateNameRe.MatchString(n) {
						return true, fields
					}
					continue
				}
				if !isStringShaped(pass, a) {
					continue
				}
				g, sub := resolveArg(pass, a, bound, helperDecls, guarded, memo, paramGate, depth+1)
				collect(sub)
				if !g && (len(sub) == 0 || !allInMemo(sub, memo)) {
					allGated = false
				}
			}
			return allGated, fields
		}
		if fn, ok := astx.CalleeFunc(pass, e.Fun); ok {
			if decl, ok := helperDecls[fn]; ok && decl.Body != nil {
				for _, a := range e.Args {
					_, sub := resolveArg(pass, a, bound, helperDecls, guarded, memo, paramGate, depth+1)
					collect(sub)
				}
				ast.Inspect(decl.Body, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if !isPkgIdent(pass, sel.X) {
							fields[fieldKey(pass, sel)] = true
						}
					}
					return true
				})
				return helperReturnsGated(pass, decl, bound, helperDecls, guarded, memo, paramGate, depth), fields
			}
		}
		for _, a := range e.Args {
			_, sub := resolveArg(pass, a, bound, helperDecls, guarded, memo, paramGate, depth+1)
			collect(sub)
		}
		return false, fields
	case *ast.BinaryExpr:
		allGated := true
		for _, op := range []ast.Expr{e.X, e.Y} {
			g, sub := resolveArg(pass, op, bound, helperDecls, guarded, memo, paramGate, depth+1)
			collect(sub)
			if !g && (len(sub) == 0 || !allInMemo(sub, memo)) {
				allGated = false
			}
		}
		return allGated, fields
	case *ast.CompositeLit:
		allGated := len(e.Elts) > 0
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			g, sub := resolveArg(pass, elt, bound, helperDecls, guarded, memo, paramGate, depth+1)
			collect(sub)
			if !g && (len(sub) == 0 || !allInMemo(sub, memo)) {
				allGated = false
			}
		}
		if allGated {
			return true, fields
		}
		return false, fields
	}
	return false, fields
}

func isFuncTyped(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func quoteEscape(pass *analysis.Pass, q string, call *ast.CallExpr) bool {
	if (q != "strings.ReplaceAll" && q != "strings.Replace") || len(call.Args) < 2 {
		return false
	}
	old, ok := astx.StringConstant(pass, call.Args[1])
	return ok && (old == "'" || old == `"` || old == "`" || old == `\`)
}

func isStringShaped(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0 || u.Kind() == types.Int32 || u.Kind() == types.UntypedRune
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok {
			return b.Info()&types.IsString != 0 || b.Kind() == types.Byte
		}
	}
	return false
}

func numericOnlyVerbs(format string) bool {
	saw := false
	for d := range astx.FormatDirectives(format, math.MaxInt) {
		if d.Verb == '%' || d.Verb == 0 {
			continue
		}
		if d.Invalid || d.Star {
			return false
		}
		switch d.Verb {
		case 'd', 'b', 'o', 'x', 'X', 'c', 'U', 'e', 'E', 'f', 'F', 'g', 'G':
			saw = true
		default:
			return false
		}
	}
	return saw
}

func helperReturnsGated(pass *analysis.Pass, decl *ast.FuncDecl, bound map[types.Object]ast.Expr, helperDecls map[*types.Func]*ast.FuncDecl, guarded map[types.Object]bool, memo map[string]bool, paramGate map[*types.Var]bool, depth int) bool {
	hb := bodyBindings(pass, decl)
	gated := true
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok {
			for _, r := range ret.Results {
				g, sub := resolveArg(pass, r, hb, helperDecls, guarded, memo, paramGate, depth+1)
				if !g && (len(sub) == 0 || !allInMemo(sub, memo)) {
					gated = false
				}
			}
		}
		return true
	})
	return gated
}

func literalField(pass *analysis.Pass, x *ast.SelectorExpr, bound map[types.Object]ast.Expr, helperDecls map[*types.Func]*ast.FuncDecl, depth int) bool {
	if depth > maxDepth {
		return false
	}
	base := x.X
	for i := 0; i < maxDepth; i++ {
		switch b := base.(type) {
		case *ast.ParenExpr:
			base = b.X
			continue
		case *ast.Ident:
			obj := pass.TypesInfo.ObjectOf(b)
			if obj == nil {
				return false
			}
			src, ok := bound[obj]
			if !ok {
				return false
			}
			base = src
			continue
		case *ast.CompositeLit:
			for _, elt := range b.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == x.Sel.Name {
					if _, isLit := kv.Value.(*ast.BasicLit); isLit {
						return true
					}
					return false
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

func allInMemo(fields map[string]bool, memo map[string]bool) bool {
	if len(fields) == 0 {
		return false
	}
	for f := range fields {
		if !memo[f] {
			return false
		}
	}
	return true
}

func fieldKey(pass *analysis.Pass, sel *ast.SelectorExpr) string {
	t := pass.TypesInfo.TypeOf(sel.X)
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Obj().Name() + "." + sel.Sel.Name
	}
	return sel.Sel.Name
}

func fieldRoots(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, helperDecls map[*types.Func]*ast.FuncDecl) map[string]bool {
	_, fields := resolveArg(pass, x, bound, helperDecls, nil, map[string]bool{}, nil, 0)
	return fields
}

func bodyBindings(pass *analysis.Pass, root ast.Node) map[types.Object]ast.Expr {
	bound := map[types.Object]ast.Expr{}
	for n := range ast.Preorder(root) {
		astx.RecordLocalBindings(pass, n, bound)
		if rng, ok := n.(*ast.RangeStmt); ok {
			if id, ok := rng.Value.(*ast.Ident); ok && id.Name != "_" {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					bound[obj] = rng.X
				}
			}
		}
	}
	return bound
}

func isPkgIdent(pass *analysis.Pass, x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	_, ok = pass.TypesInfo.Uses[id].(*types.PkgName)
	return ok
}
