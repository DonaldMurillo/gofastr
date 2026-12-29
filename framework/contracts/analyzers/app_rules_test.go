package analyzers_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
)

// --- permission names (GOFASTR1305) ---

func permApp(register, body string) string {
	return "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/access\"; \"github.com/DonaldMurillo/gofastr/framework/entity\")\n" +
		"var _ = entity.EntityConfig{}\nvar _ = framework.AccessControl{}\nfunc wire(ctx context.Context, p *access.RolePolicy) {\n\t" + register + "\n\t" + body + "\n}\n"
}

func TestUnregisteredPermInAccessBlock(t *testing.T) {
	ds := fixture1(t, "main.go", permApp(`p.Register("plans:write", "plans:admin")`, `_ = framework.AccessControl{Create: "plans:wirte", Delete: "plans:admin"}`))
	assertOne(t, ds, contracts.RuleUnregisteredPermission, `"plans:wirte"`, `"plans:write"`)
}
func TestUnregisteredPermInChecks(t *testing.T) {
	for _, check := range []string{
		`_ = access.RequirePermission("plans:wirte")`, `_ = access.Can(ctx, "plans:wirte")`,
		`_ = access.CanResource(ctx, "plans:wirte", access.Ref{})`, `_ = entity.Transition{Permission: "plans:wirte"}`,
		`_ = entity.ScopeConfig{CrossOwnerRead: "plans:wirte"}`, `_ = entity.ReadScopeConfig{Unrestricted: "plans:wirte"}`,
	} {
		t.Run(check, func(t *testing.T) {
			assertHas(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, check)), contracts.RuleUnregisteredPermission)
		})
	}
}
func TestRegisteredPermViaVarAndConst(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go": permApp("p.Register(caps...)\np.Register(PlansAdmin)", "_ = framework.AccessControl{Create: \"plans:write\", Delete: PlansAdmin}\n_ = access.Can(ctx, PlansAdmin)"),
		"caps.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nconst PlansAdmin access.Permission = \"plans:admin\"\nvar caps = []access.Permission{\"plans:write\"}\n",
	})
	assertNot(t, ds, contracts.RuleUnregisteredPermission, "all registered")
}
func TestUnregisteredPermViaConst(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": permApp(`p.Register("plans:write")`, `_ = access.Can(ctx, PlansWrite)`), "caps.go": "package main\nconst PlansWrite = \"plans:wirte\"\n"}), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermNeedsARegistry(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(``, `_ = framework.AccessControl{Create: "plans:wirte"}`)), contracts.RuleUnregisteredPermission, "no registry")
}
func TestUnregisteredPermPerBinary(t *testing.T) {
	ds := fixture(t, map[string]string{
		"cmd/appa/main.go": permApp(`p.Register("plans:write")`, ``),
		"cmd/appb/main.go": permApp(`p.Register("orders:read")`, `_ = framework.AccessControl{Create: "plans:write"}`),
		"cmd/appc/main.go": permApp(``, `_ = framework.AccessControl{Create: "plans:wirte"}`),
	})
	if d := assertOne(t, ds, contracts.RuleUnregisteredPermission); !strings.Contains(d.File, "appb") {
		t.Errorf("got %s, want appb", d.File)
	}
}
func TestUnregisteredPermIgnoresOtherRegister(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`d.Register("orders", "plans")`, `_ = framework.AccessControl{Create: "plans:wirte"}`)), contracts.RuleUnregisteredPermission, "not policy")
}
func TestUnregisteredPermUnreadRegistry(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp("p.Register(\"plans:write\")\np.Register(loadCaps()...)", `_ = framework.AccessControl{Delete: "plans:admin"}`)), contracts.RuleUnregisteredPermission, "unread")
}
func TestUnregisteredPermOnlyAccessFields(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, `_ = cache.Options{Read: "plans:wirte"}`)), contracts.RuleUnregisteredPermission, "not AccessControl")
}
func TestUnregisteredPermPackageConst(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":           "package main\nimport (\"github.com/DonaldMurillo/gofastr/framework/access\"; _ \"example.com/app/entities\")\nfunc wire(p *access.RolePolicy) { p.Register(\"plans:write\") }\n",
		"perms/perms.go":    "package perms\nconst PlansWrite = \"plans:wirte\"\n",
		"entities/plans.go": "package entities\nimport (\"example.com/app/perms\"; \"github.com/DonaldMurillo/gofastr/framework\")\nvar Plans = framework.AccessControl{Create: perms.PlansWrite}\n",
	})
	if d := assertHas(t, ds, contracts.RuleUnregisteredPermission); !strings.Contains(d.File, "entities") {
		t.Errorf("got %s", d.File)
	}
}
func TestUnregisteredPermViaSpread(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": permApp(`p.Register(caps...)`, `_ = access.Can(ctx, "plans:wirte")`), "caps.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nvar caps = []access.Permission{\"plans:write\"}\n"}), contracts.RuleUnregisteredPermission)
}
func TestRegisteredPermPartialSlice(t *testing.T) {
	for name, caps := range map[string]string{"const element": `var caps = []access.Permission{"plans:write", PlansAdmin}`, "unread element": `var caps = []access.Permission{"plans:write", loadOne()}`} {
		t.Run(name, func(t *testing.T) {
			ds := fixture(t, map[string]string{"main.go": permApp(`p.Register(caps...)`, `_ = access.Can(ctx, "plans:admin")`), "caps.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nconst PlansAdmin = \"plans:admin\"\n" + caps + "\n"})
			assertNot(t, ds, contracts.RuleUnregisteredPermission, "registered or unread")
		})
	}
}
func TestUnregisteredPermFacadeUnread(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework\")\nfunc wire(ctx context.Context) { pol := framework.NewRolePolicy(); pol.Register(\"plans:write\"); pol.Register(loadCaps()...); _ = framework.Can(ctx, \"plans:admin\") }\n"), contracts.RuleUnregisteredPermission, "facade unread")
}
func TestUnregisteredPermLocalShadow(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": permApp(`p.Register("plans:write")`, "PlansWrite := os.Getenv(\"CAP\")\n_ = access.Can(ctx, PlansWrite)"), "caps.go": "package main\nconst PlansWrite = \"plans:wirte\"\n"}), contracts.RuleUnregisteredPermission, "local shadow")
}
func TestUnregisteredPermOtherRegisterShaped(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`events.Register("jobs:run")`, `_ = access.Can(ctx, "plans:write")`)), contracts.RuleUnregisteredPermission, "other Register")
}
func TestUnregisteredPermSharedPackage(t *testing.T) {
	bin := func(caps string) string {
		return "package main\nimport (\"github.com/DonaldMurillo/gofastr/framework/access\"; _ \"example.com/app/entities\")\nfunc wire(p *access.RolePolicy) { p.Register(" + caps + ") }\n"
	}
	ds := fixture(t, map[string]string{
		"cmd/appa/main.go":   bin(`"plans:write", "orders:read"`),
		"cmd/appb/main.go":   bin(`"plans:write"`),
		"entities/orders.go": "package entities\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nvar Orders = framework.AccessControl{Read: \"orders:read\"}\n",
	})
	if d := assertHas(t, ds, contracts.RuleUnregisteredPermission); !strings.Contains(d.Evidence["binary"], "appb") {
		t.Errorf("binary = %q", d.Evidence["binary"])
	}
}
func TestUnregisteredPermColonless(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", permApp(`p.Register("admin")`, `_ = access.RequirePermission("admn")`)), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermConstExpr(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": permApp(`p.Register(plans + ":write")`, `_ = access.Can(ctx, (plans + ":wirte"))`), "caps.go": "package main\nconst plans = \"plans\"\n"}), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermPolicyReceivers(t *testing.T) {
	for name, src := range map[string]string{
		"facade ctor":  `func wire(ctx context.Context) { pol := framework.NewRolePolicy(); pol.Register("plans:write"); _ = framework.Can(ctx, "plans:wirte") }`,
		"struct field": `type server struct{ policy *framework.RolePolicy }; func (s *server) wire(ctx context.Context) { s.policy.Register("plans:write"); _ = framework.Can(ctx, "plans:wirte") }`,
	} {
		t.Run(name, func(t *testing.T) {
			assertHas(t, fixture1(t, "main.go", "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework\")\n"+src+"\n"), contracts.RuleUnregisteredPermission)
		})
	}
}
func TestUnregisteredPermUnplacedRegister(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp("p.Register(\"plans:write\")\npolicyFor(ctx).Register(\"plans:admin\")", `_ = access.Can(ctx, "plans:admin")`)), contracts.RuleUnregisteredPermission, "unplaced")
}
func TestUnregisteredPermOtherCanAndField(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, "_ = acl.Can(ctx, \"plans:wirte\")\n_ = ui.Button{Permission: \"edit\"}")), contracts.RuleUnregisteredPermission, "not a check")
}
func TestUnregisteredPermAppStructField(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, "_ = cron.Job{Permission: \"cron:run\"}\n_ = []cron.Job{{Permission: \"cron:run\"}}")), contracts.RuleUnregisteredPermission, "cron.Job")
}
func TestUnregisteredPermElidedElement(t *testing.T) {
	for _, check := range []string{`_ = []entity.Transition{{Key: "go", Permission: "plans:wirte"}}`, `_ = []*entity.Transition{{Permission: "plans:wirte"}}`, `_ = map[string]entityui.Action{"go": {Permission: "plans:wirte"}}`} {
		t.Run(check, func(t *testing.T) {
			assertHas(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, check)), contracts.RuleUnregisteredPermission)
		})
	}
}
func TestUnregisteredPermWithoutAGoModule(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"go.mod": "", "main.go": permApp(`p.Register("plans:write")`, `_ = access.Can(ctx, "plans:wirte")`)}), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermTypedOtherRegister(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go": permApp("p.Register(\"plans:write\")\nvar reg *battery.Registry\nreg.Register(b, deps...)", `_ = access.Can(ctx, "plans:wirte")`),
		"app.go":  "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nvar _ access.Permission\ntype App struct{ Batteries *battery.Registry }\nfunc (a *App) mount(b any, deps []string) { a.Batteries.Register(b, deps...) }\n",
	})
	assertHas(t, ds, contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermOwnFrameworkPkg(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework/access\"; framework \"example.com/app/framework\")\nfunc wire(ctx context.Context, p *access.RolePolicy) { p.Register(\"plans:write\"); _ = framework.Can(ctx, \"billing:run\") }\n"), contracts.RuleUnregisteredPermission, "own framework")
}
func TestUnregisteredPermNameReusedLater(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, "_ = access.Can(ctx, \"plans:wirte\")\n}\nfunc other(p *strings.Builder) { p.Reset()")), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermRegistryShapes(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"local in spread literal": {"main.go": permApp("C := access.Permission(\"plans:admin\")\np.Register([]access.Permission{\"plans:write\", C}...)", `_ = access.Can(ctx, "plans:admin")`), "caps.go": "package main\nconst C = \"plans:write\"\n"},
		"appended in init":        {"main.go": permApp(`p.Register(caps...)`, `_ = access.Can(ctx, "plans:admin")`), "caps.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nvar caps = []access.Permission{\"plans:write\"}\nfunc init() { caps = append(caps, \"plans:admin\") }\n"},
		"import-free file":        {"main.go": "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework/access\")\nvar p = access.NewRolePolicy()\nfunc wire(ctx context.Context) { p.Register(\"plans:write\"); _ = access.Can(ctx, \"plans:admin\") }\n", "extra.go": "package main\nfunc init() { p.Register(\"plans:admin\") }\n"},
		"method value":            {"main.go": permApp("p.Register(\"plans:write\")\nregister := p.Register\nregister(\"plans:admin\")", `_ = access.Can(ctx, "plans:admin")`)},
		"interface receiver":      {"main.go": permApp("p.Register(\"plans:write\")\nvar r interface{ Register(...access.Permission) } = p\nr.Register(\"plans:admin\")", `_ = access.Can(ctx, "plans:admin")`)},
		"embedded policy":         {"main.go": permApp("p.Register(\"plans:write\")\nw := Wrapped{p}\nw.Register(\"plans:admin\")", `_ = access.Can(ctx, "plans:admin")`), "wrap.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\ntype Wrapped struct{ *access.RolePolicy }\n"},
		"build-tag twins":         {"main.go": permApp(`p.Register("plans:write", C)`, `_ = access.Can(ctx, "plans:admin")`), "a.go": "//go:build !tools\n\npackage main\nconst C = \"plans:admin\"\n", "z.go": "//go:build tools\n\npackage main\nconst C = \"tools:read\"\n"},
	} {
		t.Run(name, func(t *testing.T) { assertNot(t, fixture(t, files), contracts.RuleUnregisteredPermission, name) })
	}
}
func TestUnregisteredPermReassignedOther(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", permApp("p.Register(\"plans:write\")\nvar r *events.Bus\nr = events.New()\nr.Register(\"events:ready\")", `_ = access.Can(ctx, "plans:wirte")`)), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermNewOtherRegister(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", permApp("p.Register(\"plans:write\")\nr := new(events.Bus)\nr.Register(\"events:ready\")", `_ = access.Can(ctx, "plans:wirte")`)), contracts.RuleUnregisteredPermission)
}
func TestUnregisteredPermOwnAccessControl(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": permApp(`p.Register("plans:write")`, ``), "acl.go": "package main\ntype AccessControl struct{ Read string }\nvar _ = AccessControl{Read: \"doors:open\"}\n"}), contracts.RuleUnregisteredPermission, "own AccessControl")
}
func TestUnregisteredPermMutatedVar(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": permApp(`p.Register("plans:write", extra)`, `_ = access.Can(ctx, "plans:admin")`), "caps.go": "package main\nvar extra = \"plans:read\"\nfunc init() { extra = \"plans:admin\" }\n"}), contracts.RuleUnregisteredPermission, "mutated var")
}
func TestRegisteredPermViaImportedPolicy(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":          "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework/access\"; _ \"example.com/app/plugin\")\nfunc check(ctx context.Context) { _ = access.Can(ctx, \"plans:admin\") }\n",
		"auth/auth.go":     "package auth\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nvar Policy = access.NewRolePolicy()\nfunc init() { Policy.Register(\"plans:write\") }\n",
		"plugin/plugin.go": "package plugin\nimport \"example.com/app/auth\"\nfunc init() { auth.Policy.Register(\"plans:admin\") }\n",
	})
	assertNot(t, ds, contracts.RuleUnregisteredPermission, "imported policy")
}
func TestRegisteredPermImportedVarMutated(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":          "package main\nimport (\"context\"; \"example.com/app/perms\"; \"github.com/DonaldMurillo/gofastr/framework/access\"; _ \"example.com/app/plugin\")\nfunc wire(ctx context.Context, p *access.RolePolicy) { p.Register(perms.All...); _ = access.Can(ctx, \"plans:admin\") }\n",
		"perms/perms.go":   "package perms\nvar All = []string{\"plans:write\"}\n",
		"plugin/plugin.go": "package plugin\nimport \"example.com/app/perms\"\nfunc init() { perms.All = append(perms.All, \"plans:admin\") }\n",
	})
	assertNot(t, ds, contracts.RuleUnregisteredPermission, "mutated imported var")
}

// --- prefix boundary (GOFASTR1006) ---

func TestPrefixWithoutSegmentBoundaryIsReported(t *testing.T) {
	ds := fixture1(t, "stability.go", "package stability\nimport \"strings\"\ntype rule struct{ prefix, tier string }\nfunc Classify(importPath string, manifest []rule) (string, bool) { rel := strings.TrimPrefix(importPath, \"github.com/DonaldMurillo/gofastr/\"); for _, r := range manifest { if strings.HasPrefix(rel, r.prefix) { return r.tier, true } }; return \"\", false }\n")
	assertOne(t, ds, contracts.RulePrefixSegmentBoundary, "HasPrefix(rel, r.prefix)", "cmdline")
}
func TestPrefixSegmentBoundaryFixIsQuiet(t *testing.T) {
	ds := fixture1(t, "stability.go", "package stability\nimport \"strings\"\ntype rule struct{ prefix, tier string }\nfunc Classify(importPath string, manifest []rule) (string, bool) { rel := strings.TrimPrefix(importPath, \"github.com/DonaldMurillo/gofastr/\"); for _, r := range manifest { root := strings.TrimSuffix(r.prefix, \"/\"); if rel == root || strings.HasPrefix(rel, root+\"/\") { return r.tier, true } }; return \"\", false }\n")
	assertNot(t, ds, contracts.RulePrefixSegmentBoundary, "bounded")
}
func TestPrefixBoundaryFiresOnUnrelatedSites(t *testing.T) {
	ds := fixture(t, map[string]string{
		"edge/tenant.go": "package tenant\nimport \"strings\"\nfunc ownsRoute(routePath, mount string) bool { return strings.HasPrefix(routePath, mount) }\n",
		"docs/scope.go":  "package docs\nimport (\"net/url\"; \"strings\")\ntype scope struct{ docKey string }\nfunc (s scope) covers(u *url.URL) bool { return strings.HasPrefix(u.Path, s.docKey) }\n",
	})
	assertCount(t, ds, contracts.RulePrefixSegmentBoundary, 2)
}
func TestPrefixBoundaryNarrowedLiteralsAndConstants(t *testing.T) {
	ds := fixture1(t, "narrow.go", "package main\nimport \"strings\"\nconst runtimePrefix = \"/__gofastr/runtime/\"\nconst tokenNamespace = \"btk_\"\nconst firstSegment = \"cmd\"\n"+
		"func namespaced(key, prefix string) bool { return strings.HasPrefix(key, tokenNamespace) || strings.HasPrefix(key, \"screen_\") || strings.HasPrefix(prefix, \"v\") }\n"+
		"func literalShape(importPath string) bool {\n\treturn strings.HasPrefix(importPath, \"cmd\") ||\n\t\tstrings.HasPrefix(importPath, firstSegment)\n}\n"+
		"func literalRel(rel string) bool { return strings.HasPrefix(rel, \"cmd\") }\n"+
		"func scoped(path string) bool { return strings.HasPrefix(path, \"/_gofastr/doc\") }\n"+
		"func dyn(path, mount string) bool { return strings.HasPrefix(path, mount) }\n")
	assertCount(t, ds, contracts.RulePrefixSegmentBoundary, 5)
}
func TestPrefixBoundaryResolvesSamePackageConstantsFromOtherFiles(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"consts.go": "package main\nconst docPrefix = \"/__gofastr/doc/\"\n", "scope.go": "package main\nimport \"strings\"\nfunc inScope(docPath string) bool { return strings.HasPrefix(docPath, docPrefix) }\n"}), contracts.RulePrefixSegmentBoundary, "cross-file const")
}
func TestPrefixBoundarySparesRepoIdioms(t *testing.T) {
	ds := fixture(t, map[string]string{
		"gen/gen.go": "package gen\nimport (\"path/filepath\"; \"strings\")\nfunc hasNewScreens(w []struct{ name string }) bool { for _, f := range w { if strings.HasPrefix(filepath.ToSlash(f.name), \"screen_\") { return true } }; return false }\n",
		"iso/iso.go": "package iso\nimport \"strings\"\nfunc sqliteDSN(dsn string) string { path := dsn; if strings.HasPrefix(path, \"file:\") { path = strings.TrimPrefix(path, \"file:\") }; return path }\n",
	})
	assertNot(t, ds, contracts.RulePrefixSegmentBoundary, "repo idioms")
}
func TestPrefixBoundaryStaysSilentOnBoundPrefixes(t *testing.T) {
	assertNot(t, fixture1(t, "bounded.go", "package main\nimport \"strings\"\nfunc check(rel, root, digest string) bool { return rel == root || strings.HasPrefix(rel, \"internal/\") || strings.HasPrefix(rel, \"/\") || strings.HasPrefix(rel, root+\"/\") || strings.HasPrefix(digest, \"$argon2id$\") }\n"), contracts.RulePrefixSegmentBoundary, "bounded")
}
func TestPrefixBoundaryIgnoresTestFiles(t *testing.T) {
	assertNot(t, fixture1(t, "classify_test.go", "package stability\nimport (\"strings\"; \"testing\")\nfunc TestClassify(t *testing.T) { for _, r := range []string{\"cmd\"} { _ = strings.HasPrefix(\"cmdline/tools\", r) } }\n"), contracts.RulePrefixSegmentBoundary, "test file")
}
func TestPrefixBoundaryEveryAssignmentMustBeALiteral(t *testing.T) {
	ds := fixture1(t, "stale.go", "package main\nimport \"strings\"\nfunc under(path, prefix string) bool { if prefix == \"\" { prefix = \"/api/\" }; return strings.HasPrefix(path, prefix) }\nfunc reassigned(path, base string) bool { local := \"/api/\"; if base != \"\" { local = base }; return strings.HasPrefix(path, local) }\n")
	assertCount(t, ds, contracts.RulePrefixSegmentBoundary, 2)
}
func TestPrefixBoundaryAPIKeyPrefixChecksAreNotPaths(t *testing.T) {
	assertNot(t, fixture1(t, "keyed.go", "package main\nimport \"strings\"\nfunc a(apiKey, expectedKeyPrefix string) bool { return strings.HasPrefix(apiKey, expectedKeyPrefix) }\nfunc b(token, tokenPrefix string) bool { return strings.HasPrefix(token, tokenPrefix) }\n"), contracts.RulePrefixSegmentBoundary, "keys/tokens")
}
func TestPrefixBoundaryConcatenationNeedsRightmostBoundary(t *testing.T) {
	ds := fixture1(t, "concat.go", "package main\nimport (\"os\"; \"path/filepath\"; \"strings\")\nconst slash = \"/\"\n"+
		"func a(path, root, leaf string) bool { return strings.HasPrefix(path, root+leaf) }\n"+
		"func b(path, root, sep string) bool { return strings.HasPrefix(path, root+sep) }\n"+
		"func c(rel, root string) bool { return strings.HasPrefix(rel, root+\"/\") }\n"+
		"func d(rel, root string) bool { return strings.HasPrefix(rel, root+slash) }\n"+
		"func e(path, base string) bool { return strings.HasPrefix(path, base+string(os.PathSeparator)) }\n"+
		"func f(rel, root string) bool { sep := string(filepath.Separator); return strings.HasPrefix(rel, root+sep) }\n"+
		"func g(rel, root, cfgSep string) bool { sep := cfgSep; if sep == \"\" { sep = string(filepath.Separator) }; return strings.HasPrefix(rel, root+sep) }\n")
	assertCount(t, ds, contracts.RulePrefixSegmentBoundary, 3)
}
func TestPrefixBoundaryNeutrallyNamedVariablesAreOutOfReach(t *testing.T) {
	assertNot(t, fixture1(t, "neutral.go", "package main\nimport \"strings\"\nfunc under(s, p string) bool { return strings.HasPrefix(s, p) }\n"), contracts.RulePrefixSegmentBoundary, "neutral")
}
func TestPrefixBoundaryPackageConstantsDoNotCrossDirectories(t *testing.T) {
	ds := fixture(t, map[string]string{
		"alpha/alpha.go": "package main\nimport \"strings\"\nconst base = \"/api/users\"\nfunc underAlpha(routePath string) bool { return strings.HasPrefix(routePath, base) }\n",
		"beta/beta.go":   "package main\nimport \"strings\"\nconst base = \"/v1/\"\nfunc underBeta(assetPath string) bool { return strings.HasPrefix(assetPath, base) }\n",
	})
	assertOne(t, ds, contracts.RulePrefixSegmentBoundary, "HasPrefix(routePath, base)")
}
func TestPrefixBoundaryConflictingBuildTagVariantsAreDynamic(t *testing.T) {
	ds := fixture(t, map[string]string{
		"tags/asset_unix.go":    "//go:build !windows\n\npackage tags\nimport \"strings\"\nconst assetBase = \"/assets/img\"\nfunc underUnix(routePath string) bool { return strings.HasPrefix(routePath, assetBase) }\n",
		"tags/asset_windows.go": "//go:build windows\n\npackage tags\nimport \"strings\"\nconst assetBase = \"/assets/\"\nfunc underWindows(assetPath string) bool { return strings.HasPrefix(assetPath, assetBase) }\n",
	})
	assertCount(t, ds, contracts.RulePrefixSegmentBoundary, 2)
	same := fixture(t, map[string]string{
		"agree/prefix_unix.go":    "//go:build !windows\n\npackage agree\nimport \"strings\"\nconst assetBase = \"/assets/\"\nfunc underUnix(assetPath string) bool { return strings.HasPrefix(assetPath, assetBase) }\n",
		"agree/prefix_windows.go": "//go:build windows\n\npackage agree\nimport \"strings\"\nconst assetBase = \"/assets/\"\nfunc underWindows(assetPath string) bool { return strings.HasPrefix(assetPath, assetBase) }\n",
	})
	assertNot(t, same, contracts.RulePrefixSegmentBoundary, "same literal")
}

