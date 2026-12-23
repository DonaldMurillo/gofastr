package localfirst

import (
	"bytes"
	"cmp"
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
	// Blank is what the build puts in a field nobody fills in, by wire key.
	Blank map[string]json.RawMessage `json:"blank,omitempty"`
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
		s := shape{Table: e.ent.GetTable(), Key: e.ent.KeyColumns()[0], Soft: e.ent.Config.Scope.SoftDelete, Columns: map[string]string{}, Blank: map[string]json.RawMessage{}}
		what := fmt.Sprint(snap.TableDDL[s.Table], snap.Indices[s.Table])
		for _, f := range e.ent.GetFields() {
			wire := ch.WireKey(f.Name)
			s.Columns[f.Name] = wire
			if e.writable[wire] {
				s.Edited = append(s.Edited, wire)
			}
			if raw, err := json.Marshal(f.Default); err == nil && f.Default != nil {
				s.Blank[wire] = raw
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

// BeforeMigrate implements framework.SchemaPreparer.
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
		return dropChanged(ctx, tx, now)
	})
}

func dropChanged(ctx context.Context, tx *sql.Tx, now map[string]shape) error {
	was, rebuilding := map[string]shape{}, []string{}
	if err := errors.Join(readState(ctx, tx, "shapes", &was), readState(ctx, tx, "rebuilding", &rebuilding)); err != nil {
		return err
	}
	for _, name := range sortedKeys(was) {
		// A table a stopped worker left empty is as an unknown build made it.
		carried := slices.Contains(rebuilding, name)
		if now[name].Hash == was[name].Hash && !carried {
			continue
		}
		if err := drop(ctx, tx, name, was[name], carried); err != nil {
			return err
		}
		rebuilding = append(rebuilding, name)
	}
	return writeState(ctx, tx, "rebuilding", slices.Compact(slices.Sorted(slices.Values(rebuilding))))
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
		if err := d.takeOverRows(ctx, tx, name, old, now[name].Blank, rebuilt); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_carried`); err != nil {
		return err
	}
	return errors.Join(writeState(ctx, tx, "shapes", now), writeState(ctx, tx, "rebuilding", []string{}))
}

func (d *device) takeOverRows(ctx context.Context, tx *sql.Tx, name string, old shape, blank map[string]json.RawMessage, rebuilt bool) error {
	l := &legacy{e: d.entity(name), name: name, old: old, blank: blank}
	if err := l.read(ctx, tx); err != nil {
		return err
	}
	if l.e == nil {
		return l.giveUp(ctx, tx, rebuilt)
	}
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
	blank   map[string]json.RawMessage // shape.Blank of this build
	base    map[string]map[string]json.RawMessage
	carried map[string]map[string]any // the changed rows that are not deleted
	edits   map[string]map[string]json.RawMessage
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
	l.dirty, err = scan(ctx, tx, scanText,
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
	l.edits = map[string]map[string]json.RawMessage{}
	for id, values := range l.carried {
		was := l.base[id]
		if was == nil {
			was = l.old.Blank
		}
		l.edits[id] = l.old.edits(values, was)
	}
	return err
}

// giveUp shows the changes of an entity this build does not sync, and deletes its rows here.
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
	_, there := l.carried[id]
	o := op{Entity: l.name, ID: id, Delete: !there, Set: l.edits[id]}
	if known := l.base[id] != nil; o.Delete && !known || known && !o.Delete && len(o.Set) == 0 {
		return nil // nothing the server does not know
	}
	return writeLost(ctx, tx, why, o)
}

// edits is the changed fields of a row read by column.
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

// fill tells the rows of a table that a versioned migration changed as this build does.
func (l *legacy) fill(ctx context.Context, tx *sql.Tx) error {
	ids := map[string]bool{}
	for id := range l.base {
		ids[id] = true
	}
	for _, id := range l.dirty {
		ids[id] = true
	}
	for id := range ids {
		here, err := l.e.local(ctx, id)
		if err != nil {
			return err
		}
		if err := l.respell(ctx, tx, id, here); err != nil {
			return err
		}
	}
	return nil
}

// restore puts the confirmed rows in a table made anew, and then the changed ones over them.
func (l *legacy) restore(ctx context.Context, tx *sql.Tx) error {
	changed := map[string]bool{}
	for _, id := range l.dirty {
		changed[id] = true
		var blank map[string]json.RawMessage
		if l.base[id] == nil {
			blank = l.blank
		}
		if err := l.respell(ctx, tx, id, blank); err != nil {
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

// respell tells a confirmed or sent row as this build does. more has the fields new to it.
func (l *legacy) respell(ctx context.Context, tx *sql.Tx, id string, more map[string]json.RawMessage) error {
	if l.base[id] != nil {
		l.base[id] = l.spelled(ctx, tx, l.base[id], more)
		if err := writeBase(ctx, tx, key{l.name, id}, baseRow{row: l.base[id]}); err != nil {
			return err
		}
	}
	sent, err := scan(ctx, tx, scanSent, sentRows+` WHERE entity = $1 AND id = $2`, l.name, id)
	if err != nil || len(sent) == 0 || sent[0].row == nil {
		return err
	}
	raw, err := json.Marshal(l.spelled(ctx, tx, sent[0].row, more))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE _localfirst_sent SET row = $1 WHERE n = $2`, string(raw), sent[0].op.N)
	return err
}

func (l *legacy) spelled(ctx context.Context, tx *sql.Tx, row, more map[string]json.RawMessage) map[string]json.RawMessage {
	fields := l.renamed(row)
	for name, v := range more {
		if _, known := fields[name]; !known {
			fields[name] = v
		}
	}
	stored := fields
	_ = db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		if put, no := l.put(ctx, tx, fields); no == nil {
			stored = put
		}
		return errTriedOut
	})
	return stored
}

var errTriedOut = errors.New("only to see what the table makes of it")

func (l *legacy) restoreChange(ctx context.Context, tx *sql.Tx, id string) error {
	values, there := l.carried[id]
	if !there {
		return nil // deleted here
	}
	fields, homeless := map[string]json.RawMessage{}, maps.Clone(l.edits[id])
	maps.Copy(fields, l.base[id])
	if l.base[id] == nil {
		maps.Copy(fields, l.blank)
	}
	for column, v := range values {
		f, ok := l.field(column)
		if !ok {
			continue
		}
		wire := l.e.ch.WireKey(f.Name)
		if l.e.writable[wire] {
			delete(homeless, l.old.Columns[column])
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		fields[wire] = raw
	}
	_, no := l.put(ctx, tx, fields)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case no != nil:
		return errors.Join(l.lose(ctx, tx, id, reasonNewBuild), forgetRow(ctx, tx, key{l.name, id}))
	case len(homeless) > 0:
		return writeLost(ctx, tx, reasonNewBuild, op{Entity: l.name, ID: id, Set: homeless})
	}
	return nil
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

// field is where this build has a column of the old one.
func (l *legacy) field(column string) (schema.Field, bool) {
	fields, renames := l.e.ent.GetFields(), l.e.ent.Config.Renames
	i := -1
	for range len(renames) + 1 { // hints can go round in a circle
		to, renamed := renames[column]
		column = cmp.Or(to, column)
		i = slices.IndexFunc(fields, func(f schema.Field) bool { return f.Name == column })
		if i >= 0 || !renamed {
			break
		}
	}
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
