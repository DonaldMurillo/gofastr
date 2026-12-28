// check-csp:ignore-file
// The analyzer's diagnostic quotes the <script> reassembly it detects;
// the directive exempts this file from the inline-script lint.

// Package sanitizefix reports a scrub (a function named scrub, strip,
// sanitize or clean) that removes a multi-character match in one pass:
// the removal splices the match's neighbours, which can spell what it
// removed (<scr<script></script>ipt> leaves <script>). Repeat the pass
// until the output stops changing, failing closed at a pass cap, or
// refuse input that still matches after one pass.
package sanitizefix

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"regexp/syntax"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "sanitizefix",
	Doc:  "report a scrub that removes a multi-character match in one pass: the removal can reassemble what it removes; loop to a fixpoint",
	Run:  run,
}

var cleanName = regexp.MustCompile(`(?i)scrub|strip|sanitiz|clean`)

func run(pass *analysis.Pass) (any, error) {
	var decls []*ast.FuncDecl
	byObj := map[types.Object]*ast.FuncDecl{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls = append(decls, fd)
				if obj := pass.TypesInfo.Defs[fd.Name]; obj != nil {
					byObj[obj] = fd
				}
			}
		}
	}
	patterns := regexpVars(pass)
	callers := callSites(pass, decls, byObj)

	for _, fd := range decls {
		if !cleanName.MatchString(fd.Name.Name) {
			continue
		}
		parents := dominance.Parents(fd.Body)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !recombines(pass, call, patterns) {
				return true
			}
			if inFixpointLoop(pass, call, parents, fd.Body) {
				return true
			}
			if sites := callers[pass.TypesInfo.Defs[fd.Name]]; len(sites) > 0 && allInFixpoint(pass, sites) {
				return true
			}
			pass.Reportf(call.Pos(),
				"sanitizefix: %s removes a multi-character match in one pass: the removal splices its neighbours, which can spell what it removed (<scr<script></script>ipt> leaves <script>, 36abe258); repeat until the output stops changing, failing closed at a pass cap",
				fd.Name.Name)
			return true
		})
	}
	return nil, nil
}

func recombines(pass *analysis.Pass, call *ast.CallExpr, patterns *regexpBindings) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "regexp":
		switch fn.Name() {
		case "ReplaceAllString", "ReplaceAllLiteralString", "ReplaceAll", "ReplaceAllLiteral":
		default:
			return false
		}
		if len(call.Args) != 2 || !emptyReplacement(pass, call.Args[1]) {
			return false
		}
		pat, known := patternOf(pass, sel.X, patterns)
		if !known {
			return true
		}
		return multiChar(pat)
	case "strings", "bytes":
		var old, repl ast.Expr
		switch fn.Name() {
		case "ReplaceAll":
			if len(call.Args) != 3 {
				return false
			}
		case "Replace":
			if len(call.Args) != 4 {
				return false
			}
		default:
			return false
		}
		old, repl = call.Args[1], call.Args[2]
		if !emptyReplacement(pass, repl) {
			return false
		}
		if conv, ok := ast.Unparen(old).(*ast.CallExpr); ok && len(conv.Args) == 1 {
			if tv, ok := pass.TypesInfo.Types[conv.Fun]; ok && tv.IsType() {
				old = conv.Args[0]
			}
		}
		s, ok := astx.StringConstant(pass, old)
		return ok && utf8.RuneCountInString(s) >= 2
	}
	return false
}

func emptyReplacement(pass *analysis.Pass, e ast.Expr) bool {
	if s, ok := astx.StringConstant(pass, e); ok {
		return s == ""
	}
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok && id.Name == "nil" {
		_, isNil := pass.TypesInfo.Uses[id].(*types.Nil)
		return isNil
	}
	switch x := e.(type) {
	case *ast.CallExpr:
		if tv, ok := pass.TypesInfo.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
			s, ok := astx.StringConstant(pass, x.Args[0])
			return ok && s == ""
		}
	case *ast.CompositeLit:
		return len(x.Elts) == 0
	}
	return false
}

