package cache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func cacheReplayTest(t *testing.T, label string, decorate func(int, http.ResponseWriter), bodyPrefix, urlPath string, status int) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if decorate != nil {
			decorate(int(n), w)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		fmt.Fprintf(w, "%s-%d", bodyPrefix, n)
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	rec2 := serveReq(h, httptest.NewRequest(http.MethodGet, urlPath, nil))
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func cacheHeaderPair(t *testing.T, label, header, urlPath, v1, v2, bodyPrefix string, setVary, failOnHit bool) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setVary {
			w.Header().Set("Vary", header)
		}
		_, _ = w.Write([]byte(bodyPrefix + r.Header.Get(header)))
	}))
	req1 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req1.Header.Set(header, v1)
	serveReq(h, req1)

	req2 := httptest.NewRequest(http.MethodGet, urlPath, nil)
	req2.Header.Set(header, v2)
	rec2 := serveReq(h, req2)
	mustIf(t, (failOnHit && rec2.Header().Get("X-Cache") == "HIT") || rec2.Body.String() != bodyPrefix+v2,
		"SECURITY: [cache] %s: second=%q (X-Cache=%q), want %q", label, rec2.Body.String(), rec2.Header().Get("X-Cache"), bodyPrefix+v2)
}

func cacheRequestDirectiveTest(t *testing.T, label, directive, bodyPrefix string) {
	t.Helper()
	var hits atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s-%d", bodyPrefix, hits.Add(1))
	}))
	rec1 := serveReq(h, httptest.NewRequest(http.MethodGet, "/refresh", nil))
	req2 := httptest.NewRequest(http.MethodGet, "/refresh", nil)
	req2.Header.Set("Cache-Control", directive)
	rec2 := serveReq(h, req2)
	mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
		"SECURITY: [cache] %s. body1=%q body2=%q", label, rec1.Body.String(), rec2.Body.String())
}

func TestCacheMiddleware_DoesNotCacheSetCookieResponses(t *testing.T) {
	cacheReplayTest(t, "response with Set-Cookie was cached and replayed", func(n int, w http.ResponseWriter) {
		http.SetCookie(w, &http.Cookie{Name: "session_id", Value: fmt.Sprintf("token-%d", n), Path: "/", HttpOnly: true})
	}, "request", "/account", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCachePrivateResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: private response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "private, max-age=60")
	}, "private", "/profile", http.StatusOK)
}

func TestCacheMiddleware_DoesNotCacheNoStoreResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-store response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-store")
	}, "nostore", "/billing", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryAuthorization(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Authorization", "Authorization", "/me", "Bearer alice", "Bearer bob", "user=", true, false)
}

func TestCacheMiddleware_DoesNotCacheVaryStar(t *testing.T) {
	for _, varyVal := range []string{"*", "Accept-Language, *", " * "} {
		var hits atomic.Int32
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", varyVal)
			fmt.Fprintf(w, "personalized-%d-for-%s", hits.Add(1), r.Header.Get("X-User"))
		}))
		req1 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req1.Header.Set("X-User", "alice")
		rec1 := serveReq(h, req1)
		req2 := httptest.NewRequest(http.MethodGet, "/me", nil)
		req2.Header.Set("X-User", "bob")
		rec2 := serveReq(h, req2)
		mustIf(t, rec2.Header().Get("X-Cache") == "HIT" || rec2.Body.String() == rec1.Body.String(),
			"SECURITY: [cache] Vary:%q replayed cross-user: body2=%q X-Cache=%q", varyVal, rec2.Body.String(), rec2.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_DoesNotCacheNoCacheResponses(t *testing.T) {
	cacheReplayTest(t, "Cache-Control: no-cache response was cached and replayed", func(_ int, w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-cache")
	}, "nocache", "/statement", http.StatusOK)
}

func TestCacheMiddleware_HonorsVaryCookie(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Cookie", "Cookie", "/dashboard", "session=alice", "session=bob", "cookie=", true, false)
}

func TestCacheMiddleware_DoesNotCacheAuthorizationRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached Authorization-bearing request by default", "Authorization", "/me", "Bearer alice", "Bearer bob", "auth=", false, true)
}

