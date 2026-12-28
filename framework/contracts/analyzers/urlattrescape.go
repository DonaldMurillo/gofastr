package analyzers

import (
	"go/ast"
	"go/token"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// GOFASTR1412: render.Escape/html.EscapeString feeding a URL attribute.

type urlAttrChecker struct {
	p       *contracts.Pass
	rel     string
	aliases map[string]string
	cleaned map[string]bool
	rooted  map[string]bool
	guarded map[string]bool
	escaped map[string]*ast.CallExpr
	out     []contracts.Diagnostic
}

func ruleURLAttrEscape(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	aliases := importAliases(file)
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		c := &urlAttrChecker{
			p: p, rel: rel, aliases: aliases,
			cleaned: cleanedIdents(fn.body),
			rooted:  rootedIdents(fn.body),
			guarded: guardedExprs(fn.body),
			escaped: escapedIdents(fn.body, aliases),
		}
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.BinaryExpr:
				c.checkConcat(v)
			case *ast.CallExpr:
				c.checkFmtCall(v)
			}
			return true
		})
		out = append(out, c.out...)
	}
	return out
}

func (c *urlAttrChecker) credited(e ast.Expr) bool {
	if isCleanedValue(e, c.cleaned) || c.guarded[exprText(e)] {
		return true
	}
	if id, ok := e.(*ast.Ident); ok && c.rooted[id.Name] {
		return true
	}
	if src, ok := literalReplace(e); ok {
		return c.credited(src)
	}
	return false
}

// slotValue resolves a slot operand to the escape call behind it, directly or through a local.
func (c *urlAttrChecker) slotValue(e ast.Expr) (*ast.CallExpr, bool) {
	if esc, ok := escapeCallExpr(e, c.aliases); ok {
		return esc, true
	}
	if id, ok := e.(*ast.Ident); ok {
		esc, ok := c.escaped[id.Name]
		return esc, ok
	}
	return nil, false
}

func (c *urlAttrChecker) report(e ast.Expr) {
	if esc, ok := c.slotValue(e); ok && !c.credited(esc.Args[0]) {
		c.out = append(c.out, diag(c.p, contracts.RuleURLAttrEscape, c.rel, e.Pos(),
			"render.Escape/html.EscapeString is HTML escaping and scheme-blind: javascript:, vbscript:, data:, and protocol-relative URLs survive it verbatim and this slot makes them live — run the value through core/urlsafe.Clean/CleanAnchor (the scheme allow-list menu.go's Href branch and html.setURLAttr already apply) and escape the cleaned result"))
	}
}

func (c *urlAttrChecker) checkConcat(v *ast.BinaryExpr) {
	operands := flattenConcat(v)
	for i := range len(operands) - 1 {
		lit, ok := operandLiteral(operands[i])
		if !ok || !isURLSlotSuffix(lit) {
			continue
		}
		next := operands[i+1]
		if _, ok := c.slotValue(next); !ok && i+2 < len(operands) {
			if glue, ok := operandLiteral(next); ok && isGlue(glue) {
				next = operands[i+2]
			}
		}
		c.report(next)
	}
}

func (c *urlAttrChecker) checkFmtCall(v *ast.CallExpr) {
	name, ok := callFunName(v)
	if !ok || (name != "Sprintf" && name != "Fprintf") {
		return
	}
	formatIdx := 0
	if name == "Fprintf" {
		formatIdx = 1
	}
	if len(v.Args) <= formatIdx+1 {
		return
	}
	format, ok := stringLit(v.Args[formatIdx])
	if !ok {
		return
	}
	for _, slot := range urlAttrSlots {
		at := strings.Index(format, slot)
		if at < 0 || !strings.HasPrefix(format[at+len(slot):], "%") {
			continue
		}
		if idx := formatIdx + 1 + countVerbs(format[:at+len(slot)]); idx < len(v.Args) {
			c.report(v.Args[idx])
		}
	}
}

// urlAttrSlots carry the leading space so data-*/aria-* cannot match.
var urlAttrSlots = []string{
	` href="`, ` src="`, ` action="`, ` formaction="`, ` poster="`, ` data="`,
	` href='`, ` src='`, ` action='`, ` formaction='`, ` poster='`, ` data='`,
}

func flattenConcat(e ast.Expr) []ast.Expr {
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.ADD {
		return append(flattenConcat(b.X), b.Y)
	}
	return []ast.Expr{e}
}

func operandLiteral(e ast.Expr) (string, bool) {
	if v, ok := e.(*ast.BasicLit); ok && v.Kind == token.STRING {
		return stringLit(v)
	}
	return "", false
}

func isURLSlotSuffix(lit string) bool {
	for _, slot := range urlAttrSlots {
		if strings.HasSuffix(lit, slot) {
			return true
		}
	}
	return false
}

func isGlue(lit string) bool {
	return lit != "" && len(lit) <= 2 && !strings.ContainsFunc(lit, func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
	})
}

