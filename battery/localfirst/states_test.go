package localfirst

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func states(values ...string) schema.Field {
	return schema.Field{Name: "status", Type: schema.Enum, Values: values, Default: values[0]}
}

// Two moves lead to the same state, and each leaves its own stamp.
func TestServerMakesTheMoveThePersonMade(t *testing.T) {
	t.Parallel()
	v := owned("tickets", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "resolve", From: []string{"open"}, To: "closed", Stamp: "resolved_at"},
		{Key: "reject", From: []string{"open"}, To: "closed", Stamp: "rejected_at"},
		{Key: "reopen", From: []string{"closed"}, To: "open", Stamp: "reopened_at"},
	}}, nil, states("open", "closed"),
		schema.Field{Name: "resolved_at", Type: schema.Timestamp}, schema.Field{Name: "rejected_at", Type: schema.Timestamp},
		schema.Field{Name: "reopened_at", Type: schema.Timestamp})
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", v)
		b.offline()
		fresh := b.create("tickets", map[string]any{"title": "x"})
		b.transition("tickets", fresh, "reject")
		b.online()
		b.sync()
		b.offline()
		b.transition("tickets", fresh, "reopen", "reject")
		there := b.create("tickets", map[string]any{"title": "y"})
		b.transition("tickets", there, "resolve", "reopen")
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "tickets", "status", map[string]string{fresh: "closed", there: "open"})
		for id, want := range map[string][3]bool{fresh: {false, true, true}, there: {true, false, true}} {
			for i, stamp := range []string{"resolved_at", "rejected_at", "reopened_at"} {
				if got := s.rows(t, "tickets", stamp)[id] != "<nil>"; got != want[i] {
					t.Errorf("%s has %s: %v, want %v", id, stamp, got, want[i])
				}
			}
		}
	})
}

// A shorter way to the same state may ask for a permission the person lacks.
func TestServerTakesNoShortcut(t *testing.T) {
	t.Parallel()
	v := owned("jobs", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "force_close", From: []string{"open", "doing"}, To: "closed", Permission: "jobs:force"},
		{Key: "begin", From: []string{"open"}, To: "doing"},
		{Key: "finish", From: []string{"doing"}, To: "closed"},
	}}, nil, states("open", "doing", "closed"))
	s, b := anaOn(t, v)
	b.offline()
	id := b.create("jobs", map[string]any{"title": "x"})
	b.transition("jobs", id, "begin", "finish")
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "jobs", "status", map[string]string{id: "closed"})
}

