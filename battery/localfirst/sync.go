package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

var (
	errOffline   = errors.New("localfirst: the server did not answer")
	errSignedOut = errors.New("localfirst: nobody is signed in on the server")
	errOther     = errors.New("localfirst: another person is signed in on the server")
	errGreet     = errors.New("localfirst: the server does not take this copy for its user's")
)

const (
	maxAnswerBytes = 64 << 20
	callTimeout    = time.Minute
	maxGreetings   = 3
)

// sync brings this copy and the server level, one caller at a time.
func (d *device) sync(ctx context.Context) (err error) {
	select {
	case d.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() {
		<-d.turn
		d.problem.Store(&err)
		if err == nil {
			d.synced.Store(time.Now().UnixNano())
		}
		if err := d.statusChanged.Notify(context.WithoutCancel(ctx), live.Params{}); err != nil {
			d.app.Logger().Warn("localfirst: redraw the sync status", "err", err)
		}
	}()
	if d.left.Load() {
		return errSignedOut
	}
	last, err := lastChange(ctx, d.app.DB)
	if err != nil {
		return err
	}
	d.tried.Store(last)
	if err := d.alone(ctx, d.meet); err != nil {
		return err
	}
	return d.rounds(ctx)
}

func (d *device) rounds(ctx context.Context) error {
	for greetings := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := d.round(ctx)
		if errors.Is(err, errGreet) && greetings < maxGreetings {
			greetings++
			if err := d.alone(ctx, d.greet); err != nil {
				return err
			}
			continue
		}
		if err != nil || !more {
			return err
		}
	}
}

func (d *device) meet(ctx context.Context) error {
	s := d.now()
	if s.LogOut {
		posted, err := d.logOut(ctx, "")
		if posted {
			d.left.Store(true)
			return errors.Join(errSignedOut, err)
		}
		if err != nil {
			return err
		}
		if err := d.change(ctx, func(s *session) { s.LogOut = false }); err != nil {
			return err
		}
	}
	if d.csrf.Load() != nil && s.User != nil && !s.unsure() && s.Other == nil {
		return nil
	}
	return d.greet(ctx)
}

func (d *device) whoIs(ctx context.Context) (h hello, err error) {
	status, err := d.call(ctx, http.MethodGet, Path, nil, &h)
	if err != nil {
		return h, err
	}
	if status != http.StatusOK || (h.User == nil) != h.SignedOut {
		return h, fmt.Errorf("localfirst: the server answered %d when asked who is signed in", status)
	}
	return h, nil
}

// greet asks the server who is signed in and makes this copy theirs.
func (d *device) greet(ctx context.Context) error {
	h, err := d.whoIs(ctx)
	if err != nil {
		return err
	}
	s := d.now()
	switch {
	case h.User == nil && s.User == nil:
		return errSignedOut
	case h.User == nil && !s.Leaving && s.Other == nil:
		d.csrf.Store(nil)
		return errors.Join(errSignedOut, d.change(ctx, func(s *session) { s.heard(false) }))
	case h.User != nil && (s.User == nil || s.User.ID == h.User.ID && s.Tenant == h.Tenant):
		d.csrf.Store(&h.CSRF)
		return d.change(ctx, func(s *session) {
			s.User, s.Tenant = h.User, h.Tenant
			s.heard(true)
		})
	}
	return d.makeWay(ctx, h)
}

// makeWay hands the browser to h's person or tenant unless changes are unsent.
func (d *device) makeWay(ctx context.Context, h hello) error {
	d.csrf.Store(nil)
	waiting, refused, err := d.unsent(ctx)
	if err != nil {
		return err
	}
	if waiting+refused > 0 {
		other := h.User
		if other == nil {
			other = &person{}
		}
		return errors.Join(errOther, d.change(ctx, func(s *session) { s.Other = other }))
	}
	if err := d.forget(ctx, func(*session) {}); err != nil {
		return err
	}
	if h.User == nil {
		return errSignedOut
	}
	d.csrf.Store(&h.CSRF)
	return d.change(ctx, func(s *session) { s.User, s.Tenant = h.User, h.Tenant })
}

