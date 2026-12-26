package framework

import (
	"runtime/debug"
	"sync"
	"testing"
)

func TestApplyDefaultProdGCPercent(t *testing.T) {
	restore := func(prev int) {
		debug.SetGCPercent(prev)
		prodGCTuneOnce = sync.Once{}
	}

	t.Run("sets default when unset", func(t *testing.T) {
		t.Setenv("GOGC", "")
		t.Setenv("GOMEMLIMIT", "")
		prev := debug.SetGCPercent(100)
		defer restore(prev)
		prodGCTuneOnce = sync.Once{}

		applyDefaultProdGCPercent()
		if got := debug.SetGCPercent(100); got != defaultProdGCPercent {
			t.Fatalf("GCPercent = %d, want %d", got, defaultProdGCPercent)
		}
	})

	t.Run("respects explicit GOGC env", func(t *testing.T) {
		t.Setenv("GOGC", "200")
		t.Setenv("GOMEMLIMIT", "")
		prev := debug.SetGCPercent(100)
		defer restore(prev)
		prodGCTuneOnce = sync.Once{}

		applyDefaultProdGCPercent()
		if got := debug.SetGCPercent(100); got != 100 {
			t.Fatalf("GCPercent = %d, want unchanged 100 when GOGC is set", got)
		}
	})

	t.Run("respects explicit GOMEMLIMIT env", func(t *testing.T) {
		t.Setenv("GOGC", "")
		t.Setenv("GOMEMLIMIT", "256MiB")
		prev := debug.SetGCPercent(100)
		defer restore(prev)
		prodGCTuneOnce = sync.Once{}

		applyDefaultProdGCPercent()
		if got := debug.SetGCPercent(100); got != 100 {
			t.Fatalf("GCPercent = %d, want unchanged 100 when GOMEMLIMIT is set", got)
		}
	})

	t.Run("respects caller-configured SetGCPercent", func(t *testing.T) {
		t.Setenv("GOGC", "")
		t.Setenv("GOMEMLIMIT", "")
		prev := debug.SetGCPercent(75)
		defer restore(prev)
		prodGCTuneOnce = sync.Once{}

		applyDefaultProdGCPercent()
		if got := debug.SetGCPercent(100); got != 75 {
			t.Fatalf("GCPercent = %d, want preserved caller value 75", got)
		}
	})
}
