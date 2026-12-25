package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// TypedQuery is a fluent query over a CrudHandler's table that decodes
// rows into []*T, under the same scopes and includes as the HTTP reads.
type TypedQuery[T any] struct {
	handler       *CrudHandler
	wheres        []entity.Condition
	orders        []entity.Order
	limit         *int
	offset        *int
	includes      []string
	nestedFilters []NestedFilter
}

// NewTypedQuery starts a new query against the handler's entity.
func NewTypedQuery[T any](h *CrudHandler) *TypedQuery[T] {
	return &TypedQuery[T]{handler: h}
}

// Where appends an AND condition. Multiple Where calls AND together.
func (q *TypedQuery[T]) Where(c entity.Condition) *TypedQuery[T] {
	q.wheres = append(q.wheres, c)
	return q
}

// WhereNested appends relation-scoped nested filters (e.g. relation "author.profile", field "bio", op OpLike, value "Alice").
func (q *TypedQuery[T]) WhereNested(filters ...NestedFilter) *TypedQuery[T] {
	q.nestedFilters = append(q.nestedFilters, filters...)
	return q
}

// Order appends an ORDER BY clause; the first call is the primary sort.
func (q *TypedQuery[T]) Order(o entity.Order) *TypedQuery[T] {
	q.orders = append(q.orders, o)
	return q
}

// Limit caps the result size.
func (q *TypedQuery[T]) Limit(n int) *TypedQuery[T] { q.limit = &n; return q }

// Offset skips the first n rows.
func (q *TypedQuery[T]) Offset(n int) *TypedQuery[T] { q.offset = &n; return q }

// Include eager-loads the named relations on the result rows. Names follow
// the same dotted-path syntax as ?include= (e.g. "author.profile").
func (q *TypedQuery[T]) Include(rels ...string) *TypedQuery[T] {
	q.includes = append(q.includes, rels...)
	return q
}

func (q *TypedQuery[T]) buildSelect(ctx context.Context) (*query.QueryBuilder, error) {
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return nil, err
	}
	cols := q.handler.visibleFields()
	qb := query.Select(cols...).From(q.handler.Entity.GetTable())
	for _, c := range q.wheres {
		c.Apply(qb)
	}
	for _, o := range q.orders {
		col, dir := o.Term()
		if q.handler.pinsNulls(ctx, col) {
			qb.OrderPinNulls(col, dir)
			continue
		}
		o.Apply(qb)
	}
	if err := q.applyNested(ctx, func(sql string, args ...any) { qb.Where(sql, args...) }); err != nil {
		return nil, err
	}
	if q.limit != nil {
		qb.Limit(*q.limit)
	}
	if q.offset != nil {
		for _, k := range q.handler.keyCols() {
			qb.Order(k, "ASC")
		}
		qb.Offset(*q.offset)
	}
	req := syntheticRequest(ctx, "GET", "/")
	applyReadScopes(q.handler, qb, req)
	return qb, nil
}

func (q *TypedQuery[T]) requireTenantCtx(ctx context.Context) error {
	return q.handler.requireTenantContext(ctx)
}

// applyNested resolves and scopes the query's nested filters, if any, and
// appends them to where, the Where method of the statement builder in use.
func (q *TypedQuery[T]) applyNested(ctx context.Context, where func(sql string, args ...any)) error {
	if len(q.nestedFilters) == 0 {
		return nil
	}
	nested, err := resolveNestedFilters(q.handler.Entity, q.handler.Registry, q.nestedFilters)
	if err != nil {
		return err
	}
	if err := q.handler.scopeNestedFiltersInProcess(ctx, nested); err != nil {
		return err
	}
	applyNestedFilters(where, q.handler.Entity.GetTable(), q.handler.keyCols(), nested)
	return nil
}

// applyWheres appends the explicit Where chain and then any nested filters.
func (q *TypedQuery[T]) applyWheres(ctx context.Context, where func(sql string, args ...any)) error {
	for _, c := range q.wheres {
		where(c.SQL(), c.Args()...)
	}
	return q.applyNested(ctx, where)
}

