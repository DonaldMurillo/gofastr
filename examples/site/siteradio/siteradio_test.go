package siteradio

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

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
		if tr.ID == "" || tr.Title == "" || tr.File == "" {
			t.Errorf("incomplete track: %+v", tr)
		}
		if got := TrackURL(tr); !strings.HasPrefix(got, "/radio/") {
			t.Errorf("TrackURL(%q) = %q; want /radio/...", tr.ID, got)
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

	req := httptest.NewRequest(http.MethodGet, "/radio/"+first.File, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /radio/%s = %d; want 200", first.File, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "audio/mpeg") {
		t.Errorf("Content-Type = %q; want audio/mpeg", ct)
	}
	if rec.Body.Len() < 1024 {
		t.Errorf("MP3 body too small: %d bytes", rec.Body.Len())
	}

	// Range request for audio seeking.
	rangeReq := httptest.NewRequest(http.MethodGet, "/radio/"+first.File, nil)
	rangeReq.Header.Set("Range", "bytes=0-1023")
	rangeRec := httptest.NewRecorder()
	r.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Errorf("Range GET /radio/%s = %d; want 206", first.File, rangeRec.Code)
	}
	if rangeRec.Body.Len() != 1024 {
		t.Errorf("Range GET length = %d; want 1024", rangeRec.Body.Len())
	}

	// Manifest JSON served cleanly for lazy player mount, including vendored SVG shapes.
	manRec := httptest.NewRecorder()
	r.ServeHTTP(manRec, httptest.NewRequest(http.MethodGet, "/radio/manifest.json", nil))
	if got := manRec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("manifest Cache-Control = %q, want no-cache", got)
	}
	if manRec.Code != http.StatusOK || !strings.Contains(manRec.Body.String(), first.File) || !strings.Contains(manRec.Body.String(), `"play"`) {
		t.Errorf("GET /radio/manifest.json = %d, missing track file %q or icon shapes", manRec.Code, first.File)
	}

	// Missing or invalid paths return 404.
	for _, bad := range []string{"/radio/missing.mp3", "/radio/README.md"} {
		badRec := httptest.NewRecorder()
		r.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, bad, nil))
		if badRec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", bad, badRec.Code)
		}
	}
}

func TestStaticExportWritesEmbeddedTracks(t *testing.T) {
	files, err := StaticExport().ExportFiles(context.Background())
	if err != nil {
		t.Fatalf("ExportFiles: %v", err)
	}
	if data := files["/radio/manifest.json"]; len(data) == 0 || !strings.Contains(string(data), "GoFastr FM") || !strings.Contains(string(data), `"play"`) {
		t.Error("ExportFiles missing /radio/manifest.json or icon shapes")
	}
	for _, tr := range Catalog() {
		data, ok := files["/radio/"+tr.File]
		if !ok || len(data) < 1024 {
			t.Errorf("ExportFiles missing or empty /radio/%s", tr.File)
		}
	}
}

func TestInitialRenderDefersRadioCSS(t *testing.T) {
	html := string(HeaderTrigger()) + string(Payload())
	if !strings.Contains(html, "data-site-radio") {
		t.Error("missing data-site-radio trigger marker")
	}
	if !strings.Contains(html, "data-site-radio-src") {
		t.Error("missing data-site-radio-src template")
	}
	if strings.Contains(html, `data-cui-scope="docsite-radio"`) {
		t.Error("initial SSR should not emit data-cui-scope=docsite-radio; radio CSS must load lazily on open")
	}
}
