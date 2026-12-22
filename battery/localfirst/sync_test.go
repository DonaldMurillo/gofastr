package localfirst

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func TestChangesReachTheServerAndAnotherBrowser(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		one := signedUp(t, s, "ana@example.com")
		two := openBrowser(t, s)
		two.signIn("ana@example.com")
		two.sync()
		two.visit()

		one.net.down.Store(true)
		list := one.create("lists", map[string]any{"name": "Home"})
		milk := one.create("tasks", map[string]any{"title": "Milk", "listId": list, "price": "12.30", "dueOn": "2026-01-02", "rank": 3})
		bread := one.create("tasks", map[string]any{"title": "Bread"})
		one.patch("tasks", milk, map[string]any{"title": "Oat milk"})
		one.remove("tasks", bread)
		if n := len(s.rows(t, "tasks", "title")); n != 0 {
			t.Fatalf("%d rows reached the server with no connection", n)
		}
		one.net.down.Store(false)
		one.sync()
		two.sync()

		want := map[string]string{milk: "Oat milk"}
		wantRows(t, s, "tasks", "title", want)
		wantRows(t, two.copy, "tasks", "title", want)
		wantRows(t, two.copy, "tasks", "list_id", map[string]string{milk: list})
		wantRows(t, two.copy, "lists", "name", map[string]string{list: "Home"})
		one.wantUnsent(0, 0)

		two.patch("tasks", milk, map[string]any{"rank": 9})
		two.remove("lists", two.create("lists", map[string]any{"name": "Gone"}))
		two.sync()
		one.sync()
		wantRows(t, one.copy, "tasks", "rank", map[string]string{milk: "9"})

		two.remove("tasks", milk)
		two.sync()
		one.sync()
		wantRows(t, one.copy, "tasks", "title", map[string]string{})
		one.wantUnsent(0, 0)
	})
}

func TestEditsToDifferentFieldsBothSurvive(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	one := signedUp(t, s, "ana@example.com")
	two := openBrowser(t, s)
	two.signIn("ana@example.com")
	id := one.create("tasks", map[string]any{"title": "Milk", "notes": "two"})
	one.sync()
	two.sync()
	two.visit()

	one.net.down.Store(true)
	two.net.down.Store(true)
	one.patch("tasks", id, map[string]any{"title": "Oat milk"})
	two.patch("tasks", id, map[string]any{"notes": "three", "rank": 4})
	one.net.down.Store(false)
	two.net.down.Store(false)
	one.sync()
	two.sync()
	one.sync()
	for _, h := range []*half{s, one.copy, two.copy} {
		wantRows(t, h, "tasks", "title", map[string]string{id: "Oat milk"})
		wantRows(t, h, "tasks", "notes", map[string]string{id: "three"})
	}
}

func TestLostAnswerIsAskedForAgain(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		b.net.down.Store(true)
		id := b.create("tasks", map[string]any{"title": "Milk"})
		if status, _ := b.api("POST", "/tasks/"+id+"/transitions/begin", map[string]any{}); status != http.StatusOK {
			t.Fatalf("begin: %d", status)
		}
		b.net.down.Store(false)
		b.net.lost.Store(true)
		sent := b.net.changes.Load()
		for range 2 {
			if err := b.copy.b.Sync(t.Context()); err == nil {
				t.Fatal("a sync with no answer passed for one that worked")
			}
		}
		if n := b.net.changes.Load() - sent; n != 2 {
			t.Fatalf("the change went out %d times, want 2", n)
		}
		b.net.lost.Store(false)
		b.sync()
		wantRows(t, s, "tasks", "title", map[string]string{id: "Milk"})
		wantRows(t, s, "tasks", "status", map[string]string{id: "doing"})
		b.wantUnsent(0, 0)
	})
}