// --- testing rules (GOFASTR110x) ---

func testingRun(t *testing.T, cfg *contracts.Config, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	return fixtureWith(t, cfg, contracts.RunOptions{Analyzers: []string{"testing"}}, files)
}

func coverageFloorConfig(minimum float64) *contracts.Config {
	cfg := contracts.DefaultConfig()
	cfg.Coverage.Minimum = minimum
	cfg.Coverage.MinimumSet = true
	return cfg
}

const entitySource = "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nfunc wire(app *framework.App) { app.Entity(\"posts\", framework.EntityConfig{}); app.Entity(\"orders\", framework.EntityConfig{}) }\n"

func TestSkipLanePhraseInCommentDoesNotHideDebt(t *testing.T) {
	b, err := os.ReadFile("testdata/review/debt_test.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	d := assertOne(t, testingRun(t, contracts.DefaultConfig(), map[string]string{"debt_test.go": string(b)}), contracts.RuleDisabledTest)
	if d.Line != 6 || d.File != "debt_test.go" {
		t.Fatalf("got %+v", d)
	}
}
func TestConcatenatedSkipReasons(t *testing.T) {
	b, err := os.ReadFile("testdata/review/concat-debt_test.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	hs := assertCount(t, testingRun(t, contracts.DefaultConfig(), map[string]string{"debt_test.go": string(b)}), contracts.RuleDisabledTest, 3)
	for i, line := range []int{4, 7, 10} {
		if hs[i].Line != line {
			t.Errorf("line=%d, want %d", hs[i].Line, line)
		}
	}
}
func TestPermissionCoverageUsesResolvedAccessChecks(t *testing.T) {
	src := "package app\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nconst edit = \"orders:\" + \"edit\"\ntype foreign struct{}\nfunc (foreign) Can(any, string) bool { return true }\nfunc check(other foreign) {\n\taccess.CanResource(nil, \"orders:read\", access.Ref{})\n\taccess.Can(nil, edit)\n\taccess.CanResourceExact(nil, \"orders:view\", access.Ref{})\n\tother.Can(nil, \"orders:unrelated\")\n}\n"
	hs := countRule(t, testingRun(t, contracts.DefaultConfig(), map[string]string{"app.go": src, ".gofastr/semantic-coverage.json": `{"version":1,"permissions":["orders:view"]}`}), contracts.RulePermissionNotExercised)
	var names []string
	for _, h := range hs {
		names = append(names, h.Evidence["permission"])
	}
	if strings.Join(names, ", ") != "orders:read, orders:edit" {
		t.Fatalf("got %v", names)
	}
}
func TestLaneFixtureRunsOutsideShortMode(t *testing.T) {
	b, err := os.ReadFile("testdata/review/debt_test.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "lane_test.go")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		short bool
		want  string
	}{{false, "pass"}, {true, "skip"}} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		args := []string{"test", "-json", "-count=1", file, "-run=^TestLane$"}
		if tc.short {
			args = append(args, "-short")
		}
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !strings.Contains(string(out), `"Action":"`+tc.want+`"`) {
			t.Fatalf("short=%v err=%v out=%s", tc.short, err, out)
		}
	}
}
func TestUnexercisedEntityIsReported(t *testing.T) {
	d := assertHas(t, hookFixture(t, entitySource, `{"version":1,"routes":{},"entities":{},"hooks":{}}`), contracts.RuleEntityNotExercised)
	if (!strings.Contains(d.Message, "posts") && !strings.Contains(d.Message, "orders")) || d.Evidence["entity"] == "" {
		t.Errorf("unexpected: %+v", d)
	}
}
func TestExercisedEntityIsNotReported(t *testing.T) {
	ds := hookFixture(t, entitySource, `{"version":1,"routes":{},"entities":{"posts":["create"]},"hooks":{}}`)
	assertOne(t, ds, contracts.RuleEntityNotExercised, "orders")
}
func TestCoverageBelowFloorIsReported(t *testing.T) {
	ds := testingRun(t, coverageFloorConfig(80), map[string]string{"main.go": "package main\nfunc main() {}\n", "coverage.out": "mode: set\nexample.com/app/main.go:3.1,5.2 2 1\nexample.com/app/main.go:7.1,9.2 8 0\n"})
	d := assertOne(t, ds, contracts.RuleCoverageBelowMinimum, "below the configured floor")
	if d.Evidence["actual"] != "20.00" || d.Evidence["minimum"] != "80.00" {
		t.Errorf("evidence = %v", d.Evidence)
	}
}
func TestCoverageAtFloorIsClean(t *testing.T) {
	ds := testingRun(t, coverageFloorConfig(80), map[string]string{
		"main.go":      "package main\nfunc main() {}\n",
		"coverage.out": "mode: set\nexample.com/app/main.go:3.1,5.2 8 1\nexample.com/app/main.go:7.1,9.2 2 0\n",
		"skip_test.go": "package main\nimport \"testing\"\nfunc TestCheckout(t *testing.T) { t.Skip(\"temporarily disabled\") }\n",
	})
	assertHas(t, ds, contracts.RuleDisabledTest)
	assertNot(t, ds, contracts.RuleCoverageBelowMinimum, "at floor")
}

func TestCoverageFloorNeedsAReadableProfile(t *testing.T) {
	const prog = "package main\nfunc main() {}\n"
	for _, tc := range []struct {
		name, profile, file, want string
		files                     map[string]string
	}{
		{"no profile", "", "coverage.out", "no coverage profile was found", nil},
		{"configured profile missing", "out/missing.out", "out/missing.out", "could not be read", nil},
		{"nothing countable", "", "cover.out", "profile records no statements",
			map[string]string{"cover.out": "mode: set\n\nshort line\nexample.com/app/main.go:3.1,5.2 x 1\nexample.com/app/main.go:3.1,5.2 1 y\n"}},
		{"below floor at a configured path", "out/c.out", "out/c.out", "line coverage is 50.0%",
			map[string]string{"out/c.out": "mode: set\nnoise\nexample.com/app/main.go:3.1,5.2 4 1\nexample.com/app/main.go:7.1,9.2 4 0\n"}},
	} {
		cfg := coverageFloorConfig(80)
		cfg.Coverage.Profile = tc.profile
		ds := testingRun(t, cfg, mergeFiles(map[string]string{"main.go": prog}, tc.files))
		if d := assertOne(t, ds, contracts.RuleCoverageBelowMinimum, tc.want); d.File != tc.file {
			t.Errorf("%s: reported on %q, want %q", tc.name, d.File, tc.file)
		}
	}
}
func TestUnexercisedRouteIsReportedByItsServedPattern(t *testing.T) {
	cfg := contracts.DefaultConfig()
	cfg.Coverage.Routes = true
	files := map[string]string{
		"main.go":    routerFile(`r.Get("/a", nil); r.Post("/b", nil)`),
		"screens.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/app\"\nfunc screens(site *app.App) { site.RegisterScreen(app.NewScreen(\"/reports/{id}\", nil), nil); site.RegisterScreen(app.NewScreen(\"/users/{id}\", nil), nil) }\n",
	}
	manifest := map[string]string{".gofastr/semantic-coverage.json": `{"version":1,"routes":{"/a":["GET"],"/reports/:id":["GET"]},"entities":{},"hooks":{}}`}
	got := map[string]string{}
	for _, d := range countRule(t, testingRun(t, cfg, mergeFiles(files, manifest)), contracts.RuleRouteNotExercised) {
		got[d.Evidence["method"]+" "+d.Evidence["pattern"]] = d.File
	}
	if want := map[string]string{"POST /b": "main.go", "GET /users/{id}": "screens.go"}; !maps.Equal(got, want) {
		t.Errorf("unexercised routes = %v, want %v", got, want)
	}
	cfg.Coverage.Routes = false
	assertNot(t, testingRun(t, cfg, mergeFiles(files, manifest)), contracts.RuleRouteNotExercised, "routes are not demanded")
}
func TestDebtSkipMessageOnNextLineReported(t *testing.T) {
	assertHas(t, testingRun(t, contracts.DefaultConfig(), map[string]string{"checkout_test.go": "package main\nimport \"testing\"\nfunc TestCheckout(t *testing.T) {\n\tt.Skipf(\n\t\t\"not yet implemented\",\n\t)\n}\n"}), contracts.RuleDisabledTest)
}
func TestDebtSkipIsReported(t *testing.T) {
	if d := assertHas(t, testingRun(t, contracts.DefaultConfig(), map[string]string{"checkout_test.go": "package main\nimport \"testing\"\nfunc TestCheckout(t *testing.T) { t.Skip(\"temporarily disabled - flaky ordering\") }\n"}), contracts.RuleDisabledTest); !strings.Contains(d.File, "checkout_test.go") {
		t.Errorf("got %q", d.File)
	}
}
func TestLaneBoundarySkipIsNotReported(t *testing.T) {
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{
		"postgres_test.go": "package main\nimport \"testing\"\nfunc TestAgainstPostgres(t *testing.T) { t.Skip(\"DATABASE_URL not set\") }\n",
		"checkout_test.go": "package main\nimport \"testing\"\nfunc TestCheckout(t *testing.T) { t.Skip(\"todo: restore this test\") }\n",
	})
	if d := assertOne(t, ds, contracts.RuleDisabledTest); !strings.Contains(d.File, "checkout_test.go") {
		t.Errorf("got %q", d.File)
	}
}
func TestForeignEntityMethodIsIgnored(t *testing.T) {
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{
		"main.go":                         "package main\ntype Catalog struct{}\ntype Spec struct{ Name string }\nfunc (c *Catalog) Entity(name string, spec Spec) {}\nfunc wire(c *Catalog) { c.Entity(\"widgets\", Spec{Name: \"widgets\"}) }\n",
		".gofastr/semantic-coverage.json": `{"version":1,"routes":{},"entities":{},"hooks":{}}`,
	})
	assertNot(t, ds, contracts.RuleEntityNotExercised, "foreign Entity")
	assertHas(t, hookFixture(t, entitySource, `{"version":1,"routes":{},"entities":{},"hooks":{}}`), contracts.RuleEntityNotExercised)
}
func TestForeignHookFunctionIsIgnored(t *testing.T) {
	manifest := `{"version":1,"routes":{},"entities":{"widgets":["create"]},"hooks":{}}`
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{
		"main.go":                         "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nfunc wire(app *framework.App) { app.Entity(\"widgets\", framework.EntityConfig{}) }\n",
		"local.go":                        "package main\nimport \"database/sql\"\nfunc OnBeforeCreate(db *sql.DB, table string, fn func() error) {}\nfunc setup(db *sql.DB) { OnBeforeCreate(db, \"widgets\", func() error { return nil }) }\n",
		".gofastr/semantic-coverage.json": manifest,
	})
	assertNot(t, ds, contracts.RuleHookNotFired, "foreign hook")
	ds = testingRun(t, contracts.DefaultConfig(), map[string]string{
		"main.go":                         "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nfunc wire(app *framework.App) { app.Entity(\"widgets\", framework.EntityConfig{}); framework.OnBeforeCreate(app, \"widgets\", nil) }\n",
		".gofastr/semantic-coverage.json": manifest,
	})
	assertHas(t, ds, contracts.RuleHookNotFired)
}
func TestUnreadableManifestFailsTheRun(t *testing.T) {
	src := "package main\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\nfunc a(r *router.Router) { r.Handle(\"GET\", \"/a\", nil) }\n"
	broken := testingRun(t, contracts.DefaultConfig(), map[string]string{"main.go": src, ".gofastr/semantic-coverage.json": "{ this is not json"})
	if d := assertHas(t, broken, contracts.RuleCoverageManifestBroken); d.Severity != contracts.SeverityError {
		t.Errorf("severity = %v", d.Severity)
	}
	assertNot(t, broken, contracts.RuleNoCoverageManifest, "broken not missing")
	missing := testingRun(t, contracts.DefaultConfig(), map[string]string{"main.go": src})
	assertHas(t, missing, contracts.RuleNoCoverageManifest)
	assertNot(t, missing, contracts.RuleCoverageManifestBroken, "missing not broken")
}
func TestManifestFollowsTheCoverageDirOverride(t *testing.T) {
	cov := t.TempDir()
	seedFixture(t, cov, map[string]string{".gofastr/semantic-coverage.json": "{ not json"})
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", cov)
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{"main.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\nfunc a(r *router.Router) { r.Handle(\"GET\", \"/a\", nil) }\n"})
	assertHas(t, ds, contracts.RuleCoverageManifestBroken)
	assertNot(t, ds, contracts.RuleNoCoverageManifest, "override holds manifest")
}

