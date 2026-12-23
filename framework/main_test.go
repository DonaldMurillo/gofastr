package framework

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// generateTestApp declares posts in Go only; *hooked is set when an
// OnStart or OnReady hook runs, which migrate generate must not do.
func generateTestApp(hooked *bool, opts ...AppOption) *App {
	app := NewApp(append([]AppOption{WithoutDefaultMiddleware()}, opts...)...)
	app.Entity("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	})
	app.OnStart(func(context.Context) error { *hooked = true; return nil })
	app.OnReady(func(string) { *hooked = true })
	return app
}

func sqlFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestMainMigrateGenerateFromOwnedGo(t *testing.T) {
	t.Chdir(t.TempDir())
	db := openTestDB(t, DialectSQLite)
	hooked, stopped := false, false
	app := generateTestApp(&hooked, WithDB(db))
	app.OnStop(func() error { stopped = true; return nil })
	var stdout, stderr bytes.Buffer
	exit := make(chan int, 1)
	go func() {
		exit <- runMain(app, []string{"/srv/shop", "migrate", "generate", "init"}, "127.0.0.1:0", &stdout, &stderr)
	}()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("migrate generate kept running: it served instead of exiting")
	}
	if hooked {
		t.Fatal("migrate generate ran an OnStart or OnReady hook")
	}
	if !stopped {
		t.Fatal("migrate generate exited without running the OnStop hooks")
	}
	files := sqlFiles(t, "migrations")
	if len(files) != 1 || !strings.HasSuffix(files[0], "_init.sql") {
		t.Fatalf("migration files %v, want one *_init.sql", files)
	}
	body, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(body), "posts") {
		t.Fatalf("migration %s: %v\n%s", files[0], err, body)
	}
	if _, err := os.Stat(filepath.Join("migrations", "schema.snapshot.json")); err != nil {
		t.Fatalf("no snapshot: %v", err)
	}
	if !strings.Contains(stdout.String(), "shop migrate generate: generated "+files[0]) {
		t.Fatalf("stdout %q", stdout.String())
	}
	if migratedTable(t, db, "posts") {
		t.Fatal("migrate generate changed the database")
	}
}

type schemaDeclaringPlugin struct{}

func (schemaDeclaringPlugin) Name() string { return "schema-declaring" }

func (schemaDeclaringPlugin) Init(app *App) error {
	app.Table(Table{
		Name: "plugin_audit",
		Columns: []Column{
			{Name: "id", Type: schema.UUID, PrimaryKey: true},
			{Name: "event", Type: schema.String, NotNull: true},
		},
	})
	return nil
}

func TestMainMigrateGenerateIncludesPluginSchema(t *testing.T) {
	dir := t.TempDir()
	hooked := false
	app := generateTestApp(&hooked)
	app.RegisterPlugin(schemaDeclaringPlugin{})
	var stdout, stderr bytes.Buffer
	argv := []string{"app", "migrate", "generate", "init", "--driver=sqlite", "--migrations=" + dir}
	if code := runMain(app, argv, "", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	files := sqlFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("migration files %v, want one", files)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "plugin_audit") {
		t.Fatalf("plugin-declared table missing from migration:\n%s", body)
	}
}

