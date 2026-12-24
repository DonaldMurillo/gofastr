package cache_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/cache"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
)

// invalidateServer serves /items/1 behind CacheMiddleware from body,
// which an unsafe request to any path rewrites.
func invalidateServer(t *testing.T, body *string) http.Handler {
	t.Helper()
	c := cache.NewMemoryCache()
	t.Cleanup(func() { c.Close() })
	return cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, *body)
			return
		}
		*body = "v2"
		w.WriteHeader(http.StatusNoContent)
	}))
}

func doCache(h http.Handler, method, target string) (string, string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec.Body.String(), rec.Header().Get("X-Cache")
}

// RFC 9111 §4.4: an unsafe request invalidates the stored GET of its
// target URI. After a DELETE the anonymous GET kept answering HIT with
// the old body until the TTL ran out.
func TestUnsafeRequestEvictsGET(t *testing.T) {
	for _, method := range []string{http.MethodDelete, http.MethodPut, http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			body := "v1"
			h := invalidateServer(t, &body)
			doCache(h, http.MethodGet, "/items/1?x=1")
			if got, xc := doCache(h, http.MethodGet, "/items/1?x=1"); got != "v1" || xc != "HIT" {
				t.Fatalf("second GET = %q %s, want a v1 HIT", got, xc)
			}
			doCache(h, method, "/items/1?x=1")
			if got, xc := doCache(h, http.MethodGet, "/items/1?x=1"); got != "v2" || xc != "MISS" {
				t.Errorf("GET after %s = %q %s, want a v2 MISS", method, got, xc)
			}
		})
	}
}

// A handler that commits its write and then panics has still changed the
// page. Behind a recovery middleware the client read a 500, and every
// anonymous GET kept answering HIT with the old body until the TTL ran out.
func TestUnsafeRequestEvictsWhenTheHandlerPanics(t *testing.T) {
	body := "v1"
	c := cache.NewMemoryCache()
	t.Cleanup(func() { c.Close() })
	h := middleware.Recovery()(cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body = "v2"
			panic("after the commit")
		}
		_, _ = w.Write([]byte(body))
	})))
	doCache(h, http.MethodGet, "/items/1")
	if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v1" || xc != "HIT" {
		t.Fatalf("second GET = %q %s, want a v1 HIT", got, xc)
	}
	doCache(h, http.MethodPost, "/items/1")
	if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v2" || xc != "MISS" {
		t.Errorf("GET after a POST that wrote and panicked = %q %s, want a v2 MISS", got, xc)
	}
}

// The router strips a locale prefix before the middleware runs, so each
// locale's page is its own entry. A DELETE through /es/items/1 changes
// the record on every locale's page, the default locale's included.
func TestUnsafeRequestEvictsEveryLocale(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es", "fr"}}
	body := "v1"
	h := invalidateServer(t, &body)
	do := func(method, tag string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/items/1", nil)
		h.ServeHTTP(rec, req.WithContext(i18n.WithPathLocale(req.Context(), set, tag)))
		return rec.Header().Get("X-Cache")
	}
	for _, tag := range []string{"en", "es", "fr"} {
		do(http.MethodGet, tag)
		if xc := do(http.MethodGet, tag); xc != "HIT" {
			t.Fatalf("%s GET = %s, want HIT", tag, xc)
		}
	}
	do(http.MethodDelete, "es")
	for _, tag := range []string{"en", "es", "fr"} {
		if xc := do(http.MethodGet, tag); xc != "MISS" {
			t.Errorf("%s GET after the es DELETE = %s, want MISS", tag, xc)
		}
	}
}

// Safe methods change nothing, so they leave the stored GET alone, and
// an unsafe request evicts only its own target.
func TestSafeRequestKeepsGET(t *testing.T) {
	body := "v1"
	h := invalidateServer(t, &body)
	doCache(h, http.MethodGet, "/items/1")
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodTrace} {
		doCache(h, method, "/items/1")
		body = "v1"
		if _, xc := doCache(h, http.MethodGet, "/items/1"); xc != "HIT" {
			t.Errorf("GET after %s = %s, want HIT", method, xc)
		}
	}
	doCache(h, http.MethodDelete, "/items/2")
	body = "v1"
	if _, xc := doCache(h, http.MethodGet, "/items/1"); xc != "HIT" {
		t.Errorf("a DELETE of /items/2 evicted /items/1")
	}
}

// slowPages answers GET with body. The first GET closes read once it has
// read body, and answers only when write is closed.
func slowPages(body *string, vary string, read, write chan struct{}) http.Handler {
	first := true
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := *body
		if first {
			first = false
			close(read)
			<-write
		}
		if vary != "" {
			w.Header().Set("Vary", vary)
		}
		io.WriteString(w, page)
	})
}

// A GET that read the page before a write and answers after it must not
// store what it read: the write already evicted the page.
func TestUnsafeRequestKeepsRunningGETOut(t *testing.T) {
	for _, vary := range []string{"", "Accept-Language"} {
		t.Run("Vary "+vary, func(t *testing.T) {
			c := cache.NewMemoryCache()
			t.Cleanup(func() { c.Close() })
			body := "v1"
			read, write := make(chan struct{}), make(chan struct{})
			pages := cache.CacheMiddleware(c, time.Minute)(slowPages(&body, vary, read, write))
			// A route group of its own, over the same cache.
			writes := cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { body = "v2" }))

			first := make(chan string)
			go func() {
				got, _ := doCache(pages, http.MethodGet, "/items/1")
				first <- got
			}()
			<-read
			doCache(writes, http.MethodPost, "/items/1")
			close(write)
			if got := <-first; got != "v1" {
				t.Fatalf("the running GET answered %q, want the v1 it read", got)
			}
			for _, want := range []string{"MISS", "HIT"} {
				if got, xc := doCache(pages, http.MethodGet, "/items/1"); got != "v2" || xc != want {
					t.Errorf("GET after the POST = %q %s, want a v2 %s", got, xc, want)
				}
			}
		})
	}
}

// writeBeforeSet runs write once, right before the first Set stores.
type writeBeforeSet struct {
	*cache.MemoryCache
	write func()
}

func (c *writeBeforeSet) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if write := c.write; write != nil {
		c.write = nil
		write()
	}
	return c.MemoryCache.Set(ctx, key, value, ttl)
}

// A write that lands while the page is being stored finds no page to evict,
// so the GET takes back what it stored.
func TestUnsafeRequestDuringTheStoreEvictsIt(t *testing.T) {
	for _, vary := range []string{"", "Accept-Language"} {
		t.Run("Vary "+vary, func(t *testing.T) {
			c := &writeBeforeSet{MemoryCache: cache.NewMemoryCache()}
			t.Cleanup(func() { c.Close() })
			body := "v1"
			h := cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					body = "v2"
					return
				}
				if vary != "" {
					w.Header().Set("Vary", vary)
				}
				io.WriteString(w, body)
			}))
			c.write = func() { doCache(h, http.MethodPost, "/items/1") }
			doCache(h, http.MethodGet, "/items/1")
			if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v2" || xc != "MISS" {
				t.Errorf("GET after the POST = %q %s, want a v2 MISS", got, xc)
			}
		})
	}
}
