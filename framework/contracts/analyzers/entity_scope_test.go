package analyzers_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const scopeImports = `package main
import (
	fw "github.com/DonaldMurillo/gofastr/framework"
	ten "github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/core/schema"
)
`

func TestScopeBindingAtRegistration(t *testing.T) {
	const register = `app.Entity("people", fw.EntityConfig{
		Fields: []schema.Field{{Name:"email"}, {Name:"org_id"}}, Scope: scope,
	})`
	for _, tc := range []struct {
		name, body string
		unread     bool
	}{
		{"package", "func wire() {" + register + "}", false},
		{"helper", "func wire() { scope := buildScope(); " + register + "}", true},
		{"parameter", "func wire(scope *fw.ScopeConfig) {" + register + "}", true},
		{"receiver", "func (scope *fw.ScopeConfig) wire() {" + register + "}", true},
		{"named result", "func wire() (scope *fw.ScopeConfig) {" + register + "; return }", true},
		{"var", "func wire() { var scope *fw.ScopeConfig; " + register + "}", true},
		{"reassigned", "func wire() { scope := &fw.ScopeConfig{}; scope = buildScope(); " + register + "}", true},
		{"range", "func wire() { for _, scope := range scopes {" + register + "} }", true},
		{"closure", "func wire() { use(func(scope *fw.ScopeConfig) {" + register + "}) }", true},
		{"sibling block", "func wire() { { scope := &fw.ScopeConfig{}; use(scope) }; " + register + "}", false},
		{"local literal", "func wire() { scope := &fw.ScopeConfig{MultiTenant:true}; " + register + "}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := scopeImports + `var app *fw.App
var scope = &fw.ScopeConfig{MultiTenant:true}
` + tc.body
			report := runTreeContracts(t, map[string]string{"main.go": src}, nil)
			// Unreadable scopes cannot prove PII isolation or a middleware requirement.
			if hasDiagRule(report, contracts.RuleUnscopedPII) != tc.unread || hasDiagRule(report, contracts.RuleTenantMisconfigured) == tc.unread {
				t.Fatalf("unread = %v, findings = %+v", tc.unread, report.Diagnostics)
			}
		})
	}
}

func TestTenantWrapperOnRegisteredEntity(t *testing.T) {
	const register = `app.Entity("projects", fw.EntityConfig{Fields: []schema.Field{{Name:"org_id"}}})
`
	const get = `ent, _ := app.Registry.Get("projects")
`
	const wrap = `ten.WithMultiTenant(ent, ten.TenantConfig{Field:"org_id"})`
	const missing = "missing_multitenant_scope"
	for _, tc := range []struct {
		name, body, issue string
	}{
		{"tenant", get + wrap, ""},
		{"facade", get + `fw.WithMultiTenant(ent, ten.DefaultTenantConfig())`, ""},
		{"no middleware", get + wrap, "tenant_middleware_missing"},
		{"other entity", `ent, _ := app.Registry.Get("notes"); ` + wrap, missing},
		{"other app", `ent, _ := other.Registry.Get("projects"); ` + wrap, missing},
		{"other wrapper", get + `other.WithMultiTenant(ent, ten.DefaultTenantConfig())`, missing},
		{"shadowed import", get + `ten := other; ` + wrap, missing},
		{"shadowed entity", get + `{ ent := other; ` + wrap + ` }`, missing},
		{"registry reassigned", `app.Registry = other.Registry; ` + get + wrap, missing},
		{"app reassigned", `app = other; ` + get + wrap, missing},
		{"conditional reassignment", get + `if enabled { ent = other }; ` + wrap, missing},
		{"overwritten", get + `ent = other; ` + wrap, missing},
		{"conditional", get + `if enabled { ` + wrap + ` }`, missing},
		{"independent definition", `ent := fw.Define("projects", fw.EntityConfig{}); ` + wrap, missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mount := `app.Use(ten.TenantMiddleware(""));`
			if tc.issue == "tenant_middleware_missing" {
				mount = ""
			}
			src := scopeImports + "func wire(app *fw.App) {" + mount + register + tc.body + "}"
			report := runTreeContracts(t, map[string]string{"main.go": src}, nil)
			var issues []string
			for _, d := range report.Diagnostics {
				if d.RuleID == contracts.RuleTenantMisconfigured {
					issues = append(issues, d.Evidence["issue"])
				}
			}
			if strings.Join(issues, ",") != tc.issue {
				t.Fatalf("GOFASTR1905 issues = %v, want %q", issues, tc.issue)
			}
		})
	}
}

// A host adapter can return the registered pointer directly. The framework
// App itself returns *App, so the tests above use its registry instead.
func TestTenantWrapperOnAdapterResult(t *testing.T) {
	const src = scopeImports + `
import "github.com/DonaldMurillo/gofastr/framework/entity"
type adapter struct { *fw.App }
func (a adapter) Entity(name string, cfg fw.EntityConfig) *entity.Entity {
	a.App.Entity(name, cfg)
	ent, err := a.Registry.Get(name)
	if err != nil { panic(err) }
	return ent
}
func wire(app adapter) {
	app.Use(ten.TenantMiddleware(""))
	ent := app.Entity("projects", fw.EntityConfig{Fields: []schema.Field{{Name:"org_id"}}})
	fw.WithMultiTenant(ent, ten.TenantConfig{Field:"org_id"})
	ten.WithMultiTenant(app.Entity("notes", fw.EntityConfig{Fields: []schema.Field{{Name:"org_id"}}}), ten.TenantConfig{Field:"org_id"})
}
`
	report := runTreeContracts(t, map[string]string{"main.go": src}, nil)
	if hasDiagRule(report, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 on wrapped adapter results: %+v", report.Diagnostics)
	}
}
