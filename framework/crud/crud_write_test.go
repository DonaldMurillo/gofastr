package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/handlertest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// --- Cross-worker helper (exact signature preserved for sibling workers) ---

func createCounter(t testing.TB, ch *CrudHandler, label string) string {
	t.Helper()
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/counters", `{"label":"`+label+`"}`, asUser("u1"))
	wantStatus(t, rec, http.StatusCreated)
	return rec.Body.String()
}

// --- Local write-test helpers ---

func identityKey(s string) string { return s }

func wantDeepEq(t testing.TB, got, want any, label string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", label, got, want)
	}
}

func wantValErr(t testing.TB, err error) *ValidationError {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want *ValidationError", err)
	}
	return ve
}

func wantConflictCols(t *testing.T, ent *entity.Entity, cases map[string][]string) {
	t.Helper()
	for msg, want := range cases {
		wantDeepEq(t, conflictColumns(ent, msg), want, msg)
	}
}

func camelHandler(t *testing.T, cfg entity.EntityConfig, ddls ...string) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t, ddls...)
	name := cfg.Name
	if name == "" {
		name = cfg.Table
	}
	ent := entity.Define(name, cfg.WithTimestamps(false))
	ent.SetDB(conn)
	return NewCrudHandler(ent, conn), conn
}

// --- AutoIncrement ---

func counterHandler(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return camelHandler(t, entity.EntityConfig{
		Name: table, Table: table,
		Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, strField("label", true)},
	}, `CREATE TABLE `+table+` (id INTEGER PRIMARY KEY, label TEXT)`)
}

func TestCreate_AutoIncrementPK_AssignedByDB(t *testing.T) {
	ch, _ := counterHandler(t, "counters")
	first, second := createCounter(t, ch, "a"), createCounter(t, ch, "b")
	wantTrue(t, strings.Contains(first, `"id":1`) && strings.Contains(second, `"id":2`), "first=%s second=%s", first, second)
}

func TestUpsert_AutoIncrementPK_InsertsNotClobbers(t *testing.T) {
	ch, dbc := counterHandler(t, "counters2")
	mustOK(ch.UpsertOne(context.Background(), map[string]any{"label": "a"}))(t)
	mustOK(ch.UpsertOne(context.Background(), map[string]any{"label": "b"}))(t)
	wantEq(t, rowCount(t, dbc, "counters2"), 2, "upsert row count")
}

// --- BelongsTo kept reference & reachable posture ---

type keptRefDialect struct {
	name string
	open func(*testing.T) *sql.DB
	seed func(*testing.T, *sql.DB, string, []map[string]any)
}

func keptRefHandlerOn(t *testing.T, d keptRefDialect) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := d.open(t)
	for _, ddl := range []string{
		`CREATE TABLE customers (id TEXT PRIMARY KEY, status TEXT)`,
		`CREATE TABLE orders (store TEXT, no INTEGER, status TEXT, PRIMARY KEY (store, no))`,
		`CREATE TABLE invoices (id TEXT PRIMARY KEY, amount TEXT, customer_id TEXT, order_store TEXT, order_no INTEGER)`,
	} {
		mustExec(t, conn, ddl)
	}
	activeOnly := &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "active"}}}}
	customers := entity.Define("customers", entity.EntityConfig{Table: "customers", Fields: []schema.Field{strField("id"), strField("status")}, Exposure: activeOnly}.WithTimestamps(false))
	orders := entity.Define("orders", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{strField("store"), intField("no"), strField("status")}, Exposure: activeOnly}.WithTimestamps(false))
	invoices := entity.Define("invoices", entity.EntityConfig{
		Table: "invoices", Exposure: &entity.ExposureConfig{Public: true},
		Fields:    []schema.Field{strField("id"), strField("amount"), strField("customer_id"), strField("order_store"), intField("order_no")},
		Relations: []entity.Relation{entity.BelongsTo("customer", "customers", "customer_id"), entity.BelongsTo("order", "orders", "order_store", "order_no")},
	}.WithTimestamps(false))
	for _, e := range []*entity.Entity{customers, orders, invoices} {
		e.SetDB(conn)
	}
	d.seed(t, conn, "customers", []map[string]any{{"id": "c1", "status": "archived"}, {"id": "c2", "status": "archived"}, {"id": "c3", "status": "active"}, {"id": "<nil>", "status": "archived"}})
	d.seed(t, conn, "orders", []map[string]any{{"store": "s1", "no": 1, "status": "archived"}, {"store": "s1", "no": 2, "status": "archived"}, {"store": "s2", "no": 1, "status": "archived"}})
	d.seed(t, conn, "invoices", []map[string]any{{"id": "i1", "amount": "1", "customer_id": "c1", "order_store": "s1", "order_no": 1}, {"id": "i2", "amount": "1", "customer_id": nil, "order_store": nil, "order_no": nil}})
	ch := NewCrudHandler(invoices, conn).WithJSONCase(CaseSnake)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"customers": customers, "orders": orders, "invoices": invoices}}
	return ch, conn
}

func TestUpdateKeepsUnreadableReference(t *testing.T) {
	dialects := []keptRefDialect{{"sqlite", func(t *testing.T) *sql.DB { return openTestDB(t) }, seedRows}, {"postgres", pgtest.DB, pgSeed}}
	cases := []struct {
		name, id, body string
		want           int
		wantAmount     string
	}{
		{"unchanged single", "i1", `{"amount":"2","customer_id":"c1"}`, http.StatusOK, "2"},
		{"unchanged composite", "i1", `{"amount":"2","order_store":"s1","order_no":1}`, http.StatusOK, "2"},
		{"unchanged composite as text", "i1", `{"amount":"2","order_store":"s1","order_no":"1"}`, http.StatusOK, "2"},
		{"unchanged both", "i1", `{"amount":"2","customer_id":"c1","order_store":"s1","order_no":1}`, http.StatusOK, "2"},
		{"moved to unreadable", "i1", `{"amount":"2","customer_id":"c2"}`, http.StatusNotFound, "1"},
		{"composite moved in its second column", "i1", `{"amount":"2","order_store":"s1","order_no":2}`, http.StatusNotFound, "1"},
		{"composite moved in its first column", "i1", `{"amount":"2","order_store":"s2","order_no":1}`, http.StatusNotFound, "1"},
		{"one kept, one moved", "i1", `{"amount":"2","customer_id":"c1","order_store":"s1","order_no":2}`, http.StatusNotFound, "1"},
		{"moved to readable", "i1", `{"amount":"2","customer_id":"c3"}`, http.StatusOK, "2"},
		{"null moved to unreadable", "i2", `{"amount":"2","customer_id":"c1"}`, http.StatusNotFound, "1"},
		{"null moved to its own spelling", "i2", `{"amount":"2","customer_id":"<nil>"}`, http.StatusNotFound, "1"},
	}
	for _, d := range dialects {
		t.Run(d.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					ch, conn := keptRefHandlerOn(t, d)
					wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/"+tc.id, tc.body, withPathID(tc.id)), tc.want)
					wantEq(t, queryOne[string](t, conn, `SELECT amount FROM invoices WHERE id = $1`, tc.id), tc.wantAmount, "amount")
				})
			}
		})
	}
}

func TestBelongsToFKSkipsRelationReachableOnPurpose(t *testing.T) {
	ch := relwriteWorld(t)
	off := false
	ch.Registry.All()["orders"].Config.Exposure = &entity.ExposureConfig{CRUD: &off}
	itemsOnly := withCtx(func(c context.Context) context.Context {
		return access.WithHeldScopes(c, []string{"items:read", "items:write"})
	})
	post := func(body string, extra ...reqOpt) *httptest.ResponseRecorder {
		return doHTTP(t, ch.Create(), http.MethodPost, "/items", body, append([]reqOpt{asUser("alice")}, extra...)...)
	}
	wantStatus(t, post(`{"id":"i1","label":"a","order_id":"o-alice"}`), http.StatusCreated)
	wantStatus(t, post(`{"id":"i2","label":"b","order_id":"o-alice"}`, itemsOnly), http.StatusCreated)
	for _, opts := range [][]reqOpt{nil, {itemsOnly}} {
		hidden, missing := post(`{"id":"i3","label":"c","order_id":"o-bob"}`, opts...), post(`{"id":"i3","label":"c","order_id":"o-nope"}`, opts...)
		wantStatus(t, hidden, http.StatusNotFound)
		wantStatus(t, missing, http.StatusNotFound)
		wantEq(t, hidden.Body.String(), missing.Body.String(), "hidden vs missing")
	}
}

func TestBelongsToFKUnscopedHiddenTargetAnswersAlike(t *testing.T) {
	ch := relwriteWorld(t)
	off := false
	orders := ch.Registry.All()["orders"]
	orders.Config.Exposure = &entity.ExposureConfig{CRUD: &off}
	orders.Config.Scope.OwnerField = ""
	orders.Config.Fields = []schema.Field{strField("user_id"), strField("total")}
	for i, fk := range []string{"o-bob", "o-nope"} {
		wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", fmt.Sprintf(`{"id":"u%d","label":"x","order_id":%q}`, i, fk), asUser("alice")), http.StatusCreated)
	}
}

// --- Blank single-column key ---

func TestCreateRefusesBlankSingleColumnKey(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "codes", Table: "codes", PrimaryKey: []string{"code"},
		Fields: []schema.Field{strField("code"), strField("label")}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE codes (code TEXT PRIMARY KEY, label TEXT)`)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/codes", `{"code":"","label":"orphan"}`), http.StatusBadRequest)
	batchRec := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/codes/_batch", `{"items":[{"code":"","label":"orphan"}]}`)
	wantTrue(t, batchRec.Code != http.StatusOK && batchRec.Code != http.StatusCreated, "batch = %d", batchRec.Code)
	_, err := ch.CreateOne(context.Background(), map[string]any{"code": "", "label": "orphan"})
	wantValErr(t, err)
	_, err = ch.UpsertOne(context.Background(), map[string]any{"code": "", "label": "orphan"})
	wantValErr(t, err)
	wantEq(t, rowCount(t, conn, "codes", "code = ''"), 0, "empty-key rows")
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/codes", `{"code":"a","label":"ok"}`), http.StatusCreated)
}

// --- Bool numbers, defaults & batch huge JSON numbers ---

func TestBoolRefusesRoundedNumbers(t *testing.T) {
	w := newWireRig(t)
	for _, v := range []string{`1.0000000000000001`, `0.99999999999999999`, `1e-400`, `-1e-400`} {
		code, _ := w.post(`{"enabled":` + v + `}`)
		wantEq(t, code, http.StatusBadRequest, "bad "+v)
	}
	for _, v := range []string{`1e0`, `10e-1`, `0e5`, `0.0`} {
		code, _ := w.post(`{"enabled":` + v + `}`)
		wantEq(t, code, http.StatusCreated, "good "+v)
	}
}

func TestBoolTextDefaultIsBoolean(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("flags", "flags", "user_id", []schema.Field{
		strField("user_id"), strField("name"), {Name: "enabled", Type: schema.Bool, Default: "true"},
	}), `CREATE TABLE flags (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT, enabled BOOLEAN)`)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/flags")
	wantStatus(t, doRouter(t, r, http.MethodPost, "/flags", `{"name":"defaulted"}`, asUser("alice")), http.StatusCreated)
	wantEq(t, queryOne[string](t, conn, `SELECT typeof(enabled) FROM flags`), "integer", "typeof(enabled)")
	rec := doRouter(t, r, http.MethodGet, "/flags?enabled=true", nil, asUser("alice"))
	wantTrue(t, strings.Contains(rec.Body.String(), `"name":"defaulted"`), "GET ?enabled=true = %d %s", rec.Code, rec.Body.String())
}

func TestBatchKeepsHugeJSONNumbers(t *testing.T) {
	w := newWireRig(t)
	code, body := w.post(`{"meta":{"a":[1e400]}}`)
	wantEq(t, code, http.StatusCreated, "single")
	code, body = w.postTo("/wire/_batch", `{"items":[{"meta":{"a":[1e400]}},{"meta":{"n":9007199254740993}}]}`)
	wantTrue(t, code < 300 && strings.Contains(body, `1e400`) && strings.Contains(body, `9007199254740993`), "batch = %d: %s", code, body)
	var batchResp struct {
		Results []struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"results"`
	}
	mustNoErr(t, json.Unmarshal([]byte(body), &batchResp))
	id := batchResp.Results[0].Data.ID
	rec := doRouter(t, w.r, http.MethodPatch, "/wire/_batch", `{"items":[{"id":"`+id+`","meta":{"n":5e0}}]}`, asUser("alice"))
	wantTrue(t, rec.Code < 300, "batch update = %d: %s", rec.Code, rec.Body.String())
	var stored string
	mustNoErr(t, w.ch.DB.QueryRowContext(context.Background(), `SELECT meta FROM wire WHERE id = ?`, id).Scan(&stored))
	wantEq(t, stored, `{"n":5}`, "stored meta")
}

// --- Boolean normalization & scanners ---

func TestConvertDatabaseValueBooleanTrue(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want bool
	}{
		{true, true}, {false, false}, {int64(0), false}, {int64(1), true}, {int64(2), true}, {int64(-3), true},
		{int32(2), true}, {int32(0), false}, {int(2), true}, {int(0), false}, {float64(0), false}, {float64(2.5), true},
		{[]byte("true"), true}, {[]byte("TRUE"), true}, {[]byte("1"), true}, {[]byte(" true "), true},
		{[]byte("0"), false}, {[]byte("2"), false}, {[]byte("yes"), false},
		{"true", true}, {"TRUE", true}, {"1", true}, {" true ", true}, {"0", false}, {"2", false}, {"yes", false},
	} {
		b, ok := convertDatabaseValue(tc.in, true).(bool)
		wantTrue(t, ok && b == tc.want, "convertDatabaseValue(%T %#v, true) = %v (%v), want %v", tc.in, tc.in, b, ok, tc.want)
	}
}

func TestConvertDatabaseValueUnhandledTypeFallsThrough(t *testing.T) {
	for _, in := range []any{int16(7), uint(3), nil} {
		wantDeepEq(t, convertDatabaseValue(in, true), in, "unhandled passthrough")
	}
}

func TestConvertDatabaseValueBooleanFalseDelegates(t *testing.T) {
	wantEq(t, convertDatabaseValue([]byte("hello"), false), any("hello"), "[]byte->string")
	wantEq(t, convertDatabaseValue(int64(5), false), any(int64(5)), "int64 passthrough")
	wantEq(t, convertDatabaseValue(true, false), any(true), "bool passthrough")
}

func TestBoolColumnsNilAndMismatchedFields(t *testing.T) {
	var nilHandler *CrudHandler
	wantDeepEq(t, nilHandler.boolColumns([]string{"a", "b"}), []bool{false, false}, "nil receiver")
	wantDeepEq(t, (&CrudHandler{}).boolColumns([]string{"a"}), []bool{false}, "nil Entity")
	ch := &CrudHandler{Entity: entity.Define("flags", entity.EntityConfig{Fields: []schema.Field{boolField("active")}}.WithTimestamps(false))}
	wantDeepEq(t, ch.boolColumns([]string{"active", "unrelated"}), []bool{true, false}, "matched+unmatched")
	wantDeepEq(t, ch.boolColumns([]string{"nomatch"}), []bool{false}, "nomatch")
}

func TestEntityBoolColumnsNilEntity(t *testing.T) {
	wantDeepEq(t, entityBoolColumns(nil, []string{"a", "b", "c"}), []bool{false, false, false}, "nil entity")
}

func TestDatabaseBoolColumnsMatchesBoolDbType(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (id TEXT, b BOOLEAN, i INTEGER, f REAL)`)
	rows := mustOK(conn.Query(`SELECT b, i, f FROM t`))(t)
	t.Cleanup(func() { _ = rows.Close() })
	wantDeepEq(t, databaseBoolColumnsForEntity(rows, 3, nil, []string{"b", "i", "f"}), []bool{true, false, false}, "3 cols")
	wantDeepEq(t, databaseBoolColumnsForEntity(rows, 5, nil, []string{"b", "i", "f", "x", "y"}), []bool{true, false, false, false, false}, "5 cols")
}

func TestDatabaseBoolColumnsClosedRowsAllFalse(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (b BOOLEAN)`)
	rows := mustOK(conn.Query(`SELECT b FROM t`))(t)
	_ = rows.Close()
	wantDeepEq(t, databaseBoolColumns(rows, 1), []bool{false}, "closed rows")
}

func TestScanRowSingleRowScansValues(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (id TEXT, flag INTEGER); INSERT INTO t VALUES ('a', 1)`)
	got := mustOK(scanRow(conn.QueryRow(`SELECT id, flag FROM t WHERE id = ?`, "a"), []string{"id", "flag"}, identityKey))(t)
	v, ok := got["flag"].(int64)
	wantTrue(t, got["id"] == "a" && ok && v == 1, "got = %#v", got)
}

func TestScanRowsAndWithKeysReturnAllRows(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (id TEXT, n INTEGER); INSERT INTO t VALUES ('a', 1), ('b', 2)`)
	rows := mustOK(conn.Query(`SELECT id, n FROM t ORDER BY n`))(t)
	cols := mustOK(rows.Columns())(t)
	got := mustOK(scanRows(rows, cols, identityKey))(t)
	_ = rows.Close()
	v, ok := got[0]["n"].(int64)
	wantTrue(t, len(got) == 2 && ok && v == 1, "scanRows = %#v", got)
	rows2 := mustOK(conn.Query(`SELECT id, n FROM t ORDER BY n`))(t)
	got2 := mustOK(scanRowsWithKeys(rows2, cols, []string{"id_key", "n_key"}))(t)
	_ = rows2.Close()
	_, hasNKey := got2[0]["n_key"]
	wantTrue(t, len(got2) == 2 && hasNKey, "scanRowsWithKeys = %#v", got2)
}

func TestScanRowWithBoolColumnsNormalizes(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (id TEXT, active INTEGER); INSERT INTO t VALUES ('a', 1)`)
	got := mustOK(scanRowWithBoolColumns(conn.QueryRow(`SELECT id, active FROM t WHERE id = ?`, "a"), []string{"id", "active"}, identityKey, []bool{false, true}))(t)
	v, ok := got["active"].(bool)
	wantTrue(t, ok && v, "active = %#v (%T)", got["active"], got["active"])
}

func TestScanRowsWithKeysForEntityPropagatesScanError(t *testing.T) {
	conn := openBooleanReadDB(t)
	mustExec(t, conn, `CREATE TABLE t (id TEXT); INSERT INTO t VALUES ('a')`)
	rows := mustOK(conn.Query(`SELECT id FROM t`))(t)
	t.Cleanup(func() { _ = rows.Close() })
	got, err := scanRowsWithKeysForEntity(rows, []string{"id", "ghost"}, []string{"id", "ghost"}, nil)
	wantTrue(t, err != nil && got == nil, "got=%#v err=%v", got, err)
}

func TestTextualBoolBranchesAgree(t *testing.T) {
	for _, in := range []string{"true", "TRUE", " true ", "1", " 1 ", "1\t", "0", " 0 ", "2", "yes", ""} {
		wantEq(t, convertDatabaseValue(in, true), convertDatabaseValue([]byte(in), true), in)
	}
}

// --- Composite FK ---

func lineEntity() *entity.Entity {
	return entity.Define("lines", entity.EntityConfig{
		Fields: []schema.Field{strField("order_store"), intField("order_no")}, Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_store", "order_no")},
	})
}

func TestPartialForeignKeyServerWrite(t *testing.T) {
	ch, ctx := &CrudHandler{Entity: lineEntity()}, WithServerWrites(context.Background())
	for name, body := range map[string]map[string]any{"one column": {"order_no": 7}, "one column null": {"order_store": nil, "order_no": 7}} {
		wantTrue(t, len(wantValErr(t, ch.checkBelongsToScope(ctx, nil, ch.createWrite(ctx, body))).Fields()["order_store"]) > 0, "%s", name)
	}
	for _, body := range []map[string]any{{"sku": "a"}, {"order_store": "s1", "order_no": 7}, {"order_store": nil, "order_no": nil}} {
		mustNoErr(t, ch.checkBelongsToScope(ctx, nil, ch.createWrite(ctx, body)))
	}
}

func TestAutoIncrementForeignKeyColumn(t *testing.T) {
	ch := &CrudHandler{Entity: entity.Define("lines", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "order_store", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, intField("order_no")},
		Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_store", "order_no")},
	})}
	ve := wantValErr(t, ch.checkBelongsToScope(context.Background(), nil, ch.createWrite(context.Background(), map[string]any{"order_no": 7})))
	wantTrue(t, len(ve.Fields()["order_no"]) > 0, "want order_no refused")
}

func TestLLMMDListsForeignKeyColumns(t *testing.T) {
	wantTrue(t, strings.Contains(EntityLLMMD(lineEntity()), "`order_store, order_no`"), "llm.md missing FK columns")
}

// --- Conflict fields & aliases ---

func TestPgIndexNotReadAsMySQLKey(t *testing.T) {
	ent := entity.Define("acct", entity.EntityConfig{
		Name: "acct", Table: "acct",
		Fields:  []schema.Field{{Name: "Email", Type: schema.String, Unique: true}, {Name: "Token", Type: schema.String, NoQuery: true}},
		Indices: []entity.Index{{Name: "Email", Columns: []string{"Token"}, Unique: true}},
	}.WithTimestamps(false))
	wantConflictCols(t, ent, map[string][]string{
		`ERROR: duplicate key value violates unique constraint "email" (SQLSTATE 23505)`:          {"Token"},
		`ERROR: duplicate key value violates unique constraint "acct_email_key" (SQLSTATE 23505)`: {"Email"},
		`Error 1062: Duplicate entry 'a@b' for key 'Email'`:                                       {"Email"},
	})
}

func conflictCreate(t *testing.T, ch *CrudHandler, body string) (int, map[string]any) {
	t.Helper()
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/x", body, asUser("u1")), http.StatusCreated)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/x", body, asUser("u1"))
	return rec.Code, decodeJSON[map[string]any](t, rec)
}

func TestUniqueConflictNamesField(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{Name: "uqf", Table: "uqf", Fields: []schema.Field{{Name: "email", Type: schema.String, Unique: true}}}.WithTimestamps(false),
		`CREATE TABLE uqf (id TEXT PRIMARY KEY, email TEXT UNIQUE)`)
	code, env := conflictCreate(t, ch, `{"email":"a@b.com"}`)
	wantEq(t, code, http.StatusConflict, "dup status")
	wantDeepEq(t, env["fields"], map[string]any{"email": []any{"is already in use"}}, "fields")
}

func TestConstraintFieldCasingParity(t *testing.T) {
	const ddl = `CREATE TABLE items (id TEXT PRIMARY KEY, Sku TEXT UNIQUE, Title TEXT NOT NULL)`
	cfg := entity.EntityConfig{
		Name: "items", Table: "Items",
		Fields: []schema.Field{{Name: "SKU", WireName: "stockCode", Type: schema.String, Unique: true}, {Name: "TITLE", WireName: "label", Type: schema.String}},
	}.WithTimestamps(false)
	forDialects(t, ddl, ddl, func(t *testing.T, conn *sql.DB) {
		ch := NewCrudHandler(entity.Define(cfg.Name, cfg), conn)
		code, env := conflictCreate(t, ch, `{"stockCode":"sku-1","label":"one"}`)
		wantEq(t, code, http.StatusConflict, "UNIQUE status")
		wantDeepEq(t, env["field_reasons"], map[string]any{"stockCode": []any{"unique_taken"}}, "UNIQUE reasons")
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/x", `{"stockCode":"sku-2"}`, asUser("u1"))
		wantStatus(t, rec, http.StatusBadRequest)
		wantDeepEq(t, decodeJSON[map[string]any](t, rec)["field_reasons"], map[string]any{"label": []any{"required"}}, "NOT NULL reasons")
	})
}

func TestCompositeConflictNamesSentField(t *testing.T) {
	for name, hidden := range map[string]bool{"plain": false, "hidden owner": true} {
		t.Run(name, func(t *testing.T) {
			ch, _ := camelHandler(t, entity.EntityConfig{
				Name: "uqc", Table: "uqc",
				Fields:  []schema.Field{{Name: "account", Type: schema.String, Hidden: hidden}, strField("inv_number")},
				Indices: []entity.Index{{Columns: []string{"account", "inv_number"}, Unique: true}},
			}, `CREATE TABLE uqc (id TEXT PRIMARY KEY, account TEXT NOT NULL DEFAULT 'a', inv_number TEXT)`,
				`CREATE UNIQUE INDEX idx_uqc_account_inv_number ON uqc (account, inv_number)`)
			code, env := conflictCreate(t, ch, `{"invNumber":"INV-1"}`)
			wantEq(t, code, http.StatusConflict, "dup status")
			wantDeepEq(t, env["fields"], map[string]any{"invNumber": []any{"is already in use"}}, "fields")
		})
	}
}

func TestConflictOnSensitiveFieldIsBare(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{Name: "uqh", Table: "uqh", Fields: []schema.Field{{Name: "token", Type: schema.String, Unique: true, NoQuery: true}}}.WithTimestamps(false),
		`CREATE TABLE uqh (id TEXT PRIMARY KEY, token TEXT UNIQUE)`)
	code, env := conflictCreate(t, ch, `{"token":"s3cret"}`)
	_, named := env["fields"]
	wantTrue(t, code == http.StatusConflict && !named, "code=%d env=%v", code, env)
}

func TestNotNullNamesField(t *testing.T) {
	for name, c := range map[string]struct {
		hidden bool
		code   int
		fields any
	}{"plain": {false, http.StatusBadRequest, map[string]any{"title": []any{"is required"}}}, "hidden": {true, http.StatusInternalServerError, nil}} {
		t.Run(name, func(t *testing.T) {
			ch, _ := newTestHandler(t, entity.EntityConfig{Name: "nn", Table: "nn", Fields: []schema.Field{{Name: "title", Type: schema.String, Hidden: c.hidden}, strField("memo")}}.WithTimestamps(false),
				`CREATE TABLE nn (id TEXT PRIMARY KEY, title TEXT NOT NULL, memo TEXT)`)
			rec := doHTTP(t, ch.Create(), http.MethodPost, "/nn", `{"memo":"x"}`, asUser("u1"))
			wantStatus(t, rec, c.code)
			wantDeepEq(t, decodeJSON[map[string]any](t, rec)["fields"], c.fields, "fields")
			wantTrue(t, !strings.Contains(rec.Body.String(), "NOT NULL"), "driver text leaked: %s", rec.Body.String())
		})
	}
}

func TestNotNullColumnByDriver(t *testing.T) {
	for msg, want := range map[string]string{
		"constraint failed: NOT NULL constraint failed: inv.title (1299)":                                     "title",
		`ERROR: null value in column "title" of relation "inv" violates not-null constraint (SQLSTATE 23502)`: "title",
		`pq: null value in column "title" violates not-null constraint`:                                       "title",
		"Error 1048 (23000): Column 'title' cannot be null":                                                   "title",
		"NOT NULL constraint failed: other.title":                                                             "",
	} {
		wantEq(t, notNullColumn("inv", msg), want, msg)
	}
}

func TestConflictColumnsLongTable(t *testing.T) {
	table := "t" + strings.Repeat("x", 57)
	ent := entity.Define("longinv", entity.EntityConfig{
		Name: "longinv", Table: table,
		Fields: []schema.Field{{Name: "email", Type: schema.String, Unique: true}, {Name: "customer_id", Type: schema.Relation, To: "customers"}},
	}.WithTimestamps(false))
	wantConflictCols(t, ent, map[string][]string{
		`pq: duplicate key value violates unique constraint "` + table[:53] + `_email_key"`:                                                       {"email"},
		`ERROR: insert or update on table "` + table + `" violates foreign key constraint "` + table[:46] + `_customer_id_fkey" (SQLSTATE 23503)`: {"customer_id"},
	})
}

func TestConflictColumnsTrimmedPair(t *testing.T) {
	c1, c2, r1, r2 := strings.Repeat("x", 60)+"a", strings.Repeat("x", 60)+"b", strings.Repeat("r", 60)+"a", strings.Repeat("r", 60)+"b"
	ent := entity.Define("pairs", entity.EntityConfig{
		Name: "pairs", Table: "t",
		Fields: []schema.Field{
			{Name: c1, Type: schema.String, Unique: true}, {Name: c2, Type: schema.String, Unique: true},
			{Name: r1, Type: schema.Relation, To: "customers"}, {Name: r2, Type: schema.Relation, To: "customers"},
		},
	}.WithTimestamps(false))
	uq := func(name string) string { return `pq: duplicate key value violates unique constraint "` + name + `"` }
	fk := func(name string) string {
		return `ERROR: insert or update on table "t" violates foreign key constraint "` + name + `" (SQLSTATE 23503)`
	}
	legacy := entity.LegacyUniqueKeyName("t", c1)
	wantEq(t, legacy, entity.LegacyUniqueKeyName("t", c2), "legacy trim collision")
	wantConflictCols(t, ent, map[string][]string{
		uq(entity.UniqueKeyName("t", c1)): {c1}, uq(entity.UniqueKeyName("t", c2)): {c2},
		uq(legacy): nil, uq(legacy + "1"): nil, fk("t_" + strings.Repeat("r", 56) + "_fkey"): nil,
	})
}

func TestConflictColumnsByDriver(t *testing.T) {
	ent := entity.Define("inv", entity.EntityConfig{
		Name: "inv", Table: "inv",
		Fields:  []schema.Field{{Name: "email", Type: schema.String, Unique: true}, strField("number"), {Name: "customer_id", Type: schema.Relation, To: "customers"}},
		Indices: []entity.Index{{Name: "idx_inv_owner_number", Columns: []string{"user_id", "number"}, Unique: true}},
	}.WithTimestamps(false))
	wantConflictCols(t, ent, map[string][]string{
		"constraint failed: UNIQUE constraint failed: inv.user_id, inv.number (2067)":                                    {"user_id", "number"},
		"UNIQUE constraint failed: inv.email":                                                                            {"email"},
		`pq: duplicate key value violates unique constraint "inv_email_key"`:                                             {"email"},
		`ERROR: duplicate key value violates unique constraint "idx_inv_owner_number" (SQLSTATE 23505)`:                  {"user_id", "number"},
		`Error 1062 (23000): Duplicate entry 'u1-7' for key 'inv.idx_inv_owner_number'`:                                  {"user_id", "number"},
		`Error 1062: Duplicate entry 'a@b' for key 'email'`:                                                              {"email"},
		`ERROR: insert or update on table "inv" violates foreign key constraint "inv_customer_id_fkey" (SQLSTATE 23503)`: {"customer_id"},
		"Error 1452: Cannot add or update a child row: a foreign key constraint fails (`db`.`inv`, CONSTRAINT `inv_ibfk_1` FOREIGN KEY (`customer_id`) REFERENCES `customers` (`id`))": {"customer_id"},
		"FOREIGN KEY constraint failed":                                       nil,
		`pq: duplicate key value violates unique constraint "some_other_idx"`: nil,
	})
}

// --- Content-Type, control-named fields & Cache-Control ---

func assertRefusalBody(t *testing.T, rec *httptest.ResponseRecorder, status int, reason, text string) {
	t.Helper()
	wantStatus(t, rec, status)
	body := decodeJSON[struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}](t, rec)
	wantTrue(t, body.Reason == reason && body.Error == text, "error %q reason %q, want %q / %q", body.Error, body.Reason, text, reason)
}

func TestContentTypeRefusalsNameTheSharedReasons(t *testing.T) {
	ch, _ := statesWorld(t)
	assertRefusalBody(t, doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"a"}`, withHeader("Content-Type", "text/plain")),
		http.StatusUnsupportedMediaType, "json_media_type", "unsupported media type: expected application/json or a +json type")
	rec := httptest.NewRecorder()
	ch.Create()(rec, multipartCreate(t, "forged", map[string]string{"Sec-Fetch-Site": "cross-site"}))
	assertRefusalBody(t, rec, http.StatusForbidden, "cross_site", "cross-site request refused")
}