type regexpBindings struct {
	initial map[types.Object]string
	writes  map[types.Object][]ast.Node
	parents map[ast.Node]ast.Node
}

func regexpVars(pass *analysis.Pass) *regexpBindings {
	out := &regexpBindings{initial: map[types.Object]string{}, writes: map[types.Object][]ast.Node{}, parents: map[ast.Node]ast.Node{}}
	bind := func(id *ast.Ident, rhs ast.Expr) {
		obj := pass.TypesInfo.Defs[id]
		if obj == nil || !isRegexp(obj.Type()) {
			return
		}
		if pat, ok := compiledPattern(pass, rhs); ok {
			out.initial[obj] = pat
		}
	}
	for _, f := range pass.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.GenDecl:
				if x.Tok != token.VAR {
					return true
				}
				for _, spec := range x.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							bind(name, vs.Values[i])
						}
					}
				}
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					id, ok := l.(*ast.Ident)
					if !ok {
						continue
					}
					var rhs ast.Expr
					if len(x.Rhs) == len(x.Lhs) {
						rhs = x.Rhs[i]
					} else if len(x.Rhs) == 1 {
						rhs = x.Rhs[0]
					}
					if rhs != nil {
						bind(id, rhs)
					}
				}
			}
			return true
		})
	}
	for _, file := range pass.Files {
		for node, parent := range dominance.Parents(file) {
			out.parents[node] = parent
		}
		ast.Inspect(file, func(node ast.Node) bool {
			var targets []ast.Expr
			switch assignment := node.(type) {
			case *ast.AssignStmt:
				targets = assignment.Lhs
			case *ast.RangeStmt:
				if assignment.Tok == token.ASSIGN {
					targets = []ast.Expr{assignment.Key, assignment.Value}
				}
			}
			for _, left := range targets {
				if identifier, ok := ast.Unparen(left).(*ast.Ident); ok && pass.TypesInfo.Defs[identifier] == nil {
					object := pass.TypesInfo.ObjectOf(identifier)
					out.writes[object] = append(out.writes[object], node)
				}
			}
			return true
		})
	}
	return out
}

func isRegexp(t types.Type) bool {
	named := astx.NamedOf(t)
	return named != nil && astx.IsNamed(named, "regexp", "Regexp")
}

func compiledPattern(pass *analysis.Pass, e ast.Expr) (string, bool) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return "", false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "regexp" || (fn.Name() != "MustCompile" && fn.Name() != "Compile") {
		return "", false
	}
	return astx.StringConstant(pass, call.Args[0])
}

func patternOf(pass *analysis.Pass, x ast.Expr, patterns *regexpBindings) (string, bool) {
	if pat, ok := compiledPattern(pass, x); ok {
		return pat, true
	}
	if id, ok := ast.Unparen(x).(*ast.Ident); ok {
		object := pass.TypesInfo.Uses[id]
		for _, write := range patterns.writes[object] {
			if write.Pos() < x.Pos() || object.Parent() == pass.Pkg.Scope() {
				return "", false
			}
			for parent := patterns.parents[x]; parent != nil; parent = patterns.parents[parent] {
				switch parent.(type) {
				case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
					if write.Pos() >= parent.Pos() && write.End() <= parent.End() {
						return "", false
					}
				}
			}
		}
		pat, ok := patterns.initial[object]
		return pat, ok
	}
	return "", false
}

func multiChar(pat string) bool {
	re, err := syntax.Parse(pat, syntax.Perl)
	if err != nil {
		return true
	}
	re = strip(re.Simplify())
	if singleChar(re) {
		return false
	}
	if delimited(re) {
		return false
	}
	return true
}