func TestMainMigrateGenerateWarnsOnDropsAndNoDown(t *testing.T) {
	dir := t.TempDir()
	makeApp := func(withExtras bool) *App {
		app := NewApp(WithoutDefaultMiddleware())
		fields := []schema.Field{{Name: "title", Type: schema.String}}
		if withExtras {
			fields = append(fields, schema.Field{Name: "slug", Type: schema.String, Unique: true})
			app.Entity("tags", entity.EntityConfig{
				Fields: []schema.Field{{Name: "label", Type: schema.String}},
			})
		}
		app.Entity("posts", entity.EntityConfig{Fields: fields})
		return app
	}

	var stdout, stderr bytes.Buffer
	argv1 := []string{"app", "migrate", "generate", "init", "--driver=sqlite", "--migrations=" + dir}
	if code := runMain(makeApp(true), argv1, "", &stdout, &stderr); code != 0 {
		t.Fatalf("v1 exit %d, stderr %q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("additive reversible v1 wrote to stderr: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	argv2 := []string{"app", "migrate", "generate", "trim", "--driver=sqlite", "--migrations=" + dir}
	if code := runMain(makeApp(false), argv2, "", &stdout, &stderr); code != 0 {
		t.Fatalf("v2 exit %d, stderr %q", code, stderr.String())
	}
	warn := stderr.String()
	for _, want := range []string{"DROP TABLE tags", "DROP COLUMN posts.slug", "no Down section"} {
		if !strings.Contains(warn, want) {
			t.Fatalf("stderr missing %q:\n%s", want, warn)
		}
	}
}

// signalOnInitPlugin sends a signal from its Init and stays in Init a
// while after the stop lands, with inInit set, so a teardown that runs
// under it is seen.
type signalOnInitPlugin struct {
	sigs   chan<- os.Signal
	inInit *atomic.Bool
}

func (signalOnInitPlugin) Name() string { return "signal-on-init" }

func (p signalOnInitPlugin) Init(app *App) error {
	p.inInit.Store(true)
	defer p.inInit.Store(false)
	p.sigs <- syscall.SIGTERM
	deadline := time.Now().Add(5 * time.Second)
	for !app.stopRequestedNow() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	return nil
}

func TestMainMigrateGenerateSignalStopsTheRun(t *testing.T) {
	t.Chdir(t.TempDir())
	sigs := make(chan os.Signal, 1)
	prev := migrateSignals
	migrateSignals = func() (<-chan os.Signal, func()) { return sigs, func() {} }
	t.Cleanup(func() { migrateSignals = prev })

	hooked := false
	var inInit, stopped, stopUnderInit atomic.Bool
	app := generateTestApp(&hooked, WithDB(openTestDB(t, DialectSQLite)))
	app.OnStop(func() error {
		stopped.Store(true)
		stopUnderInit.Store(inInit.Load())
		return nil
	})
	app.RegisterPlugin(signalOnInitPlugin{sigs: sigs, inInit: &inInit})
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate", "generate", "init"}, "127.0.0.1:0", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "stopped before the migration was written") {
		t.Fatalf("stderr %q", stderr.String())
	}
	if !stopped.Load() {
		t.Fatal("a signalled migrate generate skipped the OnStop hooks")
	}
	if stopUnderInit.Load() {
		t.Fatal("OnStop ran while a plugin's Init was still running")
	}
	if _, err := os.Stat("migrations"); err == nil {
		t.Fatal("migrate generate wrote a migration after the signal")
	}
}

func TestMainMigrateGenerateRefusesStoppedApp(t *testing.T) {
	t.Chdir(t.TempDir())
	hooked := false
	counter := &countingPlugin{name: "counting"}
	app := generateTestApp(&hooked, WithDB(openTestDB(t, DialectSQLite)))
	app.RegisterPlugin(counter)
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate", "generate", "init"}, "", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "stopped before the migration was written") {
		t.Fatalf("stderr %q", stderr.String())
	}
	if counter.count != 0 {
		t.Fatal("migrate generate initialized plugins on a stopped App")
	}
	if _, err := os.Stat("migrations"); err == nil {
		t.Fatal("migrate generate wrote a migration for a stopped App")
	}
}