func (q *TypedQuery[T]) findRaw(ctx context.Context) ([]map[string]any, *http.Request, error) {
	if err := q.requireTenantCtx(ctx); err != nil {
		return nil, nil, err
	}
	qb, err := q.buildSelect(ctx)
	if err != nil {
		return nil, nil, err
	}
	req := syntheticRequest(ctx, http.MethodGet, "/")
	hookWheres, err := q.handler.runBeforeList(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	applyWhereClauses(qb, hookWheres)
	sqlStr, args := qb.Build()
	rows, err := q.exec(ctx).QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	raw, err := q.handler.scanMany(rows, q.handler.visibleFields())
	if err != nil {
		return nil, nil, err
	}
	if err := q.handler.applyNamedIncludes(ctx, raw, q.includes); err != nil {
		return nil, nil, err
	}
	return raw, req, nil
}

func decodeRows[T any](raw []map[string]any) ([]*T, error) {
	out := make([]*T, len(raw))
	for i, m := range raw {
		var v T
		if err := unmarshalRowToStruct(m, &v); err != nil {
			return nil, err
		}
		out[i] = &v
	}
	return out, nil
}

// Find executes the query and decodes results into []*T. Under
// WithReadHooks the AfterList chain runs first, as in ListAll.
func (q *TypedQuery[T]) Find(ctx context.Context) ([]*T, error) {
	raw, req, err := q.findRaw(ctx)
	if err != nil {
		return nil, err
	}
	raw, err = q.handler.runAfterList(ctx, req, raw)
	if err != nil {
		return nil, err
	}
	return decodeRows[T](raw)
}

// First runs the query with Limit(1) and returns the lone result, or
// sql.ErrNoRows. Under WithReadHooks it runs AfterGet, as GetOne does.
func (q *TypedQuery[T]) First(ctx context.Context) (*T, error) {
	first := *q
	raw, req, err := first.Limit(1).findRaw(ctx)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, sql.ErrNoRows
	}
	row := raw[0]
	id, _ := q.handler.rowID(row)
	row, err = q.handler.runAfterGet(ctx, req, id, row)
	if err != nil {
		return nil, err
	}
	var v T
	if err := unmarshalRowToStruct(row, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// Count returns the number of rows the query matches, ignoring Limit, Offset and Order.
func (q *TypedQuery[T]) Count(ctx context.Context) (int, error) {
	if err := q.requireTenantCtx(ctx); err != nil {
		return 0, err
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return 0, err
	}
	cb := query.Count(q.handler.Entity.GetTable())
	if err := q.applyWheres(ctx, func(sql string, args ...any) { cb.Where(sql, args...) }); err != nil {
		return 0, err
	}
	req := syntheticRequest(ctx, "GET", "/")
	applyReadScopes(q.handler, cb, req)
	hookWheres, err := q.handler.runBeforeList(ctx, req)
	if err != nil {
		return 0, err
	}
	applyWhereClauses(cb, hookWheres)
	sqlStr, args := cb.Build()
	var n int
	if err := q.exec(ctx).QueryRowContext(ctx, sqlStr, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// UnmarshalEntity decodes a snake-cased row map into dest, a struct with
// camelCase json tags.
func UnmarshalEntity(m map[string]any, dest any) error {
	return unmarshalRowToStruct(m, dest)
}

// MarshalEntity encodes src into the snake-cased map the CRUD writes take,
// leaving out omitempty fields that hold their zero value.
func MarshalEntity(src any) (map[string]any, error) {
	return marshalStructToRow(src)
}

func unmarshalRowToStruct(m map[string]any, dest any) error {
	camel := casing.MapToCamel(m)
	if t := reflect.TypeOf(dest); t != nil {
		camel, _ = widenDates(camel, t).(map[string]any)
	}
	b, err := json.Marshal(camel)
	if err != nil {
		return err
	}
	return jsonexact.Decode(b, dest, func(n json.Number) (any, error) {
		return storedJSONNumbers(n), nil
	})
}

var timeType = reflect.TypeOf(time.Time{})

// widenDates spells each YYYY-MM-DD string t decodes into a time.Time as RFC 3339 midnight.
func widenDates(v any, t reflect.Type) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == timeType:
		if s, ok := v.(string); ok {
			if d, err := time.Parse(time.DateOnly, s); err == nil {
				return d.Format(time.RFC3339)
			}
		}
	case t.Kind() == reflect.Struct:
		if m, ok := v.(map[string]any); ok {
			return widenStructDates(m, t)
		}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		return widenSliceDates(v, t.Elem())
	}
	return v
}

func widenSliceDates(v any, elem reflect.Type) any {
	switch s := v.(type) {
	case []any:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = widenDates(item, elem)
		}
		return out
	case []map[string]any:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = widenDates(item, elem)
		}
		return out
	}
	return v
}

type dateWidener struct {
	orig   map[string]any
	out    map[string]any
	copied bool
	seen   map[reflect.Type]bool
}

func widenStructDates(m map[string]any, t reflect.Type) map[string]any {
	w := &dateWidener{orig: m, out: m, seen: make(map[reflect.Type]bool)}
	w.walk(t)
	return w.out
}

func (w *dateWidener) walk(t reflect.Type) {
	if w.seen[t] {
		return
	}
	w.seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		ft := derefType(f.Type)
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			w.walk(ft)
			continue
		}
		w.walkNonAnonField(f, name, ft)
	}
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func (w *dateWidener) walkNonAnonField(f reflect.StructField, name string, ft reflect.Type) {
	if !f.IsExported() || (ft.Kind() != reflect.Struct && ft.Kind() != reflect.Slice && ft.Kind() != reflect.Array) {
		return
	}
	if name == "" {
		name = f.Name
	}
	w.widenKeys(name, f.Type, ft)
}

