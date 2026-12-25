package live_test

import "testing"

// A quiet bump (q), which a stream whose check the join budget put off
// sends in place of a value patch, reads the value again through the
// sync and leaves the bump counter alone; a bare bump still counts.
func TestLiveQuietValueBumpRereadsWithoutCounting(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	n := f.syncCount()
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p2", "r": []string{}, "q": 1}}})
	f.mu.Unlock()
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	if f.syncCount() == n {
		t.Fatal("the quiet bump applied a value without a read")
	}
	if got := eval[int](t, c, `window.__gofastr.getSignal('bench.n') || 0`); got != 0 {
		t.Fatalf("the quiet bump moved the bump counter to %d, want 0", got)
	}
	f.bump("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.n') === 1`)
}
