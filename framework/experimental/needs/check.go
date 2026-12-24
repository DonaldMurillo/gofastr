package needs

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type checker struct {
	ctx      context.Context
	app      *App
	postgres bool
	stmts    map[reflect.Type]grant
	jobs     map[reflect.Type]string
	writer   map[string]reflect.Type
	owners   map[string][]*entity.Entity // by table
}

// Check reads every row, asks the database what each statement opens, and
// refuses what breaks a rule. Until it passes, no function runs.
func (a *App) Check(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.db == nil {
		return errors.New("needs: the app has no database")
	}
	dialect, err := migrate.DetectDialectStrictContext(ctx, a.db)
	if err != nil {
		return fmt.Errorf("needs: %w", err)
	}
	c := &checker{ctx: ctx, app: a, postgres: dialect == migrate.DialectPostgres, stmts: map[reflect.Type]grant{}, jobs: map[reflect.Type]string{}, writer: map[string]reflect.Type{}, owners: map[string][]*entity.Entity{}}
	for _, ent := range a.entities.AllSorted() {
		c.owners[ent.GetTable()] = append(c.owners[ent.GetTable()], ent)
	}
	plans, errs := make([][]grant, len(a.sites)), c.takers()
	for i, s := range a.sites {
		if err := c.site(s, &plans[i]); err != nil {
			errs = append(errs, fmt.Errorf("needs: %s %s (%s): %w", s.Kind, s.Name, s.Func, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	for i, s := range a.sites {
		c.passed(s, &plans[i])
	}
	return nil
}

func (c *checker) passed(s *site, plan *[]grant) {
	for i := range *plan {
		g := &(*plan)[i]
		s.sends = s.sends || g.send != nil
		if g.stmt != "" && (s.kind == kindPage || s.kind == kindAction) {
			for _, e := range g.effects {
				for _, ent := range c.owners[e.Table] {
					g.open = append(g.open, c.app.host.HookRegistry(ent.GetName()))
				}
			}
		}
	}
	s.plan.Store(plan)
	if s.work != nil {
		c.app.queue.Run(s.Name, s.work)
	}
}

// then names what e sets off. A hook registered past needs is named by its Go
// function, as nothing here knows what it reaches.
func (a *App) then(entity string, e Effect) (out []string) {
	var before, after hook.HookType
	switch e.Verb {
	case verbEnqueue:
		return []string{kindJob + " " + e.To}
	case verbCreateAs:
		before, after = hook.BeforeCreate, hook.AfterCreate
	case verbUpdateAs:
		before, after = hook.BeforeUpdate, hook.AfterUpdate
	default:
		return nil
	}
	for _, s := range a.sites {
		if s.kind == kindHook && s.hook == after && s.Name == entity {
			out = append(out, s.Kind+" "+s.Name)
		}
	}
	ours, registry := len(out), a.host.HookRegistry(entity)
	for _, fn := range append(registry.HooksFor(before), registry.HooksFor(after)...) {
		name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
		if ours > 0 && strings.HasPrefix(name, ourHooks) {
			ours--
			continue
		}
		out = append(out, "hook "+name)
	}
	return out
}

const ourHooks = "github.com/DonaldMurillo/gofastr/framework/experimental/needs.(*App).after"

func (c *checker) takers() (errs []error) {
	names := map[string]bool{}
	for _, s := range c.app.sites {
		if s.takes == nil {
			continue
		}
		if s.takes.Kind() != reflect.Struct {
			errs = append(errs, fmt.Errorf("needs: job %s: its payload %s is not a struct", s.Name, s.takes))
		} else if err := comesBack(s.takes, map[reflect.Type]bool{}); err != nil {
			errs = append(errs, fmt.Errorf("needs: job %s: %w", s.Name, err))
		}
		if other, taken := c.jobs[s.takes]; taken {
			errs = append(errs, fmt.Errorf("needs: %s is run by two jobs, %s and %s", s.takes, other, s.Name))
		}
		if names[s.Name] {
			errs = append(errs, fmt.Errorf("needs: two jobs are named %s", s.Name))
		}
		c.jobs[s.takes], names[s.Name] = s.Name, true
	}
	if len(names) > 0 && c.app.queue == nil {
		errs = append(errs, errors.New("needs: the app has jobs and no queue; give it one with UseQueue"))
	}
	return errs
}

func (c *checker) site(s *site, plan *[]grant) error {
	if s.row.Kind() != reflect.Struct {
		return fmt.Errorf("its row %s is not a struct", s.row)
	}
	if s.kind == kindHook {
		if _, err := c.app.host.CrudHandler(s.Name); err != nil {
			return err
		}
	}
	return errors.Join(c.fields(s.row, nil, plan), c.rules(s.kind, *plan))
}

var may = []struct {
	kind, a string
	verbs   []string
}{
	{kindHook, "a hook", []string{verbRead, verbReadAs, verbWrite, verbEnqueue}},
	{kindPage, "a page", []string{verbRead, verbReadAs}},
	{kindAction, "an action", []string{verbRead, verbReadAs, verbCreateAs, verbUpdateAs, verbEnqueue}},
	{kindJob, "a job", []string{verbRead, verbWrite, verbEnqueue, verbSend}},
}

func allowed(kind, verb string) (a string, ok bool, who string) {
	var others []string
	for _, m := range may {
		can := slices.Contains(m.verbs, verb)
		if m.kind == kind {
			a, ok = m.a, can
		}
		if can {
			others = append(others, m.a)
		}
	}
	return a, ok, strings.Join(others, " or ")
}

func (c *checker) rules(kind string, plan []grant) error {
	var asked []Effect
	sends := false
	for _, g := range plan {
		asked = append(asked, g.effects...)
		sends = sends || g.send != nil
	}
	var errs []error
	for _, e := range asked {
		a, ok, who := allowed(kind, e.Verb)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s may not %s; %s may", a, e, who))
		case e.Verb == verbRead && (kind == kindPage || kind == kindAction) && !c.openTable(e.Table):
			errs = append(errs, fmt.Errorf("%s may not %s: not every caller may read it; use needs.Read", a, e))
		case sends && (e.Verb == verbWrite || e.Verb == verbEnqueue):
			errs = append(errs, fmt.Errorf("a job that sends may not %s: a failure would undo that and not what was sent", e))
		}
	}
	return errors.Join(errs...)
}

var capabilityType = reflect.TypeFor[capability]()

func (c *checker) fields(row reflect.Type, at []int, plan *[]grant) error {
	var errs []error
	for i := range row.NumField() {
		f := row.Field(i)
		index := append(slices.Clone(at), i)
		var err error
		switch {
		case !f.IsExported():
			err = errors.New("an unexported field cannot be filled")
		case reflect.PointerTo(f.Type).Implements(capabilityType):
			var g grant
			g, err = reflect.New(f.Type).Interface().(capability).plan(c, f.Tag)
			g.field = index
			*plan = append(*plan, g)
		case f.Type.Kind() == reflect.Struct:
			err = c.fields(f.Type, index, plan)
		default:
			err = fmt.Errorf("a %s is not something a call can be lent", f.Type)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s.%s: %w", row, f.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (c *checker) openTable(table string) bool {
	owners := c.owners[table]
	return len(owners) > 0 && !slices.ContainsFunc(owners, func(ent *entity.Entity) bool { return !c.app.openToAll(ent) })
}

// openToAll reports whether nothing about ent's rows depends on who reads them.
func (a *App) openToAll(ent *entity.Entity) bool {
	scope, shown := ent.Config.Scope, ent.Config.Exposure
	if readHooked(a.host.HookRegistry(ent.GetName())) {
		return false
	}
	masked := slices.ContainsFunc(ent.GetFields(), func(f schema.Field) bool { return f.Mask != nil })
	anyRow := shown.ReadScope == nil && !scope.MultiTenant && scope.OwnerField == "" && !masked
	return anyRow && (shown.Access.Read == entity.Anyone || shown.Public && shown.Access.Read == "")
}

func readHooked(of *hook.HookRegistry) bool {
	return slices.ContainsFunc([]hook.HookType{hook.BeforeList, hook.AfterList, hook.BeforeGet, hook.AfterGet},
		func(on hook.HookType) bool { return len(of.HooksFor(on)) > 0 })
}

func (*Query[R]) plan(c *checker, _ reflect.StructTag) (grant, error) {
	t := reflect.TypeFor[R]()
	if g, ok := c.stmts[t]; ok {
		return g, nil
	}
	if t.Kind() != reflect.Struct {
		return grant{}, fmt.Errorf("%s is not a struct with one field per column", t)
	}
	var statement R
	g := grant{stmt: statement.SQL()}
	columns, tables, err := c.opens(g.stmt)
	if err != nil {
		return grant{}, fmt.Errorf("%s: %w", t, err)
	}
	if g.into, err = scanInto(t, columns); err != nil {
		return grant{}, err
	}
	for _, table := range tables {
		g.effects = append(g.effects, Effect{Verb: verbRead, Table: table, With: t.String()})
	}
	c.stmts[t] = g
	return g, nil
}

func scanInto(t reflect.Type, columns []string) (into []int, err error) {
	left := map[string]reflect.StructField{}
	for i := range t.NumField() {
		if f := t.Field(i); f.IsExported() {
			left[fold(f.Name)] = f
		}
	}
	if len(left) != t.NumField() {
		return nil, fmt.Errorf("%s has an unexported field, or two that name one column", t)
	}
	for _, column := range columns {
		f, ok := left[fold(column)]
		if !ok {
			return nil, fmt.Errorf("%s has no field for the column %q", t, column)
		}
		delete(left, fold(column))
		into = append(into, f.Index[0])
	}
	if extra := sortedKeys(left); len(extra) > 0 {
		return nil, fmt.Errorf("%s.%s is a field its statement does not return", t, left[extra[0]].Name)
	}
	return into, nil
}

func (*Set[C]) plan(c *checker, tag reflect.StructTag) (grant, error) {
	t := reflect.TypeFor[C]()
	g, err := c.columns(t, tag, func(ent *entity.Entity, column schema.Field) error { return c.claim(ent, t, column) })
	g.effects = []Effect{{Verb: verbWrite, Table: g.table, Columns: g.columns, With: t.String()}}
	return g, err
}

func column(ent *entity.Entity, t reflect.Type, f reflect.StructField) (schema.Field, error) {
	name := t.String() + "." + f.Name
	found := slices.DeleteFunc(slices.Clone(ent.GetFields()), func(d schema.Field) bool { return fold(d.Name) != fold(f.Name) })
	if len(found) != 1 || !f.IsExported() || f.Anonymous {
		return schema.Field{}, fmt.Errorf("%s names no one column of %s", name, ent.GetTable())
	}
	kind := f.Type
	if kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	if found[0].Type == schema.Decimal && kind.Kind() != reflect.String {
		return schema.Field{}, fmt.Errorf("%s.%s is a decimal; make %s a string", ent.GetTable(), found[0].Name, name)
	}
	return found[0], nil
}

func (c *checker) claim(ent *entity.Entity, set reflect.Type, column schema.Field) error {
	where := ent.GetTable() + "." + column.Name
	if !column.ReadOnly {
		return fmt.Errorf("a client can write %s too; declare it ReadOnly so %s is its one writer", where, set)
	}
	if other, taken := c.writer[where]; taken && other != set {
		return fmt.Errorf("%s has two writers: %s and %s", where, other, set)
	}
	c.writer[where] = set
	return nil
}

func (*Create[T]) plan(c *checker, tag reflect.StructTag) (grant, error) {
	g, err := c.written(reflect.TypeFor[T](), verbCreateAs, tag)
	if err != nil {
		return grant{}, err
	}
	for _, column := range g.handler.Entity.GetFields() {
		if column.Required && column.Default == nil && callerWrites(g.handler.Entity, column) && !slices.Contains(g.columns, column.Name) {
			return grant{}, fmt.Errorf("%s.%s is required, and %s has no field for it", g.table, column.Name, reflect.TypeFor[T]())
		}
	}
	return g, nil
}

func (*Update[T]) plan(c *checker, tag reflect.StructTag) (grant, error) {
	g, err := c.written(reflect.TypeFor[T](), verbUpdateAs, tag)
	if err != nil {
		return grant{}, err
	}
	states := g.handler.Entity.Config.States
	for _, column := range g.columns {
		if column == g.key || states != nil && !states.Advisory && column == states.Field {
			return grant{}, fmt.Errorf("an update cannot change %s.%s", g.table, column)
		}
	}
	return g, nil
}

func callerWrites(ent *entity.Entity, column schema.Field) bool {
	scope, states := ent.Config.Scope, ent.Config.States
	set := column.Name == scope.OwnerField || scope.MultiTenant && column.Name == ent.Config.TenantColumn() ||
		states != nil && !states.Advisory && slices.ContainsFunc(states.Transitions, func(t entity.Transition) bool { return t.Stamp == column.Name })
	return !column.ReadOnly && !column.Hidden && column.AutoGenerate == schema.AutoNone && !set
}

func (c *checker) written(t reflect.Type, verb string, tag reflect.StructTag) (grant, error) {
	ch, err := c.of(tag)
	if err != nil {
		return grant{}, err
	}
	if ent := ch.Entity; !c.app.host.EntityCRUDMounted(ent) || c.app.host.EntityReadOnlyMounted(ent) {
		return grant{}, fmt.Errorf("%s has no CRUD routes that write, so nothing says which callers may", ent.GetName())
	}
	g, err := c.columns(t, tag, func(ent *entity.Entity, column schema.Field) error {
		if !callerWrites(ent, column) {
			return fmt.Errorf("%s names %s.%s, which a caller cannot write", t, ent.GetTable(), column.Name)
		}
		return nil
	})
	g.effects = []Effect{{Verb: verb, Table: g.table, Columns: g.columns, With: t.String()}}
	return g, err
}

func (c *checker) columns(t reflect.Type, tag reflect.StructTag, allow func(*entity.Entity, schema.Field) error) (grant, error) {
	if t.Kind() != reflect.Struct || t.NumField() == 0 {
		return grant{}, fmt.Errorf("%s is not a struct with one field per column", t)
	}
	ch, err := c.of(tag)
	if err != nil {
		return grant{}, err
	}
	key, err := ch.Entity.KeyColumn()
	if err != nil {
		return grant{}, err
	}
	g := grant{entity: ch.Entity.GetName(), handler: ch, table: ch.Entity.GetTable(), key: key}
	for i := range t.NumField() { //gofastr:allow(embedskip) column refuses an embedded field
		found, err := column(ch.Entity, t, t.Field(i))
		if err == nil {
			err = allow(ch.Entity, found)
		}
		if err != nil {
			return grant{}, err
		}
		g.columns = append(g.columns, found.Name)
		g.exact = append(g.exact, found.Type == schema.Decimal && !c.postgres)
	}
	return g, nil
}

func (*Enqueue[J]) plan(c *checker, _ reflect.StructTag) (grant, error) {
	t := reflect.TypeFor[J]()
	name, ok := c.jobs[t]
	if !ok {
		return grant{}, fmt.Errorf("no job runs a %s; register one with App.Job", t)
	}
	return grant{effects: []Effect{{Verb: verbEnqueue, To: name, With: t.String()}}}, nil
}

func (*Send[M]) plan(c *checker, _ reflect.StructTag) (grant, error) {
	t := reflect.TypeFor[M]()
	found := slices.DeleteFunc(slices.Clone(c.app.senders), func(s sender) bool { return s.takes != t })
	if len(found) != 1 {
		return grant{}, fmt.Errorf("%d functions deliver a %s; register one with App.Sender", len(found), t)
	}
	return grant{send: found[0].send, effects: []Effect{{Verb: verbSend, To: found[0].to, With: t.String()}}}, nil
}

func plain(t reflect.Type, seen map[reflect.Type]bool) error {
	names := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			return fmt.Errorf("%s embeds %s; name its fields instead", t, f.Type)
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || f.Tag.Get("json") == "-" {
			return fmt.Errorf("%s.%s is not stored with the job", t, f.Name)
		}
		if name == "" {
			name = f.Name
		}
		if names[name] {
			return fmt.Errorf("%s has two fields stored as %q", t, name)
		}
		names[name] = true
		if err := comesBack(f.Type, seen); err != nil {
			return fmt.Errorf("%s.%s: %w", t, f.Name, err)
		}
	}
	return nil
}

func comesBack(t reflect.Type, seen map[reflect.Type]bool) error {
	if seen[t] {
		return nil
	}
	seen[t] = true
	writes, reads := coded[json.Marshaler, json.Unmarshaler](t)
	writesText, readsText := coded[encoding.TextMarshaler, encoding.TextUnmarshaler](t)
	lost := fmt.Errorf("%s does not come back from JSON as it went in", t)
	switch kind := t.Kind(); {
	case kind == reflect.Interface || writes != reads || writesText != readsText:
		return lost
	case writes || writesText:
		return nil
	case kind == reflect.Struct:
		return plain(t, seen)
	case kind == reflect.Map && !keyComesBack(t.Key()):
		return lost
	case kind == reflect.Pointer || kind == reflect.Slice || kind == reflect.Array || kind == reflect.Map:
		return comesBack(t.Elem(), seen)
	case slices.Contains([]reflect.Kind{reflect.Func, reflect.Chan, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer}, kind):
		return lost
	}
	return nil
}

// coded reports whether a t field writes itself through W and reads itself
// through R. They differ too when only *t writes, which needs an address.
func coded[W, R any](t reflect.Type) (writes, reads bool) {
	w, r, at := reflect.TypeFor[W](), reflect.TypeFor[R](), reflect.PointerTo(t)
	writes = t.Implements(w)
	return writes, t.Implements(r) || at.Implements(r) || !writes && at.Implements(w)
}

func keyComesBack(t reflect.Type) bool {
	writes, reads := coded[encoding.TextMarshaler, encoding.TextUnmarshaler](t)
	return writes == reads && (writes || t.Kind() == reflect.String || t.Kind() >= reflect.Int && t.Kind() <= reflect.Uintptr)
}

func (*Read[T]) plan(c *checker, tag reflect.StructTag) (grant, error) {
	ch, err := c.of(tag)
	if err != nil {
		return grant{}, err
	}
	if !c.app.host.EntityCRUDMounted(ch.Entity) && !ch.Entity.Config.Exposure.Reader {
		return grant{}, fmt.Errorf("%s has its CRUD routes off, so it needs Exposure.Reader to be read as a caller", ch.Entity.GetName())
	}
	with := reflect.TypeFor[T]().String()
	g := grant{entity: ch.Entity.GetName(), handler: ch, effects: []Effect{{Verb: verbReadAs, Table: ch.Entity.GetTable(), With: with}}}
	if tag.Get("with") == "" {
		return g, nil
	}
	g.includes = strings.Split(tag.Get("with"), ",")
	for _, name := range g.includes {
		i := slices.IndexFunc(ch.Entity.Config.Relations, func(r entity.Relation) bool { return r.Name == name })
		if i < 0 {
			return grant{}, fmt.Errorf("%s has no relation %q", g.entity, name)
		}
		target, err := entity.ResolveTarget(ch.Registry, ch.Entity, ch.Entity.Config.Relations[i].Entity)
		if err != nil {
			return grant{}, err
		}
		g.effects = append(g.effects, Effect{Verb: verbReadAs, Table: target.GetTable(), With: with})
	}
	return g, nil
}

func (c *checker) of(tag reflect.StructTag) (*crud.CrudHandler, error) {
	name := tag.Get("of")
	if name == "" {
		return nil, errors.New(`an of:"entity" tag must name the entity`)
	}
	return c.app.host.CrudHandler(name)
}

// fold makes a Go field and the column it names compare equal, as OrderID and order_id do.
func fold(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }
