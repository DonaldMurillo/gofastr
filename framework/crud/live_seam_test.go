package crud

import (
	"context"
	"fmt"
	"slices"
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
	ch.Changes = sink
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
	ch.Changes = sink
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
