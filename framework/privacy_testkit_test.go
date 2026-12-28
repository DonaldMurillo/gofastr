package framework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// --- SQL, file & dialect helpers ---

func openSQLiteMem(t *testing.T) *sql.DB                     { t.Helper(); return sqltest.OpenMemory(t) }
func identityExec(t *testing.T, db *sql.DB, stmts ...string) { t.Helper(); execSQL(t, db, stmts...) }
func identityCount(t *testing.T, db *sql.DB, q string) int   { t.Helper(); return queryInt(t, db, q) }
func equalStringSlices(a, b []string) bool                   { return slices.Equal(a, b) }
func countAll(t *testing.T, db *sql.DB, tbl string) int {
	return queryInt(t, db, `SELECT COUNT(*) FROM "`+tbl+`"`)
}
func countWhere(t *testing.T, db *sql.DB, tbl, col, val string) int {
	return queryInt(t, db, `SELECT COUNT(*) FROM "`+tbl+`" WHERE "`+col+`" = ?`, val)
}
func privExec(t testing.TB, db *sql.DB, q string, args ...any) {
	mustf(t, err2(db.Exec(q, args...)), "exec %q", q)
}
func privVal[T any](t testing.TB, db *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	mustf(t, db.QueryRow(q, args...).Scan(&v), "query %q", q)
	return v
}
func privStr(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	return privVal[string](t, db, q, args...)
}
func privInt64(t testing.TB, db *sql.DB, q string, args ...any) int64 {
	t.Helper()
	return privVal[int64](t, db, q, args...)
}
func regDef(app *App, name string, cfg entity.EntityConfig) error {
	return app.Registry.Register(entity.Define(name, cfg))
}
func wantIDs(t *testing.T, db *sql.DB, table string, want ...string) {
	t.Helper()
	rows := mustVal(db.Query(`SELECT id FROM "` + table + `" ORDER BY id`))(t)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		must(t, rows.Scan(&id))
		got = append(got, id)
	}
	must(t, rows.Err())
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s ids = %v, want %v", table, got, want)
	}
}
func countFold(cols []string, want string) int {
	n := 0
	for _, c := range cols {
		if strings.EqualFold(c, want) {
			n++
		}
	}
	return n
}
func pgSchema(t *testing.T, db *sql.DB, d Dialect) string {
	if d == DialectPostgres {
		return privVal[string](t, db, `SELECT current_schema()`)
	}
	return "main"
}
func forEachPG(t *testing.T, skipMsg string, fn func(t *testing.T, db *sql.DB)) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, d Dialect) {
		if d != DialectPostgres {
			t.Skip(skipMsg)
		}
		fn(t, db)
	})
}
func wantAuditDiffs(t *testing.T, db *sql.DB, want map[string]string) {
	for id, w := range want {
		checkEq(t, privVal[string](t, db, `SELECT diff FROM audit_log WHERE id = $1`, id), w, "audit "+id)
	}
}
func wantCounts(t *testing.T, db *sql.DB, table, col string, want map[string]int) {
	for val, w := range want {
		checkEq(t, countWhere(t, db, table, col, val), w, fmt.Sprintf("%s.%s=%q", table, col, val))
	}
}
func privWriteFile(t *testing.T, p string, data []byte) { must(t, os.WriteFile(p, data, 0o600)) }
func mustReadFile(t *testing.T, p string) []byte        { return mustVal(os.ReadFile(p))(t) }
func readDirFile(t *testing.T, dir, rel string) string {
	return string(mustReadFile(t, filepath.Join(dir, rel)))
}
func wantFileExists(t *testing.T, dir, rel string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
		t.Fatalf("expected %s to exist: %v", rel, err)
	}
}
func wantFileAbsent(t *testing.T, dir, rel string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
		t.Fatalf("expected %s absent, got err=%v", rel, err)
	}
}
func fileExists(dir, rel string) bool { _, err := os.Stat(filepath.Join(dir, rel)); return err == nil }

func strF(names ...string) []schema.Field {
	out := make([]schema.Field, len(names))
	for i, n := range names {
		out[i] = schema.Field{Name: n, Type: schema.String}
	}
	return out
}
func plainEnt(tbl string, cols ...string) *entity.Entity {
	return entity.Define(tbl, entity.EntityConfig{Table: tbl, Fields: strF(cols...)}.WithTimestamps(false))
}
func ownedEnt(tbl, owner string, extra ...string) *entity.Entity {
	return entity.Define(tbl, entity.EntityConfig{Table: tbl, Scope: &entity.ScopeConfig{OwnerField: owner}, Fields: strF(append([]string{owner}, extra...)...)}.WithTimestamps(false))
}
func migratedApp(t *testing.T, db *sql.DB, ents ...*entity.Entity) *App {
	t.Helper()
	app := NewApp(WithDB(db))
	for _, e := range ents {
		must(t, app.Registry.Register(e))
	}
	mustAutoMigrate(t, db, app)
	return app
}

// --- Erase stores & app fixtures ---

type recordingDeleteStore struct {
	present map[string]bool
	failOn  string
}

