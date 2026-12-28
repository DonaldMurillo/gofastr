package appspec

import (
	"errors"
	"go/ast"
	"go/parser"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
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

var packReportedEntityKeys = []string{
	"Name", "Endpoints", "Unmanaged", "Seed", "SeedFS", "SeedPath", "LenientFilters", "AllowedFilterParams", "Renames",
}

type settingVisit func(path []string, t reflect.Type, config func(value string) string)

// eachEntitySetting calls visit once per setting under t, nested ones included; config(value) is a config that sets
// only that one.
func eachEntitySetting(t reflect.Type, path []string, config func(string) string, visit settingVisit) {
	for i := range t.NumField() {
		f := t.Field(i)
		if len(path) == 0 && slices.Contains(packReportedEntityKeys, f.Name) || f.Name == "Items" && slices.Contains(path, "Items") {
			continue
		}
		at := append(slices.Clone(path), f.Name)
		set := func(value string) string { return config(f.Name + ": " + value) }
		visit(at, f.Type, set)
		eachNestedSetting(f.Type, at, set, visit)
	}
}

func eachNestedSetting(t reflect.Type, path []string, set func(string) string, visit settingVisit) {
	elem, open, end := t, "", ""
	switch t.Kind() {
	case reflect.Pointer:
		elem, open = t.Elem(), "&"
	case reflect.Slice:
		elem, open, end = t.Elem(), "[]T{", "}"
	case reflect.Map:
		elem, open, end = t.Elem(), `map[string]T{"key": `, "}"
	}
	if elem.Kind() != reflect.Struct {
		if end != "" {
			visit(path, elem, func(value string) string { return set(open + value + end) })
		}
		return
	}
	companion := ""
	if elem == reflect.TypeFor[framework.StatesConfig]() {
		companion = `Field: "status", `
	}
	eachEntitySetting(elem, path, func(fields string) string { return set(open + "T{" + companion + fields + "}" + end) }, visit)
}

func TestPackRefusesEverySettingItCannotRead(t *testing.T) {
	seen := map[string]bool{}
	eachEntitySetting(reflect.TypeFor[framework.EntityConfig](), nil, func(fields string) string { return fields }, func(path []string, _ reflect.Type, config func(string) string) {
		seen[strings.Join(path, ".")] = true
		for _, value := range []string{"setting", "config.Setting", "setting()", "!setting", `"a" + setting`, "&setting", "(true)"} {
			src := `app.Entity("ledger", T{` + config(value) + `})`
			decl, err := PackEntityDeclFromCall(parseEntityCall(t, src))
			ue, ok := errors.AsType[*UnreadableError](err)
			if !ok {
				t.Errorf("%s packed as %+v, %v; want a refusal", src, decl, err)
				continue
			}
			if ue.Entity != "ledger" || ue.Key != path[0] || !strings.HasPrefix(src[ue.Pos-1:], value) || !strings.Contains(err.Error(), path[len(path)-1]) {
				t.Errorf("%s refused with %v (key %s, at %q); want it to name ledger, %v and the value's position", src, err, ue.Key, src[ue.Pos-1:], path)
			}
		}
	})
	for _, setting := range []string{"Scope.MultiTenant", "Scope.OwnerField", "Exposure.Access.Read", "Exposure.ReadScope.Filter.Value", "States.Transitions.Permission", "Fields.Hidden", "Relations.Hidden", "Display.Form.Main.Row"} {
		if !seen[setting] {
			t.Errorf("no case covered %s", setting)
		}
	}
}

func TestPackDropsNoLiteralSetting(t *testing.T) {
	literals := map[reflect.Type][2]string{
		reflect.TypeFor[bool]():                     {"true", "false"},
		reflect.TypeFor[string]():                   {`"x"`, `"y"`},
		reflect.TypeFor[int]():                      {"7", "8"},
		reflect.TypeFor[any]():                      {`"x"`, "-2.5"},
		reflect.TypeFor[*bool]():                    {"boolPtr(true)", "new(false)"},
		reflect.TypeFor[*float64]():                 {"ptr(5)", "new(0.5)"},
		reflect.TypeFor[schema.FieldType]():         {"schema.Text", "schema.Int"},
		reflect.TypeFor[schema.AutoGenerate]():      {"schema.AutoUUID", "schema.AutoNone"},
		reflect.TypeFor[framework.RelationType]():   {"framework.RelHasMany", "framework.RelManyToOne"},
		reflect.TypeFor[framework.OnDeleteAction](): {"framework.OnDeleteCascade", "framework.OnDeleteSetNull"},
	}
	eachEntitySetting(reflect.TypeFor[framework.EntityConfig](), nil, func(fields string) string { return fields }, func(path []string, typ reflect.Type, config func(string) string) {
		if path[0] == "Fields" && len(path) > 1 && !packHeldFieldKeys[path[1]] {
			return
		}
		if literals[typ][0] == "" {
			if kind := typ.Kind(); kind != reflect.Struct && kind != reflect.Pointer && kind != reflect.Slice && kind != reflect.Map {
				t.Errorf("%v holds a %s; add two literals of it here", path, typ)
			}
			return
		}
		one, two := packEntityConfig(t, config(literals[typ][0])), packEntityConfig(t, config(literals[typ][1]))
		if reflect.DeepEqual(one, two) {
			t.Errorf("%v packed as %+v for both %v, so pack drops it", path, one, literals[typ])
		}
	})
}

func TestPackRefusesALiteralItWouldMisread(t *testing.T) {
	for _, tc := range []struct{ call, key string }{
		{`app.Entity(ledgerName, framework.EntityConfig{})`, "name"},
		{`app.Entity("ledger", framework.EntityConfig{}.WithTimestamps(stamped))`, "Timestamps"},
		{`app.Entity("ledger", framework.EntityConfig{}.WithSystemFields())`, "config"},
		{`app.Entity("ledger", framework.EntityConfig{Timestamps: enabled(true)})`, "Timestamps"},
		{`app.Entity("ledger", framework.EntityConfig{OwnerField: "user_id"})`, "OwnerField"},
		{`app.Entity("ledger", framework.EntityConfig{Fields: []schema.Field{{Name: "n", Max: ptr(limit)}}})`, "Fields"},
		{`app.Entity("ledger", framework.EntityConfig{PrimaryKey: []string{0: "id"}})`, "PrimaryKey"},
		{`app.Entity("ledger", framework.EntityConfig{Relations: []framework.Relation{framework.BelongsTo("owner", "users", "user_id")}})`, "Relations"},
		{`app.Entity("ledger", framework.EntityConfig{Relations: []framework.Relation{{Type: framework.RelManyToOne, ForeignKey: "user_id"}}})`, "Relations"},
		{`app.Entity("ledger", framework.EntityConfig{Relations: []framework.Relation{framework.Relation{Name: "owner"}.Cascade()}})`, "Relations"},
		{`app.Entity("ledger", framework.EntityConfig{Pagination: &framework.PaginationConfig{MaxListLimit: 1e3}})`, "Pagination"},
		{`app.Entity("ledger", framework.EntityConfig{Display: &framework.DisplayConfig{Fields: map[string]framework.FieldDisplay{column: {Label: "x"}}}})`, "Display"},
		{`app.Entity("ledger", framework.EntityConfig{Properties: map[string]any{key: 1}})`, "Properties"},
		{`app.Entity("ledger", framework.EntityConfig{Properties: map[string]any{"a": []any{point{X: 1}}}})`, "Properties"},
		{`app.Entity("ledger", framework.EntityConfig{Properties: map[string]any{"a": 'x'}})`, "Properties"},
		{`app.Entity("ledger", framework.EntityConfig{Properties: map[string]any{"a": 18446744073709551615}})`, "Properties"},
	} {
		decl, err := PackEntityDeclFromCall(parseEntityCall(t, tc.call))
		if ue, ok := errors.AsType[*UnreadableError](err); !ok || ue.Key != tc.key {
			t.Errorf("%s packed as %+v, %v; want an UnreadableError for %s", tc.call, decl, err, tc.key)
		}
	}
}

func TestPackReadsEveryIntegerSpelling(t *testing.T) {
	decl := packEntityConfig(t, `Pagination: &framework.PaginationConfig{MaxListLimit: 1_000}, Properties: map[string]any{"mask": 0x1F, "limit": 1_000}`)
	if decl.Pagination == nil || decl.Pagination.MaxListLimit != 1000 || decl.Properties["mask"] != int64(31) || decl.Properties["limit"] != int64(1000) {
		t.Errorf("packed as %+v, %v; want 1000, 31 and 1000", decl.Pagination, decl.Properties)
	}
}
