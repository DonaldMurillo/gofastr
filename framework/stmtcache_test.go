package framework

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

func stmtCacheApp(t *testing.T, opts ...AppOption) (*App, *crud.CrudHandler) {
	t.Helper()
	pool := openTestDB(t, DialectSQLite)
	app := NewApp(append([]AppOption{WithDB(pool), WithoutDefaultMiddleware()}, opts...)...)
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
	c := db.StmtCacheFor(app.DB)
	if c == nil {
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
	if db.StmtCacheFor(app.DB) != nil {
		t.Fatal("WithStatementCache(0) still attached a cache")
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
	if n := db.StmtCacheFor(app.DB).Stats().Len; n != 1 {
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
	if db.StmtCacheFor(pool) != nil {
		t.Fatal("a Postgres DB got a statement cache without asking")
	}
	b := &App{DB: pool, lc: newAppShell().lc}
	WithStatementCache(16)(b)
	b.attachStmtCache()
	c := db.StmtCacheFor(pool)
	if c == nil {
		t.Fatal("WithStatementCache did not turn the cache on for Postgres")
	}
	c.Close()
}

func TestStatementCacheDetachesOnShutdown(t *testing.T) {
	app, _ := stmtCacheApp(t)
	if db.StmtCacheFor(app.DB) == nil {
		t.Fatal("no cache")
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if db.StmtCacheFor(app.DB) != nil {
		t.Fatal("cache still attached after Shutdown")
	}
}

func TestAutoMigrateResetsTheStatementCache(t *testing.T) {
	app, ch := stmtCacheApp(t)
	if _, err := ch.ListAll(context.Background(), crud.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	c := db.StmtCacheFor(app.DB)
	if c.Stats().Len == 0 {
		t.Fatal("nothing cached before the migration")
	}
	app.Registry.Register(Define("tags", EntityConfig{
		Table:  "tags",
		Fields: []schema.Field{{Name: "label", Type: schema.String}},
	}))
	if err := AutoMigrate(app.DB, app.Registry); err != nil {
		t.Fatal(err)
	}
	if n := c.Stats().Len; n != 0 {
		t.Fatalf("%d statements survived AutoMigrate", n)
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
	c := db.StmtCacheFor(app.DB)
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
	pool := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(pool), WithMetrics())
	var n int
	for range 2 {
		if err := db.StmtCacheFor(pool).On(pool).QueryRowContext(context.Background(), "SELECT 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	middleware.MetricsHandler(app.Metrics()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		"# TYPE db_stmt_cache_hits_total counter\ndb_stmt_cache_hits_total 1\n",
		"db_stmt_cache_misses_total 1\n",
		"db_stmt_cache_prepares_total 1\n",
		"db_stmt_cache_evictions_total 0\n",
		"# TYPE db_stmt_cache_entries gauge\ndb_stmt_cache_entries 1\n",
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}
