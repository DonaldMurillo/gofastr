package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// ownRows is an entity of a person's own rows, each with a title.
func ownRows(more ...schema.Field) framework.EntityConfig {
	return framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}}, more...)}
}

// boards have cards, which go with their board or, of a board that is only
// marked as deleted, stay.
func boards(soft bool, more ...schema.Field) variant {
	return variant{names: []string{"boards", "cards"}, more: func(app *framework.App, _ bool) {
		boards, cards := ownRows(), ownRows(append(more, schema.Field{Name: "board_id", Type: schema.Relation, To: "boards"})...)
		boards.Scope.SoftDelete = soft
		cards.Relations = []entity.Relation{entity.BelongsTo("board", "boards", "board_id").OnDeleteAction(entity.OnDeleteCascade)}
		app.Entity("boards", boards)
		app.Entity("cards", cards)
	}}
}

// The server deletes a board's cards with it, so the ones that moved away have
// to do so there first.
func TestRowThatMovedAwayOutlivesItsParent(t *testing.T) {
	t.Parallel()
	onBothWith(t, boards(false), func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", boards(false))
		old, keep := b.create("boards", map[string]any{"title": "old"}), b.create("boards", map[string]any{"title": "keep"})
		card := b.create("cards", map[string]any{"title": "my work", "boardId": old})
		b.sync()
		b.offline()
		b.patch("boards", old, map[string]any{"title": "old, to be deleted"})
		b.patch("cards", card, map[string]any{"boardId": keep})
		b.remove("boards", old)
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "boards", "title", map[string]string{keep: "keep"})
		wantRows(t, s, "cards", "title", map[string]string{card: "my work"})
		wantRows(t, b.copy, "cards", "title", map[string]string{card: "my work"})
	})
}

func TestParentStaysWhileTheServerRefusesToLetAChildGo(t *testing.T) {
	t.Parallel()
	refuses := true
	v := boards(false)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("cards").RegisterHook(hook.BeforeUpdate, func(context.Context, any) error {
			if refuses && !browser {
				return errors.New("not now")
			}
			return nil
		})
	}
	s, b := anaOn(t, v)
	old, keep := b.create("boards", map[string]any{"title": "old"}), b.create("boards", map[string]any{"title": "keep"})
	card := b.create("cards", map[string]any{"title": "my work", "boardId": old})
	b.sync()
	b.patch("cards", card, map[string]any{"boardId": keep})
	b.remove("boards", old)
	b.sync()
	b.wantUnsent(1, 1)
	wantRows(t, s, "cards", "title", map[string]string{card: "my work"})
	refuses = false
	b.decide("retry", "cards", card)
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "boards", "title", map[string]string{keep: "keep"})
	wantRows(t, s, "cards", "board_id", map[string]string{card: keep})
}

// A change that does not take a card off its board is nothing the board's
// delete has to wait for.
func TestParentGoesWhileTheServerRefusesOtherChanges(t *testing.T) {
	t.Parallel()
	v := boards(true)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		for _, at := range []hook.HookType{hook.BeforeUpdate, hook.BeforeDelete} {
			app.HookRegistry("cards").RegisterHook(at, func(context.Context, any) error {
				if browser {
					return nil
				}
				return errors.New("not now")
			})
		}
	}
	s, b := anaOn(t, v)
	board := b.create("boards", map[string]any{"title": "old"})
	edited, gone := b.create("cards", map[string]any{"title": "a", "boardId": board}), b.create("cards", map[string]any{"title": "b", "boardId": board})
	b.sync()
	b.patch("cards", edited, map[string]any{"title": "A"})
	b.remove("cards", gone)
	b.remove("boards", board)
	b.sync()
	b.wantUnsent(0, 2)
	if got := s.rows(t, "boards", "deleted_at")[board]; got == "<nil>" {
		t.Error("the board is still there")
	}
}

