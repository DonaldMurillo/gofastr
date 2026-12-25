package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

type (
	sweepItem struct {
		ID  string `json:"id"`
		Seq int    `json:"seq"`
	}
	typedLog struct {
		ID     string `json:"id"`
		UserID string `json:"userId"`
		Notes  string `json:"notes"`
	}
	dateSelf struct {
		*dateSelf
		When time.Time
	}
	dateLeft struct {
		*dateRight
		When time.Time
	}
	dateRight struct {
		*dateLeft
		Other time.Time
	}
	fakeOutbox struct {
		appended []string
		nudged   int
	}
)

func (f *fakeOutbox) AppendFor(_ context.Context, _ DBExecutor, _, ev string, _ any) (string, error) {
	f.appended = append(f.appended, ev)
	return "1", nil
}
func (f *fakeOutbox) Nudge() { f.nudged++ }

const (
	copyID    = "0b9f1f4e-7d4b-4c53-9c1e-5a0f6a1c2d3e"
	otherID   = "11111111-2222-4333-8444-555555555555"
	copyStamp = "2020-02-03T04:05:06.123456Z"
)

func seedAggregateInvoices(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db := setupInvoiceWorld(t)
	seedInvoices(t, db, map[string]any{"id": "a1", "user_id": "alice", "status": "open", "amount": 10}, map[string]any{"id": "a2", "user_id": "alice", "status": "open", "amount": 20}, map[string]any{"id": "a3", "user_id": "alice", "status": "closed", "amount": 40}, map[string]any{"id": "a4", "user_id": "alice", "status": "closed", "amount": 80, "deleted_at": "2026-01-01"}, map[string]any{"id": "b1", "user_id": "bob", "status": "open", "amount": 1000})
	return ch
}

func TestSumAllHonorsListScopes(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	check := func(opts ListOptions, want string) {
		if got, err := ch.SumAll(ctx, "amount", opts); err != nil || got != want {
			t.Fatalf("SumAll = %q, %v; want %q", got, err, want)
		}
	}
	check(ListOptions{}, "70")
	check(ListOptions{Where: &filter.Predicate{Field: "status", Op: filter.OpEq, Value: "open"}}, "30")
	scopeToOpen(ch)
	check(ListOptions{}, "30")
	check(ListOptions{Where: &filter.Predicate{Field: "status", Op: filter.OpEq, Value: "void"}}, "0")
}

func TestSumAllWideIntParity(t *testing.T) {
	for _, d := range []struct {
		name string
		open func(*testing.T) *sql.DB
	}{{"sqlite", openBooleanReadDB}, {"postgres", pgtest.DB}} {
		t.Run(d.name, func(t *testing.T) {
			db := d.open(t)
			mustExec(t, db, `CREATE TABLE ledger (id TEXT PRIMARY KEY, kind TEXT, amount_cents BIGINT)`)
			mustExec(t, db, `INSERT INTO ledger (id, kind, amount_cents) VALUES ('1','positive',9223372036854775807),('2','positive',1),('3','negative',-9223372036854775808),('4','negative',-1),('5','empty',NULL)`)
			ch := NewCrudHandler(entity.Define("ledger", entity.EntityConfig{Fields: []schema.Field{strField("kind"), intField("amount_cents")}}.WithTimestamps(false)), db)
			for _, tc := range [][3]string{{"amount_cents", "positive", "9223372036854775808"}, {"amountCents", "negative", "-9223372036854775809"}, {"amount_cents", "empty", "0"}, {"amountCents", "missing", "0"}} {
				if got, err := ch.SumAll(t.Context(), tc[0], ListOptions{Where: &filter.Predicate{Field: "kind", Op: filter.OpEq, Value: tc[1]}}); err != nil || got != tc[2] {
					t.Errorf("%s: got %q (%v), want %q", tc[1], got, err, tc[2])
				}
			}
		})
	}
}

func TestGroupCountAllUsesHandlerWireKey(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t).WithJSONCase(CaseCamel), ctxWithUser("alice")
	if got, err := ch.GroupCountAll(ctx, "userId", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: "alice", Count: 3}}) {
		t.Fatalf("GroupCountAll(userId) = %v, %v", got, err)
	}
	_, err := ch.WithJSONCase(CaseSnake).GroupCountAll(ctx, "userId", ListOptions{}, 0)
	mustErr(t, err)
}

func TestGroupCountAllHonorsListScopes(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	got, err := ch.GroupCountAll(ctx, "status", ListOptions{}, 0)
	limited, _ := ch.GroupCountAll(ctx, "status", ListOptions{}, 1)
	if err != nil || !slices.Equal(got, []GroupCount{{Value: "closed", Count: 1}, {Value: "open", Count: 2}}) || len(limited) != 1 {
		t.Fatalf("GroupCountAll = %v (%v) limited=%v", got, err, limited)
	}
	scopeToOpen(ch)
	if got, err := ch.GroupCountAll(ctx, "status", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: "open", Count: 2}}) {
		t.Fatalf("BeforeList ignored: %v, %v", got, err)
	}
}

func TestAggregatesOnPostgres(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{Name: "ledger", Table: "ledger", Fields: []schema.Field{strField("kind"), {Name: "amount", Type: schema.Decimal}}}.WithTimestamps(false), `CREATE TABLE ledger (id TEXT PRIMARY KEY, kind TEXT, amount DECIMAL(19,4))`)
	mustExec(t, db, `INSERT INTO ledger (id, kind, amount) SELECT 'r' || x, CASE WHEN x % 2 = 0 THEN 'a' ELSE 'b' END, 0.1 FROM generate_series(1, 30) AS x`)
	ctx := WithReadHooks(context.Background())
	sum, sErr := ch.SumAll(ctx, "amount", ListOptions{Where: &filter.Predicate{Field: "kind", Op: filter.OpEq, Value: "a"}})
	g, gErr := ch.GroupCountAll(ctx, "kind", ListOptions{Where: &filter.Predicate{Field: "amount", Op: filter.OpGt, Value: "0"}}, 0)
	if sErr != nil || sum != "1.5000" || gErr != nil || !slices.Equal(g, []GroupCount{{Value: "a", Count: 15}, {Value: "b", Count: 15}}) {
		t.Fatalf("pg aggregates: sum=%q(%v) group=%v(%v)", sum, sErr, g, gErr)
	}
}