func TestCacheMiddleware_DoesNotCacheCookieAuthenticatedRequestsByDefault(t *testing.T) {
	cacheHeaderPair(t, "cached cookie-authenticated request by default", "Cookie", "/account", "session=alice", "session=bob", "cookie=", false, true)
}

func TestCacheMiddleware_DoesNotCacheServerErrors(t *testing.T) {
	cacheReplayTest(t, "500 response was cached and replayed", nil, "db-down", "/healthz", http.StatusInternalServerError)
}

func TestCacheMiddleware_HonorsVaryAcceptLanguage(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Accept-Language", "Accept-Language", "/landing", "en-US", "fr-FR", "lang=", true, false)
}

func TestCacheMiddleware_HonorsVaryOrigin(t *testing.T) {
	cacheHeaderPair(t, "cache key ignored Vary: Origin", "Origin", "/cors", "https://alice.example", "https://bob.example", "origin=", true, false)
}

func TestCacheMiddleware_RequestNoCacheBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-cache did not bypass", "no-cache", "refresh")
}

func TestCacheMiddleware_RangeDoesNotPoisonFullGet(t *testing.T) {
	const full = "FULL-DOCUMENT-CONTENTS"
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-5/"+fmt.Sprint(len(full)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(full[:6]))
			return
		}
		_, _ = w.Write([]byte(full))
	}))
	reqRange := httptest.NewRequest(http.MethodGet, "/file", nil)
	reqRange.Header.Set("Range", "bytes=0-5")
	serveReq(h, reqRange)

	for range 2 {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, "/file", nil))
		mustIf(t, rec.Code == http.StatusPartialContent || rec.Body.String() != full,
			"SECURITY: [cache] 206 Range poisoned full GET: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCacheMiddleware_DoesNotLeakAcrossHosts(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("host=" + r.Host))
	}))
	serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	recB := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-b.app.com/dashboard", nil))
	mustIf(t, recB.Body.String() != "host=tenant-b.app.com", "SECURITY: [cache] cross-host leak: %q", recB.Body.String())
	recA2 := serveReq(h, httptest.NewRequest(http.MethodGet, "http://tenant-a.app.com/dashboard", nil))
	mustIf(t, recA2.Body.String() != "host=tenant-a.app.com", "same-host caching regressed: %q", recA2.Body.String())
}

func TestCacheKeysEscapedSlashApart(t *testing.T) {
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("path=" + r.URL.EscapedPath()))
	}))
	for _, p := range []string{"/a/b", "/a%2Fb"} {
		rec := serveReq(h, httptest.NewRequest(http.MethodGet, p, nil))
		mustIf(t, rec.Body.String() != "path="+p, "GET %s served %q (X-Cache=%s)", p, rec.Body.String(), rec.Header().Get("X-Cache"))
	}
}

func TestCacheMiddleware_RequestNoStoreBypassesStoredVariant(t *testing.T) {
	cacheRequestDirectiveTest(t, "request Cache-Control: no-store did not bypass", "no-store", "nostore-req")
}

func TestCacheMiddleware_DoesNotCacheEmbedGrantResponses(t *testing.T) {
	var n atomic.Int32
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		subject := "alice"
		if n.Add(1) > 1 {
			subject = "bob"
		}
		_, _ = w.Write([]byte(subject))
	}))
	get := func(grant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/reports", nil)
		req.Header.Set("X-Gofastr-Embed", grant)
		return serveReq(h, req)
	}
	first, second := get("emg_alice-grant"), get("emg_bob-grant")
	mustIf(t, second.Body.String() == first.Body.String(), "second grant holder received first response (%q)", second.Body.String())
	mustLogIf(t, second.Header().Get("X-Cache") == "HIT", "X-Cache = HIT for grant-authenticated request")
}

