package localfirst

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// later is what a handler of the browser's copy hands to work that runs on
// after its request.
func later(keep chan context.Context) variant {
	return variant{more: func(app *framework.App, browser bool) {
		app.Router().Post("/later", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if browser {
				keep <- context.WithoutCancel(r.Context())
			}
		}))
	}}
}

func (b *browser) later(keep chan context.Context) context.Context {
	b.t.Helper()
	if a := b.do(ask{method: "POST", path: "/later", fetch: true}); a.status != http.StatusOK {
		b.t.Fatalf("a request that starts work: %d", a.status)
	}
	return <-keep
}

const addTask = `INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, $3, 'todo')`

func TestSecurity_NoSQLRunsForSomebodyWhoLeft(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	her, conn := b.id(), b.copy.db
	ctx := b.later(keep)
	ch, err := b.copy.app.CrudHandler("tasks")
	if err != nil {
		t.Fatal(err)
	}
	every := framework.NewTypedQuery[struct{}](ch)
	exec := func(id string) func() error {
		return func() error { _, err := conn.ExecContext(ctx, addTask, testID(1), id, "Milk"); return err }
	}
	work := map[string]func() error{
		"exec": exec(her),
		"read": func() error {
			var n int
			return conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n)
		},
		"transaction": func() error {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			return tx.Rollback()
		},
		"update all": func() error { _, err := every.UpdateAll(ctx, map[string]any{"title": "Ana's"}); return err },
		"delete all": func() error { _, err := every.DeleteAll(ctx); return err },
	}
	if err := work["exec"](); err != nil {
		t.Fatal(err)
	}
	for name, run := range work {
		if err := run(); name != "exec" && err != nil {
			t.Errorf("%s while ana is here: %v", name, err)
		}
	}
	b.sync()

	b.signIn("ben@example.com")
	b.sync()
	b.visit()
	his := b.create("tasks", map[string]any{"title": "Ben's"})
	work["exec"] = exec(b.id())
	for name, run := range work {
		if err := run(); !errors.Is(err, errLeft) {
			t.Errorf("%s in ben's copy: %v, want %v", name, err, errLeft)
		}
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{his: "Ben's"})
}

