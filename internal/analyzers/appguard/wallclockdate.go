package appguard

import (
	"go/ast"
	"go/constant"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var WallClockDateAnalyzer = &analysis.Analyzer{
	Name: "wallclockdate",
	Doc:  "reports local time.Now() calendar-day operations without explicit .UTC() or .In(loc)",
	Run:  runWallClockDate,
}

func runWallClockDate(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			checkWallClockCall(pass, call)
			return true
		})
	}
	return nil, nil
}

func checkWallClockCall(pass *analysis.Pass, call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !isDirectTimeNow(pass, sel.X) {
		return
	}
	switch sel.Sel.Name {
	case "Format":
		if len(call.Args) == 1 && isDateBucketLayout(pass, call.Args[0]) {
			pass.Reportf(call.Pos(), "time.Now().Format(%s) uses the host's local timezone for calendar-day bucketing; call .UTC() or .In(loc) first", dateLayoutSample(pass, call.Args[0]))
		}
	case "Weekday", "YearDay", "ISOWeek":
		pass.Reportf(call.Pos(), "time.Now().%s() depends on the host's local timezone; call .UTC() or .In(loc) first", sel.Sel.Name)
	case "Truncate":
		if len(call.Args) == 1 && isDayDuration(pass, call.Args[0]) {
			pass.Reportf(call.Pos(), "time.Now().Truncate(24*time.Hour) truncates to UTC midnight while keeping local zone; use .UTC() or explicit time.Date in target location")
		}
	}
}

func isDirectTimeNow(pass *analysis.Pass, expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Now" {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "time"
}

func isDateBucketLayout(pass *analysis.Pass, expr ast.Expr) bool {
	layout := dateLayoutSample(pass, expr)
	if layout == "" {
		return false
	}
	if strings.Contains(layout, "15:04") || strings.Contains(layout, "T15") || strings.Contains(layout, "03:04") {
		return false
	}
	return strings.Contains(layout, "2006-01-02") || strings.Contains(layout, "20060102") || strings.Contains(layout, "01/02/2006")
}

func dateLayoutSample(pass *analysis.Pass, expr ast.Expr) string {
	tv, ok := pass.TypesInfo.Types[expr]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return ""
	}
	return constant.StringVal(tv.Value)
}

func isDayDuration(pass *analysis.Pass, expr ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[expr]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Int {
		return false
	}
	ns, ok := constant.Int64Val(tv.Value)
	return ok && ns == 24*3600*1e9
}
