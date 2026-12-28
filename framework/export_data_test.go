package framework

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A BLOB or bytea restores byte for byte and as bytes: the export wrote
// string(x), which JSON turned into U+FFFD for invalid UTF-8, and the
// restore wrote TEXT where the source held a BLOB.
func TestImportKeepsBinaryBytes(t *testing.T) {
	datexport.Reset(t)
	want := map[string][]byte{"bad": {0xFF, 0x80, 0x00, 'h'}, "utf8": []byte("hi")}
	build := rawTableApp("blobs", `CREATE TABLE blobs (id TEXT PRIMARY KEY, data BLOB)`, `CREATE TABLE blobs (id TEXT PRIMARY KEY, data BYTEA)`, "id", "data")
	forEachRestore(t, build, func(t *testing.T, db *sql.DB) {
		for id, b := range want {
			privExec(t, db, `INSERT INTO blobs (id, data) VALUES ($1, $2)`, id, b)
		}
	}, func(t *testing.T, dst *sql.DB, d migrate.Dialect) {
		for id, b := range want {
			var got []byte
			must(t, dst.QueryRow(`SELECT data FROM blobs WHERE id = $1`, id).Scan(&got))
			checkTruef(t, bytes.Equal(got, b), "%s = %x, want %x", id, got, b)
			if d == migrate.DialectSQLite {
				checkEq(t, privStr(t, dst, `SELECT typeof(data) FROM blobs WHERE id = $1`, id), "blob", id)
			}
		}
	})
}

// The Postgres driver returns numeric and json as []byte text: those stay
// readable strings in the archive, only bytea is tagged.
func TestExportKeepsPgTextAsText(t *testing.T) {
	datexport.Reset(t)
	db := testdb.Open(t, migrate.DialectPostgres)
	app := rawTableApp("amounts", "", `CREATE TABLE amounts (id TEXT PRIMARY KEY, n NUMERIC, j JSONB)`, "id", "n", "j")(t, db)
	execSQL(t, db, `INSERT INTO amounts (id, n, j) VALUES ('a', 1.50, '{"k":1}')`)
	rows := readArchiveRows(t, exportToDir(t, app, WithExportTime(fixedExportTime())), "amounts")
	checkFalsef(t, len(rows) != 1 || rows[0]["n"] != "1.50" || rows[0]["j"] != `{"k": 1}`, "row = %#v", rows)
}

// An archive written before bytes were tagged holds them as plain
// strings, and still restores.
func TestImportReadsUntaggedArchive(t *testing.T) {
	datexport.Reset(t)
	db := openSQLiteMem(t)
	app := rawTableApp("blobs", `CREATE TABLE blobs (id TEXT PRIMARY KEY, data BLOB)`, "", "id", "data")(t, db)
	dir, row := t.TempDir(), []byte(`{"data":"hi","id":"a"}`+"\n")
	privWriteFile(t, filepath.Join(dir, "blobs.ndjson"), row)
	writeManifest(t, dir, exportManifest{Format: "gofastr-data-v1", Entities: []manifestEntry{{Name: "blobs", Source: "testbattery", Table: "blobs", PrimaryKey: "id", RowCount: 1, SHA256: sha256Hex(row), Columns: []string{"id", "data"}}}})
	mustImport(t, app, dir)
	wantIDs(t, db, "blobs", "a")
}

// An object in a row is a tagged byte string or nothing: a value of any
// other shape is refused, not bound as a map.
func TestImportRefusesUnknownObject(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.ndjson")
	for _, line := range []string{`{"data":{"other":"x"}}`, `{"data":{"$bytes":"%%%"}}`, `{"data":{"$bytes":1}}`} {
		privWriteFile(t, p, []byte(line+"\n"))
		checkErrf(t, err2(readNDJSON(p)), "accepted %s", line)
	}
}

// A raw battery table keyed by a SERIAL: the restore names every id, so
// the sequence never moved and the next insert reused id 1.
func TestImportAdvancesRawSerial(t *testing.T) {
	datexport.Reset(t)
	build := rawTableApp("tallies", `CREATE TABLE tallies (id INTEGER PRIMARY KEY, label TEXT)`, `CREATE TABLE tallies (id SERIAL PRIMARY KEY, label TEXT)`, "id", "label")
	forEachRestore(t, build,
		func(t *testing.T, db *sql.DB) { seedSerialRows(t, db, "tallies") },
		func(t *testing.T, dst *sql.DB, _ migrate.Dialect) { nextSerialIDFollowsRestore(t, dst, "tallies") })
}

func TestArchiveWriterRejectsInvalidUTF8Text(t *testing.T) {
	archive := mustVal(createNDJSON(filepath.Join(t.TempDir(), "rows.ndjson")))(t)
	defer archive.close()
	wantErr(t, archive.write(map[string]any{"title": string([]byte{0xff})}))
}

func TestArchiveReaderRequiresEndOfInput(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rows.ndjson")
	privWriteFile(t, p, []byte("{\"id\":1}\n]\n"))
	wantErr(t, err2(readNDJSON(p)))
}