func newRecordingStore(keys ...string) *recordingDeleteStore {
	s := &recordingDeleteStore{present: make(map[string]bool, len(keys))}
	for _, k := range keys {
		s.present[k] = true
	}
	return s
}
func (s *recordingDeleteStore) Save(_ context.Context, key string, _ io.Reader) error {
	s.present[key] = true
	return nil
}
func (s *recordingDeleteStore) Exists(_ context.Context, key string) (bool, error) {
	return s.present[key], nil
}
func (s *recordingDeleteStore) Delete(_ context.Context, key string) error {
	if key == s.failOn {
		return errors.New("storage unavailable")
	}
	delete(s.present, key)
	return nil
}
func (s *recordingDeleteStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if !s.present[key] {
		return nil, upload.ErrNotFound
	}
	return io.NopCloser(strings.NewReader("")), nil
}

type deleteLog struct {
	upload.Storage
	mu   sync.Mutex
	keys []string
}

func (d *deleteLog) Delete(ctx context.Context, key string) error {
	d.mu.Lock()
	d.keys = append(d.keys, key)
	d.mu.Unlock()
	return d.Storage.Delete(ctx, key)
}

type fakeStore struct {
	items   map[string]int
	calls   []string
	fail    error
	checkDB func() int
	rowsAt  []int
}

func (f *fakeStore) erase(_ context.Context, userID string, dryRun bool) (int, error) {
	prefix := "erase:"
	if dryRun {
		prefix = "dry:"
	}
	f.calls = append(f.calls, prefix+userID)
	if f.checkDB != nil {
		f.rowsAt = append(f.rowsAt, f.checkDB())
	}
	if f.fail != nil {
		return 0, f.fail
	}
	n := f.items[userID]
	if !dryRun {
		delete(f.items, userID)
	}
	return n, nil
}

