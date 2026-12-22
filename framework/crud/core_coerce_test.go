package crud

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func coerceHandler() *CrudHandler {
	return NewCrudHandler(entity.Define("things", entity.EntityConfig{
		Table: "things",
		Fields: []schema.Field{
			{Name: "count", Type: schema.Int},
			{Name: "done", Type: schema.Bool},
		},
	}.WithTimestamps(false)), nil)
}

// A write binds an Int column's decimal text as the int64 and a Bool
// column's accepted spelling as the boolean.
func TestCoerceBindsIntTextAndBoolSpelling(t *testing.T) {
	body := map[string]any{"count": "42", "done": "true"}
	if err := coerceHandler().coerceNumberColumnValues(body); err != nil {
		t.Fatal(err)
	}
	if body["count"] != int64(42) || body["done"] != true {
		t.Fatalf("coerced body %#v, want count int64(42) and done true", body)
	}
}

// An integral JSON number past ±2^53 that is not an integer literal (1e16)
// is refused on an Int column rather than stored as its float64 rounding.
func TestCoerceRefusesExponentIntPastExactRange(t *testing.T) {
	err := coerceHandler().coerceNumberColumnValues(map[string]any{"count": json.Number("1e16")})
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Fields()["count"]) == 0 || ve.Fields()["count"][0].Reason != reasonBeyondPrecision {
		t.Fatalf("count 1e16: %v, want the beyond-precision field error", err)
	}
}

// TestColumnValueLeavesWhatItCannotRead: a value a column has no reading
// for stays as sent, for validation to name; only a number the column
// cannot hold is refused here.
func TestColumnValueLeavesWhatItCannotRead(t *testing.T) {
	ch := coerceHandler()
	for _, tc := range []struct {
		typ     schema.FieldType
		raw     any
		want    any
		refused i18n.Phrase
	}{
		{schema.Bool, "maybe", "maybe", i18n.Phrase{}},
		{schema.Float, "abc", "abc", i18n.Phrase{}},
		{schema.Float, "1.5", 1.5, i18n.Phrase{}},
		{schema.Float, true, true, i18n.Phrase{}},
		{schema.Float, json.Number("2.5"), 2.5, i18n.Phrase{}},
		{schema.Float, json.Number("1e999"), json.Number("1e999"), schema.ReasonNotFinite},
		{schema.Timestamp, "soon", "soon", i18n.Phrase{}},
		{schema.Timestamp, json.Number("7"), 7.0, i18n.Phrase{}},
		{schema.JSON, json.Number("7"), json.Number("7"), i18n.Phrase{}},
		{schema.Int, "x", "x", i18n.Phrase{}},
		{schema.Int, 1.5, 1.5, i18n.Phrase{}},
		{schema.Int, float32(3), int64(3), i18n.Phrase{}},
		{schema.Int, 1e300, 1e300, reasonBeyondPrecision},
		{schema.Int, json.Number("1.5"), json.Number("1.5"), schema.ReasonNotInteger},
	} {
		got := ch.columnValue(schema.Field{Name: "v", Type: tc.typ}, tc.raw)
		if want := (coerced{value: tc.want, converted: true}); tc.want != tc.raw && got != want {
			t.Errorf("%v %#v: got %+v, want %+v", tc.typ, tc.raw, got, want)
		}
		if want := (coerced{refused: tc.refused}); tc.want == tc.raw && got != want {
			t.Errorf("%v %#v: got %+v, want it left as sent, refused %q", tc.typ, tc.raw, got, tc.refused.Code())
		}
	}
	for raw, want := range map[any]string{"": "", "12": "", "acme": schema.ReasonNotInteger.Code()} {
		if got := intRelationValue(raw); got.refused.Code() != want || got.converted {
			t.Errorf("relation %#v: got %+v, want it left as sent, refused %q", raw, got, want)
		}
	}
}

// The pass before the Before hooks refuses nothing: a value it cannot read
// stays as sent and every other column is still converted.
func TestCoerceBeforeHooksConvertsPastAnUnreadableValue(t *testing.T) {
	body := map[string]any{"count": json.Number("1.5"), "done": "true"}
	coerceHandler().coerceBeforeHooks(schema.Schema{}, body, false)
	if body["count"] != json.Number("1.5") || body["done"] != true {
		t.Fatalf("body after the lenient pass %#v, want count as sent and done true", body)
	}
}

// Stored text holding more than one JSON value is not a document: it reads
// back as the text, not as its first value.
func TestStoredTextWithTrailingValueReadsAsText(t *testing.T) {
	const stored = `{"a":1} {"b":2}`
	if got := decodeJSONColumn(stored); got != stored {
		t.Fatalf("decodeJSONColumn(%q) = %#v, want the text", stored, got)
	}
}

// TestCoerceWritesOnlyWhatItConverts: one body may serve several UpdateOne
// calls at once, so a map whose values already fit is not written to. The
// race detector names the write; without it the map access is fatal.
func TestCoerceWritesOnlyWhatItConverts(t *testing.T) {
	ch := NewCrudHandler(entity.Define("things", entity.EntityConfig{
		Table: "things",
		Fields: []schema.Field{
			{Name: "status", Type: schema.String}, {Name: "count", Type: schema.Int},
			{Name: "done", Type: schema.Bool}, {Name: "ratio", Type: schema.Float},
			{Name: "at", Type: schema.Timestamp}, {Name: "meta", Type: schema.JSON},
		},
	}.WithTimestamps(false)), nil)
	shared := map[string]any{
		"status": "paid", "count": int64(3), "done": true, "ratio": 1.5,
		"at": "2026-01-02T03:04:05Z", "meta": map[string]any{"a": []any{1}},
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 2000 {
				ch.coerceBeforeHooks(schema.Schema{}, shared, true)
				for range shared {
				}
			}
		})
	}
	wg.Wait()
}
