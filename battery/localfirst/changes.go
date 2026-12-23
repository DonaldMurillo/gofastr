package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type key struct{ entity, id string }

type baseRow struct {
	version string
	row     map[string]json.RawMessage
}

// sentOp is a change on its way: seq is its last local change, move its last move, and
// row the whole row, nil when deleted. part says links or moves are left out for now.
type sentOp struct {
	key
	op   op
	seq  int64
	move int64
	row  map[string]json.RawMessage
	part bool
}

type outgoing struct {
	req   syncRequest
	sent  []sentOp
	more  bool // the next request has changes, or the question, left out of this one
	size  int  // of req.Ops as JSON
	steps int  // the writes req.Ops ask for
}

// placement is where a change stands for the request being filled.
type placement int

const (
	settled  placement = iota // there is nothing to send
	included                  // it is in the request
	heldBack                  // it needs a row the server does not have yet
	noRoom
	goesLast // it is a delete
	placing  // the changes it needs are being looked for
	inCycle  // one it needs is needed by it, or by one that needs it
)

type batch struct {
	d       *device
	tx      *sql.Tx
	out     *outgoing
	seq     int64
	changed map[key]bool
	placed  map[key]placement
	gone    map[key]sentOp // the deletes
}

// collect fills a request with the unanswered changes, as they were, and then new ones.
func (d *device) collect(ctx context.Context, p *pass) (out *outgoing, err error) {
	out = &outgoing{}
	err = d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		s, err := readSession(ctx, tx)
		if err != nil {
			return err
		}
		if s.User == nil {
			return errGreet
		}
		// A confirmed row put back has no tenant or hidden owner of its own.
		ctx = handler.SetUser(tenant.SetTenantID(ctx, s.Tenant), s.User)
		out.req.User, out.req.Tenant, out.req.Copy, out.req.From = s.User.ID, s.Tenant, s.Copy, p.from
		if out.req.Have, err = d.held(ctx, tx, s.Bits); err != nil {
			return err
		}
		b := &batch{d: d, tx: tx, out: out, changed: map[key]bool{}, placed: map[key]placement{}, gone: map[key]sentOp{}}
		if err := b.addUnanswered(ctx); err != nil {
			return err
		}
		if err := b.addChanges(ctx, p); err != nil {
			return err
		}
		have, err := json.Marshal(out.req.Have)
		if out.size > 0 && out.size+len(have) > maxOpBytes {
			out.req.Have, out.more = map[string]held{}, true
		}
		return err
	})
	return out, err
}

func (d *device) held(ctx context.Context, tx *sql.Tx, bits map[string]int) (map[string]held, error) {
	out := map[string]held{}
	for _, e := range d.entities {
		rows, err := baseVersions(ctx, tx, e.name)
		if err != nil {
			return nil, err
		}
		n := min(max(bits[e.name], 0), maxBits)
		out[e.name] = held{Bits: n, Digests: digests(rows, n)}
	}
	return out, nil
}

func (b *batch) addUnanswered(ctx context.Context) error {
	sent, err := scan(ctx, b.tx, scanSent, sentRows+` ORDER BY n`)
	if err != nil {
		return err
	}
	for _, s := range sent {
		raw, err := json.Marshal(s.op)
		if err != nil {
			return err
		}
		b.include(s, len(raw))
	}
	return nil
}

const sentRows = `SELECT entity, id, seq, move, part, op, row FROM _localfirst_sent`

func scanSent(rs *sql.Rows) (s sentOp, err error) {
	var o string
	var row sql.NullString
	if err := rs.Scan(&s.entity, &s.id, &s.seq, &s.move, &s.part, &o, &row); err != nil {
		return s, err
	}
	if err := json.Unmarshal([]byte(o), &s.op); err != nil || !row.Valid {
		return s, err
	}
	return s, json.Unmarshal([]byte(row.String), &s.row)
}

func (b *batch) include(s sentOp, size int) {
	b.out.req.Ops, b.out.sent = append(b.out.req.Ops, s.op), append(b.out.sent, s)
	b.out.size, b.out.steps = b.out.size+size+1, b.out.steps+s.op.steps()
	b.placed[s.key] = included
}