// --- choices & usage ---

func postsEntity(exposure string) string {
	return entityImports + "\nfunc declare(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{" + exposure + "}) }\n"
}
func uiFile(expr string) string {
	return "package main\nimport (\"github.com/DonaldMurillo/gofastr/core-ui/html\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nvar _ = render.Raw\nvar _ = html.Div\nfunc view() any { return " + expr + " }\n"
}

const registersPing = "package main\nimport (_ \"embed\"; \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed ping.js\nvar pingJS string\nvar _ = registry.RegisterBehavior(\"ping\", pingJS, registry.Markers(\"[data-ping]\"))\n"

func TestEntityRouteByHand(t *testing.T) {
	const write = "\tr.Handle(\"POST\", \"/posts\", nil)\n\tr.Handle(\"PUT\", \"/api/posts/{id}\", nil)"
	for _, tc := range []struct{ name, exposure, crud string }{
		{"crud on", "", "on"}, {"crud off", "Exposure: &entity.ExposureConfig{CRUD: boolPtr(false)}", "off"},
		{"crud in a variable", "Exposure: &entity.ExposureConfig{CRUD: &noCRUD}", "unread"}, {"exposure from a call", "Exposure: headless()", "unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := assertOne(t, fixture(t, map[string]string{"main.go": routerFile(write), "entities.go": postsEntity(tc.exposure)}), contracts.RuleEntityRouteByHand)
			if d.Evidence["crud"] != tc.crud || d.Evidence["methods"] != "POST,PUT" {
				t.Errorf("evidence = %v", d.Evidence)
			}
		})
	}
}
func TestEntityRouteByHandLeavesCustomOperations(t *testing.T) {
	for name, route := range map[string]string{
		"deeper path": `r.Handle("POST", "/posts/{id}/publish", nil)`, "parent record": `r.Handle("POST", "/users/{id}/posts", nil)`,
		"webhook": `r.Handle("POST", "/webhooks/stripe/posts", nil)`, "other API": `r.Handle("POST", "/backoffice/posts", nil)`,
		"two parameters": `r.Handle("POST", "/posts/{id}/{action}", nil)`, "read": `r.Handle("GET", "/posts", nil)`, "another record": `r.Handle("POST", "/orders", nil)`,
	} {
		assertNot(t, fixture(t, map[string]string{"main.go": routerFile("\t" + route), "entities.go": postsEntity("")}), contracts.RuleEntityRouteByHand, name)
	}
}
func TestEntityRouteByHandUnderAnAPIPath(t *testing.T) {
	for _, tc := range [][2]string{{"", "/v2/api/posts"}, {`framework.WithAPIPrefix("/Backoffice/data/")`, "/backoffice/data/posts"}, {`framework.AppConfig{APIPrefix: "backoffice"}`, "/backoffice/posts/{id}"}} {
		files := map[string]string{"main.go": routerFile(`	r.Handle("POST", "` + tc[1] + `", nil)`), "entities.go": postsEntity("")}
		if tc[0] != "" {
			files["app.go"] = "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nvar _ = " + tc[0] + "\n"
		}
		assertHas(t, fixture(t, files), contracts.RuleEntityRouteByHand)
	}
}
func TestEntityRouteByHandMatchesTheTableName(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": routerFile(`	r.Handle("DELETE", "/blog_posts/{id}", nil)`), "entities.go": postsEntity(`Table: "blog_posts"`)}), contracts.RuleEntityRouteByHand)
}
func TestForeignRouter(t *testing.T) {
	const app = "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nvar _ = framework.NewApp\n"
	mux := "package main\nimport \"net/http\"\nvar mux = http.NewServeMux()\n"
	assertHas(t, fixture(t, map[string]string{"app.go": app, "mux.go": mux}), contracts.RuleForeignRouter)
	assertHas(t, fixture(t, map[string]string{"app.go": app, "chi.go": "package main\nimport \"github.com/go-chi/chi/v5\"\nvar _ = chi.NewRouter\n"}), contracts.RuleForeignRouter)
	assertNot(t, fixture1(t, "mux.go", mux), contracts.RuleForeignRouter, "no framework")
	assertNot(t, fixture(t, map[string]string{"app.go": app, "mux_test.go": mux}), contracts.RuleForeignRouter, "test file")
}
func TestSafeDefaultOff(t *testing.T) {
	src := func(body string) string {
		return "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/framework\")\nfunc wire(dev bool) {\n\tvar cfg auth.AuthConfig\n\t_, _ = cfg, framework.NewApp\n\t" + body + "\n}\n"
	}
	for _, body := range []string{"framework.NewApp(framework.WithoutDefaultMiddleware())", "_ = auth.AuthConfig{AllowInMemoryStores: true}", "cfg.DevMode = true", "made := auth.DefaultConfig()\nmade.DevMode = true", "hidden := load()\nhidden.DevMode = true", "app.auth.DevMode = true", "_ = []auth.AuthConfig{{DevMode: true}}"} {
		assertHas(t, fixture1(t, "main.go", src(body)), contracts.RuleSafeDefaultOff)
	}
	for name, body := range map[string]string{
		"false": "_ = auth.AuthConfig{DevMode: false}", "var": "_ = auth.AuthConfig{DevMode: dev}", "other": "_ = other{DisableToken: true}",
		"own type": "_ = options{DevMode: true}", "other pkg": "_ = tool.Options{DevMode: true}", "own ptr": "opts := &options{}\nopts.DevMode = true",
		"own var": "var opts options\nopts.DevMode = true", "other method": "db.WithoutDefaultMiddleware()",
	} {
		assertNot(t, fixture1(t, "main.go", src(body)), contracts.RuleSafeDefaultOff, name)
	}
}
func TestSafeDefaultOffByMethod(t *testing.T) {
	const src = "package main\nimport \"github.com/DonaldMurillo/gofastr/battery/semantic\"\nvar _ = semantic.New(nil).WithInsecureNoAuth()\n"
	assertHas(t, fixture1(t, "main.go", src), contracts.RuleSafeDefaultOff)
	assertNot(t, fixture1(t, "main.go", strings.Replace(src, "gofastr/battery", "other/battery", 1)), contracts.RuleSafeDefaultOff, "other pkg")
}
func TestHandrolledComponent(t *testing.T) {
	for expr, comp := range map[string]string{
		"html.Table(html.TableConfig{})": "ui.DataTable", `render.Tag("details", nil)`: "ui.Collapsible",
		"render.Raw(`<select name=\"a\"></select>`)": "ui.Select", `html.Div(html.DivConfig{Role: "tablist"})`: "ui.Tabs",
		`html.Div(html.DivConfig{}, html.Attrs{"role":"menu"})`: "ui.Dropdown or ui.Menu", "render.Raw(`<div class=\"x\" role=\"tooltip\"></div>`)": "ui.Tooltip",
	} {
		if d := assertHas(t, fixture1(t, "view.go", uiFile(expr)), contracts.RuleHandrolledComponent); d.Evidence["component"] != comp {
			t.Errorf("%s -> %q, want %q", expr, d.Evidence["component"], comp)
		}
	}
	for name, src := range map[string]string{
		"layout": uiFile("html.Div(html.DivConfig{}, html.Paragraph(html.TextConfig{}))"),
		"prose":  uiFile("render.Text(\"Switch renders an <button> with role=\\\"switch\\\"\")"),
		"email":  strings.Replace(uiFile("render.Raw(`<table></table>`)"), "import (", "import (_ \"github.com/DonaldMurillo/gofastr/battery/email\"; ", 1),
		"no UI":  "package main\nvar tpl = `<table></table>`\n",
	} {
		assertNot(t, fixture1(t, "view.go", src), contracts.RuleHandrolledComponent, name)
	}
}
func TestHandrolledComponentReportsAFileOnce(t *testing.T) {
	if d := assertOne(t, fixture1(t, "view.go", uiFile("[]any{html.Table(html.TableConfig{}), html.Table(html.TableConfig{})}")), contracts.RuleHandrolledComponent); d.Evidence["count"] != "2" {
		t.Errorf("evidence = %v", d.Evidence)
	}
}
func TestHandrolledScript(t *testing.T) {
	d := assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "fetch('/x')\nsetInterval(tick, 5)\n"}), contracts.RuleHandrolledScript)
	if d.Evidence["instead"] != "data-cui-rpc, data-cui-poll" || d.Evidence["lines"] != "2" {
		t.Errorf("evidence = %v", d.Evidence)
	}
	assertNot(t, fixture(t, map[string]string{"main.go": registersPing, "ping.js": "fetch('/x')\n"}), contracts.RuleHandrolledScript, "registered")
	assertHas(t, fixture(t, map[string]string{"main.go": registersPing, "ping.js": "1\n", "other.js": "2\n"}), contracts.RuleHandrolledScript)
	for _, name := range []string{"testdata/a.js", "app.test.js", "app.spec.js", "playwright.config.js", "chart.min.js"} {
		assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", name: "fetch('/x')\n"}), contracts.RuleHandrolledScript, name)
	}
	for _, tc := range [][2]string{
		{"scripts/build.mjs", "#!/usr/bin/env node\nfetch('/x')\n"}, {"bench/run.mjs", "#!/usr/bin/env -S node --experimental-strip-types\nfetch('/x')\n"},
		{"bench/prod.mjs", "#!/usr/bin/env -S NODE_ENV=production node\nfetch('/x')\n"}, {"bench/clean.mjs", "#!/usr/bin/env -S --unset NODE_OPTIONS node\nfetch('/x')\n"},
		{"tools/cli.mjs", "#!/usr/bin/node\nfetch('/x')\n"}, {"tools/bom.mjs", "\xef\xbb\xbf#!/usr/bin/env node\nfetch('/x')\n"},
	} {
		assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", tc[0]: tc[1]}), contracts.RuleHandrolledScript, tc[0])
	}
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "// #!/usr/bin/env node\nfetch('/x')\n"}), contracts.RuleHandrolledScript)
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/scripts/app.js": "fetch('/x')\n"}), contracts.RuleHandrolledScript)
}
func TestChoicesSkipTheFrameworkButNotItsExamples(t *testing.T) {
	files := func(dir string) map[string]string {
		return map[string]string{"go.mod": "module github.com/DonaldMurillo/gofastr\n\ngo 1.26\n", dir + "/view.go": uiFile("html.Table(html.TableConfig{})"), dir + "/script.js": "fetch('/x')\n"}
	}
	ds := fixture(t, files("internal/tool"))
	assertNot(t, ds, contracts.RuleHandrolledComponent, "framework")
	assertNot(t, ds, contracts.RuleHandrolledScript, "framework")
	ds = fixture(t, files("examples/shop"))
	assertHas(t, ds, contracts.RuleHandrolledComponent)
	assertHas(t, ds, contracts.RuleHandrolledScript)
}
func TestReadUsage(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{
		"go.mod": testGoMod, "entities.go": postsEntity("Exposure: headless()"), "ping.go": registersPing,
		"ping.js": "1\n", "static/app.js": "1\n2\n", "home.style.css": ".a{}\n", "static/old.css": ".b{}\n", "testdata/ignore.css": ".c{}\n",
		"view.go":   "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/log\"; \"github.com/DonaldMurillo/gofastr/core-ui/app\"; \"github.com/DonaldMurillo/gofastr/core-ui/html\"; \"github.com/DonaldMurillo/gofastr/framework/ui\")\nvar _ = log.New\nfunc view(site *app.App) { site.Router.Screen(app.NewScreen(\"/\", home{}), nil); site.Register(\"/about\", home{}, nil); ui.Button(ui.ButtonConfig{}); ui.Button(ui.ButtonConfig{}); ui.Card(ui.CardConfig{}); html.Div(html.DivConfig{}) }\n",
		"routes.go": routerFile("\tr.Handle(\"POST\", \"/x\", nil)\n\tr.Handle(\"GET\", \"/y\", nil)\n\tg := r.Group(\"/admin\", guard)\n\tg.Handle(\"DELETE\", \"/z\", nil)"),
	})
	pass, err := contracts.NewPass(filepath.Clean(dir), contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	u := analyzers.ReadUsage(pass)
	if u.Entities != (analyzers.EntityUsage{Declared: 1, CRUDUnread: 1}) || u.Routes != (analyzers.RouteUsage{Screens: 2, Handler: 3, Writes: 2, GuardedWrites: 1}) ||
		u.UI != (analyzers.UIUsage{Kit: 3, Components: 2, Elements: 1}) || u.Styles != (analyzers.StyleUsage{Owned: 1, Other: 1}) ||
		u.Scripts != (analyzers.ScriptUsage{Registered: 1, Other: 1, OtherLines: 2}) || len(u.Batteries) != 1 || u.Batteries[0] != "log" {
		t.Errorf("usage = %+v", u)
	}
}

