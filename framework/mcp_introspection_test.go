package framework

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

// WithMCPApp bundles an MCP App, a ui:// resource plus the tool that opens
// it, onto the app's /mcp server, registered during InitPlugins.
func TestWithMCPApp_RegistersResourceAndTool(t *testing.T) {
	app := mcpInitApp(t, WithMCPApp(mcp.AppConfig{
		Name: "studio", Description: "open the studio widget", InputSchema: map[string]any{"type": "object"},
		Handler: noopTool, ResourceURI: "ui://demo/studio.html", HTML: "<h1>studio</h1>",
	}))
	found := mcpFindTool(app, "studio")
	wantFalse(t, found == nil, "studio tool not registered")
	ui, _ := found.Meta["ui"].(map[string]any)
	checkFalsef(t, ui == nil || ui["resourceUri"] != "ui://demo/studio.html", "tool _meta ui.resourceUri wrong: %v", found.Meta)
	checkAnyEq(t, mustVal(app.MCP.CallTool(context.Background(), "studio", nil))(t), "ok")
}

func TestWithMCPApp_DuplicateNameFailsBuild(t *testing.T) {
	cfg := mcp.AppConfig{Name: "dup", Handler: answerWith(nil, nil), ResourceURI: "ui://demo/a.html", HTML: "<p>a</p>"}
	cfg2 := cfg
	cfg2.ResourceURI = "ui://demo/b.html"
	wantErr(t, NewApp(WithMCPApp(cfg), WithMCPApp(cfg2)).InitPlugins(), "duplicate MCP app tool name should fail the build")
}

func TestExplicitControlGateInDev(t *testing.T) {
	setDevEnv(t)
	app := NewApp(WithMCPControlGate(MCPRequireRole("ops")))
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	mustInit(t, app)
	for label, ctx := range map[string]context.Context{"anon": context.Background(), "member": roleCtx("member")} {
		checkFalsef(t, toolListedFor(app, ctx, "app_module_disable"), "SECURITY: [authz] %s listed app_module_disable", label)
		checkErrf(t, callModTool(app, ctx, "app_module_disable", "reports"), "SECURITY: [authz] %s called app_module_disable", label)
	}
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: [authz] unauthorized call disabled reports")
	mustf(t, callModTool(app, roleCtx("ops"), "app_module_disable", "reports"), "ops caller refused")
}

func TestLiveEnvironmentNeverImpliesMCP(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Setenv("GOFASTR_ENV", env)
		app := mcpInitApp(t)
		checkFalsef(t, app.mcpAutoMount || app.mcpControl || app.mcpIntrospection || app.routerHasMCPRoute(), "%s enabled development MCP", env)
	}
}

// WithMCPControl is the mutating half of the MCP surface: a locally
// connected agent can toggle modules on the RUNNING app. Registered
// separately from WithMCPIntrospection so read-only introspection can
// ship to surfaces where mutation must stay off.
//
// The explicit opt-in gates its tools on an admin
// (TestControlToolsGatedInProduction), so these calls carry one on
// the context, as a real /mcp request would, via the session
// middleware on that route.
func TestMCPControlTogglesModules(t *testing.T) {
	app := controlApp(t)
	out := callToolMap(t, app, mcpCallerCtx(), "app_module_disable", map[string]any{"name": "reports"})
	wantFalse(t, app.Modules().Enabled("reports"), "module still enabled after app_module_disable")
	wantFalsef(t, out["enabled"] != false || out["name"] != "reports", "unexpected disable payload: %#v", out)
	mustf(t, callModTool(app, mcpCallerCtx(), "app_module_enable", "reports"), "app_module_enable")
	wantTrue(t, app.Modules().Enabled("reports"), "module still disabled after app_module_enable")
}

func TestMCPControlUnknownModuleErrors(t *testing.T) {
	app := mcpInitApp(t, WithMCPControl())
	wantErrContains(t, callModTool(app, mcpCallerCtx(), "app_module_enable", "ghost"), "not registered")
	wantErr(t, err2(app.MCP.CallTool(mcpCallerCtx(), "app_module_disable", map[string]any{})), "missing name must error")
}

// The dev loop implies the whole MCP agent surface without any option:
// `gofastr dev` (GOFASTR_DEV) is livereload for agents. Introspection
// AND control tools register on a plain NewApp().
func TestDevLoopImpliesMCPSurface(t *testing.T) {
	setDevLoopEnv(t)
	app := mcpInitApp(t)
	for _, want := range []string{"app_routes", "app_module_enable", "app_module_disable"} {
		checkTruef(t, app.MCP.HasTool(want), "dev loop did not imply tool %q", want)
	}
}

func TestDevMCPOptOutEnv(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	wantEq(t, len(mcpInitApp(t).MCP.ListTools()), 0)
}

func TestDevMCPOffInProductionEnv(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "production")
	wantEq(t, len(mcpInitApp(t).MCP.ListTools()), 0)
}

// Older scaffolds hand-mount POST /mcp. The dev-implied auto-mount must
// yield to it, running an existing app under `gofastr dev` can never
// become a route-conflict panic.
func TestDevImpliedMountYieldsToManualMCPRoute(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	app := NewApp()
	app.Router().Handle("POST", "/mcp", app.MCP)
	ready, done := make(chan string, 1), make(chan error, 1)
	app.OnReady(func(addr string) { ready <- addr })
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("Start failed (dev auto-mount conflicted with manual /mcp?): %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server never became ready")
	}
	http.DefaultClient.CloseIdleConnections()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mustf(t, app.Shutdown(shutdownCtx), "shutdown")
}

// In the dev loop, entity DATA tools are implied too: every
// CRUD-enabled entity serves its MCP tools without `MCP: true`, the
// local agent can read and write app data. Outside dev the explicit
// flag stays the only path.
func TestDevLoopImpliesEntityMCPTools(t *testing.T) {
	setDevLoopEnv(t)
	app := postsEntityApp(t)
	for _, want := range []string{"posts_list", "posts_create", "posts_update", "posts_delete"} {
		checkTruef(t, app.MCP.HasTool(want), "dev loop did not imply entity tool %q", want)
	}
}

