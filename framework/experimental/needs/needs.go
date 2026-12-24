// Package needs is a trial in which a hook or a page lists what it may touch
// as the fields of its second parameter, and the compiler refuses the rest.
package needs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

var (
	// ErrNotLent is returned by a capability no call was given, such as a zero value.
	ErrNotLent = errors.New("needs: this capability was not lent by a call")
	// ErrOver is returned by a capability used after its call returned.
	ErrOver = errors.New("needs: the call this capability was lent to has returned")
)

// Host is what New uses of an app; *framework.App satisfies it.
type Host interface {
	HookRegistry(entity string) *hook.HookRegistry
	CrudHandler(entity string) (*crud.CrudHandler, error)
}

// App registers hooks and pages whose second parameter is their row of needs.
type App struct {
	host     Host
	db       *sql.DB
	entities entity.Registry

	mu    sync.Mutex
	sites []*site
}

// New returns an App over host, its DB and its Registry. Pass its Check to the host's WithSeed.
func New(host Host, pool *sql.DB, entities entity.Registry) *App {
	return &App{host: host, db: pool, entities: entities}
}

// Effect is one thing a row lets its function do.
type Effect struct {
	Verb    string   `json:"verb"` // "read", "read as caller" or "write"
	Table   string   `json:"table"`
	Columns []string `json:"columns,omitempty"` // what a write may set
	With    string   `json:"with"`              // the Go type that names it
}

// Site is one hook or page and everything it can reach.
type Site struct {
	Kind    string   `json:"kind"` // "after create", "after update", "after delete" or "page"
	Name    string   `json:"name"` // the entity, or the page's name
	Func    string   `json:"func"`
	Effects []Effect `json:"effects"`
}

type site struct {
	Site
	row  reflect.Type
	plan atomic.Pointer[[]grant]
}

func (a *App) add(kind, name string, row reflect.Type, fn any) *site {
	s := &site{Site: Site{Kind: kind, Name: name, Func: runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()}, row: row}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sites = append(a.sites, s)
	return s
}

// Sites lists what each hook and page can reach, once Check has passed.
func (a *App) Sites() []Site {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Site, 0, len(a.sites))
	for _, s := range a.sites {
		if s.plan.Load() == nil {
			continue
		}
		site := s.Site
		site.Effects = slices.Clone(s.Effects)
		out = append(out, site)
	}
	return out
}

// AddTool registers the read-only app_needs tool, which returns Sites.
func (a *App) AddTool(server *mcp.Server) error {
	return server.RegisterTool("app_needs",
		"List what each hook and page registered through needs can read and write, by table and column.",
		map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return map[string]any{"sites": a.Sites()}, nil },
		mcp.WithAnnotations(mcp.Annotations{ReadOnlyHint: mcp.Bool(true)}))
}

// Change is the write an After hook runs on, decoded into T by its json tags.
type Change[T any] struct {
	ID   string
	Row  T      // the row as written; after a delete, the zero T
	Was  *T     // the row before, nil on a create
	Move string // the state move's key, empty for any other write
}

// AfterCreate runs fn in the transaction that inserted the row.
func (a *App) AfterCreate[N, T any](entity string, fn func(context.Context, N, Change[T]) error) {
	a.after(hook.AfterCreate, "after create", entity, fn)
}

// AfterUpdate runs fn in the transaction that updated the row.
func (a *App) AfterUpdate[N, T any](entity string, fn func(context.Context, N, Change[T]) error) {
	a.after(hook.AfterUpdate, "after update", entity, fn)
}

// AfterDelete runs fn in the transaction that deleted the row.
func (a *App) AfterDelete[N, T any](entity string, fn func(context.Context, N, Change[T]) error) {
	a.after(hook.AfterDelete, "after delete", entity, fn)
}

func (a *App) after[N, T any](on hook.HookType, kind, entity string, fn func(context.Context, N, Change[T]) error) {
	s := a.add(kind, entity, reflect.TypeFor[N](), fn)
	a.host.HookRegistry(entity).RegisterHook(on, func(ctx context.Context, data any) error {
		c, row, err := changeOf[T](ctx, data)
		if err != nil {
			return fmt.Errorf("needs: %s %s: %w", kind, entity, err)
		}
		_, err = run(a, s, &scope{ctx: ctx, entity: entity, id: c.ID, row: row}, func(ctx context.Context, n N) (struct{}, error) {
			return struct{}{}, fn(ctx, n, c)
		})
		return err
	})
}

func changeOf[T any](ctx context.Context, data any) (c Change[T], row map[string]any, err error) {
	c.Move = crud.TransitionFromContext(ctx)
	if was, ok := crud.AuditPreImageAs[T](ctx); ok {
		c.Was = &was
	}
	switch v := data.(type) {
	case string:
		c.ID = v
	case map[string]any:
		row = v
		c.ID, _ = v["id"].(string)
		err = crud.UnmarshalEntity(v, &c.Row)
	default:
		err = fmt.Errorf("the hook's data is a %T, want a row or an id", data)
	}
	if err == nil && c.ID == "" {
		err = errors.New("the row carries no string id")
	}
	return c, row, err
}

// Page binds fn to its row and returns what a screen's Load, a tab or an
// http.Handler calls. A page's row may not write.
func (a *App) Page[N, I, O any](name string, fn func(context.Context, N, I) (O, error)) func(context.Context, I) (O, error) {
	s := a.add("page", name, reflect.TypeFor[N](), fn)
	return func(ctx context.Context, in I) (O, error) {
		return run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (O, error) { return fn(ctx, n, in) })
	}
}

// scope is one call. Every capability in its row points at it.
type scope struct {
	ctx  context.Context
	db   *sql.DB
	site *site
	over atomic.Bool

	entity, id string
	row        map[string]any
}

func run[N, O any](a *App, s *site, sc *scope, fn func(context.Context, N) (O, error)) (O, error) {
	var row N
	plan := s.plan.Load()
	if plan == nil {
		var none O
		return none, fmt.Errorf("needs: %s %s has not passed Check; give App.Check to the host's WithSeed", s.Kind, s.Name)
	}
	sc.db, sc.site = a.db, s
	defer sc.over.Store(true)
	v := reflect.ValueOf(&row).Elem()
	for i := range *plan {
		g := &(*plan)[i]
		v.FieldByIndex(g.field).Addr().Interface().(capability).lend(sc, g)
	}
	return fn(db.WithoutTx(sc.ctx), row)
}

// stored puts what a write set back into the payload the response is made from.
func (s *scope) stored(entity, id string, columns []string, values []any) {
	if s.row == nil || s.entity != entity || s.id != id {
		return
	}
	for i, column := range columns {
		key := casing.ToCamel(column)
		if _, ok := s.row[key]; !ok {
			key = column
		}
		s.row[key] = values[i]
	}
}

// callContext is canceled with the context the caller passes and takes every value from the call.
type callContext struct {
	context.Context
	call context.Context
}

func (c callContext) Value(key any) any { return c.call.Value(key) }
