package crud

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// Read-scope operators the filter package does not define.
const (
	readOpNeq        filter.FilterOp = "neq"
	readOpNotIn      filter.FilterOp = "not_in"
	readOpFailClosed filter.FilterOp = "fail_closed"
)

// entityReadScope returns nil when ent has no Exposure block.
func entityReadScope(ent *entity.Entity) *entity.ReadScopeConfig {
	if ent == nil || ent.Config.Exposure == nil {
		return nil
	}
	return ent.Config.Exposure.ReadScope
}

// readScopeFilters is nil when the caller is unrestricted.
func readScopeFilters(ctx context.Context, ent *entity.Entity) []filter.ParsedFilter {
	rs := entityReadScope(ent)
	if rs == nil || len(rs.Filter) == 0 || readScopeUnrestricted(ctx, ent) {
		return nil
	}
	types := map[string]schema.FieldType{}
	for _, f := range ent.GetFields() {
		types[f.Name] = f.Type
	}
	var out []filter.ParsedFilter
	for pi, p := range rs.Filter {
		out = appendReadScopePredicate(out, pi, p, types[p.Field])
	}
	return out
}

func appendReadScopePredicate(out []filter.ParsedFilter, pi int, p entity.RowPredicate, ft schema.FieldType) []filter.ParsedFilter {
	switch p.Op {
	case "", "eq":
		return append(out, filter.ParsedFilter{Field: p.Field, Op: filter.OpEq, Value: p.Value}.Coerced(ft))
	case "neq":
		return append(out, filter.ParsedFilter{Field: p.Field, Op: readOpNeq, Value: p.Value}.Coerced(ft))
	case "in":
		if len(p.Values) == 0 {
			return append(out, filter.ParsedFilter{Field: p.Field, Op: readOpFailClosed})
		}
		for _, v := range p.Values {
			out = append(out, filter.ParsedFilter{Field: p.Field, Op: filter.OpIn, Value: v}.Coerced(ft).InList("scope."+strconv.Itoa(pi)))
		}
		return out
	case "not_in":
		if len(p.Values) == 0 {
			return append(out, filter.ParsedFilter{Field: p.Field, Op: readOpFailClosed})
		}
		for _, v := range p.Values {
			out = append(out, filter.ParsedFilter{Field: p.Field, Op: readOpNotIn, Value: v}.Coerced(ft))
		}
		return out
	default:
		return append(out, filter.ParsedFilter{Field: p.Field, Op: readOpFailClosed})
	}
}

func readScopeUnrestricted(ctx context.Context, ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	if rs == nil {
		return true
	}
	if rs.Unrestricted != "" {
		return access.CanResource(ctx, access.Permission(rs.Unrestricted),
			access.Ref{Type: ent.GetName(), ID: ""})
	}
	_, signedIn := handler.GetUser(ctx)
	return signedIn
}

// renderReadScope renders preds as one parenthesised AND fragment, columns
// qualified by qualifier when set, placeholders numbered from startIdx.
func renderReadScope(preds []filter.ParsedFilter, qualifier string, startIdx int) (string, []any) {
	if len(preds) == 0 {
		return "", nil
	}
	if qualifier != "" && !isSafeTable(qualifier) {
		return "(1 = 0)", nil
	}
	for _, f := range preds {
		if !isSafeIdentifier(f.Field) {
			return "(1 = 0)", nil
		}
	}
	col := func(field string) string {
		if qualifier != "" {
			return query.QuoteKeyword(qualifier + "." + field)
		}
		return query.QuoteKeyword(field)
	}
	var parts []string
	var args []any
	idx := startIdx
	for i := 0; i < len(preds); i++ {
		f := preds[i]
		switch f.Op {
		case filter.OpIn:
			phs := []string{fmt.Sprintf("$%d", idx)}
			args = append(args, f.BindValue())
			idx++
			for i+1 < len(preds) && f.SameINList(preds[i+1]) {
				i++
				phs = append(phs, fmt.Sprintf("$%d", idx))
				args = append(args, preds[i].BindValue())
				idx++
			}
			parts = append(parts, fmt.Sprintf("%s IN (%s)", col(f.Field), strings.Join(phs, ", ")))
		case filter.OpEq:
			parts = append(parts, fmt.Sprintf("%s = $%d", col(f.Field), idx))
			args = append(args, f.BindValue())
			idx++
		case readOpNeq:
			parts = append(parts, fmt.Sprintf("%s <> $%d", col(f.Field), idx))
			args = append(args, f.BindValue())
			idx++
		case readOpNotIn:
			parts = append(parts, fmt.Sprintf("%s NOT IN ($%d)", col(f.Field), idx))
			args = append(args, f.BindValue())
			idx++
		case readOpFailClosed:
			parts = append(parts, fmt.Sprintf("%s IS NULL AND 1 = 0", col(f.Field)))
		default:
			parts = append(parts, "1 = 0")
		}
	}
	return "(" + strings.Join(parts, " AND ") + ")", args
}

