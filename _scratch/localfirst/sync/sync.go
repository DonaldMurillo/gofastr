// Package sync copies an entity between a server and a browser replica.
//
// The browser marks a row dirty in the transaction that writes it, and sends
// the fields that differ from the last copy the server confirmed. The server
// writes them through the entity's own CRUD handler as the signed-in user, so
// scopes, validation and hooks are the ones a REST call meets, then answers
// with the caller's rows that changed since the caller's cursor.
package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

const Path = "/local/sync"

type Op struct {
	ID     string         `json:"id"`
	Set    map[string]any `json:"set,omitempty"`
	Delete bool           `json:"delete,omitempty"`
}
type Request struct {
	Since int64 `json:"since"`
	Ops   []Op  `json:"ops"`
}
type Change struct {
	ID  string         `json:"id"`
	Row map[string]any `json:"row"` // nil: gone, or not the caller's to see
}
type Response struct {
	Cursor   int64             `json:"cursor"`
	Changes  []Change          `json:"changes"`
	Rejected map[string]string `json:"rejected,omitempty"`
}

func onWrite(app *framework.App, entity string, fn func(ctx context.Context, tx *sql.Tx, id string) error) {
	h := app.HookRegistry(entity)
	for _, k := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate, hook.AfterDelete} {
		h.RegisterHook(k, func(ctx context.Context, data any) error {
			tx, ok := db.TxFromContext(ctx)
			if !ok {
				return fmt.Errorf("sync: write outside a transaction")
			}
			id, _ := data.(string)
			if m, ok := data.(map[string]any); ok {
				id = fmt.Sprint(m["id"])
			}
			return fn(ctx, tx, id)
		})
	}
}

// Serve logs every write to entity and mounts the sync route. The log's
// order is commit order because SQLite has one writer; Postgres needs more.
func Serve(app *framework.App, d *sql.DB, entity string) {
	must(d.Exec(`CREATE TABLE IF NOT EXISTS _sync_log(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL)`))
	onWrite(app, entity, func(ctx context.Context, tx *sql.Tx, id string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO _sync_log(id) VALUES (?)`, id)
		return err
	})
	ch := app.MustCrudHandler(entity)
	app.Router().Post(Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		res, err := answer(r.Context(), d, ch, req)
		if err != nil {
			http.Error(w, "sync failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	}))
}

func answer(ctx context.Context, d *sql.DB, ch *crud.CrudHandler, req Request) (Response, error) {
	res := Response{Rejected: map[string]string{}}
	for _, op := range req.Ops {
		if err := apply(ctx, ch, op); err != nil {
			res.Rejected[op.ID] = err.Error()
		}
	}
	ids, cursor, err := changedSince(ctx, d, req.Since)
	if err != nil {
		return res, err
	}
	res.Cursor = cursor
	for id := range res.Rejected {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		row, err := ch.GetOne(ctx, id, nil)
		if err != nil && !crud.IsNotFound(err) {
			return res, err // a failed read is not a deleted row
		}
		res.Changes = append(res.Changes, Change{id, row})
	}
	return res, nil
}

func changedSince(ctx context.Context, d *sql.DB, since int64) (ids []string, cursor int64, err error) {
	cursor = since
	rows, err := d.QueryContext(ctx, `SELECT id, MAX(seq) FROM _sync_log WHERE seq > ? GROUP BY id ORDER BY 2`, since)
	if err != nil {
		return nil, since, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &cursor); err != nil {
			return nil, since, err
		}
		ids = append(ids, id)
	}
	return ids, cursor, rows.Err()
}

func apply(ctx context.Context, ch *crud.CrudHandler, op Op) error {
	_, err := ch.GetOne(ctx, op.ID, nil)
	if err != nil && !crud.IsNotFound(err) {
		return err
	}
	exists := err == nil
	switch {
	case op.Delete && !exists:
		return nil
	case op.Delete:
		return ch.DeleteOne(ctx, op.ID)
	case exists:
		_, err = ch.UpdateOne(ctx, op.ID, op.Set)
		return err
	}
	op.Set["id"] = op.ID
	_, err = ch.UpsertOne(ctx, op.Set) // refuses another owner's row and a deleted one
	return err
}

// Replica is the browser's side.
type Replica struct {
	DB     *sql.DB
	Table  string
	Fields []string // the fields a user writes
	URL    string
	Client *http.Client
}

func Follow(app *framework.App, d *sql.DB, entity string, fields []string, url string) *Replica {
	must(d.Exec(`CREATE TABLE IF NOT EXISTS _sync_dirty(id TEXT PRIMARY KEY, n INTEGER NOT NULL)`))
	must(d.Exec(`CREATE TABLE IF NOT EXISTS _sync_base(id TEXT PRIMARY KEY, row TEXT NOT NULL)`))
	must(d.Exec(`CREATE TABLE IF NOT EXISTS _sync_cursor(one INTEGER PRIMARY KEY CHECK (one=1), seq INTEGER NOT NULL)`))
	must(d.Exec(`INSERT OR IGNORE INTO _sync_cursor VALUES (1, 0)`))
	onWrite(app, entity, func(ctx context.Context, tx *sql.Tx, id string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO _sync_dirty VALUES (?,1) ON CONFLICT(id) DO UPDATE SET n=n+1`, id)
		return err
	})
	return &Replica{DB: d, Table: entity, Fields: fields, URL: url + Path, Client: http.DefaultClient}
}