func storeEraseApp(t *testing.T) (*App, *fakeStore) {
	t.Helper()
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	db := openTestDB(t, migrate.DialectSQLite)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id")}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, `INSERT INTO notes (id, owner_id) VALUES ('n1','u1'), ('n2','u2')`)
	store := &fakeStore{items: map[string]int{"u1": 3, "u2": 1}, checkDB: func() int { return queryInt(t, db, `SELECT COUNT(*) FROM notes WHERE owner_id = 'u1'`) }}
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "files", Source: "test", Erase: store.erase})
	return app, store
}
func usersWithProfiles(t *testing.T, db *sql.DB, store *recordingDeleteStore) *App {
	return usersWithProfilesAt(t, db, store, "users")
}
func usersWithProfilesAt(t *testing.T, db *sql.DB, store *recordingDeleteStore, eraserTable string) *App {
	t.Helper()
	datexport.Reset(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware(), WithFileStorage(store))
	app.Entity("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{{Name: "login", Type: schema.String}, {Name: "avatar", Type: schema.Image}}}.WithTimestamps(false))
	app.Entity("profiles", entity.EntityConfig{Table: "profiles", Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "photo", Type: schema.Image}}, Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id").OnDeleteAction(entity.OnDeleteCascade)}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{})
	datexport.RegisterEraser(datexport.DataEraser{Name: "users", Source: "test", Table: eraserTable, Column: "login", Mode: datexport.EraseDelete})
	return app
}
func seedUsersProfiles(t *testing.T, db *sql.DB, p2Photo, extraAudit string) {
	execSQL(t, db,
		`INSERT INTO users (id, login, avatar) VALUES ('i1','u1','av/u1.png'), ('i2','u2',NULL)`,
		`INSERT INTO profiles (id, user_id, photo) VALUES ('p1','i1','ph/u1.png'), ('p2','i2',`+p2Photo+`)`,
		`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('r0','users','create','i1','admin','2024-01-01T00:00:00Z','{"new":{"login":"u1"}}'), ('r1','profiles','create','p1','admin','2024-01-01T00:00:00Z','{"new":{"photo":"ph/u1.png"}}')`+extraAudit)
}
func assertUsersProfilesErased(t *testing.T, db *sql.DB, rep EraseReport) {
	wantTableIDs(t, db, "users", "i2")
	wantTableIDs(t, db, "profiles", "p2")
	profiles, _ := cascadeResult(rep, "profiles")
	checkEq(t, batteryRows(rep, "users"), 1)
	checkEq(t, profiles.RowsAffected, 1)
}
func newUsersApp(t *testing.T, db *sql.DB, store *recordingDeleteStore) *App {
	t.Helper()
	datexport.Reset(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware(), WithFileStorage(store))
	app.Entity("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{{Name: "email", Type: schema.String}, {Name: "avatar", Type: schema.Image}}}.WithTimestamps(false))
	app.Entity("bios", entity.EntityConfig{Table: "bios", Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "body", Type: schema.String}, {Name: "photo", Type: schema.Image}}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{})
	datexport.RegisterEraser(datexport.DataEraser{Name: "users", Source: "test", Table: "users", Column: "id", Mode: datexport.EraseDelete})
	datexport.RegisterEraser(datexport.DataEraser{Name: "bios", Source: "test", Table: "bios", Column: "user_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{"body", "photo"}})
	return app
}
func newListsApp(t *testing.T, db *sql.DB) *App {
	return migratedApp(t, db, ownedEnt("lists", "owner_id"),
		entity.Define("items", entity.EntityConfig{Table: "items", Fields: strF("list_id"), Relations: []entity.Relation{entity.BelongsTo("list", "lists", "list_id")}}.WithTimestamps(false)),
		entity.Define("item_notes", entity.EntityConfig{Table: "item_notes", Fields: strF("item_id"), Relations: []entity.Relation{entity.BelongsTo("item", "items", "item_id")}}.WithTimestamps(false)))
}
func newRestrictApp(t *testing.T, db *sql.DB, action entity.OnDeleteAction) *App {
	return migratedApp(t, db, ownedEnt("lists", "owner_id"),
		entity.Define("tasks", entity.EntityConfig{Table: "tasks", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "list_id"), Relations: []entity.Relation{entity.BelongsTo("list", "lists", "list_id").OnDeleteAction(action)}}.WithTimestamps(false)))
}

var restrictActions = []entity.OnDeleteAction{entity.OnDeleteRestrict, entity.OnDeleteNoAction}

func newPivotApp(t *testing.T, db *sql.DB) *App {
	return migratedApp(t, db,
		entity.Define("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}}.WithTimestamps(false)),
		plainEnt("tags", "name"))
}
func newEraseTestApp(t *testing.T) (*App, *sql.DB) {
	db := openSQLiteMem(t)
	return migratedApp(t, db,
		entity.Define("documents", entity.EntityConfig{Table: "documents", Scope: &entity.ScopeConfig{OwnerField: "owner_id", SoftDelete: true, MultiTenant: true}, Fields: strF("title", "owner_id")}),
		entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("body", "owner_id")}),
		entity.Define("tags", entity.EntityConfig{Table: "tags", Fields: strF("name")})), db
}
func seedFullEraseFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db,
		`CREATE TABLE auth_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL)`,
		`CREATE TABLE auth_sessions (id TEXT PRIMARY KEY, token TEXT NOT NULL, user_id TEXT NOT NULL, expires_at TEXT)`,
		`CREATE TABLE user_prefs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, pref_value TEXT NOT NULL)`)
	mustf(t, EnsureAuditTable(db, ""), "EnsureAuditTable")
	execSQL(t, db,
		`INSERT INTO documents (id, title, owner_id, tenant_id, created_at, updated_at, deleted_at) VALUES ('d1','Doc One','u1','t1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z',NULL), ('d1b','Doc One softdel','u1','t1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z','2024-01-05T00:00:00Z'), ('d2','Doc Two','u2','t2','2024-01-03T00:00:00Z','2024-01-04T00:00:00Z',NULL)`,
		`INSERT INTO notes (id, body, owner_id, created_at, updated_at) VALUES ('n1','hello','u1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z'), ('n2','world','u2','2024-01-03T00:00:00Z','2024-01-04T00:00:00Z')`,
		`INSERT INTO tags (id, name, created_at, updated_at) VALUES ('g1','go','2024-02-01T00:00:00Z','2024-02-02T00:00:00Z')`,
		`INSERT INTO auth_users (id, email) VALUES ('u1','u1@example.com'),('u2','u2@example.com')`,
		`INSERT INTO auth_sessions (id, token, user_id, expires_at) VALUES ('s1','tok1','u1','2024-01-01T00:00:00Z'),('s1b','tok1b','u1','2024-01-01T00:00:00Z'),('s2','tok2','u2','2024-01-01T00:00:00Z')`,
		`INSERT INTO user_prefs (id, user_id, pref_value) VALUES ('p1','u1','secret-pref-1'),('p2','u2','secret-pref-2')`,
		`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at) VALUES ('a1','auth','login.succeeded','u1','u1','2024-01-01T00:00:00Z'), ('a2','auth','logout','u1','u1','2024-01-01T00:00:00Z'), ('a3','documents','create','d2','u2','2024-01-03T00:00:00Z'), ('a4','system','startup','-','','2024-01-01T00:00:00Z')`)
}
func eraseProfilesEntity(t *testing.T, app *App) {
	t.Helper()
	mustOK(t, app.Registry.Register(entity.Define("profiles", entity.EntityConfig{Table: "profiles", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "avatar", Type: schema.Image}, {Name: "avatar_variants", Type: schema.JSON}, {Name: "owner_id", Type: schema.String}}})))
	mustAutoMigrate(t, app.DB, app)
	mustf(t, EnsureAuditTable(app.DB, ""), "EnsureAuditTable")
}
func newProfilesEraseApp(t *testing.T, opts ...AppOption) (*App, *sql.DB) {
	datexport.Reset(t)
	db := openSQLiteMem(t)
	app := NewApp(append([]AppOption{WithDB(db)}, opts...)...)
	eraseProfilesEntity(t, app)
	return app, db
}
func seedProfile(t *testing.T, db *sql.DB, avatar, variants string) {
	privExec(t, db, `INSERT INTO profiles (id, avatar, avatar_variants, owner_id, created_at, updated_at) VALUES ('p1', ?, ?, 'u1', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`, avatar, variants)
}
func sharedKeysApp(t *testing.T) *App {
	return migratedApp(t, openSQLiteMem(t), entity.Define("profiles", entity.EntityConfig{Table: "profiles", Fields: []schema.Field{{Name: "avatar", Type: schema.Image}, {Name: "avatar_variants", Type: schema.JSON}}}))
}
func eraseBattery(rep EraseReport, name string) (EraseTableResult, bool) {
	for _, b := range rep.Batteries {
		if b.Name == name {
			return b, true
		}
	}
	return EraseTableResult{}, false
}
func batteryRows(rep EraseReport, name string) int {
	if b, ok := eraseBattery(rep, name); ok {
		return b.RowsAffected
	}
	return -1
}
func cascadeResult(rep EraseReport, table string) (EraseTableResult, bool) {
	for _, r := range rep.Cascaded {
		if r.Table == table {
			return r, true
		}
	}
	return EraseTableResult{}, false
}
func wantStoreRows(t *testing.T, rep EraseReport, name string, want int) {
	for _, st := range rep.Stores {
		if st.Name == name {
			wantEq(t, st.RowsAffected, want, "store "+name)
		}
	}
}
func eraseBoth(t *testing.T, app *App, user string) EraseReport {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dry := mustVal(app.EraseUserData(ctx, user, WithEraseDryRun()))(t)
	rep := mustVal(app.EraseUserData(ctx, user))(t)
	checkEq(t, dry.TotalErased(), rep.TotalErased(), "dry vs erase")
	return rep
}
func mustErase(t *testing.T, app *App, user string, opts ...EraseOption) EraseReport {
	return mustVal(app.EraseUserData(context.Background(), user, opts...))(t)
}
func eraseErr(app *App, user string, opts ...EraseOption) error {
	return err2(app.EraseUserData(context.Background(), user, opts...))
}
func wantEraseAndDryErr(t *testing.T, app *App, user string) {
	wantErr(t, eraseErr(app, user))
	wantErr(t, eraseErr(app, user, WithEraseDryRun()))
}
func regEraser(t *testing.T, e datexport.DataEraser) {
	datexport.RegisterEraser(e)
	t.Cleanup(func() { datexport.UnregisterEraser(e.Name) })
}
func regExporter(t *testing.T, e datexport.DataExporter) {
	datexport.Register(e)
	t.Cleanup(func() { datexport.Unregister(e.Name) })
}
func regEmailResolver() {
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email"})
}
func regEmailEraser() {
	datexport.RegisterEraser(datexport.DataEraser{Name: "auth_users", Source: "auth", Table: "auth_users", Column: "id", Mode: datexport.EraseDelete})
}

