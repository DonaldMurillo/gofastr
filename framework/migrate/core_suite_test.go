package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
)

// CaptureSlog is captureMigrateSlog for the tests in migrate_test.
var CaptureSlog = captureMigrateSlog

// ---- Shared internal test helpers ----

func rawEnt(name, table string, fields []schema.Field, rels []entity.Relation, pk string) *entity.Entity {
	ts := false
	e := &entity.Entity{Config: entity.EntityConfig{
		Name: name, Table: table, Fields: fields, Relations: rels, Timestamps: &ts,
		Scope: &entity.ScopeConfig{}, Pagination: &entity.PaginationConfig{}, Exposure: &entity.ExposureConfig{},
	}}
	if pk != "" {
		e.Config.PrimaryKey = []string{pk}
	}
	return e
}

func seededEnt(name string, seed func(context.Context, *sql.DB) error) *entity.Entity {
	e := rawEnt(name, name, []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	e.Config.Seed = seed
	return e
}

type testReg map[string]*entity.Entity

func (r testReg) All() map[string]*entity.Entity { return r }
func (r testReg) AllSorted() []*entity.Entity {
	names := make([]string, 0, len(r))
	for n := range r {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]*entity.Entity, 0, len(r))
	for _, n := range names {
		out = append(out, r[n])
	}
	return out
}
func (r testReg) Get(name string) (*entity.Entity, error) {
	if e, ok := r[name]; ok {
		return e, nil
	}
	return nil, errors.New("not found")
}

type multiVersionRegistry []*entity.Entity

func (m multiVersionRegistry) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(m))
	for _, e := range m {
		out[e.Config.Name] = e
	}
	return out
}
func (m multiVersionRegistry) AllSorted() []*entity.Entity { return m }
func (m multiVersionRegistry) Get(name string) (*entity.Entity, error) {
	for _, e := range m {
		if e.Config.Name == name {
			return e, nil
		}
	}
	return nil, errors.New("not found")
}

type unsortedRegistry []*entity.Entity

func (r unsortedRegistry) All() map[string]*entity.Entity { return multiVersionRegistry(r).All() }
func (r unsortedRegistry) AllSorted() []*entity.Entity    { return r }
func (r unsortedRegistry) Get(name string) (*entity.Entity, error) {
	return multiVersionRegistry(r).Get(name)
}

func mock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db, m
}

func sweepDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "sweep.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openMigrateSQLite(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func sweepPG(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dsn := os.Getenv(pgtest.DSNEnv)
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	name := fmt.Sprintf("sweep_%d", time.Now().UnixNano())
	sweepExec(t, db, "CREATE SCHEMA "+name, "SET search_path TO "+name)
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + name + " CASCADE"); _ = db.Close() })
	return db, name
}

func sweepExec(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func sweepColumns(t *testing.T, db *sql.DB, table string) map[string]string {
	t.Helper()
	cols, err := ReadLiveColumnsSQLite(context.Background(), db, table)
	if err != nil {
		t.Fatal(err)
	}
	return cols
}

func captureMigrateSlog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev); _ = io.Discard })
	return &buf
}

func sqliteHasObject(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	return countRow(t, db, "SELECT COUNT(*) FROM sqlite_master WHERE name = ?", name) > 0
}

func panics(f func()) (did bool) {
	defer func() { did = recover() != nil }()
	f()
	return false
}

func expectSQLiteDialect(m sqlmock.Sqlmock) {
	m.ExpectQuery("SELECT version").WillReturnError(errors.New("no such function"))
}

func expectSQLiteMigrateLease(m sqlmock.Sqlmock) {
	m.ExpectExec(`CREATE TABLE IF NOT EXISTS "_gofastr_migrate_lock"`).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery(`INSERT INTO "_gofastr_migrate_lock"`).WithArgs(int64(60)).WillReturnRows(sqlmock.NewRows([]string{"expires_at"}).AddRow(int64(1000)))
}

func expectSQLiteMigrateLeaseRelease(m sqlmock.Sqlmock) {
	m.ExpectExec(`DELETE FROM "_gofastr_migrate_lock"`).WillReturnResult(sqlmock.NewResult(0, 1))
}

func expectSQLiteSeedLockAcquire(m sqlmock.Sqlmock) {
	m.ExpectExec(`CREATE TABLE IF NOT EXISTS "_gofastr_seed_lock"`).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery(`INSERT INTO "_gofastr_seed_lock"`).WillReturnRows(sqlmock.NewRows([]string{"expires_at"}).AddRow(int64(1000)))
}

func expectNoLiveColumns(m sqlmock.Sqlmock) {
	m.ExpectQuery("PRAGMA table_info").WillReturnRows(sqlmock.NewRows([]string{"cid", "name", "type", "notnull", "dflt_value", "pk"}))
}

func expectForeignKeysOff(m sqlmock.Sqlmock) {
	m.ExpectQuery("PRAGMA foreign_keys").WillReturnRows(sqlmock.NewRows([]string{"foreign_keys"}).AddRow(0))
}

type errOnlyCtx struct{ context.Context }

func (errOnlyCtx) Err() error { return errors.New("cancelled") }

// ---- Dialect & fail-closed probe tests ----

func TestDialectLabel(t *testing.T) {
	for d, want := range map[Dialect]string{"": "all", DialectPostgres: "postgres", DialectSQLite: "sqlite3"} {
		if got := DialectLabel(d); got != want {
			t.Errorf("DialectLabel(%q) = %q, want %q", d, got, want)
		}
	}
}

func TestDialectProbeReturnsCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, m := mock(t)
		for range 2 {
			m.ExpectQuery("SELECT version").WillReturnError(errors.New("connection refused"))
		}
		m.ExpectQuery("SELECT version").WillDelayFor(10 * time.Second).WillReturnError(errors.New("connection refused"))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := DetectDialectStrictContext(ctx, db); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("dialect probe error = %v, want context.DeadlineExceeded", err)
		}
		if err := m.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMigrationEntryPointsCancelDialectProbe(t *testing.T) {
	entries := map[string]func(context.Context, *sql.DB) error{
		"auto migrate": func(ctx context.Context, db *sql.DB) error { return AutoMigratePlanContext(ctx, db, Plan{}) },
		"diff":         func(ctx context.Context, db *sql.DB) error { _, err := DiffSchema(ctx, db, testReg{}); return err },
		"stale owner foreign keys": func(ctx context.Context, db *sql.DB) error {
			_, err := FindStaleOwnerForeignKeys(ctx, db, testReg{})
			return err
		},
		"seed": func(ctx context.Context, db *sql.DB) error {
			return RunSeeds(ctx, db, testReg{"posts": seededEnt("posts", func(context.Context, *sql.DB) error { return nil })})
		},
	}
	for name, run := range entries {
		t.Run(name, func(t *testing.T) {
			db, _ := mock(t)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := run(ctx, db); !errors.Is(err, context.Canceled) {
				t.Fatalf("dialect probe error = %v, want context.Canceled", err)
			}
		})
	}
}

func TestAutoMigratePlan_DialectDetectFailClosed(t *testing.T) {
	db, m := mock(t)
	for range 3 {
		m.ExpectQuery("SELECT version").WillReturnError(errors.New("connection reset by peer"))
	}
	reg := testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}
	err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: reg})
	if err == nil || !strings.Contains(err.Error(), "dialect") || (!strings.Contains(err.Error(), "DATABASE_URL") && !strings.Contains(err.Error(), "database connection")) {
		t.Fatalf("unexpected dialect error: %v", err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Errorf("unexpected DB work after failed detection: %v", err)
	}
}

func TestAutoMigratePlan_BadDSNActionableError(t *testing.T) {
	db, m := mock(t)
	for range 3 {
		m.ExpectQuery("SELECT version").WillReturnError(errors.New("unable to open database file (14)"))
	}
	reg := testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}
	err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: reg})
	if err == nil || !strings.Contains(err.Error(), "unable to open database file") || strings.Contains(err.Error(), "assuming SQLite") || (!strings.Contains(err.Error(), "DATABASE_URL") && !strings.Contains(err.Error(), "database connection")) {
		t.Fatalf("unexpected bad-DSN error: %v", err)
	}
}

func TestAutoMigratePlan_LockAcquireConnErrorActionable(t *testing.T) {
	db, m := mock(t)
	expectSQLiteDialect(m)
	m.ExpectQuery("PRAGMA table_info|sqlite_master").WillReturnError(errors.New("unable to open database file (14)"))
	reg := testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}
	err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: reg})
	if err == nil || !strings.Contains(err.Error(), "unable to open database file") || !strings.Contains(err.Error(), "cannot reach") {
		t.Fatalf("unexpected conn error: %v", err)
	}
}

func TestDetectDialectStrict_TransientFailureErrors(t *testing.T) {
	db, m := mock(t)
	for range 3 {
		m.ExpectQuery("SELECT version").WillReturnError(errors.New("connection reset by peer"))
	}
	if _, err := DetectDialectStrict(db); err == nil {
		t.Fatal("expected error from transiently failing probe")
	}
	db2, m2 := mock(t)
	m2.ExpectQuery("SELECT version").WillReturnRows(m2.NewRows([]string{"v"}).AddRow("PostgreSQL 16.2"))
	if d, err := DetectDialectStrict(db2); err != nil || d != DialectPostgres {
		t.Fatalf("healthy probe = %q, %v; want postgres", d, err)
	}
}

func TestProbeClassifier_QuotedPhraseIsNotDeterministic(t *testing.T) {
	for _, msg := range []string{`pq: password authentication failed for user "syntax error"`, `pq: role "no such function" does not exist`} {
		t.Run("quoted/"+msg, func(t *testing.T) { assertQuotedProbeFailsClosed(t, msg) })
	}
	for _, msg := range []string{"no such function: version", `near "version": syntax error`} {
		t.Run("sqlite/"+msg, func(t *testing.T) { assertSQLiteProbeShortCircuits(t, msg) })
	}
}

func assertQuotedProbeFailsClosed(t *testing.T, msg string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		db, m := mock(t)
		for range 3 {
			m.ExpectQuery("SELECT version").WillReturnError(errors.New(msg))
		}
		if _, err := DetectDialectStrictContext(t.Context(), db); err == nil {
			t.Errorf("classified as deterministic-SQLite: %q", msg)
		}
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
	})
}

func assertSQLiteProbeShortCircuits(t *testing.T, msg string) {
	t.Helper()
	db, m := mock(t)
	m.ExpectQuery("SELECT version").WillReturnError(errors.New(msg))
	d, err := DetectDialectStrictContext(t.Context(), db)
	if err != nil || d != DialectSQLite {
		t.Errorf("genuine SQLite parse error %q = (%q, %v), want (%q, nil)", msg, d, err, DialectSQLite)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// ---- Core boot, union, seed & objects sweep tests ----

func TestSweepCoreAddColumnRereadsUnderLock(t *testing.T) {
	db := sweepDB(t)
	sweepExec(t, db, `CREATE TABLE w (id TEXT PRIMARY KEY, a TEXT)`)
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}, {Name: "a", Type: schema.String}}, nil, "id")
	if err := addMissingColumns(context.Background(), db, ent, nil, DialectSQLite, map[string]string{"id": "TEXT"}); err != nil {
		t.Fatalf("peer-added column added again: %v", err)
	}
}

func TestSweepCoreBootNeverDropsOrRetypes(t *testing.T) {
	db := sweepDB(t)
	sweepExec(t, db, `CREATE TABLE w (id TEXT PRIMARY KEY, n TEXT, extra TEXT)`, `INSERT INTO w VALUES ('a', 'x', 'kept')`)
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}, {Name: "n", Type: schema.Int}}, nil, "id")
	if err := AutoMigrate(db, testReg{"w": ent}); err != nil {
		t.Fatal(err)
	}
	if cols := sweepColumns(t, db, "w"); cols["extra"] == "" || !strings.EqualFold(cols["n"], "TEXT") {
		t.Fatalf("boot dropped or retyped column: %v", cols)
	}
}

func TestSweepCoreExpressionIndexNeedsName(t *testing.T) {
	if !panics(func() { indexDDL(DialectSQLite, "w", entity.Index{Expression: "lower(a)"}) }) {
		t.Fatal("expression index without Name rendered")
	}
}

func TestSweepCoreIndexExpressionRefusesComments(t *testing.T) {
	for _, expr := range []string{"lower(a); DROP TABLE w", "lower(a) -- x", "lower(a) /* x */"} {
		if !panics(func() { sanitizeIndexExpression(expr) }) {
			t.Errorf("index expression %q accepted", expr)
		}
	}
}

func TestSweepCoreOwnerColumnGetsNoForeignKey(t *testing.T) {
	users := rawEnt("users", "users", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	notes := rawEnt("notes", "notes", []schema.Field{{Name: "id", Type: schema.String}, {Name: "owner_id", Type: schema.String}},
		[]entity.Relation{{Type: entity.RelManyToOne, Name: "owner", Entity: "users", ForeignKey: []string{"owner_id"}, OnDelete: entity.OnDeleteCascade}}, "id")
	notes.Config.Scope.OwnerField = "owner_id"
	all := map[string]*entity.Entity{"users": users, "notes": notes}
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		ddl, err := buildCreateTableSQL(notes, all, d)
		if err != nil || strings.Contains(ddl, "FOREIGN KEY") {
			t.Errorf("%s: owner column got FK or error: %v\n%s", d, err, ddl)
		}
	}
	if refs := mutatingFKReferrers(users, all); len(refs) != 0 {
		t.Errorf("owner-column relation counted as cascading referrer: %v", refs)
	}
}

