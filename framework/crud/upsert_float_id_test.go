package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func storedCard(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var n int
	var label, pan string
	if err := conn.QueryRow(`SELECT count(*), max(label), max(pan) FROM cards`).Scan(&n, &label, &pan); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(n, " ", label, " ", pan)
}

func upsertCardsByFloatID(t *testing.T, conn *sql.DB) {
	cards := entity.Define("cards", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true},
			{Name: "label", Type: schema.String},
			{Name: "photo", Type: schema.Image},
			{Name: "pan", Type: schema.String, Mask: func(context.Context, any) any { return "****" }},
		},
	}.WithTimestamps(false))
	if err := migrate.MigrateEntity(conn, cards); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO cards (id, label, photo, pan) VALUES (3000000, 'old', 'up/a.png', '4111')`); err != nil {
		t.Fatal(err)
	}
	ch := NewCrudHandler(cards, conn)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, p any) error {
		if id := p.(*hook.GetPayload).ID; id != "3000000" {
			return fmt.Errorf("BeforeGet was asked for %q", id)
		}
		return nil
	})
	for i, id := range []any{float64(3000000), float32(3000000), json.Number("3e6"), json.Number("3000000.0")} {
		for field, value := range map[string]string{"pan": "****", "photo": "up/a.png"} {
			label := fmt.Sprint(field, i)
			_, err := ch.UpsertOne(WithReadHooks(context.Background()), map[string]any{"id": id, "label": label, field: value})
			if got, want := storedCard(t, conn), "1 "+label+" 4111"; err != nil || got != want {
				t.Errorf("upsert of id %T(%v) with %s: %v, stored %q, want %q", id, id, field, err, got, want)
			}
		}
	}
}

// An upsert carrying a masked value or a storage key reads its row before
// the body's numbers become integers. A float64 id of a million or more then
// reached BeforeGet as "3e+06", and a json.Number 3e6 reached Postgres as
// text that is no bigint, so the upsert of an existing row failed.
func TestUpsertFloatIDNamesTheRow(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { upsertCardsByFloatID(t, setupDB(t)) })
	t.Run("postgres", func(t *testing.T) { upsertCardsByFloatID(t, pgtest.DB(t)) })
}