// --- Identity & retention helpers ---

func newIdentityEraseApp(t *testing.T) (*App, *sql.DB) {
	db := openSQLiteMem(t)
	return NewApp(WithDB(db)), db
}
func newMagicLinkDB(t *testing.T, stmts ...string) (*App, *sql.DB) {
	app, db := newIdentityEraseApp(t)
	execSQL(t, db, append([]string{`CREATE TABLE auth_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL)`, `CREATE TABLE magic_link_tokens (token TEXT PRIMARY KEY, email TEXT NOT NULL, expires_at BIGINT NOT NULL)`}, stmts...)...)
	return app, db
}
func newMagicLinkApp(t *testing.T, stmts ...string) (*App, *sql.DB) {
	app, db := newMagicLinkDB(t, stmts...)
	datexport.Reset(t)
	regEmailResolver()
	regEmailEraser()
	datexport.RegisterEraser(datexport.DataEraser{Name: "magic_link_tokens", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail})
	return app, db
}
func regStore(t *testing.T, s datexport.StoreEraser) {
	_, unreg := datexport.RegisterStoreEraser(s)
	t.Cleanup(unreg)
}
func regResolvedStore(t *testing.T, name string, fn func(context.Context, datexport.ErasedUser, bool) (int, error)) {
	regStore(t, datexport.StoreEraser{Name: name, Source: "test", EraseResolved: fn})
}
func captureResolvedStore(t *testing.T, name string) *[]datexport.ErasedUser {
	var got []datexport.ErasedUser
	regResolvedStore(t, name, func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
		got = append(got, u)
		return 0, nil
	})
	return &got
}
func failResolvedStore(t *testing.T, name, msg string) {
	regResolvedStore(t, name, func(context.Context, datexport.ErasedUser, bool) (int, error) { return 0, errors.New(msg) })
}
func flakyResolvedStore(t *testing.T, name string, fail *bool) *[]datexport.ErasedUser {
	var got []datexport.ErasedUser
	regResolvedStore(t, name, func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
		got = append(got, u)
		if *fail {
			return 0, errors.New("down")
		}
		return 0, nil
	})
	return &got
}
func advanceClockStore(t *testing.T, name string, clock *time.Time, at time.Time) {
	regResolvedStore(t, name, func(context.Context, datexport.ErasedUser, bool) (int, error) { *clock = at; return 0, nil })
}
func recordEmailAndAdvance(t *testing.T, name string, clock *time.Time, at time.Time) *[]string {
	var got []string
	regResolvedStore(t, name, func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
		e, _ := u.Identity(datexport.IdentityEmail)
		got = append(got, e)
		*clock = at
		return 0, nil
	})
	return &got
}
func wantEmailAbsent(t *testing.T, u datexport.ErasedUser, msg string) {
	_, ok := u.Identity(datexport.IdentityEmail)
	wantFalsef(t, ok, "%s: %+v", msg, u)
}
func wantEmailEq(t *testing.T, u datexport.ErasedUser, want string) {
	e, ok := u.Identity(datexport.IdentityEmail)
	wantTruef(t, ok && e == want, "got %+v, want email %q", u, want)
}
func seedRetention(t *testing.T, db *sql.DB, tenant, user, store, email string, expires time.Time) {
	seedRetentionKind(t, db, tenant, user, store, datexport.IdentityEmail, email, expires)
}
func seedRet(t *testing.T, db *sql.DB, store, email string, d time.Duration) {
	seedRetention(t, db, "", "u1", store, email, time.Now().Add(d))
}
func countRet(t *testing.T, db *sql.DB, col, val string) int {
	return countWhere(t, db, eraseIdentitiesTable, col, val)
}
func seedRetentionKind(t *testing.T, db *sql.DB, tenant, user, store string, kind datexport.IdentityKind, value string, expires time.Time) {
	execSQL(t, db, eraseIdentitiesDDL)
	privExec(t, db, `INSERT INTO `+eraseIdentitiesTable+` (tenant, user_id, store, kind, value, expires_at) VALUES (?, ?, ?, ?, ?, ?)`, tenant, user, "4:test/"+store, int64(kind), value, expires.Unix())
}
func fakeRetentionClock(t *testing.T, at time.Time) *time.Time {
	now, old := at, retentionNow
	retentionNow = func() time.Time { return now }
	t.Cleanup(func() { retentionNow = old })
	return &now
}
func withHeldCheckFault(t *testing.T, fn func() error) {
	heldCheckFault = fn
	t.Cleanup(func() { heldCheckFault = nil })
}
func waitRetainedCleared(t *testing.T, db *sql.DB, user, msg string) {
	for deadline := time.Now().Add(5 * time.Second); countRet(t, db, "user_id", user) != 0; time.Sleep(10 * time.Millisecond) {
		wantFalse(t, time.Now().After(deadline), msg)
	}
}

