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
		{"wrapper initializer before return", get + "if " + wrap + "; disabled { return }", ""},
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
		{"early return", get + `if disabled { return }; ` + wrap, missing},
		{"completed loop", get + `for { break }; ` + wrap, ""},
		{"completed switch", get + `switch { case enabled: break }; ` + wrap, ""},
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

func TestIndirectTenantWrapperScope(t *testing.T) {
	const setup = scopeImports + `
func setup(app *fw.App, names []string) {
	app.Entity("projects",fw.EntityConfig{Fields:[]schema.Field{{Name:"org_id"},{Name:"email"}}})
`
	const dynamic = `for _, n := range names { e, _ := app.Registry.Get(n); ten.WithMultiTenant(e, ten.DefaultTenantConfig()) }`
	const helper = `package main
import fw "github.com/DonaldMurillo/gofastr/framework"
import ten "github.com/DonaldMurillo/gofastr/framework/tenant"
func scopeProject(a *fw.App) { e, _ := a.Registry.Get("projects"); fw.WithMultiTenant(e, ten.DefaultTenantConfig()) }
`
	const byPointer = `package main
import ten "github.com/DonaldMurillo/gofastr/framework/tenant"
import "github.com/DonaldMurillo/gofastr/framework/entity"
func wrap(e *entity.Entity) { ten.WithMultiTenant(e, ten.DefaultTenantConfig()) }
`
	for _, tc := range []struct {
		name, body, extra, file string
		wantMissing             bool
	}{
		{"loop", dynamic, "", "", false},
		{"unreachable loop wrapper", strings.ReplaceAll(dynamic, "ten.WithMultiTenant", "continue; ten.WithMultiTenant"), "", "", true},
		{"pointer helper", `e, _ := app.Registry.Get("projects"); wrap(e)`, byPointer, "scope.go", false},
		{"other pointer", `e, _ := app.Registry.Get("users"); wrap(e)`, byPointer, "scope.go", true},
		{"shadowed helper", `wrap := other; e, _ := app.Registry.Get("projects"); wrap(e)`, byPointer, "scope.go", true},
		{"other app helper", "scopeProject(other)", helper, "scope.go", true},
		{"dynamic helper", "scopeProject(app)", strings.ReplaceAll(helper, `Get("projects")`, `Get(name)`), "scope.go", false},
		{"helper", "scopeProject(app)", helper, "scope.go", false},
		{"independent helper app", "", scopeImports + `func otherSetup() {
			app := fw.NewApp()
			e, _ := app.Registry.Get("projects")
			ten.WithMultiTenant(e, ten.DefaultTenantConfig())
		}`, "other.go", true},
		{"separate registration function", "", helper + `func start(a *fw.App) { setup(a,nil); scopeProject(a) }`, "scope.go", false},
		{"registration initializer", "", helper + `func start(a *fw.App) { if setup(a,nil); enabled { log() }; scopeProject(a) }`, "scope.go", false},
		{"helper initializer", "if scopeProject(app); enabled { return }", helper, "scope.go", false},
		{"exit after registration initializer", "", helper + `func start(a *fw.App) { if setup(a,nil); disabled { return }; scopeProject(a) }`, "scope.go", true},
		{"different caller apps", "", helper + `func start(a,b *fw.App) { setup(a,nil); scopeProject(b) }`, "scope.go", true},
		{"unused helper", "", helper, "scope.go", true},
		{"conditional helper", "if enabled { scopeProject(app) }", helper, "scope.go", true},
		{"early return before helper", "if disabled { return }; scopeProject(app)", helper, "scope.go", true},
		{"conditional loop skip", strings.ReplaceAll(dynamic, "e, _ :=", "if disabled { continue }; e, _ :="), "", "", true},
		{"completed range", "for range names { if disabled { continue } }; scopeProject(app)", helper, "scope.go", false},
		{"return inside loop", "for range names { if disabled { return } }; scopeProject(app)", helper, "scope.go", true},
		{"deferred helper", "defer func() { scopeProject(app) }()", helper, "scope.go", true},
		{"conditional wrapper", "scopeProject(app)", strings.ReplaceAll(helper, "fw.WithMultiTenant(e, ten.DefaultTenantConfig())", "if enabled { fw.WithMultiTenant(e, ten.DefaultTenantConfig()) }"), "scope.go", true},
		{"exclusive callers", "", helper + `func start(a *fw.App) { if flag { setup(a,nil) }; if !flag { scopeProject(a) } }`, "scope.go", true},
		{"conditional sibling", "", helper + `func start(a *fw.App) { setup(a,nil); if flag { scopeProject(a) } }`, "scope.go", true},
		{"unused method", "", scopeImports + `type host struct{}
		func (host) wrap(app *fw.App) {
			e, _ := app.Registry.Get("projects")
			ten.WithMultiTenant(e, ten.DefaultTenantConfig())
		}`, "scope.go", true},
		{"different name", "scopeProject(app)", strings.ReplaceAll(helper, "projects", "users"), "scope.go", true},
		{"different package", "", helper, "other/scope.go", true},
		{"shadowed app", "{ app := other; " + dynamic + " }", "", "", true},
		{"replaced app", "app = other; " + dynamic, "", "", true},
		{"replaced registry", "app.Registry = other.Registry; " + dynamic, "", "", true},
		{"shadowed app helper", "{ app := other; scopeProject(app) }", helper, "scope.go", true},
		{"other app", strings.ReplaceAll(dynamic, "app.Registry", "other.Registry"), "", "", true},
		{"unrelated wrapper", strings.ReplaceAll(dynamic, "ten.WithMultiTenant", "other.WithMultiTenant"), "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"main.go": setup + tc.body + "\n}"}
			if tc.file != "" {
				files[tc.file] = tc.extra
			}
			report := runTreeContracts(t, files, nil)
			if hasDiagRule(report, contracts.RuleTenantMisconfigured) != tc.wantMissing {
				t.Errorf("GOFASTR1905 should report missing scope = %v", tc.wantMissing)
			}
			if !hasDiagRule(report, contracts.RuleUnscopedPII) {
				t.Error("uncertain wrapper credited as proven PII isolation")
			}
		})
	}
}

