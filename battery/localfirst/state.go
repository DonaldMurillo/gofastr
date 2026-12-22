package localfirst

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

// session is whose copy this is and how it stands with the server.
type session struct {
	User   *person `json:"user,omitempty"`
	Tenant string  `json:"tenant,omitempty"`
	// Ready says the first copy is complete, so pages can come from it.
	Ready bool `json:"ready,omitempty"`
	// Passed is the requests on their way to the server that can change who is
	// signed in.
	Passed []string `json:"passed,omitempty"`
	// Unsure says one may have done so since the server last said who is.
	Unsure bool `json:"unsure,omitempty"`
	// Turns counts the changes to the two above.
	Turns int64 `json:"turns,omitempty"`
	// Leaving says the person asked to sign out of the server.
	Leaving bool `json:"leaving,omitempty"`
	// LogOut says the copy is deleted but the server has not been told. It is
	// for the person LogOutID names, "" for whoever is signed in.
	LogOut   bool   `json:"logOut,omitempty"`
	LogOutID string `json:"logOutId,omitempty"`
	// ForgetDue says Config.Forget has yet to delete the last person's data.
	ForgetDue bool `json:"forgetDue,omitempty"`
	// Expired says the server knows nobody by this browser's session.
	Expired bool `json:"expired,omitempty"`
	// Other is who the server knows while User's unsent changes are here: no
	// ID is nobody, and User's own is User in another tenant.
	Other *person        `json:"other,omitempty"`
	Bits  map[string]int `json:"bits,omitempty"`
	// Copy names this copy to the server, which tells its changes from those of
	// another by it. An emptied browser gets a new one.
	Copy string `json:"copy,omitempty"`
}

func (s *session) pass(id string) { s.Passed, s.Turns = append(s.Passed, id), s.Turns+1 }

func (s *session) told(id string, answered bool) {
	s.Passed = slices.DeleteFunc(s.Passed, func(p string) bool { return p == id })
	if answered {
		s.Unsure, s.Turns = true, s.Turns+1
	}
}

// heard records whether the server just named s.User or nobody. asked is the
// session when it was asked, for what it said settles nothing that came later.
func (s *session) heard(asked session, user bool) {
	if s.Turns == asked.Turns {
		s.Unsure, s.Leaving = false, false
	}
	s.Expired, s.Other = !user, nil
}

// answered records an answer that was stored. whole says this browser now has
// every row it asked for.
func (s *session) answered(in syncResponse, whole bool) {
	if s.User != nil && in.User != nil && s.User.ID == in.User.ID {
		s.User = in.User
	}
	if s.Bits == nil {
		s.Bits = map[string]int{}
	}
	maps.Copy(s.Bits, in.Bits)
	s.Ready, s.Expired = s.Ready || whole, false
}

var deviceTables = []string{
	`CREATE TABLE IF NOT EXISTS _localfirst_state (key TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL)`,
	// seq numbers the local changes, sent the ones sent to the server.
	`INSERT OR IGNORE INTO _localfirst_state (key, value) VALUES
		('seq', '0'), ('sent', '0'), ('applying', '0'), ('session', '{}'), ('shapes', '{}'), ('rebuilding', '[]')`,
	`CREATE TABLE IF NOT EXISTS _localfirst_base (entity TEXT NOT NULL, id TEXT NOT NULL, version TEXT NOT NULL, row TEXT NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_dirty (entity TEXT NOT NULL, id TEXT NOT NULL, first INTEGER NOT NULL, last INTEGER NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_moves (n INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL,
		move TEXT NOT NULL, state TEXT NOT NULL)`,
	// sent is the changes the server has not answered, each with the last of its
	// moves. row is NULL for a delete, and part as in sentOp.
	`CREATE TABLE IF NOT EXISTS _localfirst_sent (n INTEGER PRIMARY KEY NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL,
		move INTEGER NOT NULL, part INTEGER NOT NULL, op TEXT NOT NULL, row TEXT)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS _localfirst_sent_row ON _localfirst_sent (entity, id)`,
	// refused is the changes the server did not save: tries is how often it
	// failed on one, and 0 for one it refused.
	`CREATE TABLE IF NOT EXISTS _localfirst_refused (entity TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, tries INTEGER NOT NULL,
		refusal TEXT NOT NULL, op TEXT NOT NULL, PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_lost (n INTEGER PRIMARY KEY NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL,
		refusal TEXT NOT NULL, op TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS _localfirst_carried (entity TEXT NOT NULL, id TEXT NOT NULL, row TEXT NOT NULL, PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_pages (id TEXT PRIMARY KEY NOT NULL, at INTEGER NOT NULL)`,
}

