package cache_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/cache"
)

// RFC 9111 §5.1: without Age a browser counts max-age from the hit, and
// keeps a page up to twice as long as the handler allowed.
func TestCacheHitSendsAge(t *testing.T) {
	for _, tc := range []struct{ name, originAge, want string }{
		{"stored fresh", "", "50"},
		{"stored aged", "5", "55"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := cache.NewMemoryCache()
				defer c.Close()
				h := cache.CacheMiddleware(c, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Cache-Control", "public, max-age=60")
					if tc.originAge != "" {
						w.Header().Set("Age", tc.originAge)
					}
				}))
				get := func() http.Header {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/page", nil))
					return rec.Header()
				}
				if got := get().Get("Age"); got != tc.originAge {
					t.Errorf("Age on the MISS = %q, want %q", got, tc.originAge)
				}
				time.Sleep(50 * time.Second)
				hit := get()
				if hit.Get("X-Cache") != "HIT" || len(hit.Values("Age")) != 1 || hit.Get("Age") != tc.want {
					t.Errorf("X-Cache %q, Age %q; want a HIT with the one Age %q", hit.Get("X-Cache"), hit.Values("Age"), tc.want)
				}
			})
		})
	}
}
