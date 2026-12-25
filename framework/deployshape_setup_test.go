package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/hostenv"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

const shapeTestSecret = "0123456789abcdef0123456789abcdef"

// refuses is a finding naming the component that raised it.
func refuses(tag string) []DeployFinding {
	return []DeployFinding{{Refuse: true, Problem: tag + " refuses.", Fix: "Fix " + tag + "."}}
}

type (
	heldStorage      struct{ upload.Storage }
	heldIdempotency  struct{ middleware.IdempotencyStore }
	heldFlags        struct{ featureflag.Store }
	heldA2A          struct{ a2a.Store }
	heldQueue        struct{}
	heldLease        struct{}
	sliceChecker     struct{ v any }
	shapeSessionHost struct{ stubMount }
	panickingChecker struct{ stubPlugin }
)

func (heldStorage) CheckDeployShape(DeployShape) []DeployFinding       { return refuses("storage") }
func (heldIdempotency) CheckDeployShape(DeployShape) []DeployFinding   { return refuses("idempotency") }
func (heldFlags) CheckDeployShape(DeployShape) []DeployFinding         { return refuses("flags") }
func (heldA2A) CheckDeployShape(DeployShape) []DeployFinding           { return refuses("a2a") }
func (heldQueue) Start(context.Context)                                {}
func (heldQueue) Close() error                                         { return nil }
func (heldQueue) CheckDeployShape(DeployShape) []DeployFinding         { return refuses("queue") }
func (heldLease) Acquire(context.Context) (bool, func(), error)        { return true, func() {}, nil }
func (sliceChecker) CheckDeployShape(DeployShape) []DeployFinding      { return nil }
func (*shapeSessionHost) SetSessionKey([]byte)                         {}
func (*panickingChecker) CheckDeployShape(DeployShape) []DeployFinding { panic("boom") }

type shapeStub struct {
	stubPlugin
	checkFn func(DeployShape) []DeployFinding
}

func (*shapeStub) Mount(*router.Router)                              {}
func (s *shapeStub) CheckDeployShape(sh DeployShape) []DeployFinding { return s.checkFn(sh) }

func refusingBatteryStub() *shapeStub {
	return &shapeStub{
		stubPlugin: stubPlugin{name: "shape-refuser"},
		checkFn: func(s DeployShape) []DeployFinding {
			return []DeployFinding{{Refuse: true, Problem: "the battery refuses " + s.String() + ".", Fix: "Fix it."}}
		},
	}
}

func shapeApp(t *testing.T, db *sql.DB, opts ...AppOption) (*App, *bytes.Buffer) {
	t.Helper()
	logs, logger := newTextLogger()
	base := []AppOption{WithLogger(logger)}
	if db != nil {
		base = append(base, WithDB(db))
	}
	app := bareApp(append(base, opts...)...)
	app.Entity("posts", titleCfg())
	return app, logs
}

func replicatedShapeApp(t *testing.T, opts ...AppOption) (*App, *bytes.Buffer) {
	t.Helper()
	clearShapeEnv(t)
	return shapeApp(t, nil, append([]AppOption{WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret)}, opts...)...)
}

func checkShape(app *App) error { return app.checkDeployShape(context.Background(), true) }

// shapeMigrate boots app through Main's migrate command, which runs the
// deploy shape check without binding a port, and returns the exit code
// and stderr.
func shapeMigrate(t *testing.T, app *App) (int, string) {
	t.Helper()
	code, _, stderr := execMain(app, "127.0.0.1:0", "app", "migrate")
	return code, stderr
}

func wantShapeMigrateOK(t *testing.T, app *App) {
	t.Helper()
	code, stderr := shapeMigrate(t, app)
	wantTruef(t, code == 0, "exit %d, stderr %q", code, stderr)
}

func wantShapeMigrateFail(t *testing.T, app *App, wantSub string) {
	t.Helper()
	code, stderr := shapeMigrate(t, app)
	wantEq(t, code, 1)
	wantContains(t, stderr, wantSub)
}

// shapeVerdict boots app's final deploy shape pass and reports "refuse"
// with the error, "warn" with the log, or "" when nothing was found.
func shapeVerdict(t *testing.T, app *App, logs *bytes.Buffer) (string, string) {
	t.Helper()
	if err := checkShape(app); err != nil {
		return "refuse", err.Error()
	}
	if strings.Contains(logs.String(), "level=WARN msg=\"deploy shape:") {
		return "warn", logs.String()
	}
	return "", ""
}

func sqliteFileDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "shape.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func clearShapeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GOFASTR_REPLICAS", "GOFASTR_DISK", "GOFASTR_SCALE_TO_ZERO"} {
		t.Setenv(k, "")
	}
}

func clearSetupEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
}

func postSetup(t *testing.T, addr string) {
	t.Helper()
	post(t, addr, "/setup", "application/x-www-form-urlencoded", "").Body.Close()
}

func TestDeployShapeAsksHeldValues(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		opts []AppOption
		then func(*App)
	}{
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}},
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "flags", then: func(a *App) { a.SetFlagStore(heldFlags{}) }},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "queue", then: func(a *App) { a.AddQueue(heldQueue{}) }},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, tc.opts...)
			if tc.then != nil {
				tc.then(app)
			}
			wantErrContains(t, checkShape(app), tc.tag+" refuses.")
		})
	}
}

func TestDeployShapeServeRoleSkipsQueues(t *testing.T) {
	app, _ := replicatedShapeApp(t, WithRole(RoleServe))
	app.AddQueue(heldQueue{})
	mustf(t, checkShape(app), "a serve process runs no queue, so its queue is not judged")
}

func TestDeployShapeDiskShared(t *testing.T) {
	clearShapeEnv(t)
	t.Setenv("GOFASTR_DISK", "Shared")
	app, _ := shapeApp(t, nil)
	wantEq(t, app.DeployShape().Disk, DiskShared)
}

func TestMCPCursorKeyFollowsTheAppSecret(t *testing.T) {
	clearShapeEnv(t)
	withTools := func(opts ...AppOption) *App {
		a, _ := shapeApp(t, nil, opts...)
		for i := range 101 {
			must(t, a.MCP.RegisterTool(fmt.Sprintf("tool_%03d", i), "a tool", map[string]any{"type": "object"},
				func(context.Context, map[string]any) (any, error) { return nil, nil }))
		}
		return a
	}
	list := func(a *App, cursor string) map[string]any {
		req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
		if cursor != "" {
			req.Params = json.RawMessage(`{"cursor":"` + cursor + `"}`)
		}
		resp := a.MCP.HandleRequest(context.Background(), req)
		wantTruef(t, resp.Error == nil, "tools/list: %v", resp.Error)
		return unmarshalJSON[map[string]any](t, mustMarshalJSON(t, resp.Result))
	}
	one, two := withTools(WithSecret(shapeTestSecret)), withTools(WithSecret(shapeTestSecret))
	next, _ := list(one, "")["nextCursor"].(string)
	wantFalse(t, next == "", "no second page")
	tools, _ := list(two, next)["tools"].([]any)
	wantEq(t, len(tools), 1)
	// Without a secret each server keeps a random key of its own, never one derived from an empty secret.
	lone, other := withTools(), withTools()
	next, _ = list(lone, "")["nextCursor"].(string)
	req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list", Params: json.RawMessage(`{"cursor":"` + next + `"}`)}
	wantFalse(t, other.MCP.HandleRequest(context.Background(), req).Error == nil, "a server without a secret accepted another server's cursor")
}

// A worker answers only /healthz and /readyz, so the stores that serve
// requests (idempotency, A2A, the embed host, mounted components) are not
// judged there; the stores a job can use still are.
func TestDeployShapeWorkerSkipsRequestStores(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		opts  []AppOption
		then  func(*testing.T, *App)
		asked bool
	}{
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "embed burn store", then: func(t *testing.T, a *App) { a.Mount(&embedMountable{host: newTestEmbedHost(t)}) }},
		{tag: "mounted", then: func(_ *testing.T, a *App) {
			a.Mount(&shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("mounted") }})
		}},
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}, asked: true},
		{tag: "flags", then: func(_ *testing.T, a *App) { a.SetFlagStore(heldFlags{}) }, asked: true},
		{tag: "queue", then: func(_ *testing.T, a *App) { a.AddQueue(heldQueue{}) }, asked: true},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, append([]AppOption{WithRole(RoleWorker)}, tc.opts...)...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := checkShape(app)
			wantEq(t, err != nil && strings.Contains(err.Error(), tc.tag), tc.asked, tc.tag)
		})
	}
}

// The in-memory idempotency, A2A and embed burn stores refuse 3 web
// replicas, and 3 workers with the same setup pass.
func TestDeployShapeWorkersPassWithInMemoryRequestStores(t *testing.T) {
	clearShapeEnv(t)
	mustf(t, checkShape(requestStoresApp(t, RoleWorker)), "3 workers refused for stores no request reaches")
	err := checkShape(requestStoresApp(t, RoleAll))
	for _, says := range []string{"in-memory idempotency store", "in-memory A2A store", "embed burn store"} {
		wantErrContains(t, err, says)
	}
}