// TestExportImportRegisteredExporter round-trips a non-entity table via a
// registered DataExporter, covering the exporter branch of collectSources
// plus the raw read/write of a battery-style table.
func TestExportImportRegisteredExporter(t *testing.T) {
	datexport.Reset(t)
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	execSQL(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, label TEXT)`, `INSERT INTO widgets (id, label) VALUES ('w1','Alpha'),('w2','Beta')`)
	datexport.Register(datexport.DataExporter{Name: "widgets", Source: "testbattery", Table: "widgets", PrimaryKey: "id", Columns: []string{"id", "label"}})
	dir := exportToDir(t, app, WithExportTime(fixedExportTime()))
	execSQL(t, db, "DELETE FROM documents", "DELETE FROM tags", "DELETE FROM widgets")
	mustImport(t, app, dir)
	wantEq(t, len(readAllRows(t, db, "widgets", []string{"id", "label"})), 2)
}

// TestExportNilRegistry covers registryView's nil branch: an App with no
// Registry exports only registered exporters (here: none → just a manifest).
func TestExportNilRegistry(t *testing.T) {
	datexport.Reset(t)
	wantFileExists(t, exportToDir(t, &App{DB: openSQLiteMem(t)}), "manifest.json")
}

// TestExportAbsentExporterTableSkipped covers the "registered table absent →
// skip" branch: an exporter names a table that doesn't exist in this DB.
func TestExportAbsentExporterTableSkipped(t *testing.T) {
	datexport.Reset(t)
	app, _ := newExportTestApp(t)
	datexport.Register(datexport.DataExporter{Name: "ghost", Source: "testbattery", Table: "ghost_table", PrimaryKey: "id", Columns: []string{"id"}})
	wantFileAbsent(t, exportToDir(t, app), "ghost.ndjson")
}

// TestExportMkdirError covers the os.MkdirAll error branch: the target dir
// path lives under an existing FILE, so it can't be created.
func TestExportMkdirError(t *testing.T) {
	datexport.Reset(t)
	app, _ := newExportTestApp(t)
	f := filepath.Join(t.TempDir(), "afile")
	privWriteFile(t, f, []byte("x"))
	checkErr(t, exportErr(app, filepath.Join(f, "sub")))
}

// TestImportManifestErrors covers the manifest read/parse/format branches.
func TestImportManifestErrors(t *testing.T) {
	datexport.Reset(t)
	app, _ := newExportTestApp(t)
	checkErr(t, importErr(app, t.TempDir()))
	dir := t.TempDir()
	privWriteFile(t, filepath.Join(dir, "manifest.json"), []byte("{bad"))
	checkErr(t, importErr(app, dir))
	dir2 := t.TempDir()
	writeManifest(t, dir2, exportManifest{Format: "gofastr-data-v1", Entities: []manifestEntry{{Name: "nosuch", Table: "nosuch", PrimaryKey: "id", Columns: []string{"id"}, SHA256: "0"}}})
	checkErr(t, importErr(app, dir2))
}

// TestImportTableMismatch covers the "archive table != live table" branch:
// the entity exists but the manifest claims a different physical table.
func TestImportTableMismatch(t *testing.T) {
	datexport.Reset(t)
	app, _ := newExportTestApp(t)
	dir := t.TempDir()
	writeManifest(t, dir, exportManifest{Format: "gofastr-data-v1", Entities: []manifestEntry{{Name: "tags", Table: "WRONG", PrimaryKey: "id", Columns: []string{"id"}, SHA256: "0"}}})
	checkErr(t, importErr(app, dir))
}

// TestImportTxBeginError covers the BeginTx failure branch: a closed DB.
func TestImportTxBeginError(t *testing.T) {
	datexport.Reset(t)
	app, db, dir := newExportedFixture(t)
	db.Close()
	checkErr(t, importErr(app, dir))
}

// TestImportExecErrorRollsBack covers the rawWriteAll exec-error + rollback
// branch: importing on top of existing rows conflicts on the primary key.
func TestImportExecErrorRollsBack(t *testing.T) {
	datexport.Reset(t)
	app, _, dir := newExportedFixture(t)
	checkErr(t, importErr(app, dir))
}

func TestNormalizeScan(t *testing.T) {
	parse := func(s string) time.Time { return mustVal(time.Parse(time.RFC3339, s))(t) }
	checkEq(t, normalizeScan([]byte("hi"), false), any("hi"))
	checkEq(t, normalizeScan(parse("2024-01-02T03:04:05Z"), false), any("2024-01-02T03:04:05.000000Z"))
	checkEq(t, normalizeScan(parse("2024-01-02T00:00:00Z"), true), any("2024-01-02"))
	checkEq(t, normalizeScan(int64(7), false), any(int64(7)))
	checkEq(t, normalizeScan(nil, false), any(nil))
}

func TestIndexOf(t *testing.T) {
	checkEq(t, slices.Index([]string{"a", "b", "c"}, "b"), 1)
	checkEq(t, slices.Index([]string{"a"}, "z"), -1)
}

func TestWriteNDJSONError(t *testing.T) {
	f := filepath.Join(t.TempDir(), "afile")
	privWriteFile(t, f, []byte("x"))
	checkErr(t, err2(writeNDJSON(filepath.Join(f, "nope.ndjson"), []map[string]any{{"id": "1"}})))
}

func TestReadNDJSONErrors(t *testing.T) {
	checkErr(t, err2(readNDJSON(filepath.Join(t.TempDir(), "missing.ndjson"))))
	p := filepath.Join(t.TempDir(), "bad.ndjson")
	privWriteFile(t, p, []byte("{not json\n"))
	checkErr(t, err2(readNDJSON(p)))
}

// TestImportCorruptNDJSONInWritePhase covers readNDJSON's error path inside
// ImportData: a valid-checksum file whose bytes are non-JSON (checksum is over
// the raw bytes, so it passes the checksum gate and fails at parse).
func TestImportCorruptNDJSONInWritePhase(t *testing.T) {
	datexport.Reset(t)
	app, db, dir := newExportedFixture(t)
	corruptExportFile(t, dir, "tags", []byte("garbage not json\n"))
	checkErr(t, importErr(app, dir))
	execSQL(t, db, "DELETE FROM documents", "DELETE FROM tags")
}

// TestExportImportReachableBranches sweeps several small reachable branches:
// negative page size, format mismatch, exporter table/name collision with an
// entity, an exporter whose columns omit the PK, and rawWriteAll's empty-cols
// guard.
func TestExportImportReachableBranches(t *testing.T) {
	datexport.Reset(t)
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	datexport.Register(datexport.DataExporter{Name: "tags", Source: "dupe", Table: "tags", PrimaryKey: "id", Columns: []string{"id"}})
	execSQL(t, db, `CREATE TABLE notes (id TEXT PRIMARY KEY, txt TEXT)`, `INSERT INTO notes (id, txt) VALUES ('n1','hi')`)
	datexport.Register(datexport.DataExporter{Name: "notes", Source: "b", Table: "notes", PrimaryKey: "id", Columns: []string{"txt"}})
	exportToDir(t, app, WithExportTime(fixedExportTime()), WithExportPageSize(-5))
	bad := t.TempDir()
	privWriteFile(t, filepath.Join(bad, "manifest.json"), []byte(`{"format":"nope","entities":[]}`))
	checkErr(t, importErr(app, bad))
	tx := mustVal(db.Begin())(t)
	defer tx.Rollback()
	checkErr(t, rawWriteAll(context.Background(), tx, "notes", nil, nil))
}

func TestRawReadAllQueryError(t *testing.T) {
	checkErr(t, err2(rawReadAll(context.Background(), openSQLiteMem(t), migrate.DialectSQLite, "nonexistent_table", []string{"id"}, []string{"id"}, 10)))
}

func TestWriteNDJSONEncodeError(t *testing.T) {
	checkErr(t, err2(writeNDJSON(filepath.Join(t.TempDir(), "x.ndjson"), []map[string]any{{"bad": make(chan int)}})))
}

func TestTableExistsBranches(t *testing.T) {
	db, ctx := openSQLiteMem(t), context.Background()
	execSQL(t, db, `CREATE TABLE present (id TEXT)`)
	checkTrue(t, mustVal(tableExists(ctx, db, "present", migrate.DialectSQLite))(t))
	checkFalse(t, mustVal(tableExists(ctx, db, "absent", migrate.DialectSQLite))(t))
	checkErr(t, err2(tableExists(ctx, db, "present", migrate.DialectPostgres)))
}

// TestExportEmptyPKExporter covers collectSources' empty-PrimaryKey default:
// an exporter with no PrimaryKey defaults to "id".
func TestExportEmptyPKExporter(t *testing.T) {
	datexport.Reset(t)
	app, db := newExportTestApp(t)
	execSQL(t, db, `CREATE TABLE gadgets (id TEXT PRIMARY KEY, label TEXT)`, `INSERT INTO gadgets (id,label) VALUES ('x','y')`)
	datexport.Register(datexport.DataExporter{Name: "gadgets", Source: "b", Table: "gadgets", Columns: []string{"id", "label"}})
	exportToDir(t, app)
}

// TestImportMissingNDJSONFile covers the staged ReadFile error: a manifest
// entry whose .ndjson file is absent.
func TestImportMissingNDJSONFile(t *testing.T) {
	datexport.Reset(t)
	app, _, dir := newExportedFixture(t)
	must(t, os.Remove(filepath.Join(dir, "tags.ndjson")))
	checkErr(t, importErr(app, dir))
}

// TestImportParseErrorInWritePhase covers readNDJSON's error inside the write
// phase: a valid-checksum file whose second line is not JSON (passes the
// checksum gate, fails at parse).
func TestImportParseErrorInWritePhase(t *testing.T) {
	datexport.Reset(t)
	app, db, dir := newExportedFixture(t)
	corruptExportFile(t, dir, "tags", []byte("{\"id\":\"g1\"}\nnotjson\n"))
	checkErr(t, importErr(app, dir))
	execSQL(t, db, "DELETE FROM documents", "DELETE FROM tags")
}

// A restored row with two refusable columns names the same one on every
// read: readNDJSON ranged the decoded row, so the refusal named whichever
// column the iteration reached first.
func TestReadNDJSONRefusalIsDeterministic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rows.ndjson")
	privWriteFile(t, path, []byte(`{"a":[1],"b":[2],"c":[3],"d":[4]}`+"\n"))
	first := err2(readNDJSON(path))
	wantErr(t, first)
	for range 64 {
		err := err2(readNDJSON(path))
		wantErr(t, err)
		wantEq(t, err.Error(), first.Error())
	}
}

func TestExportChecksDeclaredSQLiteRowIDColumns(t *testing.T) {
	db := openSQLiteMem(t)
	execSQL(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, RowID TEXT, oid TEXT, _rowid_ TEXT)`, `INSERT INTO notes VALUES (1, 'a', 'b', 'c')`, `CREATE TABLE plain (id INTEGER PRIMARY KEY)`, `INSERT INTO plain VALUES (1)`)
	for _, name := range []string{"rowid", "oid", "_rowid_"} {
		mustf(t, err2(rawReadAll(t.Context(), db, migrate.DialectSQLite, "notes", []string{name}, []string{"id"}, 10)), "declared %s", name)
		checkErrContains(t, err2(rawReadAll(t.Context(), db, migrate.DialectSQLite, "plain", []string{name}, []string{"id"}, 10)), name)
	}
}

func TestExportRefusesMissingSQLiteColumn(t *testing.T) {
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	execSQL(t, db, `ALTER TABLE tags DROP COLUMN name`)
	err := exportErr(app, t.TempDir())
	wantErrContains(t, err, "tags")
	checkErrContains(t, err, "name")
}

// TestExportImportDataRoundTrip: export → wipe → import restores every row,
// column, id, timestamp, owner, tenant, hidden value, and the soft-deleted row.
func TestExportImportDataRoundTrip(t *testing.T) {
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	docCols, tagCols := entityColumns(t, app, "documents"), entityColumns(t, app, "tags")
	beforeDocs, beforeTags := readAllRows(t, db, "documents", docCols), readAllRows(t, db, "tags", tagCols)
	wantEq(t, len(beforeDocs), 2)
	wantEq(t, len(beforeTags), 1)
	dir := exportToDir(t, app, WithExportTime(fixedExportTime()))
	execSQL(t, db, "DELETE FROM documents", "DELETE FROM tags")
	mustImport(t, app, dir)
	afterDocs, afterTags := readAllRows(t, db, "documents", docCols), readAllRows(t, db, "tags", tagCols)
	checkTruef(t, reflect.DeepEqual(beforeDocs, afterDocs), "documents mismatch:\nbefore=%v\nafter =%v", beforeDocs, afterDocs)
	checkTruef(t, reflect.DeepEqual(beforeTags, afterTags), "tags mismatch:\nbefore=%v\nafter =%v", beforeTags, afterTags)
	byID := map[string]map[string]any{}
	for _, r := range afterDocs {
		byID[r["id"].(string)] = r
	}
	d1, d2 := byID["d1"], byID["d2"]
	checkFalse(t, d2["deleted_at"] == nil)
	checkAnyEq(t, d2["owner_id"], "u2")
	checkAnyEq(t, d2["tenant_id"], "t2")
	checkAnyEq(t, d2["internal_note"], "secret-2")
	checkAnyEq(t, d2["created_at"], "2024-01-03T00:00:00.000000Z")
	checkAnyEq(t, d1["deleted_at"], nil)
	checkAnyEq(t, d1["views"], int64(5))
}

// TestExportManifestChecksumsAndSchema: the manifest records correct row
// counts, matching per-file sha256, the column list, and a schema fingerprint.
func TestExportManifestChecksumsAndSchema(t *testing.T) {
	_, _, dir := newExportedFixture(t)
	man := readManifest(t, dir)
	checkEq(t, man.Format, exportFormatVersion)
	checkEq(t, man.CreatedAt, fixedExportTime().Format(time.RFC3339Nano))
	wantEq(t, len(withoutModuleState(man.Entities)), 2)
	wantFalse(t, man.Schema.Tables == nil)
	checkMapKey(t, man.Schema.Tables, "documents")
	checkMapKey(t, man.Schema.Tables, "tags")
	for _, e := range man.Entities {
		data := mustReadFile(t, filepath.Join(dir, e.Name+".ndjson"))
		checkEq(t, sha256Hex(data), e.SHA256, e.Name)
		wantRows := 0
		if len(data) > 0 {
			wantRows = strings.Count(strings.TrimRight(string(data), "\n"), "\n") + 1
		}
		checkEq(t, e.RowCount, wantRows, e.Name)
		checkFalse(t, len(e.Columns) == 0)
	}
}