func TestGroupCountAllNormalizesBool(t *testing.T) {
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE flags (id TEXT, active INTEGER)`)
	mustExec(t, db, `INSERT INTO flags (id, active) VALUES ('f1', 1), ('f2', 0), ('f3', 1)`)
	ent := entity.Define("flags", entity.EntityConfig{Fields: []schema.Field{boolField("active")}}.WithTimestamps(false))
	if got, err := NewCrudHandler(ent, db).GroupCountAll(context.Background(), "active", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: false, Count: 1}, {Value: true, Count: 2}}) {
		t.Fatalf("GroupCountAll = %#v, %v", got, err)
	}
}

func TestAggregateRefusals(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	for _, fn := range []func() error{
		func() error { _, e := ch.SumAll(ctx, "internal_score", ListOptions{}); return e },
		func() error { _, e := ch.GroupCountAll(ctx, "nope", ListOptions{}, 0); return e },
		func() error { _, e := ch.SumAll(ctx, "status", ListOptions{}); return e },
		func() error { _, e := ch.SumAll(ctx, "amount", ListOptions{Limit: 2}); return e },
		func() error { _, e := ch.GroupCountAll(ctx, "internal_score", ListOptions{}, 0); return e },
	} {
		mustErr(t, fn())
	}
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, r := range d.(*hook.ListPayload).Results {
			r["amount"] = 0
		}
		return nil
	})
	_, sErr := ch.SumAll(ctx, "amount", ListOptions{})
	_, gErr := ch.GroupCountAll(ctx, "status", ListOptions{}, 0)
	if got, err := ch.SumAll(ctxWithUser("alice"), "amount", ListOptions{}); !errors.Is(sErr, ErrAggregateMasked) || !errors.Is(gErr, ErrAggregateMasked) || err != nil || got != "70" {
		t.Fatalf("masked/plain mismatch: s=%v g=%v plain=%q(%v)", sErr, gErr, got, err)
	}
}

func forCopies(t *testing.T, fn func(t *testing.T, ch *CrudHandler, conn *sql.DB)) {
	run := func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("copies", entity.EntityConfig{
			Scope: &entity.ScopeConfig{SoftDelete: true, OwnerField: "user_id"},
			Fields: []schema.Field{
				strField("user_id"), strField("title", true), {Name: "dueOn", Type: schema.Date}, {Name: "rank", Type: schema.Int, Max: new(5.0)},
				{Name: "price", Type: schema.Decimal}, boolField("done"), {Name: "extra", Type: schema.JSON},
				{Name: "secret", Type: schema.String, Required: true, Hidden: true}, {Name: "order", Type: schema.String, WireName: "sortKey"},
			},
		}.WithTimestamps(true))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn), conn)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, openTestDB(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func copyRow() map[string]any {
	row := map[string]any{}
	_ = json.Unmarshal([]byte(`{"id":"`+copyID+`","userId":"ana","title":"first","dueOn":"2026-01-02","rank":9007199254740993,"price":"12.3456","done":true,"extra":{"a":[1,"b"]},"sortKey":"m","createdAt":"`+copyStamp+`","updatedAt":"`+copyStamp+`"}`), &row)
	row["rank"] = json.Number("9007199254740993")
	return row
}

func putAndRead(t *testing.T, ch *CrudHandler, row map[string]any) {
	t.Helper()
	put, err := ch.Copy().Put(t.Context(), row)
	mustNoErr(t, err)
	got, ok, err := ch.Copy().Get(t.Context(), copyID)
	asJ := func(m map[string]any) map[string]any {
		b, e := json.Marshal(m)
		mustNoErr(t, e)
		return decodeBodyJSON[map[string]any](t, string(b))
	}
	if err != nil || !ok || !reflect.DeepEqual(got, put) || !reflect.DeepEqual(asJ(got), asJ(row)) {
		t.Fatalf("put=%v got=%v ok=%v err=%v", put, got, ok, err)
	}
}

func TestCopyKeepsTheRowAsGiven(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, _ *sql.DB) {
		ch.Hooks = hook.NewHookRegistry()
		for _, typ := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.BeforeUpdate, hook.AfterUpdate, hook.BeforeDelete, hook.AfterDelete} {
			ch.Hooks.RegisterHook(typ, func(context.Context, any) error { return errors.New("a hook ran") })
		}
		putAndRead(t, ch, copyRow())
		changed := copyRow()
		changed["title"], changed["extra"] = "second", nil
		putAndRead(t, ch, changed)
		mustNoErr(t, ch.Copy().Delete(t.Context(), copyID))
		mustNoErr(t, ch.Copy().Delete(t.Context(), copyID))
		if _, ok, err := ch.Copy().Get(t.Context(), copyID); ok || err != nil {
			t.Errorf("after Delete: ok=%v err=%v", ok, err)
		}
	})
}

func TestCopyFillsWhatTheRowLacks(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		row := copyRow()
		row["addedNextYear"] = "unknown"
		_, err := ch.Copy().Put(context.Background(), row)
		var secret string
		if mustNoErr(t, err); conn.QueryRow(`SELECT secret FROM copies`).Scan(&secret) != nil || secret != "" {
			t.Errorf("secret = %q", secret)
		}
	})
}

func TestCopyPutBringsBackASoftDeletedRow(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		ctx := context.Background()
		_, err := ch.Copy().Put(ctx, copyRow())
		mustNoErr(t, err)
		mustExec(t, conn, `UPDATE copies SET deleted_at = '`+copyStamp+`'`)
		_, ok1, _ := ch.Copy().Get(ctx, copyID)
		_, pErr := ch.Copy().Put(ctx, copyRow())
		_, ok2, _ := ch.Copy().Get(ctx, copyID)
		if ok1 || pErr != nil || !ok2 {
			t.Fatalf("soft-delete restore mismatch: before=%v putErr=%v after=%v", ok1, pErr, ok2)
		}
	})
}

func TestCopyPutTakesTheTenantFromContext(t *testing.T) {
	conn := openTestDB(t)
	ent := entity.Define("tcopies", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	_, err := NewCrudHandler(ent, conn).Copy().Put(tenant.SetTenantID(context.Background(), "acme"), map[string]any{"id": copyID, "title": "x"})
	var tid string
	if mustNoErr(t, err); conn.QueryRow(`SELECT tenant_id FROM tcopies`).Scan(&tid) != nil || tid != "acme" {
		t.Errorf("tenant_id = %q", tid)
	}
}

func idNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t)
	ent := entity.Define("idnotes", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Unique: true}}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	return NewCrudHandler(ent, conn), conn
}

func TestCreateWithIDKeepsTheID(t *testing.T) {
	ch, conn := idNotes(t)
	nested := false
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error {
		if nested {
			return nil
		}
		nested = true
		_, err := ch.CreateOne(ctx, map[string]any{"title": "from the hook"})
		_, many := ch.BatchCreateMany(ctx, []map[string]any{{"title": "one of many"}})
		return errors.Join(err, many)
	})
	var n int
	if row, err := ch.CreateWithID(context.Background(), copyID, map[string]any{"title": "a"}); err != nil || row["id"] != copyID || conn.QueryRow(`SELECT COUNT(DISTINCT id) FROM idnotes`).Scan(&n) != nil || n != 3 {
		t.Fatalf("CreateWithID = %v (%v), rows=%d", row, err, n)
	}
}

func TestCreateWithIDRefusals(t *testing.T) {
	ctx := context.Background()
	ch, _ := idNotes(t)
	_, err := ch.CreateWithID(ctx, copyID, map[string]any{"title": "a"})
	mustNoErr(t, err)
	check := func(id string, body map[string]any, wantCode int, field string) {
		_, err := ch.CreateWithID(ctx, id, body)
		mustErr(t, err)
		if code, text, fields := ch.Refusal(ctx, err, body); code != wantCode || text == "" || (field != "" && len(fields[field]) != 1) {
			t.Errorf("id=%q: code=%d text=%q fields=%v", id, code, text, fields)
		}
	}
	check(copyID, map[string]any{"title": "b"}, http.StatusConflict, "")
	check(otherID, map[string]any{"title": "a"}, http.StatusConflict, "title")
	for _, id := range []string{"", "not-a-uuid", "0B9F1F4E-7D4B-4C53-9C1E-5A0F6A1C2D3E", "{" + otherID + "}"} {
		check(id, map[string]any{"title": "c"}, http.StatusBadRequest, "id")
	}
}

func TestCreateWithIDGivesTheIDToNoOtherRow(t *testing.T) {
	ch, _ := idNotes(t)
	ch.Events = event.NewEventBus()
	done, body := make(chan error, 1), map[string]any{"title": "a"}
	var once sync.Once
	ch.Events.On(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		once.Do(func() { _, err := ch.CreateOne(ctx, map[string]any{"title": "from subscriber"}); done <- err })
		return nil
	})
	if _, err := ch.CreateWithID(context.Background(), copyID, body); err != nil || len(body) != 1 {
		t.Fatalf("CreateWithID err=%v body=%v", err, body)
	}
	select {
	case err := <-done:
		mustNoErr(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
}

func TestCreateWithIDSplitsACompositeKey(t *testing.T) {
	conn := openTestDB(t)
	gen := func(name string) schema.Field {
		return schema.Field{Name: name, Type: schema.UUID, AutoGenerate: schema.AutoUUID}
	}
	ent := entity.Define("pairs", entity.EntityConfig{PrimaryKey: []string{"a", "b"}, Fields: []schema.Field{gen("a"), gen("b"), strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	if row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), entity.JoinKey([]string{copyID, otherID}), map[string]any{"title": "x"}); err != nil || row["a"] != copyID || row["b"] != otherID {
		t.Errorf("CreateWithID = %v, %v", row, err)
	}
}

func TestCreateWithIDRefusesAKeyTheDatabaseNumbers(t *testing.T) {
	conn := openTestDB(t)
	ent := entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	if row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), "7", map[string]any{"title": "x"}); err == nil {
		t.Errorf("CreateWithID took db-numbered key: %v", row)
	}
}

func TestRefusalHidesWhatItDoesNotKnow(t *testing.T) {
	ch, _ := idNotes(t)
	if code, text, _ := ch.Refusal(context.Background(), errors.New("dial tcp 10.0.0.7: refused"), nil); code != http.StatusInternalServerError || strings.Contains(text, "10.0.0.7") {
		t.Errorf("Refusal = %d %q", code, text)
	}
}

func redactHandler(fn func(context.Context, any) error) *CrudHandler {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.AfterGet, fn)
	return &CrudHandler{Entity: entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{strField("id")}}), PrimaryKey: []string{"id"}, Hooks: reg}
}

func redactEvent(typ string, rec map[string]any) event.Event {
	return event.Event{Type: typ, Data: map[string]any{"entity": "rows", "ownerId": "u1", "record": rec}}
}

func TestRedactEventRecordIsolatesEachSubscriber(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error {
		if p, _ := d.(*hook.GetPayload); p != nil && p.Result != nil {
			p.Result["profile"].(map[string]any)["ssn"] = "***-**-****"
		}
		return nil
	})
	rec := map[string]any{"id": "r1", "profile": map[string]any{"ssn": "111-22-3333"}}
	ev, req := redactEvent(event.EntityUpdated, rec), httptest.NewRequest(http.MethodGet, "/rows/_events", nil)
	for i, out := range []event.Event{ch.redactEventRecord(req, ev), ch.redactEventRecord(req, ev)} {
		data := out.Data.(map[string]any)
		if prof, _ := data["record"].(map[string]any)["profile"].(map[string]any); prof == nil || prof["ssn"] != "***-**-****" || data["ownerId"] != "u1" || data["entity"] != "rows" {
			t.Fatalf("delivery %d = %#v", i, out.Data)
		}
	}
	if rec["profile"].(map[string]any)["ssn"] != "111-22-3333" {
		t.Errorf("redaction mutated source record")
	}
}

func TestRedactEventRecordOmitsTheRecordOnHookError(t *testing.T) {
	ch := redactHandler(func(context.Context, any) error { return errors.New("redactor unavailable") })
	out := ch.redactEventRecord(httptest.NewRequest(http.MethodGet, "/rows/_events", nil), redactEvent(event.EntityUpdated, map[string]any{"id": "r1", "secret": "S"}))
	body, err := json.Marshal(out)
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec != nil || err != nil || !strings.Contains(string(body), `"record":null`) {
		t.Errorf("hook error redaction: rec=%#v body=%s err=%v", rec, body, err)
	}
}

func TestRedactEventRecordSurvivesANilRequest(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error { d.(*hook.GetPayload).Result["secret"] = "***"; return nil })
	out := ch.redactEventRecord(nil, redactEvent(event.EntityUpdated, map[string]any{"id": "r1", "secret": "S"}))
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec == nil || rec["secret"] != "***" {
		t.Fatalf("nil req did not redact: %#v", out.Data)
	}
}

func TestRedactEventRecordPassesDeleteStubsThrough(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error { d.(*hook.GetPayload).Result["id"] = "REDACTED"; return nil })
	out := ch.redactEventRecord(nil, redactEvent(event.EntityDeleted, map[string]any{"id": "r1"}))
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec == nil || rec["id"] != "r1" {
		t.Fatalf("delete stub lost: %#v", out.Data)
	}
}

func TestStageEventWithoutOutbox(t *testing.T) {
	mustNoErr(t, (&CrudHandler{}).StageEvent(context.Background(), "created", map[string]any{"id": "1"}))
}

func TestStageEventWritesToOutbox(t *testing.T) {
	fo, ch := &fakeOutbox{}, maskedRowHandler(t, hook.AfterGet)
	ch.Outbox = fo
	if mustNoErr(t, ch.StageEvent(context.Background(), "created", map[string]any{"id": "1"})); !slices.Equal(fo.appended, []string{"created"}) {
		t.Fatalf("appended = %v", fo.appended)
	}
	if ch.EmitEvent(context.Background(), "created", map[string]any{"id": "1"}); fo.nudged == 0 {
		t.Error("EmitEvent did not nudge outbox")
	}
}

func TestReadQueryRepeatedQOwnership(t *testing.T) {
	for _, tc := range []struct {
		cfg     func(*entity.EntityConfig)
		refused bool
	}{
		{func(c *entity.EntityConfig) { c.AllowedFilterParams = []string{"q"} }, false},
		{func(c *entity.EntityConfig) { c.AllowedFilterParams = []string{"q"}; c.SearchFields = []string{"name"} }, true},
		{func(c *entity.EntityConfig) {
			c.AllowedFilterParams = []string{"q"}
			c.Fields = append(c.Fields, strField("q"))
		}, true},
	} {
		ch, _ := covItems(t, tc.cfg, 0)
		if _, err := ch.readQuery(httptest.NewRequest("GET", "/items?q=a&q=b", nil)); (err != nil) != tc.refused {
			t.Fatalf("repeated q: err=%v want refused=%v", err, tc.refused)
		}
	}
}

func TestSoftDeleteHelpersFailClosed(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{SoftDelete: true} }, 0)
	hidesTrashed := func(raw string) bool {
		qb := query.Select("id").From("items")
		ch.ApplySoftDeleteFilter(qb, withTestUser(httptest.NewRequest("GET", "/items?"+raw, nil), "u1"))
		s, _ := qb.Build()
		return strings.Contains(s, "deleted_at IS NULL")
	}
	if hidesTrashed("trashed=true") || !hidesTrashed("trashed=true&trashed=true") || !hidesTrashed("trashed=true&x=%ZZ") {
		t.Fatal("ApplySoftDeleteFilter fail-closed check failed")
	}
}

func TestRegisteredLLMMDRouteIsReadGated(t *testing.T) {
	r := router.New()
	RegisterCrudRoutes(r, ordersHandlerWithReadPermission(t), "/orders")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest(http.MethodGet, "/orders/llm.md", nil), "u1"))
	wantStatus(t, rec, http.StatusForbidden)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithGrant(httptest.NewRequest(http.MethodGet, "/orders/llm.md", nil), "u1", "orders:read"))
	wantStatus(t, rec, http.StatusOK)
}

func TestRegisteredRoutesNameTheirMount(t *testing.T) {
	ent := entity.Define("orders", entity.EntityConfig{Name: "orders", Table: "orders", Fields: []schema.Field{intField("total")}}.WithTimestamps(false))
	r, resource := router.New(), ""
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			resource, _ = router.RouteResource(req.Context())
			next.ServeHTTP(w, req)
		})
	})
	RegisterCrudRoutes(r, &CrudHandler{Entity: ent, BasePath: "/api/v1"}, "/shop")
	if rec := doRouter(t, r, http.MethodGet, "/shop/llm.md", nil, asUser("u1")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Resource: `/api/v1/orders`") || resource != "orders" {
		t.Fatalf("code=%d resource=%q body=%.200s", rec.Code, resource, rec.Body.String())
	}
}

func TestTypedOffsetOrdersByKey(t *testing.T) {
	ch, _ := covItems(t, nil, 0)
	qb, err := NewTypedQuery[sweepItem](ch).Offset(1).buildSelect(context.Background())
	mustNoErr(t, err)
	if s, _ := qb.Build(); !strings.Contains(s, "ORDER BY") || !strings.Contains(s[strings.Index(s, "ORDER BY"):], "id") {
		t.Fatalf("offset query lacks key order: %s", s)
	}
}

func TestMarshalEntityKeepsHugeInt(t *testing.T) {
	if m, err := MarshalEntity(struct {
		N int64 `json:"n"`
	}{N: 9007199254740993}); err != nil || fmt.Sprint(m["n"]) != "9007199254740993" {
		t.Fatalf("MarshalEntity = %v, %v", m, err)
	}
}

func TestUpdateAllRefusesInexactInt(t *testing.T) {
	ch, _ := covItems(t, nil, 1)
	_, err := NewTypedQuery[sweepItem](ch).UpdateAll(context.Background(), map[string]any{"seq": float64(1 << 60)})
	mustErr(t, err)
	_, err = NewTypedQuery[sweepItem](ch).UpdateAll(context.Background(), map[string]any{"seq": float64(7)})
	mustNoErr(t, err)
}

func TestTypedIncludeKeepsReadHooks(t *testing.T) {
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{{Name: "name", Type: schema.String, Mask: func(context.Context, any) any { return "***" }}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT)`)
	seedRows(t, db, "users", []map[string]any{{"id": "u1", "name": "secret"}})
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "author_id": "u1"}})
	if rows, err := NewTypedQuery[struct {
		Author map[string]any `json:"author"`
	}](hs["posts"]).Include("author").Find(WithReadHooks(ctxWithUser("u1"))); err != nil || len(rows) != 1 || rows[0].Author["name"] != "***" {
		t.Fatalf("included author = %v, %v", rows, err)
	}
}