func (b *batch) addChanges(ctx context.Context, p *pass) (err error) {
	if b.seq, err = lastChange(ctx, b.tx); err != nil {
		return err
	}
	changed, err := dirtyKeys(ctx, b.tx)
	if err != nil {
		return err
	}
	for _, k := range changed {
		b.changed[k] = !p.waits(k)
	}
	for _, k := range changed {
		if !b.changed[k] {
			continue
		}
		at, err := b.place(ctx, k)
		if err != nil {
			return err
		}
		if at == noRoom {
			b.out.more = true
			return nil
		}
	}
	return b.addDeletes(ctx)
}

// place puts k's change in the request, after those of new rows it points at.
func (b *batch) place(ctx context.Context, k key) (at placement, err error) {
	switch at, ok := b.placed[k]; {
	case at == placing:
		return inCycle, nil
	case ok:
		return at, nil
	}
	b.placed[k] = placing
	defer func() {
		if b.placed[k] = at; at == inCycle {
			delete(b.placed, k) // it goes once the other is in
		}
	}()
	s, err := b.diff(ctx, k)
	if err != nil {
		return settled, err
	}
	if s == nil {
		return settled, b.d.settleSame(ctx, b.tx, k, b.seq)
	}
	s.seq = b.seq
	if s.op.Delete {
		b.gone[k] = *s
		return goesLast, nil
	}
	if at, err := b.placeParents(ctx, s); err != nil || at != settled {
		return at, err
	}
	return b.add(ctx, *s)
}

// diff is nil too for a new row that names somebody else than whose copy this
// is, which goes from the copy: the server would save it as this person's.
func (b *batch) diff(ctx context.Context, k key) (*sentOp, error) {
	other, err := b.ofSomebodyElse(ctx, k)
	switch {
	case err != nil:
		return nil, err
	case other:
		b.d.app.Logger().ErrorContext(ctx, "localfirst: deleted a new row of another person or tenant than the copy's, and did not send it",
			"entity", k.entity, "id", k.id)
		return nil, nil
	}
	return b.d.diff(ctx, b.tx, k)
}

