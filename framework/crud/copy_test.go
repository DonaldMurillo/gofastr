package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

const (
	copyID    = "0b9f1f4e-7d4b-4c53-9c1e-5a0f6a1c2d3e"
	otherID   = "11111111-2222-4333-8444-555555555555"
	copyStamp = "2020-02-03T04:05:06.123456Z"
)

// forCopies runs fn over an entity with a column of every kind, on both
// engines, with a hook that fails the test when anything runs it.
func forCopies(t *testing.T, fn func(t *testing.T, ch *CrudHandler, conn *sql.DB)) {
	run := func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("copies", entity.EntityConfig{
			Scope: &entity.ScopeConfig{SoftDelete: true, OwnerField: "user_id"},
			Fields: []schema.Field{
				{Name: "user_id", Type: schema.String},
				{Name: "title", Type: schema.String, Required: true},
				{Name: "dueOn", Type: schema.Date},
				{Name: "rank", Type: schema.Int, Max: new(5.0)},
				{Name: "price", Type: schema.Decimal},
				{Name: "done", Type: schema.Bool},
				{Name: "extra", Type: schema.JSON},
				{Name: "secret", Type: schema.String, Required: true, Hidden: true},
				{Name: "order", Type: schema.String, WireName: "sortKey"},
			},
		}.WithTimestamps(true))
		if err := migrate.MigrateEntity(conn, ent); err != nil {
			t.Fatal(err)
		}
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn), conn)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, setupDB(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func copyRow() map[string]any {
	row := map[string]any{}
	raw := `{"id":"` + copyID + `","userId":"ana","title":"first","dueOn":"2026-01-02","rank":9007199254740993,
		"price":"12.3456","done":true,"extra":{"a":[1,"b"]},"sortKey":"m","createdAt":"` + copyStamp + `","updatedAt":"` + copyStamp + `"}`
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		panic(err)
	}
	row["rank"] = json.Number("9007199254740993")
	return row
}

func asJSON(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCopyKeepsTheRowAsGiven: the ids, timestamps and values are the other
// database's, a value this side would refuse included, and no hook runs.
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

		for _, when := range []string{"first", "when it is gone"} {
			if err := ch.Copy().Delete(t.Context(), copyID); err != nil {
				t.Errorf("Delete, %s: %v", when, err)
			}
		}
		if _, ok, err := ch.Copy().Get(t.Context(), copyID); ok || err != nil {
			t.Errorf("after Delete: ok=%v err=%v", ok, err)
		}
	})
}

func putAndRead(t *testing.T, ch *CrudHandler, row map[string]any) {
	t.Helper()
	put, err := ch.Copy().Put(t.Context(), row)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := ch.Copy().Get(t.Context(), copyID)
	if err != nil || !ok {
		t.Fatalf("Get: ok=%v err=%v", ok, err)
	}
	if !reflect.DeepEqual(got, put) {
		t.Errorf("Put answered %v, and Get %v", put, got)
	}
	if want := asJSON(t, row); !reflect.DeepEqual(asJSON(t, got), want) {
		t.Errorf("got  %v\nwant %v", asJSON(t, got), want)
	}
}

// TestCopyFillsWhatTheRowLacks: a hidden required column never crosses the
// wire, and the row must still fit its table.
func TestCopyFillsWhatTheRowLacks(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		row := copyRow()
		row["addedNextYear"] = "a field this build does not know"
		if _, err := ch.Copy().Put(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		var secret string
		if err := conn.QueryRow(`SELECT secret FROM copies`).Scan(&secret); err != nil || secret != "" {
			t.Errorf("secret = %q, %v", secret, err)
		}
	})
}

func TestCopyPutBringsBackASoftDeletedRow(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		ctx := context.Background()
		if _, err := ch.Copy().Put(ctx, copyRow()); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE copies SET deleted_at = '` + copyStamp + `'`); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := ch.Copy().Get(ctx, copyID); ok {
			t.Error("Get answered a soft-deleted row")
		}
		if _, err := ch.Copy().Put(ctx, copyRow()); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := ch.Copy().Get(ctx, copyID); !ok {
			t.Error("Put left the row soft-deleted")
		}
	})
}

func TestCopyPutTakesTheTenantFromContext(t *testing.T) {
	conn := setupDB(t)
	ent := entity.Define("tcopies", entity.EntityConfig{
		Scope:  &entity.ScopeConfig{MultiTenant: true},
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	})
	if err := migrate.MigrateEntity(conn, ent); err != nil {
		t.Fatal(err)
	}
	ctx := tenant.SetTenantID(context.Background(), "acme")
	if _, err := NewCrudHandler(ent, conn).Copy().Put(ctx, map[string]any{"id": copyID, "title": "x"}); err != nil {
		t.Fatal(err)
	}
	var tid string
	if err := conn.QueryRow(`SELECT tenant_id FROM tcopies`).Scan(&tid); err != nil || tid != "acme" {
		t.Errorf("tenant_id = %q, %v", tid, err)
	}
}

func idNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	conn := setupDB(t)
	ent := entity.Define("idnotes", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Unique: true}}})
	if err := migrate.MigrateEntity(conn, ent); err != nil {
		t.Fatal(err)
	}
	return NewCrudHandler(ent, conn), conn
}

// TestCreateWithIDKeepsTheID: and only for that row, so a write its hook makes
// gets an id of its own.
func TestCreateWithIDKeepsTheID(t *testing.T) {
	ch, conn := idNotes(t)
	ch.Hooks = hook.NewHookRegistry()
	nested := false
	ch.Hooks.RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error {
		if nested {
			return nil
		}
		nested = true
		_, err := ch.CreateOne(ctx, map[string]any{"title": "from the hook"})
		_, many := ch.BatchCreateMany(ctx, []map[string]any{{"title": "one of many"}})
		return errors.Join(err, many)
	})
	row, err := ch.CreateWithID(context.Background(), copyID, map[string]any{"title": "a"})
	if err != nil || row["id"] != copyID {
		t.Fatalf("CreateWithID = %v, %v", row, err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(DISTINCT id) FROM idnotes`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d rows, %v; want the hook's two beside it", n, err)
	}
}

