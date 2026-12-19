package framework

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/internal/sqlcount"
)

// Statement cache benchmarks. Run with:
//
//	go test ./framework -run '^$' -bench 'StmtCache' -benchmem
//
// compiles/op counts SQL compiles at the driver: each Prepare and each
// direct Query or Exec, which compiles and throws its statement away.

type stmtBenchOp struct {
	name string
	run  func(ctx context.Context, ch *crud.CrudHandler, i int) error
}

func stmtBenchOps(b *testing.B, ch *crud.CrudHandler) []stmtBenchOp {
	b.Helper()
	pred, err := dsl.ParsePredicate(`status = "published" and views > 300`, ch.Entity.GetFields())
	if err != nil {
		b.Fatalf("dsl: %v", err)
	}
	return []stmtBenchOp{
		{"list", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			_, err := ch.ListAll(ctx, crud.ListOptions{Limit: 20})
			return err
		}},
		{"get", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			_, err := ch.GetOne(ctx, fmt.Sprintf("p%d", i%500), nil)
			return err
		}},
		{"update", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			_, err := ch.UpdateOne(ctx, "p42", map[string]any{"views": i})
			return err
		}},
		{"dsl", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			_, err := ch.ListAll(ctx, crud.ListOptions{Where: pred, Limit: 20})
			return err
		}},
		{"include", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			_, err := ch.ListAll(ctx, crud.ListOptions{Limit: 20, Includes: []string{"author"}})
			return err
		}},
	}
}

// openStmtBenchDB opens SQLite behind the compile counter. An empty dir
// gives the one-connection in-memory database openBenchDB uses; a dir
// gives a WAL file database with conns connections.
func openStmtBenchDB(b *testing.B, dir string, conns int) (*sql.DB, *sqlcount.Counter) {
	b.Helper()
	dsn := ":memory:"
	if dir != "" {
		dsn = "file:" + filepath.ToSlash(filepath.Join(dir, "bench.db")) + "?_pragma=journal_mode(WAL)"
	}
	db, counter, err := sqlcount.Open("sqlite3", dsn)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	b.Cleanup(func() { db.Close() })
	return db, counter
}

func stmtBenchHandler(b *testing.B, app *App) *crud.CrudHandler {
	b.Helper()
	ch, err := app.CrudHandler("posts")
	if err != nil {
		b.Fatalf("handler: %v", err)
	}
	return ch
}

// BenchmarkStmtCacheSQL replays the exact statements each CRUD operation
// sends, once compiled on every call (cold) and once prepared up front
// (warm). The gap is the most any statement cache can save per operation.
func BenchmarkStmtCacheSQL(b *testing.B) {
	pool, counter := openStmtBenchDB(b, "", 1)
	app := setupBlogDomain(b, pool, 1000, 0)
	// Record each statement as run directly, with its arguments.
	app.stmtCache.cache.Close()
	ch := stmtBenchHandler(b, app)
	ctx := benchContexts(b).authed
	for _, op := range stmtBenchOps(b, ch) {
		// A first call runs one-time probes (the dialect probe on update);
		// record the statements of a call after it.
		if err := op.run(ctx, ch, 0); err != nil {
			b.Fatalf("%s: %v", op.name, err)
		}
		counter.Record()
		if err := op.run(ctx, ch, 1); err != nil {
			b.Fatalf("%s: %v", op.name, err)
		}
		stmts := counter.Seen()
		b.Run(op.name+"/cold", func(b *testing.B) { replayAll(b, ctx, pool, nil, stmts) })
		b.Run(op.name+"/warm", func(b *testing.B) { replayAll(b, ctx, pool, prepareAll(b, ctx, pool, stmts), stmts) })
	}
}

func prepareAll(b *testing.B, ctx context.Context, pool *sql.DB, stmts []sqlcount.Statement) []*sql.Stmt {
	prepared := make([]*sql.Stmt, len(stmts))
	for i, st := range stmts {
		p, err := pool.PrepareContext(ctx, st.SQL)
		if err != nil {
			b.Fatalf("prepare: %v", err)
		}
		b.Cleanup(func() { p.Close() })
		prepared[i] = p
	}
	return prepared
}

// replayAll runs stmts once per iteration, through prepared when it is
// not nil.
func replayAll(b *testing.B, ctx context.Context, pool *sql.DB, prepared []*sql.Stmt, stmts []sqlcount.Statement) {
	for b.Loop() {
		for i, st := range stmts {
			var p *sql.Stmt
			if prepared != nil {
				p = prepared[i]
			}
			replayStmt(b, ctx, pool, p, st)
		}
	}
	b.ReportMetric(float64(len(stmts)), "stmts/op")
}