func issueEvent(ch *CrudHandler, id, own, tenantID, status string) event.Event {
	return event.Event{Type: event.EntityUpdated, Data: ch.eventData(context.Background(), map[string]any{"id": id, "owner": own, "tenant_id": tenantID, "status": status, "secret": "s"})}
}

func assertReaderGate(t *testing.T, d, a *Reader, ev event.Event) {
	t.Helper()
	if _, err := d.Get("i1"); !IsNotFound(err) {
		t.Errorf("denied Get=%v", err)
	}
	for _, fn := range []func() error{
		func() error { _, e := d.List(ListOptions{}); return e }, func() error { _, e := d.Count(ListOptions{}); return e },
		func() error { _, e := d.Exists(ListOptions{}); return e }, func() error { _, e := d.CountRelated("blocks", nil, ListOptions{}); return e },
		func() error { _, e := d.CountRelated("blocks", []string{"i1"}, ListOptions{}); return e },
		func() error { _, e := d.CountRelated("blocked_by", []string{"i1"}, ListOptions{}); return e },
	} {
		if err := fn(); !errors.Is(err, ErrForbidden) {
			t.Errorf("denied op: %v", err)
		}
	}
	_, gErr := a.Get("i1")
	n, cErr := a.Count(ListOptions{})
	ex, eErr := a.Exists(ListOptions{})
	m, rErr := a.CountRelated("blocks", []string{"i1"}, ListOptions{})
	_, dOK := d.ProjectEvent(ev)
	if _, ok := a.ProjectEvent(ev); dOK || gErr != nil || cErr != nil || n == 0 || eErr != nil || !ex || rErr != nil || m["i1"] == 0 || !ok {
		t.Errorf("reader gate mismatch: dOK=%v g=%v c=(%d,%v) ex=(%v,%v) cr=(%v,%v) ev=%v", dOK, gErr, n, cErr, ex, eErr, m, rErr, ok)
	}
}