// TestImportRejectsMissingManifest: no manifest.json → error, nothing written.
func TestImportRejectsMissingManifest(t *testing.T) {
	app, _ := newExportTestApp(t)
	wantErr(t, importErr(app, t.TempDir()))
}

// TestImportRejectsUnknownSource: a manifest entry for a source not in the
// live registry is rejected before any write.
func TestImportRejectsUnknownSource(t *testing.T) {
	app, _, dir := newExportedFixture(t)
	man := readManifest(t, dir)
	man.Entities = append(man.Entities, manifestEntry{Name: "evil", Source: "entity", Table: "evil", PrimaryKey: "id", Columns: []string{"id"}, SHA256: "00"})
	writeManifest(t, dir, man)
	wantErr(t, importErr(app, dir))
}

// TestImportRejectsChecksumMismatch: a tampered ndjson fails the checksum
// check before any write.
func TestImportRejectsChecksumMismatch(t *testing.T) {
	app, _, dir := newExportedFixture(t)
	p := filepath.Join(dir, "documents.ndjson")
	privWriteFile(t, p, append(mustReadFile(t, p), []byte("\n{\"id\":\"x\"}\n")...))
	wantErr(t, importErr(app, dir))
}

// TestImportRejectsIncompatibleColumns: an archive column absent from the live
// schema is rejected before any write.
func TestImportRejectsIncompatibleColumns(t *testing.T) {
	app, _, dir := newExportedFixture(t)
	patchManifestEntity(t, dir, "documents", func(e *manifestEntry) { e.Columns = append(e.Columns, "bogus_column") })
	wantErr(t, importErr(app, dir))
}

// TestImportRejectsSQLMetacharacters: an archive carrying SQL metacharacters in
// a column/table name is rejected by the live-whitelist check and never reaches
// a query. (Design decision D2.)
func TestImportRejectsSQLMetacharacters(t *testing.T) {
	app, db, dir := newExportedFixture(t)
	patchManifestEntity(t, dir, "documents", func(e *manifestEntry) { e.Columns = append(e.Columns, "name; DROP TABLE documents; --") })
	wantErr(t, importErr(app, dir))
	wantNoErr(t, err2(db.Exec("SELECT id FROM documents LIMIT 1")))
	man2 := readManifest(t, dir)
	man2.Entities = append(man2.Entities, manifestEntry{Name: "hostile", Source: "entity", Table: "t; DROP TABLE tags; --", PrimaryKey: "id", Columns: []string{"id"}, SHA256: "00"})
	writeManifest(t, dir, man2)
	wantErr(t, importErr(app, dir))
	wantNoErr(t, err2(db.Exec("SELECT id FROM tags LIMIT 1")))
}

// TestExportIncludesRegisteredExporter: a table registered via the datexport
// registry (a battery-style raw table) is included in the archive.
func TestExportIncludesRegisteredExporter(t *testing.T) {
	app, db := newExportTestApp(t)
	execSQL(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, kind TEXT NOT NULL)`, `INSERT INTO widgets (id, kind) VALUES ('w1','cog')`)
	regExporter(t, datexport.DataExporter{Name: "widgets", Source: "test", Table: "widgets", PrimaryKey: "id", Columns: []string{"id", "kind"}})
	dir := exportToDir(t, app)
	rows, n := manifestRows(t, dir, "widgets")
	checkEq(t, n, 1)
	checkEq(t, rows, 1)
	execSQL(t, db, "DELETE FROM widgets")
	mustImport(t, app, dir)
	checkEq(t, privStr(t, db, "SELECT kind FROM widgets WHERE id = 'w1'"), "cog")
}

// TestExportSkipsAbsentRegisteredTable: a registered exporter whose table is
// absent from the DB is skipped (not exported), not fatal.
func TestExportSkipsAbsentRegisteredTable(t *testing.T) {
	app, _ := newExportTestApp(t)
	regExporter(t, datexport.DataExporter{Name: "ghost", Source: "test", Table: "ghost_table", PrimaryKey: "id", Columns: []string{"id"}})
	_, n := manifestRows(t, exportToDir(t, app), "ghost")
	checkEq(t, n, 0)
}

// TestRawWriteAllRejectsUnsafeIdent: the SQL-safety choke point refuses an
// unsafe table or column name even if a caller bypassed staged validation.
// Identifiers are validated with query.MustIdent at this boundary, so an
// unsafe name is a fail-fast PANIC (it can never arrive from a validated
// registry/archive), never a silently-interpolated injection.
func TestRawWriteAllRejectsUnsafeIdent(t *testing.T) {
	db, rows := openSQLiteMem(t), []map[string]any{{"id": "1"}}
	run := func(table string, cols []string) func() {
		return func() {
			tx := mustVal(db.Begin())(t)
			defer tx.Rollback()
			_ = rawWriteAll(context.Background(), tx, table, cols, rows)
		}
	}
	mustPanic(t, run("t; DROP TABLE x", []string{"id"}))
	mustPanic(t, run("ok", []string{"id; DROP TABLE x"}))
}

// TestDialectDetectionSafeOnSQLite: the export path calls DetectDialect; it
// must not panic on a fresh SQLite DB.
func TestDialectDetectionSafeOnSQLite(t *testing.T) {
	checkEq(t, migrate.DetectDialect(openSQLiteMem(t)), migrate.DialectSQLite)
}

// TestExportPagedRoundTrip forces keyset paging (page size 1) so the
// multi-page read loop + WHERE pk > $1 continuation are exercised, and
// asserts the round-trip stays faithful, no rows lost or duplicated at
// page boundaries.
func TestExportPagedRoundTrip(t *testing.T) {
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	docCols := entityColumns(t, app, "documents")
	before := readAllRows(t, db, "documents", docCols)
	dir := exportToDir(t, app, WithExportTime(fixedExportTime()), WithExportPageSize(1))
	execSQL(t, db, "DELETE FROM documents", "DELETE FROM tags")
	mustImport(t, app, dir)
	checkTruef(t, reflect.DeepEqual(before, readAllRows(t, db, "documents", docCols)), "paged export mismatch")
}

// TestExportDataNilGuards covers the early error guards.
func TestExportDataNilGuards(t *testing.T) {
	dir := t.TempDir()
	for _, app := range []*App{nil, {}} {
		checkErr(t, exportErr(app, dir))
		checkErr(t, importErr(app, dir))
	}
}

// ExportData's contract is a faithful raw dump: a
// value it cannot write as JSON fails the export (a NaN or Inf cell names
// its table, row and column) and is "never silently coerced". A SQLite
// TEXT cell whose bytes are not valid UTF-8 has no JSON string spelling
// either, but the export handed it to encoding/json, which replaces each
// bad byte with U+FFFD: the archive checksummed, the import succeeded,
// and the restored row held different bytes than the source did. The
// export now refuses the cell the way it refuses a non-finite float.
func TestExportRefusesNonUTF8Text(t *testing.T) {
	datexport.Reset(t)
	db := openSQLiteMem(t)
	src := NewApp(WithDB(db))
	_ = regDef(src, "notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "body", Type: schema.Text}}}.WithTimestamps(false))
	mustAutoMigrate(t, db, src)
	privExec(t, db, `INSERT INTO notes (id, body) VALUES ('n0', $1)`, "café au lait")
	exportToDir(t, src)
	privExec(t, db, `INSERT INTO notes (id, body) VALUES ('n1', $1)`, "caf\xe9 au lait")
	err := exportErr(src, t.TempDir())
	wantErr(t, err)
	for _, want := range []string{"notes", "row 2", `column "body"`, "not valid UTF-8"} {
		checkErrContains(t, err, want)
	}
}

// TestImportRefusesASourceListedTwice: a manifest naming one source twice
// (two archives merged by hand) restored the same file twice. A keyed
// table refused the second copy on its key; a keyless one took every row
// twice and committed.
func TestImportRefusesASourceListedTwice(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE dup_events (kind TEXT, n INTEGER)`, `INSERT INTO dup_events (kind, n) VALUES ('a', 1), ('b', 2)`)
		regExporter(t, datexport.DataExporter{Name: "dup_events", Source: "test", Table: "dup_events", Columns: []string{"kind", "n"}})
		app := NewApp(WithDB(db))
		dir := exportToDir(t, app)
		m := readManifest(t, dir)
		e, _ := manifestEntryByName(t, dir, "dup_events")
		m.Entities = append(m.Entities, e)
		writeManifest(t, dir, m)
		execSQL(t, db, `DELETE FROM dup_events`)
		err := importErr(app, dir)
		wantEq(t, countAll(t, db, "dup_events"), 0)
		wantErrContains(t, err, "twice")
	})
}

