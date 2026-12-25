package uihost

import (
	"bytes"
	"context"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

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
	a.Register("/", htmlComp("<div>hi</div>"), nil)
	return New(a, opts...)
}

func newAssetDirHost(t *testing.T) (*UIHost, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "logo.svg"), []byte("<svg>v1</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := app.NewApp("asset-url-test")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	ds := New(a, WithStaticDir(dir))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	return ds, srv, dir
}

type actScreen struct{}

func (s *actScreen) Render() render.HTML {
	return render.HTML(`<div data-component="act"><button>go</button></div>`)
}
func (s *actScreen) Actions() {
	component.On("click", func(ctx *component.ComponentContext) { _ = ctx })
}

func actionsHost() *UIHost {
	a := app.NewApp("t")
	a.Register("/act", &actScreen{}, nil)
	a.Register("/plain", &testHomeComp{}, nil)
	ds := New(a)
	ds.AutoCompileActions()
	return ds
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func fetchCacheControl(t *testing.T, rawURL string) string {
	t.Helper()
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	resp.Body.Close()
	return resp.Header.Get("Cache-Control")
}

func getWithSession(ds *UIHost, target, token string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
	return serveReq(ds, req)
}

func checkVersionedAsset(t *testing.T, ds *UIHost, path string) {
	t.Helper()
	bare := get(ds, path)
	wantStatus(t, bare, http.StatusOK)
	etag := bare.Header().Get("ETag")
	if etag == "" || bare.Body.Len() == 0 {
		t.Fatalf("bare GET: etag=%q bodyLen=%d, want non-empty", etag, bare.Body.Len())
	}
	wantHeaderContains(t, bare, "Cache-Control", "no-cache")
	wantHeaderContains(t, get(ds, path+"?v="+strings.Trim(etag, `"`)), "Cache-Control", "immutable")
	if cc := get(ds, path+"?v=old-deploy").Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Errorf("stale ?v= must not be immutable: %q", cc)
	}
	notMod := get(ds, path, "If-None-Match", etag)
	wantStatus(t, notMod, http.StatusNotModified)
	wantEqual(t, notMod.Body.Len(), 0, "304 body len")
}

func newSessionScriptHost(t *testing.T) *UIHost {
	t.Helper()
	ds := newTestUIHost()
	ds.App.RegisterScreen(app.NewScreen("/session/:id", &paramJSONComp{}).WithTitle("Session"), nil)
	if err := ds.RegisterDocumentScript("/cap.js", func(path string) bool { return strings.HasPrefix(path, "/session/") }); err != nil {
		t.Fatalf("RegisterDocumentScript: %v", err)
	}
	return ds
}

// App icons

func TestWithAppIconsEmitsHeadLinks(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	wantContains(t, get(ds, "/").Body.String(),
		`<link rel="icon" type="image/png" sizes="32x32" href="/__gofastr/icons/icon-32.png">`,
		`<link rel="icon" type="image/png" sizes="192x192" href="/__gofastr/icons/icon-192.png">`,
		`<link rel="apple-touch-icon" sizes="180x180" href="/__gofastr/icons/icon-180.png">`,
	)
}

func TestWithAppIconsServesPNGs(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	for _, size := range AppIconSizes() {
		u := "/__gofastr/icons/icon-" + strconv.Itoa(size) + ".png"
		w := get(ds, u)
		wantStatus(t, w, http.StatusOK)
		wantHeader(t, w, "Content-Type", "image/png")
		img, err := png.Decode(bytes.NewReader(w.Body.Bytes()))
		if err != nil {
			t.Fatalf("GET %s: not a PNG: %v", u, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("GET %s: got %dx%d, want %dx%d", u, b.Dx(), b.Dy(), size, size)
		}
	}
}

func TestWithAppIconsServesFaviconICO(t *testing.T) {
	w := get(newAppIconHost(t, WithAppIcons(testAppIcons(t))), "/favicon.ico")
	wantStatus(t, w, http.StatusOK)
	if _, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
		t.Errorf("/favicon.ico not a decodable PNG: %v", err)
	}
}