type retentionProbeConnector func(context.Context) (driver.Conn, error)

func (c retentionProbeConnector) Connect(ctx context.Context) (driver.Conn, error) { return c(ctx) }
func (retentionProbeConnector) Driver() driver.Driver                              { return nil }

type retentionSweepProbe struct {
	entered, release chan struct{}
	once             sync.Once
}

func newRetentionSweepProbe(t *testing.T) (*retentionSweepProbe, *sql.DB) {
	p := &retentionSweepProbe{entered: make(chan struct{}), release: make(chan struct{})}
	db := sql.OpenDB(p)
	t.Cleanup(func() { _ = db.Close() })
	return p, db
}
func newBootSweepApp(db *sql.DB) *App {
	app := NewApp(WithoutAutoMigrate(), WithoutDefaultMiddleware())
	app.WithSeed(func(context.Context) error { app.DB = db; return nil })
	return app
}
func (p *retentionSweepProbe) Connect(context.Context) (driver.Conn, error) {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	return nil, errors.New("no such function: version")
}
func (*retentionSweepProbe) Driver() driver.Driver { return nil }

const phoneKind datexport.IdentityKind = 9

func seedTwoEmailsAndPhone(t *testing.T, db *sql.DB, phoneExpires time.Time) {
	datexport.RegisterIdentityResolver(phoneKind, datexport.DataIdentityResolver{Table: "auth_phones", IDColumn: "id", ValueColumn: "phone"})
	seedRet(t, db, "s", "a@x.test", time.Hour)
	seedRet(t, db, "s", "b@x.test", time.Hour)
	seedRetentionKind(t, db, "", "u1", "s", phoneKind, "+15550100", phoneExpires)
}

// --- Upload / member / misc erase helpers ---