func TestSweepCoreUnionDedupesUnnamedIndex(t *testing.T) {
	mk := func(v string) *entity.Entity {
		e := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}, nil, "id")
		e.Config.Indices = []entity.Index{{Columns: []string{"title"}}}
		e.Version = v
		return e
	}
	if n := len(UnionEntities(multiVersionRegistry{mk("/api/v1"), mk("/api/v2")})["posts"].Config.Indices); n != 1 {
		t.Fatalf("merged unnamed index count = %d, want 1", n)
	}
}

func TestSweepCoreUnionKeepsEveryManyToMany(t *testing.T) {
	mk := func(v string, rels ...string) *entity.Entity {
		var rs []entity.Relation
		for _, r := range rels {
			rs = append(rs, entity.Relation{Type: entity.RelManyToMany, Name: r, Entity: r, Through: "posts_" + r})
		}
		e := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, rs, "id")
		e.Version = v
		return e
	}
	if n := len(UnionEntities(multiVersionRegistry{mk("/api/v1", "tags"), mk("/api/v2", "tags", "cats")})["posts"].Config.Relations); n != 2 {
		t.Fatalf("union kept %d of 2 many_to_many relations", n)
	}
}

func TestSweepCoreUnmanagedEntityGetsNoDDL(t *testing.T) {
	db := sweepDB(t)
	ent := rawEnt("v", "v", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	ent.Config.Unmanaged = true
	if err := MigrateEntityDialect(db, ent, DialectSQLite); err != nil || len(sweepColumns(t, db, "v")) != 0 {
		t.Fatalf("unmanaged entity created table or errored: %v", err)
	}
	ghost := rawEnt("ghost", "ghost", nil, nil, "")
	if err := MigrateEntityDialect(db, ghost, DialectSQLite); err != nil || len(sweepColumns(t, db, "ghost")) != 0 {
		t.Fatalf("fields-less entity created table or errored: %v", err)
	}
	reg := unsortedRegistry{ghost}
	if changes, err := DiffSchema(context.Background(), db, reg); err != nil || len(changes) != 0 {
		t.Fatalf("DiffSchema on fields-less entity: %v, %v", changes, err)
	}
	previous := rawEnt("ghost", "ghost", []schema.Field{{Name: "id", Type: schema.Int}, {Name: "label", Type: schema.String, Unique: true}}, nil, "id")
	previous.Config.Indices = []entity.Index{{Columns: []string{"id", "label"}}}
	for _, tc := range []struct {
		name string
		prev SchemaSnapshot
	}{
		{"never migrated", SchemaSnapshot{Tables: map[string]map[string]string{}}},
		{"previously migrated", SnapshotFromRegistry(unsortedRegistry{previous}, DialectSQLite)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up, down, next, err := GeneratePlan(Plan{Registry: reg}, tc.prev, DialectSQLite)
			if err != nil || up != "" || down != "" || !reflect.DeepEqual(next, tc.prev) {
				t.Fatalf("GeneratePlan = (%q, %q, %+v, %v), want no-op keeping %+v", up, down, next, err, tc.prev)
			}
		})
	}
}

func TestSweepCoreThroughSpelledWithOtherSchemaRefused(t *testing.T) {
	posts := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	tags := rawEnt("tags", "tags", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	join := rawEnt("post_tags", "post_tags", []schema.Field{{Name: "post_id", Type: schema.String}, {Name: "tag_id", Type: schema.String}}, nil, "")
	rel := entity.Relation{Type: entity.RelManyToMany, Name: "tags", Entity: "tags", Through: "main.post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}
	if err := checkPivotEntity(posts, rel, map[string]*entity.Entity{"posts": posts, "tags": tags, "post_tags": join}); err == nil {
		t.Fatal("Through with mismatched schema accepted")
	}
}

func TestSweepCoreSeedLedgerRecordTwice(t *testing.T) {
	db := sweepDB(t)
	ctx := context.Background()
	if err := ensureSeedLedger(ctx, db, DialectSQLite); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := recordSeeded(ctx, db, DialectSQLite, "posts"); err != nil {
			t.Fatalf("second recordSeeded failed: %v", err)
		}
	}
}

func TestSweepCoreSeedOnUnversionedBase(t *testing.T) {
	db := sweepDB(t)
	ran := false
	v1 := seededEnt("posts", func(context.Context, *sql.DB) error { ran = true; return nil })
	v2 := seededEnt("posts", nil)
	v2.Version = "/api/v2"
	if err := RunSeeds(context.Background(), db, multiVersionRegistry{v1, v2}); err != nil || !ran {
		t.Fatalf("RunSeeds = %v, ran=%v", err, ran)
	}
}

func TestSweepCoreSeedProbeFailsClosed(t *testing.T) {
	db, m := mock(t)
	for range 3 {
		m.ExpectQuery("SELECT version").WillReturnError(errors.New("connection reset by peer"))
	}
	reg := testReg{"posts": seededEnt("posts", func(context.Context, *sql.DB) error { return nil })}
	if err := RunSeeds(context.Background(), db, reg); err == nil || !strings.Contains(err.Error(), "dialect") {
		t.Fatalf("RunSeeds = %v, want dialect error", err)
	}
}

func TestSweepCoreSeedlessRegistrySkipsProbe(t *testing.T) {
	db, m := mock(t)
	if err := RunSeeds(context.Background(), db, testReg{"posts": seededEnt("posts", nil)}); err != nil {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSweepCoreSeedStopsOnCancel(t *testing.T) {
	db := sweepDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	second := false
	reg := testReg{
		"a": seededEnt("a", func(context.Context, *sql.DB) error { cancel(); return nil }),
		"b": seededEnt("b", func(context.Context, *sql.DB) error { second = true; return nil }),
	}
	if err := RunSeeds(ctx, db, reg); !errors.Is(err, context.Canceled) || second {
		t.Fatalf("RunSeeds = %v, second=%v", err, second)
	}
}

func TestSweepCoreSeedLockIsNotTheMigrationLock(t *testing.T) {
	db, _ := sweepPG(t)
	db.SetMaxOpenConns(4)
	holder, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(context.Background(), "SELECT pg_advisory_lock($1)", coremig.AdvisoryLockKey); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = holder.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", coremig.AdvisoryLockKey)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := RunSeeds(ctx, db, testReg{"posts": seededEnt("posts", func(context.Context, *sql.DB) error { return nil })}); err != nil {
		t.Fatalf("seeds waited on migration lock: %v", err)
	}
}

func TestSweepCoreSeedOnOneConnectionPool(t *testing.T) {
	db, _ := sweepPG(t)
	buf := captureMigrateSlog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reg := testReg{"posts": seededEnt("posts", func(ctx context.Context, db *sql.DB) error { _, err := db.ExecContext(ctx, "SELECT 1"); return err })}
	if err := RunSeeds(ctx, db, reg); err != nil {
		t.Fatalf("seeds on 1-conn pool: %v", err)
	}
	if !strings.Contains(buf.String(), "seed advisory lock skipped") {
		t.Fatalf("missing skipped-lock warning:\n%s", buf.String())
	}
}

func TestSweepCoreRawTableIsOnlyItsColumns(t *testing.T) {
	ent := Table{Name: "pairs", Columns: []Column{{Name: "store", Type: schema.String, PrimaryKey: true}, {Name: "no", Type: schema.Int, PrimaryKey: true}}}.ToEntity()
	if got := strings.Join(ent.KeyColumns(), ","); got != "store,no" {
		t.Fatalf("key = %q, want store,no", got)
	}
	cfg := ent.Config
	if cfg.Timestamps == nil || *cfg.Timestamps || cfg.Exposure.CRUD == nil || *cfg.Exposure.CRUD || len(ent.GetFields()) != 2 {
		t.Fatalf("raw Table gained managed columns or CRUD: %+v", cfg)
	}
}

func TestSweepCorePivotIndexNameIsClaimed(t *testing.T) {
	posts := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}},
		[]entity.Relation{{Type: entity.RelManyToMany, Name: "tags", Entity: "tags", Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}}, "id")
	tags := rawEnt("tags", "tags", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	other := rawEnt("other", "other", []schema.Field{{Name: "id", Type: schema.String}, {Name: "x", Type: schema.String}}, nil, "id")
	other.Config.Indices = []entity.Index{{Name: defaultIndexName("post_tags", []string{"tag_id"}), Columns: []string{"x"}}}
	all := map[string]*entity.Entity{"posts": posts, "tags": tags, "other": other}
	ordered, err := topoSortEntities(all)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkIndexNames(ordered, all, ""); err == nil {
		t.Fatal("colliding pivot index name accepted")
	}
}

func TestSweepCoreForeignKeyJoinsIntegerWidths(t *testing.T) {
	orders := rawEnt("orders", "orders", []schema.Field{{Name: "store", Type: schema.String}, {Name: "no", Type: schema.Int}}, nil, "")
	orders.Config.PrimaryKey = []string{"store", "no"}
	lines := rawEnt("lines", "lines", []schema.Field{{Name: "id", Type: schema.String}, {Name: "order_store", Type: schema.String}, {Name: "order_no", Type: schema.Int, RawType: "INTEGER"}},
		[]entity.Relation{{Type: entity.RelManyToOne, Name: "order", Entity: "orders", ForeignKey: []string{"order_store", "order_no"}}}, "id")
	if err := checkForeignKeyTypes(lines, lines.Config.Relations[0], map[string]*entity.Entity{"orders": orders, "lines": lines}); err != nil {
		t.Fatalf("INTEGER -> BIGINT key refused: %v", err)
	}
}

func TestSweepCoreForeignKeyRefusesAMismatchedCompositeColumn(t *testing.T) {
	orders := rawEnt("orders", "orders", []schema.Field{{Name: "store", Type: schema.String}, {Name: "no", Type: schema.Int}}, nil, "")
	orders.Config.PrimaryKey = []string{"store", "no"}
	fks := []string{"order_store", "order_no"}
	lines := rawEnt("lines", "lines", []schema.Field{{Name: "id", Type: schema.String}, {Name: "order_store", Type: schema.String, RawType: "VARCHAR(40)"}, {Name: "order_no", Type: schema.String}},
		[]entity.Relation{{Type: entity.RelManyToOne, Name: "order", Entity: "orders", ForeignKey: fks}}, "id")
	all := map[string]*entity.Entity{"orders": orders, "lines": lines}
	for holder, rel := range map[*entity.Entity]entity.Relation{
		lines:  lines.Config.Relations[0],
		orders: {Type: entity.RelHasMany, Name: "lines", Entity: "lines", ForeignKey: fks},
	} {
		err := checkForeignKeyTypes(holder, rel, all)
		if !errors.Is(err, entity.ErrForeignKeyShape) || !strings.Contains(err.Error(), "lines.order_no is TEXT and references orders.no, which is ") {
			t.Errorf("%s.%s: %v", holder.GetName(), rel.Name, err)
		}
	}
	if err := checkForeignKeyTypes(lines, lines.Config.Relations[0], map[string]*entity.Entity{"lines": lines}); err != nil {
		t.Errorf("an unresolved target is another check's refusal: %v", err)
	}

	posts := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	join := rawEnt("post_tags", "post_tags", []schema.Field{{Name: "post_id", Type: schema.String}, {Name: "tag_id", Type: schema.String}}, nil, "")
	rel := entity.Relation{Type: entity.RelManyToMany, Name: "tags", Entity: "tags", Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "label_id"}
	if err := checkPivotEntity(posts, rel, map[string]*entity.Entity{"posts": posts, "post_tags": join}); err == nil || !strings.Contains(err.Error(), `join entity "post_tags" declares no column "label_id"`) {
		t.Errorf("a join entity without the link column: %v", err)
	}
	rel.ForeignKeyTarget = "tag_id"
	if err := checkPivotEntity(posts, rel, map[string]*entity.Entity{"posts": posts, "post_tags": join}); err != nil {
		t.Errorf("a join entity with both link columns refused: %v", err)
	}
}

func TestSweepCoreKeyShapeCheckedForEveryTable(t *testing.T) {
	parent := rawEnt("parent", "parent", []schema.Field{{Name: "a", Type: schema.String}, {Name: "b", Type: schema.String}}, nil, "")
	parent.Config.PrimaryKey = []string{"a", "b"}
	child := rawEnt("child", "child", []schema.Field{{Name: "id", Type: schema.String}, {Name: "parent_id", Type: schema.String}},
		[]entity.Relation{{Type: entity.RelManyToOne, Name: "parent", Entity: "parent", ForeignKey: []string{"parent_id"}}}, "id")
	if _, err := topoSortEntities(map[string]*entity.Entity{"parent": parent, "child": child}); err == nil {
		t.Fatal("1-col FK onto 2-col key accepted")
	}
}

func TestSweepCoreUnionBaseIsUnversioned(t *testing.T) {
	v1 := rawEnt("posts", "posts_v1", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	v1.Version = "/api/v1"
	plain := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	if got := UnionEntities(unsortedRegistry{v1, plain})["posts"].GetTable(); got != "posts" {
		t.Fatalf("union base table = %q, want posts", got)
	}
}

func TestSweepCoreSkippedRoutineIsNoOrphan(t *testing.T) {
	db := sweepDB(t)
	ctx := context.Background()
	if err := ensureRoutineLedger(ctx, db, DialectSQLite); err != nil {
		t.Fatal(err)
	}
	if err := upsertRoutineLedger(ctx, db, DialectSQLite, "pg_fn", "x"); err != nil {
		t.Fatal(err)
	}
	buf := captureMigrateSlog(t)
	plan := Plan{Routines: []Routine{
		{Name: "pg_fn", Up: "CREATE FUNCTION pg_fn() RETURNS int AS 'SELECT 1' LANGUAGE sql", Dialect: DialectPostgres},
		{Name: "v", Up: "CREATE VIEW IF NOT EXISTS v AS SELECT 1 AS x"},
	}}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "no longer registered") {
		t.Fatalf("skipped routine reported as orphan:\n%s", buf.String())
	}
}

