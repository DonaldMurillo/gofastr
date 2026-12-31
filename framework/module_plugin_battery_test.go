package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// mockBattery is a test Battery implementation that records lifecycle calls.
type mockBattery struct {
	name       string
	initCalled bool
	initErr    error
	started    bool
	startErr   error
	stopped    bool
	stopErr    error
	routes     []string
	middleware bool
	hooks      bool
	tools      bool
}

func (m *mockBattery) Name() string                  { return m.name }
func (m *mockBattery) Init(*App) error               { m.initCalled = true; return m.initErr }
func (m *mockBattery) OnStart(context.Context) error { m.started = true; return m.startErr }
func (m *mockBattery) OnStop(context.Context) error  { m.stopped = true; return m.stopErr }

var _ BatteryLifecycle = (*mockBattery)(nil)

// depsBattery is a configurable battery for testing dependency ordering.
type depsBattery struct {
	name   string
	onInit func()
	onStop func()
}

func (d *depsBattery) Name() string                  { return d.name }
func (d *depsBattery) OnStart(context.Context) error { return nil }
func (d *depsBattery) Init(*App) error {
	if d.onInit != nil {
		d.onInit()
	}
	return nil
}
func (d *depsBattery) OnStop(context.Context) error {
	if d.onStop != nil {
		d.onStop()
	}
	return nil
}

// modStub is a minimal Module for testing.
type modStub struct {
	name     string
	manifest ModuleManifest
	init     func(*App) error
}

func (m *modStub) Name() string             { return m.name }
func (m *modStub) Manifest() ModuleManifest { return m.manifest }
func (m *modStub) Init(app *App) error {
	if m.init != nil {
		return m.init(app)
	}
	return nil
}

func noopInit(*App) error { return nil }

func regMod(a *App, name string, deps ...string) {
	a.RegisterModule(&modStub{name: name, manifest: ModuleManifest{DependsOn: deps}, init: noopInit})
}

func regModFn(a *App, name string, init func(*App) error) {
	a.RegisterModule(&modStub{name: name, init: init})
}

func newLoadedModMgr(names ...string) *ModuleManager {
	mm := NewModuleManager(nil, nil)
	for _, n := range names {
		mm.register(n, ModuleManifest{})
	}
	_ = mm.loadFromStore(context.Background())
	return mm
}

func closedMemSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, _ := sql.Open("sqlite3", ":memory:")
	db.Close()
	return db
}

func modWaitUntil(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal(msg)
}

func TestBatteryManager_RegisterAndInit(t *testing.T) {
	bm := NewBatteryManager()
	b1 := &mockBattery{name: "alpha"}
	mustf(t, bm.Register(b1), "Register")
	mustf(t, bm.Register(&mockBattery{name: "beta"}), "Register")
	mustf(t, bm.InitAll(&App{}), "InitAll")
	wantTrue(t, b1.initCalled, "alpha should be initialized")
}

func TestBatteryManager_DuplicateName(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "dup"})
	wantErr(t, bm.Register(&mockBattery{name: "dup"}), "expected duplicate error")
}

func TestBatteryManager_NilBattery(t *testing.T) {
	wantErr(t, NewBatteryManager().Register(nil), "expected nil battery error")
}

func TestBatteryManager_DependencyOrder(t *testing.T) {
	bm := NewBatteryManager()
	var order []string
	_ = bm.Register(&depsBattery{name: "alpha", onInit: func() { order = append(order, "alpha") }})
	_ = bm.Register(&depsBattery{name: "beta", onInit: func() { order = append(order, "beta") }}, "alpha")
	_ = bm.Register(&depsBattery{name: "gamma", onInit: func() { order = append(order, "gamma") }}, "beta")
	mustf(t, bm.InitAll(&App{}), "InitAll")
	wantTruef(t, slices.Equal(order, []string{"alpha", "beta", "gamma"}), "order = %v", order)
}

func TestBatteryManager_MissingDependency(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "orphan"}, "nonexistent")
	wantErr(t, bm.InitAll(&App{}), "expected missing dependency error")
}

func TestBatteryManager_CircularDependency(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "a"}, "b")
	_ = bm.Register(&mockBattery{name: "b"}, "a")
	wantErr(t, bm.InitAll(&App{}), "expected circular dependency error")
}

func TestBatteryManager_StartStop(t *testing.T) {
	bm := NewBatteryManager()
	b := &mockBattery{name: "lifecycle"}
	_ = bm.Register(b)
	mustf(t, bm.InitAll(&App{}), "InitAll")
	mustf(t, bm.StartAll(context.Background()), "StartAll")
	wantTrue(t, b.started, "battery should be started")
	mustf(t, bm.StopAll(context.Background()), "StopAll")
	wantTrue(t, b.stopped, "battery should be stopped")
}

func TestBatteryManager_StopReverseOrder(t *testing.T) {
	bm := NewBatteryManager()
	var stopOrder []string
	_ = bm.Register(&depsBattery{name: "alpha", onStop: func() { stopOrder = append(stopOrder, "alpha") }})
	_ = bm.Register(&depsBattery{name: "beta", onStop: func() { stopOrder = append(stopOrder, "beta") }}, "alpha")
	_ = bm.InitAll(&App{})
	_ = bm.StartAll(context.Background())
	_ = bm.StopAll(context.Background())
	wantTruef(t, slices.Equal(stopOrder, []string{"beta", "alpha"}), "stopOrder = %v", stopOrder)
}

