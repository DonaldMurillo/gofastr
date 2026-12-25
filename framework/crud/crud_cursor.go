package crud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
)

// cursorFields returns the keyset columns: CursorFields, else CursorField,
// then every key column they do not name.
func (ch *CrudHandler) cursorFields() []string {
	var fields []string
	switch p := ch.Entity.Config.Pagination; {
	case len(p.CursorFields) > 0:
		fields = append(fields, p.CursorFields...)
	case p.CursorField != "":
		fields = append(fields, p.CursorField)
	}
	for _, k := range ch.keyCols() {
		if !slices.Contains(fields, k) {
			fields = append(fields, k)
		}
	}
	return fields
}

// serveCursorList serves a keyset page ordered by cursorFields. extraWhere
// is every clause the page applies; hookWhere is its BeforeList part.
func (ch *CrudHandler) serveCursorList(ctx context.Context, w http.ResponseWriter, r *http.Request, q url.Values, cols []string, includes []*IncludeNode, filters []filter.ParsedFilter, nested []nestedFilter, limit int, extraWhere, hookWhere []hook.WhereClause) {
	w.Header().Set("Cache-Control", "no-store")
	cursor, direction := q.Get("cursor"), q.Get("direction")
	if !directionParamValid(q["direction"]) {
		writeJSONError(w, r, http.StatusBadRequest, reasonBadDirection)
		return
	}
	fields, keys := ch.cursorFields(), ch.keyCols()
	unprojected := ch.unprojectedCursorCols(cols, fields)
	textKeys := ch.storedTimestampKeys(ctx, fields)
	cols = append(append(slices.Clip(cols), unprojected...), storedTextColumns(fields, textKeys)...)

	qb := query.Select(cols...).From(ch.Entity.GetTable())
	filter.ApplyToQuery(qb, filters)
	applyListClauses(ch, qb, r, q, nested, extraWhere)

	isDate := func(f string) bool { return ch.queryField(f).Type == schema.Date }
	if cursor != "" && !ch.applyCursorCondition(ctx, w, r, q, qb, cursor, direction, fields, keys, hookWhere, isDate, textKeys) {
		return
	}
	orderDir := "ASC"
	if direction == "backward" {
		orderDir = "DESC"
	}
	for _, f := range fields {
		qb.Order(f, orderDir)
	}
	qb.Limit(limit + 1)

	results, ok := ch.queryCursorRows(ctx, w, r, qb, cols)
	if !ok {
		return
	}
	page, ok := ch.buildCursorResponse(w, r, results, fields, keys, isDate, textKeys, limit)
	if !ok {
		return
	}
	ch.stripCursorExtras(page.Data, unprojected, textKeys)
	ch.finishCursorList(ctx, w, r, page, includes, direction, extraWhere)
}

func (ch *CrudHandler) unprojectedCursorCols(cols, fields []string) []string {
	var unprojected []string
	for _, k := range fields {
		if !slices.Contains(cols, k) {
			unprojected = append(unprojected, k)
		}
	}
	return unprojected
}

func (ch *CrudHandler) applyCursorCondition(ctx context.Context, w http.ResponseWriter, r *http.Request, q url.Values, qb *query.QueryBuilder, cursor, direction string, fields, keys []string, hookWhere []hook.WhereClause, isDate func(string) bool, textKeys map[string]string) bool {
	decoded, err := decodeCursorFor(cursor, fields, keys)
	if err != nil {
		writeErrJSON(w, r, http.StatusBadRequest, i18n.Wrap(reasonInvalidCursor, err), i18n.Phrase{})
		return false
	}
	carried, err := ch.coerceCursorFields(fields, decoded, textKeys)
	if err != nil {
		writeErrJSON(w, r, http.StatusBadRequest, i18n.Wrap(reasonInvalidCursor, err), i18n.Phrase{})
		return false
	}
	args, err := ch.cursorAnchor(ctx, r, q, fields, keys, carried, hookWhere, isDate, textKeys)
	if errors.Is(err, errCursorAnchorGone) {
		writeErrJSON(w, r, http.StatusBadRequest, i18n.Wrap(reasonInvalidCursor, i18n.NewError(reasonCursorAnchorGone, nil)), i18n.Phrase{})
		return false
	}
	if err != nil {
		writeInternalError(w, r, "crud: cursor anchor for %s: %v", ch.Entity.GetTable(), err)
		return false
	}
	op := ">"
	if direction == "backward" {
		op = "<"
	}
	addCursorKeysetWhere(qb, fields, op, args)
	return true
}

