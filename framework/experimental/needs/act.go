package needs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// Action binds fn to its row and returns what a route that writes calls,
// through handler.HandlerAdapter or its own handler. All fn does is one
// transaction, which an error undoes. A write the entity refuses comes back
// as the *handler.Error the entity's own route would answer.
func (a *App) Action[N, I, O any](name string, fn func(context.Context, N, I) (O, error)) func(context.Context, I) (O, error) {
	s := a.add(kindAction, name, reflect.TypeFor[N](), fn)
	return func(ctx context.Context, in I) (O, error) {
		var out O
		err := a.inTx(ctx, func(ctx context.Context) (err error) {
			out, err = run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (O, error) { return fn(ctx, n, in) })
			return err
		})
		if err != nil {
			var none O
			return none, answer(ctx, err)
		}
		return out, nil
	}
}

type refused struct {
	error
	by   *crud.CrudHandler
	sent map[string]any
}

func (r *refused) Unwrap() error { return r.error }

func answer(ctx context.Context, err error) error {
	if own, ok := err.(*handler.Error); ok {
		return own
	}
	r, byEntity := errors.AsType[*refused](err)
	ve, invalid := errors.AsType[*crud.ValidationError](err)
	switch {
	case byEntity:
		return r.answer(ctx)
	case invalid:
		return &handler.Error{Code: http.StatusBadRequest, Reason: handler.ReasonValidationFailed, Violations: ve.Fields(), Err: err}
	case crud.IsNotFound(err):
		return handler.WrapError(http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound), err)
	}
	return err
}

func (r *refused) answer(ctx context.Context) error {
	status, text, fields := r.by.Refusal(ctx, r.error, r.sent)
	out := &handler.Error{Code: status, Err: r}
	for _, why := range []schema.Violation{phrased(r.error), {Reason: handler.ReasonValidationFailed}, {Reason: i18n.StatusPhrase(status)}} {
		if out.Reason.IsZero() && why.Text(ctx) == text {
			out.Reason, out.Params = why.Reason, why.Params
		}
	}
	if out.Reason.IsZero() {
		out.Message = text //gofastr:allow(rawtext) the entity's own route sends this text, and Refusal gives no phrase for it
	}
	named := r.violations()
	for key, texts := range fields {
		if named[key] == nil {
			named[key] = unnamed(ctx, texts)
		}
	}
	if len(fields) > 0 {
		out.Violations = named
	}
	return out
}

func phrased(err error) (v schema.Violation) {
	if p, ok := errors.AsType[i18n.Phrased](err); ok {
		v.Reason, v.Params = p.Phrased()
	}
	return v
}

func (r *refused) violations() map[string][]schema.Violation {
	var byColumn map[string][]schema.Violation
	if own, ok := errors.AsType[*handler.Error](r.error); ok {
		byColumn = own.Violations
	} else if ve, ok := errors.AsType[*crud.ValidationError](r.error); ok {
		byColumn = ve.Fields()
	}
	out := map[string][]schema.Violation{}
	for column, why := range byColumn {
		out[r.by.WireKey(column)] = why
	}
	return out
}

func unnamed(ctx context.Context, texts []string) (out []schema.Violation) {
	for _, text := range texts {
		v := schema.AsViolation(errors.New(text))
		for _, known := range []i18n.Phrase{schema.ReasonUniqueTaken, schema.ReasonRequired} {
			if known.Text(ctx) == text {
				v = schema.Violation{Reason: known}
			}
		}
		out = append(out, v)
	}
	return out
}

// Refuse is the error an action returns to answer with status and why.
func Refuse(status int, why i18n.Phrase, params ...map[string]any) error {
	return handler.Fail(status, why, params...)
}

func denied(ctx context.Context) error {
	if _, ok := handler.GetUser(ctx); !ok {
		return handler.WrapError(http.StatusUnauthorized, handler.ReasonAuthenticationRequired, crud.ErrForbidden)
	}
	return handler.WrapError(http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden), crud.ErrForbidden)
}

// Create adds rows to the entity its `of` tag names as POST does for the
// caller: the same access rules, validation, hooks and events. T has one
// field per column; a nil pointer is left out.
type Create[T any] struct{ lent }

// Row adds t and returns its id.
func (c Create[T]) Row(ctx context.Context, t T) (id string, err error) {
	ctx, _, err = c.use(ctx)
	if err != nil {
		return "", err
	}
	by := c.g.handler
	if !by.CanCreateScoped(ctx) {
		return "", denied(ctx)
	}
	body, err := c.g.body(t)
	if err != nil {
		return "", err
	}
	row, err := by.CreateOne(ctx, body)
	if err != nil {
		return "", &refused{err, by, body}
	}
	return fmt.Sprint(row[by.WireKey(c.g.key)]), nil
}

// Update changes rows of the entity its `of` tag names as PATCH does for the
// caller. T has one field per column; a nil pointer leaves its column as stored.
type Update[T any] struct{ lent }

// Row writes t to the row id names.
func (u Update[T]) Row(ctx context.Context, id string, t T) error {
	ctx, _, err := u.use(ctx)
	if err != nil {
		return err
	}
	by := u.g.handler
	if !by.CanUpdateRecordScoped(ctx, id) {
		return denied(ctx)
	}
	body, err := u.g.body(t)
	if err != nil {
		return err
	}
	if _, err := by.UpdateOne(ctx, id, body); err != nil {
		return &refused{err, by, body}
	}
	return nil
}

func (g *grant) body(t any) (map[string]any, error) {
	body, v := map[string]any{}, reflect.ValueOf(t)
	for i, column := range g.columns {
		f := v.Field(i)
		if k := f.Kind(); (k == reflect.Pointer || k == reflect.Interface) && f.IsNil() {
			continue
		}
		body[column] = f.Interface()
	}
	return crud.MarshalEntity(body)
}
