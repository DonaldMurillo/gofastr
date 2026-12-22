package localfirst

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

// session is whose copy this is and how it stands with the server.
type session struct {
	User   *person `json:"user,omitempty"`
	Tenant string  `json:"tenant,omitempty"`
	// Ready says the first copy is complete, so pages can come from it.
	Ready bool `json:"ready,omitempty"`
	// Check is when, in Unix nanoseconds, a request that can change who is
	// signed in last went to the server.
	Check int64 `json:"check,omitempty"`
	// Leaving says the person asked to sign out of the server.
	Leaving bool `json:"leaving,omitempty"`
	// LogOut says the copy is deleted but the server has not been told.
	LogOut bool `json:"logOut,omitempty"`
	// Expired says the server knows nobody by this browser's session.
	Expired bool `json:"expired,omitempty"`
	// Other is who the server knows while User's unsent changes are here: no
	// ID is nobody, and User's own is User in another tenant.
	Other *person        `json:"other,omitempty"`
	Bits  map[string]int `json:"bits,omitempty"`
	// Copy counts the times the browser was emptied.
	Copy   int64  `json:"copy,omitempty"`
	Schema string `json:"schema,omitempty"`
}

const checkWindow = time.Minute

func (s session) unsure() bool { return s.Check != 0 || s.Leaving }

// heard records whether the server just named s.User or nobody.
func (s *session) heard(user bool) {
	if time.Since(time.Unix(0, s.Check)) > checkWindow {
		s.Check, s.Leaving = 0, false
	}
	s.Expired, s.Other = !user, nil
}

// answered records an answer that was stored; more says another is to come.
func (s *session) answered(in syncResponse, more bool) {
	if s.User != nil && in.User != nil && s.User.ID == in.User.ID {
		s.User = in.User
	}
	if len(in.Bits) > 0 {
		s.Bits = in.Bits
	}
	s.Ready, s.Expired = s.Ready || !more, false
}

var deviceTables = []string{
	`CREATE TABLE IF NOT EXISTS _localfirst_state (key TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL)`,
	`INSERT OR IGNORE INTO _localfirst_state (key, value) VALUES ('seq', '0'), ('applying', '0'), ('session', '{}')`,
	// base is each row as the server last confirmed it, as this database spells it.
	`CREATE TABLE IF NOT EXISTS _localfirst_base (entity TEXT NOT NULL, id TEXT NOT NULL, version TEXT NOT NULL, row TEXT NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_dirty (entity TEXT NOT NULL, id TEXT NOT NULL, first INTEGER NOT NULL, last INTEGER NOT NULL,
		PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_refused (entity TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, gone INTEGER NOT NULL,
		refusal TEXT NOT NULL, op TEXT NOT NULL, PRIMARY KEY (entity, id))`,
	`CREATE TABLE IF NOT EXISTS _localfirst_pages (id TEXT PRIMARY KEY NOT NULL, at INTEGER NOT NULL)`,
}

