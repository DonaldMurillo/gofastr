package framework

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type beginCounter struct {
	*sql.DB
	begins int
}

func (c *beginCounter) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	c.begins++
	return c.DB.BeginTx(ctx, opts)
}

func TestAppCreateKeepsTheTransaction(t *testing.T) {
	db := &beginCounter{DB: sqltest.OpenMemory(t)}
	if _, err := db.Exec(`CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	app := NewApp(WithDB(db.DB))
	app.Entity("notes", EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &ExposureConfig{Public: true},
	})
	ch, err := app.CrudHandler("notes")
	if err != nil {
		t.Fatal(err)
	}
	ch.DB = db
	if _, err := ch.CreateOne(t.Context(), map[string]any{"title": "one"}); err != nil {
		t.Fatal(err)
	}
	if db.begins != 1 {
		t.Errorf("a create on an app with no live data began %d transactions, want 1", db.begins)
	}
}
