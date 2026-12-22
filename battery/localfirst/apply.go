package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

// apply writes a request's ops in order and returns the ones refused. One
// that meets a taken value is tried again while others still succeed, for a
// later op can free the value. An error means that what became of an op is not
// known: the copy has to send it again under the same number.
func (s *server) apply(ctx context.Context, user string, req *syncRequest) (refused []refusal, err error) {
	if len(req.Ops) == 0 {
		return nil, nil
	}
	if err := s.forgetAnswered(ctx, user, req); err != nil {
		s.app.Logger().WarnContext(ctx, "localfirst: delete the receipts of answered changes", "err", err)
	}
	ops := req.Ops
	for extra := maxOps; ; extra -= len(ops) {
		var again []op
		var taken []refusal
		for _, o := range ops {
			no, err := s.applyOne(ctx, user, req.Copy, o)
			switch {
			case err != nil:
				return nil, err
			case no == nil:
			case no.Status == http.StatusConflict:
				again, taken = append(again, o), append(taken, *no)
			default:
				refused = append(refused, *no)
			}
		}
		if len(again) == 0 || len(again) == len(ops) || len(again) > extra || ctx.Err() != nil {
			return append(refused, taken...), nil
		}
		ops = again
	}
}

var (
	errGone      = errors.New("localfirst: the row is gone")
	errForbidden = errors.New("localfirst: not allowed")
	errNotSynced = errors.New("localfirst: the entity is not synced")
	errMalformed = errors.New("localfirst: not a change")
)

// unknownField names a key that is no field a person may write.
type unknownField string

func (u unknownField) Error() string { return "localfirst: unknown field " + string(u) }

func (s *server) applyOne(ctx context.Context, user, copy string, o op) (*refusal, error) {
	mark, err := receiptOf(user, copy, o)
	if err != nil {
		return nil, err
	}
	e := s.entity(o.Entity)
	var written *db.CommitQueue // what the change has run once it is committed
	body, bad := e.body(o)
	err = s.app.InTx(e.asked(ctx, o), func(ctx context.Context, tx *sql.Tx) error {
		// An older version of the app may have applied what this one refuses.
		if first, err := mark.leave(ctx, tx); err != nil || !first {
			return err
		}
		if bad != nil {
			return bad
		}
		if err := e.write(ctx, o, body); err != nil {
			return err
		}
		written, _ = db.CommitQueueFromContext(ctx)
		return nil
	})
	if err != nil && written != nil {
		s.app.Logger().WarnContext(ctx, "localfirst: commit a change", "err", err)
		switch made, err := s.applied(ctx, mark); {
		case err != nil:
			return nil, err
		case made:
			written.RunAfterCommit()
			return nil, nil
		}
	}
	return s.refusal(ctx, e, o, body, err), nil
}

// refusal says why err kept o from being saved, nil when nothing did.
func (s *server) refusal(ctx context.Context, e *replicated, o op, body map[string]any, err error) *refusal {
	no := &refusal{Entity: o.Entity, ID: o.ID}
	unknown, isUnknown := errors.AsType[unknownField](err)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNotSynced):
		no.Status, no.Text = http.StatusNotFound, reasonNotSynced.Text(ctx)
	case errors.Is(err, errMalformed):
		no.Status, no.Text = http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest).Text(ctx)
	case isUnknown:
		no.Status, no.Text = http.StatusBadRequest, reasonOtherVersion.Text(ctx)
		no.Fields = map[string][]string{string(unknown): {reasonUnknownField.Text(ctx)}}
	case errors.Is(err, errGone), crud.IsNotFound(err):
		no.Status, no.Text = http.StatusNotFound, reasonGone.Text(ctx)
	case errors.Is(err, errForbidden):
		no.Status, no.Text = http.StatusForbidden, reasonForbidden.Text(ctx)
	case e == nil:
		s.app.Logger().WarnContext(ctx, "localfirst: look for the receipt of a change", "err", err)
		no.Status, no.Text = http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError).Text(ctx)
	default:
		no.Status, no.Text, no.Fields = e.ch.Refusal(ctx, err, body)
	}
	return no
}

// body is o's fields as a route's body.
func (e *replicated) body(o op) (map[string]any, error) {
	if e == nil {
		return nil, errNotSynced
	}
	if !textsafe.Storable(o.ID) {
		return nil, errMalformed
	}
	out := make(map[string]any, len(o.Set))
	for _, key := range sortedKeys(o.Set) {
		if !e.writable[key] {
			return nil, unknownField(key)
		}
		dec := json.NewDecoder(bytes.NewReader(o.Set[key]))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) != nil {
			return nil, errMalformed
		}
		out[key] = v
	}
	return out, nil
}