// requestStoresApp is an app on 3 replicas in role with the default
// in-memory idempotency and A2A stores and an embed host.
func requestStoresApp(t *testing.T, role Role) *App {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 3}), WithSecret(shapeTestSecret), WithRole(role), WithIdempotency(middleware.IdempotencyConfig{}), WithA2A(A2AConfig{}))
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	return app
}

// The stores the framework builds by default are judged too, not only the
// ones an app passes in.
func TestDeployShapeJudgesDefaultStores(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []AppOption
		then func(*App)
		says string
	}{
		{name: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{})}, says: "in-memory idempotency store"},
		{name: "local uploads", opts: []AppOption{WithFileStorage(upload.NewLocalStorage("uploads"))}, says: "Uploads saved under uploads"},
		{name: "a2a without a database", opts: []AppOption{WithA2A(A2AConfig{})}, says: "in-memory A2A store"},
		{name: "flags", then: func(a *App) { a.Flags() }, says: "in-memory flag store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, logs := replicatedShapeApp(t, tc.opts...)
			if tc.then != nil {
				tc.then(app)
			}
			_, text := shapeVerdict(t, app, logs)
			wantContains(t, text, tc.says)
		})
	}
}

func TestDeployShapeAsksTheMountedEmbedHost(t *testing.T) {
	app, logs := replicatedShapeApp(t)
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	got, text := shapeVerdict(t, app, logs)
	wantEq(t, got, "refuse")
	wantContains(t, text, "embed burn store")
}

// The A2A store is built once, so the store the deploy shape check judges
// is the store the A2A server serves.
func TestA2AStoreIsResolvedOnce(t *testing.T) {
	clearShapeEnv(t)
	app, _ := shapeApp(t, nil, WithA2A(A2AConfig{}))
	first, err := app.resolveA2AStore()
	must(t, err)
	wantFalse(t, first == nil, "resolveA2AStore returned nil")
	again, _ := app.resolveA2AStore()
	wantTrue(t, again == first, "a second resolveA2AStore built another store")
}

// A component mounted with app.Mount is asked even when it is neither a
// plugin nor a battery.
func TestDeployShapeAsksMountedComponents(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	app.Mount(&shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("mounted") }})
	wantErrContains(t, checkShape(app), "mounted")
}

// A part asked through its holder and on its own is reported once.
func TestDeployShapeReportsAFindingOnce(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	part := &shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("inner") }}
	app.AddDeployShapeChecker(&shapeStub{checkFn: func(s DeployShape) []DeployFinding { return part.CheckDeployShape(s) }})
	app.AddDeployShapeChecker(part)
	err := checkShape(app)
	wantErr(t, err)
	wantEq(t, strings.Count(err.Error(), "- inner refuses"), 1)
}

// Migrate, the static export and a worker never serve the setup wizard, so
// an unfinished setup does not stop them.
func TestDeployShapeJudgesSetupOnlyWhereItIsServed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []AppOption
		then   func(*testing.T, *App)
		refuse bool
	}{
		{name: "serve", refuse: true},
		{name: "migrate", then: func(_ *testing.T, a *App) { a.migrateOnly = true }},
		{name: "static export", then: func(t *testing.T, _ *App) { t.Setenv(envExport, t.TempDir()) }},
		{name: "worker", opts: []AppOption{WithRole(RoleWorker)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, append([]AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}, tc.opts...)...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := checkShape(app)
			wantEq(t, err != nil && strings.Contains(err.Error(), "setup wizard"), tc.refuse)
			wantFalsef(t, !tc.refuse && err != nil, "a run that serves no wizard failed: %v", err)
		})
	}
}

// Registered modules with a database but no fanout are warned on replicas:
// a toggle reaches the others only when they restart.
func TestDeployShapeWarnsModulesWithoutAFanout(t *testing.T) {
	clearShapeEnv(t)
	app, _ := shapeApp(t, sqliteFileDB(t), WithSecret(shapeTestSecret))
	app.RegisterModule(&modStub{name: "reports", init: noopInit})
	got := app.sharedStateShapeFindings(DeployShape{Replicas: 2})
	wantFalsef(t, len(got) != 1 || got[0].Refuse || !strings.Contains(got[0].Problem, "module"), "modules with a database, no fanout: %+v", got)
}

// Flags may run on another goroutine while the boot checks the shape.
func TestDeployShapeReadsTheFlagStoreUnderItsLock(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); app.Flags() }()
	_ = checkShape(app)
	wg.Wait()
}

