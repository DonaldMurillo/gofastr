package needs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type checker struct {
	ctx      context.Context
	app      *App
	postgres bool
	stmts    map[reflect.Type]grant
	writer   map[string]reflect.Type
	open     map[string]bool // tables whose every row anyone may read
}

// Check reads every row, asks the database what each statement opens, and
// refuses what breaks a rule. Until it passes, every hook and page refuses.
func (a *App) Check(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.db == nil {
		return errors.New("needs: the app has no database")
	}
	dialect, err := migrate.DetectDialectStrict(a.db)
	if err != nil {
		return fmt.Errorf("needs: %w", err)
	}
	c := &checker{ctx: ctx, app: a, postgres: dialect == migrate.DialectPostgres, stmts: map[reflect.Type]grant{}, writer: map[string]reflect.Type{}, open: map[string]bool{}}
	for _, ent := range a.entities.AllSorted() {
		c.open[ent.GetTable()] = openToAll(ent)
	}
	plans := make([][]grant, len(a.sites))
	var errs []error
	for i, s := range a.sites {
		if err := c.site(s, &plans[i]); err != nil {
			errs = append(errs, fmt.Errorf("needs: %s %s (%s): %w", s.Kind, s.Name, s.Func, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	for i, s := range a.sites {
		s.Effects = nil
		for _, g := range plans[i] {
			s.Effects = append(s.Effects, g.effects...)
		}
		s.plan.Store(&plans[i])
	}
	return nil
}

func (c *checker) site(s *site, plan *[]grant) error {
	if s.row.Kind() != reflect.Struct {
		return fmt.Errorf("its row %s is not a struct", s.row)
	}
	if s.Kind != "page" {
		if _, err := c.app.host.CrudHandler(s.Name); err != nil {
			return err
		}
	}
	if err := c.fields(s.row, nil, plan); err != nil {
		return err
	}
	if s.Kind != "page" {
		return nil
	}
	return c.pageRules(*plan)
}

func (c *checker) pageRules(plan []grant) error {
	var errs []error
	for _, g := range plan {
		for _, e := range g.effects {
			switch {
			case e.Verb == "write":
				errs = append(errs, fmt.Errorf("a page may not write, and %s writes %s", e.With, e.Table))
			case e.Verb == "read" && !c.open[e.Table]:
				errs = append(errs, fmt.Errorf("%s reads %s, which not every caller may read; a page reads such an entity with needs.Read", e.With, e.Table))
			}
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

func openToAll(ent *entity.Entity) bool {
	scope, shown := ent.Config.Scope, ent.Config.Exposure
	anyRow := shown.ReadScope == nil && !scope.MultiTenant && scope.OwnerField == ""
	return anyRow && (shown.Access.Read == entity.Anyone || shown.Public && shown.Access.Read == "")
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
		g.effects = append(g.effects, Effect{Verb: "read", Table: table, With: t.String()})
	}
	c.stmts[t] = g
	return g, nil
}

// scanInto returns the field of t each column scans into, pairing every one.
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
	g := grant{entity: ch.Entity.GetName(), table: ch.Entity.GetTable(), key: key}
	for i := range t.NumField() {
		if f := t.Field(i); f.Anonymous {
			return grant{}, fmt.Errorf("%s embeds %s; give each column its own field", t, f.Type)
		}
		column, err := c.claim(ch.Entity, t, t.Field(i))
		if err != nil {
			return grant{}, err
		}
		g.columns = append(g.columns, column.Name)
		g.exact = append(g.exact, column.Type == schema.Decimal && !c.postgres)
	}
	g.effects = []Effect{{Verb: "write", Table: g.table, Columns: g.columns, With: t.String()}}
	return g, nil
}

// claim finds the column f names and makes set its one writer.
func (c *checker) claim(ent *entity.Entity, set reflect.Type, f reflect.StructField) (column schema.Field, err error) {
	name := set.String() + "." + f.Name
	found := slices.DeleteFunc(slices.Clone(ent.GetFields()), func(d schema.Field) bool { return fold(d.Name) != fold(f.Name) })
	if len(found) != 1 || !f.IsExported() {
		return column, fmt.Errorf("%s names no one column of %s", name, ent.GetTable())
	}
	column = found[0]
	where := ent.GetTable() + "." + column.Name
	if !column.ReadOnly {
		return column, fmt.Errorf("a client can write %s too; declare it ReadOnly so %s is its one writer", where, set)
	}
	if other, taken := c.writer[where]; taken && other != set {
		return column, fmt.Errorf("%s has two writers: %s and %s", where, other, set)
	}
	if column.Type == schema.Decimal && f.Type.Kind() != reflect.String {
		return column, fmt.Errorf("%s is a decimal; make %s a string", where, name)
	}
	c.writer[where] = set
	return column, nil
}

func (*Read[T]) plan(c *checker, tag reflect.StructTag) (grant, error) {
	ch, err := c.of(tag)
	if err != nil {
		return grant{}, err
	}
	with := reflect.TypeFor[T]().String()
	g := grant{entity: ch.Entity.GetName(), handler: ch, effects: []Effect{{Verb: "read as caller", Table: ch.Entity.GetTable(), With: with}}}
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
		g.effects = append(g.effects, Effect{Verb: "read as caller", Table: target.GetTable(), With: with})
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
