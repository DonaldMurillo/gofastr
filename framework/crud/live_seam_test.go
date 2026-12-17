package crud

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

type sinkCall struct {
	entity, id string
	values     map[string]any
	inTx       bool
}

type recordingSink struct {
	by    []string
	mu    sync.Mutex
	calls []sinkCall
}

func (s *recordingSink) ByColumns(string) []string { return s.by }

func (s *recordingSink) Changed(ctx context.Context, entity, id string, values map[string]any) {
	_, inTx := db.CommitQueueFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, sinkCall{entity, id, values, inTx})
}

func (s *recordingSink) last(t *testing.T) sinkCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		t.Fatal("the sink heard nothing")
	}
	c := s.calls[len(s.calls)-1]
	s.calls = nil
	return c
}

func held(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

func TestWritesTellTheSinkOldAndNewByValues(t *testing.T) {
	installSecurityOwnerExtractor(t)
	conn := setupDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, lane TEXT, title TEXT)`)
	cards := entity.Define("cards", makeEntityConfig("cards", "cards", "user_id", []schema.Field{
		{Name: "user_id", Type: schema.String},
		{Name: "lane", Type: schema.String},
		{Name: "title", Type: schema.String},
	}))
	ch := NewCrudHandler(cards, conn)
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink
	ctx := handler.SetUser(context.Background(), &testUser{id: "alice"})

	row, err := ch.CreateOne(ctx, map[string]any{"lane": "todo", "title": "a"})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(row["id"])
	c := sink.last(t)
	if c.entity != "cards" || c.id != id || !c.inTx || !slices.Equal(held(c.values["lane"]), []string{"todo"}) {
		t.Fatalf("create told %+v", c)
	}

	if _, err := ch.UpdateOne(ctx, id, map[string]any{"lane": "done"}); err != nil {
		t.Fatal(err)
	}
	if c := sink.last(t); !slices.Equal(held(c.values["lane"]), []string{"todo", "done"}) {
		t.Fatalf("update told lane %v, want [todo done]", c.values["lane"])
	}

	if _, err := ch.UpdateOne(ctx, id, map[string]any{"title": "b"}); err != nil {
		t.Fatal(err)
	}
	if c := sink.last(t); !slices.Equal(held(c.values["lane"]), []string{"done", "done"}) {
		t.Fatalf("title-only update told lane %v, want [done done]", c.values["lane"])
	}

	if err := ch.DeleteOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	if c := sink.last(t); c.id != id || !slices.Equal(held(c.values["lane"]), []string{"done"}) {
		t.Fatalf("delete told %+v, want lane [done]", c)
	}
}

// A nested write of another record must not borrow the outer write's
// pre-image: its old values are unknown, never the outer row's.
func TestNestedWriteDoesNotBorrowPreImage(t *testing.T) {
	installSecurityOwnerExtractor(t)
	conn := setupDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, lane TEXT)`)
	cards := entity.Define("cards", makeEntityConfig("cards", "cards", "user_id", []schema.Field{
		{Name: "user_id", Type: schema.String},
		{Name: "lane", Type: schema.String},
	}))
	ch := NewCrudHandler(cards, conn)
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink
	ctx := handler.SetUser(context.Background(), &testUser{id: "alice"})
	a, _ := ch.CreateOne(ctx, map[string]any{"lane": "x"})
	sink.last(t)
	pre := map[string]any{"id": fmt.Sprint(a["id"]), "lane": "outer"}
	ctx = WithAuditPreImage(ctx, pre)
	ch.stageChange(ctx, "entity.updated", map[string]any{"id": "other", "lane": "y"})
	if c := sink.last(t); c.values["lane"] != nil {
		t.Fatalf("a write to another record used the outer pre-image: %v", c.values["lane"])
	}
}

// queueSink hears a change only when its transaction's commit queue runs,
// as the live data hub does.
type queueSink struct{ recordingSink }

func (s *queueSink) Changed(ctx context.Context, entity, id string, values map[string]any) {
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		s.recordingSink.Changed(ctx, entity, id, values)
		return
	}
	q.Add(func() { s.recordingSink.Changed(ctx, entity, id, values) })
}

func (s *queueSink) heard() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		out = append(out, c.entity)
	}
	slices.Sort(out)
	return out
}