func TestDeployShapeSharedStateAndHostFindings(t *testing.T) {
	clearShapeEnv(t)
	replicas := DeployShape{Replicas: 2}
	autoCert := WithTLS(TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: "certs"}})
	localCA := WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: "ca"}})
	regMod := func(a *App) { a.RegisterModule(&modStub{name: "reports", init: noopInit}) }
	for _, tc := range []struct {
		name     string
		shape    DeployShape
		opts     []AppOption
		then     func(*App)
		want     string
		says     string
		not      string // a finding the logs must not hold
		noSecret bool
	}{
		{name: "one replica keeps per-process state", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, noSecret: true, opts: []AppOption{WithMCP(), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}, then: regMod},
		{name: "grant store without fanout", shape: replicas, want: "refuse", says: "revoked permission", opts: []AppOption{WithGrantStore(access.NewGrantStore(sqliteFileDB(t), access.NewRolePolicy()))}},
		{name: "grant store with fanout", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}},
		{name: "modules without a database", shape: replicas, want: "refuse", says: "module toggles", then: regMod},
		{name: "mcp without a secret", shape: replicas, want: "warn", says: "MCP list cursors", noSecret: true, opts: []AppOption{WithMCP()}},
		{name: "autocert on replicas", shape: DeployShape{Replicas: 2, Disk: DiskShared}, want: "refuse", says: "ACME challenge", opts: []AppOption{autoCert}},
		{name: "autocert on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "refuse", says: "rate limit", opts: []AppOption{autoCert}},
		{name: "autocert on one persistent replica", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, opts: []AppOption{autoCert}},
		{name: "mcp with a secret", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithMCP()}},
		{name: "mcp in a worker", shape: replicas, noSecret: true, opts: []AppOption{WithRole(RoleWorker), WithFanout(fanout.NewInProcess()), WithMCP()}},
		{name: "local CA on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "warn", says: "LocalCA", opts: []AppOption{localCA}},
		{name: "local CA on replicas", shape: replicas, want: "warn", says: "LocalCA", opts: []AppOption{localCA}},
		{name: "setup wizard on replicas", shape: replicas, want: "refuse", says: "setup wizard", not: "stops the idle app", opts: []AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}},
		{name: "headless setup on replicas", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithSetup(&mockSetupRunnerSwappable{incomplete: true, canHeadless: true})}},
		{name: "setup wizard scaled to zero", shape: DeployShape{Replicas: 1, ScaleToZero: true}, want: "warn", says: "setup wizard", opts: []AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []AppOption{WithDeployShape(tc.shape)}
			if !tc.noSecret {
				opts = append(opts, WithSecret(shapeTestSecret))
			}
			app, logs := shapeApp(t, nil, append(opts, tc.opts...)...)
			if tc.then != nil {
				tc.then(app)
			}
			got, text := shapeVerdict(t, app, logs)
			wantEq(t, got, tc.want)
			wantContains(t, text, tc.says)
			if tc.not != "" {
				wantNotContains(t, logs.String(), tc.not)
			}
		})
	}
}

func TestDeployShapeUndeclaredChecksNothing(t *testing.T) {
	clearShapeEnv(t)
	app, logs := shapeApp(t, sqliteFileDB(t))
	wantShapeMigrateOK(t, app)
	wantNotContains(t, logs.String(), "deploy shape")
}

func TestDeployShapeFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", " 3 ")
	t.Setenv("GOFASTR_DISK", "Ephemeral\n")
	t.Setenv("GOFASTR_SCALE_TO_ZERO", "true")
	wantEq(t, bareApp().DeployShape(), DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true})
	opt := DeployShape{Replicas: 1, Disk: DiskPersistent}
	wantEq(t, bareApp(WithDeployShape(opt)).DeployShape(), DeployShape{Replicas: 1, Disk: DiskPersistent, ScaleToZero: true})
	wantEq(t, bareApp(WithDeployShape(DeployShape{})).DeployShape(), DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true})
}

func TestDeployShapeRefusesBadValues(t *testing.T) {
	for name, set := range map[string]func(t *testing.T) AppOption{
		"replicas env": func(t *testing.T) AppOption { t.Setenv("GOFASTR_REPLICAS", "two"); return nil },
		"negative env": func(t *testing.T) AppOption { t.Setenv("GOFASTR_REPLICAS", "-1"); return nil },
		"disk env":     func(t *testing.T) AppOption { t.Setenv("GOFASTR_DISK", "tmpfs"); return nil },
		"zero env":     func(t *testing.T) AppOption { t.Setenv("GOFASTR_SCALE_TO_ZERO", "sometimes"); return nil },
		"option disk":  func(*testing.T) AppOption { return WithDeployShape(DeployShape{Disk: "tmpfs"}) },
		"option count": func(*testing.T) AppOption { return WithDeployShape(DeployShape{Replicas: -2}) },
	} {
		t.Run(name, func(t *testing.T) {
			opts := []AppOption{WithDB(openTestDB(t, DialectSQLite))}
			if o := set(t); o != nil {
				opts = append(opts, o)
			}
			code, stderr := shapeMigrate(t, bareApp(opts...))
			wantFalsef(t, code != 1 || !strings.Contains(stderr, "framework: invalid") && !strings.Contains(stderr, "framework: deploy shape"), "accepted bad deploy shape: exit %d, stderr %q", code, stderr)
		})
	}
}

