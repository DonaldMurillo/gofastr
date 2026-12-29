package cache_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/cache"
	standalone "github.com/DonaldMurillo/gofastr/core/cache"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestCacheBatteryInterface(t *testing.T) {
	c := cache.NewMemoryCache(cache.WithCleanupInterval(10 * time.Millisecond))
	t.Cleanup(c.Close)
	b := cache.NewBattery(c)
	var _ framework.Battery = b
	var _ framework.BatteryLifecycle = b
	if err := b.Init(framework.NewApp()); err != nil {
		t.Fatal(err)
	}
	if err := b.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.Name() != "cache" {
		t.Errorf("Name() = %q, want 'cache'", b.Name())
	}
}

func TestBatteryStopEndsMemoryCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		mc := standalone.NewMemoryCache(cache.WithCleanupInterval(5*time.Millisecond), cache.WithMaxEntries(10))
		if err := cache.NewBattery(mc).OnStop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := mc.Set(ctx, "k", "v", 0); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := mc.Get(ctx, "k", &got); err != nil || got != "v" {
			t.Fatalf("Get after OnStop = (%q, %v), want v, nil", got, err)
		}
	})
}

func TestMemoryCacheDeployShape(t *testing.T) {
	c := cache.NewMemoryCache(cache.WithCleanupInterval(0))
	t.Cleanup(c.Close)
	deploytest.Run(t, cache.NewBattery(c), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Warn}},
	})
}

func TestCacheSharedAcrossImports(t *testing.T) {
	var c *standalone.MemoryCache = cache.NewMemoryCache(standalone.WithTTL(time.Minute), cache.WithPrefix("cart"))
	t.Cleanup(c.Close)
	b := cache.NewBattery(c)
	if b.Cache() != c {
		t.Fatal("battery replaced standalone cache")
	}
	var got string
	if err := c.Get(t.Context(), "k", &got); err != cache.ErrCacheMiss {
		t.Fatalf("miss = %v, want shared ErrCacheMiss", err)
	}
	if err := cache.GetOrSet(t.Context(), b.Cache(), "k", 0, &got, func(context.Context) (any, error) {
		return "loaded", nil
	}); err != nil {
		t.Fatal(err)
	}
	got = ""
	if err := c.Get(t.Context(), "k", &got); err != nil || got != "loaded" {
		t.Fatalf("standalone read after battery fill: %q, %v", got, err)
	}
}

func TestCacheHitSendsAge(t *testing.T) {
	for _, tc := range []struct{ name, originAge, want string }{
		{"stored fresh", "", "50"},
		{"stored aged", "5", "55"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := cache.NewMemoryCache()
				defer c.Close()
				h := cache.CacheMiddleware(c, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
					t.Errorf("Age on MISS = %q, want %q", got, tc.originAge)
				}
				time.Sleep(50 * time.Second)
				hit := get()
				if hit.Get("X-Cache") != "HIT" || len(hit.Values("Age")) != 1 || hit.Get("Age") != tc.want {
					t.Errorf("X-Cache %q, Age %q; want HIT with Age %q", hit.Get("X-Cache"), hit.Values("Age"), tc.want)
				}
			})
		})
	}
}

func invalidateServer(t *testing.T, body *string) http.Handler {
	t.Helper()
	c := cache.NewMemoryCache()
	t.Cleanup(c.Close)
	return cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, *body)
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

func TestUnsafeRequestEvictsGET(t *testing.T) {
	for _, method := range []string{http.MethodDelete, http.MethodPut, http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			body := "v1"
			h := invalidateServer(t, &body)
			doCache(h, http.MethodGet, "/items/1?x=1")
			if got, xc := doCache(h, http.MethodGet, "/items/1?x=1"); got != "v1" || xc != "HIT" {
				t.Fatalf("second GET = %q %s, want v1 HIT", got, xc)
			}
			doCache(h, method, "/items/1?x=1")
			if got, xc := doCache(h, http.MethodGet, "/items/1?x=1"); got != "v2" || xc != "MISS" {
				t.Errorf("GET after %s = %q %s, want v2 MISS", method, got, xc)
			}
		})
	}
}

func TestUnsafeRequestEvictsWhenTheHandlerPanics(t *testing.T) {
	body := "v1"
	c := cache.NewMemoryCache()
	t.Cleanup(c.Close)
	h := middleware.Recovery()(cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body = "v2"
			panic("after the commit")
		}
		_, _ = w.Write([]byte(body))
	})))
	doCache(h, http.MethodGet, "/items/1")
	if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v1" || xc != "HIT" {
		t.Fatalf("second GET = %q %s, want v1 HIT", got, xc)
	}
	doCache(h, http.MethodPost, "/items/1")
	if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v2" || xc != "MISS" {
		t.Errorf("GET after panicking POST = %q %s, want v2 MISS", got, xc)
	}
}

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
			t.Errorf("%s GET after es DELETE = %s, want MISS", tag, xc)
		}
	}
}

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
		t.Errorf("DELETE of /items/2 evicted /items/1")
	}
}

