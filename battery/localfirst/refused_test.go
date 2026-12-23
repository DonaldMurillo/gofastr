package localfirst

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func TestRefusedChangeIsKeptAndShown(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	other := openBrowser(t, s)
	other.signIn("ana@example.com")
	other.sync()
	other.visit()

	taken := other.create("tasks", map[string]any{"title": "first", "slug": "milk"})
	other.sync()
	b.net.down.Store(true)
	mine := b.create("tasks", map[string]any{"title": "second", "slug": "milk"})
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", map[string]string{taken: "first"})
	if got := b.copy.rows(t, "tasks", "title")[mine]; got != "second" {
		t.Errorf("the refused task reads %q in the browser, want it kept", got)
	}
	contains(t, b.do(ask{path: "/"}).body, "Changes the server refused: 1", `href="/changes"`)
	contains(t, b.do(ask{path: "/changes"}).body, "Task", "second", "milk", "Try again", "Undo my change")
	sent := b.net.changes.Load()
	b.sync()
	if b.net.changes.Load() != sent {
		t.Error("a refused change was sent again without being asked to")
	}

	b.patch("tasks", mine, map[string]any{"slug": "oat"})
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, b.copy, "tasks", "slug", map[string]string{taken: "milk", mine: "oat"})

	b.net.down.Store(true)
	b.patch("tasks", mine, map[string]any{"slug": nil})
	other.patch("tasks", other.create("tasks", map[string]any{"title": "third"}), map[string]any{"slug": "rye"})
	other.sync()
	b.patch("tasks", mine, map[string]any{"slug": "rye"})
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	b.decide("undo", "tasks", mine)
	b.wantUnsent(0, 0)
	if got := b.copy.rows(t, "tasks", "slug")[mine]; got != "oat" {
		t.Errorf("after undo the slug is %q, want oat", got)
	}
}

func TestEditToADeletedRowIsShown(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.net.down.Store(true)
	b.patch("tasks", id, map[string]any{"title": "Oat milk"})
	if _, err := s.db.Exec(`DELETE FROM tasks`); err != nil {
		t.Fatal(err)
	}
	b.net.down.Store(false)
	b.sync()
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "Oat milk", "deleted", "Dismiss")
	b.decide("dismiss", "tasks", id)
	b.wantUnsent(0, 0)
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{})
}

func TestRefusedDeleteCanBeUndone(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	tag := testID(1)
	if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag); err != nil {
		t.Fatal(err)
	}
	b := signedUp(t, s, "ana@example.com", "staff")
	b.net.down.Store(true)
	b.remove("tags", tag)
	s.setRoles(t, "ana@example.com", "reader")
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "You deleted this record.", "not allowed")
	b.decide("undo", "tags", tag)
	wantRows(t, b.copy, "tags", "name", map[string]string{tag: "red"})
	b.wantUnsent(0, 0)
}

func TestUndoRemovesARowTheServerNeverHad(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com", "staff")
	b.net.down.Store(true)
	b.create("tags", map[string]any{"name": "red"})
	s.setRoles(t, "ana@example.com", "reader")
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	refused := b.copy.rows(t, "tags", "name")
	for id := range refused {
		b.decide("undo", "tags", id)
	}
	wantRows(t, b.copy, "tags", "name", map[string]string{})
	b.wantUnsent(0, 0)
}

// What the server fails on may work the next time. One it always fails on is
// shown, or the person would never hear of it.
func TestFailureForGoodIsShown(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	var tried atomic.Int64
	broken.Store(true)
	s, b := anaOn(t, failing(&broken, &tried))
	b.offline()
	id := b.create("lists", map[string]any{"name": "Home"})
	for i := range 2 {
		b.create("tasks", map[string]any{"title": pad(i, 600<<10)}) // so that the first sync takes several requests
	}
	b.online()
	for i := range 4 {
		// The first time it goes once more, for others were saved after it.
		if err := b.copy.b.Sync(t.Context()); err == nil || tried.Load() != int64(i+2) {
			t.Fatalf("sync %d = %v, and the server tried the change %d times", i+1, err, tried.Load())
		}
		if waiting, refused := b.unsent(); waiting+refused != 1 || refused != i/2 {
			t.Errorf("after %d failures: %d waiting, %d refused", i+1, waiting, refused)
		}
	}
	contains(t, b.do(ask{path: "/changes"}).body, "List: Home", "The server failed while saving this change")
	broken.Store(false)
	b.sync()
	wantRows(t, s, "lists", "name", map[string]string{id: "Home"})
	b.wantUnsent(0, 0)

	broken.Store(true)
	b.patch("lists", id, map[string]any{"name": "Work"})
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("a sync that saved nothing passed for one that did")
	}
	b.wantUnsent(1, 0) // the failures of an earlier change do not count
}

