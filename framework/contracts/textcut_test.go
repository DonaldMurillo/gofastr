package contracts

import (
	"strings"
	"testing"
)

func TestFindingSnippetRuneBoundary(t *testing.T) {
	const limit = 110
	prefix := strings.Repeat("a", limit-4) + "é"
	if got, want := truncate(prefix+"本語tail", limit), prefix+"…"; got != want {
		t.Errorf("snippet = %q, want %q", got, want)
	}
	exact := prefix + "é"
	if got := truncate(exact, limit); got != exact {
		t.Errorf("110-byte snippet = %q, want it unchanged", got)
	}
}
