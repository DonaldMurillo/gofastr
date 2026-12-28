package crud

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func relationIntText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		i, err := strconv.ParseInt(x, 10, 64)
		return strconv.FormatInt(i, 10), err == nil
	case json.Number:
		i, err := x.Int64()
		return strconv.FormatInt(i, 10), err == nil
	case float64:
		i, ok := exactFloatInt64(x)
		return strconv.FormatInt(i, 10), ok
	case int64:
		return strconv.FormatInt(x, 10), true
	case int:
		return strconv.Itoa(x), true
	}
	return "", false
}

func exactFloatInt64(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f != math.Trunc(f) {
		return 0, false
	}
	const exactLimit = 1 << 53
	if f >= exactLimit || f <= -exactLimit {
		return 0, false
	}
	return int64(f), true
}

func coerceInt64(val any) (int64, bool) {
	switch v := val.(type) {
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint:
		if uint64(v) <= math.MaxInt64 {
			return int64(v), true
		}
	case uint64:
		if v <= math.MaxInt64 {
			return int64(v), true
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v) && v >= -9.223372036854775808e18 && v < 9.223372036854776e18 {
			return int64(v), true
		}
	case json.Number:
		i, err := v.Int64()
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(v, 10, 64)
		return i, err == nil
	}
	return 0, false
}

func normalizeJSONNumbers(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, item := range x {
			x[k] = normalizeJSONNumbers(item)
		}
		return x
	case []any:
		for i, item := range x {
			x[i] = normalizeJSONNumbers(item)
		}
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		fl, err := x.Float64()
		if err != nil {
			return x
		}
		if roundsInteger(fl) || !roundTripsJSONNumber(x.String(), fl) {
			return x
		}
		return fl
	default:
		return v
	}
}

func roundTripsJSONNumber(literal string, f float64) bool {
	if f == math.Trunc(f) {
		return integerText(literal)
	}
	digits := func(s string) string {
		if i := strings.IndexAny(s, "eE"); i >= 0 {
			s = s[:i]
		}
		return strings.Trim(strings.Replace(s, ".", "", 1), "-0")
	}
	return digits(literal) == digits(strconv.FormatFloat(f, 'g', -1, 64))
}

func integerText(s string) bool {
	mant, exp := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mant, exp = s[:i], s[i+1:]
	}
	mant = strings.TrimLeft(mant, "+-")
	intPart, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimRight(intPart+frac, "0")
	if strings.Trim(digits, "0") == "" {
		return true
	}
	shift := len(intPart+frac) - len(digits) - len(frac)
	if exp == "" {
		return shift >= 0
	}
	e, err := strconv.Atoi(exp)
	if err != nil || e > 1<<30 || e < -(1<<30) {
		return !strings.HasPrefix(exp, "-")
	}
	return e+shift >= 0
}

func roundsInteger(f float64) bool {
	return f == math.Trunc(f) && math.Abs(f) >= 1<<53
}

func decodeStrictUseNumber(data []byte) (map[string]any, error) {
	if err := handler.CheckObjectKeys(data, handler.FoldJSONKey); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return nil, handler.Fail(http.StatusBadRequest, handler.ReasonInvalidJSON, map[string]any{"detail": handler.JSONErrorDetail(err)})
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, handler.Fail(http.StatusBadRequest, handler.ReasonInvalidJSON, map[string]any{"detail": handler.JSONTrailingData()})
	}
	if body == nil {
		return nil, bodyDecodeError(i18n.NewError(reasonEnvelopeNotObject))
	}
	normalizeJSONNumbers(body)
	return body, nil
}

func normalizeItemNumbers(items []map[string]any) {
	for _, item := range items {
		normalizeJSONNumbers(item)
	}
}

func zonelessTimestamp(s string) (string, bool) {
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format(time.RFC3339Nano), true
		}
	}
	return "", false
}

var floatTextRe = lazyre.Pattern{Expr: `^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$`}

func floatText(s string) (float64, bool) {
	if !floatTextRe.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func boolSpelling(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(x) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	case json.Number:
		if f, err := x.Float64(); err == nil && (f == 0 || f == 1) && integerText(x.String()) {
			return f == 1, true
		}
	case int64:
		if x == 0 || x == 1 {
			return x == 1, true
		}
	case float64:
		if x == 0 || x == 1 {
			return x == 1, true
		}
	}
	return false, false
}

