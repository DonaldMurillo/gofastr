package framework

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

const shapeTestSecret = "0123456789abcdef0123456789abcdef"

// shapeMigrate boots app through Main's migrate command, which runs the
// deploy shape check without binding a port, and returns the exit code
// and stderr.
func shapeMigrate(t *testing.T, app *App) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr)
	return code, stderr.String()
}

func shapeApp(t *testing.T, db *sql.DB, logs *bytes.Buffer, opts ...AppOption) *App {
	t.Helper()
	base := []AppOption{WithoutDefaultMiddleware(), WithLogger(slog.New(slog.NewTextHandler(logs, nil)))}
	if db != nil {
		base = append(base, WithDB(db))
	}
	app := NewApp(append(base, opts...)...)
	app.Entity("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	return app
}

func sqliteFileDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "shape.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func clearShapeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GOFASTR_REPLICAS", "GOFASTR_DISK", "GOFASTR_SCALE_TO_ZERO"} {
		t.Setenv(k, "")
	}
}

func TestDeployShapeUndeclaredChecksNothing(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	db := sqliteFileDB(t)
	app := shapeApp(t, db, &logs)
	if code, stderr := shapeMigrate(t, app); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if strings.Contains(logs.String(), "deploy shape") {
		t.Fatalf("an undeclared shape was checked:\n%s", logs.String())
	}
}

func TestDeployShapeFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", " 3 ")
	t.Setenv("GOFASTR_DISK", "Ephemeral\n")
	t.Setenv("GOFASTR_SCALE_TO_ZERO", "true")
	got := NewApp(WithoutDefaultMiddleware()).DeployShape()
	want := DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true}
	if got != want {
		t.Fatalf("shape %+v, want %+v", got, want)
	}
	opt := DeployShape{Replicas: 1, Disk: DiskPersistent}
	want = DeployShape{Replicas: 1, Disk: DiskPersistent, ScaleToZero: true}
	if got := NewApp(WithoutDefaultMiddleware(), WithDeployShape(opt)).DeployShape(); got != want {
		t.Fatalf("WithDeployShape fields did not override the env: %+v", got)
	}
	want = DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true}
	if got := NewApp(WithoutDefaultMiddleware(), WithDeployShape(DeployShape{})).DeployShape(); got != want {
		t.Fatalf("an empty WithDeployShape dropped the env: %+v", got)
	}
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
			opts := []AppOption{WithoutDefaultMiddleware(), WithDB(openTestDB(t, DialectSQLite))}
			if o := set(t); o != nil {
				opts = append(opts, o)
			}
			app := NewApp(opts...)
			code, stderr := shapeMigrate(t, app)
			if code != 1 || !strings.Contains(stderr, "framework: invalid") && !strings.Contains(stderr, "framework: deploy shape") {
				t.Fatalf("the boot accepted the bad deploy shape: exit %d, stderr %q", code, stderr)
			}
		})
	}
}

func TestDeployShapeRefusesSQLiteOnReplicasBeforeMigrating(t *testing.T) {
	for name, db := range map[string]*sql.DB{"file": sqliteFileDB(t), "memory": openTestDB(t, DialectSQLite)} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			app := shapeApp(t, db, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
			code, stderr := shapeMigrate(t, app)
			if code != 1 || !strings.Contains(stderr, "2 replicas cannot share") {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			if migratedTable(t, db, "posts") {
				t.Fatal("the shape check ran after auto-migrate")
			}
		})
	}
}

func TestDeployShapeRefusesSQLiteOnEphemeralDisk(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, sqliteFileDB(t), &logs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	code, stderr := shapeMigrate(t, app)
	if code != 1 || !strings.Contains(stderr, "lost on every redeploy") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestDeployShapeAllowsSQLiteOnOnePersistentReplica(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, sqliteFileDB(t), &logs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	if code, stderr := shapeMigrate(t, app); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(logs.String(), "deploy shape checked") {
		t.Fatalf("the declared shape was not checked:\n%s", logs.String())
	}
}

type shapeSessionHost struct{}

func (shapeSessionHost) Mount(*router.Router) {}
func (shapeSessionHost) SetSessionKey([]byte) {}

func TestDeployShapeReplicasNeedASecret(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "")
	var logs bytes.Buffer
	shape := WithDeployShape(DeployShape{Replicas: 2})
	app := shapeApp(t, nil, &logs, shape)
	app.Mount(shapeSessionHost{})
	err := app.checkDeployShape(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "GOFASTR_SECRET") {
		t.Fatalf("a session host on replicas without a secret: %v", err)
	}
	with := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape)
	with.Mount(shapeSessionHost{})
	if err := with.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("replicas with a secret: %v", err)
	}
	api := shapeApp(t, nil, &logs, shape)
	if err := api.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("an app that signs nothing with the secret was refused: %v", err)
	}
	worker := shapeApp(t, nil, &logs, shape, WithRole(RoleWorker))
	worker.Mount(shapeSessionHost{})
	if err := worker.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("worker replicas, which serve no UI sessions, were refused: %v", err)
	}
}

