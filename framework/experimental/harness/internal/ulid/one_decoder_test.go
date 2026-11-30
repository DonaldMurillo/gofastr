package ulid

import (
	"strings"
	"testing"
)

func TestParseIsValidAndSplitPrefixedAgree(t *testing.T) {
	good := MustNew().String()
	cases := []string{
		good,
		strings.ToLower(good),
		"7ZZZZZZZZZZZZZZZZZZZZZZZZZ",
		"8" + strings.Repeat("0", Length-1),
		"Z" + strings.Repeat("0", Length-1),
		"I" + strings.Repeat("0", Length-1),
		"0" + strings.Repeat("0", Length-2) + "U",
		strings.Repeat("0", Length-1),
		strings.Repeat("0", Length+1),
		"",
	}
	for _, s := range cases {
		u, err := Parse(s)
		if IsValid(s) != (err == nil) {
			t.Errorf("IsValid(%q) = %v but Parse error = %v", s, IsValid(s), err)
		}
		_, su, serr := SplitPrefixed("p_" + s)
		if (serr == nil) != (err == nil) || su != u {
			t.Errorf("SplitPrefixed(p_%q) = %v, %v; Parse = %v, %v", s, su, serr, u, err)
		}
	}
}