// A person keeps working while a sync is on its way.
func TestEditWhileSyncingIsKept(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	kept := b.create("tasks", map[string]any{"title": "one", "notes": "n"})
	gone := b.create("tasks", map[string]any{"title": "two"})
	b.sync()
	b.patch("tasks", kept, map[string]any{"title": "sent"})
	b.patch("tasks", gone, map[string]any{"title": "sent"})
	again := false
	b.net.onPost = func([]byte) {
		if again {
			return
		}
		again = true
		b.patch("tasks", kept, map[string]any{"title": "later"})
		b.remove("tasks", gone)
	}
	b.sync()
	wantRows(t, b.copy, "tasks", "title", map[string]string{kept: "later"})
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{kept: "later"})
	b.wantUnsent(0, 0)
}

func TestChangedBackSendsNothing(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.net.down.Store(true)
	b.patch("tasks", id, map[string]any{"title": "two"})
	b.patch("tasks", id, map[string]any{"title": "one"})
	out, err := b.copy.b.device.collect(t.Context(), newPass())
	if err != nil || len(out.req.Ops) != 0 {
		t.Fatalf("ops = %v, %v; want none", out.req.Ops, err)
	}
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 0)
}

func TestFailedLocalReadIsNotADelete(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.net.down.Store(true)
	b.patch("tasks", id, map[string]any{"title": "two"})
	b.net.down.Store(false)
	if _, err := b.copy.db.Exec(`ALTER TABLE tasks RENAME COLUMN notes TO notes_hidden`); err != nil {
		t.Fatal(err)
	}
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Fatal("a sync that could not read the row passed")
	}
	wantRows(t, s, "tasks", "title", map[string]string{id: "one"})
	if _, err := b.copy.db.Exec(`ALTER TABLE tasks RENAME COLUMN notes_hidden TO notes`); err != nil {
		t.Fatal(err)
	}
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "two"})
}

func TestRawSQLWriteIsSent(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	if _, err := b.copy.db.Exec(`UPDATE tasks SET title = 'by hand' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "by hand"})
}

// The device sends where a record ended up; the server gets there by its moves.
func TestStateGoesThroughTheMoves(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		id := b.create("tasks", map[string]any{"title": "one"})
		b.sync()
		b.net.down.Store(true)
		for _, move := range []string{"begin", "finish"} {
			if status, row := b.api("POST", "/tasks/"+id+"/transitions/"+move, map[string]any{}); status != http.StatusOK {
				t.Fatalf("%s: %d %v", move, status, row)
			}
		}
		b.net.down.Store(false)
		b.sync()
		wantRows(t, s, "tasks", "status", map[string]string{id: "done"})
		if at := s.rows(t, "tasks", "done_at")[id]; at == "<nil>" {
			t.Error("the move's stamp is missing on the server")
		}
		b.wantUnsent(0, 0)
	})
}

func TestManyRowsArriveOverSeveralAnswers(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		owner := b.copy.b.device.now().User.ID
		want := map[string]string{}
		for i := range 700 {
			id, title := testID(i), pad(i, 16<<10)
			if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, $3, 'todo')`, id, owner, title); err != nil {
				t.Fatal(err)
			}
			want[id] = title
		}
		before := b.net.posts.Load()
		b.sync()
		if n := b.net.posts.Load() - before; n < 2 {
			t.Errorf("11 MB came in %d answer", n)
		}
		if got := b.copy.rows(t, "tasks", "title"); !maps.Equal(got, want) {
			t.Fatalf("the browser holds %d rows that are not the server's %d", len(got), len(want))
		}
		before = b.net.posts.Load()
		out, err := b.copy.b.device.collect(t.Context(), newPass())
		if err != nil {
			t.Fatal(err)
		}
		b.sync()
		if n := b.net.posts.Load() - before; n != 1 || len(out.req.Have["tasks"].Digests) < 8 {
			t.Errorf("a sync with nothing new took %d requests over %d digests", n, len(out.req.Have["tasks"].Digests))
		}
	})
}

