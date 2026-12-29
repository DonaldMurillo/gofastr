package analyzers_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func runTreeContracts(t *testing.T, files map[string]string, cfg *contracts.Config) *contracts.Report {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := files["go.mod"]; !ok {
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/testapp\n\ngo 1.26\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if cfg == nil {
		cfg = contracts.DefaultConfig()
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatalf("NewPass: %v", err)
	}
	rep, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

func hasDiagRule(rep *contracts.Report, ruleID string) bool {
	for _, d := range rep.Diagnostics {
		if d.RuleID == ruleID {
			return true
		}
	}
	return false
}

func TestRecipesAndHygieneRulesDetectAndCleanPasses(t *testing.T) {
	// 1. Dirty app exercising all 7 new rules.
	dirty := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"fmt"
	"html/template"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App, r *router.Router) {
	_ = template.New("home")
	app.Entity("invoices", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "amount"}},
	})
	app.Entity("projects", entity.EntityConfig{
		Scope: &entity.ScopeConfig{MultiTenant: true},
	})
	r.Get("/admin/users", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.SetCookie(w, &http.Cookie{Name: "session_token", Value: "abc", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		_ = html.Div(html.DivConfig{Class: "modal-backdrop"})
		fmt.Fprint(w, "<!doctype html><html><body>hi</body></html>")
	})
}
`,
	}, nil)

	for _, want := range []string{
		contracts.RuleMissingTests,
		contracts.RuleTenantMisconfigured,
		contracts.RuleUnguardedSensitiveGet,
		contracts.RuleHandrolledHTMLPage,
		contracts.RuleHandrolledAuth,
		contracts.RuleHandrolledMiddleware,
		contracts.RuleHandrolledUIPattern,
	} {
		if !hasDiagRule(dirty, want) {
			t.Errorf("expected rule %s to fire on dirty app; got diagnostics: %+v", want, dirty.Diagnostics)
		}
	}

	// 2. Clean idiomatic GoFastr app: none of the 7 new rules fire.
	clean := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func setup(app *framework.App, authMgr *auth.Manager) {
	app.Use(auth.SessionMiddleware(authMgr))
	app.Use(tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" }))
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
	admin := app.Group("/admin", routegroup.WithAccess(access.RequireRole("admin")))
	admin.Get("/users", func(w http.ResponseWriter, r *http.Request) {
		_ = ui.PageHeader(ui.PageHeaderConfig{Title: "Users"})
	})
}
`,
		"main_test.go": `package main

import (
	"net/http"
	"testing"
)

func TestAdminUsersRequiresAuth(t *testing.T) {
	if http.StatusUnauthorized != 401 || http.StatusForbidden != 403 {
		t.Fatal("impossible")
	}
}
`,
	}, nil)

	for _, forbidden := range []string{
		contracts.RuleMissingTests,
		contracts.RuleTenantMisconfigured,
		contracts.RuleUnguardedSensitiveGet,
		contracts.RuleHandrolledHTMLPage,
		contracts.RuleHandrolledAuth,
		contracts.RuleHandrolledMiddleware,
		contracts.RuleHandrolledUIPattern,
	} {
		if hasDiagRule(clean, forbidden) {
			t.Errorf("false positive %s on clean idiomatic GoFastr app", forbidden)
		}
	}

	// 3. Seamless movement between audit (advisory/info) and verify (error) via gofastr.settings.yml.
	cfgYAML := `version: 1
contracts:
  rules:
    GOFASTR2007: error
    GOFASTR1905: advisory
`
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/move\n\ngo 1.26\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte(cfgYAML), 0o644)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatalf("LoadConfig with advisory/error overrides: %v", err)
	}
	rHTML, _ := contracts.LookupRule(contracts.RuleHandrolledHTMLPage)
	if cfg.SeverityFor(rHTML) != contracts.SeverityError {
		t.Fatalf("expected GOFASTR2007 promoted to error, got %s", cfg.SeverityFor(rHTML))
	}
	rTenant, _ := contracts.LookupRule(contracts.RuleTenantMisconfigured)
	if cfg.SeverityFor(rTenant) != contracts.SeverityInfo {
		t.Fatalf("expected GOFASTR1905 demoted to info/advisory, got %s", cfg.SeverityFor(rTenant))
	}
}

func TestDomainHygieneRules(t *testing.T) {
	bad := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"net/http"
	"os"
	"time"
	"github.com/DonaldMurillo/gofastr/core/router"
)

func wire(r *router.Router) {
	r.Post("/webhooks/stripe", handleStripe)
	r.Get("/events", handleSSE)
	r.Post("/upload", handleUpload)
}

func handleStripe(w http.ResponseWriter, req *http.Request) {
	go func() { _ = time.NewTicker(time.Second) }()
}

func handleSSE(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
}

func handleUpload(w http.ResponseWriter, req *http.Request) {
	_, hdr, _ := req.FormFile("file")
	_ = os.WriteFile(hdr.Filename, []byte("x"), 0o644)
}
`,
		"main_test.go": `package main
import "testing"
func TestMain(t *testing.T) {}
`,
	}, nil)
	for _, want := range []string{
		contracts.RuleUnverifiedWebhook,
		contracts.RuleHandrolledBackgroundJob,
		contracts.RuleHandrolledSSE,
		contracts.RuleHandrolledFileUpload,
	} {
		if !hasDiagRule(bad, want) {
			t.Errorf("expected %s to fire on bad fixture, got %+v", want, bad.Diagnostics)
		}
	}

	clean := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"crypto/hmac"
	"net/http"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

var _ = hmac.Equal
var _ = queue.New
var _ = storage.PutOptions{}
var _ = live.NewHub

func wire(r *router.Router) {
	r.Post("/webhooks/stripe", func(w http.ResponseWriter, req *http.Request) {})
}
`,
		"main_test.go": `package main
import "testing"
func TestMain(t *testing.T) {}
`,
	}, nil)
	for _, forbidden := range []string{
		contracts.RuleUnverifiedWebhook,
		contracts.RuleHandrolledBackgroundJob,
		contracts.RuleHandrolledSSE,
		contracts.RuleHandrolledFileUpload,
	} {
		if hasDiagRule(clean, forbidden) {
			t.Errorf("false positive %s on clean idiomatic fixture", forbidden)
		}
	}
}