func controlNamedEntity(search []string) *entity.Entity {
	return entity.Define("transfers", entity.EntityConfig{Fields: []schema.Field{strField("direction"), strField("q"), strField("title")}, SearchFields: search})
}

func TestMountLogsControlNamedFields(t *testing.T) {
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }()
	RegisterCrudRoutes(router.New(), NewCrudHandler(controlNamedEntity(nil), nil), "/transfers")
	got := buf.String()
	wantTrue(t, strings.Contains(got, "transfers.direction shares its name with the direction list control") && strings.Contains(got, "?direction[eq]=") && !strings.Contains(got, "transfers.q ") && !strings.Contains(got, "title"), "log = %q", got)
	buf.Reset()
	RegisterCrudRoutes(router.New(), NewCrudHandler(controlNamedEntity([]string{"title"}), nil), "/transfers")
	wantTrue(t, strings.Contains(buf.String(), "transfers.q shares its name with the q list control"), "log = %q", buf.String())
}

func TestLLMMDNotesControlNamedField(t *testing.T) {
	md := EntityLLMMD(controlNamedEntity(nil))
	wantTrue(t, strings.Contains(md, "filter with `direction[eq]=`: a bare `direction=` is the list control") && !strings.Contains(md, "`q[eq]=`: a bare"), "llm.md:\n%s", md)
}

func TestListToolNotesControlNamedField(t *testing.T) {
	ps, _ := listToolSchema(controlNamedEntity(nil), nil)["properties"].(map[string]any)["direction[eq]"].(map[string]any)
	desc, _ := ps["description"].(string)
	wantTrue(t, strings.Contains(desc, "a bare direction is the list control"), "direction[eq] = %v", ps)
}

func TestEveryRecordRouteIsNoStore(t *testing.T) {
	ch, _ := newTestHandler(t, makeEntityConfig("notes", "notes", "user_id", []schema.Field{strField("user_id", true), strField("title")}),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT);`)
	for _, route := range []struct {
		name, method, body string
		h                  http.HandlerFunc
	}{
		{"list", http.MethodGet, "", ch.List()}, {"get", http.MethodGet, "", ch.Get()},
		{"create", http.MethodPost, `{"title":"x"}`, ch.Create()}, {"update", http.MethodPut, `{"title":"x"}`, ch.Update()}, {"delete", http.MethodDelete, "", ch.Delete()},
	} {
		for _, opts := range [][]reqOpt{{withPathID("a1")}, {withPathID("a1"), asUser("alice")}} {
			wantEq(t, doHTTP(t, route.h, route.method, "/notes/a1", route.body, opts...).Header().Get("Cache-Control"), "no-store", route.name)
		}
	}
}

// --- Core coerce, fieldcache, key, refusal, scan parity, route patterns & stream caps ---

func coerceHandler() *CrudHandler {
	return NewCrudHandler(entity.Define("things", entity.EntityConfig{Table: "things", Fields: []schema.Field{intField("count"), boolField("done")}}.WithTimestamps(false)), nil)
}

func TestCoerceBindsIntTextAndBoolSpelling(t *testing.T) {
	body := map[string]any{"count": "42", "done": "true"}
	mustNoErr(t, coerceHandler().coerceNumberColumnValues(body))
	wantTrue(t, body["count"] == int64(42) && body["done"] == true, "coerced = %#v", body)
}

func TestCoerceRefusesExponentIntPastExactRange(t *testing.T) {
	ve := wantValErr(t, coerceHandler().coerceNumberColumnValues(map[string]any{"count": json.Number("1e16")}))
	wantTrue(t, len(ve.Fields()["count"]) > 0 && ve.Fields()["count"][0].Reason == reasonBeyondPrecision, "ve = %v", ve)
}

func TestColumnValueLeavesWhatItCannotRead(t *testing.T) {
	ch := coerceHandler()
	for _, tc := range []struct {
		typ     schema.FieldType
		raw     any
		want    any
		refused i18n.Phrase
	}{
		{schema.Bool, "maybe", "maybe", i18n.Phrase{}}, {schema.Float, "abc", "abc", i18n.Phrase{}},
		{schema.Float, "1.5", 1.5, i18n.Phrase{}}, {schema.Float, true, true, i18n.Phrase{}},
		{schema.Float, json.Number("2.5"), 2.5, i18n.Phrase{}}, {schema.Float, json.Number("1e999"), json.Number("1e999"), schema.ReasonNotFinite},
		{schema.Timestamp, "soon", "soon", i18n.Phrase{}}, {schema.Timestamp, json.Number("7"), 7.0, i18n.Phrase{}},
		{schema.JSON, json.Number("7"), json.Number("7"), i18n.Phrase{}}, {schema.Int, "x", "x", i18n.Phrase{}},
		{schema.Int, 1.5, 1.5, i18n.Phrase{}}, {schema.Int, float32(3), int64(3), i18n.Phrase{}},
		{schema.Int, 1e300, 1e300, reasonBeyondPrecision}, {schema.Int, json.Number("1.5"), json.Number("1.5"), schema.ReasonNotInteger},
	} {
		want := coerced{refused: tc.refused}
		if tc.want != tc.raw {
			want = coerced{value: tc.want, converted: true}
		}
		wantEq(t, ch.columnValue(schema.Field{Name: "v", Type: tc.typ}, tc.raw), want, fmt.Sprintf("%v %#v", tc.typ, tc.raw))
	}
	for raw, want := range map[any]string{"": "", "12": "", "acme": schema.ReasonNotInteger.Code()} {
		got := intRelationValue(raw)
		wantTrue(t, got.refused.Code() == want && !got.converted, "relation %#v = %+v", raw, got)
	}
}

func TestCoerceBeforeHooksConvertsPastAnUnreadableValue(t *testing.T) {
	body := map[string]any{"count": json.Number("1.5"), "done": "true"}
	coerceHandler().coerceBeforeHooks(schema.Schema{}, body, false)
	wantTrue(t, body["count"] == json.Number("1.5") && body["done"] == true, "body = %#v", body)
}

func TestStoredTextWithTrailingValueReadsAsText(t *testing.T) {
	const stored = `{"a":1} {"b":2}`
	wantEq(t, decodeJSONColumn(stored), any(stored), "trailing JSON")
}

func TestCoerceWritesOnlyWhatItConverts(t *testing.T) {
	ch := NewCrudHandler(entity.Define("things", entity.EntityConfig{
		Table: "things", Fields: []schema.Field{strField("status"), intField("count"), boolField("done"), {Name: "ratio", Type: schema.Float}, {Name: "at", Type: schema.Timestamp}, {Name: "meta", Type: schema.JSON}},
	}.WithTimestamps(false)), nil)
	shared := map[string]any{"status": "paid", "count": int64(3), "done": true, "ratio": 1.5, "at": "2026-01-02T03:04:05Z", "meta": map[string]any{"a": []any{1}}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 2000 {
				ch.coerceBeforeHooks(schema.Schema{}, shared, true)
				for range shared {
				}
			}
		})
	}
	wg.Wait()
}

func TestSnapshotFieldsAreACopy(t *testing.T) {
	def := entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{strField("title")}}.WithTimestamps(false))
	h := NewCrudHandler(def, nil)
	at := slices.IndexFunc(def.GetFields(), func(f schema.Field) bool { return f.Name == "title" })
	def.GetFields()[at].Hidden = true
	wantTrue(t, !h.snapshotFields()[at].Hidden, "live mutation reached snapshot")
}

func TestVisibleFieldsSeesWireNameAndTypeChanges(t *testing.T) {
	def := entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{strField("title")}}.WithTimestamps(false))
	h := NewCrudHandler(def, nil)
	title := &def.GetFields()[slices.IndexFunc(def.GetFields(), func(f schema.Field) bool { return f.Name == "title" })]
	title.WireName = "label"
	h.VisibleFields()
	wantEq(t, h.WireKey("title"), "label", "WireKey after rename")
	title.Type = schema.JSON
	h.VisibleFields()
	wantTrue(t, h.isJSONColumn("title"), "title not JSON column")
}

func TestKeyTiebreakFollowsTheSort(t *testing.T) {
	ch := &CrudHandler{Entity: &entity.Entity{Config: entity.EntityConfig{PrimaryKey: []string{"code", "scope"}}}}
	var fields []string
	for _, s := range ch.withKeyTiebreak([]filter.ParsedSort{{Field: "status"}, {Field: "scope", Desc: true}}) {
		fields = append(fields, s.Field)
	}
	wantDeepEq(t, fields, []string{"status", "scope", "code"}, "sort columns")
}

func TestAfterRowSetsItsOwnID(t *testing.T) {
	ch := &CrudHandler{Entity: entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}}), Hooks: hook.NewHookRegistry()}
	var seen string
	ch.Hooks.RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error { seen, _ = AuditRecordIDFor(ctx, "posts"); return nil })
	parent := context.WithValue(context.Background(), auditRecordKey{}, auditRecord{entity: "posts", id: "parent"})
	mustNoErr(t, ch.afterRow(parent, hook.AfterCreate, map[string]any{"id": "child"}))
	wantEq(t, seen, "child", "audit record id")
}

func TestTenantMissingIsA400(t *testing.T) {
	f := crudRefusal(context.Background(), &tenantMissingError{})
	wantTrue(t, f.code == http.StatusBadRequest && f.reason == "tenant_required", "refusal = %d %q", f.code, f.reason)
}

func TestPooledAndBufferedScannersAgree(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE t (id INTEGER, name TEXT, done INTEGER, blob BLOB)`, `INSERT INTO t VALUES (1, 'a', 1, x'6869'), (2, NULL, 0, NULL)`)
	cols, keys, fields := []string{"id", "name", "done", "blob"}, []string{"id", "label", "isDone", "raw"}, []schema.Field{strField("name"), boolField("done")}
	rows1 := mustOK(conn.Query(`SELECT id, name, done, blob FROM t ORDER BY id`))(t)
	buffered := mustOK(scanRowsWithKeysForEntity(rows1, cols, keys, fields))(t)
	_ = rows1.Close()
	rows2 := mustOK(conn.Query(`SELECT id, name, done, blob FROM t ORDER BY id`))(t)
	pooled := append([]map[string]any(nil), *mustOK(scanRowsPooledWithKeysForEntity(rows2, cols, keys, fields))(t)...)
	_ = rows2.Close()
	wantDeepEq(t, buffered, pooled, "buffered vs pooled")
	wantDeepEq(t, buffered[0], map[string]any{"id": int64(1), "label": "a", "isDone": true, "raw": "hi"}, "row 0")
}

func TestCrudRoutePatternsMatchRegistration(t *testing.T) {
	allSystem := &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "mark_overdue", From: []string{"draft"}, To: "void", System: true}}}
	for _, tc := range []struct {
		name string
		opts CrudRouteOptions
	}{
		{"default", CrudRouteOptions{}}, {"no llm.md", CrudRouteOptions{NoLLMMD: true}},
		{"read only", CrudRouteOptions{ReadOnly: true}}, {"states", CrudRouteOptions{States: statesInvoiceStates()}},
		{"states, read only", CrudRouteOptions{ReadOnly: true, States: statesInvoiceStates()}},
		{"states, no llm.md", CrudRouteOptions{NoLLMMD: true, States: statesInvoiceStates()}},
		{"all-system states", CrudRouteOptions{States: allSystem}},
		{"composite key", CrudRouteOptions{Key: []string{"scope", "name"}}},
		{"composite key, states", CrudRouteOptions{Key: []string{"scope", "name"}, States: statesInvoiceStates()}},
		{"composite key named key", CrudRouteOptions{Key: []string{"scope", "key"}, States: statesInvoiceStates()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := []schema.Field{strField("title")}
			for _, c := range tc.opts.Key {
				fields = append(fields, strField(c, true))
			}
			ent := entity.Define("posts", entity.EntityConfig{Name: "posts", Table: "posts", Fields: fields, States: tc.opts.States, PrimaryKey: tc.opts.Key})
			r := router.New()
			RegisterCrudRoutes(r, NewCrudHandler(ent, nil), "/posts", tc.opts)
			var registered []string
			for _, rt := range r.Routes() {
				registered = append(registered, strings.ToUpper(rt.Method)+" "+rt.Pattern)
			}
			predicted := CrudRoutePatterns("/posts", tc.opts)
			sort.Strings(registered)
			sort.Strings(predicted)
			wantEq(t, strings.Join(registered, "\n"), strings.Join(predicted, "\n"), "route patterns")
		})
	}
}

func TestStreamCapDefault(t *testing.T) {
	_, perPage := parsePaginationValues(queryValues(t, httptest.NewRequest("GET", "/?stream=true&limit=1000", nil)), 0)
	wantTrue(t, perPage <= 100, "perPage=%d > 100", perPage)
}

func TestStreamCapWithOptIn(t *testing.T) {
	_, perPage := parsePaginationValues(queryValues(t, httptest.NewRequest("GET", "/?limit=500", nil)), 500)
	wantEq(t, perPage, 500, "perPage")
}

func TestStreamCapHonorsThreshold(t *testing.T) {
	_, perPage := parsePaginationValues(queryValues(t, httptest.NewRequest("GET", "/?limit=99999", nil)), 99999)
	wantTrue(t, perPage <= streamListThreshold, "perPage=%d > %d", perPage, streamListThreshold)
}

func TestStreamDefaultCapUnchanged(t *testing.T) {
	_, perPage := parsePaginationValues(queryValues(t, httptest.NewRequest("GET", "/?limit=50", nil)), 0)
	wantEq(t, perPage, 50, "perPage")
}

func TestVisibleFieldsReturnsCopy(t *testing.T) {
	ent := entity.Define("docs", entity.EntityConfig{Fields: []schema.Field{strField("title"), {Name: "internal_notes", Type: schema.String, Hidden: true}}}.WithTimestamps(false))
	ch := NewCrudHandler(ent, nil)
	ch.VisibleFields()[0] = "mutated"
	wantDeepEq(t, ch.VisibleFields(), []string{"id", "title"}, "VisibleFields immutable")
	ent.Config.Fields[1].Hidden = true
	wantDeepEq(t, ch.VisibleFields(), []string{"id"}, "VisibleFields after hide")
}

// --- Dialect cache & probe parity ---

type countingQueryer struct {
	db *sql.DB
	n  int
}

func (c *countingQueryer) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.n++
	return c.db.QueryRowContext(ctx, q, args...)
}

func TestDialectProbeRunsOncePerDatabase(t *testing.T) {
	conn := openTestDB(t)
	q := &countingQueryer{db: conn}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	wantTrue(t, !isPostgres(cancelled, conn, q), "cancelled probe")
	wantTrue(t, !isPostgres(context.Background(), conn, q) && q.n == 2, "probes = %d", q.n)
	for range 3 {
		wantTrue(t, !isPostgres(context.Background(), conn, q), "SQLite read as Postgres")
	}
	wantEq(t, q.n, 2, "cached probe count")
	isPostgres(context.Background(), nil, q)
	wantEq(t, q.n, 3, "unhandled probe count")
}

func TestDialectIsRememberedThroughATransaction(t *testing.T) {
	conn := mustOK(sql.Open("sqlite3", ":memory:"))(t)
	defer conn.Close()
	ch := &CrudHandler{DB: conn}
	wantEq(t, ch.dialectHandle(), conn, "dialectHandle")
	q := &countingQueryer{db: conn}
	probe := func(ctx context.Context, txCh *CrudHandler) error {
		_, isTx := txCh.DB.(*sql.Tx)
		wantTrue(t, isTx && txCh.dialectHandle() == conn && !isPostgres(ctx, txCh.dialectHandle(), q), "tx probe")
		return nil
	}
	for range 2 {
		mustNoErr(t, ch.inTx(context.Background(), probe))
	}
	tx := mustOK(conn.BeginTx(context.Background(), nil))(t)
	defer tx.Rollback()
	mustNoErr(t, ch.inTx(db.WithTx(context.Background(), tx), probe))
	wantEq(t, q.n, 1, "probe count")
	wantTrue(t, (&CrudHandler{DB: tx}).dialectHandle() == nil, "tx-bound handler")
}

func openClosedProbedDBs(t *testing.T, n int) []weak.Pointer[sql.DB] {
	t.Helper()
	dbs, keys := make([]*sql.DB, n), make([]weak.Pointer[sql.DB], n)
	for i := range dbs {
		conn := mustOK(sql.Open("sqlite3", ":memory:"))(t)
		isPostgres(context.Background(), conn, conn)
		_ = conn.Close()
		dbs[i], keys[i] = conn, weak.Make(conn)
	}
	for i, key := range keys {
		_, ok := knownDialect.Load(key)
		wantTrue(t, ok, "db %d not remembered", i)
	}
	runtime.KeepAlive(dbs)
	return keys
}

func countRememberedDialects(keys []weak.Pointer[sql.DB]) int {
	n := 0
	for _, key := range keys {
		if _, ok := knownDialect.Load(key); ok {
			n++
		}
	}
	return n
}

func TestDialectMemoDoesNotKeepADatabaseAlive(t *testing.T) {
	keys := openClosedProbedDBs(t, 20)
	for range 50 {
		runtime.GC()
		if countRememberedDialects(keys) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("%d of %d closed databases still remembered", countRememberedDialects(keys), len(keys))
}

func TestDialectProbesReadTheBannerAlike(t *testing.T) {
	for _, b := range []struct {
		banner string
		pg     bool
	}{
		{"PostgreSQL 16.2 on x86_64-pc-linux-gnu", true}, {"postgresql 15.1", true},
		{"EnterpriseDB 16.1 (PostgreSQL compatible)", true}, {"3.45.1", false}, {"MySQL 8.0.36", false},
	} {
		conn, mock, err := sqlmock.New()
		mustNoErr(t, err)
		for range 3 {
			mock.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(b.banner))
		}
		d := mustOK(migrate.DetectDialectStrictContext(context.Background(), conn))(t)
		pg, certain := probeDialect(context.Background(), conn)
		for site, got := range map[string]bool{
			"query.IsPostgres": query.IsPostgres(conn), "migrate.DetectDialectStrictContext": d == migrate.DialectPostgres, "crud.probeDialect": pg && certain,
		} {
			wantEq(t, got, b.pg, site+"("+b.banner+")")
		}
		conn.Close()
	}
}

// --- Elevation ---

func elevatedReq(r *http.Request) *http.Request {
	r = grantReq(r, "unrelated:thing")
	return r.WithContext(WithElevation(r.Context(), "docs"))
}

func TestElevationLiftsAccess(t *testing.T) {
	ch, conn := setupPermissionedHandler(t)
	mustExec(t, conn, `INSERT INTO docs (id, body) VALUES ('d1','one')`)
	for _, s := range []struct {
		method, id, body string
		h                http.HandlerFunc
		want             int
	}{
		{http.MethodGet, "", "", ch.List(), http.StatusOK}, {http.MethodGet, "d1", "", ch.Get(), http.StatusOK},
		{http.MethodPost, "", `{"body":"two"}`, ch.Create(), http.StatusCreated},
		{http.MethodPatch, "d1", `{"body":"uno"}`, ch.Update(), http.StatusOK},
		{http.MethodDelete, "d1", "", ch.Delete(), http.StatusNoContent},
	} {
		req := elevatedReq(buildTestRequest(t, s.method, "/api/docs", s.body, withHeader("Content-Type", "application/json"), withPathID(s.id)))
		rec := httptest.NewRecorder()
		s.h(rec, req)
		wantStatus(t, rec, s.want)
	}
	ctx := elevatedReq(httptest.NewRequest(http.MethodGet, "/", nil)).Context()
	wantTrue(t, ch.CanReadScoped(ctx) && ch.CanReadRecordScoped(ctx, "d1") && ch.CanCreateScoped(ctx) && ch.CanUpdateRecordScoped(ctx, "d1") && ch.CanDeleteRecordScoped(ctx, "d1"), "elevated gates")
}

func TestElevationNamesItsEntities(t *testing.T) {
	ch, conn := setupPermissionedHandler(t)
	mustExec(t, conn, `INSERT INTO docs (id, body) VALUES ('d1','one')`)
	base := grantReq(httptest.NewRequest(http.MethodGet, "/", nil), "unrelated:thing").Context()
	for name, ctx := range map[string]context.Context{
		"another entity": WithElevation(base, "posts"), "no entity": WithElevation(base), "stripped": WithoutElevation(WithElevation(base, "docs")),
	} {
		wantTrue(t, !ch.CanReadScoped(ctx) && !ch.CanReadRecordScoped(ctx, "d1") && !ch.CanCreateScoped(ctx) && !ch.CanDeleteRecordScoped(ctx, "d1"), "SECURITY: %s", name)
	}
	wantTrue(t, ch.CanReadScoped(WithElevation(base, "posts", "docs")), "elevation naming docs")
}

func TestElevationSkipsHooks(t *testing.T) {
	ch, conn := setupPermissionedHandler(t)
	mustExec(t, conn, `INSERT INTO docs (id, body) VALUES ('d1','one')`)
	ch.Hooks = hook.NewHookRegistry()
	lifted := map[string]bool{}
	for _, typ := range []hook.HookType{hook.BeforeUpdate, hook.AfterUpdate, hook.BeforeGet, hook.AfterGet} {
		name := fmt.Sprint(typ)
		ch.Hooks.RegisterHook(typ, func(ctx context.Context, data any) error {
			lifted[name] = lifted[name] || ch.CanReadScoped(ctx)
			if p, ok := data.(*hook.GetPayload); ok && p.Request != nil {
				lifted[name+" request"] = ch.CanReadScoped(p.Request.Context())
			}
			return nil
		})
	}
	for _, step := range []struct {
		r *http.Request
		h http.HandlerFunc
	}{
		{elevatedReq(buildTestRequest(t, http.MethodPatch, "/api/docs/d1", `{"body":"uno"}`, withPathID("d1"))), ch.Update()},
		{elevatedReq(buildTestRequest(t, http.MethodGet, "/api/docs/d1", nil, withPathID("d1"))), ch.Get()},
	} {
		rec := httptest.NewRecorder()
		step.h(rec, step.r)
		wantStatus(t, rec, http.StatusOK)
	}
	wantEq(t, len(lifted), 6, "hooks run")
	for name, ok := range lifted {
		wantTrue(t, !ok, "SECURITY: %s ran with elevation", name)
	}
}

func TestElevationKeepsDeciderDeny(t *testing.T) {
	ch, conn := setupPermissionedHandler(t)
	mustExec(t, conn, `INSERT INTO docs (id, body) VALUES ('d1','one')`)
	cd := &capturingDecider{ret: access.DecisionDeny}
	req := reqWithDecider(elevatedReq(buildTestRequest(t, http.MethodPatch, "/api/docs/d1", `{"body":"x"}`, withPathID("d1"))), cd.fn)
	rec := httptest.NewRecorder()
	ch.Update()(rec, req)
	wantStatus(t, rec, http.StatusForbidden)
	wantTrue(t, cd.cap == "docs:write" && cd.ref.ID == "d1" && !ch.CanReadScoped(req.Context()), "decider=%q %+v", cd.cap, cd.ref)
}

func TestElevationKeepsOwnerScope(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	ctx := WithElevation(ctxWithGrant(signedIn("alice"), "unrelated:thing"), "ctickets")
	rows := mustOK(ch.ListAll(ctx, ListOptions{}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["user_id"] == "alice", "elevated list = %v", rows)
	mustFail(ch.GetOne(ctx, "t-b", nil))(t)
}

func TestElevationKeepsMovePermission(t *testing.T) {
	ch, conn := statesPermittedWorld(t)
	seedStateInvoice(t, conn, "i1", "open", nil)
	ctx := WithElevation(ctxWithGrant(ctxWithUser("u1"), "unrelated:thing"), "invoices")
	_, err := ch.RunTransition(ctx, "i1", "pay")
	wantErrSub(t, err, "missing permission invoices:pay")
	status, _ := readStateInvoice(t, conn, "i1")
	wantEq(t, status, "open", "status after denied pay")
	mustOK(ch.RunTransition(ctx, "i1", "void"))(t)
	status, _ = readStateInvoice(t, conn, "i1")
	wantEq(t, status, "void", "status after void")
}

func TestElevationKeepsHeldScopes(t *testing.T) {
	ch, db := setupPermissionedHandler(t)
	mustExec(t, db, `INSERT INTO docs (id, body) VALUES ('d1','one')`)
	base := WithElevation(grantReq(httptest.NewRequest(http.MethodGet, "/", nil), "unrelated:thing").Context(), "docs")

	readOnly := access.WithHeldScopes(base, []string{"docs:read"})
	assertElevationScopeAccess(t, ch, readOnly, true, false)
	upd := httptest.NewRequest(http.MethodPatch, "/api/docs/d1", strings.NewReader(`{"body":"pwn"}`)).WithContext(readOnly)
	upd.Header.Set("Content-Type", "application/json")
	upd.SetPathValue("id", "d1")
	rec := httptest.NewRecorder()
	ch.Update()(rec, upd)
	wantStatus(t, rec, http.StatusForbidden)

	for _, scopes := range [][]string{{"other:read"}, {}} {
		assertElevationScopeAccess(t, ch, access.WithHeldScopes(base, scopes), false, false)
	}
	assertElevationScopeAccess(t, ch, access.WithHeldScopes(base, []string{"docs:*"}), true, true)

	ch.Entity.Config.Exposure.Access.Delete = ""
	if !ch.CanDeleteRecordScoped(base, "d1") {
		t.Fatal("unscoped elevated caller was refused blank-access delete")
	}
	if ch.CanDeleteRecordScoped(readOnly, "d1") {
		t.Fatal("SECURITY: WithElevation bypassed held scopes on blank-access write (permRefused)")
	}
	if !ch.CanDeleteRecordScoped(access.WithHeldScopes(base, []string{"docs:write"}), "d1") {
		t.Fatal("elevated caller holding docs:write was refused blank-access delete")
	}
}

func assertElevationScopeAccess(t *testing.T, ch *CrudHandler, ctx context.Context, wantRead, wantWrite bool) {
	t.Helper()
	if ch.CanReadScoped(ctx) != wantRead || ch.CanReadRecordScoped(ctx, "d1") != wantRead {
		t.Fatalf("read access = (%v, %v), want %v", ch.CanReadScoped(ctx), ch.CanReadRecordScoped(ctx, "d1"), wantRead)
	}
	if ch.CanCreateScoped(ctx) != wantWrite || ch.CanUpdateRecordScoped(ctx, "d1") != wantWrite || ch.CanDeleteRecordScoped(ctx, "d1") != wantWrite {
		t.Fatalf("write access = (%v, %v, %v), want %v", ch.CanCreateScoped(ctx), ch.CanUpdateRecordScoped(ctx, "d1"), ch.CanDeleteRecordScoped(ctx, "d1"), wantWrite)
	}
}

// --- Encode failure & error envelope ---

func TestHTTPListsAnswerEncodeFailure(t *testing.T) {
	for _, q := range []string{"", "?cursor=&limit=2"} {
		t.Run(q, func(t *testing.T) {
			ch, conn := setupHookableHandler(t)
			mustExec(t, conn, `INSERT INTO notes (id, owner, body) VALUES ('n1', 'alice', 'one')`)
			ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
				data.(*hook.ListPayload).Results[0]["body"] = math.NaN()
				return nil
			})
			rec := doHTTP(t, ch.List(), http.MethodGet, "/notes"+q, nil, asUser("alice"))
			wantStatus(t, rec, http.StatusInternalServerError)
			wantTrue(t, json.Valid(rec.Body.Bytes()) && !strings.Contains(rec.Body.String(), "NaN"), "body=%s", rec.Body.String())
		})
	}
}

func TestCRUDErrorIsTheHandlerEnvelope(t *testing.T) {
	handlertest.CheckEnvelope(t, func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase) {
		writeJSONError(w, r, status, reason)
	})
}

// --- Error wire keys ---

func wantErrorMapsHaveKey(t *testing.T, resp map[string]any, want, label string) {
	t.Helper()
	for _, key := range []string{"fields", "field_reasons"} {
		fields, ok := resp[key].(map[string]any)
		wantTrue(t, ok && fields[want] != nil, "%s %s=%v; want %s", label, key, fields, want)
	}
}

func TestWriteErrorsUseWireKeys(t *testing.T) {
	for _, tc := range []struct {
		name       string
		casing     JSONCase
		wire, want string
	}{
		{"camel", CaseCamel, "", "authorName"}, {"snake", CaseSnake, "", "author_name"}, {"override", CaseCamel, "author", "author"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, _ := camelHandler(t, entity.EntityConfig{Name: "authors", Table: "authors", Fields: []schema.Field{{Name: "author_name", WireName: tc.wire, Type: schema.String, Required: true}}},
				`CREATE TABLE authors (id TEXT PRIMARY KEY, author_name TEXT)`)
			ch = ch.WithJSONCase(tc.casing)
			wantErrorMapsHaveKey(t, decodeJSON[map[string]any](t, doHTTP(t, ch.Create(), http.MethodPost, "/authors", `{}`, asUser("user"))), tc.want, "single")
			batch := decodeJSON[map[string]any](t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/authors", `{"items":[{}]}`, asUser("user")))
			wantErrorMapsHaveKey(t, batch["results"].([]any)[0].(map[string]any), tc.want, "batch")
		})
	}
}

