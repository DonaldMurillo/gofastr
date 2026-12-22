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
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// apply writes a request's ops in order and returns the ones refused. One
// that meets a taken value is tried again while others still succeed, for a
// later op can free the value.
func (s *server) apply(ctx context.Context, user string, req *syncRequest) (refused []refusal) {
	if len(req.Ops) == 0 {
		return nil
	}
	if err := s.forgetAnswered(ctx, user, req); err != nil {
		s.app.Logger().WarnContext(ctx, "localfirst: delete the receipts of answered changes", "err", err)
	}
	ops := req.Ops
	for extra := maxOps; ; extra -= len(ops) {
		var again []op
		var taken []refusal
		for _, o := range ops {
			switch no := s.applyOne(ctx, receipt{user, req.Copy, o.N}, o); {
			case no == nil:
			case no.Status == http.StatusConflict:
				again, taken = append(again, o), append(taken, *no)
			default:
				refused = append(refused, *no)
			}
		}
		if len(again) == 0 || len(again) == len(ops) || len(again) > extra || ctx.Err() != nil {
			return append(refused, taken...)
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

func (s *server) applyOne(ctx context.Context, mark receipt, o op) *refusal {
	no := &refusal{Entity: o.Entity, ID: o.ID}
	e := s.entity(o.Entity)
	body, bad := e.body(o)
	err := s.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// An older version of the app may have applied what this one refuses.
		if first, err := mark.leave(ctx, tx); err != nil || !first {
			return err
		}
		if bad != nil {
			return bad
		}
		return e.write(ctx, o, body)
	})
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
	if !e.ch.CanReadScoped(ctx) {
		return errForbidden
	}
	now, err := e.ch.GetOne(ctx, o.ID, nil)
	switch {
	case o.Delete && crud.IsNotFound(err):
		return nil
	case crud.IsNotFound(err):
		return errGone
	case err != nil:
		return err
	case !o.Delete:
		return e.update(ctx, o, now, body)
	case !e.ch.CanDeleteRecordScoped(ctx, o.ID):
		return errForbidden
	}
	return e.ch.DeleteOne(ctx, o.ID)
}

func (e *replicated) create(ctx context.Context, o op, body map[string]any) error {
	if !e.ch.CanCreateScoped(ctx) {
		return errForbidden
	}
	st, field, to := e.moved(o, body)
	if st != nil {
		body[field] = o.Moves[0].From
	}
	if _, err := e.ch.CreateWithID(ctx, o.ID, body); err != nil || st == nil {
		return err
	}
	return e.runMoves(ctx, o, o.Moves[0].From, to)
}

func (e *replicated) update(ctx context.Context, o op, now, body map[string]any) error {
	st, field, to := e.moved(o, body)
	if st != nil {
		delete(body, field)
	}
	if len(body) > 0 {
		if !e.ch.CanUpdateRecordScoped(ctx, o.ID) {
			return errForbidden
		}
		if _, err := e.ch.UpdateOne(ctx, o.ID, body); err != nil {
			return err
		}
	}
	if st == nil {
		return nil
	}
	from, _ := now[field].(string)
	return e.runMoves(ctx, o, from, to)
}

// moved is the state body asks for when o's moves lead to it, and takes the
// stamps they set out of body. A state with no moves stays in body, for the
// write to refuse as a route does.
func (e *replicated) moved(o op, body map[string]any) (st *entity.StatesConfig, field, to string) {
	st = e.ent.Config.States
	if st == nil || st.Advisory || len(o.Moves) == 0 {
		return nil, "", ""
	}
	field = e.ch.WireKey(st.Field)
	to, ok := body[field].(string)
	if !ok {
		return nil, "", ""
	}
	for _, stamp := range st.Guarded()[1:] {
		delete(body, e.ch.WireKey(stamp))
	}
	return st, field, to
}

// runMoves makes the moves the person made, but for those that start in a
// state the row is not in: at, when they begin. They have to end in state to.
// A System move is the app's own to make, and nothing a caller may ask for.
func (e *replicated) runMoves(ctx context.Context, o op, at, to string) error {
	for _, m := range o.Moves {
		if m.From != at {
			continue
		}
		t, known := e.ent.Config.States.Transition(m.Key)
		if known && t.System {
			return e.refuseState(ctx, o.ID, t.To)
		}
		if _, err := e.ch.RunTransition(ctx, o.ID, m.Key); err != nil {
			return err
		}
		at = t.To
	}
	if at != to {
		return e.refuseState(ctx, o.ID, to)
	}
	return nil
}

// refuseState is what a route answers a state written without a move.
func (e *replicated) refuseState(ctx context.Context, id, to string) error {
	_, err := e.ch.UpdateOne(ctx, id, map[string]any{e.ch.WireKey(e.ent.Config.States.Field): to})
	return err
}