func TestRedisCache_BackendErrorNotMiss(t *testing.T) {
	for _, o := range []struct {
		name string
		err  error
	}{
		{"connection refused", errors.New("dial tcp 127.0.0.1:6379: connect: connection refused")},
		{"timeout", context.DeadlineExceeded},
		{"auth rejected", errors.New("WRONGPASS invalid username-password pair")},
	} {
		t.Run(o.name, func(t *testing.T) {
			var got string
			err := NewRedisCache(&stubRedisClient{getErr: o.err}).Get(context.Background(), "revocation:token-7", &got)
			mustIf(t, err == nil, "backend outage did not surface as error")
			mustIf(t, errors.Is(err, ErrCacheMiss), "SECURITY: [cache] dead Redis reported as ErrCacheMiss (%v)", err)
		})
	}
}

func TestGetOrSet_BackendOutageNotMiss(t *testing.T) {
	var loads int
	var got string
	err := GetOrSet(context.Background(), NewRedisCache(&stubRedisClient{getErr: errors.New("connection refused")}), "hot-key", time.Minute, &got,
		func(context.Context) (any, error) { loads++; return "loaded", nil })
	mustIf(t, err == nil, "expected outage to surface as error")
	mustIf(t, errors.Is(err, ErrCacheMiss), "SECURITY: [cache] GetOrSet reported outage as ErrCacheMiss (%v, loads=%d)", err, loads)
}

func TestRedisCache_PrefixNoKeyCollision(t *testing.T) {
	srv := &stubRedisClient{}
	tenantA := NewRedisCache(srv, WithPrefix("u:alice"))
	tenantB := NewRedisCache(srv, WithPrefix("u:alice:admin"))
	mustNoErr(t, tenantA.Set(context.Background(), "admin:x", "tenant-A-secret", time.Minute))
	var got string
	err := tenantB.Get(context.Background(), "x", &got)
	mustIf(t, err == nil || got == "tenant-A-secret", "SECURITY: [cache] prefixes alias: got %q err=%v", got, err)
}

func TestCacheMiddleware_VaryAllHeaderValues(t *testing.T) {
	run := func(t *testing.T, prime, probe []string, want string) {
		h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Vary", "X-Team")
			_, _ = w.Write([]byte(strings.Join(r.Header.Values("X-Team"), ",")))
		}))
		get := func(vals []string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
			for _, v := range vals {
				req.Header.Add("X-Team", v)
			}
			return serveReq(h, req)
		}
		get(prime)
		rec := get(probe)
		mustIf(t, rec.Body.String() != want, "SECURITY: [cache] Vary multi-value got %q (X-Cache=%s), want %q", rec.Body.String(), rec.Header().Get("X-Cache"), want)
	}
	t.Run("single-value request must not receive multi-value variant", func(t *testing.T) {
		run(t, []string{"alpha", "omega"}, []string{"alpha"}, "alpha")
	})
	t.Run("multi-value request must not receive single-value variant", func(t *testing.T) {
		run(t, []string{"alpha"}, []string{"alpha", "omega"}, "alpha,omega")
	})
}

func TestRedisCache_ClearScopedToPrefix(t *testing.T) {
	srv, ctx := &stubRedisClient{}, context.Background()
	tenantA, tenantB := NewRedisCache(srv, WithPrefix("appA")), NewRedisCache(srv, WithPrefix("appB"))
	mustNoErr(t, tenantA.Set(ctx, "session", "a-secret", time.Minute))
	mustNoErr(t, tenantB.Set(ctx, "cart", `{"sku":"X"}`, time.Minute))
	srv.kv["other-service:lock"] = "held"

	mustNoErr(t, tenantA.Clear(ctx))
	var a, b string
	mustIf(t, !errors.Is(tenantA.Get(ctx, "session", &a), ErrCacheMiss), "Clear left own entry")
	mustNoErrf(t, tenantB.Get(ctx, "cart", &b), "SECURITY: [cache] Clear destroyed tenantB entry: %v", tenantB.Get(ctx, "cart", &b))
	v, ok := srv.kv["other-service:lock"]
	mustIf(t, !ok || v != "held", "SECURITY: [cache] Clear destroyed foreign key (present=%v)", ok)
}

