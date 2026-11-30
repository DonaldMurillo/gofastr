package framework

import (
	"context"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

func TestExportSourcesAreTheDataGraphTables(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := newPivotApp(t, db)
	app.Registry.Register(entity.Define("post_notes", entity.EntityConfig{
		Table: "Posts",
		Fields: []schema.Field{
			{Name: "note", Type: schema.String},
			{Name: "Title", Type: schema.String},
			{Name: "seen", Type: schema.Timestamp},
			{Name: "due", Type: schema.Date},
		},
	}.WithTimestamps(false)))
	g, err := app.buildDataGraph()
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := app.collectSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byTable := map[string]exportSource{}
	for _, s := range srcs {
		if s.source != "entity" && s.source != "pivot" {
			continue
		}
		dt := g.tables[asciicase.Lower(s.table)]
		if dt == nil || s.name != dt.name || !slices.Equal(s.primaryKey, dt.key) || (s.source == "pivot") != dt.pivot {
			t.Errorf("source %+v is not the graph's table %+v", s, dt)
		}
		byTable[s.table] = s
	}
	posts, ok := byTable["Posts"]
	if !ok || posts.name != "post_notes" {
		t.Fatalf("the posts table is exported as %+v, want the first entity's name and spelling", byTable)
	}
	for _, col := range []string{"note", "owner_id", "title"} {
		if n := countFold(posts.columns, col); n != 1 {
			t.Errorf("posts source carries %q %d times in %v, want once", col, n, posts.columns)
		}
	}
	if !slices.Equal(posts.timestamps, []string{"seen"}) || !slices.Equal(posts.dates, []string{"due"}) {
		t.Errorf("posts timestamps %v dates %v", posts.timestamps, posts.dates)
	}
	if pt := byTable["post_tags"]; pt.source != "pivot" || !slices.Equal(pt.columns, []string{"post_id", "tag_id"}) {
		t.Errorf("post_tags source = %+v", pt)
	}
	if len(byTable) != 3 {
		t.Errorf("registry sources = %v, want posts, tags and post_tags", byTable)
	}
}

func countFold(cols []string, want string) int {
	n := 0
	for _, c := range cols {
		if asciicase.Lower(c) == want {
			n++
		}
	}
	return n
}
