package framework

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func registerWidgets(m *coremig.Migrator) {
	if err := m.Register(coremig.Migration{
		Version: 1,
		Name:    "create_widgets",
		Up:      `CREATE TABLE widgets (id TEXT PRIMARY KEY NOT NULL, name TEXT)`,
		Down:    `DROP TABLE widgets`,
	}); err != nil {
		panic(err)
	}
}

func migratedTable(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	_, err := db.Exec("SELECT 1 FROM " + table + " WHERE 1 = 0")
	return err == nil
}

// migrateTestApp sets *hooked when an OnStart or OnReady hook runs, which
// migrate must not do.
func migrateTestApp(db *sql.DB, hooked *bool) *App {
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(registerWidgets))
	app.Entity("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	})
	app.OnStart(func(context.Context) error { *hooked = true; return nil })
	app.OnReady(func(string) { *hooked = true })
	return app
}

func TestMainMigrateAppliesSchemaWithoutServing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ready := false
		app := migrateTestApp(db, &ready)
		stopped := false
		app.OnStop(func() error { stopped = true; return nil })
		var stdout, stderr bytes.Buffer
		exit := make(chan int, 1)
		go func() { exit <- runMain(app, []string{"/srv/shop", "migrate", "up"}, "127.0.0.1:0", &stdout, &stderr) }()
		select {
		case code := <-exit:
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
		case <-time.After(10 * time.Second):
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = app.Shutdown(ctx)
			t.Fatal("migrate kept running: it served instead of exiting")
		}
		if ready {
			t.Fatal("migrate ran an OnStart or OnReady hook")
		}
		if !stopped {
			t.Fatal("migrate exited without running the OnStop hooks")
		}
		if !migratedTable(t, db, "widgets") {
			t.Fatal("the versioned migration did not run")
		}
		if !migratedTable(t, db, "posts") {
			t.Fatal("auto-migrate did not run")
		}
		if !strings.Contains(stdout.String(), "shop migrate: schema is up to date") {
			t.Fatalf("stdout %q", stdout.String())
		}
	})
}

func TestMainMigrateRefusesUnknownArguments(t *testing.T) {
	for _, args := range [][]string{{"down"}, {"up", "1"}, {"status"}} {
		db := openTestDB(t, DialectSQLite)
		ready := false
		app := migrateTestApp(db, &ready)
		var stdout, stderr bytes.Buffer
		argv := append([]string{"app", "migrate"}, args...)
		if code := runMain(app, argv, "127.0.0.1:0", &stdout, &stderr); code != 2 {
			t.Fatalf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(stderr.String(), "usage: app migrate [up]") {
			t.Fatalf("%v: stderr %q", args, stderr.String())
		}
		if ready || migratedTable(t, db, "widgets") || migratedTable(t, db, "posts") {
			t.Fatalf("%v: a refused command touched the database or served", args)
		}
	}
}

func TestMainMigrateWithoutDatabaseFails(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "WithDB") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestMainMigrateFailureExitsOne(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		if err := m.Register(coremig.Migration{Version: 1, Name: "broken", Up: `CREATE TABLE`}); err != nil {
			panic(err)
		}
	}))
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "versioned migrations") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestStartAppliesVersionedMigrationsBeforeAutoMigrate(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	// The versioned migration creates posts with a column the entity does
	// not declare; auto-migrate then adds the entity's title column. Run
	// the other way round, the CREATE TABLE fails on the existing table.
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		if err := m.Register(coremig.Migration{
			Version: 1, Name: "create_posts",
			Up: `CREATE TABLE posts (id TEXT PRIMARY KEY NOT NULL, legacy TEXT)`,
		}); err != nil {
			panic(err)
		}
	}))
	app.Entity("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	})
	ready := make(chan struct{})
	app.OnReady(func(string) { close(ready) })
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("Start failed: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Start never became ready")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, err := db.Exec(`SELECT legacy, title FROM posts`); err != nil {
		t.Fatalf("posts lacks a column: %v", err)
	}
}