// logOut ends the browser's session on the server. Once posted, nothing can be
// saved here, unless keep asks the server to leave Clear-Site-Data out.
func (d *device) logOut(ctx context.Context, keep string) (posted bool, err error) {
	for try := 0; ; try++ {
		h, err := d.whoIs(ctx)
		if err != nil || h.SignedOut {
			return posted, err
		}
		if try == 2 {
			return posted, fmt.Errorf("localfirst: the person is still signed in after a post to %s", d.cfg.SignOutPath)
		}
		d.csrf.Store(&h.CSRF)
		_, err = d.call(ctx, http.MethodPost, d.cfg.SignOutPath, struct{}{}, nil, keepHeader, keep)
		d.csrf.Store(nil)
		posted = true
		if err != nil {
			return posted, err
		}
	}
}

func (d *device) round(ctx context.Context) (more bool, err error) {
	out, err := d.collect(ctx)
	if err != nil {
		return false, err
	}
	var in syncResponse
	status, err := d.call(ctx, http.MethodPost, Path, out.req, &in)
	switch {
	case err != nil:
		return false, err
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusConflict:
		return false, errGreet
	case status != http.StatusOK, in.User == nil:
		return false, fmt.Errorf("localfirst: the server refused to sync: %d", status)
	}
	in.Refused = append(in.Refused, out.kept...)
	if err := d.store(ctx, out, in); err != nil {
		return false, err
	}
	for _, no := range in.Refused {
		if no.Status >= http.StatusInternalServerError {
			return false, fmt.Errorf("localfirst: the server failed to save %s %s: %s", no.Entity, no.ID, no.Text)
		}
	}
	return in.More || out.more, nil
}

func (d *device) call(ctx context.Context, method, path string, body, into any, header ...string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	req, err := d.request(ctx, method, path, body, header...)
	if err != nil {
		return 0, err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return 0, errors.Join(errOffline, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswerBytes))
	if err != nil {
		return 0, errors.Join(errOffline, err)
	}
	if into == nil || res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		// A captive portal or a proxy's page is not the server.
		return 0, errOffline
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return 0, fmt.Errorf("localfirst: read the server's answer: %w", err)
	}
	return res.StatusCode, nil
}

func (d *device) request(ctx context.Context, method, path string, body any, header ...string) (*http.Request, error) {
	var send io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		send = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.server+path, send)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if body == nil {
		return req, nil
	}
	req.Header.Set("Content-Type", "application/json")
	if token := d.csrf.Load(); token != nil {
		req.Header.Set("X-CSRF-Token", *token)
	}
	return req, nil
}

type key struct{ entity, id string }

type baseRow struct {
	version string
	row     map[string]json.RawMessage
}

// outgoing is what a round sends, and what it needs to read the answer.
type outgoing struct {
	req  syncRequest
	copy int64 // session.Copy when it was read
	seq  int64 // the last change this batch can hold
	more bool  // the next batch has changes, or the question, left out of this one
	sent map[key]sentRow
	same []key // marked changed, but as the server has them
	kept []refusal
	size int // of req.Ops as JSON
}

type sentRow struct {
	op  op
	row map[string]json.RawMessage // nil when deleted
}

