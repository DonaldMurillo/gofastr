package appspec

import (
	"errors"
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

func parseEntityCall(t *testing.T, src string) *ast.CallExpr {
	t.Helper()
	expr, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return expr.(*ast.CallExpr)
}

// Pack refuses an Exposure setting it cannot read in full, rather than
// packing it as unset: CRUD: &off would come back with CRUD routes on, and
// a dropped Access rule or ReadScope filter would come back open.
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
			t.Errorf("%s packed as %+v, %v; want a refusal naming %s", tc.exposure, decl.Exposure, err, tc.key)
		}
	}
	call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: boolPtr(false), Reader: true, Access: &framework.AccessConfig{Read: "ledger:read", Create: framework.Anyone}, ReadScope: &framework.ReadScope{Filter: []framework.RowPredicate{{Field: "team_id", Op: "in", Values: []string{"a", "b"}}}}}})`)
	decl, err := PackEntityDeclFromCall(call)
	if err != nil {
		t.Fatal(err)
	}
	x := decl.Exposure
	if x == nil || x.CRUD == nil || *x.CRUD || !x.Reader || x.Access == nil || x.Access.Read != "ledger:read" || x.ReadScope == nil || len(x.ReadScope.Filter) != 1 || len(x.ReadScope.Filter[0].Values) != 2 {
		t.Errorf("literal exposure packed as %+v", x)
	}
}

// Pack refuses an entity config it cannot read as an inline literal, a
// method call whose effect it cannot see, and a CRUD helper it does not
// know returns its argument unchanged; each is an UnreadableError naming
// the entity and the key.
func TestPackRefusesUnreadableConfigAndCalls(t *testing.T) {
	for _, tc := range []struct{ config, key string }{
		{`cfg`, "config"},
		{`ledgerConfig()`, "config"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{Access: framework.AccessConfig{}.WithRead(readPerm)}}`, "Exposure"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{ReadScope: &framework.ReadScope{Filter: teamFilters.For(team)}}}`, "Exposure"},
		{`framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: disabled(false)}}`, "Exposure"},
	} {
		call := parseEntityCall(t, `app.Entity("ledger", `+tc.config+`)`)
		_, err := PackEntityDeclFromCall(call)
		ue, ok := errors.AsType[*UnreadableError](err)
		if !ok || ue.Entity != "ledger" || ue.Key != tc.key {
			t.Errorf("%s packed with err %v, want an UnreadableError for ledger's %s", tc.config, err, tc.key)
		}
	}
	for _, crud := range []string{"boolPtr(false)", "new(false)"} {
		call := parseEntityCall(t, `app.Entity("ledger", framework.EntityConfig{Exposure: &framework.ExposureConfig{CRUD: `+crud+`}}.WithTimestamps(false))`)
		if decl, err := PackEntityDeclFromCall(call); err != nil || decl.Exposure == nil || decl.Exposure.CRUD == nil || *decl.Exposure.CRUD {
			t.Errorf("CRUD: %s packed as %+v, %v; want crud false", crud, decl.Exposure, err)
		}
	}
}