func TestWithAppIconsEmptyOrIncompleteIsSkipped(t *testing.T) {
	for name, icons := range map[string]map[int][]byte{
		"nil": nil, "empty": {}, "incomplete": {32: pngtest.Solid(t, 32, 32, color.NRGBA{A: 255})},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureSlog(t)
			ds := newAppIconHost(t, WithAppIcons(icons))
			wantContains(t, logs.String(), "level=WARN")
			wantAbsent(t, get(ds, "/").Body.String(), "/__gofastr/icons/")
			wantStatus(t, get(ds, "/favicon.ico"), http.StatusNoContent)
		})
	}
	t.Run("complete-no-warning", func(t *testing.T) {
		logs := captureSlog(t)
		_ = newAppIconHost(t, WithAppIcons(testAppIcons(t)))
		wantAbsent(t, logs.String(), "WithAppIcons")
	})
}

func TestWithAppIconsFeedsPWAManifest(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)), WithPWA(PWAConfig{}))
	wantContains(t, getOK(t, ds, "/manifest.webmanifest"), "/__gofastr/icons/icon-192.png", "/__gofastr/icons/icon-512.png")
}

func TestWithAppIconsDoesNotOverrideExplicitPWAIcons(t *testing.T) {
	ds := newAppIconHost(t,
		WithPWA(PWAConfig{Icons: []PWAIcon{{Src: "/static/mine-192.png", Sizes: "192x192", Type: "image/png"}}}),
		WithAppIcons(testAppIcons(t)),
	)
	body := get(ds, "/manifest.webmanifest").Body.String()
	wantContains(t, body, "/static/mine-192.png")
	wantAbsent(t, body, "/__gofastr/icons/")
}

// Asset URLs & static versioning

func TestAssetURLAddsContentHash(t *testing.T) {
	ds, _, _ := newAssetDirHost(t)
	got := ds.AssetURL("/logo.svg")
	if !strings.HasPrefix(got, "/logo.svg?v=") || len(got) <= len("/logo.svg?v=") {
		t.Fatalf("AssetURL = %q, want /logo.svg?v=<hash>", got)
	}
	wantEqual(t, ds.AssetURL("/logo.svg"), got, "repeat AssetURL")
}

func TestAssetURLChangesWithContent(t *testing.T) {
	ds, _, dir := newAssetDirHost(t)
	before := ds.AssetURL("/logo.svg")
	p := filepath.Join(dir, "logo.svg")
	if err := os.WriteFile(p, []byte("<svg>v2</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if after := ds.AssetURL("/logo.svg"); after == before {
		t.Fatalf("AssetURL kept %q after file changed", after)
	}
}

func TestAssetURLLeavesMissingFile(t *testing.T) {
	ds, _, _ := newAssetDirHost(t)
	for _, p := range []string{"/missing.png", "/", "", "logo.svg", "/../logo.svg", "https://cdn.example/x.js"} {
		wantEqual(t, ds.AssetURL(p), p, "AssetURL("+p+")")
	}
}

func TestVersionedAssetIsImmutable(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds, srv, _ := newAssetDirHost(t)
	wantEqual(t, fetchCacheControl(t, srv.URL+ds.AssetURL("/logo.svg")), "public, max-age=31536000, immutable", "Cache-Control")
}

func TestStaleAssetVersionNotImmutable(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	_, srv, _ := newAssetDirHost(t)
	for _, q := range []string{"", "?v=0000", "?v="} {
		wantAbsent(t, fetchCacheControl(t, srv.URL+"/logo.svg"+q), "immutable")
	}
}

func TestVersionedAssetNoStoreInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	ds, srv, _ := newAssetDirHost(t)
	wantEqual(t, fetchCacheControl(t, srv.URL+ds.AssetURL("/logo.svg")), "no-store", "dev Cache-Control")
}

func TestAssetURLReadsStaticFS(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds := newBareHomeHost()
	ds.SetStaticFS(fstest.MapFS{"css/site.css": &fstest.MapFile{Data: []byte("a{}")}})
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	u := ds.AssetURL("/css/site.css")
	if !strings.HasPrefix(u, "/css/site.css?v=") {
		t.Fatalf("AssetURL = %q, want versioned URL", u)
	}
	wantEqual(t, fetchCacheControl(t, srv.URL+u), "public, max-age=31536000, immutable", "Cache-Control")
}

