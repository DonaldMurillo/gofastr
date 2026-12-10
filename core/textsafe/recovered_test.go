package textsafe

import (
	"strings"
	"testing"
)

func TestRecoveredStripsControlBytes(t *testing.T) {
	got := Recovered("bad \x1b]0;pwned\x07 ‮  end")
	for _, r := range got {
		if IsUnsafe(r) {
			t.Fatalf("Recovered left %U in %q", r, got)
		}
	}
	if !strings.HasPrefix(got, "bad ") || !strings.HasSuffix(got, " end") {
		t.Fatalf("Recovered mangled the visible text: %q", got)
	}
}

func TestRecoveredTruncates(t *testing.T) {
	got := Recovered(strings.Repeat("é", maxRecoveredLen))
	if len(got) > maxRecoveredLen {
		t.Fatalf("Recovered did not truncate: %d bytes", len(got))
	}
	if !strings.HasSuffix(got, truncateMarker) {
		t.Fatalf("Recovered lost the truncation marker: %q", got[len(got)-20:])
	}
	if !strings.HasPrefix(got, "éé") {
		t.Fatalf("Recovered cut inside a rune: %q", got[:8])
	}
}

func TestRecoveredRendersErrors(t *testing.T) {
	if got := Recovered(errString("boom")); got != "boom" {
		t.Fatalf("Recovered(error) = %q, want boom", got)
	}
}

func TestRecoveredHandlesCyclicAndDeepValues(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	if got := Recovered(m); got != "<map[string]interface {}>" {
		t.Fatalf("Recovered(cyclic map) = %q, want type fallback", got)
	}
	s := make([]any, 1)
	s[0] = s
	if got := Recovered(s); got != "<[]interface {}>" {
		t.Fatalf("Recovered(cyclic slice) = %q, want type fallback", got)
	}
	type node struct{ next *node }
	n := &node{}
	n.next = n
	if got := Recovered(n); got != "<*textsafe.node>" {
		t.Fatalf("Recovered(cyclic ptr) = %q, want type fallback", got)
	}
	// Non-cyclic map/struct still formats normally.
	if got := Recovered(map[string]int{"a": 1}); got != "map[a:1]" {
		t.Fatalf("Recovered(plain map) = %q, want map[a:1]", got)
	}
	if got := Recovered([1]int{7}); got != "[7]" {
		t.Fatalf("Recovered(array) = %q, want [7]", got)
	}
	if got := Recovered(nil); got != "<nil>" {
		t.Fatalf("Recovered(nil) = %q, want <nil>", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