func TestStateErrorsUseWireKeys(t *testing.T) {
	ch, _ := statesWorld(t)
	ch.WithJSONCase(CaseCamel)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1","paidOn":"2026-01-01"}`)
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	wantErrorMapsHaveKey(t, decodeStateBody(t, rec), "paidOn", "state")
}

func buildCascadeErrorWorld(t *testing.T, casing JSONCase) *CrudHandler {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT)`, `CREATE TABLE authors (id TEXT PRIMARY KEY, post_id TEXT, display_name TEXT)`,
		`CREATE TABLE profiles (id TEXT PRIMARY KEY, author_id TEXT, display_name TEXT)`, `INSERT INTO posts (id) VALUES ('p1')`)
	profiles := cascadeEntity("profiles", []schema.Field{strField("author_id"), {Name: "display_name", WireName: "nickname", Type: schema.String, Required: true}})
	authors := cascadeEntity("authors", []schema.Field{strField("post_id"), {Name: "display_name", WireName: "display", Type: schema.String, Required: true}},
		entity.HasMany("author_profiles", "profiles", "author_id").WithCascadeWrite(true))
	posts := cascadeEntity("posts", []schema.Field{strField("author_id")},
		entity.BelongsTo("lead_author", "authors", "author_id").WithCascadeWrite(true),
		entity.HasMany("guest_authors", "authors", "post_id").WithCascadeWrite(true))
	return cascadeHandler(conn, casing, posts, authors, profiles)
}

func assertCascadeErrorFields(t *testing.T, resp map[string]json.RawMessage, want string) {
	t.Helper()
	for _, key := range []string{"fields", "field_reasons"} {
		var fields map[string]json.RawMessage
		mustNoErr(t, json.Unmarshal(resp[key], &fields))
		wantTrue(t, len(fields) == 1 && fields[want] != nil, "%s = %s; want only %q", key, resp[key], want)
	}
}

func TestCascadeErrorsUseEachTargetsWireKeys(t *testing.T) {
	single := func(t *testing.T, rec *httptest.ResponseRecorder) map[string]json.RawMessage {
		wantStatus(t, rec, http.StatusBadRequest)
		return decodeJSON[map[string]json.RawMessage](t, rec)
	}
	batch := func(t *testing.T, rec *httptest.ResponseRecorder) map[string]json.RawMessage {
		var results []map[string]json.RawMessage
		mustNoErr(t, json.Unmarshal(decodeJSON[map[string]json.RawMessage](t, rec)["results"], &results))
		wantEq(t, len(results), 1, "batch results len")
		return results[0]
	}
	surfaces := []struct {
		name, method string
		handle       func(*CrudHandler) http.HandlerFunc
		payload      func(map[string]any) any
		extract      func(*testing.T, *httptest.ResponseRecorder) map[string]json.RawMessage
	}{
		{"create", http.MethodPost, (*CrudHandler).Create, func(b map[string]any) any { return b }, single},
		{"update", http.MethodPatch, (*CrudHandler).Update, func(b map[string]any) any { return b }, single},
		{"batch_create", http.MethodPost, (*CrudHandler).BatchCreate, func(b map[string]any) any { return map[string]any{"items": []any{maps.Clone(b)}} }, batch},
		{"batch_update", http.MethodPatch, (*CrudHandler).BatchUpdate, func(b map[string]any) any {
			item := maps.Clone(b)
			item["id"] = "p1"
			return map[string]any{"items": []any{item}}
		}, batch},
	}
	for _, casing := range []JSONCase{CaseCamel, CaseSnake} {
		t.Run(string(casing), func(t *testing.T) {
			ch := buildCascadeErrorWorld(t, casing)
			la, ga, ap := ch.WireKey("lead_author"), ch.WireKey("guest_authors"), ch.WireKey("author_profiles")
			cases := map[string]struct {
				body map[string]any
				want string
			}{
				"to_one":     {map[string]any{la: map[string]any{}}, la + ".display"},
				"to_many":    {map[string]any{ga: []any{map[string]any{}}}, ga + ".0.display"},
				"grandchild": {map[string]any{la: map[string]any{"display": "Author", ap: []any{map[string]any{}}}}, la + "." + ap + ".0.nickname"},
			}
			for name, tc := range cases {
				for _, s := range surfaces {
					t.Run(name+"/"+s.name, func(t *testing.T) {
						rec := doHTTP(t, s.handle(ch), s.method, "/posts/p1", s.payload(tc.body), withPathID("p1"))
						assertCascadeErrorFields(t, s.extract(t, rec), tc.want)
					})
				}
			}
		})
	}
}

// --- FK conflict ---

func fkHandlers(t *testing.T) (parents, children *CrudHandler, conn *sql.DB) {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "fk_parents", Table: "fk_parents", Fields: []schema.Field{strField("name")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "fk_children", Table: "fk_children", Fields: []schema.Field{strField("parent_id")}}.WithTimestamps(false),
	}, `PRAGMA foreign_keys = ON`, `CREATE TABLE fk_parents (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE fk_children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES fk_parents(id))`)
	wantEq(t, queryOne[int](t, conn, `PRAGMA foreign_keys`), 1, "PRAGMA foreign_keys")
	return hs["fk_parents"], hs["fk_children"], conn
}

func TestForeignKeyViolation_Returns409(t *testing.T) {
	parents, children, conn := fkHandlers(t)
	rec := doHTTP(t, children.Create(), http.MethodPost, "/fk_children", `{"parent_id":"missing"}`, asUser("u1"))
	wantStatus(t, rec, http.StatusConflict)
	wantTrue(t, !strings.Contains(rec.Body.String(), "FOREIGN") && !strings.Contains(rec.Body.String(), "fk_"), "leaked: %s", rec.Body.String())

	mustExec(t, conn, `INSERT INTO fk_parents (id, name) VALUES ('p1', 'x')`)
	mustExec(t, conn, `INSERT INTO fk_children (id, parent_id) VALUES ('c1', 'p1')`)
	rec = doHTTP(t, parents.Delete(), http.MethodDelete, "/fk_parents/p1", nil, asUser("u1"), withPathID("p1"))
	wantStatus(t, rec, http.StatusConflict)
	wantTrue(t, !strings.Contains(rec.Body.String(), "FOREIGN"), "leaked: %s", rec.Body.String())
}

func TestIsForeignKeyViolation(t *testing.T) {
	for _, msg := range []string{
		"constraint failed: FOREIGN KEY constraint failed (787)",
		`ERROR: update or delete on table "a" violates foreign key constraint "b" on table "c" (SQLSTATE 23503)`,
		`pq: insert or update on table "c" violates foreign key constraint "b"`,
		"Error 1451: Cannot delete or update a parent row",
		"Error 1452: Cannot add or update a child row",
	} {
		wantTrue(t, isForeignKeyViolation(&covStrErr{msg}), "should detect FK in %q", msg)
	}
	wantTrue(t, !isForeignKeyViolation(nil) && !isForeignKeyViolation(&covStrErr{"some other error"}), "misclassified")
}

// --- Form numbers & blank form values ---

func priceList(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, makeEntityConfig("price_list", "price_list", "", []schema.Field{
		{Name: "price", Type: schema.Float, Required: true},
	}), `CREATE TABLE price_list (id TEXT PRIMARY KEY, price REAL)`)
}

func TestFloatTakesNumericText(t *testing.T) {
	ch, conn := priceList(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/price_list", `{"price":"42.5"}`, asUser("alice")), http.StatusCreated)
	var price float64
	var typ string
	mustNoErr(t, conn.QueryRow("SELECT price, typeof(price) FROM price_list").Scan(&price, &typ))
	wantTrue(t, price == 42.5 && typ == "real", "stored %v as %s", price, typ)
}

func TestNumberTextRefusesOddSpellings(t *testing.T) {
	for _, v := range []string{"NaN", "Inf", "-Infinity", "0x1p4", "0x10", "1_000", "1e999", "4 2", "abc"} {
		ch, _ := priceList(t)
		wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/price_list", `{"price":"`+v+`"}`, asUser("alice")), http.StatusBadRequest)
		body, ct := multipartBody(t, "price", v)
		wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/price_list", body, asUser("alice"), withHeader("Content-Type", ct)), http.StatusBadRequest)
	}
}

func TestExactIntegerSpellingsAcrossWireTypes(t *testing.T) {
	for _, tc := range []struct {
		in       any
		text     string
		textOK   bool
		n        int64
		coerceOK bool
	}{
		{"42", "42", true, 42, true},
		{"4.2", "", false, 0, false},
		{json.Number("-7"), "-7", true, -7, true},
		{json.Number("1.5"), "", false, 0, false},
		{float64(3), "3", true, 3, true},
		{3.5, "", false, 0, false},
		{math.NaN(), "", false, 0, false},
		{math.Inf(1), "", false, 0, false},
		{float64(1 << 53), "", false, 1 << 53, true},
		{int64(9), "9", true, 9, true},
		{8, "8", true, 8, true},
		{int32(6), "", false, 6, true},
		{uint(4), "", false, 4, true},
		{uint64(5), "", false, 5, true},
		{uint64(math.MaxUint64), "", false, 0, false},
		{true, "", false, 0, false},
	} {
		text, ok := relationIntText(tc.in)
		if ok != tc.textOK || (ok && text != tc.text) {
			t.Errorf("relationIntText(%#v) = %q, %v; want %q, %v", tc.in, text, ok, tc.text, tc.textOK)
		}
		if n, ok := coerceInt64(tc.in); ok != tc.coerceOK || n != tc.n {
			t.Errorf("coerceInt64(%#v) = %d, %v; want %d, %v", tc.in, n, ok, tc.n, tc.coerceOK)
		}
	}
	for in, want := range map[json.Number][2]bool{"1": {true, true}, "0": {false, true}, "1.0": {true, true}, "2": {false, false}, "0.5": {false, false}} {
		if v, ok := boolSpelling(in); v != want[0] || ok != want[1] {
			t.Errorf("boolSpelling(%s) = %v, %v; want %v", in, v, ok, want)
		}
	}
}

func checkBlankFormCommon(t *testing.T, body map[string]any, mode string) {
	t.Helper()
	for _, k := range []string{"photo", "doc"} {
		_, ok := body[k]
		wantTrue(t, !ok, "%s: blank %s kept", mode, k)
	}
	v, ok := body["due"]
	wantTrue(t, ok && v == nil, "%s: blank required date = %#v (%v)", mode, v, ok)
	for _, k := range []string{"title", "notes"} {
		v, ok := body[k]
		wantTrue(t, ok && v == "", "%s: empty text %s = %#v (%v)", mode, k, v, ok)
	}
	wantEq(t, body["price"], any("9.5"), mode+" price")
}

func TestBlankFormValuesDropOrNil(t *testing.T) {
	s := schema.Schema{Fields: []schema.Field{
		intField("count"), {Name: "due", Type: schema.Date, Required: true},
		strField("title"), {Name: "notes", Type: schema.Text}, {Name: "price", Type: schema.Float},
		{Name: "photo", Type: schema.Image}, {Name: "doc", Type: schema.File},
	}}
	mk := func() map[string]any {
		return map[string]any{"count": "", "due": "", "title": "", "notes": "", "price": "9.5", "photo": "", "doc": ""}
	}
	createBody := mk()
	dropEmptyFormValues(s, createBody, false)
	_, ok := createBody["count"]
	wantTrue(t, !ok, "create kept blank optional int")
	checkBlankFormCommon(t, createBody, "create")

	updateBody := mk()
	dropEmptyFormValues(s, updateBody, true)
	v, ok := updateBody["count"]
	wantTrue(t, ok && v == nil, "update blank optional int = %#v (%v)", v, ok)
	checkBlankFormCommon(t, updateBody, "update")
}

func TestBlankUpdateClearsOptional(t *testing.T) {
	ch, _ := roundTripHandler(t)
	checkBlankUpdateClears(t, ch)
}

func TestPGBlankUpdateClearsOptional(t *testing.T) {
	ch, _ := pgCrudSetup(t, roundTripFields(), pgThingsDDL)
	checkBlankUpdateClears(t, ch)
}

func checkBlankUpdateClears(t *testing.T, ch *CrudHandler) {
	t.Helper()
	w := rtCreate(t, ch, `{"amount":5,"occurred_at":"2026-10-27T10:00:00Z","day":"2026-10-27"}`)
	wantStatus(t, w, http.StatusCreated)
	id := fmt.Sprint(decodeSingleResponse(t, w.Body.Bytes())["id"])
	wantStatus(t, rtUpdate(t, ch, id, `{"amount":"","occurred_at":"","day":""}`), http.StatusOK)
	got := rtGet(t, ch, id)
	for _, k := range []string{"amount", "occurred_at", "day"} {
		wantTrue(t, got[k] == nil, "%s = %#v, want nil", k, got[k])
	}
}

func TestBlankUpdateKeepsImage(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("things", "things", "", []schema.Field{
		{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
		{Name: "photo", Type: schema.Image}, intField("amount"),
	}), `CREATE TABLE things (id INTEGER PRIMARY KEY AUTOINCREMENT, photo TEXT, amount INTEGER)`)
	mustExec(t, conn, `INSERT INTO things (id, photo, amount) VALUES (1, '/uploads/a.png', 1)`)
	wantStatus(t, rtUpdate(t, ch, "1", `{"photo":"","amount":2}`), http.StatusOK)
	wantEq(t, rtGet(t, ch, "1")["photo"], any("/uploads/a.png"), "photo")
}

func blankTextFields() entity.EntityConfig {
	three := 3.0
	return makeEntityConfig("things", "things", "", []schema.Field{
		{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
		{Name: "email", Type: schema.String, Pattern: `^[^@]+@[^@]+$`},
		{Name: "code", Type: schema.Text, Min: &three, Default: "none"},
		{Name: "title", Type: schema.String, Required: true, Pattern: `^[a-z]+$`},
		{Name: "note", Type: schema.String, Pattern: `^[a-z]*$`},
	}, func(c *entity.EntityConfig) { c.Exposure = &entity.ExposureConfig{Public: true} })
}

func checkBlankOptionalText(t *testing.T, ch *CrudHandler) {
	t.Helper()
	w := rtCreate(t, ch, `{"email":"","code":"","title":"a","note":""}`)
	wantStatus(t, w, http.StatusCreated)
	id := fmt.Sprint(decodeSingleResponse(t, w.Body.Bytes())["id"])
	got := rtGet(t, ch, id)
	wantTrue(t, got["email"] == nil && got["code"] == "none" && got["note"] == "", "created = %#v", got)
	wantStatus(t, rtUpdate(t, ch, id, `{"email":"a@b","code":"abc"}`), http.StatusOK)
	wantStatus(t, rtUpdate(t, ch, id, `{"email":"","code":""}`), http.StatusOK)
	got = rtGet(t, ch, id)
	wantTrue(t, got["email"] == nil && got["code"] == nil, "after blank update = %#v", got)
	for _, body := range []string{`{"title":""}`, `{"email":" "}`, `{"code":"ab"}`} {
		code := rtUpdate(t, ch, id, body).Code
		wantTrue(t, code == http.StatusBadRequest || code == http.StatusUnprocessableEntity, "update %s = %d", body, code)
	}
}

func TestBlankOptionalTextIsNotJudgedByItsRules(t *testing.T) {
	ch, _ := newTestHandler(t, blankTextFields(), `CREATE TABLE things (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT, code TEXT, title TEXT, note TEXT)`)
	checkBlankOptionalText(t, ch)
}

func TestPGBlankOptionalTextIsNotJudgedByItsRules(t *testing.T) {
	ch, _ := pgCrudSetup(t, blankTextFields(), `CREATE TABLE things (id SERIAL PRIMARY KEY, email TEXT, code TEXT, title TEXT, note TEXT)`)
	checkBlankOptionalText(t, ch)
}

// --- JSON decode phrases ---

var goInternals = regexp.MustCompile(`interface \{\}|map\[|struct|\b[A-Z][A-Za-z0-9_]*\.[a-z]|Go value|Go struct|of type|json: |cannot unmarshal|invalid character|batchDeleteRequest|batchCreateRequest`)

func TestJSONDecodeErrorsArePhrasedOverHTTP(t *testing.T) {
	ch := phraseItemsHandler(t, CaseSnake)
	for _, tc := range []struct {
		name, method, path, body string
		serve                    http.HandlerFunc
		want, reason             string
	}{
		{"batch delete wrong id type", http.MethodDelete, "/items/_batch", `{"ids":[1]}`, ch.BatchDelete(),
			"invalid JSON: ids[0]: expected a string, got a number", "invalid_json"},
		{"batch delete syntax error", http.MethodDelete, "/items/_batch", `{"ids": [1,}`, ch.BatchDelete(),
			"invalid JSON: syntax error at byte 12", "invalid_json"},
		{"batch delete cut off", http.MethodDelete, "/items/_batch", `{"ids":[`, ch.BatchDelete(),
			"invalid JSON: the body ends before the JSON value is complete", "invalid_json"},
		{"batch create item not an object", http.MethodPost, "/items/_batch", `{"items":[5]}`, ch.BatchCreate(),
			"invalid JSON: items[0]: expected an object, got a number", "invalid_json"},
		{"create with an array body", http.MethodPost, "/items", `[1]`, ch.Create(),
			"invalid JSON: expected an object, got an array", "invalid_json"},
		{"create syntax error", http.MethodPost, "/items", `{"title": tru}`, ch.Create(),
			"invalid JSON: syntax error at byte 14", "invalid_json"},
		{"create empty body", http.MethodPost, "/items", ``, ch.Create(),
			"invalid JSON: the body is empty", "invalid_json"},
		{"create trailing value", http.MethodPost, "/items", `{"title":"a"} {}`, ch.Create(),
			"invalid JSON: unexpected data after the JSON value", "invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doHTTP(t, tc.serve, tc.method, tc.path, tc.body, withHeader("Content-Type", "application/json"))
			assertRefusalBody(t, rec, http.StatusBadRequest, tc.reason, tc.want)
			wantEq(t, goInternals.FindString(rec.Body.String()), "", "goInternals leak")
		})
	}
}

func TestCreateWrongTypedFieldNamesNoGoType(t *testing.T) {
	ch := phraseItemsHandler(t, CaseSnake)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"title":{"x":[1]}}`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantEq(t, goInternals.FindString(rec.Body.String()), "", "goInternals leak")
	wantTrue(t, strings.Contains(rec.Body.String(), `"title"`), "missing field name: %s", rec.Body.String())
}

// --- JSON fields ---

func jsonFieldHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, _ := camelHandler(t, entity.EntityConfig{
		Name: "policies", Table: "policies",
		Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true},
			strField("name", true), {Name: "features", Type: schema.JSON},
		},
	}, `CREATE TABLE policies (id TEXT PRIMARY KEY, name TEXT, features TEXT)`)
	return ch
}

func createPolicy(t *testing.T, ch *CrudHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doHTTP(t, ch.Create(), http.MethodPost, "/policies", body, asUser("u1"))
}

func dataField(t *testing.T, raw, key string) any {
	t.Helper()
	return decodeBodyJSON[struct {
		Data map[string]any `json:"data"`
	}](t, raw).Data[key]
}

func TestCreateWritesJSONObject(t *testing.T) {
	ch := jsonFieldHandler(t)
	wantStatus(t, createPolicy(t, ch, `{"name":"pro","features":{"seats":5,"beta":true}}`), http.StatusCreated)
	wantEq(t, decodeBodyJSON[map[string]any](t, queryOne[string](t, ch.Entity.DB, `SELECT features FROM policies`))["beta"], any(true), "stored JSON beta")
}

func TestCreateWritesJSONArray(t *testing.T) {
	wantStatus(t, createPolicy(t, jsonFieldHandler(t), `{"name":"metered","features":[{"meter":"calls","cap":100}]}`), http.StatusCreated)
}

func TestJSONFieldRoundTrips(t *testing.T) {
	rec := createPolicy(t, jsonFieldHandler(t), `{"name":"pro","features":{"seats":5,"beta":true}}`)
	wantStatus(t, rec, http.StatusCreated)
	obj, ok := dataField(t, rec.Body.String(), "features").(map[string]any)
	wantTrue(t, ok && obj["beta"] == true && obj["seats"] == float64(5), "round trip = %#v", obj)
}

func TestUpdateWritesJSONObject(t *testing.T) {
	ch := jsonFieldHandler(t)
	rec := createPolicy(t, ch, `{"name":"pro"}`)
	wantStatus(t, rec, http.StatusCreated)
	id, _ := dataField(t, rec.Body.String(), "id").(string)
	wantTrue(t, id != "", "missing id")
	urec := doHTTP(t, ch.Update(), http.MethodPut, "/policies/"+id, `{"features":{"seats":9}}`, asUser("u1"), withPathID(id))
	wantStatus(t, urec, http.StatusOK)
	obj, ok := dataField(t, urec.Body.String(), "features").(map[string]any)
	wantTrue(t, ok && obj["seats"] == float64(9), "update features = %s", urec.Body.String())
}

func TestJSONAbsentIsNullEmptyIsObject(t *testing.T) {
	ch := jsonFieldHandler(t)
	absent := createPolicy(t, ch, `{"name":"a"}`)
	wantStatus(t, absent, http.StatusCreated)
	wantTrue(t, dataField(t, absent.Body.String(), "features") == nil, "absent features want nil")
	empty := createPolicy(t, ch, `{"name":"b","features":{}}`)
	wantStatus(t, empty, http.StatusCreated)
	obj, ok := dataField(t, empty.Body.String(), "features").(map[string]any)
	wantTrue(t, ok && len(obj) == 0, "empty features = %#v", obj)
}

func TestJSONStringInputStaysJSONText(t *testing.T) {
	rec := createPolicy(t, jsonFieldHandler(t), `{"name":"legacy","features":"{\"seats\":3}"}`)
	wantStatus(t, rec, http.StatusCreated)
	obj, ok := dataField(t, rec.Body.String(), "features").(map[string]any)
	wantTrue(t, ok && obj["seats"] == float64(3), "stringified JSON = %s", rec.Body.String())
}

func TestJSONFieldDecodedThroughInclude(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "jcomments", Table: "jcomments", Fields: []schema.Field{strField("post_id"), {Name: "meta", Type: schema.JSON}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "jposts", Table: "jposts", Fields: []schema.Field{strField("title")},
			Relations: []entity.Relation{entity.HasMany("comments", "jcomments", "post_id")}}.WithTimestamps(false),
	}, `CREATE TABLE jposts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE jcomments (id TEXT PRIMARY KEY, post_id TEXT, meta TEXT)`)
	seedRows(t, conn, "jposts", []map[string]any{{"id": "p1", "title": "post"}})
	seedRows(t, conn, "jcomments", []map[string]any{{"id": "c1", "post_id": "p1", "meta": `{"votes":3}`}})
	rec := doHTTP(t, hs["jposts"].WithJSONCase(CaseCamel).List(), http.MethodGet, "/jposts?include=comments", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	comments, _ := decodeListResponse(t, rec.Body.String()).Data[0]["comments"].([]any)
	wantEq(t, len(comments), 1, "included comments")
	meta, ok := comments[0].(map[string]any)["meta"].(map[string]any)
	wantTrue(t, ok && meta["votes"] == float64(3), "included meta = %+v", comments[0])
}

func TestJSONNonJSONTextReadsAsString(t *testing.T) {
	ch := jsonFieldHandler(t)
	seedRows(t, ch.Entity.DB, "policies", []map[string]any{{"id": "p1", "name": "legacy", "features": "not json at all"}})
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/policies/p1", nil, asUser("u1"), withPathID("p1"))
	wantStatus(t, rec, http.StatusOK)
	wantEq(t, dataField(t, rec.Body.String(), "features"), any("not json at all"), "non-JSON text")
}

func TestJSONCodecEdgeInputs(t *testing.T) {
	for _, in := range []any{nil, "", []byte{}, 42, "raw text"} {
		wantDeepEq(t, decodeJSONColumn(in), in, fmt.Sprintf("decode(%#v)", in))
	}
	obj, ok := decodeJSONColumn([]byte(`{"a":1}`)).(map[string]any)
	wantTrue(t, ok && obj["a"] == float64(1), "[]byte JSON")
	c := make(chan int)
	wantEq(t, marshalJSONColumn(c), any(c), "unmarshalable passthrough")
}