func TestCacheMiddleware_DoesNotCache304(t *testing.T) {
	const fullBody = "FULL-REPRESENTATION"
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Cache-Control", "max-age=60")
		inm := r.Header.Get("If-None-Match")
		if inm == `"v1"` || inm == "*" || r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(fullBody))
	})
	for _, p := range []struct {
		name, key, val string
	}{
		{"if-none-match exact", "If-None-Match", `"v1"`},
		{"if-none-match wildcard", "If-None-Match", "*"},
		{"if-modified-since", "If-Modified-Since", "Wed, 21 Oct 2099 07:28:00 GMT"},
	} {
		t.Run(p.name, func(t *testing.T) {
			h := CacheMiddleware(newMemCache(t), time.Minute)(origin)
			prime := httptest.NewRequest(http.MethodGet, "/page", nil)
			prime.Header.Set(p.key, p.val)
			mustIf(t, serveReq(h, prime).Code != http.StatusNotModified, "prime want 304")
			victim := serveReq(h, httptest.NewRequest(http.MethodGet, "/page", nil))
			mustLogIf(t, victim.Code != http.StatusOK || victim.Body.String() != fullBody,
				"SECURITY: [cache-304] unconditional GET got %d %q (X-Cache=%q)", victim.Code, victim.Body.String(), victim.Header().Get("X-Cache"))
		})
	}
}

func TestCacheMiddleware_StoreableStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		storeable bool
	}{
		{http.StatusOK, true}, {http.StatusCreated, true}, {http.StatusNoContent, true},
		{http.StatusPartialContent, false}, {http.StatusMultiStatus, true}, {http.StatusMultipleChoices, true},
		{http.StatusMovedPermanently, true}, {http.StatusFound, true}, {http.StatusSeeOther, true},
		{http.StatusNotModified, false}, {http.StatusTemporaryRedirect, true}, {http.StatusPermanentRedirect, true},
		{http.StatusBadRequest, false}, {http.StatusNotFound, false}, {http.StatusInternalServerError, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			rec := &responseRecorder{header: make(http.Header), statusCode: tc.status}
			got := isStoreable(rec, http.Header{}, false, false)
			mustLogIf(t, got != tc.storeable, "SECURITY: [cache-304] isStoreable(%d) = %v, want %v", tc.status, got, tc.storeable)
		})
	}
	partial := &responseRecorder{header: http.Header{"Content-Range": {"bytes 0-5/20"}}, statusCode: http.StatusOK}
	mustLogIf(t, isStoreable(partial, http.Header{}, false, false), "isStoreable stored a 200 with Content-Range")
}

func TestMemoryCache_NegativeTTLNotImmortal(t *testing.T) {
	ctx, c := context.Background(), newMemCache(t)
	mustNoErr(t, c.Set(ctx, "pos", "v", 50*time.Millisecond))
	time.Sleep(60 * time.Millisecond)
	mustLogIf(t, c.Get(ctx, "pos", new(string)) == nil, "positive-TTL entry outlived its expiry")

	mustNoErr(t, c.Set(ctx, "neg", "v", -time.Second))
	time.Sleep(20 * time.Millisecond)
	var got string
	mustLogIf(t, c.Get(ctx, "neg", &got) == nil, "SECURITY: [cache-negttl] Set(ttl=-1s) minted immortal entry %q", got)

	mustNoErr(t, c.Set(ctx, "overwrite", "old", time.Hour))
	mustNoErr(t, c.Set(ctx, "overwrite", "new", -time.Second))
	mustLogIf(t, c.Get(ctx, "overwrite", new(string)) == nil, "SECURITY: [cache-negttl] Set(ttl<0) kept previous long-TTL entry")

	err := GetOrSet(ctx, c, "gos", -time.Second, new(string), func(context.Context) (any, error) { return "loaded", nil })
	mustLogIf(t, err == nil, "SECURITY: [cache-negttl] GetOrSet(ttl<0) reported success")
	mustLogIf(t, c.Get(ctx, "gos", new(string)) == nil, "SECURITY: [cache-negttl] GetOrSet(ttl<0) stored live entry")
}