func TestManyChangesGoOutInSeveralRequests(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	b.net.down.Store(true)
	want := map[string]string{}
	for i := range 40 {
		title := pad(i, 100<<10)
		want[b.create("tasks", map[string]any{"title": title})] = title
	}
	half := pad(0, 600<<10)
	tooBig := b.create("tasks", map[string]any{"title": "Big", "notes": half})
	b.patch("tasks", tooBig, map[string]any{"title": half})
	last := b.create("tasks", map[string]any{"title": "Milk"})
	want[last] = "Milk"

	var most atomic.Int64
	b.net.onPost = func(sent []byte) { most.Store(max(most.Load(), int64(len(sent)))) }
	b.net.down.Store(false)
	b.sync()
	if n := most.Load(); n > 1<<20 || n < 900<<10 {
		t.Errorf("the largest request was %d bytes, want it near 1 MiB and not over", n)
	}
	wantRows(t, s, "tasks", "title", want)
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "This change is too large to send.")

	b.patch("tasks", tooBig, map[string]any{"title": "Big"})
	b.sync()
	want[tooBig] = "Big"
	wantRows(t, s, "tasks", "title", want)
	b.wantUnsent(0, 0)
}

// A hook of the app may write a JSON value that no route would take.
func TestValueTheServerCannotReadHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	v := variant{fields: []schema.Field{{Name: "extra", Type: schema.JSON}}}
	s := startServer(t, sqliteDB(t), v)
	register(t, s, "ana@example.com")
	b := openBrowserWith(t, s, sqliteDB(t), v)
	b.signIn("ana@example.com")
	b.sync()
	b.visit()
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.net.down.Store(true)
	if _, err := b.copy.db.Exec(`UPDATE tasks SET extra = '{"a":1,"A":2}' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	bread := b.create("tasks", map[string]any{"title": "Bread"})
	b.net.down.Store(false)
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk", bread: "Bread"})
	b.wantUnsent(0, 1)
}

// A change that fills a request goes alone, and what the server has is asked for in the next.
func TestChangeThatFillsARequest(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	for i := range 40 {
		b.create("tasks", map[string]any{"title": pad(i, 10)})
	}
	b.sync()
	b.sync()
	d := b.copy.b.device
	bits := d.now().Bits["tasks"]
	b.net.down.Store(true)
	id := b.create("tasks", map[string]any{"title": pad(0, 10)})
	out, err := d.collect(t.Context(), newPass())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.copy.db.Exec(`DELETE FROM _localfirst_sent`); err != nil {
		t.Fatal(err)
	}
	title := pad(0, 10+maxOpBytes-out.size)
	b.patch("tasks", id, map[string]any{"title": title})
	b.net.down.Store(false)
	if err := d.change(t.Context(), func(s *session) { s.Ready = false }); err != nil {
		t.Fatal(err)
	}

	more, err := d.round(t.Context(), newPass())
	if err != nil || !more {
		t.Fatalf("after a full request: more = %v, %v", more, err)
	}
	if got := d.now().Bits["tasks"]; bits == 0 || got != bits {
		t.Errorf("the copy compares over %d bits after it and %d before", got, bits)
	}
	if d.now().Ready {
		t.Error("the copy counts as complete before the server was asked what it has")
	}
	var got string
	if err := s.db.QueryRow(`SELECT title FROM tasks WHERE id = $1`, id).Scan(&got); err != nil || got != title {
		t.Errorf("the server has a title of %d bytes, want %d: %v", len(got), len(title), err)
	}
	if more, err := d.round(t.Context(), newPass()); err != nil || more || !d.now().Ready {
		t.Errorf("the round after: more = %v, ready = %v, %v", more, d.now().Ready, err)
	}
	b.wantUnsent(0, 0)
}

// Two rows trade a unique value on the server.
func TestSwappedUniqueValuesArrive(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	x := b.create("tasks", map[string]any{"title": "x", "slug": "x"})
	y := b.create("tasks", map[string]any{"title": "y", "slug": "y"})
	b.sync()
	for _, q := range []string{`UPDATE tasks SET slug = 'tmp' WHERE slug = 'x'`, `UPDATE tasks SET slug = 'x' WHERE slug = 'y'`, `UPDATE tasks SET slug = 'y' WHERE slug = 'tmp'`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	b.sync()
	wantRows(t, b.copy, "tasks", "slug", map[string]string{x: "y", y: "x"})
}

// Every page posts to read its live regions again after a sync. Were that to
// start another, the two would never end.
func TestARequestThatChangesNothingStartsNoSync(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{prompt: true})
	b.wantNoSync()

	b.net.down.Store(true)
	before := b.net.calls.Load()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.waitForCalls(before + 1)
	b.wantNoSync()
}

func (b *browser) waitForCalls(n int64) {
	b.t.Helper()
	for start := time.Now(); b.net.calls.Load() < n; time.Sleep(settleDelay / 10) {
		if time.Since(start) > 10*time.Second {
			b.t.Fatal("a change started no sync")
		}
	}
}

// wantNoSync posts a task with no title, which changes nothing.
func (b *browser) wantNoSync() {
	b.t.Helper()
	before := b.net.calls.Load()
	if status, _ := b.api("POST", "/tasks", map[string]any{}); status < 400 {
		b.t.Fatalf("a task with no title: %d", status)
	}
	time.Sleep(4 * settleDelay)
	if n := b.net.calls.Load() - before; n != 0 {
		b.t.Errorf("connection down %v: the copy called the server %d times after a request that changed nothing", b.net.down.Load(), n)
	}
}

// The server has the row, and the browser does not know that yet.
func TestChangesAfterALostAnswer(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	changed := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.offline()
	gone := b.create("lists", map[string]any{"name": "Milk"})
	b.patch("tasks", changed, map[string]any{"title": "two"})
	b.loseAnswer()
	b.remove("lists", gone)
	b.patch("tasks", changed, map[string]any{"title": "one"})
	b.online()
	b.sync()
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "lists", "name", map[string]string{})
		wantRows(t, h, "tasks", "title", map[string]string{changed: "one"})
	}
	b.wantUnsent(0, 0)
}

// Between the lost answer and the next try, another device went on.
func TestChangeSentAgainIsNotAppliedAgain(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		one := signedUp(t, s, "ana@example.com")
		moved := one.create("tasks", map[string]any{"title": "started"})
		one.sync()
		two := signedIn(t, s, "ana@example.com", variant{})

		one.offline()
		edited, gone := one.create("tasks", map[string]any{"title": "Milk"}), one.create("lists", map[string]any{"name": "gone"})
		one.transition("tasks", moved, "begin")
		one.loseAnswer()
		two.sync()
		two.patch("tasks", edited, map[string]any{"title": "Oat milk"})
		two.remove("lists", gone)
		two.transition("tasks", moved, "finish")
		two.sync()
		one.online()
		one.sync()

		for _, h := range []*half{s, one.copy} {
			wantRows(t, h, "tasks", "title", map[string]string{edited: "Oat milk", moved: "started"})
			wantRows(t, h, "tasks", "status", map[string]string{edited: "todo", moved: "done"})
			wantRows(t, h, "lists", "name", map[string]string{})
		}
		one.wantUnsent(0, 0)

	})
}

// Another browser of the same person says nothing about what this one knows.
func TestReceiptsAreOfOneCopy(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	send := func(browser string, n int64, title string) {
		status, out, body := b.raw(syncRequest{User: b.id(), Copy: browser, Have: map[string]held{},
			Ops: []op{{N: n, Entity: "tasks", ID: id, Set: set("title", title)}}})
		if status != http.StatusOK || len(out.Refused) != 0 {
			t.Fatalf("%s: %d %s", browser, status, body)
		}
	}
	send("phone", 1, `"from the phone"`)
	send("laptop", 9, `"from the laptop"`)
	send("phone", 1, `"from the phone"`)
	wantRows(t, s, "tasks", "title", map[string]string{id: "from the laptop"})
}

// A row waits for the one it points at, for the server would refuse it.
func TestRowIsSentAfterTheOneItPointsAt(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	b.offline()
	id := b.create("tasks", map[string]any{"title": "first"})
	tx, err := b.copy.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxOps + 20 {
		if _, err := tx.Exec(`INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'x')`, testID(i), b.id()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	list := b.create("lists", map[string]any{"name": "Home"})
	b.patch("tasks", id, map[string]any{"listId": list})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "list_id", map[string]string{id: list})

	if _, err := b.copy.db.Exec(`DELETE FROM lists WHERE name = 'x'`); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "lists", "name", map[string]string{list: "Home"})
}

// The parent goes in the next request, and so does the child.
func TestRowWaitsForAParentThatDoesNotFit(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": pad(1, 600<<10)})
	id := b.create("tasks", map[string]any{"title": "small"})
	list := b.create("lists", map[string]any{"name": pad(2, 600<<10)})
	b.patch("tasks", id, map[string]any{"listId": list})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	if got := s.rows(t, "tasks", "list_id")[id]; got != list {
		t.Errorf("the task is in list %q, want %q", got, list)
	}
}

func TestRowWithMoreMovesThanARequestHoldsIsRefused(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	b.offline()
	id := b.create("tasks", map[string]any{"title": "Milk"})
	if _, err := b.copy.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
		INSERT INTO _localfirst_moves (entity, id, move, state, seq) SELECT 'tasks', $2, 'begin', 'todo', 1 FROM n`, maxOps, id); err != nil {
		t.Fatal(err)
	}
	other := b.create("tasks", map[string]any{"title": "Bread"})
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk", other: "Bread"})
	wantRows(t, s, "tasks", "status", map[string]string{id: "todo", other: "todo"})
}