// failing is an app whose server cannot save a list while broken.
func failing(broken *atomic.Bool, tried *atomic.Int64) variant {
	return variant{more: func(app *framework.App, browser bool) {
		for _, at := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate} {
			app.HookRegistry("lists").RegisterHook(at, func(context.Context, any) error {
				if !browser && broken.Load() {
					tried.Add(1)
					return errors.New("the warehouse is closed")
				}
				return nil
			})
		}
	}}
}

func TestFailedChangeWaitsForTheNextSync(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	var tried atomic.Int64
	broken.Store(true)
	_, b := anaOn(t, failing(&broken, &tried))
	b.offline()
	for i := range 2 {
		b.create("lists", map[string]any{"name": pad(i, 600<<10)}) // fills a request
	}
	b.online()
	if err := b.copy.b.Sync(t.Context()); err == nil || tried.Load() != 3 {
		t.Errorf("sync = %v, and the server tried two changes %d times, want the first one twice", err, tried.Load())
	}
}

// The page shows what Undo would take back, and Undo takes back no more.
func TestUndoTakesBackOnlyWhatWasShown(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "Water the plants"})
	b.sync()
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	b.offline()
	b.patch("tasks", id, map[string]any{"slug": "dup"})
	b.online()
	b.sync()
	body := b.do(ask{path: "/changes"}).body
	contains(t, body, "Task: Water the plants", `aria-label="Undo my change: Task: Water the plants"`, "Slug: is already in use")
	list, err := b.copy.b.device.refusedChanges(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("refused = %v, %v", list, err)
	}
	b.offline()
	b.patch("tasks", id, map[string]any{"notes": "written on the train"})
	b.press("undo", "tasks", id, list[0].last)
	wantRows(t, b.copy, "tasks", "notes", map[string]string{id: "written on the train"})
	b.wantUnsent(1, 0)
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "written on the train", "dup")
	b.decide("undo", "tasks", id)
	wantRows(t, b.copy, "tasks", "notes", map[string]string{id: "<nil>"})
	b.wantUnsent(0, 0)
}

// Of two rows that trade a unique value here, neither can be put back first.
func TestUndoOfASwap(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	x, y := b.create("tasks", map[string]any{"title": "x", "slug": "x"}), b.create("tasks", map[string]any{"title": "y", "slug": "y"})
	b.sync()
	b.offline()
	b.patch("tasks", x, map[string]any{"slug": "tmp"})
	b.patch("tasks", y, map[string]any{"slug": "x"})
	b.patch("tasks", x, map[string]any{"slug": "y"})
	b.online()
	b.sync()
	b.wantUnsent(0, 2)
	b.decide("retry", "tasks", x)
	b.wantUnsent(0, 2)
	b.decide("undo", "tasks", x)
	b.decide("undo", "tasks", y)
	b.sync()
	b.wantUnsent(0, 0)
	want := map[string]string{x: "x", y: "y"}
	wantRows(t, b.copy, "tasks", "slug", want)
	wantRows(t, s, "tasks", "slug", want)
}

// The server saved the change on another try, whose answer got lost, before
// the person took it back.
func TestUndoDuringASync(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.patch("tasks", id, map[string]any{"slug": "dup"})
	b.sync()
	list, err := b.copy.b.device.refusedChanges(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("refused: %v, %v", list, err)
	}
	if _, err := s.db.Exec(`DELETE FROM tasks WHERE id = $1`, testID(9)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.copy.db.Exec(`UPDATE _localfirst_refused SET tries = 3`); err != nil { // so that a sync sends it by itself
		t.Fatal(err)
	}
	b.net.onPost = func([]byte) {
		b.net.onPost = nil
		wantRows(t, s, "tasks", "slug", map[string]string{id: "dup"})
		if err := b.copy.b.device.undo(t.Context(), key{"tasks", id}, list[0].last); err != nil {
			t.Error(err)
		}
	}
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "slug", map[string]string{id: "<nil>"})
	wantRows(t, b.copy, "tasks", "slug", map[string]string{id: "<nil>"})
}

