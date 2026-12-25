package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	"github.com/DonaldMurillo/gofastr/internal/retired"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
)

// openBenchDB mirrors openTestDB for *testing.B (in-memory SQLite or per-benchmark PG schema).
func openBenchDB(b *testing.B, dialect Dialect) *sql.DB {
	b.Helper()
	switch dialect {
	case DialectSQLite:
		db, err := sql.Open("sqlite3", ":memory:")
		mustf(b, err, "open sqlite")
		db.SetMaxOpenConns(1)
		mustf(b, err2(db.Exec("PRAGMA foreign_keys = ON")), "pragma fk")
		b.Cleanup(func() { db.Close() })
		return db
	case DialectPostgres:
		base, err := resolvePostgresOnce()
		if err != nil {
			b.Skipf("Postgres unavailable: %v", err)
		}
		db, err := sql.Open("postgres", base)
		mustf(b, err, "open pg")
		db.SetMaxOpenConns(1)
		mustf(b, waitPGReady(db), "ping pg")
		schemaName := benchSchemaName(b)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		mustf(b, err2(db.ExecContext(ctx, "CREATE SCHEMA "+schemaName)), "create schema %s", schemaName)
		mustf(b, err2(db.ExecContext(ctx, "SET search_path TO "+schemaName)), "set search_path")
		b.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db.ExecContext(ctx, "DROP SCHEMA "+schemaName+" CASCADE")
			db.Close()
		})
		return db
	}
	b.Fatalf("unknown dialect: %s", dialect)
	return nil
}

func forEachBenchDialect(b *testing.B, fn func(b *testing.B, db *sql.DB, dialect Dialect)) {
	b.Helper()
	skipPG := os.Getenv("BENCH_SKIP_PG") == "1"
	for _, d := range Dialects {
		b.Run(string(d), func(b *testing.B) {
			if d == DialectPostgres && skipPG {
				b.Skip("BENCH_SKIP_PG=1")
			}
			fn(b, openBenchDB(b, d), d)
		})
	}
}

func forEachBlogBench(b *testing.B, posts, comments int, fn func(b *testing.B, db *sql.DB, app *App)) {
	b.Helper()
	forEachBenchDialect(b, func(b *testing.B, db *sql.DB, _ Dialect) { fn(b, db, setupBlogDomain(b, db, posts, comments)) })
}

func forEachWorldsBench(b *testing.B, n int, fn func(b *testing.B, app *App)) {
	b.Helper()
	forEachBenchDialect(b, func(b *testing.B, db *sql.DB, _ Dialect) { fn(b, setupWorldsBench(b, db, n)) })
}

var benchSchemaCounter atomic.Uint64

func benchSchemaName(b *testing.B) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '_'
		}
	}, b.Name())
	if len(clean) > 40 {
		clean = clean[:40]
	}
	return fmt.Sprintf("b_%s_%d", clean, benchSchemaCounter.Add(1))
}

func benchRequest(b *testing.B, method, target string, body io.Reader) *http.Request {
	return httptest.NewRequestWithContext(benchContexts(b).prod, method, target, body)
}

func benchAuthed(b *testing.B, method, target string, body io.Reader) *http.Request {
	return httptest.NewRequestWithContext(benchContexts(b).authed, method, target, body)
}

const benchUser = "bench-user"

type benchCtx struct{ prod, authed context.Context }

var benchCtxs sync.Map

func benchContexts(b *testing.B) benchCtx {
	if c, ok := benchCtxs.Load(b); ok {
		return c.(benchCtx)
	}
	prod := renderdiag.ProductionContext(b, retired.ProductionContext(b, context.Background()))
	c := benchCtx{prod: prod, authed: handler.SetUser(prod, benchUser)}
	if prev, loaded := benchCtxs.LoadOrStore(b, c); loaded {
		return prev.(benchCtx)
	}
	b.Cleanup(func() { benchCtxs.Delete(b) })
	return c
}

func serveBenchOK(b *testing.B, h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	b.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	wantStatus(b, rec, http.StatusOK)
	return rec
}

func benchServeLoop(b *testing.B, h http.Handler, req *http.Request) {
	b.Helper()
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func benchServeAllocs(b *testing.B, h http.Handler, req *http.Request) {
	b.Helper()
	b.ReportAllocs()
	benchServeLoop(b, h, req)
}

func benchServeOKAllocs(b *testing.B, h http.Handler, req *http.Request) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		serveBenchOK(b, h, req)
	}
}