func addCursorKeysetWhere(qb *query.QueryBuilder, fields []string, op string, args []any) {
	if len(fields) == 1 {
		qb.Where(fmt.Sprintf("%s %s $1", query.QuoteKeyword(fields[0]), op), args[0])
		return
	}
	placeholders := make([]string, len(fields))
	for i := range fields {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	qb.Where(fmt.Sprintf("(%s) %s (%s)", strings.Join(query.QuoteKeywords(fields), ", "), op, strings.Join(placeholders, ", ")), args...)
}

func (ch *CrudHandler) coerceCursorValue(field, raw string, textKeys map[string]string) (any, error) {
	if _, stored := textKeys[field]; stored {
		return storedTimestampText(field, raw)
	}
	return filter.CoerceValue(field, ch.queryField(field).Type, raw)
}

func (ch *CrudHandler) coerceCursorFields(fields []string, decoded map[string]string, textKeys map[string]string) (map[string]any, error) {
	carried := make(map[string]any, len(fields))
	for _, f := range fields {
		raw, ok := decoded[f]
		if !ok {
			continue
		}
		v, err := ch.coerceCursorValue(f, raw, textKeys)
		if err != nil {
			return nil, err
		}
		carried[f] = v
	}
	return carried, nil
}

func (ch *CrudHandler) queryCursorRows(ctx context.Context, w http.ResponseWriter, r *http.Request, qb *query.QueryBuilder, cols []string) ([]map[string]any, bool) {
	dataSQL, dataArgs := qb.Build()
	rows, err := ch.conn(ctx).QueryContext(ctx, dataSQL, dataArgs...)
	if err != nil {
		writeInternalError(w, r, "crud: cursor query failed: %v", err)
		return nil, false
	}
	defer rows.Close()
	results, err := ch.scanMany(rows, cols)
	if err != nil {
		writeInternalError(w, r, "crud: cursor scan failed: %v", err)
		return nil, false
	}
	return results, true
}

func (ch *CrudHandler) buildCursorResponse(w http.ResponseWriter, r *http.Request, results []map[string]any, fields, keys []string, isDate func(string) bool, textKeys map[string]string, limit int) (pagination.CursorPage, bool) {
	page, err := buildCursorPage(results, fields, keys, ch.convertKey, isDate, textKeys, limit)
	if errors.Is(err, errCursorKeyTooLong) {
		logf("crud: cursor page for %s: %v", ch.Entity.GetTable(), err)
		writeJSONError(w, r, http.StatusInternalServerError, reasonCursorKeyTooLong)
		return page, false
	}
	if err != nil {
		writeInternalError(w, r, "crud: cursor page for %s: %v", ch.Entity.GetTable(), err)
		return page, false
	}
	return page, true
}

func (ch *CrudHandler) stripCursorExtras(data []map[string]any, unprojected []string, textKeys map[string]string) {
	for _, f := range unprojected {
		k := ch.convertKey(f)
		for _, row := range data {
			delete(row, k)
		}
	}
	for _, textKey := range textKeys {
		for _, row := range data {
			delete(row, textKey)
		}
	}
}

func (ch *CrudHandler) finishCursorList(ctx context.Context, w http.ResponseWriter, r *http.Request, page pagination.CursorPage, includes []*IncludeNode, direction string, extraWhere []hook.WhereClause) {
	if err := ch.applyIncludeTree(withRealRequest(WithReadHooks(ctx), r), page.Data, includes); err != nil {
		writeIncludeError(w, r, "cursor", err)
		return
	}
	if direction == "backward" {
		slices.Reverse(page.Data)
	}
	ch.maskOwn(ctx, page.Data...)
	if ch.Hooks != nil {
		payload := &hook.ListPayload{Request: r, Where: extraWhere, Results: page.Data}
		if err := ch.applyAfterList(ctx, payload); err != nil {
			writeInternalError(w, r, "crud: after-list hook failed (cursor): %v", err)
			return
		}
		page.Data = payload.Results
	}
	writeJSONStatus(w, r, http.StatusOK, page)
}

// decodeCursorFor decodes a cursor naming every cursor field or the key
// columns alone; one that fits neither answers the full shape's refusal.
func decodeCursorFor(cursor string, fields, keys []string) (map[string]string, error) {
	vals, err := decodeCursorAny(cursor, fields)
	if err == nil || len(fields) == len(keys) {
		return vals, err
	}
	if kv, kerr := decodeCursorAny(cursor, keys); kerr == nil {
		return kv, nil
	}
	return nil, err
}

// decodeCursorAny decodes the single-field encoding when fields has one
// entry and the multi-field one otherwise, keyed by column name.
func decodeCursorAny(cursor string, fields []string) (map[string]string, error) {
	if out, ok, err := decodeMultiCursorFields(cursor, fields); ok {
		return out, err
	}
	if name, val, err := pagination.DecodeCursor(cursor); err == nil && len(fields) > 0 {
		if len(fields) > 1 {
			return nil, i18n.NewError(reasonCursorNotComposite, map[string]any{"expected": len(fields)})
		}
		if name != fields[0] {
			return nil, i18n.NewError(reasonCursorFieldMismatch, map[string]any{"field": strconv.Quote(name), "expected": strconv.Quote(fields[0])})
		}
		return map[string]string{fields[0]: val}, nil
	}
	return nil, i18n.NewError(reasonCursorFormat)
}

func decodeMultiCursorFields(cursor string, fields []string) (map[string]string, bool, error) {
	mf, err := pagination.DecodeMultiCursor(cursor)
	if err != nil || len(mf) == 0 {
		return nil, false, nil
	}
	if len(fields) <= 1 {
		return nil, true, i18n.NewError(reasonCursorComposite, map[string]any{"count": len(mf)})
	}
	if len(mf) != len(fields) {
		return nil, true, i18n.NewError(reasonCursorFieldCount, map[string]any{"count": len(mf), "expected": len(fields)})
	}
	out := make(map[string]string, len(fields))
	for _, kv := range mf {
		if !slices.Contains(fields, kv.Name) {
			return nil, true, i18n.NewError(reasonCursorUnknownField, map[string]any{"field": strconv.Quote(kv.Name)})
		}
		if _, dup := out[kv.Name]; dup {
			return nil, true, i18n.NewError(reasonCursorDuplicateField, map[string]any{"field": strconv.Quote(kv.Name)})
		}
		out[kv.Name] = kv.Value
	}
	return out, true, nil
}

var errCursorAnchorGone = errors.New("cursor anchor row not found")

// cursorAnchor returns the keyset values the next page starts after: the
// carried ones, or for a key-only cursor the anchor row's, read under the
// page's scopes and hookWhere.
func (ch *CrudHandler) cursorAnchor(ctx context.Context, r *http.Request, q url.Values, fields, keys []string, carried map[string]any, hookWhere []hook.WhereClause, isDate func(string) bool, textKeys map[string]string) ([]any, error) {
	args, complete := collectCarriedArgs(fields, carried)
	if complete {
		return args, nil
	}
	row, err := ch.queryCursorAnchorRow(ctx, r, q, fields, keys, carried, hookWhere, textKeys)
	if err != nil {
		return nil, err
	}
	vals, err := keysetValues(row, fields, ch.convertKey, isDate, textKeys)
	if err != nil {
		return nil, err
	}
	for i, f := range fields {
		v, err := ch.coerceCursorValue(f, pagination.KeysetString(vals[f]), textKeys)
		if err != nil {
			return nil, fmt.Errorf("anchor value of %q: %w", f, err)
		}
		args[i] = v
	}
	return args, nil
}

func collectCarriedArgs(fields []string, carried map[string]any) ([]any, bool) {
	args := make([]any, len(fields))
	complete := true
	for i, f := range fields {
		if v, ok := carried[f]; ok {
			args[i] = v
		} else {
			complete = false
		}
	}
	return args, complete
}

func (ch *CrudHandler) queryCursorAnchorRow(ctx context.Context, r *http.Request, q url.Values, fields, keys []string, carried map[string]any, hookWhere []hook.WhereClause, textKeys map[string]string) (map[string]any, error) {
	selected := append(slices.Clip(fields), storedTextColumns(fields, textKeys)...)
	qb := query.Select(selected...).From(ch.Entity.GetTable())
	for _, k := range keys {
		qb.Where(query.QuoteKeyword(k)+" = $1", carried[k])
	}
	applyReadScopesQ(ch, qb, r, q)
	applyWhereClauses(qb, hookWhere)
	qb.Limit(1)
	sqlStr, sqlArgs := qb.Build()
	rows, err := ch.conn(ctx).QueryContext(ctx, sqlStr, sqlArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found, err := ch.scanMany(rows, selected)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, errCursorAnchorGone
	}
	return found[0], nil
}

// keysetValues reads fields from row for a cursor; a NULL is an error.
func keysetValues(row map[string]any, fields []string, convertKey func(string) string, isDate func(string) bool, textKeys map[string]string) (map[string]any, error) {
	out := map[string]any{}
	for _, f := range fields {
		key := convertKey(f)
		if textKey, stored := textKeys[f]; stored {
			key = textKey
		}
		v, ok := row[key]
		if !ok {
			continue
		}
		if v == nil {
			return nil, fmt.Errorf("cursor field %q is NULL in the last row", f)
		}
		if t, isTime := v.(time.Time); isTime && isDate != nil && isDate(f) {
			v = t.Format(time.DateOnly)
		}
		out[f] = v
	}
	return out, nil
}

// buildCursorPage assembles the CursorPage envelope, its cursor naming
// every cursor field when that fits the decoder's cap, else the key alone.
func buildCursorPage(data []map[string]any, fields, keys []string, convertKey func(string) string, isDate func(string) bool, textKeys map[string]string, limit int) (pagination.CursorPage, error) {
	hasMore := len(data) > limit
	if hasMore {
		data = data[:limit]
	}
	page := pagination.CursorPage{Data: data, HasMore: hasMore}
	if !hasMore || len(data) == 0 {
		return page, nil
	}
	dbRow, err := keysetValues(data[len(data)-1], fields, convertKey, isDate, textKeys)
	if err != nil {
		return page, err
	}
	encode := func(cols []string) string {
		if len(cols) == 1 {
			if val, ok := dbRow[cols[0]]; ok {
				return pagination.EncodeCursor(cols[0], val)
			}
			return ""
		}
		return pagination.EncodeMultiCursor(cols, dbRow)
	}
	page.Cursor = encode(fields)
	if !pagination.CursorFits(page.Cursor) && len(keys) < len(fields) {
		page.Cursor = encode(keys)
	}
	if !pagination.CursorFits(page.Cursor) {
		return page, fmt.Errorf("%w: %d bytes", errCursorKeyTooLong, len(page.Cursor))
	}
	return page, nil
}

var errCursorKeyTooLong = errors.New("the last row's key is too long for a cursor")

func directionParamValid(values []string) bool {
	for _, v := range values {
		if v != "" && v != "forward" && v != "backward" {
			return false
		}
	}
	return true
}