var perRow = []string{"_localfirst_base", "_localfirst_dirty", "_localfirst_moves", "_localfirst_sent", "_localfirst_refused"}

// shownAfter is how often the server fails on a change before the person is told.
const shownAfter = "3"

// refusedRows is the changes to show, but for one the person changed again,
// which is sent again.
const refusedRows = `FROM _localfirst_refused r JOIN _localfirst_dirty d ON d.entity = r.entity AND d.id = r.id AND d.last <= r.seq
	WHERE (r.tries = 0 OR r.tries >= ` + shownAfter + `)`

func (e *replicated) watch() []string {
	table, key, name := query.QuoteKeyword(e.ent.GetTable()), query.QuoteKeyword(e.ent.KeyColumns()[0]), sqlText(e.name)
	mark := func(suffix, on, at, when string) string {
		return fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s
			WHEN %s (SELECT value FROM _localfirst_state WHERE key = 'applying') = '0' BEGIN
			UPDATE _localfirst_state SET value = CAST(value AS INTEGER) + 1 WHERE key = 'seq';
			INSERT INTO _localfirst_dirty (entity, id, first, last)
				SELECT %s, CAST(%s.%s AS TEXT), CAST(value AS INTEGER), CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'
				ON CONFLICT (entity, id) DO UPDATE SET last = excluded.last; END`,
			query.QuoteKeyword("_localfirst_"+e.ent.GetTable()+"_"+suffix), on, table, when, name, at, key)
	}
	return []string{mark("added", "INSERT", "NEW", ""), mark("changed", "UPDATE", "NEW", ""), mark("removed", "DELETE", "OLD", ""),
		mark("renamed", "UPDATE", "OLD", "OLD."+key+" IS NOT NEW."+key+" AND")}
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func dropTriggers(ctx context.Context, tx *sql.Tx) error {
	old, err := scan(ctx, tx, func(rs *sql.Rows) (name string, err error) { err = rs.Scan(&name); return },
		`SELECT name FROM sqlite_master WHERE type = 'trigger' AND name LIKE '\_localfirst\_%' ESCAPE '\'`)
	if err != nil {
		return err
	}
	for _, name := range old {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER "+query.QuoteKeyword(name)); err != nil {
			return err
		}
	}
	return nil
}

func (d *device) start(ctx context.Context) error {
	for _, stmt := range deviceTables {
		if _, err := d.app.DB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("localfirst: prepare the browser's tables: %w", err)
		}
	}
	if err := d.quiet(ctx, d.setUp); err != nil {
		return fmt.Errorf("localfirst: take over what an earlier build left: %w", err)
	}
	return d.loadPages(ctx)
}

func (d *device) setUp(ctx context.Context, tx *sql.Tx) error {
	if err := dropTriggers(ctx, tx); err != nil {
		return err
	}
	if err := d.takeOver(ctx, tx); err != nil {
		return err
	}
	for _, e := range d.entities {
		for _, stmt := range e.watch() {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return d.save(ctx, tx, func(s *session) {
		s.Copy = cmp.Or(s.Copy, rand.Text())
		// Nobody will tell how the last worker's requests ended.
		s.Unsure, s.Passed = s.Unsure || len(s.Passed) > 0, nil
	})
}

func readSession(ctx context.Context, conn rowQuerier) (*session, error) {
	var raw string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM _localfirst_state WHERE key = 'session'`).Scan(&raw); err != nil {
		return nil, err
	}
	s := &session{}
	return s, json.Unmarshal([]byte(raw), s)
}

func (d *device) now() session { return *d.session.Load() }

func (d *device) change(ctx context.Context, edit func(*session)) error {
	return d.saving(func() error {
		return d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return d.save(ctx, tx, edit) })
	})
}

func (d *device) save(ctx context.Context, tx *sql.Tx, edit func(*session)) error {
	s, err := readSession(ctx, tx)
	if err != nil {
		return err
	}
	edit(s)
	next, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE _localfirst_state SET value = $1 WHERE key = 'session'`, string(next)); err != nil {
		return err
	}
	queue, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		return errors.New("localfirst: session saved outside a commit queue")
	}
	queue.Add(func() { d.session.Store(s) })
	return nil
}

func (d *device) quiet(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return d.saving(func() error { return quietly(ctx, d.app.DB, fn) })
}

