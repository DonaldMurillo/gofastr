package needs

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
)

// capability is sealed: only this package's types can sit in a row.
type capability interface {
	plan(c *checker, tag reflect.StructTag) (grant, error)
	lend(*scope, *grant)
}

type grant struct {
	field   []int
	effects []Effect

	stmt string // Query
	into []int  // Query: the field each result column scans into

	entity   string // Set, Read, Create and Update
	handler  *crud.CrudHandler
	includes []string

	table, key string // Set
	columns    []string
	exact      []bool // Set: columns SQLite may not store exactly

	send func(context.Context, any) error
}

type lent struct {
	s *scope
	g *grant
}

func (l *lent) lend(s *scope, g *grant) { l.s, l.g = s, g }

func (l lent) use(ctx context.Context) (context.Context, db.Executor, error) {
	if l.s == nil {
		return nil, nil, ErrNotLent
	}
	if l.s.over.Load() {
		return nil, nil, fmt.Errorf("%w: %s %s", ErrOver, l.s.site.Kind, l.s.site.Name)
	}
	ctx = callContext{ctx, l.s.ctx}
	if tx, ok := db.TxFromContext(ctx); ok {
		return ctx, tx, nil
	}
	return ctx, l.s.app.db, nil
}

// Statement is a struct with one field per result column. SQL returns one
// SELECT with $1 placeholders; Check asks the database what tables it opens.
type Statement interface{ SQL() string }

// Query runs R's statement as the server: no owner, tenant or access rule applies.
type Query[R Statement] struct{ lent }

// All returns every row.
func (q Query[R]) All(ctx context.Context, args ...any) (rows []R, err error) {
	err = q.each(ctx, args, func(r R) bool {
		rows = append(rows, r)
		return true
	})
	return rows, err
}

// One returns the first row; found is false when there is none.
func (q Query[R]) One(ctx context.Context, args ...any) (row R, found bool, err error) {
	err = q.each(ctx, args, func(r R) bool {
		row, found = r, true
		return false
	})
	return row, found, err
}

func (q Query[R]) each(ctx context.Context, args []any, more func(R) bool) error {
	ctx, exec, err := q.use(ctx)
	if err != nil {
		return err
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
}

// Set writes only the columns C's fields name, on the entity its `of` tag names. It runs no hook and publishes no event.
type Set[C any] struct{ lent }

var errNoTx = errors.New("needs: this needs the transaction of a hook, an action or a job that sends nothing")

func (w Set[C]) exec(ctx context.Context, stmt string, args []any) (found bool, err error) {
	ctx, exec, err := w.use(ctx)
	if err != nil {
		return false, err
	}
	if _, ok := db.TxFromContext(ctx); !ok {
		return false, errNoTx
	}
	res, err := exec.ExecContext(ctx, stmt, args...)
	if err != nil {
		return false, fmt.Errorf("needs: write %s: %w", w.g.table, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Lock holds the row until the transaction ends; found is false when there is none.
func (w Set[C]) Lock(ctx context.Context, id string) (found bool, err error) {
	if w.g == nil {
		return false, ErrNotLent
	}
	column := query.QuoteFolded(w.g.columns[0])
	return w.exec(ctx, "UPDATE "+query.QuoteFolded(w.g.table)+" SET "+column+" = "+column+
		" WHERE "+query.QuoteFolded(w.g.key)+" = $1", []any{id})
}

// Row writes c to the row id names. A decimal the database cannot store
// exactly is a *crud.ValidationError, and a missing row is an error.
func (w Set[C]) Row(ctx context.Context, id string, c C) error {
	if w.g == nil {
		return ErrNotLent
	}
	v := reflect.ValueOf(c)
	values := make([]any, len(w.g.columns))
	update := query.Update(w.g.table)
	for i, column := range w.g.columns {
		values[i] = v.Field(i).Interface()
		if w.g.exact[i] {
			if why, refused := schema.SQLiteDecimalRefusal("", v.Field(i).String()); refused {
				return crud.NewValidationError(map[string][]schema.Violation{column: {why}})
			}
		}
		update.Set(column, values[i])
	}
	stmt, args := update.Where(query.QuoteFolded(w.g.key)+" = $1", id).Build()
	found, err := w.exec(ctx, stmt, args)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("needs: %s has no row %q to write", w.g.table, id)
	}
	w.s.stored(w.g.entity, id, w.g.columns, values)
	return nil
}

// Read reads the entity its `of` tag names as GET shows it to the caller,
// with the relations its `with` tag lists, decoded into T by its json tags.
type Read[T any] struct{ lent }

// One returns the row id names; crud.IsNotFound reports one the caller cannot see.
func (r Read[T]) One(ctx context.Context, id string) (row T, err error) {
	ctx, _, err = r.use(ctx)
	if err != nil {
		return row, err
	}
	m, err := r.g.handler.Reader(ctx).Get(id, r.g.includes...)
	if err != nil {
		return row, err
	}
	return row, crud.UnmarshalEntity(m, &row)
}