func (b *batch) ofSomebodyElse(ctx context.Context, k key) (yes bool, err error) {
	e := b.d.entity(k.entity)
	if e == nil {
		return false, nil
	}
	cfg, args, others := e.ent.Config, []any{k.id, k.entity}, []string{"FALSE"}
	names := func(column, whose string) {
		args = append(args, whose)
		others = append(others, fmt.Sprintf(`%s <> '' AND CAST(%[1]s AS TEXT) <> $%d`, query.QuoteKeyword(column), len(args)))
	}
	if cfg.Scope.OwnerField != "" {
		names(cfg.Scope.OwnerField, b.out.req.User)
	}
	if cfg.Scope.MultiTenant {
		names(cfg.TenantColumn(), b.out.req.Tenant)
	}
	err = b.tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s = $1 AND (%s))
		AND NOT EXISTS (SELECT 1 FROM _localfirst_base WHERE entity = $2 AND id = $1)`,
		query.QuoteKeyword(e.ent.GetTable()), query.QuoteKeyword(e.ent.KeyColumns()[0]), strings.Join(others, " OR ")), args...).Scan(&yes)
	return yes, err
}

// placeParents sees to the rows s points at, and leaves a link out when the row there
// needs s. It answers settled when s can go.
func (b *batch) placeParents(ctx context.Context, s *sentOp) (placement, error) {
	e := b.d.entity(s.entity)
	for _, name := range sortedKeys(e.links) {
		p, ok := e.pointsAt(name, s.op.Set)
		if !ok {
			continue
		}
		at, err := b.placeParent(ctx, p)
		switch {
		case err != nil || at == heldBack || at == noRoom:
			return at, err
		case at != inCycle:
			continue
		case !e.optional[name]:
			return inCycle, nil
		}
		delete(s.op.Set, name)
		s.row[name], s.part = json.RawMessage("null"), true
	}
	return settled, nil
}

func (b *batch) placeParent(ctx context.Context, p key) (placement, error) {
	base, err := readBase(ctx, b.tx, p)
	if err != nil || base != nil {
		return settled, err
	}
	if _, ok := b.placed[p]; ok || b.changed[p] {
		return b.place(ctx, p)
	}
	unsent, err := has(ctx, b.tx, "_localfirst_dirty", p)
	if err != nil || !unsent {
		return settled, err // the server says what is wrong with it
	}
	return heldBack, nil
}

// add puts a change in the request, or keeps it as refused when no request can hold it.
func (b *batch) add(ctx context.Context, s sentOp) (placement, error) {
	n, err := nextNumber(ctx, b.tx)
	if err != nil {
		return settled, err
	}
	s.op.N = n
	raw, err := json.Marshal(s.op)
	if err != nil { // a value is too many lists and objects deep
		s.op.Set, raw = nil, nil
	}
	if no := cannotSend(ctx, s, raw); no != nil {
		return heldBack, writeRefusal(ctx, b.tx, s, *no)
	}
	if b.out.steps+s.op.steps() > maxOps || b.out.size+len(raw)+1 > maxOpBytes {
		return noRoom, nil
	}
	b.include(s, len(raw))
	return included, writeSent(ctx, b.tx, s, raw)
}

// cannotSend is why the server would take no request with s. raw is nil when s is no JSON.
func cannotSend(ctx context.Context, s sentOp, raw []byte) *refusal {
	no := refusal{Entity: s.entity, ID: s.id, Status: http.StatusBadRequest}
	if raw == nil || len(raw) >= maxOpBytes || s.op.steps() > maxOps || tooDeep(raw) {
		no.Status, no.Text = http.StatusRequestEntityTooLarge, reasonTooLarge.Text(ctx)
		return &no
	}
	err := handler.CheckObjectKeys(raw, handler.FoldJSONKey)
	if err == nil {
		return nil
	}
	no.Text, _ = i18n.ErrorText(ctx, err, i18n.StatusPhrase(no.Status))
	return &no
}

// diff is what the person changed in a row, nil for nothing.
func (d *device) diff(ctx context.Context, tx *sql.Tx, k key) (*sentOp, error) {
	e := d.entity(k.entity)
	if e == nil {
		return nil, nil
	}
	here, err := e.local(ctx, k.id)
	if err != nil {
		return nil, err
	}
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return nil, err
	}
	switch {
	case here == nil && base == nil:
		return nil, nil
	case here == nil:
		return &sentOp{key: k, op: op{Entity: k.entity, ID: k.id, Delete: true}}, nil
	}
	s := &sentOp{key: k, row: here, op: op{Entity: k.entity, ID: k.id, New: base == nil, Set: e.edits(here, base)}}
	if s.op.Moves, s.move, err = readMoves(ctx, tx, k); err != nil {
		return nil, err
	}
	switch {
	case len(s.op.Moves) == 0:
	case base == nil:
		if err := e.beforeMoves(s); err != nil {
			return nil, err
		}
	default:
		state := e.stateWire()
		s.op.Set[state] = here[state]
	}
	if base != nil && len(s.op.Set) == 0 {
		return nil, nil
	}
	return s, nil
}

// beforeMoves makes a new row what it was before its first move.
func (e *replicated) beforeMoves(s *sentOp) error {
	state := e.stateWire()
	from, err := json.Marshal(s.op.Moves[0].From)
	if err != nil {
		return err
	}
	s.op.Set[state], s.row[state] = from, from
	for _, stamp := range e.ent.Config.States.Guarded()[1:] {
		stamp = e.ch.WireKey(stamp)
		if delete(s.op.Set, stamp); s.row[stamp] != nil {
			s.row[stamp] = json.RawMessage("null")
		}
	}
	s.op.Moves, s.move, s.part = nil, 0, true
	return nil
}

// edits is the fields a person may change that differ from base or, in a new row, say something.
func (e *replicated) edits(here map[string]json.RawMessage, base *baseRow) map[string]json.RawMessage {
	set := map[string]json.RawMessage{}
	for name, v := range here {
		blank := base == nil && string(v) == "null" && !e.defaults[name]
		if !e.writable[name] || blank || base != nil && bytes.Equal(base.row[name], v) {
			continue
		}
		set[name] = v
	}
	return set
}

func (e *replicated) pointsAt(link string, set map[string]json.RawMessage) (_ key, ok bool) {
	var id string
	if raw := set[link]; json.Unmarshal(raw, &id) != nil {
		id = string(raw) // a number
	}
	return key{e.links[link], id}, id != ""
}

func (e *replicated) local(ctx context.Context, id string) (map[string]json.RawMessage, error) {
	r, ok, err := e.ch.Copy().Get(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return rawFields(r)
}

func rawFields(r map[string]any) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(r))
	for name, v := range r {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[name] = raw
	}
	return out, nil
}

// settleSame drops the mark of a row that is as the server has it, and what its change left in it.
func (d *device) settleSame(ctx context.Context, tx *sql.Tx, k key, seq int64) error {
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return err
	}
	if e := d.entity(k.entity); base != nil {
		err = e.putFields(ctx, base.row)
	} else if e != nil {
		err = e.ch.Copy().Delete(ctx, k.id)
	}
	if err != nil {
		return err
	}
	return clearDirty(ctx, tx, k, seq)
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func lastChange(ctx context.Context, conn rowQuerier) (n int64, err error) {
	err = conn.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'`).Scan(&n)
	return n, err
}