func TestNoDevEntityMCPStaysOptIn(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	wantFalse(t, postsEntityApp(t).MCP.HasTool("posts_create"), "entity MCP tools registered outside dev without MCP: true")
}

// Control tools must not piggyback on introspection: read-only opt-in
// stays read-only.
func TestIntrospectionAloneRegistersNoControlTools(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	wantFalse(t, app.MCP.HasTool("app_module_enable"), "introspection-only app registered app_module_enable")
	wantFalse(t, app.MCP.HasTool("app_module_disable"), "introspection-only app registered app_module_disable")
}

func TestReadinessToolReportsDraining(t *testing.T) {
	for _, withCheck := range []bool{true, false} {
		app := NewApp(WithMCPIntrospection())
		calls := 0
		if withCheck {
			app.RegisterReadiness("healthy", func(context.Context) error { calls++; return nil })
		}
		mustInit(t, app)
		app.draining.Store(true)
		got := callReadiness(t, app, t.Context())
		wantFalsef(t, got["ready"] != false || got["reason"] != "draining" || calls != 0, "readiness=%v checks run=%d", got, calls)
	}
}

// Property: a Hidden field never reaches a published tool schema. An
// entity Endpoint with MCP: true registers its twin via
// openapi.EndpointInputSchema(endpoint) (app.registerEntityEndpoints and
// the routegroup variant), and tools/list serves that inputSchema to any
// caller the gate lets see the tool at all — per WithToolGate's own doc,
// "the inputSchema is the disclosure". Reusing the entity's field slice
// for the endpoint's InputSchema — the pattern entity.Endpoint's docs
// invite ("the same representation the entity's own CRUD schema is built
// from") — must not publish the hidden column's name or wire key there,
// neither as a property nor as a required entry.
//
// The CRUD-generated tools build their schemas from VisibleFields; only
// the custom-endpoint path feeds an unfiltered developer slice into a
// published tool schema.
func TestMCPEndpointToolSchemaExcludesHidden(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "internal_note", Type: schema.String, Hidden: true, Required: true},
		{Name: "audit_meta", Type: schema.String, Hidden: true, Required: true, WireName: "auditMeta"},
	}
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("invoices", entity.EntityConfig{
		Table: "invoices", Fields: fields, Exposure: &entity.ExposureConfig{CRUD: new(false)},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "export", Name: "export_invoices", MCP: true, MCPHandler: noopTool, InputSchema: fields}},
	})
	found := mcpFindTool(app, "export_invoices")
	wantFalse(t, found == nil || found.InputSchema == nil, "export_invoices tool not registered")
	props, ok := found.InputSchema["properties"].(map[string]any)
	wantTruef(t, ok, "tool inputSchema properties are %T, not map[string]any", found.InputSchema["properties"])
	wantMapKey(t, props, "title")
	for _, hidden := range []string{"internal_note", "internalNote", "audit_meta", "auditMeta"} {
		checkNoMapKey(t, props, hidden)
	}
	reqs, ok := found.InputSchema["required"].([]string)
	wantTruef(t, ok, "tool inputSchema required list missing or not []string: %#v", found.InputSchema["required"])
	for _, r := range reqs {
		checkFalsef(t, slices.Contains([]string{"internal_note", "audit_meta"}, r), "SECURITY: [framework] hidden field %q listed as required", r)
	}
}

// An entity's MCP tools used to list for every caller: the route refused a
// viewer's notes_delete, but tools/list still handed them the tool and its
// input schema. Each tool now carries its operation's Access permission as
// a listing gate, judged for any caller the MCP request already resolved.
func TestEntityMCPToolsListOnlyWhatTheCallerMayDo(t *testing.T) {
	app := NewApp(WithDB(sqliteDB(t)))
	app.Entity("notes", entity.EntityConfig{
		Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{MCP: true, Access: entity.AccessControl{Read: "notes:read", Create: "notes:write", Update: "notes:write", Delete: "notes:admin"}},
	})
	policy := NewRolePolicy()
	policy.Grant("viewer", "notes:read")
	policy.Grant("editor", "notes:read", "notes:write")
	policy.Grant("admin", "notes:read", "notes:write", "notes:admin")
	as := func(role string) context.Context {
		return WithRoles(WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: role}), policy), []string{role})
	}
	all := []string{"notes_create", "notes_delete", "notes_get", "notes_list", "notes_update"}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"viewer", as("viewer"), []string{"notes_get", "notes_list"}},
		{"editor", as("editor"), []string{"notes_create", "notes_get", "notes_list", "notes_update"}},
		{"admin", as("admin"), all},
		{"no role", as("nobody"), nil},
		{"unresolved", context.Background(), all},
	} {
		got := entityToolNames(t, app, tc.ctx, "notes_")
		checkTruef(t, slices.Equal(got, tc.want), "SECURITY: [disclosure] %s tools/list = %v, want %v", tc.name, got, tc.want)
	}
	resp := callMCPAs(t, app, as("viewer"), "notes_create", map[string]any{"title": "x"})
	wantFalse(t, resp.Error == nil, "SECURITY: [authz] a viewer's notes_create call was not refused")
	checkEq(t, resp.Error.Code, mcp.ErrInvalidParams)
	checkEq(t, resp.Error.Message, `tool "notes_create" not found`)
}

// A grouped entity's route runs the group's own middleware, which may
// install a policy the /mcp request never sees. Judging on the /mcp
// context's policy would hide a tool the group's policy allows, so the
// grouped entity's tools are left to the route.
func TestGroupedEntityMCPToolsAreLeftToTheRoute(t *testing.T) {
	app := NewApp(WithDB(sqliteDB(t)))
	groupPolicy, rootPolicy := NewRolePolicy(), NewRolePolicy()
	groupPolicy.Grant("viewer", "notes:read", "notes:write")
	rootPolicy.Grant("viewer", "notes:read")
	g := app.Group("/team", routegroup.WithAccess(AccessMiddleware(groupPolicy, func(context.Context) []string { return []string{"viewer"} })))
	app.GroupEntity(g, "notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}, Exposure: &entity.ExposureConfig{MCP: true, Access: entity.AccessControl{Read: "notes:read", Create: "notes:write"}}})
	ctx := WithRoles(WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: "v"}), rootPolicy), []string{"viewer"})
	checkTruef(t, slices.Contains(entityToolNames(t, app, ctx, "notes_"), "notes_create"), "SECURITY: [authz] grouped notes_create hidden on root policy")
}

