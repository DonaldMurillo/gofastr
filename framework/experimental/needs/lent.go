package needs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// capability is sealed: only this package's types can sit in a row.
type capability interface {
	plan(c *checker, tag reflect.StructTag) (grant, error)
	lend(*scope, *grant)
}

type grant struct {
	field   []int
	effects []Effect

	stmt string               // Query
	into []int                // Query: the field each result column scans into
	open []*hook.HookRegistry // Query of a page or an action: of the entities it opens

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

// use runs do for the call l was lent to, which does not end before do has.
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

// Statement is a struct with one field per result column. SQL returns one
// SELECT with $1 placeholders; Check asks the database what tables it opens.
type Statement interface{ SQL() string }

// Query runs R's statement as the server: no owner, tenant or access rule applies.
type Query[R Statement] struct {
	_ [0]*Query[R]
	lent
}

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
	return q.use(ctx, func(ctx context.Context, exec db.Executor) error { return q.read(ctx, exec, args, more) })
}

func (q Query[R]) read(ctx context.Context, exec db.Executor, args []any, more func(R) bool) error {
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
}

// Set writes only the columns C's fields name, on the entity its `of` tag names. It runs no hook and publishes no event.
type Set[C any] struct {
	_ [0]*Set[C]
	lent
}

var errNoTx = errors.New("needs: this needs the transaction of a hook, an action or a job that sends nothing")

func (g *grant) exec(ctx context.Context, tx *sql.Tx, stmt string, args []any) (found bool, err error) {
	res, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		return false, fmt.Errorf("needs: write %s: %w", g.table, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Lock holds the row until the transaction ends; found is false when there is none.
func (w Set[C]) Lock(ctx context.Context, id string) (found bool, err error) {
	err = w.write(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		column := query.QuoteFolded(w.g.columns[0])
		found, err = w.g.exec(ctx, tx, "UPDATE "+query.QuoteFolded(w.g.table)+" SET "+column+" = "+column+
			" WHERE "+query.QuoteFolded(w.g.key)+" = $1", []any{id})
		return err
	})
	return found, err
}

// Row writes c to the row id names. A decimal the database cannot store
// exactly is a *crud.ValidationError, and a missing row is an error.
func (w Set[C]) Row(ctx context.Context, id string, c C) error {
	return w.write(ctx, func(ctx context.Context, tx *sql.Tx) error { return w.set(ctx, tx, id, c) })
}

func (w Set[C]) set(ctx context.Context, tx *sql.Tx, id string, c C) error {
	v := reflect.ValueOf(c)
	values := make([]any, len(w.g.columns))
	update := query.Update(w.g.table)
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

// Read reads the entity its `of` tag names as GET shows it to the caller,
// with the relations its `with` tag lists, decoded into T by its json tags.
type Read[T any] struct {
	_ [0]*Read[T]
	lent
}

// One returns the row id names; crud.IsNotFound reports one the caller cannot see.
func (r Read[T]) One(ctx context.Context, id string) (row T, err error) {
	err = r.use(ctx, func(ctx context.Context, _ db.Executor) error {
		m, err := r.g.handler.Reader(ctx).Get(id, r.g.includes...)
		if err != nil {
			return err
		}
		return crud.UnmarshalEntity(m, &row)
	})
	return row, err
}