func TestSweepCoreTableExistsRefusesBadName(t *testing.T) {
	if _, err := TableExistsBulk(context.Background(), sweepDB(t), []string{"x; DROP TABLE y"}, DialectSQLite); err == nil {
		t.Fatal("TableExistsBulk accepted invalid table name")
	}
}

func TestSweepCoreIndexNamesCompareCut(t *testing.T) {
	long := strings.Repeat("n", 63)
	a := rawEnt("a", "a", []schema.Field{{Name: "id", Type: schema.String}, {Name: "x", Type: schema.String}}, nil, "id")
	a.Config.Indices = []entity.Index{{Name: long + "_one", Columns: []string{"x"}}}
	b := rawEnt("b", "b", []schema.Field{{Name: "id", Type: schema.String}, {Name: "x", Type: schema.String}}, nil, "id")
	b.Config.Indices = []entity.Index{{Name: long + "_two", Columns: []string{"x"}}}
	if err := checkIndexNames([]*entity.Entity{a, b}, map[string]*entity.Entity{"a": a, "b": b}, ""); err == nil {
		t.Fatal("63-byte colliding index names accepted")
	}
}

// ---- Unit coverage tests ----

func TestRenderMigrationFile_WithAndWithoutDown(t *testing.T) {
	withDown := renderMigrationFile(3, "add_x", "ALTER TABLE t ADD COLUMN x int;", "ALTER TABLE t DROP COLUMN x;")
	for _, want := range []string{"-- +migrate Version 3", "-- +migrate Name add_x", "-- +migrate Up", "ADD COLUMN x", "-- +migrate Down", "DROP COLUMN x"} {
		if !strings.Contains(withDown, want) {
			t.Errorf("missing %q:\n%s", want, withDown)
		}
	}
	if noDown := renderMigrationFile(4, "y", "SELECT 1;", "   "); strings.Contains(noDown, "-- +migrate Down") {
		t.Errorf("blank down should omit Down section:\n%s", noDown)
	}
}

func TestLoadSnapshot_Variants(t *testing.T) {
	dir := t.TempDir()
	if s, err := LoadSnapshot(filepath.Join(dir, "nope.json")); err != nil || len(s.Tables) != 0 {
		t.Fatalf("missing: %+v %v", s, err)
	}
	if _, err := LoadSnapshot(dir); err == nil {
		t.Error("expected read error for dir path")
	}
	bad := filepath.Join(dir, "bad.json")
	mustOK(t, os.WriteFile(bad, []byte("{not json"), 0o644))
	if _, err := LoadSnapshot(bad); err == nil {
		t.Error("expected JSON parse error")
	}
	empty := filepath.Join(dir, "empty.json")
	mustOK(t, os.WriteFile(empty, []byte(`{}`), 0o644))
	if s, err := LoadSnapshot(empty); err != nil || s.Tables == nil {
		t.Fatalf("null tables not normalized: %+v %v", s, err)
	}
}

func TestSaveSnapshot_WriteError(t *testing.T) {
	if err := SaveSnapshot(filepath.Join(t.TempDir(), "missing-dir", "s.json"), SchemaSnapshot{}); err == nil {
		t.Error("expected write error for missing directory")
	}
}

func TestIsFrameworkManagedColumn_AllBranches(t *testing.T) {
	ts := rawEnt("e", "e", nil, nil, "")
	ts.Config = ts.Config.WithTimestamps(true)
	ts.Config.Scope.SoftDelete = true
	ts.Config.Scope.MultiTenant = true
	for _, c := range []string{"created_at", "updated_at", "deleted_at", "tenant_id"} {
		if !isFrameworkManagedColumn(c, ts) {
			t.Errorf("%q should be managed", c)
		}
	}
	off := rawEnt("e", "e", nil, nil, "")
	for _, c := range []string{"created_at", "deleted_at", "tenant_id"} {
		if isFrameworkManagedColumn(c, off) {
			t.Errorf("%q should NOT be managed", c)
		}
	}
	if isFrameworkManagedColumn("random", ts) {
		t.Error("unknown column should never be managed")
	}
}

func TestSQLType_RawTypeAndDefault(t *testing.T) {
	if got := SQLType(schema.Field{RawType: "NUMERIC(9,2)"}, DialectPostgres); got != "NUMERIC(9,2)" {
		t.Errorf("RawType = %q", got)
	}
	if got := SQLType(schema.Field{Type: schema.FieldType(9999)}, DialectSQLite); got != "TEXT" {
		t.Errorf("unknown type = %q, want TEXT", got)
	}
}

func TestSQLType_BoolUsesNativePostgres(t *testing.T) {
	f := schema.Field{Name: "enabled", Type: schema.Bool}
	for _, d := range []Dialect{DialectPostgres, DialectSQLite} {
		if got := SQLType(f, d); got != "BOOLEAN" {
			t.Fatalf("%s bool = %q, want BOOLEAN", d, got)
		}
	}
}

func TestSQLDefault_FloatAndFallback(t *testing.T) {
	if got := SQLDefault(schema.Field{Default: 3.5}, DialectPostgres); !strings.HasPrefix(got, "3.5") {
		t.Errorf("float default: %q", got)
	}
	if got := SQLDefault(schema.Field{Default: []byte("x")}, DialectPostgres); !strings.HasPrefix(got, "'") {
		t.Errorf("fallback default: %q", got)
	}
}

func TestSanitizeIndexExpression_EmptyPanics(t *testing.T) {
	if !panics(func() { sanitizeIndexExpression("   ") }) {
		t.Fatal("expected panic on whitespace-only expression")
	}
}

func TestIndexDDL_InvalidNamePanics(t *testing.T) {
	if !panics(func() { indexDDL(DialectPostgres, "t", Index{Name: "bad name;", Columns: []string{"a"}}) }) {
		t.Fatal("expected panic on invalid index name")
	}
}

func TestForeignKeyClauses_Branches(t *testing.T) {
	users := rawEnt("users", "users", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	dup := rawEnt("posts", "posts", nil, []entity.Relation{
		{Type: entity.RelManyToOne, Name: "a", Entity: "users", ForeignKey: []string{"user_id"}},
		{Type: entity.RelManyToOne, Name: "b", Entity: "users", ForeignKey: []string{"user_id"}},
	}, "id")
	if fks, err := foreignKeyClauses(dup, map[string]*entity.Entity{"users": users, "posts": dup}, DialectPostgres); err != nil || len(fks) != 1 {
		t.Fatalf("dup FK: %d, %v", len(fks), err)
	}
	badCases := []struct {
		ent *entity.Entity
		all map[string]*entity.Entity
	}{
		{rawEnt("p", "p", nil, []entity.Relation{{Type: entity.RelManyToOne, Name: "r", Entity: "ghost", ForeignKey: []string{"g_id"}}}, "id"), map[string]*entity.Entity{}},
		{rawEnt("p", "p", nil, []entity.Relation{{Type: entity.RelManyToOne, Name: "r", Entity: "users", ForeignKey: []string{"bad col"}}}, "id"), map[string]*entity.Entity{"users": users}},
		{rawEnt("p", "p", nil, []entity.Relation{{Type: entity.RelManyToOne, Name: "r", Entity: "bt", ForeignKey: []string{"bt_id"}}}, "id"), map[string]*entity.Entity{"bt": rawEnt("bt", "bad table", []schema.Field{{Name: "id"}}, nil, "id")}},
		{rawEnt("p", "p", nil, []entity.Relation{{Type: entity.RelManyToOne, Name: "r", Entity: "bp", ForeignKey: []string{"bp_id"}}}, "id"), map[string]*entity.Entity{"bp": rawEnt("bp", "bp", []schema.Field{{Name: "id"}}, nil, "bad pk")}},
	}
	for i, tc := range badCases {
		tc.all["p"] = tc.ent
		if _, err := foreignKeyClauses(tc.ent, tc.all, DialectPostgres); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func TestTopoSort_CycleAndNestedUnknown(t *testing.T) {
	a := rawEnt("a", "a", nil, []entity.Relation{{Type: entity.RelManyToOne, Entity: "b", ForeignKey: []string{"b_id"}}}, "id")
	b := rawEnt("b", "b", nil, []entity.Relation{{Type: entity.RelManyToOne, Entity: "a", ForeignKey: []string{"a_id"}}}, "id")
	if _, err := topoSortEntities(map[string]*entity.Entity{"a": a, "b": b}); err != nil {
		t.Fatalf("cycle should be tolerated: %v", err)
	}
	b2 := rawEnt("b", "b", nil, []entity.Relation{{Type: entity.RelManyToOne, Entity: "ghost", ForeignKey: []string{"g_id"}}}, "id")
	if _, err := topoSortEntities(map[string]*entity.Entity{"a": a, "b": b2}); err == nil {
		t.Error("expected nested unknown-entity error")
	}
}

func TestView_RenderAndToEntityBranches(t *testing.T) {
	if up, down := (View{Name: "v", Select: "SELECT 1"}).render(DialectPostgres); !strings.Contains(up, "CREATE OR REPLACE VIEW v") || !strings.Contains(down, "DROP VIEW IF EXISTS v") {
		t.Fatalf("pg plain view: %q / %q", up, down)
	}
	if up, down := (View{Name: "mv", Select: "SELECT 1", Materialized: true}).render(DialectPostgres); !strings.Contains(up, "MATERIALIZED VIEW mv") || !strings.Contains(down, "DROP MATERIALIZED VIEW IF EXISTS mv") {
		t.Fatalf("pg matview: %q / %q", up, down)
	}
	if up, _ := (View{Name: "v", Select: "SELECT 1"}).render(DialectSQLite); !strings.Contains(up, "DROP VIEW IF EXISTS v") || !strings.Contains(up, "CREATE VIEW v") {
		t.Fatalf("sqlite view: %q", up)
	}
	if (View{Name: "v", Select: "SELECT 1"}).ToEntity() != nil {
		t.Error("ToEntity with no columns should be nil")
	}
	ent := View{Name: "v", Select: "SELECT 1", Columns: []Column{{Name: "id", Type: schema.String, PrimaryKey: true}}}.ToEntity()
	if ent == nil || !ent.Config.Unmanaged || !slices.Equal(ent.KeyColumns(), []string{"id"}) {
		t.Fatalf("ToEntity: %+v", ent)
	}
}

func TestTopoSortViews_SharedDependency(t *testing.T) {
	out := topoSortViews([]View{{Name: "a", DependsOn: []string{"b"}}, {Name: "c", DependsOn: []string{"b"}}, {Name: "b"}})
	pos := map[string]int{}
	for i, v := range out {
		pos[v.Name] = i
	}
	if len(out) != 3 || pos["b"] > pos["a"] || pos["b"] > pos["c"] {
		t.Fatalf("unexpected order: %v", pos)
	}
}

func TestSnapshotFromPlan_SkipsUnmanaged(t *testing.T) {
	e := rawEnt("v", "v", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	e.Config.Unmanaged = true
	if _, ok := SnapshotFromPlan(Plan{Registry: testReg{"v": e}}, DialectSQLite).Tables["v"]; ok {
		t.Fatal("Unmanaged entity appeared in snapshot")
	}
}

func TestGeneratePlan_SkipsUnmanaged(t *testing.T) {
	e := rawEnt("v", "v", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	e.Config.Unmanaged = true
	if up, _, _, err := GeneratePlan(Plan{Registry: testReg{"v": e}}, SchemaSnapshot{Tables: map[string]map[string]string{}}, DialectSQLite); err != nil || up != "" {
		t.Fatalf("GeneratePlan = %q, %v", up, err)
	}
}

func TestBuildCreateTableSQL_NoFieldsUniqueAndFKError(t *testing.T) {
	if _, err := buildCreateTableSQL(rawEnt("e", "e", nil, nil, ""), nil, DialectSQLite); err == nil {
		t.Error("expected no-fields error")
	}
	if ddl, err := buildCreateTableSQL(rawEnt("e", "e", []schema.Field{{Name: "email", Type: schema.String, Unique: true}}, nil, ""), nil, DialectSQLite); err != nil || !strings.Contains(ddl, "UNIQUE") {
		t.Fatalf("unique DDL: %q %v", ddl, err)
	}
	users := rawEnt("users", "users", []schema.Field{{Name: "id"}}, nil, "id")
	badFK := rawEnt("p", "p", []schema.Field{{Name: "id"}}, []entity.Relation{{Type: entity.RelManyToOne, Entity: "users", ForeignKey: []string{"bad col"}}}, "id")
	if _, err := buildCreateTableSQL(badFK, map[string]*entity.Entity{"users": users, "p": badFK}, DialectSQLite); err == nil {
		t.Error("expected FK error")
	}
}

func TestDiffEntityFromLive_InvalidIdentifiers(t *testing.T) {
	if _, err := diffEntityFromLive(rawEnt("e", "bad table", []schema.Field{{Name: "x"}}, nil, ""), nil, DialectSQLite, map[string]string{}); err == nil {
		t.Error("expected invalid table name error")
	}
	if _, err := diffEntityFromLive(rawEnt("e", "e", []schema.Field{{Name: "ok"}, {Name: "bad col"}}, nil, ""), nil, DialectSQLite, map[string]string{"ok": "TEXT"}); err == nil {
		t.Error("expected invalid ADD COLUMN error")
	}
	if _, err := diffEntityFromLive(rawEnt("e", "e", []schema.Field{{Name: "ok"}}, nil, ""), nil, DialectSQLite, map[string]string{"ok": "TEXT", "bad col": "TEXT"}); err == nil {
		t.Error("expected invalid DROP COLUMN error")
	}
}

func TestBuildCreateTableSQL_InvalidColumn(t *testing.T) {
	if _, err := buildCreateTableSQL(rawEnt("e", "e", []schema.Field{{Name: "bad col"}}, nil, ""), nil, DialectSQLite); err == nil {
		t.Error("expected invalid column name error")
	}
}

func TestMigrateEntity_InvalidTableExisting(t *testing.T) {
	ent := rawEnt("e", "bad table", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	if err := migrateEntity(context.Background(), nil, ent, nil, DialectSQLite, map[string]string{"x": "TEXT", "id": "TEXT"}, nil, nil); err == nil {
		t.Error("expected invalid table name error")
	}
}

func TestGeneratePlan_InvalidDroppedTable(t *testing.T) {
	if _, _, _, err := GeneratePlan(Plan{}, SchemaSnapshot{Tables: map[string]map[string]string{"bad table": {"x": "TEXT"}}}, DialectSQLite); err == nil {
		t.Error("expected invalid dropped-table error")
	}
}

func TestDiffEntityFromLive_Branches(t *testing.T) {
	if _, err := diffEntityFromLive(rawEnt("e", "e", nil, nil, ""), nil, DialectSQLite, map[string]string{}); err == nil {
		t.Error("expected no-fields error")
	}
	req := rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}, {Name: "req", Type: schema.String, Required: true}}, nil, "")
	ch, err := diffEntityFromLive(req, nil, DialectSQLite, map[string]string{"x": "TEXT"})
	if err != nil || hasChangeMatching(ch, "ADD COLUMN req", "NOT NULL", "") {
		t.Fatalf("ADD COLUMN req without default must omit NOT NULL: %+v, %v", ch, err)
	}
	reqDef := rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}, {Name: "req", Type: schema.String, Required: true, Default: "n/a"}}, nil, "")
	chDef, err := diffEntityFromLive(reqDef, nil, DialectSQLite, map[string]string{"x": "TEXT"})
	if err != nil || !hasChangeMatching(chDef, "ADD COLUMN req", "NOT NULL", "") {
		t.Fatalf("ADD COLUMN req with default must include NOT NULL: %+v, %v", chDef, err)
	}
	tsEnt := rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	tsEnt.Config = tsEnt.Config.WithTimestamps(true)
	if ch2, _ := diffEntityFromLive(tsEnt, nil, DialectSQLite, map[string]string{"x": "TEXT", "created_at": "TIMESTAMP"}); hasChangeMatching(ch2, "DROP COLUMN created_at", "", "") {
		t.Fatal("managed created_at dropped")
	}
	if ch3, _ := diffEntityFromLive(rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, ""), nil, DialectSQLite, map[string]string{"x": "TEXT", "legacy": ""}); !hasChangeMatching(ch3, "DROP COLUMN legacy", "", "ADD COLUMN legacy TEXT") {
		t.Fatalf("empty-type DROP did not re-add as TEXT: %+v", ch3)
	}
}

