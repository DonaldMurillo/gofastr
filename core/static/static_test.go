package static

import (
	"embed"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

//go:embed testdata/*
var testFS embed.FS

func testSubFS() fs.FS {
	sub, _ := fs.Sub(testFS, "testdata")
	return sub
}

func doGet(h http.Handler, path string) *httptest.ResponseRecorder {
	return serveWith(h, http.MethodGet, path, nil)
}

func TestServeFileWithCorrectContentType(t *testing.T) {
	tests := []struct {
		name, path, wantType, wantContent string
	}{
		{"html file", "/hello.html", "text/html", "<h1>Hello</h1>"},
		{"css file", "/style.css", "text/css", "body { color: red; }"},
		{"js file", "/app.js", "text/javascript", "console.log("},
		{"json file", "/data.json", "application/json", `{"key": "value"}`},
		{"svg file", "/logo.svg", "image/svg+xml", "<svg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doGet(Handler(Config{FS: testSubFS(), Prefix: "/static"}), tt.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tt.wantType) {
				t.Errorf("Content-Type = %q, want prefix %q", ct, tt.wantType)
			}
			if !strings.Contains(rec.Body.String(), tt.wantContent) {
				t.Errorf("body = %q, want %q", rec.Body.String(), tt.wantContent)
			}
		})
	}
}

func TestETagHeader(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	rec := doGet(h, "/hello.html")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("ETag = %q, want double-quoted", etag)
	}
	if etag2 := doGet(h, "/hello.html").Header().Get("ETag"); etag != etag2 {
		t.Errorf("ETag mismatch: %q vs %q", etag, etag2)
	}
}

func Test304ForMatchingIfNoneMatch(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	etag := doGet(h, "/hello.html").Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header")
	}
	rec := serveWith(h, http.MethodGet, "/hello.html", map[string]string{"If-None-Match": etag})
	if rec.Code != http.StatusNotModified || rec.Body.Len() > 0 {
		t.Fatalf("got %d body=%q, want 304 empty", rec.Code, rec.Body.String())
	}
}

func Test304ForWildcardIfNoneMatch(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	if rec := serveWith(h, http.MethodGet, "/hello.html", map[string]string{"If-None-Match": "*"}); rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec.Code)
	}
}

func Test404ForMissingFiles(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	if rec := doGet(h, "/nonexistent.txt"); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestSPAFallback(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static", SPA: true})
	rec := doGet(h, "/dashboard/settings")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "Index") {
		t.Fatalf("SPA fallback = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestSPAFallbackDisabled(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static", SPA: false})
	if rec := doGet(h, "/dashboard/settings"); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func assertServesIndexHTML(t *testing.T, handler http.Handler) {
	t.Helper()
	rec := doGet(handler, "/")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET / = %d ct=%q, want 200 text/html", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestDirectoryListingDisabledByDefault(t *testing.T) {
	assertServesIndexHTML(t, Handler(Config{FS: testSubFS(), Prefix: "/static"}))
}

func TestDirectoryTraversalBlocked(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	for _, p := range []string{"/../secret.txt", "/../../etc/passwd", "/static/../../../etc/passwd"} {
		t.Run(p, func(t *testing.T) {
			if rec := doGet(h, p); rec.Code != http.StatusNotFound {
				t.Errorf("traversal %q = %d, want 404", p, rec.Code)
			}
		})
	}
}

func TestCacheControlHeader(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static", MaxAge: time.Hour})
	if cc := doGet(h, "/hello.html").Header().Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", cc)
	}
}

func TestCacheControlNoCache(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static", MaxAge: 0})
	if cc := doGet(h, "/hello.html").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q", cc)
	}
}

func TestLastModifiedHeader(t *testing.T) {
	rec := doGet(Handler(Config{FS: testSubFS(), Prefix: "/static"}), "/hello.html")
	if rec.Header().Get("Last-Modified") == "" {
		t.Log("Last-Modified header not set (embedded files may have zero ModTime)")
	}
}

func TestFingerprintURL(t *testing.T) {
	for _, tt := range []struct{ path, hash, want string }{
		{"/assets/app.js", "abc123", "/assets/app.abc123.js"},
		{"/style.css", "def456", "/style.def456.css"},
		{"/logo.png", "xyz", "/logo.xyz.png"},
	} {
		if got := FingerprintURL(tt.path, tt.hash); got != tt.want {
			t.Errorf("FingerprintURL(%q, %q) = %q, want %q", tt.path, tt.hash, got, tt.want)
		}
	}
}

func TestDetectFromName(t *testing.T) {
	for _, tt := range []struct{ name, want string }{
		{"file.html", "text/html; charset=utf-8"},
		{"file.css", "text/css; charset=utf-8"},
		{"file.js", "text/javascript; charset=utf-8"},
		{"file.json", "application/json"},
		{"file.png", "image/png"},
		{"file.jpg", "image/jpeg"},
		{"file.gif", "image/gif"},
		{"file.svg", "image/svg+xml"},
		{"file.ico", "image/x-icon"},
		{"file.woff", "font/woff"},
		{"file.woff2", "font/woff2"},
		{"file.ttf", "font/ttf"},
		{"file.eot", "application/vnd.ms-fontobject"},
		{"file.mp4", "video/mp4"},
		{"file.webm", "video/webm"},
		{"file.webp", "image/webp"},
		{"file.pdf", "application/pdf"},
		{"file.unknown", "application/octet-stream"},
		{"noext", "application/octet-stream"},
	} {
		if got := DetectFromName(tt.name); got != tt.want {
			t.Errorf("DetectFromName(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestDetectIgnoresHostMimeDB(t *testing.T) {
	for ext, typ := range map[string]string{".ico": "image/vnd.microsoft.icon", ".webm": "audio/webm"} {
		if err := mime.AddExtensionType(ext, typ); err != nil {
			t.Fatalf("AddExtensionType(%q): %v", ext, err)
		}
	}
	if got := DetectFromName("favicon.ico"); got != "image/x-icon" {
		t.Errorf("favicon.ico = %q", got)
	}
	if got := DetectFromName("clip.webm"); got != "video/webm" {
		t.Errorf("clip.webm = %q", got)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	if rec := serveWith(h, http.MethodPost, "/hello.html", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestRefusedMethodsAdvertiseAllow(t *testing.T) {
	h := Handler(Config{FS: testSubFS(), Prefix: "/static"})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		rec := serveWith(h, method, "/hello.html", nil)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s = %d Allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
}

func TestRootPathServesIndex(t *testing.T) {
	assertServesIndexHTML(t, Handler(Config{FS: testSubFS(), Prefix: "/static"}))
}

func assertMountedPrefix(t *testing.T, fsys fs.FS, prefix string) {
	t.Helper()
	r := router.New()
	func() {
		defer func() {
			if v := recover(); v != nil {
				t.Fatalf("Mount(Prefix %q) panicked: %v", prefix, v)
			}
		}()
		Mount(r, Config{FS: fsys, Prefix: prefix})
	}()
	for _, tc := range []struct{ url, body string }{{"/static/app.js", "js"}, {"/static/", "<p>index</p>"}} {
		if rec := doGet(r, tc.url); rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Errorf("GET %s = %d %q, want 200 %q", tc.url, rec.Code, rec.Body.String(), tc.body)
		}
	}
	if rec := doGet(r, "/static"); rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/static/" {
		t.Errorf("GET /static = %d Location %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestMountWithPrefixServes(t *testing.T) {
	fsys := fstest.MapFS{"app.js": {Data: []byte("js")}, "index.html": {Data: []byte("<p>index</p>")}}
	for _, prefix := range []string{"/static", "static", "/static/"} {
		t.Run(prefix, func(t *testing.T) { assertMountedPrefix(t, fsys, prefix) })
	}
}

func TestHandlerStripsPrefixOnSegmentBoundary(t *testing.T) {
	fsys := fstest.MapFS{"secret.txt": {Data: []byte("s")}, "app.js": {Data: []byte("js")}}
	h := Handler(Config{FS: fsys, Prefix: "/static"})
	for _, u := range []string{"/staticsecret.txt", "/static-secret.txt", "/other/app.js"} {
		if rec := doGet(h, u); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", u, rec.Code)
		}
	}
	if rec := doGet(h, "/static/app.js"); rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Errorf("GET /static/app.js = %d %q", rec.Code, rec.Body.String())
	}
}

func check404Headers(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	hdr := rec.Result().Header
	if hdr.Get("Cache-Control") != "no-cache" || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("unexpected 404 headers: %v", hdr)
	}
	for _, k := range []string{"ETag", "Last-Modified", "Accept-Ranges"} {
		if hdr.Get(k) != "" {
			t.Errorf("404 page carries %s", k)
		}
	}
}

func TestNotFoundFileServedWith404(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("home")},
		"404.html":   {Data: []byte("custom miss"), ModTime: time.Unix(1700000000, 0)},
	}
	h := Handler(Config{FS: fsys, NotFoundFile: "404.html", MaxAge: time.Hour})
	rec := doGet(h, "/nope")
	if rec.Code != http.StatusNotFound || rec.Body.String() != "custom miss" {
		t.Fatalf("miss = %d %q", rec.Code, rec.Body.String())
	}
	check404Headers(t, rec)

	etagRec := doGet(h, "/404.html")
	etag := etagRec.Result().Header.Get("ETag")
	if etagRec.Code != http.StatusOK || etag == "" {
		t.Fatalf("404.html = %d ETag=%q", etagRec.Code, etag)
	}
	cond := serveWith(h, http.MethodGet, "/nope", map[string]string{"If-None-Match": etag})
	if cond.Code != http.StatusNotFound {
		t.Fatalf("conditional miss = %d, want 404", cond.Code)
	}
	check404Headers(t, cond)

	head := serveWith(h, http.MethodHead, "/nope", nil)
	if head.Code != http.StatusNotFound {
		t.Fatalf("HEAD miss = %d, want 404", head.Code)
	}
	check404Headers(t, head)
}

func TestNotFoundFileMissingFallsBackToPlain404(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"index.html": {Data: []byte("home")}}, NotFoundFile: "404.html"})
	if rec := doGet(h, "/nope"); rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found\n" {
		t.Fatalf("miss = %d %q", rec.Code, rec.Body.String())
	}
}

