package siteradio_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio/radioadmin"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func newTestCache(t *testing.T, cfg siteradio.CacheConfig) *siteradio.Cache {
	t.Helper()
	if cfg.Dir == "" {
		cfg.Dir = t.TempDir()
	}
	cfg.AllowPrivate = true
	c, err := siteradio.NewCache(cfg)
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestMediaPreservesPolicy(t *testing.T) {
	fw := framework.NewApp(framework.WithoutDefaultMiddleware())
	t.Cleanup(func() { _ = fw.Shutdown(context.Background()) })
	siteradio.MountMedia(fw)
	const header = "Content-Security-Policy"
	for _, policy := range []string{"", "default-src 'self'; media-src 'none'", "default-src 'self'; Media-Src 'none'"} {
		rec := httptest.NewRecorder()
		var want []string
		if policy != "" {
			rec.Header().Set(header, policy)
			want = []string{policy}
		}
		fw.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/manifest.json", nil))
		if rec.Code != http.StatusOK || !slices.Equal(rec.Header().Values(header), want) {
			t.Errorf("policy %q returned %d with %q", policy, rec.Code, rec.Header().Values(header))
		}
	}
}

func TestCatalogAndTrackURLs(t *testing.T) {
	tracks := siteradio.Catalog()
	if len(tracks) == 0 {
		t.Fatal("Catalog() is empty")
	}
	for _, tr := range tracks {
		if tr.ID == "" || tr.Title == "" || tr.File == "" || !strings.HasPrefix(siteradio.TrackURL(tr), "/radio/") {
			t.Errorf("invalid track: %+v", tr)
		}
	}
	ext := siteradio.Track{ID: "ext", File: "https://cdn.example.com/song.mp3"}
	if got := siteradio.TrackURL(ext); got != ext.File {
		t.Errorf("external TrackURL = %q; want %q", got, ext.File)
	}
}

func TestMountServesAudioAndSupportsRange(t *testing.T) {
	r := router.New()
	siteradio.Mount(r)
	first := siteradio.Catalog()[0]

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
	files, err := siteradio.StaticExport().ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	if d := string(files["/radio/manifest.json"]); !strings.Contains(d, "GoFastr FM") || !strings.Contains(d, `"play"`) {
		t.Error("ExportFiles missing /radio/manifest.json or icon shapes")
	}
	for _, tr := range siteradio.Catalog() {
		if data, ok := files["/radio/"+tr.File]; !ok || len(data) < 1024 {
			t.Errorf("ExportFiles missing or empty /radio/%s", tr.File)
		}
	}
}

func TestInitialRenderDefersRadioCSS(t *testing.T) {
	h := string(siteradio.HeaderTrigger()) + string(siteradio.Payload())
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
		if r.URL.Path != "/"+siteradio.Catalog()[0].File {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(up.Close)

	r := router.New()
	siteradio.MountWithCache(r, newTestCache(t, siteradio.CacheConfig{BaseURL: up.URL, TTL: time.Hour}))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/"+siteradio.Catalog()[0].File, nil))
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
				t.Errorf("GET cached track = %d (%d bytes)", rec.Code, rec.Body.Len())
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d; want 1", hits.Load())
	}

	req := httptest.NewRequest(http.MethodGet, "/radio/"+siteradio.Catalog()[0].File, nil)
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
	cache := newTestCache(t, siteradio.CacheConfig{BaseURL: up.URL, Dir: dir, TTL: time.Second})
	if err := cache.Ensure(context.Background(), siteradio.Catalog()[0].File); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, siteradio.Catalog()[0].File), old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	fail.Store(true)
	if got, err := cache.ReadFile(context.Background(), siteradio.Catalog()[0].File); err != nil || !bytes.Equal(got, payload) {
		t.Errorf("stale fallback mismatch: err=%v len=%d", err, len(got))
	}
}