func slowPages(body *string, vary string, read, write chan struct{}) http.Handler {
	first := true
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		page := *body
		if first {
			first = false
			close(read)
			<-write
		}
		if vary != "" {
			w.Header().Set("Vary", vary)
		}
		_, _ = io.WriteString(w, page)
	})
}

func TestUnsafeRequestKeepsRunningGETOut(t *testing.T) {
	for _, vary := range []string{"", "Accept-Language"} {
		t.Run("Vary "+vary, func(t *testing.T) {
			c := cache.NewMemoryCache()
			t.Cleanup(c.Close)
			body := "v1"
			read, write := make(chan struct{}), make(chan struct{})
			pages := cache.CacheMiddleware(c, time.Minute)(slowPages(&body, vary, read, write))
			writes := cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { body = "v2" }))
			first := make(chan string)
			go func() { got, _ := doCache(pages, http.MethodGet, "/items/1"); first <- got }()
			<-read
			doCache(writes, http.MethodPost, "/items/1")
			close(write)
			if got := <-first; got != "v1" {
				t.Fatalf("running GET answered %q, want v1", got)
			}
			for _, want := range []string{"MISS", "HIT"} {
				if got, xc := doCache(pages, http.MethodGet, "/items/1"); got != "v2" || xc != want {
					t.Errorf("GET after POST = %q %s, want v2 %s", got, xc, want)
				}
			}
		})
	}
}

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

func TestUnsafeRequestDuringTheStoreEvictsIt(t *testing.T) {
	for _, vary := range []string{"", "Accept-Language"} {
		t.Run("Vary "+vary, func(t *testing.T) {
			c := &writeBeforeSet{MemoryCache: cache.NewMemoryCache()}
			t.Cleanup(c.Close)
			body := "v1"
			h := cache.CacheMiddleware(c, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					body = "v2"
					return
				}
				if vary != "" {
					w.Header().Set("Vary", vary)
				}
				_, _ = io.WriteString(w, body)
			}))
			c.write = func() { doCache(h, http.MethodPost, "/items/1") }
			doCache(h, http.MethodGet, "/items/1")
			if got, xc := doCache(h, http.MethodGet, "/items/1"); got != "v2" || xc != "MISS" {
				t.Errorf("GET after POST = %q %s, want v2 MISS", got, xc)
			}
		})
	}
}

var cacheHello = i18n.Define("cachetest.hello", "hello")

func localeCacheApp(t *testing.T, opts ...framework.AppOption) *framework.App {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("es", cacheHello.Key(), i18n.Message{Text: "hola"})
	app := framework.NewApp(append([]framework.AppOption{framework.WithI18n(i18n.NewTranslator(cat, "en"))}, opts...)...)
	c := cache.NewMemoryCache()
	t.Cleanup(c.Close)
	app.Use(cache.CacheMiddleware(c, time.Minute))
	app.Router().Get("/pricing", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, cacheHello.Text(r.Context()))
	}))
	return app
}

func serveBody(app *framework.App, req *http.Request) string {
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec.Body.String()
}

func TestCacheKeysPathLocale(t *testing.T) {
	app := localeCacheApp(t, framework.WithLocalePrefixes())
	if got := serveBody(app, httptest.NewRequest(http.MethodGet, "/es/pricing", nil)); got != "hola" {
		t.Fatalf("/es/pricing = %q, want hola", got)
	}
	if got := serveBody(app, httptest.NewRequest(http.MethodGet, "/pricing", nil)); got != "hello" {
		t.Fatalf("/pricing = %q, want hello", got)
	}
}

func TestCacheKeysAcceptLanguage(t *testing.T) {
	app := localeCacheApp(t)
	get := func(lang string) string {
		req := httptest.NewRequest(http.MethodGet, "/pricing", nil)
		req.Header.Set("Accept-Language", lang)
		return serveBody(app, req)
	}
	if got := get("es"); got != "hola" {
		t.Fatalf("es = %q, want hola", got)
	}
	if got := get("en"); got != "hello" {
		t.Fatalf("en = %q, want hello", got)
	}
}

func themeOrigin(vary bool, calls *atomic.Int32) http.Handler {
	var version atomic.Int32
	version.Store(1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			version.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		calls.Add(1)
		if vary {
			w.Header().Set("Vary", "X-Theme")
		}
		_, _ = io.WriteString(w, "theme="+r.Header.Get("X-Theme")+" v"+strconv.Itoa(int(version.Load())))
	})
}

func themeRequest(t *testing.T, method, url, theme string) (string, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Theme", theme)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body), resp.Header.Get("X-Cache")
}

