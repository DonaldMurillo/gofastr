package needs

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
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

// The reasons package crud gives and does not export.
var (
	reasonTenantRequired = i18n.Define("error.tenant_required", "tenant context required for multi-tenant entity")
	reasonOpRefused      = i18n.Define("error.operation_refused", "access denied: this entity declares no permission for the operation")
)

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
	case errors.Is(err, crud.ErrForbidden):
		return denied(ctx)
	case crud.IsNotFound(err):
		return handler.WrapError(http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound), err)
	}
	return err
}

func (r *refused) answer(ctx context.Context) error {
	status, text, fields := r.by.Refusal(ctx, r.error, r.sent)
	out := says(ctx, status, text, r, phrased(r.error), schema.Violation{Reason: handler.ReasonValidationFailed})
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

// says rebuilds what a route answered from its text, so the caller can still send it in another language.
func says(ctx context.Context, status int, text string, err error, reasons ...schema.Violation) *handler.Error {
	out := &handler.Error{Code: status, Err: err}
	for _, why := range append(reasons, schema.Violation{Reason: i18n.StatusPhrase(status)}) {
		if out.Reason.IsZero() && why.Text(ctx) == text {
			out.Reason, out.Params = why.Reason, why.Params
		}
	}
	if out.Reason.IsZero() {
		out.Message = text //gofastr:allow(rawtext) the entity's own route sends this text, and nothing gives a phrase for it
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

type recorder struct {
	bytes.Buffer
	header http.Header
	status int
}

func (r *recorder) Header() http.Header    { return r.header }
func (r *recorder) WriteHeader(status int) { r.status = status }

// gate returns nil when the caller may create, or update id, and otherwise what
// the entity's own route says. A route's gate runs before anything reads the
// request, and one that has opened since finds no body to write.
func (g *grant) gate(ctx context.Context, id string) error {
	by, set := g.handler, g.handler.Entity.Config.Exposure.Access
	may, route, permission := by.CanCreateScoped, by.Create, set.Create
	if g.effects[0].Verb == verbUpdateAs {
		may = func(ctx context.Context) bool { return by.CanUpdateRecordScoped(ctx, id) }
		route, permission = by.Update, set.Update
	}
	if !access.ScopeAllows(ctx, access.Permission(g.table+":write")) {
		return denied(ctx)
	}
	if may(ctx) {
		return nil
	}
	r := (&http.Request{Body: http.NoBody}).WithContext(ctx)
	r.SetPathValue("id", id)
	w := &recorder{header: http.Header{}}
	route()(w, r)
	var said struct{ Error string }
	if err := jsonexact.Unmarshal(w.Bytes(), &said); err != nil {
		return errors.Join(err, denied(ctx))
	}
	return says(ctx, w.status, said.Error, crud.ErrForbidden, schema.Violation{Reason: handler.ReasonAuthenticationRequired},
		schema.Violation{Reason: reasonTenantRequired}, schema.Violation{Reason: reasonOpRefused},
		schema.Violation{Reason: handler.ReasonMissingPermission, Params: map[string]any{"permission": permission}})
}

// asCaller runs do past the gate and under the read hooks a request meets.
func (l lent) asCaller(ctx context.Context, id string, t any, do func(context.Context, map[string]any) error) error {
	return l.write(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if err := l.g.gate(ctx, id); err != nil {
			return err
		}
		body, err := l.g.body(t)
		if err != nil {
			return err
		}
		if err := do(crud.WithReadHooks(ctx), body); err != nil {
			return &refused{err, l.g.handler, body}
		}
		return nil
	})
}

// Create adds rows to the entity its `of` tag names as POST does for the
// caller: the same access rules, validation, hooks and events. T has one
// field per column; a nil pointer is left out.
type Create[T any] struct {
	_ [0]*Create[T]
	lent
}

// Row adds t and returns its id.
func (c Create[T]) Row(ctx context.Context, t T) (id string, err error) {
	err = c.asCaller(ctx, "", t, func(ctx context.Context, body map[string]any) error {
		row, err := c.g.handler.CreateOne(ctx, body)
		if err == nil {
			id = fmt.Sprint(row[c.g.handler.WireKey(c.g.key)])
		}
		return err
	})
	return id, err
}

// Update changes rows of the entity its `of` tag names as PATCH does for the
// caller. T has one field per column; a nil pointer leaves its column as stored.
type Update[T any] struct {
	_ [0]*Update[T]
	lent
}

// Row writes t to the row id names.
func (u Update[T]) Row(ctx context.Context, id string, t T) error {
	return u.asCaller(ctx, id, t, func(ctx context.Context, body map[string]any) error {
		_, err := u.g.handler.UpdateOne(ctx, id, body)
		return err
	})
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