func TestBatteryManager_Get(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "finder"})
	found, err := bm.Get("finder")
	mustf(t, err, "Get")
	wantEq(t, found.Name(), "finder")
	wantErr(t, err2(bm.Get("missing")), "expected missing battery error")
}

func TestBatteryManager_GetAs(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "typed"})
	typed, err := GetAs[*mockBattery](bm, "typed")
	mustf(t, err, "GetAs")
	wantEq(t, typed.name, "typed")
}

func TestBatteryManager_Names(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "delta"})
	_ = bm.Register(&mockBattery{name: "charlie"}, "delta")
	_ = bm.InitAll(&App{})
	wantTruef(t, slices.Equal(bm.Names(), []string{"delta", "charlie"}), "names = %v", bm.Names())
}

func TestBatteryManager_InitError(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "failer", initErr: fmt.Errorf("boom")})
	err := bm.InitAll(&App{})
	wantErr(t, err, "expected init error")
	wantEq(t, err.Error(), `battery "failer" init failed: boom`)
}

func TestApp_RegisterBattery(t *testing.T) {
	app := NewApp()
	app.RegisterBattery(&mockBattery{name: "via-app"})
	wantEq(t, len(app.Batteries.entries), 1)
}

func TestApp_RegisterBatteryPanicsOnDup(t *testing.T) {
	app := NewApp()
	app.RegisterBattery(&mockBattery{name: "dup"})
	mustPanic(t, func() { app.RegisterBattery(&mockBattery{name: "dup"}) })
}

func TestApp_InitPlugins_WithBatteries(t *testing.T) {
	app := NewApp()
	b := &mockBattery{name: "inited"}
	app.RegisterBattery(b)
	mustInit(t, app)
	wantTrue(t, b.initCalled, "battery should be initialized via InitPlugins")
}

func TestModuleTogglesWriteActorAudit(t *testing.T) {
	db := newStoreDB(t)
	defer db.Close()
	app := NewApp(WithDB(db), WithMCPControl())
	app.WithAuditLog(AuditConfig{Table: "operator_audit"})
	regMod(app, "reports")
	mustInit(t, app)
	ctx := access.WithRoles(handler.SetUser(context.Background(), &auditActorUser{id: "operator-27"}), []string{"admin"})
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		must(t, err2(app.MCP.CallTool(ctx, tool, map[string]any{"name": "reports"})))
	}
	must(t, app.Modules().Disable(ctx, "reports"))
	wantErr(t, app.Modules().Enable(context.Background(), "unknown"), "unknown module enabled")
	rows, err := db.Query(`SELECT entity, op, record_id, actor_id FROM operator_audit ORDER BY created_at`)
	must(t, err)
	defer rows.Close()
	var ops []string
	for rows.Next() {
		var ent, op, record, actor string
		must(t, rows.Scan(&ent, &op, &record, &actor))
		wantFalsef(t, ent != "module" || record != "reports" || actor != "operator-27", "wrong audit attribution: %q %q %q", ent, record, actor)
		ops = append(ops, op)
	}
	must(t, rows.Err())
	wantTruef(t, slices.Equal(ops, []string{"module_disable", "module_enable", "module_disable"}), "ops=%v", ops)
}

func TestModuleAuditSurvivesCancellation(t *testing.T) {
	db := newStoreDB(t)
	defer db.Close()
	app := NewApp(WithDB(db))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { cancel(); return "custom-actor" }})
	regMod(app, "reports")
	mustInit(t, app)
	must(t, app.Modules().Disable(ctx, "reports"))
	var actor string
	must(t, db.QueryRow(`SELECT actor_id FROM audit_log WHERE op='module_disable'`).Scan(&actor))
	wantEq(t, actor, "custom-actor")
}

type remoteToggleCoordinator struct{ reconciles *atomic.Int32 }

func (c remoteToggleCoordinator) Reconcile(string) { c.reconciles.Add(1) }
func (remoteToggleCoordinator) LocalInfo(string) (ProcessModuleInfo, bool) {
	return ProcessModuleInfo{}, false
}

func TestModuleCoordinatorReplacementDuringRemoteToggle(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.register("example", ModuleManifest{})
	var reconciles atomic.Int32
	pc := remoteToggleCoordinator{reconciles: &reconciles}
	mm.SetProcessCoordinator(pc)
	payload := fanout.Wrap("remote-node", []byte(`{"name":"example","enabled":false}`))
	start := make(chan struct{})
	var calls sync.WaitGroup
	calls.Go(func() {
		<-start
		for range 500 {
			mm.handleRemoteToggle(payload)
		}
	})
	calls.Go(func() {
		<-start
		for range 500 {
			mm.SetProcessCoordinator(pc)
		}
	})
	close(start)
	calls.Wait()
	wantEq(t, reconciles.Load(), 500)
}

type reentrantModuleCoordinator struct {
	desired func() bool
	info    func() (ProcessModuleInfo, bool)
}