func TestRowWaitsForAParentTheServerFailedOn(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		app.HookRegistry("lists").RegisterHook(hook.AfterCreate, func(context.Context, any) error {
			if !browser && failed.CompareAndSwap(false, true) {
				return errors.New("busy")
			}
			return nil
		})
	}})
	b.offline()
	list := b.create("lists", map[string]any{"name": "Home"})
	id := b.create("tasks", map[string]any{"title": "Milk", "listId": list})
	b.online()
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("a sync the server failed on passed")
	}
	b.wantUnsent(2, 0)
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "list_id", map[string]string{id: list})
}

// A child is not refused for a parent the server refused; it waits for that one.
func TestRowWaitsForAParentTheServerRefused(t *testing.T) {
	t.Parallel()
	v := owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true})
	s, b := anaOn(t, v)
	if _, err := s.db.Exec(`INSERT INTO nodes (id, user_id, title, code) VALUES ($1, 'ben', 't', 'dup')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	b.offline()
	parent := b.create("nodes", map[string]any{"title": "parent", "code": "dup"})
	child := b.create("nodes", map[string]any{"title": "child", "nextId": parent})
	b.online()
	for range 2 {
		b.sync()
		b.wantUnsent(1, 1)
	}
	b.patch("nodes", parent, map[string]any{"code": "free"})
	b.sync()
	b.wantUnsent(0, 0)
	if got := s.rows(t, "nodes", "next_id")[child]; got != parent {
		t.Errorf("the child points at %q, want %q", got, parent)
	}
}

// The server has both rows, so neither is refused because of the other.
func TestRefusedRowsThatPointAtEachOtherAreShown(t *testing.T) {
	t.Parallel()
	v := owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true})
	s, b := anaOn(t, v)
	if _, err := s.db.Exec(`INSERT INTO nodes (id, user_id, title, code) VALUES ($1, 'ben', 't', 'a'), ($2, 'ben', 't', 'b')`, testID(8), testID(9)); err != nil {
		t.Fatal(err)
	}
	x, y := b.create("nodes", map[string]any{"title": "x"}), b.create("nodes", map[string]any{"title": "y"})
	b.sync()
	b.offline()
	b.patch("nodes", x, map[string]any{"nextId": y, "code": "a"})
	b.patch("nodes", y, map[string]any{"nextId": x, "code": "b"})
	b.online()
	b.sync()
	b.wantUnsent(0, 2)
}

// Rows of one entity that point at each other cannot wait for one another.
func TestRowsThatPointAtEachOtherAreSent(t *testing.T) {
	t.Parallel()
	v := owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"})
	s, b := anaOn(t, v)
	b.offline()
	x, y := b.create("nodes", map[string]any{"title": "x"}), b.create("nodes", map[string]any{"title": "y"})
	b.online()
	b.sync()
	b.offline()
	b.patch("nodes", x, map[string]any{"nextId": y})
	b.patch("nodes", y, map[string]any{"nextId": x})
	last := b.create("nodes", map[string]any{"title": "3"})
	before := b.create("nodes", map[string]any{"title": "2", "nextId": last})
	first := b.create("nodes", map[string]any{"title": "1", "nextId": before})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "nodes", "next_id", map[string]string{x: y, y: x, last: "<nil>", before: last, first: before})
}

// Neither can be made on the server first with the link the browser has.
func TestNewRowsThatPointAtEachOtherAreSent(t *testing.T) {
	t.Parallel()
	link := func(name, to string, required bool) schema.Field {
		return schema.Field{Name: name, Type: schema.Relation, To: to, Required: required}
	}
	v := variant{names: []string{"projects", "steps"}, more: func(app *framework.App, _ bool) {
		for name, f := range map[string]schema.Field{"projects": link("first_id", "steps", false), "steps": link("project_id", "projects", true)} {
			app.Entity(name, framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
				Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}, f, link("next_id", name, false)}})
		}
	}}
	s, b := anaOn(t, v)
	b.offline()
	first, itself := map[string]string{}, map[string]string{}
	for range 2 {
		project := b.create("projects", map[string]any{"title": "Trip"})
		step := b.create("steps", map[string]any{"title": "Pack", "projectId": project})
		b.patch("projects", project, map[string]any{"firstId": step, "nextId": project})
		first[project], itself[project] = step, project
	}
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	for _, h := range []*half{s, b.copy} {
		wantRows(t, h, "projects", "first_id", first)
		wantRows(t, h, "projects", "next_id", itself)
	}
}

// More rows than a browser holds stop their entity, and nothing else.
func TestTooManyRowsStillSendsChanges(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{maxRows: 5})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	for i := range 6 {
		if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, 't', 'todo')`, testID(i), b.id()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(1), b.id()); err != nil {
		t.Fatal(err)
	}
	b.offline()
	b.patch("tasks", id, map[string]any{"title": "ana's"})
	b.online()
	if err := b.copy.b.Sync(t.Context()); err == nil || errors.Is(err, errOffline) {
		t.Errorf("sync = %v, want the server's problem", err)
	}
	b.wantUnsent(0, 0)
	wantRows(t, b.copy, "lists", "name", map[string]string{testID(1): "Home"})
	if got := s.rows(t, "tasks", "title")[id]; got != "ana's" {
		t.Errorf("the title on the server is %q, want ana's", got)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET title = 'newer' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_ = b.copy.b.Sync(t.Context())
	if got := s.rows(t, "tasks", "title")[id]; got != "newer" {
		t.Errorf("the change was applied again over a newer one: %q", got)
	}
}

