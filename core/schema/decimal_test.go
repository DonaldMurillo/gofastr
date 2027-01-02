package schema

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func decimalCode(t *testing.T, f Field, value string) string {
	t.Helper()
	err := Validate(f, value)
	if err == nil {
		return ""
	}
	return AsViolation(err).Code()
}

func TestDecimalExponentPastPostgresRangeRefused(t *testing.T) {
	for _, f := range []Field{
		{Name: "amount", Type: Decimal},
		{Name: "amount", Type: Decimal, RawType: "NUMERIC"},
		{Name: "amount", Type: Decimal, RawType: "TEXT"},
	} {
		for _, s := range []string{"1e-1001", "1e1001", "0e-1001", "-1E+1001", ".5e-1001", "1e-999999", "1e-999999999", "1e-99999999999999999999"} {
			if got := decimalCode(t, f, s); got != "decimal_exponent" {
				t.Errorf("RawType %q: %q = %q, want decimal_exponent", f.RawType, s, got)
			}
		}
	}
	open := Field{Name: "amount", Type: Decimal, RawType: "NUMERIC"}
	for _, s := range []string{"1e-1000", "1e-0001000", "1e300"} {
		if got := decimalCode(t, open, s); got != "" {
			t.Errorf("NUMERIC %q = %q", s, got)
		}
	}
}

func TestDecimalIntegerDigitsPastColumnRefused(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	for _, s := range []string{"1e16", "1e15", "12345678901234567", "1000000000000000", "-1000000000000000", "0.0000000001e25", "1000000000000000.0000"} {
		if got := decimalCode(t, f, s); got != "decimal_integer_digits" {
			t.Errorf("%q = %q, want decimal_integer_digits", s, got)
		}
	}
	for _, s := range []string{"999999999999999", "999999999999999.9999", "-999999999999999.9999", "1e14", "000000000000000000001", "0", "-0", "0.0", "+12.5"} {
		if got := decimalCode(t, f, s); got != "" {
			t.Errorf("%q = %q", s, got)
		}
	}
}

func TestDecimalFractionDigitsPastColumnRefused(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	for _, s := range []string{"1.23456", "0.00001", "1e-5", "1.5e-4", "-0.12345", "12345.678901"} {
		if got := decimalCode(t, f, s); got != "decimal_fraction_digits" {
			t.Errorf("%q = %q, want decimal_fraction_digits", s, got)
		}
	}
	for _, s := range []string{"1.2345", "1.23450000", "12345e-4", "0.0001", "1e-4", "00001.1000", "5."} {
		if got := decimalCode(t, f, s); got != "" {
			t.Errorf("%q = %q", s, got)
		}
	}
}

func TestDecimalRawTypePrecisionIsTheColumn(t *testing.T) {
	for _, c := range []struct{ raw, value, want string }{
		{"NUMERIC(10,2)", "12345678.12", ""},
		{"NUMERIC(10,2)", "123456789.1", "decimal_integer_digits"},
		{"NUMERIC(10,2)", "1.123", "decimal_fraction_digits"},
		{"numeric( 5 )", "12345", ""},
		{"numeric( 5 )", "123456", "decimal_integer_digits"},
		{"numeric( 5 )", "1.5", "decimal_fraction_digits"},
		{"decimal(30, 10)", "12345678901234567890.1234567891", ""},
		{"decimal(30, 10)", "1.12345678901", "decimal_fraction_digits"},
		{"DECIMAL(4,4)", "0.1234", ""},
		{"DECIMAL(4,4)", "1", "decimal_integer_digits"},
		{"NUMERIC", "1.123456789012345678901234567890", ""},
		{"NUMERIC", "1e300", ""},
		{"TEXT", "1.123456789", ""},
	} {
		if got := decimalCode(t, Field{Name: "amount", Type: Decimal, RawType: c.raw}, c.value); got != c.want {
			t.Errorf("RawType %q %q = %q, want %q", c.raw, c.value, got, c.want)
		}
	}
}

func TestDecimalColumnViolationParams(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	if v := AsViolation(Validate(f, "1.23456")); v.Params["max"] != 4 {
		t.Errorf("fraction params = %v", v.Params)
	}
	if v := AsViolation(Validate(f, "1e16")); v.Params["max"] != 15 {
		t.Errorf("integer params = %v", v.Params)
	}
	if v := AsViolation(Validate(f, "1e-1001")); v.Params["max"] != MaxDecimalExponent {
		t.Errorf("exponent params = %v", v.Params)
	}
}

func TestDecimalColumn(t *testing.T) {
	for _, c := range []struct {
		raw     string
		p, s    int
		bounded bool
	}{
		{"", 19, 4, true}, {"NUMERIC(10,2)", 10, 2, true}, {" Decimal ( 8 ) ", 8, 0, true},
		{"\tNUMERIC\n( 8 ,\r2\f)", 8, 2, true}, {"NUMERIC(8,2)\v", 0, 0, false},
		{"NUMERIC", 0, 0, false}, {"NUMERIC(3,5)", 0, 0, false}, {"NUMERIC(0)", 0, 0, false},
		{"NUMERIC(1001)", 0, 0, false}, {"NUMERIC(10,-2)", 0, 0, false}, {"TEXT", 0, 0, false},
		{"NUMERIC(10,2) NOT NULL", 0, 0, false},
	} {
		if p, s, ok := DecimalColumn(Field{Type: Decimal, RawType: c.raw}); p != c.p || s != c.s || ok != c.bounded {
			t.Errorf("DecimalColumn(%q) = %d,%d,%v want %d,%d,%v", c.raw, p, s, ok, c.p, c.s, c.bounded)
		}
	}
}

func TestDecimalScaleReadsPastThePrecision(t *testing.T) {
	for raw, want := range map[string]int{
		"": 4, "NUMERIC(10,2)": 2, "NUMERIC(10)": 0, "NUMERIC(3,5)": 5,
		"NUMERIC": -1, "TEXT": -1, "NUMERIC(0,2)": -1, "NUMERIC(3,1001)": -1,
	} {
		if scale, ok := DecimalScale(Field{Type: Decimal, RawType: raw}); ok != (want >= 0) || scale != max(want, 0) {
			t.Errorf("DecimalScale(%q) = %d,%v want %d", raw, scale, ok, want)
		}
	}
}

