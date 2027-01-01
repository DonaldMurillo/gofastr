// Package appguard holds five type-aware regression analyzers targeting
// production failure patterns observed across GoFastr apps: multi-write SQL
// without a transaction (txmultiwrite), non-atomic durable writes (atomicwrite),
// 0-based wire integers with json omitempty (wireomitempty), local-timezone
// calendar-day computations (wallclockdate), and unlocked HTTP-handler writes
// to package-level maps (globalstate).
package appguard

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var TxMultiWriteAnalyzer = &analysis.Analyzer{
	Name: "txmultiwrite",
	Doc:  "reports two or more sequential SQL DML writes on *sql.DB in one block without a *sql.Tx transaction",
	Run:  runTxMultiWrite,
}

func runTxMultiWrite(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch fn := n.(type) {
			case *ast.FuncDecl:
				if fn.Body != nil {
					checkTxBlock(pass, fn.Body)
				}
			case *ast.FuncLit:
				if fn.Body != nil {
					checkTxBlock(pass, fn.Body)
				}
			}
			return true
		})
	}
	return nil, nil
}

func checkTxBlock(pass *analysis.Pass, block *ast.BlockStmt) {
	var writes []token.Pos
	for i, stmt := range block.List {
		stmtWrites := stmtDirectWrites(pass, stmt)
		if len(stmtWrites) > 0 && !isCASFallbackGuard(block.List[i+1:]) {
			writes = append(writes, stmtWrites...)
		}
		visitTxChildBlocks(pass, stmt)
	}
	if len(writes) >= 2 {
		pass.Reportf(writes[1], "%d sequential SQL writes on *sql.DB in one block without a *sql.Tx transaction; wrap multi-statement writes in db.BeginTx", len(writes))
	}
}

func isCASFallbackGuard(rest []ast.Stmt) bool {
	limit := min(len(rest), 3)
	seenRows := false
	for _, st := range rest[:limit] {
		if hasRowsAffectedCall(st) {
			seenRows = true
		}
		ifStmt, ok := st.(*ast.IfStmt)
		if !ok || !stmtReturns(ifStmt.Body) {
			continue
		}
		if seenRows || hasRowsAffectedCall(ifStmt.Init) || hasRowsAffectedCall(ifStmt.Cond) {
			return true
		}
	}
	return false
}

func stmtReturns(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	_, ok := block.List[len(block.List)-1].(*ast.ReturnStmt)
	return ok
}

func hasRowsAffectedCall(node ast.Node) bool {
	if node == nil {
		return false
	}
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "RowsAffected" {
			found = true
			return false
		}
		return true
	})
	return found
}

func visitTxChildBlocks(pass *analysis.Pass, stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.IfStmt:
		checkTxBlock(pass, s.Body)
		if s.Else != nil {
			visitTxElse(pass, s.Else)
		}
	case *ast.SwitchStmt:
		checkTxClauses(pass, s.Body)
	case *ast.TypeSwitchStmt:
		checkTxClauses(pass, s.Body)
	case *ast.SelectStmt:
		checkTxClauses(pass, s.Body)
	case *ast.ForStmt:
		checkTxBlock(pass, s.Body)
	case *ast.RangeStmt:
		checkTxBlock(pass, s.Body)
	case *ast.BlockStmt:
		checkTxBlock(pass, s)
	}
}

func visitTxElse(pass *analysis.Pass, stmt ast.Stmt) {
	switch e := stmt.(type) {
	case *ast.BlockStmt:
		checkTxBlock(pass, e)
	case *ast.IfStmt:
		visitTxChildBlocks(pass, e)
	}
}

func checkTxClauses(pass *analysis.Pass, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	for _, st := range body.List {
		switch c := st.(type) {
		case *ast.CaseClause:
			checkTxBlock(pass, &ast.BlockStmt{List: c.Body})
		case *ast.CommClause:
			checkTxBlock(pass, &ast.BlockStmt{List: c.Body})
		}
	}
}

func stmtDirectWrites(pass *analysis.Pass, stmt ast.Stmt) []token.Pos {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return exprDBWrites(pass, s.X)
	case *ast.AssignStmt:
		var out []token.Pos
		for _, rhs := range s.Rhs {
			out = append(out, exprDBWrites(pass, rhs)...)
		}
		return out
	case *ast.IfStmt:
		if s.Init != nil {
			return stmtDirectWrites(pass, s.Init)
		}
	case *ast.ForStmt:
		return loopDirectWrites(pass, s.Body)
	case *ast.RangeStmt:
		return loopDirectWrites(pass, s.Body)
	}
	return nil
}

func loopDirectWrites(pass *analysis.Pass, body *ast.BlockStmt) []token.Pos {
	if body == nil {
		return nil
	}
	for _, st := range body.List {
		if w := stmtDirectWrites(pass, st); len(w) > 0 {
			return w[:1]
		}
	}
	return nil
}

func exprDBWrites(pass *analysis.Pass, expr ast.Expr) []token.Pos {
	var out []token.Pos
	ast.Inspect(expr, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isDBWriteCall(pass, call) {
			out = append(out, call.Pos())
		}
		return true
	})
	return out
}

func isDBWriteCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	queryIdx := sqlQueryArgIndex(sel.Sel.Name)
	if queryIdx < 0 || len(call.Args) <= queryIdx {
		return false
	}
	if !isSQLDBType(pass.TypesInfo.TypeOf(sel.X)) {
		return false
	}
	sqlText, ok := extractSQLPrefix(pass, call.Args[queryIdx])
	if !ok {
		return false
	}
	return isDMLWritePrefix(sqlText)
}

func sqlQueryArgIndex(method string) int {
	switch method {
	case "Exec", "Query", "QueryRow":
		return 0
	case "ExecContext", "QueryContext", "QueryRowContext":
		return 1
	default:
		return -1
	}
}

func isSQLDBType(t types.Type) bool {
	if t == nil {
		return false
	}
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "database/sql" && named.Obj().Name() == "DB"
}

func extractSQLPrefix(pass *analysis.Pass, expr ast.Expr) (string, bool) {
	if tv, ok := pass.TypesInfo.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value), true
	}
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return extractSQLPrefix(pass, e.X)
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(e.Args) >= 1 {
			return extractSQLPrefix(pass, e.Args[0])
		}
	}
	return "", false
}

func isDMLWritePrefix(sql string) bool {
	s := strings.TrimSpace(sql)
	for strings.HasPrefix(s, "--") {
		_, after, ok := strings.Cut(s, "\n")
		if !ok {
			return false
		}
		s = strings.TrimSpace(after)
	}
	up := strings.ToUpper(s)
	for _, kw := range []string{"INSERT ", "INSERT\t", "INSERT\n", "UPDATE ", "UPDATE\t", "UPDATE\n", "DELETE ", "DELETE\t", "DELETE\n", "REPLACE ", "REPLACE\t", "REPLACE\n"} {
		if strings.HasPrefix(up, kw) {
			return true
		}
	}
	return false
}
