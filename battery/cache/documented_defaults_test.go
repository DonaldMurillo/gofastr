package cache

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The number is cache.md's, written out.
func TestDefaultMiddlewareCaches8MiB(t *testing.T) {
	const most = 8 << 20
	for size, want := range map[int]int{most: 1, most + 1: 2} {
		c := NewMemoryCache()
		runs := 0
		h := CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			runs++
			_, _ = w.Write(make([]byte, size))
		}))
		for range 2 {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
			if w.Body.Len() != size {
				t.Errorf("a %d-byte response came back with %d bytes", size, w.Body.Len())
			}
		}
		if runs != want {
			t.Errorf("two requests for %d bytes ran the handler %d times, want %d", size, runs, want)
		}
		c.Close()
	}
}