func TestDeployShapeRefusesSQLiteOnReplicasBeforeMigrating(t *testing.T) {
	for name, db := range map[string]*sql.DB{"file": sqliteFileDB(t), "memory": openTestDB(t, DialectSQLite)} {
		t.Run(name, func(t *testing.T) {
			app, _ := shapeApp(t, db, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
			wantShapeMigrateFail(t, app, "2 replicas cannot share")
			wantFalse(t, migratedTable(t, db, "posts"), "the shape check ran after auto-migrate")
		})
	}
}

func TestDeployShapeRefusesSQLiteOnEphemeralDisk(t *testing.T) {
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	wantShapeMigrateFail(t, app, "lost on every redeploy")
}

func TestDeployShapeAllowsSQLiteOnOnePersistentReplica(t *testing.T) {
	app, logs := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	wantShapeMigrateOK(t, app)
	wantContains(t, logs.String(), "deploy shape checked")
}

func TestDeployShapeReplicasNeedASecret(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "")
	shape := WithDeployShape(DeployShape{Replicas: 2})
	app, _ := shapeApp(t, nil, shape)
	app.Mount(&shapeSessionHost{})
	wantErrContains(t, checkShape(app), "GOFASTR_SECRET")
	with, _ := shapeApp(t, nil, WithSecret(shapeTestSecret), shape)
	with.Mount(&shapeSessionHost{})
	mustf(t, checkShape(with), "replicas with a secret")
	api, _ := shapeApp(t, nil, shape)
	mustf(t, checkShape(api), "an app that signs nothing with the secret was refused")
	worker, _ := shapeApp(t, nil, shape, WithRole(RoleWorker))
	worker.Mount(&shapeSessionHost{})
	mustf(t, checkShape(worker), "worker replicas, which serve no UI sessions, were refused")
}

func TestDeployShapeWarnsWithoutFanout(t *testing.T) {
	app, logs := replicatedShapeApp(t)
	must(t, checkShape(app))
	wantContains(t, logs.String(), "reach only the browsers connected to the replica")
}

func TestDeployShapeCron(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	app.AddCron(cron.NewScheduler())
	wantErrContains(t, checkShape(app), "each job runs 2 times")
	leased, _ := replicatedShapeApp(t)
	s := cron.NewScheduler()
	s.WithLeaderElection(heldLease{})
	leased.AddCron(s)
	mustf(t, checkShape(leased), "cron with a lease")
	served, _ := replicatedShapeApp(t, WithRole(RoleServe))
	served.AddCron(cron.NewScheduler())
	mustf(t, checkShape(served), "cron on serve replicas, which do not run it")
	asleep, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	asleep.AddCron(cron.NewScheduler())
	must(t, checkShape(asleep))
	wantContains(t, logs.String(), "Cron jobs do not fire while the host has the app stopped")
}

func TestDeployShapeAsksPluginsAndBatteries(t *testing.T) {
	app, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterPlugin(&shapeStub{
		stubPlugin: stubPlugin{name: "shape-warner"},
		checkFn: func(DeployShape) []DeployFinding {
			return []DeployFinding{{Problem: "the plugin warns.", Fix: "Look."}}
		},
	})
	app.RegisterBattery(refusingBatteryStub())
	wantErrContains(t, checkShape(app), "the battery refuses 1 replica.")
	wantContains(t, logs.String(), "the plugin warns.")
}

