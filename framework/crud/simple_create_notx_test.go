package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type txCountingDB struct {
	*sql.DB
	begins atomic.Int64
}

func (c *txCountingDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	c.begins.Add(1)
	return c.DB.BeginTx(ctx, opts)
}

type noopOutbox struct{}

func (noopOutbox) AppendFor(context.Context, DBExecutor, string, string, any) (string, error) {
	return "ev-1", nil
}
func (noopOutbox) Nudge() {}

func TestSimpleCreateSkipsTransaction(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table: "notes",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ch.Hooks = hook.NewHookRegistry() // empty registry, as App.wireCrudHandler attaches

	// HTTP Create skips BeginTx.
	req := httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(`{"title":"one"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.Create()(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("HTTP Create = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if got := cdb.begins.Load(); got != 0 {
		t.Fatalf("simple HTTP Create called BeginTx %d times, want 0", got)
	}

	// In-process CreateOne also skips BeginTx.
	row, err := ch.CreateOne(context.Background(), map[string]any{"title": "two"})
	if err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if row["title"] != "two" {
		t.Fatalf("CreateOne title = %v, want two", row["title"])
	}
	if got := cdb.begins.Load(); got != 0 {
		t.Fatalf("simple CreateOne called BeginTx %d times, want 0", got)
	}
}

func TestComplexCreateUsesTransaction(t *testing.T) {
	t.Run("BeforeCreate hook", func(t *testing.T) { testCreateHookUsesTx(t, hook.BeforeCreate) })
	t.Run("AfterCreate hook", func(t *testing.T) { testCreateHookUsesTx(t, hook.AfterCreate) })
	t.Run("Outbox", testCreateOutboxUsesTx)
	t.Run("Cascade write", testCreateCascadeUsesTx)
	t.Run("Non-auto primary key", testCreateNonAutoPKUsesTx)
	t.Run("OwnerField", testCreateOwnerUsesTx)
	t.Run("MultiTenant", testCreateTenantUsesTx)
	t.Run("Active ReadScope", testCreateReadScopeUsesTx)
	t.Run("AutoIncrement NULL key rolls back in tx", testCreateAutoIncrementNullRollsBack)
	t.Run("BelongsTo reference relation", testCreateBelongsToRefUsesTx)
	t.Run("Ambient tx rollback", testCreateAmbientTxRollback)
	t.Run("Mutated PrimaryKey invalidates autoKeys", testCreateMutatedPKUsesTx)
	t.Run("Uploaded files", testCreateUploadedFilesUsesTx)
	t.Run("ReadScope the caller is exempt from", testCreateExemptReadScopeUsesTx)
	t.Run("Given key", testCreateGivenKeyUsesTx)
	t.Run("Timestamp key", testCreateTimestampKeyUsesTx)
}

func testCreateExemptReadScopeUsesTx(t *testing.T) {
	for _, permission := range []string{"", "posts:all"} {
		cdb := &txCountingDB{DB: setupDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT, created_at TEXT, updated_at TEXT)`)}
		ch := NewCrudHandler(entity.Define("posts", entity.EntityConfig{
			Table: "posts",
			Fields: []schema.Field{
				{Name: "title", Type: schema.String, Required: true},
				{Name: "status", Type: schema.String, Default: "draft"},
			},
			Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{
				Filter:       []entity.RowPredicate{{Field: "status", Value: "published"}},
				Unrestricted: permission,
			}},
		}), cdb)
		policy := access.NewRolePolicy()
		policy.Grant("editor", "posts:all")
		ctx := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), "ada"), policy), []string{"editor"})
		if len(readScopeFilters(ctx, ch.Entity, nil)) != 0 {
			t.Fatalf("Unrestricted %q: the caller is not exempt, so this proves nothing", permission)
		}
		if _, err := ch.CreateOne(ctx, map[string]any{"title": "draft"}); err != nil {
			t.Fatalf("CreateOne: %v", err)
		}
		if got := cdb.begins.Load(); got != 1 {
			t.Errorf("Unrestricted %q: exempt ReadScope BeginTx count = %d, want 1", permission, got)
		}
	}
}