// Neither write leaves a mark that the server could act on.
func TestRestoreAndPurgeOfASyncedRowAreRefused(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	ch, err := b.copy.app.CrudHandler("tasks")
	if err != nil {
		t.Fatal(err)
	}
	ctx := handler.SetUser(t.Context(), b.copy.b.device.now().User)
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.offline()
	b.remove("tasks", id)
	if err := ch.PurgeOne(ctx, id); err == nil || !strings.Contains(err.Error(), "Config.Online") {
		t.Errorf("purge of a row the server has = %v, want a refusal", err)
	}
	if err := ch.RestoreOne(ctx, id); err != nil {
		t.Errorf("restore of a row whose deletion is not sent yet: %v", err)
	}
	b.remove("tasks", id)
	b.loseAnswer()
	if err := ch.RestoreOne(ctx, id); err == nil || !strings.Contains(err.Error(), "Config.Online") {
		t.Errorf("restore of a row the server may have deleted = %v, want a refusal", err)
	}
	b.online()
	b.sync()
	if err := errors.Join(ch.RestoreOne(ctx, id), ch.PurgeOne(ctx, id)); !crud.IsNotFound(err) {
		t.Errorf("restore and purge of a row deleted on the server = %v, want not found", err)
	}
	if err := b.copy.app.HookRegistry("tasks").ExecuteHooks(ctx, hook.BeforeDelete, 7); err == nil {
		t.Error("a delete that names no id passed")
	}
	b.offline()
	mine := b.create("tasks", map[string]any{"title": "never sent"})
	b.remove("tasks", mine)
	if err := ch.PurgeOne(ctx, mine); err != nil {
		t.Errorf("purge of a row the server never had: %v", err)
	}
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "title", map[string]string{})
}