func TestReaderRefusesWhatTheRouteRefuses(t *testing.T) {
	withMut := func(mut func(*entity.EntityConfig)) func() entity.EntityConfig {
		return func() entity.EntityConfig { c := readerIssuesConfig(); mut(&c); return c }
	}
	for _, tc := range []struct {
		cfg             func() entity.EntityConfig
		denied, allowed context.Context
	}{
		{readerIssuesConfig, context.Background(), ctxWithUser("alice")},
		{withMut(func(c *entity.EntityConfig) { c.Exposure.Access = entity.AccessControl{Read: "issues:read"} }), ctxWithUser("alice"), withPermission(ctxWithUser("alice"), "issues:read")},
		{withMut(func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{OwnerField: "owner"} }), context.Background(), ctxWithUser("alice")},
		{withMut(func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{MultiTenant: true} }), ctxWithUser("alice"), aliceT1()},
	} {
		f := newReaderFixture(t, tc.cfg(), readerLinksConfig())
		f.seedTracker(t)
		ch := f.handler(f.issues)
		assertReaderGate(t, ch.Reader(tc.denied), ch.Reader(tc.allowed), issueEvent(ch, "i1", "alice", "t1", "open"))
	}
}

func TestReaderHidesEveryScopedRow(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	r := ch.Reader(aliceT1())
	_, missingErr := r.Get("no-such-issue")
	if !IsNotFound(missingErr) {
		t.Fatalf("Get missing: %v", missingErr)
	}
	for id, why := range map[string]string{"i3": "hook", "i4": "owner", "i5": "soft delete", "i6": "tenant", "i7": "read scope"} {
		eq := ListOptions{Filters: []filter.ParsedFilter{{Field: "id", Op: filter.OpEq, Value: id}}}
		_, gErr := r.Get(id)
		ex, eErr := r.Exists(eq)
		if n, cErr := r.Count(eq); !IsNotFound(gErr) || gErr.Error() != missingErr.Error() || eErr != nil || ex || cErr != nil || n != 0 {
			t.Errorf("%s (%s): get=%v exists=(%v,%v) count=(%d,%v)", id, why, gErr, ex, eErr, n, cErr)
		}
	}
	rows, err := r.List(ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}})
	n, cErr := r.Count(ListOptions{})
	_, gErr := r.Get("i2")
	if _, ok := r.ProjectEvent(issueEvent(ch, "i2", "alice", "t1", "open")); err != nil || joinedIDs(rows) != "i1,i2,i8" || cErr != nil || n != 3 || gErr != nil || !ok {
		t.Errorf("visible reads: list=%s(%v) count=%d(%v) get=%v ev=%v", joinedIDs(rows), err, n, cErr, gErr, ok)
	}
	for id, ev := range map[string]event.Event{"i3": issueEvent(ch, "i3", "alice", "t1", "closed"), "i4": issueEvent(ch, "i4", "bob", "t1", "open"), "i6": issueEvent(ch, "i6", "alice", "t2", "open"), "i7": issueEvent(ch, "i7", "alice", "t1", "draft")} {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("ProjectEvent(%s) projected", id)
		}
	}
}