func TestDeployShapeChecksWhatInitAdds(t *testing.T) {
	app, _ := shapeApp(t, openTestDB(t, DialectPostgres), WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	app.RegisterPlugin(&stubPlugin{name: "shape-cron", initFn: func(a *App) error { a.AddCron(cron.NewScheduler()); return nil }})
	wantShapeMigrateFail(t, app, "each job runs 2 times")
}

func TestDeployShapeChecksAgainAfterInit(t *testing.T) {
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterPlugin(&stubPlugin{name: "shape-late", initFn: func(a *App) error { a.AddDeployShapeChecker(refusingBatteryStub()); return nil }})
	wantShapeMigrateFail(t, app, "the battery refuses")
}

func TestDeployShapeAddedCheckerIsAskedOnce(t *testing.T) {
	calls := 0
	c := &shapeStub{
		stubPlugin: stubPlugin{name: "counting"},
		checkFn: func(DeployShape) []DeployFinding {
			calls++
			return []DeployFinding{{Problem: "the added checker warns.", Fix: "Look."}}
		},
	}
	app, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(c)
	must(t, checkShape(app))
	wantEq(t, calls, 1)
	wantContains(t, logs.String(), "the added checker warns.")
	app.RegisterBattery(c)
	must(t, checkShape(app))
	wantEq(t, calls, 2)
}

func TestDeployShapeCheckerPanicFailsTheBoot(t *testing.T) {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterBattery(&panickingChecker{stubPlugin{name: "panicker"}})
	wantErrContains(t, checkShape(app), "panickingChecker")
}

func TestDeployShapeWarnsInMemorySQLiteScaledToZero(t *testing.T) {
	app, logs := shapeApp(t, openTestDB(t, DialectSQLite), WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	must(t, checkShape(app))
	wantContains(t, logs.String(), "lost each time the host stops the idle app")
}

func TestDeployShapeAllowsInMemorySQLiteOnEphemeralDisk(t *testing.T) {
	app, _ := shapeApp(t, openTestDB(t, DialectSQLite), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	mustf(t, checkShape(app), "in-memory SQLite should not be refused on ephemeral disk")
	// Attaching a file-backed SQLite database must still refuse on ephemeral disk and keep the scale-to-zero warning.
	db := openTestDB(t, DialectSQLite)
	db.SetMaxOpenConns(1)
	mustf(t, err2(db.Exec(`ATTACH DATABASE ? AS aux`, filepath.Join(t.TempDir(), "attached.db"))), "ATTACH DATABASE")
	appAttached, attachedLogs := shapeApp(t, db, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral, ScaleToZero: true}))
	wantErrContains(t, checkShape(appAttached), "lost on every redeploy")
	wantContains(t, attachedLogs.String(), "lost each time the host stops the idle app")
}

func TestDeployShapeEarlyPassChecksOnlyTheDatabase(t *testing.T) {
	ready := false
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterBattery(&shapeStub{
		stubPlugin: stubPlugin{name: "shape-store", initFn: func(*App) error { ready = true; return nil }},
		checkFn: func(DeployShape) []DeployFinding {
			if ready {
				return nil
			}
			return []DeployFinding{{Refuse: true, Problem: "the store is not set up yet.", Fix: "Wait for Init."}}
		},
	})
	wantShapeMigrateOK(t, app)
}

func TestDeployShapeCheckersWithUncomparableValues(t *testing.T) {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	checkers, err := app.deployShapeCheckers()
	must(t, err)
	wantEq(t, len(checkers), 2)
}

func TestDeployShapeOptionHidesABadVariable(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", "two")
	t.Setenv("GOFASTR_DISK", "tmpfs")
	got, err := resolveDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}, true)
	must(t, err)
	wantEq(t, got, DeployShape{Replicas: 1, Disk: DiskPersistent})
}

// mockSetupRunnerSwappable is a richer mock for integration tests: it
// captures the swap callback so tests can trigger it via HTTP.
type mockSetupRunnerSwappable struct {
	incomplete, canHeadless                 bool
	incompleteErr, headlessErr, runStepsErr error
	runStepsCalled                          atomic.Int32
	setupURLStr                             string
	handlerFn                               func() http.Handler
	mu                                      sync.Mutex
	swapFn                                  func()
}

func (m *mockSetupRunnerSwappable) Incomplete(context.Context) (bool, error) {
	return m.incomplete, m.incompleteErr
}
func (m *mockSetupRunnerSwappable) CanRunHeadless(context.Context) (bool, error) {
	return m.canHeadless, m.headlessErr
}
func (m *mockSetupRunnerSwappable) RunSteps(context.Context) error {
	m.runStepsCalled.Add(1)
	return m.runStepsErr
}
func (m *mockSetupRunnerSwappable) SetupURL(scheme, addr string) string {
	if m.setupURLStr != "" {
		return m.setupURLStr
	}
	return scheme + "://" + addr + "/setup"
}
func (m *mockSetupRunnerSwappable) Handler(swap func(), healthz, readyz http.HandlerFunc) http.Handler {
	m.mu.Lock()
	m.swapFn = swap
	m.mu.Unlock()
	if m.handlerFn != nil {
		return m.handlerFn()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz" && healthz != nil:
			healthz(w, r)
		case r.URL.Path == "/readyz" && readyz != nil:
			readyz(w, r)
		case r.URL.Path != "/setup":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			if r.Method == http.MethodPost && swap != nil {
				swap()
			}
			w.WriteHeader(http.StatusOK)
		}
	})
}

// TestSetup_WorkerRoleIncompleteFails: worker role + incomplete setup →
// Start returns a descriptive error.
func TestSetup_WorkerRoleIncompleteFails(t *testing.T) {
	clearSetupEnv(t)
	wantErrContains(t, bareApp(WithRole(RoleWorker), WithSetup(&mockSetupRunnerSwappable{incomplete: true})).Start("127.0.0.1:0"), "serve/all")
}