func TestDecimalExactOnSQLite(t *testing.T) {
	for _, sample := range []struct {
		column, literal string
		want            bool
	}{
		{"", "123456789012345.1", false}, {"", "12345678901234.5", true}, {"", "999999999999999.1234", false},
		{"", "0.000000000000001234", true}, {"", "123456789012345", true}, {"NUMERIC(30,0)", "123456789012345678", true},
		{"NUMERIC(30,0)", "1234567890123456789", true}, {"NUMERIC(30,0)", "9223372036854775807", true},
		{"NUMERIC(30,0)", "-9223372036854775808", true}, {"NUMERIC(30,0)", "+9223372036854775807", true},
		{"NUMERIC(30,0)", "9223372036854775808", false}, {"NUMERIC(30,0)", "-9223372036854775809", false},
		{"NUMERIC(30,0)", "10000000000000000000", true}, {"NUMERIC(30,0)", "1234567890123456789.0", false},
		{"NUMERIC(30,0)", "123456789012345678.0", false}, {"NUMERIC(30,0)", "1e18", true},
		{"DECIMAL(19,0)", "999999999999999e3", false}, {"INTEGER", "-999999999999999000.0", false},
		{"DECIMAL(19,0)", "999999999999999000", true}, {"REAL", "999999999999999e3", true},
		{"REAL", "9223372036854775807", false}, {"REAL", "-9223372036854775808", false},
		{"REAL", "1234567890123456789", false}, {"float", "9007199254740993", false},
		{"DOUBLE PRECISION", "9007199254740993", false}, {"REAL", "123456789012345", true},
		{"REAL", "1e-400", false}, {"REAL", "0e-400", true}, {"FLOATING POINT", "9223372036854775807", true},
		{"REALINT", "9223372036854775807", true}, {"REAL TEXT", "9223372036854775807", true},
		{"BLOB REAL", "9223372036854775807", true}, {"", "-1.00000000000000", true}, {"", "1.2e-3", true},
		{"NUMERIC", "1e-400", false}, {"NUMERIC", "-1e-400", false}, {"NUMERIC", "1e-320", false},
		{"NUMERIC", "1e-307", true}, {"NUMERIC", "0e-400", true}, {"NUMERIC", "-0.0", true},
		{"NUMERIC", "0.0000000000000000001", true}, {"TEXT", "1e-400", true}, {"TEXT", "999999999999999.1234", true},
		{"varchar(40)", "999999999999999.1234", true}, {"BLOB", "999999999999999.1234", true},
		{"BIGINT", "999999999999999.1234", false}, {"POINT", "999999999999999.1234", false},
	} {
		if got := DecimalExactOnSQLite(sample.column, sample.literal); got != sample.want {
			t.Errorf("DecimalExactOnSQLite(%q, %q) = %v, want %v", sample.column, sample.literal, got, sample.want)
		}
	}
}

func TestSQLiteDecimalRefusalReason(t *testing.T) {
	for _, s := range []struct {
		literal, reason, param string
		value                  any
	}{
		{"9223372036854775808", ReasonDecimalSignificantDigits.Code(), "max", SQLiteDecimalDigits},
		{"1e-400", ReasonDecimalUnderflow.Code(), "min", "1e-307"},
		{"999999999999999e3", ReasonDecimalRounding.Code(), "", nil},
	} {
		if v, refused := SQLiteDecimalRefusal("NUMERIC", s.literal); !refused || v.Reason.Code() != s.reason || v.Params[s.param] != s.value {
			t.Errorf("SQLiteDecimalRefusal(%q) = %v %v %v", s.literal, refused, v.Reason.Code(), v.Params)
		}
	}
}

func TestDecimalExactOnSQLiteRealAffinity(t *testing.T) {
	for _, col := range []string{"REAL", "DOUBLE PRECISION", "FLOAT"} {
		if DecimalExactOnSQLite(col, "123456789012345678") {
			t.Errorf("%s accepted precision-losing int", col)
		}
	}
}

func TestDecimalExactOnSQLiteFloatRange(t *testing.T) {
	for _, value := range []string{"1e400", "1e-400"} {
		if DecimalExactOnSQLite("NUMERIC", value) {
			t.Errorf("NUMERIC accepted %s", value)
		}
	}
	if !DecimalExactOnSQLite("NUMERIC", "0e-400") {
		t.Error("NUMERIC rejected zero")
	}
}

func TestNonFiniteBoundsBypass(t *testing.T) {
	dec := Field{Name: "amount", Type: Decimal, Min: new(float64(0))}
	for _, s := range []string{"NaN", "nan", "Inf", "-Inf", "+Inf", "inf"} {
		if validateField(dec, s) == nil {
			t.Errorf("Decimal accepted %q", s)
		}
	}
	if err := validateField(dec, "12.50"); err != nil {
		t.Errorf("Decimal rejected 12.50: %v", err)
	}
	flt := Field{Name: "rate", Type: Float, Min: new(float64(0))}
	if validateField(flt, math.NaN()) == nil || validateField(flt, math.Inf(1)) == nil {
		t.Error("Float accepted non-finite")
	}
}

func TestIntFloatOverflowRejected(t *testing.T) {
	noBound := Field{Name: "n", Type: Int}
	for _, v := range []float64{1e30, -1e30, 1e19, -1e19} {
		if validateField(noBound, v) == nil {
			t.Errorf("Int accepted %v", v)
		}
	}
	if err := validateField(noBound, float64(42)); err != nil {
		t.Errorf("Int rejected 42.0: %v", err)
	}
}

func TestIntBoundPrecision(t *testing.T) {
	capped := Field{Name: "n", Type: Int, Max: new(1e18)}
	if validateField(capped, "1000000000000000001") == nil {
		t.Error("Int accepted 1e18+1")
	}
	if err := validateField(capped, "1000000000000000000"); err != nil {
		t.Errorf("Int rejected 1e18: %v", err)
	}
}

func TestStringLengthRuneCount(t *testing.T) {
	if validateField(Field{Name: "code", Type: String, Min: new(float64(5))}, "👍👍") == nil {
		t.Error("String Min:5 accepted 2 runes")
	}
	if err := validateField(Field{Name: "code", Type: String, Max: new(float64(3))}, "日本語"); err != nil {
		t.Errorf("String Max:3 rejected 3 runes: %v", err)
	}
}

func TestDecimalBoundPrecision(t *testing.T) {
	const wideDecimal = "NUMERIC(38,20)"
	capped := Field{Name: "amount", Type: Decimal, RawType: wideDecimal, Max: new(float64(9007199254740992))}
	if validateField(capped, "9007199254740993") == nil {
		t.Error("Decimal accepted 2^53+1")
	}
	if err := validateField(capped, "9007199254740992"); err != nil {
		t.Errorf("Decimal rejected 2^53: %v", err)
	}
	if validateField(Field{Name: "amount", Type: Decimal, RawType: wideDecimal, Min: new(float64(9007199254740992))}, "9007199254740991") == nil {
		t.Error("Decimal accepted 2^53-1")
	}
	if validateField(Field{Name: "amount", Type: Decimal, RawType: wideDecimal, Max: new(float64(1000))}, "1000.0000000000000001") == nil {
		t.Error("Decimal accepted fraction over cap")
	}
}