func TestReaderEmptyEntity(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	r := f.handler(f.issues).Reader(aliceT1())
	n, cErr := r.Count(ListOptions{})
	ex, eErr := r.Exists(ListOptions{})
	m1, err1 := r.CountRelated("blocks", []string{"i1", "i1", ""}, ListOptions{})
	if m2, err2 := r.CountRelated("blocks", nil, ListOptions{}); cErr != nil || n != 0 || eErr != nil || ex || err1 != nil || !maps.Equal(m1, map[string]int{"i1": 0, "": 0}) || err2 != nil || len(m2) != 0 {
		t.Fatalf("empty entity: count=(%d,%v) exists=(%v,%v) rel=(%v,%v) nil=(%v,%v)", n, cErr, ex, eErr, m1, err1, m2, err2)
	}
}

func tagRows(phase string, sawMark *bool) func(context.Context, any) error {
	return func(ctx context.Context, data any) error {
		if readHooksEnabled(ctx) || inScopedReader(ctx) {
			*sawMark = true
		}
		switch p := data.(type) {
		case *hook.GetPayload:
			p.Result["seen"] = phase
		case *hook.ListPayload:
			for _, row := range p.Results {
				row["seen"] = phase
			}
		}
		return nil
	}
}

func TestReaderRunsMasksAndAfterHooks(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Fields[2].Mask = func(context.Context, any) any { return "***" }
	f, sawMark := newReaderFixture(t, cfg, readerLinksConfig()), false
	f.seedTracker(t)
	f.hooks["issues"].RegisterHook(hook.AfterGet, tagRows("get", &sawMark))
	f.hooks["issues"].RegisterHook(hook.AfterList, tagRows("list", &sawMark))
	ch := f.handler(f.issues)
	r := ch.Reader(ctxWithUser("alice"))
	if row, err := r.Get("i1"); err != nil || row["secret"] != "***" || row["seen"] != "get" {
		t.Errorf("Get = %v, %v", row, err)
	}
	rows, err := r.List(ListOptions{})
	for mustNoErr(t, err); len(rows) > 0; rows = rows[1:] {
		if rows[0]["secret"] != "***" || rows[0]["seen"] != "list" {
			t.Errorf("List row = %v", rows[0])
		}
	}
	if seen, ok := r.ProjectEvent(issueEvent(ch, "i1", "alice", "", "open")); !ok || seen.Data.(map[string]any)["record"].(map[string]any)["secret"] != "***" || seen.Data.(map[string]any)["record"].(map[string]any)["seen"] != "get" || sawMark {
		t.Errorf("projected ok=%v data=%v sawMark=%v", ok, seen.Data, sawMark)
	}
}