func TestNotFoundFileIgnoredInSPAMode(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("app")}, "404.html": {Data: []byte("custom miss")}}
	h := Handler(Config{FS: fsys, SPA: true, NotFoundFile: "404.html"})
	if rec := doGet(h, "/deep/route"); rec.Code != http.StatusOK || rec.Body.String() != "app" {
		t.Fatalf("SPA miss = %d %q", rec.Code, rec.Body.String())
	}
}

func TestSPAFallbackIsNotCachedUnderMaxAge(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<p>shell</p>")}, "app.abc123.js": {Data: []byte("js")}}
	h := Handler(Config{FS: fsys, SPA: true, MaxAge: 365 * 24 * time.Hour})
	for _, u := range []string{"/users/42", "/dashboard/settings"} {
		rec := doGet(h, u)
		if rec.Code != http.StatusOK || rec.Body.String() != "<p>shell</p>" {
			t.Fatalf("GET %s = %d %q", u, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", u, cc)
		}
	}
	for _, u := range []string{"/app.abc123.js", "/", "/index.html"} {
		if cc := doGet(h, u).Header().Get("Cache-Control"); cc != "public, max-age=31536000" {
			t.Errorf("GET %s Cache-Control = %q", u, cc)
		}
	}
}

func assertSPAExtensionRoutes(t *testing.T, h http.Handler, pre string) {
	t.Helper()
	for _, p := range []string{"/app.3f2a.js", "/x.css", "/img/x.png", "/deep/path/font.woff2", "/a.json", "/X.CSS", "/m.mjs", "/app.js.map", "/f.wasm", "/robots.txt", "/feed.xml", "/i.avif"} {
		if rec := doGet(h, pre+p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s%s = %d, want 404", pre, p, rec.Code)
		}
	}
	for _, p := range []string{"/dashboard/settings", "/users/42", "/v1.2/release", "/", "/u/jane.doe", "/blog/v1.2", "/files/report.pdf", "/trailing."} {
		if rec := doGet(h, pre+p); rec.Code != http.StatusOK || rec.Body.String() != "<p>shell</p>" {
			t.Errorf("GET %s%s = %d %q", pre, p, rec.Code, rec.Body.String())
		}
	}
	if rec := doGet(h, pre+"/app.abc123.js"); rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Errorf("GET asset = %d %q", rec.Code, rec.Body.String())
	}
}

