package crud

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func TestEagerLoadScrubsSoftDeleteAndHidden(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT, deleted_at TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, secret TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "users", []map[string]any{
		{"id": "u1", "name": "alice", "password_hash": "HASHSECRET", "deleted_at": nil},
		{"id": "u2", "name": "ghost", "password_hash": "HASH2", "deleted_at": "2026-01-01"},
	})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "author_id": "u1"}, {"id": "p2", "author_id": "u2"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c1", "post_id": "p1", "body": "live", "secret": "SHH", "deleted_at": nil},
		{"id": "c2", "post_id": "p1", "body": "trashed", "secret": "SHH2", "deleted_at": "2026-01-01"},
	})
	usersEnt := entity.Define("users", entity.EntityConfig{Name: "users", Table: "users", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}})
	commentsEnt := entity.Define("comments", entity.EntityConfig{Name: "comments", Table: "comments", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("body"), {Name: "secret", Type: schema.String, Hidden: true}}})
	postsEnt := entity.Define("posts", entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")}})
	reg := stubRegistry{byName: map[string]*entity.Entity{"users": usersEnt, "comments": commentsEnt, "posts": postsEnt}}
	rels := []entity.Relation{entity.HasMany("comments", "comments", "post_id"), entity.BelongsTo("author", "users", "author_id")}
	got, err := EagerLoad(context.Background(), conn, postsEnt, rels, []string{"p1", "p2"}, reg)
	mustNoErr(t, err)
	comments, _ := got["p1"]["comments"].([]map[string]any)
	if len(comments) != 1 || comments[0]["body"] != "live" || comments[0]["secret"] != nil {
		t.Fatalf("comments = %v", comments)
	}
	if author, _ := got["p1"]["author"].(map[string]any); author == nil || author["password_hash"] != nil {
		t.Fatalf("p1 author = %v", author)
	}
	if _, present := got["p2"]["author"]; present {
		t.Errorf("soft-deleted u2 resurfaced as p2 author")
	}
}

func versionedComments(t *testing.T) (*sql.DB, *entity.Entity, versionedStubRegistry) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, legacy_secret TEXT)`)
	seedRows(t, conn, "comments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "hello", "legacy_secret": "do-not-expose"}})
	v1 := entity.Define("comments", entity.EntityConfig{Fields: []schema.Field{strField("post_id"), strField("body"), {Name: "legacy_secret", Type: schema.String, Hidden: true}}}.WithTimestamps(false))
	v1.Version = "/api/v1"
	v2 := entity.Define("comments", entity.EntityConfig{Fields: []schema.Field{strField("post_id"), strField("body"), strField("legacy_secret")}}.WithTimestamps(false))
	v2.Version = "/api/v2"
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	posts.Version = "/api/v1"
	return conn, posts, versionedStubRegistry{ents: []*entity.Entity{v1, v2}}
}

func TestEagerLoadScrubsByRequestVersion(t *testing.T) {
	conn, posts, reg := versionedComments(t)
	got, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, reg)
	mustNoErr(t, err)
	if comments, _ := got["p1"]["comments"].([]map[string]any); len(comments) != 1 || comments[0]["legacy_secret"] != nil {
		t.Fatalf("v1 comments = %v", comments)
	}
}

func TestEagerLoadFailsOnUnresolvedTarget(t *testing.T) {
	conn, _, reg := versionedComments(t)
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	_, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, reg)
	mustErr(t, err)
}

func TestEagerLoadFailsOnNilTarget(t *testing.T) {
	conn, _, _ := versionedComments(t)
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	_, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, nilTargetRegistry{})
	mustErr(t, err)
}

func TestEagerLoadDropsUndeclaredColumns(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT, ssn TEXT, folder_id TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, person_id TEXT)`,
		`CREATE TABLE note_people (note_id TEXT, person_id TEXT)`)
	seedRows(t, conn, "people", []map[string]any{{"id": "u1", "name": "alice", "ssn": "SSN-123", "folder_id": "n1"}})
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "person_id": "u1"}})
	seedRows(t, conn, "note_people", []map[string]any{{"note_id": "n1", "person_id": "u1"}})
	people := entity.Define("people", entity.EntityConfig{Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	notes := entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{strField("person_id")}}.WithTimestamps(false))
	linked := entity.ManyToMany("linked", "people", "note_people", "note_id", "person_id")
	linked.ForeignKey = []string{"person_id"}
	rels := []entity.Relation{entity.BelongsTo("person", "people", "person_id"), entity.HasMany("filed", "people", "folder_id"), linked}
	got, err := EagerLoad(context.Background(), conn, notes, rels, []string{"n1"}, versionedStubRegistry{ents: []*entity.Entity{people, notes}})
	mustNoErr(t, err)
	var rows []map[string]any
	if m, ok := got["n1"]["person"].(map[string]any); ok {
		rows = append(rows, m)
	}
	for _, name := range []string{"filed", "linked"} {
		ms, _ := got["n1"][name].([]map[string]any)
		rows = append(rows, ms...)
	}
	if len(rows) != 3 {
		t.Fatalf("loaded %d rows, want 3: %v", len(rows), got["n1"])
	}
	for _, row := range rows {
		if row["name"] != "alice" || row["id"] != "u1" || row["ssn"] != nil || row["folder_id"] != nil {
			t.Errorf("bad eager row: %v", row)
		}
	}
}