func TestJSONDecodeNoOpsOnEmptyInput(t *testing.T) {
	ch := jsonFieldHandler(t)
	ch.decodeReadFields(nil)
	ch.decodeReadRows(nil)
	ch.decodeReadRows([]map[string]any{})
	wantEq(t, ch.ensureFieldCache(), ch.ensureFieldCache(), "cache reuse")
	plain := entity.Define("plain", entity.EntityConfig{Name: "plain", Table: "plain", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	plain.SetDB(ch.Entity.DB)
	row := map[string]any{"name": `{"not":"decoded"}`}
	NewCrudHandler(plain, ch.Entity.DB).decodeReadRows([]map[string]any{row})
	wantEq(t, row["name"], any(`{"not":"decoded"}`), "non-JSON untouched")
}

func TestListDecodesJSONField(t *testing.T) {
	ch := jsonFieldHandler(t)
	wantStatus(t, createPolicy(t, ch, `{"name":"pro","features":{"seats":5}}`), http.StatusCreated)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/policies", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	resp := decodeListResponse(t, rec.Body.String())
	wantEq(t, len(resp.Data), 1, "list len")
	obj, ok := resp.Data[0]["features"].(map[string]any)
	wantTrue(t, ok && obj["seats"] == float64(5), "list features = %+v", resp.Data[0])
}

func TestLiteralHandlerDecodesJSONField(t *testing.T) {
	ch := jsonFieldHandler(t)
	seedRows(t, ch.Entity.DB, "policies", []map[string]any{{"id": "p1", "name": "seeded", "features": `{"seats":7}`}})
	bare := &CrudHandler{Entity: ch.Entity, DB: ch.Entity.DB, PrimaryKey: []string{"id"}, JSONCase: CaseCamel}
	row := mustOK(bare.GetOne(signedIn("u1"), "p1", nil))(t)
	obj, ok := row["features"].(map[string]any)
	wantTrue(t, ok && obj["seats"] == float64(7), "literal handler features = %#v", row["features"])
}

func TestStreamListDecodesJSONField(t *testing.T) {
	ch := jsonFieldHandler(t)
	wantStatus(t, createPolicy(t, ch, `{"name":"pro","features":{"seats":5}}`), http.StatusCreated)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/policies?stream=true", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	wantTrue(t, !strings.Contains(body, `"features":"{`) && strings.Contains(body, `"features":{"seats":5}`), "stream body = %s", body)
}

// --- Primary key, collation, virtual table & audit record id ---

func TestKeyColsDefaultToEntityKey(t *testing.T) {
	ch := &CrudHandler{Entity: &entity.Entity{Config: entity.EntityConfig{PrimaryKey: []string{"code"}}}}
	cond, _ := ch.keyCond([]any{"x"})
	wantEq(t, cond, "code = $1", "keyCond")
	wantEq(t, mustOK(ch.keyColumn())(t), "code", "keyColumn")
}

func TestAuditRecordIDForGuards(t *testing.T) {
	ctx := context.WithValue(context.Background(), auditRecordKey{}, auditRecord{entity: "posts", id: "7"})
	id, ok := AuditRecordIDFor(ctx, "posts")
	wantTrue(t, ok && id == "7", "matching = %q %v", id, ok)
	id, ok = AuditRecordIDFor(ctx, "users")
	wantTrue(t, !ok && id == "", "other = %q %v", id, ok)
	empty := context.WithValue(context.Background(), auditRecordKey{}, auditRecord{entity: "posts"})
	id, ok = AuditRecordIDFor(empty, "posts")
	wantTrue(t, !ok && id == "", "empty = %q %v", id, ok)
}

func TestKeyCondNamesEachColumn(t *testing.T) {
	cond, args := (&CrudHandler{PrimaryKey: []string{"code"}}).keyCond([]any{"x"})
	wantTrue(t, cond == "code = $1" && slices.Equal(args, []any{"x"}), "keyCond = %q %v", cond, args)
}

func TestKeyCondMismatchMatchesNothing(t *testing.T) {
	ch := &CrudHandler{PrimaryKey: []string{"code"}}
	for _, vals := range [][]any{nil, {"a", "b"}} {
		cond, args := ch.keyCond(vals)
		wantTrue(t, cond == "1 = 0" && args == nil, "keyCond(%v) = %q %v", vals, cond, args)
	}
}

func TestKeylessTableNamesNoRow(t *testing.T) {
	ch := &CrudHandler{Entity: &entity.Entity{Config: entity.EntityConfig{
		PrimaryKey: []string{}, Fields: []schema.Field{strField("id")},
	}}}
	_, ok := ch.rowKeyVals(map[string]any{"id": "x"})
	wantTrue(t, !ok, "rowKeyVals on keyless table")
	cond, args := ch.keyCond(nil)
	wantTrue(t, cond == "1 = 0" && args == nil, "keyCond keyless")
	cond, args = ch.keyWhere("x")
	wantTrue(t, cond == "1 = 0" && args == nil, "keyWhere keyless")
}

func TestRowKeyValsReadsWireOrColumn(t *testing.T) {
	ch := &CrudHandler{PrimaryKey: []string{"user_code"}, JSONCase: CaseCamel}
	for _, row := range []map[string]any{{"userCode": "u1"}, {"user_code": "u1"}} {
		vals, ok := ch.rowKeyVals(row)
		wantTrue(t, ok && slices.Equal(vals, []any{"u1"}), "rowKeyVals(%v) = %v %v", row, vals, ok)
	}
	_, ok := ch.rowKeyVals(map[string]any{"userCode": nil})
	wantTrue(t, !ok, "nil key value must not name a row")
}

func TestKeyPayloadUsesWireKey(t *testing.T) {
	got := (&CrudHandler{PrimaryKey: []string{"user_code"}, JSONCase: CaseCamel}).keyPayload("u1")
	wantTrue(t, len(got) == 1 && got["userCode"] == "u1", "keyPayload = %v", got)
}

func unmanagedKeyHandler(t *testing.T, name, table string, pk []string, fields []schema.Field, scope *entity.ScopeConfig, ddl, seed string) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t, ddl, seed)
	ent := entity.Define(name, entity.EntityConfig{
		Table: table, Fields: fields, PrimaryKey: pk, Unmanaged: true, Scope: scope,
	}.WithTimestamps(false))
	ent.SetDB(conn)
	return NewCrudHandler(ent, conn), conn
}

func TestMediaCheckReadsOwnID(t *testing.T) {
	ch, _ := unmanagedKeyHandler(t, "doc", "docs", []string{"code", "scope"},
		[]schema.Field{strField("code", true), strField("scope", true), {Name: "doc", Type: schema.File}}, nil,
		`CREATE TABLE docs (code TEXT COLLATE NOCASE, scope TEXT, doc TEXT, PRIMARY KEY (code, scope))`,
		`INSERT INTO docs (code, scope, doc) VALUES ('abc', 's', 'media/a.pdf')`)
	mustOK(ch.UpdateOne(t.Context(), "abc/s", map[string]any{"doc": "media/a.pdf"}))(t)
	_, absent := ch.UpdateOne(t.Context(), "zzz/s", map[string]any{"doc": "media/a.pdf"})
	_, alias := ch.UpdateOne(t.Context(), "ABC/s", map[string]any{"doc": "media/a.pdf"})
	wantTrue(t, absent != nil && alias != nil && absent.Error() == alias.Error(), "alias=%v absent=%v", alias, absent)
}

func TestKeyCheckReadsReachedRow(t *testing.T) {
	ch, conn := unmanagedKeyHandler(t, "code", "codes", []string{"code", "scope"},
		[]schema.Field{strField("code", true), strField("scope", true), strField("label")}, nil,
		`CREATE TABLE codes (code TEXT COLLATE NOCASE, scope TEXT, label TEXT, PRIMARY KEY (code, scope))`,
		`INSERT INTO codes (code, scope, label) VALUES ('abc', 's', 'public')`)
	wantEq(t, mustOK(ch.GetOne(t.Context(), "abc/s", nil))(t)["label"], any("public"), "before swap")
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(ctx context.Context, _ any) error {
		_, err := conn.ExecContext(ctx, `DELETE FROM codes; INSERT INTO codes (code, scope, label) VALUES ('ABC', 's', 'private')`)
		return err
	})
	_, err := ch.GetOne(WithReadHooks(t.Context()), "abc/s", nil)
	wantTrue(t, errors.Is(err, errNotFound), "after swap err = %v, want errNotFound", err)
}

func TestKeyStricterThanColumn(t *testing.T) {
	ch, conn := unmanagedKeyHandler(t, "code", "codes", []string{"code", "scope"},
		[]schema.Field{strField("code", true), strField("scope", true), strField("label")}, nil,
		`CREATE TABLE codes (code TEXT COLLATE NOCASE, scope TEXT, label TEXT, PRIMARY KEY (code COLLATE BINARY, scope))`,
		`INSERT INTO codes (code, scope, label) VALUES ('abc', 's', 'lower'), ('ABC', 's', 'upper')`)
	for id, want := range map[string]string{"abc/s": "lower", "ABC/s": "upper"} {
		wantEq(t, mustOK(ch.GetOne(t.Context(), id, nil))(t)["label"], any(want), "GetOne "+id)
	}
	_, err := ch.UpdateOne(t.Context(), "abc/s", map[string]any{"label": "changed"})
	wantTrue(t, errors.Is(err, errNotFound), "UpdateOne err = %v", err)
	wantTrue(t, errors.Is(ch.DeleteOne(t.Context(), "abc/s"), errNotFound), "DeleteOne want errNotFound")
	wantEq(t, queryOne[string](t, conn, `SELECT group_concat(label, ',') FROM (SELECT label FROM codes ORDER BY label)`), "lower,upper", "untouched labels")
}

func TestDeleteOnVirtualTable(t *testing.T) {
	ch, conn := unmanagedKeyHandler(t, "note", "notes", []string{"slug"},
		[]schema.Field{strField("slug", true), strField("body")}, nil,
		`CREATE VIRTUAL TABLE notes USING fts5(slug, body)`,
		`INSERT INTO notes (slug, body) VALUES ('a', 'first'), ('b', 'second')`)
	mustNoErr(t, ch.DeleteOne(t.Context(), "a"))
	wantEq(t, rowCount(t, conn, "notes"), 1, "remaining virtual rows")
}

func TestDeleteCheckUsesWriteScope(t *testing.T) {
	ch, conn := unmanagedKeyHandler(t, "code", "codes", []string{"code", "scope"},
		[]schema.Field{strField("code", true), strField("scope", true)}, &entity.ScopeConfig{SoftDelete: true},
		`CREATE TABLE codes (code TEXT COLLATE NOCASE, scope TEXT, deleted_at DATETIME, PRIMARY KEY (code COLLATE BINARY, scope))`,
		`INSERT INTO codes (code, scope, deleted_at) VALUES ('abc', 's', NULL), ('ABC', 's', '2026-01-01')`)
	mustNoErr(t, ch.DeleteOne(t.Context(), "abc/s"))
	mustExec(t, conn, `UPDATE codes SET deleted_at = NULL WHERE code = 'abc' COLLATE BINARY`)
	mustNoErr(t, ch.PurgeOne(t.Context(), "ABC/s"))
	wantEq(t, queryOne[int](t, conn, `SELECT count(*) FROM codes WHERE code = 'abc' COLLATE BINARY AND deleted_at IS NULL`), 1, "live abc/s")
}

// --- Keyword columns ---

func runKeywordColumnsCase(t *testing.T, conn *sql.DB) {
	ent := entity.Define("kwtickets", entity.EntityConfig{
		Name: "kwtickets", Table: "kwtickets", PrimaryKey: []string{"select"},
		Fields: []schema.Field{
			strField("select"), {Name: "order", Type: schema.Enum, Default: "open", Values: []string{"open", "closed"}},
			strField("group"), intField("limit"),
		},
		States: &entity.StatesConfig{
			Field: "order", Initial: []string{"open"},
			Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}},
		},
		Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	ent.SetDB(conn)
	ch := NewCrudHandler(ent, conn).WithJSONCase(CaseSnake)
	ctx := WithReadHooks(context.Background())

	mustOK(ch.CreateOne(ctx, map[string]any{"select": "a", "group": "g1", "limit": 2}))(t)
	mustOK(ch.CreateOne(ctx, map[string]any{"select": "b", "group": "g1", "limit": 3}))(t)
	mustOK(ch.BatchCreateMany(ctx, []map[string]any{{"select": "c", "group": "g2", "limit": 4}}))(t)
	mustOK(ch.BatchUpdateMany(ctx, []string{"c"}, []map[string]any{{"limit": 5}}))(t)
	wantEq(t, mustOK(ch.RunTransition(ctx, "a", "close"))(t)["order"], any("closed"), "transition order")
	checkKeywordAggregatesAndDeletes(t, ch, ctx)
}

func checkKeywordAggregatesAndDeletes(t *testing.T, ch *CrudHandler, ctx context.Context) {
	t.Helper()
	wantEq(t, mustOK(ch.SumAll(ctx, "limit", ListOptions{}))(t), "10", "SumAll")
	wantDeepEq(t, mustOK(ch.GroupCountAll(ctx, "group", ListOptions{}, 0))(t), []GroupCount{{Value: "g1", Count: 2}, {Value: "g2", Count: 1}}, "GroupCountAll")
	wantEq(t, mustOK(ch.UpsertOne(ctx, map[string]any{"select": "b", "group": "g9", "limit": 9}))(t)["group"], any("g9"), "UpsertOne")
	wantCountAll(t, ch, ctx, ListOptions{}, 3)
	mustNoErr(t, ch.DeleteOne(ctx, "c"))
	mustNoErr(t, ch.RestoreOne(ctx, "c"))
	mustNoErr(t, ch.DeleteOne(ctx, "c"))
	mustNoErr(t, ch.PurgeOne(ctx, "c"))
	mustOK(ch.BatchDeleteMany(ctx, []string{"a"}))(t)
	rows := mustOK(ch.ListAll(ctx, ListOptions{}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["select"] == "b", "remaining = %v", rows)
}

func TestKeywordColumnsInProcess(t *testing.T) {
	eachDialect(t, runKeywordColumnsCase)
}

// --- Many-relation scope & write ---

func TestManyRelationTargetScoped(t *testing.T) {
	for _, tc := range []struct {
		name, method, id, body string
		want                   int
	}{
		{"create readable", http.MethodPost, "", `{"id":"p9","tag_ids":"t-open"}`, http.StatusCreated},
		{"create unreadable", http.MethodPost, "", `{"id":"p9","tag_ids":"t-hidden"}`, http.StatusNotFound},
		{"update moved to unreadable", http.MethodPatch, "p2", `{"title":"b","tag_ids":"t-hidden"}`, http.StatusNotFound},
		{"update keeps unreadable", http.MethodPatch, "p1", `{"title":"b","tag_ids":"t-hidden"}`, http.StatusOK},
		{"update moved to readable", http.MethodPatch, "p1", `{"title":"b","tag_ids":"t-open"}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
				entity.EntityConfig{Name: "tags", Table: "tags", Fields: []schema.Field{strField("id"), strField("status")},
					Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "active"}}}}}.WithTimestamps(false),
				entity.EntityConfig{Name: "posts", Table: "posts", Exposure: &entity.ExposureConfig{Public: true},
					Fields: []schema.Field{strField("id"), strField("title"), {Name: "tag_ids", Type: schema.Relation, To: "tags", Many: true}}}.WithTimestamps(false),
			}, `CREATE TABLE tags (id TEXT PRIMARY KEY, status TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, tag_ids TEXT)`)
			seedRows(t, conn, "tags", []map[string]any{{"id": "t-open", "status": "active"}, {"id": "t-hidden", "status": "archived"}})
			seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "title": "a", "tag_ids": "t-hidden"}, {"id": "p2", "title": "a", "tag_ids": "t-open"}})
			h := hs["posts"].Update()
			if tc.method == http.MethodPost {
				h = hs["posts"].Create()
			}
			wantStatus(t, doHTTP(t, h, tc.method, "/posts/"+tc.id, tc.body, withPathID(tc.id)), tc.want)
		})
	}
}

func TestManyRelationWritesString(t *testing.T) {
	ch, _ := camelHandler(t, entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "tag_ids", Type: schema.Relation, To: "tags", Many: true}},
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, tag_ids TEXT)`)
	mustOK(ch.CreateOne(context.Background(), map[string]any{"tag_ids": "t1"}))(t)
}

// --- MarshalEntity non-lower fields & relations ---

type nonLowerPost struct {
	ID       string  `json:"id,omitempty"`
	Title    *string `json:"Title,omitempty"`
	HTTPCode *int64  `json:"HTTPCode,omitempty"`
	Note     *string `json:"Note,omitempty"`
}

func runNonLowerFieldsCase(t *testing.T, conn *sql.DB) {
	mustExec(t, conn, `CREATE TABLE cposts (id TEXT PRIMARY KEY, Title TEXT, HTTPCode BIGINT, _note TEXT)`)
	ent := entity.Define("cposts", entity.EntityConfig{Name: "cposts", Table: "cposts", Fields: []schema.Field{strField("Title"), intField("HTTPCode"), strField("_note")}}.WithTimestamps(false))
	ent.SetDB(conn)
	ch, ctx := NewCrudHandler(ent, conn), t.Context()
	title, code, note := "kept", int64(418), "aside"
	id := fmt.Sprint(mustOK(ch.CreateOne(ctx, mustOK(MarshalEntity(nonLowerPost{Title: &title, HTTPCode: &code, Note: &note}))(t)))(t)["id"])
	var back nonLowerPost
	mustNoErr(t, UnmarshalEntity(mustOK(ch.GetOne(ctx, id, nil))(t), &back))
	wantTrue(t, back.Title != nil && *back.Title == title && back.HTTPCode != nil && *back.HTTPCode == code && back.Note != nil && *back.Note == note, "back = %#v", back)
	title2 := "changed"
	mustOK(ch.UpdateOne(ctx, id, mustOK(MarshalEntity(nonLowerPost{Title: &title2}))(t)))(t)
	wantEq(t, mustOK(ch.GetOne(ctx, id, nil))(t)["Title"], any(title2), "updated Title")
}

func TestMarshalEntityKeepsNonLowerFields(t *testing.T) { eachDialect(t, runNonLowerFieldsCase) }

func runNonLowerRelationCase(t *testing.T, conn *sql.DB) {
	type line struct {
		Body string `json:"body"`
	}
	type order struct {
		Ref    string `json:"ref"`
		Lines  []line `json:"Lines,omitempty"`
		Extras []line `json:"Extras,omitempty"`
	}
	for _, ddl := range []string{
		`CREATE TABLE corders (id TEXT PRIMARY KEY, ref TEXT)`,
		`CREATE TABLE clines (id TEXT PRIMARY KEY, order_id TEXT, body TEXT)`,
		`CREATE TABLE cextras (id TEXT PRIMARY KEY, order_id TEXT, body TEXT)`,
	} {
		mustExec(t, conn, ddl)
	}
	pub := &entity.ExposureConfig{Public: true}
	lines := entity.Define("clines", entity.EntityConfig{Table: "clines", Fields: []schema.Field{strField("order_id"), strField("body")}, Exposure: pub}.WithTimestamps(false))
	extras := entity.Define("cextras", entity.EntityConfig{Table: "cextras", Fields: []schema.Field{strField("order_id"), strField("body")}, Exposure: pub}.WithTimestamps(false))
	orders := entity.Define("corders", entity.EntityConfig{
		Table: "corders", Fields: []schema.Field{strField("ref")}, Exposure: pub,
		Relations: []entity.Relation{
			entity.HasMany("Lines", "clines", "order_id").WithCascadeWrite(true),
			entity.HasMany("_extras", "cextras", "order_id").WithCascadeWrite(true),
		},
	}.WithTimestamps(false))
	for _, e := range []*entity.Entity{lines, extras, orders} {
		e.SetDB(conn)
	}
	ch := NewCrudHandler(orders, conn)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"clines": lines, "cextras": extras, "corders": orders}}
	mustOK(ch.CreateOne(t.Context(), mustOK(MarshalEntity(order{Ref: "o1", Lines: []line{{Body: "first"}}, Extras: []line{{Body: "extra"}}}))(t)))(t)
	for table, body := range map[string]string{"clines": "first", "cextras": "extra"} {
		wantEq(t, queryOne[int](t, conn, `SELECT COUNT(*) FROM `+table+` WHERE body = $1`, body), 1, table)
	}
}

func TestMarshalEntityKeepsNonLowerRelation(t *testing.T) { eachDialect(t, runNonLowerRelationCase) }

// --- Mixed-case identifiers ---

func mixedTickets() *entity.Entity {
	return entity.Define("Tickets", entity.EntityConfig{
		Name: "Tickets", Table: "Tickets", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{strField("Title"), {Name: "Status", Type: schema.Enum, Default: "open", Values: []string{"open", "closed"}}, intField("Amount")},
		States: &entity.StatesConfig{Field: "Status", Initial: []string{"open"}, Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}}},
	}.WithTimestamps(false))
}

func forMixedCase(t *testing.T, fn func(t *testing.T, ch *CrudHandler, conn *sql.DB)) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := mixedTickets()
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn), conn)
	})
}

func subscribeEvents(t *testing.T, ch *CrudHandler, typ string) chan event.Event {
	t.Helper()
	bus := event.NewEventBus()
	ch.Events = bus
	got := make(chan event.Event, 8)
	t.Cleanup(bus.Subscribe(typ, func(_ context.Context, ev event.Event) error { got <- ev; return nil }))
	return got
}

func wantEventDelivered(t *testing.T, ch <-chan event.Event, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s not delivered after commit", label)
	}
}

func TestMixedCaseTransition(t *testing.T) {
	forMixedCase(t, func(t *testing.T, ch *CrudHandler, _ *sql.DB) {
		row := mustOK(ch.CreateOne(context.Background(), map[string]any{"Title": "a", "Amount": 1}))(t)
		wantEq(t, mustOK(ch.RunTransition(context.Background(), row["id"].(string), "close"))(t)[ch.convertKey("Status")], any("closed"), "status")
	})
}

func TestMixedCaseAggregates(t *testing.T) {
	forMixedCase(t, func(t *testing.T, ch *CrudHandler, _ *sql.DB) {
		ctx := WithReadHooks(context.Background())
		for _, amount := range []int{2, 3} {
			mustOK(ch.CreateOne(ctx, map[string]any{"Title": "a", "Amount": amount}))(t)
		}
		wantEq(t, mustOK(ch.SumAll(ctx, "Amount", ListOptions{}))(t), "5", "SumAll")
		wantDeepEq(t, mustOK(ch.GroupCountAll(ctx, "Status", ListOptions{}, 0))(t), []GroupCount{{Value: "open", Count: 2}}, "GroupCountAll")
	})
}

func TestMixedCaseAmbientTxEvent(t *testing.T) {
	forMixedCase(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		ch = ch.WithJSONCase(CaseSnake)
		seed := mustOK(ch.CreateOne(context.Background(), map[string]any{"Title": "a", "Amount": 1}))(t)
		got := subscribeEvents(t, ch, event.EntityUpdated)
		tx := mustOK(conn.Begin())(t)
		mustOK(ch.UpdateOne(db.WithTx(context.Background(), tx), seed["id"].(string), map[string]any{"Title": "b"}))(t)
		mustNoErr(t, tx.Commit())
		wantEventDelivered(t, got, "EntityUpdated")
	})
}

func TestMixedCaseAmbientTxKey(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("Codes", entity.EntityConfig{Table: "Codes", PrimaryKey: []string{"CodeKey"}, Fields: []schema.Field{strField("CodeKey"), strField("Label")}}.WithTimestamps(false))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		ch := NewCrudHandler(ent, conn).WithJSONCase(CaseSnake)
		got := subscribeEvents(t, ch, event.EntityCreated)
		tx := mustOK(conn.Begin())(t)
		mustOK(ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"CodeKey": "k1", "Label": "a"}))(t)
		mustNoErr(t, tx.Commit())
		wantEventDelivered(t, got, "EntityCreated")
	})
}

func TestMixedCaseConflictNamesField(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("Members", entity.EntityConfig{
			Name: "Members", Table: "Members", Fields: []schema.Field{{Name: "Email", Type: schema.String, Unique: true}}, Exposure: &entity.ExposureConfig{Public: true},
		}.WithTimestamps(false))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		code, env := conflictCreate(t, NewCrudHandler(ent, conn).WithJSONCase(CaseSnake), `{"Email":"a@b.com"}`)
		wantEq(t, code, http.StatusConflict, "dup status")
		wantDeepEq(t, env["fields"], map[string]any{"Email": []any{"is already in use"}}, "fields")
	})
}

func TestMixedCaseConstraintMessages(t *testing.T) {
	ent := entity.Define("Members", entity.EntityConfig{
		Name: "Members", Table: "Members",
		Fields:  []schema.Field{{Name: "Email", Type: schema.String, Unique: true}, {Name: "TeamID", Type: schema.Relation, To: "teams"}},
		Indices: []entity.Index{{Columns: []string{"Email", "TeamID"}, Unique: true}},
	}.WithTimestamps(false))
	wantConflictCols(t, ent, map[string][]string{
		`ERROR: duplicate key value violates unique constraint "members_email_key" (SQLSTATE 23505)`:                        {"Email"},
		`ERROR: duplicate key value violates unique constraint "idx_members_email_teamid" (SQLSTATE 23505)`:                 {"Email", "TeamID"},
		`ERROR: insert or update on table "members" violates foreign key constraint "members_teamid_fkey" (SQLSTATE 23503)`: {"TeamID"},
		`ERROR: insert or update on table "others" violates foreign key constraint "others_teamid_fkey" (SQLSTATE 23503)`:   nil,
	})
	wantEq(t, notNullColumn("Members", `ERROR: null value in column "email" of relation "members" violates not-null constraint (SQLSTATE 23502)`), "email", "notNullColumn")
	f, ok := fieldNamed(ent, "email")
	wantTrue(t, ok && f.Name == "Email", "fieldNamed(email) = %q %v", f.Name, ok)
}

func TestMixedCaseCamelRollbackSilent(t *testing.T) {
	forMixedCase(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		seed := mustOK(ch.CreateOne(context.Background(), map[string]any{"Title": "a", "Amount": 1}))(t)
		got := subscribeEvents(t, ch, event.EntityUpdated)
		tx := mustOK(conn.Begin())(t)
		mustOK(ch.UpdateOne(db.WithTx(context.Background(), tx), seed["id"].(string), map[string]any{"Title": "b"}))(t)
		mustNoErr(t, tx.Rollback())
		select {
		case ev := <-got:
			t.Fatalf("EntityUpdated delivered for rolled-back update: %v", ev.Data)
		case <-time.After(time.Second):
		}
	})
}

func TestComparableColumnsByWireKey(t *testing.T) {
	ent := entity.Define("Tickets", entity.EntityConfig{Table: "Tickets", Fields: []schema.Field{strField("Title"), {Name: "due_on", Type: schema.String, WireName: "deadline"}}}.WithTimestamps(false))
	ch := NewCrudHandler(ent, nil)
	wantDeepEq(t, ch.comparableColumns(map[string]any{ch.WireKey("Title"): "b", "deadline": "d"}), map[string]any{"Title": "b", "due_on": "d"}, "comparableColumns")
}

// --- Near-integer keys & null keys ---

const nearInteger = "1.0000000000000001"

func nearIntegerRefusedOverHTTP(t *testing.T, ch *CrudHandler) {
	t.Helper()
	child := `{"id":` + nearInteger + `,"body":"http"}`
	for _, body := range []string{`{"lead":` + child + `}`, `{"note":` + child + `}`, `{"notes":[` + child + `]}`, `{"tagged":[` + child + `]}`, `{"tagged":[` + nearInteger + `]}`} {
		wantUnusableIDRefused(t, ch, body)
	}
	rec := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/posts/_batch", `{"items":[{"id":`+nearInteger+`,"lead_id":null}]}`)
	wantTrue(t, rec.Code < 500 && !strings.Contains(rec.Body.String(), `"committed":true`), "batch = %d %s", rec.Code, rec.Body.String())
}

func nearIntegerRefusedInProcess(t *testing.T, ch *CrudHandler) {
	t.Helper()
	ctx, id := context.Background(), json.Number(nearInteger)
	mustFail(ch.childHandlerFor(ch.Registry.(stubRegistry).byName["notes"]).UpsertOne(ctx, map[string]any{"id": id, "body": "upsert"}))(t)
	for _, body := range []map[string]any{{"notes": []any{map[string]any{"id": id, "body": "nested"}}}, {"tagged": []any{id}}} {
		mustFail(ch.UpdateOne(ctx, "1", body))(t)
	}
}

func TestNearIntegerKeyNamesNoRow(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, conn := intCascadeHandler(t, pg)
			mustExec(t, conn, `INSERT INTO notes (id, post_id, body) VALUES (1, 1, 'kept')`)
			mustExec(t, conn, `INSERT INTO posts (id, lead_id) VALUES (1, 1)`)
			nearIntegerRefusedOverHTTP(t, ch)
			nearIntegerRefusedInProcess(t, ch)
			var n, lead, links int
			var body string
			mustNoErr(t, conn.QueryRow(`SELECT (SELECT COUNT(*) FROM notes), (SELECT MAX(body) FROM notes), (SELECT COALESCE(MAX(lead_id), 0) FROM posts), (SELECT COUNT(*) FROM post_notes)`).Scan(&n, &body, &lead, &links))
			wantTrue(t, n == 1 && body == "kept" && lead == 1 && links == 0, "state = %d %q %d %d", n, body, lead, links)
		})
	}
}

func assertNullKeyRequired(t *testing.T, err error, field, label string) {
	t.Helper()
	ve := wantValErr(t, err)
	wantTrue(t, len(ve.Fields()[field]) == 1 && ve.Fields()[field][0].Reason == schema.ReasonRequired, "%s: ve = %v, want %s required", label, ve, field)
}

func TestCreateRefusesNullKey(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "codes", Table: "codes", PrimaryKey: []string{"code"},
		Fields: []schema.Field{strField("code"), strField("label")}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE codes (code TEXT PRIMARY KEY, label TEXT)`)
	for _, body := range []string{`{"label":"orphan"}`, `{"code":null,"label":"orphan"}`} {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/codes", body)
		wantRecErr(t, rec, http.StatusBadRequest, `"code":[`)
		wantTrue(t, strings.Contains(rec.Body.String(), "required"), "missing required: %s", rec.Body.String())
		brec := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/codes/_batch", `{"items":[`+body+`]}`)
		wantTrue(t, brec.Code != http.StatusOK && brec.Code != http.StatusCreated, "batch %s = %d", body, brec.Code)
	}
	for _, body := range []map[string]any{{"label": "orphan"}, {"code": nil, "label": "orphan"}} {
		_, err := ch.CreateOne(context.Background(), maps.Clone(body))
		assertNullKeyRequired(t, err, "code", "CreateOne")
		_, err = ch.UpsertOne(context.Background(), maps.Clone(body))
		assertNullKeyRequired(t, err, "code", "UpsertOne")
	}
	wantEq(t, rowCount(t, conn, "codes", "code IS NULL"), 0, "NULL key rows")
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/codes", `{"code":"a","label":"ok"}`), http.StatusCreated)
}

type nullKeyCase struct {
	name, ddl string
	pk        []string
	fields    []schema.Field
	body      map[string]any
	refuse    string
}

func runNullKeyWriteCheck(t *testing.T, conn *sql.DB, c nullKeyCase, name string, write func(map[string]any) (map[string]any, error)) {
	t.Helper()
	mustExec(t, conn, `DELETE FROM codes`)
	_, err := write(maps.Clone(c.body))
	if c.refuse == "" {
		mustNoErr(t, err)
	} else {
		wantEq(t, len(wantValErr(t, err).Fields()[c.refuse]), 1, name+" "+c.refuse)
	}
	wantEq(t, rowCount(t, conn, "codes", strings.Join(c.pk, " IS NULL OR ")+" IS NULL"), 0, name+" NULL key rows")
}

func TestNullKeyReadsTheWrittenRow(t *testing.T) {
	for _, c := range []nullKeyCase{
		{"column default", `CREATE TABLE codes (code TEXT PRIMARY KEY DEFAULT ('gen'), label TEXT)`, []string{"code"}, []schema.Field{strField("code"), strField("label")}, map[string]any{"label": "x"}, ""},
		{"read-only key with a default", `CREATE TABLE codes (code TEXT PRIMARY KEY DEFAULT ('dflt'), label TEXT)`, []string{"code"}, []schema.Field{{Name: "code", Type: schema.String, ReadOnly: true, Default: "dflt"}, strField("label")}, map[string]any{"label": "x"}, ""},
		{"integer key", `CREATE TABLE codes (code INTEGER PRIMARY KEY, label TEXT)`, []string{"code"}, []schema.Field{intField("code"), strField("label")}, map[string]any{"label": "x"}, ""},
		{"composite integer part", `CREATE TABLE codes (code TEXT, n INTEGER, label TEXT, PRIMARY KEY (code, n))`, []string{"code", "n"}, []schema.Field{strField("code"), intField("n"), strField("label")}, map[string]any{"code": "a", "label": "x"}, "n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, conn := newTestHandler(t, entity.EntityConfig{Name: "codes", Table: "codes", PrimaryKey: c.pk, Fields: c.fields}.WithTimestamps(false), c.ddl)
			runNullKeyWriteCheck(t, conn, c, "CreateOne", func(b map[string]any) (map[string]any, error) { return ch.CreateOne(context.Background(), b) })
			runNullKeyWriteCheck(t, conn, c, "UpsertOne", func(b map[string]any) (map[string]any, error) { return ch.UpsertOne(context.Background(), b) })
		})
	}
}

// --- Number wire & MCP precision ---

type wireRig struct {
	t   *testing.T
	r   *router.Router
	srv *mcp.Server
	ch  *CrudHandler
	ctx context.Context
}

func newWireRig(t *testing.T) *wireRig {
	t.Helper()
	ch, _ := newTestHandler(t, makeEntityConfig("wire", "wire", "user_id", []schema.Field{
		strField("user_id"), intField("amount"), {Name: "price", Type: schema.Decimal},
		boolField("enabled"), {Name: "meta", Type: schema.JSON}, strField("name"),
	}), `CREATE TABLE wire (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, amount INTEGER, price TEXT, enabled BOOLEAN, meta TEXT, name TEXT)`)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/wire")
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	ctx := handler.SetUser(mcp.WithRequest(context.Background(), orig), &testUser{id: "alice"})
	return &wireRig{t: t, r: r, srv: srv, ch: ch, ctx: ctx}
}

func (w *wireRig) post(body string) (int, string) { return w.postTo("/wire", body) }

func (w *wireRig) postTo(path, body string) (int, string) {
	rec := doRouter(w.t, w.r, http.MethodPost, path, body, asUser("alice"))
	return rec.Code, rec.Body.String()
}

func (w *wireRig) create(args string) (string, *mcp.RPCError) {
	p := mustOK(json.Marshal(map[string]any{"name": "wire_create", "arguments": json.RawMessage(args)}))(w.t)
	resp := w.srv.HandleRequest(w.ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: p})
	return string(mustOK(json.Marshal(resp.Result))(w.t)), resp.Error
}

func TestMCPRefusesRoundedExponentInt(t *testing.T) {
	w := newWireRig(t)
	code, _ := w.post(`{"amount":9007199254740993e0}`)
	wantEq(t, code, http.StatusBadRequest, "HTTP control")
	out, rpcErr := w.create(`{"amount":9007199254740993e0}`)
	wantTrue(t, rpcErr != nil, "MCP stored rounded amount: %s", out)
}

func TestMCPCreateTakesDecimalText(t *testing.T) {
	w := newWireRig(t)
	out, rpcErr := w.create(`{"price":"12.34"}`)
	wantTrue(t, rpcErr == nil && strings.Contains(out, `\"price\":\"12.34\"`), "out=%s err=%+v", out, rpcErr)
}

func TestJSONFieldKeepsBigInt(t *testing.T) {
	code, body := newWireRig(t).post(`{"meta":{"n":9007199254740993}}`)
	wantTrue(t, code == http.StatusCreated && strings.Contains(body, `"n":9007199254740993`), "status=%d body=%s", code, body)
}

func TestJSONFieldKeepsHighPrecisionFractions(t *testing.T) {
	w := newWireRig(t)
	const doc = `{"rates":[1.0000000000000001,0.99999999999999999,1e-400,2.500000000000000001,123456789012345.6789]}`
	code, body := w.post(`{"meta":` + doc + `}`)
	wantEq(t, code, http.StatusCreated, "create")
	var stored string
	mustNoErr(t, w.ch.DB.QueryRowContext(t.Context(), "SELECT meta FROM wire").Scan(&stored))
	wantTrue(t, stored == doc && strings.Contains(body, `"meta":`+doc), "stored=%s body=%s", stored, body)
}

