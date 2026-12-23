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
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// store does with an answer what it says. more asks for another request.
func (d *device) store(ctx context.Context, out *outgoing, in syncResponse, p *pass) (more bool, err error) {
	err = d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if s, err := readSession(ctx, tx); err != nil {
			return err
		} else if s.Copy != out.req.Copy {
			return errGreet
		}
		// A row comes without its tenant or a hidden owner, which are the caller's.
		ctx = handler.SetUser(tenant.SetTenantID(ctx, in.Tenant), in.User)
		changed, err := d.settle(ctx, tx, out, in.Refused, p)
		if err != nil {
			return err
		}
		if err := d.storeRows(ctx, tx, in.Buckets, p); err != nil {
			return err
		}
		if more, err = p.heard(ctx, tx, out, in); err != nil {
			return err
		}
		more = more || out.more || changed
		return d.save(ctx, tx, func(s *session) { s.answered(in, !more && p.missing() == nil) })
	})
	return more, err
}

func (d *device) storeRows(ctx context.Context, tx *sql.Tx, buckets map[string][]bucket, p *pass) error {
	for _, e := range d.entities {
		if len(buckets[e.name]) == 0 {
			continue
		}
		if err := d.storeEntity(ctx, tx, e, buckets[e.name], p); err != nil {
			return fmt.Errorf("localfirst: store %s: %w", e.name, err)
		}
	}
	return nil
}

// settle records what became of each change sent. changed says a row changed again since.
func (d *device) settle(ctx context.Context, tx *sql.Tx, out *outgoing, refused []refusal, p *pass) (changed bool, err error) {
	sent := out.sent
	no, unborn := refusals(sent, refused)
	if len(sent) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_sent WHERE n <= $1`, sent[len(sent)-1].op.N); err != nil {
			return false, err
		}
	}
	others := len(no) < len(sent) || out.more
	for _, s := range sent {
		later, err := changedSince(ctx, tx, s.key, s.seq)
		if err != nil {
			return false, err
		}
		if r, isRefused := no[s.key]; !isRefused {
			err = d.accept(ctx, tx, s, later)
			later = later || s.part
		} else if !p.putOff(s.key, others) {
			err = d.refused(ctx, tx, s, r, p, unborn)
		}
		if err != nil {
			return false, err
		}
		changed = changed || later
	}
	return changed, nil
}

// refusals is what the server refused, by row. unborn is the new rows among it.
func refusals(sent []sentOp, refused []refusal) (no map[key]refusal, unborn map[key]bool) {
	no, unborn = map[key]refusal{}, map[key]bool{}
	for _, r := range refused {
		no[key{r.Entity, r.ID}] = r
	}
	for _, s := range sent {
		_, isRefused := no[s.key]
		unborn[s.key] = isRefused && s.op.New
	}
	return no, unborn
}

// refused takes note of the server's no to s, unless it is only for want of a row in unborn.
func (d *device) refused(ctx context.Context, tx *sql.Tx, s sentOp, r refusal, p *pass, unborn map[key]bool) error {
	switch {
	case r.Status >= http.StatusInternalServerError:
		p.turns[s.key] = nextSync
		return writeFailure(ctx, tx, s, r)
	case d.lacksParent(s, unborn):
		return nil
	}
	return writeRefusal(ctx, tx, s, r)
}

// lacksParent reports whether s was refused because it points at one of unborn.
func (d *device) lacksParent(s sentOp, unborn map[key]bool) bool {
	e := d.entity(s.entity)
	for link := range e.links {
		if p, ok := e.pointsAt(link, s.op.Set); ok && unborn[p] {
			return true
		}
	}
	return false
}

func changedSince(ctx context.Context, tx *sql.Tx, k key, seq int64) (later bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _localfirst_dirty WHERE entity = $1 AND id = $2 AND last > $3)`, k.entity, k.id, seq).Scan(&later)
	return later, err
}

