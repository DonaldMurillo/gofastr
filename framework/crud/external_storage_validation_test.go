package crud_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func openUnmanagedHandler(t *testing.T, table, ddl string, seeds []string, cfg entity.EntityConfig) (*crud.CrudHandler, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	for _, q := range seeds {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Table = table
	if cfg.Exposure == nil {
		cfg.Exposure = &entity.ExposureConfig{Public: true}
	}
	def := entity.Define(table, cfg)
	def.SetDB(db)
	return crud.NewCrudHandler(def, db).WithJSONCase(crud.CaseSnake), db
}

func TestCountAllRefusesWhatListAllRefuses(t *testing.T) {
	h, _ := openUnmanagedHandler(t, "gauges",
		`CREATE TABLE gauges (id TEXT PRIMARY KEY, at TEXT NOT NULL, n INTEGER, secret TEXT)`,
		[]string{`INSERT INTO gauges (id, at, n, secret) VALUES ('g1', '2026-03-03 10:00:00', 1, 's')`},
		entity.EntityConfig{
			Unmanaged: true,
			Fields: []schema.Field{
				{Name: "at", Type: schema.Timestamp, Required: true},
				{Name: "n", Type: schema.Int},
				{Name: "secret", Type: schema.String, Hidden: true},
			},
		}.WithTimestamps(false))
	for name, opts := range map[string]crud.ListOptions{
		"search without SearchFields": {Search: "x"},
		"filter on a Hidden field":    {Filters: []filter.ParsedFilter{{Field: "secret", Op: filter.OpEq, Value: "s"}}},
		"mistyped filter value":       {Filters: []filter.ParsedFilter{{Field: "n", Op: filter.OpEq, Value: "abc"}}},
		"legacy timestamp compare":    {Filters: []filter.ParsedFilter{{Field: "at", Op: filter.OpGt, Value: "2026-03-03 09:00:00"}}},
	} {
		if _, err := h.ListAll(t.Context(), opts); err == nil {
			t.Errorf("%s: ListAll accepted it", name)
		}
		if _, err := h.CountAll(t.Context(), opts); err == nil {
			t.Errorf("%s: CountAll accepted it", name)
		}
	}
	control := crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "n", Op: filter.OpEq, Value: "1"}}}
	if _, err := h.ListAll(t.Context(), control); err != nil {
		t.Fatalf("control ListAll: %v", err)
	}
	if n, err := h.CountAll(t.Context(), control); err != nil || n != 1 {
		t.Fatalf("control CountAll = %d, %v; want 1", n, err)
	}
}

func TestJSONCaseAssignedAfterConstruction(t *testing.T) {
	h, _ := openUnmanagedHandler(t, "things",
		`CREATE TABLE things (id TEXT PRIMARY KEY, item_name TEXT)`,
		[]string{`INSERT INTO things (id, item_name) VALUES ('t1', 'lamp')`},
		entity.EntityConfig{Unmanaged: true, Fields: []schema.Field{{Name: "item_name", Type: schema.String}}}.WithTimestamps(false))
	for _, c := range []struct {
		jsonCase crud.JSONCase
		key      string
	}{{crud.CaseCamel, `"itemName"`}, {crud.CaseSnake, `"item_name"`}} {
		h.JSONCase = c.jsonCase
		response := httptest.NewRecorder()
		h.List()(response, httptest.NewRequest(http.MethodGet, "/things", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), c.key) {
			t.Errorf("JSONCase %s: %d %s, want key %s", c.jsonCase, response.Code, response.Body.String(), c.key)
		}
	}
}

func TestBodyKeyTwoColumnsShareNamesNeither(t *testing.T) {
	h, _ := openUnmanagedHandler(t, "pairs",
		`CREATE TABLE pairs (id TEXT PRIMARY KEY, item_name TEXT, item__name TEXT)`, nil,
		entity.EntityConfig{
			Unmanaged: true,
			Fields:    []schema.Field{{Name: "item_name", Type: schema.String}, {Name: "item__name", Type: schema.String}},
		}.WithTimestamps(false))
	if row, err := h.CreateOne(t.Context(), map[string]any{"id": "p1", "itemName": "lamp"}); err == nil && (row["item_name"] == "lamp" || row["item__name"] == "lamp") {
		t.Fatalf("itemName was written to a column: %v", row)
	}
}

