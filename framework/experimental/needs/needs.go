// Package needs is a trial in which a hook, a page, an action or a job lists what it may
// touch as the fields of its second parameter, and the compiler refuses the rest.
package needs

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

var (
	// ErrNotLent is returned by a capability no call was given, such as a zero value.
	ErrNotLent = errors.New("needs: this capability was not lent by a call")
	// ErrOver is returned by a capability used after its call returned.
	ErrOver = errors.New("needs: the call this capability was lent to has returned")

	errNoIntrospection   = errors.New("needs: the app's introspection tools are off")
	errNoTx              = errors.New("needs: this needs the transaction of a hook, an action or a job that sends nothing")
	reasonTenantRequired = i18n.Define("error.tenant_required", "tenant context required for multi-tenant entity")
	reasonOpRefused      = i18n.Define("error.operation_refused", "access denied: this entity declares no permission for the operation")
)

const (
	kindHook, kindPage, kindAction, kindJob = "hook", "page", "action", "job"

	verbRead     = "read"
	verbReadAs   = "read as caller"
	verbWrite    = "write"
	verbCreateAs = "create as caller"
	verbUpdateAs = "update as caller"
	verbEnqueue  = "enqueue"
	verbSend     = "send"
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
	mu       sync.Mutex
	sites    []*site
	queue    Queue
	senders  []sender
}

// New returns an App over host, its DB and its Registry. Pass its Check to the host's WithSeed.
func New[O any](host Host[O], pool *sql.DB, entities entity.Registry) *App {
	return &App{host: host, db: pool, entities: entities, inTx: func(ctx context.Context, fn func(context.Context) error) error {
		return host.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) })
	}}
}

// Effect is one thing a row lets its function do.
type Effect struct {
	// "read", "write", "enqueue", "send", or "read", "create" or "update as caller"
	Verb    string   `json:"verb"`
	Table   string   `json:"table,omitempty"`
	Columns []string `json:"columns,omitempty"`
	To      string   `json:"to,omitempty"`
	With    string   `json:"with"`
	Then    []string `json:"then,omitempty"`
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
	// "after create", "after update", "after delete", "page", "action" or "job"
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Func    string   `json:"func"`
	Effects []Effect `json:"effects"`
}

type site struct {
	Site
	kind  string
	row   reflect.Type
	plan  atomic.Pointer[[]grant]
	hook  hook.HookType
	takes reflect.Type
	work  func(context.Context, []byte) error
	sends bool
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

func funcName(fn any) string { return runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name() }

func introspects(server *mcp.Server) bool {
	return slices.ContainsFunc(server.ListTools(), func(t mcp.Tool) bool {
		return t.Name == "app_routes" && strings.HasPrefix(funcName(t.Handler), "github.com/DonaldMurillo/gofastr/framework.")
	})
}

// AddTool registers the read-only app_needs tool, which returns Sites.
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
	ID string
	// the row as written; after a delete, the zero T
	Row T
	// the row before, nil on a create
	Was *T
	// the state move's key, empty for any other write
	Move string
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
			c.ID, _ = v["id"].(string)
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

// Action binds fn to its row and returns what a route that writes calls.
func (a *App) Action[N, I, O any](name string, fn func(context.Context, N, I) (O, error)) func(context.Context, I) (O, error) {
	s := a.add(kindAction, name, reflect.TypeFor[N](), fn)
	return func(ctx context.Context, in I) (O, error) {
		var out O
		if err := a.inTx(ctx, func(ctx context.Context) (err error) {
			out, err = run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (O, error) { return fn(ctx, n, in) })
			return err
		}); err != nil {
			var none O
			return none, answer(ctx, err)
		}
		return out, nil
	}
}

// Refuse is the error an action returns to answer with status and why.
func Refuse(status int, why i18n.Phrase, params ...map[string]any) error {
	return handler.Fail(status, why, params...)
}

type scope struct {
	ctx        context.Context
	app        *App
	site       *site
	mu         sync.RWMutex
	over       bool
	writing    sync.Mutex
	failed     error
	entity, id string
	row        map[string]any
}