// --- script nav ---

func TestAppScriptHardNavIsReported(t *testing.T) {
	d := assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "function go(next) {\n  window.location.href = next;\n}\n"}), contracts.RuleHardNavigation)
	if d.File != "static/app.js" || d.Line != 2 {
		t.Errorf("got %s", d.Location())
	}
}
func TestAppScriptEventSourceIsReported(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/feed.js": "const es = new EventSource('/events');\n"}), contracts.RuleBespokeEventSource)
}
func TestLocationSearchAssignIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "js.go", "package main\nconst script = `function f(q) { location.search = '?' + q }`\n"), contracts.RuleHardNavigation)
}
func TestHrefFromVariableIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "js.go", "package main\nconst script = `function f(u) { location.href = u }`\n"), contracts.RuleHardNavigation)
}
func TestCompoundAssignNavIsReported(t *testing.T) {
	assertCount(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "location.href += '?page=2';\nlocation.search += '&x=1';\nwindow.location.pathname += 'seg';\n"}), contracts.RuleHardNavigation, 3)
}
func TestParentLocationChainIsReported(t *testing.T) {
	assertCount(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "parent.location.href = '/account';\nwindow.top.location = url;\n"}), contracts.RuleHardNavigation, 2)
}
func TestScriptNavLookalikesAreClean(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":       "package main\nvar location string\nfunc f() { location = city() }\nfunc city() string { return location }\n",
		"static/app.js": "const init = {};\ninit.location = e.location;\nif (location.href === prev) {}\nlocation.hash = '#top';\n// location.href = '/in-a-comment'\n/* new EventSource('/x') */\n",
	})
	assertNot(t, ds, contracts.RuleHardNavigation, "lookalikes")
	assertNot(t, ds, contracts.RuleBespokeEventSource, "comment")
}
func TestGlobStringInScriptKeepsNavVisible(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "const accept = '*/*', glob = `img/*`;\nlocation.href = next;\n"}), contracts.RuleHardNavigation)
}
func TestMinifiedScriptIsSkipped(t *testing.T) {
	ds := fixture(t, map[string]string{"main.go": "package main\n", "static/vendor.min.js": "location.href = next;\n", "static/huge-line.js": strings.Repeat("var a=1;", 140) + "location.href=next;\n", "node_modules/x/index.js": "location.href = next;\n"})
	assertNot(t, ds, contracts.RuleHardNavigation, "minified/vendored")
}
func TestRuntimeScriptOwnsNavigation(t *testing.T) {
	ds := fixture(t, map[string]string{"main.go": "package main\n", "core-ui/runtime/src/nav.js": "if (crossesDocBoundary(path)) { location.assign(path); }\n", "core-ui/runtime/src/sse.js": "const es = new EventSource(sseUrl);\n"})
	assertNot(t, ds, contracts.RuleHardNavigation, "runtime")
	assertNot(t, ds, contracts.RuleBespokeEventSource, "runtime")
}
func TestScriptTrailingAllowWaives(t *testing.T) {
	ds := fixture(t, map[string]string{"main.go": "package main\n", "static/pay.js": "location.href = providerURL; // gofastr:allow(GOFASTR1802) payment provider\n"})
	assertNot(t, ds, contracts.RuleHardNavigation, "waived")
	assertNot(t, ds, contracts.RuleSuppressionStale, "not stale")
}
func TestScriptFileIsNotParsedAsGo(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "main.go": "package main\n", "static/app.js": "export const x = () => 1;\n"})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Unparsed != 0 || len(pass.Unparsed()) != 0 {
		t.Errorf("Unparsed = %v", pass.Unparsed())
	}
	for _, f := range pass.Files() {
		if f.Rel == "static/app.js" {
			t.Error("Files() returned script")
		}
	}
}
func TestScriptLintMarkerIsKnown(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", "static/embed.js": "//gofastr:allow(runtimeprose) loader\nframe.title = opts.title || 'Embedded';\n"}), contracts.RuleSuppressionUnknownRule, "runtimeprose")
}

// --- CRUD flag ---

const crudFlag = "&entity.ExposureConfig{CRUD: &flag}"

func usersEntity(before, exposure string) string {
	return entityImports + "\nfunc declare(app *framework.App) {\n\t" + before + "\n\tapp.Entity(\"users\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.String}}, Exposure: " + exposure + "})\n}\n"
}

func crudOf(t *testing.T, files map[string]string) string {
	t.Helper()
	files["go.mod"] = testGoMod
	dir := t.TempDir()
	seedFixture(t, dir, files)
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	es := analyzers.Entities(pass)
	if len(es) != 1 {
		t.Fatalf("entities = %+v", es)
	}
	switch e := es[0]; {
	case e.CRUDDisabled && e.CRUDUnread:
		return "off and unread"
	case e.CRUDDisabled:
		return "off"
	case e.CRUDUnread:
		return "unread"
	}
	return "on"
}

