package localfirst

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/sqlite/guard"
	"github.com/lib/pq"
)

var errLine = errors.New("the connection broke")

// line is the way to a database that breaks when a transaction with a change ends.
type line struct {
	breaks    atomic.Bool // the next commit does
	committed bool        // the database got the last word all the same
	stays     bool        // broken, until it is mended
	down      atomic.Bool
	unmarked  atomic.Bool                        // the next receipt fails
	hangUp    atomic.Pointer[context.CancelFunc] // ends the sync under way
}

type lineConnector struct {
	driver.Connector
	l *line
}

type lineConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type brittle struct {
	lineConn
	l *line
}

type lastWord struct {
	driver.Tx
	l *line
}

func (c lineConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.l.down.Load() {
		return nil, errLine
	}
	in, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return brittle{in.(lineConn), c.l}, nil
}

func (c brittle) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.lineConn.BeginTx(ctx, opts)
	return lastWord{tx, c.l}, err
}

func (c brittle) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "INSERT INTO "+receiptTable) && c.l.unmarked.CompareAndSwap(true, false) {
		return nil, errLine
	}
	return c.lineConn.ExecContext(ctx, query, args)
}

func (c brittle) ResetSession(ctx context.Context) error {
	if c.l.down.Load() {
		return driver.ErrBadConn
	}
	return c.lineConn.ResetSession(ctx)
}

func (t lastWord) Commit() error {
	if !t.l.breaks.CompareAndSwap(true, false) {
		return t.Tx.Commit()
	}
	t.l.down.Store(t.l.stays)
	end := t.Tx.Rollback
	if t.l.committed {
		end = t.Tx.Commit
	}
	err := errors.Join(errLine, end())
	if hangUp := t.l.hangUp.Load(); hangUp != nil {
		(*hangUp)()
		time.Sleep(20 * time.Millisecond) // until every context made from the request's has heard
	}
	return err
}

func connectorOf(t *testing.T, conn *sql.DB) (driver.Connector, error) {
	t.Helper()
	var at string
	if err := conn.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&at); err == nil {
		return conn.Driver().(driver.DriverContext).OpenConnector("file:" + at)
	}
	if err := conn.QueryRow(`SELECT current_schema()`).Scan(&at); err != nil {
		return nil, err
	}
	dsn, err := pgtest.DSNWithSearchPath(pgtest.BaseDSN(t), at)
	if err != nil {
		return nil, err
	}
	return pq.NewConnector(dsn)
}

// overLine is conn's database over l.
func overLine(t *testing.T, conn *sql.DB, l *line) *sql.DB {
	t.Helper()
	c, err := connectorOf(t, conn)
	if err != nil {
		t.Fatal(err)
	}
	over := sql.OpenDB(lineConnector{c, l})
	t.Cleanup(func() { over.Close() })
	return over
}

// held has a commit that breaks end the sync it is of.
func (l *line) held(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		if l.breaks.Load() && r.Method == http.MethodPost && r.URL.Path == Path {
			l.hangUp.Store(&cancel)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type lost struct {
	committed, stays bool
	syncs            bool // the first sync ends well
	resent           bool // the server made the change before, and the answer got lost
	unmarked         bool // it is the receipt that fails, not the commit
	gone             bool // nobody waits for the answer any more
}

// A commit that fails says nothing of whether the database made it.
func TestAChangeWhoseCommitFailedIsMadeOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]lost{
		"it was made":                                        {committed: true, syncs: true},
		"it was not":                                         {},
		"it was made, and nobody can tell":                   {committed: true, stays: true},
		"it was not, and nobody can tell":                    {stays: true},
		"it was made the first time":                         {committed: true, resent: true, syncs: true},
		"it was made, and has a receipt that cannot be read": {committed: true, resent: true, unmarked: true},
		"it was not, and has no receipt":                     {unmarked: true},
		"it was made, and the browser hung up":               {committed: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("sqlite", func(t *testing.T) { c.run(t, sqliteDB(t)) })
			t.Run("postgres", func(t *testing.T) { c.run(t, pgtest.DB(t)) })
		})
	}
}