func TestDeployShapeWarnsWithoutFanout(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "reach only the browsers connected to the replica") {
		t.Fatalf("no fanout warning:\n%s", logs.String())
	}
}

type heldLease struct{}

func (heldLease) Acquire(context.Context) (bool, func(), error) { return true, func() {}, nil }

func TestDeployShapeCron(t *testing.T) {
	shape := WithDeployShape(DeployShape{Replicas: 2})
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape)
	app.AddCron(cron.NewScheduler())
	if err := app.checkDeployShape(context.Background(), true); err == nil || !strings.Contains(err.Error(), "each job runs 2 times") {
		t.Fatalf("cron on 2 replicas without a lease: %v", err)
	}

	leased := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape)
	s := cron.NewScheduler()
	s.WithLeaderElection(heldLease{})
	leased.AddCron(s)
	if err := leased.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("cron with a lease: %v", err)
	}

	served := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape, WithRole(RoleServe))
	served.AddCron(cron.NewScheduler())
	if err := served.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("cron on serve replicas, which do not run it: %v", err)
	}

	logs.Reset()
	asleep := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	asleep.AddCron(cron.NewScheduler())
	if err := asleep.checkDeployShape(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "Cron jobs do not fire while the host has the app stopped") {
		t.Fatalf("no scale-to-zero cron warning:\n%s", logs.String())
	}
}

type shapeRefusingBattery struct{}

func (shapeRefusingBattery) Name() string    { return "shape-refuser" }
func (shapeRefusingBattery) Init(*App) error { return nil }
func (shapeRefusingBattery) CheckDeployShape(s DeployShape) []DeployFinding {
	return []DeployFinding{{Refuse: true, Problem: "the battery refuses " + s.String() + ".", Fix: "Fix it."}}
}

type shapeWarningPlugin struct{}

func (shapeWarningPlugin) Name() string    { return "shape-warner" }
func (shapeWarningPlugin) Init(*App) error { return nil }
func (shapeWarningPlugin) CheckDeployShape(DeployShape) []DeployFinding {
	return []DeployFinding{{Problem: "the plugin warns.", Fix: "Look."}}
}

func TestDeployShapeAsksPluginsAndBatteries(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterPlugin(shapeWarningPlugin{})
	app.RegisterBattery(shapeRefusingBattery{})
	err := app.checkDeployShape(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "the battery refuses 1 replica.") {
		t.Fatalf("battery finding: %v", err)
	}
	if !strings.Contains(logs.String(), "the plugin warns.") {
		t.Fatalf("plugin finding not logged:\n%s", logs.String())
	}
}

type shapeCronPlugin struct{}

func (shapeCronPlugin) Name() string { return "shape-cron" }
func (shapeCronPlugin) Init(app *App) error {
	app.AddCron(cron.NewScheduler())
	return nil
}

func TestDeployShapeChecksWhatInitAdds(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, openTestDB(t, DialectPostgres), &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	app.RegisterPlugin(shapeCronPlugin{})
	code, stderr := shapeMigrate(t, app)
	if code != 1 || !strings.Contains(stderr, "each job runs 2 times") {
		t.Fatalf("a scheduler added in plugin Init was not checked: exit %d, stderr %q", code, stderr)
	}
}

type shapeLateCheckerPlugin struct{}

func (shapeLateCheckerPlugin) Name() string { return "shape-late" }
func (shapeLateCheckerPlugin) Init(app *App) error {
	app.AddDeployShapeChecker(shapeRefusingBattery{})
	return nil
}

