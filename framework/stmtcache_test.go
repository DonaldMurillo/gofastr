package framework

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

func stmtCacheApp(t *testing.T, opts ...AppOption) (*App, *crud.CrudHandler) {
	t.Helper()
	pool := openTestDB(t, DialectSQLite)
	app := NewApp(append([]AppOption{WithDB(pool)}, opts...)...)
	app.Registry.Register(Define("notes", EntityConfig{
		Table:  "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	}))
	if err := AutoMigrate(pool, app.Registry); err != nil {
		t.Fatal(err)
	}
	ch, err := app.CrudHandler("notes")
	if err != nil {
		t.Fatal(err)
	}
	return app, ch
}

func TestStatementCacheIsOnByDefaultForSQLite(t *testing.T) {
	app, ch := stmtCacheApp(t)
	c := app.StatementCache()
	if app.stmtCache.cache == nil {
		t.Fatal("no statement cache on a SQLite App")
	}
	ctx := context.Background()
	row, err := ch.CreateOne(ctx, map[string]any{"title": "a"})
	if err != nil {
		t.Fatal(err)
	}
	id := row["id"].(string)
	before := c.Stats()
	for range 3 {
		if _, err := ch.GetOne(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	after := c.Stats()
	if after.Hits-before.Hits < 2 {
		t.Fatalf("CRUD reads did not reuse the statement: before %+v after %+v", before, after)
	}
}

func TestWithStatementCacheZeroTurnsItOff(t *testing.T) {
	app, ch := stmtCacheApp(t, WithStatementCache(0))
	if app.stmtCache.cache != nil {
		t.Fatal("WithStatementCache(0) still built a cache")
	}
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "a"}); err != nil {
		t.Fatal(err)
	}
}

func TestWithStatementCacheSetsTheBound(t *testing.T) {
	app, ch := stmtCacheApp(t, WithStatementCache(1))
	ctx := context.Background()
	row, err := ch.CreateOne(ctx, map[string]any{"title": "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ch.GetOne(ctx, row["id"].(string), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ch.ListAll(ctx, crud.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if n := app.StatementCache().Stats().Len; n != 1 {
		t.Fatalf("cache holds %d statements, want the bound of 1", n)
	}
}

func TestStatementCacheIsOffByDefaultForPostgres(t *testing.T) {
	// lib/pq opens lazily, so this needs no server.
	pool, err := sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if isSQLiteDriver(pool) {
		t.Fatal("lib/pq read as SQLite")
	}
	a := &App{DB: pool}
	a.attachStmtCache()
	if a.stmtCache.cache != nil {
		t.Fatal("a Postgres DB got a statement cache without asking")
	}
	b := &App{DB: pool, lc: newAppShell().lc}
	WithStatementCache(16)(b)
	b.attachStmtCache()
	if b.stmtCache.cache == nil {
		t.Fatal("WithStatementCache did not turn the cache on for Postgres")
	}
	b.stmtCache.cache.Close()
}

func TestStatementCacheClosesOnShutdown(t *testing.T) {
	app, ch := stmtCacheApp(t)
	ctx := context.Background()
	if _, err := ch.ListAll(ctx, crud.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if n := app.StatementCache().Stats().Len; n != 0 {
		t.Fatalf("%d statements survived Shutdown", n)
	}
}

// Two Apps on one pool keep their own caches: neither closes, fills or
// turns on the other's.
func TestAppsOnOnePoolKeepTheirOwnCaches(t *testing.T) {
	first, ch := stmtCacheApp(t)
	ctx := context.Background()
	off := NewApp(WithDB(first.DB), WithoutDefaultMiddleware(), WithStatementCache(0))
	off.Registry.Register(Define("notes", EntityConfig{
		Table:  "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	}))
	offCh, err := off.CrudHandler("notes")
	if err != nil {
		t.Fatal(err)
	}
	second := NewApp(WithDB(first.DB), WithoutDefaultMiddleware())
	if err := second.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := ch.ListAll(ctx, crud.ListOptions{Limit: 5}); err != nil {
			t.Fatal(err)
		}
	}
	if st := first.StatementCache().Stats(); st.Hits == 0 || st.Len == 0 {
		t.Fatalf("first App's cache stopped after another App on its pool shut down: %+v", st)
	}
	before := first.StatementCache().Stats()
	if _, err := offCh.ListAll(ctx, crud.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if first.StatementCache().Stats() != before || off.StatementCache().Stats() != (StatementCacheStats{}) {
		t.Fatal("an App built with WithStatementCache(0) ran through a cache")
	}
}

func TestAppMigrationResetsTheStatementCache(t *testing.T) {
	app, ch := stmtCacheApp(t)
	if _, err := ch.ListAll(context.Background(), crud.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	c := app.StatementCache()
	if c.Stats().Len == 0 {
		t.Fatal("nothing cached before the migration")
	}
	app.Registry.Register(Define("tags", EntityConfig{
		Table:  "tags",
		Fields: []schema.Field{{Name: "label", Type: schema.String}},
	}))
	app.appCtx = context.Background()
	if err := app.migrateAndSeed(); err != nil {
		t.Fatal(err)
	}
	if n := c.Stats().Len; n != 0 {
		t.Fatalf("%d statements survived the App's auto-migrate", n)
	}
}

// The test DB has one connection, so a statement first seen inside the
// transaction is prepared only after commit, and the next write reuses it.
func TestStatementCacheServesWritesInsideAppTransactions(t *testing.T) {
	app, ch := stmtCacheApp(t)
	ctx := context.Background()
	row, err := ch.CreateOne(ctx, map[string]any{"title": "a"})
	if err != nil {
		t.Fatal(err)
	}
	id := row["id"].(string)
	c := app.StatementCache()
	update := func(title string) {
		t.Helper()
		if err := app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			_, err := ch.UpdateOne(ctx, id, map[string]any{"title": title})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	update("b")
	before := c.Stats()
	update("c")
	after := c.Stats()
	if after.Hits-before.Hits < 1 || after.Prepares != before.Prepares {
		t.Fatalf("second update did not reuse the first one's statements: before %+v after %+v", before, after)
	}
	got, err := ch.GetOne(ctx, id, nil)
	if err != nil || got["title"] != "c" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestMetricsCarryStatementCacheCounters(t *testing.T) {
	app, ch := stmtCacheApp(t, WithMetrics())
	for range 2 {
		if _, err := ch.ListAll(context.Background(), crud.ListOptions{Limit: 5}); err != nil {
			t.Fatal(err)
		}
	}
	st := app.StatementCache().Stats()
	if st.Hits == 0 {
		t.Fatalf("no hits to report: %+v", st)
	}
	rec := httptest.NewRecorder()
	middleware.MetricsHandler(app.Metrics()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		fmt.Sprintf("# TYPE db_stmt_cache_hits_total counter\ndb_stmt_cache_hits_total %d\n", st.Hits),
		fmt.Sprintf("db_stmt_cache_misses_total %d\n", st.Misses),
		fmt.Sprintf("db_stmt_cache_prepares_total %d\n", st.Prepares),
		fmt.Sprintf("db_stmt_cache_evictions_total %d\n", st.Evictions),
		fmt.Sprintf("# TYPE db_stmt_cache_entries gauge\ndb_stmt_cache_entries %d\n", st.Len),
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}