func hasChangeMatching(ch []SchemaChange, sqlA, sqlB, down string) bool {
	for _, c := range ch {
		if (sqlA == "" || strings.Contains(c.SQL, sqlA)) &&
			(sqlB == "" || strings.Contains(c.SQL, sqlB)) &&
			(down == "" || strings.Contains(c.Down, down)) {
			return true
		}
	}
	return false
}

// ---- SQLMock coverage tests ----

func TestBulk_EmptyInputs(t *testing.T) {
	db, _ := mock(t)
	if got, err := ReadLiveColumnsBulk(context.Background(), db, nil, DialectPostgres); err != nil || len(got) != 0 {
		t.Fatalf("empty ReadLiveColumnsBulk: %v %v", got, err)
	}
	if got, err := TableExistsBulk(context.Background(), db, nil, DialectPostgres); err != nil || len(got) != 0 {
		t.Fatalf("empty TableExistsBulk: %v %v", got, err)
	}
}

func TestBulk_PostgresErrors(t *testing.T) {
	cases := []struct {
		query string
		rows  *sqlmock.Rows
		call  func(*sql.DB) error
	}{
		{"information_schema.columns", nil, func(db *sql.DB) error {
			_, err := ReadLiveColumnsBulk(context.Background(), db, []string{"t"}, DialectPostgres)
			return err
		}},
		{"information_schema.columns", sqlmock.NewRows([]string{"a"}).AddRow("x"), func(db *sql.DB) error {
			_, err := ReadLiveColumnsBulk(context.Background(), db, []string{"t"}, DialectPostgres)
			return err
		}},
		{"pg_tables", nil, func(db *sql.DB) error {
			_, err := TableExistsBulk(context.Background(), db, []string{"t"}, DialectPostgres)
			return err
		}},
		{"pg_tables", sqlmock.NewRows([]string{"a", "b"}).AddRow("x", "y"), func(db *sql.DB) error {
			_, err := TableExistsBulk(context.Background(), db, []string{"t"}, DialectPostgres)
			return err
		}},
	}
	for i, tc := range cases {
		db, m := mock(t)
		q := m.ExpectQuery(tc.query)
		if tc.rows != nil {
			q.WillReturnRows(tc.rows)
		} else {
			q.WillReturnError(errors.New("boom"))
		}
		if err := tc.call(db); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func TestBulk_SQLiteErrors(t *testing.T) {
	db, m := mock(t)
	m.ExpectQuery("PRAGMA table_info").WillReturnError(errors.New("boom"))
	if _, err := ReadLiveColumnsBulk(context.Background(), db, []string{"t"}, DialectSQLite); err == nil {
		t.Error("expected sqlite bulk read error")
	}
	db2, m2 := mock(t)
	m2.ExpectQuery("sqlite_master").WillReturnError(errors.New("boom"))
	if _, err := TableExistsBulk(context.Background(), db2, []string{"t"}, DialectSQLite); err == nil {
		t.Error("expected sqlite table-exists error")
	}
}

func TestReadLiveColumns_Errors(t *testing.T) {
	for i, tc := range []struct {
		query string
		rows  *sqlmock.Rows
		pg    bool
	}{
		{"information_schema.columns", nil, true},
		{"information_schema.columns", sqlmock.NewRows([]string{"a"}).AddRow("x"), true},
		{"PRAGMA table_info", nil, false},
		{"PRAGMA table_info", sqlmock.NewRows([]string{"a"}).AddRow("x"), false},
	} {
		db, m := mock(t)
		q := m.ExpectQuery(tc.query)
		if tc.rows != nil {
			q.WillReturnRows(tc.rows)
		} else {
			q.WillReturnError(errors.New("boom"))
		}
		var err error
		if tc.pg {
			_, err = ReadLiveColumnsPostgres(context.Background(), db, "t")
		} else {
			_, err = ReadLiveColumnsSQLite(context.Background(), db, "t")
		}
		if err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func TestAutoMigratePlan_NilDB(t *testing.T) {
	if err := AutoMigratePlanContext(context.Background(), nil, Plan{}); err != nil {
		t.Fatalf("nil db should be no-op: %v", err)
	}
}

func TestAutoMigratePlan_BeginError(t *testing.T) {
	db, m := mock(t)
	expectSQLiteDialect(m)
	expectSQLiteMigrateLease(m)
	m.ExpectBegin().WillReturnError(errors.New("no tx"))
	expectSQLiteMigrateLeaseRelease(m)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{}); err == nil {
		t.Error("expected begin error")
	}
}

func TestAutoMigratePlan_CommitError(t *testing.T) {
	db, m := mock(t)
	expectSQLiteDialect(m)
	expectSQLiteMigrateLease(m)
	m.ExpectBegin()
	m.ExpectCommit().WillReturnError(errors.New("commit fail"))
	expectSQLiteMigrateLeaseRelease(m)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{}); err == nil {
		t.Error("expected commit error")
	}
}

func TestAutoMigratePlan_DDLErrorRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name, exec string
		plan       Plan
		ledger     bool
	}{
		{"view", "CREATE VIEW badv", Plan{Views: []View{{Name: "badv", Select: "SELECT bad"}}}, false},
		{"routine", "CREATE VIEW v", Plan{Routines: []Routine{{Name: "v", Up: "CREATE VIEW v AS SELECT 1"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m := mock(t)
			expectSQLiteDialect(m)
			expectSQLiteMigrateLease(m)
			m.ExpectBegin()
			if tc.ledger {
				m.ExpectExec("CREATE TABLE IF NOT EXISTS .gofastr_routines.").WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectQuery("SELECT name, checksum FROM .gofastr_routines.").WillReturnRows(sqlmock.NewRows([]string{"name", "checksum"}))
			}
			ddlErr := errors.New("bad " + tc.name)
			m.ExpectExec(tc.exec).WillReturnError(ddlErr)
			m.ExpectRollback()
			expectSQLiteMigrateLeaseRelease(m)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := AutoMigratePlanContext(ctx, db, tc.plan); !errors.Is(err, ddlErr) {
				t.Errorf("got %v, want %v", err, ddlErr)
			}
			if err := m.ExpectationsWereMet(); err != nil {
				t.Errorf("unmet expectations: %v", err)
			}
		})
	}
}

func TestAutoMigratePlan_MigrateEntityBranches(t *testing.T) {
	// 1. No-fields entity skipped.
	db, m := mock(t)
	expectSQLiteDialect(m)
	expectSQLiteMigrateLease(m)
	m.ExpectBegin()
	m.ExpectCommit()
	expectSQLiteMigrateLeaseRelease(m)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"e": rawEnt("e", "e", nil, nil, "")}}); err != nil {
		t.Fatalf("no-fields entity: %v", err)
	}
	// 2. Invalid table name.
	db2, m2 := mock(t)
	expectSQLiteDialect(m2)
	expectNoLiveColumns(m2)
	expectSQLiteMigrateLease(m2)
	expectForeignKeysOff(m2)
	m2.ExpectBegin()
	m2.ExpectRollback()
	expectSQLiteMigrateLeaseRelease(m2)
	if err := AutoMigratePlanContext(context.Background(), db2, Plan{Registry: testReg{"e": rawEnt("e", "bad table", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}}); err == nil {
		t.Error("expected invalid-table-name error")
	}
	// 3. Empty index skipped.
	db3, m3 := mock(t)
	expectSQLiteDialect(m3)
	expectNoLiveColumns(m3)
	expectSQLiteMigrateLease(m3)
	expectForeignKeysOff(m3)
	m3.ExpectBegin()
	expectNoLiveColumns(m3)
	m3.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m3.ExpectCommit()
	expectSQLiteMigrateLeaseRelease(m3)
	e3 := rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	e3.Config.Indices = []Index{{}}
	if err := AutoMigratePlanContext(context.Background(), db3, Plan{Registry: testReg{"e": e3}}); err != nil {
		t.Fatalf("empty index: %v", err)
	}
	// 4. Index create error.
	db4, m4 := mock(t)
	expectSQLiteDialect(m4)
	expectNoLiveColumns(m4)
	expectSQLiteMigrateLease(m4)
	expectForeignKeysOff(m4)
	m4.ExpectBegin()
	expectNoLiveColumns(m4)
	m4.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m4.ExpectExec("CREATE INDEX").WillReturnError(errors.New("idx fail"))
	m4.ExpectRollback()
	expectSQLiteMigrateLeaseRelease(m4)
	e4 := rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")
	e4.Config.Indices = []Index{{Name: "ix", Columns: []string{"x"}}}
	if err := AutoMigratePlanContext(context.Background(), db4, Plan{Registry: testReg{"e": e4}}); err == nil {
		t.Error("expected index create error")
	}
}

func TestApplySchemaDiff_EmptyBeginCommitErrors(t *testing.T) {
	db, _ := mock(t)
	if n, err := ApplySchemaDiff(context.Background(), db, nil); n != 0 || err != nil {
		t.Fatalf("empty apply: %d %v", n, err)
	}
	db2, m2 := mock(t)
	m2.ExpectBegin().WillReturnError(errors.New("no tx"))
	if _, err := ApplySchemaDiff(context.Background(), db2, []SchemaChange{{SQL: "X"}}); err == nil {
		t.Error("expected begin error")
	}
	db3, m3 := mock(t)
	m3.ExpectBegin()
	m3.ExpectExec("X").WillReturnResult(sqlmock.NewResult(0, 0))
	m3.ExpectCommit().WillReturnError(errors.New("commit fail"))
	if _, err := ApplySchemaDiff(context.Background(), db3, []SchemaChange{{SQL: "X"}}); err == nil {
		t.Error("expected commit error")
	}
}

func TestDiffSchema_Errors(t *testing.T) {
	db, m := mock(t)
	m.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("PostgreSQL 16"))
	m.ExpectQuery("information_schema.columns").WillReturnError(errors.New("boom"))
	if _, err := DiffSchema(context.Background(), db, testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}); err == nil {
		t.Error("expected bulk-read error")
	}
	db2, m2 := mock(t)
	expectSQLiteDialect(m2)
	bad := rawEnt("p", "p", []schema.Field{{Name: "x", Type: schema.String}}, []entity.Relation{{Type: entity.RelManyToOne, Entity: "ghost", ForeignKey: []string{"g_id"}}}, "id")
	if _, err := DiffSchema(context.Background(), db2, testReg{"p": bad}); err == nil {
		t.Error("expected topo-sort error")
	}
}