func TestCodeAuditPromoteDemoteAppliesToContractsVerify(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/lanemove\n\ngo 1.26\n",
		"gofastr.settings.yml": `version: 1
code_audit:
  promote:
    - GOFASTR2007
  demote:
    - GOFASTR1905
`,
		"main.go": `package main

import (
	"fmt"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wire(app *framework.App) {
	app.Entity("invoices", entity.EntityConfig{
		Scope: &entity.ScopeConfig{MultiTenant: true},
	})
}

func rawPage(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, "<!doctype html><html><body>raw</body></html>")
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestWire(t *testing.T) {}\n",
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	r2007, _ := contracts.LookupRule(contracts.RuleHandrolledHTMLPage)
	if cfg.SeverityFor(r2007) != contracts.SeverityError {
		t.Fatalf("expected GOFASTR2007 promoted to error via code_audit.promote, got %s", cfg.SeverityFor(r2007))
	}
	r1905, _ := contracts.LookupRule(contracts.RuleTenantMisconfigured)
	if cfg.SeverityFor(r1905) != contracts.SeverityInfo {
		t.Fatalf("expected GOFASTR1905 demoted to info via code_audit.demote, got %s", cfg.SeverityFor(r1905))
	}

	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatalf("NewPass: %v", err)
	}
	rep, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Passed() {
		t.Fatalf("expected verify report to fail because GOFASTR2007 was promoted to error")
	}
	for _, d := range rep.Diagnostics {
		if d.RuleID == contracts.RuleTenantMisconfigured && d.Severity >= contracts.SeverityError {
			t.Fatalf("expected demoted GOFASTR1905 to be non-blocking info, got %s", d.Severity)
		}
	}
}

func TestTenantMiddlewareMustBeInstalledInServingApp(t *testing.T) {
	discarded := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func setup(app *framework.App) {
	_ = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
	}, nil)
	if !hasDiagRule(discarded, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when tenant middleware return value is discarded")
	}

	unrelatedBin := runTreeContracts(t, map[string]string{
		"cmd/other/main.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func wireOther(app *framework.App) {
	app.Use(tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" }))
}
`,
		"cmd/api/main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wireAPI(app *framework.App) {
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"cmd/api/main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
	}, nil)
	if !hasDiagRule(unrelatedBin, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when tenant middleware is mounted only in an unrelated binary")
	}

	varInstalled := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func setup(app *framework.App) {
	mw := tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
	app.Use(mw)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
	}, nil)
	if hasDiagRule(varInstalled, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 when tenant middleware variable is installed via app.Use")
	}
}

