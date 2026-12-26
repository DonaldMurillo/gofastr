package schema

import (
	"encoding/json"
	"math"
	"testing"
)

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
	if prop := fieldToJSONSchema(Field{Name: "id", Type: UUID}); prop["pattern"] != uuidRe.String() {
		t.Fatalf("UUID pattern %v != %v", prop["pattern"], uuidRe.String())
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