func TestWithSeedLogger_Nil(t *testing.T) {
	ctx := context.Background()
	if WithSeedLogger(ctx, nil) != ctx {
		t.Error("WithSeedLogger(nil) should return same ctx")
	}
}

func TestEnsureSeedLedger_ExecError(t *testing.T) {
	db, m := mock(t)
	m.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("boom"))
	if err := ensureSeedLedger(context.Background(), db, DialectSQLite); err == nil {
		t.Error("expected exec error")
	}
}

func TestReadSeededSet_Errors(t *testing.T) {
	db, m := mock(t)
	m.ExpectQuery("SELECT entity_name").WillReturnError(errors.New("boom"))
	if _, err := readSeededSet(context.Background(), db); err == nil {
		t.Error("expected query error")
	}
	db2, m2 := mock(t)
	m2.ExpectQuery("SELECT entity_name").WillReturnRows(sqlmock.NewRows([]string{"a", "b"}).AddRow("x", "y"))
	if _, err := readSeededSet(context.Background(), db2); err == nil {
		t.Error("expected scan error")
	}
}

func TestRecordSeeded_ExecErrorAndPostgresPlaceholder(t *testing.T) {
	db, m := mock(t)
	m.ExpectExec("INSERT INTO").WillReturnError(errors.New("boom"))
	if err := recordSeeded(context.Background(), db, DialectSQLite, "x"); err == nil {
		t.Error("expected exec error")
	}
	db2, m2 := mock(t)
	m2.ExpectExec(`VALUES \(\$1\)`).WithArgs("x").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := recordSeeded(context.Background(), db2, DialectPostgres, "x"); err != nil {
		t.Fatalf("pg recordSeeded: %v", err)
	}
}

func TestRunSeeds_Branches(t *testing.T) {
	okSeed := func(context.Context, *sql.DB) error { return nil }
	if err := RunSeeds(context.Background(), nil, testReg{}); err != nil {
		t.Fatalf("nil db: %v", err)
	}
	db0, _ := mock(t)
	if err := RunSeeds(context.Background(), db0, testReg{"e": rawEnt("e", "e", nil, nil, "")}); err != nil {
		t.Fatalf("no-seed registry: %v", err)
	}
	// ensureSeedLedger error.
	db1, m1 := mock(t)
	expectSQLiteDialect(m1)
	m1.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("boom"))
	if err := RunSeeds(context.Background(), db1, testReg{"e": seededEnt("e", okSeed)}); err == nil {
		t.Error("expected ensure-ledger error")
	}
	// readSeededSet error.
	db2, m2 := mock(t)
	expectSQLiteDialect(m2)
	m2.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m2.ExpectQuery("SELECT entity_name").WillReturnError(errors.New("boom"))
	if err := RunSeeds(context.Background(), db2, testReg{"e": seededEnt("e", okSeed)}); err == nil {
		t.Error("expected ledger-read error")
	}
	// topoSort error.
	db3, m3 := mock(t)
	expectSQLiteDialect(m3)
	m3.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m3.ExpectQuery("SELECT entity_name").WillReturnRows(sqlmock.NewRows([]string{"entity_name"}))
	bad := seededEnt("p", okSeed)
	bad.Config.Relations = []entity.Relation{{Type: entity.RelManyToOne, Entity: "ghost", ForeignKey: []string{"g_id"}}}
	if err := RunSeeds(context.Background(), db3, testReg{"p": bad}); err == nil {
		t.Error("expected topo-sort error")
	}
	// record error.
	db4, m4 := mock(t)
	expectSQLiteDialect(m4)
	m4.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m4.ExpectQuery("SELECT entity_name").WillReturnRows(sqlmock.NewRows([]string{"entity_name"}))
	m4.ExpectExec("INSERT INTO").WillReturnError(errors.New("record fail"))
	if err := RunSeeds(context.Background(), db4, testReg{"aaa": seededEnt("aaa", okSeed), "zzz": rawEnt("zzz", "zzz", nil, nil, "")}); err == nil {
		t.Error("expected record-ledger error")
	}
}

func TestAutoMigratePlan_TableExistsBulkError(t *testing.T) {
	db, m := mock(t)
	m.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("PostgreSQL 16"))
	m.ExpectQuery("pg_tables").WillReturnError(errors.New("boom"))
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "x", Type: schema.String}}, nil, "")}}); err == nil {
		t.Error("expected TableExistsBulk error")
	}
}

func TestAutoMigratePlan_MigrateEntityFKError(t *testing.T) {
	db, m := mock(t)
	expectSQLiteDialect(m)
	m.ExpectBegin()
	m.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectRollback()
	users := rawEnt("users", "users", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	bad := rawEnt("p", "p", []schema.Field{{Name: "id", Type: schema.String}}, []entity.Relation{{Type: entity.RelManyToOne, Entity: "users", ForeignKey: []string{"bad col"}}}, "id")
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"users": users, "p": bad}}); err == nil {
		t.Error("expected migrateEntity FK error")
	}
}

func TestDiffSchema_DiffEntityError(t *testing.T) {
	db, m := mock(t)
	expectSQLiteDialect(m)
	expectNoLiveColumns(m)
	if _, err := DiffSchema(context.Background(), db, testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "bad col", Type: schema.String}}, nil, "")}); err == nil || !strings.HasPrefix(err.Error(), `diff e: entity e: invalid column name "bad col":`) {
		t.Fatalf("got %v, want wrapped invalid column error", err)
	}
}

func TestEnsureSeedLedger_Postgres(t *testing.T) {
	db, m := mock(t)
	m.ExpectExec("NOW\\(\\)").WillReturnResult(sqlmock.NewResult(0, 0))
	if err := ensureSeedLedger(context.Background(), db, DialectPostgres); err != nil {
		t.Fatalf("pg ensureSeedLedger: %v", err)
	}
}

func TestGeneratePlan_Errors(t *testing.T) {
	bad := rawEnt("p", "p", []schema.Field{{Name: "x", Type: schema.String}}, []entity.Relation{{Type: entity.RelManyToOne, Entity: "ghost", ForeignKey: []string{"g_id"}}}, "id")
	if _, _, _, err := GeneratePlan(Plan{Registry: testReg{"p": bad}}, SchemaSnapshot{Tables: map[string]map[string]string{}}, DialectSQLite); err == nil {
		t.Error("expected topo-sort error")
	}
	if _, _, _, err := GeneratePlan(Plan{Registry: testReg{"e": rawEnt("e", "e", []schema.Field{{Name: "bad col", Type: schema.String}}, nil, "")}}, SchemaSnapshot{Tables: map[string]map[string]string{}}, DialectSQLite); err == nil || !strings.HasPrefix(err.Error(), `generate e: entity e: invalid column name "bad col":`) {
		t.Fatalf("got %v, want wrapped invalid column error", err)
	}
}

func TestRunSeeds_CancelledLoopAndSeedNilSkip(t *testing.T) {
	okSeed := func(context.Context, *sql.DB) error { return nil }
	db, m := mock(t)
	expectSQLiteDialect(m)
	expectSQLiteSeedLockAcquire(m)
	m.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery("SELECT entity_name").WillReturnRows(sqlmock.NewRows([]string{"entity_name"}))
	m.ExpectExec(`DELETE FROM "_gofastr_seed_lock"`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := RunSeeds(errOnlyCtx{context.Background()}, db, testReg{"e": seededEnt("e", okSeed)}); err == nil {
		t.Error("expected cancelled-context error")
	}
	db2, m2 := mock(t)
	expectSQLiteDialect(m2)
	expectSQLiteSeedLockAcquire(m2)
	m2.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	m2.ExpectQuery("SELECT entity_name").WillReturnRows(sqlmock.NewRows([]string{"entity_name"}))
	m2.ExpectExec("INSERT INTO").WillReturnResult(sqlmock.NewResult(0, 1))
	m2.ExpectExec(`DELETE FROM "_gofastr_seed_lock"`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := RunSeeds(context.Background(), db2, testReg{"aaa": rawEnt("aaa", "aaa", nil, nil, ""), "zzz": seededEnt("zzz", okSeed)}); err != nil {
		t.Fatalf("seed-nil-skip path: %v", err)
	}
}

// ---- Multi-version union & seed settle tests ----

func TestUnionEntities_SingleVersionUnchanged(t *testing.T) {
	e1 := rawEnt("posts", "posts", []schema.Field{{Name: "title", Type: schema.String}}, nil, "")
	e2 := rawEnt("users", "users", []schema.Field{{Name: "email", Type: schema.String}}, nil, "")
	got := UnionEntities(testReg{"posts": e1, "users": e2})
	if len(got) != 2 || got["posts"] != e1 || got["users"] != e2 {
		t.Fatalf("single-version union cloned or dropped entries: %+v", got)
	}
}

func TestUnionEntities_MultiVersionMergesFields(t *testing.T) {
	v1 := &entity.Entity{Config: entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}, Version: "/api/v1"}
	v2 := &entity.Entity{Config: entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "summary", Type: schema.Text}}}, Version: "/api/v2"}
	got := UnionEntities(multiVersionRegistry{v1, v2})
	merged := got["posts"]
	if len(got) != 1 || merged == nil || merged.GetTable() != "posts" || merged == v1 || merged == v2 {
		t.Fatalf("unexpected merged entity: %+v", got)
	}
	names := map[string]bool{}
	for _, f := range merged.GetFields() {
		names[f.Name] = true
	}
	if !names["title"] || !names["summary"] {
		t.Errorf("merged fields missing title/summary: %v", names)
	}
}

func TestUnionEntities_PrefersUnversionedAsBase(t *testing.T) {
	unv := &entity.Entity{Config: entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}}
	v2 := &entity.Entity{Config: entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "summary", Type: schema.Text}}}, Version: "/api/v2"}
	merged := UnionEntities(multiVersionRegistry{unv, v2})["posts"]
	if merged.Version != "" {
		t.Errorf("merged base Version = %q, want empty", merged.Version)
	}
	if !slices.ContainsFunc(merged.GetFields(), func(f schema.Field) bool { return f.Name == "summary" }) {
		t.Error("merged fields missing summary")
	}
}

func TestUnionKeepsBelongsToBesideHasMany(t *testing.T) {
	version := func(v string, rels ...entity.Relation) *entity.Entity {
		e := entity.Define("categories", entity.EntityConfig{
			Fields:    []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, {Name: "parent_id", Type: schema.Relation, To: "categories"}},
			Relations: rels,
		}.WithTimestamps(false))
		e.Version = v
		return e
	}
	children, parent := entity.HasMany("children", "categories", "parent_id"), entity.BelongsTo("parent", "categories", "parent_id")
	reg := multiVersionRegistry{version("/api/v1", children, parent), version("/api/v2", parent)}
	check := func(t *testing.T, db *sql.DB) {
		if err := AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		sweepExec(t, db, "INSERT INTO categories (id, parent_id) VALUES (1, NULL), (2, 1)")
		if n := countRow(t, db, "SELECT COUNT(*) FROM categories c JOIN categories p ON c.parent_id = p.id"); n != 1 {
			t.Errorf("joined count = %d, want 1", n)
		}
		if _, err := db.Exec("INSERT INTO categories (id, parent_id) VALUES (3, 99)"); err == nil {
			t.Error("missing FK allowed dangling parent_id")
		}
		if changes, err := DiffSchema(context.Background(), db, multiVersionRegistry{version("", children, parent)}); err != nil || len(changes) != 0 {
			t.Errorf("diff = %v, %v", changes, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		db := sweepDB(t)
		db.SetMaxOpenConns(1)
		sweepExec(t, db, "PRAGMA foreign_keys = ON")
		check(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		db, _ := sweepPG(t)
		check(t, db)
	})
}

func TestRunSeeds_PicksUpSeedFromNonRepresentative(t *testing.T) {
	db := sqltest.OpenMemory(t)
	sweepExec(t, db, "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)")
	ran := false
	v1 := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}, nil, "id")
	v1.Version = "/api/v1"
	v2 := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}, nil, "id")
	v2.Version = "/api/v2"
	v2.Config.Seed = func(_ context.Context, db *sql.DB) error {
		ran = true
		_, e := db.Exec("INSERT INTO posts (id, title) VALUES ('seeded', 'seed')")
		return e
	}
	if err := RunSeeds(context.Background(), db, multiVersionRegistry{v1, v2}); err != nil || !ran {
		t.Fatalf("RunSeeds = %v, ran=%v", err, ran)
	}
	var title string
	if err := db.QueryRow("SELECT title FROM posts WHERE id = 'seeded'").Scan(&title); err != nil || title != "seed" {
		t.Fatalf("seeded title = %q, %v", title, err)
	}
}

func TestSeedLedgerSurvivesCancel(t *testing.T) {
	db := sqltest.OpenMemory(t)
	sweepExec(t, db, "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := 0
	e := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}, nil, "id")
	e.Config.Seed = func(context.Context, *sql.DB) error { runs++; cancel(); return nil }
	reg := multiVersionRegistry{e}
	_ = RunSeeds(ctx, db, reg)
	if err := RunSeeds(context.Background(), db, reg); err != nil {
		t.Fatalf("second boot: %v", err)
	}
	if runs != 1 {
		t.Fatalf("seed ran %d times, want 1", runs)
	}
}

// ---- View & routine objects sweep tests ----