var (
	postsSimpleCfg = entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false)
	postsMCPCfg    = entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{MCP: true}}.WithTimestamps(false)
)

// An entity that opts into MCP tools (Exposure.MCP: true) registers its
// tools on app.MCP, but without WithMCP() (or a hand-mounted /mcp route)
// nothing serves them in production. Dev auto-mounts /mcp, so the
// misconfiguration is invisible until deploy day: boot must warn instead.
func TestStartWarnsWhenEntityMCPToolsUnreachable(t *testing.T) {
	got := entityMCPWarningLog(t, postsMCPCfg)
	checkContains(t, got, "/mcp")
	checkContains(t, got, "WithMCP()")
}

// The warning is specific: WithMCP() mounting /mcp silences it.
func TestStartEntityMCPWarningSilencedByWithMCP(t *testing.T) {
	checkNotContains(t, entityMCPWarningLog(t, postsMCPCfg, WithMCP()), "WithMCP()")
}

// Entities that never opted into MCP tools must not trigger the warning.
func TestStartNoEntityMCPWarningWithoutOptIn(t *testing.T) {
	checkNotContains(t, entityMCPWarningLog(t, postsSimpleCfg), "MCP")
}

// The mutating control tools already refused an unauthenticated CALL, but
// they still appeared in tools/list with their full input schema, mcp.Gated
// wraps handlers, and the listing never consulted it. An anonymous caller
// learned that this app can be reconfigured over MCP and exactly how.
func TestControlToolsHiddenFromUnauthenticatedList(t *testing.T) {
	names := toolNames(t, NewApp(WithMCPControl()), context.Background())
	for _, n := range names {
		checkFalsef(t, strings.HasPrefix(n, "app_module_"), "SECURITY: [disclosure] unauthenticated tools/list exposed %q; got %v", n, names)
	}
}

// WithMCPGate closes the whole data surface for hosts whose /mcp is private.
func TestWithMCPGateClosesDiscovery(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithMCPGate(func(context.Context) error { return errAuthRequired }))
	wantFalse(t, mcpReq(app, context.Background(), "tools/list").Error == nil, "SECURITY: [disclosure] WithMCPGate did not cover tools/list")
	init := mcpReq(app, context.Background(), "initialize")
	checkTruef(t, init.Error == nil, "initialize refused: %v", init.Error)
}

// WithMCPGate set the gate on whatever server existed when the option ran,
// so a later WithMCPServer swapped in an ungated one: the order of two
// options decided whether /mcp was private.
func TestMCPGateSurvivesWithMCPServer(t *testing.T) {
	s := mcp.NewServer()
	app := NewApp(WithMCPGate(func(context.Context) error { return errAuthRequired }), WithMCPServer(s), WithMCP())
	wantTrue(t, app.MCP == s, "WithMCPServer did not install the server")
	wantFalse(t, mcpReq(app, context.Background(), "tools/list").Error == nil, "SECURITY: [authz] WithMCPGate before WithMCPServer left the served server ungated")
}

// MCPRequireUser is the predicate the framework ships for direct-handler
// tools. It must refuse a context with no resolved principal and accept one
// that has one, a gate that accepted anonymous callers would be worse than
// no gate, because it reads as protection.
func TestMCPRequireUserRefusesAnonymous(t *testing.T) {
	wantErr(t, MCPRequireUser()(context.Background()), "SECURITY: [authz] MCPRequireUser accepted a context with no user")
}

// TestMCPAppRoutinesListsRegisteredRoutines pins app_routines surfaces every
// registered routine with name, dialect, checksum, and ledger state.
func TestMCPAppRoutinesListsRegisteredRoutines(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite,
		migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"},
		migrate.Routine{Name: "pg_only", Up: "CREATE OR REPLACE FUNCTION pg_only() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql", Dialect: migrate.DialectPostgres})
	migrateRoutines(t, db, app)
	text := appRoutinesText(t, app)
	for _, want := range []string{"f1", "pg_only", "postgres", "present"} {
		checkContains(t, text, want)
	}
}

// TestMCPAppRoutinesReportsLedgerDrift proves that when the registered Up
// drifts from the ledger checksum, the tool surfaces "drifted".
func TestMCPAppRoutinesReportsLedgerDrift(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1 AS a"})
	migrateRoutines(t, db, app)
	execSQL(t, db, "UPDATE gofastr_routines SET checksum = 'deadbeef' WHERE name = 'f1'")
	checkContains(t, appRoutinesText(t, app), "drifted")
}

// TestMCPAppRoutinesReportsMissingLedgerRow proves that when no ledger row
// exists for a registered routine (e.g. auto-migrate was skipped), the tool
// surfaces "missing".
func TestMCPAppRoutinesReportsMissingLedgerRow(t *testing.T) {
	app, _ := routinesApp(t, DialectSQLite, migrate.Routine{Name: "never_applied", Up: "DROP VIEW IF EXISTS never_applied;\nCREATE VIEW never_applied AS SELECT 1"})
	text := appRoutinesText(t, app)
	checkContains(t, text, "never_applied")
	checkContains(t, text, "missing")
}

// A ledger that exists but cannot be read is not an empty ledger: the
// routine's state is unknown, not missing.
func TestRoutinesUnreadableLedgerUnknown(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	execSQL(t, db, `CREATE TABLE gofastr_routines (name TEXT PRIMARY KEY)`)
	checkEq(t, routineField(t, appRoutinesMap(t, app), "f1", "ledger_state"), any("unknown"))
}