func TestCreateWithIDRefusals(t *testing.T) {
	ctx := context.Background()
	ch, _ := idNotes(t)
	if _, err := ch.CreateWithID(ctx, copyID, map[string]any{"title": "a"}); err != nil {
		t.Fatal(err)
	}
	status := func(id string, body map[string]any) (int, map[string][]string) {
		_, err := ch.CreateWithID(ctx, id, body)
		if err == nil {
			t.Fatalf("CreateWithID(%q, %v) was accepted", id, body)
		}
		code, text, fields := ch.Refusal(ctx, err, body)
		if text == "" {
			t.Errorf("CreateWithID(%q, %v): a refusal with no text", id, body)
		}
		return code, fields
	}
	if code, _ := status(copyID, map[string]any{"title": "b"}); code != http.StatusConflict {
		t.Errorf("a taken id answers %d", code)
	}
	if code, fields := status(otherID, map[string]any{"title": "a"}); code != http.StatusConflict || len(fields["title"]) != 1 {
		t.Errorf("a taken title answers %d %v", code, fields)
	}
	for _, id := range []string{"", "not-a-uuid", "0B9F1F4E-7D4B-4C53-9C1E-5A0F6A1C2D3E", "{" + otherID + "}"} {
		if code, fields := status(id, map[string]any{"title": "c"}); code != http.StatusBadRequest || len(fields["id"]) != 1 {
			t.Errorf("id %q answers %d %v", id, code, fields)
		}
	}
}

// A subscriber's own create gets an id of its own, and so does the caller's
// next one with the same body.
func TestCreateWithIDGivesTheIDToNoOtherRow(t *testing.T) {
	ch, _ := idNotes(t)
	ch.Events = event.NewEventBus()
	done := make(chan error, 1)
	var once sync.Once
	ch.Events.On(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		once.Do(func() {
			_, err := ch.CreateOne(ctx, map[string]any{"title": "from the subscriber"})
			done <- err
		})
		return nil
	})
	body := map[string]any{"title": "a"}
	if _, err := ch.CreateWithID(context.Background(), copyID, body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 {
		t.Errorf("the caller's body became %v", body)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the subscriber's create: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
}

func TestCreateWithIDSplitsACompositeKey(t *testing.T) {
	generated := func(name string) schema.Field {
		return schema.Field{Name: name, Type: schema.UUID, AutoGenerate: schema.AutoUUID}
	}
	conn := setupDB(t)
	ent := entity.Define("pairs", entity.EntityConfig{PrimaryKey: []string{"a", "b"}, Fields: []schema.Field{
		generated("a"), generated("b"), {Name: "title", Type: schema.String}}})
	if err := migrate.MigrateEntity(conn, ent); err != nil {
		t.Fatal(err)
	}
	row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), entity.JoinKey([]string{copyID, otherID}), map[string]any{"title": "x"})
	if err != nil || row["a"] != copyID || row["b"] != otherID {
		t.Errorf("CreateWithID = %v, %v; want the key (%s, %s)", row, err, copyID, otherID)
	}
}

func TestCreateWithIDRefusesAKeyTheDatabaseNumbers(t *testing.T) {
	conn := setupDB(t)
	ent := entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{
		{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, {Name: "title", Type: schema.String}}})
	if err := migrate.MigrateEntity(conn, ent); err != nil {
		t.Fatal(err)
	}
	if row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), "7", map[string]any{"title": "x"}); err == nil {
		t.Errorf("CreateWithID took a number of its caller's choice: %v", row)
	}
}

func TestRefusalHidesWhatItDoesNotKnow(t *testing.T) {
	ch, _ := idNotes(t)
	code, text, _ := ch.Refusal(context.Background(), errors.New("dial tcp 10.0.0.7: refused"), nil)
	if code != http.StatusInternalServerError || strings.Contains(text, "10.0.0.7") {
		t.Errorf("Refusal = %d %q", code, text)
	}
}