// saving runs fn, which saves something, once leave is over, and not at all
// when the server has signed the person out.
func (d *device) saving(fn func() error) error {
	d.leaving.RLock()
	defer d.leaving.RUnlock()
	if d.left.Load() {
		return errSignedOut
	}
	return fn()
}

func quietly(ctx context.Context, from *sql.DB, fn func(ctx context.Context, tx *sql.Tx) error) (err error) {
	conn, err := from.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var keys int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&keys); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = 0`); err != nil {
		return err
	}
	defer func() {
		_, back := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf(`PRAGMA foreign_keys = %d`, keys))
		err = errors.Join(err, back)
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ctx, queue := db.WithTxQueue(ctx, tx)
	if _, err := tx.ExecContext(ctx, `UPDATE _localfirst_state SET value = '1' WHERE key = 'applying'`); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE _localfirst_state SET value = '0' WHERE key = 'applying'`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	queue.RunAfterCommit()
	return nil
}

func (d *device) unsent(ctx context.Context) (unanswered, refused int, err error) {
	return countUnsent(ctx, d.app.DB)
}

func countUnsent(ctx context.Context, conn rowQuerier) (unanswered, refused int, err error) {
	err = conn.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) `+waiting+`(r.tries = 0 OR r.tries >= `+shownAfter+`))),
		(SELECT COUNT(*) `+refusedRows+`) + (SELECT COUNT(*) FROM _localfirst_lost)`).Scan(&unanswered, &refused)
	return unanswered, refused, err
}

// settings are the core/datexport sources whose tables hold the app's own
// configuration.
var settings = []string{"access", "featureflag", "modules", "processmodules"}

func (d *device) personal() []string {
	tables := append(slices.Clone(perRow), "_localfirst_lost", "_localfirst_carried", "_localfirst_pages")
	for _, e := range d.app.Registry.All() {
		cfg := e.Config
		synced := slices.ContainsFunc(d.entities, func(r *replicated) bool { return r.ent == e })
		if synced || cfg.Scope.OwnerField != "" || cfg.Scope.MultiTenant {
			tables = append(tables, e.GetTable())
		}
	}
	for _, x := range datexport.All() {
		if !slices.Contains(settings, x.Source) {
			tables = append(tables, x.Table)
		}
	}
	for _, x := range datexport.AllErasers() {
		if !slices.Contains(settings, x.Source) {
			tables = append(tables, x.Table)
		}
	}
	slices.Sort(tables)
	return slices.Compact(tables)
}

func (d *device) empty(ctx context.Context, tx *sql.Tx, edit func(*session)) error {
	if _, err := tx.ExecContext(ctx, `PRAGMA secure_delete = 1`); err != nil {
		return err
	}
	for _, table := range d.personal() {
		// Another App of this process may have registered it, not this one.
		if there, err := hasTable(ctx, tx, table); err != nil {
			return err
		} else if !there {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+query.QuoteKeyword(table)); err != nil {
			return fmt.Errorf("localfirst: empty %s: %w", table, err)
		}
	}
	return d.save(ctx, tx, func(s *session) {
		*s = session{Copy: rand.Text(), Passed: s.Passed, Unsure: s.Unsure, Turns: s.Turns, ForgetDue: s.ForgetDue}
		edit(s)
	})
}

type unsentError struct{ count int }

func (e *unsentError) Error() string {
	return fmt.Sprintf("localfirst: %d changes are only in this browser", e.count)
}

// forget empties the copy once no request is being answered from it. Unless
// discard is set, unsent changes stop it.
func (d *device) forget(ctx context.Context, discard bool, edit func(*session)) error {
	reopen, err := d.gate.shut(ctx, gateGrace, gateLimit)
	if err != nil {
		return err
	}
	defer reopen()
	err = d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		waiting, refused, err := countUnsent(ctx, tx)
		if err != nil {
			return err
		}
		if n := waiting + refused; n > 0 && !discard {
			return &unsentError{n}
		}
		return d.empty(ctx, tx, func(s *session) {
			s.ForgetDue = d.cfg.Forget != nil
			edit(s)
		})
	})
	if err == nil {
		d.pages.Clear()
	}
	return err
}

// finishForget has the app delete what it keeps of the last person. Nobody
// else gets this copy before it has.
func (d *device) finishForget(ctx context.Context) error {
	if !d.now().ForgetDue || d.cfg.Forget == nil {
		return nil
	}
	if err := d.cfg.Forget(ctx); err != nil {
		return fmt.Errorf("localfirst: Config.Forget: %w", err)
	}
	return d.change(ctx, func(s *session) { s.ForgetDue = false })
}