func TestDecimalCanonicalForm(t *testing.T) {
	dec := Field{Name: "amount", Type: Decimal}
	for _, s := range []string{"1_000", "0x1p4", "0X1.8p3"} {
		if validateField(dec, s) == nil {
			t.Errorf("Decimal accepted %q", s)
		}
	}
	for _, s := range []string{"1000", "12.50", "-3.14", "0.5"} {
		if err := validateField(dec, s); err != nil {
			t.Errorf("Decimal rejected %q: %v", s, err)
		}
	}
}

func TestPatternRejectsAtStringAndText(t *testing.T) {
	for _, typ := range []FieldType{String, Text} {
		assertInvalid(t, Field{Name: "code", Type: typ, Pattern: `^[a-z]{3}$`}, "ABCD", "abcd", "abc\nevil", "abc ", "\nabc")
	}
}

func TestPatternAnchorsRejectNewlineSmuggling(t *testing.T) {
	assertInvalid(t, Field{Name: "slug", Type: String, Pattern: `^[a-z-]+$`}, "ok\n", "ok\nsecond-line", "\nok")
	assertValid(t, Field{Name: "body", Type: Text, Pattern: `error`}, "an error occurred")
}

func TestPatternEnforcedOnPartialUpdate(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "slug", Type: String, Pattern: `^[a-z-]+$`, Required: true}, {Name: "title", Type: String}}}
	if ValidatePartial(s, map[string]any{"slug": "EVIL\nslug"}).Valid {
		t.Error("ValidatePartial accepted pattern violation")
	}
	if ValidateAll(s, map[string]any{"slug": "EVIL\nslug", "title": "t"}).Valid {
		t.Error("ValidateAll accepted pattern violation")
	}
	if !ValidatePartial(s, map[string]any{"title": "t"}).Valid {
		t.Error("ValidatePartial rejected absent field")
	}
}

func TestIntUintWrapBypassesMaxBound(t *testing.T) {
	capped := Field{Name: "qty", Type: Int, Max: new(float64(1000))}
	assertInvalid(t, capped, uint(math.MaxUint), uint(math.MaxUint-999), uint(math.MaxInt)+1, uint64(math.MaxUint64))
	assertValid(t, capped, uint(42))
}

func TestTextRefusesUnstorableBytes(t *testing.T) {
	for _, kind := range []FieldType{String, Text} {
		field := Field{Name: "value", Type: kind}
		sc := Schema{Fields: []Field{field}}
		for _, value := range []string{"a\x00b", "\x00", "bad\xff", "short\xe2\x82"} {
			for _, res := range []ValidationResult{ValidateAll(sc, map[string]any{"value": value}), ValidatePartial(sc, map[string]any{"value": value})} {
				if res.Valid || len(res.Errors["value"]) != 1 || res.Errors["value"][0].Code() != "invalid_text" {
					t.Errorf("type %v value %q = %+v", kind, value, res)
				}
			}
		}
		assertValid(t, field, "", "valid café 日本語", "line\n\ttwo", "replacement \ufffd")
	}
}

func TestJSONRefusesUnstorableStrings(t *testing.T) {
	field := Field{Name: "value", Type: JSON}
	for _, value := range []any{
		`{"nested":["a\u0000b"]}`, `{"a\u0000b":1}`, `"\u0000"`, "{\"value\":\"\xff\"}",
		map[string]any{"nested": []any{map[string]any{"value": "a\x00b"}}}, map[string]any{"key\x00": true},
		[]byte(`{"nested":["a\u0000b"]}`), []byte(`{"a\u0000b":1}`), []byte("{\"value\":\"bad\xff\"}"),
		json.RawMessage(`{"nested":["a\u0000b"]}`), json.RawMessage("{\"value\":\"bad\xff\"}"),
	} {
		if err := Validate(field, value); err == nil || AsViolation(err).Code() != "invalid_text" {
			t.Errorf("JSON accepted %q: %v", value, err)
		}
	}
	assertValid(t, field, `{"literal":"\\u0000","value":"café"}`, `{"number":1e9999}`, map[string]any{"value": "日本語"}, []byte(`{"value":"café"}`), json.RawMessage(`[1,"x"]`))
}

func TestReferenceRefusesUnstorableBytes(t *testing.T) {
	for _, kind := range []FieldType{Relation, Image, File} {
		field := Field{Name: "value", Type: kind}
		for _, value := range []string{"a\x00b", "\x00", "bad\xff"} {
			if err := Validate(field, value); err == nil || AsViolation(err).Code() != "invalid_text" {
				t.Errorf("type %v accepted %q: %v", kind, value, err)
			}
		}
		assertValid(t, field, "uploads/café.png")
	}
}

func TestFieldEncodesAsJSON(t *testing.T) {
	mask := func(context.Context, any) any { return "****" }
	for _, v := range []any{
		Field{Name: "title", Type: String, Required: true},
		[]Field{{Name: "rank", Type: Int}},
		Schema{Fields: []Field{{Name: "rank", Type: Int}}},
		Field{Name: "card", Type: String, Mask: mask},
	} {
		b, err := json.Marshal(v)
		if err != nil || len(b) == 0 || strings.Contains(string(b), "Mask") {
			t.Errorf("json.Marshal(%T) = %q, %v", v, b, err)
		}
	}
}

func TestFieldMembersWithNoJSONFormAreTagged(t *testing.T) {
	ft := reflect.TypeFor[Field]()
	for i := range ft.NumField() {
		f := ft.Field(i)
		switch f.Type.Kind() {
		case reflect.Func, reflect.Chan, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer:
			if f.Tag.Get("json") != "-" {
				t.Errorf("Field.%s (%s) lacks json:\"-\"", f.Name, f.Type.Kind())
			}
		}
	}
}

func TestFieldTypeLabel(t *testing.T) {
	plain := map[FieldType]string{
		String: "string", Text: "text", Int: "integer", Float: "float", Decimal: "decimal",
		Bool: "boolean", Enum: "enum", UUID: "uuid", Timestamp: "timestamp", Date: "date",
		JSON: "json", Relation: "relation", Image: "image", File: "file",
	}
	wireNotes := map[FieldType]string{Decimal: "decimal (string on the wire)", Image: "image (url)", File: "file (url)"}
	for _, wire := range []bool{false, true} {
		for ft, want := range plain {
			if w, ok := wireNotes[ft]; ok && wire {
				want = w
			}
			if got := FieldTypeLabel(ft, wire); got != want {
				t.Errorf("FieldTypeLabel(%v, %v) = %q, want %q", ft, wire, got, want)
			}
		}
		if got := FieldTypeLabel(FieldType(9999), wire); got != "string" {
			t.Errorf("unknown label = %q", got)
		}
	}
}