func TestReplacedFileNotCertified(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds, _, dir := newAssetDirHost(t)
	p := filepath.Join(dir, "logo.svg")
	old, err := atomicfile.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	next := filepath.Join(dir, "logo.svg.new")
	if err := os.WriteFile(next, []byte("<svg>v2, longer</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Replace(next, p); err != nil {
		t.Fatal(err)
	}
	newURL := ds.AssetURL("/logo.svg")
	w := httptest.NewRecorder()
	ds.markVersionedStatic(w, httptest.NewRequest(http.MethodGet, newURL, nil), assetKey{rel: "logo.svg"}, old)
	wantHeader(t, w, "Cache-Control", "")

	cur, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	w = httptest.NewRecorder()
	ds.markVersionedStatic(w, httptest.NewRequest(http.MethodGet, newURL, nil), assetKey{rel: "logo.svg"}, cur)
	wantHeaderContains(t, w, "Cache-Control", "immutable")
}

// Versioned /__gofastr/* policy, ScriptHandler, If-None-Match, favicon fallback

func TestVersionedAssetPolicy(t *testing.T) {
	ds := newTestUIHost()
	for _, path := range []string{"/__gofastr/app.css", "/__gofastr/runtime.js", "/__gofastr/color-scheme.js"} {
		t.Run(path, func(t *testing.T) { checkVersionedAsset(t, ds, path) })
	}
}

func TestChromeReferencesVersionedAssets(t *testing.T) {
	wantContains(t, get(newBareHomeHost(WithNoInlineFirstPaint()), "/").Body.String(),
		"/__gofastr/app.css?v=", "/__gofastr/runtime.js?v=", "/__gofastr/color-scheme.js?v=")
}

func TestScriptHandlerHeadersAndETag(t *testing.T) {
	js := []byte("window.plug = 1;\n")
	w := get(ScriptHandler(js), "/plug.js")
	wantHeader(t, w, "Content-Type", "application/javascript; charset=utf-8")
	wantHeader(t, w, "X-Content-Type-Options", "nosniff")
	wantHeader(t, w, "ETag", `"`+hashStrings(string(js))+`"`)
	wantEqual(t, w.Body.String(), string(js), "body")
}

func TestScriptHandlerImmutableOnlyWithV(t *testing.T) {
	h := ScriptHandler([]byte("x"))
	wantHeader(t, get(h, "/plug.js?v="+hashStrings("x")), "Cache-Control", "public, max-age=31536000, immutable")
	wantHeader(t, get(h, "/plug.js?v=stale-deploy"), "Cache-Control", "no-cache")
	wantHeader(t, get(h, "/plug.js"), "Cache-Control", "no-cache")
}

func TestScriptHandler304Revalidation(t *testing.T) {
	h := ScriptHandler([]byte("x"))
	w := get(h, "/plug.js", "If-None-Match", get(h, "/plug.js").Header().Get("ETag"))
	wantStatus(t, w, http.StatusNotModified)
	wantEqual(t, w.Body.Len(), 0, "304 body len")
}

func TestScriptURLRoundTripImmutable(t *testing.T) {
	js := []byte("console.log('plug')\n")
	mux := http.NewServeMux()
	mux.Handle("/plug.js", ScriptHandler(js))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	u := ScriptURL("/plug.js", js)
	if !strings.HasPrefix(u, "/plug.js?v=") || ScriptURL("/plug.js", []byte("other")) == u {
		t.Fatalf("bad ScriptURL %q", u)
	}
	resp, err := http.Get(srv.URL + u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	wantEqual(t, resp.Header.Get("Cache-Control"), "public, max-age=31536000, immutable", "Cache-Control")
	body, _ := io.ReadAll(resp.Body)
	wantEqual(t, string(body), string(js), "body")
}

func TestAssetRevalidatesETagList(t *testing.T) {
	h := ScriptHandler([]byte("console.log('x')"))
	etag := get(h, "/x.js").Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	for _, inm := range []string{etag, `"other", ` + etag, "*", "W/" + etag} {
		wantStatus(t, get(h, "/x.js", "If-None-Match", inm), http.StatusNotModified)
	}
	wantStatus(t, get(h, "/x.js", "If-None-Match", `"other"`, "If-None-Match", etag), http.StatusNotModified)
	wantStatus(t, get(h, "/x.js", "If-None-Match", `"other"`), http.StatusOK)
}

func TestWithFaviconServesNoContentWhenFileMissing(t *testing.T) {
	wantStatus(t, get(newBareHomeHost(WithFavicon("/static/favicon.ico")), "/static/favicon.ico"), http.StatusNoContent)
}

func TestWithFaviconDoesNotMaskOtherMissingPaths(t *testing.T) {
	wantStatus(t, get(newBareHomeHost(WithFavicon("/static/favicon.ico")), "/static/something-else.png"), http.StatusNotFound)
}

// Manifest JS & per-screen widget scripts

func TestManifestJSContent(t *testing.T) {
	w := get(actionsHost(), "/__gofastr/manifest.js")
	wantStatus(t, w, http.StatusOK)
	wantContains(t, w.Body.String(),
		"window.__gofastr_catalog=", "window.__gofastr_runtime_modules=",
		"window.__gofastr_behaviors=", "window.__gofastr_actions=", `"act":"`,
	)
	if w.Header().Get("ETag") == "" {
		t.Error("manifest.js carries no ETag")
	}
}

func TestPageExternalizesDataBlocks(t *testing.T) {
	ds := actionsHost()
	page := get(ds, "/act").Body.String()
	wantContains(t, page, "/__gofastr/manifest.js?v=", "/__gofastr/widget/act.js?v=")
	wantAbsent(t, page, `id="gofastr-catalog"`, `id="gofastr-runtime-modules"`, `src="/__gofastr/actions.js"`)
	if strings.Index(page, "/__gofastr/manifest.js") > strings.Index(page, "/__gofastr/runtime.js") {
		t.Error("manifest.js must be injected before runtime.js")
	}
	wantAbsent(t, get(ds, "/plain").Body.String(), "/__gofastr/widget/act.js")
}

func TestWidgetJSGatedAndVersioned(t *testing.T) {
	ds := actionsHost()
	if w := get(ds, "/__gofastr/widget/act.js"); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("ungated widget JS: status %d, want 401/403", w.Code)
	}
	sess := ds.CreateSession()
	ds.mu.RLock()
	hash := ds.actionHash["act"]
	ds.mu.RUnlock()
	w := getWithSession(ds, "/__gofastr/widget/act.js?v="+hash, sess.Token)
	wantStatus(t, w, http.StatusOK)
	cc := w.Header().Get("Cache-Control")
	if strings.Contains(cc, "immutable") || !strings.Contains(cc, "private") || !strings.Contains(cc, "no-cache") {
		t.Errorf("Cache-Control = %q, want private no-cache without immutable", cc)
	}
	if w.Header().Get("ETag") == "" {
		t.Error("gated asset needs an ETag")
	}
}

func TestPrefetchWithDeadSessionGets204(t *testing.T) {
	ds := actionsHost()
	hdrs := []string{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/plain", "X-Gofastr-Prefetch", "1"}
	w := get(ds, "/act", hdrs...)
	wantStatus(t, w, http.StatusNoContent)
	wantEqual(t, len(w.Result().Cookies()), 0, "prefetch cookies")
	wantHeader(t, w, "X-Gofastr-Partial", "")

	w2 := getWithSession(ds, "/act", ds.CreateSession().Token, hdrs...)
	wantStatus(t, w2, http.StatusOK)
	wantHeader(t, w2, "X-Gofastr-Partial", "true")
}

// External & document-scoped script rail

func TestRegisterExternalScriptRejectsUnsafe(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{
		"https://evil.com/x.js", "//evil.com/x.js", "javascript:x", "..%2F",
		"/a/../b.js", "/a/./b.js", "/%2e%2e/b.js", `/a\b.js`, "/a%5Cb.js",
		"", "?v=1", "#f", "/x.js#f", "/x\x00.js", "/x\n.js", "/x\r.js", "/x\t.js", "x.js",
	} {
		if err := ds.RegisterExternalScript(src); err == nil {
			t.Errorf("RegisterExternalScript(%q) = nil, want error", src)
		}
	}
}

func TestRegisterExternalScriptAcceptsValid(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/x.js", "/x.js?v=abc", "/a/b/c.js", "/x.js?"} {
		if err := ds.RegisterExternalScript(src); err != nil {
			t.Errorf("RegisterExternalScript(%q) = %v, want nil", src, err)
		}
	}
}

func TestRegisterExternalScriptDedupesInOrder(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/b.js", "/a.js", "/b.js"} {
		if err := ds.RegisterExternalScript(src); err != nil {
			t.Fatalf("RegisterExternalScript(%q) = %v", src, err)
		}
	}
	page := get(ds, "/").Body.String()
	bTag, aTag := `<script defer src="/b.js"></script>`, `<script defer src="/a.js"></script>`
	wantEqual(t, strings.Count(page, bTag), 1, "/b.js count")
	wantEqual(t, strings.Count(page, aTag), 1, "/a.js count")
	if strings.Index(page, bTag) > strings.Index(page, aTag) {
		t.Error("first-registered /b.js must precede /a.js")
	}
}