func TestMainMigrateGenerateLeavesSignalsToHost(t *testing.T) {
	t.Chdir(t.TempDir())
	prev := migrateSignals
	migrateSignals = func() (<-chan os.Signal, func()) {
		t.Error("migrate generate listened for signals with DisableSignalHandling set")
		return make(chan os.Signal), func() {}
	}
	t.Cleanup(func() { migrateSignals = prev })

	hooked := false
	app := generateTestApp(&hooked)
	app.Config.DisableSignalHandling = true
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate", "generate", "init", "--driver=sqlite"}, "", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}

func TestMainMigrateGenerateOnStopErrorExitsOne(t *testing.T) {
	t.Chdir(t.TempDir())
	hooked := false
	app := generateTestApp(&hooked)
	app.OnStop(func() error { return errors.New("flush failed") })
	var stdout, stderr bytes.Buffer
	if code := runMain(app, []string{"app", "migrate", "generate", "init", "--driver=sqlite"}, "", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "flush failed") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestMainMigrateGenerateAcceptsPostgresql(t *testing.T) {
	dir := t.TempDir()
	hooked := false
	app := generateTestApp(&hooked)
	var stdout, stderr bytes.Buffer
	argv := []string{"app", "migrate", "generate", "init", "--driver= PostgreSQL ", "--migrations=" + dir}
	if code := runMain(app, argv, "", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if files := sqlFiles(t, dir); len(files) != 1 {
		t.Fatalf("migration files %v, want one", files)
	}
}

func TestMainMigrateGenerateUnchangedIsUpToDate(t *testing.T) {
	t.Chdir(t.TempDir())
	for i, want := range []string{"generated", "schema is up to date"} {
		hooked := false
		app := generateTestApp(&hooked)
		var stdout, stderr bytes.Buffer
		if code := runMain(app, []string{"app", "migrate", "generate", "init", "--driver=sqlite"}, "", &stdout, &stderr); code != 0 {
			t.Fatalf("run %d: exit %d, stderr %q", i, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("run %d: stdout %q, want %q", i, stdout.String(), want)
		}
	}
	if files := sqlFiles(t, "migrations"); len(files) != 1 {
		t.Fatalf("migration files %v, want one", files)
	}
}

func TestMainMigrateGenerateByHand(t *testing.T) {
	t.Chdir(t.TempDir())
	hooked := false
	run := func(args ...string) string {
		var stdout, stderr bytes.Buffer
		argv := append([]string{"app", "migrate", "generate", "init", "--driver=sqlite"}, args...)
		if code := runMain(generateTestApp(&hooked), argv, "", &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr.String())
		}
		return stdout.String()
	}
	if out := run("--by-hand=posts"); !strings.Contains(out, "made by hand: posts") {
		t.Fatalf("stdout %q", out)
	}
	if out := run(); !strings.Contains(out, "schema is up to date") {
		t.Fatalf("stdout %q", out)
	}
	if files := sqlFiles(t, "migrations"); len(files) != 0 {
		t.Fatalf("wrote %v for a table made by hand", files)
	}
}

func TestMainMigrateGenerateWithoutDB(t *testing.T) {
	t.Run("driver flag", func(t *testing.T) {
		dir := t.TempDir()
		hooked := false
		app := generateTestApp(&hooked)
		var stdout, stderr bytes.Buffer
		argv := []string{"app", "migrate", "generate", "init", "--driver=postgres", "--migrations=" + dir, "--group=billing"}
		if code := runMain(app, argv, "", &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr.String())
		}
		files := sqlFiles(t, dir)
		if len(files) != 1 {
			t.Fatalf("migration files %v, want one", files)
		}
		body, _ := os.ReadFile(files[0])
		if !strings.Contains(string(body), "-- +migrate Group billing") {
			t.Fatalf("migration lacks the group directive:\n%s", body)
		}
	})
	t.Run("no driver", func(t *testing.T) {
		dir := t.TempDir()
		hooked := false
		app := generateTestApp(&hooked)
		var stdout, stderr bytes.Buffer
		if code := runMain(app, []string{"app", "migrate", "generate", "init", "--migrations=" + dir}, "", &stdout, &stderr); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "--driver=sqlite|postgres") || !strings.Contains(stderr.String(), "WithDB") {
			t.Fatalf("stderr %q", stderr.String())
		}
		if files := sqlFiles(t, dir); len(files) != 0 {
			t.Fatalf("wrote %v without a dialect", files)
		}
	})
}

func TestMainFuncRefusesBadGenerateBeforeBuild(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"init", "extra"},
		{"init", "--verbose=1"},
		{"init", "--driver=mysql"},
		{"init", "--db=oracle"},
		{"init", "--driver"},
		{"init", "--migrations="},
		{"init", "--group=bad group"},
		{"init", "--by-hand"},
		{"init", "--dry-run"},
		{"init", "-"},
		{"init", "--"},
		{"init", "-----driver=sqlite"},
		{"init", "help"},
	} {
		var stdout, stderr bytes.Buffer
		built := false
		build := func() (*App, string, error) { built = true; return NewApp(WithoutDefaultMiddleware()), "", nil }
		argv := append([]string{"app", "migrate", "generate"}, args...)
		if code := runMainFunc(build, argv, &stdout, &stderr); code != 2 {
			t.Fatalf("%v: exit %d, want 2; stderr %q", args, code, stderr.String())
		}
		if built {
			t.Fatalf("%v: build ran for a malformed command", args)
		}
		if !strings.Contains(stderr.String(), "usage: app migrate [up]") {
			t.Fatalf("%v: stderr %q", args, stderr.String())
		}
	}
}

func TestMainFuncGenerateHelpSkipsBuild(t *testing.T) {
	for _, flag := range []string{"--help", "-h", "help"} {
		var stdout, stderr bytes.Buffer
		built := false
		build := func() (*App, string, error) { built = true; return nil, "", nil }
		if code := runMainFunc(build, []string{"app", "migrate", "generate", flag}, &stdout, &stderr); code != 0 {
			t.Fatalf("%s: exit %d, want 0", flag, code)
		}
		if built || !strings.Contains(stdout.String(), "migrate generate <name>") {
			t.Fatalf("%s: built %v, stdout %q", flag, built, stdout.String())
		}
	}
}