func TestLengthBoundClampsToInt32(t *testing.T) {
	for _, c := range []struct {
		v     float64
		round func(float64) float64
		want  int
		ok    bool
	}{
		{1e30, math.Floor, math.MaxInt32, true}, {math.Inf(1), math.Floor, math.MaxInt32, true},
		{-5, math.Ceil, 0, true}, {3.2, math.Ceil, 4, true}, {3.8, math.Floor, 3, true}, {math.NaN(), math.Floor, 0, false},
	} {
		if got, ok := LengthBound(c.v, c.round); got != c.want || ok != c.ok {
			t.Errorf("LengthBound(%v) = %d,%v want %d,%v", c.v, got, ok, c.want, c.ok)
		}
	}
}

func TestVarcharWidthFallsBackToText(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		max  *float64
		want int
		ok   bool
	}{
		{nil, 0, false}, {f(255), 255, true}, {f(255.9), 255, true}, {f(0.5), 0, false},
		{f(MaxVarcharWidth), MaxVarcharWidth, true}, {f(MaxVarcharWidth + 1), 0, false},
		{f(1e30), 0, false}, {f(math.NaN()), 0, false},
	} {
		if got, ok := VarcharWidth(c.max); got != c.want || ok != c.ok {
			t.Errorf("VarcharWidth(%v) = %d,%v want %d,%v", c.max, got, ok, c.want, c.ok)
		}
	}
}

func TestJSONSchemaHugeMaxLength(t *testing.T) {
	huge := 1e30
	for _, typ := range []FieldType{String, Text} {
		if prop := fieldToJSONSchema(Field{Name: "s", Type: typ, Min: &huge, Max: &huge}); prop["maxLength"] != math.MaxInt32 || prop["minLength"] != math.MaxInt32 {
			t.Errorf("%v = %v", typ, prop)
		}
	}
}

func TestTimestampArgConversions(t *testing.T) {
	at := time.Date(2026, 11, 19, 10, 30, 0, 5000, time.FixedZone("x", 2*3600))
	const want = "2026-11-19T08:30:00.000005Z"
	var nilTime *time.Time
	for _, tc := range []struct {
		name     string
		in, want any
	}{
		{"time", at, want}, {"pointer", &at, want}, {"rfc3339", "2026-11-19T10:30:00.000005+02:00", want},
		{"nil pointer", nilTime, nilTime}, {"unparseable", "2026-11-19 10:30", "2026-11-19 10:30"}, {"other", 42, 42},
	} {
		if got := TimestampArg(tc.in); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestViolationCodeAndEnglish(t *testing.T) {
	maxV := 3.0
	err := Validate(Field{Name: "t", Type: String, Max: &maxV}, "abcd")
	v, ok := errors.AsType[Violation](err)
	if !ok || v.Code() != "max_length" || err.Error() != "must be at most 3 characters" {
		t.Fatalf("got %T %q %q", err, v.Code(), err.Error())
	}
}

func TestViolationTranslates(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "validation.required", i18n.Message{Text: "est obligatoire"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
	vs := ValidateAll(Schema{Fields: []Field{{Name: "title", Type: String, Required: true}}}, map[string]any{}).Errors["title"]
	if len(vs) != 1 || vs[0].Text(ctx) != "est obligatoire" || vs[0].Code() != "required" {
		t.Fatalf("violations = %#v", vs)
	}
}

func TestPatternMessageQuotesPattern(t *testing.T) {
	if err := Validate(Field{Name: "s", Type: String, Pattern: "^a$"}, "b"); err == nil || err.Error() != `must match pattern "^a$"` {
		t.Fatalf("err = %v", err)
	}
}

func TestAsViolationWrapsPlainError(t *testing.T) {
	if v := AsViolation(errors.New("boom")); v.Code() != "invalid" || v.Error() != "is invalid: boom" {
		t.Fatalf("got %q %q", v.Code(), v.Error())
	}
}

func assertValid(t *testing.T, f Field, vals ...any) {
	t.Helper()
	for _, v := range vals {
		if err := Validate(f, v); err != nil {
			t.Fatalf("Validate(%s, %#v) = %v, want nil", f.Name, v, err)
		}
	}
}

func assertInvalid(t *testing.T, f Field, vals ...any) {
	t.Helper()
	for _, v := range vals {
		if err := Validate(f, v); err == nil {
			t.Fatalf("Validate(%s, %#v) = nil, want error", f.Name, v)
		}
	}
}

func assertWithinBounds(t *testing.T, f Field, below, above, ok any) {
	t.Helper()
	assertInvalid(t, f, below, above)
	assertValid(t, f, ok)
}

func TestValidateString_Valid(t *testing.T) {
	assertValid(t, Field{Name: "name", Type: String, Required: true}, "hello")
}

func TestValidateString_EmptyRequired(t *testing.T) {
	assertInvalid(t, Field{Name: "name", Type: String, Required: true}, "")
}

func TestValidateString_NilRequired(t *testing.T) {
	assertInvalid(t, Field{Name: "name", Type: String, Required: true}, nil)
}

func TestValidateString_NilOptional(t *testing.T) {
	assertValid(t, Field{Name: "name", Type: String}, nil)
}

func TestValidateString_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "name", Type: String}, 42)
}

func TestValidateString_MinLength(t *testing.T) {
	f := Field{Name: "name", Type: String, Min: new(float64(3))}
	assertInvalid(t, f, "ab")
	assertValid(t, f, "abc")
}

func TestValidateString_MaxLength(t *testing.T) {
	f := Field{Name: "name", Type: String, Max: new(float64(5))}
	assertInvalid(t, f, "abcdef")
	assertValid(t, f, "abcde")
}

func TestValidateString_Pattern(t *testing.T) {
	f := Field{Name: "code", Type: String, Pattern: `^[A-Z]{3}$`}
	assertInvalid(t, f, "abc")
	assertValid(t, f, "ABC")
	assertValid(t, Field{Name: "code", Type: String, Pattern: "^a$", Min: new(float64(1)), Max: new(float64(1))}, "a")
	assertInvalid(t, Field{Name: "code", Type: String, Pattern: "("}, "x")
}

func TestValidateText_Valid(t *testing.T) {
	assertValid(t, Field{Name: "body", Type: Text, Required: true}, "long text here")
}

func TestValidateText_MinMax(t *testing.T) {
	f := Field{Name: "body", Type: Text, Min: new(float64(10)), Max: new(float64(100))}
	assertInvalid(t, f, "short")
	assertValid(t, f, "this is a longer text that passes")
}

func TestValidateInt_Valid(t *testing.T) {
	assertValid(t, Field{Name: "age", Type: Int}, 42)
}

func TestValidateInt_FromFloat(t *testing.T) {
	f := Field{Name: "age", Type: Int}
	assertValid(t, f, float64(42))
	assertInvalid(t, f, 42.5)
}

func TestValidateInt_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "age", Type: Int}, "hello")
}

