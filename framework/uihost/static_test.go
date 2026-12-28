package uihost

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
)

//go:embed testdata/staticfs
var embedStaticRoot embed.FS

func wantNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustUnmarshalJSON(t *testing.T, data []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, truncate(string(data), 400))
	}
}

func wantMapValues(t *testing.T, m, want map[string]any) {
	t.Helper()
	for k, v := range want {
		wantEqual(t, m[k], v, k)
	}
}

func wantPrefix(t *testing.T, got, prefix, label string) {
	t.Helper()
	if !strings.HasPrefix(got, prefix) {
		t.Errorf("%s = %q, want prefix %q", label, truncate(got, 200), prefix)
	}
}

func wantNot200(t *testing.T, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	if rec.Code == http.StatusOK {
		t.Errorf("%s returned 200, want non-200", label)
	}
}

func newStaticServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func newStaticDirHost(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	staticWriteFile(t, filepath.Join(dir, "nav.js"), "console.log('nav v2')")
	return newStaticServer(t, newTestHost(map[string]component.Component{"/": htmlComp("home")}, WithStaticDir(dir)))
}

func newStaticFSHost(fsys fs.FS) *UIHost {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	ds.SetStaticFS(fsys)
	return ds
}

func staticWriteFile(t *testing.T, path, body string) {
	t.Helper()
	wantNoErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	wantNoErr(t, os.WriteFile(path, []byte(body), 0o644))
}

func staticSymlink(t *testing.T, target, link string) {
	t.Helper()
	wantNoErr(t, os.Symlink(target, link))
}