func (s *scope) end() error {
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

func (s *scope) stored(g *grant, id string, values []any) {
	if s.entity != g.entity || s.id != id {
		return
	}
	for i, column := range g.columns {
		if key := g.handler.WireKey(column); s.row != nil {
			if _, shown := s.row[key]; shown {
				s.row[key] = values[i]
			}
		}
	}
}

type callContext struct {
	context.Context
	call context.Context
}

func (c callContext) Value(key any) any { return c.call.Value(key) }

type capability interface {
	plan(c *checker, tag reflect.StructTag) (grant, error)
	lend(*scope, *grant)
}

type grant struct {
	field      []int
	effects    []Effect
	stmt       string
	into       []int
	open       []*hook.HookRegistry
	entity     string
	handler    *crud.CrudHandler
	includes   []string
	table, key string
	columns    []string
	exact      []bool
	send       func(context.Context, any) error
}

type lent struct {
	s *scope
	g *grant
}

func (l *lent) lend(s *scope, g *grant) { l.s, l.g = s, g }

func (l lent) use(ctx context.Context, do func(context.Context, db.Executor) error) error {
	if l.s == nil {
		return ErrNotLent
	}
	l.s.mu.RLock()
	defer l.s.mu.RUnlock()
	if l.s.over {
		return fmt.Errorf("%w: %s %s", ErrOver, l.s.site.Kind, l.s.site.Name)
	}
	ctx = callContext{ctx, l.s.ctx}
	if tx, ok := db.TxFromContext(ctx); ok {
		return do(ctx, tx)
	}
	return do(ctx, l.s.app.db)
}

func (l lent) write(ctx context.Context, do func(context.Context, *sql.Tx) error) error {
	return l.use(ctx, func(ctx context.Context, _ db.Executor) (err error) {
		l.s.writing.Lock()
		defer l.s.writing.Unlock()
		if tx, ok := db.TxFromContext(ctx); ok {
			err = do(ctx, tx)
		} else {
			err = errNoTx
		}
		if l.s.failed == nil {
			l.s.failed = err
		}
		return err
	})
}

// Statement is a struct with one field per result column.
type Statement interface{ SQL() string }

// Query runs R's statement as the server: no owner, tenant or access rule applies.
type Query[R Statement] struct {
	_ [0]*Query[R]
	lent
}

// All returns every row.
func (q Query[R]) All(ctx context.Context, args ...any) (rows []R, err error) {
	return rows, q.each(ctx, args, func(r R) bool { rows = append(rows, r); return true })
}

// One returns the first row; found is false when there is none.
func (q Query[R]) One(ctx context.Context, args ...any) (row R, found bool, err error) {
	return row, found, q.each(ctx, args, func(r R) bool { row, found = r, true; return false })
}

func (q Query[R]) each(ctx context.Context, args []any, more func(R) bool) error {
	return q.use(ctx, func(ctx context.Context, exec db.Executor) error {
		if slices.ContainsFunc(q.g.open, readHooked) {
			return fmt.Errorf("needs: %s: a read hook added since Check decides who sees its rows; use needs.Read", reflect.TypeFor[R]())
		}
		rows, err := exec.QueryContext(ctx, q.g.stmt, args...)
		if err != nil {
			return fmt.Errorf("needs: %s: %w", reflect.TypeFor[R](), err)
		}
		defer rows.Close()
		dest := make([]any, len(q.g.into))
		for rows.Next() {
			var r R
			v := reflect.ValueOf(&r).Elem()
			for i, field := range q.g.into {
				dest[i] = v.Field(field).Addr().Interface()
			}
			if err := rows.Scan(dest...); err != nil {
				return fmt.Errorf("needs: %s: %w", reflect.TypeFor[R](), err)
			}
			if !more(r) {
				return nil
			}
		}
		return rows.Err()
	})
}

// Set writes only the columns C's fields name, on the entity its `of` tag names.
type Set[C any] struct {
	_ [0]*Set[C]
	lent
}

func (g *grant) exec(ctx context.Context, tx *sql.Tx, stmt string, args []any) (bool, error) {
	res, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		return false, fmt.Errorf("needs: write %s: %w", g.table, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Lock holds the row until the transaction ends; found is false when there is none.
func (w Set[C]) Lock(ctx context.Context, id string) (found bool, err error) {
	return found, w.write(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		col := query.QuoteFolded(w.g.columns[0])
		found, err = w.g.exec(ctx, tx, "UPDATE "+query.QuoteFolded(w.g.table)+" SET "+col+" = "+col+" WHERE "+query.QuoteFolded(w.g.key)+" = $1", []any{id})
		return err
	})
}

// Row writes c to the row id names.
func (w Set[C]) Row(ctx context.Context, id string, c C) error {
	return w.write(ctx, func(ctx context.Context, tx *sql.Tx) error { return w.set(ctx, tx, id, c) })
}

func (w Set[C]) set(ctx context.Context, tx *sql.Tx, id string, c C) error {
	v, values, update := reflect.ValueOf(c), make([]any, len(w.g.columns)), query.Update(w.g.table)
	for i, column := range w.g.columns {
		f := v.Field(i)
		if _, own := f.Interface().(driver.Valuer); f.Kind() == reflect.Pointer && !f.IsNil() && !own {
			f = f.Elem()
		}
		if f.Kind() != reflect.Pointer || !f.IsNil() {
			values[i] = f.Interface()
		}
		if w.g.exact[i] && values[i] != nil {
			if why, refused := schema.SQLiteDecimalRefusal("", f.String()); refused {
				return crud.NewValidationError(map[string][]schema.Violation{column: {why}})
			}
		}
		update.Set(column, values[i])
	}
	stmt, args := update.Where(query.QuoteFolded(w.g.key)+" = $1", id).Build()
	found, err := w.g.exec(ctx, tx, stmt, args)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("needs: %s has no row %q to write", w.g.table, id)
	}
	w.s.stored(w.g, id, values)
	return nil
}

// Read reads the entity its `of` tag names as GET shows it to the caller.
type Read[T any] struct {
	_ [0]*Read[T]
	lent
}

// One returns the row id names; crud.IsNotFound reports one the caller cannot see.
func (r Read[T]) One(ctx context.Context, id string) (row T, err error) {
	return row, r.use(ctx, func(ctx context.Context, _ db.Executor) error {
		m, err := r.g.handler.Reader(ctx).Get(id, r.g.includes...)
		if err != nil {
			return err
		}
		return crud.UnmarshalEntity(m, &row)
	})
}

// Create adds rows to the entity its `of` tag names as POST does for the caller.
type Create[T any] struct {
	_ [0]*Create[T]
	lent
}

// Row adds t and returns its id.
func (c Create[T]) Row(ctx context.Context, t T) (id string, err error) {
	return id, c.asCaller(ctx, "", t, func(ctx context.Context, body map[string]any) error {
		row, err := c.g.handler.CreateOne(ctx, body)
		if err == nil {
			id = fmt.Sprint(row[c.g.handler.WireKey(c.g.key)])
		}
		return err
	})
}

// Update changes rows of the entity its `of` tag names as PATCH does for the caller.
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
	if r, ok := errors.AsType[*refused](err); ok {
		return r.answer(ctx)
	}
	if ve, ok := errors.AsType[*crud.ValidationError](err); ok {
		return &handler.Error{Code: http.StatusBadRequest, Reason: handler.ReasonValidationFailed, Violations: ve.Fields(), Err: err}
	}
	if errors.Is(err, crud.ErrForbidden) {
		return denied(ctx)
	}
	if crud.IsNotFound(err) {
		return handler.WrapError(http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound), err)
	}
	return err
}