func TestValidateInt_MinMax(t *testing.T) {
	assertWithinBounds(t, Field{Name: "age", Type: Int, Min: new(float64(0)), Max: new(float64(150))}, -1, 151, 25)
}

func TestValidateFloat_Valid(t *testing.T) {
	assertValid(t, Field{Name: "price", Type: Float}, 3.14, 42)
}

func TestValidateFloat_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "price", Type: Float}, true, "x")
}

func TestValidateFloat_MinMax(t *testing.T) {
	assertWithinBounds(t, Field{Name: "price", Type: Float, Min: new(float64(0)), Max: new(float64(100))}, -0.1, 100.1, 50.0)
	assertInvalid(t, Field{Type: Float, Min: new(float64(1))}, 0.5)
	assertInvalid(t, Field{Type: Float, Max: new(float64(1))}, 1.5)
}

func TestValidateFloat_NonFinite(t *testing.T) {
	assertInvalid(t, Field{Name: "price", Type: Float}, math.Inf(1), math.Inf(-1), math.NaN())
}

func TestValidateDecimal_Valid(t *testing.T) {
	assertValid(t, Field{Name: "amount", Type: Decimal}, "99.99")
}

func TestValidateDecimal_InvalidString(t *testing.T) {
	assertInvalid(t, Field{Name: "amount", Type: Decimal}, "notanumber", "1_000", "1e999")
}

func TestValidateDecimal_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "amount", Type: Decimal}, 42)
}

func TestValidateDecimal_MinMax(t *testing.T) {
	assertWithinBounds(t, Field{Name: "amount", Type: Decimal, Min: new(float64(0)), Max: new(float64(1000))}, "-1.00", "1001.00", "500.00")
}

func TestValidateDecimal_RequiredEmpty(t *testing.T) {
	assertInvalid(t, Field{Name: "amount", Type: Decimal, Required: true}, "")
}

func TestValidateDecimal_OptionalEmpty(t *testing.T) {
	assertValid(t, Field{Name: "amount", Type: Decimal}, "")
}

func TestValidateDecimal_NonFiniteLiterals(t *testing.T) {
	assertInvalid(t, Field{Name: "amount", Type: Decimal, Max: new(float64(1))}, "NaN", "nan", "Inf", "inf", "Infinity", "+Inf", "0x1p4")
}

func TestValidateDecimal_NaNBoundsFailClosed(t *testing.T) {
	assertInvalid(t, Field{Name: "amount", Type: Decimal, Min: new(math.NaN())}, "5")
	assertInvalid(t, Field{Name: "amount", Type: Decimal, Max: new(math.NaN())}, "5")
}

func TestValidateBool_Valid(t *testing.T) {
	assertValid(t, Field{Name: "active", Type: Bool}, true, false, 1, 0, "true", "false", "FALSE", "1", "0", 0.0, 1.0)
}

func TestValidateBool_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "active", Type: Bool}, 2, 2.0, "yes", "maybe", "no", 1.5, []byte("x"))
}

func TestValidateEnum_Valid(t *testing.T) {
	assertValid(t, Field{Name: "status", Type: Enum, Values: []string{"pending", "active", "closed"}}, "active")
}

func TestValidateEnum_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "status", Type: Enum, Values: []string{"pending", "active"}}, "unknown")
}

func TestValidateEnum_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "status", Type: Enum, Values: []string{"pending"}}, 42)
}

func TestValidateUUID_Valid(t *testing.T) {
	assertValid(t, Field{Name: "id", Type: UUID}, "550e8400-e29b-41d4-a716-446655440000", "6BA7B810-9DAD-11D1-80B4-00C04FD430C8")
}

func TestValidateUUID_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "id", Type: UUID}, "not-a-uuid", "550e8400-e29b-41d4-a716", "", 12345)
}

func TestValidateTimestamp_Valid(t *testing.T) {
	assertValid(t, Field{Name: "created", Type: Timestamp}, "2024-01-15T10:30:00Z", "2024-01-15T10:30:00+02:00")
}

func TestValidateTimestamp_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "created", Type: Timestamp}, "2024-01-15", "not-a-timestamp", 12345)
}

func TestValidateTimestampUTCUpperBound(t *testing.T) {
	f := Field{Name: "created", Type: Timestamp}
	assertValid(t, f, "9999-12-31T22:59:59.999999-01:00")
	const overflow = "9999-12-31T23:00:00-01:00"
	if err := Validate(f, overflow); err == nil {
		t.Fatalf("accepted %q (binds as %q)", overflow, TimestampArg(overflow))
	}
}

func TestValidateDate_Valid(t *testing.T) {
	assertValid(t, Field{Name: "birthday", Type: Date}, "2024-01-15")
}

func TestValidateDate_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "birthday", Type: Date}, "2024-13-01", "not-a-date", "2024/01/15", 12345)
}

func TestValidateJSON_Valid(t *testing.T) {
	assertValid(t, Field{Name: "meta", Type: JSON}, `{"key": "value"}`, `[1,2,3]`, `"hello"`, "42", map[string]any{"a": 1}, []any{1, 2}, 42)
}

func TestValidateJSON_Invalid(t *testing.T) {
	assertInvalid(t, Field{Name: "meta", Type: JSON}, `{invalid`, make(chan int))
}

func TestValidateRelation_Valid(t *testing.T) {
	assertValid(t, Field{Name: "author", Type: Relation, To: "users"}, "user_123")
}

func TestValidateRelation_Empty(t *testing.T) {
	assertInvalid(t, Field{Name: "author", Type: Relation, To: "users"}, "")
}

func TestValidateRelation_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "author", Type: Relation}, 42)
}

func TestValidateImage_Valid(t *testing.T) {
	assertValid(t, Field{Name: "photo", Type: Image}, "/uploads/photo.jpg", "https://example.com/img.png")
}

func TestValidateImage_Empty(t *testing.T) {
	assertInvalid(t, Field{Name: "photo", Type: Image}, "")
}

func TestValidateImage_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "photo", Type: Image}, 42)
}

func TestValidateFile_Valid(t *testing.T) {
	assertValid(t, Field{Name: "doc", Type: File}, "/files/report.pdf")
}

func TestValidateFile_Empty(t *testing.T) {
	assertInvalid(t, Field{Name: "doc", Type: File}, "")
}

func TestValidateFile_WrongType(t *testing.T) {
	assertInvalid(t, Field{Name: "doc", Type: File}, 42)
}

func TestValidateAll_Valid(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int}}}
	if r := ValidateAll(s, map[string]any{"name": "Alice", "age": 30}); !r.Valid {
		t.Fatalf("unexpected errors: %v", r.Errors)
	}
}

