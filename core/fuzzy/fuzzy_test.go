package fuzzy

import (
	"strconv"
	"strings"
	"testing"
)

func TestLevenshtein(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"abc", "abc", 0},
		{"kitten", "sitting", 3},
		{"status", "statuss", 1}, // insertion
		{"status", "stauts", 2},  // transposition = 2 edits
		{"score", "scor", 1},     // deletion
		{"é", "", 2},             // bytewise: two UTF-8 bytes
		{"né", "ne", 2},
	}
	for _, c := range cases {
		if got := Levenshtein(c.a, c.b); got != c.want {
			t.Errorf("Levenshtein(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
		// Symmetric.
		if got := Levenshtein(c.b, c.a); got != c.want {
			t.Errorf("Levenshtein(%q,%q)=%d want %d (asymmetric)", c.b, c.a, got, c.want)
		}
	}
}

func TestLevenshteinRunes(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"é", "", 1},
		{"", "é", 1},
		{"né", "ne", 1},
		{"é", "élan", 3},
		{"\xff", "\uFFFD", 0},
	} {
		if got := LevenshteinRunes(c.a, c.b); got != c.want {
			t.Errorf("LevenshteinRunes(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// BenchmarkLevenshteinScaling measures cost on growing inputs. The RBAC admin grant POST (default /admin/rbac/_grant)
// can pass a Wildcard caller's submitted permission to CheckGrant, with a 1 MiB request body limit.
func BenchmarkLevenshteinScaling(b *testing.B) {
	for _, sz := range []int{256, 512, 1024, 2048, 4096} {
		xa := strings.Repeat("a", sz)
		xb := strings.Repeat("b", sz)
		b.Run(strconv.Itoa(sz), func(b *testing.B) {
			for range b.N {
				_ = Levenshtein(xa, xb)
			}
		})
	}
}