func TestCRUDFlagInALocalVariable(t *testing.T) {
	for _, tc := range [][3]string{
		{"documented off", "flag := false", "off"}, {"documented on", "flag := true", "on"},
		{"var", "var flag = false", "off"}, {"var with a type", "var flag bool = false", "off"},
		{"zero value", "var flag bool", "off"}, {"one of several", "on, flag := true, false\n_ = on", "off"},
		{"set twice to the same value", "flag := false\nflag = false", "off"},
		{"shared with another option", "flag := false\napp.Entity(name(), entity.EntityConfig{Timestamps: &flag})", "off"},
		{"changed later", "flag := false\nif dev() { flag = true }", "unread"},
		{"changed in a closure", "flag := false\nfunc() { flag = true }()", "unread"},
		{"computed", "flag := dev()", "unread"}, {"computed later", "flag := false\nflag = dev()", "unread"},
		{"from two results", "flag, err := load()\n_ = err", "unread"},
		{"written through its address", "flag := false\nboolVar(&flag, \"crud\")", "unread"},
		{"written through another struct", "flag := false\nholder := struct{ Value *bool }{Value: &flag}\n*holder.Value = true", "unread"},
		{"written through a map", "flag := false\nflags := map[string]*bool{\"crud\": &flag}\n*flags[\"crud\"] = true", "unread"},
		{"written through a local config type", "type ExposureConfig struct{ CRUD *bool }\nflag := false\nholder := ExposureConfig{CRUD: &flag}\n*holder.CRUD = true", "unread"},
		{"written through a kept config", "flag := false\nshared := entity.ExposureConfig{CRUD: &flag}\n*shared.CRUD = true", "unread"},
		{"written through a nested kept config", "flag := false\ncfg := entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: &flag}}\n*cfg.Exposure.CRUD = true", "unread"},
		{"config passed to a function", "flag := false\nturnOn(entity.ExposureConfig{CRUD: &flag})", "unread"},
		{"written through a kept Timestamps", "flag := false\ncfg := entity.EntityConfig{Timestamps: &flag}\n*cfg.Timestamps = true", "unread"},
		{"another package's config type", "flag := false\nreg.Entity(name(), other.EntityConfig{CRUD: &flag})", "unread"},
		{"written inside a registration", "flag := false\napp.Entity(name(), entity.EntityConfig{Fields: fields(func() { flag = true })})", "unread"},
		{"address passed inside a registration", "flag := false\napp.Entity(name(), entity.EntityConfig{Fields: fields(&flag)})", "unread"},
		{"written in a registration's name", "flag := false\napp.Entity(name(&flag), entity.EntityConfig{})", "unread"},
		{"written in a registration's receiver", "flag := false\nappFor(&flag).Entity(name(), entity.EntityConfig{})", "unread"},
		{"set from two results", "flag := false\nflag, err = load()", "unread"},
		{"zero value of another type", "var flag toggle", "unread"},
		{"address kept", "flag := false\np := &flag\n*p = true", "unread"},
		{"range variable", "flag := false\nfor _, flag = range flags() {}", "unread"},
		{"declared nowhere", "", "unread"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			if got := crudOf(t, map[string]string{"e.go": usersEntity(tc[1], crudFlag)}); got != tc[2] {
				t.Errorf("got %s, want %s", got, tc[2])
			}
		})
	}
}
func TestCRUDFlagInAPackageVariable(t *testing.T) {
	for _, tc := range [][3]string{
		{"off", "var flag = false", "off"}, {"on", "var flag = true", "on"},
		{"in a group", "var (\nname = \"x\"\nflag = false\n)", "off"},
		{"written by another function", "var flag = false\nfunc init() { flag = dev() }", "unread"},
		{"bound to a command-line flag", "var flag = false\nfunc init() { boolVar(&flag, \"crud\") }", "unread"},
		{"another function's local", "func other() { flag := false; _ = flag }", "unread"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			if got := crudOf(t, map[string]string{"e.go": usersEntity("", crudFlag), "flags.go": "package main\n" + tc[1] + "\n"}); got != tc[2] {
				t.Errorf("got %s, want %s", got, tc[2])
			}
		})
	}
	if got := crudOf(t, map[string]string{"e.go": strings.ReplaceAll(usersEntity("", crudFlag), "&flag", "&Flag"), "flags.go": "package main\nvar Flag = false\n"}); got != "unread" {
		t.Errorf("exported = %s", got)
	}
	if got := crudOf(t, map[string]string{"e.go": strings.Replace(usersEntity("", crudFlag), "(app *framework.App)", "(app *framework.App, flag bool)", 1), "flags.go": "package main\nvar flag = false\n"}); got != "unread" {
		t.Errorf("param = %s", got)
	}
	if got := crudOf(t, map[string]string{"e.go": usersEntity("flag := true", crudFlag), "flags.go": "package main\nvar flag = false\n"}); got == "off" {
		t.Error("local shadowed")
	}
	if got := crudOf(t, map[string]string{"e.go": usersEntity("", crudFlag), "flags.go": "package main\nvar flag = false\n", "flags_test.go": "package main\nfunc init() { flag = true }\n"}); got != "off" {
		t.Errorf("test write = %s", got)
	}
	if got := crudOf(t, map[string]string{"sub/flags.go": "package sub\nvar flag = false\n", "e.go": usersEntity("", crudFlag)}); got != "unread" {
		t.Errorf("other pkg = %s", got)
	}
}
func TestCRUDFlagReachesTheRules(t *testing.T) {
	off := fixture1(t, "e.go", usersEntity("flag := false", crudFlag))
	assertNot(t, off, contracts.RuleUnscopedPII, "CRUD off")
	assertNot(t, off, contracts.RuleCrudWithoutAuth, "CRUD off")
	assertHas(t, fixture1(t, "e.go", usersEntity("flag := false", "&entity.ExposureConfig{CRUD: &flag, MCP: true}")), contracts.RuleMCPWithoutCRUD)
	on := fixture1(t, "e.go", usersEntity("flag := true", crudFlag))
	assertHas(t, on, contracts.RuleCrudWithoutAuth)
	if d := assertHas(t, on, contracts.RuleUnscopedPII); strings.Contains(d.Message, "may expose") {
		t.Errorf("settled value reported as doubt: %s", d.Message)
	}
}
func TestUnreadCRUDKeepsThePrivacyFinding(t *testing.T) {
	for _, exp := range []string{crudFlag, "headless()"} {
		ds := fixture1(t, "e.go", usersEntity("flag := dev()\n_ = flag", exp))
		assertOne(t, ds, contracts.RuleUnscopedPII, "may expose email", "cannot read")
		assertNot(t, ds, contracts.RuleCrudWithoutAuth, "unread")
		assertNot(t, ds, contracts.RuleMCPWithoutCRUD, "unread")
	}
}

// --- accessibility & discovery ---

var a11yRules = []string{contracts.RuleMissingAlt, contracts.RuleMissingAccessibleName, contracts.RuleUnnamedLandmark, contracts.RuleIncompleteFormControl, contracts.RuleImplicitHeadingLevel, contracts.RuleMissingElementMeta}

func timeFixture(config string) string {
	return "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc page() any { return html.Time(html.TimeConfig{" + config + "}, html.Text(\"yesterday\")) }\n"
}
func TestTimeMissingDatetimeFiresFallbackRule(t *testing.T) {
	ds := fixture1(t, "main.go", timeFixture(""))
	if d := assertHas(t, ds, contracts.RuleMissingElementMeta); d.Evidence["element"] != "Time" {
		t.Errorf("element = %q", d.Evidence["element"])
	}
	for _, rule := range a11yRules {
		if rule != contracts.RuleMissingElementMeta {
			assertNot(t, ds, rule, "fallback only")
		}
	}
}
func TestTimeWithDatetimeIsClean(t *testing.T) {
	ds := fixture1(t, "main.go", timeFixture(`Datetime: "2026-08-03"`))
	for _, rule := range a11yRules {
		assertNot(t, ds, rule, "clean")
	}
}
func TestIconOnlyButtonAriaLabelPassesGOFASTR1202(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc page() any { return html.Button(html.ButtonConfig{AriaLabel: \"Highlight in yellow\"}) }\n"), contracts.RuleMissingAccessibleName, "AriaLabel")
}
func TestButtonHTMLMissingContentFiresGOFASTR1202(t *testing.T) {
	if d := assertHas(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc page() any { return html.ButtonHTML(html.ButtonHTMLConfig{AriaLabel: \"Search\"}) }\n"), contracts.RuleMissingAccessibleName); d.Evidence["element"] != "ButtonHTML" {
		t.Errorf("element = %q", d.Evidence["element"])
	}
}

func TestRunRejectsZeroSourceFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"empty":         nil,
		"config-only":   {"go.mod": testGoMod, "gofastr.settings.yml": "contracts:\n  strict: true\n"},
		"excluded-only": {"dist/source.go": "package app\n", ".hidden/source.go": "package app\n", "_scratch/source.go": "package app\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			seedFixture(t, root, files)
			pass, err := contracts.NewPass(root, nil)
			if err != nil || len(pass.Files())+len(pass.StyleFiles())+len(pass.ScriptFiles()) != 0 {
				t.Fatalf("err=%v files=%d", err, len(pass.Files()))
			}
			if _, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"rendering"}}); err == nil || !strings.Contains(err.Error(), "no analysable source files") {
				t.Fatalf("got err=%v", err)
			}
		})
	}
}

func checkUnreadableRun(t *testing.T, readable bool) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{"unreadable.go": "package app\n"}
	wantErr := "no analysable source files"
	if readable {
		files["readable.go"] = "package app\n"
		wantErr = "unreadable.go"
	}
	seedFixture(t, root, files)
	path := filepath.Join(root, "unreadable.go")
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pass.Unparsed()) != 1 {
		t.Errorf("Unparsed = %v", pass.Unparsed())
	}
	if report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"rendering"}}); err == nil || !strings.Contains(err.Error(), wantErr) || (readable && report != nil) {
		t.Fatalf("Run = %v, %v; want %q", report, err, wantErr)
	}
}

func TestRunReportsUnreadableSources(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix permissions and a non-root user")
	}
	t.Run("readable-sibling", func(t *testing.T) { checkUnreadableRun(t, true) })
	t.Run("all-unreadable", func(t *testing.T) { checkUnreadableRun(t, false) })
}

// --- sweep_app & sweep_core ---

const sweepAuthNew = "package main\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nfunc wire() { mgr := auth.New(auth.AuthConfig{}); _ = mgr }\n"
const sweepEmptyManifest = `{"version":1,"routes":{},"entities":{},"hooks":{},"roles":[],"permissions":[]}`
const sweepPostsEntity = entityImports + "\nfunc declare(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n"
const sweepSMTP = "package main\nimport \"net/smtp\"\nvar _ = smtp.SendMail\n"

