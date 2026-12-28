package appspec

import (
	"errors"
	"go/ast"
	"go/parser"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

func parseEntityCall(t *testing.T, src string) *ast.CallExpr {
	t.Helper()
	expr, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return expr.(*ast.CallExpr)
}

func packFieldsOf(t *testing.T, field string) error {
	t.Helper()
	_, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("posts", framework.EntityConfig{Fields: []schema.Field{`+field+`}})`))
	return err
}

func packEntityConfig(t *testing.T, config string) framework.EntityDeclaration {
	t.Helper()
	decl, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("posts", framework.EntityConfig{`+config+`})`))
	if err != nil {
		t.Fatal(err)
	}
	return decl
}

func TestAstAnyReadsNegativeNumbers(t *testing.T) {
	for src, want := range map[string]any{
		"-1":                   int64(-1),
		"-9223372036854775808": int64(math.MinInt64),
		"-2.5":                 -2.5,
		"[]any{-3, 4}":         []any{int64(-3), int64(4)},
	} {
		e, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		if got := AstAny(e); !reflect.DeepEqual(got, want) {
			t.Errorf("AstAny(%s) = %#v, want %#v", src, got, want)
		}
	}
}

func TestPackFieldKeepsNegativeDefaultAndMin(t *testing.T) {
	decl, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("readings", framework.EntityConfig{Fields: []schema.Field{{Name: "temp", Type: schema.Int, Default: -1, Min: floatPtr(-40), Max: floatPtr(-0.5)}}})`))
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	f := decl.Fields[0]
	if f.Default != int64(-1) || f.Min == nil || *f.Min != -40 || f.Max == nil || *f.Max != -0.5 {
		t.Errorf("Default/Min/Max = %#v/%v/%v, want -1/-40/-0.5", f.Default, f.Min, f.Max)
	}
}

func TestPackReadsAnEmptyScopeAsNone(t *testing.T) {
	if decl := packEntityConfig(t, `Scope: &framework.ScopeConfig{}`); decl.Scope != nil {
		t.Fatalf("empty Scope literal packed to %+v, want nil", decl.Scope)
	}
}

func TestPackKeepsAnIndexExpression(t *testing.T) {
	decl := packEntityConfig(t, `Indices: []framework.Index{{Name: "lower_email", Expression: "lower(email)", Unique: true}}`)
	if len(decl.Indices) != 1 || decl.Indices[0].Expression != "lower(email)" {
		t.Fatalf("indices = %+v", decl.Indices)
	}
}

func TestPackRefusesNonLiteralIndexExpression(t *testing.T) {
	_, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("customers", framework.EntityConfig{Indices: []framework.Index{{Name: "lower_email", Expression: emailExpr}}})`))
	assertErrContains(t, err, "non-literal index expression", "lower_email", "Expression")
}

func TestPackRefusesUnheldFieldKey(t *testing.T) {
	for key, field := range map[string]string{
		"WireName":     `{Name: "body_text", Type: schema.Text, WireName: "content"}`,
		"RawType":      `{Name: "price", Type: schema.Decimal, RawType: "NUMERIC(10,2)"}`,
		"Type":         `{Name: "price", Type: schema.Money}`,
		"Max":          `{Name: "n", Type: schema.Int, Max: limit}`,
		"AutoGenerate": `{Name: "n", Type: schema.Int, AutoGenerate: mode}`,
	} {
		assertErrContains(t, packFieldsOf(t, field), field, key)
	}
	for _, field := range []string{
		`{Name: "body_text", Type: schema.Text, WireName: ""}`,
		`{Name: "n", Type: schema.Int, Required: true, Max: new(10.0), AutoGenerate: schema.AutoIncrement}`,
	} {
		if err := packFieldsOf(t, field); err != nil {
			t.Errorf("pack of %s = %v, want nil", field, err)
		}
	}
}

func TestPackRefusesNonLiteralExposureFlags(t *testing.T) {
	for _, flag := range []string{"MCP", "Public", "Reader"} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), `+flag+`: on}})`)
		if _, err := PackEntityDeclFromCall(call); err == nil || !strings.Contains(err.Error(), "Exposure."+flag) {
			t.Errorf("%s: on packed with err %v, want refusal naming Exposure.%s", flag, err, flag)
		}
	}
	decl, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), Reader: true, MCP: false}})`))
	if err != nil || decl.Exposure == nil || !decl.Exposure.Reader || decl.Exposure.MCP {
		t.Errorf("literal flags packed as %+v, %v", decl.Exposure, err)
	}
}