func TestBodyRefusesTrailingJSON(t *testing.T) {
	w := newWireRig(t)
	code, _ := w.post(`{"name":"first"}{"name":"second"}`)
	wantEq(t, code, http.StatusBadRequest, "trailing JSON")
	code, _ = w.post("{\"name\":\"first\"}\n")
	wantEq(t, code, http.StatusCreated, "trailing newline")
}

func TestBoolTakesIntegerOne(t *testing.T) {
	w := newWireRig(t)
	code, body := w.post(`{"enabled":1}`)
	wantTrue(t, code == http.StatusCreated && strings.Contains(body, `"enabled":true`), "status=%d body=%s", code, body)
	code, _ = w.post(`{"enabled":2}`)
	wantEq(t, code, http.StatusBadRequest, "enabled 2")
}

func TestBoolSpellingsFilterAlike(t *testing.T) {
	w := newWireRig(t)
	for i, v := range []string{`true`, `"true"`, `"TRUE"`, `"1"`, `1`, `1.0`} {
		code, _ := w.post(fmt.Sprintf(`{"name":"t%d","enabled":%s}`, i, v))
		wantEq(t, code, http.StatusCreated, "true "+v)
	}
	for i, v := range []string{`false`, `"false"`, `"0"`, `0`} {
		code, _ := w.post(fmt.Sprintf(`{"name":"f%d","enabled":%s}`, i, v))
		wantEq(t, code, http.StatusCreated, "false "+v)
	}
	for want, n := range map[string]int{"true": 6, "false": 4} {
		rec := doRouter(t, w.r, http.MethodGet, "/wire?limit=50&enabled="+want, nil, asUser("alice"))
		wantStatus(t, rec, http.StatusOK)
		wantEq(t, strings.Count(rec.Body.String(), `"name":"`+want[:1]), n, "?enabled="+want)
	}
}

func TestJSONFieldKeepsHugeInts(t *testing.T) {
	w := newWireRig(t)
	for body, want := range map[string]string{
		`{"meta":{"n":9223372036854775809}}`:        `"n":9223372036854775809`,
		`{"meta":{"n":9007199254740993e0}}`:         `"n":9007199254740993e0`,
		`{"meta":"{\"n\":9007199254740993e0}"}`:     `"n":9007199254740993e0`,
		`{"meta":{"n":1.5,"m":9007199254740992.0}}`: `"n":1.5`,
		`{"meta":9223372036854775809}`:              `"meta":9223372036854775809`,
		`{"amount":5e0}`:                            `"amount":5`,
		`{"meta":{"n":5e0}}`:                        `"n":5}`,
	} {
		code, got := w.post(body)
		wantTrue(t, code == http.StatusCreated && strings.Contains(got, want), "%s -> %d %s", body, code, got)
	}
	code, _ := w.post(`{"name":9007199254740993e0}`)
	wantEq(t, code, http.StatusBadRequest, "non-JSON exponent")
}

func TestTypedReadKeepsHugeInts(t *testing.T) {
	w := newWireRig(t)
	const doc = `{"m":9007199254740993,"n":9223372036854775809,"s":1}`
	code, _ := w.post(`{"meta":` + doc + `}`)
	wantEq(t, code, http.StatusCreated, "create")
	type wireRow struct {
		Meta any `json:"meta,omitempty"`
	}
	row := mustOK(NewTypedQuery[wireRow](w.ch).First(handler.SetUser(context.Background(), &testUser{id: "alice"})))(t)
	got, _ := json.Marshal(row.Meta)
	wantEq(t, string(got), doc, "typed read meta")
	meta, _ := row.Meta.(map[string]any)
	_, isFloat := meta["s"].(float64)
	wantTrue(t, isFloat, "small integer = %T, want float64", meta["s"])
}

func TestNumberPastFloatRefused(t *testing.T) {
	mustErr(t, newWireRig(t).ch.coerceNumberColumnValues(map[string]any{"price": json.Number("1e999")}))
}

func TestBatchNumbersMatchCreate(t *testing.T) {
	w := newWireRig(t)
	code, body := w.postTo("/wire/_batch", `{"items":[{"enabled":1}]}`)
	wantTrue(t, code == http.StatusOK && strings.Contains(body, `"enabled":true`), "batch enabled 1: %d %s", code, body)
	c1, _ := w.post(`{"name":5}`)
	c2, _ := w.postTo("/wire/_batch", `{"items":[{"name":5}]}`)
	wantTrue(t, c1 == http.StatusBadRequest && c2 == http.StatusBadRequest, "name 5: %d / %d", c1, c2)

	var seen []string
	w.ch.Hooks = hook.NewHookRegistry()
	w.ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		m, _ := data.(map[string]any)
		if meta, ok := m["meta"].(map[string]any); ok {
			seen = append(seen, fmt.Sprintf("%T %T", m["amount"], meta["n"]))
		}
		return nil
	})
	w.post(`{"amount":7,"meta":{"n":1.5}}`)
	w.postTo("/wire/_batch", `{"items":[{"amount":7,"meta":{"n":1.5}}]}`)
	wantTrue(t, len(seen) == 2 && seen[0] == seen[1], "hook types = %q", seen)
	c3, _ := w.post(`{"price":1e999}`)
	c4, _ := w.postTo("/wire/_batch", `{"items":[{"price":1e999}]}`)
	wantTrue(t, c3 == http.StatusBadRequest && c4 == http.StatusBadRequest, "price 1e999: %d / %d", c3, c4)
}

// --- Op matrix & op type ---

var everyType = []schema.FieldType{
	schema.String, schema.Text, schema.Int, schema.Float, schema.Decimal,
	schema.Bool, schema.Enum, schema.UUID, schema.Timestamp, schema.Date,
	schema.JSON, schema.Relation, schema.Image, schema.File,
}

func matrixEntity(tpe schema.FieldType) *entity.Entity {
	return entity.Define("things", entity.EntityConfig{Name: "things", Table: "things", Fields: []schema.Field{{Name: "f", Type: tpe}}})
}

func appliesToCell(op filter.FilterOp) string {
	var labels []string
	for _, tpe := range everyType {
		if filter.OpSuitsType(op, tpe) {
			labels = append(labels, schema.FieldTypeLabel(tpe, false))
		}
	}
	return strings.Join(labels, ", ")
}

func TestMCPSchemaMatchesOpMatrix(t *testing.T) {
	for _, tpe := range everyType {
		props, _ := listToolSchema(matrixEntity(tpe), nil)["properties"].(map[string]any)
		wantTrue(t, props != nil, "type %d missing properties", tpe)
		for _, s := range filter.FilterSuffixes {
			_, offered := props["f"+s.Suffix]
			wantEq(t, offered, filter.OpSuitsType(s.Op, tpe), fmt.Sprintf("type %d f%s", tpe, s.Suffix))
		}
	}
}

func TestMCPLikeOnEnumTakesSubstring(t *testing.T) {
	ent := entity.Define("things", entity.EntityConfig{
		Name: "things", Table: "things", Fields: []schema.Field{{Name: "f", Type: schema.Enum, Values: []string{"paid", "open"}}},
	})
	props, _ := listToolSchema(ent, nil)["properties"].(map[string]any)
	like, _ := props["f_like"].(map[string]any)
	wantTrue(t, like != nil, "missing f_like")
	_, hasEnum := like["enum"]
	wantTrue(t, !hasEnum, "f_like carries enum: %v", like)
	eq, _ := props["f"].(map[string]any)
	wantTrue(t, eq != nil && eq["enum"] != nil, "plain f lost enum: %v", props["f"])
}

func checkLLMMDOperatorRow(t *testing.T, md string, byName map[string]schema.Field, tpe schema.FieldType, s filter.FilterSuffixOp) {
	t.Helper()
	var row string
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| `"+s.Suffix+"` |") {
			row = line
			break
		}
	}
	wantTrue(t, row != "", "type %d missing %s row", tpe, s.Suffix)
	cells := strings.Split(row, "|")
	wantTrue(t, len(cells) >= 6, "type %d %s short row %q", tpe, s.Suffix, row)
	wantEq(t, strings.TrimSpace(cells[3]), appliesToCell(s.Op), fmt.Sprintf("type %d %s applies-to", tpe, s.Suffix))
	name, _, _ := strings.Cut(strings.Trim(strings.TrimSpace(cells[4]), "`"), "=")
	name = strings.TrimSuffix(name, s.Suffix)
	f, ok := byName[name]
	wantTrue(t, ok && filter.OpSuitsType(s.Op, f.Type), "type %d %s bad example %q", tpe, s.Suffix, cells[4])
}

func TestLLMMDOperatorRowsMatchOpMatrix(t *testing.T) {
	for _, tpe := range everyType {
		e := matrixEntity(tpe)
		byName := map[string]schema.Field{}
		for _, f := range e.GetFields() {
			byName[f.Name] = f
		}
		md := EntityLLMMD(e)
		for _, s := range filter.FilterSuffixes {
			checkLLMMDOperatorRow(t, md, byName, tpe, s)
		}
	}
}

func TestLLMMDLikeExampleIsPlainSubstring(t *testing.T) {
	md := EntityLLMMD(matrixEntity(schema.String))
	wantTrue(t, !strings.Contains(md, `%search%`) && strings.Contains(md, "_like=search"), "llm.md _like:\n%s", md)
}

func boolBindFixtures() (*entity.Entity, stubRegistry) {
	users := entity.Define("users", entity.EntityConfig{
		Name: "users", Table: "users", Fields: []schema.Field{boolField("active"), strField("name")},
	}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	return posts, stubRegistry{byName: map[string]*entity.Entity{"users": users, "posts": posts}}
}

func TestNestedFilterRefusesMistypedOp(t *testing.T) {
	posts, reg := boolBindFixtures()
	for _, key := range []string{"author.active_like", "author.active_gt"} {
		_, err := parseNestedFiltersValues(url.Values{key: {"1"}}, posts, reg)
		wantErrSub(t, err, `cannot filter "active"`)
	}
	mustOK(parseNestedFiltersValues(url.Values{"author.name_like": {"a"}}, posts, reg))(t)
}

func TestInProcessNestedRefusesMistypedOp(t *testing.T) {
	posts, reg := boolBindFixtures()
	_, err := resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "active", Op: filter.OpLike, Value: "t"}})
	wantErrSub(t, err, `cannot filter "active"`)
	mustOK(resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpLike, Value: "a"}}))(t)
}

func TestListMistypedOpAnswers400(t *testing.T) {
	ch, _ := camelHandler(t, entity.EntityConfig{Table: "tallies", Fields: []schema.Field{intField("count"), strField("label")}},
		`CREATE TABLE tallies (id TEXT PRIMARY KEY, count INTEGER, label TEXT)`)
	for q, want := range map[string]int{"count_like=5": http.StatusBadRequest, "label_like=a": http.StatusOK} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/tallies?"+q, nil, asUser("u1")), want)
	}
}

func TestScopedFilterRefusesMistypedOp(t *testing.T) {
	fields := []schema.Field{boolField("published"), {Name: "views", Type: schema.Int, WireName: "hits"}, strField("title")}
	for _, raw := range []string{"published_lt=true", "views_like=3", "hits_like=3"} {
		_, err := parseScopedFilters(raw, fields, "posts")
		wantErrSub(t, err, "cannot filter")
	}
	_, err := parseScopedFilters("hits_like=3", fields, "posts")
	wantErrSub(t, err, `"hits"`)
	mustOK(parseScopedFilters("title_like=a,views_gt=2", fields, "posts"))(t)
}

// --- Paging order, path ID text & pools ---

func seqOf(rows []map[string]any) []int {
	out := make([]int, 0, len(rows))
	for _, r := range rows {
		switch v := r["seq"].(type) {
		case float64:
			out = append(out, int(v))
		case int64:
			out = append(out, int(v))
		case int:
			out = append(out, v)
		}
	}
	return out
}

func TestBackwardPageIsAscending(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) {
		c.Pagination = &entity.PaginationConfig{CursorField: "seq"}
	}, 5)
	p1 := decodeJSON[struct {
		Cursor string `json:"cursor"`
	}](t, doHTTP(t, ch.List(), http.MethodGet, "/items?cursor=&limit=2", nil, asUser("u1")))
	p2 := decodeJSON[struct {
		Data   []map[string]any `json:"data"`
		Cursor string           `json:"cursor"`
	}](t, doHTTP(t, ch.List(), http.MethodGet, "/items?cursor="+p1.Cursor+"&limit=2", nil, asUser("u1")))
	fseq := seqOf(p2.Data)
	wantTrue(t, len(fseq) == 2 && fseq[0] <= fseq[1], "forward page 2 = %v", fseq)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/items?cursor="+p2.Cursor+"&direction=backward&limit=2", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	back := decodeJSON[struct {
		Data []map[string]any `json:"data"`
	}](t, rec)
	wantDeepEq(t, seqOf(back.Data), []int{1, 2}, "backward page")
}

func TestStreamPageTwoSkipsFirstPage(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) {
		c.Pagination = &entity.PaginationConfig{MaxListLimit: 500}
	}, 5)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/items?stream=true&limit=2&page=2", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	env := decodeJSON[struct {
		Data []map[string]any `json:"data"`
		Page int              `json:"page"`
	}](t, rec)
	wantDeepEq(t, seqOf(env.Data), []int{2, 3}, "stream page 2")
	wantEq(t, env.Page, 2, "stream envelope page")
}

func TestUpsertNoUpdatableColsReturnsRow(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{Name: "keys_only", Table: "keys_only"}.WithTimestamps(false),
		`CREATE TABLE keys_only (id TEXT PRIMARY KEY)`, `INSERT INTO keys_only (id) VALUES ('k1')`)
	res := mustOK(ch.UpsertOne(context.Background(), map[string]any{"id": "k1"}))(t)
	wantEq(t, res["id"], any("k1"), "upsert id")
}

func TestRecordRoutesRefuseUnstorableID(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "codes", Table: "codes", PrimaryKey: []string{"code"},
		Fields:   []schema.Field{strField("code"), strField("label")},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE codes (code TEXT PRIMARY KEY, label TEXT)`)
	for _, id := range []string{"a\xffb", "a\x00b", "\xc3"} {
		for _, tc := range []struct {
			method, body string
			h            http.HandlerFunc
		}{
			{http.MethodGet, "", ch.Get()},
			{http.MethodPut, `{"label":"x"}`, ch.Update()},
			{http.MethodDelete, "", ch.Delete()},
		} {
			wantStatus(t, doHTTP(t, tc.h, tc.method, "/codes/x", tc.body, withPathID(id)), http.StatusBadRequest)
		}
	}
	mustExec(t, conn, `INSERT INTO codes (code, label) VALUES ('é', 'ok')`)
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/codes/x", nil, withPathID("é")), http.StatusOK)
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.SetPathValue("a", "ok")
	r.SetPathValue("b", "bad\x00")
	wantEq(t, PathRecordID(r, []string{"a", "b"}), "", "PathRecordID with NUL")
}

func TestRowMapPoolDropsHugeMap(t *testing.T) {
	s := borrowRowSlice()
	huge := make(map[string]any, maxPooledMapEntries+100)
	for i := range maxPooledMapEntries + 100 {
		huge[fmt.Sprint(i)] = i
	}
	*s = append(*s, huge)
	returnRowSlice(s)
	for range 16 {
		wantEq(t, len(*rowMapPool.Get().(*map[string]any)), 0, "pooled map len")
	}
}

func TestPtrSlicePoolDropsHugeSlice(t *testing.T) {
	p := ptrSlicePool.Get().(*[]any)
	*p = make([]any, maxPooledMapEntries+100)
	returnPtrSlice(p)
	for range 8 {
		got := ptrSlicePool.Get().(*[]any)
		wantTrue(t, cap(*got) <= maxPooledMapEntries, "cap=%d > %d", cap(*got), maxPooledMapEntries)
	}
}

func TestBorrowReturnRowSlice(t *testing.T) {
	s := borrowRowSlice()
	*s = append(*s, map[string]any{"a": 1}, map[string]any{"b": 2})
	wantEq(t, len(*s), 2, "len")
	returnRowSlice(s)
	s2 := borrowRowSlice()
	wantEq(t, len(*s2), 0, "reused len")
	returnRowSlice(s2)
}

func TestBorrowReturnPtrSlice(t *testing.T) {
	p := borrowPtrSlice(5)
	wantEq(t, len(*p), 5, "len")
	returnPtrSlice(p)
	p2 := borrowPtrSlice(3)
	wantEq(t, len(*p2), 3, "reused len")
	returnPtrSlice(p2)
}

func scanIDNamePooled(t *testing.T, conn *sql.DB) *[]map[string]any {
	t.Helper()
	rows := mustOK(conn.Query("SELECT id, name FROM t ORDER BY id"))(t)
	t.Cleanup(func() { rows.Close() })
	res := mustOK(scanRowsPooled(rows, []string{"id", "name"}, identityKey))(t)
	t.Cleanup(func() { returnRowSlice(res) })
	return res
}

func TestScanRowsPooledEmpty(t *testing.T) {
	conn := openTestDB(t, "CREATE TABLE t (id INTEGER, name TEXT)")
	wantEq(t, len(*scanIDNamePooled(t, conn)), 0, "empty rows")
}

func TestScanRowsPooledWithData(t *testing.T) {
	conn := openTestDB(t, "CREATE TABLE t (id INTEGER, name TEXT)", "INSERT INTO t (id, name) VALUES (1, 'alice'), (2, 'bob')")
	res := *scanIDNamePooled(t, conn)
	wantTrue(t, len(res) == 2 && res[0]["name"] == "alice" && res[1]["name"] == "bob", "rows = %v", res)
}

func TestScanRowsPooledKeyFunc(t *testing.T) {
	conn := openTestDB(t, "CREATE TABLE t (my_col INTEGER)", "INSERT INTO t (my_col) VALUES (42)")
	rows := mustOK(conn.Query("SELECT my_col FROM t"))(t)
	defer rows.Close()
	res := mustOK(scanRowsPooled(rows, []string{"my_col"}, func(string) string { return "MY_COL" }))(t)
	defer returnRowSlice(res)
	wantTrue(t, len(*res) == 1 && (*res)[0]["MY_COL"] != nil, "res = %v", *res)
}

func TestScanRowsPooled_NoAliasingAcrossRows(t *testing.T) {
	conn := openTestDB(t, "CREATE TABLE t (id INTEGER, name TEXT)")
	const N = 50
	for i := range N {
		mustExec(t, conn, "INSERT INTO t (id, name) VALUES (?, ?)", i, fmt.Sprintf("row%d", i))
	}
	for pass := range 2 {
		res := *scanIDNamePooled(t, conn)
		wantEq(t, len(res), N, "pass len")
		for i, row := range res {
			wantEq(t, row["name"], any(fmt.Sprintf("row%d", i)), fmt.Sprintf("pass %d row %d name", pass, i))
			wantEq(t, row["id"], any(int64(i)), fmt.Sprintf("pass %d row %d id", pass, i))
		}
	}
}

// --- Qualified tables ---

func pgOffPathSchema(t *testing.T, ddl ...string) (*sql.DB, string) {
	t.Helper()
	conn := pgtest.DB(t)
	s := queryOne[string](t, conn, "SELECT current_schema()") + "_q"
	mustExec(t, conn, "CREATE SCHEMA "+s)
	t.Cleanup(func() { _, _ = conn.Exec("DROP SCHEMA " + s + " CASCADE") })
	for _, stmt := range ddl {
		mustExec(t, conn, fmt.Sprintf(stmt, s))
	}
	return conn, s
}

func pgQualifiedWorld(t *testing.T) *CrudHandler {
	t.Helper()
	conn, s := pgOffPathSchema(t,
		`CREATE TABLE %[1]s.qposts (id TEXT PRIMARY KEY, title TEXT, parent_id TEXT)`,
		`CREATE TABLE %[1]s.qtags (id TEXT PRIMARY KEY, name TEXT, owner_id TEXT)`,
		`CREATE TABLE %[1]s.qpost_tags (post_id TEXT, tag_id TEXT)`)
	posts, tags, pivot := query.MustIdent(s+".qposts"), query.MustIdent(s+".qtags"), query.MustIdent(s+".qpost_tags")
	pgSeed(t, conn, posts, []map[string]any{{"id": "p1", "title": "root"}, {"id": "p2", "title": "child", "parent_id": "p1"}})
	pgSeed(t, conn, tags, []map[string]any{{"id": "t1", "name": "go", "owner_id": "u1"}, {"id": "t2", "name": "db", "owner_id": "u1"}})
	pgSeed(t, conn, pivot, []map[string]any{{"post_id": "p1", "tag_id": "t1"}, {"post_id": "p1", "tag_id": "t2"}, {"post_id": "p2", "tag_id": "t2"}})
	tagsEnt := entity.Define("tags", makeEntityConfig("tags", tags, "owner_id", []schema.Field{strField("name"), strField("owner_id")}))
	postsEnt := entity.Define("posts", makeEntityConfig("posts", posts, "", []schema.Field{strField("title"), strField("parent_id")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{
				entity.ManyToMany("tags", "tags", pivot, "post_id", "tag_id"),
				entity.BelongsTo("parent", "posts", "parent_id"),
			}
		}))
	tagsEnt.SetDB(conn)
	postsEnt.SetDB(conn)
	installSecurityOwnerExtractor(t)
	ch := NewCrudHandler(postsEnt, conn).WithJSONCase(CaseSnake)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"tags": tagsEnt, "posts": postsEnt}}
	return ch
}

func tagNamesOf(row map[string]any) []string {
	var out []string
	for _, item := range row["tags"].([]any) {
		if m, ok := item.(map[string]any); ok {
			out = append(out, fmt.Sprint(m["name"]))
		}
	}
	slices.Sort(out)
	return out
}

func rowByID(resp ListResponse, id string) map[string]any {
	for _, row := range resp.Data {
		if row["id"] == id {
			return row
		}
	}
	return nil
}

func TestPGQualifiedScopedM2MInclude(t *testing.T) {
	wantDeepEq(t, tagNamesOf(rowByID(listOK(t, pgQualifiedWorld(t), "/posts?include=tags(name=go)"), "p1")), []string{"go"}, "p1 tags")
}

func TestPGQualifiedOwnerScopedM2MInclude(t *testing.T) {
	wantDeepEq(t, tagNamesOf(rowByID(listOK(t, pgQualifiedWorld(t), "/posts?include=tags"), "p1")), []string{"db", "go"}, "p1 tags")
}

func TestPGQualifiedNestedM2MFilter(t *testing.T) {
	resp := listOK(t, pgQualifiedWorld(t), "/posts?tags.name=go")
	wantTrue(t, len(resp.Data) == 1 && resp.Data[0]["id"] == "p1", "?tags.name=go = %v", resp.Data)
}

func TestPGQualifiedSelfJoinFilter(t *testing.T) {
	resp := listOK(t, pgQualifiedWorld(t), "/posts?parent.title=root")
	wantTrue(t, len(resp.Data) == 1 && resp.Data[0]["id"] == "p2", "?parent.title=root = %v", resp.Data)
}

func TestTableQualifierRefusesInjection(t *testing.T) {
	const bad = "tags; DROP TABLE users"
	f := []filter.ParsedFilter{{Field: "name", Op: filter.OpEq, Value: "go"}}
	got, _ := renderFilterClause(f, "app.tags", 1)
	wantEq(t, got, " AND app.tags.name = $1", "qualified clause")
	got, _ = renderFilterClause(f, bad, 1)
	wantEq(t, got, " AND 1 = 0", "bad filter table")
	got, _ = renderReadScope(f, bad, 1)
	wantEq(t, got, "(1 = 0)", "bad read scope")
	nf := nestedFilter{Relation: entity.Relation{Type: entity.RelHasMany, Entity: "comments", ForeignKey: []string{"post_id"}}, Field: "body", Op: filter.OpEq, Value: "x", table: bad}
	got, _ = buildExistsSubquery("posts", []string{"id"}, nf)
	wantEq(t, got, "1 = 0", "bad relation table")
	nf.table = "comments"
	got, _ = buildExistsSubquery(bad, []string{"id"}, nf)
	wantEq(t, got, "1 = 0", "bad parent table")
}

func TestPGQualifiedConflictFields(t *testing.T) {
	conn, s := pgOffPathSchema(t, `CREATE TABLE %[1]s.qcust (id TEXT PRIMARY KEY)`,
		`CREATE TABLE %[1]s.inv (id TEXT PRIMARY KEY, email TEXT UNIQUE, title TEXT NOT NULL, customer_id TEXT REFERENCES %[1]s.qcust (id))`)
	pgSeed(t, conn, query.MustIdent(s+".qcust"), []map[string]any{{"id": "c1"}})
	ent := entity.Define("inv", entity.EntityConfig{
		Name: "inv", Table: s + ".inv",
		Fields: []schema.Field{{Name: "email", Type: schema.String, Unique: true}, strField("title"), {Name: "customer_id", Type: schema.Relation, To: "qcust"}},
	}.WithTimestamps(false))
	ent.SetDB(conn)
	ch := NewCrudHandler(ent, conn).WithJSONCase(CaseSnake)
	for _, c := range []struct {
		body   string
		code   int
		fields map[string]any
	}{
		{`{"email":"a@b","title":"t","customer_id":"c1"}`, http.StatusCreated, nil},
		{`{"email":"a@b","title":"t","customer_id":"c1"}`, http.StatusConflict, map[string]any{"email": []any{"is already in use"}}},
		{`{"email":"x@y","title":"t","customer_id":"ghost"}`, http.StatusConflict, map[string]any{"customer_id": []any{"refers to a record that does not exist"}}},
		{`{"email":"z@y","customer_id":"c1"}`, http.StatusBadRequest, map[string]any{"title": []any{"is required"}}},
	} {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/inv", c.body, asUser("u1"))
		wantStatus(t, rec, c.code)
		if c.fields != nil {
			wantDeepEq(t, decodeJSON[map[string]any](t, rec)["fields"], c.fields, c.body)
		}
	}
}

func TestQualifiedConflictColumns(t *testing.T) {
	ent := entity.Define("inv", entity.EntityConfig{
		Name: "inv", Table: "app.inv",
		Fields: []schema.Field{{Name: "email", Type: schema.String, Unique: true}, {Name: "customer_id", Type: schema.Relation, To: "customers"}},
	}.WithTimestamps(false))
	wantConflictCols(t, ent, map[string][]string{
		"UNIQUE constraint failed: inv.email":                                                        {"email"},
		`pq: duplicate key value violates unique constraint "inv_email_key"`:                         {"email"},
		"Error 1062: Duplicate entry 'a@b' for key 'inv.email'":                                      {"email"},
		`pq: insert or update on table "inv" violates foreign key constraint "inv_customer_id_fkey"`: {"customer_id"},
		"Error 1452: Cannot add or update a child row: a foreign key constraint fails (`app`.`inv`, CONSTRAINT `inv_ibfk_1` FOREIGN KEY (`customer_id`) REFERENCES `customers` (`id`))": {"customer_id"},
	})
}

func runUpsertExcludedCase(t *testing.T, conn *sql.DB, fields []schema.Field, scope *entity.ScopeConfig) {
	t.Helper()
	ent := entity.Define("excluded", entity.EntityConfig{Name: "excluded", Table: "excluded", Fields: fields, Scope: scope}.WithTimestamps(false))
	ent.SetDB(conn)
	ch := NewCrudHandler(ent, conn)
	mustOK(ch.UpsertOne(context.Background(), map[string]any{"id": "k1", "name": "first"}))(t)
	wantEq(t, fmt.Sprint(mustOK(ch.UpsertOne(context.Background(), map[string]any{"id": "k1", "name": "second"}))(t)["name"]), "second", "upsert name")
}

func TestUpsertTableNamedExcluded(t *testing.T) {
	const ddl = `CREATE TABLE excluded (id TEXT PRIMARY KEY, name TEXT, deleted_at TIMESTAMP)`
	for _, v := range []struct {
		name   string
		fields []schema.Field
		scope  *entity.ScopeConfig
	}{
		{"plain", []schema.Field{strField("name")}, &entity.ScopeConfig{}},
		{"softdelete", []schema.Field{strField("name"), {Name: "deleted_at", Type: schema.Timestamp}}, &entity.ScopeConfig{SoftDelete: true}},
	} {
		t.Run(v.name, func(t *testing.T) {
			forDialects(t, ddl, ddl, func(t *testing.T, conn *sql.DB) { runUpsertExcludedCase(t, conn, v.fields, v.scope) })
		})
	}
}

// --- Query key repeat, i18n reasons, redispatch, relation diagnostics & sweep ---

func TestRepeatedSingleValueKeysRefused(t *testing.T) {
	ch := thingsHandler(t, entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, SearchFields: []string{"title"}})
	mustOK(ch.DB.ExecContext(context.Background(), `INSERT INTO things (id, title) VALUES ('1', 'one')`))(t)
	for _, raw := range []string{
		"fields=title&fields=bogus", "fields=title&fields=title",
		`where={"field":"title","op":"eq","value":"one"}&where=NOTJSON`, "q=one&q=zzz", "q=&q=one",
	} {
		wantRecErr(t, doHTTP(t, ch.List(), http.MethodGet, "/api/things?"+raw, nil), http.StatusBadRequest, "query_key_repeated")
	}
	wantRecErr(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/things/1?fields=title&fields=bogus", nil, withPathID("1")), http.StatusBadRequest, "query_key_repeated")
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/things?fields=title&q=one", nil), http.StatusOK)
}

func TestRepeatedCursorRefused(t *testing.T) {
	ch := thingsHandler(t, entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}})
	for _, raw := range []string{"cursor=&cursor=%40%40%40", "cursor=&cursor="} {
		wantRecErr(t, doHTTP(t, ch.List(), http.MethodGet, "/api/things?"+raw, nil), http.StatusBadRequest, "query_key_repeated")
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/things?cursor=", nil), http.StatusOK)
}

func withSpanishTranslator(cat *i18n.MapCatalog) reqOpt {
	return withCtx(func(ctx context.Context) context.Context {
		return i18n.WithTranslator(i18n.WithContext(ctx, i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	})
}

func TestNestedFilterErrorKeepsContext(t *testing.T) {
	hs, _, _ := newGraphHandlers(t, []entity.EntityConfig{
		{Name: "nfusers", Table: "nfusers", Fields: []schema.Field{intField("age")}},
		{Name: "nfposts", Table: "nfposts", Fields: []schema.Field{strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "nfusers", "author_id")}},
	}, `CREATE TABLE nfusers (id TEXT PRIMARY KEY, age INTEGER)`, `CREATE TABLE nfposts (id TEXT PRIMARY KEY, author_id TEXT)`)
	cat := i18n.NewMapCatalog()
	cat.Set("es", "error.nested_filter", i18n.Message{Text: "filtro anidado {{key}}: {{detail}}"})
	cat.Set("es", "filter.op_type_mismatch", i18n.Message{Text: "el operador {{op}} no filtra {{field}}"})
	rec := doHTTP(t, hs["nfposts"].List(), http.MethodGet, "/nfposts?author.age_like=x", nil, asUser("u1"), withSpanishTranslator(cat))
	assertRefusalBody(t, rec, http.StatusBadRequest, "op_type_mismatch", `filtro anidado "author.age_like": el operador "like" no filtra "age"`)
}

func TestListFilterErrorTranslates(t *testing.T) {
	ch, _ := covFaultNotes(t)
	cat := i18n.NewMapCatalog()
	cat.Set("es", "filter.unknown_filter", i18n.Message{Text: "filtro desconocido {{key}}"})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/notes?title_zz=x", nil, asUser("u1"), withSpanishTranslator(cat))
	assertRefusalBody(t, rec, http.StatusBadRequest, "unknown_filter", `filtro desconocido "title_zz"`)
}

func TestRedispatch_RunsThroughRouter(t *testing.T) {
	got := make(chan string, 2)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- "method:" + r.Method
		got <- "path:" + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"ok":true},"total":1}`))
	})
	env, ok := mustOK(Redispatch(context.Background(), mux, http.MethodGet, "/api/widgets", nil))(t).(map[string]any)
	wantTrue(t, ok && env["total"] == json.Number("1") && <-got == "method:GET" && <-got == "path:/api/widgets", "env=%#v", env)
}