func getStatic(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Get(url)
	wantNoErr(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func readStatic(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	resp := getStatic(t, url)
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

type nonSeekingStaticFS struct{ fs.FS }

func (s nonSeekingStaticFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return struct{ fs.File }{f}, nil
}

func serveWithETag(ds *UIHost, method, target string, headers http.Header, etag string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	if etag != "" {
		rec.Header().Set("ETag", etag)
	}
	ds.ServeHTTP(rec, req)
	return rec
}

func wantNotModifiedEmpty(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rec, http.StatusNotModified)
	wantEqual(t, rec.Body.Len(), 0, label+" body len")
}

// --- Static caching, non-seeking streams, and HTTP preconditions ---

func TestDevServesStaticWithNoStore(t *testing.T) {
	server := newStaticDirHost(t)
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	_, body, hdr := readStatic(t, server.URL+"/nav.js")
	wantEqual(t, hdr.Get("Cache-Control"), "no-store", "Cache-Control")
	wantEqual(t, body, "console.log('nav v2')", "body")
}

func TestDevServesStaticFSWithNoStore(t *testing.T) {
	server := newStaticServer(t, newStaticFSHost(fstest.MapFS{"app.css": {Data: []byte("body{margin:0}")}}))
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	_, body, hdr := readStatic(t, server.URL+"/app.css")
	wantEqual(t, hdr.Get("Cache-Control"), "no-store", "Cache-Control")
	wantEqual(t, body, "body{margin:0}", "body")
}

func TestStaticFSNonSeekingFile(t *testing.T) {
	const body = "body{margin:0}"
	modified := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	modHTTP := modified.Format(http.TimeFormat)
	fsys := fstest.MapFS{"app.css": {Data: []byte(body), ModTime: modified}, "asset": {Data: []byte(body), ModTime: modified}}
	ds := newStaticFSHost(nonSeekingStaticFS{fsys})

	for _, tc := range []struct {
		name, method, target, wantBody, wantType string
		hdrs                                     []string
	}{
		{"get", http.MethodGet, "/app.css", body, "text/css; charset=utf-8", nil},
		{"extensionless", http.MethodGet, "/asset", body, "application/octet-stream", nil},
		{"range", http.MethodGet, "/app.css", body, "text/css; charset=utf-8", []string{"Range", "bytes=0-3"}},
		{"head", http.MethodHead, "/app.css", "", "text/css; charset=utf-8", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(ds, tc.method, tc.target, tc.hdrs...)
			wantStatus(t, rec, http.StatusOK)
			wantEqual(t, rec.Body.String(), tc.wantBody, "body")
			wantHeader(t, rec, "Content-Length", strconv.Itoa(len(body)))
			wantHeader(t, rec, "Content-Type", tc.wantType)
			wantHeader(t, rec, "Accept-Ranges", "")
		})
	}

	wantHeader(t, get(ds, "/app.css"), "Last-Modified", modHTTP)
	wantNotModifiedEmpty(t, "non-seeking conditional", get(ds, "/app.css", "If-Modified-Since", modHTTP))
	if serve(ds, http.MethodPost, "/app.css", "If-Modified-Since", modHTTP).Code == http.StatusNotModified {
		t.Fatalf("POST with If-Modified-Since answered 304")
	}
	wantStatus(t, serve(ds, http.MethodPost, "/app.css", "If-None-Match", "*"), http.StatusPreconditionFailed)
	wantNotModifiedEmpty(t, "non-seeking If-None-Match *", get(ds, "/app.css", "If-None-Match", "*"))

	ds.SetStaticFS(fsys)
	rec := get(ds, "/app.css", "Range", "bytes=0-3")
	wantStatus(t, rec, http.StatusPartialContent)
	wantEqual(t, rec.Body.String(), "body", "seekable range")
	wantNotModifiedEmpty(t, "seekable conditional", get(ds, "/app.css", "Range", "bytes=0-3", "If-Modified-Since", modHTTP))
}

type staticPrecCase struct {
	name, method string
	headers      http.Header
	want         int
	etag         string
}

func TestStaticFSPreconditionParity(t *testing.T) {
	modified := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	fsys := fstest.MapFS{"app.css": {Data: []byte("body{margin:0}"), ModTime: modified}}
	seekable, stream := newStaticFSHost(fsys), newStaticFSHost(nonSeekingStaticFS{fsys})
	before, after := modified.Add(-24*time.Hour).Format(http.TimeFormat), modified.Add(24*time.Hour).Format(http.TimeFormat)

	for _, tc := range []staticPrecCase{
		{"if-match stale", http.MethodGet, http.Header{"If-Match": {`"stale"`}}, http.StatusPreconditionFailed, ""},
		{"if-match star", http.MethodGet, http.Header{"If-Match": {"*"}}, http.StatusOK, ""},
		{"if-match list with star", http.MethodGet, http.Header{"If-Match": {`"a", *`}}, http.StatusOK, ""},
		{"if-match malformed before star", http.MethodGet, http.Header{"If-Match": {"junk, *"}}, http.StatusPreconditionFailed, ""},
		{"unmodified-since before", http.MethodGet, http.Header{"If-Unmodified-Since": {before}}, http.StatusPreconditionFailed, ""},
		{"unmodified-since before head", http.MethodHead, http.Header{"If-Unmodified-Since": {before}}, http.StatusPreconditionFailed, ""},
		{"unmodified-since after", http.MethodGet, http.Header{"If-Unmodified-Since": {after}}, http.StatusOK, ""},
		{"unmodified-since bad date", http.MethodGet, http.Header{"If-Unmodified-Since": {"yesterday"}}, http.StatusOK, ""},
		{"if-match star beats unmodified-since", http.MethodGet, http.Header{"If-Match": {"*"}, "If-Unmodified-Since": {before}}, http.StatusOK, ""},
		{"if-match stale beats none-match star", http.MethodGet, http.Header{"If-Match": {`"stale"`}, "If-None-Match": {"*"}}, http.StatusPreconditionFailed, ""},
		{"unmodified-since beats none-match star", http.MethodGet, http.Header{"If-Unmodified-Since": {before}, "If-None-Match": {"*"}}, http.StatusPreconditionFailed, ""},
		{"unmodified-since beats modified-since", http.MethodGet, http.Header{"If-Unmodified-Since": {before}, "If-Modified-Since": {after}}, http.StatusPreconditionFailed, ""},
		{"none-match list with star", http.MethodGet, http.Header{"If-None-Match": {`"a", *`}}, http.StatusNotModified, ""},
		{"post if-match stale", http.MethodPost, http.Header{"If-Match": {`"stale"`}}, http.StatusPreconditionFailed, ""},
		{"post if-match star", http.MethodPost, http.Header{"If-Match": {"*"}}, http.StatusOK, ""},
		{"if-match response etag", http.MethodGet, http.Header{"If-Match": {`"a", "v1"`}}, http.StatusOK, `"v1"`},
		{"if-match weak response etag", http.MethodGet, http.Header{"If-Match": {`W/"v1"`}}, http.StatusPreconditionFailed, `W/"v1"`},
		{"none-match response etag", http.MethodGet, http.Header{"If-None-Match": {`"v1"`}}, http.StatusNotModified, `"v1"`},
		{"none-match weak response etag", http.MethodGet, http.Header{"If-None-Match": {`W/"v1"`}}, http.StatusNotModified, `"v1"`},
		{"none-match other etag", http.MethodGet, http.Header{"If-None-Match": {`"v2"`}}, http.StatusOK, `"v1"`},
		{"post none-match response etag", http.MethodPost, http.Header{"If-None-Match": {`"v1"`}}, http.StatusPreconditionFailed, `"v1"`},
		{"if-match response etag beats unmodified-since", http.MethodGet, http.Header{"If-Match": {`"v1"`}, "If-Unmodified-Since": {before}}, http.StatusOK, `"v1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seek, str := serveWithETag(seekable, tc.method, "/app.css", tc.headers, tc.etag), serveWithETag(stream, tc.method, "/app.css", tc.headers, tc.etag)
			wantStatus(t, seek, tc.want)
			wantEqual(t, str.Code, seek.Code, "stream status")
			wantEqual(t, str.Body.String(), seek.Body.String(), "stream body")
		})
	}
}

func TestStaticPreconditionSplitHeadersParity(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	modified := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	fsys := fstest.MapFS{"app.css": {Data: []byte("body{margin:0}"), ModTime: modified}}
	dir := t.TempDir()
	diskPath := filepath.Join(dir, "app.css")
	staticWriteFile(t, diskPath, "body{margin:0}")
	wantNoErr(t, os.Chtimes(diskPath, modified, modified))

	targets := []struct {
		label, target string
		ds            *UIHost
	}{
		{"fs-seekable", "/app.css", newStaticFSHost(fsys)},
		{"fs-seekable-versioned", "/app.css?v=abc", newStaticFSHost(fsys)},
		{"fs-stream", "/app.css", newStaticFSHost(nonSeekingStaticFS{fsys})},
		{"dir", "/app.css", New(app.NewApp("static-split-dir-test"), WithStaticDir(dir))},
	}
	before := modified.Add(-24 * time.Hour).Format(http.TimeFormat)
	for _, tc := range []staticPrecCase{
		{"if-match split match", http.MethodGet, http.Header{"If-Match": {`"other"`, `"v1"`}}, http.StatusOK, `"v1"`},
		{"if-match blank then stale", http.MethodGet, http.Header{"If-Match": {"", `"stale"`}}, http.StatusPreconditionFailed, `"v1"`},
		{"if-match split wildcard", http.MethodGet, http.Header{"If-Match": {`"a"`, "*"}}, http.StatusOK, ""},
		{"if-match malformed then wildcard", http.MethodGet, http.Header{"If-Match": {"junk", "*"}}, http.StatusPreconditionFailed, ""},
		{"if-match split beats unmodified-since", http.MethodGet, http.Header{"If-Match": {`"other"`, `"v1"`}, "If-Unmodified-Since": {before}}, http.StatusOK, `"v1"`},
		{"if-match all blank", http.MethodGet, http.Header{"If-Match": {"", ""}}, http.StatusOK, `"v1"`},
		{"if-none-match split match", http.MethodGet, http.Header{"If-None-Match": {`"other"`, `"v1"`}}, http.StatusNotModified, `"v1"`},
		{"if-none-match split weak match", http.MethodGet, http.Header{"If-None-Match": {`"other"`, `W/"v1"`}}, http.StatusNotModified, `"v1"`},
		{"if-none-match blank then match", http.MethodGet, http.Header{"If-None-Match": {"", `"v1"`}}, http.StatusNotModified, `"v1"`},
		{"if-none-match split wildcard", http.MethodGet, http.Header{"If-None-Match": {`"a"`, "*"}}, http.StatusNotModified, ""},
		{"post if-none-match split match", http.MethodPost, http.Header{"If-None-Match": {`"other"`, `"v1"`}}, http.StatusPreconditionFailed, `"v1"`},
		{"post if-none-match split wildcard", http.MethodPost, http.Header{"If-None-Match": {`"a"`, "*"}}, http.StatusPreconditionFailed, ""},
		{"if-none-match all blank", http.MethodGet, http.Header{"If-None-Match": {"", ""}}, http.StatusOK, `"v1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tgt := range targets {
				wantEqual(t, serveWithETag(tgt.ds, tc.method, tgt.target, tc.headers, tc.etag).Code, tc.want, tgt.label)
			}
		})
	}
}

func TestProdStaticSetsNoCacheControl(t *testing.T) {
	server := newStaticDirHost(t)
	t.Run("dev flag off", func(t *testing.T) {
		t.Setenv("GOFASTR_DEV", "0")
		wantEqual(t, getStatic(t, server.URL+"/nav.js").Header.Get("Cache-Control"), "", "non-dev Cache-Control")
	})
	t.Run("production env wins", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "production")
		t.Setenv("GOFASTR_DEV", "1")
		wantEqual(t, getStatic(t, server.URL+"/nav.js").Header.Get("Cache-Control"), "", "production Cache-Control")
	})
}

// --- Static dotfiles, directories, and symlink confinement ---

func assertStaticDotfilePolicy(t *testing.T, ds *UIHost, refused, served []string) {
	t.Helper()
	for _, p := range refused {
		wantNot200(t, get(ds, p), "SECURITY: [static] GET "+p)
		wantEqual(t, ds.resolvesStaticOrScreen(httptest.NewRequest(http.MethodGet, p, nil)), false, "resolves("+p+")")
	}
	for _, p := range served {
		wantStatus(t, get(ds, p), http.StatusOK)
	}
}

func TestStaticRefusesDotfiles(t *testing.T) {
	files := map[string]string{
		".env":        "SECRET=1", // not-a-secret: fixture body
		".git/config": "[core]", "assets/.htpasswd": "admin:x", "Web.Config": "<configuration/>",
		".well-known/.hidden": "hidden", ".well-known/security.txt": "Contact: mailto:security@example.com",
		"nav.js": "console.log('nav')", "photo~1.png": "png", ".well-known/k~1.txt": "key",
	}
	refused := []string{"/.env", "/.git/config", "/assets/.htpasswd", "/Web.Config", "/.well-known/.hidden", "/PHOTO~1.PNG", "/.well-known/K~1.TXT"}
	served := []string{"/.well-known/security.txt", "/nav.js", "/photo~1.png", "/.well-known/k~1.txt"}
	dir, mapFS := t.TempDir(), fstest.MapFS{}
	for name, body := range files {
		staticWriteFile(t, filepath.Join(dir, filepath.FromSlash(name)), body)
		mapFS[name] = &fstest.MapFile{Data: []byte(body)}
	}
	for name, ds := range map[string]*UIHost{
		"dir": newTestHost(map[string]component.Component{"/": htmlComp("home")}, WithStaticDir(dir)),
		"fs":  newStaticFSHost(mapFS),
	} {
		t.Run(name, func(t *testing.T) { assertStaticDotfilePolicy(t, ds, refused, served) })
	}
}