func (reentrantModuleCoordinator) Reconcile(string) {}
func (c reentrantModuleCoordinator) DesiredEnabled(string) bool {
	return c.desired != nil && c.desired()
}
func (reentrantModuleCoordinator) SetDesiredEnabled(context.Context, string, bool) error { return nil }
func (c reentrantModuleCoordinator) LocalInfo(string) (ProcessModuleInfo, bool) {
	if c.info == nil {
		return ProcessModuleInfo{}, false
	}
	return c.info()
}

func TestModuleCoordinatorReadsReenterManager(t *testing.T) {
	const name = "example"
	for _, read := range []string{"Enabled", "ListDesired", "ListInfo"} {
		t.Run(read, func(t *testing.T) {
			mm := NewModuleManager(nil, nil)
			mm.register(name, ModuleManifest{})
			pc := reentrantModuleCoordinator{}
			if read == "ListInfo" {
				pc.info = func() (ProcessModuleInfo, bool) {
					mm.SetProcessCoordinator(nil)
					return ProcessModuleInfo{ObservedGeneration: 7}, true
				}
			} else {
				mm.markProcess(name)
				pc.desired = func() bool { mm.SetProcessCoordinator(nil); return true }
			}
			mm.SetProcessCoordinator(pc)
			result := make(chan bool, 1)
			go func() {
				if read == "Enabled" {
					result <- mm.Enabled(name)
					return
				}
				list := mm.List()
				result <- len(list) == 1 && list[0].Name == name && list[0].Enabled && (read != "ListInfo" || list[0].ObservedGeneration == 7)
			}()
			select {
			case ok := <-result:
				wantTrue(t, ok, "module read did not report coordinator result")
			case <-time.After(time.Second):
				t.Fatal("module read deadlocked on re-entrant coordinator")
			}
		})
	}
}

// buildTogglePayload constructs a fanout envelope for a module toggle.
func buildTogglePayload(nodeID, name string, enabled bool) []byte {
	body, _ := json.Marshal(moduleToggleMessage{Name: name, Enabled: enabled})
	return fanout.Wrap(nodeID, body)
}

func TestCronGateClosureInvoked(t *testing.T) {
	app := NewApp()
	regMod(app, "m1")
	mustInit(t, app)
	gate := app.Modules().cronGate("m1")
	wantTrue(t, gate("any"), "cronGate true for enabled module")
	app.Modules().Disable(context.Background(), "m1")
	wantFalse(t, gate("any"), "cronGate false for disabled module")
}

func TestWithoutModules(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp(WithoutModules(), WithDB(db))
	mustPanicContains(t, "WithoutModules", func() { regMod(app, "orders") })
	mustPanicContains(t, "WithoutModules", func() { app.RegisterProcessModule(ProcessModuleDescriptor{}, ApprovedGrants{}) })
	mustInit(t, app)
	wantEq(t, len(app.Modules().List()), 0)
	var count int
	check := func(want int) {
		t.Helper()
		must(t, db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name = 'gofastr_modules'").Scan(&count))
		wantEq(t, count, want)
	}
	check(0)
	NewApp(WithDB(db))
	check(1)
}

func TestRegisterModuleAfterInit(t *testing.T) {
	app := NewApp()
	mustInit(t, app)
	mustPanic(t, func() { regMod(app, "late") })
}

func TestRecordEntityDuringModuleInit(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error { _ = a.TryEntity("widgets", minimalEntityConfig()); return nil })
	mustInit(t, app)
	list := app.Modules().List()
	wantEq(t, len(list), 1)
	wantEq(t, list[0].EntityCount, 1)
}

func TestEntityEnabledFollowsItsModule(t *testing.T) {
	app := NewApp()
	app.Entity("notes", minimalEntityConfig())
	app.Entity("gadgets", minimalEntityConfig())
	var taken error
	regModFn(app, "m1", func(a *App) error {
		a.Entity("widgets", minimalEntityConfig())
		a.GroupEntity(a.Group("/v2"), "gadgets", minimalEntityConfig())
		a.View(migrate.View{Name: "names", Select: "SELECT id FROM widgets", Columns: []migrate.Column{{Name: "id", Type: schema.UUID, PrimaryKey: true}}})
		taken = a.TryEntity("notes", minimalEntityConfig())
		return nil
	})
	mustInit(t, app)
	wantErr(t, taken, "module's duplicate notes should be refused")
	checkEq(t, app.Modules().List()[0].EntityCount, 3)
	for _, on := range []bool{true, false, true} {
		turn := app.Modules().Disable
		if on {
			turn = app.Modules().Enable
		}
		must(t, turn(t.Context(), "m1"))
		for ent, want := range map[entityKey]bool{{name: "widgets"}: on, {name: "gadgets", version: "/v2"}: on, {name: "names"}: on, {name: "gadgets"}: true, {name: "notes"}: true} {
			checkEq(t, app.Modules().EntityEnabled(app.Registry.entities[ent]), want)
		}
	}
}

func TestAttributionNoCurrentModule(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.recordRoute("GET", "/test")
	mm.recordTool("test_tool")
	mm.recordEntity(entity.Define("test_entity", minimalEntityConfig()))
	mm.mu.RLock()
	defer mm.mu.RUnlock()
	wantFalse(t, len(mm.routes) != 0 || len(mm.tools) != 0 || len(mm.entities) != 0, "unexpected attribution")
}