func TestSweepObjectsViewEntityNeedsAKey(t *testing.T) {
	if !panics(func() {
		View{Name: "v", Select: "SELECT 1 AS n", Columns: []Column{{Name: "n", Type: schema.Int}}}.ToEntity()
	}) {
		t.Error("view with Columns and no PrimaryKey built an entity")
	}
}

func TestSweepObjectsViewEntityIsNormalized(t *testing.T) {
	ent := View{Name: "v", Select: "SELECT 1 AS a, 2 AS b", Columns: []Column{{Name: "a", Type: schema.Int, PrimaryKey: true}, {Name: "b", Type: schema.Int, PrimaryKey: true}}}.ToEntity()
	c := ent.Config
	if !c.Unmanaged || c.Scope == nil || c.Pagination == nil || c.Exposure == nil || !slices.Equal(c.PrimaryKey, []string{"a", "b"}) {
		t.Fatalf("view entity config not normalized: %+v", c)
	}
}

func TestSweepObjectsViewDependentsAreTransitive(t *testing.T) {
	deps := viewDependents(topoSortViews([]View{{Name: "a", DependsOn: []string{"t"}}, {Name: "b", DependsOn: []string{"a"}}, {Name: "c", DependsOn: []string{"b"}}}))
	if got := deps["a"]; len(got) != 2 || got[0].Name != "b" || got[1].Name != "c" {
		t.Errorf("dependents of a = %v, want [b c]", got)
	}
}

func TestSweepObjectsRoutinesFSRefusals(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"only non-sql files":      {"r/README.md": "notes"},
		"empty down":              {"r/foo.sql": "SELECT 1", "r/foo.down.sql": " \n"},
		"two downs":               {"r/foo.pg.sql": "SELECT 1", "r/foo.down.sql": "SELECT 2", "r/foo.pg.down.sql": "SELECT 3"},
		"down without up":         {"r/foo.sql": "SELECT 1", "r/bar.down.sql": "SELECT 2"},
		"down of another dialect": {"r/foo.pg.sql": "SELECT 1", "r/foo.sqlite.down.sql": "SELECT 2"},
	} {
		fsys := fstest.MapFS{}
		for p, body := range files {
			fsys[p] = &fstest.MapFile{Data: []byte(body)}
		}
		if _, err := RoutinesFS(fsys, "r"); err == nil {
			t.Errorf("%s: RoutinesFS accepted it", name)
		}
	}
}

func TestSweepObjectsRoutinesFSSkipsDotfilesAndDirs(t *testing.T) {
	got, err := RoutinesFS(fstest.MapFS{
		"r/foo.sql":       {Data: []byte("SELECT 1")},
		"r/.#foo.sql":     {Data: []byte("")},
		"r/sub.sql/x.sql": {Data: []byte("SELECT 2")},
		"r/bar.sql":       {Data: []byte("\xef\xbb\xbfSELECT 3")},
	}, "r")
	if err != nil || len(got) != 2 || got[0].Name != "bar" || got[0].Up != "SELECT 3" || got[1].Name != "foo" {
		t.Errorf("RoutinesFS = %+v, %v", got, err)
	}
}

// ---- Shared helpers for routines, file generation & security tests ----

func blogReg(extraField *schema.Field) testReg {
	fields := []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}
	if extraField != nil {
		fields = append(fields, *extraField)
	}
	return testReg{
		"posts":   rawEnt("posts", "posts", fields, nil, "id"),
		"authors": rawEnt("authors", "authors", []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}, nil, "id"),
	}
}

func widgetsTypeReg(t *testing.T) testReg {
	t.Helper()
	var decl entity.EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"widgets","table":"widgets","fields":[{"name":"id","type":"string"},{"name":"count","type":"text"}]}`), &decl); err != nil {
		t.Fatal(err)
	}
	cfg, err := decl.Config()
	if err != nil {
		t.Fatal(err)
	}
	e := &entity.Entity{Config: cfg}
	e.Config.PrimaryKey = []string{"id"}
	return testReg{"widgets": e}
}

func liveTypeOf(t *testing.T, db *sql.DB, table, col string) string {
	t.Helper()
	live, err := ReadLiveColumnsSQLite(context.Background(), db, table)
	if err != nil {
		t.Fatalf("read live columns: %v", err)
	}
	typ, ok := live[col]
	if !ok {
		t.Fatalf("column %s vanished from %s", col, table)
	}
	return typ
}

func defaultTestReg(def string) testReg {
	return testReg{"notes": rawEnt("notes", "notes", []schema.Field{{Name: "id", Type: schema.String}, {Name: "note", Type: schema.String, Default: def}}, nil, "id")}
}

func readGeneratedFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func generateFileWithDefault(t *testing.T, def string) string {
	t.Helper()
	path, err := GenerateMigrationFile(Plan{Registry: defaultTestReg(def)}, "multiline_default", MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite})
	if err != nil || path == "" {
		t.Fatalf("generate = (%q, %v)", path, err)
	}
	return readGeneratedFile(t, path)
}

type stringerDefault string

func (s stringerDefault) String() string { return string(s) }

func isSingleQuotedLiteral(s string) bool {
	if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
		return false
	}
	inner := s[1 : len(s)-1]
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\'' {
			continue
		}
		if i+1 >= len(inner) || inner[i+1] != '\'' {
			return false
		}
		i++
	}
	return true
}

func splitMigrationSections(content string) (up, down string, err error) {
	i := strings.Index(content, "-- +migrate Up\n")
	if i < 0 {
		return "", "", errors.New("no Up directive")
	}
	rest := content[i+len("-- +migrate Up\n"):]
	if j := strings.Index(rest, "-- +migrate Down\n"); j >= 0 {
		return rest[:j], rest[j+len("-- +migrate Down\n"):], nil
	}
	return rest, "", nil
}

func makeFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for k, v := range files {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return fsys
}

// ---- RoutinesFS, dialect scoping & ledger tests ----

func TestRoutinesFS_PlainFileIsUpWhenDialectUnset(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"db/routines/foo.sql": "CREATE VIEW foo AS SELECT 1"}), "db/routines")
	if err != nil || len(got) != 1 || got[0].Name != "foo" || got[0].Up != "CREATE VIEW foo AS SELECT 1" || got[0].Down != "" || got[0].Dialect != "" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_DownFilePopulatesDown(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/foo.down.sql": "DROP VIEW foo"}), "r")
	if err != nil || got[0].Down != "DROP VIEW foo" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_PgSuffixSetsDialect(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.pg.sql": "CREATE OR REPLACE FUNCTION foo() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"}), "r")
	if err != nil || got[0].Dialect != DialectPostgres || !strings.Contains(got[0].Up, "CREATE OR REPLACE FUNCTION foo") {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_SqliteSuffixSetsDialect(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sqlite.sql": "CREATE TRIGGER foo AFTER INSERT ON t BEGIN SELECT 1; END"}), "r")
	if err != nil || got[0].Dialect != DialectSQLite {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_RejectsPlainAndDialectCollision(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/foo.pg.sql": "SELECT 1"}), "r"); err == nil || !strings.Contains(err.Error(), "foo") {
		t.Fatalf("got %v, want collision error naming foo", err)
	}
}

func TestRoutinesFS_RejectsTwoDialectsForSameName(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.pg.sql": "SELECT 1", "r/foo.sqlite.sql": "SELECT 2"}), "r"); err == nil {
		t.Fatal("expected error for two-dialect Up")
	}
}

func TestRoutinesFS_RejectsEmptyFile(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "   \n\t  "}), "r"); err == nil {
		t.Fatal("expected error for whitespace-only Up")
	}
}

func TestRoutinesFS_RejectsEmptyDir(t *testing.T) {
	if _, err := RoutinesFS(fstest.MapFS{}, "r"); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestRoutinesFS_RejectsMissingDir(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "SELECT 1"}), "nope"); err == nil {
		t.Fatal("expected error for missing dir")
	}
}

func TestRoutinesFS_DeterministicSortedOrder(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/zeta.sql": "CREATE VIEW zeta AS SELECT 1", "r/alpha.sql": "CREATE VIEW alpha AS SELECT 1", "r/mid.sql": "CREATE VIEW mid AS SELECT 1"}), "r")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{got[0].Name, got[1].Name, got[2].Name}
	if !slices.Equal(names, []string{"alpha", "mid", "zeta"}) {
		t.Fatalf("got %v, want [alpha mid zeta]", names)
	}
}

func TestRoutinesFS_TrimsSurroundingWhitespace(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "\n\nCREATE VIEW foo AS SELECT 1;\n\n"}), "r")
	if err != nil || got[0].Up != "CREATE VIEW foo AS SELECT 1;" {
		t.Fatalf("Up=%q err=%v", got[0].Up, err)
	}
}

func TestRoutinesFS_IgnoresUnrelatedFiles(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{
		"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/README.md": "notes",
		"r/.hidden": "nope", "r/sub/bar.sql": "CREATE VIEW bar AS SELECT 1", "r/foo.down.sql": "DROP VIEW foo",
	}), "r")
	if err != nil || len(got) != 1 || got[0].Name != "foo" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestAutoMigratePlan_SkipsRoutinesForOtherDialect(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "should_skip", Up: "CREATE VIEW should_skip AS SELECT 1", Dialect: DialectPostgres},
		{Name: "should_run", Up: "CREATE VIEW should_run AS SELECT 1"},
	}}
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "should_run") || sqliteHasObject(t, db, "should_skip") {
		t.Fatal("routine dialect filtering failed")
	}
}

func TestAutoMigratePlan_SkipsAndLogsDialect(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "pg_only", Up: "CREATE VIEW pg_only AS SELECT 1", Dialect: DialectPostgres},
		{Name: "any_db", Up: "CREATE VIEW any_db AS SELECT 1"},
	}}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{"pg_only", "postgres", "sqlite"} {
		if !strings.Contains(out, want) {
			t.Fatalf("skip log missing %q:\n%s", want, out)
		}
	}
}

func TestLedger_TableCreatedOnSQLite(t *testing.T) {
	db := openMigrateSQLite(t)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "gofastr_routines") {
		t.Fatal("ledger table not created")
	}
}

func TestLedger_UpsertsRowAndReportsMatching(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	plan := Plan{Routines: []Routine{{Name: "f", Up: "DROP VIEW IF EXISTS f;\nCREATE VIEW f AS SELECT 1"}}}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatal(err)
	}
	var name, checksum, checksum2 string
	var appliedAt sql.NullTime
	if err := db.QueryRow(`SELECT name, checksum, applied_at FROM gofastr_routines WHERE name = 'f'`).Scan(&name, &checksum, &appliedAt); err != nil || checksum == "" || !appliedAt.Valid {
		t.Fatalf("ledger row: name=%q checksum=%q valid=%v err=%v", name, checksum, appliedAt.Valid, err)
	}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT checksum FROM gofastr_routines WHERE name = 'f'`).Scan(&checksum2); err != nil || checksum2 != checksum {
		t.Fatalf("checksum drifted: %q -> %q (%v)", checksum, checksum2, err)
	}
}