// The server's row is ahead: it makes the moves that are left.
func TestMovesTheServerIsPastAreSkipped(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	one := signedUp(t, s, "ana@example.com")
	id := one.create("tasks", map[string]any{"title": "x"})
	one.sync()
	two := signedIn(t, s, "ana@example.com", variant{})
	one.offline()
	one.transition("tasks", id, "begin", "finish")
	two.transition("tasks", id, "begin")
	two.sync()
	one.online()
	one.sync()
	one.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "status", map[string]string{id: "done"})

	one.offline()
	one.transition("tasks", id, "reopen", "begin")
	two.sync()
	two.transition("tasks", id, "reopen")
	two.sync()
	if _, err := s.db.Exec(`UPDATE tasks SET status = 'done' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	one.online()
	one.sync()
	wantRows(t, s, "tasks", "status", map[string]string{id: "doing"})
}

func TestStateThatIsNotReachedIsRefused(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review"},
		{Key: "publish", From: []string{"review"}, To: "published", System: true},
	}}, nil, states("draft", "review", "published"))
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", v)
		kept := op{Entity: "posts", ID: testID(9), New: true, Set: set("title", `"x"`)}
		if no := b.send(kept); len(no) != 0 {
			t.Fatalf("a plain create: %v", no)
		}
		submit, publish := move{Key: "submit", From: "draft"}, move{Key: "publish", From: "review"}
		for name, o := range map[string]op{
			"a new row past its first state": {ID: testID(1), New: true, Set: set("title", `"x"`, "status", `"published"`)},
			"a state there is not":           {ID: testID(2), New: true, Set: set("title", `"x"`, "status", `"nonsense"`)},
			"moves that end elsewhere":       {ID: testID(3), New: true, Set: set("title", `"x"`, "status", `"published"`), Moves: []move{submit}},
			"a move only the app makes":      {ID: testID(4), New: true, Set: set("title", `"x"`, "status", `"published"`), Moves: []move{submit, publish}},
			"a move there is not":            {ID: testID(5), New: true, Set: set("title", `"x"`, "status", `"review"`), Moves: []move{{Key: "jump", From: "draft"}}},
			"a state with no move":           {ID: kept.ID, Set: set("status", `"review"`)},
			"the app's move on its own":      {ID: kept.ID, Set: set("status", `"published"`), Moves: []move{publish}},
		} {
			o.Entity = "posts"
			if no := b.send(o); len(no) != 1 || no[0].Status < 400 || no[0].Status >= http.StatusInternalServerError {
				t.Errorf("%s: refused %v, want one refusal", name, no)
			}
		}
		wantRows(t, s, "posts", "status", map[string]string{kept.ID: "draft"})
	})
}

// The server took the new record and not its moves, and cannot say what the
// record is there, for the person has too many.
func TestUndoOfTheMovesOfANewRow(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{maxRows: 1, more: func(app *framework.App, browser bool) {
		app.HookRegistry("tasks").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			if !browser && crud.TransitionFromContext(ctx) == "finish" {
				return errors.New("not yet")
			}
			return nil
		})
	}})
	b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.offline()
	id := b.create("tasks", map[string]any{"title": "two"})
	b.transition("tasks", id, "begin", "finish")
	b.online()
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("the sync says that the browser has every row")
	}
	b.wantUnsent(0, 1)
	b.decide("undo", "tasks", id)
	if state, done := b.copy.rows(t, "tasks", "status")[id], b.copy.rows(t, "tasks", "done_at")[id]; state != "todo" || done != "<nil>" {
		t.Errorf("the task is %q, done at %s", state, done)
	}
}

// The moves of an earlier sync are not made again with a later edit.
func TestMovesAreMadeOnce(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.transition("tasks", id, "begin", "finish", "reopen")
	b.sync()
	before := s.rows(t, "tasks", "done_at")
	b.patch("tasks", id, map[string]any{"title": "Bread"})
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "Bread"})
	wantRows(t, s, "tasks", "done_at", before)
}

// A record may start in any of the Initial states, not only the field's default.
func TestNewRowStartsWhereThePersonStartedIt(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Initial: []string{"draft", "review"}, Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review"},
		{Key: "publish", From: []string{"review"}, To: "published"},
	}}, nil, states("draft", "review", "published"))
	s, b := anaOn(t, v)
	b.offline()
	id := b.create("posts", map[string]any{"title": "x", "status": "review"})
	b.transition("posts", id, "publish")
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "posts", "status", map[string]string{id: "published"})
}

// Another row can take the key of one that is gone.
func TestMovesOfADeletedRowAreNotTheNextOnes(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"things"}, more: func(app *framework.App, _ bool) {
		things := ownRows(schema.Field{Name: "code", Type: schema.String, Required: true}, states("todo", "doing", "done"))
		things.PrimaryKey = []string{"code"}
		things.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
			{Key: "begin", From: []string{"todo"}, To: "doing"}, {Key: "finish", From: []string{"doing"}, To: "done"}}}
		app.Entity("things", things)
	}}
	for name, between := range map[string]func(b *browser){"synced since": (*browser).sync, "not synced since": func(*browser) {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b := anaOn(t, v)
			fresh := func() {
				if status, row := b.api("POST", "/things", map[string]any{"code": "K1", "title": "x"}); status != http.StatusCreated {
					t.Fatal(status, row)
				}
			}
			fresh()
			b.transition("things", "K1", "begin")
			between(b)
			b.transition("things", "K1", "finish")
			b.remove("things", "K1")
			between(b)
			fresh()
			b.sync()
			b.wantUnsent(0, 0)
			var state string
			if err := s.db.QueryRow(`SELECT status FROM things WHERE code = 'K1'`).Scan(&state); err != nil || state != "todo" {
				t.Errorf("on the server: %q, %v", state, err)
			}
		})
	}
}