func TestStaticFSDirectoryFallsThroughToScreen(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home"), "/docs": htmlComp("docs-screen")})
	ds.SetStaticFS(fstest.MapFS{
		"docs/diagram.png": {Data: []byte("png")}, "docs/internal.json": {Data: []byte("{}")},
		"assets/app.css": {Data: []byte("body{}")}, "assets/nested/x.txt": {Data: []byte("x")},
	})
	wantContains(t, getOK(t, ds, "/docs"), "docs-screen")
	for _, p := range []string{"/assets", "/assets/nested", "/docs/"} {
		rec := get(ds, p)
		if rec.Code == http.StatusMovedPermanently || rec.Header().Get("Location") != "" {
			t.Errorf("GET %s: %d Location=%q; static dir must not redirect", p, rec.Code, rec.Header().Get("Location"))
		}
		wantAbsent(t, rec.Body.String(), "internal.json", "app.css")
	}
	wantEqual(t, getOK(t, ds, "/docs/diagram.png"), "png", "/docs/diagram.png")
	for p, want := range map[string]bool{"/docs": true, "/assets": false, "/assets/app.css": true, "/docs/diagram.png": true} {
		wantEqual(t, ds.resolvesStaticOrScreen(httptest.NewRequest(http.MethodGet, p, nil)), want, "resolves("+p+")")
	}
}