// The row is one gone and another come.
func TestRowWhoseKeyChanges(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("lists", map[string]any{"name": "Home"})
	b.sync()
	if _, err := b.copy.db.Exec(`UPDATE lists SET id = $1 WHERE id = $2`, testID(7), id); err != nil {
		t.Fatal(err)
	}
	b.sync()
	want := map[string]string{testID(7): "Home"}
	wantRows(t, s, "lists", "name", want)
	wantRows(t, b.copy, "lists", "name", want)

	b.offline()
	id = b.create("tasks", map[string]any{"title": "Milk"})
	b.transition("tasks", id, "begin")
	if _, err := b.copy.db.Exec(`UPDATE tasks SET id = $1 WHERE id = $2`, testID(8), id); err != nil {
		t.Fatal(err)
	}
	b.online()
	b.sync()
	wantRows(t, s, "tasks", "status", map[string]string{testID(8): "doing"})
}

// What the browser wrote on the way there and back, the server never had.
func TestChangedBackIsTheServersRowAgain(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	b.offline()
	b.patch("tasks", id, map[string]any{"title": "two"})
	b.patch("tasks", id, map[string]any{"title": "one"})
	b.online()
	b.sync()
	if here, there := b.copy.rows(t, "tasks", "updated_at")[id], s.rows(t, "tasks", "updated_at")[id]; here != there {
		t.Errorf("updated_at is %s here and %s on the server", here, there)
	}
}