func TestCacheSkipsAPIKeyRequests(t *testing.T) {
	cacheHeaderPair(t, "middleware cached X-API-Key request by default", "X-API-Key", "/me", "ak-alice", "ak-bob", "key=", false, true)
}

func checkCredIsolation(t *testing.T, name string, lines []string) {
	t.Helper()
	h := CacheMiddleware(newMemCache(t), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "for:%s", strings.Join(r.Header.Values(name), ","))
	}))
	get := func(vals []string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		for _, v := range vals {
			req.Header.Add(name, v)
		}
		return serveReq(h, req)
	}
	credBody := "for:" + strings.Join(lines, ",")
	get(lines)
	anon := get(nil)
	mustIf(t, anon.Header().Get("X-Cache") == "HIT" || anon.Body.String() != "for:", "%s %q: anon got %q (%q)", name, lines, anon.Body.String(), anon.Header().Get("X-Cache"))
	cred := get(lines)
	mustIf(t, cred.Header().Get("X-Cache") == "HIT" || cred.Body.String() != credBody, "%s %q: cred got %q (%q)", name, lines, cred.Body.String(), cred.Header().Get("X-Cache"))
}

func TestCredentialedAndAnonymousNeverShareAnEntry(t *testing.T) {
	for _, name := range credheader.Names() {
		for _, lines := range [][]string{{"alice"}, {"", "alice"}} {
			checkCredIsolation(t, name, lines)
		}
	}
}

type globScanner struct{ *stubRedisClient }

