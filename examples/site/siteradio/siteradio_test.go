package siteradio

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func newTestCache(t *testing.T, cfg CacheConfig) *Cache {
	t.Helper()
	if cfg.Dir == "" {
		cfg.Dir = t.TempDir()
	}
	cfg.AllowPrivate = true
	c, err := NewCache(cfg)
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestMediaPreservesPolicy(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	MountMedia(app)
	const header = "Content-Security-Policy"
	for _, policy := range []string{"", "default-src 'self'; media-src 'none'", "default-src 'self'; Media-Src 'none'"} {
		rec := httptest.NewRecorder()
		var want []string
		if policy != "" {
			rec.Header().Set(header, policy)
			want = []string{policy}
		}
		app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/manifest.json", nil))
		if rec.Code != http.StatusOK || !slices.Equal(rec.Header().Values(header), want) {
			t.Errorf("policy %q returned %d with %q", policy, rec.Code, rec.Header().Values(header))
		}
	}
}

func TestCatalogAndTrackURLs(t *testing.T) {
	tracks := Catalog()
	if len(tracks) == 0 {
		t.Fatal("Catalog() is empty")
	}
	for _, tr := range tracks {
		if tr.ID == "" || tr.Title == "" || tr.File == "" || !strings.HasPrefix(TrackURL(tr), "/radio/") {
			t.Errorf("invalid track: %+v", tr)
		}
	}
	ext := Track{ID: "ext", File: "https://cdn.example.com/song.mp3"}
	if got := TrackURL(ext); got != ext.File {
		t.Errorf("external TrackURL = %q; want %q", got, ext.File)
	}
}

func TestMountServesAudioAndSupportsRange(t *testing.T) {
	r := router.New()
	Mount(r)
	first := Catalog()[0]

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/"+first.File, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "audio/mpeg") || rec.Body.Len() < 1024 {
		t.Fatalf("GET /radio/%s = %d ct=%q len=%d", first.File, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	req := httptest.NewRequest(http.MethodGet, "/radio/"+first.File, nil)
	req.Header.Set("Range", "bytes=0-1023")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 1024 {
		t.Errorf("Range GET = %d len=%d; want 206 len=1024", rec.Code, rec.Body.Len())
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/manifest.json", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(rec.Body.String(), first.File) || !strings.Contains(rec.Body.String(), `"play"`) {
		t.Errorf("manifest = %d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	for _, bad := range []string{"/radio/missing.mp3", "/radio/README.md"} {
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, bad, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", bad, rec.Code)
		}
	}
}

func TestStaticExportWritesEmbeddedTracks(t *testing.T) {
	files, err := StaticExport().ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	if d := string(files["/radio/manifest.json"]); !strings.Contains(d, "GoFastr FM") || !strings.Contains(d, `"play"`) {
		t.Error("ExportFiles missing /radio/manifest.json or icon shapes")
	}
	for _, tr := range Catalog() {
		if data, ok := files["/radio/"+tr.File]; !ok || len(data) < 1024 {
			t.Errorf("ExportFiles missing or empty /radio/%s", tr.File)
		}
	}
}

func TestInitialRenderDefersRadioCSS(t *testing.T) {
	h := string(HeaderTrigger()) + string(Payload())
	if !strings.Contains(h, "data-site-radio") || !strings.Contains(h, "data-site-radio-src") || strings.Contains(h, `data-cui-scope="docsite-radio"`) {
		t.Error("initial radio SSR markers mismatch")
	}
}

func TestCacheDownloadsOnceDeduplicatesAndServesRange(t *testing.T) {
	payload := bytes.Repeat([]byte("MP3DATA!"), 512)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		if r.URL.Path != "/"+Catalog()[0].File {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(up.Close)

	r := router.New()
	MountWithCache(r, newTestCache(t, CacheConfig{BaseURL: up.URL, TTL: time.Hour}))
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
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d; want 1", hits.Load())
	}

	req := httptest.NewRequest(http.MethodGet, "/radio/"+Catalog()[0].File, nil)
	req.Header.Set("Range", "bytes=0-255")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 256 || hits.Load() != 1 {
		t.Errorf("Range GET = %d len=%d hits=%d", rec.Code, rec.Body.Len(), hits.Load())
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/unlisted.mp3", nil))
	if rec.Code != http.StatusNotFound || hits.Load() != 1 {
		t.Errorf("unlisted track = %d hits=%d", rec.Code, hits.Load())
	}
}

func TestCacheServesStaleOnUpstreamError(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 2048)
	var fail atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(up.Close)

	dir := t.TempDir()
	cache := newTestCache(t, CacheConfig{BaseURL: up.URL, Dir: dir, TTL: time.Second})
	if err := cache.Ensure(context.Background(), Catalog()[0].File); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, Catalog()[0].File), old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	fail.Store(true)
	if got, err := cache.ReadFile(context.Background(), Catalog()[0].File); err != nil || !bytes.Equal(got, payload) {
		t.Errorf("stale fallback mismatch: err=%v len=%d", err, len(got))
	}
}

func TestCacheRefusesPrivateURLByDefault(t *testing.T) {
	if _, err := NewCache(CacheConfig{BaseURL: "http://127.0.0.1:9999/radio"}); !errors.Is(err, netguard.ErrInternalTarget) {
		t.Errorf("NewCache(loopback) err = %v; want ErrInternalTarget", err)
	}
}

func TestCacheStripsBearerTokenOnCrossHostRedirect(t *testing.T) {
	var targetAuth, initialAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("redirected-mp3-bytes"))
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		initialAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, target.URL+"/asset.mp3", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	originLocalhost := "http://localhost:" + filepath.Base(origin.Listener.Addr().String()[len("127.0.0.1:"):])
	cache := newTestCache(t, CacheConfig{
		BaseURL: originLocalhost,
		Token:   "test-bearer-fixture", // not-a-secret: synthetic test token verifying cross-host header stripping
	})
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
	started, release := make(chan struct{}), make(chan struct{})
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		<-release
		_, _ = w.Write(payload)
	}))
	t.Cleanup(up.Close)

	cache := newTestCache(t, CacheConfig{BaseURL: up.URL, TTL: time.Hour})
	ctx1, cancel1 := context.WithCancel(context.Background())
	err1, err2 := make(chan error, 1), make(chan error, 1)
	go func() { err1 <- cache.Ensure(ctx1, Catalog()[0].File) }()
	<-started
	go func() { err2 <- cache.Ensure(context.Background(), Catalog()[0].File) }()
	time.Sleep(25 * time.Millisecond)
	cancel1()
	if got := <-err1; !errors.Is(got, context.Canceled) {
		t.Fatalf("canceled caller 1 err = %v; want context.Canceled", got)
	}
	close(release)
	if got := <-err2; got != nil || hits.Load() != 1 {
		t.Fatalf("caller 2 err=%v hits=%d", got, hits.Load())
	}
}

func TestStaticExportWithCacheFetchesUpstreamTracks(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("upstream:" + r.URL.Path))
	}))
	t.Cleanup(up.Close)

	files, err := StaticExportWithCache(newTestCache(t, CacheConfig{BaseURL: up.URL})).ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	for _, tr := range Catalog() {
		if got, want := string(files["/radio/"+tr.File]), "upstream:/"+tr.File; got != want {
			t.Errorf("exported /radio/%s = %q; want %q", tr.File, got, want)
		}
	}
}