func testCreateGivenKeyUsesTx(t *testing.T) {
	cdb := &txCountingDB{DB: setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)}
	ch := NewCrudHandler(entity.Define("notes", entity.EntityConfig{
		Table:  "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	}), cdb)
	if _, err := ch.CreateWithID(context.Background(), uuid.NewV4().String(), map[string]any{"title": "copied"}); err != nil {
		t.Fatalf("CreateWithID: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("given key BeginTx count = %d, want 1", got)
	}
}

func testCreateTimestampKeyUsesTx(t *testing.T) {
	cdb := &txCountingDB{DB: setupDB(t, `CREATE TABLE ticks (at TEXT PRIMARY KEY, title TEXT NOT NULL)`)}
	ch := NewCrudHandler(entity.Define("ticks", entity.EntityConfig{
		Table:      "ticks",
		PrimaryKey: []string{"at"},
		Fields: []schema.Field{
			{Name: "at", Type: schema.String, AutoGenerate: schema.AutoTimestamp},
			{Name: "title", Type: schema.String, Required: true},
		},
	}.WithTimestamps(false)), cdb)
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "tick"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("timestamp key BeginTx count = %d, want 1", got)
	}
}

func testCreateHookUsesTx(t *testing.T, ht hook.HookType) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(ht, func(ctx context.Context, _ any) error {
		if _, ok := db.TxFromContext(ctx); !ok {
			t.Errorf("hook %v did not receive transaction on ctx", ht)
		}
		return nil
	})
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "hooked"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("hook %v BeginTx count = %d, want 1", ht, got)
	}
}

func testCreateOutboxUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ch.Outbox = noopOutbox{}
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "staged"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("Outbox BeginTx count = %d, want 1", got)
	}
}

func testCreateCascadeUsesTx(t *testing.T) {
	rawDB := setupDB(t, `
		CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TEXT, updated_at TEXT);
		CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT, created_at TEXT, updated_at TEXT);
	`)
	cdb := &txCountingDB{DB: rawDB}
	reg := newTestRegistry(t)
	authors := entity.Define("authors", entity.EntityConfig{
		Table:    "authors",
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	posts := entity.Define("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "author_id", Type: schema.String},
		},
		Relations: []entity.Relation{
			{Name: "author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}, CascadeWrite: true},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	reg.add(t, authors)
	reg.add(t, posts)
	ch := NewCrudHandler(posts, cdb)
	ch.Registry = reg
	if _, err := ch.CreateOne(context.Background(), map[string]any{
		"title":  "linked",
		"author": map[string]any{"name": "Ada"},
	}); err != nil {
		t.Fatalf("CreateOne cascade: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("Cascade BeginTx count = %d, want 1", got)
	}
}

func testCreateNonAutoPKUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE codes (code TEXT PRIMARY KEY, label TEXT NOT NULL)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("codes", entity.EntityConfig{
		Table:      "codes",
		PrimaryKey: []string{"code"},
		Fields: []schema.Field{
			{Name: "code", Type: schema.String, Required: true},
			{Name: "label", Type: schema.String, Required: true},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, cdb)
	if _, err := ch.CreateOne(context.Background(), map[string]any{"code": "A1", "label": "Alpha"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("non-auto PK BeginTx count = %d, want 1", got)
	}
}

func testCreateOwnerUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT NOT NULL, user_id TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("docs", entity.EntityConfig{
		Table: "docs",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "user_id", Type: schema.String},
		},
		Scope:    &entity.ScopeConfig{OwnerField: "user_id"},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	prev := owner.GetExtractor()
	owner.SetExtractor(func(context.Context) (any, bool) { return "u1", true })
	t.Cleanup(func() { owner.SetExtractor(prev) })
	ch := NewCrudHandler(ent, cdb)
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "mine"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("OwnerField BeginTx count = %d, want 1", got)
	}
}

func testCreateTenantUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT NOT NULL, tenant_id TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("items", entity.EntityConfig{
		Table:    "items",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Scope:    &entity.ScopeConfig{MultiTenant: true},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ctx := tenant.SetTenantID(context.Background(), "t1")
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "scoped"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("MultiTenant BeginTx count = %d, want 1", got)
	}
}

func testCreateReadScopeUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "status", Type: schema.String, Default: "draft"},
		},
		Exposure: &entity.ExposureConfig{
			Public: true,
			ReadScope: &entity.ReadScopeConfig{
				Filter: []entity.RowPredicate{{Field: "status", Value: "published"}},
			},
		},
	})
	ch := NewCrudHandler(ent, cdb)
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "draft"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("ReadScope BeginTx count = %d, want 1", got)
	}
}