func TestTenantMiddlewareStoredOutsideIdentifier(t *testing.T) {
	for _, tc := range []struct {
		name, target, use string
		missing           bool
	}{
		{"field", "srv.tenantMW", "app.Use(srv.tenantMW)", false},
		{"index", "handlers[0]", "app.Use(handlers[0])", false},
		{"pointer", "*slot", "app.Use(*slot)", false},
		{"discard", "_", "", true},
		{"stored_only", "srv.tenantMW", "", true},
		{"different_index", "handlers[0]", "app.Use(handlers[1])", true},
		{"incremented_index", "handlers[i]", "i++; app.Use(handlers[i])", true},
		{"logged_only", "srv.tenantMW", `log.Printf("%v", srv.tenantMW)`, true},
		{"dot_logger_value", "srv.tenantMW", `logger := New(Writer(), "", 0); logger.Printf("%v", srv.tenantMW)`, true},
		{"logged_slice", "_", `log.Printf("%v", []any{tenant.ResolveMiddleware(func(context.Context) string { return "tenant" })}...)`, true},
		{"logged_field_slice", "srv.tenantMW", `log.Printf("%v", []any{srv.tenantMW}...)`, true},
		{"logged_result", "srv.tenantMW", `log.Print(app.Use(srv.tenantMW))`, false},
		{"logger_value", "srv.tenantMW", `logger := log.New(log.Writer(), "", 0); logger.Printf("%v", srv.tenantMW)`, true},
		{"dot_logger", "srv.tenantMW", `Printf("%v", srv.tenantMW)`, true},
		{"direct_logger", "_", `log.Printf("%v", tenant.ResolveMiddleware(func(context.Context) string { return "tenant" }))`, true},
		{"custom_print", "srv.tenantMW", "print(app, srv.tenantMW)", false},
		{"shadowed_logger", "_", `log := installer{app}; log.Printf(tenant.ResolveMiddleware(func(context.Context) string { return "tenant" }))`, false},
		{"overwritten", "srv.tenantMW", "srv.tenantMW = nil; app.Use(srv.tenantMW)", true},
		{"shadowed", "srv.tenantMW", "{ srv := new(server); app.Use(srv.tenantMW) }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			install := tc.target + ` = tenant.ResolveMiddleware(func(context.Context) string { return "tenant" })` + "\n" + tc.use
			imports := ""
			switch tc.name {
			case "logged_only", "direct_logger", "shadowed_logger", "logger_value", "logged_slice", "logged_field_slice", "logged_result":
				imports = `"log"`
			case "dot_logger", "dot_logger_value":
				imports = `. "log"`
			}
			if tc.name == "shadowed_logger" {
				install = "log.Print(1)\n" + install
			}
			rep := runTreeContracts(t, map[string]string{
				"main.go": `package main

import (
	` + imports + `
	"context"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type middleware = func(http.Handler) http.Handler
type server struct { tenantMW middleware }
type installer struct { app *framework.App }
func (s installer) Printf(mw middleware) { s.app.Use(mw) }

func print(app *framework.App, mw middleware) { app.Use(mw) }

func setup(app *framework.App, srv *server, handlers []middleware, slot *middleware, i int) {
	` + install + `
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}},
		Scope: &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
			}, nil)
			if got := hasDiagRule(rep, contracts.RuleTenantMisconfigured); got != tc.missing {
				t.Fatalf("GOFASTR1905 for %s = %v", tc.target, got)
			}
		})
	}
}

func TestTenantScopeVariableAndUnresolvedScope(t *testing.T) {
	viaVar := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func setup(app *framework.App) {
	app.Use(tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" }))
	scope := &entity.ScopeConfig{MultiTenant: true}
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  scope,
	})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
	}, nil)
	if hasDiagRule(viaVar, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 for Scope variable with MultiTenant: true: %+v", viaVar.Diagnostics)
	}

	unresolved := runTreeContracts(t, map[string]string{
		"main.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func makeScope() *entity.ScopeConfig { return &entity.ScopeConfig{MultiTenant: true} }

func setup(app *framework.App) {
	app.Use(tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" }))
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  makeScope(),
	})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestUnauth(t *testing.T) { _ = 401 }\n",
	}, nil)
	if hasDiagRule(unresolved, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 for unresolved scope helper: %+v", unresolved.Diagnostics)
	}
}

func TestSensitiveScreenRequiresPolicy(t *testing.T) {
	unguarded := runTreeContracts(t, map[string]string{
		"screens.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func wireScreens(site *app.App) {
	site.RegisterScreen(app.NewScreen("/admin/users", app.NewStaticComponent(render.Text("users"))), nil)
}
`,
		"screens_test.go": "package main\nimport \"testing\"\nfunc TestScreens(t *testing.T) {}\n",
	}, nil)
	if !hasDiagRule(unguarded, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("expected GOFASTR1906 on /admin/users screen with empty policy chain")
	}

	guarded := runTreeContracts(t, map[string]string{
		"screens.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func requireAdmin() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision { return app.Decision{Kind: app.DecisionBlock, Status: 403} })
}

func wireScreens(site *app.App) {
	site.RegisterScreen(app.NewScreen("/admin/users", app.NewStaticComponent(render.Text("users"))).WithPolicy(requireAdmin()), nil)
	grp := app.NewScreenGroup("/billing", nil, requireAdmin())
	grp.Screen(app.NewScreen("/billing/invoices", app.NewStaticComponent(render.Text("inv"))), nil)
}
`,
		"screens_test.go": "package main\nimport \"testing\"\nfunc TestAdmin403(t *testing.T) { _ = 403 }\n",
	}, nil)
	if hasDiagRule(guarded, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("unexpected GOFASTR1906 on policy-guarded screens: %+v", guarded.Diagnostics)
	}
}

func TestWebhookChecksIgnoreGroupTagAndInspectHandlerFile(t *testing.T) {
	taggedUnsigned := runTreeContracts(t, map[string]string{
		"routes.go": `package main

import (
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
)

func wire(app *framework.App) {
	hooks := app.Group("/webhooks", routegroup.WithOpenAPITag("hooks"))
	hooks.Post("/stripe", handleStripe)
}
`,
		"webhook.go": `package main

import "net/http"

func handleStripe(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
`,
		"routes_test.go": "package main\nimport \"testing\"\nfunc TestHooks(t *testing.T) { _ = 401 }\n",
	}, nil)
	if !hasDiagRule(taggedUnsigned, contracts.RuleUnverifiedWebhook) {
		t.Fatalf("expected GOFASTR1907 on unsigned webhook in group with OpenAPI tag")
	}

	splitVerified := runTreeContracts(t, map[string]string{
		"routes.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core/router"
)

func wire(r *router.Router) {
	r.Post("/webhooks/stripe", handleStripe)
}
`,
		"webhook.go": `package main

import (
	"crypto/hmac"
	"net/http"
)

func handleStripe(w http.ResponseWriter, r *http.Request) {
	_ = hmac.Equal(nil, nil)
	w.WriteHeader(http.StatusOK)
}
`,
		"routes_test.go": "package main\nimport \"testing\"\nfunc TestHooks(t *testing.T) {}\n",
	}, nil)
	if hasDiagRule(splitVerified, contracts.RuleUnverifiedWebhook) {
		t.Fatalf("unexpected GOFASTR1907 when handler file verifies HMAC: %+v", splitVerified.Diagnostics)
	}
}

func TestTenantCheckSkipsOwnerScopedEntityWithOrgID(t *testing.T) {
	rep := runTreeContracts(t, map[string]string{
		"entities.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wire(app *framework.App) {
	app.Entity("memberships", entity.EntityConfig{
		Fields: []entity.Field{
			{Name: "user_id", Type: entity.FieldString},
			{Name: "org_id", Type: entity.FieldString},
		},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	})
}
`,
		"entities_test.go": "package main\nimport \"testing\"\nfunc TestEntities(t *testing.T) {}\n",
	}, nil)
	if hasDiagRule(rep, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 on owner-scoped entity with org_id foreign key: %+v", rep.Diagnostics)
	}
}

func TestChainedScreenGroupPoliciesGuardScreens(t *testing.T) {
	guarded := runTreeContracts(t, map[string]string{
		"screens.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

func wire(site *app.App, layout app.LayoutFunc, comp app.Component) {
	admin := site.NewScreenGroup("/admin", layout, access.RequireRole("admin")).Standalone()
	admin.Screen(app.NewScreen("/admin/users", comp))

	sub := admin.SubGroup("/billing", layout).Standalone()
	sub.Screen(app.NewScreen("/admin/billing", comp))

	fluentSub := admin.Standalone().SubGroup("/audit", layout)
	fluentSub.Screen(app.NewScreen("/admin/audit-log", comp))

	inlineSub := site.NewScreenGroup("/admin", layout, access.RequireRole("admin")).Standalone().SubGroup("/keys", layout)
	inlineSub.Screen(app.NewScreen("/admin/api-keys", comp))

	admin.Standalone().Screen(app.NewScreen("/admin/tenants", comp))

	site.NewScreenGroup("/settings", layout, access.RequireRole("admin")).Standalone().
		Screen(app.NewScreen("/settings/profile", comp))
}
`,
		"screens_test.go": "package main\nimport \"testing\"\nfunc TestScreens(t *testing.T) {}\n",
	}, nil)
	if hasDiagRule(guarded, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("unexpected GOFASTR1906 on chained policy screen groups: %+v", guarded.Diagnostics)
	}

	unguarded := runTreeContracts(t, map[string]string{
		"screens.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(site *app.App, layout app.LayoutFunc, comp app.Component) {
	admin := site.NewScreenGroup("/admin", layout, nil).Standalone()
	admin.Screen(app.NewScreen("/admin/secrets", comp))
}
`,
		"screens_test.go": "package main\nimport \"testing\"\nfunc TestScreens(t *testing.T) {}\n",
	}, nil)
	if !hasDiagRule(unguarded, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("expected GOFASTR1906 on chained screen group with nil policy, got: %+v", unguarded.Diagnostics)
	}
}

func TestCustomIngestHandlerNameDoesNotSuppressWebhookCheck(t *testing.T) {
	rep := runTreeContracts(t, map[string]string{
		"webhooks.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func myIngestHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func wire(r *router.Router) {
	r.Post("/webhooks/stripe", myIngestHandler)
}
`,
		"webhooks_test.go": "package main\nimport \"testing\"\nfunc TestWebhooks(t *testing.T) {}\n",
	}, nil)
	if !hasDiagRule(rep, contracts.RuleUnverifiedWebhook) {
		t.Fatalf("expected GOFASTR1907 on custom myIngestHandler without signature verification, got: %+v", rep.Diagnostics)
	}
}

