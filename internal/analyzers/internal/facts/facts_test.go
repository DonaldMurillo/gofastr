package facts_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
)

func TestFixpoint(t *testing.T) {
	n := 0
	facts.Fixpoint(0, func() bool {
		n++
		return n < 3
	})
	if n != 3 {
		t.Fatalf("unbounded rounds=%d want 3", n)
	}
	capped := 0
	facts.Fixpoint(2, func() bool {
		capped++
		return true
	})
	if capped != 2 {
		t.Fatalf("capped rounds=%d want 2", capped)
	}
}