// accept takes note that the server saved s. later says that the row changed here since.
func (d *device) accept(ctx context.Context, tx *sql.Tx, s sentOp, later bool) (err error) {
	switch {
	case s.row != nil:
		err = writeBase(ctx, tx, s.key, baseRow{row: s.row})
	case !later:
		if err := d.entity(s.entity).ch.Copy().Delete(ctx, s.id); err != nil {
			return err
		}
		return forgetRow(ctx, tx, s.key)
	default:
		_, err = tx.ExecContext(ctx, `DELETE FROM _localfirst_base WHERE entity = $1 AND id = $2`, s.entity, s.id)
	}
	if err != nil {
		return err
	}
	if err := dropMoves(ctx, tx, s.key, s.move); err != nil {
		return err
	}
	if s.part {
		return nil // what was left out is still to be sent
	}
	return clearDirty(ctx, tx, s.key, s.seq)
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

func writeRefusal(ctx context.Context, tx *sql.Tx, s sentOp, r refusal) error {
	return writeNo(ctx, tx, s, r, 0)
}

// writeFailure counts another time the server failed on s.
func writeFailure(ctx context.Context, tx *sql.Tx, s sentOp, r refusal) error {
	return writeNo(ctx, tx, s, r, 1)
}

func writeNo(ctx context.Context, tx *sql.Tx, s sentOp, r refusal, tries int) error {
	no, lost, err := asText(r, s.op)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO _localfirst_refused (entity, id, seq, tries, refusal, op) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (entity, id) DO UPDATE SET seq = excluded.seq, tries = excluded.tries * (tries + 1), refusal = excluded.refusal, op = excluded.op`,
		s.entity, s.id, s.seq, tries, no, lost)
	return err
}

func asText(r refusal, o op) (no, lost string, err error) {
	a, errA := json.Marshal(r)
	b, errB := json.Marshal(o)
	return string(a), string(b), errors.Join(errA, errB)
}

func (d *device) storeEntity(ctx context.Context, tx *sql.Tx, e *replicated, buckets []bucket, p *pass) error {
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
	aside, unfit, err := d.admit(ctx, tx, e, incoming)
	p.unfit, p.aside = cmp.Or(p.unfit, unfit), p.aside || aside
	if aside && len(have.dirty) == 0 {
		p.stuck = fmt.Errorf("localfirst: a row of %s from the server has a unique value that another row here holds", e.name)
	}
	return err
}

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
	touched, err := scan(ctx, tx, scanText,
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

// arrival is a row from the server and, when the person changed it, what was here.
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

// admit stores rows in whatever order their unique columns allow. aside says that one did
// not fit beside the others and is not here, unfit why some other could not be stored.
func (d *device) admit(ctx context.Context, tx *sql.Tx, e *replicated, rows []*arrival) (aside bool, unfit, err error) {
	if e.putAll(ctx, tx, rows) == nil {
		return false, nil, nil
	}
	taken, unfit, err := e.putEach(ctx, tx, rows)
	if err != nil || len(taken) == 0 {
		return false, unfit, err
	}
	for _, a := range taken {
		if err := e.ch.Copy().Delete(ctx, a.ID); err != nil {
			return false, nil, err
		}
	}
	for before := len(taken) + 1; len(taken) > 0 && len(taken) < before; {
		before = len(taken)
		var no error
		if taken, no, err = e.putEach(ctx, tx, taken); err != nil {
			return false, nil, err
		}
		unfit = cmp.Or(unfit, no)
	}
	for _, a := range taken {
		d.app.Logger().Warn("localfirst: a row from the server does not fit beside those in this browser", "entity", e.name, "id", a.ID)
		if err := setAside(ctx, tx, e, a); err != nil {
			return false, nil, err
		}
	}
	return len(taken) > 0, unfit, nil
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

func (e *replicated) putEach(ctx context.Context, tx *sql.Tx, rows []*arrival) (taken []*arrival, unfit, err error) {
	for _, a := range rows {
		no := db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error { return e.put(ctx, tx, a) })
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if e.isTaken(ctx, no) {
			taken = append(taken, a)
		} else if no != nil {
			unfit = fmt.Errorf("localfirst: a row of %s from the server does not fit this build: %w", e.name, no)
		}
	}
	return taken, unfit, nil
}

// isTaken reports a unique value another row holds, for a write with foreign keys off.
func (e *replicated) isTaken(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	status, _, _ := e.ch.Refusal(ctx, err, nil)
	return status == http.StatusConflict
}

func setAside(ctx context.Context, tx *sql.Tx, e *replicated, a *arrival) error {
	k := key{e.name, a.ID}
	if err := forgetRow(ctx, tx, k); err != nil || a.here == nil || !a.dirty {
		return err
	}
	return keepLost(ctx, tx, k, reasonTaken, e.edits(a.here, a.base))
}

func (e *replicated) put(ctx context.Context, tx *sql.Tx, a *arrival) error {
	k := key{e.name, a.ID}
	if a.dirty && a.here == nil {
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(a.Row, &fields); err != nil {
			return err
		}
		return writeBase(ctx, tx, k, baseRow{version: a.Version, row: fields})
	}
	fields, err := e.ch.Copy().Put(ctx, a.values)
	if err != nil {
		return err
	}
	raw, err := rawFields(fields)
	if err != nil {
		return err
	}
	if err := writeBase(ctx, tx, k, baseRow{version: a.Version, row: raw}); err != nil || !a.dirty {
		return err
	}
	merged := maps.Clone(raw)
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
	if here == nil {
		return dropDeleted(ctx, tx, k, base)
	}
	if err := e.ch.Copy().Delete(ctx, id); err != nil {
		return err
	}
	if err := forgetRow(ctx, tx, k); err != nil {
		return err
	}
	return keepLost(ctx, tx, k, reasonGone, e.edits(here, base))
}

// dropDeleted is drop of a row the person deleted. A delete the server has not
// answered is still to be sent, and one it refused stays shown.
func dropDeleted(ctx context.Context, tx *sql.Tx, k key, base *baseRow) error {
	var unsent bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 `+waiting+`r.tries = 0) AND d.entity = $1 AND d.id = $2)`, k.entity, k.id).Scan(&unsent)
	if err != nil || unsent {
		return err
	}
	refused, err := scan(ctx, tx, scanRefused, `SELECT d.last, 0, 0, r.refusal, r.op `+refusedRows+` AND r.entity = $1 AND r.id = $2`, k.entity, k.id)
	if err != nil {
		return err
	}
	for _, c := range refused {
		c.op.Set = base.row // for its title
		if err := insertLost(ctx, tx, c.refusal, c.op); err != nil {
			return err
		}
	}
	return forgetRow(ctx, tx, k)
}

func forgetRow(ctx context.Context, tx *sql.Tx, k key) error {
	for _, table := range perRow {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE entity = $1 AND id = $2`, k.entity, k.id); err != nil {
			return err
		}
	}
	return nil
}

func keepLost(ctx context.Context, tx *sql.Tx, k key, why i18n.Phrase, edits map[string]json.RawMessage) error {
	if len(edits) == 0 {
		return nil
	}
	return writeLost(ctx, tx, why, op{Entity: k.entity, ID: k.id, Set: edits})
}

func writeLost(ctx context.Context, tx *sql.Tx, why i18n.Phrase, o op) error {
	return insertLost(ctx, tx, refusal{Entity: o.Entity, ID: o.ID, Text: why.Text(ctx)}, o)
}

func insertLost(ctx context.Context, tx *sql.Tx, r refusal, o op) error {
	no, lost, err := asText(r, o)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO _localfirst_lost (entity, id, refusal, op) VALUES ($1, $2, $3, $4)`, o.Entity, o.ID, no, lost)
	return err
}
