package crud

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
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
	q.handler.ApplyTenantScope(qb, req)
	q.handler.ApplyOwnerScope(qb, req)
	q.handler.ApplyReadScope(qb, req)
	q.handler.ApplySoftDeleteFilter(qb, req)
	return qb, nil
}

func (q *TypedQuery[T]) requireTenantCtx(ctx context.Context) error {
	return q.handler.requireTenantContext(ctx)
}

func (q *TypedQuery[T]) requireOwnerCtx(ctx context.Context) error {
	return q.handler.requireOwnerContext(ctx)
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
	if err := q.requireOwnerCtx(ctx); err != nil {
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
	for _, c := range hookWheres {
		qb.Where(c.SQL, c.Args...)
	}
	sqlStr, args := qb.Build()
	rows, err := q.exec(ctx).QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	cols := q.handler.visibleFields()
	raw, err := q.handler.scanMany(rows, cols)
	if err != nil {
		return nil, nil, err
	}

	if len(q.includes) > 0 {
		nodes, err := buildIncludeNodesFromNames(q.handler.Entity, q.handler.Registry, q.includes)
		if err != nil {
			return nil, nil, err
		}
		if err := q.handler.applyIncludeTree(ctx, raw, nodes); err != nil {
			return nil, nil, fmt.Errorf("include: %w", err)
		}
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
	if err := q.requireOwnerCtx(ctx); err != nil {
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
	q.handler.ApplyTenantScopeCount(cb, req)
	q.handler.ApplyOwnerScopeCount(cb, req)
	q.handler.ApplyReadScopeCount(cb, req)
	q.handler.ApplySoftDeleteFilterCount(cb, req)
	hookWheres, err := q.handler.runBeforeList(ctx, req)
	if err != nil {
		return 0, err
	}
	for _, c := range hookWheres {
		cb.Where(c.SQL, c.Args...)
	}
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
	if len(m) == 0 {
		return nil
	}
	target, ok := derefStructTarget(dest)
	if !ok {
		return unmarshalRowFallback(m, dest)
	}
	plan := getRowStructPlan(target.Type())
	if plan.fallback {
		return unmarshalRowFallback(m, dest)
	}
	var saved reflect.Value
	hadState := !target.IsZero()
	if hadState {
		saved = reflect.New(target.Type()).Elem()
		saved.Set(target)
	}
	if populateStructWithPlan(m, target, plan) {
		return nil
	}
	if hadState {
		target.Set(saved)
	} else {
		target.SetZero()
	}
	return unmarshalRowFallback(m, dest)
}

func derefStructTarget(dest any) (reflect.Value, bool) {
	rv := reflect.ValueOf(dest)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer {
		return reflect.Value{}, false
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return reflect.Value{}, false
		}
		rv = rv.Elem()
	}
	return rv, rv.Kind() == reflect.Struct
}

func unmarshalRowFallback(m map[string]any, dest any) error {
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

var (
	timeType            = reflect.TypeOf(time.Time{})
	jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
	rowPlanCache        sync.Map // reflect.Type -> *rowStructPlan
)

type rowFieldKind uint8

const (
	rowFieldFallback rowFieldKind = iota
	rowFieldString
	rowFieldBool
	rowFieldInt
	rowFieldUint
	rowFieldFloat
	rowFieldTime
	rowFieldStruct
	rowFieldStructSlice
	rowFieldStringSlice
)

type rowFieldPlan struct {
	index        []int
	elemType     reflect.Type
	sliceElemPtr bool
	isPtr        bool
	kind         rowFieldKind
}

type rowStructPlan struct {
	fallback bool
	byExact  map[string]*rowFieldPlan
	byLower  map[string]*rowFieldPlan
}

func getRowStructPlan(t reflect.Type) *rowStructPlan {
	if v, ok := rowPlanCache.Load(t); ok {
		return v.(*rowStructPlan)
	}
	p := buildRowStructPlan(t)
	actual, _ := rowPlanCache.LoadOrStore(t, p)
	return actual.(*rowStructPlan)
}

func hasCustomUnmarshaler(t reflect.Type) bool {
	if t == timeType || (t.Kind() == reflect.Pointer && t.Elem() == timeType) {
		return false
	}
	pt := t
	if pt.Kind() != reflect.Pointer {
		pt = reflect.PointerTo(t)
	}
	return pt.Implements(jsonUnmarshalerType) || pt.Implements(textUnmarshalerType)
}

type rowFieldCandidate struct {
	name   string
	tagged bool
	plan   *rowFieldPlan
}

func buildRowStructPlan(t reflect.Type) *rowStructPlan {
	if hasCustomUnmarshaler(t) {
		return &rowStructPlan{fallback: true}
	}
	var cands []rowFieldCandidate
	if !collectRowFields(t, nil, &cands, map[reflect.Type]bool{}) {
		return &rowStructPlan{fallback: true}
	}
	dominant := resolveDominantRowFields(cands)
	p := &rowStructPlan{
		byExact: make(map[string]*rowFieldPlan, len(dominant)*2),
		byLower: make(map[string]*rowFieldPlan, len(dominant)*2),
	}
	registerDominantRowFields(p, dominant)
	return p
}

func collectRowFields(t reflect.Type, prefix []int, out *[]rowFieldCandidate, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	defer delete(seen, t)
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		idx := append(append([]int(nil), prefix...), i)
		if f.Anonymous && name == "" {
			if !collectEmbeddedRowField(f, idx, out, seen) {
				return false
			}
			continue
		}
		appendNamedRowField(f, name, opts, idx, out)
	}
	return true
}

func appendNamedRowField(f reflect.StructField, name, opts string, idx []int, out *[]rowFieldCandidate) {
	if !f.IsExported() {
		return
	}
	tagged := name != ""
	if !tagged {
		name = f.Name
	}
	*out = append(*out, rowFieldCandidate{
		name:   name,
		tagged: tagged,
		plan:   buildRowFieldPlan(idx, f.Type, hasJSONStringOpt(opts)),
	})
}

func collectEmbeddedRowField(f reflect.StructField, idx []int, out *[]rowFieldCandidate, seen map[reflect.Type]bool) bool {
	ft := f.Type
	if ft.Kind() == reflect.Pointer {
		return false
	}
	if ft.Kind() == reflect.Struct && ft != timeType {
		return collectRowFields(ft, idx, out, seen)
	}
	if f.IsExported() {
		*out = append(*out, rowFieldCandidate{
			name: f.Name,
			plan: buildRowFieldPlan(idx, f.Type, false),
		})
	}
	return true
}

func resolveDominantRowFields(cands []rowFieldCandidate) []rowFieldCandidate {
	slices.SortFunc(cands, compareRowFieldByNameAndDominance)
	out := make([]rowFieldCandidate, 0, len(cands))
	for i := 0; i < len(cands); {
		j := i + 1
		for j < len(cands) && cands[j].name == cands[i].name {
			j++
		}
		if winner, ok := pickDominantCandidate(cands[i:j]); ok {
			out = append(out, winner)
		}
		i = j
	}
	slices.SortFunc(out, compareRowFieldPrecedence)
	return out
}

func compareRowFieldByNameAndDominance(a, b rowFieldCandidate) int {
	if c := cmp.Compare(a.name, b.name); c != 0 {
		return c
	}
	return compareRowFieldPrecedence(a, b)
}

func compareRowFieldPrecedence(a, b rowFieldCandidate) int {
	if c := cmp.Compare(len(a.plan.index), len(b.plan.index)); c != 0 {
		return c
	}
	if a.tagged != b.tagged {
		if a.tagged {
			return -1
		}
		return 1
	}
	return slices.Compare(a.plan.index, b.plan.index)
}

func pickDominantCandidate(group []rowFieldCandidate) (rowFieldCandidate, bool) {
	if len(group) == 1 {
		return group[0], true
	}
	// Group is sorted by (depth ASC, tagged DESC): group[0] has minimal depth
	// and highest tag priority. It wins iff group[1] is strictly dominated.
	first, second := group[0], group[1]
	if len(first.plan.index) < len(second.plan.index) {
		return first, true
	}
	if first.tagged && !second.tagged {
		return first, true
	}
	return rowFieldCandidate{}, false
}

func registerDominantRowFields(p *rowStructPlan, fields []rowFieldCandidate) {
	for _, c := range fields {
		p.byExact[c.name] = c.plan
	}
	for _, c := range fields {
		snake := casing.ToSnake(c.name)
		if _, exists := p.byExact[snake]; !exists {
			p.byExact[snake] = c.plan
		}
		for _, k := range []string{asciicase.Lower(c.name), asciicase.Lower(snake)} {
			if _, exists := p.byLower[k]; !exists {
				p.byLower[k] = c.plan
			}
		}
	}
}

func hasJSONStringOpt(opts string) bool {
	for opts != "" {
		var tok string
		tok, opts, _ = strings.Cut(opts, ",")
		if tok == "string" {
			return true
		}
	}
	return false
}

func buildRowFieldPlan(idx []int, ft reflect.Type, stringOpt bool) *rowFieldPlan {
	fp := &rowFieldPlan{index: idx}
	if stringOpt || hasCustomUnmarshaler(ft) {
		return fp
	}
	if ft.Kind() == reflect.Pointer {
		fp.isPtr = true
		ft = ft.Elem()
		if ft.Kind() == reflect.Pointer || hasCustomUnmarshaler(ft) {
			return fp
		}
	}
	fp.elemType = ft
	fp.kind, fp.sliceElemPtr = classifyRowFieldType(ft)
	return fp
}

func classifyRowFieldType(ft reflect.Type) (rowFieldKind, bool) {
	if ft == timeType {
		return rowFieldTime, false
	}
	switch ft.Kind() {
	case reflect.String:
		return rowFieldString, false
	case reflect.Bool:
		return rowFieldBool, false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rowFieldInt, false
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rowFieldUint, false
	case reflect.Float32, reflect.Float64:
		return rowFieldFloat, false
	case reflect.Struct:
		return rowFieldStruct, false
	case reflect.Slice:
		return classifyRowSliceType(ft.Elem())
	default:
		return rowFieldFallback, false
	}
}

func classifyRowSliceType(elem reflect.Type) (rowFieldKind, bool) {
	if elem.Kind() == reflect.String && !hasCustomUnmarshaler(elem) {
		return rowFieldStringSlice, false
	}
	isPtr := false
	if elem.Kind() == reflect.Pointer {
		isPtr = true
		elem = elem.Elem()
	}
	if elem.Kind() == reflect.Struct && elem != timeType && !hasCustomUnmarshaler(elem) {
		return rowFieldStructSlice, isPtr
	}
	return rowFieldFallback, false
}

func isASCIIKey(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func (p *rowStructPlan) lookup(key string) (*rowFieldPlan, bool) {
	if fp, ok := p.byExact[key]; ok {
		return fp, true
	}
	if !isASCIIKey(key) {
		return nil, false
	}
	if fp, ok := p.byLower[asciicase.Lower(key)]; ok {
		return fp, true
	}
	camel := casing.ToCamel(key)
	if camel != key {
		return p.byLower[asciicase.Lower(camel)], true
	}
	return nil, true
}

func populateStructFast(m map[string]any, dst reflect.Value) bool {
	plan := getRowStructPlan(dst.Type())
	if plan.fallback {
		return false
	}
	return populateStructWithPlan(m, dst, plan)
}

func populateStructWithPlan(m map[string]any, dst reflect.Value, plan *rowStructPlan) bool {
	for k, v := range m {
		fp, ok := plan.lookup(k)
		if !ok {
			return false
		}
		if fp == nil {
			continue
		}
		if fp.kind == rowFieldFallback {
			return false
		}
		fv := dst.FieldByIndex(fp.index)
		if v == nil {
			clearNullableField(fv)
			continue
		}
		if !assignRowField(fv, fp, v) {
			return false
		}
	}
	return true
}

func clearNullableField(fv reflect.Value) {
	switch fv.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		fv.SetZero()
	}
}

func assignRowField(fv reflect.Value, fp *rowFieldPlan, v any) bool {
	target := fv
	var alloc reflect.Value
	if fp.isPtr {
		alloc = reflect.New(fp.elemType)
		target = alloc.Elem()
	}
	if !assignRowElem(target, fp, v) {
		return false
	}
	if fp.isPtr {
		fv.Set(alloc)
	}
	return true
}

func assignRowElem(target reflect.Value, fp *rowFieldPlan, v any) bool {
	switch fp.kind {
	case rowFieldString:
		s, ok := v.(string)
		if ok {
			target.SetString(s)
		}
		return ok
	case rowFieldBool:
		b, ok := v.(bool)
		if ok {
			target.SetBool(b)
		}
		return ok
	case rowFieldInt, rowFieldUint, rowFieldFloat:
		return assignRowNumeric(target, fp.kind, v)
	case rowFieldTime:
		tm, ok := toTimeValue(v)
		if ok {
			target.Set(reflect.ValueOf(tm))
		}
		return ok
	case rowFieldStruct:
		sub, ok := v.(map[string]any)
		return ok && populateStructFast(sub, target)
	case rowFieldStructSlice:
		return assignStructSlice(target, fp, v)
	case rowFieldStringSlice:
		return assignStringSlice(target, v)
	default:
		return false
	}
}

func assignRowNumeric(target reflect.Value, kind rowFieldKind, v any) bool {
	switch kind {
	case rowFieldInt:
		n, ok := toExactInt64(v)
		if !ok || target.OverflowInt(n) {
			return false
		}
		target.SetInt(n)
		return true
	case rowFieldUint:
		u, ok := toExactUint64(v)
		if !ok || target.OverflowUint(u) {
			return false
		}
		target.SetUint(u)
		return true
	default:
		f, ok := toFloat64(v)
		if !ok || target.OverflowFloat(f) {
			return false
		}
		target.SetFloat(f)
		return true
	}
}

func assignStructSlice(target reflect.Value, fp *rowFieldPlan, v any) bool {
	elemStructType := fp.elemType.Elem()
	if fp.sliceElemPtr {
		elemStructType = elemStructType.Elem()
	}
	switch items := v.(type) {
	case []map[string]any:
		return assignMapStructSlice(target, fp, elemStructType, items)
	case []any:
		return assignAnyStructSlice(target, fp, elemStructType, items)
	default:
		return false
	}
}

func assignMapStructSlice(target reflect.Value, fp *rowFieldPlan, elemStructType reflect.Type, items []map[string]any) bool {
	sl := reflect.MakeSlice(fp.elemType, len(items), len(items))
	for i, item := range items {
		if !populateSliceElem(sl.Index(i), elemStructType, fp.sliceElemPtr, item) {
			return false
		}
	}
	target.Set(sl)
	return true
}

func assignAnyStructSlice(target reflect.Value, fp *rowFieldPlan, elemStructType reflect.Type, items []any) bool {
	sl := reflect.MakeSlice(fp.elemType, len(items), len(items))
	for i, raw := range items {
		if raw == nil && fp.sliceElemPtr {
			continue
		}
		item, ok := raw.(map[string]any)
		if !ok || !populateSliceElem(sl.Index(i), elemStructType, fp.sliceElemPtr, item) {
			return false
		}
	}
	target.Set(sl)
	return true
}

func populateSliceElem(slot reflect.Value, elemStructType reflect.Type, isPtr bool, item map[string]any) bool {
	if isPtr {
		ptr := reflect.New(elemStructType)
		if !populateStructFast(item, ptr.Elem()) {
			return false
		}
		slot.Set(ptr)
		return true
	}
	return populateStructFast(item, slot)
}

func assignStringSlice(target reflect.Value, v any) bool {
	switch items := v.(type) {
	case []string:
		sl := reflect.MakeSlice(target.Type(), len(items), len(items))
		for i, s := range items {
			sl.Index(i).SetString(s)
		}
		target.Set(sl)
		return true
	case []any:
		sl := reflect.MakeSlice(target.Type(), len(items), len(items))
		for i, raw := range items {
			s, ok := raw.(string)
			if !ok {
				return false
			}
			sl.Index(i).SetString(s)
		}
		target.Set(sl)
		return true
	default:
		return false
	}
}

func toExactInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int16:
		return int64(n), true
	case int8:
		return int64(n), true
	case uint64:
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case uint:
		if uint64(n) > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < math.MinInt64 || n >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

func toExactUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case uint64:
		return n, true
	case uint:
		return uint64(n), true
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < 0 || n >= 18446744073709551616.0 {
			return 0, false
		}
		return uint64(n), true
	case json.Number:
		i, err := n.Int64()
		return uint64(i), err == nil && i >= 0
	default:
		return 0, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func toTimeValue(v any) (time.Time, bool) {
	switch t := v.(type) {
	case time.Time:
		return t, true
	case string:
		if parsed, err := time.Parse(time.RFC3339Nano, t); err == nil {
			return parsed, true
		}
		if parsed, err := time.Parse(time.DateOnly, t); err == nil {
			return parsed, true
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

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
		switch s := v.(type) {
		case []any:
			out := make([]any, len(s))
			for i, item := range s {
				out[i] = widenDates(item, t.Elem())
			}
			return out
		case []map[string]any:
			out := make([]any, len(s))
			for i, item := range s {
				out[i] = widenDates(item, t.Elem())
			}
			return out
		}
	}
	return v
}

func widenStructDates(m map[string]any, t reflect.Type) map[string]any {
	out := m
	copied := false
	seen := make(map[reflect.Type]bool)
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		if seen[t] {
			return
		}
		seen[t] = true
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
				walk(ft)
				continue
			}
			if !f.IsExported() {
				continue
			}
			switch ft.Kind() {
			case reflect.Struct, reflect.Slice, reflect.Array:
			default:
				continue
			}
			if name == "" {
				name = f.Name
			}
			for k, item := range out {
				if !strings.EqualFold(k, name) {
					continue
				}
				if _, isText := item.(string); !isText && ft == timeType {
					continue
				}
				widened := widenDates(item, f.Type)
				if s, ok := widened.(string); ok && s == item {
					continue
				}
				if !copied {
					out, copied = maps.Clone(m), true
				}
				out[k] = widened
			}
		}
	}
	walk(t)
	return out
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
	if err := q.requireTenantCtx(ctx); err != nil {
		return false, err
	}
	if err := q.requireOwnerCtx(ctx); err != nil {
		return false, err
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return false, err
	}
	qb := query.Select("1").From(q.handler.Entity.GetTable())
	if err := q.applyWheres(ctx, func(sql string, args ...any) { qb.Where(sql, args...) }); err != nil {
		return false, err
	}
	req := syntheticRequest(ctx, "GET", "/")
	q.handler.ApplyTenantScope(qb, req)
	q.handler.ApplyOwnerScope(qb, req)
	q.handler.ApplyReadScope(qb, req)
	applySoftDelete(q.handler, qb, nil, ctx)
	hookWheres, err := q.handler.runBeforeList(ctx, req)
	if err != nil {
		return false, err
	}
	for _, c := range hookWheres {
		qb.Where(c.SQL, c.Args...)
	}
	qb.Limit(1)
	sqlStr, args := qb.Build()
	var one int
	if err := q.exec(ctx).QueryRowContext(ctx, sqlStr, args...).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// UpdateAll sets fields on every live row the query matches, under the
// tenant and owner scopes but not read scopes, ignoring Limit, Offset and
// Order, and returns the rows touched. fields is keyed as CreateOne reads
// a body and is not modified. A body that sets no writable field is an
// error. It runs no hook but those of [hook.HookRegistry.RegisterConverter].
// Replaced stored objects are released after commit.
func (q *TypedQuery[T]) UpdateAll(ctx context.Context, fields map[string]any) (int, error) {
	if err := q.requireTenantCtx(ctx); err != nil {
		return 0, err
	}
	if err := q.requireOwnerCtx(ctx); err != nil {
		return 0, err
	}
	body, sets, err := q.prepareUpdateBody(ctx, fields)
	if err != nil {
		return 0, err
	}
	ub, err := q.buildUpdateQuery(ctx, body, sets)
	if err != nil {
		return 0, err
	}
	return q.handler.bulkWrite(ctx, event.EntityUpdated, func(ctx context.Context, ch *CrudHandler) (int, error) {
		if ch.Storage != nil && setsMediaColumn(ch.mediaFields(), body) {
			return ch.updateReturningObjects(ctx, ub)
		}
		return ch.execBulk(ctx, ub)
	})
}

func (ch *CrudHandler) execBulk(ctx context.Context, ub *query.UpdateBuilder) (int, error) {
	sqlStr, args := ub.Build()
	n, err := ch.execAffected(ctx, sqlStr, args)
	return int(n), err
}

func (q *TypedQuery[T]) prepareUpdateBody(ctx context.Context, fields map[string]any) (map[string]any, func(schema.Field) bool, error) {
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("UpdateAll: no fields to set")
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return nil, nil, err
	}
	body := maps.Clone(fields)
	if err := q.handler.bodyColumns(body); err != nil {
		return nil, nil, err
	}
	if hooks := q.handler.Hooks; hooks != nil {
		if err := hooks.Convert(hookCtx(WithoutElevation(ctx)), body); err != nil {
			return nil, nil, &beforeHookError{err: err}
		}
	}
	if err := q.handler.checkStateBulk(body); err != nil {
		return nil, nil, err
	}
	if err := q.handler.validateMediaURLs(body); err != nil {
		return nil, nil, err
	}
	if err := q.handler.checkMediaProvenance(ctx, body, nil); err != nil {
		return nil, nil, err
	}
	if err := q.handler.coerceNumberColumnValues(body); err != nil {
		return nil, nil, err
	}
	vr := schema.ValidatePartial(q.handler.entitySchema(), body)
	if !vr.Valid {
		return nil, nil, &ValidationError{fields: vr.Errors}
	}
	if err := q.handler.refuseInexactDecimals(ctx, body); err != nil {
		return nil, nil, err
	}
	sets := func(f schema.Field) bool { return q.handler.updateSets(ctx, f, false) }
	if err := q.handler.checkBelongsToScope(ctx, nil, fkWrite{body: body, sets: sets, holds: q.handler.scopedHeld(ctx)}); err != nil {
		return nil, nil, err
	}
	return body, sets, nil
}