func uploadAvatar(t *testing.T, store upload.Storage, content, filename string) string {
	return mustVal(file.ProcessFileField(context.Background(), store, strings.NewReader(content), filename, "profiles", "avatar"))(t).StorageRef
}
func serveUpload(t *testing.T, store upload.Storage, key string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("/uploads/{key...}", upload.ServeHandler(store))
	return serveReq(t, mux, http.MethodGet, "/uploads/"+key, nil)
}
func resetMembers(t *testing.T, db *sql.DB, table, members string) {
	execSQL(t, db, `DELETE FROM `+table)
	privExec(t, db, `INSERT INTO `+table+` VALUES ('a', $1)`, members)
}
func readMembers(t *testing.T, db *sql.DB, table string) []string {
	return unmarshalJSON[[]string](t, []byte(privVal[string](t, db, `SELECT users FROM `+table+` WHERE key = 'a'`)))
}
func wantMembersRows(t *testing.T, db *sql.DB, table string, want map[string][]string) {
	for key, members := range want {
		got := unmarshalJSON[[]string](t, []byte(privVal[string](t, db, `SELECT users FROM `+table+` WHERE key = $1`, key)))
		checkTruef(t, slices.Equal(got, members), "%s = %v, want %v", key, got, members)
	}
}
func eraseOwnerTable(t *testing.T, table, ownerCol string) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedApp(t, db, ownedEnt(table, ownerCol))
		execSQL(t, db, `INSERT INTO `+table+` (id, `+ownerCol+`) VALUES ('a','u1'), ('b','u2')`)
		mustErase(t, app, "u1")
		wantTableIDs(t, db, table, "b")
	})
}

// --- Export & restore fixtures ---

