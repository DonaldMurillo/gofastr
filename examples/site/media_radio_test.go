package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
)

func TestSiteRadioProductionCatalog(t *testing.T) {
	t.Setenv("GOFASTR_RADIO_BASE_URL", "")
	previous := siteOrigin
	t.Cleanup(func() { siteOrigin = previous })
	siteOrigin = "https://gofastr.dev"
	app := newTestApp(t)
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		app.Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, siteOrigin+path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		return w
	}
	var manifest struct {
		Tracks []struct{ ID, Title, Src, Vibe, Duration string }
		Icons  map[string]json.RawMessage
	}
	response := get("/radio/manifest.json")
	if got := response.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("manifest Cache-Control = %q, want no-cache", got)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tracks) != 21 || len(manifest.Icons["play"]) == 0 {
		t.Fatalf("got %d tracks and %d icons, want the 21-song station and player controls", len(manifest.Tracks), len(manifest.Icons))
	}
	const base = "https://media.gofastr.dev/radio/tracks/"
	seen := make(map[string]bool)
	for i, tr := range manifest.Tracks {
		if tr.ID == "" || seen[tr.ID] || tr.Title == "" || tr.Vibe == "" || tr.Duration == "" ||
			!strings.HasPrefix(tr.Src, base) || !strings.HasSuffix(tr.Src, "-"+tr.ID+".mp3") {
			t.Errorf("invalid track %d: %+v", i+1, tr)
		}
		seen[tr.ID] = true
	}
	if manifest.Tracks[3].Src != base+"04-jagged-teeth.mp3" {
		t.Errorf("unexpected fourth song %q", manifest.Tracks[3].Src)
	}
	for _, demo := range siteradio.Catalog() {
		if got := get(siteradio.TrackURL(demo)).Header().Get("Content-Type"); got != "audio/mpeg" {
			t.Errorf("previous demo %s returned %q", demo.ID, got)
		}
	}
	policy := get("/docs/static-export").Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "media-src 'self' "+base) || strings.Count(policy, "media.gofastr.dev") != 1 ||
		!strings.Contains(policy, "default-src 'self'") || !strings.Contains(policy, "require-trusted-types-for 'script'") {
		t.Errorf("unexpected docs policy %q", policy)
	}
}