// cascadeSinkWorld is posts with a cascade write of notes (has-many) and
// of a registered links pivot (many-to-many), note n1 seeded, and a
// queueSink on the posts handler.
func cascadeSinkWorld(t *testing.T) (*CrudHandler, *sql.DB, *queueSink) {
	t.Helper()
	conn := setupDB(t,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`,
		`CREATE TABLE links (id TEXT PRIMARY KEY, post_id TEXT, note_id TEXT)`,
	)
	public := &entity.ExposureConfig{Public: true}
	key := schema.Field{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}
	posts := entity.Define("posts", entity.EntityConfig{
		Table:  "posts",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Relations: []entity.Relation{
			entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true),
			entity.ManyToMany("tagged", "notes", "links", "post_id", "note_id").WithCascadeWrite(true),
		},
		Exposure: public,
	}.WithTimestamps(false))
	notes := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{key, {Name: "post_id", Type: schema.String}, {Name: "body", Type: schema.String}},
		Exposure: public,
	}.WithTimestamps(false))
	links := entity.Define("links", entity.EntityConfig{
		Table:    "links",
		Fields:   []schema.Field{key, {Name: "post_id", Type: schema.String}, {Name: "note_id", Type: schema.String}},
		Exposure: public,
	}.WithTimestamps(false))
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "body": "old"}})
	ch := NewCrudHandler(posts, conn).WithJSONCase(CaseSnake)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"posts": posts, "notes": notes, "links": links}}
	sink := &queueSink{}
	ch.changes = sink
	return ch, conn, sink
}

// A cascade writes its children through a handler of their own. That
// handler tells the parent's sink, so a page watching only the child or
// the pivot hears the write once the outer transaction commits, and
// nothing when it rolls back.
func TestCascadeChildrenTellTheSink(t *testing.T) {
	for _, commit := range []bool{true, false} {
		t.Run(fmt.Sprintf("commit=%v", commit), func(t *testing.T) { cascadeThenFinish(t, commit) })
	}
}

// cascadeThenFinish writes a post with a new note, an update of n1 and a
// link in one transaction, then commits or rolls it back.
func cascadeThenFinish(t *testing.T, commit bool) {
	ch, conn, sink := cascadeSinkWorld(t)
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	ctx, q := db.WithTxQueue(context.Background(), tx)
	if _, err := ch.CreateOne(ctx, map[string]any{
		"title": "t",
		"notes": []any{map[string]any{"body": "new"}},
		// n1 named with more fields: an update of n1 and a link.
		"tagged": []any{map[string]any{"id": "n1", "body": "edited"}},
	}); err != nil {
		t.Fatal(err)
	}
	want := []string(nil)
	if commit {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		q.RunAfterCommit()
		// the new note, n1's update and the link
		want = []string{"links", "notes", "notes", "posts"}
	}
	if got := sink.heard(); !slices.Equal(got, want) {
		t.Fatalf("commit=%v: the cascade told the sink %v, want %v", commit, got, want)
	}
}

// R2 old 5: an upsert that found no row may still update one another
// writer inserted first, so its change leaves every By column unknown;
// one that read the row held it to the write (FOR UPDATE on Postgres),
// so it names the old and new values.
func TestUpsertWithoutAPreImageLeavesByColumnsUnknown(t *testing.T) {
	installSecurityOwnerExtractor(t)
	conn := setupDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, lane TEXT)`)
	cards := entity.Define("cards", makeEntityConfig("cards", "cards", "user_id", []schema.Field{
		{Name: "user_id", Type: schema.String},
		{Name: "lane", Type: schema.String},
	}))
	ch := NewCrudHandler(cards, conn)
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink
	ctx := handler.SetUser(context.Background(), &testUser{id: "alice"})

	if _, err := ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "todo"}); err != nil {
		t.Fatal(err)
	}
	if c := sink.last(t); c.id != "c1" || len(c.values) != 0 {
		t.Fatalf("an upsert that read no row told %+v, want no By values", c)
	}
	if _, err := ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "done"}); err != nil {
		t.Fatal(err)
	}
	if c := sink.last(t); !slices.Equal(held(c.values["lane"]), []string{"todo", "done"}) {
		t.Fatalf("an upsert of a row it read told lane %v, want [todo done]", c.values["lane"])
	}
}

// interleaved runs another writer's statement just before the upsert's
// INSERT, between its read of the row and its write. It hides BeginTx,
// as a DBExecutor wrapper may, so the write runs outside a transaction.
type interleaved struct {
	DBExecutor
	stmt string
}

func (x interleaved) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if x.stmt != "" && strings.HasPrefix(q, "INSERT INTO cards") {
		if _, err := x.ExecContext(ctx, x.stmt); err != nil {
			panic(err)
		}
	}
	return x.DBExecutor.QueryRowContext(ctx, q, args...)
}

// R4 old 5: a write outside a transaction cannot hold the row it read to
// its write, so another writer can move the row in between; the upsert
// case below has one move it from A to B. Its change leaves every By
// column unknown rather than name a pre-image the row no longer had, so
// a page open on lane B still hears it.
func TestWriteOutsideATransactionLeavesByColumnsUnknown(t *testing.T) {
	installSecurityOwnerExtractor(t)
	for name, write := range map[string]func(ctx context.Context, ch *CrudHandler) error{
		"upsert": func(ctx context.Context, ch *CrudHandler) error {
			_, err := ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "C"})
			return err
		},
		"update": func(ctx context.Context, ch *CrudHandler) error {
			_, err := ch.UpdateOne(ctx, "c1", map[string]any{"lane": "C"})
			return err
		},
		"delete": func(ctx context.Context, ch *CrudHandler) error {
			return ch.DeleteOne(ctx, "c1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			conn := setupDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, lane TEXT)`)
			if _, err := conn.Exec(`INSERT INTO cards VALUES ('c1', 'alice', 'A')`); err != nil {
				t.Fatal(err)
			}
			cards := entity.Define("cards", makeEntityConfig("cards", "cards", "user_id", []schema.Field{
				{Name: "user_id", Type: schema.String},
				{Name: "lane", Type: schema.String},
			}))
			ch := NewCrudHandler(cards, interleaved{conn, `UPDATE cards SET lane = 'B'`})
			sink := &recordingSink{by: []string{"lane"}}
			ch.changes = sink
			if err := write(handler.SetUser(context.Background(), &testUser{id: "alice"}), ch); err != nil {
				t.Fatal(err)
			}
			if c := sink.last(t); len(c.values) != 0 {
				t.Fatalf("a %s outside a transaction told lane %v, want it unknown", name, c.values["lane"])
			}
		})
	}
}
