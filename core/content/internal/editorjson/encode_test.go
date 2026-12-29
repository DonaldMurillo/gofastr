package editorjson

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
)

func TestEncodeKeepsTextAndRefusesNumbersJavaScriptWouldRound(t *testing.T) {
	got, err := Encode(map[string]any{"text": "a < b & c", "id": int64(1<<53 - 1), "attrs": []any{-1.5}})
	if want := `{"attrs":[-1.5],"id":9007199254740991,"text":"a < b & c"}`; err != nil || string(got) != want {
		t.Fatalf("Encode = %s, %v; want %s", got, err, want)
	}
	for name, state := range map[string]any{
		"an id at 2^53":            map[string]any{"id": int64(1 << 53)},
		"a nested negative number": map[string]any{"attrs": map[string]any{"n": []any{-float64(1 << 60)}}},
	} {
		if got, err := Encode(state); !errors.Is(err, content.ErrUnsupported) || got != nil {
			t.Errorf("%s: Encode = %s, %v; want ErrUnsupported", name, got, err)
		}
	}
	if _, err := Encode(make(chan int)); err == nil || errors.Is(err, content.ErrUnsupported) {
		t.Errorf("a value JSON cannot hold: err = %v, want the encoder's own error", err)
	}
}