// TestSetup_OffSkipsSetupCheck: GOFASTR_SETUP=off bypasses setup even
// when Incomplete returns true.
func TestSetup_OffSkipsSetupCheck(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "off")
	t.Setenv("GOFASTR_ROLE", "")
	startOnRandomPort(t, bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
}

// TestSetup_ConsumersDeferredUntilSwap: interactive setup defers
// consumer startup, the queue must not start until the wizard completes.
func TestSetup_ConsumersDeferredUntilSwap(t *testing.T) {
	clearSetupEnv(t)
	f := &fakeStartStop{}
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.AddQueue(f)
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, f.starts.Load(), int32(0))
	postSetup(t, addr)
	time.Sleep(200 * time.Millisecond)
	wantEq(t, f.starts.Load(), int32(1))
}

// TestSetup_HeadlessRunsStepsBeforePort: headless setup runs steps
// inline before the port binds.
func TestSetup_HeadlessRunsStepsBeforePort(t *testing.T) {
	clearSetupEnv(t)
	mock := &mockSetupRunnerSwappable{incomplete: true, canHeadless: true}
	startOnRandomPort(t, bareApp(WithSetup(mock)))
	wantEq(t, mock.runStepsCalled.Load(), int32(1))
}

// getDuringSetup starts an app whose interactive setup is incomplete and
// cannot run headless — so the setup handler serves every request — then
// GETs path on the bound port and returns the status code.
func getDuringSetup(t *testing.T, path string) int {
	t.Helper()
	clearSetupEnv(t)
	addr, _ := startOnRandomPort(t, bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
	return getCode(t, addr, path)
}

// TestSetup_PreSetupNonSetupPath503: during interactive setup, a
// non-setup path returns 503.
func TestSetup_PreSetupNonSetupPath503(t *testing.T) {
	wantEq(t, getDuringSetup(t, "/some/random/path"), http.StatusServiceUnavailable)
}

// TestSetup_HealthzDuringSetup: /healthz returns 200 during interactive setup.
func TestSetup_HealthzDuringSetup(t *testing.T) {
	wantEq(t, getDuringSetup(t, "/healthz"), http.StatusOK)
}

// TestSetup_SwapSwitchesToRealRouter: after the wizard completes and
// swap fires, the real app router serves instead of the setup handler.
func TestSetup_SwapSwitchesToRealRouter(t *testing.T) {
	clearSetupEnv(t)
	app := bareApp()
	app.Router().Get("/real-route", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("real"))
	}))
	app.setup = &mockSetupRunnerSwappable{incomplete: true} // set after NewApp so routes are registered first
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, getCode(t, addr, "/real-route"), http.StatusServiceUnavailable)
	postSetup(t, addr)
	time.Sleep(200 * time.Millisecond)
	wantEq(t, getCode(t, addr, "/real-route"), http.StatusOK)
}

// Every setup-runner error path aborts Start with a wrapped error.
func TestSetup_RunnerErrorsAbortStart(t *testing.T) {
	for name, r := range map[string]*mockSetupRunnerSwappable{
		"incomplete": {incomplete: true, canHeadless: true, incompleteErr: errors.New("boom incomplete")},
		"headless":   {incomplete: true, canHeadless: true, headlessErr: errors.New("boom headless")},
		"runsteps":   {incomplete: true, canHeadless: true, runStepsErr: errors.New("boom runsteps")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFASTR_SETUP", "")
			app := bareApp(WithSetup(r))
			app.Config.DisableSignalHandling = true
			wantErrContains(t, app.Start("127.0.0.1:0"), "setup")
		})
	}
}

// An invalid GOFASTR_SETUP value fails Start loudly (mirrors GOFASTR_ROLE).
func TestSetup_InvalidEnvAbortsStart(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "bananas")
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.Config.DisableSignalHandling = true
	wantErrContains(t, app.Start("127.0.0.1:0"), "GOFASTR_SETUP")
}

// A deferred start hook failing at swap time must get boot-parity
// fail-loud semantics: the real handler serves (setup IS complete), the
// failure is logged, and the process shuts down, never a silent
// half-up server, never a setup surface serving 503s forever.
func TestSetup_SwapHookFailureShutsDown(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.Config.DisableSignalHandling = true
	app.OnStart(func(context.Context) error { return errors.New("boom consumer") })
	addr, startDone := startForTest(t, app)
	postSetup(t, addr)
	_ = waitDone(t, startDone, 5*time.Second, "Start after swap-time hook failure")
}