func TestSweepAppUnknownVerbIsNamedUnrecognised(t *testing.T) {
	d := assertHas(t, fixture1(t, "main.go", routerFile(`	r.Handle("FETCH", "/users", nil)`)), contracts.RuleNonUppercaseVerb)
	if !strings.Contains(d.Message, "unrecognised HTTP method") || d.Fix != nil {
		t.Fatalf("unexpected: %+v", d)
	}
}
func TestSweepAppColonInsideSegmentIsNotAParam(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile(`	r.Handle("GET", "/files/a:b", nil)`)), contracts.RuleColonPathParam, "colon in segment")
}
func TestSweepAppRootRouteNeedsAnExactMention(t *testing.T) {
	assertOne(t, fixture(t, map[string]string{"main.go": routerFile("\tr.Handle(\"GET\", \"/\", nil)\n\tr.Handle(\"GET\", \"/api/x\", nil)"), "main_test.go": "package main\nvar paths = []string{\"/api/x\"}\n"}), contracts.RuleUntestedRoute, "mentions /")
}
func TestSweepAppAmbiguousLiteralGetsNoFix(t *testing.T) {
	for _, d := range countRule(t, fixture1(t, "main.go", routerFile(`	r.Handle("get", "/a", nil); r.Handle("get", "/b", nil)`)), contracts.RuleNonUppercaseVerb) {
		if d.Fix != nil {
			t.Fatalf("unexpected fix: %+v", d.Fix)
		}
	}
}
func TestSweepAppThirdDeclarationCannotResurrectAConflict(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"a.go": "//go:build a\n\npackage main\nconst prefix = \"/api/\"\n", "b.go": "//go:build b\n\npackage main\nconst prefix = \"/api\"\n", "c.go": "//go:build c\n\npackage main\nconst prefix = \"/api/\"\n", "use.go": "package main\nimport \"strings\"\nfunc f(path string) bool { return strings.HasPrefix(path, prefix) }\n"}), contracts.RulePrefixSegmentBoundary)
}
func TestSweepAppDefaultedSeparatorParamStaysDynamic(t *testing.T) {
	assertHas(t, fixture1(t, "x.go", "package main\nimport (\"path/filepath\"; \"strings\")\nfunc f(path, root, sep string) bool { if sep == \"\" { sep = string(filepath.Separator) }; return strings.HasPrefix(path, root+sep) }\n"), contracts.RulePrefixSegmentBoundary)
}
func TestSweepAppPackageVarPrefixStaysDynamic(t *testing.T) {
	assertHas(t, fixture1(t, "x.go", "package main\nimport \"strings\"\nvar prefix = \"/api/\"\nfunc f(path string) bool { return strings.HasPrefix(path, prefix) }\n"), contracts.RulePrefixSegmentBoundary)
}
func TestSweepAppRelIsMatchedExactly(t *testing.T) {
	assertNot(t, fixture1(t, "x.go", "package main\nimport \"strings\"\nfunc f(release string) bool { return strings.HasPrefix(release, \"v1\") }\n"), contracts.RulePrefixSegmentBoundary, "release!=rel")
}
func TestSweepAppCalleeDoesNotMakeAHaystackStrong(t *testing.T) {
	assertNot(t, fixture1(t, "x.go", "package main\nimport (\"path/filepath\"; \"strings\")\nfunc f(name string) bool { return strings.HasPrefix(filepath.ToSlash(name), \"screen_\") }\n"), contracts.RulePrefixSegmentBoundary, "callee")
}
func TestSweepAppParamShadowsPackageConstant(t *testing.T) {
	assertHas(t, fixture1(t, "x.go", "package main\nimport \"strings\"\nconst prefix = \"/api/\"\nfunc f(path, prefix string) bool { return strings.HasPrefix(path, prefix) }\n"), contracts.RulePrefixSegmentBoundary)
}
func TestSweepAppAcronymStaysOneToken(t *testing.T) {
	assertHas(t, fixture1(t, "e.go", entityImports+"\nfunc wire(app *framework.App) { app.Entity(\"people\", entity.EntityConfig{Fields: []schema.Field{{Name: \"SSNValue\", Type: schema.String}}}) }\n"), contracts.RuleUnscopedPII)
}
func TestSweepAppPIIMatchesWholeTokens(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"\nfunc wire(app *framework.App) { app.Entity(\"stats\", entity.EntityConfig{Fields: []schema.Field{{Name: \"cardinality\", Type: schema.String}}}) }\n"), contracts.RuleUnscopedPII, "cardinality")
}
func TestSweepAppSelectorIsNotADotImportedMount(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "opts.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar _ = AuthConfig{}\nfunc f(o *opts) { o.RequireAuth = true }\n", "types.go": "package main\ntype opts struct{ RequireAuth bool }\n"}), contracts.RuleAuthNotWired)
}
func TestSweepAppAuthNewMustBeCalledByName(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar ctor = auth.New\nfunc f() { _ = auth.NewMemoryStore() }\n"), contracts.RuleAuthNotWired, "not auth.New()")
}
func TestSweepAppOneAuthSitePerPackage(t *testing.T) {
	assertOne(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nfunc wire() { _ = auth.New(auth.AuthConfig{}); _ = auth.New(auth.AuthConfig{}) }\n"), contracts.RuleAuthNotWired)
}
func TestSweepAppMountedReaderCountsAsAuth(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/core/schema\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/entity\")\nfunc wire(app *framework.App) { app.Use(auth.RequireAuth); app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n"), contracts.RuleCrudWithoutAuth, "mounted reader")
}
func TestSweepAppOnlyALiteralFalseDisablesCRUD(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"\nfunc wire(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Exposure: entity.ExposureConfig{CRUD: entity.Ptr(true), MCP: true}}) }\n"), contracts.RuleMCPWithoutCRUD, "CRUD true")
}
func TestSweepAppGrantNeedsTheAccessImport(t *testing.T) {
	assertNot(t, hookFixture(t, "package main\ntype ledger struct{}\nfunc (l *ledger) Grant(role string, perms ...string) {}\nfunc wire(l *ledger) { l.Grant(\"admin\", \"posts:read\") }\n", `{"version":1,"routes":{},"entities":{},"hooks":{},"roles":[]}`), contracts.RuleRoleNotExercised, "no access import")
}
func TestSweepAppGrantNeedsAPermissionArgument(t *testing.T) {
	assertNot(t, hookFixture(t, "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nvar _ access.RolePolicy\nfunc wire(l *ledger) { l.Grant(\"acct-1\", \"five hundred\") }\n", `{"version":1,"routes":{},"entities":{},"hooks":{},"roles":[]}`), contracts.RuleRoleNotExercised, "not permission")
}
func TestSweepAppVariableEntityConfigRecordsNothing(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"\nfunc wire(app *framework.App, cfg entity.EntityConfig) { app.Entity(\"posts\", cfg) }\n"), contracts.RuleCrudWithoutAuth, "var config")
}
func TestSweepAppVariableAccessCountsAsScoped(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"\nvar acl entity.AccessControl\nfunc wire(app *framework.App) { app.Entity(\"people\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.String}}, Exposure: entity.ExposureConfig{Access: acl}}) }\n"), contracts.RuleUnscopedPII, "var access")
}
func TestSweepAppRelationColumnIsNotPII(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"\nfunc wire(app *framework.App) { app.Entity(\"orders\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.Relation}}}) }\n"), contracts.RuleUnscopedPII, "relation")
}
func TestSweepAppFieldKeyIsNotADotImportedMount(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "opts.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar _ = AuthConfig{}\nvar _ = opts{RequireAuth: true}\n", "types.go": "package main\ntype opts struct{ RequireAuth bool }\n"}), contracts.RuleAuthNotWired)
}
func TestSweepAppUnplacedRegisterWithoutPolicyImportKeepsTheRegistry(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": permApp(`p.Register("plans:write")`, `_ = framework.AccessControl{Create: "plans:wirte"}`), "other.go": "package main\nfunc other() { registry().Register(\"plans:admin\") }\n"}), contracts.RuleUnregisteredPermission)
}
func TestSweepAppTransitionPermissionMustLookLikeOne(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", permApp(`p.Register("plans:write")`, `_ = entity.Transition{Permission: "approve"}`)), contracts.RuleUnregisteredPermission, "not resource:verb")
}
func TestSweepAppImportedPackageRegisterIsNotAPolicy(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", "package main\nimport (\"example.com/app/metrics\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/access\")\nvar _ = framework.AccessControl{}\nfunc wire(p *access.RolePolicy) { p.Register(\"plans:write\"); metrics.Register(\"plans:read\"); _ = framework.AccessControl{Create: \"plans:wirte\"} }\n"), contracts.RuleUnregisteredPermission)
}
func TestSweepAppSharedLibraryIsJudgedPerBinary(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{
		"main.go":    "package main\nimport (_ \"example.com/app/lib\"; \"github.com/DonaldMurillo/gofastr/framework/access\")\nfunc wire(p *access.RolePolicy) { p.Register(\"plans:write\") }\n",
		"lib/lib.go": "package lib\nimport (\"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/access\")\nfunc wire(p *access.RolePolicy) { p.Register(\"orders:read\"); _ = framework.AccessControl{Create: \"plans:write\"} }\n",
	}), contracts.RuleUnregisteredPermission, "binary registers plans:write")
}
func TestSweepAppRouteFilesNeedARouterImport(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\ntype Router struct{}\nfunc (Router) Handle(string, string, any) {}\nfunc wire(r *Router) { r.Handle(\"GET\", \"/users/:id\", nil) }\n"), contracts.RuleColonPathParam, "no router import")
}
func TestSweepAppConstructedRouterIsSeen(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\nfunc main() { r := router.New(); r.Handle(\"GET\", \"/users/:id\", nil) }\n"), contracts.RuleColonPathParam)
}
func TestSweepAppGroupPrefixSqueezesDoubleSlashes(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", routerFile("\tg := r.Group(\"/api/\")\n\tg.Handle(\"GET\", \"/x\", nil)\n\tr.Handle(\"GET\", \"/api/x\", nil)")), contracts.RuleDuplicateRoute)
}
func TestSweepAppOnlyPermissionShapedArgumentsAreDeclared(t *testing.T) {
	assertOne(t, hookFixture(t, "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nfunc f(p *access.RolePolicy) { p.Grant(\"editor\", \"posts:write\"); p.Can(nil, \"note: hello\"); p.Can(nil, \"posts:read\") }\n", sweepEmptyManifest), contracts.RulePermissionNotExercised, "posts:read")
}
func TestSweepAppEntityAccessPermissionsAreDeclared(t *testing.T) {
	assertOne(t, hookFixture(t, entityImports+"\nfunc wire(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Exposure: entity.ExposureConfig{Access: entity.AccessControl{Read: \"posts:read\"}}}) }\n", sweepEmptyManifest), contracts.RulePermissionNotExercised, "posts:read")
}
func TestSweepAppEveryStringArgumentOfASkipIsRead(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "main_test.go": "package main\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Skipf(\"%s\", \"flaky on CI\") }\n"}), contracts.RuleDisabledTest)
}
func TestSweepAppShortGuardIsALaneBoundary(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", "main_test.go": "package main\nimport \"testing\"\nfunc TestX(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"flaky\")\n\t}\n}\n"}), contracts.RuleDisabledTest, "Short guard")
}

func TestSweepCoreUIHostImportRendersUI(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": routerFile(`	r.Handle("GET", "/orders/page/{n}", nil)`), "page.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/uihost\"\nvar _ uihost.Option\n"}), contracts.RuleStateAsRoute)
}
func TestSweepCoreImportSuffixNeedsASegmentBoundary(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", "package main\nimport \"example.com/myframework\"\nfunc wire(app *myframework.App) { app.Entity(\"posts\", myframework.EntityConfig{}) }\n"), contracts.RuleCrudWithoutAuth, "myframework")
}
func TestSweepCoreLegacyAnnotationReachesFourLinesUp(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"entities.go": sweepPostsEntity, "report.go": "package main\nimport \"database/sql\"\nfunc count(db *sql.DB) int {\n\t// SAFE-SQL: fixed report\n\tvar n int\n\tq := 1\n\t_ = q\n\t_ = db.QueryRow(\"SELECT COUNT(*) FROM posts\").Scan(&n)\n\treturn n\n}\n"}), contracts.RuleRawSQLOverRepo, "3 lines up")
}
func TestSweepCoreTwoVerbsAreNotHandrolledCRUD(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/orders\", nil)\n\tr.Handle(\"POST\", \"/orders\", nil)")), contracts.RuleHandrolledCRUD, "2 verbs")
}
func TestSweepCoreColonParamGroupsWithItsCollection(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/orders\", nil)\n\tr.Handle(\"PUT\", \"/orders/:id\", nil)\n\tr.Handle(\"DELETE\", \"/orders/:id\", nil)")), contracts.RuleHandrolledCRUD)
}
func TestSweepCoreFrameworkSurfaceIsNotAResource(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/__gofastr/jobs\", nil)\n\tr.Handle(\"POST\", \"/__gofastr/jobs\", nil)\n\tr.Handle(\"DELETE\", \"/__gofastr/jobs/{id}\", nil)")), contracts.RuleHandrolledCRUD, "/__gofastr")
}
func TestSweepCoreBatteryTreesAreNotHandrolled(t *testing.T) {
	assertNot(t, fixture1(t, "battery/email/send.go", sweepSMTP), contracts.RuleHandrolledBattery, "battery tree")
}
func TestSweepCoreFileUsingTheBatteryIsComposition(t *testing.T) {
	assertNot(t, fixture1(t, "mail.go", "package main\nimport (\"net/smtp\"; \"github.com/DonaldMurillo/gofastr/battery/email\")\nvar _ = smtp.SendMail\nvar _ email.Mailer\n"), contracts.RuleHandrolledBattery, "composition")
}
func TestSweepCoreUnmountedSourceNeedsASegmentBoundary(t *testing.T) {
	out, err := codegen.Stamp("send.go", sweepSMTP, codegen.Marker{Generator: "unmount", Kind: codegen.KindScaffold, Version: "v0.91.0", Source: "github.com/DonaldMurillo/gofastr/battery/emailer"})
	if err != nil {
		t.Fatal(err)
	}
	assertHas(t, fixture1(t, "unmounted/send.go", out), contracts.RuleHandrolledBattery)
}
func TestSweepCoreTableNameOutsideATablePositionIsClean(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"entities.go": sweepPostsEntity, "report.go": "package main\nimport \"database/sql\"\nfunc count(db *sql.DB) { _, _ = db.Query(\"SELECT posts FROM metrics\") }\n"}), contracts.RuleRawSQLOverRepo, "column")
}
func TestSweepCoreReportingQueryMarkerIsHonoured(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"entities.go": sweepPostsEntity, "report.go": "package main\nimport \"database/sql\"\nfunc count(db *sql.DB) {\n\t// reporting-query: admin count\n\t_, _ = db.Query(\"SELECT COUNT(*) FROM posts\")\n}\n"}), contracts.RuleRawSQLOverRepo, "reporting-query")
}
func TestSweepCoreLegacyAnnotationStopsAtAFunction(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"entities.go": sweepPostsEntity, "report.go": "package main\nimport \"database/sql\"\nfunc a() {\n\t// safe-sql: belongs to a\n}\nfunc f(db *sql.DB) { _, _ = db.Query(\"SELECT * FROM posts\") }\n"}), contracts.RuleRawSQLOverRepo)
}