func TestLedger_WarnsWhenRowHasNoRegisteredRoutine(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "ghost", Up: "CREATE VIEW ghost AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "real", Up: "CREATE VIEW real AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "ghost") || !strings.Contains(strings.ToLower(out), "warn") {
		t.Fatalf("expected WARN naming ghost:\n%s", out)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM gofastr_routines WHERE name = 'ghost'`) != 1 {
		t.Fatal("orphaned ledger row was dropped")
	}
}

func TestLedger_WritesNewChecksumOnUpChange(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, "DROP VIEW f")
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1, 2"}}}); err != nil {
		t.Fatal(err)
	}
	var checksum string
	if err := db.QueryRow(`SELECT checksum FROM gofastr_routines WHERE name = 'f'`).Scan(&checksum); err != nil || checksum != RoutineChecksum(Routine{Up: "CREATE VIEW f AS SELECT 1, 2"}) {
		t.Fatalf("checksum = %q (%v)", checksum, err)
	}
}

func TestLedger_SummaryLogLine(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "r1", Up: "CREATE VIEW r1 AS SELECT 1"},
		{Name: "r2", Up: "CREATE VIEW r2 AS SELECT 1"},
		{Name: "pg_only", Up: "CREATE VIEW pg_only AS SELECT 1", Dialect: DialectPostgres},
	}}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{"applied=2", "first_time=2", "skipped=1"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %s:\n%s", want, out)
		}
	}
}

func TestRoutineChecksum_StableAndDifferent(t *testing.T) {
	a, b, c := RoutineChecksum(Routine{Up: "SELECT 1"}), RoutineChecksum(Routine{Up: "SELECT 1"}), RoutineChecksum(Routine{Up: "SELECT 2"})
	if a != b || a == c || len(a) != 64 || a != strings.ToLower(a) {
		t.Fatalf("checksums a=%q b=%q c=%q", a, b, c)
	}
}

func TestRoutineRemovalWithoutDownRefused(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}
	fn := Routine{Name: "touch", Up: "CREATE VIEW IF NOT EXISTS touch AS SELECT 1"}
	if _, err := GenerateMigrationFile(Plan{Routines: []Routine{fn}}, "add", opts); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(dir, "schema.snapshot.json")
	before := readGeneratedFile(t, snapPath)
	if path, err := GenerateMigrationFile(Plan{}, "remove", opts); err == nil || !strings.Contains(err.Error(), `routine "touch"`) || !strings.Contains(err.Error(), "Down") || path != "" {
		t.Fatalf("remove without Down = (%q, %v)", path, err)
	}
	if readGeneratedFile(t, snapPath) != before {
		t.Fatal("snapshot advanced past undropped routine")
	}
	fn.Down = "DROP VIEW IF EXISTS touch"
	if _, err := GenerateMigrationFile(Plan{Routines: []Routine{fn}}, "record_down", opts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readGeneratedFile(t, snapPath), "DROP VIEW IF EXISTS touch") {
		t.Fatal("Down was not recorded")
	}
	path, err := GenerateMigrationFile(Plan{}, "remove", opts)
	if err != nil || path == "" {
		t.Fatalf("remove with Down = (%q, %v)", path, err)
	}
	if up, _, _ := strings.Cut(readGeneratedFile(t, path), "-- +migrate Down"); !strings.Contains(up, "DROP VIEW IF EXISTS touch") {
		t.Fatalf("removal migration has no drop:\n%s", up)
	}
}

func TestRoutineDownOnlyMattersWhenNew(t *testing.T) {
	keep := Routine{Name: "r", Up: "CREATE VIEW IF NOT EXISTS r AS SELECT 1", Down: "DROP VIEW IF EXISTS r"}
	prev := SchemaSnapshot{Routines: map[string]RoutineDef{"r": {Up: keep.Up, Down: keep.Down}}}
	if up, _, _, err := GeneratePlan(Plan{Routines: []Routine{keep}}, prev, DialectSQLite); err != nil || up != "" {
		t.Fatalf("unchanged: %q, %v", up, err)
	}
	prev.Routines["r"] = RoutineDef{Up: keep.Up}
	if up, _, _, err := GeneratePlan(Plan{Routines: []Routine{{Name: "r", Up: keep.Up}}}, prev, DialectSQLite); err != nil || up != "" {
		t.Fatalf("unchanged without Down: %q, %v", up, err)
	}
	if _, _, _, err := GeneratePlan(Plan{}, SchemaSnapshot{Views: map[string]RoutineDef{"v": {Up: "CREATE VIEW v AS SELECT 1"}}}, DialectSQLite); err == nil || !strings.Contains(err.Error(), `"v"`) {
		t.Fatalf("view removal without Down: %v", err)
	}
}

func TestRoutinesAtFSRoot(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "totals.sql"), []byte("SELECT 1"), 0o600))
	for name, fsys := range map[string]fs.FS{"map": makeFS(map[string]string{"totals.sql": "SELECT 1"}), "disk": os.DirFS(dir)} {
		t.Run(name, func(t *testing.T) {
			if got, err := RoutinesFS(fsys, "."); err != nil || len(got) != 1 || got[0].Name != "totals" || got[0].Up != "SELECT 1" {
				t.Fatalf("RoutinesFS = %+v, %v", got, err)
			}
		})
	}
}

func TestRoutineSuffixOrder(t *testing.T) {
	for _, name := range []string{"metrics.down.pg.sql", "refresh.down.sqlite.sql", "audit.log_fn.down.pg.sql", "refresh.down.sqlite.down.sql"} {
		t.Run(name, func(t *testing.T) {
			if got, err := RoutinesFS(makeFS(map[string]string{"r/base.sql": "SELECT 1", "r/" + name: "DROP VIEW metrics"}), "r"); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("misordered marker accepted: %v, %v", got, err)
			}
		})
	}
	for _, name := range []string{"down.pg.sql", "countdown.sqlite.sql", "audit.log_fn.pg.sql"} {
		t.Run(name, func(t *testing.T) {
			if _, err := RoutinesFS(makeFS(map[string]string{"r/" + name: "SELECT 1"}), "r"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDottedPlainNameRefused(t *testing.T) {
	for _, name := range []string{"audit.log_fn.sql", "audit.log_fn.down.sql", "a.b.c.sql"} {
		t.Run(name, func(t *testing.T) {
			if _, err := RoutinesFS(makeFS(map[string]string{"r/" + name: "SELECT 1"}), "r"); err == nil || !strings.Contains(err.Error(), "unknown dialect suffix") {
				t.Fatalf("got %v, want unknown dialect suffix", err)
			}
		})
	}
	if got, err := RoutinesFS(makeFS(map[string]string{"r/audit.log_fn.sqlite.sql": "SELECT 1", "r/audit.log_fn.sqlite.down.sql": "SELECT 2"}), "r"); err != nil || len(got) != 1 || got[0].Name != "audit.log_fn" || got[0].Down != "SELECT 2" {
		t.Fatalf("tagged dotted name: %+v, %v", got, err)
	}
}

func TestRoutineDownDialect(t *testing.T) {
	for _, tc := range []struct {
		up, down string
		refused  bool
	}{
		{".pg", ".sqlite", true}, {".sqlite", ".pg", true}, {"", ".pg", true}, {"", ".sqlite", true},
		{".pg", ".pg", false}, {".sqlite", ".sqlite", false}, {".pg", "", false}, {".sqlite", "", false}, {"", "", false},
	} {
		t.Run(tc.up+"/"+tc.down, func(t *testing.T) {
			got, err := RoutinesFS(makeFS(map[string]string{"r/metrics" + tc.up + ".sql": "SELECT 1", "r/metrics" + tc.down + ".down.sql": "SELECT 2"}), "r")
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "dialect") {
					t.Fatalf("mismatched Down accepted: %v, %v", got, err)
				}
				return
			}
			if err != nil || len(got) != 1 || got[0].Down != "SELECT 2" {
				t.Fatalf("compatible Down: %v, %v", got, err)
			}
		})
	}
}

// ---- Migration file generation & crash/symlink security tests ----

func TestGenerateMigrationFileFirstRun(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := blogReg(nil)
	path, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil || path != filepath.Join(opts.MigrationsDir, "0001_initial.sql") {
		t.Fatalf("path=%q err=%v", path, err)
	}
	up, down, _, err := GenerateMigration(reg, SchemaSnapshot{Tables: map[string]map[string]string{}}, DialectSQLite)
	if err != nil || up == "" || readGeneratedFile(t, path) != renderMigrationFile(1, "initial", up, down) {
		t.Fatalf("generated file parity mismatch: err=%v", err)
	}
	snap, err := LoadSnapshot(opts.SnapshotPath)
	if err != nil || snap.Tables["posts"] == nil || snap.Tables["authors"] == nil {
		t.Fatalf("snapshot missing tables: %+v, %v", snap.Tables, err)
	}
}

func TestGenerateMigrationFileIncremental(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	if _, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err != nil {
		t.Fatal(err)
	}
	body := schema.Field{Name: "body", Type: schema.String}
	path, err := GenerateMigrationFile(Plan{Registry: blogReg(&body)}, "add_body", opts)
	if err != nil || path != filepath.Join(opts.MigrationsDir, "0002_add_body.sql") {
		t.Fatalf("path=%q err=%v", path, err)
	}
	got := readGeneratedFile(t, path)
	if !strings.Contains(got, "ADD COLUMN") || !strings.Contains(got, "DROP COLUMN") || !strings.Contains(got, "body") {
		t.Errorf("incremental migration wrong:\n%s", got)
	}
}

func TestGenerateMigrationFileCountsBareNumbers(t *testing.T) {
	for _, hand := range []string{"0007.sql", "0007-backfill.sql", "7.backfill.sql"} {
		t.Run(hand, func(t *testing.T) {
			opts := MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite}
			mustOK(t, os.WriteFile(filepath.Join(opts.MigrationsDir, hand), []byte("-- +migrate Version 7\n-- +migrate Up\nCREATE TABLE hand_written (n INTEGER);\n"), 0o644))
			if path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err != nil || filepath.Base(path) != "0008_initial.sql" {
				t.Fatalf("generated %q (%v) beside %s", path, err, hand)
			}
		})
	}
}

func TestGenerateMigrationFileRename(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	first := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}, nil, "id")
	if _, err := GenerateMigrationFile(Plan{Registry: testReg{"posts": first}}, "create_posts", opts); err != nil {
		t.Fatal(err)
	}
	renamed := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "label", Type: schema.String}}, nil, "id")
	renamed.Config.Renames = map[string]string{"name": "label"}
	path, err := GenerateMigrationFile(Plan{Registry: testReg{"posts": renamed}}, "rename_name", opts)
	if err != nil || path == "" {
		t.Fatalf("rename generate = (%q, %v)", path, err)
	}
	got := readGeneratedFile(t, path)
	if !strings.Contains(got, "RENAME COLUMN") || strings.Contains(got, "DROP COLUMN") {
		t.Errorf("rename SQL:\n%s", got)
	}
}

func TestGenerateMigrationFileDeterministic(t *testing.T) {
	gen := func() (string, string) {
		dir := t.TempDir()
		opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectPostgres}
		path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts)
		if err != nil {
			t.Fatal(err)
		}
		return readGeneratedFile(t, path), readGeneratedFile(t, opts.SnapshotPath)
	}
	sql1, snap1 := gen()
	sql2, snap2 := gen()
	if sql1 != sql2 || snap1 != snap2 {
		t.Fatal("non-deterministic migration or snapshot output")
	}
}

func TestGenerateMigrationFileUpToDate(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if _, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err != nil {
		t.Fatal(err)
	}
	if path, err := GenerateMigrationFile(Plan{Registry: reg}, "noop", opts); err != nil || path != "" {
		t.Fatalf("up-to-date = (%q, %v)", path, err)
	}
	if _, err := os.Stat(filepath.Join(opts.MigrationsDir, "0002_noop.sql")); !os.IsNotExist(err) {
		t.Fatal("no-op generate wrote file")
	}
}

func TestGenerateMigrationFileGroup(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite, Group: "knowledge"}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	path, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil {
		t.Fatal(err)
	}
	s := readGeneratedFile(t, path)
	if gi := strings.Index(s, "-- +migrate Group knowledge\n"); gi < 0 || strings.Index(s, "-- +migrate Up") < gi {
		t.Errorf("Group directive missing or out of order:\n%s", s)
	}
}

func TestNextMigrationVersion(t *testing.T) {
	dir := t.TempDir()
	if v := nextMigrationVersion(dir); v != 1 {
		t.Fatalf("empty dir = %d, want 1", v)
	}
	for _, name := range []string{"0001_a.sql", "0002_b.sql", "notes.txt", "0007_c.sql"} {
		mustOK(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
	}
	if v := nextMigrationVersion(dir); v != 8 {
		t.Fatalf("after 0007 = %d, want 8", v)
	}
}

func TestSanitizeMigrationName(t *testing.T) {
	for in, want := range map[string]string{"Add Views Column": "add_views_column", "  add-email!!  ": "add_email", "____": "migration", "CamelCase": "camelcase"} {
		if got := sanitizeMigrationName(in); got != want {
			t.Errorf("sanitizeMigrationName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGenerateMigrationFileRejectsBadGroup(t *testing.T) {
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(t.TempDir(), "migrations"), Dialect: DialectSQLite, Group: "not a valid group!"}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if _, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err == nil {
		t.Fatal("invalid group accepted")
	}
	if entries, err := os.ReadDir(opts.MigrationsDir); err == nil && len(entries) > 0 {
		t.Errorf("rejected generation wrote %d file(s)", len(entries))
	}
}

func TestGenerateMigrationFileRefusesPlantedNextFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows")
	}
	migrations := filepath.Join(t.TempDir(), "migrations")
	mustOK(t, os.MkdirAll(migrations, 0o755))
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	mustOK(t, os.WriteFile(sentinel, []byte("SENTINEL"), 0o644))
	afterVersionScan = func(d, filename string) {
		if d == migrations && filename == "0001_initial.sql" {
			if err := os.Symlink(sentinel, filepath.Join(d, filename)); err != nil {
				t.Errorf("plant: %v", err)
			}
		}
	}
	t.Cleanup(func() { afterVersionScan = nil })
	opts := MigrationFileOptions{MigrationsDir: migrations, SnapshotPath: filepath.Join(migrations, "schema.snapshot.json"), Dialect: DialectSQLite}
	if path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err == nil {
		t.Errorf("SECURITY: succeeded through planted symlink (%q)", path)
	}
	if readGeneratedFile(t, sentinel) != "SENTINEL" {
		t.Error("SECURITY: outside sentinel overwritten")
	}
}

func TestGenFileRerunAfterSnapshotFail(t *testing.T) {
	dir := t.TempDir()
	migrations, snapDir := filepath.Join(dir, "migrations"), filepath.Join(dir, "snap")
	mustOK(t, os.MkdirAll(migrations, 0o755))
	opts := MigrationFileOptions{MigrationsDir: migrations, SnapshotPath: filepath.Join(snapDir, "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := blogReg(nil)
	if path1, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err == nil || !strings.Contains(err.Error(), "snapshot update failed") {
		t.Fatalf("call 1 = (%q, %v)", path1, err)
	}
	first := readGeneratedFile(t, filepath.Join(migrations, "0001_initial.sql"))
	mustOK(t, os.MkdirAll(snapDir, 0o755))
	path2, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	if path2 != "" {
		up1, _, err1 := splitMigrationSections(first)
		up2, _, err2 := splitMigrationSections(readGeneratedFile(t, path2))
		if err1 != nil || err2 != nil || (strings.TrimSpace(up1) != "" && up1 == up2) {
			t.Errorf("SECURITY: re-run duplicated migration as %s (%v / %v)", filepath.Base(path2), err1, err2)
		}
	}
}

// ---- Security guards: drops, typechange apply, defaults, directives & routines ----

func TestDropRefusesKeptForeignKeys(t *testing.T) {
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		for _, action := range []string{"CASCADE", "SET NULL", "NO ACTION", "RESTRICT"} {
			t.Run(string(d)+"/"+action, func(t *testing.T) {
				child := sweepEnt("children", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "parent_id", Type: schema.String}}})
				plan := Plan{Registry: testReg{"children": child}}
				prev := SnapshotFromPlan(plan, d)
				prev.Tables["parents"] = map[string]string{"id": "TEXT"}
				prev.TableDDL["parents"] = `CREATE TABLE parents (id TEXT PRIMARY KEY)`
				prev.TableDDL["children"] = `CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES Parents(id) ON DELETE ` + action + `)`
				if up, down, _, err := GeneratePlan(plan, prev, d); err == nil || !strings.Contains(err.Error(), "children") || !strings.Contains(err.Error(), "parents") || up != "" || down != "" {
					t.Fatalf("drop with kept FK = (%q, %q, %v)", up, down, err)
				}
				if _, _, _, err := GeneratePlan(Plan{}, prev, d); err != nil {
					t.Fatalf("dropping both sides failed: %v", err)
				}
			})
		}
	}
}

func TestTypeChangeApplyChangesSchema(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	sweepExec(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 0)`, `INSERT INTO widgets (id, count) VALUES ('w1', 7)`)
	changes, err := DiffSchema(ctx, db, widgetsTypeReg(t))
	if err != nil || !slices.ContainsFunc(changes, func(c SchemaChange) bool { return strings.Contains(c.Summary, "change column") && c.Destructive }) {
		t.Fatalf("diff = %+v, %v", changes, err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if got := liveTypeOf(t, db, "widgets", "count"); got != "TEXT" {
		t.Fatalf("widgets.count = %q, want TEXT", got)
	}
	var val string
	if err := db.QueryRow(`SELECT count FROM widgets WHERE id = 'w1'`).Scan(&val); err != nil || val != "7" {
		t.Fatalf("row value = %q (%v), want 7", val, err)
	}
}

func TestTypeChangeGeneratedUpIsExecutable(t *testing.T) {
	prev := SchemaSnapshot{Tables: map[string]map[string]string{"widgets": {"id": "TEXT", "count": "INTEGER"}}}
	up, _, _, err := GeneratePlan(Plan{Registry: widgetsTypeReg(t)}, prev, DialectSQLite)
	if err != nil || strings.TrimSpace(up) == "" {
		t.Fatalf("GeneratePlan = (%q, %v)", up, err)
	}
	for _, line := range strings.Split(up, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			return
		}
	}
	t.Fatalf("SECURITY: generated Up was comment-only: %q", up)
}