func TestListWithEntityAndToolCounts(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterModule(&modStub{
		name: "m1", manifest: ModuleManifest{Version: "v1", MigrationGroup: "custom"},
		init: func(a *App) error {
			a.Router().Get("/a", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			a.Router().Get("/b", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			return a.MCP.RegisterTool("t1", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
		},
	})
	mustInit(t, app)
	list := app.Modules().List()
	wantEq(t, len(list), 1)
	wantEq(t, list[0].RouteCount, 2)
	wantEq(t, list[0].ToolCount, 1)
	wantEq(t, list[0].MigrationGroup, "custom")
}

func TestHandleRemoteToggleRefreshFromStore(t *testing.T) {
	mm1, mm2 := newLoadedModMgr("m1"), NewModuleManager(nil, nil)
	mm2.store = mm1.store
	mm2.register("m1", ModuleManifest{})
	_ = mm2.loadFromStore(context.Background())
	_ = mm1.Disable(context.Background(), "m1")
	mm2.handleRemoteToggle(buildTogglePayload(mm1.nodeID, "m1", false))
	wantFalse(t, mm2.Enabled("m1"), "mm2 should see m1 disabled")
}

func TestHandleRemoteToggleIgnoresUnknown(t *testing.T) {
	mm := newLoadedModMgr("m1")
	mm.handleRemoteToggle(buildTogglePayload("other-node", "bogus", false))
	wantTrue(t, mm.Enabled("bogus"), "unregistered name should stay enabled")
}

func TestHandleRemoteToggleCraftedPayloadIgnored(t *testing.T) {
	mm := newLoadedModMgr("m1")
	mustOK(t, mm.store.SetEnabled(context.Background(), "m1", false))
	mm.mu.Lock()
	mm.enabled["m1"] = false
	mm.mu.Unlock()
	mm.handleRemoteToggle(buildTogglePayload("other-node", "m1", true))
	wantFalse(t, mm.Enabled("m1"), "crafted enable payload overrode store")
}

func minimalEntityConfig() entity.EntityConfig {
	return entity.EntityConfig{Table: "widgets", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false)
}

func TestToolModulesViaMCP(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterModule(&modStub{
		name: "m1", manifest: ModuleManifest{Version: "2.0.0", Description: "test mod"},
		init: func(a *App) error {
			a.Router().Get("/m1/x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			return a.MCP.RegisterTool("m1_t", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
		},
	})
	app.RegisterModule(&modStub{name: "m2", manifest: ModuleManifest{Description: "second"}, init: noopInit})
	mustInit(t, app)
	res, err := app.MCP.CallTool(context.Background(), "app_modules", nil)
	mustf(t, err, "CallTool app_modules")
	wantEq(t, len(res.(map[string]any)["modules"].([]map[string]any)), 2)
}

type gateFakeQueue struct {
	gate    func(string) bool
	started atomic.Bool
}

func (q *gateFakeQueue) Start(context.Context)       { q.started.Store(true) }
func (q *gateFakeQueue) Close() error                { return nil }
func (q *gateFakeQueue) SetGate(g func(string) bool) { q.gate = g }

func TestModuleQueueGateFromInit(t *testing.T) {
	app := NewApp()
	var gateSet atomic.Bool
	regModFn(app, "m1", func(a *App) error {
		fq := &gateFakeQueue{}
		a.AddQueue(fq)
		gateSet.Store(fq.gate != nil)
		if fq.gate != nil {
			wantTrue(t, fq.gate("any"), "gate true for enabled module")
		}
		return nil
	})
	mustInit(t, app)
	wantTrue(t, gateSet.Load(), "queue gate not set during module Init")
}

func TestModuleFanoutSelfDedup(t *testing.T) {
	app := NewApp(WithFanout(fanout.NewInProcess()))
	regMod(app, "m1")
	mustInit(t, app)
	app.Modules().handleRemoteToggle(fanout.Wrap(app.Modules().nodeID, []byte(`{"name":"m1","enabled":false}`)))
	wantTrue(t, app.Modules().Enabled("m1"), "self-publish should be ignored")
}

// A malformed or node-less envelope must not trigger a store refresh.
func TestHandleRemoteToggleBadPayload(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.register("m1", ModuleManifest{})
	_ = mm.store.SetEnabled(context.Background(), "m1", false)
	mm.enabled["m1"] = true
	for _, raw := range []string{"not json", `{"n":"","b":"{\"name\":\"m1\",\"enabled\":false}"}`, string(fanout.Wrap("other-node", []byte(`{"name":"m1"`)))} {
		mm.handleRemoteToggle([]byte(raw))
		wantTruef(t, mm.Enabled("m1"), "payload %q refreshed cache", raw)
	}
	mm.handleRemoteToggle(buildTogglePayload("other-node", "m1", true))
	wantFalse(t, mm.Enabled("m1"), "well-formed remote toggle did not refresh")
}

func TestNewSQLModuleStoreError(t *testing.T) {
	s, err := NewSQLModuleStore(closedMemSQLite(t))
	wantTrue(t, s == nil, "expected nil store")
	wantErrContains(t, err, "module store: ensure table")
}

func TestNewModuleManagerStoreErrOnDBError(t *testing.T) {
	mm := NewModuleManager(closedMemSQLite(t), nil)
	wantErr(t, mm.storeErr, "expected storeErr on closed DB")
	mm.register("m1", ModuleManifest{})
	wantErr(t, mm.loadFromStore(context.Background()), "expected loadFromStore error")
}

func TestNewModuleManagerWithNilDB(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	_, ok := mm.store.(*InMemoryModuleStore)
	wantTruef(t, ok, "got %T, want *InMemoryModuleStore", mm.store)
}

func TestEnabledForUnregisteredName(t *testing.T) {
	wantTrue(t, NewModuleManager(nil, nil).Enabled("unknown"), "unregistered should be enabled")
}

var errStoreFail = errors.New("store failure")

type failingStore struct{}

func (failingStore) Load(context.Context) (map[string]bool, error)  { return map[string]bool{}, nil }
func (failingStore) SetEnabled(context.Context, string, bool) error { return errStoreFail }

func TestDisableStoreFailure(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.store = failingStore{}
	mm.register("m1", ModuleManifest{})
	_ = mm.loadFromStore(context.Background())
	wantErr(t, mm.Disable(context.Background(), "m1"), "expected store failure")
	wantTrue(t, mm.Enabled("m1"), "state unchanged after failure")
}

func TestEnableStoreFailure(t *testing.T) {
	mm := newLoadedModMgr("m1")
	mm.store = failingStore{}
	mm.enabled["m1"] = false
	wantErr(t, mm.Enable(context.Background(), "m1"), "expected store failure")
}

func TestEnableUnregisteredDependency(t *testing.T) {
	app := NewApp()
	regMod(app, "m1", "ghost")
	_ = app.InitPlugins()
	_ = app.Modules().Disable(context.Background(), "m1")
	wantErr(t, app.Modules().Enable(context.Background(), "m1"), "expected error for unregistered dep")
}

type loadFailingStore struct{}

func (loadFailingStore) Load(context.Context) (map[string]bool, error)  { return nil, errStoreFail }
func (loadFailingStore) SetEnabled(context.Context, string, bool) error { return nil }

func TestLoadFromStoreError(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.register("m1", ModuleManifest{})
	mm.store = loadFailingStore{}
	wantErr(t, mm.loadFromStore(context.Background()), "expected load error")
}

func TestSubscribeFanoutNilFanout(t *testing.T) {
	mustf(t, NewModuleManager(nil, nil).subscribeFanout(), "subscribeFanout with nil fanout")
}

func TestInMemoryStoreLoadNonEmpty(t *testing.T) {
	s, ctx := NewInMemoryModuleStore(), context.Background()
	mustOK(t, s.SetEnabled(ctx, "a", true))
	mustOK(t, s.SetEnabled(ctx, "b", false))
	state, err := s.Load(ctx)
	mustf(t, err, "Load")
	wantFalsef(t, !state["a"] || state["b"], "state: %v", state)
}

func TestSQLModuleStoreLoadCoverage(t *testing.T) {
	store, err := NewSQLModuleStore(sqltest.OpenMemory(t))
	must(t, err)
	ctx := context.Background()
	mustOK(t, store.SetEnabled(ctx, "x", true))
	mustOK(t, store.SetEnabled(ctx, "x", false))
	mustOK(t, store.SetEnabled(ctx, "y", true))
	state, err := store.Load(ctx)
	mustf(t, err, "Load")
	wantFalse(t, state["x"], "x false after upsert")
	wantTrue(t, state["y"], "y true")
}

func newShopModuleApp(t *testing.T, ran *atomic.Int32) *App {
	t.Helper()
	touch := func(w http.ResponseWriter) { ran.Add(1); w.WriteHeader(http.StatusTeapot) }
	app := NewApp()
	regModFn(app, "shop", func(a *App) error {
		shop := a.Router().Group("/shop", func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran.Add(1); next.ServeHTTP(w, r) })
		})
		shop.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { touch(w) }))
		shop.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { touch(w) }))
		shop.Get("/cart", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("cart")) }))
		return nil
	})
	mustInit(t, app)
	return app
}

