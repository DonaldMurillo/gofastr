package uihost

import (
	"bytes"
	"image/color"
	"image/png"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
)

// testAppIcons returns a full 32/180/192/512 PNG icon map without linking framework/image.
func testAppIcons(t *testing.T) map[int][]byte {
	t.Helper()
	out := make(map[int][]byte, len(appIconSizes))
	c := color.NRGBA{R: 30, G: 90, B: 200, A: 255}
	for _, size := range appIconSizes {
		out[size] = pngtest.Solid(t, size, size, c)
	}
	return out
}

func newAppIconHost(t *testing.T, opts ...Option) *UIHost {
	t.Helper()
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	return New(a, opts...)
}

func TestWithAppIconsEmitsHeadLinks(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	for _, want := range []string{
		`<link rel="icon" type="image/png" sizes="32x32" href="/__gofastr/icons/icon-32.png">`,
		`<link rel="icon" type="image/png" sizes="192x192" href="/__gofastr/icons/icon-192.png">`,
		`<link rel="apple-touch-icon" sizes="180x180" href="/__gofastr/icons/icon-180.png">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %s in head, got:\n%s", want, body)
		}
	}
}

func TestWithAppIconsServesPNGs(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	for _, size := range AppIconSizes() {
		url := "/__gofastr/icons/icon-" + strconv.Itoa(size) + ".png"
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != 200 {
			t.Fatalf("GET %s: expected 200, got %d", url, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "image/png" {
			t.Errorf("GET %s: content type %q", url, ct)
		}
		img, err := png.Decode(bytes.NewReader(w.Body.Bytes()))
		if err != nil {
			t.Fatalf("GET %s: not a PNG: %v", url, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("GET %s: got %dx%d, want %dx%d", url, b.Dx(), b.Dy(), size, size)
		}
	}
}

func TestWithAppIconsServesFaviconICO(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/favicon.ico", nil))
	if w.Code != 200 {
		t.Fatalf("expected 200 for /favicon.ico with WithAppIcons, got %d", w.Code)
	}
	if _, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
		t.Errorf("/favicon.ico body is not a decodable PNG: %v", err)
	}
}

func TestWithAppIconsEmptyOrIncompleteIsSkipped(t *testing.T) {
	for name, icons := range map[string]map[int][]byte{
		"nil":        nil,
		"empty":      {},
		"incomplete": {32: pngtest.Solid(t, 32, 32, color.NRGBA{A: 255})},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)

			ds := newAppIconHost(t, WithAppIcons(icons))
			if !strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("expected WARN log for %s icons, got %q", name, logs.String())
			}
			w := httptest.NewRecorder()
			ds.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if strings.Contains(w.Body.String(), "/__gofastr/icons/") {
				t.Errorf("invalid icons must not emit icon links:\n%s", w.Body.String())
			}
			// /favicon.ico keeps the 204 no-favicon fallback.
			w = httptest.NewRecorder()
			ds.ServeHTTP(w, httptest.NewRequest("GET", "/favicon.ico", nil))
			if w.Code != 204 {
				t.Errorf("expected 204 fallback for /favicon.ico, got %d", w.Code)
			}
		})
	}
	t.Run("complete-no-warning", func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(prev)

		_ = newAppIconHost(t, WithAppIcons(testAppIcons(t)))
		if strings.Contains(logs.String(), "WithAppIcons") {
			t.Errorf("complete icon map should not warn, got %q", logs.String())
		}
	})
}

func TestWithAppIconsFeedsPWAManifest(t *testing.T) {
	ds := newAppIconHost(t,
		WithAppIcons(testAppIcons(t)),
		WithPWA(PWAConfig{}),
	)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/manifest.webmanifest", nil))
	if w.Code != 200 {
		t.Fatalf("expected 200 manifest, got %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`/__gofastr/icons/icon-192.png`,
		`/__gofastr/icons/icon-512.png`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("manifest missing icon %s, got:\n%s", want, body)
		}
	}
}

func TestWithAppIconsDoesNotOverrideExplicitPWAIcons(t *testing.T) {
	ds := newAppIconHost(t,
		WithPWA(PWAConfig{Icons: []PWAIcon{{Src: "/static/mine-192.png", Sizes: "192x192", Type: "image/png"}}}),
		WithAppIcons(testAppIcons(t)),
	)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/manifest.webmanifest", nil))
	body := w.Body.String()
	if !strings.Contains(body, "/static/mine-192.png") {
		t.Errorf("explicit PWA icons must win, got:\n%s", body)
	}
	if strings.Contains(body, "/__gofastr/icons/") {
		t.Errorf("app icons must not be injected when explicit icons exist:\n%s", body)
	}
}