// The ledger read runs under the caller's context: a call whose request
// is gone does not hold a connection waiting on the ledger.
func TestRoutinesLedgerReadUsesCallerCtx(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	migrateRoutines(t, db, app)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	checkEq(t, routineField(t, app.routinesSnapshot(ctx), "f1", "ledger_state"), any("unknown"))
}

// After boot, a call does not probe the dialect again: the probe ran on a
// background context with three 5s attempts, so a call on an exhausted
// pool held its caller about 15s whatever its context said. The boot's
// seed-hook probe fills the App's dialect cache, and the tool reads it.
func TestRoutinesNoDialectProbeAfterBoot(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	mustf(t, app.runSeedHooksSerialized(), "seed hooks")
	db.SetMaxOpenConns(1)
	held := mustVal(db.Conn(context.Background()))(t)
	defer held.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_ = app.routinesSnapshot(ctx)
	wantFalsef(t, time.Since(start) > 2*time.Second, "app_routines on a canceled context took %s", time.Since(start))
}

// TestMCPAppRoutinesSurvivesNilDB proves the tool returns the static fields
// (name, dialect, checksum) and an "unknown" ledger/liveness state when no DB
// is wired. Never panics.
func TestMCPAppRoutinesSurvivesNilDB(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	app.Routine(migrate.Routine{Name: "f1", Up: "SELECT 1"})
	text := appRoutinesText(t, app)
	checkContains(t, text, "f1")
	checkContains(t, text, "unknown")
}

// TestMCPAppRoutines_ListedInGuidance pins the guidance-pin contract for the
// new tool: it must be registered when WithMCPIntrospection is on.
func TestMCPAppRoutines_ListedInGuidance(t *testing.T) {
	wantTrue(t, mcpInitApp(t, WithMCPIntrospection()).MCP.HasTool("app_routines"), "app_routines not registered")
}

// TestApp_RoutinesFS_PlaysWithIntrospection pins the full happy path:
// routines loaded from FS are visible through app_routines.
func TestApp_RoutinesFS_PlaysWithIntrospection(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite)
	app.RoutinesFS(fstest.MapFS{"db/routines/embedded.sql": &fstest.MapFile{Data: []byte("DROP VIEW IF EXISTS embedded;\nCREATE VIEW embedded AS SELECT 1 AS x")}}, "db/routines")
	migrateRoutines(t, db, app)
	checkContains(t, appRoutinesText(t, app), "embedded")
}

// TestMCPAppRoutines_ProbesPgLiveness proves the Postgres liveness probe:
// a routine that's been applied reports liveness=present via a real
// pg_proc / pg_views lookup. Uses a real Postgres testcontainer.
func TestMCPAppRoutines_ProbesPgLiveness(t *testing.T) {
	app, db := routinesApp(t, DialectPostgres,
		migrate.Routine{Name: "live_fn", Up: "CREATE OR REPLACE FUNCTION live_fn() RETURNS int AS $$ SELECT 42 $$ LANGUAGE sql"},
		migrate.Routine{Name: "live_view", Up: "CREATE OR REPLACE VIEW live_view AS SELECT 1 AS x"})
	migrateRoutines(t, db, app)
	routines := appRoutinesMap(t, app)["routines"].([]map[string]any)
	wantEq(t, len(routines), 2)
	for _, r := range routines {
		checkAnyEq(t, r["liveness"], "present")
		checkAnyEq(t, r["ledger_state"], "present")
	}
}

// TestMCPAppRoutines_ReportsAbsentObjectOnPG proves the liveness probe
// reports "absent" on Postgres when the registered routine was never applied
// (so the catalog has no matching pg_proc / pg_views entry).
func TestMCPAppRoutines_ReportsAbsentObjectOnPG(t *testing.T) {
	app, db := routinesApp(t, DialectPostgres, migrate.Routine{Name: "phantom_fn", Up: "CREATE OR REPLACE FUNCTION phantom_fn() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"})
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: app.Registry, Routines: []migrate.Routine{{Name: "seed", Up: "CREATE OR REPLACE FUNCTION seed() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"}}}), "seed migrate")
	res := appRoutinesMap(t, app)
	checkAnyEq(t, routineField(t, res, "phantom_fn", "liveness"), "absent")
	checkAnyEq(t, routineField(t, res, "phantom_fn", "ledger_state"), "missing")
}

// TestMCPIntrospectionDisabledByDefault pins the opt-in contract:
// NewApp without WithMCPIntrospection() registers no introspection
// tools.
func TestMCPIntrospectionDisabledByDefault(t *testing.T) {
	app := mcpInitApp(t)
	for _, name := range []string{"app_routes", "app_plugins", "app_batteries", "app_config", "app_readiness"} {
		checkFalsef(t, app.MCP.HasTool(name), "introspection tool %q registered without WithMCPIntrospection()", name)
	}
}

// TestMCPIntrospectionRegistersTools pins that WithMCPIntrospection()
// installs the introspection tools (the docs tools are
// framework.WithMCPTools(mcptools.Register) from framework/docs/mcptools, a separate opt-in).
func TestMCPIntrospectionRegistersTools(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	for _, name := range []string{"app_routes", "app_plugins", "app_batteries", "app_config", "app_readiness"} {
		checkTruef(t, app.MCP.HasTool(name), "introspection tool %q was not registered", name)
	}
}

// TestMCPAppRoutesReturnsRegisteredRoutes pins app_routes against a few
// hand-registered routes.
func TestMCPAppRoutesReturnsRegisteredRoutes(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.Router().Get("/health", noopHTTP)
	app.Router().Post("/users", noopHTTP)
	mustInit(t, app)
	got := map[string]string{}
	for _, r := range callToolMap(t, app, context.Background(), "app_routes", map[string]any{})["routes"].([]map[string]any) {
		got[r["pattern"].(string)] = r["method"].(string)
	}
	checkEq(t, got["/health"], "GET")
	checkEq(t, got["/users"], "POST")
}

// TestMCPAppConfigReturnsSnapshot pins app_config against a set
// AppConfig.
func TestMCPAppConfigReturnsSnapshot(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection(), WithConfig(AppConfig{Name: "introspect-test", DebugEndpoints: true}))
	m := callToolMap(t, app, context.Background(), "app_config", map[string]any{})
	checkAnyEq(t, m["name"], "introspect-test")
	checkAnyEq(t, m["debug_endpoints"], true)
}