func TestValidateAll_MissingRequired(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int}}}
	if r := ValidateAll(s, map[string]any{"age": 30}); r.Valid || len(r.Errors["name"]) == 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestValidateAll_MultipleErrors(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int, Min: new(float64(0))}}}
	if r := ValidateAll(s, map[string]any{"age": -1}); r.Valid || len(r.Errors["name"]) == 0 || len(r.Errors["age"]) == 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestValidateAll_UnknownFieldsIgnored(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String}}}
	if r := ValidateAll(s, map[string]any{"name": "Alice", "extra": "ignored"}); !r.Valid {
		t.Fatalf("unexpected errors: %v", r.Errors)
	}
}

func TestValidateAll_DefaultSkipsRequired(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "role", Type: String, Required: true, Default: "user"}}}
	if r := ValidateAll(s, map[string]any{}); !r.Valid {
		t.Fatalf("unexpected errors: %v", r.Errors)
	}
}

func TestSchema_FieldByName(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String}, {Name: "age", Type: Int}}}
	if f, ok := s.FieldByName("age"); !ok || f.Type != Int {
		t.Fatalf("FieldByName(age) = %+v, %v", f, ok)
	}
	if _, ok := s.FieldByName("missing"); ok {
		t.Fatal("found missing field")
	}
}

func TestSchema_Names(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String}, {Name: "age", Type: Int}}}
	if names := s.Names(); len(names) != 2 || names[0] != "name" || names[1] != "age" {
		t.Fatalf("Names = %v", names)
	}
}

func TestSchema_RequiredFields(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int}, {Name: "email", Type: String, Required: true}}}
	if req := s.RequiredFields(); len(req) != 2 {
		t.Fatalf("RequiredFields = %d", len(req))
	}
}

func TestJSONSchema_Basic(t *testing.T) {
	sc := JSONSchema([]Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int}, {Name: "active", Type: Bool}})
	props := sc["properties"].(map[string]any)
	req := sc["required"].([]string)
	if sc["$schema"] != "http://json-schema.org/draft-07/schema#" || sc["type"] != "object" || len(props) != 3 || len(req) != 1 || req[0] != "name" {
		t.Fatalf("schema = %#v", sc)
	}
	if props["name"].(map[string]any)["type"] != "string" || props["age"].(map[string]any)["type"] != "integer" {
		t.Fatalf("props = %#v", props)
	}
}

func TestJSONSchema_WithConstraints(t *testing.T) {
	sc := JSONSchema([]Field{
		{Name: "username", Type: String, Min: new(float64(3)), Max: new(float64(20)), Pattern: `^[a-z]+$`},
		{Name: "score", Type: Float, Min: new(float64(0)), Max: new(float64(100))},
		{Name: "status", Type: Enum, Values: []string{"active", "inactive"}},
	})
	props := sc["properties"].(map[string]any)
	u := props["username"].(map[string]any)
	s := props["score"].(map[string]any)
	st := props["status"].(map[string]any)
	if u["minLength"] != 3 || u["maxLength"] != 20 || u["pattern"] != `^[a-z]+$` || s["minimum"] != 0.0 || s["maximum"] != 100.0 || len(st["enum"].([]string)) != 2 {
		t.Fatalf("props = %#v", props)
	}
}

func TestJSONSchema_AllTypes(t *testing.T) {
	fields := []Field{
		{Name: "s", Type: String}, {Name: "t", Type: Text}, {Name: "i", Type: Int},
		{Name: "f", Type: Float}, {Name: "d", Type: Decimal}, {Name: "b", Type: Bool},
		{Name: "e", Type: Enum, Values: []string{"a", "b"}}, {Name: "u", Type: UUID},
		{Name: "ts", Type: Timestamp}, {Name: "dt", Type: Date}, {Name: "j", Type: JSON},
		{Name: "r", Type: Relation, To: "users", Many: true}, {Name: "img", Type: Image}, {Name: "file", Type: File},
	}
	props := JSONSchema(fields)["properties"].(map[string]any)
	for _, f := range fields {
		if _, ok := props[f.Name]; !ok {
			t.Fatalf("missing %q", f.Name)
		}
	}
	r := props["r"].(map[string]any)
	if props["ts"].(map[string]any)["format"] != "date-time" || props["dt"].(map[string]any)["format"] != "date" || props["u"].(map[string]any)["format"] != "uuid" ||
		r["format"] != "relation" || r["x-relation"] != "users" || r["x-many"] != true || props["img"].(map[string]any)["format"] != "uri" {
		t.Fatalf("formats mismatch: %#v", props)
	}
}

func TestJSONSchema_MarshalsToJSON(t *testing.T) {
	b, err := json.Marshal(JSONSchema([]Field{{Name: "name", Type: String, Required: true}, {Name: "age", Type: Int}}))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(b, &parsed); err != nil || parsed["$schema"] != "http://json-schema.org/draft-07/schema#" {
		t.Fatalf("round-trip = %v %#v", err, parsed)
	}
}

func TestJSONSchema_Default(t *testing.T) {
	props := JSONSchema([]Field{{Name: "role", Type: String, Default: "user"}})["properties"].(map[string]any)
	if props["role"].(map[string]any)["default"] != "user" {
		t.Fatalf("default = %v", props["role"])
	}
}

func TestJSONSchema_NoRequired(t *testing.T) {
	if _, has := JSONSchema([]Field{{Name: "name", Type: String}})["required"]; has {
		t.Fatal("unexpected required key")
	}
}

func TestValidateYearZeroRefused(t *testing.T) {
	assertInvalid(t, Field{Name: "birthday", Type: Date}, "0000-01-01")
	assertInvalid(t, Field{Name: "created", Type: Timestamp}, "0000-06-01T00:00:00Z", "0001-01-01T00:30:00+01:00")
	assertValid(t, Field{Name: "created", Type: Timestamp}, "0001-01-01T00:00:00Z")
}

type stringerT struct{ s string }

func (s stringerT) String() string { return s.s }