func TestCacheRefusesPrivateURLByDefault(t *testing.T) {
	if _, err := siteradio.NewCache(siteradio.CacheConfig{BaseURL: "http://127.0.0.1:9999/radio"}); !errors.Is(err, netguard.ErrInternalTarget) {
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
	cache := newTestCache(t, siteradio.CacheConfig{
		BaseURL: originLocalhost,
		Token:   "test-bearer-fixture", // not-a-secret: synthetic test token verifying cross-host header stripping
	})
	if err := cache.Ensure(context.Background(), siteradio.Catalog()[0].File); err != nil {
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

	cache := newTestCache(t, siteradio.CacheConfig{BaseURL: up.URL, TTL: time.Hour})
	ctx1, cancel1 := context.WithCancel(context.Background())
	err1, err2 := make(chan error, 1), make(chan error, 1)
	go func() { err1 <- cache.Ensure(ctx1, siteradio.Catalog()[0].File) }()
	<-started
	go func() { err2 <- cache.Ensure(context.Background(), siteradio.Catalog()[0].File) }()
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

	files, err := siteradio.StaticExportWithCache(newTestCache(t, siteradio.CacheConfig{BaseURL: up.URL})).ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	for _, tr := range siteradio.Catalog() {
		if got, want := string(files["/radio/"+tr.File]), "upstream:/"+tr.File; got != want {
			t.Errorf("exported /radio/%s = %q; want %q", tr.File, got, want)
		}
	}
}

func TestMediaStorePersistenceOrderVisibilityAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "radio-playlist.json")
	store, err := siteradio.NewMediaStore(path)
	if err != nil {
		t.Fatalf("NewMediaStore: %v", err)
	}
	if !store.HasVisibleTracks() || len(store.VisibleTracks()) != 21 {
		t.Fatalf("initial visible = %d; want 21", len(store.VisibleTracks()))
	}

	tags := store.Tags()
	if len(tags) < 2 || tags[0].Tag != "christmas" || tags[0].Total != 2 || tags[0].Visible != 2 {
		t.Fatalf("unexpected tags summary: %+v", tags)
	}

	if err := store.SetTagVisible("christmas", false); err != nil {
		t.Fatalf("SetTagVisible: %v", err)
	}
	if got := len(store.VisibleTracks()); got != 19 {
		t.Fatalf("visible after hiding christmas = %d; want 19", got)
	}

	if err := store.Save([]string{"jagged-teeth", "full-control"}, map[string]bool{"jagged-teeth": true, "full-control": true}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded, err := siteradio.NewMediaStore(path)
	if err != nil {
		t.Fatalf("reload NewMediaStore: %v", err)
	}
	vis := reloaded.VisibleTracks()
	if len(vis) != 2 || vis[0].ID != "jagged-teeth" || vis[1].ID != "full-control" {
		t.Fatalf("reloaded visible = %+v; want [jagged-teeth full-control]", vis)
	}
	if len(reloaded.Entries()) != 21 {
		t.Fatalf("reloaded total entries = %d; want 21", len(reloaded.Entries()))
	}

	if err := reloaded.Save([]string{"nope"}, map[string]bool{"nope": true}); !errors.Is(err, siteradio.ErrUnknownTrack) {
		t.Errorf("unknown order err = %v; want ErrUnknownTrack", err)
	}
	if err := reloaded.Save([]string{"full-control", "full-control"}, map[string]bool{"full-control": true}); !errors.Is(err, siteradio.ErrDuplicateTrack) {
		t.Errorf("duplicate order err = %v; want ErrDuplicateTrack", err)
	}
	if err := reloaded.Save([]string{"full-control"}, map[string]bool{"nope": true}); !errors.Is(err, siteradio.ErrUnknownTrack) {
		t.Errorf("unknown visible err = %v; want ErrUnknownTrack", err)
	}
	if err := reloaded.SetTagVisible("nonexistent", false); !errors.Is(err, siteradio.ErrUnknownTag) {
		t.Errorf("unknown tag err = %v; want ErrUnknownTag", err)
	}

	fw := framework.NewApp(framework.WithoutDefaultMiddleware())
	t.Cleanup(func() { _ = fw.Shutdown(context.Background()) })
	if err := fw.Batteries.Register(reloaded); err != nil {
		t.Fatalf("Register MediaStore: %v", err)
	}
	siteradio.MountMedia(fw)
	rec := httptest.NewRecorder()
	fw.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radio/manifest.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "jagged-teeth") || strings.Contains(rec.Body.String(), "trimming-the-evergreen") {
		t.Fatalf("mounted manifest = %d %s", rec.Code, rec.Body.String())
	}

	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback, err := siteradio.NewMediaStore(corruptPath)
	if err != nil || len(fallback.VisibleTracks()) != 21 {
		t.Fatalf("corrupt fallback err=%v count=%d", err, len(fallback.VisibleTracks()))
	}
	assertFailedSaveKeepsLiveState(t, reloaded, filepath.Dir(path))
}