// TestMCPAppReadinessReportsChecks pins app_readiness round-trips the
// registered checks correctly.
func TestMCPAppReadinessReportsChecks(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("good", func(context.Context) error { return nil })
	app.RegisterReadiness("bad", func(context.Context) error { return errSentinel })
	mustInit(t, app)
	m := callReadiness(t, app, context.Background())
	checkAnyEq(t, m["ready"], false)
	statusByName := map[string]string{}
	for _, c := range m["checks"].([]map[string]any) {
		statusByName[c["name"].(string)] = c["status"].(string)
	}
	checkEq(t, statusByName["good"], "ok")
	checkEq(t, statusByName["bad"], "error")
}

// TestMCPAppReadinessAllOKReportsReady catches the regression where the
// aggregate "ready" bool was derived from a Status field the underlying
// helper never sets, so all-passing checks still reported ready=false.
func TestMCPAppReadinessAllOKReportsReady(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("good", func(context.Context) error { return nil })
	mustInit(t, app)
	checkAnyEq(t, callReadiness(t, app, context.Background())["ready"], true)
}

func TestMCPAppReadinessShutdownDuringCheck(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("dependency", func(ctx context.Context) error { return app.Shutdown(ctx) })
	mustInit(t, app)
	got := callReadiness(t, app, t.Context())
	checks := got["checks"].([]map[string]any)
	wantFalsef(t, got["ready"] != false || got["reason"] != "draining" || checks == nil || len(checks) != 0, "readiness after shutdown began = %v", got)
}

// TestMCPAppReadinessNoChecksNotReady pins that an app with no
// readiness checks registered reports ready=false + a reason, rather
// than silently reporting ready=true, which would hide a wiring miss.
func TestMCPAppReadinessNoChecksNotReady(t *testing.T) {
	m := callReadiness(t, mcpInitApp(t, WithMCPIntrospection()), context.Background())
	checkAnyEq(t, m["ready"], false)
	checkMapKey(t, m, "reason")
}

// TestMCPAppReadinessRedactsEvenWhenVerbose pins that app_readiness
// does NOT honour the App's verbose-readiness flag, /mcp may have a
// different trust boundary than /readyz, so raw error text must never
// leak through introspection.
func TestMCPAppReadinessRedactsEvenWhenVerbose(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithVerboseReadiness())
	app.RegisterReadiness("bad", func(context.Context) error { return errSentinel })
	mustInit(t, app)
	checks := callReadiness(t, app, context.Background())["checks"].([]map[string]any)
	wantEq(t, len(checks), 1)
	checkFalsef(t, checks[0]["error"] == errSentinel.Error(), "error leaked raw text %q under verbose flag", checks[0]["error"])
}

func TestWithMCPInstructionsReachesInitialize(t *testing.T) {
	app := NewApp(WithMCPInstructions("Generate barcodes."), WithMCPServer(mcp.NewServer()))
	resp := mcpReq(app, context.Background(), "initialize")
	wantTruef(t, resp.Error == nil, "initialize: %v", resp.Error)
	wantAnyEq(t, resp.Result.(map[string]any)["instructions"], "Generate barcodes.")
}

func TestOpenAIAppsChallengeServed(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithOpenAIAppsChallenge("  tok_AbC-123.xyz\n")))
	rec := serveReq(t, app.router, http.MethodGet, "/.well-known/openai-apps-challenge", nil)
	wantStatus(t, rec, http.StatusOK)
	wantEq(t, rec.Body.String(), "tok_AbC-123.xyz")
	checkEq(t, rec.Header().Get("Content-Type"), "text/plain; charset=utf-8")
	checkEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
	bare := startAppCleanup(t, NewApp(WithOpenAIAppsChallenge("")))
	wantStatus(t, serveReq(t, bare.router, http.MethodGet, "/.well-known/openai-apps-challenge", nil), http.StatusNotFound)
}

func TestOpenAIAppsChallengeRefusesBadToken(t *testing.T) {
	for name, token := range map[string]string{"newline": "Zq9\nX-Injected: 1", "carriage": "Zq9\rabc", "nul": "Zq9\x00abc", "space": "Zq9 abc", "non-ascii": "Zq9\u202eabc", "del": "Zq9\x7fabc", "too long": "Zq9" + strings.Repeat("a", maxOpenAIAppsChallengeBytes)} {
		t.Run(name, func(t *testing.T) {
			rec := mustPanic(t, func() { WithOpenAIAppsChallenge(token) })
			checkNotContains(t, fmt.Sprint(rec), "Zq9")
		})
	}
}

func TestDevModeWarnsOnUnannotatedTools(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	t.Setenv("GOFASTR_DEV", "")
	must(t, NewApp().MCP.RegisterTool("bare_prod", "", nil, answerWith(nil, nil)))
	wantEq(t, sink.Get("tool"), "", "warned outside dev mode")
	t.Setenv("GOFASTR_DEV", "1")
	must(t, NewApp().MCP.RegisterTool("bare_dev", "", nil, answerWith(nil, nil)))
	wantEq(t, sink.Get("tool"), "bare_dev")
	wantContains(t, sink.Get("missing"), "readOnlyHint")
}

func TestBuiltinMCPToolsCarryListingHints(t *testing.T) {
	setDevLoopEnv(t)
	t.Setenv("GOFASTR_DEV_MCP", "")
	const (
		read   = "readOnly=true destructive=false idempotent=true openWorld=false"
		toggle = "readOnly=false destructive=false idempotent=true openWorld=false"
		write  = "readOnly=false destructive=true idempotent=false openWorld=false"
	)
	want := map[string]string{
		"app_routes": read, "app_plugins": read, "app_batteries": read, "app_modules": read,
		"app_config": read, "app_readiness": read, "app_goroutine_leaks": read,
		"app_routines": read, "app_unmounted": read,
		"app_pages": read, "app_entities": read, "app_find_route": read,
		"contracts_list": read, "contracts_explain": read, "contracts_capabilities": read,
		"contracts_verify": read, "contracts_fix": write,
		"app_module_enable": toggle, "app_module_disable": toggle,
	}
	got := map[string]string{}
	for _, tool := range mcpInitApp(t, WithMCPIntrospection(), WithMCPControl()).MCP.ListTools() {
		got[tool.Name] = hintString(tool.Annotations)
	}
	for name, hints := range want {
		checkEq(t, got[name], hints, name)
	}
	for name := range got {
		checkMapKey(t, want, name)
	}
}