// local is the row's fields, or nil when the row is gone. A failed read is an
// error, never a missing row: a missing dirty row is sent as a delete.
func (r *Replica) local(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (map[string]any, error) {
	vals, ptrs := make([]sql.NullString, len(r.Fields)), make([]any, len(r.Fields))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	err := q.QueryRowContext(ctx, `SELECT `+strings.Join(r.Fields, ",")+` FROM `+r.Table+` WHERE id=? AND deleted_at IS NULL`, id).Scan(ptrs...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	for i, f := range r.Fields {
		if vals[i].Valid {
			m[f] = vals[i].String
		} else {
			m[f] = nil
		}
	}
	return m, nil
}

// Sync sends what is dirty and applies what came back. It reports what it did.
func (r *Replica) Sync(ctx context.Context) (sent, got int, rejected map[string]string, err error) {
	var req Request
	if err = r.DB.QueryRowContext(ctx, `SELECT seq FROM _sync_cursor`).Scan(&req.Since); err != nil {
		return
	}
	dirty, err := r.dirty(ctx)
	if err != nil {
		return
	}
	if req.Ops, err = r.ops(ctx, dirty); err != nil {
		return
	}
	out, err := r.post(ctx, req)
	if err != nil {
		return
	}
	return len(req.Ops), len(out.Changes), out.Rejected, r.settle(ctx, dirty, out)
}

type dirtyRow struct {
	id, base string
	n        int64 // writes seen so far
}

func (r *Replica) dirty(ctx context.Context) ([]dirtyRow, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT d.id, d.n, COALESCE(b.row,'') FROM _sync_dirty d LEFT JOIN _sync_base b USING(id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dirtyRow
	for rows.Next() {
		var d dirtyRow
		if err := rows.Scan(&d.id, &d.n, &d.base); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ops is, for each dirty row, a delete or the fields that differ from the last
// copy the server confirmed. A row changed back to that copy sends nothing.
func (r *Replica) ops(ctx context.Context, dirty []dirtyRow) ([]Op, error) {
	var out []Op
	for _, d := range dirty {
		cur, err := r.local(ctx, r.DB, d.id)
		if err != nil {
			return nil, err
		}
		if cur == nil {
			out = append(out, Op{ID: d.id, Delete: true})
			continue
		}
		was, err := decode(d.base)
		if err != nil {
			return nil, err
		}
		maps.DeleteFunc(cur, func(f string, v any) bool { return was != nil && reflect.DeepEqual(v, was[f]) })
		if len(cur) > 0 {
			out = append(out, Op{ID: d.id, Set: cur})
		}
	}
	return out, nil
}

// decode reads a stored copy; "" is a row the server has not confirmed.
func decode(row string) (m map[string]any, err error) {
	if row != "" {
		err = json.Unmarshal([]byte(row), &m)
	}
	return m, err
}

func (r *Replica) post(ctx context.Context, req Request) (out Response, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	hr.Header.Set("Content-Type", "application/json")
	res, err := r.Client.Do(hr)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return out, fmt.Errorf("sync: %s", res.Status)
	}
	return out, json.NewDecoder(res.Body).Decode(&out)
}

// settle applies one answer in one transaction.
func (r *Replica) settle(ctx context.Context, sent []dirtyRow, out Response) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range sent {
		// A row edited again while the request was out stays dirty.
		if _, err := tx.ExecContext(ctx, `DELETE FROM _sync_dirty WHERE id=? AND n=?`, d.id, d.n); err != nil {
			return err
		}
	}
	for _, c := range out.Changes {
		if err := r.take(ctx, tx, c); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE _sync_cursor SET seq=?`, out.Cursor); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Replica) take(ctx context.Context, tx *sql.Tx, c Change) error {
	if c.Row == nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+r.Table+` WHERE id=?`, c.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM _sync_base WHERE id=?`, c.ID)
		return err
	}
	mine, gone, err := r.editedSince(ctx, tx, c.ID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(c.Row)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO _sync_base VALUES (?,?) ON CONFLICT(id) DO UPDATE SET row=excluded.row`, c.ID, raw); err != nil {
		return err
	}
	if gone {
		return nil // the delete goes out next time
	}
	cols, vals := []string{"id", "user_id", "created_at", "updated_at"}, []any{c.ID, c.Row["userId"], c.Row["createdAt"], c.Row["updatedAt"]}
	for _, f := range r.Fields {
		v, edited := mine[f]
		if !edited {
			v = c.Row[f]
		}
		cols, vals = append(cols, f), append(vals, v)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO `+r.Table+`(`+strings.Join(cols, ",")+`) VALUES (`+marks+`)`, vals...)
	return err
}

// editedSince is what was written here while the request was out: the fields
// that go out next time, or gone when the row was deleted.
func (r *Replica) editedSince(ctx context.Context, tx *sql.Tx, id string) (mine map[string]any, gone bool, err error) {
	var base string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(b.row,'') FROM _sync_dirty d LEFT JOIN _sync_base b USING(id) WHERE d.id=?`, id).Scan(&base)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	was, err := decode(base)
	if err != nil {
		return nil, false, err
	}
	mine, err = r.local(ctx, tx, id)
	if err != nil {
		return nil, false, err
	}
	gone = mine == nil
	maps.DeleteFunc(mine, func(f string, v any) bool { return was != nil && reflect.DeepEqual(v, was[f]) })
	return mine, gone, nil
}

func must(_ sql.Result, err error) {
	if err != nil {
		panic(err)
	}
}