func (e *replicated) write(ctx context.Context, o op, body map[string]any) error {
	if o.New && !o.Delete {
		return e.create(ctx, o, body)
	}
	may := e.ch.CanUpdateRecordScoped
	if o.Delete {
		may = e.ch.CanDeleteRecordScoped
	}
	if !e.ch.CanReadScoped(ctx) || !may(ctx, o.ID) {
		return errForbidden
	}
	// The row as it is stored, whatever a hook shows; the writes answer for the hooks.
	now, err := e.ch.GetOne(ctx, o.ID, nil)
	if err == nil && o.Delete {
		err = e.ch.DeleteOne(crud.WithReadHooks(ctx), o.ID)
	}
	switch {
	case o.Delete && crud.IsNotFound(err):
		return nil
	case o.Delete || err != nil:
		return err
	}
	return e.update(crud.WithReadHooks(ctx), o, now, body)
}

func (e *replicated) create(ctx context.Context, o op, body map[string]any) error {
	if !e.ch.CanCreateScoped(ctx) {
		return errForbidden
	}
	_, err := e.ch.CreateWithID(ctx, o.ID, body)
	return err
}

func (e *replicated) update(ctx context.Context, o op, now, body map[string]any) error {
	to, moved := e.moved(o, body)
	from, _ := now[e.stateWire()].(string)
	if len(body) == 0 && (!moved || from == to) {
		// There may be nothing to write, and a write is what finds that a hook hides the row.
		if _, err := e.ch.GetOne(ctx, o.ID, nil); err != nil {
			return errGone
		}
	}
	fields := func(ctx context.Context) error { _, err := e.ch.UpdateOne(ctx, o.ID, body); return err }
	moves := func(ctx context.Context) error { return e.runMoves(ctx, o, from, to) }
	switch {
	case moved && len(body) > 0:
		return inEitherOrder(ctx, fields, moves)
	case moved:
		return moves(ctx)
	case len(body) > 0:
		return fields(ctx)
	}
	return nil
}

// inEitherOrder makes both writes, whichever the person made first: a record
// may take an edit in only one of its states.
func inEitherOrder(ctx context.Context, one, other func(context.Context) error) error {
	tx, ok := db.TxFromContext(ctx)
	if !ok {
		return errors.New("localfirst: a change is made outside a transaction")
	}
	both := func(one, other func(context.Context) error) error {
		return db.InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
			if err := one(ctx); err != nil {
				return err
			}
			return other(ctx)
		})
	}
	err := both(one, other)
	if err == nil || both(other, one) == nil {
		return nil
	}
	return err
}

// moved is the state body asks for when o has moves, and takes it out of body
// with the stamps they set. A state with no moves stays in body, for the write
// to take or refuse as a route does.
func (e *replicated) moved(o op, body map[string]any) (to string, moved bool) {
	st, field := e.ent.Config.States, e.stateWire()
	if st == nil || len(o.Moves) == 0 {
		return "", false
	}
	if to, moved = body[field].(string); !moved {
		return "", false
	}
	delete(body, field)
	stamps := st.Guarded()[1:]
	if st.Advisory {
		// The person may have written the others.
		stamps = nil
		for _, m := range o.Moves {
			if t, _ := st.Transition(m.Key); t.Stamp != "" {
				stamps = append(stamps, t.Stamp)
			}
		}
	}
	for _, stamp := range stamps {
		delete(body, e.ch.WireKey(stamp))
	}
	return to, true
}

// runMoves makes the moves the person made, but for those that start in a
// state the row is not in: at, when they begin. A System move is the app's own
// to make, and nothing a caller may ask for. Where they do not end in state
// to, that is written as any field is, which only an Advisory entity takes.
func (e *replicated) runMoves(ctx context.Context, o op, at, to string) error {
	for _, m := range o.Moves {
		t, known := e.ent.Config.States.Transition(m.Key)
		if m.From != at || !known || t.System {
			continue
		}
		if _, err := e.ch.RunTransition(ctx, o.ID, m.Key); err != nil {
			return err
		}
		at = t.To
	}
	if at == to {
		return nil
	}
	_, err := e.ch.UpdateOne(ctx, o.ID, map[string]any{e.stateWire(): to})
	return err
}
