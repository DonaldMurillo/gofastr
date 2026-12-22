package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// shape is what a build knows of a synced entity, kept for the build after it.
type shape struct {
	// Hash changes with anything about the entity's fields or its table.
	Hash    string            `json:"hash"`
	Table   string            `json:"table"`
	Key     string            `json:"key"`
	Soft    bool              `json:"soft,omitempty"`
	Columns map[string]string `json:"columns"` // the wire key of each column
	Edited  []string          `json:"edited"`  // the wire keys a person may change
}

func shapes(app *framework.App, names []string) map[string]shape {
	snap := migrate.SnapshotFromRegistry(app.Registry, migrate.DialectSQLite)
	out := map[string]shape{}
	for _, name := range names {
		ch, err := app.CrudHandler(name)
		if err != nil {
			continue // Init says so
		}
		e := &replicated{name: name, ent: ch.Entity, ch: ch}
		e.describe()
		s := shape{Table: e.ent.GetTable(), Key: e.ent.KeyColumns()[0], Soft: e.ent.Config.Scope.SoftDelete, Columns: map[string]string{}}
		what := fmt.Sprint(snap.TableDDL[s.Table], snap.Indices[s.Table])
		for _, f := range e.ent.GetFields() {
			wire := ch.WireKey(f.Name)
			s.Columns[f.Name] = wire
			if e.writable[wire] {
				s.Edited = append(s.Edited, wire)
			}
			what += fmt.Sprintf("\n%s %s %v %v %v", f.Name, wire, f.Type, f.Hidden, e.writable[wire])
		}
		s.Hash = versionOf([]byte(what))
		out[name] = s
	}
	return out
}

func readState(ctx context.Context, tx *sql.Tx, name string, into any) error {
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM _localfirst_state WHERE key = $1`, name).Scan(&raw); err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), into)
}

func writeState(ctx context.Context, tx *sql.Tx, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE _localfirst_state SET value = $1 WHERE key = $2`, string(raw), name)
	return err
}

// BeforeMigrate implements framework.SchemaPreparer: it drops the tables that
// AutoMigrate would leave as a later build cannot write them.
func (b *Battery) BeforeMigrate(ctx context.Context, app *framework.App) error {
	if !b.inBrowser {
		return nil
	}
	made, err := hasTable(ctx, app.DB, "_localfirst_state")
	if err != nil || !made {
		return err
	}
	now := shapes(app, b.cfg.Entities)
	return quietly(ctx, app.DB, func(ctx context.Context, tx *sql.Tx) error {
		// Rows the app puts in as it starts are not the person's.
		if err := dropTriggers(ctx, tx); err != nil {
			return err
		}
		was, rebuilding := map[string]shape{}, []string{}
		if err := errors.Join(readState(ctx, tx, "shapes", &was), readState(ctx, tx, "rebuilding", &rebuilding)); err != nil {
			return err
		}
		for _, name := range sortedKeys(was) {
			if now[name].Hash == was[name].Hash {
				continue
			}
			if err := drop(ctx, tx, name, was[name], slices.Contains(rebuilding, name)); err != nil {
				return err
			}
			rebuilding = append(rebuilding, name)
		}
		return writeState(ctx, tx, "rebuilding", slices.Compact(slices.Sorted(slices.Values(rebuilding))))
	})
}

func drop(ctx context.Context, tx *sql.Tx, name string, s shape, carried bool) error {
	if !carried {
		if err := carry(ctx, tx, name, s); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+query.QuoteKeyword(s.Table))
	return err
}

