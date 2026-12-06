package textcut

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEllipsisCutsOnARuneBoundary(t *testing.T) {
	got := Ellipsis(strings.Repeat("é", 200), 121) // 400 bytes, 2-byte runes
	if !utf8.ValidString(got) {
		t.Fatalf("Ellipsis cut mid-rune: %q", got)
	}
	if want := strings.Repeat("é", 60) + "…"; got != want {
		t.Fatalf("Ellipsis = %q, want %q", got, want)
	}
}

func TestEllipsisKeepsStringsAtOrUnderMax(t *testing.T) {
	for name, s := range map[string]string{
		"short":          "SELECT 1",
		"exactly at max": strings.Repeat("a", 10),
	} {
		if got := Ellipsis(s, 10); got != s {
			t.Errorf("%s: Ellipsis changed it: %q", name, got)
		}
	}
}

func TestPrefixCutsOnARuneBoundaryWithoutMarker(t *testing.T) {
	for _, tc := range []struct {
		max  int
		want string
	}{
		{0, ""},
		{2, "é"},
		{3, "é"},
		{5, "é本"},
		{6, "é本a"},
	} {
		if got := Prefix("é本a", tc.max); got != tc.want {
			t.Errorf("Prefix with a %d-byte budget = %q, want %q", tc.max, got, tc.want)
		}
	}
}