func newValidationTestHandler(t *testing.T, fields []schema.Field, ddl string) (*crud.CrudHandler, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("exec DDL: %v", err)
	}
	ent := entity.Define("widgets", entity.EntityConfig{Table: "widgets", Fields: fields}.WithTimestamps(false))
	ent.SetDB(db)
	return crud.NewCrudHandler(ent, db).WithJSONCase(crud.CaseSnake), db
}

func TestValidationErrorMatchesErrorsAs(t *testing.T) {
	ch, _ := newValidationTestHandler(t,
		[]schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "qty", Type: schema.Int, Required: true}},
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, title TEXT NOT NULL, qty INTEGER NOT NULL)`)
	_, err := ch.CreateOne(context.Background(), map[string]any{})
	if _, ok := errors.AsType[*crud.ValidationError](err); !ok {
		t.Fatalf("errors.As(err, *crud.ValidationError) = false; err=%v", err)
	}
}

func TestValidationErrorFieldsPerField(t *testing.T) {
	ch, _ := newValidationTestHandler(t,
		[]schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "qty", Type: schema.Int, Required: true}},
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, title TEXT NOT NULL, qty INTEGER NOT NULL)`)
	_, err := ch.CreateOne(context.Background(), map[string]any{})
	var ve *crud.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("errors.As: %v", err)
	}
	for _, field := range []string{"title", "qty"} {
		if _, ok := ve.Fields()[field]; !ok {
			t.Errorf("Fields() missing %q; got %v", field, ve.Fields())
		}
	}
}