func TestDisabledModuleFallbackStaysDark(t *testing.T) {
	var ran atomic.Int32
	app := newShopModuleApp(t, &ran)
	type req struct{ method, path string }
	calls := []req{{http.MethodGet, "/shop/missing"}, {http.MethodPost, "/shop/cart"}}
	for _, c := range calls {
		wantStatus(t, serveReq(t, app.router, c.method, c.path, nil), http.StatusTeapot)
	}
	must(t, app.Modules().Disable(context.Background(), "shop"))
	before := ran.Load()
	for _, c := range append(calls, req{http.MethodGet, "/shop/cart"}) {
		checkStatus(t, serveReq(t, app.router, c.method, c.path, nil), http.StatusNotFound)
	}
	checkEq(t, ran.Load()-before, 0)
	must(t, app.Modules().Enable(context.Background(), "shop"))
	for _, c := range calls {
		checkStatus(t, serveReq(t, app.router, c.method, c.path, nil), http.StatusTeapot)
	}
}

func TestModuleMiddlewareAndWrappersFollowEnablement(t *testing.T) {
	app := NewApp()
	var hits atomic.Int32
	count := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); next.ServeHTTP(w, r) })
	}
	root := app.Router()
	root.Get("/public", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	regModFn(app, "extras", func(*App) error {
		root.Use(count)
		root.UseInner(count)
		root.WrapNotFound(count)
		root.WrapMethodNotAllowed(count)
		return nil
	})
	mustInit(t, app)
	check := func(want int32) {
		t.Helper()
		hits.Store(0)
		for _, c := range []struct {
			method, path string
			code         int
		}{{"GET", "/public", 200}, {"GET", "/missing", 404}, {"POST", "/public", 405}} {
			checkStatus(t, serveReq(t, root, c.method, c.path, nil), c.code)
		}
		checkEq(t, hits.Load(), want)
	}
	check(8)
	must(t, app.Modules().Disable(context.Background(), "extras"))
	check(0)
	must(t, app.Modules().Enable(context.Background(), "extras"))
	check(8)
}

