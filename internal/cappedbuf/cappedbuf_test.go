package cappedbuf

import "testing"

func TestBufferTruncatesSilently(t *testing.T) {
	b := &Buffer{Limit: 4}
	for _, p := range []string{"ab", "cdef", "gh"} {
		if n, err := b.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("Write(%q) = %d, %v; want the full length and no error", p, n, err)
		}
	}
	if string(b.Bytes()) != "abcd" || b.Len() != 4 || !b.Truncated {
		t.Fatalf("buffer = %q truncated=%v, want \"abcd\" truncated", b.Bytes(), b.Truncated)
	}
	whole := &Buffer{Limit: 4}
	whole.Write([]byte("abcd"))
	if whole.Truncated {
		t.Fatal("a write that fits was marked truncated")
	}
}
