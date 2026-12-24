// Package needs is a trial in which a hook, a page, an action or a job lists what it may
// touch as the fields of its second parameter, and the compiler refuses the rest.
package needs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

var (
	// ErrNotLent is returned by a capability no call was given, such as a zero value.
	ErrNotLent = errors.New("needs: this capability was not lent by a call")
	// ErrOver is returned by a capability used after its call returned.
	ErrOver = errors.New("needs: the call this capability was lent to has returned")
)

// Host is what New uses of an app; *framework.App satisfies it.
type Host[O any] interface {
	entityHost
	InTx(ctx context.Context, fn func(context.Context, *sql.Tx) error, opts ...O) error
}

type entityHost interface {
	HookRegistry(entity string) *hook.HookRegistry
	CrudHandler(entity string) (*crud.CrudHandler, error)
	EntityCRUDMounted(*entity.Entity) bool
	EntityReadOnlyMounted(*entity.Entity) bool
}

// App registers functions whose second parameter is their row of needs.
type App struct {
	host     entityHost
	inTx     func(context.Context, func(context.Context) error) error
	db       *sql.DB
	entities entity.Registry

	mu      sync.Mutex
	sites   []*site
	queue   Queue
	senders []sender
}

// New returns an App over host, its DB and its Registry. Pass its Check to the host's WithSeed.
func New[O any](host Host[O], pool *sql.DB, entities entity.Registry) *App {
	return &App{host: host, db: pool, entities: entities,
		inTx: func(ctx context.Context, fn func(context.Context) error) error {
			return host.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) })
		}}
}

const (
	kindHook   = "hook"
	kindPage   = "page"
	kindAction = "action"
	kindJob    = "job"

	verbRead     = "read"
	verbReadAs   = "read as caller"
	verbWrite    = "write"
	verbCreateAs = "create as caller"
	verbUpdateAs = "update as caller"
	verbEnqueue  = "enqueue"
	verbSend     = "send"
)

// Effect is one thing a row lets its function do.
type Effect struct {
	Verb    string   `json:"verb"` // "read", "write", "enqueue", "send", or "read", "create" or "update as caller"
	Table   string   `json:"table,omitempty"`
	Columns []string `json:"columns,omitempty"` // what a write may set
	To      string   `json:"to,omitempty"`      // the job, or where a message goes
	With    string   `json:"with"`              // the Go type that names it
	Then    []string `json:"then,omitempty"`    // what it sets off: the job, or the entity's write hooks
}

func (e Effect) String() string {
	verb, as := strings.CutSuffix(e.Verb, " as caller")
	text := verb + " " + e.Table + e.To
	if as {
		text += " as its caller"
	}
	return text + " through " + e.With
}

// Site is one function and everything it can reach.
type Site struct {
	Kind    string   `json:"kind"` // "after create", "after update", "after delete", "page", "action" or "job"
	Name    string   `json:"name"` // the entity, or the name it was registered with
	Func    string   `json:"func"`
	Effects []Effect `json:"effects"`
}

type site struct {
	Site
	kind  string // of the constants above
	row   reflect.Type
	plan  atomic.Pointer[[]grant]
	hook  hook.HookType
	takes reflect.Type // the payload of a job
	work  func(context.Context, []byte) error
	sends bool // a job that can Send, so it runs in no transaction
}

func (a *App) add(kind, name string, row reflect.Type, fn any) *site {
	s := &site{kind: kind, Site: Site{Kind: kind, Name: name, Func: funcName(fn)}, row: row}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sites = append(a.sites, s)
	return s
}

// Sites lists what each function can reach, once Check has passed.
func (a *App) Sites() []Site {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Site, 0, len(a.sites))
	for _, s := range a.sites {
		plan := s.plan.Load()
		if plan == nil {
			continue
		}
		site := s.Site
		for _, g := range *plan {
			for _, e := range g.effects {
				e.Columns, e.Then = slices.Clone(e.Columns), a.then(g.entity, e)
				site.Effects = append(site.Effects, e)
			}
		}
		out = append(out, site)
	}
	return out
}

var errNoIntrospection = errors.New("needs: the app's introspection tools are off")

// introspects reports whether the framework's own app_routes is on server. An app may bring a tool of that name, so
// the function that answers it decides.
func introspects(server *mcp.Server) bool {
	return slices.ContainsFunc(server.ListTools(), func(t mcp.Tool) bool {
		return t.Name == "app_routes" && strings.HasPrefix(funcName(t.Handler), "github.com/DonaldMurillo/gofastr/framework.(*App).")
	})
}