func newThemeServer(t *testing.T, vary bool, opts ...cache.Option) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	m := cache.NewMemoryCache(opts...)
	t.Cleanup(m.Close)
	var calls atomic.Int32
	srv := httptest.NewServer(cache.CacheMiddleware(m, time.Hour)(themeOrigin(vary, &calls)))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestVaryVariantsKeepOwnEntries(t *testing.T) {
	srv, calls := newThemeServer(t, true, cache.WithTTL(time.Hour), cache.WithMaxEntries(32))
	var states []string
	for _, theme := range []string{"light", "light", "dark", "light", "dark"} {
		body, state := themeRequest(t, http.MethodGet, srv.URL+"/page", theme)
		if body != "theme="+theme+" v1" {
			t.Fatalf("%s got %q", theme, body)
		}
		states = append(states, state)
	}
	if want := []string{"MISS", "HIT", "MISS", "HIT", "HIT"}; !slices.Equal(states, want) {
		t.Errorf("X-Cache = %v, want %v", states, want)
	}
	if calls.Load() != 2 {
		t.Errorf("origin ran %d times, want 2", calls.Load())
	}
}

func TestNoVaryResponseSharedAcrossHeaders(t *testing.T) {
	srv, calls := newThemeServer(t, false, cache.WithTTL(time.Hour))
	var states []string
	for _, theme := range []string{"light", "dark", "light"} {
		body, state := themeRequest(t, http.MethodGet, srv.URL+"/page", theme)
		if body != "theme=light v1" {
			t.Fatalf("%s got %q", theme, body)
		}
		states = append(states, state)
	}
	if want := []string{"MISS", "HIT", "HIT"}; !slices.Equal(states, want) {
		t.Errorf("X-Cache = %v, want %v", states, want)
	}
	if calls.Load() != 1 {
		t.Errorf("origin ran %d times, want 1", calls.Load())
	}
}

func TestUnsafeRequestEvictsEveryVariant(t *testing.T) {
	srv, _ := newThemeServer(t, true, cache.WithTTL(time.Hour))
	for _, theme := range []string{"light", "dark", "light", "dark"} {
		themeRequest(t, http.MethodGet, srv.URL+"/page", theme)
	}
	themeRequest(t, http.MethodDelete, srv.URL+"/page", "light")
	for _, step := range []struct{ theme, body, state string }{
		{"light", "theme=light v2", "MISS"},
		{"dark", "theme=dark v2", "MISS"},
		{"light", "theme=light v2", "HIT"},
		{"dark", "theme=dark v2", "HIT"},
	} {
		body, state := themeRequest(t, http.MethodGet, srv.URL+"/page", step.theme)
		if body != step.body || state != step.state {
			t.Errorf("%s after DELETE = %q %s, want %q %s", step.theme, body, state, step.body, step.state)
		}
	}
}

func TestVaryVariantsExpireWithTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := cache.NewMemoryCache(cache.WithTTL(time.Hour))
		defer m.Close()
		var calls atomic.Int32
		h := cache.CacheMiddleware(m, time.Minute)(themeOrigin(true, &calls))
		serve := func(theme string) string {
			req := httptest.NewRequest(http.MethodGet, "/page", nil)
			req.Header.Set("X-Theme", theme)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec.Header().Get("X-Cache")
		}
		serve("light")
		serve("dark")
		time.Sleep(30 * time.Second)
		if got := []string{serve("light"), serve("dark")}; !slices.Equal(got, []string{"HIT", "HIT"}) {
			t.Fatalf("inside TTL = %v, want HIT HIT", got)
		}
		time.Sleep(31 * time.Second)
		if got := []string{serve("light"), serve("dark")}; !slices.Equal(got, []string{"MISS", "MISS"}) {
			t.Errorf("past TTL = %v, want MISS MISS", got)
		}
	})
}

func TestVaryDistinguishesEmptyAndAbsentFields(t *testing.T) {
	m := cache.NewMemoryCache(cache.WithTTL(time.Hour))
	t.Cleanup(m.Close)
	h := cache.CacheMiddleware(m, time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding")
		if len(r.Header.Values("Accept-Encoding")) == 0 {
			_, _ = io.WriteString(w, "any")
			return
		}
		_, _ = io.WriteString(w, "identity")
	}))
	for _, step := range []struct {
		present     bool
		body, state string
	}{
		{false, "any", "MISS"},
		{true, "identity", "MISS"},
		{false, "any", "HIT"},
		{true, "identity", "HIT"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/page", nil)
		if step.present {
			req.Header.Set("Accept-Encoding", "")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Body.String() != step.body || rec.Header().Get("X-Cache") != step.state {
			t.Errorf("present=%t: got %q %s, want %q %s", step.present, rec.Body.String(), rec.Header().Get("X-Cache"), step.body, step.state)
		}
	}
}
