package crud

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func goTimeHandler(t *testing.T) *CrudHandler {
	t.Helper()
	db := setupDB(t, `CREATE TABLE gotime (id TEXT PRIMARY KEY, name TEXT, sent_at TEXT)`)
	ent := entity.Define("gotime", entity.EntityConfig{
		Name: "gotime", Table: "gotime",
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true},
			{Name: "sent_at", Type: schema.Timestamp},
		},
	}.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db)
}

// TestInProcessWritesTakeAGoTime: a job that marked its mail as sent with
// UpdateOne(ctx, id, {"sent_at": time.Now()}) was refused after the mail
// had gone out, so its retry would have sent the mail again.
func TestInProcessWritesTakeAGoTime(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 1, 23, 30, 0, 123456789, time.FixedZone("CST", -6*3600))
	const want = "2026-03-02T05:30:00.123456Z"
	for name, value := range map[string]any{"value": at, "pointer": &at} {
		ch := goTimeHandler(t)
		row, err := ch.CreateOne(ctx, map[string]any{"name": "a", "sent_at": value})
		if err != nil {
			t.Fatalf("%s: create: %v", name, err)
		}
		if row["sentAt"] != want {
			t.Errorf("%s: created with %v, want %s", name, row["sentAt"], want)
		}
		id, _ := row["id"].(string)
		later := at.Add(time.Hour)
		row, err = ch.UpdateOne(ctx, id, map[string]any{"sent_at": later})
		if err != nil || row["sentAt"] != schema.FormatTimestamp(later) {
			t.Errorf("%s: update: %v, %v", name, row["sentAt"], err)
		}
	}
}

func TestInProcessWritesTakeANilGoTime(t *testing.T) {
	row, err := goTimeHandler(t).CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": (*time.Time)(nil)})
	if err != nil || row["sentAt"] != nil {
		t.Errorf("a nil *time.Time: %v, %v, want an empty column", row["sentAt"], err)
	}
}

// A hook reads the value as every other caller sends it, and may set a
// time.Time itself.
func TestHooksSeeAndMaySetAGoTime(t *testing.T) {
	ch := goTimeHandler(t)
	ch.Hooks = hook.NewHookRegistry()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var seen any
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		body := data.(map[string]any)
		seen, body["sent_at"] = body["sent_at"], at.Add(time.Minute)
		return nil
	})
	row, err := ch.CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": at})
	if err != nil {
		t.Fatal(err)
	}
	if seen != schema.FormatTimestamp(at) || row["sentAt"] != schema.FormatTimestamp(at.Add(time.Minute)) {
		t.Errorf("hook saw %v, stored %v", seen, row["sentAt"])
	}
}

func TestAGoTimeOutsideTheStoredYearsIsRefused(t *testing.T) {
	for _, at := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(0, 6, 1, 0, 0, 0, 0, time.UTC)} {
		_, err := goTimeHandler(t).CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": at})
		if refused := err != nil; refused != (at.Year() < 1 || at.Year() > 9999) {
			t.Errorf("%v: %v", at, err)
		}
	}
}

// TestValidationErrorNamesItsFields: a job logged "validation failed" and
// nothing about which value was wrong.
func TestValidationErrorNamesItsFields(t *testing.T) {
	_, err := goTimeHandler(t).CreateOne(context.Background(), map[string]any{"sent_at": "soon"})
	if err == nil || !strings.HasSuffix(err.Error(), "validation failed: name is required; sent_at must be a valid RFC 3339 timestamp") {
		t.Errorf("got %q", err)
	}
	if got := NewValidationError(nil).Error(); got != "validation failed" {
		t.Errorf("no fields: got %q", got)
	}
}
