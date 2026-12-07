package framework

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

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

func TestDeployShapeUndeclaredChecksNothing(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", "")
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
	t.Setenv("GOFASTR_REPLICAS", "3")
	t.Setenv("GOFASTR_DISK", "Ephemeral")
	t.Setenv("GOFASTR_SCALE_TO_ZERO", "true")
	got := NewApp(WithoutDefaultMiddleware()).DeployShape()
	want := DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true}
	if got != want {
		t.Fatalf("shape %+v, want %+v", got, want)
	}
	opt := DeployShape{Replicas: 1, Disk: DiskPersistent}
	if got := NewApp(WithoutDefaultMiddleware(), WithDeployShape(opt)).DeployShape(); got != opt {
		t.Fatalf("WithDeployShape did not override the env: %+v", got)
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

func TestDeployShapeReplicasNeedASecret(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "")
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 2}))
	err := app.checkDeployShape(context.Background())
	if err == nil || !strings.Contains(err.Error(), "GOFASTR_SECRET") {
		t.Fatalf("replicas without a secret: %v", err)
	}
	with := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	if err := with.checkDeployShape(context.Background()); err != nil {
		t.Fatalf("replicas with a secret: %v", err)
	}
}

func TestDeployShapeWarnsWithoutFanout(t *testing.T) {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	if err := app.checkDeployShape(context.Background()); err != nil {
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
	if err := app.checkDeployShape(context.Background()); err == nil || !strings.Contains(err.Error(), "each job runs 2 times") {
		t.Fatalf("cron on 2 replicas without a lease: %v", err)
	}

	leased := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape)
	s := cron.NewScheduler()
	s.WithLeaderElection(heldLease{})
	leased.AddCron(s)
	if err := leased.checkDeployShape(context.Background()); err != nil {
		t.Fatalf("cron with a lease: %v", err)
	}

	served := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), shape, WithRole(RoleServe))
	served.AddCron(cron.NewScheduler())
	if err := served.checkDeployShape(context.Background()); err != nil {
		t.Fatalf("cron on serve replicas, which do not run it: %v", err)
	}

	logs.Reset()
	asleep := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	asleep.AddCron(cron.NewScheduler())
	if err := asleep.checkDeployShape(context.Background()); err != nil {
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
	err := app.checkDeployShape(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the battery refuses 1 replica.") {
		t.Fatalf("battery finding: %v", err)
	}
	if !strings.Contains(logs.String(), "the plugin warns.") {
		t.Fatalf("plugin finding not logged:\n%s", logs.String())
	}
}