func TestModuleFanoutPropagation(t *testing.T) {
	db, f := sqltest.OpenMemory(t), fanout.NewInProcess()
	app1, app2 := NewApp(WithDB(db), WithFanout(f)), NewApp(WithDB(db), WithFanout(f))
	regMod(app1, "m1")
	regMod(app2, "m1")
	mustInit(t, app1)
	mustInit(t, app2)
	wantTrue(t, app1.Modules().Enabled("m1") && app2.Modules().Enabled("m1"), "both enabled")
	must(t, app1.Modules().Disable(context.Background(), "m1"))
	modWaitUntil(t, func() bool { return !app2.Modules().Enabled("m1") }, "app2 did not receive disable")
	_ = app1.Modules().Enable(context.Background(), "m1")
	modWaitUntil(t, func() bool { return app2.Modules().Enabled("m1") }, "app2 did not receive re-enable")
}

// Entities, views and routines declared inside a module's Init are migrated and seeded on Start.
func TestModuleInitSchemaIsMigrated(t *testing.T) {
	fields := []schema.Field{{Name: "name", Type: schema.String, Required: true}}
	for _, tc := range []struct {
		name  string
		init  func(*App) error
		query string
	}{
		{"entity and seed", func(a *App) error {
			return a.TryEntity("widgets", entity.EntityConfig{
				Fields: fields,
				Seed: func(ctx context.Context, db *sql.DB) error {
					return err2(db.ExecContext(ctx, "INSERT INTO widgets (id, name) VALUES ('1', 'first')"))
				},
			})
		}, "SELECT COUNT(*) FROM widgets WHERE name = 'first'"},
		{"view", func(a *App) error {
			a.View(migrate.View{Name: "gadget_names", Select: "SELECT id, name FROM gadgets", DependsOn: []string{"gadgets"}})
			return nil
		}, "SELECT 1 + COUNT(*) FROM gadget_names"},
		{"routine", func(a *App) error {
			a.Routine(migrate.Routine{Name: "marker", Up: "CREATE VIEW IF NOT EXISTS routine_marker AS SELECT 1 AS x", Down: "DROP VIEW IF EXISTS routine_marker"})
			return nil
		}, "SELECT x FROM routine_marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newStoreDB(t)
			t.Cleanup(func() { _ = db.Close() })
			app := NewApp(WithDB(db), WithoutDefaultMiddleware())
			app.Entity("gadgets", entity.EntityConfig{Fields: fields})
			app.RegisterModule(&modStub{name: "feature", manifest: ModuleManifest{Version: "1.0.0"}, init: tc.init})
			_, done := startForTest(t, app)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = app.Shutdown(ctx)
				<-done
			})
			checkEq(t, queryInt(t, db, tc.query), 1)
		})
	}
}

func TestMemoryModulesWarnWithFanout(t *testing.T) {
	for _, shared := range []bool{false, true} {
		var output bytes.Buffer
		opts := []AppOption{WithFanout(fanout.NewInProcess()), WithLogger(slog.New(slog.NewTextHandler(&output, nil)))}
		if shared {
			db := openSQLiteMem(t)
			t.Cleanup(func() { _ = db.Close() })
			opts = append(opts, WithDB(db))
		}
		NewApp(opts...)
		wantNeq(t, strings.Contains(output.String(), "module toggles remain local"), shared, output.String())
	}
}

func TestRegisterModuleDuplicateErrors(t *testing.T) {
	app := NewApp()
	regMod(app, "x")
	mustPanic(t, func() { regMod(app, "x") })
}

func TestModuleRegisteredAsBattery(t *testing.T) {
	app := NewApp()
	regMod(app, "x")
	mustf(t, err2(app.Batteries.Get("x")), "module not registered as battery")
}

func TestModuleDependsOnForwardedToBattery(t *testing.T) {
	app := NewApp()
	regMod(app, "dep")
	regMod(app, "child", "dep")
	mustInit(t, app)
	names := app.Batteries.Names()
	depIdx, childIdx := slices.Index(names, "dep"), slices.Index(names, "child")
	wantTruef(t, depIdx >= 0 && childIdx > depIdx, "battery order: %v", names)
}