func TestDeployShapeChecksAgainAfterInit(t *testing.T) {
	var logs bytes.Buffer
	db := sqliteFileDB(t)
	app := shapeApp(t, db, &logs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterPlugin(shapeLateCheckerPlugin{})
	code, stderr := shapeMigrate(t, app)
	if code != 1 || !strings.Contains(stderr, "the battery refuses") {
		t.Fatalf("a checker added in plugin Init was not asked: exit %d, stderr %q", code, stderr)
	}
}

type countingChecker struct{ calls *int }

func (c *countingChecker) Name() string    { return "counting" }
func (c *countingChecker) Init(*App) error { return nil }
func (c *countingChecker) CheckDeployShape(DeployShape) []DeployFinding {
	*c.calls++
	return []DeployFinding{{Problem: "the added checker warns.", Fix: "Look."}}
}

func TestDeployShapeAddedCheckerIsAskedOnce(t *testing.T) {
	var logs bytes.Buffer
	calls := 0
	c := &countingChecker{calls: &calls}
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(c)
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !strings.Contains(logs.String(), "the added checker warns.") {
		t.Fatalf("added checker: %d calls, logs:\n%s", calls, logs.String())
	}
	app.RegisterBattery(c)
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("a checker both added and registered was asked %d times in one pass", calls-1)
	}
}

type panickingChecker struct{}

func (panickingChecker) Name() string    { return "panicker" }
func (panickingChecker) Init(*App) error { return nil }
func (panickingChecker) CheckDeployShape(DeployShape) []DeployFinding {
	panic("boom")
}

func TestDeployShapeCheckerPanicFailsTheBoot(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterBattery(panickingChecker{})
	err := app.checkDeployShape(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "panickingChecker") {
		t.Fatalf("a panicking checker: %v", err)
	}
}

func TestDeployShapeWarnsInMemorySQLiteScaledToZero(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, openTestDB(t, DialectSQLite), &logs, WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "lost each time the host stops the idle app") {
		t.Fatalf("no in-memory SQLite warning:\n%s", logs.String())
	}
}

func TestDeployShapeAllowsInMemorySQLiteOnEphemeralDisk(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, openTestDB(t, DialectSQLite), &logs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("in-memory SQLite should not be refused on ephemeral disk (it never touches disk): %v", err)
	}

	// Attaching a file-backed SQLite database to an in-memory main database
	// must still refuse on ephemeral disk and keep the scale-to-zero warning.
	db := openTestDB(t, DialectSQLite)
	db.SetMaxOpenConns(1)
	attached := filepath.Join(t.TempDir(), "attached.db")
	if _, err := db.Exec(`ATTACH DATABASE ? AS aux`, attached); err != nil {
		t.Fatalf("ATTACH DATABASE: %v", err)
	}
	var attachedLogs bytes.Buffer
	appAttached := shapeApp(t, db, &attachedLogs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral, ScaleToZero: true}))
	err := appAttached.checkDeployShape(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "lost on every redeploy") {
		t.Fatalf("attached SQLite file on ephemeral disk = %v, want refusal", err)
	}
	if !strings.Contains(attachedLogs.String(), "lost each time the host stops the idle app") {
		t.Fatalf("in-memory main with attached file lost its scale-to-zero warning:\n%s", attachedLogs.String())
	}
}

// shapeStoreBattery refuses until its Init has run, as a battery whose
// store a plugin replaces in Init does.
type shapeStoreBattery struct{ ready *bool }

func (shapeStoreBattery) Name() string { return "shape-store" }
func (b shapeStoreBattery) Init(*App) error {
	*b.ready = true
	return nil
}
func (b shapeStoreBattery) CheckDeployShape(DeployShape) []DeployFinding {
	if *b.ready {
		return nil
	}
	return []DeployFinding{{Refuse: true, Problem: "the store is not set up yet.", Fix: "Wait for Init."}}
}

func TestDeployShapeEarlyPassChecksOnlyTheDatabase(t *testing.T) {
	var logs bytes.Buffer
	ready := false
	app := shapeApp(t, sqliteFileDB(t), &logs, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterBattery(shapeStoreBattery{ready: &ready})
	if code, stderr := shapeMigrate(t, app); code != 0 {
		t.Fatalf("the early pass judged a battery before its Init: exit %d, stderr %q", code, stderr)
	}
}

type sliceChecker struct{ v any }

func (sliceChecker) CheckDeployShape(DeployShape) []DeployFinding { return nil }

func TestDeployShapeCheckersWithUncomparableValues(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	checkers, err := app.deployShapeCheckers()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(checkers); got != 2 {
		t.Fatalf("%d checkers, want 2", got)
	}
}

func TestDeployShapeOptionHidesABadVariable(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", "two")
	t.Setenv("GOFASTR_DISK", "tmpfs")
	got, err := resolveDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}, true)
	if err != nil || got.Replicas != 1 || got.Disk != DiskPersistent {
		t.Fatalf("an option that sets both fields failed on their variables: %+v, %v", got, err)
	}
}