func TestProductionDefaults(t *testing.T) {
	for _, id := range []string{"GOFASTR1101", "GOFASTR1102", "GOFASTR1103", "GOFASTR1109", "GOFASTR1902"} {
		rule, ok := contracts.LookupRule(id)
		if !ok || contracts.DefaultConfig().SeverityFor(rule) != contracts.SeverityError {
			t.Errorf("%s must fail at the default threshold", id)
		}
	}
}

func TestDeferralEvidenceIsExactAndRunScoped(t *testing.T) {
	dir := t.TempDir()
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.26\n")
	write("main.go", entitySource+`
var check = framework.AccessControl{Read:"orders:read"}
`)
	write("gofastr.settings.yml", `contracts:
  defer:
    - rule: GOFASTR1103
      entity: orders
      reason: Waiting on fixtures
    - rule: GOFASTR1102
      permission: orders:read
      reason: Waiting on auth tests
    - rule: accessibility/missing-axe-coverage
      route: /pricing
      reason: Browser tests pending
    - rule: seo/missing-description
      route: /pricing
      reason: Copy review
`)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) *contracts.Report {
		t.Helper()
		return checkRequirements(t, pass, want)

	}
	check("unverified", "unverified", "unverified", "unverified")
	if err := axecov.Record(dir, "/other", "light"); err != nil {
		t.Fatal(err)
	}
	write(semcov.FileName, `{"version":1,"permissions":["orders:write"]}`)
	r := check("open", "open", "open", "unverified")
	if d := assertHas(t, r.Diagnostics, contracts.RuleEntityNotExercised); d.Evidence["entity"] != "posts" || d.Severity != contracts.SeverityError {
		t.Fatalf("unrelated entity must still fail: %+v", d)
	}
	for _, d := range r.Diagnostics {
		if d.RuleID == contracts.RulePermissionNotExercised || d.RuleID == contracts.RuleEntityNotExercised && d.Evidence["entity"] == "orders" {
			t.Fatalf("unexpected ordinary finding %+v", d)
		}
	}
	write(semcov.FileName, `{"version":1,"permissions":["orders:read"],"entities":{"orders":["create"]}}`)
	if err := axecov.Record(dir, "/pricing", "light"); err != nil {
		t.Fatal(err)
	}
	r = check("resolved", "resolved", "resolved", "unverified")
	if r.PendingDeferrals() != 1 {
		t.Fatal("Missing SEO audit must remain pending")
	}
	checkDeferredSARIF(t, r)
	cfg.Coverage.Entities = false
	check("unverified", "resolved", "resolved", "unverified")
	if err := os.Remove(filepath.Join(dir, semcov.FileName)); err != nil {
		t.Fatal(err)
	}
	check("unverified", "unverified", "resolved", "unverified")
}

func TestPermissionOnlyPackageRequiresCoverage(t *testing.T) {
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{
		"main.go":       "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nfunc check() { access.Can(nil,\"orders:read\") }\n",
		semcov.FileName: `{"version":1}`,
	})
	assertHas(t, ds, contracts.RulePermissionNotExercised)
}

func TestNativeDesktopEntryPoint(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	write("web/main.go", `package main
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func main(){ uihost.New(nil) }`)
	write("window.go", `package main
import desktop "github.com/DonaldMurillo/gofastr/battery/desktop/native"
func openWindow(){ desktop.New() }
func start(){ openWindow() }`)
	if err := os.Mkdir(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	for entry, want := range map[string]bool{"start()": false, "": true} {
		write("main.go", `package main
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func main(){ uihost.New(nil); `+entry+` }`)
		p, err := contracts.NewPass(dir, contracts.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		if got := analyzers.HasScreens(p); got != want {
			t.Errorf("main entry %q, HasScreens=%v", entry, got)
		}
		checkForeignAudit(t, p, want)
		p.SEOFiles = map[string]bool{"main.go": true}
		if !analyzers.HasScreens(p) {
			t.Error("excluded desktop helper suppressed web app")
		}
		p.SEOFiles = nil
		p.SEOPackage = "web"
		if !analyzers.HasScreens(p) {
			t.Error("desktop root suppressed web app audit")
		}
	}
}

func checkForeignAudit(t *testing.T, p *contracts.Pass, want bool) {
	t.Helper()
	p.SEOPackage = "."
	p.RequireSEO = true
	data, err := json.Marshal(contracts.SEOAudit{Version: contracts.SEOAuditVersion, Package: "web", Source: p.SEOSource(), Pages: []contracts.SEOPage{{Path: "/", Axe: []string{"color-contrast"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Root, contracts.SEOFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo", "accessibility"}})
	if err != nil || (len(report.Errors) > 0) != want {
		t.Fatalf("expected browser checks=%v, foreign audit errors: %v %v", want, report.Errors, err)
	}
	assertNot(t, report.Diagnostics, contracts.RuleAxeViolation, "web evidence belongs to a different package")
}

func TestVitalsThresholdsAndExactDeferral(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := contracts.DefaultConfig()
	cfg.Deferrals = []contracts.Deferral{{RuleID: contracts.RuleSEOLCP, Selector: "route", Target: "/plans", Reason: "New hero image pending"}}
	p, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	page := func(path string, lcp, cls, inp float64) contracts.SEOPage {
		return contracts.SEOPage{Path: path, Checks: map[string]bool{
			contracts.RuleSEOTitle: true, contracts.RuleSEODescription: true, contracts.RuleSEOCanonical: true,
			contracts.RuleSEOIndexing: true, contracts.RuleSEOSitemap: true, contracts.RuleSEORobots: true,
		}, Vitals: &contracts.CoreWebVitals{LCPMillis: &lcp, CLS: &cls, INPMillis: &inp}}
	}
	run := func(version int, pages ...contracts.SEOPage) *contracts.Report {
		t.Helper()
		return runVitals(t, dir, p, version, pages)

	}
	const version = contracts.SEOAuditVersion
	good := page("/plans", 2500, 0.1, 200)
	if r := run(version, good); !r.Passed() || r.PendingDeferrals() != 0 || len(r.Deferred) != 1 {
		t.Fatalf("at threshold: %+v", r)
	}
	slow := page("/plans", 2500.01, 0, 0)
	if r := run(version, slow); !r.Passed() || r.PendingDeferrals() != 1 || r.Deferred[0].Status != "open" {
		t.Fatalf("deferred page: %+v", r)
	}
	r := run(version, slow, page("/other", 2501, 0.10001, 201))
	if r.Passed() || r.Counts.Errors != 3 {
		t.Fatalf("unrelated page escaped: %+v", r)
	}
	checkVitalEvidence(t, r)
	good.Vitals = nil
	if r := run(version, good); r.Passed() || r.PendingDeferrals() != 1 || r.Counts.Errors != 2 {
		t.Fatalf("missing measurements passed: %+v", r)
	}
	checkInterruptedAudit(t, dir, p)
	p.RequireSEO = true
	checkOutdatedAudit(t, run, good)
}

func checkInterruptedAudit(t *testing.T, dir string, p *contracts.Pass) {
	t.Helper()
	for body, unreadable := range map[string]bool{`{"incomplete":true}`: false, `{"version":99,"source":"x","pages":[]}`: true, `{"incomplete":`: true} {
		if err := os.WriteFile(filepath.Join(dir, contracts.SEOFile), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		r, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo"}})
		if err != nil {
			t.Fatal(err)
		}
		if (len(r.Errors) != 0) != unreadable {
			t.Fatalf("audit file %s: analyzer errors %v", body, r.Errors)
		}
		if !unreadable && !strings.Contains(assertHas(t, r.Diagnostics, contracts.RuleSEOCoverage).Message, "did not finish") {
			t.Fatalf("interrupted audit: %+v", r.Diagnostics)
		}
	}
}

func checkOutdatedAudit(t *testing.T, run func(int, ...contracts.SEOPage) *contracts.Report, page contracts.SEOPage) {
	t.Helper()
	for _, old := range []int{1, 2} {
		if r := run(old, page); r.Passed() || r.PendingDeferrals() != 1 || len(r.Errors) == 0 {
			t.Fatalf("v%d evidence passed: %+v", old, r)
		}
	}
}

func checkDeferredSARIF(t *testing.T, r *contracts.Report) {
	t.Helper()
	data, err := contracts.FormatSARIF(r, "test")
	var doc struct {
		Runs []struct {
			Properties struct {
				Deferred []contracts.DeferredRequirement
			}
		}
	}
	if err != nil || json.Unmarshal(data, &doc) != nil || len(doc.Runs) != 1 || len(doc.Runs[0].Properties.Deferred) != 4 {
		t.Fatalf("missing SARIF checklist: %v %s", err, data)
	}
}

func checkRequirements(t *testing.T, pass *contracts.Pass, want []string) *contracts.Report {
	t.Helper()
	r, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) != 0 || len(r.Deferred) != len(want) {
		t.Fatalf("errors %v, deferred %+v", r.Errors, r.Deferred)
	}
	for i, status := range want {
		if r.Deferred[i].Status != status {
			t.Fatalf("want %s for %+v", status, r.Deferred[i])
		}
	}
	return r
}

func runVitals(t *testing.T, dir string, p *contracts.Pass, version int, pages []contracts.SEOPage) *contracts.Report {
	t.Helper()
	data, err := json.Marshal(contracts.SEOAudit{Version: version, Source: p.SEOSource(), Pages: pages})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, contracts.SEOFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo"}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkVitalEvidence(t *testing.T, r *contracts.Report) {
	t.Helper()
	for _, id := range []string{contracts.RuleSEOLCP, contracts.RuleSEOCLS, contracts.RuleSEOINP} {
		d := assertHas(t, r.Diagnostics, id)
		if d.Evidence["route"] != "/other" || d.Evidence["limit"] == "" || d.Evidence["value"] == "" || d.Severity != contracts.SeverityError {
			t.Fatalf("bad evidence: %+v", d)
		}
	}
}