func TestRedispatch_ReinjectsOriginatingHeaders(t *testing.T) {
	var sawCookie, sawAuthz string
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawCookie, sawAuthz = r.Header.Get("Cookie"), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	})
	orig := buildTestRequest(t, http.MethodGet, "/api/widgets", nil, withHeader("Cookie", "sid=abc"), withHeader("Authorization", "Bearer t"))
	mustOK(Redispatch(mcp.WithRequest(context.Background(), orig), mux, http.MethodGet, "/api/widgets", nil))(t)
	wantTrue(t, sawCookie == "sid=abc" && sawAuthz == "Bearer t", "cookie=%q authz=%q", sawCookie, sawAuthz)
}

func TestRedispatch_StatusErrorIsSurfaceable(t *testing.T) {
	mux := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("access denied"))
	})
	_, err := Redispatch(context.Background(), mux, http.MethodGet, "/api/widgets", nil)
	wantErrSub(t, err, "403")
	b, _ := json.Marshal(err.Error())
	wantTrue(t, strings.Contains(string(b), "access denied"), "err = %v", err)
}

func TestRedispatch_ReinjectsTheEmbedGrant(t *testing.T) {
	var sawGrant string
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawGrant = r.Header.Get(embed.GrantHeader)
		w.WriteHeader(http.StatusNoContent)
	})
	orig := buildTestRequest(t, http.MethodGet, "/api/widgets", nil, withHeader(embed.GrantHeader, "emg_fixture"))
	mustOK(Redispatch(mcp.WithRequest(context.Background(), orig), mux, http.MethodGet, "/api/widgets", nil))(t)
	wantEq(t, sawGrant, "emg_fixture", embed.GrantHeader)
}

func TestRelationColumnDiagnostics(t *testing.T) {
	cols := []string{"bad key"}
	_, _, _, err := keyInClause(cols, []string{"1"}, 1)
	wantEq(t, fmt.Sprint(err), `invalid key column "bad key": query: unsafe SQL identifier "bad key"`, "keyInClause err")
	wantEq(t, fmt.Sprint(errors.Unwrap(err)), `query: unsafe SQL identifier "bad key"`, "keyInClause cause")
	_, err = relationFKs(entity.Relation{Name: "parent", ForeignKey: cols})
	diag := errors.Unwrap(err)
	wantEq(t, fmt.Sprint(diag), `invalid column "bad key": query: unsafe SQL identifier "bad key"`, "relationFKs diag")
	wantEq(t, fmt.Sprint(errors.Unwrap(diag)), `query: unsafe SQL identifier "bad key"`, "relationFKs cause")
	clause, _, ok, err := keyInClause([]string{"select"}, []string{"1"}, 1)
	wantTrue(t, err == nil && ok && clause == `"select" IN ($1)`, "keyword = %q %t %v", clause, ok, err)
}

func relSweepList(t *testing.T, ch *CrudHandler, target string) (int, string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, target, nil, asUser("u1"))
	return rec.Code, rec.Body.String()
}

func TestRelationsSweepNoQueryWireKeyIsNotFilterable(t *testing.T) {
	fields := []schema.Field{{Name: "author_id", WireName: "writer", Type: schema.String, NoQuery: true}, strField("body")}
	for _, key := range []string{"author_id", "writer"} {
		_, err := parseScopedFilters(key+"=x", fields, "comments")
		wantErrSub(t, err, "cannot be filtered")
	}
}

func TestRelationsSweepIncludePostureCheckedOnEmptyParent(t *testing.T) {
	ch, conn := groupsMembers(t)
	mustExec(t, conn, `DELETE FROM groups`)
	code, _ := groupsGet(t, ch, "/groups?include=members", func(ctx context.Context) context.Context {
		return access.WithRoles(access.WithPolicy(ctx, access.NewRolePolicy()), []string{"staff"})
	})
	wantEq(t, code, http.StatusForbidden, "empty parent include posture")
}

func TestRelationsSweepGatherLoadedRowsYieldsSharedRowOnce(t *testing.T) {
	shared := map[string]any{"id": "u1"}
	loaded := map[string]map[string]any{"p1": {"author": shared}, "p2": {"author": shared}, "p3": {"author": map[string]any{"id": "u2"}}}
	wantEq(t, len(gatherLoadedRows(loaded, "author")), 2, "gathered rows")
}

func TestRelationsSweepDeepConvertTerminatesOnCycle(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	row := map[string]any{"id": "p1"}
	row["self_ref"] = row
	out, _, err := ch.deepConvertMap(row, nil, map[uintptr]*convertedSubtree{}, nil)
	mustNoErr(t, err)
	m, ok := out.(map[string]any)
	wantTrue(t, ok && m["id"] == "p1", "out = %v", out)
}

func TestRelationsSweepLoadIncludeNodeRefusesNilTarget(t *testing.T) {
	ch, conn, _ := covRelWorld(t)
	node := &IncludeNode{Name: "comments", Relation: entity.HasMany("comments", "comments", "post_id")}
	mustErr(t, loadIncludeNode(context.Background(), conn, ch.Entity.GetTable(), []string{"id"}, node, []string{"p1"}, map[string]map[string]any{"p1": {}}, nil))
}

func TestRelationsSweepUnsafeIdentifiersMatchNoRow(t *testing.T) {
	got, args := renderFilterClause([]filter.ParsedFilter{{Field: "body; DROP TABLE x", Op: filter.OpEq, Value: "1"}}, "", 1)
	wantTrue(t, got == " AND 1 = 0" && args == nil, "unsafe field")
	got, _ = renderFilterClause([]filter.ParsedFilter{{Field: "body", Op: filter.OpEq, Value: "1"}}, "t; DROP", 1)
	wantEq(t, got, " AND 1 = 0", "unsafe table")
	clauses := []hook.WhereClause{{SQL: "body = $1", Args: []any{"x"}}}
	for _, c := range []struct{ qual, table string }{{"t; DROP", "t"}, {"t", "t; DROP"}} {
		got, args := hookScopeSubquery(c.qual, c.table, []string{"id"}, clauses)
		wantTrue(t, got == "1 = 0" && args == nil, "hookScopeSubquery(%q,%q)", c.qual, c.table)
	}
	got, _ = hookScopeSubquery("t", "t", []string{"id; DROP"}, clauses)
	wantEq(t, got, "1 = 0", "unsafe key")
}

func TestRelationsSweepScopedLikeIsLiteralSubstring(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	code, body := relSweepList(t, ch, "/posts?include=comments(body_like=IC)")
	wantTrue(t, code == http.StatusOK && strings.Contains(body, `"nice"`) && !strings.Contains(body, `"ok"`), "like=IC: %d %s", code, body)
	code, body = relSweepList(t, ch, "/posts?include=comments(body_like=%25)")
	wantTrue(t, code == http.StatusOK && !strings.Contains(body, `"nice"`) && !strings.Contains(body, `"ok"`), "like=%%: %d %s", code, body)
}

func childHooksFor(reg *hook.HookRegistry, names ...string) func(string) *hook.HookRegistry {
	return func(name string) *hook.HookRegistry {
		if slices.Contains(names, name) {
			return reg
		}
		return nil
	}
}

func TestRelationsSweepChildHookRequestHasNoOptIn(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	reg := hook.NewHookRegistry()
	ran, optedIn := false, false
	reg.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		ran, optedIn = true, optedIn || readHooksEnabled(data.(*hook.ListPayload).Request.Context())
		return nil
	})
	ch.ChildHooks = childHooksFor(reg, "comments")
	mustOK(ch.ListAll(WithReadHooks(context.Background()), ListOptions{Includes: []string{"comments"}}))(t)
	wantTrue(t, ran && !optedIn, "ran=%v optedIn=%v", ran, optedIn)
}

func TestRelationsSweepReadHooksRestrictFailsClosed(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	refuse := func(context.Context, any) error { return fmt.Errorf("refused") }
	ch.Hooks.RegisterHook(hook.BeforeList, refuse)
	ch.Hooks.RegisterHook(hook.BeforeGet, refuse)
	wantTrue(t, ch.ReadHooksRestrict(ctxWithUser("alice"), "gone"), "ReadHooksRestrict should fail closed")
}

func TestRelationsSweepToManyIncludeSkipsBeforeGet(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeGet, func(context.Context, any) error { return fmt.Errorf("BeforeGet ran") })
	ch.ChildHooks = childHooksFor(reg, "comments")
	code, body := relSweepList(t, ch, "/posts?include=comments")
	wantTrue(t, code == http.StatusOK && strings.Contains(body, `"nice"`), "%d %s", code, body)
}

func maskRowKeys(row map[string]any, keys ...string) map[string]any {
	cp := maps.Clone(row)
	for _, k := range keys {
		if _, ok := cp[k]; ok {
			cp[k] = "MASKED"
		}
	}
	return cp
}

func TestRelationsSweepReplacedChildRowsReachTheParents(t *testing.T) {
	ch, conn, _ := covRelWorld(t)
	seedRows(t, conn, "post_tags", []map[string]any{{"post_id": "p2", "tag_id": "t1"}})
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		p := data.(*hook.ListPayload)
		for i, row := range p.Results {
			p.Results[i] = maskRowKeys(row, "body", "label")
		}
		return nil
	})
	ch.ChildHooks = childHooksFor(reg, "comments", "tags")
	code, body := relSweepList(t, ch, "/posts?include=comments,tags")
	wantTrue(t, code == http.StatusOK && strings.Contains(body, "MASKED"), "%d %s", code, body)
	for _, raw := range []string{`"nice"`, `"ok"`, `"go"`, `"db"`} {
		wantTrue(t, !strings.Contains(body, raw), "unmasked %s in %s", raw, body)
	}
}

func TestRelationsSweepResponseHookCopiesNestedMaps(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if prof, ok := data.(*hook.GetPayload).Result["profile"].(map[string]any); ok {
			prof["ssn"] = "REDACTED"
		}
		return nil
	})
	stored := map[string]any{"id": "n1", "owner": "alice", "body": "b", "profile": map[string]any{"ssn": "SECRET-SSN"}}
	out := mustOK(ch.runResponseHooks(buildTestRequest(t, http.MethodPut, "/redacted_notes/n1", nil, asUser("u1")), stored))(t)
	wantEq(t, out["profile"].(map[string]any)["ssn"], any("REDACTED"), "response ssn")
	wantEq(t, stored["profile"].(map[string]any)["ssn"], any("SECRET-SSN"), "stored ssn untouched")
}

func TestRelationsSweepMaskRunsWithoutOptIn(t *testing.T) {
	optedIn := false
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "mcards", Table: "mcards", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{strField("id"), {Name: "number", Type: schema.String, Mask: func(ctx context.Context, _ any) any {
			optedIn = optedIn || readHooksEnabled(ctx)
			return "****"
		}}},
	}.WithTimestamps(false), `CREATE TABLE mcards (id TEXT PRIMARY KEY, number TEXT)`)
	seedRows(t, conn, "mcards", []map[string]any{{"id": "c1", "number": "4111"}})
	wantEq(t, mustOK(ch.GetOne(WithReadHooks(context.Background()), "c1", nil))(t)["number"], any("****"), "masked")
	wantTrue(t, !optedIn, "mask saw read-hook opt-in")
}

func relSweepM2M(t *testing.T, peopleScope *entity.ScopeConfig) (*entity.Entity, stubRegistry, *CrudHandler) {
	t.Helper()
	pub := &entity.ExposureConfig{Public: true}
	hs, reg, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "rgroups", Table: "rgroups", Fields: []schema.Field{strField("id"), strField("name")},
			Relations: []entity.Relation{entity.ManyToMany("members", "rpeople", "rmembers", "group_id", "person_id")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "rpeople", Table: "rpeople", Fields: []schema.Field{strField("id"), strField("name"), strField("owner_id")},
			Scope: peopleScope, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE rgroups (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE rpeople (id TEXT PRIMARY KEY, name TEXT, owner_id TEXT, deleted_at TEXT)`,
		`CREATE TABLE rmembers (id TEXT PRIMARY KEY, group_id TEXT, person_id TEXT, owner_id TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "rgroups", []map[string]any{{"id": "g1", "name": "G"}})
	seedRows(t, conn, "rpeople", []map[string]any{
		{"id": "u1", "name": "LIVE-ALICE", "owner_id": "alice"},
		{"id": "u2", "name": "GONE-ALICE", "owner_id": "alice", "deleted_at": "2026-01-01"},
		{"id": "u3", "name": "LIVE-BOB", "owner_id": "bob"},
	})
	seedRows(t, conn, "rmembers", []map[string]any{
		{"id": "m1", "group_id": "g1", "person_id": "u1", "owner_id": "alice"},
		{"id": "m2", "group_id": "g1", "person_id": "u2", "owner_id": "alice"},
		{"id": "m3", "group_id": "g1", "person_id": "u3", "owner_id": "alice"},
	})
	return hs["rgroups"].Entity, reg, hs["rgroups"]
}

func TestRelationsSweepManyToManySoftDeleteIsQualified(t *testing.T) {
	groups, reg, ch := relSweepM2M(t, &entity.ScopeConfig{SoftDelete: true})
	s := fmt.Sprint(mustOK(EagerLoad(context.Background(), ch.DB, groups, groups.Config.Relations, []string{"g1"}, reg))(t))
	wantTrue(t, !strings.Contains(s, "GONE-ALICE") && strings.Contains(s, "LIVE-ALICE"), "EagerLoad = %s", s)
	code, body := relSweepList(t, ch, "/rgroups?include=members")
	wantTrue(t, code == http.StatusOK && !strings.Contains(body, "GONE-ALICE") && strings.Contains(body, "LIVE-ALICE"), "include = %d %s", code, body)
}

func TestRelationsSweepManyToManyOwnerScopeIsQualified(t *testing.T) {
	installOwnerExtractor(t)
	groups, reg, ch := relSweepM2M(t, &entity.ScopeConfig{OwnerField: "owner_id"})
	s := fmt.Sprint(mustOK(EagerLoad(signedIn("alice"), ch.DB, groups, groups.Config.Relations, []string{"g1"}, reg))(t))
	wantTrue(t, !strings.Contains(s, "LIVE-BOB") && strings.Contains(s, "LIVE-ALICE"), "EagerLoad = %s", s)
}

func TestRelationsSweepRepeatedRelationMergesNestedWireKeys(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "wusers", Table: "wusers", Fields: []schema.Field{strField("id"), {Name: "name", Type: schema.String, WireName: "display"}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "wcomments", Table: "wcomments", Fields: []schema.Field{strField("id"), strField("post_id"), strField("body"), strField("author_id")},
			Relations: []entity.Relation{entity.BelongsTo("author", "wusers", "author_id")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "wposts", Table: "wposts", Fields: []schema.Field{strField("id"), strField("title")},
			Relations: []entity.Relation{entity.HasMany("comments", "wcomments", "post_id")}}.WithTimestamps(false),
	}, `CREATE TABLE wposts (id TEXT PRIMARY KEY, title TEXT)`,
		`CREATE TABLE wcomments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, author_id TEXT)`,
		`CREATE TABLE wusers (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, conn, "wposts", []map[string]any{{"id": "p1", "title": "T"}})
	seedRows(t, conn, "wcomments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "nice", "author_id": "u1"}, {"id": "c2", "post_id": "p1", "body": "ok", "author_id": "u1"}})
	seedRows(t, conn, "wusers", []map[string]any{{"id": "u1", "name": "alice"}})
	code, body := relSweepList(t, hs["wposts"], "/wposts?include=comments(body=nice),comments(body=ok).author")
	wantTrue(t, code == http.StatusOK && strings.Contains(body, `"display":"alice"`) && !strings.Contains(body, `"name":"alice"`), "%d %s", code, body)
}

// --- Nested repeated IN ---

func nestedInHandler(t *testing.T) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "people", Table: "people", Fields: []schema.Field{strField("name")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title"), strField("author_id")},
			Relations: []entity.Relation{entity.BelongsTo("author", "people", "author_id")}}.WithTimestamps(false),
	}, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`)
	seedRows(t, conn, "people", []map[string]any{{"id": "p-alice", "name": "alice"}, {"id": "p-bob", "name": "bob"}, {"id": "p-carol", "name": "carol"}})
	seedRows(t, conn, "posts", []map[string]any{{"id": "po-1", "title": "by alice", "author_id": "p-alice"}, {"id": "po-2", "title": "by bob", "author_id": "p-bob"}, {"id": "po-3", "title": "by carol", "author_id": "p-carol"}})
	return hs["posts"]
}

func nestedInList(t *testing.T, ch *CrudHandler, q string) ListResponse {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts"+q, nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	return decodeListResponse(t, rec.Body.String())
}

func TestNestedRepeatedInKeysUnion(t *testing.T) {
	ch := nestedInHandler(t)
	wantEq(t, len(nestedInList(t, ch, "?author.name_in=alice").Data), 1, "single")
	double := nestedInList(t, ch, "?author.name_in=alice&author.name_in=bob")
	wantEq(t, len(double.Data), 2, "repeated union")
	wantEq(t, len(nestedInList(t, ch, "?author.name_in=alice,bob").Data), len(double.Data), "comma vs repeated")
}

func TestNestedInListOverCapErrors(t *testing.T) {
	ch := nestedInHandler(t)
	vals := strings.Repeat("x,", 1100) + "x"
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts?title_in="+vals, nil, asUser("u1")), http.StatusBadRequest)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?author.name_in="+vals, nil, asUser("u1"))
	wantStatus(t, rec, http.StatusBadRequest)
	wantTrue(t, strings.Contains(rec.Body.String(), "max") || strings.Contains(rec.Body.String(), "1000"), "body = %s", rec.Body.String())
}

// --- Exhaustive scope-gate & cross-owner formal checks ---

type (
	formalOwnerKey    struct{}
	formalRoleMode    int
	formalDeciderMode int
	formalElevMode    int
	formalPolicyEntry struct {
		role   string
		policy *access.RolePolicy
	}
	expectedOutcome struct {
		status int
		reason i18n.Phrase
	}
	scopeEntityPosture struct {
		ownerField, multiTenant, public bool
		ac                              entity.AccessControl
	}
	scopeCallerPosture struct {
		hasOwner, allowCrossOwner, hasTenant, allowCrossTenant, hasUser bool
		role                                                            formalRoleMode
		decider                                                         formalDeciderMode
		elev                                                            formalElevMode
	}
	crossOwnerState struct {
		ownerField, crossPerm, hasOwner, allowCrossOwner, brokered bool
		role                                                       formalRoleMode
		decider                                                    formalDeciderMode
		elev                                                       formalElevMode
	}
)

const (
	formalRoleNone, formalRoleReadOnly, formalRoleCrossRead, formalRoleCreateOnly, formalRoleUpdateOnly, formalRoleDeleteOnly, formalRoleWildcard formalRoleMode    = 0, 1, 2, 3, 4, 5, 6
	formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain                                                                 formalDeciderMode = 0, 1, 2, 3
	formalElevNone, formalElevThis, formalElevOther, formalElevReplacedAway                                                                       formalElevMode    = 0, 1, 2, 3
)

var (
	formalAccessShapes = []entity.AccessControl{
		{},
		{Read: "things:read", Update: "things:update", Delete: "things:delete"},
		{Read: "things:read", Create: "things:create", Delete: "things:delete"},
		{Read: "things:read", Create: "things:create", Update: "things:update"},
		{Create: "things:create", Update: "things:update", Delete: "things:delete"},
		{Read: entity.Anyone, Create: "things:create"},
	}
	formalRoles = []formalRoleMode{formalRoleNone, formalRoleReadOnly, formalRoleCreateOnly, formalRoleUpdateOnly, formalRoleDeleteOnly, formalRoleWildcard}
	formalDecs  = []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	formalElevs = []formalElevMode{formalElevNone, formalElevThis, formalElevOther, formalElevReplacedAway}
	formalOps   = []crudOp{opRead, opCreate, opUpdate, opDelete}
)

func (ep scopeEntityPosture) handler(conn *sql.DB) *CrudHandler {
	cfg := entity.EntityConfig{
		Fields:   []schema.Field{strField("title"), strField("user_id"), strField("tenant_id")},
		Scope:    &entity.ScopeConfig{MultiTenant: ep.multiTenant},
		Exposure: &entity.ExposureConfig{CRUD: new(true), Public: ep.public, Access: ep.ac},
	}.WithTimestamps(false)
	if ep.ownerField {
		cfg.Scope.OwnerField = "user_id"
	}
	ent := entity.Define("things", cfg)
	ent.SetDB(conn)
	return NewCrudHandler(ent, conn)
}

func newPolicyGranting(t *testing.T, role string, perms ...access.Permission) *access.RolePolicy {
	t.Helper()
	p := access.NewRolePolicy()
	for _, perm := range perms {
		mustNoErr(t, p.Grant(role, perm))
	}
	return p
}

func newFormalPolicies(t *testing.T) map[formalRoleMode]formalPolicyEntry {
	t.Helper()
	return map[formalRoleMode]formalPolicyEntry{
		formalRoleNone:       {"", access.NewRolePolicy()},
		formalRoleReadOnly:   {"r", newPolicyGranting(t, "r", "things:read")},
		formalRoleCrossRead:  {"cr", newPolicyGranting(t, "cr", "things:read_all")},
		formalRoleCreateOnly: {"c", newPolicyGranting(t, "c", "things:create")},
		formalRoleUpdateOnly: {"u", newPolicyGranting(t, "u", "things:update")},
		formalRoleDeleteOnly: {"d", newPolicyGranting(t, "d", "things:delete")},
		formalRoleWildcard:   {"admin", newPolicyGranting(t, "admin", access.Wildcard)},
	}
}

func formalDeciderFunc(mode formalDeciderMode) access.Decider {
	decs := map[formalDeciderMode]access.Decision{formalDeciderAllow: access.DecisionAllow, formalDeciderDeny: access.DecisionDeny}
	dec, ok := decs[mode]
	if !ok {
		dec = access.DecisionAbstain
	}
	return func(context.Context, []string, access.Permission, access.Ref) access.Decision { return dec }
}

func (cp scopeCallerPosture) context(pol map[formalRoleMode]formalPolicyEntry) context.Context {
	e := pol[cp.role]
	ctx := access.WithPolicy(context.Background(), e.policy)
	if e.role != "" {
		ctx = access.WithRoles(ctx, []string{e.role})
	}
	if cp.decider != formalDeciderNil {
		ctx = access.WithDecider(ctx, formalDeciderFunc(cp.decider))
	}
	if cp.hasOwner {
		ctx = context.WithValue(ctx, formalOwnerKey{}, "u1")
	}
	if cp.allowCrossOwner {
		ctx = owner.AllowCrossOwner(ctx)
	}
	if cp.hasTenant {
		ctx = tenant.SetTenantID(ctx, "t1")
	}
	if cp.allowCrossTenant {
		ctx = tenant.AllowCrossTenant(ctx)
	}
	if cp.hasUser {
		ctx = handler.SetUser(ctx, map[string]any{"id": "u1"})
	}
	switch cp.elev {
	case formalElevThis:
		return WithElevation(ctx, "things")
	case formalElevOther:
		return WithElevation(ctx, "other")
	case formalElevReplacedAway:
		return WithElevation(WithElevation(ctx, "things"), "other")
	}
	return ctx
}

func formalAccessDeclared(ac entity.AccessControl) bool {
	return ac.Read != "" || ac.Create != "" || ac.Update != "" || ac.Delete != ""
}

func opPerm(ac entity.AccessControl, op crudOp) string {
	return map[crudOp]string{opRead: ac.Read, opCreate: ac.Create, opUpdate: ac.Update, opDelete: ac.Delete}[op]
}

func roleGrantsOp(role formalRoleMode, op crudOp) bool {
	want := map[crudOp]formalRoleMode{opRead: formalRoleReadOnly, opCreate: formalRoleCreateOnly, opUpdate: formalRoleUpdateOnly, opDelete: formalRoleDeleteOnly}
	return role == formalRoleWildcard || role == want[op]
}

func expectedPermOutcome(ac entity.AccessControl, cp scopeCallerPosture, op crudOp) expectedOutcome {
	perm := opPerm(ac, op)
	blankWrite := perm == "" && op != opRead && formalAccessDeclared(ac)
	if perm == entity.Anyone || (perm == "" && !blankWrite) {
		return expectedOutcome{}
	}
	refused := expectedOutcome{http.StatusForbidden, handler.ReasonMissingPermission}
	if blankWrite {
		refused.reason = reasonOpRefused
	}
	if cp.elev == formalElevThis {
		if cp.decider == formalDeciderDeny {
			return refused
		}
		return expectedOutcome{}
	}
	if blankWrite || cp.decider == formalDeciderDeny {
		return refused
	}
	if cp.decider == formalDeciderAllow || roleGrantsOp(cp.role, op) {
		return expectedOutcome{}
	}
	return refused
}

func expectedScopeOutcome(ep scopeEntityPosture, cp scopeCallerPosture, op crudOp) expectedOutcome {
	if ep.ownerField && !cp.hasOwner {
		return expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
	}
	if ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant {
		return expectedOutcome{http.StatusUnauthorized, reasonTenantRequired}
	}
	if !ep.ownerField && !formalAccessDeclared(ep.ac) && !ep.public && !cp.hasUser {
		return expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
	}
	return expectedPermOutcome(ep.ac, cp, op)
}

func expectedStreamStatus(ep scopeEntityPosture, cp scopeCallerPosture) int {
	if (ep.ownerField && !cp.hasOwner) || (!ep.ownerField && !ep.public && !cp.hasUser) ||
		(ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant) {
		return http.StatusUnauthorized
	}
	if p := expectedPermOutcome(ep.ac, cp, opRead); p.status != 0 {
		return p.status
	}
	return http.StatusServiceUnavailable
}

func gateOutcome(g *gateRefusal) expectedOutcome {
	if g == nil {
		return expectedOutcome{}
	}
	return expectedOutcome{g.status, g.reason}
}

func allEntityPostures() []scopeEntityPosture {
	var out []scopeEntityPosture
	for mask := range 8 {
		for _, ac := range formalAccessShapes {
			out = append(out, scopeEntityPosture{mask&1 != 0, mask&2 != 0, mask&4 != 0, ac})
		}
	}
	return out
}

func allCallerPostures() []scopeCallerPosture {
	var out []scopeCallerPosture
	for mask := range 32 {
		for _, r := range formalRoles {
			for _, d := range formalDecs {
				for _, e := range formalElevs {
					out = append(out, scopeCallerPosture{mask&1 != 0, mask&2 != 0, mask&4 != 0, mask&8 != 0, mask&16 != 0, r, d, e})
				}
			}
		}
	}
	return out
}

func installFormalOwnerExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		v, ok := ctx.Value(formalOwnerKey{}).(string)
		return v, ok && v != ""
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func canScopedForOp(ch *CrudHandler, ctx context.Context, op crudOp) bool {
	return map[crudOp]func() bool{
		opRead:   func() bool { return ch.CanReadScoped(ctx) },
		opCreate: func() bool { return ch.CanCreateScoped(ctx) },
		opUpdate: func() bool { return ch.CanUpdateRecordScoped(ctx, "rec-1") },
		opDelete: func() bool { return ch.CanDeleteRecordScoped(ctx, "rec-1") },
	}[op]()
}

func checkScopeState(t *testing.T, ch *CrudHandler, ep scopeEntityPosture, cp scopeCallerPosture, ctx context.Context, op crudOp) {
	t.Helper()
	got := ch.scopeGate(ctx, op, "rec-1")
	wantEq(t, gateOutcome(got), expectedScopeOutcome(ep, cp, op), "scopeGate")
	wantEq(t, canScopedForOp(ch, ctx, op), got == nil, "Can*Scoped")
	if op == opRead {
		wantEq(t, ch.CanReadRecordScoped(ctx, "rec-1"), got == nil, "CanReadRecordScoped")
	}
}

func checkStreamAndHelpers(t *testing.T, ch *CrudHandler, ep scopeEntityPosture, cp scopeCallerPosture, ctx context.Context) {
	t.Helper()
	wantEq(t, ch.requireOwnerContext(ctx) != nil, ep.ownerField && !cp.hasOwner && !cp.allowCrossOwner, "requireOwnerContext")
	wantEq(t, ch.requireTenantContext(ctx) != nil, ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant, "requireTenantContext")
	rec := httptest.NewRecorder()
	_, ok := ch.requireStream(rec, httptest.NewRequest(http.MethodGet, "/things/_events", nil).WithContext(ctx))
	wantTrue(t, !ok && rec.Code == expectedStreamStatus(ep, cp), "requireStream = (%v, %d)", ok, rec.Code)
}

