package localfirst

import (
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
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
		for range 2 {
			if err := b.copy.b.Sync(t.Context()); err == nil {
				t.Fatal("a sync with no answer passed for one that worked")
			}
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
	out, err := b.copy.b.device.collect(t.Context())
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
		out, err := b.copy.b.device.collect(t.Context())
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
	out, err := d.collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	title := pad(0, 10+maxOpBytes-out.size)
	b.patch("tasks", id, map[string]any{"title": title})
	b.net.down.Store(false)
	if err := d.change(t.Context(), func(s *session) { s.Ready = false }); err != nil {
		t.Fatal(err)
	}

	more, err := d.round(t.Context())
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
	if more, err := d.round(t.Context()); err != nil || more || !d.now().Ready {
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
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	// For a minute after a sign-in, each request and each sync first asks who
	// is signed in.
	for _, asksFirst := range []int64{1, 0} {
		if asksFirst == 0 {
			if err := b.copy.b.device.change(t.Context(), func(s *session) { s.Check = 0 }); err != nil {
				t.Fatal(err)
			}
		}
		b.net.down.Store(false)
		b.wantNoSync(asksFirst)

		b.net.down.Store(true)
		before := b.net.calls.Load()
		b.create("tasks", map[string]any{"title": "Milk"})
		b.waitForCalls(before + asksFirst + 1)
		b.wantNoSync(asksFirst)
	}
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
func (b *browser) wantNoSync(asksFirst int64) {
	b.t.Helper()
	before := b.net.calls.Load()
	if status, _ := b.api("POST", "/tasks", map[string]any{}); status < 400 {
		b.t.Fatalf("a task with no title: %d", status)
	}
	time.Sleep(4 * settleDelay)
	if n := b.net.calls.Load() - before; n != asksFirst {
		b.t.Errorf("connection down %v: the copy called the server %d times after a request that changed nothing, want %d", b.net.down.Load(), n, asksFirst)
	}
}