func TestToInt64_AllKinds(t *testing.T) {
	for _, c := range []struct {
		in   any
		want int64
		ok   bool
	}{
		{int(1), 1, true}, {int8(2), 2, true}, {int16(3), 3, true}, {int32(4), 4, true}, {int64(5), 5, true},
		{uint(6), 6, true}, {uint8(7), 7, true}, {uint16(8), 8, true}, {uint32(9), 9, true}, {uint64(10), 10, true},
		{uint64(math.MaxUint64), 0, false}, {float64(11), 11, true}, {float64(1.5), 0, false}, {float64(1e30), 0, false},
		{float32(12), 12, true}, {float32(1.5), 0, false}, {"13", 13, true}, {"nope", 0, false}, {[]byte("x"), 0, false},
	} {
		if got, ok := toInt64(c.in); ok != c.ok || (ok && got != c.want) {
			t.Errorf("toInt64(%#v) = %d,%v want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestToFloat64_AllKinds(t *testing.T) {
	for _, in := range []any{float64(1), float32(1), int(1), int8(1), int16(1), int32(1), int64(1), uint(1), uint8(1), uint16(1), uint32(1), uint64(1)} {
		if v, ok := toFloat64(in); !ok || v != 1 {
			t.Errorf("toFloat64(%#v) = %v,%v", in, v, ok)
		}
	}
	if _, ok := toFloat64("x"); ok {
		t.Error("toFloat64(string) should fail")
	}
}

func TestToString_StringerAndDefault(t *testing.T) {
	if s, ok := toString("a"); !ok || s != "a" {
		t.Error("plain string")
	}
	if s, ok := toString(stringerT{"b"}); !ok || s != "b" {
		t.Error("stringer")
	}
	if _, ok := toString(123); ok {
		t.Error("int should not stringify")
	}
}

func TestIsInt64Representable(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want bool
	}{
		{math.NaN(), false}, {math.Inf(1), false}, {1.5, false}, {1e30, false}, {42, true}, {math.MinInt64, true},
	} {
		if got := isInt64Representable(c.in); got != c.want {
			t.Errorf("isInt64Representable(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestFloatBoundToInt64(t *testing.T) {
	for _, c := range []struct {
		in   float64
		min  bool
		want int64
	}{
		{math.NaN(), true, math.MaxInt64}, {math.NaN(), false, math.MinInt64},
		{1e30, true, math.MaxInt64}, {-1e30, false, math.MinInt64},
		{2.3, true, 3}, {2.7, false, 2},
	} {
		if got := floatBoundToInt64(c.in, c.min); got != c.want {
			t.Errorf("floatBoundToInt64(%v, %v) = %d, want %d", c.in, c.min, got, c.want)
		}
	}
}

func TestValidateField_NilAndUnsupported(t *testing.T) {
	assertInvalid(t, Field{Required: true}, nil)
	assertValid(t, Field{}, nil)
	assertInvalid(t, Field{Type: FieldType(999)}, "x")
}

func TestFieldSelectors(t *testing.T) {
	s := Schema{Fields: []Field{
		{Name: "id", AutoGenerate: AutoUUID, ReadOnly: true, Hidden: true},
		{Name: "title", Required: true},
		{Name: "secret", Hidden: true},
		{Name: "ro", ReadOnly: true},
	}}
	if len(s.RequiredFields()) != 1 || len(s.AutoGeneratedFields()) != 1 || len(s.WritableFields()) != 2 || len(s.VisibleFields()) != 2 || len(s.Names()) != 4 {
		t.Fatal("selector lengths mismatch")
	}
	if _, ok := s.FieldByName("title"); !ok {
		t.Error("missing title")
	}
	if _, ok := s.FieldByName("nope"); ok {
		t.Error("found nope")
	}
}

func TestValidateAllAndPartial(t *testing.T) {
	s := Schema{Fields: []Field{
		{Name: "id", AutoGenerate: AutoUUID},
		{Name: "title", Type: String, Required: true},
		{Name: "opt", Type: Int},
		{Name: "def", Type: String, Required: true, Default: "x"},
	}}
	r := ValidateAll(s, map[string]any{"opt": "bad"})
	if r.Valid || len(r.Errors["title"]) == 0 || len(r.Errors["opt"]) == 0 || len(r.Errors["def"]) != 0 {
		t.Fatalf("ValidateAll = %+v", r)
	}
	if !ValidateAll(s, map[string]any{"title": "t", "opt": 1, "def": "y"}).Valid {
		t.Error("ValidateAll valid failed")
	}
	rp := ValidatePartial(s, map[string]any{"opt": "bad"})
	if rp.Valid || len(rp.Errors["opt"]) == 0 || len(rp.Errors["title"]) != 0 {
		t.Fatalf("ValidatePartial = %+v", rp)
	}
	if !ValidatePartial(s, map[string]any{"opt": 3}).Valid {
		t.Error("ValidatePartial valid failed")
	}
}

func TestJSONSchema_EveryFieldType(t *testing.T) {
	fields := []Field{
		{Name: "s", Type: String, Required: true, Min: new(float64(1)), Max: new(float64(5)), Pattern: "^.*$"},
		{Name: "txt", Type: Text, Min: new(float64(1)), Max: new(float64(5)), Pattern: "^.*$"},
		{Name: "i", Type: Int, Min: new(float64(0)), Max: new(float64(9))},
		{Name: "f", Type: Float, Min: new(float64(0)), Max: new(float64(9))},
		{Name: "d", Type: Decimal, Min: new(float64(0)), Max: new(float64(9))},
		{Name: "b", Type: Bool}, {Name: "e", Type: Enum, Values: []string{"a"}}, {Name: "u", Type: UUID},
		{Name: "ts", Type: Timestamp}, {Name: "dt", Type: Date}, {Name: "j", Type: JSON},
		{Name: "r", Type: Relation, To: "other", Many: true}, {Name: "img", Type: Image}, {Name: "file", Type: File, Default: "x"},
	}
	js := JSONSchema(fields)
	props, ok := js["properties"].(map[string]any)
	req, reqOK := js["required"].([]string)
	if !ok || len(props) != len(fields) || !reqOK || len(req) != 1 || req[0] != "s" {
		t.Fatalf("js = %#v", js)
	}
	if r := props["r"].(map[string]any); r["x-relation"] != "other" || r["x-many"] != true {
		t.Errorf("relation = %v", r)
	}
	if props["file"].(map[string]any)["default"] != "x" {
		t.Error("default missing")
	}
	empty := JSONSchema(nil)
	if _, hasP := empty["properties"]; hasP {
		t.Error("empty has properties")
	}
	if _, hasR := empty["required"]; hasR {
		t.Error("empty has required")
	}
}

func TestValidatePartial_RejectsPresentButEmptyRequired(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}}}
	for label, body := range map[string]map[string]any{"empty string": {"name": ""}, "explicit nil": {"name": nil}} {
		t.Run(label, func(t *testing.T) {
			if ValidatePartial(s, body).Valid {
				t.Errorf("ValidatePartial(%v) accepted %s", body, label)
			}
		})
	}
}

func TestValidatePartial_AbsentRequiredIsOK(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true, Min: new(float64(1))}, {Name: "notes", Type: String}}}
	if vr := ValidatePartial(s, map[string]any{"notes": "just adding notes"}); !vr.Valid {
		t.Errorf("absent required failed: %v", vr.Errors)
	}
}

func TestValidatePartial_NonEmptyRequiredPasses(t *testing.T) {
	s := Schema{Fields: []Field{{Name: "name", Type: String, Required: true}}}
	if vr := ValidatePartial(s, map[string]any{"name": "Alice"}); !vr.Valid {
		t.Errorf("non-empty required failed: %v", vr.Errors)
	}
}

func TestJSONContainersMustBeSerializable(t *testing.T) {
	assertInvalid(t, Field{Type: JSON}, map[string]any{"x": math.NaN()}, []any{make(chan int)})
}