func TestEndpointMCPAnnotationsServed(t *testing.T) {
	ep := func(name string) []entity.Endpoint {
		return []entity.Endpoint{{
			Method: http.MethodGet, Path: "summary", Name: name, MCP: true, Public: true, MCPHandler: noopTool,
			MCPAnnotations: &mcp.Annotations{ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), OpenWorldHint: mcp.Bool(true)},
		}}
	}
	noCRUD, fields := &entity.ExposureConfig{CRUD: new(false)}, []schema.Field{{Name: "n", Type: schema.String}}
	app := NewApp()
	app.Entity("orders", entity.EntityConfig{Fields: fields, Exposure: noCRUD, Endpoints: ep("orders_summary")})
	app.GroupEntity(app.Group("/v2"), "invoices", entity.EntityConfig{Fields: fields, Exposure: noCRUD, Endpoints: ep("invoices_summary")})
	resp := mcpReq(app, context.Background(), "tools/list")
	wantTruef(t, resp.Error == nil, "tools/list: %v", resp.Error)
	listed := unmarshalJSON[struct {
		Tools []struct {
			Name        string          `json:"name"`
			Annotations json.RawMessage `json:"annotations"`
		} `json:"tools"`
	}](t, mustMarshalJSON(t, resp.Result))
	got := map[string]string{}
	for _, tool := range listed.Tools {
		got[tool.Name] = string(tool.Annotations)
	}
	const want = `{"readOnlyHint":true,"destructiveHint":false,"openWorldHint":true}`
	checkEq(t, got["orders_summary"], want, "orders_summary")
	checkEq(t, got["invoices_summary"], want, "invoices_summary")
}

func TestDevWarningsCoverToolsOnACustomServer(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	t.Setenv("GOFASTR_DEV", "1")
	custom := mcp.NewServer()
	must(t, custom.RegisterTool("early_bare", "", nil, answerWith(nil, nil)))
	NewApp(WithMCPServer(custom))
	wantEq(t, sink.Get("tool"), "early_bare")
}

// TestMCPManifest_ServedWhenMCPMounted pins the is-agentic mcp-server
// contract: with WithMCP the manifest is 200 application/json naming the
// /mcp endpoint and its streamable-http transport, in BOTH field
// conventions (flat endpoint/transport and nested mcpServers).
func TestMCPManifest_ServedWhenMCPMounted(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "manifest-app"}), WithMCP())
	app.Entity("posts", postsSimpleCfg)
	rec := getManifest(startAppCleanup(t, app))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Header().Get("Content-Type"), "json")
	doc := decodeJSON[struct {
		Name, Description, Endpoint, Transport string
		MCPServers                             map[string]struct{ URL, Transport string } `json:"mcpServers"`
	}](t, rec)
	checkTruef(t, strings.HasSuffix(doc.Endpoint, "/mcp"), "endpoint %q", doc.Endpoint)
	checkEq(t, doc.Transport, "streamable-http")
	checkFalse(t, doc.Name == "", "name missing")
	checkFalse(t, doc.Description == "", "description missing")
	srv, ok := doc.MCPServers[doc.Name]
	wantTruef(t, ok, "mcpServers missing %q", doc.Name)
	checkTruef(t, strings.HasSuffix(srv.URL, "/mcp") && srv.Transport == "streamable-http", "mcpServers[%q] = %+v", doc.Name, srv)
}

// TestMCPManifest_AbsentWithoutMCP is the negative control for the mount's
// gating: no WithMCP, no /mcp endpoint, so no manifest route either — a
// scanner must not be told an MCP server exists when none is mounted.
func TestMCPManifest_AbsentWithoutMCP(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "no-mcp"}))
	app.Entity("posts", postsSimpleCfg)
	wantStatus(t, getManifest(startAppCleanup(t, app)), http.StatusNotFound)
}

func TestWithMCP_MountsEndpoint(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithMCP()))
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, withJSON())
	wantStatus(t, rec, http.StatusOK)
	resp := decodeJSON[struct {
		Result struct{ ProtocolVersion string }
		Error  any
	}](t, rec)
	wantTruef(t, resp.Error == nil, "initialize returned error: %v", resp.Error)
	checkFalse(t, resp.Result.ProtocolVersion == "", "initialize result missing protocolVersion")
}

func TestWithMCP_NotMountedByDefault(t *testing.T) {
	app := startAppCleanup(t, NewApp())
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, withJSON())
	checkNotContains(t, rec.Body.String(), "protocolVersion")
}

// TestWithMCP_SetsServerNameFromConfig confirms the app's Config.Name is
// advertised as serverInfo.name in the handshake.
func TestWithMCP_SetsServerNameFromConfig(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithConfig(AppConfig{Name: "myapp"}), WithMCP()))
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, withJSON())
	checkEq(t, decodeJSON[struct {
		Result struct{ ServerInfo struct{ Name string } }
	}](t, rec).Result.ServerInfo.Name, "myapp")
}

func TestReadinessToolUsesProbeDeadline(t *testing.T) {
	for _, timeout := range []time.Duration{15 * time.Millisecond, 35 * time.Millisecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			app := NewApp(WithMCPIntrospection(), WithReadinessTimeout(timeout))
			app.RegisterReadiness("slow", func(ctx context.Context) error {
				if _, bounded := ctx.Deadline(); !bounded {
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			})
			mustInit(t, app)
			_, readiness := app.healthHandlers()
			wantStatus(t, serveReq(t, readiness, http.MethodGet, "/readyz", nil), http.StatusServiceUnavailable)
			wantAnyEq(t, callReadiness(t, app, context.Background())["ready"], false)
		})
	}
}