func TestUndoAfterALostAnswer(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	b.offline()
	b.patch("tasks", id, map[string]any{"slug": "dup"})
	b.transition("tasks", id, "begin")
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	list, err := b.copy.b.device.refusedChanges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM tasks WHERE id = $1`, testID(9)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.copy.db.Exec(`UPDATE _localfirst_refused SET tries = 3`); err != nil { // so that a sync sends it by itself
		t.Fatal(err)
	}
	b.loseAnswer()
	wantRows(t, s, "tasks", "slug", map[string]string{id: "dup"})
	b.press("undo", "tasks", id, list[0].last)
	wantRows(t, b.copy, "tasks", "slug", map[string]string{id: "<nil>"})
	b.wantUnsent(1, 0)
	b.transition("tasks", id, "begin")
	b.transition("tasks", id, "finish")
	b.online()
	b.sync()
	wantRows(t, s, "tasks", "slug", map[string]string{id: "<nil>"})
	wantRows(t, s, "tasks", "status", map[string]string{id: "done"})
	b.wantUnsent(0, 0)
}

// The id in a link says nothing to a person.
func TestRecordIsNamedByItsWords(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "cards"}, more: func(app *framework.App, _ bool) {
		app.Entity("cards", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Display: &entity.DisplayConfig{TitleFields: []string{"list", "front", "back"}},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "list", Type: schema.Relation, To: "lists"},
				{Name: "front", Type: schema.String}, {Name: "back", Type: schema.String}}})
	}}
	_, b := anaOn(t, v)
	id := b.create("cards", map[string]any{"list": b.create("lists", map[string]any{"name": "Home"}), "front": "Q", "back": "A"})
	e := b.copy.b.device.entity("cards")
	row, err := e.local(t.Context(), id)
	if got := e.title(row); err != nil || got != "Q · A" {
		t.Errorf("a card is called %q: %v", got, err)
	}
}

func TestChangesThatCannotBeReadAreNotCalledNone(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	contains(t, b.do(ask{path: "/changes"}).body, "No refused changes")
	if _, err := b.copy.db.Exec(`INSERT INTO _localfirst_lost (entity, id, refusal, op) VALUES ('tasks', '1', 'no JSON', '{}')`); err != nil {
		t.Fatal(err)
	}
	body := b.do(ask{path: "/changes"}).body
	contains(t, body, "The list could not be read")
	if strings.Contains(body, "No refused changes") {
		t.Error("a list that could not be read counts as empty")
	}
}

func TestSecurity_ChangesPageTakesOnlyItsOwnForms(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	for name, form := range map[string]url.Values{
		"no number":     {"entity": {"tasks"}, "id": {"1"}, "do": {"undo"}},
		"NUL in the id": {"entity": {"tasks"}, "id": {"\x00"}, "do": {"undo"}, "n": {"1"}},
	} {
		if a := b.do(ask{method: "POST", path: Path + "/changes", form: form}); a.status != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, a.status)
		}
	}
}

// The server made a value unique, or another device took it, while two rows
// here came to hold the same one.
func TestRowFromTheServerThatDoesNotFitIsShown(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	x, y := b.create("tasks", map[string]any{"title": "x"}), b.create("tasks", map[string]any{"title": "y"})
	b.sync()
	b.offline()
	b.patch("tasks", x, map[string]any{"slug": "one"})
	b.patch("tasks", y, map[string]any{"notes": "mine"})
	if _, err := s.db.Exec(`UPDATE tasks SET slug = 'one' WHERE id = $1`, y); err != nil {
		t.Fatal(err)
	}
	b.online()
	_ = b.copy.b.Sync(t.Context())
	body := b.do(ask{path: "/changes"}).body
	contains(t, body, "Task: x", "is already in use")
	if strings.Contains(body, "deleted") {
		t.Error("a row that has no room here is called deleted")
	}
	b.decide("undo", "tasks", x)
	b.sync()
	want := map[string]string{x: "<nil>", y: "one"}
	wantRows(t, b.copy, "tasks", "slug", want)
	wantRows(t, s, "tasks", "slug", want)
}
