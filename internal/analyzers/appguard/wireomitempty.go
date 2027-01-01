package appguard

import (
	"go/ast"
	"go/types"
	"reflect"
	"strconv"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var WireOmitEmptyAnalyzer = &analysis.Analyzer{
	Name: "wireomitempty",
	Doc:  "reports non-pointer integer index/position/sort-order/exit-code struct fields tagged json omitempty",
	Run:  runWireOmitEmpty,
}

func runWireOmitEmpty(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, field := range st.Fields.List {
				checkWireField(pass, field)
			}
			return true
		})
	}
	return nil, nil
}

func checkWireField(pass *analysis.Pass, field *ast.Field) {
	if field.Tag == nil || len(field.Names) == 0 {
		return
	}
	if !isNonPointerInteger(pass.TypesInfo.TypeOf(field.Type)) {
		return
	}
	if !hasJSONOmitZeroValue(field.Tag.Value) {
		return
	}
	for _, name := range field.Names {
		if !name.IsExported() || !zeroValidFieldName(name.Name) {
			continue
		}
		pass.Reportf(field.Pos(), "non-pointer integer field %s uses json omitempty/omitzero and will silently drop valid 0 values on the wire; remove omitempty or use a pointer", name.Name)
	}
}

func isNonPointerInteger(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	if !ok {
		return false
	}
	return basic.Info()&types.IsInteger != 0
}

func hasJSONOmitZeroValue(rawTag string) bool {
	unquoted, err := strconv.Unquote(rawTag)
	if err != nil {
		return false
	}
	tag := reflect.StructTag(unquoted).Get("json")
	if tag == "" || tag == "-" {
		return false
	}
	parts := strings.Split(tag, ",")
	for _, opt := range parts[1:] {
		if opt == "omitempty" || opt == "omitzero" {
			return true
		}
	}
	return false
}

var zeroValidLastWords = map[string]bool{
	"index":    true,
	"idx":      true,
	"position": true,
	"pos":      true,
	"slot":     true,
	"seat":     true,
	"rank":     true,
	"priority": true,
}

func zeroValidFieldName(name string) bool {
	low := strings.ToLower(name)
	if low == "exitcode" || low == "statuscode" || low == "sortorder" {
		return true
	}
	return zeroValidLastWords[lastCamelWord(name)]
}

func lastCamelWord(name string) string {
	runes := []rune(name)
	start := 0
	for i := 1; i < len(runes); i++ {
		if unicode.IsUpper(runes[i]) && !unicode.IsUpper(runes[i-1]) {
			start = i
		}
	}
	return strings.ToLower(string(runes[start:]))
}