func TestRouteAttributionDuringModuleInit(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error {
		a.Router().Get("/m1/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
		return nil
	})
	mustInit(t, app)
	app.modules.mu.RLock()
	owner := app.modules.routes["GET /m1/hello"]
	app.modules.mu.RUnlock()
	wantEq(t, owner, "m1")
	app.Router().Get("/manual", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	app.modules.mu.RLock()
	_, hasManual := app.modules.routes["GET /manual"]
	app.modules.mu.RUnlock()
	wantFalse(t, hasManual, "route outside module Init attributed")
}

func TestMCPToolAttributionDuringModuleInit(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error {
		return a.MCP.RegisterTool("m1_tool", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ran", nil })
	})
	mustInit(t, app)
	app.modules.mu.RLock()
	owner := app.modules.tools["m1_tool"]
	app.modules.mu.RUnlock()
	wantEq(t, owner, "m1")
}

func TestModuleEnabledByDefault(t *testing.T) {
	app := NewApp()
	regMod(app, "m1")
	mustInit(t, app)
	wantTrue(t, app.Modules().Enabled("m1"), "enabled by default")
}

func TestDisableModule(t *testing.T) {
	app := NewApp()
	regMod(app, "m1")
	mustInit(t, app)
	must(t, app.Modules().Disable(context.Background(), "m1"))
	wantFalse(t, app.Modules().Enabled("m1"), "disabled")
	must(t, app.Modules().Enable(context.Background(), "m1"))
	wantTrue(t, app.Modules().Enabled("m1"), "re-enabled")
}

func TestDisableRefusesIfDependentEnabled(t *testing.T) {
	app := NewApp()
	regMod(app, "base")
	regMod(app, "child", "base")
	mustInit(t, app)
	wantErr(t, app.Modules().Disable(context.Background(), "base"), "expected error disabling base")
}

func TestEnableRefusesIfDependencyDisabled(t *testing.T) {
	app := NewApp()
	regMod(app, "base")
	regMod(app, "child", "base")
	mustInit(t, app)
	must(t, app.Modules().Disable(context.Background(), "child"))
	must(t, app.Modules().Disable(context.Background(), "base"))
	wantErr(t, app.Modules().Enable(context.Background(), "child"), "expected error enabling child while base disabled")
	must(t, app.Modules().Enable(context.Background(), "base"))
	must(t, app.Modules().Enable(context.Background(), "child"))
}

func TestDisableUnknownModuleErrors(t *testing.T) {
	app := NewApp()
	mustInit(t, app)
	wantErr(t, app.Modules().Disable(context.Background(), "nonexistent"), "expected unknown module error")
}

func TestDisabledModuleRoute404s(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error {
		a.Router().Get("/m1/data", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("data")) }))
		return nil
	})
	mustInit(t, app)
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/m1/data", nil), 200)
	must(t, app.Modules().Disable(context.Background(), "m1"))
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/m1/data", nil), http.StatusNotFound)
	_ = app.Modules().Enable(context.Background(), "m1")
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/m1/data", nil), 200)
}

func TestDisabledModuleMCPToolRefuses(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error {
		return a.MCP.RegisterTool("m1_query", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ran", nil })
	})
	mustInit(t, app)
	must(t, err2(app.MCP.CallTool(context.Background(), "m1_query", nil)))
	_ = app.Modules().Disable(context.Background(), "m1")
	wantErr(t, err2(app.MCP.CallTool(context.Background(), "m1_query", nil)), "disabled tool succeeded")
	_ = app.MCP.RegisterTool("unowned", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
	must(t, err2(app.MCP.CallTool(context.Background(), "unowned", nil)))
}

func TestDisabledModuleCronSkips(t *testing.T) {
	app := NewApp()
	regModFn(app, "m1", func(a *App) error {
		s := cron.NewScheduler()
		s.Register(cron.CronJob{Name: "m1-job", Spec: "* * * * *", Run: func(context.Context) error { return nil }})
		a.AddCron(s)
		return nil
	})
	mustInit(t, app)
	_ = app.Modules().Disable(context.Background(), "m1")
	wantFalse(t, app.Modules().Enabled("m1"), "module should be disabled")
	_ = app.Modules().Enable(context.Background(), "m1")
}

func TestSQLModuleStoreRoundTrip(t *testing.T) {
	store, err := NewSQLModuleStore(sqltest.OpenMemory(t))
	mustf(t, err, "NewSQLModuleStore")
	ctx := context.Background()
	must(t, store.SetEnabled(ctx, "mod-a", false))
	must(t, store.SetEnabled(ctx, "mod-b", true))
	state, err := store.Load(ctx)
	must(t, err)
	wantFalse(t, state["mod-a"], "mod-a false")
	wantTrue(t, state["mod-b"], "mod-b true")
	mustOK(t, store.SetEnabled(ctx, "mod-a", true))
	state, _ = store.Load(ctx)
	wantTrue(t, state["mod-a"], "mod-a true after update")
}

func TestModuleManagerWithSQLStore(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)))
	regMod(app, "m1")
	mustInit(t, app)
	ctx := context.Background()
	must(t, app.Modules().Disable(ctx, "m1"))
	wantFalse(t, app.Modules().Enabled("m1"), "disabled")
	state, err := app.modules.store.Load(ctx)
	must(t, err)
	v, ok := state["m1"]
	wantTrue(t, ok && !v, "store should persist m1=false")
}