func TestReaderProjectEventRefusesOtherEvents(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	ch := f.handler(f.issues)
	r, good := ch.Reader(ctxWithUser("alice")), issueEvent(ch, "i1", "alice", "", "open")
	if _, ok := r.ProjectEvent(good); !ok {
		t.Fatal("ProjectEvent refused own event")
	}
	withData := func(k string, v any) event.Event {
		d := maps.Clone(good.Data.(map[string]any))
		d[k] = v
		return event.Event{Type: good.Type, Data: d}
	}
	for _, ev := range []event.Event{withData(event.DataKeyEntity, "issue_links"), withData(event.DataKeyVersion, "v2"), withData(event.DataKeyEntity, ""), {Type: "issues.archived", Data: good.Data}, {Type: event.EntityUpdated}} {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("projected %+v", ev)
		}
	}
}

func TestReaderIncludesAndNestedFiltersCheckTheTarget(t *testing.T) {
	links := readerLinksConfig()
	links.Exposure.Access = entity.AccessControl{Read: "links:read"}
	f := newReaderFixture(t, scopedIssuesConfig(), links)
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	nested, incl, d := ListOptions{NestedFilters: []NestedFilter{{Relation: "outgoing", Field: "blocked_id", Value: "i1"}}}, ListOptions{Includes: []string{"outgoing"}}, ch.Reader(aliceT1())
	for _, fn := range []func() error{
		func() error { _, e := d.Get("i1", "outgoing"); return e }, func() error { _, e := d.List(nested); return e },
		func() error { _, e := d.List(incl); return e }, func() error { _, e := d.Count(incl); return e }, func() error { _, e := d.Exists(incl); return e },
	} {
		mustErr(t, fn())
	}
	for _, rel := range []string{"outgoing", "blocks"} {
		if _, err := d.CountRelated(rel, []string{"i1"}, ListOptions{}); !errors.Is(err, ErrForbidden) {
			t.Errorf("CountRelated(%s): %v", rel, err)
		}
	}
	r := ch.Reader(withPermission(aliceT1(), "links:read"))
	row, gErr := r.Get("i1", "blocks")
	if rows, lErr := r.List(nested); gErr != nil || len(row["blocks"].([]map[string]any)) != 1 || row["blocks"].([]map[string]any)[0]["id"] != "i2" || lErr != nil || joinedIDs(rows) != "i2" {
		t.Errorf("allowed target read: blocks=%v(%v) nested=%s(%v)", row["blocks"], gErr, joinedIDs(rows), lErr)
	}
}