// The auth battery exports its user table with a name column the user
// entity fields do not declare. When the user table was also an app
// entity, the entity source won and the exporter was skipped whole, so
// the column never reached the archive and a restore brought every
// account back with no name (2026-10-27 S4).
func TestExportKeepsExporterColumnsOfEntity(t *testing.T) {
	datexport.Reset(t)
	db := openSQLiteMem(t)
	app := NewApp(WithDB(db))
	must(t, regDef(app, "users", entity.EntityConfig{Table: "users", Fields: strF("email")}))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, `ALTER TABLE users ADD COLUMN name TEXT`, `INSERT INTO users (id, email, name, created_at, updated_at) VALUES ('u1', 'ada@example.test', 'Ada', '2024-01-01T00:00:00.000000Z', '2024-01-01T00:00:00.000000Z')`)
	datexport.Register(datexport.DataExporter{Name: "auth_users", Source: "auth", Table: "Users", PrimaryKey: "id", Columns: []string{"id", "EMAIL", "name", "Name"}})
	dir := exportToDir(t, app, WithExportTime(fixedExportTime()))
	wantFileAbsent(t, dir, "auth_users.ndjson")
	e, _ := manifestEntryByName(t, dir, "users")
	seen := map[string]bool{}
	for _, c := range e.Columns {
		checkFalsef(t, seen[strings.ToLower(c)], "duplicate column %q", c)
		seen[strings.ToLower(c)] = true
	}
	checkTrue(t, seen["name"])
	execSQL(t, db, `DELETE FROM users`)
	mustImport(t, app, dir)
	rows := readAllRows(t, db, "users", []string{"id", "email", "name"})
	wantEq(t, len(rows), 1)
	checkAnyEq(t, rows[0]["name"], "Ada")
	checkAnyEq(t, rows[0]["email"], "ada@example.test")
}

// An entity column keeps its declared casing, so the fold applies to the
// columns already held as well as to the ones added.
func TestAppendFoldUniqueFoldsHeldColumns(t *testing.T) {
	checkTrue(t, slices.Equal(appendFoldUnique([]string{"id", "Email"}, []string{"email", "name"}), []string{"id", "Email", "name"}))
}

// The RBAC GrantStore keeps its runtime grants and its revocation
// tombstones in two tables of its own, and ExportData left both out: a
// restore lost every grant an admin made at runtime, and every revoke of
// a permission the code declares. The restored app booted with the code
// seed and nothing subtracting it, so a revoked permission came back.
func TestExportRestoresGrantsAndRevocations(t *testing.T) {
	ctx := context.Background()
	seeded := func() *access.RolePolicy {
		p := access.NewRolePolicy()
		must(t, p.Grant("editor", "posts:delete"))
		return p
	}
	stores := map[*sql.DB]*access.GrantStore{}
	build := func(t *testing.T, db *sql.DB) *App {
		app, gs := newBlogApp(t, db), access.NewGrantStore(db, seeded())
		must(t, gs.EnsureSchema(ctx))
		must(t, gs.LoadInto(ctx, nil))
		stores[db] = gs
		return app
	}
	forEachRestore(t, build, func(t *testing.T, db *sql.DB) {
		must(t, stores[db].Revoke(ctx, "editor", "posts:delete"))
		must(t, stores[db].Grant(ctx, "editor", "posts:publish"))
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		policy := seeded()
		must(t, access.NewGrantStore(dst, policy).LoadInto(ctx, nil))
		c := access.WithRoles(access.WithPolicy(ctx, policy), []string{"editor"})
		checkFalse(t, access.Can(c, "posts:delete"))
		checkTrue(t, access.Can(c, "posts:publish"))
	})
}

func TestExportSourcesAreTheDataGraphTables(t *testing.T) {
	app := newPivotApp(t, openTestDB(t, DialectSQLite))
	_ = regDef(app, "post_notes", entity.EntityConfig{Table: "Posts", Fields: []schema.Field{{Name: "note", Type: schema.String}, {Name: "Title", Type: schema.String}, {Name: "seen", Type: schema.Timestamp}, {Name: "due", Type: schema.Date}}}.WithTimestamps(false))
	g, srcs := mustVal(app.buildDataGraph())(t), mustVal(app.collectSources(context.Background()))(t)
	byTable := map[string]exportSource{}
	for _, s := range srcs {
		if s.source != "entity" && s.source != "pivot" {
			continue
		}
		dt := g.tables[asciicase.Lower(s.table)]
		checkFalsef(t, dt == nil || s.name != dt.name || !slices.Equal(s.primaryKey, dt.key) || (s.source == "pivot") != dt.pivot, "source %+v vs %+v", s, dt)
		byTable[s.table] = s
	}
	posts, ok := byTable["Posts"]
	wantFalsef(t, !ok || posts.name != "post_notes", "posts = %+v", byTable)
	for _, col := range []string{"note", "owner_id", "title"} {
		checkEq(t, countFold(posts.columns, col), 1, col)
	}
	checkTrue(t, slices.Equal(posts.timestamps, []string{"seen"}) && slices.Equal(posts.dates, []string{"due"}))
	pt := byTable["post_tags"]
	checkTrue(t, pt.source == "pivot" && slices.Equal(pt.columns, []string{"post_id", "tag_id"}))
	checkEq(t, len(byTable), 3)
}

// An archive whose manifest leaves the key column out wrote every row
// with a NULL id: SQLite admits NULL in a TEXT primary key, so the
// restored rows could never be read back by key (2026-10-27 D18).
func TestImportRefusesKeylessArchive(t *testing.T) {
	app, db, dir := newExportedFixture(t)
	patchManifestEntity(t, dir, "tags", func(e *manifestEntry) {
		e.Columns = slices.DeleteFunc(slices.Clone(e.Columns), func(c string) bool { return c == "id" })
	})
	execSQL(t, db, "DELETE FROM tags", "DELETE FROM documents")
	wantErrContains(t, importErr(app, dir), `key column "id"`)
	checkEq(t, countAll(t, db, "tags"), 0)
}

// A row that carries its key column as null (or not at all) is refused
// the same way: the archive's columns name the key, its rows do not.
func TestImportRefusesNullKeyRow(t *testing.T) {
	app, db, dir := newExportedFixture(t)
	data := strings.Replace(readDirFile(t, dir, "tags.ndjson"), `"id":"g1"`, `"id":null`, 1)
	wantContains(t, data, `"id":null`)
	corruptExportFile(t, dir, "tags", []byte(data))
	execSQL(t, db, "DELETE FROM tags", "DELETE FROM documents")
	wantErrContains(t, importErr(app, dir), `key column "id"`)
	checkEq(t, countAll(t, db, "documents"), 0)
}

// On SQLite an entity on main.widgets was compared with sqlite_master's
// bare widgets, taken for absent, and left out of the archive with only
// a stderr note (2026-10-27 S12).
func TestExportSQLiteQualifiedTable(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(db))
	must(t, regDef(app, "widgets", entity.EntityConfig{Table: "main.widgets", Fields: strF("title")}.WithTimestamps(false)))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, "INSERT INTO widgets (id, title) VALUES ('w1', 'one')")
	dir := exportToDir(t, app)
	rows, n := manifestRows(t, dir, "widgets")
	wantEq(t, n, 1)
	wantEq(t, rows, 1)
	execSQL(t, db, "DELETE FROM widgets")
	mustImport(t, app, dir)
	checkEq(t, countAll(t, db, "widgets"), 1)
}

// An exporter that names the entity's table with its schema is the same
// table. The dedup compared the declared strings, so users and
// <schema>.users both went into the archive and the restore failed on
// the second copy's keys (2026-10-27 S13).
func TestExportDedupsQualifiedAlias(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, d Dialect) {
		datexport.Reset(t)
		t.Cleanup(func() { datexport.Reset(t) })
		app := NewApp(WithDB(db))
		must(t, regDef(app, "users", entity.EntityConfig{Table: "users", Fields: strF("email")}.WithTimestamps(false)))
		mustAutoMigrate(t, db, app)
		execSQL(t, db, "ALTER TABLE users ADD COLUMN name TEXT", "INSERT INTO users (id, email, name) VALUES ('u1', 'ada@example.test', 'Ada')")
		datexport.Register(datexport.DataExporter{Name: "auth_users", Source: "auth", Table: pgSchema(t, db, d) + ".users", PrimaryKey: "id", Columns: []string{"id", "email", "name"}})
		dir := exportToDir(t, app)
		_, n := manifestRows(t, dir, "auth_users")
		checkEq(t, n, 0)
		e, _ := manifestEntryByName(t, dir, "users")
		checkTrue(t, slices.Contains(e.Columns, "name"))
		execSQL(t, db, "DELETE FROM users")
		mustImport(t, app, dir)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM users WHERE name = 'Ada'"), 1)
	})
}

// A schema the SQLite connection has not attached holds no table: the
// exporter is skipped as absent, as an absent bare table is, rather than
// failing the export on the missing sqlite_master.
func TestExportSkipsUnattachedSchema(t *testing.T) {
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	app := NewApp(WithDB(openTestDB(t, DialectSQLite)))
	datexport.Register(datexport.DataExporter{Name: "jobs", Source: "queue", Table: "elsewhere.jobs", PrimaryKey: "id", Columns: []string{"id"}})
	_, n := manifestRows(t, exportToDir(t, app), "jobs")
	checkEq(t, n, 0)
}

// Two entities that spell one table differently are refused: grouping
// on the declared spelling would export the table twice.
func TestExportRefusesTwoSpellingsOfTable(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(db))
	for _, ent := range [][2]string{{"users", "users"}, {"accounts", "main.users"}} {
		must(t, regDef(app, ent[0], entity.EntityConfig{Table: ent[1], Fields: strF("email")}.WithTimestamps(false)))
	}
	execSQL(t, db, "CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT)")
	wantErrContains(t, exportErr(app, t.TempDir()), "name one table")
}