func TestStaticDirSymlinkEscapeRefused(t *testing.T) {
	outside, staticDir := t.TempDir(), t.TempDir()
	staticWriteFile(t, filepath.Join(outside, "leaked.txt"), "TOPSECRET-OUTSIDE-STATIC-ROOT")
	staticSymlink(t, outside, filepath.Join(staticDir, "assets"))
	staticSymlink(t, filepath.Join(outside, "leaked.txt"), filepath.Join(staticDir, "leak.txt"))
	staticWriteFile(t, filepath.Join(staticDir, "real.txt"), "public")
	staticSymlink(t, "real.txt", filepath.Join(staticDir, "link.txt"))

	a := app.NewApp("static-symlink-test")
	a.SetDefaultLayout(chromeTestLayout("main", htmlComp("<header/>"), nil, htmlComp("<footer/>")))
	a.RegisterScreen(app.NewScreen("/screen", htmlComp("home")).WithTitle("S"), nil)
	ds := New(a)
	ds.staticDir = staticDir

	serveDirect := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ds.serveOrRender(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}
	for _, p := range []string{"/assets/leaked.txt", "/leak.txt"} {
		wantAbsent(t, serveDirect(p).Body.String(), "TOPSECRET-OUTSIDE-STATIC-ROOT")
		wantEqual(t, ds.resolvesStaticOrScreen(httptest.NewRequest(http.MethodGet, p, nil)), false, "resolves("+p+")")
		if b := ds.pwaStaticBytes(p); b != nil {
			t.Errorf("SECURITY: [uihost-static-symlink] pwaStaticBytes(%s) leaked %d bytes", p, len(b))
		}
	}
	for _, p := range []string{"/real.txt", "/link.txt"} {
		w := serveDirect(p)
		wantStatus(t, w, http.StatusOK)
		wantEqual(t, w.Body.String(), "public", p)
	}
}

func TestSetStaticFS_DirFSSymlinkEscapeRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows; shape covered by review")
	}
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.css")
	staticWriteFile(t, secret, "body{background:url(OUTSIDE-SECRET)}")
	staticWriteFile(t, filepath.Join(root, "inside.css"), "body{margin:0}")
	staticSymlink(t, secret, filepath.Join(root, "leak.css"))

	server := newStaticServer(t, newStaticFSHost(os.DirFS(root)))
	code, inside, _ := readStatic(t, server.URL+"/inside.css")
	wantEqual(t, code, http.StatusOK, "inside.css status")
	wantEqual(t, inside, "body{margin:0}", "inside.css body")
	if code, leak, _ := readStatic(t, server.URL+"/leak.css"); code == http.StatusOK && leak == "body{background:url(OUTSIDE-SECRET)}" {
		t.Fatalf("SECURITY: [uihost-staticfs-symlink] GET /leak.css streamed OUTSIDE-SECRET")
	}
}