// escapedIdents maps names assigned only from an escape call to that call.
func escapedIdents(body ast.Node, aliases map[string]string) map[string]*ast.CallExpr {
	out := map[string]*ast.CallExpr{}
	dropped := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			bindEscaped(v.Lhs, v.Rhs, aliases, out, dropped)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, len(v.Names))
			for i, name := range v.Names {
				lhs[i] = name
			}
			bindEscaped(lhs, v.Values, aliases, out, dropped)
		}
		return true
	})
	return out
}

func bindEscaped(lhs, rhs []ast.Expr, aliases map[string]string, out map[string]*ast.CallExpr, dropped map[string]bool) {
	for i, l := range lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		var esc *ast.CallExpr
		if len(lhs) == len(rhs) {
			esc, _ = escapeCallExpr(rhs[i], aliases)
		}
		if esc == nil || dropped[id.Name] || out[id.Name] != nil {
			delete(out, id.Name)
			dropped[id.Name] = true
			continue
		}
		out[id.Name] = esc
	}
}

// escapeCallExpr returns a call spelled pkg.Escape or pkg.EscapeString, and whether it is render's or html's own.
func escapeCallExpr(e ast.Expr, aliases map[string]string) (*ast.CallExpr, bool) {
	recv, method, call, ok := selectorCall(e)
	if !ok || len(call.Args) == 0 || method != "Escape" && method != "EscapeString" {
		return nil, false
	}
	if _, ok := recv.(*ast.Ident); !ok {
		return nil, false
	}
	_, ofRender := qualifiedCall(e, aliases, "core/render", "Escape")
	_, ofHTML := qualifiedCall(e, aliases, "html", "EscapeString")
	return call, ofRender || ofHTML
}

func cleanedIdents(body ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, rhs := range a.Rhs {
			if call, ok := rhs.(*ast.CallExpr); ok && cleanCall(call) && i < len(a.Lhs) {
				if id, ok := a.Lhs[i].(*ast.Ident); ok {
					out[id.Name] = true
				}
			}
		}
		return true
	})
	return out
}

func cleanCall(call *ast.CallExpr) bool {
	recv, method, _, ok := selectorCall(call)
	if !ok || (method != "Clean" && method != "CleanAnchor" && method != "CleanResource") {
		return false
	}
	pkg, ok := recv.(*ast.Ident)
	return ok && strings.Contains(pkg.Name, "urlsafe")
}

func isCleanedValue(e ast.Expr, cleaned map[string]bool) bool {
	if call, ok := e.(*ast.CallExpr); ok && cleanCall(call) {
		return true
	}
	id, ok := e.(*ast.Ident)
	return ok && cleaned[id.Name]
}

// guardedExprs returns the arguments of an allow-list call (urlsafe.OK, isSafe*URL, IsSafeRelativePath) in an if-condition.
func guardedExprs(body ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if v, ok := n.(*ast.IfStmt); ok && v.Cond != nil {
			collectGuardCond(v.Cond, out)
		}
		return true
	})
	return out
}

func collectGuardCond(cond ast.Expr, out map[string]bool) {
	ast.Inspect(cond, func(c ast.Node) bool {
		call, ok := c.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		lower := strings.ToLower(guardName(call))
		if strings.Contains(lower, "urlsafe") || strings.Contains(lower, "saferelative") ||
			(strings.Contains(lower, "safe") && strings.Contains(lower, "url")) {
			for _, a := range call.Args {
				out[exprText(a)] = true
			}
		}
		return true
	})
}

func literalReplace(e ast.Expr) (ast.Expr, bool) {
	recv, method, call, ok := selectorCall(e)
	if !ok || len(call.Args) < 3 || (method != "ReplaceAll" && method != "Replace") {
		return nil, false
	}
	if pkg, ok := recv.(*ast.Ident); !ok || pkg.Name != "strings" {
		return nil, false
	}
	_, ok1 := operandLiteral(call.Args[1])
	_, ok2 := operandLiteral(call.Args[2])
	return call.Args[0], ok1 && ok2
}

func guardName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		if fn.Sel == nil {
			return ""
		}
		if pkg, ok := fn.X.(*ast.Ident); ok {
			return pkg.Name + "." + fn.Sel.Name
		}
		return fn.Sel.Name
	}
	return ""
}

// rootedIdents returns names assigned a "/"-rooted literal and only appended to after.
func rootedIdents(body ast.Node) map[string]bool {
	rooted := map[string]bool{}
	disqualified := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			return true
		}
		id, ok := a.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}
		if lit, ok := operandLiteral(a.Rhs[0]); ok && strings.HasPrefix(lit, "/") {
			if !disqualified[id.Name] {
				rooted[id.Name] = true
			}
		} else if a.Tok != token.ADD_ASSIGN {
			delete(rooted, id.Name)
			disqualified[id.Name] = true
		}
		return true
	})
	return rooted
}

func countVerbs(s string) int {
	n := 0
	for i := 0; i < len(s); i++ { // classic loop: the body advances i over %%
		if s[i] != '%' {
			continue
		}
		if i+1 < len(s) && s[i+1] == '%' {
			i++
			continue
		}
		n++
	}
	return n
}
