package crud

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// relationIntText is a reference to an integer key in canonical decimal, or false.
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

// exactFloatInt64 converts an integral float64 strictly inside ±2^53; at or
// past it the float may be another literal's rounding, so it reports false.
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

// normalizeJSONNumbers turns each json.Number into int64 or float64 in place,
// keeping the json.Number when neither holds it exactly.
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

// The parsed float already fixes the sign and magnitude. Check the digits
// its shortest decimal representation would send back to a JSON client.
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

// integerText reports whether a JSON number literal names an integer, from
// its digits, in time linear in its length.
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

// decodeStrictUseNumber decodes a JSON object body with UseNumber, refusing
// ambiguous keys at any depth and trailing data.
func decodeStrictUseNumber(data []byte) (map[string]any, error) {
	if err := handler.CheckObjectKeys(data, handler.FoldJSONKey); err != nil {
		return nil, err
	}
	//gofastr:allow(GOFASTR1407) CheckObjectKeys already verified key uniqueness and casing (see doc comment); this decode only preserves integer precision via UseNumber.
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

// zonelessTimestamp reads a datetime-local value as UTC, in RFC 3339.
func zonelessTimestamp(s string) (string, bool) {
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format(time.RFC3339Nano), true
		}
	}
	return "", false
}

// floatTextRe refuses hex floats, underscores and Inf/NaN.
var floatTextRe = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$`)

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

// coerceNumberColumnValues converts a write body's values to their column's
// bind type, after the Before hooks and before validation. An Int column
// refuses a float or number it cannot hold exactly (reasonBeyondPrecision).
func (ch *CrudHandler) coerceNumberColumnValues(body map[string]any) error {
	return ch.coerceColumnValues(body, false)
}

// coerceBeforeHooks drops blank form values and converts what it can before
// the Before hooks, refusing nothing.
func (ch *CrudHandler) coerceBeforeHooks(s schema.Schema, body map[string]any, update bool) (cleared []string) {
	cleared = dropEmptyFormValues(s, body, update)
	_ = ch.coerceColumnValues(body, true)
	return cleared
}

// timestampValue is a Timestamp column's raw value in the text validation
// reads: a Go time formatted, a form's zoneless text given its zone, and
// a nil *time.Time as nil. Anything else is returned as it came.
func timestampValue(raw any) any {
	switch v := raw.(type) {
	case string:
		if ts, ok := zonelessTimestamp(v); ok {
			return ts
		}
	case *time.Time:
		if v == nil {
			return nil
		}
		return schema.TimestampArg(v)
	case time.Time:
		return schema.TimestampArg(v)
	}
	return raw
}

func (ch *CrudHandler) coerceColumnValues(body map[string]any, lenient bool) error {
	for _, f := range ch.snapshotFields() {
		raw, ok := body[f.Name]
		if !ok {
			continue
		}
		v, refused := ch.columnValue(f, raw)
		if refused.IsZero() {
			body[f.Name] = v
		} else if !lenient {
			return &ValidationError{fields: map[string][]schema.Violation{f.Name: {{Reason: refused}}}}
		}
	}
	return nil
}

// columnValue is raw as f's column binds it, or the reason it cannot be; a
// value it has no reading for is returned as it came, for validation.
func (ch *CrudHandler) columnValue(f schema.Field, raw any) (any, i18n.Phrase) {
	switch f.Type {
	case schema.JSON:
		return raw, i18n.Phrase{}
	case schema.Int:
		return intColumnValue(raw)
	case schema.Bool:
		if b, ok := boolSpelling(raw); ok {
			return b, i18n.Phrase{}
		}
		return raw, i18n.Phrase{}
	case schema.Timestamp:
		return finiteNumber(timestampValue(raw))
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

func floatColumnValue(raw any) (any, i18n.Phrase) {
	s, isText := raw.(string)
	if !isText {
		return finiteNumber(raw)
	}
	if n, ok := floatText(s); ok {
		return n, i18n.Phrase{}
	}
	return raw, i18n.Phrase{}
}

func intRelationValue(raw any) (any, i18n.Phrase) {
	if raw == nil || raw == "" {
		return raw, i18n.Phrase{}
	}
	s, ok := relationIntText(raw)
	if !ok {
		return raw, schema.ReasonNotInteger
	}
	return s, i18n.Phrase{}
}

func finiteNumber(raw any) (any, i18n.Phrase) {
	n, isNum := raw.(json.Number)
	if !isNum {
		return raw, i18n.Phrase{}
	}
	fl, err := n.Float64()
	if err != nil {
		return raw, schema.ReasonNotFinite
	}
	return fl, i18n.Phrase{}
}

func intColumnValue(raw any) (any, i18n.Phrase) {
	switch x := raw.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, i18n.Phrase{}
		}
		fl, err := x.Float64()
		if err != nil || !integerText(x.String()) {
			return raw, schema.ReasonNotInteger
		}
		return wholeFloat(raw, fl)
	case float64:
		return wholeFloat(raw, x)
	case float32:
		return wholeFloat(raw, float64(x))
	case string:
		if i, err := strconv.ParseInt(x, 10, 64); err == nil {
			return i, i18n.Phrase{}
		}
	}
	return raw, i18n.Phrase{}
}

// wholeFloat is fl as an int64 when it holds one exactly; raw stays for
// validation when fl has a fraction.
func wholeFloat(raw any, fl float64) (any, i18n.Phrase) {
	if i, ok := exactFloatInt64(fl); ok {
		return i, i18n.Phrase{}
	}
	if fl == math.Trunc(fl) {
		return raw, reasonBeyondPrecision
	}
	return raw, i18n.Phrase{}
}