func TestPackRefusesUnreadableExposure(t *testing.T) {
	for _, tc := range []struct{ exposure, key string }{
		{`headless()`, "Exposure:"},
		{`&framework.ExposureConfig{boolPtr(false), false, false, nil, nil}`, "Exposure:"},
		{`&framework.ExposureConfig{CRUD: boolPtr(false), Access: &framework.AccessConfig{"admin"}}`, "Exposure.Access"},
		{`&framework.ExposureConfig{CRUD: boolPtr()}`, "Exposure.CRUD"},
		{`&framework.ExposureConfig{CRUD: boolPtr(false, true)}`, "Exposure.CRUD"},
		{`&framework.ExposureConfig{CRUD: &off}`, "Exposure.CRUD"},
		{`&framework.ExposureConfig{CRUD: boolPtr(off)}`, "Exposure.CRUD"},
		{`&framework.ExposureConfig{Access: adminOnly}`, "Exposure.Access"},
		{`&framework.ExposureConfig{Access: &framework.AccessConfig{Read: permAdmin}}`, "Exposure.Access.Read"},
		{`&framework.ExposureConfig{ReadScope: scope}`, "Exposure.ReadScope"},
		{`&framework.ExposureConfig{ReadScope: &framework.ReadScope{Unrestricted: roleAdmin}}`, "Exposure.ReadScope.Unrestricted"},
		{`&framework.ExposureConfig{ReadScope: &framework.ReadScope{Filter: filters}}`, "Exposure.ReadScope.Filter"},
		{`&framework.ExposureConfig{ReadScope: &framework.ReadScope{Filter: []framework.RowPredicate{{Field: "team_id", Op: "eq", Value: team}}}}`, "Exposure.ReadScope.Filter: Value"},
		{`&framework.ExposureConfig{ReadScope: &framework.ReadScope{Filter: []framework.RowPredicate{{Field: "team_id", Op: "in", Values: teams}}}}`, "Exposure.ReadScope.Filter: Values"},
	} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: `+tc.exposure+`})`)
		if decl, err := PackEntityDeclFromCall(call); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("%s packed as %+v, %v; want refusal naming %s", tc.exposure, decl.Exposure, err, tc.key)
		}
	}
	decl, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), Reader: true, Access: &framework.AccessConfig{Read: "ledger:read", Create: framework.Anyone}, ReadScope: &framework.ReadScope{Filter: []framework.RowPredicate{{Field: "team_id", Op: "in", Values: []string{"a", "b"}}}}}})`))
	if err != nil {
		t.Fatal(err)
	}
	x := decl.Exposure
	if x == nil || x.CRUD == nil || *x.CRUD || !x.Reader || x.Access == nil || x.Access.Read != "ledger:read" || x.ReadScope == nil || len(x.ReadScope.Filter) != 1 || len(x.ReadScope.Filter[0].Values) != 2 {
		t.Errorf("literal exposure packed as %+v", x)
	}
}

func TestPackRefusesUnreadableConfigAndCalls(t *testing.T) {
	for _, tc := range []struct{ config, key string }{
		{`cfg`, "config"},
		{`ledgerConfig()`, "config"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{Access: framework.AccessConfig{}.WithRead(readPerm)}}`, "Exposure"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{ReadScope: &framework.ReadScope{Filter: teamFilters.For(team)}}}`, "Exposure"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: disabled(false)}}`, "Exposure"},
	} {
		_, err := PackEntityDeclFromCall(parseEntityCall(t, `app.Entity("ledger", `+tc.config+`)`))
		if ue, ok := errors.AsType[*UnreadableError](err); !ok || ue.Entity != "ledger" || ue.Key != tc.key {
			t.Errorf("%s packed with err %v, want UnreadableError for ledger.%s", tc.config, err, tc.key)
		}
	}
	for _, crud := range []string{"boolPtr(false)", "new(false)"} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: `+crud+`}}.WithTimestamps(false))`)
		if decl, err := PackEntityDeclFromCall(call); err != nil || decl.Exposure == nil || decl.Exposure.CRUD == nil || *decl.Exposure.CRUD {
			t.Errorf("CRUD: %s packed as %+v, %v", crud, decl.Exposure, err)
		}
	}
}

// Pack refuses a StrictInput it cannot read as true or false: packed as
// false, the regenerated app would accept input the source app refuses.
func TestPackRefusesNonLiteralStrictInput(t *testing.T) {
	for _, value := range []string{"strict", "!lenient", "(true)"} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{StrictInput: `+value+`})`)
		_, err := PackEntityDeclFromCall(call)
		if ue, ok := errors.AsType[*UnreadableError](err); !ok || ue.Entity != "ledger" || ue.Key != "StrictInput" {
			t.Errorf("StrictInput: %s packed with err %v, want an UnreadableError for ledger's StrictInput", value, err)
		}
	}
	for config, want := range map[string]bool{"StrictInput: true": true, "StrictInput: false": false, "": false} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{`+config+`})`)
		if decl, err := PackEntityDeclFromCall(call); err != nil || decl.StrictInput != want {
			t.Errorf("{%s} packed as strict %v, %v; want %v", config, decl.StrictInput, err, want)
		}
	}
}