func TestReadinessToolKeepsCallerDeadline(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithReadinessTimeout(time.Second))
	parent, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	want, _ := parent.Deadline()
	app.RegisterReadiness("deadline", func(ctx context.Context) error {
		got, ok := ctx.Deadline()
		checkTruef(t, ok && got.Equal(want), "caller deadline changed: %v, %v; want %v", got, ok, want)
		return nil
	})
	mustInit(t, app)
	_ = callReadiness(t, app, parent)
}

// app_module_disable turns a module off for every user, and on an app with
// open sign-up any account could call it: the gate asked for an identity
// alone. It now needs the admin role, the same default /.debug uses, and a
// signed-in member neither calls nor sees it (2026-10-27 P26).
func TestControlToolsRequireAdmin(t *testing.T) {
	app := controlApp(t)
	member := roleCtx("member")
	viaAccess := access.WithRoles(handler.SetUser(context.Background(), "u-9"), []string{"admin"})
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		checkErrf(t, callModTool(app, member, tool, "reports"), "SECURITY: %s ran for a signed-in member", tool)
	}
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: a member's call disabled the module")
	checkFalse(t, toolListedFor(app, member, "app_module_disable"), "app_module_disable listed to a member")
	mustf(t, callModTool(app, viaAccess, "app_module_disable", "reports"), "admin via access roles")
	wantFalse(t, app.Modules().Enabled("reports"), "admin's disable did not land")
	checkTrue(t, toolListedFor(app, viaAccess, "app_module_disable"), "app_module_disable hidden from an admin")
}

// WithMCPControlGate replaces the admin default, for an app whose operators
// hold another role.
func TestMCPControlGateOverridesRole(t *testing.T) {
	app := controlApp(t, WithMCPControlGate(MCPRequireRole("ops")))
	checkErr(t, callModTool(app, roleCtx("admin"), "app_module_disable", "reports"), "the replaced admin default still admitted an admin")
	mustf(t, callModTool(app, roleCtx("ops"), "app_module_disable", "reports"), "ops caller under WithMCPControlGate(ops)")
}

// A Decider that answers DecisionDeny binds every gate (access.Decider's
// contract). The framework's MCP gates asked only for an identity and a
// role, so an operator's deny never reached them, and /.debug skipped it
// on both branches (2026-10-27 P22, P27).
func TestMCPGatesHonorDeciderDeny(t *testing.T) {
	admin := roleCtx("admin")
	denied := access.WithDecider(admin, denyAll)
	abstain := access.WithDecider(admin, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAbstain
	})
	for name, gate := range map[string]func(context.Context) error{"MCPRequireUser": MCPRequireUser(), "MCPRequireRole": MCPRequireRole("admin")} {
		wantNoErrf(t, gate(admin), "%s admin", name)
		checkErrf(t, gate(denied), "SECURITY: %s passed denied caller", name)
		wantNoErrf(t, gate(abstain), "%s abstain", name)
	}
	for _, app := range []*App{NewApp(), NewApp(WithDebugAuthorize(func(context.Context) bool { return true }))} {
		app.registerDebugEndpoints()
		checkEq(t, debugStatus(app, "/.debug/stats", denied), http.StatusForbidden)
	}
}

// The role gate passes the caller's roles to the decider, so a rule keyed
// on a role works.
func TestMCPRequireRolePassesRoles(t *testing.T) {
	var seen []string
	ctx := access.WithDecider(roleCtx("admin"), func(_ context.Context, roles []string, capability access.Permission, ref access.Ref) access.Decision {
		seen = roles
		if capability != access.RoleGateCapability || ref != (access.Ref{}) {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	mustf(t, MCPRequireRole("admin")(ctx), "MCPRequireRole")
	checkTruef(t, slices.Equal(seen, []string{"admin"}), "decider saw roles %v", seen)
	checkErrIs(t, MCPRequireRole("admin")(roleCtx("member")), errRoleRequired)
}

func assertDevControlAbsent(t *testing.T, app *App) {
	t.Helper()
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		checkFalsef(t, app.MCP.HasTool(tool), "SECURITY: [authz] dev-implied control tool %s survived", tool)
		checkErrf(t, callModTool(app, context.Background(), tool, "reports"), "SECURITY: [authz] anonymous called %s", tool)
	}
}

// Property: dev-implied control tools carry mcp.WithDevImplied so
// UnregisterDevImpliedTools withdraws them and bars late registration,
// while an explicit WithMCPControl stays registered behind its gate.
func TestDevControlWithdrawnAsDevImplied(t *testing.T) {
	setDevEnv(t)
	newReports := func() *App {
		a := NewApp()
		a.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
		return a
	}
	t.Run("after-init", func(t *testing.T) {
		a := newReports()
		mustInit(t, a)
		a.MCP.UnregisterDevImpliedTools()
		assertDevControlAbsent(t, a)
	})
	t.Run("before-init", func(t *testing.T) {
		a := newReports()
		a.MCP.UnregisterDevImpliedTools()
		mustInit(t, a)
		assertDevControlAbsent(t, a)
	})
	explicit := mcpInitApp(t, WithMCPControl())
	explicit.MCP.UnregisterDevImpliedTools()
	checkTrue(t, explicit.MCP.HasTool("app_module_disable"), "explicit WithMCPControl tool was withdrawn")
}

// Property: app_module_enable and app_module_disable keep caller-argument
// refusals as -32602 RPC errors and redact store persistence failures to the
// generic -32603 internal tool error without echoing driver/secret text.
func TestControlStoreErrorNotLeaked(t *testing.T) {
	const secret = "pq: password authentication failed for user app on /srv/prod.db"
	app := controlApp(t)
	app.Modules().store = failingModuleStore{err: errors.New(secret)}
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		resp := callMCPAs(t, app, mcpCallerCtx(), tool, map[string]any{"name": "reports"})
		wantFalsef(t, resp.Error == nil, "%s unexpectedly succeeded", tool)
		checkNotContains(t, resp.Error.Message, secret)
		checkNotContains(t, resp.Error.Message, "password")
		checkEq(t, resp.Error.Code, mcp.ErrInternalError)
	}
	resp := callMCPAs(t, app, mcpCallerCtx(), "app_module_enable", map[string]any{"name": "ghost"})
	wantFalse(t, resp.Error == nil, "unknown module succeeded")
	checkEq(t, resp.Error.Code, mcp.ErrInvalidParams)
	checkContains(t, resp.Error.Message, "not registered")
}

// An API token carries its owner's roles, so an admin's token minted for a
// reporting job ("customers:read") passed every framework role gate: the
// control tools, battery/log's tools (both MCPRequireRole) and /.debug. A
// scope-restricted caller now acts on a role only when a held scope grants
// access.RoleScope(role) (2026-10-31 O11).
func TestRoleGatesNarrowByScope(t *testing.T) {
	admin := roleCtx("admin")
	viaAccess := access.WithRoles(handler.SetUser(context.Background(), "u-1"), []string{"admin"})
	gate, app := MCPRequireRole("admin"), NewApp()
	app.registerDebugEndpoints()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		passes bool
	}{
		{"session admin", admin, true},
		{"token for customers:read", access.WithHeldScopes(admin, []string{"customers:read"}), false},
		{"access-role token for customers:read", access.WithHeldScopes(viaAccess, []string{"customers:read"}), false},
		{"empty-scoped token", access.WithHeldScopes(admin, nil), false},
		{"token for another role", access.WithHeldScopes(admin, []string{"role:ops"}), false},
		{"token for role:admin", access.WithHeldScopes(admin, []string{"role:admin"}), true},
		{"token for role:*", access.WithHeldScopes(admin, []string{"role:*"}), true},
		{"token for *:*", access.WithHeldScopes(admin, []string{"*:*"}), true},
	} {
		checkEq(t, gate(tc.ctx) == nil, tc.passes, tc.name)
		want := http.StatusForbidden
		if tc.passes {
			want = http.StatusOK
		}
		checkEq(t, debugStatus(app, "/.debug/stats", tc.ctx), want, tc.name)
	}
	both := roleCtx("admin", "ops")
	checkErr(t, MCPRequireRole("admin")(access.WithHeldScopes(both, []string{"role:ops"})), "SECURITY: role:ops passed admin gate")
	wantNoErrf(t, MCPRequireRole("admin", "ops")(access.WithHeldScopes(both, []string{"role:ops"})), "role:ops on admin/ops gate")
}

