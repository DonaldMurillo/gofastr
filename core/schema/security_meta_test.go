package schema

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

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
	assertInvalid(t, capped, uint(math.MaxUint64), uint(math.MaxUint64-999), uint(1<<63), uint64(math.MaxUint64))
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
