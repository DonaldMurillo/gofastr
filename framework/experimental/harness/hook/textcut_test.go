package hook

import (
	"strings"
	"testing"
)

func TestTrimOutputRuneBoundary(t *testing.T) {
	const limit = 10
	prefix := strings.Repeat("a", limit-3) + "é"
	r := Result{Output: prefix + "本語tail"}
	if got, want := r.TrimOutput(limit), prefix+"…"; got != want {
		t.Errorf("trimmed hook output = %q, want %q", got, want)
	}
}