func TestTenantMiddlewareInstalledInAnotherFileSatisfiesMultiTenant(t *testing.T) {
	entityFile := `package main

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	app.Use(tenantMW)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`
	testFile := "package main\nimport \"testing\"\nfunc TestMain(t *testing.T) {}\n"

	// 1. Package var initialized at declaration in middleware.go, installed in main.go.
	crossFile := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
`,
		"main.go":      entityFile,
		"main_test.go": testFile,
	}, nil)
	if hasDiagRule(crossFile, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 when package var tenantMW is installed in another file: %+v", crossFile.Diagnostics)
	}

	// 2. Package var assigned in init() in middleware.go, installed in main.go.
	initAssigned := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW func(http.Handler) http.Handler

func init() {
	tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
}
`,
		"main.go":      entityFile,
		"main_test.go": testFile,
	}, nil)
	if hasDiagRule(initAssigned, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 when package var tenantMW assigned in init is installed in another file: %+v", initAssigned.Diagnostics)
	}

	// 3. Unused package var in middleware.go still fails GOFASTR1905.
	unused := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
`,
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": testFile,
	}, nil)
	if !hasDiagRule(unused, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when package var tenantMW is never installed: %+v", unused.Diagnostics)
	}

	// 4. Function-local discarded variable in dead.go does not match unrelated local mw in main.go.
	localShadow := runTreeContracts(t, map[string]string{
		"dead.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func dead() {
	mw := tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
	_ = mw
}
`,
		"main.go": `package main

import (
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App, mw func(http.Handler) http.Handler) {
	app.Use(mw)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": testFile,
	}, nil)
	if !hasDiagRule(localShadow, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when function-local discarded mw is shadowed by unrelated parameter in another file: %+v", localShadow.Diagnostics)
	}

	// 5. Package var tenantMW shadowed by parameter in another file still fails GOFASTR1905.
	paramShadow := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
`,
		"main.go": `package main

import (
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App, tenantMW func(http.Handler) http.Handler) {
	app.Use(tenantMW)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": testFile,
	}, nil)
	if !hasDiagRule(paramShadow, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when package var tenantMW is shadowed by a parameter in another file: %+v", paramShadow.Diagnostics)
	}

	// 6. Local := variable sharing name with unrelated package var still fails GOFASTR1905.
	pkgNameCollision := runTreeContracts(t, map[string]string{
		"dead.go": `package main

import (
	"context"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var mw func(http.Handler) http.Handler

func dead() {
	mw := tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
	_ = mw
}
`,
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	app.Use(mw)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": testFile,
	}, nil)
	if !hasDiagRule(pkgNameCollision, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when local := shares name with unrelated package var mw: %+v", pkgNameCollision.Diagnostics)
	}

	// 7. Block-local shadow in an earlier nested block does not hide package var tenantMW later in the function.
	blockScopedShadow := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })
`,
		"main.go": `package main

import (
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App, debug bool, other func(http.Handler) http.Handler) {
	if debug {
		tenantMW := other
		_ = tenantMW
	}
	app.Use(tenantMW)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
		"main_test.go": testFile,
	}, nil)
	if hasDiagRule(blockScopedShadow, contracts.RuleTenantMisconfigured) {
		t.Fatalf("unexpected GOFASTR1905 when nested block-local shadow precedes app.Use(tenantMW): %+v", blockScopedShadow.Diagnostics)
	}

	// 8. Package var overwritten with a non-tenant handler still triggers GOFASTR1905.
	overwritten := runTreeContracts(t, map[string]string{
		"middleware.go": `package main

import (
	"context"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var tenantMW = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })

func override(noop func(http.Handler) http.Handler) {
	tenantMW = noop
}
`,
		"main.go":      entityFile,
		"main_test.go": testFile,
	}, nil)
	if !hasDiagRule(overwritten, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected GOFASTR1905 when package var tenantMW is overwritten with a non-tenant handler: %+v", overwritten.Diagnostics)
	}
}

func TestHelperBuiltScreensRegisteredOnPolicyGroupAreNotFlagged(t *testing.T) {
	rep := runTreeContracts(t, map[string]string{
		"admin_screens.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func usersScreen(comp app.Component) *app.Screen {
	return app.NewScreen("/admin/users", comp)
}

var billingScreen = app.NewScreen("/admin/billing", nil)
`,
		"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