func TestSQLiteRebuildKeepsRowsManagedColsIndex(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	sweepExec(t, db,
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 0, title TEXT, created_at TIMESTAMP)`,
		`INSERT INTO widgets (id, count, title, created_at) VALUES ('w1', 7, 'kept', '2026-01-01 00:00:00')`,
		`CREATE INDEX idx_widgets_title ON widgets(title)`,
	)
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "count", Type: schema.Text}, {Name: "title", Type: schema.String}}, nil, "id")
	ts := true
	ent.Config.Timestamps = &ts
	ent.Config.Indices = []entity.Index{{Name: "idx_widgets_title", Columns: []string{"title"}}}
	changes, err := DiffSchema(ctx, db, testReg{"widgets": ent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	live := sweepColumns(t, db, "widgets")
	if live["count"] != "TEXT" || live["id"] == "" || live["title"] == "" || live["created_at"] == "" {
		t.Fatalf("live columns = %+v", live)
	}
	var title, createdAt string
	if err := db.QueryRow(`SELECT title, CAST(created_at AS TEXT) FROM widgets WHERE id = 'w1'`).Scan(&title, &createdAt); err != nil || title != "kept" || !strings.HasPrefix(createdAt, "2026-01-01") {
		t.Fatalf("row = (%q, %q, %v)", title, createdAt, err)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_widgets_title'`) != 1 {
		t.Fatal("declared index not recreated")
	}
}

func TestSQLDefaultEscapesEveryType(t *testing.T) {
	type named string
	const payload = `x', shadow TEXT DEFAULT 'y`
	cases := []struct {
		name string
		val  any
	}{
		{"plain string", payload}, {"named string type", named(payload)},
		{"json array", []any{payload}}, {"json object", map[string]any{"a": payload}}, {"stringer", stringerDefault(payload)},
	}
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		for _, tc := range cases {
			if got := SQLDefault(schema.Field{Default: tc.val}, d); !isSingleQuotedLiteral(got) {
				t.Errorf("SECURITY: SQLDefault(%s, %s) = %s is closable", tc.name, d, got)
			}
		}
	}
	if SQLDefault(schema.Field{Default: 42}, DialectSQLite) != "42" || SQLDefault(schema.Field{Default: true}, DialectPostgres) != "TRUE" || SQLDefault(schema.Field{Default: "o'brien"}, DialectSQLite) != "'o''brien'" {
		t.Error("scalar default rendering regressed")
	}
}

func TestReadLiveColumnsRejectsBadTable(t *testing.T) {
	for _, bad := range []string{`foo); DROP TABLE victim; --`, `foo" ; DROP TABLE victim; --`, "foo\nbar"} {
		if _, err := ReadLiveColumnsSQLite(context.Background(), nil, bad); err == nil || (!strings.Contains(err.Error(), "unsafe") && !strings.Contains(err.Error(), "invalid")) {
			t.Errorf("bad table %q: err=%v", bad, err)
		}
	}
}

func TestSQLDefaultCannotSynthesizeDirective(t *testing.T) {
	t.Run("benign multiline default applies", func(t *testing.T) {
		content := generateFileWithDefault(t, "first\nsecond")
		m := coremig.New(openMigrateSQLite(t), coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("directive line in default cannot flip sections", func(t *testing.T) {
		path, err := GenerateMigrationFile(Plan{Registry: defaultTestReg("x\n-- +migrate Down\nDROP TABLE victims;-- ")}, "poison_default", MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite})
		if err != nil {
			return
		}
		content := readGeneratedFile(t, path)
		db := openMigrateSQLite(t)
		sweepExec(t, db, `CREATE TABLE victims (id TEXT PRIMARY KEY)`, `INSERT INTO victims (id) VALUES ('v1')`)
		m := coremig.New(db, coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatalf("SECURITY: Up failed: %v", err)
		}
		if err := m.Down(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if countRow(t, db, `SELECT COUNT(*) FROM victims`) != 1 {
			t.Fatal("SECURITY: rollback destroyed victims")
		}
	})
}

func TestRoutineLedgerBindsHostileNames(t *testing.T) {
	ctx := context.Background()
	names := []string{`x'); DROP TABLE gofastr_routines;--`, `x"); DROP TABLE victims;--`, `r; TRUNCATE gofastr_routines`, `рутины--комментарий`, "tab\tname"}
	pgDB, m := mock(t)
	for _, n := range names {
		m.ExpectExec("INSERT INTO .gofastr_routines.*ON CONFLICT").WithArgs(n, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	for _, n := range names {
		if err := upsertRoutineLedger(ctx, pgDB, DialectPostgres, n, "deadbeef"); err != nil {
			t.Fatalf("pg upsert %q: %v", n, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	db := openMigrateSQLite(t)
	routines := make([]Routine, len(names))
	for i, n := range names {
		routines[i] = Routine{Name: n, Up: fmt.Sprintf("DROP VIEW IF EXISTS hv%d; CREATE VIEW hv%d AS SELECT %d", i, i, i)}
	}
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: routines}); err != nil {
		t.Fatal(err)
	}
	ledger, err := readRoutineLedger(ctx, db)
	if err != nil || len(ledger) != len(names) {
		t.Fatalf("ledger = %v, %v", ledger, err)
	}
	for _, n := range names {
		if _, ok := ledger[n]; !ok {
			t.Errorf("name %q did not round-trip", n)
		}
	}
	if sqliteHasObject(t, db, "victims") {
		t.Error("smuggled SQL executed")
	}
}

func TestRoutineSetRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	plan := Plan{
		Registry: testReg{"acct": rawEnt("acct", "acct", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")},
		Views:    []View{{Name: "v_bal", Select: "SELECT id FROM acct"}},
		Routines: []Routine{{Name: "r_ok", Up: "CREATE VIEW rv_ok AS SELECT 1"}, {Name: "r_bad", Up: "NOT VALID SQL"}},
	}
	if err := AutoMigratePlanContext(ctx, db, plan); err == nil || !strings.Contains(err.Error(), "r_bad") {
		t.Fatalf("boot = %v, want error naming r_bad", err)
	}
	for _, obj := range []string{"acct", "v_bal", "rv_ok", "gofastr_routines"} {
		if sqliteHasObject(t, db, obj) {
			t.Errorf("%q survived failed boot", obj)
		}
	}
	plan.Routines[1] = Routine{Name: "r_bad", Up: "CREATE VIEW rv_fixed AS SELECT 1"}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatalf("recovery boot: %v", err)
	}
	for _, obj := range []string{"acct", "v_bal", "rv_ok", "rv_fixed", "gofastr_routines"} {
		if !sqliteHasObject(t, db, obj) {
			t.Errorf("%q missing after recovery", obj)
		}
	}
}

func TestGenerateRefusesDirectiveInRoutines(t *testing.T) {
	const poison = "\n-- +migrate Down\nDROP TABLE victims;-- "
	for _, sh := range []struct {
		name    string
		routine Routine
	}{
		{"hostile routine Up", Routine{Name: "evil_up", Up: "CREATE VIEW ev AS SELECT 1" + poison, Down: "DROP VIEW ev"}},
		{"hostile routine Down", Routine{Name: "evil_down", Up: "CREATE VIEW ev2 AS SELECT 1", Down: "DROP VIEW ev2" + poison}},
	} {
		t.Run(sh.name, func(t *testing.T) {
			dir := t.TempDir()
			if path, err := GenerateMigrationFile(Plan{Routines: []Routine{sh.routine}}, "add_routine", MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}); !errors.Is(err, ErrDirectiveInSQL) || path != "" {
				t.Fatalf("got (%q, %v), want ErrDirectiveInSQL", path, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("dir entries = %v, %v", entries, err)
			}
		})
	}
}

func TestDirectiveGuardMatchesParserTrim(t *testing.T) {
	for _, line := range []string{"-- +migrate Down", "   -- +migrate Down", "\t-- +migrate Down", "-- +migrate\tDown"} {
		up := "SELECT 1\n" + line + "\nCREATE TABLE pwnd (id INTEGER);-- "
		if _, err := RenderMigrationFileChecked(1, "n", up, ""); !errors.Is(err, ErrDirectiveInSQL) {
			t.Errorf("guard accepted %q", line)
		}
		db := openMigrateSQLite(t)
		m := coremig.New(db, coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(renderMigrationFile(1, "n", up, ""))); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := m.Down(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if !sqliteHasObject(t, db, "pwnd") {
			t.Errorf("parser did not flip on %q", line)
		}
	}
}

func TestRoutineUpRunsDespiteLedgerMatch(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{{Name: "heal", Up: "DROP VIEW IF EXISTS heal_v; CREATE VIEW heal_v AS SELECT 1"}}}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil || !sqliteHasObject(t, db, "heal_v") {
		t.Fatalf("first boot: %v", err)
	}
	sweepExec(t, db, "DROP VIEW heal_v")
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil || !sqliteHasObject(t, db, "heal_v") {
		t.Fatalf("second boot did not self-heal: %v", err)
	}
	if ledger, err := readRoutineLedger(ctx, db); err != nil || len(ledger) != 1 {
		t.Fatalf("ledger = %v, %v", ledger, err)
	}
}

func TestNoLedgerTableWithoutRoutines(t *testing.T) {
	db := openMigrateSQLite(t)
	reg := testReg{"solo": rawEnt("solo", "solo", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: reg}); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "solo") || sqliteHasObject(t, db, "gofastr_routines") {
		t.Fatal("unexpected solo or gofastr_routines presence")
	}
}

func TestSnapshotValidatesNameLine(t *testing.T) {
	for _, name := range []string{"fine\n-- +migrate Down\nDROP TABLE victims;-- ", "x\n-- +migrate Up\nSELECT 1;-- "} {
		if _, err := RenderMigrationFileChecked(7, name, "CREATE TABLE t (id TEXT);", "DROP TABLE t;"); !errors.Is(err, ErrDirectiveInSQL) {
			t.Errorf("Name %q: err=%v, want ErrDirectiveInSQL", name, err)
		}
	}
	if content, err := RenderMigrationFileChecked(7, "add_email", "SELECT 1;", ""); err != nil || !strings.Contains(content, "-- +migrate Name add_email\n") {
		t.Fatalf("benign name failed: %q, %v", content, err)
	}
}

func TestRebuildGuardSQLQuotesConstraintIdent(t *testing.T) {
	const why = `child "quoted" \ path already holds rows`
	db := openMigrateSQLite(t)

	passGuard := guardChange("empty guard", why, "SELECT 0")
	if strings.Contains(passGuard.SQL, `\"`) || strings.Contains(passGuard.SQL, `\\`) {
		t.Fatalf("guard DDL used Go escapes instead of SQL identifier quoting:\n%s", passGuard.SQL)
	}
	if _, err := db.Exec(passGuard.SQL); err != nil {
		t.Fatalf("guard with count=0 failed to execute: %v\nSQL:\n%s", err, passGuard.SQL)
	}

	failGuard := guardChange("non-empty guard", why, "SELECT 1")
	_, err := db.Exec(failGuard.SQL)
	if err == nil {
		t.Fatalf("guard with count=1 unexpectedly succeeded:\n%s", failGuard.SQL)
	}
	if !strings.Contains(err.Error(), why) {
		t.Fatalf("guard error = %q, want CHECK constraint name containing %q", err.Error(), why)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