func TestExporterAddsMissingKeyColumns(t *testing.T) {
	app, db := newExportTestApp(t)
	for _, key := range []string{"pk_id", "pk_id,kind"} {
		t.Run(key, func(t *testing.T) {
			execSQL(t, db, `CREATE TABLE restore_keys (pk_id TEXT, kind TEXT, body TEXT, PRIMARY KEY (pk_id, kind))`, `INSERT INTO restore_keys VALUES ('key-1', 'note', 'saved')`)
			t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE restore_keys`) })
			regExporter(t, datexport.DataExporter{Name: "restore_keys", Table: "restore_keys", PrimaryKey: key, Columns: []string{"body", "kind"}})
			dir := exportToDir(t, app)
			execSQL(t, db, `DELETE FROM restore_keys`)
			mustImport(t, app, dir)
			wantEq(t, privStr(t, db, `SELECT body FROM restore_keys WHERE pk_id = 'key-1' AND kind = 'note'`), "saved")
		})
	}
}

// An operator turns a module off in gofastr_modules, and a process module's
// desired state (on/off, its approved artifact, its grants and the grants
// an operator took away) lives in gofastr_process_modules. ExportData left
// both tables out, so a restore booted every module the operator had turned
// off back on, and a process module's revoked grants came back with it.
func TestExportRestoresModuleState(t *testing.T) {
	ctx := context.Background()
	build := func(t *testing.T, db *sql.DB) *App {
		app := newBlogApp(t, db)
		must(t, mustVal(NewSQLProcessModuleStore(db))(t).EnsureSchema(ctx))
		return app
	}
	seed := func(t *testing.T, db *sql.DB) {
		must(t, mustVal(NewSQLModuleStore(db))(t).SetEnabled(ctx, "billing", false))
		must(t, mustVal(NewSQLProcessModuleStore(db))(t).Install(ctx, DesiredState{Module: "reports", DesiredGeneration: 4, Enabled: false, ArtifactSHA256: "abc123", EffectiveGrants: []access.Permission{"posts:read"}, RevokedGrants: []access.Permission{"posts:delete"}}))
	}
	forEachRestore(t, build, seed, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		on, ok := mustVal(mustVal(NewSQLModuleStore(dst))(t).Load(ctx))(t)["billing"]
		checkTruef(t, ok && !on, "billing = (%v, %v)", on, ok)
		d := mustVal(mustVal(NewSQLProcessModuleStore(dst))(t).GetDesired(ctx, "reports"))(t)
		checkFalsef(t, d.Enabled || d.DesiredGeneration != 4 || d.ArtifactSHA256 != "abc123" || !slices.Equal(d.EffectiveGrants, []access.Permission{"posts:read"}) || !slices.Equal(d.RevokedGrants, []access.Permission{"posts:delete"}), "desired = %+v", d)
	})
}

// TestExportData_MultiVersionOneFilePerTable (F3): two versions of one entity
// share one physical table, so the archive must emit exactly ONE source
// (<name>.ndjson + one manifest entry) for that table, not one per version.
// Without the union, collectSources iterated AllSorted() and emitted each
// version under the same <name>.ndjson path; the second write clobbered the
// first while the manifest gained two entries, and import either
// checksum-mismatched or double-inserted the same primary keys.
func TestExportData_MultiVersionOneFilePerTable(t *testing.T) {
	db := openSQLiteMem(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.GroupEntity(app.Group("/api/v1"), "posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false))
	app.GroupEntity(app.Group("/api/v2", routegroup.WithMCPNamespace("v2")), "posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "summary", Type: schema.Text}}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, "INSERT INTO posts (id, title, summary) VALUES ('p1', 'hello', 'world')")
	dir := exportToDir(t, app, WithExportTime(fixedExportTime()))
	_, postsEntries := manifestRows(t, dir, "posts")
	checkEq(t, postsEntries, 1)
	checkTrue(t, slices.Contains(readManifest(t, dir).Entities[0].Columns, "summary"))
	wantFileExists(t, dir, "posts.ndjson")
	execSQL(t, db, "DELETE FROM posts")
	mustImport(t, app, dir)
	checkEq(t, privStr(t, db, "SELECT title FROM posts WHERE id = 'p1'"), "hello")
}

func TestExportNamesNonfiniteCell(t *testing.T) {
	for _, value := range []string{"9e999", "-9e999"} {
		db := openSQLiteMem(t)
		app := NewApp(WithDB(db))
		_ = regDef(app, "scores", entity.EntityConfig{Table: "scores", Fields: []schema.Field{{Name: "value", Type: schema.Float}}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		execSQL(t, db, `INSERT INTO scores (id, value) VALUES ('bad', `+value+`)`)
		err := exportErr(app, t.TempDir())
		for _, want := range []string{"scores", "row 1", `column "value"`, "non-finite"} {
			checkErrContains(t, err, want)
		}
	}
}

// A raw exporter with no PrimaryKey was paged by a guessed "id". On SQLite
// a table without that column reads "id" as the string literal 'id', so
// paging stopped after the first page and the archive held pageSize rows
// under a valid checksum. An exporter that names a composite key
// ("provider,provider_id", the manifest's own spelling) pages by both.
func TestRawExporterKeyShapes(t *testing.T) {
	for _, tc := range []struct {
		name, ddl, pk string
		insert        func(int) string
	}{
		{"no key", `CREATE TABLE rk_events (kind TEXT, n INTEGER)`, "", func(i int) string { return fmt.Sprintf(`INSERT INTO rk_events (kind, n) VALUES ('k', %d)`, i) }},
		{"composite key", `CREATE TABLE rk_events (kind TEXT, n INTEGER, PRIMARY KEY (kind, n))`, "kind, n", func(i int) string { return fmt.Sprintf(`INSERT INTO rk_events (kind, n) VALUES ('k%d', %d)`, i%2, i) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				execSQL(t, db, tc.ddl)
				for i := range 5 {
					execSQL(t, db, tc.insert(i))
				}
				regExporter(t, datexport.DataExporter{Name: "rk_events", Source: "test", Table: "rk_events", PrimaryKey: tc.pk, Columns: []string{"kind", "n"}})
				app := NewApp(WithDB(db))
				dir := exportToDir(t, app, WithExportPageSize(2))
				rows, _ := manifestRows(t, dir, "rk_events")
				wantEq(t, rows, 5)
				execSQL(t, db, `DELETE FROM rk_events`)
				mustImport(t, app, dir)
				checkEq(t, countAll(t, db, "rk_events"), 5)
			})
		})
	}
}

func TestImportWritesParentsFirst(t *testing.T) {
	forEachRestore(t, newBlogApp, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `INSERT INTO posts (id, title) VALUES ('p1','hello')`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c1','p1',NULL)`)
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		wantIDs(t, dst, "posts", "p1")
		wantIDs(t, dst, "comments", "c1")
	})
}

// A reply whose key sorts before its parent's: keyset order writes the
// reply first, so rows of a self-referencing table go parents first too.
func TestImportOrdersSelfReferences(t *testing.T) {
	forEachRestore(t, newBlogApp, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `INSERT INTO posts (id, title) VALUES ('p1','hello')`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c9','p1',NULL)`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c5','p1','c9')`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c1','p1','c5')`)
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) { wantIDs(t, dst, "comments", "c1", "c5", "c9") })
}

func TestExportRestoresPivotRows(t *testing.T) {
	forEachRestore(t, newPivotApp, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `INSERT INTO posts (id, owner_id, title) VALUES ('p1','u1','a')`, `INSERT INTO tags (id, name) VALUES ('t1','go'), ('t2','sql')`, `INSERT INTO post_tags (post_id, tag_id) VALUES ('p1','t1'), ('p1','t2')`)
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) { checkEq(t, countAll(t, dst, "post_tags"), 2) })
}

