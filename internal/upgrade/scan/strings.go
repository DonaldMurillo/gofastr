package scan

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/retired"
	retirednames "github.com/DonaldMurillo/gofastr/internal/retired/names"
	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"golang.org/x/tools/go/packages"
)

type strScan struct {
	eng   *engine
	rel   string
	fset  *token.FileSet
	ctx   *pkgCtx
	exprs []ast.Expr
}

func (e *engine) stringsFile(rel string, f *ast.File, p *packages.Package, ctx *pkgCtx) {
	if len(e.strNotes) == 0 {
		return
	}
	s := &strScan{eng: e, rel: rel, fset: p.Fset, ctx: ctx}
	ast.Inspect(f, func(n ast.Node) bool {
		if x, ok := n.(ast.Expr); ok {
			s.exprs = append(s.exprs, x)
		}
		return true
	})
	s.run()
}

func buildParents(files []*ast.File) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			if len(stack) > 0 {
				parents[n] = stack[len(stack)-1]
			}
			stack = append(stack, n)
			return true
		})
	}
	return parents
}

func (c *pkgCtx) parentNoParens(n ast.Node) ast.Node {
	par := c.parents[n]
	for {
		pe, ok := par.(*ast.ParenExpr)
		if !ok {
			return par
		}
		par = c.parents[pe]
	}
}

func (s *strScan) constStringOf(n ast.Node) (string, bool) {
	expr, ok := n.(ast.Expr)
	if !ok {
		return "", false
	}
	return constStringOf(s.ctx.info, expr)
}

func (s *strScan) run() {
	for _, expr := range s.exprs {
		if _, ok := s.constStringOf(expr); !ok {
			continue
		}
		if par := s.ctx.parents[expr]; par != nil {
			if _, ok := s.constStringOf(par); ok {
				continue
			}
		}
		if s.isTestingArg(expr) {
			continue
		}
		v, _ := s.constStringOf(expr)
		s.matchValue(expr, v)
	}
}

var testingProse = map[string]bool{
	"Log": true, "Logf": true, "Error": true, "Errorf": true,
	"Fatal": true, "Fatalf": true, "Skip": true, "Skipf": true,
}

func (s *strScan) isTestingArg(expr ast.Expr) bool {
	call, ok := s.ctx.parentNoParens(unparenNode(expr)).(*ast.CallExpr)
	if !ok || unparenNode(call.Fun) == unparenNode(expr) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := s.ctx.info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "testing" {
		return false
	}
	if fn.Name() == "Run" {
		return len(call.Args) > 0 && unparenNode(call.Args[0]) == unparenNode(expr)
	}
	return testingProse[fn.Name()]
}

func (s *strScan) matchValue(expr ast.Expr, v string) {
	for _, n := range s.eng.strNotes {
		sm := n.Find.Strings
		if len(sm.Classes) > 0 && !s.onlySinks(expr) {
			if name, ok := classInValue(v, sm.Classes); ok {
				s.hit(n, expr, "class "+name)
			}
		}
		if len(sm.Attrs) > 0 {
			if key, isKey := s.mapKeyString(expr); isKey {
				if name, ok := attrKeyMatch(key, sm.Attrs); ok {
					s.hit(n, expr, "attr "+name)
				}
			} else if name, ok := attrInValue(v, sm.Attrs); ok {
				s.hit(n, expr, "attr "+name)
			}
		}
		if len(sm.Properties) > 0 {
			for _, name := range sm.Properties {
				if s.eng.propRegex(name).MatchString(v) {
					s.hit(n, expr, "property "+name)
					break
				}
			}
		}
		if sm.Match != nil && sm.Match.MatchString(v) {
			s.hit(n, expr, "match "+sm.Match.String())
		}
	}
}

func (s *strScan) hit(n *upgrade.Note, expr ast.Expr, why string) {
	pos := s.fset.Position(expr.Pos())
	s.eng.add(n, Hit{File: s.rel, Line: pos.Line, Col: pos.Column, Why: why})
}

