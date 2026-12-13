package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// ErrAggregateMasked refuses an aggregate read under WithReadHooks on an
// entity with AfterList hooks, or over a field with a Mask. Read the rows
// through ListAll instead.
var ErrAggregateMasked = errors.New("crud: an aggregate cannot pass through AfterList hooks or a field Mask")

// GroupCount is one group GroupCountAll returns: a stored value of the
// field (nil for NULL) and how many rows hold it.
type GroupCount struct {
	Value any
	Count int
}

// SumAll returns SUM(field) over the rows ListAll(ctx, opts) would read,
// over every match, not a page. The total is decimal text ("0" when no
// row matches). Int and Decimal totals use exact arithmetic on
// Postgres and SQLite.
// field names a visible Int, Float or Decimal column. opts takes the
// filters and Search; Fields, Sorts, Limit, Offset and Includes are
// refused, since an aggregate reads every match.
func (ch *CrudHandler) SumAll(ctx context.Context, field string, opts ListOptions) (string, error) {
	f, err := ch.aggregateField(ctx, "SumAll", field, opts, func(t schema.FieldType) bool {
		return t == schema.Int || t == schema.Float || t == schema.Decimal
	})
	if err != nil {
		return "", err
	}
	col := f.Name
	qb, _, err := ch.scopedSelect(ctx, "SumAll", opts, []string{col})
	if err != nil {
		return "", err
	}
	inner, args := qb.Build()
	sqlite := !ch.onPostgres(ctx)
	if f.Type == schema.Decimal && sqlite {
		return ch.sumDecimalRows(ctx, inner, args)
	}
	var total any
	stmt := "SELECT SUM(" + query.QuoteFolded(col) + ") FROM (" + inner + ") AS agg_src"
	if err := ch.conn(ctx).QueryRowContext(ctx, stmt, args...).Scan(&total); err != nil {
		if f.Type == schema.Int && sqlite && strings.Contains(err.Error(), "integer overflow") {
			return ch.sumIntRows(ctx, inner, args)
		}
		return "", err
	}
	switch v := total.(type) {
	case nil:
		return "0", nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case []byte:
		return string(v), nil
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("SumAll: unexpected %T from the database", total)
	}
}

func (ch *CrudHandler) sumIntRows(ctx context.Context, statement string, args []any) (string, error) {
	rows, err := ch.conn(ctx).QueryContext(ctx, statement, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var total, value big.Int
	var stored sql.NullInt64
	for rows.Next() {
		if err := rows.Scan(&stored); err != nil {
			return "", err
		}
		if stored.Valid {
			total.Add(&total, value.SetInt64(stored.Int64))
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return total.String(), nil
}

func (ch *CrudHandler) sumDecimalRows(ctx context.Context, statement string, args []any) (string, error) {
	rows, err := ch.conn(ctx).QueryContext(ctx, statement, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	total := new(big.Rat)
	for rows.Next() {
		var stored any
		if err := rows.Scan(&stored); err != nil {
			return "", err
		}
		if stored == nil {
			continue
		}
		text, ok := decimalText(stored).(string)
		if !ok || !schema.DecimalExponentFits(text) {
			return "", fmt.Errorf("SumAll: invalid stored decimal %v", stored)
		}
		value, ok := new(big.Rat).SetString(text)
		if !ok {
			return "", fmt.Errorf("SumAll: invalid stored decimal %q", text)
		}
		total.Add(total, value)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	precision, exact := total.FloatPrec()
	if !exact {
		return "", fmt.Errorf("SumAll: stored values do not sum to a finite decimal")
	}
	return total.FloatString(precision), nil
}

// GroupCountAll counts the rows ListAll(ctx, opts) would read per stored
// value of field, ordered by value, computed by the database. limit, when
// positive, caps the groups returned; ask for one more than a chart draws
// to tell a capped result from a complete one. field names a visible
// column that is not JSON; opts is refused as SumAll refuses it.
func (ch *CrudHandler) GroupCountAll(ctx context.Context, field string, opts ListOptions, limit int) ([]GroupCount, error) {
	f, err := ch.aggregateField(ctx, "GroupCountAll", field, opts, func(t schema.FieldType) bool {
		return t != schema.JSON
	})
	if err != nil {
		return nil, err
	}
	col := f.Name
	qb, _, err := ch.scopedSelect(ctx, "GroupCountAll", opts, []string{col})
	if err != nil {
		return nil, err
	}
	inner, args := qb.Build()
	q := query.QuoteFolded(col)
	stmt := "SELECT " + q + ", COUNT(*) FROM (" + inner + ") AS agg_src GROUP BY " + q + " ORDER BY " + query.OrderTerm(q, "", ch.pinsNulls(ctx, col))
	if limit > 0 {
		stmt += " LIMIT " + strconv.Itoa(limit)
	}
	rows, err := ch.conn(ctx).QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupCount
	for rows.Next() {
		var g GroupCount
		if err := rows.Scan(&g.Value, &g.Count); err != nil {
			return nil, err
		}
		g.Value = convertDatabaseValue(g.Value, f.Type == schema.Bool)
		if f.Type == schema.Decimal {
			g.Value = decimalText(g.Value)
		}
		if f.Type == schema.Date {
			g.Value = dateText(g.Value)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// aggregateField resolves field, by column or wire name, to a visible
// field whose type ok accepts.
func (ch *CrudHandler) aggregateField(ctx context.Context, op, field string, opts ListOptions, ok func(schema.FieldType) bool) (schema.Field, error) {
	if len(opts.Fields) > 0 || len(opts.Sorts) > 0 || opts.Limit != 0 || opts.Offset != 0 || len(opts.Includes) > 0 {
		return schema.Field{}, fmt.Errorf("%s: Fields, Sorts, Limit, Offset and Includes do not apply to an aggregate", op)
	}
	if readHooksEnabled(ctx) && ch.Hooks != nil && len(ch.Hooks.HooksFor(hook.AfterList)) > 0 {
		return schema.Field{}, fmt.Errorf("%s: %w", op, ErrAggregateMasked)
	}
	snap := ch.snapshot()
	wireColumn := snap.columnOfWire[field]
	for _, f := range snap.fields {
		if f.Name != field && f.Name != wireColumn {
			continue
		}
		if f.Hidden {
			break
		}
		if f.Mask != nil && readHooksEnabled(ctx) {
			return schema.Field{}, fmt.Errorf("%s: %w", op, ErrAggregateMasked)
		}
		if !ok(f.Type) {
			return schema.Field{}, fmt.Errorf("%s: field %q cannot be aggregated this way", op, field)
		}
		return f, nil
	}
	return schema.Field{}, fmt.Errorf("%s: unknown field %q", op, field)
}