func testCreateAutoIncrementNullRollsBack(t *testing.T) {
	// SQLite INT PRIMARY KEY (not INTEGER PRIMARY KEY) does not alias rowid,
	// so omitting the AutoIncrement key inserts NULL and relies on
	// refuseNullKey rolling back inside inTx.
	rawDB := setupDB(t, `CREATE TABLE seq_items (id INT PRIMARY KEY, title TEXT NOT NULL)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("seq_items", entity.EntityConfig{
		Table:      "seq_items",
		PrimaryKey: []string{"id"},
		Fields: []schema.Field{
			{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
			{Name: "title", Type: schema.String, Required: true},
		},
		Exposure:  &entity.ExposureConfig{Public: true},
		Unmanaged: true,
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, cdb)
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "bad"}); err == nil {
		t.Fatalf("expected refuseNullKey error, got nil")
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("AutoIncrement BeginTx count = %d, want 1", got)
	}
	var count int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM seq_items`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("NULL-key row persisted after refuseNullKey rollback: count = %d", count)
	}
}

func testCreateBelongsToRefUsesTx(t *testing.T) {
	rawDB := setupDB(t, `
		CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, deleted_at TEXT, created_at TEXT, updated_at TEXT);
		CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT, created_at TEXT, updated_at TEXT);
	`)
	if _, err := rawDB.Exec(`INSERT INTO authors (id, name) VALUES ('a1', 'Ada')`); err != nil {
		t.Fatalf("seed author: %v", err)
	}
	cdb := &txCountingDB{DB: rawDB}
	reg := newTestRegistry(t)
	authors := entity.Define("authors", entity.EntityConfig{
		Table:    "authors",
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true}},
		Scope:    &entity.ScopeConfig{SoftDelete: true},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	posts := entity.Define("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "author_id", Type: schema.String},
		},
		Relations: []entity.Relation{
			{Name: "author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	reg.add(t, authors)
	reg.add(t, posts)
	ch := NewCrudHandler(posts, cdb)
	ch.Registry = reg
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "ref", "author_id": "a1"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("BelongsTo ref BeginTx count = %d, want 1", got)
	}
}

func testCreateAmbientTxRollback(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	tx, err := rawDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	ctx, _ := db.WithTxQueue(context.Background(), tx)
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "inside-tx"}); err != nil {
		t.Fatalf("CreateOne in ambient tx: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if got := cdb.begins.Load(); got != 0 {
		t.Fatalf("ambient tx should reuse outer tx without calling BeginTx on cdb, got %d", got)
	}
	var count int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("ambient tx rollback leaked row: count = %d", count)
	}
}

func testCreateMutatedPKUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT, code TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table: "notes",
		Fields: []schema.Field{
			{Name: "code", Type: schema.String, Required: true},
			{Name: "title", Type: schema.String, Required: true},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ch.PrimaryKey = []string{"code"}
	if _, err := ch.CreateOne(context.Background(), map[string]any{"code": "C1", "title": "mutated"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("mutated PrimaryKey BeginTx count = %d, want 1", got)
	}
}

func testCreateUploadedFilesUsesTx(t *testing.T) {
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	cdb := &txCountingDB{DB: rawDB}
	ent := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, cdb)
	ctx := WithUploadedKeys(context.Background(), "uploads/photo.png")
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "with-upload"}); err != nil {
		t.Fatalf("CreateOne: %v", err)
	}
	if got := cdb.begins.Load(); got != 1 {
		t.Fatalf("uploaded files BeginTx count = %d, want 1", got)
	}
}

type aroundInsertDB struct {
	*sql.DB
	before, after func()
}

func (d *aroundInsertDB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if !strings.HasPrefix(q, "INSERT") {
		return d.DB.QueryRowContext(ctx, q, args...)
	}
	if d.before != nil {
		d.before()
	}
	row := d.DB.QueryRowContext(ctx, q, args...)
	if d.after != nil {
		d.after()
	}
	return row
}

func simpleNotes(t *testing.T, after func()) (*CrudHandler, func() int) {
	t.Helper()
	rawDB := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	ent := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	ch := NewCrudHandler(ent, &aroundInsertDB{DB: rawDB, after: after})
	ch.Hooks = hook.NewHookRegistry()
	return ch, func() int {
		var n int
		if err := rawDB.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
}

func TestSimpleCreateOutlivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch, stored := simpleNotes(t, func() {
		cancel()
		time.Sleep(20 * time.Millisecond) // time for database/sql to act on the cancel
	})
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "kept"}); err != nil {
		t.Errorf("create canceled after its INSERT = %v with %d rows stored, want success", err, stored())
	}
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "late"}); !errors.Is(err, context.Canceled) {
		t.Errorf("create on a canceled context = %v, want context.Canceled", err)
	}
	if n := stored(); n != 1 {
		t.Errorf("rows stored = %d, want 1", n)
	}
}