func TestTypedDatesAllowEmbeddedCycles(t *testing.T) {
	if os.Getenv("GOFASTR_TEST_EMBED_CYCLE") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTypedDatesAllowEmbeddedCycles$")
		cmd.WaitDelay, cmd.Env = time.Second, append(os.Environ(), "GOFASTR_TEST_EMBED_CYCLE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("recursive typed decode: %v\n%.300s", err, out)
		}
		return
	}
	debug.SetMaxStack(128 << 10)
	want := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	for _, target := range []any{&dateSelf{}, &dateLeft{dateRight: &dateRight{}}} {
		row := map[string]any{"When": "2026-11-05", "Other": "2026-11-05"}
		if mustNoErr(t, UnmarshalEntity(row, target)); reflect.ValueOf(target).Elem().FieldByName("When").Interface().(time.Time) != want || row["When"] != "2026-11-05" || row["Other"] != "2026-11-05" {
			t.Fatalf("decoded/mutated mismatch: %#v %v", target, row)
		}
		if mutual, ok := target.(*dateLeft); ok && mutual.Other != want {
			t.Fatalf("promoted date = %v", mutual.Other)
		}
	}
}

func runNilBodyCheck(t *testing.T, ch *CrudHandler, extra ...func(context.Context, map[string]any) error) {
	t.Helper()
	ops := append([]func(context.Context, map[string]any) error{
		func(ctx context.Context, b map[string]any) error { _, e := ch.CreateOne(ctx, b); return e },
		func(ctx context.Context, b map[string]any) error {
			_, e := ch.BatchCreateMany(ctx, []map[string]any{b})
			return e
		},
		func(ctx context.Context, b map[string]any) error { _, e := ch.UpdateOne(ctx, "d1", b); return e },
		func(ctx context.Context, b map[string]any) error {
			_, e := ch.BatchUpdateMany(ctx, []string{"d1"}, []map[string]any{b})
			return e
		},
	}, extra...)
	for i, write := range ops {
		want, got := write(t.Context(), map[string]any{}), error(nil)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("op %d panicked: %v", i, r)
				}
			}()
			got = write(t.Context(), nil)
		}()
		if (got == nil) != (want == nil) {
			t.Errorf("op %d: nil=%v empty=%v", i, got, want)
		}
	}
}

func TestTypedWritesTreatNilBodyAsEmpty(t *testing.T) {
	mk := func() *CrudHandler {
		ch, db := setupCamelDocsHandler(t)
		mustExec(t, db, `INSERT INTO reddocs (id, body_text) VALUES ('d1','orig')`)
		return ch
	}
	ch1, ch2 := mk(), mk()
	runNilBodyCheck(t, ch1, func(ctx context.Context, b map[string]any) error { _, e := ch1.UpsertOne(ctx, b); return e })
	ch2.Hooks = hook.NewHookRegistry()
	w := func(_ context.Context, d any) error { d.(map[string]any)["body_text"] = "hook"; return nil }
	ch2.Hooks.RegisterHook(hook.BeforeCreate, w)
	ch2.Hooks.RegisterHook(hook.BeforeUpdate, w)
	runNilBodyCheck(t, ch2)
}

func ownerLogsFixture(t *testing.T, rows ...[3]string) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	for _, r := range rows {
		seedRow(t, db, r[0], r[1], r[2])
	}
	return ch, db
}

func softLogsFixture(t *testing.T, insertSQL string) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	ch, db := newTestHandler(t, entity.EntityConfig{Name: "softlogs", Table: "softlogs", Fields: []schema.Field{strField("user_id", true), strField("notes")}, Scope: &entity.ScopeConfig{OwnerField: "user_id", SoftDelete: true}}.WithTimestamps(false), `CREATE TABLE softlogs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT, deleted_at TEXT)`)
	mustExec(t, db, insertSQL)
	return ch, db
}

func TestTypedQuery_FindScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if out, err := NewTypedQuery[typedLog](ch).Find(ctxWithUser("alice")); err != nil || len(out) != 1 || out[0].UserID != "alice" {
		t.Fatalf("Find = %+v, %v", out, err)
	}
}

func TestTypedQuery_CountScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "x"}, [3]string{"log-a2", "alice", "y"}, [3]string{"log-b1", "bob", "z"})
	if n, err := NewTypedQuery[typedLog](ch).Count(ctxWithUser("alice")); err != nil || n != 2 {
		t.Fatalf("Count = %d, %v", n, err)
	}
}

func TestTypedQuery_UpdateAllScopesByOwner(t *testing.T) {
	ch, db := ownerLogsFixture(t, [3]string{"log-a1", "alice", "alice"}, [3]string{"log-b1", "bob", "bob_original"})
	var notes string
	if n, err := NewTypedQuery[typedLog](ch).UpdateAll(ctxWithUser("bob"), map[string]any{"notes": "bob_updated"}); err != nil || n != 1 || db.QueryRow(`SELECT notes FROM logs WHERE id='log-a1'`).Scan(&notes) != nil || notes != "alice" {
		t.Fatalf("UpdateAll n=%d err=%v alice=%q", n, err, notes)
	}
}

func TestTypedQuery_DeleteAllScopesByOwner(t *testing.T) {
	ch, db := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if n, err := NewTypedQuery[typedLog](ch).DeleteAll(ctxWithUser("bob")); err != nil || n != 1 || rowCount(t, db, "logs", "id = 'log-a1'") != 1 {
		t.Fatalf("DeleteAll = %d (%v)", n, err)
	}
}

func TestTypedQuery_AdminCallerWithoutOwnerSeesAll(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "x"}, [3]string{"log-b1", "bob", "y"})
	if out, err := NewTypedQuery[typedLog](ch).Find(context.Background()); err != nil || len(out) != 2 {
		t.Fatalf("admin Find = %d, %v", len(out), err)
	}
}

func TestTypedQuery_FirstScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if out, err := NewTypedQuery[typedLog](ch).First(ctxWithUser("bob")); err != nil || out.UserID != "bob" {
		t.Fatalf("First = %+v, %v", out, err)
	}
}

func TestTypedQuery_ExistsScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-b1", "bob", "b"})
	if exists, err := NewTypedQuery[typedLog](ch).Exists(ctxWithUser("alice")); err != nil || exists {
		t.Fatalf("Exists = %v, %v", exists, err)
	}
}