func TestImportKeepsLargeIntegers(t *testing.T) {
	const big = int64(9007199254740993)
	build := func(t *testing.T, db *sql.DB) *App {
		app := NewApp(WithDB(db))
		_ = regDef(app, "ledgers", entity.EntityConfig{Table: "ledgers", Fields: []schema.Field{{Name: "cents", Type: schema.Int, RawType: "BIGINT"}, {Name: "ratio", Type: schema.Float}}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		return app
	}
	forEachRestore(t, build, func(t *testing.T, db *sql.DB) {
		privExec(t, db, `INSERT INTO ledgers (id, cents, ratio) VALUES ($1, $2, $3)`, "g1", big, 0.25)
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		var cents int64
		var ratio float64
		must(t, dst.QueryRow(`SELECT cents, ratio FROM ledgers WHERE id = 'g1'`).Scan(&cents, &ratio))
		checkEq(t, cents, big)
		checkEq(t, ratio, 0.25)
	})
}

// After a restore, the next generated id follows the restored ones.
func TestImportAdvancesSerialSequence(t *testing.T) {
	forEachRestore(t, newCountersApp,
		func(t *testing.T, db *sql.DB) { seedSerialRows(t, db, "counters") },
		func(t *testing.T, dst *sql.DB, _ migrate.Dialect) { nextSerialIDFollowsRestore(t, dst, "counters") })
}

// The Postgres statement, pinned without a server: setval on the column's
// own sequence, to the restored maximum, with an empty table (or one whose
// ids sit below the sequence's minimum) restarting at that minimum.
func TestSerialResetStatement(t *testing.T) {
	var rec recordingExec
	must(t, resetSerialSequences(context.Background(), &rec, migrate.DialectPostgres, "counters", []string{"id"}))
	want := `SELECT setval(s.seqrelid, GREATEST(COALESCE(m.v, s.seqmin), s.seqmin), m.v IS NOT NULL AND m.v >= s.seqmin) ` +
		`FROM pg_sequence s CROSS JOIN (SELECT MAX("id") AS v FROM "counters") m ` +
		`WHERE s.seqrelid = pg_get_serial_sequence($1, $2)::regclass | "counters" | id`
	checkTrue(t, len(rec.stmts) == 1 && rec.stmts[0] == want)
	rec.stmts = nil
	must(t, resetSerialSequences(context.Background(), &rec, migrate.DialectSQLite, "counters", []string{"id"}))
	checkEq(t, len(rec.stmts), 0)
}

// tableExists reads the current schema only, as ReadLiveColumns does: a
// same-named table in another schema is not this app's table.
func TestTableExistsReadsCurrentSchema(t *testing.T) {
	db, ctx := testdb.Open(t, migrate.DialectPostgres), context.Background()
	other := testdb.NewSchemaName(t) + "_x"
	execSQL(t, db, `CREATE SCHEMA `+other, `CREATE TABLE `+other+`.ghost (id TEXT PRIMARY KEY)`)
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA ` + other + ` CASCADE`) })
	checkFalse(t, mustVal(tableExists(ctx, db, "ghost", migrate.DialectPostgres))(t))
	execSQL(t, db, `CREATE TABLE folded (id TEXT)`)
	for _, name := range []string{"folded", "Folded"} {
		checkTrue(t, mustVal(tableExists(ctx, db, name, migrate.DialectPostgres))(t))
	}
}

// A raw table with no primary key has nothing to page by, so the export
// reads it whole: every row, whatever the page size.
func TestExportKeylessTableReadsAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		app.Table(migrate.Table{Name: "events", Columns: []migrate.Column{{Name: "kind", Type: schema.String}}})
		mustAutoMigrate(t, db, app)
		execSQL(t, db, `INSERT INTO events (kind) VALUES ('a'), ('b'), ('c')`)
		checkEq(t, len(readArchiveRows(t, exportToDir(t, app, WithExportPageSize(1), WithExportTime(fixedExportTime())), "events")), 3)
	})
}

// Two tables that name each other: no table order satisfies both foreign
// keys, so the restore writes one side's reference after both tables exist.
func TestImportRestoresTableCycle(t *testing.T) {
	forEachRestore(t, newCycleApp, seedCycle, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		checkEq(t, privStr(t, dst, `SELECT b_id FROM a_side WHERE id = 'a1'`), "b1")
		checkEq(t, privStr(t, dst, `SELECT a_id FROM b_side WHERE id = 'b1'`), "a1")
	})
}

// An auto-increment table whose only id is 0: the sequence cannot be set
// below its minimum, and the restore still succeeds with the next id above
// every restored one.
func TestImportSerialBelowSequenceMin(t *testing.T) {
	forEachRestore(t, newCountersApp, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `INSERT INTO counters (id, label) VALUES (0, 'zero')`, `INSERT INTO counters (id, label) VALUES (-3, 'neg')`)
	}, func(t *testing.T, dst *sql.DB, _ migrate.Dialect) {
		checkFalse(t, privInt64(t, dst, `INSERT INTO counters (label) VALUES ('next') RETURNING id`) < 1)
	})
}

// Two held references that share a column each keep its value: the
// first emptied tenant on the row the second then read, so the second
// was restored with tenant NULL and both relationships were lost.
func TestHeldRefsShareAColumn(t *testing.T) {
	_, held, err := holdLaterRefs([]map[string]any{{"id": "c1", "tenant": "T", "a_id": "A", "b_id": "B"}}, []string{"id"}, []fkEdge{{cols: []string{"tenant", "a_id"}}, {cols: []string{"tenant", "b_id"}}})
	must(t, err)
	checkTruef(t, len(held) == 2 && slices.Equal(held[1].vals, []any{"T", "B"}), "held = %+v", held)
}

// A row with a NULL key cannot have a reference set on it later: the
// UPDATE ... WHERE id = NULL matched nothing and the import succeeded
// with the reference gone.
func TestHeldRefNullKeyRefused(t *testing.T) {
	_, _, err := holdLaterRefs([]map[string]any{{"id": nil, "a_id": "a1"}}, []string{"id"}, []fkEdge{{cols: []string{"a_id"}, label: "b.a"}})
	checkErrContains(t, err, "NULL")
}

// A deferred reference whose row is not there fails the import instead
// of updating nothing.
func TestDeferredRefMissingRowFails(t *testing.T) {
	db := openSQLiteMem(t)
	execSQL(t, db, `CREATE TABLE b (id TEXT PRIMARY KEY, a_id TEXT)`)
	tx := mustVal(db.Begin())(t)
	defer tx.Rollback()
	checkErr(t, applyDeferredRefs(context.Background(), tx, "b", []string{"id"}, []deferredRef{{key: []any{"gone"}, cols: []string{"a_id"}, vals: []any{"a1"}}}))
}

// A reference to cut before the deletes that runs through the key is
// refused: emptying it emptied the key the delete then matched on, so
// the row stayed and the erasure reported it gone.
func TestEraseCutThroughKeyRefused(t *testing.T) {
	db := openSQLiteMem(t)
	app := NewApp(WithDB(db))
	_ = regDef(app, "nodes", entity.EntityConfig{Table: "nodes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id"), Relations: []entity.Relation{entity.BelongsTo("self", "nodes", "id").OnDeleteAction(entity.OnDeleteRestrict)}}.WithTimestamps(false))
	execSQL(t, db, `CREATE TABLE nodes (id TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE RESTRICT, owner_id TEXT)`, `INSERT INTO nodes (id, owner_id) VALUES ('n1','u1')`)
	checkFalse(t, eraseErr(app, "u1") == nil && queryInt(t, db, `SELECT COUNT(*) FROM nodes WHERE owner_id = 'u1'`) != 0)
}

// An exported page that ends on a NULL key cannot name the next one:
// "id > NULL" matched nothing and the export dropped every later row
// under a valid checksum. It is refused instead.
func TestExportNullKeyRefused(t *testing.T) {
	db := openSQLiteMem(t)
	execSQL(t, db, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT)`, `INSERT INTO notes (id, body) VALUES (NULL, 'x'), ('a', 'y')`)
	checkErr(t, err2(rawReadAll(context.Background(), db, migrate.DialectSQLite, "notes", []string{"id", "body"}, []string{"id"}, 1)))
}

// TestExportDataRestrictiveModes: ExportData is a raw dump of every
// physical column (password hashes, token hashes, sessions on a real
// app), so the export dir and every file in it are owner-only (0700 dir,
// 0600 files), matching the repo's discipline for every other
// secret-bearing artifact.
func TestExportDataRestrictiveModes(t *testing.T) {
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	dir := filepath.Join(t.TempDir(), "export")
	must(t, exportErr(app, dir))
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
	ents := mustVal(os.ReadDir(dir))(t)
	wantFalse(t, len(ents) == 0)
	for _, ent := range ents {
		filepermtest.AssertOwnerOnly(t, filepath.Join(dir, ent.Name()), 0o600)
	}
}

func TestExportRestrictsExistingDirectory(t *testing.T) {
	app, _ := newExportTestApp(t)
	dir := filepath.Join(t.TempDir(), "export")
	must(t, os.Mkdir(dir, 0o755))
	must(t, exportErr(app, dir))
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

// A symlinked export dir is refused, and its target keeps its mode: the
// chmod used to follow the link (2026-10-27 S43).
func TestExportRefusesSymlinkDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privilege on Windows")
	}
	app, _ := newExportTestApp(t)
	base := t.TempDir()
	target, link := filepath.Join(base, "shared"), filepath.Join(base, "export")
	must(t, os.Mkdir(target, 0o755))
	must(t, os.Chmod(target, 0o755))
	must(t, os.Symlink(target, link))
	wantErr(t, exportErr(app, link))
	wantEq(t, mustVal(os.Stat(target))(t).Mode().Perm(), os.FileMode(0o755))
}

// TestPostgresExportReadsOneSnapshot exports a blog while another client
// keeps writing a post and a comment on it in one transaction. The posts
// table is read before the comments table, so an export that reads each
// table on its own sees comments whose post committed after the posts
// were read: the archive names parents it does not hold, and restoring it
// trips the foreign key. Every table is read in one snapshot now.
func TestPostgresExportReadsOneSnapshot(t *testing.T) { exportWhileWriting(t, pgtest.DB(t), 200) }

// The SQLite twin: in WAL mode a reader holds its snapshot while a writer
// commits, so the export reads every table in one deferred read
// transaction and the archive is the database at one moment. The writer
// never pauses and the busy timeout is short, so an export transaction
// that took the write lock (the driver begins IMMEDIATE unless told
// ReadOnly) leaves one side waiting past it and the test fails on that
// side's error. (A rollback-journal database would block its writers for
// the whole export, so it keeps reading table by table; the docs say to
// stop writes there.)
func TestSQLiteWALExportReadsOneSnapshot(t *testing.T) {
	db := mustVal(sql.Open("sqlite3", filepath.Join(t.TempDir(), "app.db")+"?_pragma=busy_timeout(50)"))(t)
	t.Cleanup(func() { _ = db.Close() })
	wantEq(t, privStr(t, db, `PRAGMA journal_mode=WAL`), "wal")
	exportWhileWriting(t, db, 2000)
}

// An entity on a schema-qualified table is exported and restored. The
// existence probe compared "app.widgets" with the catalog's bare
// "widgets" in the current schema, found nothing, and left the table out
// of the archive with only a stderr note.
func TestExportSchemaQualifiedTable(t *testing.T) {
	forEachPG(t, "a schema-qualified table names a Postgres schema", func(t *testing.T, db *sql.DB) {
		s := newSchemaName(t)
		execSQL(t, db, "CREATE SCHEMA "+s)
		t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + s + " CASCADE") })
		execSQL(t, db, "CREATE TABLE "+s+".widgets (id TEXT PRIMARY KEY, title TEXT)", "INSERT INTO "+s+".widgets (id, title) VALUES ('w1', 'one')", "CREATE TABLE "+s+`."Widgets" (id TEXT PRIMARY KEY, title TEXT)`, "INSERT INTO "+s+`."Widgets" (id, title) VALUES ('x1', 'x'), ('x2', 'x')`)
		app := NewApp(WithDB(db))
		_ = regDef(app, "widgets", entity.EntityConfig{Table: s + ".Widgets", Fields: strF("title")}.WithTimestamps(false))
		dir := exportToDir(t, app)
		rows, n := manifestRows(t, dir, "widgets")
		wantEq(t, n, 1)
		wantEq(t, rows, 1)
		execSQL(t, db, "DELETE FROM "+s+".widgets")
		mustImport(t, app, dir)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM "+s+".widgets"), 1)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM "+s+`."Widgets"`), 2)
	})
}