func (g globScanner) Keys(_ context.Context, pattern string) ([]string, error) {
	var out []string
	for k := range g.kv {
		ok, err := path.Match(pattern, k)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestRedisClearGlobPrefix(t *testing.T) {
	ctx := context.Background()
	for _, prefix := range []string{"a[b]c", "t*", "q?", `back\slash`} {
		c := NewRedisCache(globScanner{&stubRedisClient{}}, WithPrefix(prefix))
		mustNoErr(t, c.Set(ctx, "k", "v", time.Minute))
		mustNoErrf(t, c.Clear(ctx), "%q: Clear failed", prefix)
		var v string
		err := c.Get(ctx, "k", &v)
		mustLogIf(t, !errors.Is(err, ErrCacheMiss), "prefix %q: Clear left entry (%q, %v)", prefix, v, err)
	}
}

type greedyScanner struct{ *stubRedisClient }

func (g greedyScanner) Keys(context.Context, string) ([]string, error) {
	var out []string
	for k := range g.kv {
		out = append(out, k)
	}
	return out, nil
}

func TestRedisClearDeletesOnlyOwnedKeys(t *testing.T) {
	srv, ctx := greedyScanner{&stubRedisClient{}}, context.Background()
	other := NewRedisCache(srv, WithPrefix("other"))
	mustNoErr(t, other.Set(ctx, "k", "v", time.Minute))
	mustNoErr(t, NewRedisCache(srv, WithPrefix("mine")).Clear(ctx))
	var v string
	mustNoErr(t, other.Get(ctx, "k", &v))
}

func checkRedisNegTTL(t *testing.T, ctx context.Context, c Cache, ttl time.Duration) {
	t.Helper()
	mustNoErr(t, c.Set(ctx, "neg", "v", ttl))
	var got string
	mustLogIf(t, !errors.Is(c.Get(ctx, "neg", &got), ErrCacheMiss), "ttl=%v: negative TTL stored live entry %q", ttl, got)

	mustNoErr(t, c.Set(ctx, "over", "old", time.Hour))
	mustNoErr(t, c.Set(ctx, "over", "new", ttl))
	mustLogIf(t, !errors.Is(c.Get(ctx, "over", &got), ErrCacheMiss), "ttl=%v: negative-TTL Set left key live %q", ttl, got)

	err := GetOrSet(ctx, c, "gos", ttl, new(string), func(context.Context) (any, error) { return "loaded", nil })
	mustLogIf(t, !errors.Is(err, ErrCacheMiss), "ttl=%v: GetOrSet = %v, want ErrCacheMiss", ttl, err)
	ok, err := c.Exists(ctx, "gos")
	mustLogIf(t, err != nil || ok, "ttl=%v: Exists after GetOrSet = (%t, %v)", ttl, ok, err)
}

func TestRedisCache_NegativeTTLNotImmortal(t *testing.T) {
	ctx, cl := context.Background(), newGoRedisLikeClient()
	c := NewRedisCache(cl, WithPrefix("app"))
	for _, ttl := range []time.Duration{-time.Second, -1} {
		checkRedisNegTTL(t, ctx, c, ttl)
	}

	cd := NewRedisCache(cl, WithTTL(-time.Minute))
	mustNoErr(t, cd.Set(ctx, "k", "v", 0))
	var got string
	mustLogIf(t, !errors.Is(cd.Get(ctx, "k", &got), ErrCacheMiss), "negative default TTL stored %q", got)
	ok, err := cd.Exists(ctx, "k")
	mustLogIf(t, err != nil || ok, "Exists after negative default TTL = (%t, %v)", ok, err)

	cp := NewRedisCache(cl)
	mustNoErr(t, cp.Set(ctx, "k", "v", time.Minute))
	var ctrl string
	err = cp.Get(ctx, "k", &ctrl)
	mustLogIf(t, err != nil || ctrl != "v", "positive ttl Get = (%q, %v)", ctrl, err)

	cl.mu.Lock()
	defer cl.mu.Unlock()
	for _, ttl := range cl.ttls {
		mustLogIf(t, ttl < 0, "RedisClient.Set received negative ttl %v", ttl)
	}
	for k, imm := range cl.immortal {
		mustLogIf(t, imm, "key %q stored with no expiry", k)
	}
}

func TestRedisPrefixEscapeIsInjective(t *testing.T) {
	ctx, srv := context.Background(), &stubRedisClient{}
	outer, inner := NewRedisCache(srv, WithPrefix("u")), NewRedisCache(srv, WithPrefix("u:alice"))
	mustNoErr(t, inner.Set(ctx, "x", "inner", time.Minute))
	mustNoErr(t, outer.Set(ctx, ":alice:x", "outer", time.Minute))
	var got string
	err := inner.Get(ctx, "x", &got)
	mustIf(t, err != nil || got != "inner", "inner Get = %q, %v", got, err)
	mustNoErr(t, outer.Delete(ctx, ":alice:x"))
	ok, err := inner.Exists(ctx, "x")
	mustIf(t, err != nil || !ok, "inner gone after outer Delete")
	mustNoErr(t, outer.Clear(ctx))
	ok, err = inner.Exists(ctx, "x")
	mustIf(t, err != nil || !ok, "Clear on u deleted u:alice entry")
}

func TestRedisPrefixEscapesPercent(t *testing.T) {
	ctx, srv := context.Background(), &stubRedisClient{}
	a, b := NewRedisCache(srv, WithPrefix("a:b")), NewRedisCache(srv, WithPrefix("a%3Ab"))
	mustNoErr(t, a.Set(ctx, "k", "a", time.Minute))
	ok, _ := b.Exists(ctx, "k")
	mustIf(t, ok, `WithPrefix("a%%3Ab") sees WithPrefix("a:b")'s entry`)
	got := NewRedisCache(srv, WithPrefix("tenant-7")).prefixedKey("k")
	mustIf(t, got != "tenant-7:k", "plain prefix changed shape: %q", got)
}