func applyReadScopeWhere(addWhere func(sql string, args ...any), preds []filter.ParsedFilter) {
	if len(preds) == 0 {
		return
	}
	clause, args := renderReadScope(preds, "", 1)
	addWhere(clause, args...)
}

// ApplyReadScope ANDs the entity's ReadScope predicates for the request's
// caller into a SELECT on the entity's own table. It adds nothing when the
// entity declares none or the caller is unrestricted. Writes do not take it.
func (ch *CrudHandler) ApplyReadScope(qb *query.QueryBuilder, r *http.Request) {
	applyReadScopeWhere(func(sql string, args ...any) { qb.Where(sql, args...) }, readScopeFilters(r.Context(), ch.Entity))
}

// ApplyReadScopeCount mirrors ApplyReadScope for count queries.
func (ch *CrudHandler) ApplyReadScopeCount(cb *query.CountBuilder, r *http.Request) {
	applyReadScopeWhere(func(sql string, args ...any) { cb.Where(sql, args...) }, readScopeFilters(r.Context(), ch.Entity))
}

// readScopeAllowsRecord evaluates the read scope against an _events record.
func (ch *CrudHandler) readScopeAllowsRecord(record any) bool {
	rs := entityReadScope(ch.Entity)
	if rs == nil || len(rs.Filter) == 0 {
		return true
	}
	row, ok := record.(map[string]any)
	if !ok {
		return false
	}
	types := map[string]schema.FieldType{}
	for _, f := range ch.Entity.GetFields() {
		types[f.Name] = f.Type
	}
	for _, p := range rs.Filter {
		v, ok := ch.readScopeRowValue(row, p.Field)
		if !ok || v == nil {
			return false
		}
		got, ok := scopeText(types[p.Field], v)
		if !ok || !readScopePredicateMatches(types[p.Field], got, p) {
			return false
		}
	}
	return true
}

func (ch *CrudHandler) readScopeRowValue(row map[string]any, field string) (any, bool) {
	if v, ok := row[field]; ok {
		return v, true
	}
	v, ok := row[ch.convertKey(field)]
	return v, ok
}

func readScopePredicateMatches(ft schema.FieldType, got string, p entity.RowPredicate) bool {
	switch p.Op {
	case "", "eq":
		want, ok := scopeText(ft, p.Value)
		return ok && got == want
	case "neq":
		want, ok := scopeText(ft, p.Value)
		return ok && got != want
	case "in":
		matched, ok := scopeTextIn(ft, got, p.Values)
		return ok && matched
	case "not_in":
		matched, ok := scopeTextIn(ft, got, p.Values)
		return ok && !matched
	default:
		return false
	}
}

func scopeTextIn(ft schema.FieldType, got string, values []string) (matched, ok bool) {
	if len(values) == 0 {
		return false, false
	}
	for _, s := range values {
		want, valid := scopeText(ft, s)
		if !valid {
			return false, false
		}
		if want == got {
			matched = true
		}
	}
	return matched, true
}

// scopeText spells v the way readScopeAllowsRecord compares it.
func scopeText(ft schema.FieldType, v any) (string, bool) {
	if n, ok := v.(json.Number); ok {
		v = string(n)
	}
	if ft == schema.Decimal {
		if r, ok := decimalRat(v); ok {
			return "\x00" + r.RatString(), true
		}
	}
	if s, ok := v.(string); ok {
		v = filter.TypedBind(ft, s)
	}
	switch x := v.(type) {
	case time.Time:
		if ft == schema.Timestamp {
			return schema.FormatTimestamp(x), true
		}
	case int64:
		if ft == schema.Bool {
			return strconv.FormatBool(x != 0), true
		}
	case float64:
		return scopeFloatText(ft, x)
	}
	return fmt.Sprint(v), true
}

func scopeFloatText(ft schema.FieldType, x float64) (string, bool) {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return "", false
	}
	if ft == schema.Bool {
		return strconv.FormatBool(x != 0), true
	}
	if ft == schema.Int {
		if math.Abs(x) < 1<<53 {
			if r := new(big.Rat).SetFloat64(x); r != nil && r.IsInt() {
				return r.Num().String(), true
			}
		}
		return "", false
	}
	return fmt.Sprint(x), true
}

func decimalRat(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case json.Number:
		return decimalRat(string(x))
	case string:
		if _, err := filter.CoerceValue("", schema.Decimal, x); err != nil {
			return nil, false
		}
		return new(big.Rat).SetString(x)
	case float64:
		return new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
	case int64:
		return new(big.Rat).SetInt64(x), true
	}
	return nil, false
}