func TestExhaustiveScopeGatePostures(t *testing.T) {
	installFormalOwnerExtractor(t)
	conn, pol := sqltest.OpenMemory(t), newFormalPolicies(t)
	entities, callers, checked := allEntityPostures(), allCallerPostures(), 0
	for _, ep := range entities {
		ch := ep.handler(conn)
		for _, cp := range callers {
			ctx := cp.context(pol)
			for _, op := range formalOps {
				checkScopeState(t, ch, ep, cp, ctx, op)
				checked++
			}
			checkStreamAndHelpers(t, ch, ep, cp, ctx)
		}
	}
	wantEq(t, checked, 48*3072*4, "checked scope states")
	checkAllAccessControlShapes(t, conn, pol)
}

func checkAllAccessControlShapes(t *testing.T, conn *sql.DB, pol map[formalRoleMode]formalPolicyEntry) {
	t.Helper()
	p := [4][3]string{{"", entity.Anyone, "things:read"}, {"", entity.Anyone, "things:create"}, {"", entity.Anyone, "things:update"}, {"", entity.Anyone, "things:delete"}}
	checked := 0
	for i := range 81 {
		ac := entity.AccessControl{Read: p[0][i%3], Create: p[1][(i/3)%3], Update: p[2][(i/9)%3], Delete: p[3][(i/27)%3]}
		for _, pub := range []bool{false, true} {
			ent := entity.Define("things", entity.EntityConfig{
				Fields: []schema.Field{strField("title")}, Scope: &entity.ScopeConfig{},
				Exposure: &entity.ExposureConfig{CRUD: new(true), Public: pub, Access: ac},
			}.WithTimestamps(false))
			ent.SetDB(conn)
			checked += checkAccessShapeCallers(t, NewCrudHandler(ent, conn), ac, pol, pub)
		}
	}
	wantEq(t, checked, 81*2*6*4*4*4, "checked access shapes")
}

func checkAccessShapeCallers(t *testing.T, ch *CrudHandler, ac entity.AccessControl, pol map[formalRoleMode]formalPolicyEntry, pub bool) int {
	t.Helper()
	n := 0
	for _, role := range formalRoles {
		for _, dec := range formalDecs {
			for _, elev := range formalElevs {
				cp := scopeCallerPosture{hasUser: pub, role: role, decider: dec, elev: elev}
				n += checkAccessOps(t, ch, ac, pub, cp, cp.context(pol))
			}
		}
	}
	return n
}

func checkAccessOps(t *testing.T, ch *CrudHandler, ac entity.AccessControl, pub bool, cp scopeCallerPosture, ctx context.Context) int {
	t.Helper()
	for _, op := range formalOps {
		want := expectedPermOutcome(ac, cp, op)
		if !formalAccessDeclared(ac) && !pub && !cp.hasUser {
			want = expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
		}
		wantEq(t, gateOutcome(ch.scopeGate(ctx, op, "rec-1")), want, "access shape scopeGate")
	}
	return len(formalOps)
}

func allCrossOwnerStates() []crossOwnerState {
	var out []crossOwnerState
	roles := []formalRoleMode{formalRoleNone, formalRoleReadOnly, formalRoleCrossRead, formalRoleWildcard}
	for mask := range 64 {
		ownerField, crossPerm := mask&1 != 0, mask&2 != 0
		if crossPerm && !ownerField {
			continue
		}
		elev := formalElevNone
		if mask&32 != 0 {
			elev = formalElevThis
		}
		for _, r := range roles {
			for _, d := range formalDecs {
				out = append(out, crossOwnerState{ownerField, crossPerm, mask&4 != 0, mask&8 != 0, mask&16 != 0, r, d, elev})
			}
		}
	}
	return out
}

func checkOwnerBuilderArgs(t *testing.T, label string, s crossOwnerState, sqlStr string, args []any, wantBound bool, wantPH string) {
	t.Helper()
	wantEq(t, slices.Contains(args, any("u1")), wantBound, label+" bound u1")
	if wantBound {
		_, after, hasWhere := strings.Cut(sqlStr, "WHERE ")
		wantTrue(t, hasWhere && after == "(user_id = "+wantPH+")", "%s(%+v) sql=%q", label, s, sqlStr)
		return
	}
	wantTrue(t, !strings.Contains(sqlStr, "WHERE "), "%s(%+v) unexpected WHERE: %q", label, s, sqlStr)
}

func checkEagerOwnerFilter(t *testing.T, ctx context.Context, ent *entity.Entity, s crossOwnerState, wantGranted bool) {
	t.Helper()
	f, applied := eagerOwnerFilter(ctx, ent)
	if !s.ownerField || s.allowCrossOwner || wantGranted {
		wantTrue(t, !applied, "eagerOwnerFilter(%+v) applied unexpectedly: %+v", s, f)
		return
	}
	wantTrue(t, applied, "eagerOwnerFilter(%+v) did not apply", s)
	if s.hasOwner {
		wantTrue(t, f.Op == filter.OpEq && f.Value == "u1", "eagerOwnerFilter = %+v", f)
		return
	}
	wantEq(t, f.Op, readOpFailClosed, "eagerOwnerFilter fail-closed")
}

func checkCrossOwnerState(t *testing.T, conn *sql.DB, s crossOwnerState, pol map[formalRoleMode]formalPolicyEntry) {
	t.Helper()
	cfg := entity.EntityConfig{Fields: []schema.Field{strField("user_id")}, Scope: &entity.ScopeConfig{}}.WithTimestamps(false)
	if s.ownerField {
		cfg.Scope.OwnerField = "user_id"
	}
	if s.crossPerm {
		cfg.Scope.CrossOwnerRead = "things:read_all"
	}
	ent := entity.Define("things", cfg)
	ent.SetDB(conn)
	ch := NewCrudHandler(ent, conn)
	ctx := (scopeCallerPosture{hasOwner: s.hasOwner, allowCrossOwner: s.allowCrossOwner, role: s.role, decider: s.decider, elev: s.elev}).context(pol)
	if s.brokered {
		ctx = WithBrokeredCall(ctx)
	}
	canRes := s.decider != formalDeciderDeny && (s.decider == formalDeciderAllow || s.role == formalRoleCrossRead || s.role == formalRoleWildcard)
	wantGranted := s.crossPerm && !s.brokered && canRes
	wantEq(t, ch.crossOwnerReadGranted(ctx), wantGranted, "crossOwnerReadGranted")
	req := httptest.NewRequest(http.MethodGet, "/things", nil).WithContext(ctx)
	wantReadBound := s.ownerField && s.hasOwner && !s.allowCrossOwner && !wantGranted
	wantWriteBound := s.ownerField && s.hasOwner && !s.allowCrossOwner

	qb := query.Select("id").From("things")
	ch.ApplyOwnerScope(qb, req)
	sqlStr, args := qb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScope", s, sqlStr, args, wantReadBound, "$1")
	cb := query.Count("things")
	ch.ApplyOwnerScopeCount(cb, req)
	sqlStr, args = cb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeCount", s, sqlStr, args, wantReadBound, "$1")
	ub := query.Update("things").Set("user_id", "other")
	ch.ApplyOwnerScopeUpdate(ub, req)
	sqlStr, args = ub.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeUpdate", s, sqlStr, args, wantWriteBound, "$2")
	delb := query.Delete("things")
	ch.ApplyOwnerScopeDelete(delb, req)
	sqlStr, args = delb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeDelete", s, sqlStr, args, wantWriteBound, "$1")

	checkEagerOwnerFilter(t, ctx, ent, s, wantGranted)
	evCtx := handler.SetUser(ctx, map[string]any{"id": "u1"})
	foreign := map[string]any{eventKeyOwnerID: "u2", eventKeyRecord: map[string]any{"id": "rec-1"}}
	wantEq(t, ch.eventReadable(evCtx, foreign), (!s.ownerField || s.hasOwner) && (!s.ownerField || s.allowCrossOwner || wantGranted), "eventReadable")
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return nil })
	ch.Hooks = reg
	wantEq(t, ch.refuseHiddenTarget(ctx, req, "r-foreign", targetLive, hook.BeforeUpdate) != nil, wantWriteBound, "refuseHiddenTarget")
}

func TestExhaustiveCrossOwnerRead(t *testing.T) {
	installFormalOwnerExtractor(t)
	conn := openTestDB(t, `CREATE TABLE things (id TEXT PRIMARY KEY, user_id TEXT); INSERT INTO things (id, user_id) VALUES ('r-foreign', 'u2')`)
	pol, states := newFormalPolicies(t), allCrossOwnerStates()
	for _, s := range states {
		checkCrossOwnerState(t, conn, s, pol)
	}
	wantEq(t, len(states), 768, "cross-owner state count")
}

// --- Scope sweep, served request & server writes ---

func TestBrokeredCallKeepsOwnerScope(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	req := reqWithGrant(httptest.NewRequest(http.MethodGet, "/api/ctickets", nil), "alice", "tickets:read:all")
	rec := httptest.NewRecorder()
	ch.List()(rec, req.WithContext(WithBrokeredCall(req.Context())))
	wantStatus(t, rec, http.StatusOK)
	lr := decodeListResponse(t, rec.Body.String())
	wantTrue(t, len(lr.Data) == 1 && lr.Total == 1, "brokered list = %d/%d", len(lr.Data), lr.Total)
}

func TestScopeGateOrderOwnerBeforePermission(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "gnotes", Table: "gnotes", Fields: []schema.Field{strField("user_id"), strField("body")},
		Scope:    &entity.ScopeConfig{OwnerField: "user_id"},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "gnotes:read"}},
	}.WithTimestamps(false), `CREATE TABLE gnotes (id TEXT PRIMARY KEY, user_id TEXT, body TEXT)`)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/gnotes", nil), http.StatusUnauthorized)
	wantTrue(t, !ch.CanReadScoped(context.Background()), "CanReadScoped admitted anonymous")
}

func TestCanReadScopedRefusesMissingTenant(t *testing.T) {
	ch, _ := newTestHandler(t, tenantItemsConfig(), tenantItemsDDL)
	ctx := withTestUser(httptest.NewRequest(http.MethodGet, "/items", nil), "alice").Context()
	wantTrue(t, !ch.CanReadScoped(ctx) && !ch.CanCreateScoped(ctx), "missing tenant passed scoped predicates")
}

func TestReadScopeEqBindsBoolTyped(t *testing.T) {
	cfg := makeEntityConfig("flags", "flags", "", []schema.Field{boolField("live")})
	cfg.Exposure = &entity.ExposureConfig{
		Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "live", Op: "eq", Value: "true"}}},
	}
	ch, conn := newTestHandler(t, cfg, `CREATE TABLE flags (id TEXT PRIMARY KEY, live BOOLEAN);`)
	seedRows(t, conn, "flags", []map[string]any{{"id": "on", "live": true}, {"id": "off", "live": false}})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/flags", nil)
	data := decodeListResponse(t, rec.Body.String()).Data
	wantTrue(t, len(data) == 1 && data[0]["id"] == "on", "anonymous list = %s", rec.Body.String())
}

func TestReadScopeNilExposure(t *testing.T) {
	ent := entity.Define("bare", entity.EntityConfig{Table: "bare", Fields: []schema.Field{strField("x")}})
	ent.Config.Exposure = nil
	wantTrue(t, readScopeFilters(context.Background(), ent, nil) == nil, "want nil preds")
	wantTrue(t, (&CrudHandler{Entity: ent}).readScopeAllowsRecord(map[string]any{"x": "a"}), "want record allowed")
}

func TestRenderReadScopeUnsafeIdentifierMatchesNothing(t *testing.T) {
	got, _ := renderReadScope([]filter.ParsedFilter{{Field: "a;drop", Op: filter.OpEq, Value: "x"}}, "", 1)
	wantEq(t, got, "(1 = 0)", "unsafe column")
	got, _ = renderReadScope([]filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "x"}}, "t; drop", 1)
	wantEq(t, got, "(1 = 0)", "unsafe qualifier")
}

func TestReadScopeTwoInPredicatesStayApart(t *testing.T) {
	ent := entity.Define("twoin", entity.EntityConfig{Table: "twoin", Fields: []schema.Field{strField("status")}})
	ent.Config.Exposure = &entity.ExposureConfig{ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{
		{Field: "status", Op: "in", Values: []string{"a", "b"}},
		{Field: "status", Op: "in", Values: []string{"b", "c"}},
	}}}
	sqlStr, args := renderReadScope(readScopeFilters(context.Background(), ent, nil), "", 1)
	wantTrue(t, strings.Count(sqlStr, " IN (") == 2 && len(args) == 4, "sql=%q args=%v", sqlStr, args)
}

type traceKey struct{}

func TestReadHooksSeeTheRequestACallIsMadeFor(t *testing.T) {
	ch, conn := setupInvoiceWorld(t)
	seedInvoices(t, conn, map[string]any{"id": "i1", "user_id": "alice", "status": "open"})
	var seen []*http.Request
	for _, typ := range []hook.HookType{hook.BeforeList, hook.AfterList} {
		ch.Hooks.RegisterHook(typ, func(_ context.Context, data any) error {
			seen = append(seen, data.(*hook.ListPayload).Request)
			return nil
		})
	}
	for _, typ := range []hook.HookType{hook.BeforeGet, hook.AfterGet} {
		ch.Hooks.RegisterHook(typ, func(_ context.Context, data any) error {
			seen = append(seen, data.(*hook.GetPayload).Request)
			return nil
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/sync?tenant=other", nil)
	r.Header.Set("X-Role", "auditor")
	ctx := WithReadHooks(context.WithValue(WithRequest(ctxWithUser("alice"), r), traceKey{}, "t1"))
	for name, c := range map[string]struct {
		hooks int
		call  func() error
	}{
		"list":     {2, func() error { _, err := ch.ListAll(ctx, ListOptions{}); return err }},
		"get":      {2, func() error { _, err := ch.GetOne(ctx, "i1", nil); return err }},
		"count":    {1, func() error { _, err := ch.CountAll(ctx, ListOptions{}); return err }},
		"update":   {1, func() error { _, err := ch.UpdateOne(ctx, "i1", map[string]any{"status": "paid"}); return err }},
		"relation": {1, func() error { seen = append(seen, ch.requestFrom(ctx)); return nil }},
	} {
		seen = nil
		mustNoErr(t, c.call())
		wantTrue(t, len(seen) >= c.hooks, "%s: %d hooks", name, len(seen))
		for _, got := range seen {
			gctx := got.Context()
			wantTrue(t, got.Header.Get("X-Role") == "auditor" && got.RemoteAddr == r.RemoteAddr &&
				gctx.Value(traceKey{}) == "t1" && !readHooksEnabled(gctx), "%s: bad request %v", name, got)
		}
	}
}

func TestWriteHooksDoNotGetTheReadHookOptIn(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	ran := map[hook.HookType]bool{}
	for _, typ := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.BeforeUpdate, hook.AfterUpdate, hook.BeforeDelete, hook.AfterDelete} {
		ch.Hooks.RegisterHook(typ, func(ctx context.Context, _ any) error {
			ran[typ] = true
			wantTrue(t, !readHooksEnabled(ctx), "%v saw read-hook opt-in", typ)
			return nil
		})
	}
	ctx := WithReadHooks(ctxWithUser("alice"))
	id := mustOK(ch.CreateOne(ctx, map[string]any{"status": "new"}))(t)["id"].(string)
	mustOK(ch.UpdateOne(ctx, id, map[string]any{"status": "newer"}))(t)
	mustNoErr(t, ch.DeleteOne(ctx, id))
	wantEq(t, len(ran), 6, "hooks ran")
}

func TestServerWritesPersistProtectedFields(t *testing.T) {
	for _, tc := range []struct {
		name, table, col, want string
		field                  schema.Field
		value                  any
	}{
		{"hidden field is persisted", "sw_widgets", "TEXT", "TOPSECRET", schema.Field{Name: "secret_code", Type: schema.String, Hidden: true}, "TOPSECRET"},
		{"read-only field is persisted", "sw_ro", "INTEGER", "42", schema.Field{Name: "score", Type: schema.Int, ReadOnly: true}, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, conn := newTestHandler(t, entity.EntityConfig{
				Table: tc.table, Fields: []schema.Field{strField("name", true), tc.field},
			}.WithTimestamps(false), `CREATE TABLE `+tc.table+` (id TEXT PRIMARY KEY, name TEXT NOT NULL, `+tc.field.Name+` `+tc.col+`)`)
			mustOK(ch.CreateOne(WithServerWrites(context.Background()), map[string]any{"name": "x", tc.field.Name: tc.value}))(t)
			got := queryOne[sql.NullString](t, conn, "SELECT "+tc.field.Name+" FROM "+tc.table+" LIMIT 1")
			wantTrue(t, got.Valid && got.String == tc.want, "%s = %v, want %s", tc.field.Name, got, tc.want)
		})
	}
}

func TestServerWritesKeepOwnerProtected(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Table: "sw_owned", Fields: []schema.Field{strField("user_id", true), strField("name")},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false), `CREATE TABLE sw_owned (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT)`)
	mustOK(ch.CreateOne(WithServerWrites(ctxWithUser("alice")), map[string]any{"name": "x", "user_id": "victim"}))(t)
	wantEq(t, queryOne[string](t, conn, "SELECT user_id FROM sw_owned LIMIT 1"), "alice", "user_id")
}

func TestServerWritesKeepTenantProtected(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Table: "sw_tenant", Fields: []schema.Field{strField("name")}, Scope: &entity.ScopeConfig{MultiTenant: true},
	}.WithTimestamps(false), `CREATE TABLE sw_tenant (id TEXT PRIMARY KEY, tenant_id TEXT, name TEXT)`)
	mustOK(ch.CreateOne(WithServerWrites(tenant.SetTenantID(context.Background(), "acme")), map[string]any{"name": "x", "tenant_id": "evil"}))(t)
	wantEq(t, queryOne[string](t, conn, "SELECT tenant_id FROM sw_tenant LIMIT 1"), "acme", "tenant_id")
}

func TestCreateOneStillSkipsHiddenByDefault(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Table: "sw_def", Fields: []schema.Field{strField("name", true), {Name: "secret_code", Type: schema.String, Hidden: true}},
	}.WithTimestamps(false), `CREATE TABLE sw_def (id TEXT PRIMARY KEY, name TEXT NOT NULL, secret_code TEXT)`)
	mustOK(ch.CreateOne(context.Background(), map[string]any{"name": "x", "secret_code": "LEAK"}))(t)
	var got sql.NullString
	_ = conn.QueryRow("SELECT secret_code FROM sw_def LIMIT 1").Scan(&got)
	wantTrue(t, !got.Valid || got.String != "LEAK", "hidden field leaked")
}

// --- SQLite graph, M2M, synthetic request, where tree, wirekey roundtrip & write gates ---

