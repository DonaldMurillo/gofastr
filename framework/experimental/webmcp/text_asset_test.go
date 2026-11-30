package webmcp

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func TestTextAssetsRevalidateInEveryMode(t *testing.T) {
	for mode, cc := range map[string]string{"public": "no-cache", "private": "private, no-store"} {
		h := New(WithInstructions("Probe first."))
		if err := h.Register(validTool()); err != nil {
			t.Fatal(err)
		}
		rt := router.New()
		var opts []MountOption
		if mode == "private" {
			opts = append(opts, WithPrivateAssets())
		}
		if _, err := h.Mount(rt, nil, opts...); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{ManifestRoute, InstructionsRoute} {
			rec := httptest.NewRecorder()
			rt.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			etag := rec.Header().Get("ETag")
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != cc || len(etag) < 3 || etag[0] != '"' ||
				rec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
				t.Fatalf("%s %s: %d %v", mode, path, rec.Code, rec.Header())
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("If-None-Match", etag)
			rec = httptest.NewRecorder()
			rt.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotModified {
				t.Errorf("%s %s revalidation: %d", mode, path, rec.Code)
			}
			rec = httptest.NewRecorder()
			rt.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, path, nil))
			if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") == "" {
				t.Errorf("%s %s HEAD: %d, %d body bytes, Content-Length %q", mode, path, rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
			}
		}
	}
}