// A battery table created with its case kept ("Jobs", the way
// battery/queue quotes WithTable) is exported, restored and erased under
// that spelling. Folding it named jobs: a missing table, or here another
// table, which was exported in its place and had the user's row deleted.
func TestRawTableKeepsOwnerCase(t *testing.T) {
	forEachPG(t, "SQLite identifiers have no case", func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `CREATE TABLE "Jobs" (id TEXT PRIMARY KEY, user_id TEXT, seq SERIAL)`, `INSERT INTO "Jobs" (id, user_id) VALUES ('j1', 'u1'), ('j2', 'u2')`, `CREATE TABLE jobs (id TEXT PRIMARY KEY, user_id TEXT)`, `INSERT INTO jobs (id, user_id) VALUES ('d1', 'u1')`)
		regExporter(t, datexport.DataExporter{Name: "case_jobs", Source: "test", Table: "Jobs", PrimaryKey: "id", Columns: []string{"id", "user_id", "seq"}})
		regEraser(t, datexport.DataEraser{Name: "case_jobs", Source: "test", Table: "Jobs", Column: "user_id", Mode: datexport.EraseDelete})
		app := NewApp(WithDB(db))
		dir := exportToDir(t, app)
		rows, _ := manifestRows(t, dir, "case_jobs")
		checkEq(t, rows, 2)
		execSQL(t, db, `DELETE FROM "Jobs"`)
		mustImport(t, app, dir)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM "Jobs"`), 2)
		execSQL(t, db, `INSERT INTO "Jobs" (id, user_id) VALUES ('j3', 'u3')`)
		checkEq(t, queryInt(t, db, `SELECT seq FROM "Jobs" WHERE id = 'j3'`), 3)
		mustErase(t, app, "u1")
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM "Jobs" WHERE user_id = 'u1'`), 0)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM jobs`), 1)
	})
}

// Tables spelled Widgets and widgets fold to one table, so they are one
// source. Two sources exported the same rows twice, and the restore
// inserted each key twice and failed.
func TestExportFoldsTableIdentity(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, title TEXT, note TEXT)`, `INSERT INTO widgets (id, title, note) VALUES ('w1', 'one', 'n')`, `CREATE TABLE parts (id TEXT PRIMARY KEY, widget_id TEXT REFERENCES widgets(id))`, `INSERT INTO parts (id, widget_id) VALUES ('p1', 'w1')`)
		app := NewApp(WithDB(db))
		_ = regDef(app, "parts", entity.EntityConfig{Table: "Parts", Fields: strF("widget_id"), Relations: []entity.Relation{entity.BelongsTo("widget", "widget_notes", "widget_id")}}.WithTimestamps(false))
		_ = regDef(app, "widgets", entity.EntityConfig{Table: "widgets", Fields: strF("title")}.WithTimestamps(false))
		_ = regDef(app, "widget_notes", entity.EntityConfig{Table: "Widgets", Fields: strF("note")}.WithTimestamps(false))
		regExporter(t, datexport.DataExporter{Name: "fold_widgets", Source: "test", Table: "WIDGETS", PrimaryKey: "id", Columns: []string{"id", "title"}})
		dir := exportToDir(t, app)
		wantEq(t, len(withoutModuleState(readManifest(t, dir).Entities)), 2)
		execSQL(t, db, `DELETE FROM parts`, `DELETE FROM widgets`)
		mustImport(t, app, dir)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM widgets WHERE note = 'n' AND title = 'one'`), 1)
		checkEq(t, countAll(t, db, "parts"), 1)
	})
}

// Anonymizers on "Logs" and logs, two tables on Postgres, each scrub their
// own. Grouped by the lowered name they ran as one UPDATE on one table,
// and the folded "Logs" scrubbed logs.
func TestRawAnonymizerKeepsOwnerCase(t *testing.T) {
	forEachPG(t, "SQLite identifiers have no case", func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `CREATE TABLE "Logs" (id TEXT PRIMARY KEY, user_id TEXT, note TEXT)`, `INSERT INTO "Logs" (id, user_id, note) VALUES ('a', 'u1', 'secret')`, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT, note TEXT)`, `INSERT INTO logs (id, user_id, note) VALUES ('b', 'u1', 'secret')`)
		for _, e := range []datexport.DataEraser{{Name: "case_logs", Table: "Logs", Tombstone: "[erased]"}, {Name: "fold_logs", Table: "logs", Tombstone: "[gone]"}} {
			e.Source, e.Column, e.Mode, e.ScrubColumns = "test", "user_id", datexport.EraseAnonymize, []string{"note"}
			regEraser(t, e)
		}
		mustErase(t, NewApp(WithDB(db)), "u1")
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM "Logs" WHERE note = '[erased]'`), 1)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM logs WHERE note = '[gone]'`), 1)
	})
}

// A restore into a database without the archived table fails naming it.
func TestImportRefusesAbsentTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE gadgets (id TEXT PRIMARY KEY, title TEXT)`, `INSERT INTO gadgets (id, title) VALUES ('g1', 'one')`)
		app := NewApp(WithDB(db))
		_ = regDef(app, "gadgets", entity.EntityConfig{Table: "gadgets", Fields: strF("title")}.WithTimestamps(false))
		dir := exportToDir(t, app)
		execSQL(t, db, `DROP TABLE gadgets`)
		checkErrContains(t, importErr(app, dir), `"gadgets"`)
	})
}

// The identity resolver reads a case-kept "People" table, not the folded
// people beside it: folded, it bound another user's email and erased that
// user's tokens.
func TestResolverKeepsOwnerCase(t *testing.T) {
	forEachPG(t, "SQLite identifiers have no case", func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `CREATE TABLE "People" (id TEXT PRIMARY KEY, email TEXT)`, `INSERT INTO "People" (id, email) VALUES ('u1', 'u1@x.test')`, `CREATE TABLE people (id TEXT PRIMARY KEY, email TEXT)`, `INSERT INTO people (id, email) VALUES ('u1', 'other@x.test')`, `CREATE TABLE tokens (token TEXT PRIMARY KEY, email TEXT)`, `INSERT INTO tokens (token, email) VALUES ('t1', 'u1@x.test'), ('t2', 'other@x.test')`)
		prev, had := datexport.ResolveIdentity(datexport.IdentityEmail)
		datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "People", IDColumn: "id", ValueColumn: "email"})
		t.Cleanup(func() {
			datexport.UnregisterIdentityResolver(datexport.IdentityEmail)
			if had {
				datexport.RegisterIdentityResolver(datexport.IdentityEmail, prev)
			}
		})
		regEraser(t, datexport.DataEraser{Name: "case_tokens", Source: "test", Table: "tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail})
		mustErase(t, NewApp(WithDB(db)), "u1")
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tokens WHERE token = 't1'`), 0)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tokens WHERE token = 't2'`), 1)
	})
}

// TestImportRejectsTraversalSourceName: a manifest entry whose Name
// carries path-traversal syntax must be rejected as a non-live source,
// and no file may be read from (or written to) outside the archive
// directory while processing it.
func TestImportRejectsTraversalSourceName(t *testing.T) {
	app, _, dir := newExportedFixture(t)
	for _, shape := range []string{"../evil", "..\\evil", "sub/../../evil", "tags/../../documents", "/absolute/evil"} {
		must(t, exportErr(app, dir, WithExportTime(fixedExportTime())))
		m := readManifest(t, dir)
		wantFalse(t, len(m.Entities) == 0)
		m.Entities[0].Name = shape
		writeManifest(t, dir, m)
		err := importErr(app, dir)
		wantErrf(t, err, "manifest name %q accepted", shape)
		wantFalsef(t, !strings.Contains(err.Error(), "not a live entity") && !strings.Contains(err.Error(), "registered exporter"), "got %v", err)
		wantFileAbsent(t, filepath.Dir(dir), "evil")
	}
}

// TestImportRejectsNameConfusionBetweenSources: a manifest entry may
// not swap one live source's identity for another's — renaming the
// "documents" entry to "tags" while keeping documents' table/columns
// must fail the table-match check, not quietly import one table's rows
// under the other's name. This is the identity half of the same
// live-source contract (the table check is the enforcement; the test
// pins that it fires rather than being skipped for a live name).
func TestImportRejectsNameConfusionBetweenSources(t *testing.T) {
	app, _, dir := newExportedFixture(t)
	patchManifestEntity(t, dir, "documents", func(e *manifestEntry) { e.Name = "tags" })
	err := importErr(app, dir)
	wantErr(t, err)
	wantFalsef(t, !strings.Contains(err.Error(), "live table") && !strings.Contains(err.Error(), "checksum") && !strings.Contains(err.Error(), "not in the live schema"), "got %v", err)
}

// TestExportStaticUsesAppCSP: ExportStatic hands the builder the policy
// the app configured for its live responses.
func TestExportStaticUsesAppCSP(t *testing.T) {
	const policy = "default-src 'self'; font-src https://fonts.gstatic.com"
	dir := staticExportDir(t, "export-csp", WithSecurityHeaders(middleware.SecurityHeadersConfig{ContentSecurityPolicy: policy}))
	checkContains(t, readDirFile(t, dir, "index.html"), `content="`+policy+`"`)
	checkContains(t, readDirFile(t, dir, "_headers"), policy)
}

// TestExportStaticUsesAppMediaSources: ExportStatic hands the builder the
// media sources the app allows on its live responses.
func TestExportStaticUsesAppMediaSources(t *testing.T) {
	const cdn = "https://media.example.com/tracks/"
	dir := staticExportDir(t, "export-media", WithSecurityHeaders(middleware.SecurityHeadersConfig{MediaSources: []string{cdn}}))
	checkContains(t, readDirFile(t, dir, "_headers"), "media-src 'self' "+cdn)
}

// TestExportStaticUsesAppConnectSources: ExportStatic forwards ConnectSources
// into both the exported page's CSP meta tag and _headers, and fails if
// ConnectSources is set beside an explicit ContentSecurityPolicy.
func TestExportStaticUsesAppConnectSources(t *testing.T) {
	const api = "https://api.example.com"
	dir := staticExportDir(t, "export-connect", WithSecurityHeaders(middleware.SecurityHeadersConfig{ConnectSources: []string{api}}))
	want := "connect-src 'self' " + api
	checkContains(t, readDirFile(t, dir, "index.html"), want)
	checkContains(t, readDirFile(t, dir, "_headers"), want)
	conflictApp := newStaticSiteApp("export-connect", WithSecurityHeaders(middleware.SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'", ConnectSources: []string{api}}))
	checkErrContains(t, conflictApp.ExportStatic(context.Background(), t.TempDir(), ""), "ConnectSources")
}

func TestAppExportStatic_BuildsSiteAndModules(t *testing.T) {
	dir := staticExportDir(t, "export-test")
	wantFileExists(t, dir, "index.html")
	wantFileExists(t, dir, filepath.Join("__gofastr", "runtime", "headless-navigation.js"))
}

func TestAppExportStatic_NoHostErrors(t *testing.T) {
	checkErr(t, NewApp(WithoutDefaultMiddleware()).ExportStatic(context.Background(), t.TempDir(), ""))
}

func TestAppExportStaticBasePath(t *testing.T) {
	site := coreapp.NewApp("export-base-test")
	site.Register("/about", &exportHomeComp{}, nil)
	site.Redirect("/old", "/about")
	fwApp := NewApp(WithoutDefaultMiddleware()).Mount(uihost.New(site))
	t.Run("root", func(t *testing.T) {
		dir := t.TempDir()
		must(t, fwApp.ExportStatic(context.Background(), dir, "/"))
		checkEq(t, readDirFile(t, dir, "_redirects"), "/old /about/ 308\n")
	})
	t.Run("invalid", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "site")
		err := fwApp.ExportStatic(context.Background(), dir, "docs")
		wantErr(t, err)
		wantEq(t, err.Error(), `static: invalid base path "docs": use a clean absolute URL path such as /docs, or / for the root`)
		wantFileAbsent(t, dir, "")
	})
}

// TestStartExportsWhenAsked: with GOFASTR_EXPORT set, Start writes the
// export and returns instead of serving (`gofastr export` runs the app
// this way).
func TestStartExportsWhenAsked(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_EXPORT", dir)
	t.Setenv("GOFASTR_EXPORT_BASE", "/sub")
	startExportAndWait(t, newStaticSiteApp("export-env-test"))
	checkContains(t, readDirFile(t, dir, "index.html"), `"/sub/__gofastr/`)
}