func TestRegisterScriptRefusedAfterServing(t *testing.T) {
	ds := newTestUIHost()
	wantStatus(t, get(ds, "/"), http.StatusOK)
	if err := ds.RegisterExternalScript("/x.js"); err == nil || !strings.Contains(err.Error(), "serving") {
		t.Fatalf("RegisterExternalScript after serving = %v, want error mentioning serving", err)
	}
}

func TestExtraScriptEmittedFullPageOnly(t *testing.T) {
	ds := newTestUIHost()
	if err := ds.RegisterExternalScript("/plug.js?v=abc"); err != nil {
		t.Fatal(err)
	}
	tag := `<script defer src="/plug.js?v=abc"></script>`
	page := get(ds, "/").Body.String()
	wantEqual(t, strings.Count(page, tag), 1, "full page tag count")
	if rt, tagAt := strings.Index(page, "/__gofastr/runtime.js"), strings.Index(page, tag); rt == -1 || tagAt == -1 || tagAt < rt {
		t.Errorf("extra script must load after runtime.js (runtime@%d, tag@%d)", rt, tagAt)
	}
	wantAbsent(t, get(ds, "/", "X-Gofastr-Navigate", "1").Body.String(), tag)
}

func TestRegisterScriptKeepsDefaultCSP(t *testing.T) {
	const defaultCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types gofastr"

	getCSP := func(ds *UIHost) string {
		t.Helper()
		csp := get(ds, "/").Header().Get("Content-Security-Policy")
		if csp == "" {
			t.Fatal("missing Content-Security-Policy")
		}
		return csp
	}
	for _, tc := range []struct {
		name  string
		opt   Option
		exact string
	}{{"no-inline", WithNoInlineFirstPaint(), defaultCSP}, {"inline", nil, ""}} {
		makeHost := func() *UIHost {
			ds := newTestUIHost()
			if tc.opt != nil {
				tc.opt(ds)
			}
			return ds
		}
		before := getCSP(makeHost())
		withScript := makeHost()
		if err := withScript.RegisterExternalScript("/plug.js?v=abc"); err != nil {
			t.Fatal(err)
		}
		if after := getCSP(withScript); before != after || (tc.exact != "" && before != tc.exact) {
			t.Errorf("%s: CSP changed: before=%q after=%q", tc.name, before, after)
		}
	}
}