func assertFailedSaveKeepsLiveState(t *testing.T, store *siteradio.MediaStore, dir string) {
	t.Helper()
	beforeManifest := slices.Clone(store.ManifestJSON())
	beforeEntries := store.Entries()
	moved := dir + "-moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatalf("rename state dir: %v", err)
	}
	defer func() { _ = os.Rename(moved, dir) }()

	if err := store.SetTagVisible("christmas", true); err == nil {
		t.Fatal("expected persistence error when state directory is missing")
	}
	if !bytes.Equal(store.ManifestJSON(), beforeManifest) || !slices.EqualFunc(store.Entries(), beforeEntries, func(a, b siteradio.PlaylistEntry) bool {
		return a.Track.ID == b.Track.ID && a.Visible == b.Visible
	}) {
		t.Fatal("failed save mutated live manifest or entries")
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatalf("restore state dir: %v", err)
	}
	if err := store.SetTagVisible("christmas", true); err != nil {
		t.Fatalf("retry after restoring dir failed: %v", err)
	}
}

type testRadioOperator struct{ roles []string }

func (u testRadioOperator) GetID() string      { return "operator" }
func (u testRadioOperator) GetRoles() []string { return u.roles }

func setupRadioAdmin(t *testing.T) (*framework.App, *siteradio.MediaStore) {
	t.Helper()
	store, err := siteradio.NewMediaStore(filepath.Join(t.TempDir(), "radio-playlist.json"))
	if err != nil {
		t.Fatalf("NewMediaStore: %v", err)
	}
	fw := framework.NewUIHostApp(
		uihost.New(app.NewApp("GoFastr Operations").WithTheme(theme.Default(theme.Overrides{}))),
		framework.WithConfig(framework.AppConfig{Name: "site-ops-test", DisableSignalHandling: true}),
	)
	fw.RegisterBattery(admin.New(admin.Config{
		PathPrefix: "/admin",
		Title:      "GoFastr",
		AdminRole:  "admin",
		Pages:      []admin.Page{radioadmin.Page(store, "/admin")},
	}))
	if err := fw.Batteries.InitAll(fw); err != nil {
		t.Fatalf("InitAll: %v", err)
	}
	t.Cleanup(func() { _ = fw.Shutdown(context.Background()) })
	return fw, store
}

func doRadioAdminReq(fw *framework.App, req *http.Request, roles []string) *httptest.ResponseRecorder {
	if roles != nil {
		req = req.WithContext(handler.SetUser(req.Context(), testRadioOperator{roles: roles}))
	}
	rec := httptest.NewRecorder()
	fw.Router().ServeHTTP(rec, req)
	return rec
}

func postRadioAdminForm(fw *framework.App, vals url.Values, roles []string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://ops.example/admin/_action/radio", strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return doRadioAdminReq(fw, req, roles)
}

