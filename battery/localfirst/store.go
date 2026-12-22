package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func (d *device) store(ctx context.Context, out *outgoing, in syncResponse) error {
	return d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if s, err := readSession(ctx, tx); err != nil {
			return err
		} else if s.Copy != out.copy {
			return errGreet
		}
		// A row comes without its tenant or a hidden owner, which are the caller's.
		ctx = handler.SetUser(tenant.SetTenantID(ctx, in.Tenant), in.User)
		if err := d.settle(ctx, tx, out, in.Refused); err != nil {
			return err
		}
		if err := d.storeRows(ctx, tx, in.Buckets); err != nil {
			return err
		}
		return d.save(ctx, tx, func(s *session) { s.answered(in, in.More || out.more) })
	})
}

func (d *device) storeRows(ctx context.Context, tx *sql.Tx, buckets map[string][]bucket) error {
	for _, e := range d.entities {
		if len(buckets[e.name]) == 0 {
			continue
		}
		if err := d.storeEntity(ctx, tx, e, buckets[e.name]); err != nil {
			return fmt.Errorf("localfirst: store %s: %w", e.name, err)
		}
	}
	return nil
}

// settle records what became of each change sent.
func (d *device) settle(ctx context.Context, tx *sql.Tx, out *outgoing, refused []refusal) error {
	no := map[key]refusal{}
	for _, r := range refused {
		no[key{r.Entity, r.ID}] = r
	}
	for _, k := range out.same {
		if err := clearDirty(ctx, tx, k, out.seq); err != nil {
			return err
		}
	}
	for k, sent := range out.sent {
		r, isRefused := no[k]
		var err error
		switch {
		case isRefused && r.Status >= http.StatusInternalServerError:
			continue
		case isRefused:
			err = writeRefusal(ctx, tx, k, out.seq, false, r, sent.op)
		case sent.row == nil:
			//gofastr:allow(GOFASTR1502) the database is this process's own SQLite, so a statement costs no round trip
			_, err = tx.ExecContext(ctx, `DELETE FROM _localfirst_base WHERE entity = $1 AND id = $2`, k.entity, k.id)
		default:
			err = writeBase(ctx, tx, k, baseRow{row: sent.row})
		}
		if err == nil && !isRefused {
			err = clearDirty(ctx, tx, k, out.seq)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func clearDirty(ctx context.Context, tx *sql.Tx, k key, seq int64) error {
	for _, q := range []string{
		`DELETE FROM _localfirst_dirty WHERE entity = $1 AND id = $2 AND last <= $3`,
		`DELETE FROM _localfirst_refused WHERE entity = $1 AND id = $2 AND seq <= $3`,
	} {
		if _, err := tx.ExecContext(ctx, q, k.entity, k.id, seq); err != nil {
			return err
		}
	}
	return nil
}

func writeRefusal(ctx context.Context, tx *sql.Tx, k key, seq int64, gone bool, r refusal, o op) error {
	no, err := json.Marshal(r)
	if err != nil {
		return err
	}
	lost, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO _localfirst_refused (entity, id, seq, gone, refusal, op) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (entity, id) DO UPDATE SET seq = excluded.seq, gone = excluded.gone, refusal = excluded.refusal, op = excluded.op`,
		k.entity, k.id, seq, gone, string(no), string(lost))
	return err
}

func (d *device) storeEntity(ctx context.Context, tx *sql.Tx, e *replicated, buckets []bucket) error {
	have, err := readHoldings(ctx, tx, e.name)
	if err != nil {
		return err
	}
	var incoming []*arrival
	for _, b := range buckets {
		if b.Bits < 0 || b.Bits > maxBits || b.N < 0 || b.N >= 1<<b.Bits {
			return fmt.Errorf("the server named bucket %d of %d bits", b.N, b.Bits)
		}
		came, err := e.arrivals(ctx, tx, have, b.Rows)
		if err != nil {
			return err
		}
		incoming = append(incoming, came...)
		if err := d.dropGone(ctx, tx, e, have.bucket(b), b.Rows); err != nil {
			return err
		}
	}
	return d.admit(ctx, tx, e, incoming)
}

// holdings is what this copy has of one entity as an answer arrives.
type holdings struct {
	rows     []row
	versions map[string]string
	dirty    map[string]bool
	split    map[int][][]row // rows by how many bits they are split over
}

func readHoldings(ctx context.Context, tx *sql.Tx, entity string) (*holdings, error) {
	rows, err := baseVersions(ctx, tx, entity)
	if err != nil {
		return nil, err
	}
	touched, err := scan(ctx, tx, func(rs *sql.Rows) (id string, err error) { err = rs.Scan(&id); return },
		`SELECT id FROM _localfirst_dirty WHERE entity = $1`, entity)
	if err != nil {
		return nil, err
	}
	h := &holdings{rows: rows, versions: map[string]string{}, dirty: map[string]bool{}, split: map[int][][]row{}}
	for _, r := range rows {
		h.versions[r.ID] = r.Version
	}
	for _, id := range touched {
		h.dirty[id] = true
	}
	return h, nil
}

func (h *holdings) bucket(b bucket) []row {
	if h.split[b.Bits] == nil {
		h.split[b.Bits] = split(h.rows, b.Bits)
	}
	return h.split[b.Bits][b.N]
}

// arrivals is the rows that differ from what this copy has.
func (e *replicated) arrivals(ctx context.Context, tx *sql.Tx, have *holdings, rows []row) ([]*arrival, error) {
	var out []*arrival
	for _, r := range rows {
		if v, ok := have.versions[r.ID]; ok && v == r.Version {
			continue
		}
		a, err := e.meet(ctx, tx, r, have.dirty[r.ID])
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// dropGone drops the rows of mine that the server no longer has in theirs.
func (d *device) dropGone(ctx context.Context, tx *sql.Tx, e *replicated, mine, theirs []row) error {
	still := map[string]bool{}
	for _, r := range theirs {
		still[r.ID] = true
	}
	for _, r := range mine {
		if still[r.ID] {
			continue
		}
		if err := d.drop(ctx, tx, e, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// arrival is a row from the server and, when the person changed it here, what
// this copy had in its place.
type arrival struct {
	row
	values map[string]any
	dirty  bool
	base   *baseRow
	here   map[string]json.RawMessage // nil when they deleted it
}

func (e *replicated) meet(ctx context.Context, tx *sql.Tx, r row, dirty bool) (*arrival, error) {
	a := &arrival{row: r, dirty: dirty}
	var err error
	if a.values, err = decodeRow(r.Row); err != nil || !dirty {
		return a, err
	}
	if a.base, err = readBase(ctx, tx, key{e.name, r.ID}); err != nil {
		return nil, err
	}
	a.here, err = e.local(ctx, r.ID)
	return a, err
}

// admit stores rows in whatever order their unique columns allow, first all in
// one savepoint, which is far faster than one for each.
func (d *device) admit(ctx context.Context, tx *sql.Tx, e *replicated, rows []*arrival) error {
	if e.putAll(ctx, tx, rows) == nil {
		return nil
	}
	left, _, err := e.putEach(ctx, tx, rows)
	if err != nil || len(left) == 0 {
		return err
	}
	for _, a := range left {
		if err := e.ch.Copy().Delete(ctx, a.ID); err != nil {
			return err
		}
	}
	var why error
	for before := len(left) + 1; len(left) > 0 && len(left) < before; {
		before = len(left)
		if left, why, err = e.putEach(ctx, tx, left); err != nil {
			return err
		}
	}
	for _, a := range left {
		d.app.Logger().Warn("localfirst: a row from the server does not fit beside this browser's unsent ones", "entity", e.name, "id", a.ID, "err", why)
		if err := d.setAside(ctx, tx, e, a); err != nil {
			return err
		}
	}
	return nil
}

func (e *replicated) putAll(ctx context.Context, tx *sql.Tx, rows []*arrival) error {
	return db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		for _, a := range rows {
			if err := e.put(ctx, tx, a); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *replicated) putEach(ctx context.Context, tx *sql.Tx, rows []*arrival) (left []*arrival, why, err error) {
	for _, a := range rows {
		if fail := db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error { return e.put(ctx, tx, a) }); fail != nil {
			left, why = append(left, a), fail
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
	return left, why, nil
}

// setAside forgets a row that could not be stored, so the next sync asks again.
func (d *device) setAside(ctx context.Context, tx *sql.Tx, e *replicated, a *arrival) error {
	k := key{e.name, a.ID}
	if err := forgetRow(ctx, tx, k); err != nil || a.here == nil || !a.dirty {
		return err
	}
	return keepLost(ctx, tx, k, e.edits(a.here, a.base))
}

func (e *replicated) put(ctx context.Context, tx *sql.Tx, a *arrival) error {
	put, err := e.ch.Copy().Put(ctx, a.values)
	if err != nil {
		return err
	}
	stored, err := rawFields(put)
	if err != nil {
		return err
	}
	if err := writeBase(ctx, tx, key{e.name, a.ID}, baseRow{version: a.Version, row: stored}); err != nil || !a.dirty {
		return err
	}
	if a.here == nil {
		return e.ch.Copy().Delete(ctx, a.ID)
	}
	merged := maps.Clone(stored)
	maps.Copy(merged, e.edits(a.here, a.base))
	return e.putFields(ctx, merged)
}

func (e *replicated) putFields(ctx context.Context, fields map[string]json.RawMessage) error {
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	values, err := decodeRow(raw)
	if err != nil {
		return err
	}
	_, err = e.ch.Copy().Put(ctx, values)
	return err
}

func decodeRow(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	return out, dec.Decode(&out)
}

func (d *device) drop(ctx context.Context, tx *sql.Tx, e *replicated, id string) error {
	k := key{e.name, id}
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return err
	}
	here, err := e.local(ctx, id)
	if err != nil {
		return err
	}
	if err := e.ch.Copy().Delete(ctx, id); err != nil {
		return err
	}
	if err := forgetRow(ctx, tx, k); err != nil || here == nil {
		return err
	}
	return keepLost(ctx, tx, k, e.edits(here, base))
}

func forgetRow(ctx context.Context, tx *sql.Tx, k key) error {
	for _, table := range []string{"_localfirst_base", "_localfirst_dirty", "_localfirst_refused"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE entity = $1 AND id = $2`, k.entity, k.id); err != nil {
			return err
		}
	}
	return nil
}

func keepLost(ctx context.Context, tx *sql.Tx, k key, lost map[string]json.RawMessage) error {
	if len(lost) == 0 {
		return nil
	}
	return writeRefusal(ctx, tx, k, 0, true, refusal{Entity: k.entity, ID: k.id, Status: http.StatusNotFound, Text: reasonGone.Text(ctx)},
		op{Entity: k.entity, ID: k.id, Set: lost})
}