func (e *engine) propRegex(name string) *regexp.Regexp {
	if e.propRes == nil {
		e.propRes = map[string]*regexp.Regexp{}
	}
	if re, ok := e.propRes[name]; ok {
		return re
	}
	re := regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_-]|$)`)
	e.propRes[name] = re
	return re
}

func (s *strScan) onlySinks(expr ast.Expr) bool {
	return s.ctx.isSinkExpr(s.eng, expr) || s.declReachesOnlySinks(expr)
}

func (c *pkgCtx) isSinkExpr(eng *engine, n ast.Node) bool {
	up := unparenNode(n)
	if id, ok := up.(*ast.Ident); ok {
		if sel, ok := c.parents[id].(*ast.SelectorExpr); ok && sel.Sel == id {
			up = sel
		}
	}
	par := c.parentNoParens(up)
	switch pv := par.(type) {
	case *ast.CallExpr:
		for i, arg := range pv.Args {
			if unparenNode(arg) == up {
				return c.callSinkMatches(eng, pv, i)
			}
		}
	case *ast.KeyValueExpr:
		if unparenNode(pv.Value) != up {
			return false
		}
		if id, ok := pv.Key.(*ast.Ident); ok {
			if obj := c.info.Uses[id]; obj != nil {
				return eng.isSinkField(obj)
			}
		}
		if key, ok := constStringOf(c.info, pv.Key); ok {
			for _, k := range eng.sinks.AttrKeys {
				if key == k {
					return true
				}
			}
		}
	}
	return false
}

func (c *pkgCtx) callSinkMatches(eng *engine, call *ast.CallExpr, argIdx int) bool {
	var obj types.Object
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		obj = c.info.Uses[fn]
	case *ast.SelectorExpr:
		obj = c.info.Uses[fn.Sel]
	}
	if obj == nil {
		return false
	}
	for _, sink := range eng.sinks.Calls {
		if sink.Arg != argIdx {
			continue
		}
		for _, sym := range eng.objectSymbols(obj) {
			if sym == sink.Func {
				return true
			}
		}
	}
	return false
}

func (s *strScan) declReachesOnlySinks(n ast.Node) bool {
	up := unparenNode(n)
	var obj types.Object
	switch pv := s.ctx.parentNoParens(up).(type) {
	case *ast.ValueSpec:
		for i, val := range pv.Values {
			if unparenNode(val) != up && i < len(pv.Names) {
				continue
			}
			if unparenNode(val) == up {
				obj = s.ctx.info.Defs[pv.Names[i]]
			}
		}
	case *ast.AssignStmt:
		for i, rhs := range pv.Rhs {
			if unparenNode(rhs) != up || i >= len(pv.Lhs) {
				continue
			}
			if id, ok := pv.Lhs[i].(*ast.Ident); ok {
				obj = s.ctx.info.Defs[id]
			}
		}
	}
	if obj == nil {
		return false
	}
	uses := s.eng.objUses[obj]
	if len(uses) == 0 {
		return false
	}
	for _, u := range uses {
		if !u.ctx.isSinkExpr(s.eng, u.id) {
			return false
		}
	}
	return true
}

func (s *strScan) mapKeyString(n ast.Node) (string, bool) {
	up := unparenNode(n)
	if kv, ok := s.ctx.parentNoParens(up).(*ast.KeyValueExpr); ok && unparenNode(kv.Key) == up {
		return s.constStringOf(up)
	}
	return "", false
}

func unparenNode(n ast.Node) ast.Node {
	expr, ok := n.(ast.Expr)
	if !ok {
		return n
	}
	return unparenExpr(expr)
}

func classInValue(v string, names []string) (string, bool) {
	tokens := strings.Fields(v)
	if markup, ok := markupClassTokens(v); ok {
		tokens = markup
	}
	for _, tok := range tokens {
		for _, name := range names {
			if retirednames.ClassMatches(tok, name) {
				return name, true
			}
		}
	}
	if strings.Contains(v, "{") {
		for _, name := range names {
			if cssSelectorIn(v, name) {
				return name, true
			}
		}
	}
	return "", false
}

func cssSelectorIn(v, name string) bool {
	sel := "." + name
	for i := 0; ; {
		j := strings.Index(v[i:], sel)
		if j < 0 {
			return false
		}
		end := i + j + len(sel)
		rest := v[end:]
		if rest == "" || !isIdentByte(rest[0]) || retirednames.IsBEMSuffix(rest) {
			return true
		}
		i = end
	}
}

func isIdentByte(c byte) bool {
	return isWordByte(c) || c == '-'
}

func markupClassTokens(v string) (tokens []string, ok bool) {
	if !strings.Contains(v, "<") {
		return nil, false
	}
	retired.Scan([]byte(v), func(_ []byte, _ [][]byte, classes [][]byte) {
		ok = true
		for _, c := range classes {
			tokens = append(tokens, string(c))
		}
	})
	return tokens, ok
}

func attrKeyMatch(key string, names []string) (string, bool) {
	for _, name := range names {
		if asciicase.EqualFold(key, name) || (strings.HasSuffix(name, "-") && len(key) >= len(name) && asciicase.EqualFold(key[:len(name)], name)) {
			return name, true
		}
	}
	return "", false
}

func attrInValue(v string, names []string) (string, bool) {
	for _, name := range names {
		prefix := strings.HasSuffix(name, "-")
		for i := 0; i+len(name) <= len(v); i++ {
			if !asciicase.EqualFold(v[i:i+len(name)], name) {
				continue
			}
			if i > 0 && !attrBoundary(v[i-1], false) {
				continue
			}
			if prefix {
				return name, true
			}
			if i+len(name) == len(v) || attrBoundary(v[i+len(name)], true) {
				return name, true
			}
		}
	}
	return "", false
}

func attrBoundary(c byte, right bool) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v', '"', '\'':
		return true
	case '>', '=', '/':
		return right
	}
	return false
}