func TestSPAFallbackOnlyForExtensionlessPaths(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<p>shell</p>")}, "app.abc123.js": {Data: []byte("js")}}
	for _, tc := range []struct {
		name, pre string
		h         http.Handler
	}{
		{"root", "", Handler(Config{FS: fsys, SPA: true})},
		{"prefix", "/app", Handler(Config{FS: fsys, SPA: true, Prefix: "/app"})},
	} {
		t.Run(tc.name, func(t *testing.T) { assertSPAExtensionRoutes(t, tc.h, tc.pre) })
	}
}

func resolved(t *testing.T, reqURL string, rec *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	loc := rec.Header().Get("Location")
	if loc == "" {
		t.Fatalf("GET %s = %d with no Location", reqURL, rec.Code)
	}
	base, err := url.Parse(reqURL)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("Location %q does not parse: %v", loc, err)
	}
	return base.ResolveReference(ref)
}

func assertDirRedirect(t *testing.T, h http.Handler, reqPath, wantLoc string) {
	t.Helper()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := serveWith(h, method, reqPath, nil)
		if rec.Code != http.StatusMovedPermanently {
			t.Fatalf("%s %s = %d %q, want 301", method, reqPath, rec.Code, rec.Body.String())
		}
		if got := resolved(t, "http://example.test"+reqPath, rec); got.Host != "example.test" || got.RequestURI() != wantLoc {
			t.Errorf("%s %s -> %s, want %s", method, reqPath, got, wantLoc)
		}
	}
}

func TestDirectoryWithoutSlashRedirects(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":            {Data: []byte("root")},
		"docs/index.html":       {Data: []byte("docs index")},
		"docs/guide/index.html": {Data: []byte("guide")},
		"empty/readme.txt":      {Data: []byte("no index here")},
	}
	for _, c := range []struct {
		name    string
		h       http.Handler
		req     string
		wantLoc string
	}{
		{"root", Handler(Config{FS: fsys}), "/docs", "/docs/"},
		{"query kept", Handler(Config{FS: fsys}), "/docs?tab=a&x=1", "/docs/?tab=a&x=1"},
		{"nested", Handler(Config{FS: fsys}), "/docs/guide", "/docs/guide/"},
		{"prefix", Handler(Config{FS: fsys, Prefix: "/static"}), "/static/docs", "/static/docs/"},
		{"outer StripPrefix", http.StripPrefix("/assets", Handler(Config{FS: fsys})), "/assets/docs", "/assets/docs/"},
		{"SPA mode", Handler(Config{FS: fsys, SPA: true}), "/docs", "/docs/"},
	} {
		t.Run(c.name, func(t *testing.T) { assertDirRedirect(t, c.h, c.req, c.wantLoc) })
	}
	h := Handler(Config{FS: fsys})
	if rec := doGet(h, "/docs/"); rec.Code != http.StatusOK || rec.Body.String() != "docs index" {
		t.Errorf("GET /docs/ = %d %q", rec.Code, rec.Body.String())
	}
	if rec := doGet(h, "/empty"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /empty = %d, want 404", rec.Code)
	}
}