// The control tools run behind MCPRequireRole("admin"): a narrow token from
// an admin neither calls nor sees app_module_disable.
func TestControlToolsRefuseNarrowToken(t *testing.T) {
	app := controlApp(t)
	token := access.WithHeldScopes(roleCtx("admin"), []string{"customers:read"})
	checkErr(t, callModTool(app, token, "app_module_disable", "reports"), "SECURITY: narrow token disabled module")
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: narrow token disabled module")
	checkFalse(t, toolListedFor(app, token, "app_module_disable"), "app_module_disable listed to narrow token")
}

// The scope narrows what a token may GRANT on, never what a Decider sees:
// the decider still gets every role the caller holds, so a deny keyed on a
// role the token's scopes leave out keeps binding.
func TestRoleGateDeciderSeesAllRoles(t *testing.T) {
	var seen []string
	ctx := access.WithHeldScopes(access.WithDecider(roleCtx("admin", "suspended"),
		func(_ context.Context, roles []string, _ access.Permission, _ access.Ref) access.Decision {
			seen = roles
			if slices.Contains(roles, "suspended") {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		}), []string{"role:admin"})
	checkErr(t, MCPRequireRole("admin")(ctx), "SECURITY: decider deny on suspended skipped")
	checkTruef(t, slices.Contains(seen, "suspended"), "decider saw roles %v", seen)
}

// WithMCPTools runs the registrar against the app's MCP server at init,
// so a leaf package can add tools without importing the framework root.
func TestWithMCPToolsRegistersAtInit(t *testing.T) {
	app := NewApp(WithMCPTools(registerNamed("leaf_tool")))
	wantFalse(t, app.MCP.HasTool("leaf_tool"), "registrar ran before InitPlugins")
	mustInit(t, app)
	wantTrue(t, app.MCP.HasTool("leaf_tool"), "leaf_tool not registered after InitPlugins")
}

// A registrar's error fails the boot and names the registrar's problem,
// the way a plugin Init error does.
func TestWithMCPToolsErrorFailsInit(t *testing.T) {
	boom := errors.New("leaf registrar failed")
	err := NewApp(WithMCPTools(func(*mcp.Server) error { return boom })).InitPlugins()
	wantErrIs(t, err, boom)
	wantErrContains(t, err, "MCP tools")
}

// Two registrars claiming one name collide inside the MCP server, and
// that collision fails the boot too.
func TestWithMCPToolsCollisionFailsInit(t *testing.T) {
	wantErrContains(t, NewApp(WithMCPTools(registerNamed("dup_tool")), WithMCPTools(registerNamed("dup_tool"))).InitPlugins(), "dup_tool")
}

// A nil registrar is a wiring mistake at the call site, said there, not
// a nil-func panic deep inside InitPlugins.
func TestWithMCPToolsNilPanics(t *testing.T) {
	mustPanicContains(t, "nil registrar", func() { WithMCPTools(nil) })
}

// Host registrars run BEFORE the dev-implied introspection set, so a
// host tool that shares a name with an introspection tool wins and the
// introspection side downgrades to a warning. The reverse order would
// fail the boot with a collision the host cannot avoid.
func TestWithMCPToolsRunsBeforeDevIntrospection(t *testing.T) {
	setDevLoopEnv(t)
	tl := mcpFindTool(mcpInitApp(t, WithMCPTools(registerNamed("app_routes"))), "app_routes")
	wantTrue(t, tl != nil && tl.Description == "test tool", "the host's app_routes did not survive dev-implied introspection")
}