// A row arrives that another row's unsent value leaves no room for, while the
// person types in it.
func TestRowSetAsideKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	x, y := b.create("tasks", map[string]any{"title": "x"}), b.create("tasks", map[string]any{"title": "y"})
	b.sync()
	b.offline()
	b.patch("tasks", x, map[string]any{"slug": "one"})
	b.online()
	if _, err := s.db.Exec(`UPDATE tasks SET slug = 'one' WHERE id = $1`, y); err != nil {
		t.Fatal(err)
	}
	typed := false
	b.net.onPost = func([]byte) {
		if !typed {
			typed = true
			b.patch("tasks", y, map[string]any{"notes": "typed"})
		}
	}
	_ = b.copy.b.Sync(t.Context())
	contains(t, b.do(ask{path: "/changes"}).body, "Another record holds the same value.", "typed", "Dismiss")
}

// The server fills a field that is left out, so one the person emptied is not.
func TestEmptiedFieldStaysEmpty(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"}))
	b.offline()
	emptied, left := b.create("tasks", map[string]any{"title": "x"}), b.create("tasks", map[string]any{"title": "y"})
	b.patch("tasks", emptied, map[string]any{"color": nil})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "color", map[string]string{emptied: "<nil>", left: "red"})
}

// Lists often go by created_at, which the server sets.
func TestNewRowsArriveInTheirOrder(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	b.offline()
	for i := range 12 {
		b.create("tasks", map[string]any{"title": pad(i, 6)})
	}
	b.online()
	b.sync()
	rs, err := s.db.Query(`SELECT title FROM tasks ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	n := 0
	for ; rs.Next(); n++ {
		var title string
		if err := rs.Scan(&title); err != nil || title != pad(n, 6) {
			t.Errorf("row %d is %q: %v", n, title, err)
		}
	}
	if err := rs.Err(); err != nil || n != 12 {
		t.Errorf("%d rows arrived, want 12: %v", n, err)
	}
}

// An answer this build cannot place stops the sync, not the app.
func TestAnswerWithABucketThereIsNot(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	for _, bad := range []bucket{{N: 1}, {N: -1}, {Bits: -1}, {Bits: maxBits + 1}} {
		b.net.saw = func(res *http.Response) {
			raw, _ := io.ReadAll(res.Body)
			var in syncResponse
			if json.Unmarshal(raw, &in) == nil && in.User != nil {
				in.Buckets = map[string][]bucket{"tasks": {bad}}
				raw, _ = json.Marshal(in)
			}
			res.Body = io.NopCloser(bytes.NewReader(raw))
		}
		if err := b.copy.b.Sync(t.Context()); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{id: "Milk"})
}