func TestTenantWrapperSetupTargets(t *testing.T) {
	const register = `app.Entity("projects", fw.EntityConfig{Fields: []schema.Field{{Name:"org_id"}, {Name:"email"}}})`
	const wrapper = `{ e, _ := app.Registry.Get("projects"); ten.WithMultiTenant(e, ten.DefaultTenantConfig()) }`
	const module = `package tenancy
import fw "github.com/DonaldMurillo/gofastr/framework"
import ten "github.com/DonaldMurillo/gofastr/framework/tenant"
type Module struct{}
func Scope(app *fw.App) ` + wrapper + `
func (*Module) Register(app *fw.App) ` + wrapper + `
`
	const entities = `func (Module) Entities(app *fw.App) { ` + register + ` }`
	const main = scopeImports + `
import "example.com/testapp/internal/scope"
import alias "example.com/testapp/internal/other"
import . "example.com/testapp/internal/extra"
type local struct{}
func (local) Register(app *fw.App) ` + wrapper + `
type unrelated struct{}
func (unrelated) Register(app *fw.App) {}
func (unrelated) Scope(app *fw.App) {}
func setup(app, other *fw.App, m *tenancy.Module) {
`
	for _, tc := range []struct {
		name, setup string
		missing     bool
	}{
		{"import by declared package name", register + "; tenancy.Scope(app)", false},
		{"same function name in aliased package", register + "; alias.Scope(app)", true},
		{"same method and type in aliased package", register + "; alias.Module{}.Register(app)", true},
		{"aliased wrapper", register + "; alias.Wrap(app)", false},
		{"dot import", register + "; Apply(app)", false},
		{"shadowed dot import", register + "; Apply := ignore; Apply(app)", true},
		{"dot imported type", register + "; Extra{}.Register(app)", false},
		{"nested local", register + "; { var mod local; mod.Register(app) }", false},
		{"nested receiver shadow", register + "; { m := unrelated{}; m.Register(app) }", true},
		{"nested typed receiver shadow", register + "; { var m unrelated; m.Register(app) }", true},
		{"nested registration shadow", "{ app := other; " + register + " }; tenancy.Scope(app)", true},
		{"completed receiver shadow", register + "; { var m unrelated; use(m) }; m.Register(app)", false},
		{"typed method parameter", register + "; m.Register(app)", false},
		{"method on pointer literal", register + "; mod := &tenancy.Module{}; mod.Register(app)", false},
		{"method on new pointer", register + "; new(tenancy.Module).Register(app)", false},
		{"parenthesized helper", register + "; (tenancy.Scope)(app)", false},
		{"method on declared local", register + "; var mod local; mod.Register(app)", false},
		{"method on literal", register + "; local{}.Register(app)", false},
		{"method expression", register + "; local.Register(local{}, app)", false},
		{"pointer method expression", register + "; (*tenancy.Module).Register(m, app)", false},
		{"method expression other app", register + "; (*tenancy.Module).Register(m, other)", true},
		{"registration expression", "tenancy.Module.Entities(*m, app); tenancy.Scope(app)", false},
		{"shadowed method expression", register + "; local := unrelated{}; local.Register(app)", true},
		{"unrelated receiver", register + "; unrelated{}.Register(app)", true},
		{"shadowed package", register + "; tenancy := unrelated{}; tenancy.Scope(app)", true},
		{"other app", register + "; m.Register(other)", true},
		{"conditional import call", register + "; if enabled { tenancy.Scope(app) }", true},
		{"method registration and imported wrapper", "m.Entities(app); tenancy.Scope(app)", false},
		{"two methods", "m.Entities(app); m.Register(app)", false},
		{"other app after method registration", "m.Entities(app); m.Register(other)", true},
		{"wrong order", "tenancy.Scope(app); m.Entities(app)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := module
			if !strings.Contains(tc.setup, register) {
				src += entities
			}
			report := runTreeContracts(t, map[string]string{
				"main.go":                  main + tc.setup + "\n}",
				"internal/scope/module.go": src,
				"internal/extra/extra.go": `package extra
import fw "github.com/DonaldMurillo/gofastr/framework"
import ten "github.com/DonaldMurillo/gofastr/framework/tenant"
type Extra struct{}
func (Extra) Register(app *fw.App) ` + wrapper + `
func Apply(app *fw.App) ` + wrapper,
				"internal/other/module.go": `package other
import fw "github.com/DonaldMurillo/gofastr/framework"
import ten "github.com/DonaldMurillo/gofastr/framework/tenant"
type Module struct{}
func Scope(app *fw.App) {}
func (Module) Register(app *fw.App) {}
func Wrap(app *fw.App) ` + wrapper,
			}, nil)
			if hasDiagRule(report, contracts.RuleTenantMisconfigured) != tc.missing {
				t.Errorf("want missing scope = %v, got %+v", tc.missing, report.Diagnostics)
			}
			if !hasDiagRule(report, contracts.RuleUnscopedPII) {
				t.Error("indirect wrapper established PII isolation")
			}
		})
	}
}
