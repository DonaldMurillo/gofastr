package asciicase

import "testing"

func TestEqualFoldFoldsASCIIOnly(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Content-Type", "content-type", true},
		{"ID", "id", true},
		{"k", "K", false},
		{"ab", "abc", false},
		{"a", "b", false},
	} {
		if got := EqualFold(c.a, c.b); got != c.want {
			t.Errorf("EqualFold(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
		if got := EqualFold([]byte(c.a), []byte(c.b)); got != c.want {
			t.Errorf("EqualFold([]byte %q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