func TestValidationWireShapeUnchanged(t *testing.T) {
	ch, _ := newValidationTestHandler(t,
		[]schema.Field{{Name: "title", Type: schema.String, Required: true}},
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
	req := httptest.NewRequest(http.MethodPost, "/widgets", strings.NewReader(`{}`))
	req = req.WithContext(handler.SetUser(req.Context(), struct{ ID string }{ID: "u1"}))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	ch.Create()(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp["error"] != "validation failed" || resp["success"] != false {
		t.Errorf("unexpected envelope: %+v", resp)
	}
	if fields, ok := resp["fields"].(map[string]any); !ok || fields["title"] == nil {
		t.Fatalf("missing fields.title: %+v", resp["fields"])
	}
}

func decimalStorageRoutes(t *testing.T) (*router.Router, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE decimal_storage (id TEXT PRIMARY KEY, units NUMERIC(30,0), tiny NUMERIC, memo TEXT, amount DECIMAL(19,4), real_value REAL, float_value FLOAT, double_value DOUBLE PRECISION, point_value "FLOATING POINT", text_value "REAL TEXT")`); err != nil {
		t.Fatal(err)
	}
	def := entity.Define("decimal_storage", entity.EntityConfig{
		Name: "decimal_storage", Table: "decimal_storage",
		Fields: []schema.Field{
			{Name: "units", Type: schema.Decimal, RawType: "NUMERIC(30,0)"},
			{Name: "tiny", Type: schema.Decimal, RawType: "NUMERIC"},
			{Name: "memo", Type: schema.Decimal, RawType: "TEXT"},
			{Name: "amount", Type: schema.Decimal},
			{Name: "real_value", Type: schema.Decimal, RawType: "REAL"},
			{Name: "float_value", Type: schema.Decimal, RawType: "FLOAT"},
			{Name: "double_value", Type: schema.Decimal, RawType: "DOUBLE PRECISION"},
			{Name: "point_value", Type: schema.Decimal, RawType: "FLOATING POINT"},
			{Name: "text_value", Type: schema.Decimal, RawType: "REAL TEXT"},
		},
	}.WithTimestamps(false))
	def.SetDB(db)
	routes := router.New()
	crud.RegisterCrudRoutes(routes, crud.NewCrudHandler(def, db).WithJSONCase(crud.CaseSnake), "/decimal_storage")
	return routes, db
}

func sendDecimalRequest(routes *router.Router, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = req.WithContext(handler.SetUser(req.Context(), "decimal-user"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

func decimalResponseRow(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	dec := json.NewDecoder(response.Body)
	dec.UseNumber()
	if err := dec.Decode(&envelope); err != nil || envelope.Data == nil {
		t.Fatalf("decode %d: %v", response.Code, err)
	}
	return envelope.Data
}

func sameDecimalText(got any, want string) bool {
	gv, gok := new(big.Rat).SetString(fmt.Sprint(got))
	wv, wok := new(big.Rat).SetString(want)
	return gok && wok && gv.Cmp(wv) == 0
}

func TestDecimalSQLiteStorageBoundaries(t *testing.T) {
	routes, database := decimalStorageRoutes(t)
	for _, s := range []struct{ field, literal string }{
		{"units", "1234567890123456789"}, {"units", "9223372036854775807"}, {"units", "-9223372036854775808"},
		{"units", "123456789012345678"}, {"units", "1000000000000000000"}, {"units", "1e18"},
		{"units", "999999999999999000"}, {"tiny", "0.0000000000000000001"}, {"tiny", "1e-307"},
		{"tiny", "0e-400"}, {"memo", "1e-400"}, {"amount", "123456789012345"},
		{"real_value", "123456789012345"}, {"float_value", "123456789012345"}, {"double_value", "123456789012345"},
		{"point_value", "9223372036854775807"}, {"text_value", "9223372036854775807"},
	} {
		created := sendDecimalRequest(routes, http.MethodPost, "/decimal_storage", fmt.Sprintf(`{%q:%q}`, s.field, s.literal))
		if created.Code != http.StatusCreated {
			t.Errorf("create %s=%s: %d %s", s.field, s.literal, created.Code, created.Body.String())
			continue
		}
		id := fmt.Sprint(decimalResponseRow(t, created)["id"])
		read := sendDecimalRequest(routes, http.MethodGet, "/decimal_storage/"+id, "")
		if read.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", id, read.Code, read.Body.String())
		}
		if got := decimalResponseRow(t, read)[s.field]; !sameDecimalText(got, s.literal) {
			t.Errorf("%s=%s read back %v", s.field, s.literal, got)
		}
		var stored string
		if err := database.QueryRow(fmt.Sprintf(`SELECT CAST(%s AS TEXT) FROM decimal_storage WHERE id = ?`, s.field), id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !sameDecimalText(stored, s.literal) {
			t.Errorf("%s=%s stored as %s", s.field, s.literal, stored)
		}
	}
	checkRefusedDecimalWrites(t, routes, database)
}

func checkRefusedDecimalWrites(t *testing.T, routes *router.Router, database *sql.DB) {
	t.Helper()
	before := decimalStorageRows(t, database)
	for _, s := range []struct{ field, literal, code string }{
		{"units", "9223372036854775808", "decimal_significant_digits"},
		{"units", "-9223372036854775809", "decimal_significant_digits"},
		{"units", "123456789012345678.0", "decimal_significant_digits"},
		{"units", "999999999999999e3", "decimal_rounding"},
		{"tiny", "1e-400", "decimal_underflow"},
		{"tiny", "-1e-320", "decimal_underflow"},
		{"amount", "1234567890123456789", "decimal_integer_digits"},
		{"real_value", "9223372036854775807", "decimal_significant_digits"},
		{"real_value", "1234567890123456789", "decimal_significant_digits"},
		{"float_value", "9007199254740993", "decimal_significant_digits"},
		{"double_value", "9007199254740993", "decimal_significant_digits"},
	} {
		if refused := sendDecimalRequest(routes, http.MethodPost, "/decimal_storage", fmt.Sprintf(`{%q:%q}`, s.field, s.literal)); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), s.code) {
			t.Errorf("create %s=%s: %d %s, want 400 %s", s.field, s.literal, refused.Code, refused.Body.String(), s.code)
		}
	}
	if after := decimalStorageRows(t, database); after != before {
		t.Errorf("refused writes stored %d rows", after-before)
	}
}

func decimalStorageRows(t *testing.T, database *sql.DB) int {
	t.Helper()
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM decimal_storage`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

type timestampPage struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	Cursor  string `json:"cursor"`
	HasMore bool   `json:"hasMore"`
}

var seededTimestamps = []string{
	"2026-01-02T03:04:05Z", "2026-01-02T03:04:05.5Z", "2026-01-02T03:04:06Z",
	"2026-01-02T03:04:06Z", "2026-01-02T03:04:07.250Z", "2026-01-02T03:04:08Z", "2026-01-03T00:00:00Z",
}

func seededTimestampHandler(t *testing.T, database *sql.DB, columnType string, unmanaged bool) *crud.CrudHandler {
	t.Helper()
	if _, err := database.Exec(`CREATE TABLE logs (id TEXT PRIMARY KEY, created_at ` + columnType + ` NOT NULL, updated_at ` + columnType + `)`); err != nil {
		t.Fatal(err)
	}
	for i, v := range seededTimestamps {
		if _, err := database.Exec(`INSERT INTO logs (id, created_at, updated_at) VALUES ($1, $2, $3)`, fmt.Sprintf("m%d", i+1), v, v); err != nil {
			t.Fatal(err)
		}
	}
	def := entity.Define("logs", entity.EntityConfig{
		Table: "logs", Unmanaged: unmanaged,
		Exposure:   &entity.ExposureConfig{Public: true},
		Pagination: &entity.PaginationConfig{CursorField: "created_at"},
	}.WithTimestamps(true))
	def.SetDB(database)
	return crud.NewCrudHandler(def, database).WithJSONCase(crud.CaseSnake)
}

func legacyTimestampHandler(t *testing.T, columnType string, stored []string) *crud.CrudHandler {
	t.Helper()
	database := sqltest.OpenMemory(t)
	if _, err := database.Exec(`CREATE TABLE logs (id TEXT PRIMARY KEY, at ` + columnType + ` NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, v := range stored {
		if _, err := database.Exec(`INSERT INTO logs (id, at) VALUES (?, ?)`, fmt.Sprintf("m%d", i+1), v); err != nil {
			t.Fatal(err)
		}
	}
	def := entity.Define("logs", entity.EntityConfig{
		Table: "logs", Unmanaged: true,
		Fields:     []schema.Field{{Name: "at", Type: schema.Timestamp, Required: true}},
		Exposure:   &entity.ExposureConfig{Public: true},
		Pagination: &entity.PaginationConfig{CursorFields: []string{"at", "id"}},
	}.WithTimestamps(false))
	def.SetDB(database)
	return crud.NewCrudHandler(def, database).WithJSONCase(crud.CaseSnake)
}

func listTimestamps(h *crud.CrudHandler, rawQuery string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	h.List()(res, httptest.NewRequest(http.MethodGet, "/logs?"+rawQuery, nil))
	return res
}

func timestampIDs(t *testing.T, res *httptest.ResponseRecorder) (timestampPage, []string) {
	t.Helper()
	if res.Code != http.StatusOK {
		t.Fatalf("list: %d %s", res.Code, res.Body.String())
	}
	var page timestampPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(page.Data))
	for i, row := range page.Data {
		ids[i] = row.ID
	}
	return page, ids
}

func walkTimestampCursor(t *testing.T, h *crud.CrudHandler, extra string) []string {
	t.Helper()
	var walked []string
	cursor := ""
	for range 10 {
		page, ids := timestampIDs(t, listTimestamps(h, "limit=2"+extra+"&cursor="+url.QueryEscape(cursor)))
		walked = append(walked, ids...)
		if !page.HasMore {
			return walked
		}
		cursor = page.Cursor
	}
	t.Fatalf("walk did not finish: %v", walked)
	return nil
}

func servedOnce(t *testing.T, walk string, walked, want []string) {
	t.Helper()
	seen := map[string]int{}
	for _, id := range walked {
		seen[id]++
	}
	for _, id := range want {
		if seen[id] != 1 {
			t.Errorf("%s walk served %s %d times, want once: %v", walk, id, seen[id], walked)
		}
	}
	if len(walked) != len(want) {
		t.Errorf("%s walk served %d rows, want %d: %v", walk, len(walked), len(want), walked)
	}
}

func TestCursorOverSeededTimestamps(t *testing.T) {
	for _, columnType := range []string{"TEXT", "DATETIME", "TIMESTAMP"} {
		for _, unmanaged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unmanaged=%v", columnType, unmanaged), func(t *testing.T) {
				pagesSeededTimestampsOnce(t, columnType, unmanaged)
			})
		}
	}
}

func pagesSeededTimestampsOnce(t *testing.T, columnType string, unmanaged bool) {
	t.Helper()
	h := seededTimestampHandler(t, sqltest.OpenMemory(t), columnType, unmanaged)
	for _, id := range []string{"w1", "w2"} {
		if _, err := h.CreateOne(t.Context(), map[string]any{"id": id}); err != nil {
			t.Fatal(err)
		}
	}
	_, sorted := timestampIDs(t, listTimestamps(h, "limit=20&sort=created_at,id"))
	if len(sorted) != len(seededTimestamps)+2 {
		t.Fatalf("sorted list has %d rows, want %d", len(sorted), len(seededTimestamps)+2)
	}
	forward := walkTimestampCursor(t, h, "&direction=forward")
	servedOnce(t, "forward", forward, sorted)
	if !slices.Equal(forward, sorted) {
		t.Errorf("forward walk %v, sorted list %v", forward, sorted)
	}
	servedOnce(t, "backward", walkTimestampCursor(t, h, "&direction=backward"), sorted)
	keyOnly := url.QueryEscape(pagination.EncodeCursor("id", sorted[1]))
	if _, after := timestampIDs(t, listTimestamps(h, "limit=2&cursor="+keyOnly)); !slices.Equal(after, sorted[2:4]) {
		t.Errorf("page after key-only cursor %s: %v, want %v", sorted[1], after, sorted[2:4])
	}
}

func TestCursorOverSeededTimestampsPostgres(t *testing.T) {
	h := seededTimestampHandler(t, pgtest.DB(t), "TIMESTAMPTZ", false)
	want := []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7"}
	if forward := walkTimestampCursor(t, h, "&direction=forward"); !slices.Equal(forward, want) {
		t.Errorf("forward walk %v, want %v", forward, want)
	}
	servedOnce(t, "backward", walkTimestampCursor(t, h, "&direction=backward"), want)
}

func canonicalTimestamps(t *testing.T, values []string) []string {
	t.Helper()
	out := make([]string, len(values))
	for i, v := range values {
		parsed, err := time.Parse(time.DateTime, v)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = parsed.UTC().Format(schema.TimestampLayout)
	}
	return out
}

func checkLegacyTimestampLayout(t *testing.T, columnType, name string, stored []string, after string) {
	t.Helper()
	h := legacyTimestampHandler(t, columnType, stored)
	_, sorted := timestampIDs(t, listTimestamps(h, "limit=10&sort=at,id"))
	if walked := walkTimestampCursor(t, h, ""); !slices.Equal(walked, sorted) {
		t.Errorf("cursor walk %v, sorted list %v", walked, sorted)
	}
	keyOnly := pagination.EncodeCursor("id", sorted[1])
	if _, got := timestampIDs(t, listTimestamps(h, "limit=2&cursor="+url.QueryEscape(keyOnly))); !slices.Equal(got, sorted[2:4]) {
		t.Errorf("page after key-only cursor %s: %v, want %v", sorted[1], got, sorted[2:4])
	}
	for _, rawQuery := range []string{
		"limit=10&sort=at&at_gt=" + url.QueryEscape(after),
		"limit=10&sort=at&where=" + url.QueryEscape(fmt.Sprintf(`{"field":"at","op":"gt","value":%q}`, after)),
	} {
		response := listTimestamps(h, rawQuery)
		if name == "canonical" {
			if _, filtered := timestampIDs(t, response); !slices.Equal(filtered, []string{"m3", "m4", "m5"}) {
				t.Errorf("%s: %v, want m3 m4 m5", rawQuery, filtered)
			}
		} else if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "timestamp_layout") {
			t.Errorf("%s: %d %s, want 500 timestamp_layout", rawQuery, response.Code, response.Body.String())
		}
	}
	_, err := h.ListAll(t.Context(), crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "at", Op: filter.OpGt, Value: after}}})
	if (name == "canonical") != (err == nil) {
		t.Errorf("ListAll at > %s: err = %v", after, err)
	}
}

func TestLegacyTimestampLayouts(t *testing.T) {
	space := []string{"2026-03-03 08:00:00", "2026-03-03 09:00:00", "2026-03-03 10:00:00", "2026-03-03 11:00:00", "2026-03-04 08:00:00"}
	canonical := canonicalTimestamps(t, space)
	layouts := map[string]struct {
		stored []string
		after  string
	}{
		"canonical": {canonical, space[1]},
		"space":     {space, space[1]},
		"rfc3339":   {[]string{"2026-01-01T12:00:00Z", "2026-01-02T12:00:00Z", "2026-01-03T12:00:00Z", "2026-01-04T12:00:00Z", "2026-01-05T12:00:00Z"}, "2026-01-02T12:00:00Z"},
		"sqlite":    {[]string{"2026-03-03 08:00:00+00:00", "2026-03-03 09:00:00+00:00", "2026-03-03 10:00:00+00:00", "2026-03-03 11:00:00+00:00", "2026-03-04 08:00:00+00:00"}, "2026-03-03T09:00:00Z"},
		"mixed":     {[]string{space[0], canonical[1], space[2], canonical[3], space[4]}, space[1]},
	}
	for _, columnType := range []string{"TEXT", "DATETIME"} {
		for _, name := range slices.Sorted(maps.Keys(layouts)) {
			l := layouts[name]
			t.Run(columnType+"/"+name, func(t *testing.T) { checkLegacyTimestampLayout(t, columnType, name, l.stored, l.after) })
		}
	}
}

func TestLegacyTimestampCursorRefusesNonTimestamp(t *testing.T) {
	h := legacyTimestampHandler(t, "TEXT", []string{"2026-03-03 08:00:00", "2026-03-03 09:00:00"})
	cursor := pagination.EncodeMultiCursor([]string{"at", "id"}, map[string]any{"at": "yesterday", "id": "m1"})
	if res := listTimestamps(h, "limit=1&cursor="+url.QueryEscape(cursor)); res.Code != http.StatusBadRequest {
		t.Errorf("cursor at=yesterday: %d %s, want 400", res.Code, res.Body.String())
	}
}

func TestLegacyTimestampPostgresUnchanged(t *testing.T) {
	database := pgtest.DB(t)
	if _, err := database.Exec(`CREATE TABLE logs (id TEXT PRIMARY KEY, at TIMESTAMPTZ NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, v := range []string{"2026-03-03 08:00:00+00", "2026-03-03 09:00:00+00", "2026-03-03 10:00:00+00", "2026-03-03 11:00:00+00", "2026-03-04 08:00:00+00"} {
		if _, err := database.Exec(`INSERT INTO logs (id, at) VALUES ($1, $2)`, fmt.Sprintf("m%d", i+1), v); err != nil {
			t.Fatal(err)
		}
	}
	def := entity.Define("logs", entity.EntityConfig{
		Table: "logs", Unmanaged: true,
		Fields:     []schema.Field{{Name: "at", Type: schema.Timestamp, Required: true}},
		Exposure:   &entity.ExposureConfig{Public: true},
		Pagination: &entity.PaginationConfig{CursorFields: []string{"at", "id"}},
	}.WithTimestamps(false))
	def.SetDB(database)
	h := crud.NewCrudHandler(def, database).WithJSONCase(crud.CaseSnake)
	want := []string{"m1", "m2", "m3", "m4", "m5"}
	if walked := walkTimestampCursor(t, h, ""); !slices.Equal(walked, want) {
		t.Errorf("cursor walk %v, want %v", walked, want)
	}
	if _, filtered := timestampIDs(t, listTimestamps(h, "limit=10&sort=at&at_gt="+url.QueryEscape("2026-03-03 09:00:00"))); !slices.Equal(filtered, want[2:]) {
		t.Errorf("at_gt: %v, want %v", filtered, want[2:])
	}
}

func TestTypedQueryRefusesLegacyTimestamps(t *testing.T) {
	space := []string{"2026-03-03 09:00:00", "2026-03-03 10:00:00"}
	at := entity.NewTimestampColumn("at")
	bound := time.Date(2026, 3, 3, 9, 30, 0, 0, time.UTC)
	surfaces := map[string]func(*crud.CrudHandler, entity.Condition) (int, error){
		"Find": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			rows, err := crud.NewTypedQuery[map[string]any](h).Where(c).Find(t.Context())
			return len(rows), err
		},
		"First": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			_, err := crud.NewTypedQuery[map[string]any](h).Where(c).First(t.Context())
			return 1, err
		},
		"Count": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			return crud.NewTypedQuery[map[string]any](h).Where(c).Count(t.Context())
		},
		"Exists": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			ok, err := crud.NewTypedQuery[map[string]any](h).Where(c).Exists(t.Context())
			if ok {
				return 1, err
			}
			return 0, err
		},
		"UpdateAll": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			return crud.NewTypedQuery[map[string]any](h).Where(c).UpdateAll(t.Context(), map[string]any{"at": "2026-03-03T12:00:00.000000Z"})
		},
		"DeleteAll": func(h *crud.CrudHandler, c entity.Condition) (int, error) {
			return crud.NewTypedQuery[map[string]any](h).Where(c).DeleteAll(t.Context())
		},
	}
	conditions := map[string]entity.Condition{
		"gt":  at.Gt(bound),
		"or":  entity.Or(at.Lt(bound), entity.NewStringColumn("id").Eq("m9")),
		"not": entity.Not(entity.And(at.Gte(bound))),
	}
	for _, surface := range slices.Sorted(maps.Keys(surfaces)) {
		checkTypedQuerySurface(t, surface, surfaces[surface], space, at, bound, conditions)
	}
}

func checkTypedQuerySurface(t *testing.T, surface string, fn func(*crud.CrudHandler, entity.Condition) (int, error), space []string, at entity.TimestampColumn, bound time.Time, conditions map[string]entity.Condition) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(conditions)) {
		t.Run(surface+"/"+name, func(t *testing.T) {
			if _, err := fn(legacyTimestampHandler(t, "TEXT", space), conditions[name]); err == nil || !strings.Contains(err.Error(), "outside schema.TimestampLayout") {
				t.Errorf("err = %v, want timestamp layout refusal", err)
			}
		})
	}
	t.Run(surface+"/canonical", func(t *testing.T) {
		if n, err := fn(legacyTimestampHandler(t, "TEXT", canonicalTimestamps(t, space)), at.Gt(bound)); err != nil || n != 1 {
			t.Errorf("canonical Gt(09:30): n=%d err=%v, want 1", n, err)
		}
	})
	t.Run(surface+"/unchecked", func(t *testing.T) {
		if _, err := fn(legacyTimestampHandler(t, "TEXT", space), entity.And(at.IsNotNull(), entity.NewStringColumn("id").Eq("m2"))); err != nil {
			t.Errorf("no timestamp comparison: err = %v", err)
		}
	})
}