func nextNumber(ctx context.Context, tx *sql.Tx) (n int64, err error) {
	err = tx.QueryRowContext(ctx, `UPDATE _localfirst_state SET value = CAST(value AS INTEGER) + 1 WHERE key = 'sent' RETURNING CAST(value AS INTEGER)`).Scan(&n)
	return n, err
}

func baseVersions(ctx context.Context, tx *sql.Tx, entity string) ([]row, error) {
	return scan(ctx, tx, func(rs *sql.Rows) (r row, err error) { err = rs.Scan(&r.ID, &r.Version); return },
		`SELECT id, version FROM _localfirst_base WHERE entity = $1`, entity)
}

func scanText(rs *sql.Rows) (s string, err error) { err = rs.Scan(&s); return }

func scanKey(rs *sql.Rows) (k key, err error) { err = rs.Scan(&k.entity, &k.id); return }

// waiting is the changed rows still to send.
const waiting = `FROM _localfirst_dirty d WHERE NOT EXISTS
	(SELECT 1 FROM _localfirst_refused r WHERE r.entity = d.entity AND r.id = d.id AND d.last <= r.seq AND `

// dirtyKeys is those that no unanswered request holds, in the order they go.
func dirtyKeys(ctx context.Context, tx *sql.Tx) ([]key, error) {
	return scan(ctx, tx, scanKey, `SELECT entity, id `+waiting+`r.tries = 0) AND NOT EXISTS
		(SELECT 1 FROM _localfirst_sent s WHERE s.entity = d.entity AND s.id = d.id)
		ORDER BY CASE WHEN EXISTS (SELECT 1 FROM _localfirst_base b WHERE b.entity = d.entity AND b.id = d.id)
			THEN (SELECT COALESCE(MAX(m.seq), first) FROM _localfirst_moves m WHERE m.entity = d.entity AND m.id = d.id)
			ELSE first END, id`)
}

func has(ctx context.Context, conn rowQuerier, table string, k key) (found bool, err error) {
	err = conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE entity = $1 AND id = $2)`, k.entity, k.id).Scan(&found)
	return found, err
}

func scan[T any](ctx context.Context, tx *sql.Tx, one func(*sql.Rows) (T, error), q string, args ...any) ([]T, error) {
	rs, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []T
	for rs.Next() {
		v, err := one(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rs.Err()
}

func readBase(ctx context.Context, tx *sql.Tx, k key) (*baseRow, error) {
	var b baseRow
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT version, row FROM _localfirst_base WHERE entity = $1 AND id = $2`, k.entity, k.id).Scan(&b.version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, json.Unmarshal([]byte(raw), &b.row)
}

func writeBase(ctx context.Context, tx *sql.Tx, k key, b baseRow) error {
	raw, err := json.Marshal(b.row)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO _localfirst_base (entity, id, version, row) VALUES ($1, $2, $3, $4)
		ON CONFLICT (entity, id) DO UPDATE SET version = excluded.version, row = excluded.row`, k.entity, k.id, b.version, string(raw))
	return err
}

func writeSent(ctx context.Context, tx *sql.Tx, s sentOp, op []byte) error {
	var whole any
	if s.row != nil {
		raw, err := json.Marshal(s.row)
		if err != nil {
			return err
		}
		whole = string(raw)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO _localfirst_sent (n, entity, id, seq, move, part, op, row) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		s.op.N, s.entity, s.id, s.seq, s.move, s.part, string(op), whole)
	return err
}
