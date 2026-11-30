package jsonexact

import (
	"encoding/json"
	"testing"
)

func TestUnmarshalSettlesATopLevelArray(t *testing.T) {
	var v any
	if err := Unmarshal([]byte(`[1, 9007199254740993]`), &v); err != nil {
		t.Fatal(err)
	}
	got, ok := v.([]any)
	if !ok || len(got) != 2 {
		t.Fatalf("decoded %#v", v)
	}
	if f, ok := got[0].(float64); !ok || f != 1 {
		t.Errorf("small number = %#v, want float64 1", got[0])
	}
	if n, ok := got[1].(json.Number); !ok || n != "9007199254740993" {
		t.Errorf("big number = %#v, want json.Number", got[1])
	}
}