func (ch *CrudHandler) coerceNumberColumnValues(body map[string]any) error {
	return ch.coerceColumnValues(body, false)
}

func (ch *CrudHandler) coerceBeforeHooks(s schema.Schema, body map[string]any, update bool) (cleared []string) {
	cleared = dropEmptyFormValues(s, body, update)
	_ = ch.coerceColumnValues(body, true)
	return cleared
}

type coerced struct {
	value     any
	converted bool
	refused   i18n.Phrase
}

func convertedTo(v any) coerced { return coerced{value: v, converted: true} }

func (ch *CrudHandler) coerceColumnValues(body map[string]any, lenient bool) error {
	for _, f := range ch.snapshotFields() {
		raw, ok := body[f.Name]
		if !ok {
			continue
		}
		c := ch.columnValue(f, raw)
		if c.converted {
			body[f.Name] = c.value
		} else if !c.refused.IsZero() && !lenient {
			return &ValidationError{fields: map[string][]schema.Violation{f.Name: {{Reason: c.refused}}}}
		}
	}
	return nil
}

func (ch *CrudHandler) columnValue(f schema.Field, raw any) coerced {
	switch f.Type {
	case schema.JSON:
		return coerced{}
	case schema.Int:
		return intColumnValue(raw)
	case schema.Bool:
		if b, ok := boolSpelling(raw); ok && raw != any(b) {
			return convertedTo(b)
		}
		return coerced{}
	case schema.Timestamp:
		return timestampValue(raw)
	case schema.Float:
		return floatColumnValue(raw)
	case schema.Relation:
		if ch.Entity != nil && entity.RelationHoldsInt(ch.Registry, ch.Entity, f.Name) {
			return intRelationValue(raw)
		}
		return finiteNumber(raw)
	default:
		return finiteNumber(raw)
	}
}

func timestampValue(raw any) coerced {
	switch v := raw.(type) {
	case string:
		if ts, ok := zonelessTimestamp(v); ok {
			return convertedTo(ts)
		}
		return coerced{}
	case *time.Time:
		if v == nil {
			return convertedTo(nil)
		}
		return convertedTo(schema.TimestampArg(v))
	case time.Time:
		return convertedTo(schema.TimestampArg(v))
	default:
		return finiteNumber(raw)
	}
}

func floatColumnValue(raw any) coerced {
	s, isText := raw.(string)
	if !isText {
		return finiteNumber(raw)
	}
	if n, ok := floatText(s); ok {
		return convertedTo(n)
	}
	return coerced{}
}

func intRelationValue(raw any) coerced {
	if raw == nil || raw == "" {
		return coerced{}
	}
	s, ok := relationIntText(raw)
	switch {
	case !ok:
		return coerced{refused: schema.ReasonNotInteger}
	case raw == any(s):
		return coerced{}
	default:
		return convertedTo(s)
	}
}

func finiteNumber(raw any) coerced {
	n, isNum := raw.(json.Number)
	if !isNum {
		return coerced{}
	}
	fl, err := n.Float64()
	if err != nil {
		return coerced{refused: schema.ReasonNotFinite}
	}
	return convertedTo(fl)
}

func intColumnValue(raw any) coerced {
	switch x := raw.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return convertedTo(i)
		}
		fl, err := x.Float64()
		if err != nil || !integerText(x.String()) {
			return coerced{refused: schema.ReasonNotInteger}
		}
		return wholeFloat(fl)
	case float64:
		return wholeFloat(x)
	case float32:
		return wholeFloat(float64(x))
	case string:
		if i, err := strconv.ParseInt(x, 10, 64); err == nil {
			return convertedTo(i)
		}
	}
	return coerced{}
}

func wholeFloat(fl float64) coerced {
	if i, ok := exactFloatInt64(fl); ok {
		return convertedTo(i)
	}
	if fl == math.Trunc(fl) {
		return coerced{refused: reasonBeyondPrecision}
	}
	return coerced{}
}