func newExportTestApp(t *testing.T) (*App, *sql.DB) {
	db := openSQLiteMem(t)
	return newExportTestAppOn(t, db), db
}
func newExportTestAppOn(t *testing.T, db *sql.DB) *App {
	return migratedApp(t, db,
		entity.Define("documents", entity.EntityConfig{Table: "documents", Scope: &entity.ScopeConfig{OwnerField: "owner_id", SoftDelete: true, MultiTenant: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "body", Type: schema.Text}, {Name: "owner_id", Type: schema.String}, {Name: "views", Type: schema.Int}, {Name: "internal_note", Type: schema.String, Hidden: true}}}),
		entity.Define("tags", entity.EntityConfig{Table: "tags", Fields: strF("name")}))
}
func seedExportRows(t *testing.T, db *sql.DB) {
	execSQL(t, db,
		`INSERT INTO documents (id, title, body, owner_id, views, internal_note, created_at, updated_at, tenant_id, deleted_at) VALUES ('d1','Doc One','alpha','u1',5,'secret-1','2024-01-01T00:00:00.000000Z','2024-01-02T00:00:00.000000Z','t1',NULL), ('d2','Doc Two','beta','u2',9,'secret-2','2024-01-03T00:00:00.000000Z','2024-01-04T00:00:00.000000Z','t2','2024-01-05T00:00:00.000000Z')`,
		`INSERT INTO tags (id, name, created_at, updated_at) VALUES ('g1','go','2024-02-01T00:00:00.000000Z','2024-02-02T00:00:00.000000Z')`)
}
func fixedExportTime() time.Time { return time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC) }
func mustImport(t *testing.T, app *App, dir string) {
	mustf(t, app.ImportData(context.Background(), dir), "ImportData")
}
func importErr(app *App, dir string) error { return app.ImportData(context.Background(), dir) }
func exportErr(app *App, dir string, opts ...ExportOption) error {
	return app.ExportData(context.Background(), dir, opts...)
}
func exportToDir(t *testing.T, app *App, opts ...ExportOption) string {
	dir := t.TempDir()
	mustf(t, app.ExportData(context.Background(), dir, opts...), "ExportData")
	return dir
}
func roundTripExport(t *testing.T, app *App, db *sql.DB, tables []string, opts ...ExportOption) string {
	dir := exportToDir(t, app, opts...)
	for _, tbl := range tables {
		execSQL(t, db, `DELETE FROM `+tbl)
	}
	mustImport(t, app, dir)
	return dir
}
func newExportedFixture(t *testing.T) (*App, *sql.DB, string) {
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	return app, db, exportToDir(t, app, WithExportTime(fixedExportTime()))
}
func readManifest(t *testing.T, dir string) exportManifest {
	return unmarshalJSON[exportManifest](t, mustReadFile(t, filepath.Join(dir, "manifest.json")))
}
func writeManifest(t *testing.T, dir string, m exportManifest) {
	sort.Slice(m.Entities, func(i, j int) bool { return m.Entities[i].Name < m.Entities[j].Name })
	must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), mustVal(json.MarshalIndent(m, "", "  "))(t), 0o644))
}
func patchManifestEntity(t *testing.T, dir, name string, fn func(*manifestEntry)) {
	m := readManifest(t, dir)
	for i := range m.Entities {
		if m.Entities[i].Name == name {
			fn(&m.Entities[i])
		}
	}
	writeManifest(t, dir, m)
}
func manifestEntryByName(t *testing.T, dir, name string) (manifestEntry, bool) {
	for _, e := range readManifest(t, dir).Entities {
		if e.Name == name {
			return e, true
		}
	}
	return manifestEntry{}, false
}
func corruptExportFile(t *testing.T, dir, name string, data []byte) {
	must(t, os.WriteFile(filepath.Join(dir, name+".ndjson"), data, 0o644))
	sum := sha256Hex(data)
	patchManifestEntity(t, dir, name, func(e *manifestEntry) { e.SHA256 = sum })
}
func readAllRows(t *testing.T, db *sql.DB, table string, cols []string) []map[string]any {
	return mustVal(rawReadAll(context.Background(), db, migrate.DialectSQLite, table, cols, []string{"id"}, 1000))(t)
}
func entityColumns(t *testing.T, app *App, name string) []string {
	ent := mustVal(app.Registry.Get(name))(t)
	cols := make([]string, 0, len(ent.GetFields()))
	for _, f := range ent.GetFields() {
		cols = append(cols, f.Name)
	}
	return cols
}
func withoutModuleState(es []manifestEntry) []manifestEntry {
	return slices.DeleteFunc(slices.Clone(es), func(e manifestEntry) bool { return e.Source == "modules" || e.Source == "processmodules" })
}
func readArchiveRows(t *testing.T, dir, name string) []map[string]any {
	return mustVal(readNDJSON(filepath.Join(dir, name+".ndjson")))(t)
}
func exportRows(t *testing.T, dir, name string) int { return len(readArchiveRows(t, dir, name)) }
func manifestRows(t *testing.T, dir, name string) (rows, entries int) {
	for _, e := range readManifest(t, dir).Entities {
		if e.Name == name {
			rows, entries = e.RowCount, entries+1
		}
	}
	return rows, entries
}
func rawTableApp(name, sqliteDDL, pgDDL string, cols ...string) func(t *testing.T, db *sql.DB) *App {
	return func(t *testing.T, db *sql.DB) *App {
		ddl := sqliteDDL
		if migrate.DetectDialect(db) == migrate.DialectPostgres {
			ddl = pgDDL
		}
		execSQL(t, db, ddl)
		regExporter(t, datexport.DataExporter{Name: name, Source: "testbattery", Table: name, PrimaryKey: "id", Columns: cols})
		return NewApp(WithDB(db))
	}
}
func forEachRestore(t *testing.T, build func(*testing.T, *sql.DB) *App, seed func(*testing.T, *sql.DB), check func(*testing.T, *sql.DB, migrate.Dialect)) {
	for _, d := range testdb.Dialects {
		t.Run(string(d), func(t *testing.T) {
			src := testdb.Open(t, d)
			srcApp := build(t, src)
			seed(t, src)
			dir := exportToDir(t, srcApp, WithExportTime(fixedExportTime()))
			dst := testdb.Open(t, d)
			mustImport(t, build(t, dst), dir)
			check(t, dst, d)
		})
	}
}
func newBlogApp(t *testing.T, db *sql.DB) *App {
	return migratedApp(t, db, plainEnt("posts", "title"),
		entity.Define("comments", entity.EntityConfig{Table: "comments", Fields: strF("post_id", "parent_id"), Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id"), entity.BelongsTo("parent", "comments", "parent_id")}}.WithTimestamps(false)))
}
func newCycleApp(t *testing.T, db *sql.DB) *App {
	app := NewApp(WithDB(db))
	mustOK(t, app.Registry.Register(entity.Define("a_side", entity.EntityConfig{Table: "a_side", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "b_id"), Relations: []entity.Relation{entity.BelongsTo("b", "b_side", "b_id")}}.WithTimestamps(false))))
	mustOK(t, app.Registry.Register(entity.Define("b_side", entity.EntityConfig{Table: "b_side", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "a_id"), Relations: []entity.Relation{entity.BelongsTo("a", "a_side", "a_id")}}.WithTimestamps(false))))
	if migrate.DetectDialect(db) == migrate.DialectPostgres {
		execSQL(t, db, `CREATE TABLE a_side (id TEXT PRIMARY KEY, owner_id TEXT, b_id TEXT)`, `CREATE TABLE b_side (id TEXT PRIMARY KEY, owner_id TEXT, a_id TEXT REFERENCES a_side(id))`, `ALTER TABLE a_side ADD FOREIGN KEY (b_id) REFERENCES b_side(id)`)
		return app
	}
	mustAutoMigrate(t, db, app)
	return app
}
func seedCycle(t *testing.T, db *sql.DB) {
	execSQL(t, db, `INSERT INTO a_side (id, owner_id, b_id) VALUES ('a1','u1',NULL)`, `INSERT INTO b_side (id, owner_id, a_id) VALUES ('b1','u1','a1')`, `UPDATE a_side SET b_id = 'b1' WHERE id = 'a1'`)
}
func newCountersApp(t *testing.T, db *sql.DB) *App {
	return migratedApp(t, db, entity.Define("counters", entity.EntityConfig{Table: "counters", Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, {Name: "label", Type: schema.String}}}.WithTimestamps(false)))
}
func seedSerialRows(t *testing.T, db *sql.DB, table string) {
	execSQL(t, db, `INSERT INTO `+table+` (label) VALUES ('a')`, `INSERT INTO `+table+` (label) VALUES ('b')`, `INSERT INTO `+table+` (label) VALUES ('c')`)
}
func nextSerialIDFollowsRestore(t *testing.T, dst *sql.DB, table string) {
	checkEq(t, privVal[int64](t, dst, `INSERT INTO `+table+` (label) VALUES ('next') RETURNING id`), int64(4), "next id")
}
func timeTextApp(t *testing.T) (*App, *sql.DB) {
	db := openSQLiteMem(t)
	app := migratedApp(t, db, entity.Define("events", entity.EntityConfig{Table: "events", Fields: []schema.Field{{Name: "at", Type: schema.Timestamp}, {Name: "day", Type: schema.Date}}}.WithTimestamps(false)))
	execSQL(t, db, `CREATE TABLE leases (id TEXT PRIMARY KEY, expires_at DATETIME, renewed_at TIMESTAMP, due DATE, ticks DATETIME, stamp DATETIME)`, `CREATE TABLE beats (id TEXT, at DATETIME)`)
	regExporter(t, datexport.DataExporter{Name: "leases", Source: "test", Table: "leases", PrimaryKey: "id", Columns: []string{"id", "expires_at", "renewed_at", "due", "ticks", "stamp"}})
	regExporter(t, datexport.DataExporter{Name: "beats", Source: "test", Table: "beats", Columns: []string{"id", "at"}})
	return app, db
}
func storedText(t *testing.T, db *sql.DB, table, c string) map[string]string {
	rows := mustVal(db.Query(`SELECT id, CAST(` + c + ` AS TEXT) FROM ` + table))(t)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var v sql.NullString
		must(t, rows.Scan(&id, &v))
		out[id] = v.String
	}
	must(t, rows.Err())
	return out
}