func strip(re *syntax.Regexp) *syntax.Regexp {
	for re.Op == syntax.OpCapture && len(re.Sub) == 1 {
		re = re.Sub[0]
	}
	return re
}

func singleChar(re *syntax.Regexp) bool {
	re = strip(re)
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune) == 1
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpPlus, syntax.OpStar, syntax.OpQuest, syntax.OpRepeat:
		return len(re.Sub) == 1 && atom(strip(re.Sub[0]))
	}
	return false
}

func atom(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune) == 1
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	}
	return false
}

func delimited(re *syntax.Regexp) bool {
	if re.Op != syntax.OpConcat || len(re.Sub) != 3 {
		return false
	}
	l, mid, r := strip(re.Sub[0]), strip(re.Sub[1]), strip(re.Sub[2])
	if l.Op != syntax.OpLiteral || len(l.Rune) != 1 || r.Op != syntax.OpLiteral || len(r.Rune) != 1 {
		return false
	}
	if l.Flags&syntax.FoldCase != 0 || r.Flags&syntax.FoldCase != 0 {
		return false
	}
	if mid.Op != syntax.OpStar && mid.Op != syntax.OpPlus || len(mid.Sub) != 1 {
		return false
	}
	class := strip(mid.Sub[0])
	if class.Op != syntax.OpCharClass {
		return false
	}
	return !classHas(class, r.Rune[0]) && classHas(class, l.Rune[0])
}

func classHas(class *syntax.Regexp, c rune) bool {
	for i := 0; i+1 < len(class.Rune); i += 2 {
		if class.Rune[i] <= c && c <= class.Rune[i+1] {
			return true
		}
	}
	return false
}

func inFixpointLoop(pass *analysis.Pass, call ast.Node, parents map[ast.Node]ast.Node, body ast.Node) bool {
	for p := parents[call]; p != nil; p = parents[p] {
		var loop ast.Node
		var cond ast.Expr
		switch l := p.(type) {
		case *ast.ForStmt:
			loop, cond = l, l.Cond
		case *ast.RangeStmt:
			loop = l
		case *ast.FuncLit:
			return false
		}
		if loop != nil && converges(pass, loop, cond) {
			return true
		}
		if p == body {
			break
		}
	}
	return false
}

func converges(pass *analysis.Pass, loop ast.Node, cond ast.Expr) bool {
	if cond != nil {
		found := false
		ast.Inspect(cond, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Contains", "ContainsAny", "Index", "MatchString", "Match":
						found = true
					}
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	found := false
	ast.Inspect(loop, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok || found || (b.Op != token.EQL && b.Op != token.NEQ) {
			return !found
		}
		if stringValue(pass, b.X) && stringValue(pass, b.Y) {
			found = true
		}
		return !found
	})
	return found
}

func stringValue(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value != nil {
		return false
	}
	b, ok := tv.Type.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

type site struct {
	call    *ast.CallExpr
	parents map[ast.Node]ast.Node
	body    *ast.BlockStmt
}

func callSites(pass *analysis.Pass, decls []*ast.FuncDecl, byObj map[types.Object]*ast.FuncDecl) map[types.Object][]site {
	out := map[types.Object][]site{}
	for _, fd := range decls {
		var parents map[ast.Node]ast.Node
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var obj types.Object
			switch f := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				obj = pass.TypesInfo.Uses[f]
			case *ast.SelectorExpr:
				obj = pass.TypesInfo.Uses[f.Sel]
			}
			if obj == nil || byObj[obj] == nil {
				return true
			}
			if parents == nil {
				parents = dominance.Parents(fd.Body)
			}
			out[obj] = append(out[obj], site{call, parents, fd.Body})
			return true
		})
	}
	return out
}

func allInFixpoint(pass *analysis.Pass, sites []site) bool {
	for _, s := range sites {
		if !inFixpointLoop(pass, s.call, s.parents, s.body) {
			return false
		}
	}
	return true
}