func sqliteGraphHandlers(t *testing.T) (userCRUD, commentCRUD, postCRUD *CrudHandler) {
	t.Helper()
	hs, _, _ := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("name", true)}}.WithTimestamps(false),
		entity.EntityConfig{Name: "comments", Table: "comments", Fields: []schema.Field{strField("post_id", true), strField("body", true)}}.WithTimestamps(false),
		entity.EntityConfig{
			Name: "posts", Table: "posts", Pagination: &entity.PaginationConfig{CursorField: "title"},
			Fields: []schema.Field{strField("title", true), strField("author_id", true)},
			Relations: []entity.Relation{
				entity.BelongsTo("author", "users", "author_id"),
				entity.HasMany("comments", "comments", "post_id"),
			},
		}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT NOT NULL)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT NOT NULL, body TEXT NOT NULL)`)
	return hs["users"], hs["comments"], hs["posts"]
}

func TestSQLiteRelatedCRUDGraph(t *testing.T) {
	userCRUD, commentCRUD, postCRUD := sqliteGraphHandlers(t)
	ctx := context.Background()
	authorID := mustOK(userCRUD.CreateOne(ctx, map[string]any{"name": "alice"}))(t)["id"].(string)

	firstID := mustOK(postCRUD.CreateOne(ctx, map[string]any{"title": "alpha", "author_id": authorID}))(t)["id"].(string)
	mustOK(commentCRUD.CreateOne(ctx, map[string]any{"post_id": firstID, "body": "excellent"}))(t)
	wantEq(t, mustOK(postCRUD.UpdateOne(ctx, firstID, map[string]any{"title": "alpha-updated"}))(t)["title"], any("alpha-updated"), "updated title")
	wantEq(t, mustOK(postCRUD.UpsertOne(ctx, map[string]any{"id": firstID, "title": "alpha-upserted", "author_id": authorID}))(t)["title"], any("alpha-upserted"), "upserted title")

	batch := mustOK(postCRUD.BatchCreateMany(ctx, []map[string]any{
		{"title": "beta", "author_id": authorID}, {"title": "gamma", "author_id": authorID},
	}))(t)
	batchIDs := []string{batch[0]["id"].(string), batch[1]["id"].(string)}
	batch = mustOK(postCRUD.BatchUpdateMany(ctx, batchIDs, []map[string]any{{"title": "beta-updated"}, {"title": "gamma-updated"}}))(t)
	wantEq(t, batch[1]["title"], any("gamma-updated"), "batch update")

	graph := mustOK(postCRUD.GetOne(ctx, firstID, []string{"author", "comments"}))(t)
	wantEq(t, graph["author"].(map[string]any)["name"], any("alice"), "eager author")
	children := graph["comments"].([]map[string]any)
	wantTrue(t, len(children) == 1 && children[0]["body"] == "excellent", "eager comments = %v", children)

	nested := mustOK(postCRUD.ListAll(ctx, ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpEq, Value: "alice"}}}))(t)
	wantEq(t, len(nested), 3, "nested rows")
	mustFail(postCRUD.ListAll(ctx, ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "unknown", Op: filter.OpEq, Value: "x"}}}))(t)

	p1 := cursorPageWithToken(t, postCRUD, "/posts?cursor=&limit=2", authorID)
	wantTrue(t, len(p1.Data) == 2 && p1.HasMore, "first page = %+v", p1)
	cursorPageOK(t, postCRUD, "/posts?cursor="+p1.Cursor+"&limit=2", authorID)

	wantEq(t, len(mustOK(postCRUD.BatchDeleteMany(ctx, batchIDs))(t)), 2, "batch delete")
	mustNoErr(t, postCRUD.DeleteOne(ctx, firstID))
	wantCountAll(t, postCRUD, ctx, ListOptions{}, 0)
}

func TestTypedQueryWhereNestedFiltersThroughARelation(t *testing.T) {
	userCRUD, _, postCRUD := sqliteGraphHandlers(t)
	ctx := context.Background()
	for name, titles := range map[string][]string{"alice": {"a1", "a2"}, "bob": {"b1"}} {
		id := mustOK(userCRUD.CreateOne(ctx, map[string]any{"name": name}))(t)["id"]
		for _, title := range titles {
			mustOK(postCRUD.CreateOne(ctx, map[string]any{"title": title, "author_id": id}))(t)
		}
	}
	type post struct {
		Title string `json:"title"`
	}
	by := func(field, value string) *TypedQuery[post] {
		return NewTypedQuery[post](postCRUD).WhereNested(NestedFilter{Relation: "author", Field: field, Op: filter.OpEq, Value: value})
	}
	found := mustOK(by("name", "bob").Find(ctx))(t)
	wantTrue(t, len(found) == 1 && found[0].Title == "b1", "bob's posts = %+v", found)
	wantEq(t, mustOK(by("name", "alice").Count(ctx))(t), 2, "alice's post count")
	wantEq(t, mustOK(by("name", "alice").DeleteAll(ctx))(t), 2, "deleted through the relation")
	wantEq(t, mustOK(NewTypedQuery[post](postCRUD).Count(ctx))(t), 1, "posts left")
	mustFail(by("unknown", "x").Find(ctx))(t)
	mustFail(by("unknown", "x").Count(ctx))(t)
}

func TestWidenDatesReachesNestedListsAndEmbeddedStructs(t *testing.T) {
	type step struct {
		Due time.Time `json:"due"`
	}
	type base struct {
		Opened time.Time `json:"opened"`
	}
	type task struct {
		base
		Steps  []step     `json:"steps"`
		Pair   [1]step    `json:"pair"`
		Closed *time.Time `json:"closed"`
		Hidden time.Time  `json:"-"`
		Count  int        `json:"count"`
		Named  []time.Time
	}
	const day, wide = "2024-01-02", "2024-01-02T00:00:00Z"
	in := map[string]any{
		"opened": day, "closed": day, "Hidden": day, "count": 3,
		"steps": []any{map[string]any{"due": day}, map[string]any{"due": "not a date"}},
		"pair":  []map[string]any{{"due": day}},
		"named": []any{day, 7},
	}
	want := map[string]any{
		"opened": wide, "closed": wide, "Hidden": day, "count": 3,
		"steps": []any{map[string]any{"due": wide}, map[string]any{"due": "not a date"}},
		"pair":  []any{map[string]any{"due": wide}},
		"named": []any{wide, 7},
	}
	if got := widenDates(in, reflect.TypeFor[*task]()); !reflect.DeepEqual(got, want) {
		t.Errorf("widened = %v\nwant      %v", got, want)
	}
	if in["opened"] != day {
		t.Error("widening wrote through to the caller's row")
	}
	if got := widenDates("2024-01-02", reflect.TypeFor[int]()); got != "2024-01-02" {
		t.Errorf("a non-time target was widened to %v", got)
	}
}

func TestSQLiteManyToManyNestedPredicate(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "m2m_tags", Table: "m2m_tags", Fields: []schema.Field{strField("label")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "m2m_posts", Table: "m2m_posts", Fields: []schema.Field{strField("title")},
			Relations: []entity.Relation{entity.ManyToMany("tags", "m2m_tags", "m2m_post_tags", "post_id", "tag_id")}}.WithTimestamps(false),
	}, `CREATE TABLE m2m_posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`,
		`CREATE TABLE m2m_tags (id TEXT PRIMARY KEY, label TEXT NOT NULL)`,
		`CREATE TABLE m2m_post_tags (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (post_id, tag_id))`)
	seedRows(t, conn, "m2m_posts", []map[string]any{{"id": "p1", "title": "tagged"}, {"id": "p2", "title": "plain"}})
	seedRows(t, conn, "m2m_tags", []map[string]any{{"id": "t1", "label": "go"}})
	seedRows(t, conn, "m2m_post_tags", []map[string]any{{"post_id": "p1", "tag_id": "t1"}})
	rows := mustOK(hs["m2m_posts"].ListAll(context.Background(), ListOptions{
		NestedFilters: []NestedFilter{{Relation: "tags", Field: "label", Op: filter.OpEq, Value: "go"}},
	}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["id"] == "p1", "m2m rows = %v", rows)
}

func TestSyntheticRequestMatchesHTTPTest(t *testing.T) {
	ctx := context.WithValue(context.Background(), scopedReaderKey{}, true)
	got, want := syntheticRequest(ctx, http.MethodGet, "/"), httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range []struct {
		field     string
		got, want any
	}{
		{"Method", got.Method, want.Method}, {"URL", got.URL.String(), want.URL.String()},
		{"RequestURI", got.RequestURI, want.RequestURI}, {"Proto", got.Proto, want.Proto},
		{"ProtoMajor", got.ProtoMajor, want.ProtoMajor}, {"ProtoMinor", got.ProtoMinor, want.ProtoMinor},
		{"Host", got.Host, want.Host}, {"RemoteAddr", got.RemoteAddr, want.RemoteAddr},
		{"Body", got.Body, want.Body}, {"ContentLength", got.ContentLength, want.ContentLength},
		{"Close", got.Close, want.Close}, {"TLS", got.TLS == nil, want.TLS == nil},
		{"Header", len(got.Header), len(want.Header)}, {"Header nil", got.Header == nil, want.Header == nil},
	} {
		wantEq(t, c.got, c.want, c.field)
	}
	wantTrue(t, inProcess(got) && inScopedReader(got.Context()), "lost mark or context")
	wantTrue(t, testing.AllocsPerRun(100, func() { syntheticRequest(ctx, http.MethodGet, "/") }) <= 6, "too many allocs")
}

func listWhere(t *testing.T, ch *CrudHandler, userID, whereJSON string) []map[string]any {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, "/onotes?where="+url.QueryEscape(whereJSON), nil, withCtx(func(context.Context) context.Context { return signedIn(userID) }))
	wantStatus(t, rec, http.StatusOK)
	return decodeListResponse(t, rec.Body.String()).Data
}

func TestWhereTree_CannotWidenOwnerScope(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	rows := listWhere(t, ch, "alice", `{"or":[{"field":"title","value":"Alpha"},{"field":"title","value":"Beta"}]}`)
	wantTrue(t, len(rows) == 1 && rows[0]["title"] == "Alpha", "SECURITY: OR widened scope: %v", rows)
}

func TestWhereTree_FiltersWithinScope(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	wantEq(t, len(listWhere(t, ch, "alice", `{"field":"title","value":"Beta"}`)), 0, "bob's row")
	rows := listWhere(t, ch, "alice", `{"field":"title","value":"Alpha"}`)
	wantTrue(t, len(rows) == 1 && rows[0]["title"] == "Alpha", "alice's row = %v", rows)
}

func TestWhereTree_InvalidReturns400(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	for _, bad := range []string{`{"field":"nope","value":"x"}`, `{"field":"title","op":"regex","value":"x"}`, `{"field":`} {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/onotes?where="+url.QueryEscape(bad), nil, withCtx(func(context.Context) context.Context { return signedIn("alice") }))
		wantStatus(t, rec, http.StatusBadRequest)
	}
}

func TestWireName_RoundTripsBothCasings(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{
		Table: "posts", Fields: []schema.Field{{Name: "body_text", Type: schema.String, WireName: "content"}, intField("author_id")},
	}.WithTimestamps(false))
	for _, jc := range []JSONCase{CaseCamel, CaseSnake} {
		ch := &CrudHandler{Entity: ent, JSONCase: jc}
		out := ch.convertMapKeys(map[string]any{"body_text": "x", "author_id": 1})
		_, hasContent := out["content"]
		_, hasRaw := out["body_text"]
		wantTrue(t, hasContent && !hasRaw, "case %v out = %v", jc, out)
		in := ch.unconvertMapKeys(map[string]any{"content": "y"})
		_, hasCol := in["body_text"]
		wantTrue(t, hasCol, "case %v in = %v", jc, in)
		wantEq(t, len(ch.unconvertMapKeys(map[string]any{"totally_unknown": 1})), 1, "unknown passthrough")
	}
}

type writeGateOwnerKey struct{}

func writeGateHandler(t *testing.T, cfg entity.EntityConfig) *CrudHandler {
	t.Helper()
	cfg.Name = "projects"
	ch, _ := camelHandler(t, cfg)
	return ch
}

func installWriteGateOwnerExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) { v, ok := ctx.Value(writeGateOwnerKey{}).(string); return v, ok })
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func TestWriteGatesAskDeciderPerRecord(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Fields:   []schema.Field{strField("name")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "projects:read", Update: "projects:update", Delete: "projects:delete"}},
	})
	policy := newPolicyGranting(t, "member", "projects:read", "projects:update", "projects:delete")
	mustNoErr(t, policy.Grant("editor", "projects:read", "projects:update"))
	deny := func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.ID == "denied" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	member := access.WithDecider(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"member"}), deny)
	wantTrue(t, ch.CanUpdateRecordScoped(member, "ok") && ch.CanDeleteRecordScoped(member, "ok"), "member ok")
	wantTrue(t, !ch.CanUpdateRecordScoped(member, "denied") && !ch.CanDeleteRecordScoped(member, "denied"), "member denied")
	editor := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"})
	wantTrue(t, ch.CanUpdateRecordScoped(editor, "ok") && !ch.CanDeleteRecordScoped(editor, "ok"), "editor perms")
}

func TestCreateGateAsksCreate(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Fields:   []schema.Field{strField("name")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Create: "projects:create", Update: "projects:update"}},
	})
	policy := newPolicyGranting(t, "maker", "projects:create")
	mustNoErr(t, policy.Grant("editor", "projects:update"))
	maker := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"maker"})
	wantTrue(t, ch.CanCreateScoped(maker), "maker create")
	wantTrue(t, !ch.CanCreateScoped(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"})), "editor create")
	wantTrue(t, !ch.CanCreateScoped(access.WithDecider(maker, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionDeny
	})), "denied create")
}

func TestWriteGatesRequireScope(t *testing.T) {
	owned := writeGateHandler(t, entity.EntityConfig{Fields: []schema.Field{strField("name"), strField("owner_id")}, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}})
	wantTrue(t, !owned.CanUpdateRecordScoped(context.Background(), "x") && !owned.CanDeleteRecordScoped(context.Background(), "x"), "no owner")
	installWriteGateOwnerExtractor(t)
	wantTrue(t, owned.CanDeleteRecordScoped(context.WithValue(context.Background(), writeGateOwnerKey{}, "u1"), "x"), "with owner")

	tenanted := writeGateHandler(t, entity.EntityConfig{Fields: []schema.Field{strField("name")}, Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Public: true}})
	wantTrue(t, !tenanted.CanUpdateRecordScoped(context.Background(), "x"), "no tenant")
	wantTrue(t, tenanted.CanUpdateRecordScoped(tenant.SetTenantID(context.Background(), "t1"), "x"), "with tenant")
	wantTrue(t, !writeGateHandler(t, entity.EntityConfig{Fields: []schema.Field{strField("name")}}).CanUpdateRecordScoped(context.Background(), "x"), "anonymous default")
}

func TestUpdateTargetIsTheRowAnUpdateWrites(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Scope:    &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "projects:all", MultiTenant: true, SoftDelete: true},
		Fields:   []schema.Field{strField("user_id"), strField("tenant_id"), strField("name"), {Name: "deleted_at", Type: schema.Timestamp}},
		Exposure: &entity.ExposureConfig{ReadScope: &entity.ReadScopeConfig{Unrestricted: "projects:hidden", Filter: []entity.RowPredicate{{Field: "name", Value: "shown"}}}},
	})
	mustExec(t, ch.DB, `CREATE TABLE projects (id TEXT PRIMARY KEY, user_id TEXT, tenant_id TEXT, name TEXT, deleted_at TEXT)`)
	mustExec(t, ch.DB, `INSERT INTO projects VALUES ('shown','ana','acme','shown',NULL),('hidden','ana','acme','hidden',NULL),('ben','ben','acme','shown',NULL),('globex','ana','globex','shown',NULL),('deleted','ana','acme','shown','2026-01-01T00:00:00Z')`)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).Result["name"] = "of a hook"
		return nil
	})
	installWriteGateOwnerExtractor(t)
	owned := context.WithValue(access.WithRoles(access.WithPolicy(t.Context(), newPolicyGranting(t, "reader", "projects:all")), []string{"reader"}), writeGateOwnerKey{}, "ana")
	ctx := WithReadHooks(tenant.SetTenantID(owned, "acme"))
	for id, name := range map[string]string{"shown": "shown", "hidden": "hidden", "ben": "", "globex": "", "deleted": "", "none": ""} {
		row, err := ch.UpdateTarget(ctx, id)
		_, updateErr := ch.UpdateOne(ctx, id, map[string]any{"name": name})
		wantTrue(t, IsNotFound(err) == IsNotFound(updateErr) && (err == nil) == (name != ""), "%s: %v vs %v", id, err, updateErr)
		if err == nil {
			wantEq(t, row["name"], any(name), id+" name")
		}
	}
	for what, badCtx := range map[string]context.Context{"no owner": tenant.SetTenantID(t.Context(), "acme"), "no tenant": owned} {
		_, err := ch.UpdateTarget(badCtx, "shown")
		wantTrue(t, err != nil && !IsNotFound(err), "%s: %v", what, err)
	}
}

// --- Write sweep ---

func TestNotNullColumnOtherRelationIsNotOurs(t *testing.T) {
	wantEq(t, notNullColumn("inv", `ERROR: null value in column "title" of relation "other" violates not-null constraint (SQLSTATE 23502)`), "", "other relation")
}

func TestHookWriteDuringRestoreRecordsItsOwnOperation(t *testing.T) {
	ch, conn := setupSoftDeleteWorld(t)
	seedInvoice(t, conn, "a1", "alice", "2026-01-01T00:00:00Z")
	var ops []string
	nested := false
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		ops = append(ops, AuditOperationFor(ctx, "invoices", "a1"))
		if nested {
			return nil
		}
		nested = true
		_, err := ch.UpdateOne(ctx, "a1", map[string]any{"title": "touched by a hook"})
		return err
	})
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	wantDeepEq(t, ops, []string{"restore", ""}, "audit ops")
}

func TestRestoreUpdatePinnedToTrashedRow(t *testing.T) {
	ch, conn := setupSoftDeleteWorld(t)
	seedInvoice(t, conn, "a1", "alice", "2026-01-01T00:00:00Z")
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
		tx, ok := db.TxFromContext(ctx)
		wantTrue(t, ok, "restore hook outside tx")
		_, err := tx.ExecContext(ctx, `UPDATE invoices SET deleted_at = NULL WHERE id = 'a1'`)
		return err
	})
	wantTrue(t, errors.Is(ch.RestoreOne(ctxWithUser("alice"), "a1"), errNotFound), "want errNotFound")
}

func TestRestoreBeforeUpdateHookVetoes(t *testing.T) {
	ch, conn := setupSoftDeleteWorld(t)
	seedInvoice(t, conn, "a1", "alice", "2026-01-01T00:00:00Z")
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return errors.New("retention policy") })
	mustErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	wantTrue(t, !rowDeletedAt(t, conn, "invoices", "a1"), "vetoed restore cleared deleted_at")
}

func TestAuditOperationNamesOnlyItsRecord(t *testing.T) {
	ch, conn := setupSoftDeleteWorld(t)
	seedInvoice(t, conn, "a1", "alice", "2026-01-01T00:00:00Z")
	var otherID, otherEntity string
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		otherID, otherEntity = AuditOperationFor(ctx, "invoices", "a2"), AuditOperationFor(ctx, "notes", "a1")
		return nil
	})
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	wantTrue(t, otherID == "" && otherEntity == "", "override leaked: %q %q", otherID, otherEntity)
}

func TestServerWritesRestoreAndPurgeSkipPermission(t *testing.T) {
	ch, conn := setupSoftDeleteWorld(t)
	ch.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write", Delete: "invoices:delete"}}
	seedInvoice(t, conn, "r1", "alice", "2026-01-01T00:00:00Z")
	seedInvoice(t, conn, "p1", "alice", "2026-01-01T00:00:00Z")
	ctx := WithServerWrites(access.WithRoles(access.WithPolicy(ctxWithUser("alice"), access.NewRolePolicy()), []string{"member"}))
	mustNoErr(t, ch.RestoreOne(ctx, "r1"))
	mustNoErr(t, ch.PurgeOne(ctx, "p1"))
}

func TestHookSetStorageKeySkipsProvenance(t *testing.T) {
	ch, conn := provWorld(t)
	if ch.Hooks == nil {
		ch.Hooks = hook.NewHookRegistry()
	}
	const key = "uploads/prov_media/photo/hook_set.png"
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error { data.(map[string]any)["photo"] = key; return nil })
	mustOK(ch.CreateOne(ctxWithUser("u1"), map[string]any{"id": "h1", "caption": "c"}))(t)
	wantEq(t, provCol(t, conn, "h1", "photo"), key, "photo")
}

func TestBeforeHooksSeeCoercedNumbers(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{Name: "stock", Table: "stock", Fields: []schema.Field{intField("qty")}}.WithTimestamps(false),
		`CREATE TABLE stock (id TEXT PRIMARY KEY, qty INTEGER)`)
	ch.Hooks = hook.NewHookRegistry()
	var seen []any
	record := func(_ context.Context, data any) error { seen = append(seen, data.(map[string]any)["qty"]); return nil }
	ch.Hooks.RegisterHook(hook.BeforeCreate, record)
	ch.Hooks.RegisterHook(hook.BeforeUpdate, record)
	id, _ := ch.rowID(mustOK(ch.CreateOne(context.Background(), map[string]any{"qty": "5"}))(t))
	mustOK(ch.UpdateOne(context.Background(), id, map[string]any{"qty": "7"}))(t)
	wantEq(t, len(seen), 2, "hooks ran")
	for i, v := range seen {
		_, isText := v.(string)
		wantTrue(t, !isText, "hook %d saw qty as text %q", i, v)
	}
}

func TestCreateWithoutTenantIsRefused(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "mt", Table: "mt", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{strField("body")},
	}.WithTimestamps(false), `CREATE TABLE mt (id TEXT PRIMARY KEY, tenant_id TEXT, body TEXT)`)
	ctx := context.Background()
	err := ch.inTx(ctx, func(ctx context.Context, ch *CrudHandler) error {
		_, err := ch.doCreate(ctx, syntheticRequest(ctx, "POST", "/"), map[string]any{"id": "o1", "body": "orphan"})
		return err
	})
	_, ok := errors.AsType[*tenantMissingError](err)
	wantTrue(t, ok, "err = %v, want tenantMissingError", err)
}

func fkWorld(t *testing.T) func(body string) *httptest.ResponseRecorder {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("orders", "orders", "user_id", []schema.Field{strField("user_id", true)}, func(c *entity.EntityConfig) { c.Scope.SoftDelete = true }),
		makeEntityConfig("items", "items", "user_id", []schema.Field{strField("id"), strField("user_id", true), strField("order_id"), strField("ghost_id"), strField("label")}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.BelongsTo("order", "orders", "order_id"), entity.BelongsTo("ghost", "ghosts", "ghost_id")}
		}),
	}, `CREATE TABLE orders (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, deleted_at TEXT)`,
		`CREATE TABLE items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, order_id TEXT, ghost_id TEXT, label TEXT)`)
	seedRows(t, conn, "orders", []map[string]any{{"id": "o-live", "user_id": "alice"}, {"id": "o-gone", "user_id": "alice", "deleted_at": "2026-01-01T00:00:00Z"}})
	return func(body string) *httptest.ResponseRecorder {
		return doHTTP(t, hs["items"].Create(), http.MethodPost, "/items", body, asUser("alice"))
	}
}

func TestBelongsToNullKeyIsNotLookedUp(t *testing.T) {
	wantStatus(t, fkWorld(t)(`{"id":"i1","label":"x","order_id":null}`), http.StatusCreated)
}

func TestBelongsToUnregisteredTargetIsSkipped(t *testing.T) {
	wantStatus(t, fkWorld(t)(`{"id":"i1","label":"x","order_id":"o-live","ghost_id":"g1"}`), http.StatusCreated)
}

func TestBelongsToSoftDeletedTargetIsRefused(t *testing.T) {
	post := fkWorld(t)
	wantStatus(t, post(`{"id":"i1","label":"x","order_id":"o-gone"}`), http.StatusNotFound)
	wantStatus(t, post(`{"id":"i2","label":"x","order_id":"o-live"}`), http.StatusCreated)
}

func TestUpdateKeepsTenantColumn(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "mt", Table: "mt", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{strField("body")},
	}.WithTimestamps(false), `CREATE TABLE mt (id TEXT PRIMARY KEY, tenant_id TEXT, body TEXT)`)
	seedRows(t, conn, "mt", []map[string]any{{"id": "r1", "tenant_id": "t-a", "body": "b"}})
	mustOK(ch.UpdateOne(WithServerWrites(tenant.SetTenantID(context.Background(), "t-a")), "r1", map[string]any{"body": "c", "tenant_id": "t-b"}))(t)
	wantEq(t, queryOne[string](t, conn, `SELECT tenant_id FROM mt WHERE id = 'r1'`), "t-a", "tenant_id")
}

func TestCrossOwnerReadCannotCascadeIntoForeignRow(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}, strField("post_id"), strField("body"),
		}}.WithTimestamps(false),
		entity.EntityConfig{
			Name: "posts", Table: "posts",
			Scope:     &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "posts:read:all"},
			Fields:    []schema.Field{strField("user_id", true), strField("title")},
			Relations: []entity.Relation{entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true)},
		}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`)
	installOwnerExtractor(t)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p-alice", "user_id": "alice", "title": "hers"}})
	policy := newPolicyGranting(t, "auditor", "posts:read:all")
	ctx := access.WithRoles(access.WithPolicy(ctxWithUser("bob"), policy), []string{"auditor"})
	mustOK(hs["posts"].GetOne(ctx, "p-alice", nil))(t)
	_, err := hs["posts"].UpdateOne(ctx, "p-alice", map[string]any{"notes": []any{map[string]any{"body": "planted"}}})
	wantTrue(t, errors.Is(err, errNotFound), "err = %v, want errNotFound", err)
	wantEq(t, rowCount(t, conn, "notes"), 0, "notes count")
}

func TestRunTransitionUpdateSkipsRowDeletedMidMove(t *testing.T) {
	ch, conn := statesScopedWorld(t, &entity.ScopeConfig{SoftDelete: true}, "deleted_at TEXT")
	seedStateInvoice(t, conn, "i1", "open", nil)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
		tx, ok := db.TxFromContext(ctx)
		wantTrue(t, ok, "move hook outside tx")
		_, err := tx.ExecContext(ctx, `UPDATE invoices SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = 'i1'`)
		return err
	})
	mustFail(ch.RunTransition(context.Background(), "i1", "pay"))(t)
	status, _ := readStateInvoice(t, conn, "i1")
	wantEq(t, status, "open", "status after deleted mid-move")
}

func TestCrossOwnerReadCannotMoveForeignRow(t *testing.T) {
	ddl := `CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT DEFAULT 'draft',
		amount INTEGER, paid_on TEXT, created_at TEXT, updated_at TEXT, user_id TEXT)`
	ch, conn := statesWorldDDL(t, ddl, func(c *entity.EntityConfig) {
		c.Scope = &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "invoices:read:all"}
		c.Fields = append(c.Fields, strField("user_id"))
	})
	seedStateInvoice(t, conn, "i1", "open", nil)
	mustExec(t, conn, `UPDATE invoices SET user_id = 'alice' WHERE id = 'i1'`)
	policy := newPolicyGranting(t, "auditor", "invoices:read:all", "invoices:update")
	ctx := access.WithRoles(access.WithPolicy(ctxWithUser("bob"), policy), []string{"auditor"})
	mustOK(ch.GetOne(ctx, "i1", nil))(t)
	_, err := ch.RunTransition(ctx, "i1", "pay")
	wantTrue(t, errors.Is(err, errNotFound), "move err = %v, want errNotFound", err)
	status, _ := readStateInvoice(t, conn, "i1")
	wantEq(t, status, "open", "status untouched")
}

func TestTransitionRouteHidesRowLeavingReadScope(t *testing.T) {
	ch, conn := statesWorld(t, func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{
			Filter: []entity.RowPredicate{{Field: "status", Value: "open"}},
		}}
	})
	seedStateInvoice(t, conn, "i1", "open", nil)
	rec := doHTTP(t, ch.Transition(), http.MethodPost, "/invoices/i1/transitions/pay", nil,
		withHeader("Content-Type", "application/json"), withPathID("i1"), withPathVal("key", "pay"))
	wantStatus(t, rec, http.StatusOK)
	wantTrue(t, !strings.Contains(rec.Body.String(), "row i1"), "hidden row leaked: %s", rec.Body.String())
}

func TestStateOverrideUpdateAuditsItsOperation(t *testing.T) {
	ch, conn := statesWorld(t)
	ch.Entity.MarkAudited()
	seedStateInvoice(t, conn, "i1", "open", nil)
	ch.Hooks = hook.NewHookRegistry()
	var op string
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error { op = AuditOperationFor(ctx, "invoices", "i1"); return nil })
	mustOK(ch.UpdateOne(WithStateOverride(context.Background(), "repair"), "i1", map[string]any{"status": "paid"}))(t)
	wantEq(t, op, "state_override", "audit op")
}

func TestUpsertRefusesScriptMediaURL(t *testing.T) {
	ch, conn := provWorld(t)
	mustFail(ch.UpsertOne(WithServerWrites(ctxWithUser("u1")), map[string]any{"id": "x1", "photo": "javascript:alert(1)"}))(t)
	wantEq(t, provCol(t, conn, "x1", "photo"), "<no row>", "photo after refused upsert")
}

func TestUpsertRefusesInexactIncrementKey(t *testing.T) {
	ch, _ := newTestHandler(t, makeEntityConfig("counter_items", "counter_items", "", []schema.Field{
		{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title"),
	}), `CREATE TABLE counter_items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT)`)
	_, err := ch.UpsertOne(context.Background(), map[string]any{"id": float64(1 << 60), "title": "t"})
	wantValErr(t, err)
}

func TestUpsertHookFilledBlankIsKept(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{Name: "stock", Table: "stock", Fields: []schema.Field{strField("id"), intField("qty")}}.WithTimestamps(false),
		`CREATE TABLE stock (id TEXT PRIMARY KEY, qty INTEGER)`)
	seedRows(t, conn, "stock", []map[string]any{{"id": "s1", "qty": 1}})
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error { data.(map[string]any)["qty"] = 5; return nil })
	mustOK(ch.UpsertOne(context.Background(), map[string]any{"id": "s1", "qty": ""}))(t)
	qty := queryOne[sql.NullInt64](t, conn, `SELECT qty FROM stock WHERE id = 's1'`)
	wantTrue(t, qty.Valid && qty.Int64 == 5, "qty = %v, want 5", qty)
}

func TestUpsertThatWritesNothingIsSilent(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{Name: "stock", Table: "stock", Fields: []schema.Field{strField("id"), intField("qty")}}.WithTimestamps(false),
		`CREATE TABLE stock (id TEXT PRIMARY KEY, qty INTEGER)`)
	seedRows(t, conn, "stock", []map[string]any{{"id": "s1", "qty": 1}})
	ch.Hooks = hook.NewHookRegistry()
	ran := 0
	count := func(context.Context, any) error { ran++; return nil }
	ch.Hooks.RegisterHook(hook.AfterCreate, count)
	ch.Hooks.RegisterHook(hook.AfterUpdate, count)
	bus := event.NewEventBus()
	ch.Events = bus
	got := make(chan event.Event, 4)
	for _, typ := range []string{event.EntityCreated, event.EntityUpdated} {
		t.Cleanup(bus.Subscribe(typ, func(_ context.Context, ev event.Event) error { got <- ev; return nil }))
	}
	mustOK(ch.UpsertOne(context.Background(), map[string]any{"id": "s1"}))(t)
	wantEq(t, ran, 0, "no-op upsert After hooks")
	select {
	case ev := <-got:
		t.Fatalf("no-op upsert announced %v", ev.Data)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestCascadeLinkOntoUnreachableTargetIsNotFound(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "status": "published", "body": "PUB"}})
	off := false
	ch.Registry.(stubRegistry).byName["notes"].Config.Exposure.CRUD = &off
	wantStatus(t, sendPosts(ch, http.MethodPost, "/posts", "", `{"title":"t","tagged":["n1"]}`), http.StatusNotFound)
}

func TestCascadeLinkRefusesInexactIntID(t *testing.T) {
	target := entity.Define("counters", entity.EntityConfig{Table: "counters", Fields: []schema.Field{intField("id")}}.WithTimestamps(false))
	mustFail(coerceLinkPK(nil, target, "id", "tagged.0", float64(1<<60)))(t)
	wantEq(t, mustOK(coerceLinkPK(nil, target, "id", "tagged.0", float64(7)))(t), any(int64(7)), "7.0")
}

func setupStrictInputPosts(t *testing.T, strict bool) *CrudHandler {
	t.Helper()
	db := setupDB(t,
		`CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body_text TEXT, custom_col TEXT, secret_note TEXT,
			author_id TEXT, secret_author_id TEXT, created_at TEXT, updated_at TEXT)`)
	cfg := publicEntity("posts",
		strField("title", true),
		schema.Field{Name: "body_text", Type: schema.Text},
		schema.Field{Name: "custom_col", Type: schema.String, WireName: "customWire"},
		schema.Field{Name: "secret_note", Type: schema.String, Hidden: true},
		strField("author_id"),
		schema.Field{Name: "secret_author_id", Type: schema.String, Hidden: true},
	)
	cfg.StrictInput = strict
	cfg.Relations = []entity.Relation{
		{Name: "author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}, CascadeWrite: true},
		{Name: "reviewer", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}, CascadeWrite: false},
		{Name: "secret_author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"secret_author_id"}, CascadeWrite: true, Hidden: true},
	}
	posts, reg := entity.Define("posts", cfg), newTestRegistry(t)
	reg.add(t, entity.Define("authors", publicEntity("authors", strField("name", true))))
	reg.add(t, posts)
	ch := NewCrudHandler(posts, db).WithJSONCase(CaseCamel)
	ch.Registry = reg
	return ch
}

func wantStrict(t *testing.T, rec *httptest.ResponseRecorder, reason, names string) {
	t.Helper()
	wantStatus(t, rec, http.StatusBadRequest)
	if got := decodeJSON[map[string]any](t, rec)["reason"]; got != reason {
		t.Fatalf("reason = %q, want %q (body=%s)", got, reason, rec.Body.String())
	}
	if names != "" && !strings.Contains(rec.Body.String(), `\"`+names+`\"`) {
		t.Fatalf("error body %s should name %s", rec.Body.String(), names)
	}
}

func TestStrictInputOffKeepsLenientBehavior(t *testing.T) {
	ch := setupStrictInputPosts(t, false)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/posts", `{"title":"hi","titel":"ignored"}`), http.StatusCreated)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts?page=abc&limit=-5&offset=nope", nil), http.StatusOK)
}

func TestStrictInputLeavesInProcessWritesLenient(t *testing.T) {
	ch := setupStrictInputPosts(t, true)
	row, err := ch.CreateOne(t.Context(), map[string]any{
		"title": "hi", "titel": "ignored", "author": map[string]any{"name": "Ada", "nmae": "ignored"},
	})
	mustNoErr(t, err)
	_, err = ch.UpdateOne(t.Context(), row["id"].(string), map[string]any{"title": "ho", "titel": "ignored"})
	mustNoErr(t, err)
}

func TestStrictInputRejectsUnknownBodyFields(t *testing.T) {
	ch := setupStrictInputPosts(t, true)
	post := func(t *testing.T, payload string) *httptest.ResponseRecorder {
		t.Helper()
		return doHTTP(t, ch.Create(), http.MethodPost, "/posts", payload)
	}
	rec := post(t, `{"title":"hello","bodyText":"world","_csrf":"tok","author":{"name":"Ada"}}`)
	wantStatus(t, rec, http.StatusCreated)
	id, _ := decodeSingleResponse(t, rec.Body.Bytes())["id"].(string)

	t.Run("create typos hidden and wire names", func(t *testing.T) {
		wantStrict(t, post(t, `{"title":"hello","titel":"typo"}`), "unknown_field", "titel")
		for _, payload := range []string{
			`{"title":"hello","secretNote":"probe"}`,
			`{"title":"hello","secretAuthor":{"name":"Ghost"}}`,
			`{"title":"hello","secretAuthor":null}`,
			`{"title":"hello","secret_author":null}`,
			`{"title":"hello","reviewer":{"name":"Bob"}}`,
			`{"title":"hello","BodyText":"wrong-case"}`,
			`{"title":"hello","custom_col":"bypassed-wirename"}`,
			`{"title":"hello","customCol":"bypassed-wirename"}`,
		} {
			wantStrict(t, post(t, payload), "unknown_field", "")
		}
		wantStatus(t, post(t, `{"title":"hello","customWire":"ok"}`), http.StatusCreated)
	})

	t.Run("update cascade batch and multipart", func(t *testing.T) {
		wantStrict(t, doHTTP(t, ch.Update(), http.MethodPatch, "/posts/"+id, `{"title":"updated","boddy":"typo"}`, withPathID(id)), "unknown_field", "")
		wantStrict(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/posts/_batch", `{"items":[{"title":"ok","bogus":1}]}`), "batch_item", "bogus")
		wantStrict(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/posts/_batch", `{"items":[{"id":"`+id+`","title":"ok","extra":1}]}`), "batch_item", "extra")
		wantStrict(t, post(t, `{"title":"hello","author":{"name":"Grace","nmae":"typo"}}`), "validation_failed", "")
		wantStrict(t, post(t, `{"title":"hello","author":{"name":"Grace","_csrf":"nested-not-allowed"}}`), "validation_failed", "")
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("title", "from-form")
		_ = mw.WriteField("typo_field", "bad")
		_ = mw.Close()
		wantStrict(t, doHTTP(t, ch.Create(), http.MethodPost, "/posts", buf.Bytes(), withHeader("Content-Type", mw.FormDataContentType())), "unknown_field", "")
	})
}

func TestStrictInputRejectsMalformedPagination(t *testing.T) {
	ch := setupStrictInputPosts(t, false).WithStrictInput()
	for _, tc := range []struct{ query, reason string }{
		{"?page=0", "invalid_pagination"},
		{"?page=-1", "invalid_pagination"},
		{"?page=abc", "invalid_pagination"},
		{"?page=", "invalid_pagination"},
		{"?page=+1", "invalid_pagination"},
		{"?limit=0", "invalid_pagination"},
		{"?limit=-5", "invalid_pagination"},
		{"?limit=abc", "invalid_pagination"},
		{"?limit=", "invalid_pagination"},
		{"?per_page=0", "invalid_pagination"},
		{"?per_page=abc", "invalid_pagination"},
		{"?offset=-1", "invalid_offset"},
		{"?offset=abc", "invalid_offset"},
		{"?offset=", "invalid_offset"},
		{"?offset=+2", "invalid_offset"},
		// Huge all-digit page still reports offset_too_large from requireBoundedOffset.
		{"?page=99999999999999999999999999", "offset_too_large"},
		// Overflowing page suppressed by offset or cursor is still rejected.
		{"?offset=0&page=99999999999999999999999999", "invalid_pagination"},
		{"?cursor=&page=99999999999999999999999999", "invalid_pagination"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			wantStrict(t, doHTTP(t, ch.List(), http.MethodGet, "/posts"+tc.query, nil), tc.reason, "")
		})
	}
	for _, q := range []string{"", "?page=1&limit=10", "?per_page=5", "?offset=0&limit=5"} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts"+q, nil), http.StatusOK)
	}
	stream := func(w http.ResponseWriter, r *http.Request) {
		ch.ServeStreamingList(r.Context(), w, r, ch.VisibleFields(), nil, nil, nil, 1, 20, nil)
	}
	wantStrict(t, doHTTP(t, stream, http.MethodGet, "/posts?offset=bad", nil), "invalid_offset", "")
}

func TestStrictInputCaseSnakeAndMCPSchema(t *testing.T) {
	cfg := publicEntity("notes", strField("body_text"))
	cfg.StrictInput = true
	ent := entity.Define("notes", cfg)
	ch := NewCrudHandler(ent, setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, body_text TEXT, created_at TEXT, updated_at TEXT)`)).WithJSONCase(CaseSnake)
	wantStrict(t, doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{"bodyText":"nope"}`), "unknown_field", "")
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{"body_text":"ok"}`), http.StatusCreated)

	// MCP write schema sets additionalProperties: false when StrictInput is on and no visible CascadeWrite exists.
	if ap, ok := writeToolSchema(ent, nil)["additionalProperties"].(bool); !ok || ap {
		t.Fatalf("writeToolSchema additionalProperties = %v, want false", writeToolSchema(ent, nil)["additionalProperties"])
	}
}

func TestStrictCreateToolAndCascades(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	open := strictTools(t, false)
	if _, err := open.CallTool(ctx, "posts_create", map[string]any{"title": "a", "author": map[string]any{"name": "Ada"}}); err != nil {
		t.Errorf("nested create through a visible cascade: %v", err)
	}
	if _, err := open.CallTool(ctx, "posts_create", map[string]any{"title": "a", "titel": "b"}); err == nil {
		t.Error("the route accepted an unknown argument on an entity with a visible cascade")
	}

	closed := strictTools(t, true)
	if _, err := closed.CallTool(ctx, "posts_create", map[string]any{"title": "a"}); err != nil {
		t.Errorf("plain create: %v", err)
	}
	_, err := closed.CallTool(ctx, "posts_create", map[string]any{"title": "a", "author": map[string]any{"name": "Ada"}})
	if err == nil || !strings.Contains(err.Error(), `unknown argument "author"`) {
		t.Errorf("nested create through a hidden cascade = %v, want the schema to refuse author", err)
	}
}

func strictTools(t *testing.T, hideAuthor bool) *mcp.Server {
	t.Helper()
	ch := setupStrictInputPosts(t, true)
	for i := range ch.Entity.Config.Relations {
		if ch.Entity.Config.Relations[i].Name == "author" {
			ch.Entity.Config.Relations[i].Hidden = hideAuthor
		}
	}
	r, srv := router.New(), mcp.NewServer()
	RegisterCrudRoutes(r, ch, "/posts")
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	return srv
}
