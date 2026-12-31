package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strconv"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name:  "complexity",
		Doc:   "Cognitive complexity ceiling per Go function (GOFASTR2201).",
		Rules: []string{contracts.RuleCognitiveComplexity},
		Run:   runComplexity,
	})
}

func runComplexity(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	rule, ok := contracts.LookupRule(contracts.RuleCognitiveComplexity)
	if !ok || p.Config == nil || !p.Config.Enabled(rule) || p.Config.Complexity.Max <= 0 {
		return nil, nil
	}
	maxScore := p.Config.Complexity.Max
	files := qualitySourceFiles(p, rule, p.Config.Complexity.IncludeTests)
	if len(p.Config.Complexity.Command) > 0 {
		return runExternalQualityCommand(p, rule, p.Config.Complexity.Command, maxScore, p.Config.Complexity.IncludeTests, files)
	}
	var out []contracts.Diagnostic
	for _, f := range files {
		file, parsed := p.AST(f.Rel)
		if !parsed {
			continue
		}
		out = append(out, checkFileComplexity(p, f.Rel, file, maxScore)...)
	}
	return out, nil
}

func qualitySourceFiles(p *contracts.Pass, rule contracts.Rule, includeTests bool) []contracts.SourceFile {
	var out []contracts.SourceFile
	for _, f := range p.AppFiles() {
		if !p.Config.ExemptFor(rule, f.Rel) {
			out = append(out, f)
		}
	}
	if includeTests {
		for _, f := range p.TestFiles() {
			if !p.Config.ExemptFor(rule, f.Rel) {
				out = append(out, f)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out
}

func checkFileComplexity(p *contracts.Pass, rel string, file *ast.File, maxScore int) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		score := cognitiveComplexity(fn)
		if score <= maxScore {
			continue
		}
		name := contracts.FuncDisplayName(fn)
		d := diag(p, contracts.RuleCognitiveComplexity, rel, fn.Pos(),
			fmt.Sprintf("function %s has cognitive complexity %d (max %d)", name, score, maxScore))
		d.Evidence = map[string]string{
			"function":   name,
			"complexity": strconv.Itoa(score),
			"max":        strconv.Itoa(maxScore),
		}
		out = append(out, d)
	}
	return out
}

type cognitWalker struct {
	funcName   string
	hasRecv    bool
	recvName   string
	nesting    int
	score      int
	countedOps map[*ast.BinaryExpr]bool
}

func cognitiveComplexity(fn *ast.FuncDecl) int {
	name := ""
	if fn.Name != nil && fn.Name.Name != "_" && fn.Name.Name != "init" {
		name = fn.Name.Name
	}
	hasRecv := fn.Recv != nil && len(fn.Recv.List) > 0
	recvName := ""
	if hasRecv && len(fn.Recv.List[0].Names) > 0 && fn.Recv.List[0].Names[0].Name != "_" {
		recvName = fn.Recv.List[0].Names[0].Name
	}
	w := &cognitWalker{
		funcName:   name,
		hasRecv:    hasRecv,
		recvName:   recvName,
		countedOps: map[*ast.BinaryExpr]bool{},
	}
	ast.Walk(w, fn.Body)
	return w.score
}

func (w *cognitWalker) walkNested(node ast.Node) {
	if node == nil {
		return
	}
	w.nesting++
	ast.Walk(w, node)
	w.nesting--
}

func (w *cognitWalker) walkOpt(node ast.Node) {
	if node != nil {
		ast.Walk(w, node)
	}
}

func (w *cognitWalker) Visit(node ast.Node) ast.Visitor {
	if node == nil {
		return nil
	}
	switch n := node.(type) {
	case *ast.IfStmt:
		w.walkIf(n, false)
		return nil
	case *ast.ForStmt:
		w.walkOpt(n.Init)
		w.walkOpt(n.Cond)
		w.walkOpt(n.Post)
		w.score += 1 + w.nesting
		w.walkNested(n.Body)
		return nil
	case *ast.RangeStmt:
		w.walkOpt(n.Key)
		w.walkOpt(n.Value)
		w.walkOpt(n.X)
		w.score += 1 + w.nesting
		w.walkNested(n.Body)
		return nil
	case *ast.SwitchStmt:
		w.walkOpt(n.Init)
		w.walkOpt(n.Tag)
		w.score += 1 + w.nesting
		w.walkNested(n.Body)
		return nil
	case *ast.TypeSwitchStmt:
		w.walkOpt(n.Init)
		w.walkOpt(n.Assign)
		w.score += 1 + w.nesting
		w.walkNested(n.Body)
		return nil
	case *ast.SelectStmt:
		w.score += 1 + w.nesting
		w.walkNested(n.Body)
		return nil
	case *ast.FuncLit:
		w.walkOpt(n.Type)
		w.walkNested(n.Body)
		return nil
	case *ast.BranchStmt:
		if n.Label != nil {
			w.score++
		}
	case *ast.BinaryExpr:
		w.scoreLogicalChain(n)
	case *ast.CallExpr:
		if w.isDirectRecursion(n) {
			w.score++
		}
	}
	return w
}

func (w *cognitWalker) walkIf(n *ast.IfStmt, isElseIf bool) {
	w.walkOpt(n.Init)
	w.walkOpt(n.Cond)
	if isElseIf {
		w.score++
	} else {
		w.score += 1 + w.nesting
	}
	w.walkNested(n.Body)
	switch e := n.Else.(type) {
	case *ast.IfStmt:
		w.walkIf(e, true)
	case *ast.BlockStmt:
		w.score++
		w.walkNested(e)
	}
}

func (w *cognitWalker) scoreLogicalChain(n *ast.BinaryExpr) {
	if (n.Op != token.LAND && n.Op != token.LOR) || w.countedOps[n] {
		return
	}
	var ops []token.Token
	w.collectLogicalOps(n, &ops)
	var prev token.Token
	for _, op := range ops {
		if op != prev {
			w.score++
			prev = op
		}
	}
}

func (w *cognitWalker) collectLogicalOps(expr ast.Expr, ops *[]token.Token) {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = paren.X
	}
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok || (bin.Op != token.LAND && bin.Op != token.LOR) {
		return
	}
	w.countedOps[bin] = true
	w.collectLogicalOps(bin.X, ops)
	*ops = append(*ops, bin.Op)
	w.collectLogicalOps(bin.Y, ops)
}

func (w *cognitWalker) isDirectRecursion(call *ast.CallExpr) bool {
	if w.funcName == "" {
		return false
	}
	fun := unwrapGenericFun(call.Fun)
	if !w.hasRecv {
		id, ok := fun.(*ast.Ident)
		return ok && id.Name == w.funcName
	}
	if w.recvName == "" {
		return false
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != w.funcName {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == w.recvName
}

func unwrapGenericFun(expr ast.Expr) ast.Expr {
	switch e := expr.(type) {
	case *ast.IndexExpr:
		return e.X
	case *ast.IndexListExpr:
		return e.X
	default:
		return expr
	}
}