func TestSetStaticFS_EmbedFSKeepsServing(t *testing.T) {
	embedStatic, err := fs.Sub(embedStaticRoot, "testdata/staticfs")
	wantNoErr(t, err)
	code, body, _ := readStatic(t, newStaticServer(t, newStaticFSHost(embedStatic)).URL+"/inside.css")
	wantEqual(t, code, http.StatusOK, "embed inside.css status")
	wantEqual(t, body, "body{margin:0}", "embed inside.css body")
}

// --- Static export render context ---

type slugScreen struct{ slug string }

func (s *slugScreen) SetParams(params map[string]string) { s.slug = params["slug"] }
func (s *slugScreen) Render() render.HTML                { return render.Text("doc " + s.slug) }

func excerpt(page, marker string) string {
	i := strings.Index(page, marker)
	if i < 0 {
		return "(marker absent)"
	}
	return page[i:min(i+80, len(page))]
}

func pathAwareChromeComp() component.Component {
	return fnComp(func(ctx context.Context) render.HTML {
		path, match := "none", "none"
		if r := app.RequestFromContext(ctx); r != nil && r.URL != nil {
			path = r.URL.Path
		}
		if m, ok := app.MatchFromContext(ctx); ok {
			match = m.ScreenID() + " slug=" + m.Param("slug")
		}
		return render.Text("request:" + path + " match:" + match)
	})
}

func newStaticContextApp(name string, chrome component.Component, route string) *app.App {
	a := app.NewApp(name)
	a.SetDefaultLayout(headerLayout("main", chrome))
	a.RegisterScreen(app.NewScreen(route, &slugScreen{}).WithTitle("Doc"), nil)
	return a
}

func TestRenderStaticPageCarriesTheRequestAndMatch(t *testing.T) {
	page, err := New(newStaticContextApp("StaticContext", pathAwareChromeComp(), "/docs/{slug}")).RenderStaticPage(context.Background(), "/docs/guide")
	wantNoErr(t, err)
	wantContains(t, page, "request:/docs/guide", "match:/docs/:slug slug=guide")
}

func TestRenderStaticPageKeepsASuppliedRequestAndMatch(t *testing.T) {
	a := newStaticContextApp("StaticContextSupplied", pathAwareChromeComp(), "/docs/{slug}")
	ctx := app.WithRequest(context.Background(), httptest.NewRequest(http.MethodGet, "/somewhere/else", nil))
	supplied, ok := a.Router.MatchFor("/docs/other")
	if !ok {
		t.Fatal("no match for /docs/other")
	}
	page, err := New(a).RenderStaticPage(app.WithMatch(ctx, supplied), "/docs/guide")
	wantNoErr(t, err)
	wantContains(t, page, "request:/somewhere/else", "match:/docs/:slug slug=other")
}

func TestRenderStaticPageMarksComponentStylesheets(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "static")
	page, err := newTestUIHostFor(st).RenderStaticPage(context.Background(), "/")
	wantNoErr(t, err)
	wantContains(t, page, `href="/__gofastr/comp/`+st.Name()+`.css?v=`, `data-cui-style="`+st.Name()+`" id="cui-css-`+st.Name()+`"`)
}

func TestIsStaticExportReportsExportRenders(t *testing.T) {
	chrome := fnComp(func(ctx context.Context) render.HTML {
		if IsStaticExport(ctx) {
			return render.Text("export:yes")
		}
		return render.Text("export:no")
	})
	host := New(newStaticContextApp("StaticExportFlag", chrome, "/"))
	page, err := host.RenderStaticPage(context.Background(), "/")
	wantNoErr(t, err)
	wantContains(t, page, "export:yes")
	notFound, ok := host.RenderStaticNotFoundPage(context.Background(), "/missing")
	wantEqual(t, ok, true, "RenderStaticNotFoundPage ok")
	wantContains(t, notFound, "export:yes")
	wantContains(t, getOK(t, host, "/"), "export:no")
	wantEqual(t, IsStaticExport(context.Background()), false, "plain context export")
}
