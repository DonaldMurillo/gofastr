package siteradio

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
)

func TestCacheDownloadsOnceDeduplicatesAndServesRange(t *testing.T) {
	payload := bytes.Repeat([]byte("MP3DATA!"), 512) // 4096 bytes
	var hits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		// Slight delay so concurrent callers collide in singleflight.
		time.Sleep(40 * time.Millisecond)
		if r.URL.Path != "/"+Catalog()[0].File {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(upstream.Close)

	cache, err := NewCache(CacheConfig{
		BaseURL:      upstream.URL,
		Dir:          t.TempDir(),
		TTL:          time.Hour,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}

	t.Cleanup(func() { _ = cache.Close() })

	r := router.New()
	MountWithCache(r, cache)

	// 8 concurrent requests for the same cold track should trigger 1 upstream hit.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/"+Catalog()[0].File, nil))
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
				t.Errorf("GET cached track = %d (%d bytes)", rec.Code, rec.Body.Len())
			}
		}()
	}
	wg.Wait()

	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits across 8 concurrent requests = %d; want 1", got)
	}

	// Range request served from local disk with zero extra upstream hits.
	rangeReq := httptest.NewRequest(http.MethodGet, "/radio/"+Catalog()[0].File, nil)
	rangeReq.Header.Set("Range", "bytes=0-255")
	rangeRec := httptest.NewRecorder()
	r.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.Len() != 256 {
		t.Errorf("Range GET = %d (%d bytes); want 206 (256 bytes)", rangeRec.Code, rangeRec.Body.Len())
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits after warm Range request = %d; want 1", got)
	}

	// Unlisted file returns 404 without hitting upstream.
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/radio/unlisted.mp3", nil))
	if badRec.Code != http.StatusNotFound {
		t.Errorf("unlisted track status = %d; want 404", badRec.Code)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("unlisted track probed upstream: hits = %d", got)
	}
}

func TestCacheServesStaleOnUpstreamError(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 2048)
	var fail atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	cache, err := NewCache(CacheConfig{
		BaseURL:      upstream.URL,
		Dir:          dir,
		TTL:          time.Second,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = cache.Close() })

	if err := cache.Ensure(context.Background(), Catalog()[0].File); err != nil {
		t.Fatalf("initial Ensure: %v", err)
	}
	// Backdate mtime to force expiry, then fail upstream.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, Catalog()[0].File), old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	fail.Store(true)

	got, err := cache.ReadFile(context.Background(), Catalog()[0].File)
	if err != nil || !bytes.Equal(got, payload) {
		t.Errorf("stale fallback mismatch: err=%v len=%d", err, len(got))
	}
}

func TestCacheRefusesPrivateURLByDefault(t *testing.T) {
	_, err := NewCache(CacheConfig{
		BaseURL: "http://127.0.0.1:9999/radio",
	})
	if err == nil || !errors.Is(err, netguard.ErrInternalTarget) {
		t.Errorf("NewCache(loopback) err = %v; want ErrInternalTarget", err)
	}
}

func TestCacheStripsBearerTokenOnCrossHostRedirect(t *testing.T) {
	var targetAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("redirected-mp3-bytes"))
	}))
	t.Cleanup(target.Close)

	// Use "localhost" as initialHost while redirecting to "127.0.0.1" (distinct hostnames).
	var initialAuth string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		initialAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, target.URL+"/asset.mp3", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	originLocalhost := "http://localhost:" + filepath.Base(origin.Listener.Addr().String()[len("127.0.0.1:"):])
	cache, err := NewCache(CacheConfig{
		BaseURL:      originLocalhost,
		Dir:          t.TempDir(),
		Token:        "test-bearer-fixture", // not-a-secret: synthetic test token verifying cross-host header stripping
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	if err := cache.Ensure(context.Background(), Catalog()[0].File); err != nil {
		t.Fatalf("Ensure across redirect: %v", err)
	}
	if initialAuth != "Bearer test-bearer-fixture" { // not-a-secret: synthetic test assertion
		t.Errorf("initial host Authorization = %q; want Bearer token", initialAuth)
	}
	if targetAuth != "" {
		t.Errorf("cross-host redirect leaked Authorization header: %q", targetAuth)
	}
}

func TestCacheSharedDownloadSurvivesFirstCallerCancel(t *testing.T) {
	payload := bytes.Repeat([]byte("SYNC"), 512)
	started := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		<-release
		_, _ = w.Write(payload)
	}))
	t.Cleanup(upstream.Close)

	cache, err := NewCache(CacheConfig{
		BaseURL:      upstream.URL,
		Dir:          t.TempDir(),
		TTL:          time.Hour,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = cache.Close() })

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1 := make(chan error, 1)
	go func() {
		err1 <- cache.Ensure(ctx1, Catalog()[0].File)
	}()

	<-started

	err2 := make(chan error, 1)
	go func() {
		err2 <- cache.Ensure(context.Background(), Catalog()[0].File)
	}()

	// Give caller 2 a moment to join the in-flight singleflight call, then cancel caller 1.
	time.Sleep(25 * time.Millisecond)
	cancel1()

	if got := <-err1; !errors.Is(got, context.Canceled) {
		t.Fatalf("canceled caller 1 err = %v; want context.Canceled", got)
	}

	close(release)
	if got := <-err2; got != nil {
		t.Fatalf("waiting caller 2 failed after caller 1 canceled: %v", got)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d; want 1", got)
	}
}

func TestStaticExportWithCacheFetchesUpstreamTracks(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("upstream:" + r.URL.Path))
	}))
	t.Cleanup(upstream.Close)

	cache, err := NewCache(CacheConfig{
		BaseURL:      upstream.URL,
		Dir:          t.TempDir(),
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	files, err := StaticExportWithCache(cache).ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	for _, tr := range Catalog() {
		want := "upstream:/" + tr.File
		if got := string(files["/radio/"+tr.File]); got != want {
			t.Errorf("exported /radio/%s = %q; want %q", tr.File, got, want)
		}
	}
}