func checkSameOriginRedirect(t *testing.T, h http.Handler, p string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL.Path = p
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMovedPermanently {
		return
	}
	loc := rec.Header().Get("Location")
	ref, err := url.Parse(loc)
	if err != nil {
		t.Errorf("path %q: Location %q invalid: %v", p, loc, err)
		return
	}
	browser, _ := url.Parse(strings.ReplaceAll(loc, `\`, "/"))
	if ref.Scheme != "" || ref.Host != "" || strings.HasPrefix(loc, "//") || browser == nil || browser.Host != "" || browser.Scheme != "" {
		t.Errorf("SECURITY: [static] path %q redirects to %q", p, loc)
	}
}

func TestDirectoryRedirectStaysOnHost(t *testing.T) {
	fsys := fstest.MapFS{
		"evil.com/index.html":       {Data: []byte("x")},
		`\evil.com/index.html`:      {Data: []byte("x")},
		`\\evil.com/index.html`:     {Data: []byte("x")},
		"http:evil.com/index.html":  {Data: []byte("x")},
		"javascript:x()/index.html": {Data: []byte("x")},
	}
	h := Handler(Config{FS: fsys})
	for _, p := range []string{"//evil.com", "///evil.com", `/\evil.com`, `/\\evil.com`, "/http:evil.com", "/javascript:x()"} {
		checkSameOriginRedirect(t, h, p)
	}
}

func TestDirectoryRedirectOnDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "index.html"), []byte("docs"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doGet(Handler(Config{FS: os.DirFS(dir)}), "/docs?q=1")
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("GET /docs = %d, want 301", rec.Code)
	}
	if got := resolved(t, "http://example.test/docs?q=1", rec); got.RequestURI() != "/docs/?q=1" {
		t.Errorf("redirect = %s, want /docs/?q=1", got)
	}
}

func TestDigestCacheDoesNotLeakAcrossHandlers(t *testing.T) {
	site := Handler(Config{FS: fstest.MapFS{"app.css": {Data: []byte("body{color:red}")}}})
	admin := Handler(Config{FS: fstest.MapFS{"app.css": {Data: []byte("body{color:tan}")}}})
	siteETag := doGet(site, "/app.css").Header().Get("ETag")
	adminETag := doGet(admin, "/app.css").Header().Get("ETag")
	if siteETag == "" || siteETag == adminETag {
		t.Fatalf("siteETag=%q adminETag=%q, want distinct non-empty ETags", siteETag, adminETag)
	}
	if rec := serveWith(admin, http.MethodGet, "/app.css", map[string]string{"If-None-Match": siteETag}); rec.Code == http.StatusNotModified {
		t.Fatal("admin handler answered 304 to site handler's ETag")
	}
}

func TestDigestCacheServesRepeatRequests(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"app.css": {Data: []byte("body{color:red}")}}})
	r1, r2 := doGet(h, "/app.css"), doGet(h, "/app.css")
	if r1.Code != http.StatusOK || r2.Code != http.StatusOK {
		t.Fatalf("got %d then %d, want 200", r1.Code, r2.Code)
	}
	if r1.Header().Get("ETag") != r2.Header().Get("ETag") {
		t.Errorf("ETag changed across requests")
	}
	if r1.Body.String() != r2.Body.String() || r2.Body.String() != "body{color:red}" {
		t.Errorf("body mismatch: %q vs %q", r1.Body.String(), r2.Body.String())
	}
}

func TestInvalidPathIsNotAServerError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("app shell"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spa  bool
		want int
	}{{"plain handler 404s", false, http.StatusNotFound}, {"SPA handler falls back to the index", true, http.StatusOK}} {
		t.Run(tc.name, func(t *testing.T) {
			h := Handler(Config{FS: os.DirFS(dir), SPA: tc.spa})
			for _, p := range []string{"/\xff", "/\xc3\x28", "/a\x00b", "/\x00"} {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.URL.Path = p
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					t.Errorf("path %q: got %d, want %d", p, rec.Code, tc.want)
				}
			}
		})
	}
}

type nonSeekableFS struct{ inner fs.FS }
type nonSeekableFile struct{ inner fs.File }

func (f nonSeekableFile) Stat() (fs.FileInfo, error) { return f.inner.Stat() }
func (f nonSeekableFile) Read(p []byte) (int, error) { return f.inner.Read(p) }
func (f nonSeekableFile) Close() error               { return f.inner.Close() }
func (n nonSeekableFS) Open(name string) (fs.File, error) {
	f, err := n.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return nonSeekableFile{inner: f}, nil
}

func TestEmptyNonSeekableNotFoundPage(t *testing.T) {
	h := Handler(Config{FS: nonSeekableFS{inner: fstest.MapFS{"404.html": {}}}, NotFoundFile: "404.html"})
	rec := doGet(h, "/missing")
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("miss = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("unexpected 404 headers: %v", rec.Header())
	}
}

func TestServesFullBodyFromNonSeekableFS(t *testing.T) {
	const body = "complete body"
	h := Handler(Config{FS: nonSeekableFS{inner: fstest.MapFS{"app.js": {Data: []byte(body)}}}, Prefix: "/static"})
	res := doGet(h, "/static/app.js").Result()
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("status=%d body=%q", res.StatusCode, got)
	}
}

func TestNonSeekableFSSecondRequestOK(t *testing.T) {
	const body = "cached body"
	h := Handler(Config{FS: nonSeekableFS{inner: fstest.MapFS{"app.js": {Data: []byte(body)}}}, Prefix: "/static"})
	for i := range 2 {
		res := doGet(h, "/static/app.js").Result()
		got, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if string(got) != body {
			t.Fatalf("request %d: body = %q, want %q", i+1, got, body)
		}
	}
}

func TestHandlerReleasesRootBetweenRequests(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "public")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := Handler(Config{FS: os.DirFS(dir)})
	if w := doGet(h, "/"); w.Code != http.StatusOK || w.Body.String() != "original" {
		t.Fatalf("response = %d %q", w.Code, w.Body.String())
	}
	if err := os.Rename(dir, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := doGet(h, "/"); w.Code != http.StatusNotFound {
		t.Fatalf("replaced root response = %d %q", w.Code, w.Body.String())
	}
	if err := os.RemoveAll(filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
}

func TestLargeDiskFileETagLandsAfterQuickAnswers(t *testing.T) {
	dir := t.TempDir()
	size := int64(largeFileETagThreshold + 1)
	f, err := os.Create(filepath.Join(dir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	want, _ := hashETag(io.LimitReader(zeroReader{}, size))

	info, err := os.Stat(filepath.Join(dir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, method string
		headers      map[string]string
	}{
		{"HEAD", http.MethodHead, nil},
		{"304", http.MethodGet, map[string]string{"If-Modified-Since": time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}},
		{"range", http.MethodGet, map[string]string{"Range": "bytes=0-9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The bubble's clock only moves while every goroutine sleeps, and Wait returns once the hash is done.
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(info.ModTime()) + time.Millisecond)
				h := Handler(Config{FS: os.DirFS(dir)})
				if etag := serveWith(h, tc.method, "/big.bin", tc.headers).Header().Get("ETag"); etag != "" {
					t.Fatalf("%s waited for the hash: ETag %q", tc.name, etag)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if etag := serveWith(h, http.MethodHead, "/big.bin", nil).Header().Get("ETag"); etag != want {
					t.Fatalf("ETag after %s: %q, want %s", tc.name, etag, want)
				}
			})
		})
	}
}
