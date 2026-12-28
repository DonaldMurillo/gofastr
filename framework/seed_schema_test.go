package framework

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func seedPostsTable(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
}
func seedNoDropCol(t *testing.T, db *sql.DB, reg *Registry) {
	t.Helper()
	for _, c := range migDiff(t, db, reg) {
		wantNotContains(t, c.SQL, "DROP COLUMN")
	}
}

func TestSchemaDiff_NewTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		reg := postsReg(migReqStr("title"), schema.Field{Name: "body", Type: schema.Text})
		changes := migDiff(t, db, reg)
		wantEq(t, len(changes), 1)
		wantContains(t, changes[0].SQL, "CREATE TABLE IF NOT EXISTS posts")
		n, err := ApplySchemaDiff(context.Background(), db, changes)
		mustf(t, err, "Apply")
		wantEq(t, n, 1)
		migDiffClean(t, db, reg)
	})
}

func TestSchemaDiff_AddColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedPostsTable(t, db)
		changes := migDiff(t, db, postsReg(migReqStr("title"), schema.Field{Name: "views", Type: schema.Int}, schema.Field{Name: "published", Type: schema.Bool, Default: false}))
		wantEq(t, len(changes), 2)
		for _, c := range changes {
			wantContains(t, c.SQL, "ALTER TABLE posts ADD COLUMN")
		}
		mustf(t, err2(ApplySchemaDiff(context.Background(), db, changes)), "apply")
		migExec(t, db, "INSERT INTO posts(id, title, views, published) VALUES ($1, $2, $3, $4)", "p1", "hi", 0, false)
	})
}

func TestSchemaDiff_AddRequiredColNoDefault(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedPostsTable(t, db)
		migExec(t, db, "INSERT INTO posts(id, title) VALUES ($1, $2)", "p1", "hi")
		changes := migDiff(t, db, postsReg(migReqStr("title"), migReqStr("slug")))
		wantEq(t, len(changes), 1)
		wantNotContains(t, changes[0].SQL, "NOT NULL")
		mustf(t, err2(ApplySchemaDiff(context.Background(), db, changes)), "apply against non-empty table")
	})
}

func TestSchemaDiff_DropColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		requireDropColumn(t, db, dialect)
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, legacy TEXT)`)
		changes := migDiff(t, db, postsReg(migReqStr("title")))
		wantEq(t, len(changes), 1)
		wantContains(t, changes[0].SQL, "DROP COLUMN legacy")
	})
}

func TestSchemaDiff_KeepsFrameworkManagedColumns(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, deleted_at TIMESTAMP, tenant_id TEXT, created_at TIMESTAMP, updated_at TIMESTAMP)`)
		seedNoDropCol(t, db, migReg("posts", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true, MultiTenant: true}, Fields: []schema.Field{migReqStr("title")}}.WithTimestamps(true)))
	})
}

func TestSchemaDiff_ApplyTransactional(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedPostsTable(t, db)
		changes := []SchemaChange{{Summary: "add views", SQL: "ALTER TABLE posts ADD COLUMN views INTEGER"}, {Summary: "bad", SQL: "ALTER TABLE posts ADD COLUMN AND syntax error"}}
		wantErr(t, err2(ApplySchemaDiff(context.Background(), db, changes)), "expected apply error")
		wantNoMapKey(t, liveColumns(t, db, "posts"), "views")
	})
}

