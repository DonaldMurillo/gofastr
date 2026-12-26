package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustNoErrf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf(format, args...)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func newMemCache(t testing.TB, opts ...Option) *MemoryCache {
	t.Helper()
	c := NewMemoryCache(opts...)
	t.Cleanup(c.Close)
	return c
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func plainGet() *http.Request { return httptest.NewRequest(http.MethodGet, "/page", nil) }

func okBody(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("per-user")) }

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func countingCache(t *testing.T, outer func(http.ResponseWriter), h http.HandlerFunc) (http.Handler, *int) {
	t.Helper()
	runs := new(int)
	inner := CacheMiddleware(newMemCache(t, WithTTL(time.Minute)), time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*runs++
		h(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if outer != nil {
			outer(w)
		}
		inner.ServeHTTP(w, r)
	}), runs
}

func serveTwice(t *testing.T, h http.Handler, req func() *http.Request) string {
	t.Helper()
	var last string
	for range 2 {
		last = serveReq(h, req()).Header().Get("X-Cache")
	}
	return last
}

// stubRedisClient stands in for one Redis server shared by several RedisCache instances.
type stubRedisClient struct {
	kv     map[string]string
	getErr error
}

func (s *stubRedisClient) Get(_ context.Context, k string) (string, error) {
	if s.getErr != nil {
		return "", s.getErr
	}
	v, ok := s.kv[k]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (s *stubRedisClient) Set(_ context.Context, k, v string, _ time.Duration) error {
	if s.kv == nil {
		s.kv = map[string]string{}
	}
	s.kv[k] = v
	return nil
}

func (s *stubRedisClient) Del(_ context.Context, keys ...string) error {
	for _, k := range keys {
		delete(s.kv, k)
	}
	return nil
}

func (s *stubRedisClient) Exists(_ context.Context, k string) (bool, error) {
	_, ok := s.kv[k]
	return ok, nil
}

func (s *stubRedisClient) FlushDB(context.Context) error {
	s.kv = map[string]string{}
	return nil
}

func (s *stubRedisClient) Keys(_ context.Context, pattern string) ([]string, error) {
	prefix := strings.TrimSuffix(pattern, "*")
	var out []string
	for k := range s.kv {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// goRedisLikeClient models go-redis TTL semantics: positive expires, -1 is KEEPTTL, <=0 is immortal.
type goRedisLikeClient struct {
	mu       sync.Mutex
	vals     map[string]string
	immortal map[string]bool
	ttls     []time.Duration
}

func newGoRedisLikeClient() *goRedisLikeClient {
	return &goRedisLikeClient{vals: map[string]string{}, immortal: map[string]bool{}}
}

func (c *goRedisLikeClient) Get(_ context.Context, k string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.vals[k]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (c *goRedisLikeClient) Set(_ context.Context, k, v string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ttls = append(c.ttls, ttl)
	c.vals[k] = v
	c.immortal[k] = ttl <= 0 && ttl != -1
	return nil
}

func (c *goRedisLikeClient) Del(_ context.Context, keys ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.vals, k)
		delete(c.immortal, k)
	}
	return nil
}

func (c *goRedisLikeClient) Exists(_ context.Context, k string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.vals[k]
	return ok, nil
}

func (c *goRedisLikeClient) FlushDB(context.Context) error { return nil }

// valueCache is a valid Cache implementation with value receivers and per-instance storage.
type valueCache struct{ values map[string][]byte }

func newValueCache() valueCache { return valueCache{values: map[string][]byte{}} }

func (c valueCache) Get(ctx context.Context, key string, dest any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, ok := c.values[key]
	if !ok {
		return ErrCacheMiss
	}
	return json.Unmarshal(data, dest)
}

func (c valueCache) Set(ctx context.Context, key string, value any, _ time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	c.values[key] = data
	return nil
}

func (c valueCache) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(c.values, key)
	return nil
}

func (c valueCache) Exists(ctx context.Context, key string) (bool, error) {
	var value json.RawMessage
	err := c.Get(ctx, key, &value)
	if err == ErrCacheMiss {
		return false, nil
	}
	return err == nil, err
}

func (c valueCache) Clear(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for key := range c.values {
		delete(c.values, key)
	}
	return nil
}