func TestDocumentScriptScopedEmission(t *testing.T) {
	ds := newSessionScriptHost(t)
	tag := `<script defer src="/cap.js" data-cui-doc></script>`
	for _, p := range []string{"/session/42", "/session/7"} {
		wantEqual(t, strings.Count(getOK(t, ds, p), tag), 1, p+" doc script count")
	}
	wantAbsent(t, getOK(t, ds, "/"), `src="/cap.js"`)
}

func TestDocumentScriptInRouteManifest(t *testing.T) {
	ds := newSessionScriptHost(t)
	var session, home map[string]any
	for _, e := range manifestEntries(t, ds) {
		if e["path"] == "/session/:id" {
			session = e
		} else if e["path"] == "/" {
			home = e
		}
	}
	if session == nil || home == nil {
		t.Fatalf("manifest missing routes: %v", manifestEntries(t, ds))
	}
	if !reflect.DeepEqual(session["docScripts"], []any{"/cap.js"}) {
		t.Errorf("/session/:id docScripts = %v, want [/cap.js]", session["docScripts"])
	}
	if _, ok := home["docScripts"]; ok {
		t.Errorf("out-of-scope / carries docScripts: %v", home["docScripts"])
	}
}

func TestDocumentScriptManifestSorted(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/b.js", "/a.js"} {
		if err := ds.RegisterDocumentScript(src, func(string) bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	if err := ds.RegisterExternalScript("/plain.js"); err != nil {
		t.Fatal(err)
	}
	for _, e := range manifestEntries(t, ds) {
		if e["path"] == "/" {
			if !reflect.DeepEqual(e["docScripts"], []any{"/a.js", "/b.js"}) {
				t.Errorf("docScripts = %v, want [/a.js /b.js]", e["docScripts"])
			}
			return
		}
	}
	t.Fatal("manifest has no / entry")
}

func TestDocumentScriptRegistrationRefusals(t *testing.T) {
	always := func(string) bool { return true }
	if err := newTestUIHost().RegisterDocumentScript("/cap.js", nil); err == nil {
		t.Error("nil scope = nil error")
	}
	ds := newTestUIHost()
	if err := ds.RegisterExternalScript("/cap.js"); err != nil {
		t.Fatal(err)
	}
	if err := ds.RegisterDocumentScript("/cap.js", always); err == nil {
		t.Error("document registration of every-page src = nil")
	}
	ds2 := newTestUIHost()
	if err := ds2.RegisterDocumentScript("/cap.js", always); err != nil {
		t.Fatal(err)
	}
	if err := ds2.RegisterDocumentScript("/cap.js", func(string) bool { return false }); err == nil {
		t.Error("second scope on one src = nil")
	}
	ds3 := newTestUIHost()
	_ = get(ds3, "/")
	if err := ds3.RegisterDocumentScript("/cap.js", always); err == nil {
		t.Error("registration after serving = nil")
	}
}

func TestDocumentScriptScopeSeesRoutePattern(t *testing.T) {
	ds := newTestUIHost()
	ds.App.RegisterScreen(app.NewScreen("/session/:id", &paramJSONComp{}).WithTitle("Session"), nil)
	if err := ds.RegisterDocumentScript("/pat.js", func(path string) bool { return path == "/session/:id" }); err != nil {
		t.Fatal(err)
	}
	if err := ds.RegisterDocumentScript("/concrete.js", func(path string) bool { return path == "/session/42" }); err != nil {
		t.Fatal(err)
	}
	body := get(ds, "/session/42").Body.String()
	wantContains(t, body, `<script defer src="/pat.js" data-cui-doc></script>`)
	wantAbsent(t, body, `src="/concrete.js"`)
	manifest := ds.buildRouteScriptUncached(context.Background())
	wantContains(t, manifest, `"docScripts":["/pat.js"]`)
	wantAbsent(t, manifest, "/concrete.js")
}

func TestWithExtraScriptsHoldsTheRailGrammar(t *testing.T) {
	bad := []string{
		"https://cdn.evil.example/x.js", "//evil.example/x.js", `/\evil.example/x.js`,
		"javascript:alert(1)", "relative.js", "/a/../x.js", "/x.js#frag",
	}
	for _, src := range bad {
		if err := New(app.NewApp("probe")).RegisterExternalScript(src); err == nil {
			t.Fatalf("setup: RegisterExternalScript accepted %q", src)
		}
	}
	page := get(newBareHomeHost(WithExtraScripts(append(bad, "/good.js?v=1", "/good.js?v=1")...)), "/").Body.String()
	for _, src := range bad {
		wantAbsent(t, page, `src="`+src+`"`, "evil.example")
	}
	wantEqual(t, strings.Count(page, `src="/good.js?v=1"`), 1, "good src count")
	if i, j := strings.Index(page, `src="/good.js?v=1"`), strings.Index(page, "</head>"); i < 0 || i > j {
		t.Errorf("good src at %d, </head> at %d: rail must close <head>", i, j)
	}
}

func TestDocumentScriptScopeReentersHost(t *testing.T) {
	host := newTestUIHost()
	if err := host.RegisterDocumentScript("/doc.js", func(string) bool {
		return host.RegisterExternalScript("/nested.js") == nil
	}); err != nil {
		t.Fatal(err)
	}
	result := make(chan []string, 1)
	go func() { result <- host.ExtraScriptSrcs([]string{"/"}) }()
	select {
	case got := <-result:
		if !slices.Equal(got, []string{"/doc.js"}) {
			t.Fatalf("first snapshot = %v, want [/doc.js]", got)
		}
	case <-time.After(time.Second):
		t.Fatal("ExtraScriptSrcs blocked while scope registered another script")
	}
	if got := host.ExtraScriptSrcs([]string{"/"}); !slices.Equal(got, []string{"/doc.js", "/nested.js"}) {
		t.Fatalf("next snapshot = %v, want [/doc.js /nested.js]", got)
	}
}
