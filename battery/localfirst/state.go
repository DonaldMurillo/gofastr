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
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// session is whose copy this is and how it stands with the server.
type session struct {
	User   *person `json:"user,omitempty"`
	Tenant string  `json:"tenant,omitempty"`
	// Ready says the first copy is complete, so pages can come from it.
	Ready bool `json:"ready,omitempty"`
	// Passed is the open requests to the server that can change who is signed in.
	Passed []string `json:"passed,omitempty"`
	// Unsure says one may have done so since the server last said who is.
	Unsure bool `json:"unsure,omitempty"`
	// Turns counts the changes to the two above.
	Turns int64 `json:"turns,omitempty"`
	// Leaving says the person asked to sign out of the server.
	Leaving bool `json:"leaving,omitempty"`
	// LogOut says the server has yet to sign out the person LogOutID names, "" for whoever it is.
	LogOut   bool   `json:"logOut,omitempty"`
	LogOutID string `json:"logOutId,omitempty"`
	// ForgetDue says Config.Forget has yet to delete the last person's data.
	ForgetDue bool `json:"forgetDue,omitempty"`
	// TruncateDue says the WAL file has yet to be truncated after emptying the copy.
	TruncateDue bool `json:"truncateDue,omitempty"`
	// Expired says the server knows nobody by this browser's session.
	Expired bool `json:"expired,omitempty"`
	// Other is who the server knows while User's unsent changes are here: no
	// ID is nobody, and User's own is User in another tenant.
	Other *person        `json:"other,omitempty"`
	Bits  map[string]int `json:"bits,omitempty"`
	// Copy names this copy to the server. An emptied browser gets a new one.
	Copy string `json:"copy,omitempty"`
	// CSRF is the token the server gave User's browser.
	CSRF string `json:"csrf,omitempty"`
}

func (s *session) pass(id string) { s.Passed, s.Turns = append(s.Passed, id), s.Turns+1 }

func (s *session) told(id string, answered bool) {
	s.Passed = slices.DeleteFunc(s.Passed, func(p string) bool { return p == id })
	if answered {
		s.Unsure, s.Turns = true, s.Turns+1
	} else if len(s.Passed) == 0 && !s.Unsure {
		s.Leaving = false // the sign-out never got there
	}
}

// heard records whether the server just named s.User or nobody to the session as asked.
func (s *session) heard(asked session, user bool) {
	if s.Turns == asked.Turns {
		s.Unsure, s.Leaving = false, false
	}
	s.Expired, s.Other = !user, nil
}

// answered records a stored answer. whole says this browser now has every row.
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
	`INSERT OR IGNORE INTO _localfirst_state (key, value) VALUES
		('seq', '0'), ('sent', '0'), ('applying', '0'), ('session', '{}'), ('shapes', '{}'), ('rebuilding', '[]')`,
	`CREATE TABLE IF NOT EXISTS _localfirst_base (entity TEXT NOT NULL, id TEXT NOT NULL, version TEXT NOT NULL, row TEXT NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_dirty (entity TEXT NOT NULL, id TEXT NOT NULL, first INTEGER NOT NULL, last INTEGER NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_moves (n INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL,
		move TEXT NOT NULL, state TEXT NOT NULL, seq INTEGER NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS _localfirst_moves_row ON _localfirst_moves (entity, id)`,
	// row is NULL for a delete, and part as in sentOp.
	`CREATE TABLE IF NOT EXISTS _localfirst_sent (n INTEGER PRIMARY KEY NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL,
		move INTEGER NOT NULL, part INTEGER NOT NULL, op TEXT NOT NULL, row TEXT)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS _localfirst_sent_row ON _localfirst_sent (entity, id)`,
	// tries is how often the server failed on the change, 0 for one it refused.
	`CREATE TABLE IF NOT EXISTS _localfirst_refused (entity TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, tries INTEGER NOT NULL,
		refusal TEXT NOT NULL, op TEXT NOT NULL, PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_lost (n INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, entity TEXT NOT NULL, id TEXT NOT NULL,
		refusal TEXT NOT NULL, op TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS _localfirst_carried (entity TEXT NOT NULL, id TEXT NOT NULL, row TEXT NOT NULL, PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_pages (id TEXT PRIMARY KEY NOT NULL, at INTEGER NOT NULL)`,
}

var perRow = []string{"_localfirst_base", "_localfirst_dirty", "_localfirst_moves", "_localfirst_sent", "_localfirst_refused"}