func (r *refused) answer(ctx context.Context) error {
	status, text, fields := r.by.Refusal(ctx, r.error, r.sent)
	var ph schema.Violation
	if p, ok := errors.AsType[i18n.Phrased](r.error); ok {
		ph.Reason, ph.Params = p.Phrased()
	}
	out := says(ctx, status, text, r, ph, schema.Violation{Reason: handler.ReasonValidationFailed})
	if len(fields) > 0 {
		named := r.violations()
		for key, texts := range fields {
			if named[key] == nil {
				named[key] = unnamed(ctx, texts)
			}
		}
		out.Violations = named
	}
	return out
}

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

func (r *refused) violations() map[string][]schema.Violation {
	var byColumn map[string][]schema.Violation
	if own, ok := errors.AsType[*handler.Error](r.error); ok {
		byColumn = own.Violations
	} else if ve, ok := errors.AsType[*crud.ValidationError](r.error); ok {
		byColumn = ve.Fields()
	}
	out := make(map[string][]schema.Violation, len(byColumn))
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
	return says(ctx, w.status, said.Error, crud.ErrForbidden,
		schema.Violation{Reason: handler.ReasonAuthenticationRequired},
		schema.Violation{Reason: reasonTenantRequired},
		schema.Violation{Reason: reasonOpRefused},
		schema.Violation{Reason: handler.ReasonMissingPermission, Params: map[string]any{"permission": permission}})
}

