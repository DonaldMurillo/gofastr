package webhook

import (
	"slices"
	"testing"
	"time"
)

// New with no options keeps the retry schedule webhooks.md quotes.
func TestNewDefaultsToTheDocumentedRetrySchedule(t *testing.T) {
	m := New(NewMemoryStore(), Options{})
	if m.opts.MaxAttempts != 6 {
		t.Errorf("MaxAttempts = %d, want 6", m.opts.MaxAttempts)
	}
	want := []time.Duration{30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour}
	if !slices.Equal(m.opts.Backoff, want) {
		t.Errorf("Backoff = %v, want %v", m.opts.Backoff, want)
	}
}
