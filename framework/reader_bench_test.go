package framework

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// BenchmarkAppReader is one App.Reader per read, as a live sync makes one:
// a Get of one row and a 20-row List.
func BenchmarkAppReader(b *testing.B) {
	app, user, id := benchLedger(b)
	b.Run("get", func(b *testing.B) {
		benchRead(b, app, user, func(r *crud.Reader) error { _, err := r.Get(id); return err })
	})
	b.Run("list", func(b *testing.B) {
		benchRead(b, app, user, func(r *crud.Reader) error { _, err := r.List(crud.ListOptions{Limit: 20}); return err })
	})
}

// benchLedger is an app with 20 ledger rows, a signed-in caller and the
// last row's id.
func benchLedger(b *testing.B) (*App, context.Context, string) {
	b.Helper()
	db := sqltest.OpenMemory(b)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("ledger", entity.EntityConfig{Table: "ledger",
		Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	if err := AutoMigrate(db, app.Registry); err != nil {
		b.Fatal(err)
	}
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	var id string
	for range 20 {
		row, err := app.MustCrudHandler("ledger").CreateOne(user, map[string]any{"title": "t"})
		if err != nil {
			b.Fatal(err)
		}
		id, _ = row["id"].(string)
	}
	return app, user, id
}

// benchRead runs read through a new App.Reader of ledger per iteration.
func benchRead(b *testing.B, app *App, user context.Context, read func(*crud.Reader) error) {
	b.ReportAllocs()
	for b.Loop() {
		r, err := app.Reader(user, "ledger")
		if err != nil {
			b.Fatal(err)
		}
		if err := read(r); err != nil {
			b.Fatal(err)
		}
	}
}