// Queued is a job on its way to the queue.
type Queued struct {
	Name    string
	Payload []byte
	Key     string
	Caller  string
}

// Keyed is a payload that is queued once: a second one with the Key of one still waiting is dropped.
type Keyed interface{ Key() string }

// Queue is what carries jobs; the app writes it over its own queue.
type Queue interface {
	// Put adds j in tx. A Key that is taken is not an error.
	Put(ctx context.Context, tx *sql.Tx, j Queued) error
	Run(name string, fn func(ctx context.Context, payload []byte) error)
}

// UseQueue sets the queue the app's jobs go through. Call it before Check.
func (a *App) UseQueue(q Queue) { a.queue = q }

// Job registers fn as the one function that runs a J, which Enqueue[J] adds under name.
func (a *App) Job[N, J any](name string, fn func(context.Context, N, J) error) {
	s := a.add(kindJob, name, reflect.TypeFor[N](), fn)
	s.takes = reflect.TypeFor[J]()
	s.work = func(ctx context.Context, payload []byte) error {
		var j J
		if err := jsonexact.Unmarshal(payload, &j); err != nil {
			return fmt.Errorf("needs: job %s: its payload: %w", name, err)
		}
		do := func(ctx context.Context) error {
			_, err := run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (struct{}, error) {
				return struct{}{}, fn(ctx, n, j)
			})
			return err
		}
		if s.sends {
			return do(ctx)
		}
		return a.inTx(ctx, do)
	}
}

// Enqueue adds a J for the job that takes it.
type Enqueue[J any] struct {
	_ [0]*Enqueue[J]
	lent
}

// Put adds j in the call's transaction, so the job runs only if that commits.
func (e Enqueue[J]) Put(ctx context.Context, j J) error {
	return e.write(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		q := Queued{Name: e.g.effects[0].To}
		if q.Payload, err = json.Marshal(j); err != nil {
			return err
		}
		if k, ok := any(&j).(Keyed); ok {
			q.Key = k.Key()
		}
		if id, ok := owner.Get(ctx); ok {
			q.Caller = fmt.Sprint(id)
		}
		return e.s.app.queue.Put(ctx, tx, q)
	})
}

type sender struct {
	takes reflect.Type
	to    string
	send  func(context.Context, any) error
}

// Sender registers fn as the one function that delivers an M.
func (a *App) Sender[M any](to string, fn func(context.Context, M) error) {
	a.senders = append(a.senders, sender{reflect.TypeFor[M](), to, func(ctx context.Context, m any) error { return fn(ctx, m.(M)) }})
}

// Send hands an M to the Sender that takes it.
type Send[M any] struct {
	_ [0]*Send[M]
	lent
}

// Now sends m.
func (s Send[M]) Now(ctx context.Context, m M) error {
	return s.use(ctx, func(ctx context.Context, _ db.Executor) error { return s.g.send(ctx, m) })
}