func funcName(fn any) string { return runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name() }

// AddTool registers the read-only app_needs tool, which returns Sites. It is one of the app's introspection tools:
// without framework.WithMCPIntrospection or the dev loop, no caller sees it.
func (a *App) AddTool(server *mcp.Server) error {
	return server.RegisterTool("app_needs",
		"List what each hook, page, action and job registered through needs can read, write, queue and send, and what that sets off.",
		map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return map[string]any{"sites": a.Sites()}, nil },
		mcp.WithAnnotations(mcp.Annotations{ReadOnlyHint: mcp.Bool(true)}),
		mcp.WithToolGate(func(context.Context) error {
			if !introspects(server) {
				return errNoIntrospection
			}
			return nil
		}))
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
	s := a.add(kindHook, entity, reflect.TypeFor[N](), fn)
	s.Kind, s.hook = kind, on
	a.host.HookRegistry(entity).RegisterHook(on, func(ctx context.Context, data any) error {
		c, row, err := changeOf[T](ctx, entity, data)
		if err != nil {
			return fmt.Errorf("needs: %s %s: %w", kind, entity, err)
		}
		_, err = run(a, s, &scope{ctx: ctx, entity: entity, id: c.ID, row: row}, func(ctx context.Context, n N) (struct{}, error) {
			return struct{}{}, fn(ctx, n, c)
		})
		return err
	})
}

func changeOf[T any](ctx context.Context, entity string, data any) (c Change[T], row map[string]any, err error) {
	c.Move = crud.TransitionFromContext(ctx)
	if was, ok := crud.AuditPreImageAs[T](ctx); ok {
		c.Was = &was
	}
	switch v := data.(type) {
	case string:
		c.ID = v
	case map[string]any:
		row = v
		if id, ok := crud.AuditRecordIDFor(ctx, entity); ok {
			c.ID = id
		} else {
			c.ID, _ = v["id"].(string) // a hook run by hand
		}
		err = crud.UnmarshalEntity(v, &c.Row)
	default:
		err = fmt.Errorf("the hook's data is a %T, want a row or an id", data)
	}
	if err == nil && c.ID == "" {
		err = errors.New("nothing says which row this is")
	}
	return c, row, err
}

// Page binds fn to its row and returns what a screen's Load, a tab or an
// http.Handler calls. A page's row may not write.
func (a *App) Page[N, I, O any](name string, fn func(context.Context, N, I) (O, error)) func(context.Context, I) (O, error) {
	s := a.add(kindPage, name, reflect.TypeFor[N](), fn)
	return func(ctx context.Context, in I) (O, error) {
		return run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (O, error) { return fn(ctx, n, in) })
	}
}

type scope struct {
	ctx  context.Context
	app  *App
	site *site

	mu      sync.RWMutex // read-locked while a capability is at work
	over    bool
	writing sync.Mutex
	failed  error // the first write that failed; set under both locks

	entity, id string
	row        map[string]any
}

func (s *scope) end() (failed error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over = true
	return s.failed
}

func run[N, O any](a *App, s *site, sc *scope, fn func(context.Context, N) (O, error)) (out O, err error) {
	var row N
	plan := s.plan.Load()
	if plan == nil {
		return out, fmt.Errorf("needs: %s %s has not passed Check; give App.Check to the host's WithSeed", s.Kind, s.Name)
	}
	sc.app, sc.site = a, s
	defer func() {
		if failed := sc.end(); err == nil {
			err = failed
		}
	}()
	v := reflect.ValueOf(&row).Elem()
	for i := range *plan {
		g := &(*plan)[i]
		v.FieldByIndex(g.field).Addr().Interface().(capability).lend(sc, g)
	}
	return fn(db.WithoutTx(sc.ctx), row)
}

// stored puts what a Set wrote into the row the response is made from, which has no key for a hidden column.
func (s *scope) stored(g *grant, id string, values []any) {
	if s.entity != g.entity || s.id != id {
		return
	}
	for i, column := range g.columns {
		key := g.handler.WireKey(column)
		if _, shown := s.row[key]; shown {
			s.row[key] = values[i]
		}
	}
}

// callContext is canceled with the context the caller passes and takes every value from the call.
type callContext struct {
	context.Context
	call context.Context
}

func (c callContext) Value(key any) any { return c.call.Value(key) }