// shownAfter is how often the server fails on a change before the person is told.
const shownAfter = "3"

// refusedRows is the changes to show, but for one the person changed again.
const refusedRows = `FROM _localfirst_refused r JOIN _localfirst_dirty d ON d.entity = r.entity AND d.id = r.id AND d.last <= r.seq
	WHERE (r.tries = 0 OR r.tries >= ` + shownAfter + `)`

func (e *replicated) watch() []string {
	table, key, name := query.QuoteKeyword(e.ent.GetTable()), query.QuoteKeyword(e.ent.KeyColumns()[0]), sqlText(e.name)
	mark := func(suffix, on, at, when, also string) string {
		return fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s
			WHEN %s (SELECT value FROM _localfirst_state WHERE key = 'applying') = '0' BEGIN
			UPDATE _localfirst_state SET value = CAST(value AS INTEGER) + 1 WHERE key = 'seq';
			INSERT INTO _localfirst_dirty (entity, id, first, last)
				SELECT %s, CAST(%s.%s AS TEXT), CAST(value AS INTEGER), CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'
				ON CONFLICT (entity, id) DO UPDATE SET last = excluded.last; %s END`,
			query.QuoteKeyword("_localfirst_"+e.ent.GetTable()+"_"+suffix), on, table, when, name, at, key, also)
	}
	moves := ` _localfirst_moves %s WHERE entity = ` + name + ` AND id = CAST(OLD.` + key + ` AS TEXT);`
	return []string{mark("added", "INSERT", "NEW", "", ""), mark("changed", "UPDATE", "NEW", "", ""),
		mark("removed", "DELETE", "OLD", "", "DELETE FROM"+fmt.Sprintf(moves, "")),
		mark("renamed", "UPDATE", "OLD", "OLD."+key+" IS NOT NEW."+key+" AND", "UPDATE"+fmt.Sprintf(moves, "SET id = CAST(NEW."+key+" AS TEXT)"))}
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func dropTriggers(ctx context.Context, tx *sql.Tx) error {
	old, err := scan(ctx, tx, scanText,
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
	d.signIn()
	d.watchWho() // now that every entity is registered
	for _, stmt := range deviceTables {
		if _, err := d.app.DB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("localfirst: prepare the browser's tables: %w", err)
		}
	}
	if err := d.quiet(ctx, d.setUp); err != nil {
		return fmt.Errorf("localfirst: take over what an earlier build left: %w", err)
	}
	if err := d.finishTruncate(ctx); err != nil {
		return err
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

// doubt makes the copy unsure who is signed in, also when that cannot be saved.
func (d *device) doubt(ctx context.Context) error {
	err := d.saving(func() error {
		s := d.now()
		s.Unsure = true
		d.session.Store(&s)
		return nil
	})
	if err != nil {
		return err
	}
	return d.change(ctx, func(*session) {})
}

func (d *device) save(ctx context.Context, tx *sql.Tx, edit func(*session)) error {
	s, err := readSession(ctx, tx)
	if err != nil {
		return err
	}
	s.Unsure = s.Unsure || d.now().Unsure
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

func (d *device) quiet(ctx context.Context, fn write) error {
	return d.saving(func() error { return quietly(ctx, d.app.DB, fn) })
}

// saving runs fn alone, once leave is over, and not when the server has signed the person out.
func (d *device) saving(fn func() error) error {
	d.leaving.Lock()
	defer d.leaving.Unlock()
	if d.left.Load() {
		return errSignedOut
	}
	return fn()
}

type write func(ctx context.Context, tx *sql.Tx) error

func quietly(ctx context.Context, from *sql.DB, fn write) error {
	conn, err := from.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return quietlyOn(ctx, conn, fn)
}

func quietlyOn(ctx context.Context, conn *sql.Conn, fn write) (err error) {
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

// settings are the core/datexport sources that hold the app's own configuration.
var settings = []string{"access", "featureflag", "modules", "processmodules"}

// isPersonal reports an entity whose rows are the person's.
func (d *device) isPersonal(e *entity.Entity) bool {
	synced := slices.ContainsFunc(d.entities, func(r *replicated) bool { return r.ent == e })
	return synced || e.Config.Scope.OwnerField != "" || e.Config.Scope.MultiTenant
}

func (d *device) personal() []string {
	tables := append(slices.Clone(perRow), "_localfirst_lost", "_localfirst_carried", "_localfirst_pages")
	for _, e := range d.app.Registry.All() {
		if d.isPersonal(e) {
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
	if err := wipeWords(ctx, tx); err != nil {
		return err
	}
	return d.save(ctx, tx, func(s *session) {
		*s = session{Copy: rand.Text(), Passed: s.Passed, Unsure: s.Unsure, Turns: s.Turns, ForgetDue: s.ForgetDue, TruncateDue: s.TruncateDue}
		edit(s)
	})
}

// wipeWords drops the words of deleted rows from the full-text tables.
func wipeWords(ctx context.Context, tx *sql.Tx) error {
	tables, err := scan(ctx, tx, scanText, `SELECT name FROM sqlite_master WHERE type = 'table' AND sql LIKE 'CREATE VIRTUAL TABLE%fts5%'`)
	for _, name := range tables {
		table := query.QuoteKeyword(name)
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (`+table+`) VALUES ('optimize')`); err != nil {
			return fmt.Errorf("localfirst: empty %s: %w", name, err)
		}
	}
	return err
}