func wire(site *app.App, layout app.LayoutFunc, comp app.Component) {
	admin := site.NewScreenGroup("/admin", layout, access.RequireRole("admin"))
	admin.Screen(usersScreen(comp), nil)
	admin.Screen(billingScreen, nil)
}
`,
		"wire_test.go": "package main\nimport \"testing\"\nfunc TestWire(t *testing.T) {}\n",
	}, nil)
	if hasDiagRule(rep, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("unexpected GOFASTR1906 on helper-built/package-var screens registered on policy group: %+v", rep.Diagnostics)
	}

	directUnguarded := runTreeContracts(t, map[string]string{
		"wire.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(site *app.App, comp app.Component) {
	s := app.NewScreen("/admin/secrets", comp)
	site.RegisterScreen(s, nil)
}
`,
		"wire_test.go": "package main\nimport \"testing\"\nfunc TestWire(t *testing.T) {}\n",
	}, nil)
	if !hasDiagRule(directUnguarded, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("expected GOFASTR1906 on directly registered unguarded screen var: %+v", directUnguarded.Diagnostics)
	}
}

func TestExportedTenantMiddlewareVarInstalledAcrossPackages(t *testing.T) {
	testFile := "package main\nimport \"testing\"\nfunc TestMain(t *testing.T) {}\n"
	mwFile := `package mw

import (
	"context"
	"net/http"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var Tenant = tenant.ResolveMiddleware(func(ctx context.Context) string { return "t1" })

func Logger(next http.Handler) http.Handler { return next }
`
	cases := []struct {
		name     string
		files    map[string]string
		want1905 bool
	}{
		{
			name: "direct_selector",
			files: map[string]string{
				"mw/mw.go": mwFile,
				"main.go": `package main

import (
	"example.com/testapp/mw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	app.Use(mw.Tenant)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": testFile,
			},
			want1905: false,
		},
		{
			name: "aliased_import_and_local_copy",
			files: map[string]string{
				"mw/mw.go": mwFile,
				"main.go": `package main

import (
	tmw "example.com/testapp/mw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	h := tmw.Tenant
	app.Use(h)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": testFile,
			},
			want1905: false,
		},
		{
			name: "package_name_differs_from_dir",
			files: map[string]string{
				"internal/tenantmw/mw.go": mwFile,
				"main.go": `package main

import (
	"example.com/testapp/internal/tenantmw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

var localMW = mw.Tenant

func setup(app *framework.App) {
	app.Use(localMW)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": testFile,
			},
			want1905: false,
		},
		{
			name: "imported_pkg_without_installing_tenant_var",
			files: map[string]string{
				"mw/mw.go": mwFile,
				"main.go": `package main

import (
	"example.com/testapp/mw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App) {
	app.Use(mw.Logger)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": testFile,
			},
			want1905: true,
		},
		{
			name: "shadowed_import_alias",
			files: map[string]string{
				"mw/mw.go": mwFile,
				"main.go": `package main

import (
	"net/http"
	"example.com/testapp/mw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

type fakeMW struct{ Tenant func(http.Handler) http.Handler }

func setup(app *framework.App, mw fakeMW) {
	app.Use(mw.Tenant)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}

var _ = mw.Logger
`,
				"main_test.go": testFile,
			},
			want1905: true,
		},
		{
			name: "clobbered_exported_var",
			files: map[string]string{
				"mw/mw.go": mwFile,
				"main.go": `package main

import (
	"net/http"
	"example.com/testapp/mw"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setup(app *framework.App, noop func(http.Handler) http.Handler) {
	mw.Tenant = noop
	app.Use(mw.Tenant)
	app.Entity("projects", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "title"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
}
`,
				"main_test.go": testFile,
			},
			want1905: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runTreeContracts(t, tc.files, nil)
			got := hasDiagRule(rep, contracts.RuleTenantMisconfigured)
			if got != tc.want1905 {
				t.Fatalf("GOFASTR1905 = %v, want %v; diags: %+v", got, tc.want1905, rep.Diagnostics)
			}
		})
	}
}

func TestScreensOnUnknownOriginGroupsAreNotFlagged(t *testing.T) {
	testFile := "package main\nimport \"testing\"\nfunc TestWire(t *testing.T) {}\n"
	cases := []struct {
		name     string
		files    map[string]string
		want1906 bool
	}{
		{
			name: "param_field_and_cross_file_var_groups",
			files: map[string]string{
				"groups.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var adminGroup *app.ScreenGroup

func initGroups(site *app.App, layout app.LayoutFunc) {
	adminGroup = site.NewScreenGroup("/admin", layout, access.RequireRole("admin"))
}
`,
				"wire_admin.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

type server struct {
	admin *app.ScreenGroup
}

func wirePublic(site *app.App, layout app.LayoutFunc, comp app.Component) {
	admin := site.NewScreenGroup("/public", layout, nil)
	s := app.NewScreen("/public/info", comp)
	admin.Screen(s, nil)
}

func wireAdmin(admin *app.ScreenGroup, layout app.LayoutFunc, comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
	admin.Standalone().Screen(app.NewScreen("/admin/tenants", comp), nil)
	s := app.NewScreen("/admin/settings", comp)
	admin.Screen(s, nil)
	sub := admin.SubGroup("/billing", layout)
	sub.Screen(app.NewScreen("/admin/billing", comp), nil)
}

func (s *server) wireFields(comp app.Component) {
	s.admin.Screen(app.NewScreen("/admin/api-keys", comp), nil)
	adminGroup.Screen(app.NewScreen("/admin/audit-log", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: false,
		},
		{
			name: "assignment_in_block_updates_outer_group",
			files: map[string]string{
				"wire.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(site *app.App, layout app.LayoutFunc, comp app.Component, cond bool) {
	var admin *app.ScreenGroup
	if cond {
		admin = site.NewScreenGroup("/admin", layout, nil)
	}
	if admin != nil {
		admin.Screen(app.NewScreen("/admin/users", comp), nil)
	}
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "replacement_of_package_group_drops_previous_policy",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin *app.ScreenGroup

func initGroups(site *app.App, layout app.LayoutFunc) {
	admin = site.NewScreenGroup("/admin", layout, access.RequireRole("admin"))
}

func replace(site *app.App, layout app.LayoutFunc) {
	admin = site.NewScreenGroup("/admin", layout, nil)
}

func wire(comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "unrelated_policy_assignment_does_not_hide_unguarded_group",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin = app.NewScreenGroup("/admin", nil)

func unused() {
	admin = app.NewScreenGroup("/admin", nil, access.RequireRole("admin"))
}

func wire(comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "range_assignment_replaces_package_group",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin = app.NewScreenGroup("/admin", nil, access.RequireRole("admin"))

func replace() {
	for _, admin = range []*app.ScreenGroup{
		app.NewScreenGroup("/admin", nil),
		app.NewScreenGroup("/admin", nil, access.RequireRole("admin")),
	} {}
}

func wire(comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "closure_replaces_package_group",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin = app.NewScreenGroup("/admin", nil, access.RequireRole("admin"))

func replace() {
	func() { admin = app.NewScreenGroup("/admin", nil) }()
}

func wire(comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "empty_range_preserves_unguarded_group",
			files: map[string]string{
				"wire.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(comp app.Component) {
	admin := app.NewScreenGroup("/admin", nil)
	for _, admin = range []*app.ScreenGroup{} {}
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "package_group_policy_installed_in_init",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin = app.NewScreenGroup("/admin", nil)

func init() {
	admin.WithPolicy(access.RequireRole("admin"))
}

func wire(comp app.Component) {
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: false,
		},
		{
			name: "known_unguarded_subgroup_still_flagged",
			files: map[string]string{
				"wire.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(site *app.App, layout app.LayoutFunc, comp app.Component) {
	admin := site.NewScreenGroup("/admin", layout, nil)
	sub := admin.SubGroup("/billing", layout)
	sub.Screen(app.NewScreen("/admin/billing", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "known_unguarded_inline_subgroup_still_flagged",
			files: map[string]string{
				"wire.go": `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func wire(site *app.App, layout app.LayoutFunc, comp app.Component) {
	site.NewScreenGroup("/admin", layout, nil).Standalone().SubGroup("/keys", layout).
		Screen(app.NewScreen("/admin/api-keys", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "nested_guarded_shadow_does_not_mask_outer_unguarded_group",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

func wire(site *app.App, layout app.LayoutFunc, comp app.Component, cond bool) {
	admin := site.NewScreenGroup("/admin", layout, nil)
	s := app.NewScreen("/admin/leaked", comp)
	if cond {
		admin := site.NewScreenGroup("/admin", layout, access.RequireRole("admin"))
		s := app.NewScreen("/admin/guarded", comp)
		admin.Screen(s, nil)
	}
	admin.Screen(s, nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: true,
		},
		{
			name: "nested_unguarded_shadow_does_not_hide_guarded_pkg_group",
			files: map[string]string{
				"wire.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

var admin *app.ScreenGroup

func initGroups(site *app.App, layout app.LayoutFunc) {
	admin = site.NewScreenGroup("/admin", layout, access.RequireRole("admin"))
}

func wire(site *app.App, layout app.LayoutFunc, comp app.Component, cond bool) {
	if cond {
		admin := site.NewScreenGroup("/public", layout, nil)
		admin.Screen(app.NewScreen("/public/info", comp), nil)
	}
	admin.Screen(app.NewScreen("/admin/users", comp), nil)
}
`,
				"wire_test.go": testFile,
			},
			want1906: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runTreeContracts(t, tc.files, nil)
			got := hasDiagRule(rep, contracts.RuleUnguardedSensitiveGet)
			if got != tc.want1906 {
				t.Fatalf("GOFASTR1906 = %v, want %v; diags: %+v", got, tc.want1906, rep.Diagnostics)
			}
		})
	}
}

// Importing battery/email excuses an email's own HTML document, and nothing else in the file.
func TestEmailImportExcusesOnlyHTML(t *testing.T) {
	res := runTreeContracts(t, map[string]string{
		"reset.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/email"
)

func reset(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "session_token", Value: "abc", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	w.Header().Set("Content-Type", "text/event-stream")
	_ = email.Email{HTMLBody: "<!doctype html><html><body>Reset</body></html>"}
}
`,
	}, nil)
	for _, want := range []string{contracts.RuleHandrolledAuth, contracts.RuleHandrolledSSE} {
		if !hasDiagRule(res, want) {
			t.Errorf("%s did not fire beside a battery/email import: %+v", want, res.Diagnostics)
		}
	}
	if hasDiagRule(res, contracts.RuleHandrolledHTMLPage) {
		t.Error("an email body was reported as a hand-rolled page")
	}
}

const useGuardHead = `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	mw "github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func wire(app *framework.App, r *router.Router, h http.Handler, mine func(http.Handler) http.Handler, on bool) {
`

func TestUseGuardsItsRoutes(t *testing.T) {
	const both = "g.Get(\"/admin/billing\", h)\n g.Post(\"/admin/billing\", h)\n"
	for name, tc := range map[string]struct {
		body    string
		guarded bool
	}{
		"on the group":                    {`g := r.Group("/x"); g.Use(auth.RequireSession()); ` + both, true},
		"on the router":                   {`g := app.Router(); g.Use(auth.RequireSession()); ` + both, true},
		"on a parameter":                  {`g := r; r.Use(auth.RequireSession()); r.Get("/admin/billing", h); r.Post("/admin/billing", h); _ = g`, true},
		"on the parent":                   {`r.Use(auth.RequireRole("admin")); g := r.Group("/x").Group("/y"); ` + both, true},
		"on the parent, afterwards":       {`g := r.Group("/x"); ` + both + `; r.Use(auth.RequireSession())`, true},
		"on the app":                      {`app.Use(mine, auth.RequireAuth("/login")); g := app.Group("/x"); ` + both, true},
		"on the app's router":             {`app.Router().Use(auth.RequireSession()); g := app.Router(); ` + both, true},
		"in a chain":                      {`r.Use(mw.Chain(mw.RequestID(), auth.RequireSession())); g := r.Group("/x"); ` + both, true},
		"route in a nested block":         {`r.Use(auth.RequireSession()); if on { g := r.Group("/x"); ` + both + `}`, true},
		"chained from the group":          {`r.Use(auth.RequireSession()); r.Group("/x").Get("/admin/billing", h); r.Group("/x").Post("/admin/billing", h)`, true},
		"afterwards, past a loop's break": {`g := r.Group("/x"); ` + both + `; for { if on { break }; continue }; switch { case on: break }; g.Use(auth.RequireSession())`, true},
		"afterwards, past an inner label": {`g := r.Group("/x"); ` + both + `; inner: for { for { break inner } }; if on { goto next }; next: _ = on; g.Use(auth.RequireSession())`, true},
		"afterwards, past a closure":      {`g := r.Group("/x"); ` + both + `; f := func() { return }; _ = f; g.Use(auth.RequireSession())`, true},

		"not a guard":                   {`g := r.Group("/x"); g.Use(mw.RequestID()); ` + both, false},
		"a guard it cannot read":        {`g := r.Group("/x"); g.Use(mine); ` + both, false},
		"a scope check":                 {`g := r.Group("/x"); g.Use(auth.RequireScope("a")); ` + both, false},
		"only when switched on":         {`g := r.Group("/x"); if on { g.Use(auth.RequireSession()) }; ` + both, false},
		"on a sibling":                  {`o := r.Group("/o"); o.Use(auth.RequireSession()); g := r.Group("/x"); ` + both, false},
		"on a sub-group":                {`g := r.Group("/x"); s := g.Group("/s"); s.Use(auth.RequireSession()); ` + both, false},
		"on a group never kept":         {`g := r.Group("/x"); g.Group("/s").Use(auth.RequireSession()); ` + both, false},
		"on a variable of a name":       {`{ g := r.Group("/o"); g.Use(auth.RequireSession()) }; g := r.Group("/x"); ` + both, false},
		"in a closure":                  {`g := r.Group("/x"); f := func(g *router.Router) { g.Use(auth.RequireSession()) }; _ = f; ` + both, false},
		"in another func":               {"r.Use(auth.RequireSession())\n}\nfunc open(r *router.Router, h http.Handler) {\n r.Get(\"/admin/billing\", h)\n r.Post(\"/admin/billing\", h)", false},
		"before a new value":            {`g := r.Group("/x"); g.Use(auth.RequireSession()); g = r.Group("/y"); ` + both, false},
		"afterwards, past a return":     {`g := r.Group("/x"); ` + both + `; if on { return }; g.Use(auth.RequireSession())`, false},
		"afterwards, past a continue":   {`for { g := r.Group("/x"); ` + both + `; if on { continue }; g.Use(auth.RequireSession()) }`, false},
		"afterwards, past a break":      {`for { g := r.Group("/x"); ` + both + `; switch { case on: if on { break }; continue }; g.Use(auth.RequireSession()) }`, false},
		"afterwards, past a goto":       {`g := r.Group("/x"); ` + both + `; if on { goto done }; g.Use(auth.RequireSession()); done: _ = on`, false},
		"a return above it in its loop": {`g := r.Group("/x"); for i := 0; i < 2; i++ { if i == 1 { return }; ` + both + ` }; g.Use(auth.RequireSession())`, false},
		"a goto over the Use":           {`g := r.Group("/x"); if on { goto reg }; g.Use(auth.RequireSession()); reg: ` + both, false},
		"on the parent, past a return":  {`g := r.Group("/x"); ` + both + `; if on { return }; r.Use(auth.RequireSession())`, false},
	} {
		t.Run(name, func(t *testing.T) {
			ds := fixture(t, map[string]string{"main.go": useGuardHead + tc.body + "\n}\n"})
			for _, rule := range []string{contracts.RuleUnguardedMutation, contracts.RuleUnguardedSensitiveGet} {
				if tc.guarded {
					assertNot(t, ds, rule, name)
				} else {
					assertHas(t, ds, rule)
				}
			}
		})
	}
}

func TestPublicWordsAfterASensitiveOne(t *testing.T) {
	for pattern, want := range map[string]string{
		"/admin/metrics":           "admin",
		"/admin/docs":              "admin",
		"/admin/health":            "admin",
		"/admin/users/{id}/public": "admin",
		"/v1/users/{id}/public":    "users",
		"/settings/register":       "settings",
		"/docs/admin":              "",
		"/public/users":            "",
		"/v1/docs/billing":         "",
		"/health/admin":            "",
		"/metrics":                 "",
		"/admin/login":             "",
		"/admin/signin":            "",
		"/account/logout":          "",
		"/Admin/Login":             "",
		"/signup/account":          "",
		"/admin/orders":            "admin",
	} {
		got := ""
		for _, d := range fixture(t, map[string]string{"main.go": useGuardHead + `r.Get("` + pattern + `", h)` + "\n}\n"}) {
			if d.RuleID == contracts.RuleUnguardedSensitiveGet {
				got = d.Evidence["segment"]
			}
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", pattern, got, want)
		}
	}
}

func TestAuthCookiesMatchWholeWords(t *testing.T) {
	cookie := func(name string) string {
		return `package main

import "net/http"

func set(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "` + name + `", Value: "1", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}
`
	}
	for name, want := range map[string]bool{
		"sidebar_collapsed": false, "author_filter": false, "residence": false, "tokenizer.mode": false, "side-nav": false,
		"sid": true, "connect.sid": true, "session_id": true, "app-session": true, "access_token": true,
		"refresh_token": true, "auth": true, "my.JWT": true, "__Host-session": true, "Auth-Token": true,
		"sessionid": true, "PHPSESSID": true, "JSESSIONID": true, "authToken": true, "sessionToken": true,
		"userSession": true, "appSession": true, "authSession": true, "JWTToken": true, "JSessionID": true,
		"sideNav": false, "isAuthor": false, "TokenizerMode": false, "sessionsSeen": false,
	} {
		ds := fixture(t, map[string]string{"main.go": cookie(name)})
		if want {
			t.Run(name, func(t *testing.T) { assertHas(t, ds, contracts.RuleHandrolledAuth) })
		} else {
			assertNot(t, ds, contracts.RuleHandrolledAuth, name)
		}
	}
}

func TestHandrolledAuthAndJobShapesNameWhatTheyFound(t *testing.T) {
	for _, tc := range []struct {
		name, rule, src, message, evidenceKey, evidence string
	}{
		{"jwt import", contracts.RuleHandrolledAuth, "package main\nimport jwt \"github.com/golang-jwt/jwt/v5\"\nvar _ = jwt.New\n",
			"imports github.com/golang-jwt/jwt directly", "import", "github.com/golang-jwt/jwt/v5"},
		{"login route", contracts.RuleHandrolledAuth, routerFile(`r.Get("/login", nil); r.Post("/logins", nil); r.Post("/api/Login/", nil)`),
			"hand-written POST /api/Login/ route", "route", "/api/Login/"},
		{"ticker loop", contracts.RuleHandrolledBackgroundJob, "package main\nimport \"time\"\nfunc poll() { for range time.Tick(time.Minute) {} }\n",
			"unmanaged `time.Tick` loop", "pattern", "time.Tick"},
	} {
		d := assertOne(t, fixture(t, map[string]string{"main.go": tc.src}), tc.rule, tc.message)
		if d.Evidence[tc.evidenceKey] != tc.evidence {
			t.Errorf("%s: evidence = %v, want %s=%s", tc.name, d.Evidence, tc.evidenceKey, tc.evidence)
		}
	}
	for name, src := range map[string]string{
		"a lookalike import":  "package main\nimport jwt \"github.com/golang-jwt/jwtlike\"\nvar _ = jwt.New\n",
		"a scheduled ticker":  "package main\nimport (\"time\"; \"github.com/DonaldMurillo/gofastr/framework/cron\")\nvar _ = cron.New\nfunc poll() { for range time.Tick(time.Minute) {} }\n",
		"a GET login screen":  routerFile(`r.Get("/login", nil)`),
		"another time helper": "package main\nimport \"time\"\nfunc wait() { <-time.After(time.Minute) }\n",
	} {
		ds := fixture(t, map[string]string{"main.go": src})
		assertNot(t, ds, contracts.RuleHandrolledAuth, name)
		assertNot(t, ds, contracts.RuleHandrolledBackgroundJob, name)
	}
}

func TestWebhookVerificationFollowsMethodAndImportedHandlers(t *testing.T) {
	const verified = "import (\"crypto/hmac\"; \"net/http\")\nvar _ = hmac.Equal\nvar _ = http.NotFound\n"
	ds := fixture(t, map[string]string{
		"routes.go": "package main\nimport (\"example.com/app/hooks\"; \"github.com/DonaldMurillo/gofastr/core/router\")\n" +
			"func wire(r *router.Router, rc *receiver) {\n" +
			"\tr.Post(\"/webhooks/method\", rc.Handle)\n" +
			"\tr.Post(\"/webhooks/imported\", hooks.Receive)\n" +
			"\tr.Post(\"/webhooks/unsigned\", rc.Unsigned)\n" +
			"\tr.Post(\"/webhooks/plain\", hooks.Plain)\n}\n",
		"receiver.go":      "package main\n" + verified + "type receiver struct{}\nfunc (rc *receiver) Handle(w http.ResponseWriter, r *http.Request) {}\n",
		"unsigned.go":      "package main\nimport \"net/http\"\nfunc (rc *receiver) Unsigned(w http.ResponseWriter, r *http.Request) {}\n",
		"decoy.go":         "package main\n" + verified + "func Unsigned() {}\n",
		"hooks/receive.go": "package hooks\n" + verified + "func Receive(w http.ResponseWriter, r *http.Request) {}\n",
		"hooks/plain.go":   "package hooks\nimport \"net/http\"\nfunc Plain(w http.ResponseWriter, r *http.Request) {}\n",
	})
	var got []string
	for _, d := range countRule(t, ds, contracts.RuleUnverifiedWebhook) {
		got = append(got, d.Evidence["pattern"])
	}
	slices.Sort(got)
	if want := []string{"/webhooks/plain", "/webhooks/unsigned"}; !slices.Equal(got, want) {
		t.Errorf("unverified webhooks = %v, want %v", got, want)
	}
}

func TestWebhookVerificationFollowsAWrappedHandler(t *testing.T) {
	const verified = "import (\"crypto/hmac\"; \"net/http\")\nvar _ = hmac.Equal\n"
	ds := fixture(t, map[string]string{
		"routes.go": "package main\nimport (\"net/http\"; \"github.com/DonaldMurillo/gofastr/core/router\")\n" +
			"func wire(r *router.Router) {\n" +
			"\tr.Post(\"/webhooks/wrapped\", logged(receive))\n" +
			"\tr.Post(\"/webhooks/converted\", http.HandlerFunc(receive))\n" +
			"\tr.Post(\"/webhooks/signed-wrapper\", signed(plain))\n" +
			"\tr.Post(\"/webhooks/wrapped-plain\", logged(plain))\n}\n",
		"logged.go":  "package main\nimport \"net/http\"\nfunc logged(h http.HandlerFunc) http.HandlerFunc { return h }\n",
		"signed.go":  "package main\n" + verified + "func signed(h http.HandlerFunc) http.HandlerFunc { return h }\n",
		"receive.go": "package main\n" + verified + "func receive(w http.ResponseWriter, r *http.Request) {}\n",
		"plain.go":   "package main\nimport \"net/http\"\nfunc plain(w http.ResponseWriter, r *http.Request) {}\n",
	})
	var got []string
	for _, d := range countRule(t, ds, contracts.RuleUnverifiedWebhook) {
		got = append(got, d.Evidence["pattern"])
	}
	slices.Sort(got)
	if want := []string{"/webhooks/wrapped-plain"}; !slices.Equal(got, want) {
		t.Errorf("unverified webhooks = %v, want %v", got, want)
	}
}