func (q *TypedQuery[T]) buildUpdateQuery(ctx context.Context, body map[string]any, sets func(schema.Field) bool) (*query.UpdateBuilder, error) {
	ub := query.Update(q.handler.Entity.GetTable())
	anySet := false
	for _, f := range q.handler.Entity.GetFields() {
		if !sets(f) {
			continue
		}
		val, ok := body[f.Name]
		if !ok {
			continue
		}
		ub.Set(f.Name, q.handler.bindJSONValue(f.Name, val))
		anySet = true
	}
	if col := autoUpdatedAtColumn(q.handler.Entity); col != "" {
		if val, supplied := body[col]; supplied {
			ub.Set(col, q.handler.bindJSONValue(col, val))
			anySet = true
		} else {
			ub.Set(col, generateFieldValue(schema.AutoTimestamp))
		}
	}
	if !anySet {
		return nil, errNoFieldsToUpdate
	}
	if err := q.applyWheres(ctx, func(sql string, args ...any) { ub.Where(sql, args...) }); err != nil {
		return nil, err
	}
	if q.handler.Entity.Config.Scope.SoftDelete {
		ub.Where("deleted_at IS NULL")
	}
	req := syntheticRequest(ctx, "PATCH", "/")
	q.handler.ApplyTenantScopeUpdate(ub, req)
	q.handler.ApplyOwnerScopeUpdate(ub, req)
	return ub, nil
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
	if err := q.requireOwnerCtx(ctx); err != nil {
		return 0, err
	}
	if err := q.handler.refuseLegacyTimestampConditions(ctx, q.wheres); err != nil {
		return 0, err
	}
	req := syntheticRequest(ctx, "DELETE", "/")
	if q.handler.Entity.Config.Scope.SoftDelete {
		ub := query.Update(q.handler.Entity.GetTable()).
			Set("deleted_at", schema.FormatTimestamp(time.Now()))
		if err := q.applyWheres(ctx, func(sql string, args ...any) { ub.Where(sql, args...) }); err != nil {
			return 0, err
		}
		ub.Where("deleted_at IS NULL")
		q.handler.ApplyTenantScopeUpdate(ub, req)
		q.handler.ApplyOwnerScopeUpdate(ub, req)
		return q.handler.bulkWrite(ctx, event.EntityDeleted, func(ctx context.Context, ch *CrudHandler) (int, error) {
			return ch.execBulk(ctx, ub)
		})
	}

	db := query.Delete(q.handler.Entity.GetTable())
	if err := q.applyWheres(ctx, func(sql string, args ...any) { db.Where(sql, args...) }); err != nil {
		return 0, err
	}
	q.handler.ApplyTenantScopeDelete(db, req)
	q.handler.ApplyOwnerScopeDelete(db, req)
	return q.handler.bulkWrite(ctx, event.EntityDeleted, func(ctx context.Context, ch *CrudHandler) (int, error) {
		return ch.deleteReturningObjects(ctx, db)
	})
}

// IsNotFound reports whether err is sql.ErrNoRows or a typed update or
// delete that matched no row.
func IsNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNotFound)
}