func replayStmt(b *testing.B, ctx context.Context, db *sql.DB, p *sql.Stmt, st sqlcount.Statement) {
	if st.Exec {
		var err error
		if p != nil {
			_, err = p.ExecContext(ctx, st.Args...)
		} else {
			_, err = db.ExecContext(ctx, st.SQL, st.Args...)
		}
		if err != nil {
			b.Fatalf("exec %q: %v", st.SQL, err)
		}
		return
	}
	var rows *sql.Rows
	var err error
	if p != nil {
		rows, err = p.QueryContext(ctx, st.Args...)
	} else {
		rows, err = db.QueryContext(ctx, st.SQL, st.Args...)
	}
	if err != nil {
		b.Fatalf("query %q: %v", st.SQL, err)
	}
	cols, _ := rows.Columns()
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = new(any)
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			b.Fatalf("scan: %v", err)
		}
	}
	if err := rows.Close(); err != nil {
		b.Fatalf("close: %v", err)
	}
}

// BenchmarkStmtCacheCRUD runs each CRUD operation in process, end to end.
func BenchmarkStmtCacheCRUD(b *testing.B) {
	for _, mode := range stmtCacheBenchModes {
		b.Run(mode.name, func(b *testing.B) {
			pool, counter := openStmtBenchDB(b, "", 1)
			app := setupBlogDomain(b, pool, 1000, 0)
			mode.enable(b, app)
			ch := stmtBenchHandler(b, app)
			ctx := benchContexts(b).authed
			for _, op := range stmtBenchOps(b, ch) {
				b.Run(op.name, func(b *testing.B) { benchOp(b, ctx, ch, counter, op) })
			}
		})
	}
}

func benchOp(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter, op stmtBenchOp) {
	if err := op.run(ctx, ch, 0); err != nil {
		b.Fatalf("%s: %v", op.name, err)
	}
	start := counter.Compiles()
	i := 0
	for b.Loop() {
		i++
		if err := op.run(ctx, ch, i); err != nil {
			b.Fatalf("%s: %v", op.name, err)
		}
	}
	b.ReportMetric(float64(counter.Compiles()-start)/float64(i), "compiles/op")
}

// BenchmarkStmtCacheParallel reads by key from 8 goroutines over a WAL file
// database with four connections, so statements are spread over a pool.
func BenchmarkStmtCacheParallel(b *testing.B) {
	for _, mode := range stmtCacheBenchModes {
		b.Run(mode.name, func(b *testing.B) {
			db, counter := openStmtBenchDB(b, b.TempDir(), 4)
			app := setupBlogDomain(b, db, 1000, 0)
			mode.enable(b, app)
			ch := stmtBenchHandler(b, app)
			ctx := benchContexts(b).authed
			b.SetParallelism(2)
			start := counter.Compiles()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := 0
				for pb.Next() {
					i++
					if _, err := ch.GetOne(ctx, fmt.Sprintf("p%d", i%500), nil); err != nil {
						b.Errorf("get: %v", err)
						return
					}
				}
			})
			b.StopTimer()
			b.ReportMetric(float64(counter.Compiles()-start)/float64(b.N), "compiles/op")
		})
	}
}

type stmtCacheBenchMode struct {
	name   string
	enable func(b *testing.B, app *App)
}

// off closes the cache NewApp builds for SQLite by default; on keeps it.
var stmtCacheBenchModes = []stmtCacheBenchMode{
	{"off", func(b *testing.B, app *App) {
		c := app.stmtCache.cache
		if c == nil {
			b.Fatal("no default statement cache on SQLite")
		}
		c.Close()
	}},
	{"on", func(b *testing.B, app *App) {
		if app.stmtCache.cache == nil {
			b.Fatal("no default statement cache on SQLite")
		}
	}},
}

// BenchmarkStmtCacheVaryingIn runs reads whose IN list length changes each
// call: list pages of 1 to 64 rows with their authors included, and an
// "in" filter of 1 to 256 ids, as the live sync's held-record read sends.
// The in filter's 256 texts churn a 128-statement cache.
func BenchmarkStmtCacheVaryingIn(b *testing.B) {
	ids := make([]string, 256)
	for i := range ids {
		ids[i] = fmt.Sprintf("p%d", i*3)
	}
	ops := []stmtBenchOp{
		{"include-pages", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			_, err := ch.ListAll(ctx, crud.ListOptions{Limit: 1 + i%64, Includes: []string{"author"}})
			return err
		}},
		{"in-filter", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			held := ids[:1+i%len(ids)]
			_, err := ch.ListAll(ctx, crud.ListOptions{Where: &filter.Predicate{Field: "id", Op: filter.OpIn, Values: held}, Limit: len(held)})
			return err
		}},
	}
	for _, mode := range stmtCacheBenchModes {
		b.Run(mode.name, func(b *testing.B) {
			pool, counter := openStmtBenchDB(b, "", 1)
			app := setupBlogDomain(b, pool, 1000, 0)
			mode.enable(b, app)
			ch := stmtBenchHandler(b, app)
			ctx := benchContexts(b).authed
			for _, op := range ops {
				b.Run(op.name, func(b *testing.B) { benchOp(b, ctx, ch, counter, op) })
			}
		})
	}
}