func (c lost) run(t *testing.T, conn *sql.DB) {
	l := &line{committed: c.committed, stays: c.stays}
	var made, told atomic.Int32
	s := startServer(t, overLine(t, conn, l), variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		app.HookRegistry("tasks").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			made.Add(1)
			queue, _ := db.CommitQueueFromContext(ctx)
			queue.Add(func() { told.Add(1) })
			return nil
		})
		if c.gone {
			app.WrapServer(l.held)
		}
	}})
	b := signedUp(t, s, ana)
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.patch("tasks", id, map[string]any{"title": "Oat milk"})
	c.sync(t, b, l)
	for range 2 {
		_ = b.copy.b.Sync(t.Context())
	}
	b.sync()
	want := map[string]string{id: "Oat milk"}
	if c.committed {
		want[id] = "Tea"
	}
	wantRows(t, s, "tasks", "title", want)
	wantRows(t, b.copy, "tasks", "title", want)
	if n := made.Load(); c.committed && n != 1 {
		t.Errorf("the change was made %d times", n)
	}
	// The server is not done when a browser that hung up is.
	for end := time.Now().Add(10 * time.Second); c.gone && told.Load() == 0 && time.Now().Before(end); time.Sleep(settleDelay / 10) {
	}
	// Who can no longer be asked whether it was made cannot tell of it either.
	if n := told.Load(); n > 1 || n < 1 && (c.syncs || c.gone || !c.committed) {
		t.Errorf("what waits for the commit ran %d times", n)
	}
}

// sync sends b's change over l as it breaks. Once it is made somebody writes
// Tea over it, which it may not undo.
func (c lost) sync(t *testing.T, b *browser, l *line) {
	t.Helper()
	if c.resent {
		b.loseAnswer()
		c.overwrite(t, b)
		b.online()
	}
	l.breaks.Store(!c.unmarked)
	l.unmarked.Store(c.unmarked)
	if err := b.copy.b.Sync(t.Context()); (err == nil) != c.syncs {
		t.Errorf("the sync over a commit that failed: %v", err)
	}
	if l.breaks.Load() || l.unmarked.Load() {
		t.Error("nothing failed")
	}
	l.down.Store(false)
	if !c.resent {
		c.overwrite(t, b)
	}
}

func (c lost) overwrite(t *testing.T, b *browser) {
	t.Helper()
	if !c.committed {
		return
	}
	if _, err := b.server.db.Exec(`UPDATE tasks SET title = 'Tea'`); err != nil {
		t.Fatal(err)
	}
}

// The connection broke, and the database is still at it.
func TestACommitThatTakesItsTimeIsWaitedFor(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		s.waitsFor(t, "committed", (*sql.Tx).Commit, true)
		s.waitsFor(t, "rolled back", (*sql.Tx).Rollback, false)
	})
}

// Nobody waits for the answer any more, and the question must still end.
func TestAskingForACommitHasALimit(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	limited := false
	ctx := guard.With(t.Context(), func(ctx context.Context, _ bool) (func(), error) {
		_, limited = ctx.Deadline()
		return nil, errOnlyAsking
	})
	if _, err := (&server{app: b.copy.app}).applied(ctx, receipt{}); err != nil || !limited {
		t.Errorf("asked with a limit: %v, %v", limited, err)
	}
}

func (h *half) waitsFor(t *testing.T, name string, end func(*sql.Tx) error, want bool) {
	t.Helper()
	mark := receipt{user: "ana", copy: name, n: 1, change: "a change"}
	tx, err := h.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first, err := mark.leave(t.Context(), tx); err != nil || !first {
		t.Fatalf("the first mark: %v, %v", first, err)
	}
	answer := make(chan string, 1)
	go func() {
		made, err := (&server{app: h.app}).applied(t.Context(), mark)
		answer <- fmt.Sprint(made, err)
	}()
	select {
	case got := <-answer:
		t.Errorf("%s: answered %s while the database is at it", name, got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := end(tx); err != nil {
		t.Fatal(err)
	}
	if got := <-answer; got != fmt.Sprint(want, nil) {
		t.Errorf("%s: %s", name, got)
	}
}