func hasTable(ctx context.Context, conn rowQuerier, name string) (found bool, err error) {
	err = conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = $1)`, name).Scan(&found)
	return found, err
}

func carry(ctx context.Context, tx *sql.Tx, name string, s shape) error {
	if there, err := hasTable(ctx, tx, s.Table); err != nil || !there {
		return err
	}
	live := ""
	if s.Soft {
		live = " AND t.deleted_at IS NULL"
	}
	rows, err := scan(ctx, tx, scanColumns, `SELECT t.* FROM `+query.QuoteKeyword(s.Table)+` t JOIN _localfirst_dirty d
		ON d.entity = $1 AND d.id = CAST(t.`+query.QuoteKeyword(s.Key)+` AS TEXT)`+live, name)
	if err != nil {
		return err
	}
	for _, r := range rows {
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		//gofastr:allow(GOFASTR1502) SQLite in this process has no round trip to save
		if _, err := tx.ExecContext(ctx, `INSERT INTO _localfirst_carried (entity, id, row) VALUES ($1, $2, $3)`, name, fmt.Sprint(r[s.Key]), string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func scanColumns(rs *sql.Rows) (map[string]any, error) {
	names, err := rs.Columns()
	if err != nil {
		return nil, err
	}
	vals, into := make([]any, len(names)), make([]any, len(names))
	for i := range vals {
		into[i] = &vals[i]
	}
	if err := rs.Scan(into...); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for i, name := range names {
		switch v := vals[i].(type) {
		case []byte:
			out[name] = string(v)
		case time.Time:
			out[name] = v.Format(time.RFC3339Nano)
		default:
			out[name] = v
		}
	}
	return out, nil
}

func (d *device) takeOver(ctx context.Context, tx *sql.Tx) error {
	was, now, rebuilding := map[string]shape{}, shapes(d.app, d.cfg.Entities), []string{}
	s, err := readSession(ctx, tx)
	if err := errors.Join(err, readState(ctx, tx, "shapes", &was), readState(ctx, tx, "rebuilding", &rebuilding)); err != nil {
		return err
	}
	if s.User != nil {
		// Rows are kept without a hidden owner or tenant, which are the person's.
		ctx = handler.SetUser(tenant.SetTenantID(ctx, s.Tenant), s.User)
	}
	for _, name := range sortedKeys(was) {
		old, rebuilt := was[name], slices.Contains(rebuilding, name)
		if !rebuilt && old.Hash == now[name].Hash {
			continue
		}
		if !rebuilt {
			if err := carry(ctx, tx, name, old); err != nil {
				return err
			}
		}
		if err := d.takeOverRows(ctx, tx, name, old, rebuilt); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_carried`); err != nil {
		return err
	}
	return errors.Join(writeState(ctx, tx, "shapes", now), writeState(ctx, tx, "rebuilding", []string{}))
}

func (d *device) takeOverRows(ctx context.Context, tx *sql.Tx, name string, old shape, rebuilt bool) error {
	l := &legacy{e: d.entity(name), name: name, old: old}
	if err := l.read(ctx, tx); err != nil {
		return err
	}
	if l.e == nil {
		return l.giveUp(ctx, tx, rebuilt)
	}
	// What the server refused of the old build it may take from this one, and
	// what is on its way in the old spelling is compared again once answered.
	for _, q := range []string{`DELETE FROM _localfirst_refused WHERE entity = $1`, `UPDATE _localfirst_sent SET seq = -1 WHERE entity = $1`} {
		if _, err := tx.ExecContext(ctx, q, name); err != nil {
			return err
		}
	}
	if !rebuilt {
		return l.fill(ctx, tx)
	}
	return l.restore(ctx, tx)
}

type legacy struct {
	e       *replicated // nil when this build does not sync it
	name    string
	old     shape
	base    map[string]map[string]json.RawMessage
	carried map[string]map[string]any // the changed rows that are not deleted
	dirty   []string
}