func (w *dateWidener) widenKeys(name string, fieldType, baseType reflect.Type) {
	for k, item := range w.out {
		if !strings.EqualFold(k, name) {
			continue
		}
		if _, isText := item.(string); !isText && baseType == timeType {
			continue
		}
		widened := widenDates(item, fieldType)
		if s, ok := widened.(string); ok && s == item {
			continue
		}
		if !w.copied {
			w.out, w.copied = maps.Clone(w.orig), true
		}
		w.out[k] = widened
	}
}

func marshalStructToRow(src any) (map[string]any, error) {
	b, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	normalizeJSONNumbers(m)
	return casing.MapToSnake(m), nil
}

// Exists reports whether at least one row matches the query.
func (q *TypedQuery[T]) Exists(ctx context.Context) (bool, error) {
	n, err := q.Count(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// UpdateAll sets fields on every live row the query matches, under the
// tenant and owner scopes but not read scopes, ignoring Limit, Offset and
// Order, and returns the rows touched. fields is keyed as CreateOne reads
// a body and is not modified. A body that sets no writable field is an
// error. Replaced stored objects are released after commit.
func (q *TypedQuery[T]) UpdateAll(ctx context.Context, fields map[string]any) (int, error) {
	if err := q.requireTenantCtx(ctx); err != nil {
		return 0, err
	}
	body, sets, err := q.prepareUpdateAllBody(ctx, fields)
	if err != nil {
		return 0, err
	}
	ub := query.Update(q.handler.Entity.GetTable())
	anySet := q.handler.applyUpdateSets(ub, body, sets)
	if col := autoUpdatedAtColumn(q.handler.Entity); col != "" {
		if val, supplied := body[col]; supplied {
			ub.Set(col, q.handler.bindJSONValue(col, val))
			anySet = true
		} else {
			ub.Set(col, generateFieldValue(schema.AutoTimestamp))
		}
	}
	if !anySet {
		return 0, errNoFieldsToUpdate
	}
	if err := q.applyWheres(ctx, func(sql string, args ...any) { ub.Where(sql, args...) }); err != nil {
		return 0, err
	}
	applyLiveWriteScopes(q.handler, ub, syntheticRequest(ctx, "PATCH", "/"))
	if q.handler.Storage != nil && setsMediaColumn(q.handler.mediaFields(), body) {
		return q.handler.updateReturningObjects(ctx, ub)
	}
	sqlStr, args := ub.Build()
	res, err := q.exec(ctx).ExecContext(ctx, sqlStr, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (q *TypedQuery[T]) prepareUpdateAllBody(ctx context.Context, fields map[string]any) (map[string]any, func(schema.Field) bool, error) {
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("UpdateAll: no fields to set")
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return nil, nil, err
	}
	body := maps.Clone(fields)
	for _, check := range []func() error{
		func() error { return q.handler.bodyColumns(body) },
		func() error { return q.handler.checkStateBulk(body) },
		func() error { return q.handler.validateMediaURLs(body) },
		func() error { return q.handler.checkMediaProvenance(ctx, body, nil) },
		func() error {
			return q.handler.validateBodyValues(ctx, q.handler.entitySchema(), body, schema.ValidatePartial)
		},
	} {
		if err := check(); err != nil {
			return nil, nil, err
		}
	}
	sets := func(f schema.Field) bool { return q.handler.updateSets(ctx, f, false) }
	if err := q.handler.checkBelongsToScope(ctx, nil, fkWrite{body: body, sets: sets, holds: q.handler.scopedHeld(ctx)}); err != nil {
		return nil, nil, err
	}
	return body, sets, nil
}

func (q *TypedQuery[T]) exec(ctx context.Context) DBExecutor {
	return q.handler.conn(ctx)
}

// DeleteAll removes every row matching the current Where chain. For
// SoftDelete entities, sets deleted_at instead of issuing a DELETE.
func (q *TypedQuery[T]) DeleteAll(ctx context.Context) (int, error) {
	if err := q.requireTenantCtx(ctx); err != nil {
		return 0, err
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return 0, err
	}
	req := syntheticRequest(ctx, "DELETE", "/")
	if q.handler.Entity.Config.Scope.SoftDelete {
		ub := query.Update(q.handler.Entity.GetTable()).Set("deleted_at", schema.FormatTimestamp(time.Now()))
		if err := q.applyWheres(ctx, func(sql string, args ...any) { ub.Where(sql, args...) }); err != nil {
			return 0, err
		}
		applyLiveWriteScopes(q.handler, ub, req)
		sqlStr, args := ub.Build()
		res, err := q.exec(ctx).ExecContext(ctx, sqlStr, args...)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return int(n), nil
	}

	db := query.Delete(q.handler.Entity.GetTable())
	if err := q.applyWheres(ctx, func(sql string, args ...any) { db.Where(sql, args...) }); err != nil {
		return 0, err
	}
	applyWriteScopes(q.handler, db, req)
	return q.handler.deleteReturningObjects(ctx, db)
}

// IsNotFound reports whether err is sql.ErrNoRows or a typed update or
// delete that matched no row.
func IsNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNotFound)
}