// TestStartWritesExportReceipt: with GOFASTR_EXPORT_RUN set, Start writes
// a receipt naming that run beside the export, so `gofastr export` can
// tell a finished export from a main that exited 0 without exporting
// (and left an empty or stale directory behind).
func TestStartWritesExportReceipt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_EXPORT", dir)
	t.Setenv("GOFASTR_EXPORT_BASE", "")
	t.Setenv("GOFASTR_EXPORT_RUN", "run-abc123")
	startExportAndWait(t, newStaticSiteApp("export-receipt-test"))
	got := unmarshalJSON[struct {
		Run   string `json:"run"`
		Pages int    `json:"pages"`
	}](t, mustReadFile(t, filepath.Join(dir, ExportReceiptFile)))
	checkFalsef(t, got.Run != "run-abc123" || got.Pages < 1, "receipt = %+v", got)
}

// A SQLite restore writes every timestamp back as it was stored. The
// export formatted what the driver parsed with RFC3339Nano, which trims
// trailing zeros, so a Timestamp crud stored as "...05.120000Z" came back
// "...05.12Z": SQLite compares the text byte by byte, so a filter bound
// in the canonical layout missed it and same-second rows reordered
// (2026-10-27 D12). A battery's DATETIME, written from a time.Time in
// the driver's own spelling, came back in another.
func TestSQLiteRestoreKeepsTimestampText(t *testing.T) {
	app, db := timeTextApp(t)
	for i, v := range []string{"2024-01-03T00:00:05.120000Z", "2024-01-03T00:00:05.000000Z", "2024-01-03T00:00:05.123456Z"} {
		privExec(t, db, `INSERT INTO events (id, at, day) VALUES ($1, $2, $3)`, string(rune('a'+i)), v, "2024-01-0"+string(rune('3'+i)))
	}
	execSQL(t, db, `INSERT INTO events (id, at, day) VALUES ('n', NULL, NULL)`)
	lease := time.Date(2024, 1, 3, 10, 0, 0, 500_000_000, time.UTC)
	privExec(t, db, `INSERT INTO leases (id, expires_at, renewed_at, due, ticks, stamp) VALUES ('l1', $1, '2024-01-03 10:00', '2024-01-03T10:00:00Z', 1704276000, x'00ff')`, lease)
	privExec(t, db, `INSERT INTO beats (id, at) VALUES ('b1', $1)`, lease)
	cols := []struct{ table, col string }{{"events", "at"}, {"events", "day"}, {"leases", "expires_at"}, {"leases", "renewed_at"}, {"leases", "due"}, {"beats", "at"}}
	want := make([]map[string]string, len(cols))
	for i, c := range cols {
		want[i] = storedText(t, db, c.table, c.col)
	}
	dir := exportToDir(t, app)
	execSQL(t, db, `DELETE FROM events`, `DELETE FROM leases`, `DELETE FROM beats`)
	mustImport(t, app, dir)
	for i, c := range cols {
		got := storedText(t, db, c.table, c.col)
		for id, w := range want[i] {
			checkEq(t, got[id], w, c.table+"."+c.col+"."+id)
		}
	}
	var ticks, stamp, stampHex string
	must(t, db.QueryRow(`SELECT typeof(ticks), typeof(stamp), hex(stamp) FROM leases`).Scan(&ticks, &stamp, &stampHex))
	checkFalsef(t, ticks != "integer" || stamp != "blob" || stampHex != "00FF", "ticks=%s stamp=%s %s", ticks, stamp, stampHex)
	checkEq(t, queryInt(t, db, `SELECT count(*) FROM events WHERE at = $1`, schema.FormatTimestamp(time.Date(2024, 1, 3, 0, 0, 5, 120_000_000, time.UTC))), 1)
}

// An archive an earlier version wrote holds the trimmed spellings. Its
// declared Timestamp and Date columns restore in the layouts crud writes,
// so filters and cursors match them; a value of another shape is kept.
func TestImportCanonicalizesEntityTimes(t *testing.T) {
	app, db := timeTextApp(t)
	dir := exportToDir(t, app)
	sum := mustVal(writeNDJSON(filepath.Join(dir, "events.ndjson"), []map[string]any{
		{"id": "a", "at": "2024-01-03T00:00:05.12Z", "day": "2024-01-03T00:00:00Z"},
		{"id": "b", "at": "2024-01-03T02:00:05+02:00", "day": "2024-01-04"},
		{"id": "c", "at": "not a time", "day": "2024-01-05T10:00:00Z"},
	}))(t)
	patchManifestEntity(t, dir, "events", func(e *manifestEntry) { e.SHA256, e.RowCount = sum, 3 })
	mustImport(t, app, dir)
	gotAt, gotDay := storedText(t, db, "events", "at"), storedText(t, db, "events", "day")
	for id, want := range map[string]string{"a": "2024-01-03T00:00:05.120000Z", "b": "2024-01-03T00:00:05.000000Z", "c": "not a time"} {
		checkEq(t, gotAt[id], want, "at."+id)
	}
	for id, want := range map[string]string{"a": "2024-01-03", "b": "2024-01-04", "c": "2024-01-05T10:00:00Z"} {
		checkEq(t, gotDay[id], want, "day."+id)
	}
}

// Postgres hands the export a time.Time for TIMESTAMPTZ and DATE. They
// leave in the layouts crud writes on SQLite, so a cross-dialect restore
// lands filterable.
func TestPostgresExportSpellsTimesCanonically(t *testing.T) {
	db := pgtest.DB(t)
	execSQL(t, db, `CREATE TABLE events (id TEXT PRIMARY KEY, at TIMESTAMPTZ, day DATE)`, `INSERT INTO events (id, at, day) VALUES ('a', '2024-01-03T00:00:05.12Z', '2024-01-03')`)
	rows := mustVal(rawReadAll(context.Background(), db, migrate.DialectPostgres, "events", []string{"id", "at", "day"}, []string{"id"}, 10))(t)
	wantFalsef(t, len(rows) != 1 || rows[0]["at"] != "2024-01-03T00:00:05.120000Z" || rows[0]["day"] != "2024-01-03", "exported %v", rows)
}