func benchJSONReq(b *testing.B, h http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	b.Helper()
	req := benchAuthed(b, method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	wantFalsef(b, rec.Code >= 400, "%s %s failed: %d %s", method, path, rec.Code, rec.Body.String())
	return rec
}

// setupBlogDomain creates a posts/authors/comments tri-table domain on db and seeds it.
func setupBlogDomain(b *testing.B, db *sql.DB, numPosts, commentsPerPost int) *App {
	b.Helper()
	ctx := context.Background()
	execSQL(b, db,
		`CREATE TABLE IF NOT EXISTS authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft', author_id TEXT NOT NULL DEFAULT '', views INTEGER DEFAULT 0, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS comments (id TEXT PRIMARY KEY, body TEXT NOT NULL, post_id TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
	)
	numAuthors := numPosts/10 + 1
	for i := range numAuthors {
		mustf(b, err2(db.ExecContext(ctx, "INSERT INTO authors (id, name) VALUES ($1, $2)", fmt.Sprintf("a%d", i), fmt.Sprintf("Author %d", i))), "seed authors")
	}
	for i := range numPosts {
		status := "published"
		if i%5 == 0 {
			status = "draft"
		}
		mustf(b, err2(db.ExecContext(ctx, "INSERT INTO posts (id, title, body, status, author_id, views) VALUES ($1, $2, $3, $4, $5, $6)",
			fmt.Sprintf("p%d", i), fmt.Sprintf("Post %d", i), "lorem ipsum dolor sit amet", status, fmt.Sprintf("a%d", i%numAuthors), i*3)), "seed post %d", i)
	}
	for p := range numPosts {
		for c := range commentsPerPost {
			mustf(b, err2(db.ExecContext(ctx, "INSERT INTO comments (id, body, post_id) VALUES ($1, $2, $3)",
				fmt.Sprintf("c%d_%d", p, c), fmt.Sprintf("Comment %d on post %d", c, p), fmt.Sprintf("p%d", p))), "seed comment p%d_c%d", p, c)
		}
	}
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	posts := Define("posts", EntityConfig{
		Table:     "posts",
		Fields:    []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}, {Name: "status", Type: schema.String, Default: "draft"}, {Name: "author_id", Type: schema.String}, {Name: "views", Type: schema.Int, Default: 0}},
		Relations: []Relation{BelongsTo("author", "authors", "author_id"), HasMany("comments", "comments", "post_id")},
	})
	authors := Define("authors", EntityConfig{Table: "authors", Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true}}})
	comments := Define("comments", EntityConfig{Table: "comments", Fields: []schema.Field{{Name: "body", Type: schema.Text, Required: true}, {Name: "post_id", Type: schema.String}}})
	for _, spec := range []struct {
		ent  *entity.Entity
		path string
	}{{posts, "/posts"}, {authors, "/authors"}, {comments, "/comments"}} {
		app.Registry.Register(spec.ent)
		benchMountCrud(b, app, spec.ent, spec.path)
	}
	return app
}

func benchMountCrud(b *testing.B, app *App, ent *entity.Entity, path string) {
	b.Helper()
	ch, err := app.CrudHandler(ent.GetName())
	mustf(b, err, "crud handler %s", ent.GetName())
	RegisterCrudRoutes(app.Router(), ch, path)
}

func benchNaiveN1(b *testing.B, app *App, limit int) {
	listReq := benchAuthed(b, http.MethodGet, fmt.Sprintf("/posts?limit=%d", limit), nil)
	for b.Loop() {
		rec := serveBenchOK(b, app.Router(), listReq)
		list := unmarshalJSON[struct{ Data []map[string]any }](b, rec.Body.Bytes())
		for _, row := range list.Data {
			authorID, _ := row["authorId"].(string)
			if authorID == "" {
				authorID, _ = row["author_id"].(string)
			}
			if authorID != "" {
				app.Router().ServeHTTP(httptest.NewRecorder(), benchAuthed(b, http.MethodGet, "/authors/"+authorID, nil))
			}
			if postID, _ := row["id"].(string); postID != "" {
				app.Router().ServeHTTP(httptest.NewRecorder(), benchAuthed(b, http.MethodGet, "/comments?post_id="+postID, nil))
			}
		}
	}
}

func BenchmarkTier1_IncludesVsN1(b *testing.B) {
	forEachBlogBench(b, 200, 5, func(b *testing.B, _ *sql.DB, app *App) {
		for _, limit := range []int{20, 100} {
			b.Run(fmt.Sprintf("eager-include/limit=%d", limit), func(b *testing.B) {
				benchGet200(b, app, fmt.Sprintf("/posts?limit=%d&include=author,comments", limit))
			})
			b.Run(fmt.Sprintf("naive-n+1/limit=%d", limit), func(b *testing.B) { benchNaiveN1(b, app, limit) })
		}
	})
}

func benchGet200(b *testing.B, app *App, path string) {
	b.Helper()
	req := benchAuthed(b, http.MethodGet, path, nil)
	for b.Loop() {
		serveBenchOK(b, app.Router(), req)
	}
}

func walkBenchCursor(b *testing.B, app *App, pageSize, deepPage int) string {
	var cursor string
	req := benchAuthed(b, http.MethodGet, fmt.Sprintf("/posts?cursor=&limit=%d", pageSize), nil)
	for range deepPage - 1 {
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		var page struct{ Cursor string }
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		if page.Cursor == "" {
			break
		}
		cursor = page.Cursor
		req = benchAuthed(b, http.MethodGet, fmt.Sprintf("/posts?cursor=%s&limit=%d", cursor, pageSize), nil)
	}
	return cursor
}

func BenchmarkTier1_PaginationDepth(b *testing.B) {
	forEachBlogBench(b, 10000, 0, func(b *testing.B, _ *sql.DB, app *App) {
		const pageSize, deepPage = 50, 180
		deepCursor := walkBenchCursor(b, app, pageSize, deepPage)
		b.Run("offset/page=1", func(b *testing.B) { benchGet200(b, app, fmt.Sprintf("/posts?page=1&limit=%d", pageSize)) })
		b.Run("offset/page=180", func(b *testing.B) { benchGet200(b, app, fmt.Sprintf("/posts?page=180&limit=%d", pageSize)) })
		b.Run("cursor/page=1", func(b *testing.B) { benchGet200(b, app, fmt.Sprintf("/posts?cursor=&limit=%d", pageSize)) })
		if deepCursor != "" {
			b.Run("cursor/page=180", func(b *testing.B) {
				benchGet200(b, app, fmt.Sprintf("/posts?cursor=%s&limit=%d", deepCursor, pageSize))
			})
		}
	})
}

func BenchmarkTier1_BatchVsN(b *testing.B) {
	forEachBlogBench(b, 0, 0, func(b *testing.B, _ *sql.DB, app *App) {
		const batchSize = 50
		b.Run("batch-50", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				items := make([]map[string]any, batchSize)
				for j := range batchSize {
					items[j] = map[string]any{"title": fmt.Sprintf("Bench post %d", i*batchSize+j), "body": "lorem ipsum", "status": "draft"}
				}
				body, _ := json.Marshal(map[string]any{"items": items})
				benchJSONReq(b, app.Router(), http.MethodPost, "/posts/_batch", body)
			}
		})
		b.Run("n-individual-50", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				for j := range batchSize {
					body, _ := json.Marshal(map[string]any{"title": fmt.Sprintf("Bench post %d", i*batchSize+j+1_000_000), "body": "lorem ipsum"})
					benchJSONReq(b, app.Router(), http.MethodPost, "/posts", body)
				}
			}
		})
	})
}

func BenchmarkTier1_StreamingVsBuffered(b *testing.B) {
	forEachBlogBench(b, 5000, 0, func(b *testing.B, _ *sql.DB, app *App) {
		for _, mode := range []struct{ name, query string }{{"buffered", "/posts?limit=100"}, {"streaming", "/posts?limit=100&stream=true"}} {
			b.Run(mode.name, func(b *testing.B) {
				req := benchAuthed(b, http.MethodGet, mode.query, nil)
				b.ReportAllocs()
				for b.Loop() {
					b.ReportMetric(float64(serveBenchOK(b, app.Router(), req).Body.Len()), "response_bytes")
				}
			})
		}
	})
}

func BenchmarkMiddleware_DefaultChain(b *testing.B) {
	noop := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	req := benchRequest(b, http.MethodGet, "/ping", nil)
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"with-default-chain", func() http.Handler { a := NewApp(); a.Router().GetFunc("/ping", noop); return a.Router() }()},
		{"without-default-chain", func() http.Handler {
			a := NewApp(WithoutDefaultMiddleware())
			a.Router().GetFunc("/ping", noop)
			return a.Router()
		}()},
		{"raw-router", func() http.Handler { r := router.New(); r.GetFunc("/ping", noop); return r }()},
	} {
		b.Run(tc.name, func(b *testing.B) { benchServeLoop(b, tc.h, req) })
	}
}

func BenchmarkJSONCasing(b *testing.B) {
	snakeRow := map[string]any{"id": "p1", "title": "Hello", "body": "lorem ipsum", "status": "published", "author_id": "u1", "view_count": 42, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-02T00:00:00Z", "is_archived": false, "tag_ids": []string{"a", "b", "c"}}
	camelRow := map[string]any{"id": "p1", "title": "Hello", "body": "lorem ipsum", "status": "published", "authorId": "u1", "viewCount": 42, "createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-02T00:00:00Z", "isArchived": false, "tagIds": []string{"a", "b", "c"}}
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"snake→camel", func() { _ = casing.MapToCamel(snakeRow) }},
		{"camel→snake", func() { _ = casing.MapToSnake(camelRow) }},
		{"casing.ToCamel-single", func() { _ = casing.ToCamel("created_at") }},
		{"casing.ToSnake-single", func() { _ = casing.ToSnake("createdAt") }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tc.fn()
			}
		})
	}
}

func BenchmarkDSLParse(b *testing.B) {
	for name, q := range map[string]string{
		"trivial": `posts.limit(10)`,
		"filter":  `posts.where(status="published", views>=10).limit(20)`,
		"complex": `posts.where(status="published", views>=10, title contains "go").include(author,comments).order(created_at DESC).limit(50)`,
		"in-list": `posts.where(status in ["draft","published","archived"]).limit(100)`,
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				mustf(b, err2(dsl.ParseDSL(q)), "parse")
			}
		})
	}
}

func benchEventBusFanout(b *testing.B, counts []int, emit func(*EventBus)) {
	b.Helper()
	for _, n := range counts {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			bus := NewEventBus()
			for range n {
				bus.Subscribe("test.event", func(context.Context, Event) error { return nil })
			}
			b.ReportAllocs()
			for b.Loop() {
				emit(bus)
			}
		})
	}
}

func BenchmarkEventBus_Emit(b *testing.B) {
	ctx, ev := context.Background(), Event{Type: "test.event", Data: map[string]any{"k": "v"}}
	benchEventBusFanout(b, []int{1, 10, 100, 1000}, func(bus *EventBus) { _ = bus.Emit(ctx, ev) })
}

func BenchmarkEventBus_EmitAsync(b *testing.B) {
	ctx, ev := context.Background(), Event{Type: "test.event"}
	benchEventBusFanout(b, []int{1, 10, 100}, func(bus *EventBus) { bus.EmitAsync(ctx, ev) })
}

func BenchmarkSSE_BackpressureDropRate(b *testing.B) {
	if testing.Short() {
		b.Skip("skipping property benchmark in short mode")
	}
	const totalEvents, requestedBuffer = 5000, 128
	broker := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "bench", DefaultBuf: 32, MaxBuf: 512, HeartbeatInterval: time.Hour})
	rec := newCountingSSEWriter(100 * time.Microsecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/events?buffer=%d", requestedBuffer), nil).WithContext(ctx)
	subDone := make(chan struct{})
	go func() { defer close(subDone); broker.Subscribe(rec, req) }()
	for deadline := time.Now().Add(2 * time.Second); broker.SubscriberCount() != 1; time.Sleep(time.Millisecond) {
		wantFalse(b, time.Now().After(deadline), "subscriber did not register")
	}
	b.ResetTimer()
	for i := range totalEvents {
		broker.Publish(EntityCreated, fmt.Sprintf(`{"id":"p%d"}`, i))
	}
	for deadline := time.Now().Add(250 * time.Millisecond); time.Now().Before(deadline) && rec.events.Load() < requestedBuffer; time.Sleep(time.Millisecond) {
	}
	b.StopTimer()
	cancel()
	<-subDone
	delivered := rec.events.Load()
	if delivered == 0 {
		b.Skip("no events flowed")
	}
	dropped := max(totalEvents-delivered, 0)
	b.ReportMetric(float64(dropped)/float64(totalEvents), "drop_rate")
	b.ReportMetric(float64(delivered), "delivered")
	b.ReportMetric(float64(dropped), "dropped")
	b.ReportMetric(requestedBuffer, "subscriber_buffer")
}

type countingSSEWriter struct {
	header               http.Header
	delay                time.Duration
	bytesWritten, events atomic.Int64
}

func newCountingSSEWriter(delay time.Duration) *countingSSEWriter {
	return &countingSSEWriter{header: make(http.Header), delay: delay}
}

func (w *countingSSEWriter) Header() http.Header { return w.header }
func (*countingSSEWriter) WriteHeader(int)       {}
func (*countingSSEWriter) Flush()                {}
func (w *countingSSEWriter) Write(p []byte) (int, error) {
	if w.delay > 0 {
		time.Sleep(w.delay)
	}
	w.bytesWritten.Add(int64(len(p)))
	w.events.Add(int64(bytes.Count(p, []byte("event: "))))
	return len(p), nil
}

func BenchmarkSSEWriter_Write(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		fmt.Fprintf(rec.Body, "event: entity.created\ndata: {\"type\":\"entity.created\",\"data\":{\"id\":\"p%d\"}}\n\n", i)
	}
}

func BenchmarkCronTick(b *testing.B) {
	now, ctx := time.Date(2026, 5, 11, 12, 30, 0, 0, time.UTC), context.Background()
	noop := func(context.Context) error { return nil }
	for _, n := range []int{1, 10, 100, 1000} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			sched := NewScheduler()
			for i := range n {
				spec := "* * * * *"
				if i%3 == 0 {
					spec = "0 * * * *"
				} else if i%5 == 0 {
					spec = "*/15 * * * *"
				}
				_ = sched.Register(CronJob{Name: fmt.Sprintf("job-%d", i), Spec: spec, Run: noop})
			}
			b.ReportAllocs()
			for b.Loop() {
				sched.RunOnce(ctx, now)
			}
		})
	}
}

func BenchmarkCronParse(b *testing.B) {
	for name, spec := range map[string]string{"every-minute": "* * * * *", "hourly": "0 * * * *", "@daily": "@daily", "complex": "*/15 9-17 * * 1-5", "with-list": "0,15,30,45 * * * *"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				mustf(b, err2(cron.ParseCron(spec)), "parse")
			}
		})
	}
}

func benchMigratedRegistry(b *testing.B, fn func(b *testing.B, db *sql.DB, reg *Registry)) {
	b.Helper()
	forEachBenchDialect(b, func(b *testing.B, db *sql.DB, _ Dialect) {
		for _, n := range []int{1, 10, 50} {
			b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
				reg := buildBenchRegistry(n)
				mustf(b, AutoMigrate(db, reg), "migrate")
				fn(b, db, reg)
			})
		}
	})
}

func BenchmarkAutoMigrate_Idempotent(b *testing.B) {
	benchMigratedRegistry(b, func(b *testing.B, db *sql.DB, reg *Registry) {
		for b.Loop() {
			mustf(b, AutoMigrate(db, reg), "re-migrate")
		}
	})
}

func BenchmarkSchemaDiff(b *testing.B) {
	ctx := context.Background()
	benchMigratedRegistry(b, func(b *testing.B, db *sql.DB, reg *Registry) {
		for b.Loop() {
			mustf(b, err2(DiffSchema(ctx, db, reg)), "diff")
		}
	})
}

func buildBenchRegistry(n int) *Registry {
	reg := NewRegistry()
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text},
		{Name: "status", Type: schema.String, Default: "draft"}, {Name: "author_id", Type: schema.String},
		{Name: "view_count", Type: schema.Int, Default: 0}, {Name: "is_archived", Type: schema.Bool, Default: false},
	}
	for i := range n {
		name := fmt.Sprintf("ent_%d", i)
		reg.Register(Define(name, EntityConfig{Table: name, Fields: fields}))
	}
	return reg
}

func benchPlaintextHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("Hello, World!"))
}

func benchJSONHandler(w http.ResponseWriter, _ *http.Request) {
	type message struct {
		Message string `json:"message"`
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(message{Message: "Hello, World!"})
}

func setupWorldsBench(b *testing.B, db *sql.DB, n int) *App {
	b.Helper()
	seedWorldsTable(b, db, n)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	worlds := Define("worlds", EntityConfig{Table: "worlds", Fields: []schema.Field{{Name: "random_number", Type: schema.Int}}}.WithTimestamps(false))
	app.Registry.Register(worlds)
	benchMountCrud(b, app, worlds, "/worlds")
	return app
}

func benchGoFastrPlaintext(b *testing.B) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().GetFunc("/plaintext", benchPlaintextHandler)
	benchServeAllocs(b, app.Router(), benchRequest(b, http.MethodGet, "/plaintext", nil))
}

func benchGoFastrJSON(b *testing.B) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().GetFunc("/json", benchJSONHandler)
	benchServeAllocs(b, app.Router(), benchRequest(b, http.MethodGet, "/json", nil))
}

func benchGoFastrSingleQuery(b *testing.B) {
	forEachWorldsBench(b, 10000, func(b *testing.B, app *App) {
		rng := rand.New(rand.NewSource(42))
		b.ReportAllocs()
		for b.Loop() {
			serveBenchOK(b, app.Router(), benchAuthed(b, http.MethodGet, fmt.Sprintf("/worlds/w%d", rng.Intn(10000)), nil))
		}
	})
}

func BenchmarkT5_Plaintext(b *testing.B) { benchGoFastrPlaintext(b) }

func BenchmarkT5_Plaintext_WithDefaults(b *testing.B) {
	app := NewApp()
	app.Router().GetFunc("/plaintext", benchPlaintextHandler)
	benchServeAllocs(b, app.Router(), benchRequest(b, http.MethodGet, "/plaintext", nil))
}

func BenchmarkT5_JSON(b *testing.B)        { benchGoFastrJSON(b) }
func BenchmarkT5_SingleQuery(b *testing.B) { benchGoFastrSingleQuery(b) }

func BenchmarkT5_MultiQuery(b *testing.B) {
	forEachWorldsBench(b, 10000, func(b *testing.B, app *App) {
		for _, queries := range []int{1, 5, 10, 20} {
			b.Run(fmt.Sprintf("queries=%d", queries), func(b *testing.B) {
				rng := rand.New(rand.NewSource(42))
				b.ReportAllocs()
				for b.Loop() {
					for range queries {
						serveBenchOK(b, app.Router(), benchAuthed(b, http.MethodGet, fmt.Sprintf("/worlds/w%d", rng.Intn(10000)), nil))
					}
				}
			})
		}
	})
}

func BenchmarkT5_FortunesLike(b *testing.B) {
	forEachBenchDialect(b, func(b *testing.B, db *sql.DB, _ Dialect) {
		seedFortunesTable(b, db, 12)
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		fortunes := Define("fortunes", EntityConfig{Table: "fortunes", Fields: []schema.Field{{Name: "message", Type: schema.Text, Required: true}}}.WithTimestamps(false))
		app.Registry.Register(fortunes)
		benchMountCrud(b, app, fortunes, "/fortunes")
		benchServeOKAllocs(b, app.Router(), benchAuthed(b, http.MethodGet, "/fortunes?limit=100", nil))
	})
}

func BenchmarkT5_Updates(b *testing.B) {
	forEachWorldsBench(b, 10000, func(b *testing.B, app *App) {
		for _, updates := range []int{1, 5, 10, 20} {
			b.Run(fmt.Sprintf("updates=%d", updates), func(b *testing.B) {
				rng := rand.New(rand.NewSource(42))
				b.ReportAllocs()
				for b.Loop() {
					for range updates {
						path := fmt.Sprintf("/worlds/w%d", rng.Intn(10000))
						serveBenchOK(b, app.Router(), benchAuthed(b, http.MethodGet, path, nil))
						body, _ := json.Marshal(map[string]any{"random_number": rng.Intn(10000)})
						benchJSONReq(b, app.Router(), http.MethodPut, path, body)
					}
				}
			})
		}
	})
}

func seedWorldsTable(b *testing.B, db *sql.DB, n int) {
	b.Helper()
	execSQL(b, db, `CREATE TABLE IF NOT EXISTS worlds (id TEXT PRIMARY KEY, random_number INTEGER NOT NULL)`)
	tx, err := db.Begin()
	mustf(b, err, "begin")
	for i := range n {
		if _, err := tx.Exec("INSERT INTO worlds (id, random_number) VALUES ($1, $2)", fmt.Sprintf("w%d", i), i*7%10000); err != nil {
			_ = tx.Rollback()
			b.Fatalf("seed world %d: %v", i, err)
		}
	}
	mustf(b, tx.Commit(), "commit")
}

func seedFortunesTable(b *testing.B, db *sql.DB, n int) {
	b.Helper()
	execSQL(b, db, `CREATE TABLE IF NOT EXISTS fortunes (id TEXT PRIMARY KEY, message TEXT NOT NULL)`)
	msgs := []string{
		"fortune: no such file or directory",
		"A computer scientist is someone who fixes things that aren't broken.",
		"After enough decimal places, nobody gives a damn.",
		"A bad random number generator: 1, 1, 1, 1, 1, 4.33e+67, 1, 1, 1",
		"A computer program does what you tell it to do, not what you want it to do.",
		"Emacs is a nice operating system, but I prefer UNIX. — Tom Christaensen",
		"Any program that runs right is obsolete.",
		"A list is only as strong as its weakest link. — Donald Knuth",
		"Feature: A bug with seniority.",
		"Computers make very fast, very accurate mistakes.",
		"<script>alert('XSS')</script>",
		"フレームワークのベンチマーク",
	}
	for i := range n {
		mustf(b, err2(db.Exec("INSERT INTO fortunes (id, message) VALUES ($1, $2)", fmt.Sprintf("f%d", i), msgs[i%len(msgs)])), "seed fortune %d", i)
	}
}

type latencyRecorder struct {
	samples []time.Duration
	next    atomic.Int64
}

func newLatencyRecorder(n int) *latencyRecorder {
	return &latencyRecorder{samples: make([]time.Duration, n)}
}

func (l *latencyRecorder) record(d time.Duration) {
	if idx := int(l.next.Add(1) - 1); idx < len(l.samples) {
		l.samples[idx] = d
	}
}

func (l *latencyRecorder) report(b *testing.B) {
	used := min(int(l.next.Load()), len(l.samples))
	if used == 0 {
		return
	}
	samples := l.samples[:used]
	slices.Sort(samples)
	pct := func(p float64) float64 { return float64(samples[int(float64(used-1)*p)].Nanoseconds()) }
	b.ReportMetric(pct(0.50), "p50_ns")
	b.ReportMetric(pct(0.90), "p90_ns")
	b.ReportMetric(pct(0.99), "p99_ns")
	b.ReportMetric(pct(0.999), "p999_ns")
	b.ReportMetric(float64(samples[used-1].Nanoseconds()), "max_ns")
}

func runParallelBench(b *testing.B, par int, fn func(rec *latencyRecorder)) {
	b.Helper()
	rec := newLatencyRecorder(b.N + par*8)
	b.SetParallelism(par)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			fn(rec)
		}
	})
	b.StopTimer()
	rec.report(b)
}

func BenchmarkT6_ListConcurrency(b *testing.B) {
	forEachBlogBench(b, 500, 0, func(b *testing.B, _ *sql.DB, app *App) {
		req := benchAuthed(b, http.MethodGet, "/posts?limit=50", nil)
		for _, par := range []int{1, 8, 64} {
			b.Run(fmt.Sprintf("parallelism=%d", par), func(b *testing.B) {
				runParallelBench(b, par, func(rec *latencyRecorder) {
					start := time.Now()
					w := httptest.NewRecorder()
					app.Router().ServeHTTP(w, req)
					rec.record(time.Since(start))
					wantStatus(b, w, http.StatusOK)
				})
			})
		}
	})
}

func BenchmarkT6_CreateConcurrency(b *testing.B) {
	forEachBlogBench(b, 0, 0, func(b *testing.B, _ *sql.DB, app *App) {
		for _, par := range []int{1, 8, 64} {
			b.Run(fmt.Sprintf("parallelism=%d", par), func(b *testing.B) {
				var counter atomic.Int64
				runParallelBench(b, par, func(rec *latencyRecorder) {
					body, _ := json.Marshal(map[string]any{"title": fmt.Sprintf("Bench post %d", counter.Add(1)), "body": "lorem ipsum"})
					req := benchAuthed(b, http.MethodPost, "/posts", bytes.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					start := time.Now()
					w := httptest.NewRecorder()
					app.Router().ServeHTTP(w, req)
					rec.record(time.Since(start))
					wantFalsef(b, w.Code >= 400, "status %d: %s", w.Code, w.Body.String())
				})
			})
		}
	})
}

func BenchmarkT6_MixedRW(b *testing.B) {
	forEachBlogBench(b, 200, 0, func(b *testing.B, _ *sql.DB, app *App) {
		listReq := benchAuthed(b, http.MethodGet, "/posts?limit=20", nil)
		for _, par := range []int{8, 64} {
			b.Run(fmt.Sprintf("parallelism=%d", par), func(b *testing.B) {
				var counter, reads, writes atomic.Int64
				rec := newLatencyRecorder(b.N + par*8)
				b.SetParallelism(par)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					for i := 1; pb.Next(); i++ {
						start := time.Now()
						if i%10 == 0 {
							body, _ := json.Marshal(map[string]any{"title": fmt.Sprintf("Mixed post %d", counter.Add(1))})
							benchJSONReq(b, app.Router(), http.MethodPost, "/posts", body)
							writes.Add(1)
						} else {
							serveBenchOK(b, app.Router(), listReq)
							reads.Add(1)
						}
						rec.record(time.Since(start))
					}
				})
				b.StopTimer()
				rec.report(b)
				b.ReportMetric(float64(reads.Load()), "reads")
				b.ReportMetric(float64(writes.Load()), "writes")
			})
		}
	})
}

func BenchmarkT7_Plaintext_NetHTTP(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("/plaintext", benchPlaintextHandler)
	benchServeAllocs(b, mux, httptest.NewRequest(http.MethodGet, "/plaintext", nil))
}

func BenchmarkT7_Plaintext_GoFastr(b *testing.B) { benchGoFastrPlaintext(b) }

func BenchmarkT7_JSON_NetHTTP(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("/json", benchJSONHandler)
	benchServeAllocs(b, mux, httptest.NewRequest(http.MethodGet, "/json", nil))
}

func BenchmarkT7_JSON_GoFastr(b *testing.B) { benchGoFastrJSON(b) }

func BenchmarkT7_SingleQuery_NetHTTP(b *testing.B) {
	forEachBenchDialect(b, func(b *testing.B, db *sql.DB, _ Dialect) {
		const N = 10000
		seedWorldsTable(b, db, N)
		mux := http.NewServeMux()
		mux.HandleFunc("/worlds/", func(w http.ResponseWriter, r *http.Request) {
			id := r.URL.Path[len("/worlds/"):]
			var randomNumber int
			if err := db.QueryRowContext(r.Context(), "SELECT random_number FROM worlds WHERE id = $1", id).Scan(&randomNumber); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "randomNumber": randomNumber})
		})
		rng := rand.New(rand.NewSource(42))
		b.ReportAllocs()
		for b.Loop() {
			wantStatus(b, serveReq(b, mux, http.MethodGet, fmt.Sprintf("/worlds/w%d", rng.Intn(N)), nil), http.StatusOK)
		}
	})
}

func BenchmarkT7_SingleQuery_GoFastr(b *testing.B) { benchGoFastrSingleQuery(b) }

func scanBenchPostRows(rows *sql.Rows) ([]map[string]any, error) {
	var out []map[string]any
	for rows.Next() {
		var id, title, body, status, authorID string
		var views int
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &title, &body, &status, &authorID, &views, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "title": title, "body": body, "status": status, "authorId": authorID, "views": views, "createdAt": createdAt, "updatedAt": updatedAt})
	}
	return out, rows.Err()
}

func netHTTPFilteredPostsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		status, limit := q.Get("status"), q.Get("limit")
		if limit == "" {
			limit = "20"
		}
		where, args := "", []any{}
		if status != "" {
			where, args = " WHERE status = $1", []any{status}
		}
		var total int
		if err := db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM posts"+where, args...).Scan(&total); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		rows, err := db.QueryContext(r.Context(), "SELECT id, title, body, status, author_id, views, created_at, updated_at FROM posts"+where+" LIMIT "+limit, args...)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		out, err := scanBenchPostRows(rows)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		perPage, _ := strconv.Atoi(limit)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "total": total, "page": 1, "perPage": perPage, "totalPages": (total + perPage - 1) / perPage})
	}
}

func BenchmarkT7_FilteredList_NetHTTP(b *testing.B) {
	forEachBlogBench(b, 500, 0, func(b *testing.B, db *sql.DB, _ *App) {
		mux := http.NewServeMux()
		mux.HandleFunc("/posts", netHTTPFilteredPostsHandler(db))
		benchServeOKAllocs(b, mux, httptest.NewRequest(http.MethodGet, "/posts?status=published&limit=50", nil))
	})
}

func BenchmarkT7_FilteredList_GoFastr(b *testing.B) {
	forEachBlogBench(b, 500, 0, func(b *testing.B, _ *sql.DB, app *App) {
		benchServeOKAllocs(b, app.Router(), benchAuthed(b, http.MethodGet, "/posts?status=published&limit=50", nil))
	})
}

func BenchmarkT8_ColdStart_Minimal(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		db := openColdStartDB(b)
		execSQL(b, db, `CREATE TABLE worlds (id TEXT PRIMARY KEY, random_number INTEGER)`)
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		worlds := Define("worlds", EntityConfig{Table: "worlds", Fields: []schema.Field{{Name: "random_number", Type: schema.Int}}}.WithTimestamps(false))
		app.Registry.Register(worlds)
		benchMountCrud(b, app, worlds, "/worlds")
		serveBenchOK(b, app.Router(), benchAuthed(b, http.MethodGet, "/worlds", nil))
		_ = db.Close()
	}
}

func BenchmarkT8_ColdStart_TenEntities(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		db := openColdStartDB(b)
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		for j := range 10 {
			name := fmt.Sprintf("ent_%d", j)
			execSQL(b, db, fmt.Sprintf(`CREATE TABLE %s (id TEXT PRIMARY KEY, name TEXT, val INTEGER)`, name))
			ent := Define(name, EntityConfig{Table: name, Fields: []schema.Field{{Name: "name", Type: schema.String}, {Name: "val", Type: schema.Int}}}.WithTimestamps(false))
			app.Registry.Register(ent)
			benchMountCrud(b, app, ent, "/"+name)
		}
		serveBenchOK(b, app.Router(), benchAuthed(b, http.MethodGet, "/ent_0", nil))
		_ = db.Close()
	}
}

func BenchmarkT8_HeapAfterLoad(b *testing.B) {
	forEachBlogBench(b, 200, 0, func(b *testing.B, _ *sql.DB, app *App) {
		req := benchAuthed(b, http.MethodGet, "/posts?limit=50", nil)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for range 5000 {
				app.Router().ServeHTTP(httptest.NewRecorder(), req)
			}
		}
		b.StopTimer()
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.HeapAlloc), "heap_alloc_bytes")
		b.ReportMetric(float64(after.HeapInuse), "heap_inuse_bytes")
		b.ReportMetric(float64(after.HeapObjects), "heap_objects")
		b.ReportMetric(float64(after.Mallocs-before.Mallocs), "mallocs")
		b.ReportMetric(float64(after.Frees-before.Frees), "frees")
		b.ReportMetric(float64(after.PauseTotalNs-before.PauseTotalNs)/1e6, "gc_pause_total_ms")
		b.ReportMetric(float64(after.NumGC-before.NumGC), "gc_cycles")
	})
}

func BenchmarkT8_GoroutinesAfterLoad(b *testing.B) {
	forEachBlogBench(b, 200, 0, func(b *testing.B, _ *sql.DB, app *App) {
		req := benchAuthed(b, http.MethodGet, "/posts?limit=50", nil)
		before := runtime.NumGoroutine()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for range 2000 {
				app.Router().ServeHTTP(httptest.NewRecorder(), req)
			}
		}
		b.StopTimer()
		after := runtime.NumGoroutine()
		b.ReportMetric(float64(before), "gor_before")
		b.ReportMetric(float64(after), "gor_after")
		b.ReportMetric(float64(after-before), "gor_delta")
	})
}

func openColdStartDB(b *testing.B) *sql.DB {
	b.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	mustf(b, err, "open")
	db.SetMaxOpenConns(1)
	return db
}

func benchPostsHandler(b *testing.B, app *App, db *sql.DB) *crud.CrudHandler {
	b.Helper()
	ent, err := app.Registry.Get("posts")
	mustf(b, err, "registry")
	ch := NewCrudHandler(ent, db)
	ch.Registry, ch.Events = app.Registry, app.Events()
	return ch
}

func BenchmarkT9_StreamingListRealVolume(b *testing.B) {
	forEachBlogBench(b, 10000, 0, func(b *testing.B, db *sql.DB, app *App) {
		ch := benchPostsHandler(b, app, db)
		cols, ctx := ch.VisibleFields(), context.Background()
		for _, limit := range []int{1000, 5000, 10000} {
			b.Run(fmt.Sprintf("rows=%d", limit), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					rec := httptest.NewRecorder()
					ch.ServeStreamingList(ctx, rec, benchAuthed(b, http.MethodGet, "/posts", nil), cols, nil, nil, nil, 1, limit, nil)
					wantFalsef(b, rec.Code != http.StatusOK && rec.Code != 0, "status %d", rec.Code)
					b.ReportMetric(float64(rec.Body.Len()), "response_bytes")
				}
			})
		}
	})
}

func BenchmarkT9_StreamingVsBuffered_RealVolume(b *testing.B) {
	forEachBlogBench(b, 5000, 0, func(b *testing.B, db *sql.DB, app *App) {
		ch := benchPostsHandler(b, app, db)
		b.Run("buffered-paginated-5000", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				totalBytes := 0
				for page := 1; page <= 50; page++ {
					rec := httptest.NewRecorder()
					app.Router().ServeHTTP(rec, benchAuthed(b, http.MethodGet, fmt.Sprintf("/posts?page=%d&limit=100", page), nil))
					totalBytes += rec.Body.Len()
				}
				b.ReportMetric(float64(totalBytes), "response_bytes")
			}
		})
		b.Run("streaming-single-5000", func(b *testing.B) {
			cols, ctx := ch.VisibleFields(), context.Background()
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				ch.ServeStreamingList(ctx, rec, benchAuthed(b, http.MethodGet, "/posts", nil), cols, nil, nil, nil, 1, 5000, nil)
				b.ReportMetric(float64(rec.Body.Len()), "response_bytes")
			}
		})
	})
}

func BenchmarkT9_SSEEventStream(b *testing.B) {
	forEachBlogBench(b, 0, 0, func(b *testing.B, db *sql.DB, app *App) {
		ch := benchPostsHandler(b, app, db)
		const eventsPerIter = 500
		var totalDelivered, totalDropped, totalBytes int64
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			rec := newCountingSSEWriter(0)
			req := httptest.NewRequest(http.MethodGet, "/posts/_events", nil).WithContext(handler.SetUser(ctx, benchUser))
			var subWG sync.WaitGroup
			subWG.Go(func() { ch.EventStream()(rec, req) })
			time.Sleep(2 * time.Millisecond)
			for j := range eventsPerIter {
				ch.EmitEvent(context.Background(), EntityCreated, map[string]any{"id": fmt.Sprintf("p%d_%d", i, j), "title": "x"})
			}
			time.Sleep(20 * time.Millisecond)
			cancel()
			subWG.Wait()
			delivered := rec.events.Load()
			totalDelivered += delivered
			totalDropped += max(int64(eventsPerIter)-delivered, 0)
			totalBytes += rec.bytesWritten.Load()
		}
		b.StopTimer()
		if b.N > 0 {
			b.ReportMetric(float64(totalDelivered)/float64(b.N), "events_delivered")
			b.ReportMetric(float64(totalDropped)/float64(b.N), "events_dropped")
			b.ReportMetric(float64(totalBytes)/float64(b.N), "bytes_received")
			b.ReportMetric(float64(totalDelivered)/float64(int64(b.N)*eventsPerIter), "delivery_ratio")
		}
	})
}

func newIslandBenchRouter() *router.Router {
	rtr := NewApp(WithoutDefaultMiddleware()).Router()
	rtr.GetFunc("/islands/posts/state", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("p")
		if page == "" {
			page = "1"
		}
		out := render.Tag("div", map[string]string{"data-cui-signal": "posts-rows", "data-cui-signal-mode": "html"}, renderRows(page, 10)...)
		render.RespondHTML(w, out)
	})
	return rtr
}

func BenchmarkT9_IslandRPC(b *testing.B) {
	rtr := newIslandBenchRouter()
	for _, pages := range []int{1, 5, 25} {
		b.Run(fmt.Sprintf("pages=%d", pages), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for p := 1; p <= pages; p++ {
					serveBenchOK(b, rtr, benchRequest(b, http.MethodGet, fmt.Sprintf("/islands/posts/state?p=%d", p), nil))
				}
			}
		})
	}
}

func runFixedWorkers(b *testing.B, workers int, h http.Handler, path string) {
	rec := newLatencyRecorder(b.N)
	var next atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	b.ReportAllocs()
	b.ResetTimer()
	for range workers {
		req := benchRequest(b, http.MethodGet, path, nil)
		wg.Go(func() {
			<-start
			for int(next.Add(1)-1) < b.N {
				begin := time.Now()
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				rec.record(time.Since(begin))
				if w.Code != http.StatusOK {
					b.Errorf("status %d", w.Code)
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
	b.StopTimer()
	b.ReportMetric(float64(workers), "workers")
	rec.report(b)
}

func BenchmarkT9_IslandRPC_Concurrency(b *testing.B) {
	rtr := newIslandBenchRouter()
	for _, workers := range []int{1, 8, 64} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			runFixedWorkers(b, workers, rtr, "/islands/posts/state?p=1")
		})
	}
}

func renderRows(label string, n int) []render.HTML {
	out := make([]render.HTML, n)
	for i := range n {
		out[i] = render.Tag("div", map[string]string{"class": "row"},
			render.Tag("span", map[string]string{"class": "title"}, render.Text(fmt.Sprintf("Post %s.%d", label, i))),
			render.Tag("span", map[string]string{"class": "status"}, render.Text("published")),
		)
	}
	return out
}

func BenchmarkT9_UIHostPageRender(b *testing.B) {
	site := app.NewApp("bench")
	site.SetDefaultLayout(bareLayout("main"))
	site.Register("/", &benchScreen{title: "Home", desc: "bench home", renderFn: func() render.HTML {
		return render.Tag("main", nil, render.Tag("h1", nil, render.Text("Home")), render.Tag("p", nil, render.Text("Bench home page.")))
	}}, nil)
	site.Register("/about", &benchScreen{title: "About", desc: "bench about", renderFn: func() render.HTML {
		rows := make([]render.HTML, 50)
		for i := range 50 {
			rows[i] = render.Tag("li", nil, render.Text(fmt.Sprintf("Item %d", i)))
		}
		return render.Tag("main", nil, render.Tag("h1", nil, render.Text("About")), render.Tag("ul", nil, rows...))
	}}, nil)
	fwApp := NewApp(WithoutDefaultMiddleware())
	fwApp.Mount(uihost.New(site))
	for _, path := range []string{"/", "/about"} {
		b.Run(path, func(b *testing.B) {
			req := benchRequest(b, http.MethodGet, path, nil)
			b.ReportAllocs()
			for b.Loop() {
				b.ReportMetric(float64(serveBenchOK(b, fwApp.Router(), req).Body.Len()), "response_bytes")
			}
		})
	}
}

type benchScreen struct {
	title, desc string
	renderFn    func() render.HTML
}

func (s *benchScreen) ScreenTitle(context.Context) string       { return s.title }
func (s *benchScreen) ScreenDescription(context.Context) string { return s.desc }
func (s *benchScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *benchScreen) Render() render.HTML                      { return s.renderFn() }

var _ component.Component = (*benchScreen)(nil)