// unsentError is the changes that are only in this browser. mark changes with them.
type unsentError struct {
	count int
	mark  string
}

func (e *unsentError) Error() string {
	return fmt.Sprintf("localfirst: %d changes are only in this browser", e.count)
}

func findUnsent(ctx context.Context, conn rowQuerier) (*unsentError, error) {
	s, err := readSession(ctx, conn)
	if err != nil {
		return nil, err
	}
	last, err := lastChange(ctx, conn)
	if err != nil {
		return nil, err
	}
	waiting, refused, err := countUnsent(ctx, conn)
	return &unsentError{count: waiting + refused, mark: fmt.Sprintf("%s.%d", s.Copy, last)}, err
}

// forget empties the copy, unless it has unsent changes that discard is not the mark of.
func (d *device) forget(ctx context.Context, discard string, edit func(*session)) error {
	reopen, err := d.gate.shut(ctx, gateGrace, gateLimit)
	if err != nil {
		return err
	}
	defer reopen()
	err = d.saving(func() error {
		return d.inPeace(ctx, func(ctx context.Context, tx *sql.Tx) error {
			unsent, err := findUnsent(ctx, tx)
			if err != nil {
				return err
			}
			if unsent.count > 0 && discard != unsent.mark {
				return unsent
			}
			return d.empty(ctx, tx, func(s *session) {
				s.ForgetDue = d.cfg.Forget != nil
				s.TruncateDue = true
				edit(s)
			})
		})
	})
	if err == nil {
		d.pages.Clear()
		return d.finishTruncate(ctx)
	}
	return err
}

// finishTruncate flushes and zeroes the SQLite WAL file when an earlier wipe
// left truncation due, clearing TruncateDue only after an unbusy checkpoint.
func (d *device) finishTruncate(ctx context.Context) error {
	if !d.now().TruncateDue {
		return nil
	}
	// In WAL mode, frames written before secure_delete remain in the -wal
	// file until a truncating checkpoint flushes and zeroes it.
	var busy, logFrames, checkpointed int
	if err := d.app.DB.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("localfirst: truncate wal: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("localfirst: truncate wal: checkpoint busy (%d/%d frames)", checkpointed, logFrames)
	}
	return d.change(ctx, func(s *session) { s.TruncateDue = false })
}

// inPeace is quietly while no work that outlives its request runs SQL.
func (d *device) inPeace(ctx context.Context, fn write) error {
	short, cancel := context.WithTimeout(ctx, gateLimit)
	defer cancel()
	// First, for once the gate is shut, who waits there may hold the only one.
	conn, err := d.app.DB.Conn(short)
	if err != nil {
		return err
	}
	defer conn.Close()
	reopen, err := d.sqlGate.shut(ctx, gateGrace, gateLimit)
	if err != nil {
		return err
	}
	defer reopen()
	return quietlyOn(ctx, conn, fn)
}

// finishForget has the app delete what it keeps of the last person.
func (d *device) finishForget(ctx context.Context) error {
	if !d.now().ForgetDue || d.cfg.Forget == nil {
		return nil
	}
	if err := d.cfg.Forget(ctx); err != nil {
		return fmt.Errorf("localfirst: Config.Forget: %w", err)
	}
	return d.change(ctx, func(s *session) { s.ForgetDue = false })
}