func TestModuleList(t *testing.T) {
	app := NewApp()
	app.RegisterModule(&modStub{
		name: "m1", manifest: ModuleManifest{Version: "1.0.0", Description: "first module", DependsOn: []string{"m2"}},
		init: func(a *App) error {
			a.Router().Get("/m1/a", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			a.Router().Get("/m1/b", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			return nil
		},
	})
	app.RegisterModule(&modStub{name: "m2", manifest: ModuleManifest{Description: "second"}, init: noopInit})
	mustInit(t, app)
	list := app.Modules().List()
	wantEq(t, len(list), 2)
	idx := slices.IndexFunc(list, func(m ModuleInfo) bool { return m.Name == "m1" })
	wantTrue(t, idx >= 0, "m1 not found")
	wantEq(t, list[idx].Version, "1.0.0")
	wantTrue(t, list[idx].Enabled, "m1 enabled")
	wantEq(t, list[idx].RouteCount, 2)
}

type fakeTypedPlugin struct{ name string }

func (p *fakeTypedPlugin) Name() string     { return p.name }
func (p *fakeTypedPlugin) Init(*App) error  { return nil }
func (p *fakeTypedPlugin) Greeting() string { return "hi from " + p.name }

type greeter interface{ Greeting() string }

// TestPluginGetAs_RoundTrips asserts typed retrieval succeeds and mismatches return errors.
func TestPluginGetAs_RoundTrips(t *testing.T) {
	pm := NewPluginManager()
	must(t, pm.Register(&fakeTypedPlugin{name: "hello"}))
	g, err := PluginGetAs[greeter](pm, "hello")
	must(t, err)
	wantEq(t, g.Greeting(), "hi from hello")
	wantErr(t, err2(PluginGetAs[interface{ Nope() }](pm, "hello")), "wrong type")
	wantErr(t, err2(PluginGetAs[greeter](pm, "absent")), "missing plugin")
}

// countingPlugin tracks how many times Init was called.
type countingPlugin struct {
	name  string
	count int
}

func (p *countingPlugin) Name() string    { return p.name }
func (p *countingPlugin) Init(*App) error { p.count++; return nil }

func newStampPlugin(name string) *stubPlugin {
	return &stubPlugin{name: name, initFn: func(a *App) error {
		a.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Plugin-Stamp", name)
				next.ServeHTTP(w, r)
			})
		})
		return nil
	}}
}

// TestInitPluginsIsIdempotent guards InitPlugins idempotency.
func TestInitPluginsIsIdempotent(t *testing.T) {
	app := NewApp()
	p := &countingPlugin{name: "counter"}
	app.RegisterPlugin(p)
	mustInit(t, app)
	mustInit(t, app)
	wantEq(t, p.count, 1)
}

// TestLatePluginWrapsExistingRoutes pins that plugin middleware wraps earlier-registered routes.
func TestLatePluginWrapsExistingRoutes(t *testing.T) {
	app := NewApp()
	app.Router().Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app.RegisterPlugin(newStampPlugin("stamper"))
	mustInit(t, app)
	wantEq(t, serveReq(t, app.Router(), http.MethodGet, "/probe", nil).Header().Get("X-Plugin-Stamp"), "stamper")
}

// TestHarnessAutoInitsPlugins pins that TestHarness initializes plugins automatically.
func TestHarnessAutoInitsPlugins(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(newStampPlugin("harness-stamper"))
	app.Router().Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	r := TestHarness(t, app).Get("/probe").AssertStatus(t, http.StatusOK)
	wantEq(t, r.recorder.Header().Get("X-Plugin-Stamp"), "harness-stamper")
}

// TestRegisterPluginAfterInitPanics pins that late plugin registration panics.
func TestRegisterPluginAfterInitPanics(t *testing.T) {
	app := NewApp()
	mustInit(t, app)
	mustPanic(t, func() { app.RegisterPlugin(&countingPlugin{name: "too-late"}) })
}

// TestPluginNameRejected covers invalid Plugin / Battery names.
func TestPluginNameRejected(t *testing.T) {
	for _, tc := range []struct{ name, bad string }{
		{"empty", ""}, {"whitespace", "   "}, {"control char", "name\x00with\x00nul"}, {"too long", strings.Repeat("x", 200)},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, func() { NewApp().RegisterPlugin(&countingPlugin{name: tc.bad}) }) })
	}
}

// TestInitPluginsRetrySkipsSucceeded pins that failed InitPlugins retries only failed plugins.
func TestInitPluginsRetrySkipsSucceeded(t *testing.T) {
	app := NewApp()
	good := &countingPlugin{name: "good"}
	badCalls := 0
	app.RegisterPlugin(good)
	app.RegisterPlugin(&stubPlugin{name: "bad", initFn: func(*App) error {
		badCalls++
		if badCalls == 1 {
			return errors.New("simulated init failure")
		}
		return nil
	}})
	wantErr(t, app.InitPlugins(), "first InitPlugins should fail")
	wantEq(t, good.count, 1)
	mustInit(t, app)
	wantEq(t, good.count, 1)
	checkEq(t, badCalls, 2)
}

// TestPluginRouteConflictAttributed pins that duplicate route panics are attributed to the offending plugin.
func TestPluginRouteConflictAttributed(t *testing.T) {
	app := NewApp()
	regDup := func(name string) {
		app.RegisterPlugin(&stubPlugin{name: name, initFn: func(a *App) error {
			a.Router().Get("/dup", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			return nil
		}})
	}
	regDup("first")
	regDup("second")
	checkErrContains(t, app.InitPlugins(), "second")
}