// Work that outlives its request and the hand-over of the browser meet.
func TestSecurity_AHandOverWaitsForSQLThatRuns(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	d, ctx, s := b.copy.b.device, b.later(keep), b.copy.b.device.now()
	leave, err := d.stillOf(s)(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	b.signIn("ben@example.com")
	synced := make(chan error, 1)
	go func() { synced <- d.sync(t.Context()) }()
	b.untilShut()
	if d.now().User.ID != s.User.ID {
		t.Error("the copy changed hands while a statement ran")
	}
	// A statement that comes now waits, and finds that ana has left.
	waiting := make(chan error, 1)
	go func() { _, err := b.copy.db.ExecContext(ctx, addTask, testID(2), s.User.ID, "Ana's"); waiting <- err }()
	time.Sleep(50 * time.Millisecond)
	leave()
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; !errors.Is(err, errLeft) {
		t.Errorf("a statement that waited: %v, want %v", err, errLeft)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.wantPageOf("ben@example.com")
}

// Who empties the copy waits for an open transaction to end, so what it does
// next does not wait for that, and what it saves counts as unsent.
func TestAnOpenTransactionEndsBeforeAHandOver(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	d, ctx, another, her := b.copy.b.device, b.later(keep), b.later(keep), b.id()
	b.signIn("ben@example.com")
	// Of two transactions, one has yet to use a context of ana's.
	var open [2]*sql.Tx
	for i, begin := range []context.Context{ctx, t.Context()} {
		tx, err := b.copy.db.BeginTx(begin, &sql.TxOptions{ReadOnly: true}) // both can be open, as neither locks
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		open[i] = tx
	}
	start, synced := time.Now(), make(chan error, 1)
	go func() { synced <- b.copy.b.Sync(t.Context()) }()
	b.untilShutTo(&d.sqlGate)
	var n int
	if err := open[1].QueryRowContext(another, `SELECT 1`).Scan(&n); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > gateGrace {
		t.Errorf("a transaction that comes too late: %v after %v", err, time.Since(start))
	}
	if err := open[1].Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := open[0].ExecContext(ctx, addTask, testID(3), her, "Ana's"); err != nil {
		t.Errorf("the open transaction: %v", err)
	}
	if err := b.copy.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
		t.Errorf("a read beside the open transaction: %v", err)
	}
	if err := open[0].Commit(); err != nil {
		t.Errorf("the open transaction: %v", err)
	}
	if err := <-synced; !errors.Is(err, errOther) || time.Since(start) > gateGrace {
		t.Errorf("a sync for ben over ana's unsent task: %v after %v, want %v", err, time.Since(start), errOther)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{testID(3): "Ana's"})
}

// A transaction that nobody ends, and BeginTx did not begin, reads what was
// there before, so the next person must not get its connection.
func TestSecurity_AnAbandonedSavepointShowsNothingToTheNextPerson(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	v := later(keep)
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana)
	register(t, s, "ben@example.com")
	b := openBrowserWith(t, s, browserDB(t, "?_pragma=journal_mode(WAL)"), v)
	b.signIn(ana)
	b.sync()
	b.visit()
	b.create("tasks", map[string]any{"title": "Ana's"})
	b.sync()

	ctx := b.later(keep)
	c, err := b.copy.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, text := range []string{"SAVEPOINT s", "SELECT COUNT(*) FROM tasks"} {
		if _, err := c.ExecContext(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	b.signIn("ben@example.com")
	synced := make(chan error, 1)
	go func() { synced <- b.copy.b.Sync(t.Context()) }()
	b.untilShutTo(&b.copy.b.device.sqlGate)
	time.Sleep(50 * time.Millisecond)
	if u := b.copy.b.device.now().User; u.Email != ana {
		t.Errorf("the copy became %s's while ana's work had a transaction open", u.Email)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.visit()
	his := b.create("tasks", map[string]any{"title": "Ben's"})
	b.sync()
	wantRows(t, b.copy, "tasks", "title", map[string]string{his: "Ben's"})
}

// Work that holds on to the database keeps the copy from being emptied, and
// from saving that somebody else signed in.
func TestSecurity_ACopyThatCannotBeSavedIsNobodysPage(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, ana)
	register(t, s, "ben@example.com")
	b := openBrowserWith(t, s, browserDB(t, "?_pragma=busy_timeout(50)"), variant{})
	b.signIn(ana)
	b.sync()
	b.visit()
	b.create("tasks", map[string]any{"title": "Ana's"})
	b.sync()
	b.signInUnheard("ben@example.com")
	letGo := holdDatabase(t, b.copy.db)
	for range 2 { // the first does not get to ask who is here
		if err := b.copy.b.Sync(t.Context()); err == nil {
			t.Fatal("the copy was saved")
		}
	}
	letGo()
	if err := b.copy.b.device.change(t.Context(), func(*session) {}); err != nil {
		t.Fatal(err)
	}
	if !b.copy.b.device.now().Unsure {
		t.Error("the copy is still sure that ana is signed in")
	}
	b.sync()
	b.wantPageOf("ben@example.com")
}

// Whoever has the only connection does not keep every request waiting.
func TestAHandOverGivesUpOnAConnection(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	b.copy.db.SetMaxOpenConns(1)
	c, err := b.copy.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	err = b.copy.b.device.inPeace(t.Context(), func(context.Context, *sql.Tx) error { return nil })
	if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 2*gateLimit {
		t.Errorf("%v after %v, want %v", err, took, context.DeadlineExceeded)
	}
}

// SQL without its request's context is not stopped, and what it adds for
// somebody else than the copy's person goes no further.
func TestSecurity_ARowOfSomebodyElseIsNotSent(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	her := b.id()
	b.signIn("ben@example.com")
	b.sync()
	b.visit()
	if _, err := b.copy.db.ExecContext(t.Context(), addTask, testID(1), her, "Ana's"); err != nil {
		t.Fatal(err)
	}
	b.create("tasks", map[string]any{"title": "Ben's"})
	b.sync()
	for name, h := range map[string]*half{"the server": s, "the copy": b.copy} {
		var got string
		if err := h.db.QueryRowContext(t.Context(), `SELECT group_concat(title) FROM tasks`).Scan(&got); err != nil || got != "Ben's" {
			t.Errorf("%s has the tasks %q: %v", name, got, err)
		}
	}
	if n, refused, err := b.copy.b.device.unsent(t.Context()); n+refused != 0 || err != nil {
		t.Errorf("%d unsent and %d refused changes are left: %v", n, refused, err)
	}
}

// A row the server sent may be somebody else's, and what became of an edit of it is told.
func TestAnEditOfARowOnlyToReadIsRefused(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"notes"}, more: func(app *framework.App, _ bool) {
		app.Entity("notes", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "tags:read"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}}})
	}}
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana, "reader")
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO notes (id, user_id, title) VALUES ($1, 'ben', $2)`, testID(1), "Ben's"); err != nil {
		t.Fatal(err)
	}
	b := signedIn(t, s, ana, v)
	if _, err := b.copy.db.ExecContext(t.Context(), `UPDATE notes SET title = 'Mine'`); err != nil {
		t.Fatal(err)
	}
	b.sync()
	if list, err := b.copy.b.device.refusedChanges(t.Context()); err != nil || len(list) != 1 {
		t.Errorf("the refused changes are %v: %v", list, err)
	}
}

func TestSecurity_ARowOfAnotherTenantIsNotSent(t *testing.T) {
	t.Parallel()
	v, _ := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	s, b := anaOn(t, v)
	for n, tenant := range []string{"acme", "", "globex"} {
		if _, err := b.copy.db.ExecContext(t.Context(), `INSERT INTO notes (id, tenant_id, text) VALUES ($1, $2, 'of ' || $2)`, testID(n), tenant); err != nil {
			t.Fatal(err)
		}
	}
	b.sync()
	var got string
	if err := s.db.QueryRowContext(t.Context(), `SELECT group_concat(text) FROM (SELECT text FROM notes ORDER BY text)`).Scan(&got); err != nil || got != "of ,of acme" {
		t.Errorf("the server has the notes %q: %v", got, err)
	}
}

// inCopy has POST /work run do in the browser's copy.
func inCopy(do func(ctx context.Context)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		app.Router().Post("/work", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if browser {
				do(r.Context())
			}
		}))
	}}
}

var work = ask{method: "POST", path: "/work", fetch: true}

// A handler, or what it started, can go on after it had the copy change hands.
func TestSecurity_AHandlerThatHandsOverWritesNothingMore(t *testing.T) {
	t.Parallel()
	var b *browser
	var beside, after error
	done := make(chan struct{}) // the answer does not wait for a handler that was cancelled
	_, b = anaAndBen(t, inCopy(func(ctx context.Context) {
		defer close(done)
		her, conn := b.id(), b.copy.db
		ctx = context.WithoutCancel(ctx)
		add := func(n int) error { _, err := conn.ExecContext(ctx, addTask, testID(n), her, "Ana's"); return err }
		leave, err := b.copy.b.device.stillOf(b.copy.b.device.now())(ctx, false)
		if err != nil {
			t.Error(err)
			return
		}
		written := make(chan struct{})
		go func() {
			defer close(written)
			b.untilShutTo(&b.copy.b.device.sqlGate)
			time.AfterFunc(50*time.Millisecond, leave)
			beside = add(1)
		}()
		if err := b.copy.b.Sync(ctx); err != nil {
			t.Errorf("the sync: %v", err)
		}
		after = add(2)
		<-written
	}))
	b.signInUnheard("ben@example.com")
	b.do(work)
	<-done
	if !errors.Is(beside, errLeft) || !errors.Is(after, errLeft) {
		t.Errorf("SQL beside the sync: %v, and after it: %v; want %v", beside, after, errLeft)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.wantPageOf("ben@example.com")
}

// saveIn adds Ana's first task in a statement, or a transaction, of its own.
type saveIn func(ctx context.Context, conn *sql.DB, her string) error

func aStatement(ctx context.Context, conn *sql.DB, her string) error {
	_, err := conn.ExecContext(ctx, addTask, testID(1), her, "Ana's")
	return err
}

func aTransaction(ctx context.Context, conn *sql.DB, her string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, addTask, testID(1), her, "Ana's"); err != nil {
		return err
	}
	return tx.Commit()
}

// What waits for the database while the copy changes hands is saved before, or not at all.
func TestSecurity_SQLThatWaitsForTheDatabaseIsWaitedFor(t *testing.T) {
	t.Parallel()
	t.Run("a statement", func(t *testing.T) {
		t.Parallel()
		waitsForTheDatabase(t, "immediate", aStatement)
	})
	t.Run("a deferred transaction", func(t *testing.T) {
		t.Parallel()
		waitsForTheDatabase(t, "deferred", aTransaction)
	})
}

func waitsForTheDatabase(t *testing.T, lock string, save saveIn) {
	var b *browser
	done := make(chan error, 1)
	v := inCopy(func(ctx context.Context) {
		her, conn := b.id(), b.copy.db
		ctx = context.WithoutCancel(ctx)
		go func() { done <- save(ctx, conn, her) }()
		time.Sleep(50 * time.Millisecond) // until it waits
	})
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana)
	register(t, s, "ben@example.com")
	conn := browserDB(t, "?_txlock="+lock)
	b = openBrowserWith(t, s, conn, v)
	b.signIn(ana)
	b.sync()
	b.visit()
	b.signInUnheard("ben@example.com")

	letGo := holdDatabase(t, conn)
	b.do(work)
	time.Sleep(300 * time.Millisecond) // who waits looks ever less often, so that a sync comes first
	letGo()
	synced := b.copy.b.Sync(t.Context())
	if err := <-done; err != nil {
		t.Errorf("the work: %v", err)
	}
	if !errors.Is(synced, errOther) {
		t.Errorf("the sync for ben over ana's unsent task: %v, want %v", synced, errOther)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{testID(1): "Ana's"})
	if u := b.copy.b.device.now().User; u == nil || u.Email != ana {
		t.Errorf("the copy with ana's task is of %v", u)
	}
}

func holdDatabase(t *testing.T, conn *sql.DB) (letGo func()) {
	t.Helper()
	held, err := conn.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	run := func(query string) {
		t.Helper()
		if _, err := held.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	run("BEGIN IMMEDIATE")
	return func() { run("ROLLBACK") }
}

// Work may ask for a sync when its request is over.
func TestASyncDoesNotWaitForItself(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	ctx := b.later(keep)
	b.signIn("ben@example.com")
	start := time.Now()
	if err := b.copy.b.Sync(ctx); err != nil || time.Since(start) > gateGrace {
		t.Errorf("a sync of work that runs on: %v after %v", err, time.Since(start))
	}
	b.wantPageOf("ben@example.com")
}

// An app can give SQLite one connection, which who waits must not hold.
func TestAHandOverOverOneConnection(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	b.copy.db.SetMaxOpenConns(1)
	d, ctx, her := b.copy.b.device, b.later(keep), b.id()
	add := func(n int) error { _, err := b.copy.db.ExecContext(ctx, addTask, testID(n), her, "Ana's"); return err }
	handOver := func(during func(), wantAdd, wantSync error) {
		t.Helper()
		b.signIn("ben@example.com")
		synced, start := make(chan error, 1), time.Now()
		go func() { synced <- d.sync(t.Context()) }()
		b.untilShut()
		added := make(chan error, 1)
		go func() { added <- add(1) }()
		time.Sleep(50 * time.Millisecond)
		during()
		if err := <-added; !errors.Is(err, wantAdd) {
			t.Errorf("a statement: %v, want %v", err, wantAdd)
		}
		if err := <-synced; !errors.Is(err, wantSync) || time.Since(start) > gateLimit {
			t.Errorf("the sync: %v after %v, want %v", err, time.Since(start), wantSync)
		}
	}

	_, leave, err := d.gate.enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	handOver(leave, nil, errOther) // the request may have needed what the statement saves
	b.signIn(ana)
	b.sync()

	leave, err = d.stillOf(d.now())(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	handOver(leave, errLeft, nil)
	b.wantPageOf("ben@example.com")
}

func (b *browser) untilShut() { b.untilShutTo(&b.copy.b.device.gate) }

func (b *browser) untilShutTo(g *gate) {
	for shut := false; !shut; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		shut = g.reopens != nil
		g.mu.Unlock()
	}
}

// The copy's one session is its person's, and only while that is sure.
func TestSecurity_TheCopysSessionIsItsPersons(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d := b.copy.b.device
	was, store := d.now(), copySessions{d: d}
	live, leave, err := d.gate.enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	get := func(what string, ctx context.Context, token string, want error) {
		t.Helper()
		got, err := store.Get(ctx, token)
		if !errors.Is(err, want) || want == nil && (got == nil || got.UserID != was.User.ID || !got.ExpiresAt.After(time.Now())) {
			t.Errorf("%s: %+v, %v; want %v", what, got, err, want)
		}
	}
	get("its token", t.Context(), d.token+was.Copy, nil)
	get("a name without the secret", t.Context(), was.Copy, auth.ErrSessionNotFound)
	get("the copy before", t.Context(), d.token+"before", auth.ErrSessionNotFound)
	get("no copy", t.Context(), d.token, auth.ErrSessionNotFound)

	unsure := was
	unsure.Unsure = true
	d.session.Store(&unsure)
	get("while the server has yet to say", t.Context(), d.token+was.Copy, errUnsure)
	get("the same, in a request", live, d.token+was.Copy, nil)
	leave()
	get("the same, once it is over", live, d.token+was.Copy, errUnsure)
	nobody := session{Copy: was.Copy, Ready: true}
	d.session.Store(&nobody)
	get("nobody's copy", t.Context(), d.token+was.Copy, auth.ErrSessionNotFound)
	d.session.Store(&was)

	for id, want := range map[string]bool{was.User.ID: true, "ben": false, "": false} {
		if u, _ := (copyUsers{auth.NewEntityUserStore(b.copy.db, "auth_users"), d}).FindByID(t.Context(), id); (u != nil) != want {
			t.Errorf("the user %q: %+v", id, u)
		}
	}

	r := note.request(t, "")
	r.AddCookie(&http.Cookie{Name: "session_id", Value: "planted"})
	r.AddCookie(&http.Cookie{Name: "other", Value: "kept"})
	r = d.asPerson(r, was)
	first, _ := r.Cookie("session_id")
	if other, err := r.Cookie("other"); first == nil || first.Value != d.token+was.Copy || err != nil || other.Value != "kept" {
		t.Errorf("cookies %q", r.Header["Cookie"])
	}
}

func TestSecurity_AContextIsOfOnePersonInOneTenant(t *testing.T) {
	t.Parallel()
	of := func(id, tenant string) session { return session{User: &person{ID: id}, Tenant: tenant, Ready: true} }
	was := of("ana", "one")
	unsure := was
	unsure.Unsure = true
	d := &device{} // of an app that signs people in without battery/auth
	was.User.Factor = factorPassed
	d.session.Store(&was)
	for id, want := range map[string]bool{"ana": true, "ben": false, "": false} {
		if f, err := (copyFactors{d: d}).GetTwoFA(t.Context(), id); err != nil || (f != nil) != want {
			t.Errorf("the second factor of %q: %+v, %v", id, f, err)
		}
	}
	ctx := d.asPerson(note.request(t, ""), was).Context()
	for name, c := range map[string]struct {
		now                  session
		wantStream, wantSQLs bool
	}{
		"the same":       {was, true, true},
		"unsure":         {unsure, false, true},
		"another person": {of("ben", "one"), false, false},
		"another tenant": {of("ana", "two"), false, false},
		"nobody":         {session{Ready: true}, false, false},
	} {
		d.session.Store(&c.now)
		if _, ok := handler.RecheckPrincipal(ctx); ok != c.wantStream {
			t.Errorf("%s: a stream goes on: %v", name, ok)
		}
		leave, err := d.stillOf(was)(ctx, false)
		if (err == nil) != c.wantSQLs {
			t.Errorf("%s: SQL: %v", name, err)
		}
		if err == nil {
			leave()
		}
		if len(d.sqlGate.visits) != 0 {
			t.Fatalf("%s: a statement that is over keeps the copy from being emptied", name)
		}
	}
}
