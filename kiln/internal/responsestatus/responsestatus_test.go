package responsestatus

import (
	"encoding/json"
	"math"
	"testing"
)

func TestLiteralAcceptsOnlyExactIntegers(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want int
		ok   bool
	}{
		{201, 201, true},
		{int64(404), 404, true},
		{float64(204), 204, true},
		{float64(200.5), 0, false},
		{math.NaN(), 0, false},
		{float64(1 << 40), 0, false},
		{json.Number("418"), 418, true},
		{json.Number("2e2"), 200, true},
		{json.Number("200.0"), 200, true},
		{json.Number("200.5"), 0, false},
		{json.Number("0.0e5"), 0, true},
		{json.Number("-0"), 0, true},
		{json.Number("1e-400"), 0, false},
		{json.Number("200.0000000000000000001"), 0, false},
		{json.Number("1e400"), 0, false},
		{json.Number("0x10"), 0, false},
		{"200", 0, false},
		{nil, 0, false},
	} {
		got, err := Literal(tc.in)
		if got != tc.want || (err == nil) != tc.ok {
			t.Errorf("Literal(%#v) = %d, %v; want %d, ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
	if _, err := Literal("200"); err == nil || err.Error() != "expected int, got string" {
		t.Errorf("Literal(string) error = %v", err)
	}
}

func TestValidIsTheFinalStatusRange(t *testing.T) {
	for code, want := range map[int]bool{199: false, 200: true, 999: true, 1000: false, 0: false, 100: false} {
		if got := Valid(code); got != want {
			t.Errorf("Valid(%d) = %v, want %v", code, got, want)
		}
	}
}