func TestRadioAdminRenderAndMutations(t *testing.T) {
	fw, store := setupRadioAdmin(t)

	if rec := doRadioAdminReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET = %d; want 401", rec.Code)
	}
	if rec := doRadioAdminReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), []string{"viewer"}); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer GET = %d; want 403", rec.Code)
	}
	tenantReq := httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil)
	tenantReq = tenantReq.WithContext(tenant.SetTenantID(tenantReq.Context(), "tenant-a"))
	if rec := doRadioAdminReq(fw, tenantReq, []string{"admin"}); rec.Code != http.StatusForbidden {
		t.Fatalf("tenant admin GET = %d; want 403", rec.Code)
	}

	rec := doRadioAdminReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), []string{"admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"<title>Radio Playlist — GoFastr Operations</title>", "GoFastr FM Playlist", "21 / 21 live on site", "Hide christmas (2)", "Trimming the Evergreen", "A Gentle December", `name="order"`, `name="visible"`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /admin/radio missing %q", want)
		}
	}

	rec = postRadioAdminForm(fw, url.Values{"op": {"hide-tag"}, "tag": {"christmas"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/radio?status=tag-hidden" {
		t.Fatalf("hide-tag = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if visible := store.VisibleTracks(); len(visible) != 19 {
		t.Fatalf("visible after hiding christmas = %d; want 19", len(visible))
	}

	all := siteradio.MediaCatalog()
	order := make([]string, len(all))
	order[0], order[1] = "renset-for-alt", "jagged-teeth"
	idx := 2
	for _, tr := range all {
		if tr.ID == "renset-for-alt" || tr.ID == "jagged-teeth" {
			continue
		}
		order[idx] = tr.ID
		idx++
	}
	vals := url.Values{"op": {"save"}, "order": order, "visible": {"renset-for-alt", "jagged-teeth"}}
	rec = postRadioAdminForm(fw, vals, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/radio?status=saved" {
		t.Fatalf("save = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var manifest struct {
		Tracks []struct{ ID string }
	}
	if err := json.Unmarshal(store.ManifestJSON(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tracks) != 2 || manifest.Tracks[0].ID != "renset-for-alt" || manifest.Tracks[1].ID != "jagged-teeth" {
		t.Fatalf("manifest tracks = %+v; want [renset-for-alt jagged-teeth]", manifest.Tracks)
	}

	rec = postRadioAdminForm(fw, url.Values{"op": {"save"}, "order": order}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || store.HasVisibleTracks() {
		t.Fatalf("save all hidden = %d hasVisible=%v", rec.Code, store.HasVisibleTracks())
	}
	rec = doRadioAdminReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio?status=saved", nil), []string{"admin"})
	if !strings.Contains(rec.Body.String(), "All tracks are hidden") || !strings.Contains(rec.Body.String(), "Playlist order and visibility saved.") {
		t.Error("missing all-hidden warning or saved banner")
	}

	rec = postRadioAdminForm(fw, url.Values{"op": {"show-all"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || len(store.VisibleTracks()) != 21 || store.VisibleTracks()[0].ID != "renset-for-alt" {
		t.Fatalf("show-all = %d count=%d first=%q", rec.Code, len(store.VisibleTracks()), store.VisibleTracks()[0].ID)
	}
	rec = postRadioAdminForm(fw, url.Values{"op": {"reset"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || store.VisibleTracks()[0].ID != "full-control" {
		t.Fatalf("reset = %d first=%q", rec.Code, store.VisibleTracks()[0].ID)
	}
}

func TestRadioAdminRejectsMaliciousOrInvalidRequests(t *testing.T) {
	fw, _ := setupRadioAdmin(t)

	rec := postRadioAdminForm(fw, url.Values{"op": {"reset"}}, []string{"admin"}, map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d; want 403", rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "https://ops.example/admin/_action/radio", strings.NewReader("op=reset"))
	req.Header.Set("Content-Type", "text/plain")
	if rec := doRadioAdminReq(fw, req, []string{"admin"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain POST = %d; want 415", rec.Code)
	}

	huge := url.Values{"op": {"save"}, "order": {strings.Repeat("a", (16<<10)+1024)}}
	if rec := postRadioAdminForm(fw, huge, []string{"admin"}, nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize POST = %d; want 413", rec.Code)
	}

	for _, vals := range []url.Values{
		{"op": {"drop-table"}},
		{"op": {"save"}},
		{"op": {"save"}, "order": {"../etc/passwd"}},
		{"op": {"save"}, "order": {"full-control", "full-control"}},
		{"op": {"hide-tag"}, "tag": {"does-not-exist"}},
	} {
		if rec := postRadioAdminForm(fw, vals, []string{"admin"}, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("bad POST %v = %d; want 400", vals, rec.Code)
		}
	}

	rec = doRadioAdminReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio?status=<script>alert(1)</script>", nil), []string{"admin"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Fatalf("status query reflected or failed: code=%d", rec.Code)
	}
}