func TestIntegerImpossibleBounds(t *testing.T) {
	minV, maxV := math.Exp2(63), math.Inf(-1)
	assertInvalid(t, Field{Type: Int, Min: &minV}, int64(math.MinInt64), int64(math.MaxInt64))
	assertInvalid(t, Field{Type: Int, Max: &maxV}, int64(math.MinInt64), int64(math.MaxInt64))
}

func TestDecimalHumanReadableBounds(t *testing.T) {
	b := 0.1
	assertValid(t, Field{Type: Decimal, Min: &b, Max: &b}, "0.1")
}

func TestJSONNumberIntegersKeepPrecision(t *testing.T) {
	assertValid(t, Field{Type: Int}, json.Number("9007199254740993"))
}

func TestFractionalStringBoundsSchema(t *testing.T) {
	b := 1.5
	if p := fieldToJSONSchema(Field{Type: String, Min: &b}); p["minLength"] != 2 {
		t.Fatalf("minLength = %v, want 2", p["minLength"])
	}
}

func TestWireAliasJSONSchema(t *testing.T) {
	got := JSONSchema([]Field{{Name: "db_name", WireName: "name", Required: true}})
	if _, ok := got["properties"].(map[string]any)["name"]; !ok {
		t.Fatal(got)
	}
}

func TestEnumJSONSchemaOwnsValues(t *testing.T) {
	v := []string{"a"}
	p := fieldToJSONSchema(Field{Type: Enum, Values: v})
	p["enum"].([]string)[0] = "b"
	if v[0] != "a" {
		t.Fatal("schema mutated source")
	}
}

const wideBoundColumn = "NUMERIC(60,20)"

func TestDecimalShortIntegralBoundAsWritten(t *testing.T) {
	b := 1e30
	assertValid(t, Field{Type: Decimal, RawType: wideBoundColumn, Min: &b, Max: &b}, "1e30")
	assertInvalid(t, Field{Type: Decimal, RawType: wideBoundColumn, Max: &b}, "1000000000000000000000000000001")
	wide := 1.23456789012345e20
	assertValid(t, Field{Type: Decimal, RawType: wideBoundColumn, Min: &wide, Max: &wide}, "123456789012345000000")
	sum := 0.1
	sum += 0.2
	assertValid(t, Field{Type: Decimal, RawType: wideBoundColumn, Min: &sum, Max: &sum}, "0.30000000000000004")
}

func TestDecimalIntegralBoundPreservesExactInteger(t *testing.T) {
	b := math.Exp2(60)
	assertInvalid(t, Field{Type: Decimal, RawType: wideBoundColumn, Max: &b}, "1152921504606846977")
	assertValid(t, Field{Type: Decimal, RawType: wideBoundColumn, Min: &b, Max: &b}, "1152921504606846976")
}

func TestSweepSchemaIntMinComparesInIntegerSpace(t *testing.T) {
	minV := math.Exp2(60)
	f := Field{Name: "n", Type: Int, Min: &minV}
	assertInvalid(t, f, int64(1<<60)-1)
	assertValid(t, f, int64(1<<60))
}

func TestSweepSchemaBoolAcceptsInt64ZeroOne(t *testing.T) {
	f := Field{Name: "b", Type: Bool}
	assertValid(t, f, int64(0), int64(1))
	assertInvalid(t, f, int64(2))
}

func TestSweepSchemaLengthBoundClampsPastInt32(t *testing.T) {
	if n, ok := LengthBound(3e9, math.Floor); n != math.MaxInt32 || !ok {
		t.Fatalf("LengthBound = %d, %v", n, ok)
	}
}

func TestSweepSchemaJSONFieldHasNoTypeConstraint(t *testing.T) {
	if prop := fieldToJSONSchema(Field{Name: "j", Type: JSON}); prop["type"] != nil {
		t.Fatalf("JSON schema has type: %v", prop)
	}
}

func TestSweepSchemaUUIDPatternMatchesValidator(t *testing.T) {
	if prop := fieldToJSONSchema(Field{Name: "id", Type: UUID}); prop["pattern"] != uuidPattern {
		t.Fatalf("UUID pattern %v != %v", prop["pattern"], uuidPattern)
	}
	re := regexp.MustCompile(uuidPattern)
	samples := []string{
		"550e8400-e29b-41d4-a716-446655440000",
		"550E8400-E29B-41D4-A716-446655440000",
		"550e8400-e29b-41d4-a716-44665544000",
		"550e8400-e29b-41d4-a716-4466554400000",
		"550e8400xe29b-41d4-a716-446655440000",
		"550e8400-e29b-41d4-a716-44665544000g",
		"",
	}
	for _, s := range samples {
		if got, want := isValidUUID(s), re.MatchString(s); got != want {
			t.Errorf("isValidUUID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestSweepSchemaRequiredEmptyAnswersRequired(t *testing.T) {
	for _, ft := range []struct {
		name string
		typ  FieldType
	}{
		{"string", String}, {"text", Text}, {"int", Int}, {"float", Float}, {"decimal", Decimal},
		{"bool", Bool}, {"enum", Enum}, {"uuid", UUID}, {"timestamp", Timestamp}, {"date", Date},
		{"json", JSON}, {"relation", Relation}, {"image", Image}, {"file", File},
	} {
		f := Field{Name: "f", Type: ft.typ, Required: true}
		if ft.typ == Enum {
			f.Values = []string{"a", "b"}
		}
		if err := Validate(f, ""); err == nil || AsViolation(err).Reason.Code() != ReasonRequired.Code() {
			t.Errorf("%s: required empty = %v", ft.name, err)
		}
	}
}

func TestSweepSchemaRequiredEmptyStringerAnswersRequired(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  FieldType
	}{{"string", String}, {"text", Text}, {"decimal", Decimal}} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(Field{Name: "f", Type: tc.typ, Required: true}, json.Number("")); err == nil || AsViolation(err).Code() != "required" {
				t.Errorf("got %v, want required", err)
			}
		})
	}
}

func TestSweepSchemaRequiredEmptyUnsupportedType(t *testing.T) {
	const unsupported = FieldType(999)
	err := Validate(Field{Name: "f", Type: unsupported, Required: true}, "")
	if err == nil {
		t.Fatal("unsupported type accepted")
	}
	if v := AsViolation(err); v.Code() != "unsupported_type" || v.Params["type"] != int(unsupported) {
		t.Errorf("got %q %v", v.Code(), v.Params)
	}
}

func BenchmarkValidateStringPattern(b *testing.B) {
	f := Field{Name: "slug", Type: String, Required: true, Pattern: `^[a-z0-9]+(?:-[a-z0-9]+)*$`}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := Validate(f, "wave-1-performance-optimization"); err != nil {
			b.Fatal(err)
		}
	}
}