func (l *legacy) read(ctx context.Context, tx *sql.Tx) (err error) {
	type stored struct{ id, row string }
	pair := func(rs *sql.Rows) (s stored, err error) { err = rs.Scan(&s.id, &s.row); return }
	bases, err := scan(ctx, tx, pair, `SELECT id, row FROM _localfirst_base WHERE entity = $1`, l.name)
	if err != nil {
		return err
	}
	carried, err := scan(ctx, tx, pair, `SELECT id, row FROM _localfirst_carried WHERE entity = $1`, l.name)
	if err != nil {
		return err
	}
	l.dirty, err = scan(ctx, tx, func(rs *sql.Rows) (id string, err error) { err = rs.Scan(&id); return },
		`SELECT id FROM _localfirst_dirty WHERE entity = $1 ORDER BY first, id`, l.name)
	l.base, l.carried = map[string]map[string]json.RawMessage{}, map[string]map[string]any{}
	for _, s := range bases {
		fields := map[string]json.RawMessage{}
		err = errors.Join(err, json.Unmarshal([]byte(s.row), &fields))
		l.base[s.id] = fields
	}
	for _, s := range carried {
		values, bad := decodeRow([]byte(s.row))
		err = errors.Join(err, bad)
		l.carried[s.id] = values
	}
	return err
}

// giveUp shows the changes of an entity this build does not sync, and leaves
// no row of it in the browser.
func (l *legacy) giveUp(ctx context.Context, tx *sql.Tx, rebuilt bool) error {
	for _, id := range l.dirty {
		if err := l.lose(ctx, tx, id, reasonNotSynced); err != nil {
			return err
		}
	}
	for _, table := range perRow {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE entity = $1`, l.name); err != nil {
			return err
		}
	}
	there, err := hasTable(ctx, tx, l.old.Table)
	if err != nil || rebuilt || !there {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM `+query.QuoteKeyword(l.old.Table))
	return err
}

func (l *legacy) lose(ctx context.Context, tx *sql.Tx, id string, why i18n.Phrase) error {
	o := op{Entity: l.name, ID: id}
	if values, there := l.carried[id]; there {
		o.Set = l.old.edits(values, l.base[id])
	} else {
		o.Delete = true
	}
	if o.Delete && l.base[id] == nil || !o.Delete && len(o.Set) == 0 {
		return nil // nothing the server does not know
	}
	return writeLost(ctx, tx, why, o)
}

// edits is the changed fields of a row read by column, told without the
// entity that knows their types.
func (s shape) edits(values map[string]any, base map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for column, v := range values {
		wire := s.Columns[column]
		if !slices.Contains(s.Edited, wire) || sameValue(base[wire], v) {
			continue
		}
		if raw, err := json.Marshal(v); err == nil {
			out[wire] = raw
		}
	}
	return out
}

func sameValue(field json.RawMessage, column any) bool {
	text := fmt.Sprint(column)
	switch string(field) {
	case "", "null":
		return column == nil
	case "true":
		return text == "1" || text == "true"
	case "false":
		return text == "0" || text == "false"
	}
	var was string
	if json.Unmarshal(field, &was) != nil {
		var a, b bytes.Buffer
		return text == string(field) || json.Compact(&a, field) == nil && json.Compact(&b, []byte(text)) == nil && bytes.Equal(a.Bytes(), b.Bytes())
	}
	a, errA := time.Parse(time.RFC3339, was)
	b, errB := time.Parse(time.RFC3339, text)
	return was == text || errA == nil && errB == nil && a.Equal(b)
}

// fill is for a table a versioned migration changed in place: it gives each
// confirmed row the fields the old build did not know.
func (l *legacy) fill(ctx context.Context, tx *sql.Tx) error {
	for id, base := range l.base {
		here, err := l.e.local(ctx, id)
		if err != nil {
			return err
		}
		fields := l.renamed(base)
		for name, v := range here {
			if _, known := fields[name]; !known {
				fields[name] = v
			}
		}
		if err := writeBase(ctx, tx, key{l.name, id}, baseRow{row: fields}); err != nil {
			return err
		}
	}
	return nil
}

