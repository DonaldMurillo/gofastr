package crud

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Return the pivot key as []byte, like lib/pq for a native UUID column.
type bytePivotDB struct{ *sql.DB }

func (db bytePivotDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return db.DB.QueryContext(ctx, "SELECT id, label, CAST(__parent_id AS BLOB) AS __parent_id FROM ("+q+")", args...)
}

func TestEagerLoadManyToManyByteParentKey(t *testing.T) {
	ch, db, reg := covRelWorld(t)
	rel := entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")
	got, err := EagerLoad(t.Context(), bytePivotDB{db}, ch.Entity, []entity.Relation{rel}, []string{"p1", "p2"}, reg)
	if err != nil {
		t.Fatal(err)
	}
	tags, _ := got["p1"]["tags"].([]map[string]any)
	if len(tags) != 2 || got["p2"]["tags"] != nil {
		t.Fatalf("loaded tags = %v, want both tags on p1 only", got)
	}
}

// EagerLoad joins on each entity's own key column, not a fixed "id".
func TestEagerLoadJoinsOnDeclaredKeys(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t,
		`CREATE TABLE skus (sku TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE lines (code TEXT PRIMARY KEY, sku_id TEXT)`,
		`CREATE TABLE tags (slug TEXT PRIMARY KEY, label TEXT, __parent_id TEXT)`,
		`CREATE TABLE line_tags (line_code TEXT, tag_slug TEXT)`,
	)
	seedRows(t, db, "skus", []map[string]any{{"sku": "k1", "name": "Bolt"}})
	seedRows(t, db, "lines", []map[string]any{{"code": "l1", "sku_id": "k1"}})
	seedRows(t, db, "tags", []map[string]any{{"slug": "t1", "label": "steel", "__parent_id": "metals"}})
	seedRows(t, db, "line_tags", []map[string]any{{"line_code": "l1", "tag_slug": "t1"}})

	skus := entity.Define("skus", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "sku", Type: schema.String}, {Name: "name", Type: schema.String}},
		PrimaryKey: []string{"sku"},
	}.WithTimestamps(false))
	tags := entity.Define("tags", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "slug", Type: schema.String}, {Name: "label", Type: schema.String}, {Name: "__parent_id", Type: schema.String}},
		PrimaryKey: []string{"slug"},
	}.WithTimestamps(false))
	tagged := entity.ManyToMany("tags", "tags", "line_tags", "line_code", "tag_slug")
	tagged.ForeignKey = []string{"tag_slug"} // EagerLoad validates ForeignKey for every shape
	lines := entity.Define("lines", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "code", Type: schema.String}, {Name: "sku_id", Type: schema.String}},
		PrimaryKey: []string{"code"},
		Relations:  []entity.Relation{entity.BelongsTo("sku", "skus", "sku_id"), tagged},
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"skus": skus, "tags": tags, "lines": lines}}

	got, err := EagerLoad(ctx, db, lines, lines.Config.Relations, []string{"l1"}, reg)
	if err != nil {
		t.Fatalf("EagerLoad: %v", err)
	}
	if sku, _ := got["l1"]["sku"].(map[string]any); sku["name"] != "Bolt" {
		t.Errorf("belongs_to through sku = %v, want the Bolt row", got["l1"]["sku"])
	}
	if tagRows, _ := got["l1"]["tags"].([]map[string]any); len(tagRows) != 1 || tagRows[0]["label"] != "steel" || tagRows[0]["__parent_id"] != "metals" {
		t.Errorf("many_to_many through slug = %v, want the steel row with its own __parent_id", got["l1"]["tags"])
	}
}

// A composite-key parent has no one column for the ids to name.
func TestEagerLoadRefusesCompositeParent(t *testing.T) {
	db := setupDB(t, `CREATE TABLE enrollments (student_id TEXT, course_id TEXT, PRIMARY KEY (student_id, course_id))`)
	ent := entity.Define("enrollments", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "student_id", Type: schema.String, Required: true},
			{Name: "course_id", Type: schema.String, Required: true},
		},
		PrimaryKey: []string{"student_id", "course_id"},
		Relations:  []entity.Relation{entity.HasMany("grades", "grades", "student_id")},
	}.WithTimestamps(false))
	_, err := EagerLoad(context.Background(), db, ent, ent.Config.Relations, []string{"s1\x1fc1"})
	if !errors.Is(err, entity.ErrCompositeKey) {
		t.Fatalf("EagerLoad on a composite parent: err = %v, want ErrCompositeKey", err)
	}
}