func TestNewRowOnAParentDeletedSince(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, boards(true))
	board := b.create("boards", map[string]any{"title": "old"})
	b.sync()
	b.offline()
	b.patch("boards", board, map[string]any{"title": "done"})
	card := b.create("cards", map[string]any{"title": "my work", "boardId": board})
	b.remove("boards", board)
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "cards", "title", map[string]string{card: "my work"})
	if got := s.rows(t, "boards", "deleted_at")[board]; got == "<nil>" {
		t.Error("the board is still there")
	}
}

// A row deleted before its parent has hooks of its own that run.
func TestDeletesAreMadeInTheirOrder(t *testing.T) {
	t.Parallel()
	var gone []any
	v := boards(false)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("cards").RegisterHook(hook.AfterDelete, func(_ context.Context, id any) error {
			if !browser {
				gone = append(gone, id)
			}
			return nil
		})
	}
	s, b := anaOn(t, v)
	board := b.create("boards", map[string]any{"title": "old"})
	card := b.create("cards", map[string]any{"title": "x", "boardId": board})
	b.sync()
	b.offline()
	b.patch("boards", board, map[string]any{"title": "gone soon"})
	b.remove("cards", card)
	b.remove("boards", board)
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "boards", "title", map[string]string{})
	if !slices.Equal(gone, []any{card}) {
		t.Errorf("the server ran the card's hook for %v", gone)
	}
}

