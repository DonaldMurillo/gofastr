package analyzers

import (
	"fmt"
	"go/ast"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "performance",
		Doc:  "Per-request work that belongs at init: regexp compilation, N+1 queries, reflection.",
		Rules: []string{
			contracts.RuleRegexpCompilePerCall,
			contracts.RuleQueryInLoop,
			contracts.RuleReflectionPerRequest,
		},
		Run: runPerformance,
	})
}

var (
	queryMethods     = map[string]bool{"Query": true, "QueryContext": true, "QueryRow": true, "QueryRowContext": true, "Exec": true, "ExecContext": true}
	repoQueryMethods = map[string]bool{"GetByID": true, "FindByID": true, "List": true, "Count": true, "Create": true, "Update": true}
)

func runPerformance(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		aliases := importAliases(file)
		out = append(out, regexpInFunc(p, f.Rel, file, aliases)...)
		out = append(out, queryInLoop(p, f.Rel, file)...)
		out = append(out, reflectInHandler(p, f.Rel, file, aliases)...)
	}
	return out, nil
}

func regexpInFunc(p *contracts.Pass, rel string, file *ast.File, aliases map[string]string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		ast.Inspect(fn.body, func(n ast.Node) bool {
			if name, call, ok := regexpLitCall(n, aliases); ok {
				out = append(out, diag(p, contracts.RuleRegexpCompilePerCall, rel, call.Pos(),
					fmt.Sprintf("regexp.%s runs on every call to this function", name)))
			}
			return true
		})
	}
	return out
}

func regexpLitCall(n ast.Node, aliases map[string]string) (string, *ast.CallExpr, bool) {
	for _, name := range []string{"MustCompile", "Compile", "MustCompilePOSIX", "CompilePOSIX"} {
		if call, ok := qualifiedCall(n, aliases, "regexp", name); ok && len(call.Args) == 1 {
			if _, isLit := stringLit(call.Args[0]); isLit {
				return name, call, true
			}
		}
	}
	return "", nil, false
}

// queryInLoop reports a query whose statement is a literal and whose other arguments use the loop variable.
func queryInLoop(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.RangeStmt:
			out = append(out, loopQueryDiags(p, rel, v.Body, identNames(v.Key, v.Value))...)
		case *ast.ForStmt:
			out = append(out, loopQueryDiags(p, rel, v.Body, forLoopVars(v))...)
		}
		return true
	})
	return out
}

func loopQueryDiags(p *contracts.Pass, rel string, body ast.Node, loopVars []string) []contracts.Diagnostic {
	if len(loopVars) == 0 {
		return nil
	}
	want := make(map[string]bool, len(loopVars))
	for _, v := range loopVars {
		want[v] = true
	}
	var out []contracts.Diagnostic
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isFunc := n.(*ast.FuncLit); isFunc {
			return false
		}
		if d, ok := loopQueryCallDiag(p, rel, n, loopVars, want); ok {
			out = append(out, d)
		}
		return true
	})
	return out
}

func loopQueryCallDiag(p *contracts.Pass, rel string, n ast.Node, loopVars []string, want map[string]bool) (contracts.Diagnostic, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok {
		return contracts.Diagnostic{}, false
	}
	isRepo := !queryMethods[method] && isRepoQueryCall(recv, method)
	if !queryMethods[method] && !isRepo {
		return contracts.Diagnostic{}, false
	}
	if !isRepo && !hasStringLiteralArg(call) || !argsMentionAny(call.Args, want) {
		return contracts.Diagnostic{}, false
	}
	d := diag(p, contracts.RuleQueryInLoop, rel, n.Pos(),
		fmt.Sprintf("%s.%s runs once per iteration, parameterised by the loop variable", exprText(recv), method))
	d.Evidence = map[string]string{"call": exprText(recv) + "." + method, "loop": strings.Join(loopVars, ",")}
	return d, true
}

func isRepoQueryCall(recv ast.Expr, method string) bool {
	if !repoQueryMethods[method] {
		return false
	}
	name := strings.ToLower(exprText(recv))
	return strings.Contains(name, "repo") || strings.Contains(name, "store") || strings.Contains(name, "dao")
}

func identNames(exprs ...ast.Expr) []string {
	var out []string
	for _, e := range exprs {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			out = append(out, id.Name)
		}
	}
	return out
}

func forLoopVars(f *ast.ForStmt) []string {
	if assign, ok := f.Init.(*ast.AssignStmt); ok {
		return identNames(assign.Lhs...)
	}
	return nil
}

func hasStringLiteralArg(call *ast.CallExpr) bool {
	for _, arg := range call.Args {
		if _, ok := stringLit(arg); ok {
			return true
		}
	}
	return false
}

func argsMentionAny(exprs []ast.Expr, want map[string]bool) bool {
	for _, e := range exprs {
		if exprMentionsAny(e, want) {
			return true
		}
	}
	return false
}

func reflectInHandler(p *contracts.Pass, rel string, file *ast.File, aliases map[string]string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, fn := range functionsIn(file) {
		if !isRequestHandler(funcTypeOf(fn.node)) {
			continue
		}
		ast.Inspect(fn.body, func(n ast.Node) bool {
			recv, method, _, ok := selectorCall(n)
			if ok {
				if ident, isIdent := recv.(*ast.Ident); isIdent && aliases[ident.Name] == "reflect" {
					out = append(out, diag(p, contracts.RuleReflectionPerRequest, rel, n.Pos(),
						fmt.Sprintf("reflect.%s runs on every request through this handler", method)))
				}
			}
			return true
		})
	}
	return out
}