// TestSchemaDiff_MixedCaseField_NoDropColumn asserts that a declared mixed-case field
// (e.g. Title) does not produce a DROP COLUMN on steady-state diff.
func TestSchemaDiff_MixedCaseField_NoDropColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, "Title" TEXT NOT NULL, author_id TEXT)`)
		seedNoDropCol(t, db, migReg("widgets", entity.EntityConfig{Fields: []schema.Field{migReqStr("Title"), migStr("author_id")}}.WithTimestamps(false)))
	})
}

// TestSchemaDiff_CreateTableIncludesIndicesAndAutoFKIndex asserts that when a new
// table is created by DiffSchema, declared indices and auto BelongsTo FK indices
// are emitted in the creation SQL.
func TestSchemaDiff_CreateTableIncludesIndicesAndAutoFKIndex(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		reg := regOf(t,
			entity.Define("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{migStr("name")}}.WithTimestamps(false)),
			entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), migStr("author_id")}, Indices: []entity.Index{{Name: "idx_posts_title", Columns: []string{"title"}}}, Relations: []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "users", ForeignKey: []string{"author_id"}}}}.WithTimestamps(false)),
		)
		var postsSQL string
		for _, c := range migDiff(t, db, reg) {
			if strings.Contains(c.Summary, "posts") {
				postsSQL = c.SQL
				break
			}
		}
		oaHasAll(t, postsSQL, "idx_posts_title", "idx_posts_author_id")
	})
}

func seedTenantCfg(tenantField string) EntityConfig {
	return EntityConfig{Table: "posts", Scope: &ScopeConfig{MultiTenant: true, TenantField: tenantField}, Fields: []schema.Field{migStr("title")}}.WithTimestamps(false)
}

// TestVersionConflict_TenantColumnDiverges: divergent tenant columns across
// versions of one entity must fail registration exactly like a MultiTenant
// mismatch does.
func TestVersionConflict_TenantColumnDiverges(t *testing.T) {
	for _, tc := range []struct{ name, v1, v2 string }{{"default vs custom", "", "account_id"}, {"custom vs custom", "account_id", "org_id"}} {
		t.Run(tc.name, func(t *testing.T) {
			msg, panicked := registerTwoVersions(t, seedTenantCfg(tc.v1), seedTenantCfg(tc.v2))
			wantTruef(t, panicked, "SECURITY: [multiversion] divergent tenant columns (%q vs %q) did not panic", tc.v1, tc.v2)
			wantContains(t, msg, "tenant")
		})
	}
}

// TestVersionsSameTenantColumnAccepted: an explicit TenantField "tenant_id"
// and the implicit default are the SAME resolved column, so registering both
// must stay clean — the guard compares the resolved column, not the raw
// string, and must not over-block the ordinary case.
func TestVersionsSameTenantColumnAccepted(t *testing.T) {
	_, panicked := registerTwoVersions(t, seedTenantCfg(""), seedTenantCfg("tenant_id"))
	wantFalse(t, panicked, "SECURITY: [multiversion] two versions agreeing on tenant_id were rejected")
}

// TestWithSeedNilIsNoOp pins that a nil seed hook is silently ignored rather
// than appended: a caller that conditionally passes a nil (e.g.
// app.WithSeed(maybeHook())) must not end up with a nil entry that panics when
// runSeedHooks fires the chain.
func TestWithSeedNilIsNoOp(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	before := len(app.seedHooks)
	wantTrue(t, app.WithSeed(nil) == app, "WithSeed did not return the App for chaining")
	wantEq(t, len(app.seedHooks), before)
}

// TestSeedHookErrorAbortsChain pins that a WithSeed func returning a non-nil
// error stops the chain and surfaces that error, so a failing app-level seed
// fails boot loudly instead of running later hooks against partial data.
func TestSeedHookErrorAbortsChain(t *testing.T) {
	app, boom, ranFirst, ranSecond := NewApp(WithoutDefaultMiddleware()), errors.New("seed boom"), false, false
	app.WithSeed(func(context.Context) error { ranFirst = true; return boom })
	app.WithSeed(func(context.Context) error { ranSecond = true; return nil })
	err := app.runSeedHooks()
	wantTrue(t, ranFirst, "first seed hook did not run")
	wantFalse(t, ranSecond, "second seed hook ran after the first failed — the chain must abort")
	wantErrIs(t, err, boom)
}

func seedExpectRuns(t *testing.T, app *App, label string) {
	t.Helper()
	ran := false
	app.WithSeed(func(context.Context) error { ran = true; return nil })
	mustf(t, app.runSeedHooksSerialized(), "%s", label)
	checkTruef(t, ran, "seed hook did not run (%s)", label)
}

// TestRunSeedHooksSerialized_PostgresBranches covers both Postgres branches of
// App.WithSeed serialization: a MaxOpenConns(1) pool skips the advisory lock
// (with a WARN) and runs the hook unlocked; a multi-connection pool takes the
// lock and runs it. Skips without a Postgres/Docker test backend.
func TestRunSeedHooksSerialized_PostgresBranches(t *testing.T) {
	t.Run("pool1_warns_and_runs", func(t *testing.T) { seedExpectRuns(t, NewApp(WithDB(pgtest.DB(t))), "serialized (pool=1)") })
	t.Run("multiconn_locks_and_runs", func(t *testing.T) {
		db := pgtest.DB(t)
		db.SetMaxOpenConns(4)
		seedExpectRuns(t, NewApp(WithDB(db)), "serialized (multi-conn)")
	})
}

// TestWithSeed_RunsAfterMigrate asserts that a func registered via
// App.WithSeed runs AFTER auto-migration, so it can INSERT into a table
// that Start() just created, the "no such table" footgun.
func TestWithSeed_RunsAfterMigrate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app, ran := NewApp(WithDB(db), WithoutDefaultMiddleware()), false
	app.Entity("widgets", entity.EntityConfig{Table: "widgets", Fields: []schema.Field{migReqStr("name")}}.WithTimestamps(false))
	app.WithSeed(func(ctx context.Context) error {
		ran = true
		return err2(db.ExecContext(ctx, "INSERT INTO widgets (id, name) VALUES ('w1', 'gear')"))
	})
	mustf(t, seedStartPhases(app), "start phases")
	wantTrue(t, ran, "WithSeed func did not run")
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM widgets"), 1)
}

func seedStartPhases(a *App) error {
	a.ensureLifecycleContext()
	if a.DB != nil {
		if err := AutoMigrate(a.DB, a.Registry); err != nil {
			return err
		}
	}
	for _, fn := range []func() error{a.runSeedHooks, a.InitPlugins, a.runStartHooks} {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

// TestRunSeedHooksSerialized_SQLiteUnlocked covers the non-Postgres branch of
// runSeedHooksSerialized: with a SQLite (or nil) DB there is no advisory lock,
// so the hooks run unlocked. Fast (no container).
func TestRunSeedHooksSerialized_SQLiteUnlocked(t *testing.T) {
	seedExpectRuns(t, NewApp(WithDB(sqltest.OpenMemory(t))), "serialized (sqlite)")
}

// A transiently failing dialect probe must abort the WithSeed hook path, not
// silently take the unlocked non-Postgres branch, the same fail-closed
// invariant AutoMigrate and RunSeeds hold. Two Postgres replicas whose probe
// hiccuped would otherwise run non-serialized seed hooks.
func TestSeedHooksAbortWhenDialectUnknown(t *testing.T) {
	db, m, err := sqlmock.New()
	must(t, err)
	defer db.Close()
	for range 3 {
		m.ExpectQuery("SELECT version").WillReturnError(seedErrTimeout{})
	}
	app, ran := NewApp(WithoutDefaultMiddleware(), WithDB(db)), false
	app.WithSeed(func(context.Context) error { ran = true; return nil })
	wantErrContains(t, app.runSeedHooksSerialized(), "dialect")
	checkFalse(t, ran, "seed hook ran despite the dialect being unknown")
}

type seedErrTimeout struct{}

func (seedErrTimeout) Error() string { return "i/o timeout" }

// A Postgres pool pinned to one connection cannot hold the seed advisory
// lock without deadlocking the hooks' own queries, so the hooks run
// unlocked with a loud warning rather than hanging the boot.
func TestSeedHooksWarnOnSingleConnPostgres(t *testing.T) {
	db, m, err := sqlmock.New()
	must(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for range 4 {
		m.ExpectQuery("SELECT version").WillReturnRows(m.NewRows([]string{"v"}).AddRow("PostgreSQL 16.2"))
	}
	seedExpectRuns(t, NewApp(WithoutDefaultMiddleware(), WithDB(db)), "single-conn Postgres")
}

// No database at all: the hooks still run (single process, nothing to
// serialize against).
func TestSeedHooksRunWithoutDB(t *testing.T) {
	seedExpectRuns(t, NewApp(WithoutDefaultMiddleware()), "no-DB")
}

//go:embed testdata/seed_widgets.json
var seedFixtures embed.FS

func seedMigratedDB(t *testing.T, ents ...*entity.Entity) (*sql.DB, entity.Registry) {
	t.Helper()
	db, reg := sqltest.OpenMemory(t), regOf(t, ents...)
	must(t, migrate.AutoMigrate(db, reg))
	return db, reg
}
func seedDebugCtx(buf *bytes.Buffer) context.Context {
	return migrate.WithSeedLogger(context.Background(), slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

// TestRunSeeds_FiresOnceAndShortCircuits exercises the core contract: the
// Seed callback runs exactly once across multiple RunSeeds calls because the
// _gofastr_seeded ledger records its name on success.
func TestRunSeeds_FiresOnceAndShortCircuits(t *testing.T) {
	calls := 0
	db, reg := seedMigratedDB(t, entity.Define("seeded_things", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed: func(ctx context.Context, db *sql.DB) error {
			calls++
			return err2(db.ExecContext(ctx, "INSERT INTO seeded_things (id, name) VALUES ('1', 'ok')"))
		},
	}))
	for i := range 3 {
		mustf(t, migrate.RunSeeds(context.Background(), db, reg), "run %d", i)
	}
	checkEq(t, calls, 1, "Seed calls")
	checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM _gofastr_seeded WHERE entity_name='seeded_things'"), 1, "ledger rows")
}

// TestRunSeeds_ErrorAbortsAndLeavesLedgerEmpty: if Seed returns an error,
// the ledger row must NOT be inserted, so the next RunSeeds call retries.
func TestRunSeeds_ErrorAbortsAndLeavesLedgerEmpty(t *testing.T) {
	attempts := 0
	db, reg := seedMigratedDB(t, entity.Define("retry_things", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed: func(context.Context, *sql.DB) error {
			attempts++
			if attempts < 2 {
				return context.Canceled
			}
			return nil
		},
	}))
	wantErr(t, migrate.RunSeeds(context.Background(), db, reg), "expected first RunSeeds to fail")
	var ledgered int
	_ = db.QueryRow("SELECT COUNT(*) FROM _gofastr_seeded WHERE entity_name='retry_things'").Scan(&ledgered)
	checkEq(t, ledgered, 0, "ledger rows after failed seed")
	mustf(t, migrate.RunSeeds(context.Background(), db, reg), "retry")
	checkEq(t, attempts, 2, "attempts")
}

// TestRunSeeds_SeedDataFromContext exercises the SeedFS/SeedPath flow end-to-end:
// the embedded JSON is reachable inside the Seed callback via
// entity.SeedDataFromContext.
func TestRunSeeds_SeedDataFromContext(t *testing.T) {
	db, reg := seedMigratedDB(t, entity.Define("widgets_seedfs", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("label")}, SeedFS: seedFixtures, SeedPath: "testdata/seed_widgets.json",
		Seed: func(ctx context.Context, db *sql.DB) error {
			raw, err := entity.SeedDataFromContext(ctx)
			if err != nil {
				return err
			}
			var rows []struct{ ID, Label string }
			if err := json.Unmarshal(raw, &rows); err != nil {
				return err
			}
			for _, r := range rows {
				if _, err := db.ExecContext(ctx, "INSERT INTO widgets_seedfs (id, label) VALUES (?, ?)", r.ID, r.Label); err != nil {
					return err
				}
			}
			return nil
		},
	}))
	mustf(t, migrate.RunSeeds(context.Background(), db, reg), "run seeds")
	checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM widgets_seedfs"), 2)
}

// TestRunSeeds_NoSeedNoOp verifies that registries with no Seed-bearing
// entities don't even create the ledger table, the framework stays out
// of the way when seeding is unused.
func TestRunSeeds_NoSeedNoOp(t *testing.T) {
	db, reg := seedMigratedDB(t, entity.Define("plain_things", entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}}))
	must(t, migrate.RunSeeds(context.Background(), db, reg))
	checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='_gofastr_seeded'"), 0)
}

// TestRegisterEntities_SortsByName pins that bulk registration iterates
// the map in alphabetical-by-name order. Order matters because Entity()
// has order-sensitive side effects (router registration, MCP tool list,
// OpenAPI tag emission); random map iteration would mean non-deterministic
// /openapi.json bytes across restarts (breaking ETag caching) and
// non-deterministic MCP tools/list responses.
func TestRegisterEntities_SortsByName(t *testing.T) {
	app, cfg := NewApp(WithDB(sqltest.OpenMemory(t))), entity.EntityConfig{Fields: []schema.Field{migReqStr("n")}}
	app.RegisterEntities(map[string]entity.EntityConfig{"foxtrot": cfg, "alpha": cfg, "echo": cfg, "bravo": cfg})
	var seen []string
	for _, r := range app.router.Routes() {
		if r.Method == "GET" && slices.Contains([]string{"/alpha", "/bravo", "/echo", "/foxtrot"}, r.Pattern) {
			seen = append(seen, r.Pattern[1:])
		}
	}
	want := []string{"alpha", "bravo", "echo", "foxtrot"}
	checkTruef(t, slices.Equal(seen, want), "RegisterEntities order:\n  got  %v\n  want %v", seen, want)
}

// TestRegisterEntities pins the bulk-registration sugar: each map entry
// should land in the registry, with the same auto-CRUD/MCP side effects
// as individual Entity() calls.
func TestRegisterEntities(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)))
	app.RegisterEntities(map[string]entity.EntityConfig{"alpha": {Fields: []schema.Field{migReqStr("name")}}, "beta": {Fields: []schema.Field{migReqStr("label")}}, "gamma": {Fields: []schema.Field{migReqStr("code")}}})
	for _, name := range []string{"alpha", "beta", "gamma"} {
		wantNoErrf(t, err2(app.Registry.Get(name)), "entity %q not registered", name)
	}
}

// TestAppStart_CancelsAppCtxOnStartHookFailure pins the cleanup
// contract on Start failure: a startHook that returns an error must
// cause the app's lifecycle context to be cancelled, so any goroutine a
// previous startHook spawned (cron workers, queue consumers, SSE
// pumps) tears down instead of leaking past Start returning.
func TestAppStart_CancelsAppCtxOnStartHookFailure(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)))
	var seenCtx context.Context
	app.OnStart(func(ctx context.Context) error { seenCtx = ctx; return nil })
	app.OnStart(func(context.Context) error { return errors.New("boom from start hook") })
	wantErr(t, app.Start(":0"), "expected Start to return an error from the second OnStart hook")
	wantFalse(t, seenCtx == nil, "first OnStart never observed appCtx")
	wantFalse(t, seenCtx.Err() == nil, "appCtx not cancelled after Start failure")
}

// TestEntity_PanicsWhenSeedFSWithoutSeedPath pins the registration-time
// validation contract: SeedFS without SeedPath is a misconfiguration
// that would silently record the entity as seeded with empty data. The
// framework refuses to register the entity in that shape.
func TestEntity_PanicsWhenSeedFSWithoutSeedPath(t *testing.T) {
	r := mustPanic(t, func() {
		NewApp(WithDB(sqltest.OpenMemory(t))).Entity("bad_seed", entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}, Seed: func(context.Context, *sql.DB) error { return nil }, SeedFS: seedFixtures})
	})
	msg, _ := r.(string)
	oaHasAll(t, msg, "SeedFS", "SeedPath")
}

// TestRunSeeds_LogsLifecycle pins observability: RunSeeds must emit a
// log line per seed start + completion so operators can debug a slow or
// hung seed. The log line should carry the entity name.
func TestRunSeeds_LogsLifecycle(t *testing.T) {
	db, reg := seedMigratedDB(t, entity.Define("observable", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed: func(ctx context.Context, db *sql.DB) error {
			return err2(db.ExecContext(ctx, "INSERT INTO observable (id, name) VALUES ('1', 'x')"))
		},
	}))
	var logBuf bytes.Buffer
	must(t, migrate.RunSeeds(seedDebugCtx(&logBuf), db, reg))
	oaHasAll(t, logBuf.String(), "observable", "seed")
}

// TestRunSeeds_RespectsContextCancellation pins that a context cancel
// during a hung Seed actually unblocks RunSeeds. Without this, App.Start
// can hang forever on a misbehaving Seed (e.g. blocking HTTP fetch).
func TestRunSeeds_RespectsContextCancellation(t *testing.T) {
	db, reg := seedMigratedDB(t, entity.Define("hang_seed", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed:   func(ctx context.Context, _ *sql.DB) error { <-ctx.Done(); return ctx.Err() },
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- migrate.RunSeeds(ctx, db, reg) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		wantErr(t, err, "expected RunSeeds to return error after context cancel")
	case <-time.After(2 * time.Second):
		t.Fatal("RunSeeds did not return after context cancel — leaked goroutine / hung Seed")
	}
}

// TestRunSeeds_UsesBatchLedgerRead pins the perf contract that
// RunSeeds reads the ledger ONCE, not per entity. With 50 entities and
// network DB latency, the per-entity read was an N+1 hotspot.
func TestRunSeeds_UsesBatchLedgerRead(t *testing.T) {
	ents := make([]*entity.Entity, 5)
	for i := range 5 {
		ents[i] = entity.Define("batched_"+string(rune('a'+i)), entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}, Seed: func(context.Context, *sql.DB) error { return nil }})
	}
	db, reg := seedMigratedDB(t, ents...)
	must(t, migrate.RunSeeds(context.Background(), db, reg))
	var logBuf bytes.Buffer
	must(t, migrate.RunSeeds(seedDebugCtx(&logBuf), db, reg))
	checkEq(t, strings.Count(logBuf.String(), "ledger read"), 1, "batch ledger read count")
}

func seedShutdownSoon(app *App) {
	sdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = app.Shutdown(sdCtx)
}
func seedAwaitStart(t *testing.T, startErr <-chan error, timeout time.Duration, errLabel, timeoutMsg string) {
	t.Helper()
	select {
	case err := <-startErr:
		mustf(t, err, "%s", errLabel)
	case <-time.After(timeout):
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		t.Fatal(timeoutMsg)
	}
}
func seedStartAndAwait(t *testing.T, app *App, timeout time.Duration, errLabel, timeoutMsg string) {
	t.Helper()
	startErr := make(chan error, 1)
	go func() { startErr <- app.Start(":0") }()
	seedAwaitStart(t, startErr, timeout, errLabel, timeoutMsg)
}

// TestAppStart_WiresRunSeeds pins the framework App.Start contract: the
// Start path must invoke migrate.RunSeeds after AutoMigrate so apps that
// declare EntityConfig.Seed actually seed at startup. Regression risk if
// the call site in app.go gets moved or deleted.
func TestAppStart_WiresRunSeeds(t *testing.T) {
	// A FILE, not ":memory:", because App.Start is live in a goroutine and pooled ":memory:" conns don't share state.
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Skip("sqlite3 driver not available")
	}
	t.Cleanup(func() { db.Close() })
	app, seedCalled := NewApp(WithDB(db)), false
	app.Entity("startup_seeded", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed: func(ctx context.Context, db *sql.DB) error {
			seedCalled = true
			return err2(db.ExecContext(ctx, "INSERT INTO startup_seeded (id, name) VALUES ('1','startup')"))
		},
	})
	startErr := make(chan error, 1)
	go func() { startErr <- app.Start(":0") }()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var rows int
		if err := db.QueryRow("SELECT COUNT(*) FROM startup_seeded").Scan(&rows); err == nil && rows == 1 {
			break
		}
	}
	seedShutdownSoon(app)
	seedAwaitStart(t, startErr, 30*time.Second, "App.Start", "App.Start did not return within 30s of Shutdown")
	wantTrue(t, seedCalled, "App.Start did not invoke EntityConfig.Seed")
	checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM startup_seeded WHERE id='1'"), 1)
}

// A Shutdown that lands in the window between the last pre-listen start
// phase and the server adoption used to be swallowed: Shutdown found no
// server to stop, drained the batteries, and returned — then Start
// adopted the listener and served forever with nobody left to stop it
// (caught as a 30s race-job hang in TestAppStart_WiresRunSeeds, where
// the test's Shutdown raced Start's post-seed phases). The OnStart hook
// pins Shutdown inside that window deterministically; Start must notice
// the cancelled lifecycle context at adoption and return instead of
// serving.
func TestShutdownDuringStartupStopsStart(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)))
	app.OnStart(func(context.Context) error { seedShutdownSoon(app); return nil })
	seedStartAndAwait(t, app, 15*time.Second, "App.Start after mid-startup Shutdown", "Start kept serving after a mid-startup Shutdown")
}

// The sibling of TestShutdownDuringStartupStopsStart, one phase earlier:
// a Shutdown DURING a pre-listen phase cancels the lifecycle context,
// and the phase then fails with context.Canceled (here the seed ledger
// write, exactly CI's "record ledger: context canceled"). That is a
// graceful stop, not a failure — Start must return nil, the way it does
// for a shutdown at any later point. The seed pins the interleaving by
// shutting the app down between its own row insert and the ledger write
// that follows every seed.
func TestShutdownDuringSeedIsGraceful(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)))
	app.Entity("seed_shutdown_race", entity.EntityConfig{
		Fields: []schema.Field{migReqStr("name")},
		Seed: func(ctx context.Context, db *sql.DB) error {
			if _, err := db.ExecContext(ctx, "INSERT INTO seed_shutdown_race (id, name) VALUES ('1','x')"); err != nil {
				return err
			}
			seedShutdownSoon(app)
			return nil
		},
	})
	seedStartAndAwait(t, app, 15*time.Second, "Start after a mid-seed Shutdown must be a graceful nil, got", "Start did not return after a mid-seed Shutdown")
}