// A move can depend on rows that point at the one that moves.
func TestMovesGoAfterTheRowsMadeBeforeThem(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"invoices", "lines"}, more: func(app *framework.App, _ bool) {
		invoices := ownRows(states("draft", "sent"))
		invoices.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "send", From: []string{"draft"}, To: "sent"}}}
		app.Entity("invoices", invoices)
		app.Entity("lines", ownRows(schema.Field{Name: "invoice_id", Type: schema.Relation, To: "invoices", Required: true}))
		app.HookRegistry("invoices").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			if crud.TransitionFromContext(ctx) == "" {
				return nil
			}
			id, _ := crud.AuditRecordIDFor(ctx, "invoices")
			tx, _ := db.TxFromContext(ctx)
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM lines WHERE invoice_id = $1`, id).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return errors.New("an invoice needs a line before it is sent")
			}
			return nil
		})
	}}
	s, b := anaOn(t, v)
	there := b.create("invoices", map[string]any{"title": "2026-1"})
	b.sync()
	b.offline()
	b.patch("invoices", there, map[string]any{"title": "2026-01"})
	fresh := b.create("invoices", map[string]any{"title": "2026-2"})
	for _, id := range []string{there, fresh} {
		b.create("lines", map[string]any{"title": "work", "invoiceId": id})
	}
	b.transition("invoices", there, "send")
	b.transition("invoices", fresh, "send")
	b.online()
	b.net.onPost = func([]byte) {
		if _, refused := b.unsent(); refused > 0 {
			t.Error("a change was refused on the way")
		}
	}
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "invoices", "status", map[string]string{there: "sent", fresh: "sent"})
	wantRows(t, s, "invoices", "title", map[string]string{there: "2026-01", fresh: "2026-2"})
}

// Each move needs the one made before it, on a row edited after its own.
func TestMovesAreMadeInTheirOrder(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"steps"}, more: func(app *framework.App, _ bool) {
		steps := ownRows(states("open", "done"))
		steps.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "finish", From: []string{"open"}, To: "done"}}}
		app.Entity("steps", steps)
		app.HookRegistry("steps").RegisterHook(hook.AfterUpdate, func(ctx context.Context, data any) error {
			if crud.TransitionFromContext(ctx) == "" {
				return nil
			}
			tx, _ := db.TxFromContext(ctx)
			var before int
			err := tx.QueryRowContext(ctx, `SELECT count(*) FROM steps WHERE status = 'open' AND title < $1`, crud.AuditPreImageFromContext(ctx)["title"]).Scan(&before)
			if err == nil && before > 0 {
				err = errors.New("the step before is not done")
			}
			return err
		})
	}}
	s, b := anaOn(t, v)
	ids := map[string]string{}
	for _, title := range []string{"a", "b", "c"} {
		ids[title] = b.create("steps", map[string]any{"title": title})
	}
	b.sync()
	b.offline()
	for _, title := range []string{"c", "b", "a"} {
		b.patch("steps", ids[title], map[string]any{"title": title + "!"})
	}
	want := map[string]string{}
	for _, title := range []string{"a", "b", "c"} {
		b.transition("steps", ids[title], "finish")
		want[ids[title]] = "done"
	}
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "steps", "status", want)
}

// What a refused change needed can be saved later in the same sync.
func TestRefusedChangeIsTriedOnceMoreAfterTheOthers(t *testing.T) {
	t.Parallel()
	t.Run("a child of a row that waited for a value", func(t *testing.T) {
		t.Parallel()
		s, b := anaOn(t, owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true}))
		holder := b.create("nodes", map[string]any{"title": "holder", "code": "c1"})
		b.sync()
		b.offline()
		parent := b.create("nodes", map[string]any{"title": "parent", "code": "tmp"})
		b.patch("nodes", holder, map[string]any{"code": "c2"})
		b.patch("nodes", parent, map[string]any{"code": "c1"})
		child := b.create("nodes", map[string]any{"title": "child", "nextId": parent})
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "nodes", "title", map[string]string{holder: "holder", parent: "parent", child: "child"})
	})
	t.Run("a value a later request frees", func(t *testing.T) {
		t.Parallel()
		s, b := anaOn(t, owned("nodes", nil, nil, schema.Field{Name: "code", Type: schema.String, Unique: true}))
		old := b.create("nodes", map[string]any{"title": "old", "code": "milk"})
		b.sync()
		b.offline()
		b.remove("nodes", old)
		want := map[string]string{b.create("nodes", map[string]any{"title": "new", "code": "milk"}): "milk"}
		for i := range maxOps {
			code := fmt.Sprint("n", i)
			want[b.create("nodes", map[string]any{"title": "x", "code": code})] = code
		}
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "nodes", "code", want)
	})
	t.Run("all a request holds is refused", func(t *testing.T) {
		t.Parallel()
		s, b := anaOn(t, owned("nodes", nil, nil, schema.Field{Name: "code", Type: schema.String, Unique: true}, schema.Field{Name: "text", Type: schema.Text}))
		first, second := b.create("nodes", map[string]any{"title": "a", "code": "c1"}), b.create("nodes", map[string]any{"title": "b", "code": "c2"})
		b.sync()
		b.offline()
		long := strings.Repeat("x", maxOpBytes*2/3)
		b.patch("nodes", first, map[string]any{"code": "tmp", "text": long})
		b.patch("nodes", second, map[string]any{"code": "c3", "text": long})
		b.patch("nodes", first, map[string]any{"code": "c2"})
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "nodes", "code", map[string]string{first: "c2", second: "c3"})
	})
}

// A row the browser only marks as deleted keeps its values, and what they
// block, until the server has the delete.
func TestDeletedRowLetsGoOfItsValues(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	phone := signedIn(t, s, "ana@example.com", variant{})
	list := b.create("lists", map[string]any{"name": "L"})
	there := b.create("tasks", map[string]any{"title": "there", "slug": "bread", "listId": list})
	b.sync()
	b.offline()
	b.remove("tasks", there)
	b.remove("tasks", b.create("tasks", map[string]any{"title": "a try", "slug": "milk", "listId": list}))
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	if _, err := s.db.Exec(`UPDATE tasks SET slug = NULL`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, slug := range []string{"milk", "bread"} {
		want[phone.create("tasks", map[string]any{"title": "new", "slug": slug})] = slug
	}
	phone.sync()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, b.copy, "tasks", "slug", want)
	b.remove("lists", list)
}

// Nothing the person did is in the way of this row, so waiting brings nothing.
func TestRowThatFitsBesideNothingIsReported(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	if _, err := b.copy.db.Exec(`UPDATE _localfirst_state SET value = '1' WHERE key = 'applying';
		INSERT INTO tasks (id, title, slug, status, user_id) VALUES ('stray', 'x', 'milk', 'todo', 'nobody');
		UPDATE _localfirst_state SET value = '0' WHERE key = 'applying'`); err != nil {
		t.Fatal(err)
	}
	phone := signedIn(t, s, "ana@example.com", variant{})
	phone.create("tasks", map[string]any{"title": "Milk", "slug": "milk"})
	phone.sync()
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("the sync says that the browser has every row")
	}
}

// A read hook can give a field another value each time.
func TestSyncEndsThoughRowsNeverAgree(t *testing.T) {
	t.Parallel()
	const rows = 700
	for name, field := range map[string]string{"a key that is no field": "link", "a field": "title"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b := anaOn(t, signing(field))
			for i := range rows {
				s.addTask(t, b, testID(i), pad(i, 13<<10))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := b.copy.b.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if got := len(b.copy.rows(t, "tasks", "title")); got != rows {
				t.Errorf("%d rows here, want %d", got, rows)
			}
			posts := b.net.posts.Load()
			b.sync()
			if n := b.net.posts.Load() - posts; (n == 1) != (field == "link") {
				t.Errorf("a sync with nothing new took %d requests", n)
			}
		})
	}
}

// signing gives field another value each time a task is read on the server.
func signing(field string) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		n := 0
		framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
			for _, r := range p.Results {
				n++
				r[field] = fmt.Sprintf("https://files.example/x?n=%d", n)
			}
			return nil
		})
	}}
}

func TestLinkToAnIntegerKey(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"boards", "cards"}, more: func(app *framework.App, _ bool) {
		boards := ownRows(schema.Field{Name: "num", Type: schema.Int, Required: true})
		boards.PrimaryKey = []string{"num"}
		app.Entity("boards", boards)
		app.Entity("cards", ownRows(schema.Field{Name: "board_id", Type: schema.Relation, To: "boards"}))
	}}
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", v)
		b.offline()
		card := b.create("cards", map[string]any{"title": "c"})
		for i := range maxOps {
			b.create("cards", map[string]any{"title": fmt.Sprint(i)})
		}
		if status, row := b.api("POST", "/boards", map[string]any{"num": 7, "title": "x"}); status != http.StatusCreated {
			t.Fatal(status, row)
		}
		b.patch("cards", card, map[string]any{"boardId": "7"})
		b.online()
		b.net.onPost = func([]byte) {
			if _, refused := b.unsent(); refused > 0 {
				t.Error("a change was refused on the way")
			}
		}
		b.sync()
		b.wantUnsent(0, 0)
		if got := s.rows(t, "cards", "board_id")[card]; got != "7" {
			t.Errorf("the card's board on the server: %q, want 7", got)
		}
	})
}

func TestDeepValueHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, tasksWith(schema.Field{Name: "extra", Type: schema.JSON}))
	id, other := b.create("tasks", map[string]any{"title": "x"}), b.create("tasks", map[string]any{"title": "y"})
	b.sync()
	deep := func(n int) map[string]any {
		return map[string]any{"extra": json.RawMessage(strings.Repeat("[", n) + strings.Repeat("]", n))}
	}
	for _, n := range []int{9990, 9996, 9997, 9998, 9999} {
		title := fmt.Sprint("beside one that is ", n, " deep")
		b.patch("tasks", id, deep(n))
		b.patch("tasks", other, map[string]any{"title": title})
		b.sync()
		if waiting, _ := b.unsent(); waiting != 0 {
			t.Errorf("%d deep: %d changes wait", n, waiting)
		}
		if got := s.rows(t, "tasks", "title")[other]; got != title {
			t.Errorf("%d deep: the other task on the server is %q", n, got)
		}
	}
	b.wantUnsent(0, 1)
}

func TestEmptyNewRowIsSent(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, owned("nodes", nil, nil))
	id := b.create("nodes", map[string]any{})
	b.sync()
	if _, ok := s.rows(t, "nodes", "title")[id]; !ok {
		t.Error("the empty new row did not reach the server")
	}
}
