package crud

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestSoftDeleteStoresCanonicalTimestampLayout(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`
		CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP);
		INSERT INTO docs (id, title) VALUES ('d1', 'One'), ('d2', 'Two');
	`); err != nil {
		t.Fatal(err)
	}
	ent := entity.Define("docs", entity.EntityConfig{
		Table: "docs",
		Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{
			{Name: "id", Type: schema.String},
			{Name: "title", Type: schema.String},
			{Name: "deleted_at", Type: schema.Timestamp},
		},
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, db)

	req := httptest.NewRequest("DELETE", "/docs/d1", nil)
	if err := ch.doDelete(context.Background(), req, "d1"); err != nil {
		t.Fatalf("doDelete: %v", err)
	}
	type docRow struct {
		ID string `json:"id"`
	}
	if n, err := NewTypedQuery[docRow](ch).Where(entity.NewStringColumn("id").Eq("d2")).DeleteAll(context.Background()); err != nil || n != 1 {
		t.Fatalf("DeleteAll = (%d, %v), want (1, nil)", n, err)
	}
	for _, id := range []string{"d1", "d2"} {
		var raw string
		if err := db.QueryRow(`SELECT deleted_at || '' FROM docs WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		parsed, err := time.Parse(schema.TimestampLayout, raw)
		if err != nil || schema.FormatTimestamp(parsed) != raw {
			t.Errorf("%s deleted_at = %q, want canonical UTC TimestampLayout (%s): %v", id, raw, schema.TimestampLayout, err)
		}
	}
}