func TestWithMigrationsWithoutDatabaseFailsStart(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithMigrations(registerWidgets))
	err := app.Start("127.0.0.1:0")
	if err == nil || !strings.Contains(err.Error(), "WithDB") {
		t.Fatalf("Start = %v, want a refusal naming WithDB", err)
	}
}

func TestMainMigrateRegisterPanicExitsOne(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		panic("migration 3: duplicate version")
	}))
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "register function panicked") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestMainMigrateStoppedBeforeTheSchemaExitsOne(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	ready := false
	app := migrateTestApp(db, &ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "stopped before the schema was applied") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestMainMigrateHelpPrintsUsage(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	ready := false
	app := migrateTestApp(db, &ready)
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate", "--help"}, "127.0.0.1:0", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "usage: app migrate [up]") || migratedTable(t, db, "widgets") {
		t.Fatalf("stdout %q, or help touched the database", stdout.String())
	}
}

func TestMainRefusesMigrateAfterAnotherArgument(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hooked := false
	app := migrateTestApp(db, &hooked)
	var stdout, stderr bytes.Buffer
	exit := make(chan int, 1)
	go func() { exit <- runMain(app, []string{"app", "-v", "migrate"}, "127.0.0.1:0", &stdout, &stderr) }()
	select {
	case code := <-exit:
		if code != 2 {
			t.Fatalf("exit %d, want 2", code)
		}
	case <-time.After(10 * time.Second):
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		t.Fatal("the app served instead of refusing the command")
	}
	if !strings.Contains(stderr.String(), "migrate must be the first argument") {
		t.Fatalf("stderr %q", stderr.String())
	}
	if hooked || migratedTable(t, db, "widgets") || migratedTable(t, db, "posts") {
		t.Fatal("a refused command served or touched the database")
	}
}

func TestMainMigrateSignalStopsTheRun(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	prev := migrateSignals
	migrateSignals = func() (<-chan os.Signal, func()) { return sigs, func() {} }
	t.Cleanup(func() { migrateSignals = prev })

	db := openTestDB(t, DialectSQLite)
	var app *App
	app = NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		sigs <- syscall.SIGTERM
		deadline := time.Now().Add(5 * time.Second)
		for !app.stopRequestedNow() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		registerWidgets(m)
	}))
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "app migrate:") {
		t.Fatalf("stderr %q", stderr.String())
	}
	if migratedTable(t, db, "widgets") {
		t.Fatal("the migration ran after the signal")
	}
}

func TestMainMigrateStopsCatchingSignalsAfterTheFirst(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	released := make(chan struct{})
	prev := migrateSignals
	migrateSignals = func() (<-chan os.Signal, func()) { return sigs, func() { close(released) } }
	t.Cleanup(func() { migrateSignals = prev })

	db := openTestDB(t, DialectSQLite)
	freed := false
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(func(m *coremig.Migrator) {
		sigs <- syscall.SIGTERM
		select {
		case <-released:
			freed = true
		case <-time.After(5 * time.Second):
		}
		registerWidgets(m)
	}))
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q", code, stdout.String())
	}
	if !freed {
		t.Fatal("migrate kept catching signals while the run was still going, so a second Ctrl-C could not kill it")
	}
}

func TestMainMigrateLeavesSignalsToTheHost(t *testing.T) {
	prev := migrateSignals
	migrateSignals = func() (<-chan os.Signal, func()) {
		t.Error("migrate listened for signals with DisableSignalHandling set")
		return make(chan os.Signal), func() {}
	}
	t.Cleanup(func() { migrateSignals = prev })

	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithoutDefaultMiddleware(), WithDB(db), WithMigrations(registerWidgets))
	app.Config.DisableSignalHandling = true
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate"}, "127.0.0.1:0", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}
