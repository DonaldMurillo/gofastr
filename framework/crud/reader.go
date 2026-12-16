package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/event"
)

// Reader reads one entity as the caller on its context would see it over
// GET: every method runs the route's gates (sign-in unless Public,
// Access.Read, owner, tenant), then the read with ReadScope, soft delete,
// the Before hooks, masks and the After hooks. It reads through the
// transaction on its context, if any. Build one per request with
// CrudHandler.Reader or App.Reader.
type Reader struct {
	ch  *CrudHandler
	ctx context.Context
}

type scopedReaderKey struct{}

// inScopedReader reports whether ctx belongs to a Reader's read.
func inScopedReader(ctx context.Context) bool {
	v, _ := ctx.Value(scopedReaderKey{}).(bool)
	return v
}

// Reader returns a Reader of this entity for the caller on ctx. It works
// whether or not the entity's CRUD routes are mounted.
func (ch *CrudHandler) Reader(ctx context.Context) *Reader {
	return &Reader{ch: ch, ctx: context.WithValue(WithReadHooks(ctx), scopedReaderKey{}, true)}
}

// listGate is the list route's gate: an error wrapping ErrForbidden when it
// refuses the caller.
func (r *Reader) listGate(op string) error {
	if r.ch.scopeGate(r.ctx, opRead, "") != nil {
		return fmt.Errorf("%s %s: %w", op, r.ch.Entity.GetName(), ErrForbidden)
	}
	return nil
}

// Get returns record id with the named includes as GET /<entity>/{id}
// returns it. A missing record and one the caller may not read answer the
// same not-found error (IsNotFound).
func (r *Reader) Get(id string, includes ...string) (map[string]any, error) {
	if r.ch.scopeGate(r.ctx, opRead, id) != nil {
		return nil, errNotFound
	}
	if err := r.checkIncludes(includes); err != nil {
		return nil, err
	}
	return r.ch.GetOne(r.ctx, id, includes)
}

// checkIncludes refuses includes whose target or registered pivot the
// caller may not read, as ?include= does on a route.
func (r *Reader) checkIncludes(includes []string) error {
	if len(includes) == 0 {
		return nil
	}
	nodes, err := buildIncludeNodesFromNames(r.ch.Entity, r.ch.Registry, includes)
	if err != nil {
		return err
	}
	return r.ch.checkIncludeReadable(r.ctx, nodes)
}

// List returns the rows opts selects as GET /<entity> returns them. A
// caller the list route refuses gets an error wrapping ErrForbidden.
func (r *Reader) List(opts ListOptions) ([]map[string]any, error) {
	if err := r.listGate("List"); err != nil {
		return nil, err
	}
	if err := r.checkIncludes(opts.Includes); err != nil {
		return nil, err
	}
	return r.ch.ListAll(r.ctx, opts)
}

// Count counts the rows List would return for opts, ignoring Limit and
// Offset.
func (r *Reader) Count(opts ListOptions) (int, error) {
	if err := r.listGate("Count"); err != nil {
		return 0, err
	}
	if err := r.checkIncludes(opts.Includes); err != nil {
		return 0, err
	}
	return r.ch.CountAll(r.ctx, opts)
}

// Exists reports whether List would return any row for opts, ignoring
// Limit and Offset.
func (r *Reader) Exists(opts ListOptions) (bool, error) {
	if err := r.listGate("Exists"); err != nil {
		return false, err
	}
	if err := r.checkIncludes(opts.Includes); err != nil {
		return false, err
	}
	qb, err := r.ch.countSelect(r.ctx, "Exists", opts)
	if err != nil {
		return false, err
	}
	inner, args := qb.Build()
	var one int
	err = r.ch.conn(r.ctx).QueryRowContext(r.ctx, "SELECT 1 WHERE EXISTS ("+inner+")", args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ProjectEvent returns a lifecycle event of this entity as Get would show
// its record to the caller, as CrudHandler.ProjectEvent does, whether or
// not the entity's routes are mounted. It refuses an event that is not a
// lifecycle event of this entity at this version.
func (r *Reader) ProjectEvent(ev event.Event) (event.Event, bool) {
	switch ev.Type {
	case event.EntityCreated, event.EntityUpdated, event.EntityDeleted:
	default:
		return ev, false
	}
	data, _ := ev.Data.(map[string]any)
	name, _ := data[eventKeyEntity].(string)
	if name != r.ch.Entity.GetName() || eventVersion(data) != r.ch.Entity.Version {
		return ev, false
	}
	return r.ch.ProjectEvent(hookCtx(r.ctx), ev)
}