// restore puts the rows in a table made anew: the confirmed ones, and then the
// changed ones in place of theirs, so two that traded a unique value both fit.
func (l *legacy) restore(ctx context.Context, tx *sql.Tx) error {
	changed := map[string]bool{}
	for _, id := range l.dirty {
		changed[id] = true
		if err := l.respell(ctx, tx, id); err != nil {
			return err
		}
	}
	for _, id := range sortedKeys(l.base) {
		if changed[id] {
			continue
		}
		stored, no := l.put(ctx, tx, l.renamed(l.base[id]))
		err := ctx.Err()
		switch k := (key{l.name, id}); {
		case err != nil:
			return err
		case no != nil:
			err = forgetRow(ctx, tx, k) // the server sends it again
		default:
			err = writeBase(ctx, tx, k, baseRow{row: stored})
		}
		if err != nil {
			return err
		}
	}
	for _, id := range l.dirty {
		if err := l.restoreChange(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

func (l *legacy) respell(ctx context.Context, tx *sql.Tx, id string) error {
	if l.base[id] != nil {
		l.base[id] = l.spelled(ctx, tx, l.base[id])
		if err := writeBase(ctx, tx, key{l.name, id}, baseRow{row: l.base[id]}); err != nil {
			return err
		}
	}
	sent, err := scan(ctx, tx, scanSent, sentRows+` WHERE entity = $1 AND id = $2`, l.name, id)
	if err != nil || len(sent) == 0 || sent[0].row == nil {
		return err
	}
	raw, err := json.Marshal(l.spelled(ctx, tx, sent[0].row))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE _localfirst_sent SET row = $1 WHERE n = $2`, string(raw), sent[0].op.N)
	return err
}

func (l *legacy) spelled(ctx context.Context, tx *sql.Tx, fields map[string]json.RawMessage) map[string]json.RawMessage {
	fields = l.renamed(fields)
	stored, no := l.put(ctx, tx, fields)
	if no != nil {
		return fields
	}
	var id string
	if json.Unmarshal(stored[l.e.keyWire()], &id) == nil {
		_ = l.e.ch.Copy().Delete(ctx, id)
	}
	return stored
}

func (l *legacy) restoreChange(ctx context.Context, tx *sql.Tx, id string) error {
	values, there := l.carried[id]
	if !there {
		return nil // deleted here
	}
	fields := map[string]json.RawMessage{}
	maps.Copy(fields, l.base[id])
	mine := map[string]any{}
	for _, f := range l.e.ent.GetFields() {
		if l.base[id] == nil && f.Default != nil {
			mine[f.Name] = f.Default
		}
	}
	for column, v := range values {
		if f, ok := l.field(column); ok {
			mine[f.Name] = v
		}
	}
	for name, v := range mine {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		fields[l.e.ch.WireKey(name)] = raw
	}
	if _, no := l.put(ctx, tx, fields); no == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	if err := l.lose(ctx, tx, id, reasonNewBuild); err != nil {
		return err
	}
	return forgetRow(ctx, tx, key{l.name, id})
}

func (l *legacy) put(ctx context.Context, tx *sql.Tx, fields map[string]json.RawMessage) (stored map[string]json.RawMessage, err error) {
	err = db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		raw, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		values, err := decodeRow(raw)
		if err != nil {
			return err
		}
		put, err := l.e.ch.Copy().Put(ctx, values)
		if err != nil {
			return err
		}
		stored, err = rawFields(put)
		return err
	})
	return stored, err
}

func (l *legacy) field(column string) (schema.Field, bool) {
	if to, ok := l.e.ent.Config.Renames[column]; ok {
		column = to
	}
	fields := l.e.ent.GetFields()
	i := slices.IndexFunc(fields, func(f schema.Field) bool { return f.Name == column })
	if i < 0 {
		return schema.Field{}, false
	}
	return fields[i], true
}

func (l *legacy) renamed(row map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for column, wire := range l.old.Columns {
		f, ok := l.field(column)
		if v, has := row[wire]; ok && has {
			out[l.e.ch.WireKey(f.Name)] = v
		}
	}
	return out
}