func TestCreateCanceledPastTheGraceTellsTheTruth(t *testing.T) {
	t.Run("after the INSERT", func(t *testing.T) { synctest.Test(t, testCancelAfterInsert) })
	t.Run("before the INSERT", func(t *testing.T) { synctest.Test(t, testCancelBeforeInsert) })
	t.Run("database gone", func(t *testing.T) { synctest.Test(t, testCancelThenDatabaseGone) })
}

// pastGrace cancels and lets the grace run out, on synctest's clock.
func pastGrace(cancel context.CancelFunc) {
	cancel()
	time.Sleep(createSettleTime + time.Second)
	synctest.Wait()
}

func testCancelAfterInsert(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	plain, _ := simpleNotes(t, nil)
	want, err := plain.CreateOne(ctx, map[string]any{"title": "kept"})
	if err != nil {
		t.Fatal(err)
	}
	ch, stored := simpleNotes(t, func() { pastGrace(cancel) })
	got, err := ch.CreateOne(ctx, map[string]any{"title": "kept"})
	if err != nil || stored() != 1 {
		t.Fatalf("create = %v with %d rows stored, want success with 1", err, stored())
	}
	if w, g := typesByKey(want), typesByKey(got); got["title"] != "kept" || !maps.Equal(w, g) {
		t.Errorf("row = %v with types %v, want the types %v a plain create answers", got, g, w)
	}
}

func typesByKey(row map[string]any) map[string]string {
	out := make(map[string]string, len(row))
	for k, v := range row {
		out[k] = fmt.Sprintf("%T", v)
	}
	return out
}

func testCancelBeforeInsert(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch, stored := simpleNotes(t, nil)
	ch.DB.(*aroundInsertDB).before = func() { pastGrace(cancel) }
	_, err := ch.CreateOne(ctx, map[string]any{"title": "lost"})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "may be stored") || stored() != 0 {
		t.Errorf("create = %v with %d rows stored, want a plain context.Canceled with none", err, stored())
	}
}

func testCancelThenDatabaseGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch, _ := simpleNotes(t, nil)
	db := ch.DB.(*aroundInsertDB)
	db.after = func() {
		pastGrace(cancel)
		_ = db.Close()
	}
	_, err := ch.CreateOne(ctx, map[string]any{"title": "unsure"})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "may be stored") {
		t.Errorf("create = %v, want context.Canceled that says the row may be stored", err)
	}
}

func TestSimpleCreateIgnoresAHookRegisteredMidway(t *testing.T) {
	var ch *CrudHandler
	register := sync.OnceFunc(func() {
		ch.Hooks.RegisterHook(hook.AfterCreate, func(context.Context, any) error { return errors.New("refused") })
	})
	ch, stored := simpleNotes(t, func() { register() })
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "one"}); err != nil {
		t.Errorf("create with a hook registered after its INSERT = %v with %d rows stored, want success", err, stored())
	}
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "two"}); err == nil {
		t.Error("the next create ignored the hook")
	}
	if n := stored(); n != 1 {
		t.Errorf("rows stored = %d, want 1", n)
	}
}

func TestOutliveCancelStopsAfterTheGrace(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	out, stop := outliveCancel(parent, 30*time.Millisecond)
	defer stop()
	cancel()
	if out.Err() != nil {
		t.Fatal("canceled with its parent, before the grace")
	}
	select {
	case <-out.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("still running long after the grace")
	}
}

func BenchmarkSimpleCreateVsTx(b *testing.B) {
	run := func(b *testing.B, withHook bool) {
		rawDB, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			b.Fatalf("open sqlite: %v", err)
		}
		rawDB.SetMaxOpenConns(1)
		b.Cleanup(func() { _ = rawDB.Close() })
		if _, err := rawDB.Exec(`CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT, created_at TEXT, updated_at TEXT)`); err != nil {
			b.Fatalf("create table: %v", err)
		}
		ent := entity.Define("notes", entity.EntityConfig{
			Table: "notes",
			Fields: []schema.Field{
				{Name: "title", Type: schema.String, Required: true},
				{Name: "body", Type: schema.Text},
			},
			Exposure: &entity.ExposureConfig{Public: true},
		})
		ch := NewCrudHandler(ent, rawDB)
		if withHook {
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
		}
		b.ResetTimer()
		for b.Loop() {
			req := httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(`{"title":"hello","body":"world"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			ch.Create()(rec, req)
			if rec.Code != http.StatusCreated {
				b.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
		}
	}
	b.Run("simple_no_tx", func(b *testing.B) { run(b, false) })
	b.Run("hooked_in_tx", func(b *testing.B) { run(b, true) })
}