func wantSetupMode(t *testing.T, raw string, want hostenv.SetupMode) {
	t.Helper()
	t.Setenv("GOFASTR_SETUP", raw)
	mode, err := hostenv.Setup()
	mustf(t, err, "hostenv.Setup")
	wantEq(t, mode, want)
}

func TestResolveSetupEnv_Off(t *testing.T)             { wantSetupMode(t, "off", hostenv.SetupOff) }
func TestResolveSetupEnv_Force(t *testing.T)           { wantSetupMode(t, "force", hostenv.SetupForce) }
func TestResolveSetupEnv_Auto(t *testing.T)            { wantSetupMode(t, "", hostenv.SetupAuto) }
func TestResolveSetupEnv_CaseInsensitive(t *testing.T) { wantSetupMode(t, "OFF", hostenv.SetupOff) }
func TestResolveSetupEnv_Invalid(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "yes")
	wantErrContains(t, err2(hostenv.Setup()), "yes")
}

// TestWithSetup_NilPanics verifies WithSetup panics on nil.
func TestWithSetup_NilPanics(t *testing.T) { mustPanic(t, func() { _ = WithSetup(nil) }) }

// TestWithSetup_StoresRunner verifies the runner is stored on the App.
func TestWithSetup_StoresRunner(t *testing.T) {
	wantFalse(t, NewApp(WithSetup(&mockSetupRunnerSwappable{})).setup == nil, "expected Setup runner to be set")
}

// TestSetSetupWiresRunnerAfterNewApp pins the post-construction setup path.
// setup.HealthStep needs the *App to run readiness checks, so an app that
// wants a health step cannot pass WithSetup to NewApp, the runner does not
// exist yet. SetSetup is the supported way out; without it, the only spellings
// are an unexported field (in-package only) or re-applying the option as a
// function, which first-run.md used to document.
func TestSetSetupWiresRunnerAfterNewApp(t *testing.T) {
	app := bareApp()
	wantTrue(t, app.setup == nil, "fresh app should have no setup runner")
	mock := &mockSetupRunnerSwappable{incomplete: true}
	checkTrue(t, app.SetSetup(mock) == app, "SetSetup should return the app for chaining")
	checkTrue(t, app.setup == SetupRunner(mock), "SetSetup did not wire the runner")
}

func TestSetSetupNilPanics(t *testing.T) { mustPanic(t, func() { bareApp().SetSetup(nil) }) }

func doGetWithHeaders(t *testing.T, url string, hdrs map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The setup wizard serves outside the router, so the App hands it the same
// TrustedProxies the router's requests carry: behind a listed proxy the
// setup cookie is Secure, and from an unlisted peer the header is ignored.
func TestSetupWizardSeesAppTrustedProxies(t *testing.T) {
	trustHandler := func() http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if clientip.IsHTTPS(r, clientip.TrustedFrom(r.Context())) {
				io.WriteString(w, "https")
				return
			}
			io.WriteString(w, "http")
		})
	}
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{{"listed peer", []string{"127.0.0.1"}, "https"}, {"no proxies", nil, "http"}, {"unlisted peer", []string{"10.0.0.1"}, "http"}} {
		t.Run(tc.name, func(t *testing.T) {
			clearSetupEnv(t)
			addr, _ := startOnRandomPort(t, bareApp(WithConfig(AppConfig{TrustedProxies: tc.trusted}), WithSetup(&mockSetupRunnerSwappable{incomplete: true, handlerFn: trustHandler})))
			_, body := doGetWithHeaders(t, "http://"+addr+"/setup", map[string]string{"X-Forwarded-Proto": "https"})
			wantEq(t, body, tc.want)
		})
	}
}

// A WrapServer wrapper runs outside the router, so the App stamps its
// TrustedProxies outermost: a wrapper's own handler.IsHTTPS and
// ratelimit.ClientIP read the same list the router's requests carry.
func TestServerWrappersSeeAppTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{{"listed peer", []string{"127.0.0.1"}, "https 198.51.100.7"}, {"no proxies", nil, "http 127.0.0.1"}, {"unlisted peer", []string{"10.0.0.1"}, "http 127.0.0.1"}} {
		t.Run(tc.name, func(t *testing.T) {
			clearSetupEnv(t)
			app := bareApp(WithConfig(AppConfig{TrustedProxies: tc.trusted}))
			app.WrapServer(func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					scheme := "http"
					if handler.IsHTTPS(r) {
						scheme = "https"
					}
					io.WriteString(w, scheme+" "+ratelimit.ClientIP(r))
				})
			})
			addr, _ := startOnRandomPort(t, app)
			_, body := doGetWithHeaders(t, "http://"+addr+"/", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "198.51.100.7"})
			wantEq(t, body, tc.want)
		})
	}
}