type recordingExec struct{ stmts []string }

func (r *recordingExec) ExecContext(_ context.Context, q string, args ...any) (sql.Result, error) {
	for _, a := range args {
		q += " | " + a.(string)
	}
	r.stmts = append(r.stmts, q)
	return nil, nil
}

type exportHomeComp struct{}

func (exportHomeComp) Render() render.HTML { return render.HTML("<main>home</main>") }
func newStaticSiteApp(name string, opts ...AppOption) *App {
	site := coreapp.NewApp(name)
	site.Register("/", &exportHomeComp{}, nil)
	return NewApp(append([]AppOption{WithoutDefaultMiddleware()}, opts...)...).Mount(uihost.New(site))
}
func staticExportDir(t *testing.T, name string, opts ...AppOption) string {
	dir := t.TempDir()
	mustf(t, newStaticSiteApp(name, opts...).ExportStatic(context.Background(), dir, ""), "ExportStatic")
	return dir
}
func startExportAndWait(t *testing.T, app *App) {
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		mustf(t, err, "Start")
	case <-time.After(30 * time.Second):
		_ = app.Shutdown(context.Background())
		t.Fatal("Start served instead of exporting")
	}
}

// --- Concurrent snapshot export helpers (decomposed to keep gocognit <= 15) ---

func seedBlogRows(t *testing.T, db *sql.DB, rows int) {
	tx := mustVal(db.BeginTx(context.Background(), nil))(t)
	for i := range rows {
		id := fmt.Sprintf("s%04d", i)
		must(t, err2(tx.Exec(`INSERT INTO posts (id, title) VALUES ($1, 't')`, id)))
		must(t, err2(tx.Exec(`INSERT INTO comments (id, post_id) VALUES ($1, $2)`, "c-"+id, id)))
	}
	must(t, tx.Commit())
}
func insertPostWithComment(ctx context.Context, db *sql.DB, id string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO posts (id, title) VALUES ($1, 't')`, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`INSERT INTO comments (id, post_id) VALUES ($1, $2)`, "z-"+id, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
func startBlogWriter(ctx context.Context, db *sql.DB) func() error {
	var stop atomic.Bool
	var wg sync.WaitGroup
	var writeErr error
	var readyOnce sync.Once
	committed := make(chan struct{})
	signalReady := func() { readyOnce.Do(func() { close(committed) }) }
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer signalReady()
		for n := 0; n < 999999 && !stop.Load(); n++ {
			if err := insertPostWithComment(ctx, db, fmt.Sprintf("a%06d", 999999-n)); err != nil {
				writeErr = err
				return
			}
			signalReady()
		}
	}()
	<-committed
	return func() error { stop.Store(true); wg.Wait(); return writeErr }
}
func exportWhileWriting(t *testing.T, db *sql.DB, rows int) {
	app := newBlogApp(t, db)
	seedBlogRows(t, db, rows)
	stopWriter := startBlogWriter(context.Background(), db)
	dir := t.TempDir()
	err := app.ExportData(context.Background(), dir, WithExportPageSize(1))
	writeErr := stopWriter()
	mustf(t, err, "ExportData")
	mustf(t, writeErr, "writer")
	posts := map[string]bool{}
	for _, r := range readArchiveRows(t, dir, "posts") {
		posts[r["id"].(string)] = true
	}
	for _, r := range readArchiveRows(t, dir, "comments") {
		if pid, _ := r["post_id"].(string); pid != "" && !posts[pid] {
			t.Fatalf("the archive holds comment %v of post %q, which it does not hold", r["id"], pid)
		}
	}
}
