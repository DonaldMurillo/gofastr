package appspec

import (
	"go/ast"
	"go/parser"
	"strings"
	"testing"
)

// Pack refuses an Exposure flag it cannot read as true or false, rather
// than packing it as false: a Reader: readerOn entity would otherwise come
// back closed to every Reader.
func TestPackRefusesNonLiteralExposureFlags(t *testing.T) {
	for _, flag := range []string{"MCP", "Public", "Reader"} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), `+flag+`: on}})`)
		if _, err := PackEntityDeclFromCall(call); err == nil || !strings.Contains(err.Error(), "Exposure."+flag) {
			t.Errorf("%s: on packed with err %v, want a refusal naming Exposure.%s", flag, err, flag)
		}
	}
	call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), Reader: true, MCP: false}})`)
	decl, err := PackEntityDeclFromCall(call)
	if err != nil || decl.Exposure == nil || !decl.Exposure.Reader || decl.Exposure.MCP {
		t.Errorf("literal flags packed as %+v, %v; want Reader only", decl.Exposure, err)
	}
}

func parseEntityCall(t *testing.T, src string) *ast.CallExpr {
	t.Helper()
	expr, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return expr.(*ast.CallExpr)
}