func (d *device) collect(ctx context.Context) (out *outgoing, err error) {
	out = &outgoing{sent: map[key]sentRow{}}
	err = d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		s, err := readSession(ctx, tx)
		if err != nil {
			return err
		}
		if s.User == nil {
			return errGreet
		}
		out.req.User, out.req.Tenant, out.copy = s.User.ID, s.Tenant, s.Copy
		if out.seq, err = lastChange(ctx, tx); err != nil {
			return err
		}
		if out.req.Have, err = d.held(ctx, tx, s.Bits); err != nil {
			return err
		}
		return d.addChanges(ctx, tx, out)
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

// addChanges puts the changes that fit one request in out.
func (d *device) addChanges(ctx context.Context, tx *sql.Tx, out *outgoing) error {
	changed, err := dirtyKeys(ctx, tx)
	if err != nil {
		return err
	}
	for _, k := range changed {
		o, row, err := d.diff(ctx, tx, k)
		if err != nil {
			return err
		}
		if o == nil {
			out.same = append(out.same, k)
			continue
		}
		fits, err := out.add(ctx, k, o, row)
		if err != nil {
			return err
		}
		if !fits {
			out.more = true
			break
		}
	}
	have, err := json.Marshal(out.req.Have)
	if out.size > 0 && out.size+len(have) > maxOpBytes {
		out.req.Have, out.more = map[string]held{}, true
	}
	return err
}

// add puts a change in the request, or keeps it as refused when the server
// would take no request that holds it. It reports false when there is no room.
func (out *outgoing) add(ctx context.Context, k key, o *op, row map[string]json.RawMessage) (fits bool, err error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return false, err
	}
	size := out.size + len(raw) + 1
	if len(raw) >= maxOpBytes {
		out.kept = append(out.kept, refusal{Entity: k.entity, ID: k.id, Status: http.StatusRequestEntityTooLarge, Text: reasonTooLarge.Text(ctx)})
	} else if err := handler.CheckObjectKeys(raw, handler.FoldJSONKey); err != nil {
		text, _ := i18n.ErrorText(ctx, err, i18n.StatusPhrase(http.StatusBadRequest))
		out.kept = append(out.kept, refusal{Entity: k.entity, ID: k.id, Status: http.StatusBadRequest, Text: text})
	} else if len(out.req.Ops) == maxOps || size > maxOpBytes {
		return false, nil
	} else {
		out.req.Ops, out.size = append(out.req.Ops, *o), size
	}
	out.sent[k] = sentRow{op: *o, row: row}
	return true, nil
}

func lastChange(ctx context.Context, conn rowQuerier) (n int64, err error) {
	err = conn.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'`).Scan(&n)
	return n, err
}

func baseVersions(ctx context.Context, tx *sql.Tx, entity string) ([]row, error) {
	return scan(ctx, tx, func(rs *sql.Rows) (r row, err error) { err = rs.Scan(&r.ID, &r.Version); return },
		`SELECT id, version FROM _localfirst_base WHERE entity = $1`, entity)
}

// dirtyKeys is the changed rows in the order they were first changed, without
// those the server refused and nobody has touched since.
func dirtyKeys(ctx context.Context, tx *sql.Tx) ([]key, error) {
	return scan(ctx, tx, func(rs *sql.Rows) (k key, err error) { err = rs.Scan(&k.entity, &k.id); return },
		`SELECT entity, id FROM _localfirst_dirty d WHERE NOT EXISTS
			(SELECT 1 FROM _localfirst_refused r WHERE r.entity = d.entity AND r.id = d.id AND d.last <= r.seq) ORDER BY first, id`)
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

func (d *device) entity(name string) *replicated {
	for _, e := range d.entities {
		if e.name == name {
			return e
		}
	}
	return nil
}

func (d *device) diff(ctx context.Context, tx *sql.Tx, k key) (*op, map[string]json.RawMessage, error) {
	e := d.entity(k.entity)
	if e == nil {
		return nil, nil, nil
	}
	here, err := e.local(ctx, k.id)
	if err != nil {
		return nil, nil, err
	}
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case here == nil && base == nil:
		return nil, nil, nil
	case here == nil:
		return &op{Entity: k.entity, ID: k.id, Delete: true}, nil, nil
	}
	set := e.edits(here, base)
	if base != nil && len(set) == 0 {
		return nil, nil, nil
	}
	return &op{Entity: k.entity, ID: k.id, New: base == nil, Set: set}, here, nil
}

// edits is the fields of here a person may change that differ from base. A
// field base lacks is one an older build did not know, not an edit.
func (e *replicated) edits(here map[string]json.RawMessage, base *baseRow) map[string]json.RawMessage {
	set := map[string]json.RawMessage{}
	for name, v := range here {
		if !e.writable[name] {
			continue
		}
		if base != nil {
			was, known := base.row[name]
			if !known || bytes.Equal(was, v) {
				continue
			}
		}
		set[name] = v
	}
	return set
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