func TestTypedQuery_DeleteAllSoftDeleteRespectsOwner(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes) VALUES ('s-a','alice','a'),('s-b','bob','b')`)
	var aliceDel, bobDel any
	n, err := NewTypedQuery[typedLog](ch).DeleteAll(ctxWithUser("bob"))
	_ = db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-a'`).Scan(&aliceDel)
	_ = db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-b'`).Scan(&bobDel)
	if err != nil || n != 1 || aliceDel != nil || bobDel == nil {
		t.Fatalf("soft DeleteAll n=%d err=%v alice=%v bob=%v", n, err, aliceDel, bobDel)
	}
}

func TestTypedQuery_UpdateAllSkipsSoftDeleted(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes, deleted_at) VALUES ('s-dead','alice','original','2020-01-01T00:00:00Z'),('s-live','alice','original',NULL)`)
	var deadNotes string
	if n, err := NewTypedQuery[typedLog](ch).Where(entity.NewStringColumn("notes").Eq("original")).UpdateAll(ctxWithUser("alice"), map[string]any{"notes": "touched"}); err != nil || n != 1 || db.QueryRow(`SELECT notes FROM softlogs WHERE id='s-dead'`).Scan(&deadNotes) != nil || deadNotes != "original" {
		t.Fatalf("UpdateAll n=%d err=%v dead=%q", n, err, deadNotes)
	}
}

func TestTypedQuery_DeleteAllSkipsSoftDeleted(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes, deleted_at) VALUES ('s-dead','alice','original','2020-01-01T00:00:00Z'),('s-live','alice','original',NULL)`)
	var deadDel string
	if n, err := NewTypedQuery[typedLog](ch).Where(entity.NewStringColumn("notes").Eq("original")).DeleteAll(ctxWithUser("alice")); err != nil || n != 1 || db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-dead'`).Scan(&deadDel) != nil || deadDel != "2020-01-01T00:00:00Z" {
		t.Fatalf("DeleteAll n=%d err=%v dead=%q", n, err, deadDel)
	}
}

func TestTypedQuery_UpdateAllBelongsToScopeEnforced(t *testing.T) {
	installOwnerExtractor(t)
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "parents", Table: "parents", Fields: []schema.Field{strField("id"), strField("user_id"), strField("name")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}}.WithTimestamps(false),
		entity.EntityConfig{Name: "items", Table: "items", Fields: []schema.Field{strField("id"), strField("user_id"), strField("parent_id"), {Name: "title", Type: schema.String, Min: new(10.0)}}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{{Name: "parent", Type: entity.RelManyToOne, Entity: "parents", ForeignKey: []string{"parent_id"}}}}.WithTimestamps(false),
	}, `CREATE TABLE parents (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT)`, `CREATE TABLE items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, parent_id TEXT, title TEXT)`)
	mustExec(t, db, `INSERT INTO parents (id, user_id, name) VALUES ('p-alice','alice','a'),('p-bob','bob','b')`)
	mustExec(t, db, `INSERT INTO items (id, user_id, parent_id, title) VALUES ('item-a1','alice','p-alice','item 1')`)
	q := NewTypedQuery[typedLog](hs["items"].WithJSONCase(CaseCamel))
	for _, bad := range []map[string]any{{"parent_id": "p-bob"}, {"parentId": "p-bob"}, {"title": "short"}} {
		mustErr(t, covErr(q.UpdateAll(ctxWithUser("alice"), bad)))
	}
	if n, err := q.UpdateAll(ctxWithUser("alice"), map[string]any{"parent_id": "p-alice"}); err != nil || n != 1 {
		t.Fatalf("own parent_id = %d, %v", n, err)
	}
}

func TestTypedQuery_UpdateAllNoSettableFields(t *testing.T) {
	ch, _ := ownerLogsFixture(t)
	q := NewTypedQuery[typedLog](ch)
	for _, m := range []map[string]any{{"unknownField": "val"}, {"id": "log-a1"}} {
		if _, err := q.UpdateAll(ctxWithUser("alice"), m); !errors.Is(err, errNoFieldsToUpdate) {
			t.Fatalf("%v: got %v", m, err)
		}
	}
}

func setupTenantScopedHandlerTQ(t *testing.T, rows ...[3]string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{Name: "tnotes", Table: "tnotes", Fields: []schema.Field{strField("tenant_id", true), strField("notes")}, Scope: &entity.ScopeConfig{MultiTenant: true}}.WithTimestamps(false), `CREATE TABLE tnotes (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, notes TEXT)`)
	for _, r := range rows {
		mustExec(t, db, `INSERT INTO tnotes (id, tenant_id, notes) VALUES (?, ?, ?)`, r[0], r[1], r[2])
	}
	return ch, db
}

func TestTypedQuery_FindFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "a"})
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).Find(context.Background())))
}

func TestTypedQuery_CountFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t)
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).Count(context.Background())))
}

func TestTypedQuery_DeleteAllFailsClosedNoTenant(t *testing.T) {
	ch, db := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "keep"})
	if _, err := NewTypedQuery[typedLog](ch).DeleteAll(context.Background()); err == nil || rowCount(t, db, "tnotes", "id = 'n1'") != 1 {
		t.Fatalf("DeleteAll without tenant: err=%v", err)
	}
}

func TestTypedQuery_UpdateAllFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t)
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).UpdateAll(context.Background(), map[string]any{"notes": "x"})))
}

func TestTypedQuery_FindScopedWithTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "mine"}, [3]string{"n2", "t2", "theirs"})
	if got, err := NewTypedQuery[typedLog](ch).Find(tenant.SetTenantID(context.Background(), "t1")); err != nil || len(got) != 1 || got[0].ID != "n1" {
		t.Fatalf("tenant Find = %+v, %v", got, err)
	}
}

func TestTypedQuery_FindCrossTenantOptIn(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "a"}, [3]string{"n2", "t2", "b"})
	if got, err := NewTypedQuery[typedLog](ch).Find(tenant.AllowCrossTenant(context.Background())); err != nil || len(got) != 2 {
		t.Fatalf("cross-tenant Find = %d, %v", len(got), err)
	}
}