func (e *replicated) watch() []string {
	table, key, name := query.QuoteKeyword(e.ent.GetTable()), query.QuoteKeyword(e.ent.KeyColumns()[0]), sqlText(e.name)
	mark := func(suffix, on, at string) string {
		return fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s
			WHEN (SELECT value FROM _localfirst_state WHERE key = 'applying') = '0' BEGIN
			UPDATE _localfirst_state SET value = CAST(value AS INTEGER) + 1 WHERE key = 'seq';
			INSERT INTO _localfirst_dirty (entity, id, first, last)
				SELECT %s, CAST(%s.%s AS TEXT), CAST(value AS INTEGER), CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'
				ON CONFLICT (entity, id) DO UPDATE SET last = excluded.last; END`,
			query.QuoteKeyword("_localfirst_"+e.ent.GetTable()+"_"+suffix), on, table, name, at, key)
	}
	return []string{mark("added", "INSERT", "NEW"), mark("changed", "UPDATE", "NEW"), mark("removed", "DELETE", "OLD")}
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// setUp is the statements that make this copy's tables, and its triggers in
// place of the old ones.
func (d *device) setUp(old []string) []string {
	stmts := slices.Clone(deviceTables)
	for _, name := range old {
		stmts = append(stmts, "DROP TRIGGER "+query.QuoteKeyword(name))
	}
	var names []string
	for _, e := range d.entities {
		stmts, names = append(stmts, e.watch()...), append(names, sqlText(e.name))
	}
	for _, table := range []string{"_localfirst_base", "_localfirst_dirty", "_localfirst_refused"} {
		stmts = append(stmts, fmt.Sprintf("DELETE FROM %s WHERE entity NOT IN (%s)", table, strings.Join(names, ", ")))
	}
	return stmts
}

func (d *device) start(ctx context.Context) error {
	err := d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		old, err := scan(ctx, tx, func(rs *sql.Rows) (name string, err error) { err = rs.Scan(&name); return },
			`SELECT name FROM sqlite_master WHERE type = 'trigger' AND name LIKE '\_localfirst\_%' ESCAPE '\'`)
		if err != nil {
			return err
		}
		for _, stmt := range d.setUp(old) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("localfirst: prepare the browser's tables: %w", err)
	}
	s, err := readSession(ctx, d.app.DB)
	if err != nil {
		return fmt.Errorf("localfirst: read the browser's state: %w", err)
	}
	d.session.Store(s)
	if err := d.loadPages(ctx); err != nil {
		return err
	}
	return d.refreshSchema(ctx)
}

func (d *device) refreshSchema(ctx context.Context) error {
	shape := map[string]any{}
	for _, e := range d.entities {
		fields := map[string]string{}
		for _, f := range e.ent.GetFields() {
			fields[e.ch.WireKey(f.Name)] = fmt.Sprint(f.Type)
		}
		shape[e.name] = fields
	}
	raw, err := json.Marshal(shape)
	if err != nil {
		return err
	}
	now := versionOf(raw)
	if d.now().Schema == now {
		return nil
	}
	return d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE _localfirst_base SET version = ''`); err != nil {
			return err
		}
		return d.save(ctx, tx, func(s *session) { s.Schema = now })
	})
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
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
	return d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return d.save(ctx, tx, edit) })
}

// save edits the session on tx and shows the edit once tx commits.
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

// quiet runs fn in a transaction whose writes no trigger marks, with foreign
// keys off.
func (d *device) quiet(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) (err error) {
	conn, err := d.app.DB.Conn(ctx)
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

func (d *device) unsent(ctx context.Context) (waiting, refused int, err error) {
	err = d.app.DB.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM _localfirst_dirty d WHERE NOT EXISTS
			(SELECT 1 FROM _localfirst_refused r WHERE r.entity = d.entity AND r.id = d.id AND d.last <= r.seq)),
		(SELECT COUNT(*) FROM _localfirst_refused)`).Scan(&waiting, &refused)
	return waiting, refused, err
}

// personal is the tables that can hold something of the person's.
func (d *device) personal() []string {
	tables := []string{"_localfirst_base", "_localfirst_dirty", "_localfirst_refused", "_localfirst_pages"}
	for _, e := range d.app.Registry.All() {
		cfg := e.Config
		synced := slices.ContainsFunc(d.entities, func(r *replicated) bool { return r.ent == e })
		if synced || !cfg.Unmanaged && (cfg.Scope.OwnerField != "" || cfg.Scope.MultiTenant) {
			tables = append(tables, e.GetTable())
		}
	}
	return tables
}

// forget deletes the person and their rows, then runs edit on an empty session.
func (d *device) forget(ctx context.Context, edit func(*session)) error {
	err := d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA secure_delete = 1`); err != nil {
			return err
		}
		for _, table := range d.personal() {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+query.QuoteKeyword(table)); err != nil {
				return fmt.Errorf("localfirst: empty %s: %w", table, err)
			}
		}
		return d.save(ctx, tx, func(s *session) {
			*s = session{Schema: s.Schema, Copy: s.Copy + 1}
			edit(s)
		})
	})
	if err != nil {
		return err
	}
	d.pages.Clear()
	if d.cfg.Forget != nil {
		return d.cfg.Forget(ctx)
	}
	return nil
}
