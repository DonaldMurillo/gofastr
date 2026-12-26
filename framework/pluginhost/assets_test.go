package pluginhost

import (
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/rootfs"
)

func fromTrustedProxy(h http.Handler) http.Handler {
	trusted := clientip.ParseProxies([]string{"192.0.2.1"})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(clientip.WithTrusted(r.Context(), trusted)))
	})
}

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("must panic with %q, did not panic", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic must mention %q, got %v", want, r)
		}
	}()
	fn()
}

func httpGetOK(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status=%d", url, resp.StatusCode)
	}
	return resp, body
}

func serveReq(h http.Handler, path, host, xfp string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if host != "" {
		req.Host = host
	}
	if xfp != "" {
		req.Header.Set("X-Forwarded-Proto", xfp)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newAssetRouter(t *testing.T) *router.Router {
	t.Helper()
	fsys := fstest.MapFS{
		"editor.html": &fstest.MapFile{Data: []byte("<!doctype html><p>frame")},
		"editor.js":   &fstest.MapFile{Data: []byte("var x=1;")},
		"editor.css":  &fstest.MapFile{Data: []byte(":root{}")},
	}
	srv := NewAssetServer(fsys, "/__p", []AssetSpec{
		{Name: "editor.html", ContentType: "text/html; charset=utf-8", Framed: true},
		{Name: "editor.js", ContentType: "text/javascript; charset=utf-8", Framed: true},
		{Name: "editor.css", ContentType: "text/css; charset=utf-8", Framed: true},
	})
	srv.AddBytes("/__p/broker.js", "text/javascript; charset=utf-8", false, []byte("(()=>{})()"))
	rt := router.New()
	srv.Register(rt)
	return rt
}

func adversarialAssets(t *testing.T) *router.Router {
	t.Helper()
	fsys := fstest.MapFS{
		"editor.html":  &fstest.MapFile{Data: []byte("EDITOR-HTML")},
		"editor.js":    &fstest.MapFile{Data: []byte("EDITOR-JS")},
		"secret.txt":   &fstest.MapFile{Data: []byte("SHOULD-NOT-SERVE")},
		"deep/nest.js": &fstest.MapFile{Data: []byte("NESTED-SECRET")},
		"raw.notes":    &fstest.MapFile{Data: []byte("NOTES")},
	}
	srv := NewAssetServer(fsys, "/__p", []AssetSpec{
		{Name: "editor.html", Framed: true}, {Name: "editor.js", Framed: true}, {Name: "raw.notes", Framed: false},
	})
	srv.AddBytes("/__p/host.js", "", false, []byte("HOST-JS"))
	srv.AddBytes("/__p/frame", "", true, []byte("FRAME-NOEXT"))
	rt := router.New()
	srv.Register(rt)
	RegisterBrokerRoute(rt)
	RegisterFrameClientRoute(rt)
	return rt
}

func checkSymlinkConfinement(t *testing.T, root string, subdir bool) {
	t.Helper()
	var fsys fs.FS = os.DirFS(root)
	if subdir {
		var err error
		if fsys, err = fs.Sub(os.DirFS(filepath.Dir(root)), filepath.Base(root)); err != nil {
			t.Fatal(err)
		}
	}
	var specs []AssetSpec
	for _, name := range []string{"main.js", "leak.js", "linked/secret.js", "alias.js"} {
		specs = append(specs, AssetSpec{Name: name, ContentType: "text/javascript"})
	}
	rt := router.New()
	NewAssetServer(fsys, "/assets", specs).Register(rt)
	for _, name := range []string{"main.js", "alias.js", "leak.js", "linked/secret.js"} {
		rec := serveReq(rt, "/assets/"+name, "", "")
		want := http.StatusNotFound
		if name == "main.js" || name == "alias.js" {
			want = http.StatusOK
			if rec.Body.String() != "public asset" {
				t.Errorf("%s: body = %q", name, rec.Body.String())
			}
		}
		if rec.Code != want || strings.Contains(rec.Body.String(), "outside secret") {
			t.Errorf("%s: status=%d body=%q want %d", name, rec.Code, rec.Body.String(), want)
		}
	}
}

func TestAssetServerConfinesDiskSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.js"), []byte("public asset"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.js"), []byte("outside secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"leak.js": filepath.Join(outside, "secret.js"), "linked": outside, "alias.js": "main.js"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	for _, subdir := range []bool{false, true} {
		t.Run(strconv.FormatBool(subdir), func(t *testing.T) { checkSymlinkConfinement(t, root, subdir) })
	}
}

func TestAssetServerPreservesRootFS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename open os.Root directory")
	}
	dir := filepath.Join(t.TempDir(), "assets")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.js"), []byte("rooted asset"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	rt := router.New()
	NewAssetServer(root.FS(), "/assets", []AssetSpec{{Name: "main.js"}}).Register(rt)
	if rec := serveReq(rt, "/assets/main.js", "", ""); rec.Code != http.StatusOK || rec.Body.String() != "rooted asset" {
		t.Fatalf("rooted asset: %d %q", rec.Code, rec.Body.String())
	}
}

type filteredAssetFS struct{ fs.FS }

func (f filteredAssetFS) Open(name string) (fs.File, error) {
	if strings.HasSuffix(name, "secret.js") {
		return nil, fs.ErrPermission
	}
	return f.FS.Open(name)
}

func TestAssetServerPreservesFilesystemFilters(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secret.js"), []byte("filtered secret"), 0600); err != nil {
		t.Fatal(err)
	}
	sub, err := fs.Sub(filteredAssetFS{os.DirFS(filepath.Dir(dir))}, filepath.Base(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, fsys := range []fs.FS{filteredAssetFS{os.DirFS(dir)}, sub} {
		rt := router.New()
		NewAssetServer(fsys, "/assets", []AssetSpec{{Name: "secret.js"}}).Register(rt)
		if rec := serveReq(rt, "/assets/secret.js", "", ""); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "filtered secret") {
			t.Errorf("%T: status=%d body=%q", fsys, rec.Code, rec.Body.String())
		}
	}
}

func TestAssetServerFramedHeaders(t *testing.T) {
	srv := httptest.NewServer(newAssetRouter(t))
	defer srv.Close()
	for _, path := range []string{"/__p/editor.html", "/__p/editor.js", "/__p/editor.css"} {
		resp, body := httpGetOK(t, srv.URL+path)
		if len(body) == 0 {
			t.Errorf("%s: empty body", path)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors http") || strings.Contains(csp, "frame-ancestors 'none'") ||
			strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "default-src 'self'") ||
			!strings.Contains(csp, "script-src http") {
			t.Errorf("%s: bad framed CSP: %q", path, csp)
		}
		if got := resp.Header.Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
			t.Errorf("%s: CORP=%q want cross-origin", path, got)
		}
	}
}

func TestAssetServerFramedIsolationDirectives(t *testing.T) {
	srv := httptest.NewServer(newAssetRouter(t))
	defer srv.Close()
	resp, _ := httpGetOK(t, srv.URL+"/__p/editor.html")
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") || !strings.Contains(csp, "connect-src 'none'") {
		t.Errorf("bad isolation CSP: %q", csp)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("nosniff=%q", got)
	}
}

func TestFramedCSPSealsFormAction(t *testing.T) {
	m := Manifest{Entry: "/__p/editor.html", Sandbox: []string{"allow-scripts", "allow-forms"}}
	if err := m.Validate(); err != nil || !strings.Contains(m.SandboxString(), "allow-forms") {
		t.Fatalf("allow-forms manifest rejected: err=%v sb=%q", err, m.SandboxString())
	}
	srv := httptest.NewServer(newAssetRouter(t))
	defer srv.Close()
	resp, _ := httpGetOK(t, srv.URL+"/__p/editor.html")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'none'") {
		t.Errorf("framed CSP missing form-action 'none': %q", csp)
	}
}

func TestAssetServerRejectsOriginInjection(t *testing.T) {
	rt := fromTrustedProxy(newAssetRouter(t))
	if rec := serveReq(rt, "/__p/editor.html", "", "https ; connect-src *"); rec.Code != http.StatusBadRequest {
		t.Errorf("injected XFP got %d", rec.Code)
	}
	if rec := serveReq(rt, "/__p/editor.html", "evil.com; connect-src *", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("injected Host got %d", rec.Code)
	}
	rec := serveReq(rt, "/__p/editor.html", "", "https")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Security-Policy"), "sandbox allow-scripts; default-src https://") {
		t.Errorf("valid https XFP: %d CSP=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
}

func TestAssetServerHostScriptHasNoRelaxation(t *testing.T) {
	srv := httptest.NewServer(newAssetRouter(t))
	defer srv.Close()
	resp, _ := httpGetOK(t, srv.URL+"/__p/broker.js")
	if resp.Header.Get("Content-Type") != "text/javascript; charset=utf-8" || resp.Header.Get("Cross-Origin-Resource-Policy") == "cross-origin" {
		t.Errorf("unexpected host script headers: CT=%q CORP=%q", resp.Header.Get("Content-Type"), resp.Header.Get("Cross-Origin-Resource-Policy"))
	}
}

func TestFramedCSPWasmTierScriptSrcOnly(t *testing.T) {
	got := framedCSP("http://h", []string{"'wasm-unsafe-eval'", "'wasm-unsafe-eval'", "'unsafe-eval'"})
	want := "sandbox allow-scripts; default-src http://h; script-src http://h 'wasm-unsafe-eval'; style-src http://h 'unsafe-inline'; img-src http://h data:; font-src http://h data:; connect-src 'none'; form-action 'none'; frame-ancestors http://h; base-uri http://h"
	if got != want {
		t.Errorf("tier CSP:\n got %q\nwant %q", got, want)
	}
}

func TestFramedCSPDefaultByteIdentical(t *testing.T) {
	want := "sandbox allow-scripts; default-src http://h; script-src http://h; style-src http://h 'unsafe-inline'; img-src http://h data:; font-src http://h data:; connect-src 'none'; form-action 'none'; frame-ancestors http://h; base-uri http://h"
	for _, csp := range [][]string{nil, {}} {
		if got := framedCSP("http://h", csp); got != want {
			t.Errorf("framedCSP(_, %v):\n got %q\nwant %q", csp, got, want)
		}
	}
}

func TestAssetServerWithCSPThreadsToHeader(t *testing.T) {
	srv := NewAssetServer(fstest.MapFS{"editor.html": {Data: []byte("<!doctype html><p>frame")}}, "/__p", []AssetSpec{
		{Name: "editor.html", ContentType: "text/html; charset=utf-8", Framed: true},
	}).WithCSP([]string{"'wasm-unsafe-eval'"})
	srv.AddBytes("/__p/host.js", "text/javascript; charset=utf-8", false, []byte("var x=1;"))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	resp, _ := httpGetOK(t, hs.URL+"/__p/editor.html")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src http://127.0.0.1") || !strings.Contains(csp, "'wasm-unsafe-eval'") || !strings.Contains(csp, "connect-src 'none'") {
		t.Errorf("bad framed CSP: %q", csp)
	}
	resp, _ = httpGetOK(t, hs.URL+"/__p/host.js")
	if csp := resp.Header.Get("Content-Security-Policy"); csp != "" {
		t.Errorf("host.js CSP=%q want empty", csp)
	}
}

func TestSpecWithoutContentTypeGetsOne(t *testing.T) {
	fsys := fstest.MapFS{
		"frame.html": {Data: []byte("<!doctype html><p>frame")}, "probe.js": {Data: []byte("var x=1;")},
		"sqlite.wasm": {Data: []byte("\x00asm")}, "opaque.bin": {Data: []byte("\x00\x01")},
	}
	srv := NewAssetServer(fsys, "/__p", []AssetSpec{
		{Name: "frame.html", Framed: true}, {Name: "probe.js", Framed: true}, {Name: "sqlite.wasm", Framed: true}, {Name: "opaque.bin", Framed: true},
	})
	srv.AddBytes("/__p/host.js", "", false, []byte("var x=1;"))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	for path, ct := range map[string]string{
		"/__p/frame.html": "text/html; charset=utf-8", "/__p/probe.js": "text/javascript; charset=utf-8",
		"/__p/sqlite.wasm": "application/wasm", "/__p/opaque.bin": "application/octet-stream", "/__p/host.js": "text/javascript; charset=utf-8",
	} {
		if resp, _ := httpGetOK(t, hs.URL+path); resp.Header.Get("Content-Type") != ct {
			t.Errorf("%s: CT=%q want %q", path, resp.Header.Get("Content-Type"), ct)
		}
	}
}

func TestExplicitContentTypeWins(t *testing.T) {
	rt := router.New()
	NewAssetServer(fstest.MapFS{"data.js": {Data: []byte("{}")}}, "/__p", []AssetSpec{{Name: "data.js", ContentType: "application/json", Framed: true}}).Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	if resp, _ := httpGetOK(t, hs.URL+"/__p/data.js"); resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("CT=%q want application/json", resp.Header.Get("Content-Type"))
	}
}

func TestModuleAssetServerThreadsCSP(t *testing.T) {
	mod, err := NewClientModule("probe", Manifest{Entry: "/__p/frame.html", CSP: []string{"'wasm-unsafe-eval'"}}, fstest.MapFS{"frame.html": {Data: []byte("<!doctype html><p>frame")}})
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New()
	mod.AssetServer("/__p", []AssetSpec{{Name: "frame.html", Framed: true}}).Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	if resp, _ := httpGetOK(t, hs.URL+"/__p/frame.html"); !strings.Contains(resp.Header.Get("Content-Security-Policy"), "'wasm-unsafe-eval'") {
		t.Errorf("missing manifest tier: %q", resp.Header.Get("Content-Security-Policy"))
	}
}

func TestModuleAssetServerNoTierNoGrant(t *testing.T) {
	mod, err := NewClientModule("probe", Manifest{Entry: "/__p/frame.html"}, fstest.MapFS{"frame.html": {Data: []byte("<!doctype html><p>frame")}})
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New()
	mod.AssetServer("/__p", []AssetSpec{{Name: "frame.html", Framed: true}}).Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	if resp, _ := httpGetOK(t, hs.URL+"/__p/frame.html"); strings.Contains(resp.Header.Get("Content-Security-Policy"), "wasm") {
		t.Errorf("unexpected wasm keyword: %q", resp.Header.Get("Content-Security-Policy"))
	}
}

func TestNilAssetFSPanicsAtRegister(t *testing.T) {
	mod, err := NewClientModule("probe", Manifest{Entry: "/__p/frame.html"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustPanic(t, "nil fs.FS", func() {
		mod.AssetServer("/__p", []AssetSpec{{Name: "frame.html", Framed: true}}).Register(router.New())
	})
}

func TestNilAssetFSWithoutSpecsServes(t *testing.T) {
	srv := NewAssetServer(nil, "/__p", nil)
	srv.AddBytes("/__p/host.js", "", false, []byte("var x=1;"))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	if resp, _ := httpGetOK(t, hs.URL+"/__p/host.js"); resp.Header.Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Errorf("CT=%q", resp.Header.Get("Content-Type"))
	}
}

type subFS struct{ fsys fs.FS }

func (s *subFS) Open(name string) (fs.File, error) { return s.fsys.Open(name) }

func TestDiskFSRecognitionRejectsOddValues(t *testing.T) {
	diskFS := os.DirFS(t.TempDir())
	for name, fsys := range map[string]fs.FS{"nil": nil, "nil pointer": (*subFS)(nil), "lookalike type": &subFS{diskFS}, "map fs": fstest.MapFS{}} {
		if _, disk := rootfs.DiskFS(fsys); disk {
			t.Errorf("%s treated as plain disk fs", name)
		}
	}
	if _, ok := rootfs.DiskFS(diskFS); !ok {
		t.Error("os.DirFS not recognized")
	}
}

func TestAssetRouteServesOnlyRegisteredBytes(t *testing.T) {
	rt := adversarialAssets(t)
	for _, attack := range []string{"/__p/editor.html/../../secret.txt", "/__p/%2e%2e/secret.txt", "/__p/deep/../editor.js", "/__p/host.js?name=secret.txt", "/__p2/host.js"} {
		rec := serveReq(rt, attack, "probe.example", "")
		if strings.Contains(rec.Body.String(), "SHOULD-NOT-SERVE") || strings.Contains(rec.Body.String(), "NESTED-SECRET") {
			t.Errorf("steering path %q leaked unreferenced file", attack)
		}
		if loc := rec.Header().Get("Location"); loc != "" && !strings.HasPrefix(loc, "/__p") {
			t.Errorf("steering path %q redirected to %q", attack, loc)
		}
	}
	for path, want := range map[string]string{
		"/__p/editor.html": "EDITOR-HTML", "/__p/editor.js": "EDITOR-JS", "/__p/host.js": "HOST-JS",
		BrokerScriptURL: "pluginhost.js", FrameClientScriptURL: "frameclient.js",
	} {
		if rec := serveReq(rt, path, "probe.example", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s: %d %q", path, rec.Code, rec.Body.String())
		}
	}
	for _, p := range []string{"/__p", "/__p/", "/__p/nonexistent.js"} {
		if rec := serveReq(rt, p, "probe.example", ""); rec.Code == http.StatusOK {
			t.Errorf("GET %s: 200 want 404/redirect", p)
		}
	}
}

func TestFramedAssetsRefusePoisonedOrigin(t *testing.T) {
	rt := fromTrustedProxy(adversarialAssets(t))
	surfaces := []string{"/__p/editor.html", "/__p/frame", FrameClientScriptURL}
	for _, tc := range []struct{ name, host, xfp string }{
		{"forwarded proto list", "probe.example", "https,http"}, {"forwarded proto padded", "probe.example", " https"},
		{"forwarded proto homoglyph", "probe.example", "http\u017f"}, {"tab in host", "probe\texample", ""}, {"space in host", "probe example", ""},
	} {
		for _, path := range surfaces {
			if rec := serveReq(rt, path, tc.host, tc.xfp); rec.Code != http.StatusBadRequest || rec.Header().Get("Content-Security-Policy") != "" {
				t.Errorf("%s at %s: %d CSP=%q", tc.name, path, rec.Code, rec.Header().Get("Content-Security-Policy"))
			}
		}
	}
	for _, proto := range []string{"https", "HTTPS"} {
		for _, path := range surfaces {
			if rec := serveReq(rt, path, "probe.example", proto); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Security-Policy"), "sandbox allow-scripts; default-src https://probe.example") {
				t.Errorf("proto %q at %s: %d CSP=%q", proto, path, rec.Code, rec.Header().Get("Content-Security-Policy"))
			}
		}
	}
}

func TestAssetContentTypeNeverEmptyOrSniffable(t *testing.T) {
	rt := adversarialAssets(t)
	for path, want := range map[string]string{
		"/__p/raw.notes": "application/octet-stream", "/__p/frame": "application/octet-stream",
		"/__p/host.js": "text/javascript", BrokerScriptURL: "text/javascript", FrameClientScriptURL: "text/javascript", "/__p/editor.html": "text/html",
	} {
		rec := serveReq(rt, path, "probe.example", "")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), want) || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s: %d CT=%q nosniff=%q", path, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("X-Content-Type-Options"))
		}
	}
}

func TestWorkerCSPPolicyShape(t *testing.T) {
	got := workerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-eval'", "'wasm-unsafe-eval'"}, ConnectSources: []string{"'self'"}, WASM: true})
	want := "default-src 'self'; script-src 'self' 'wasm-unsafe-eval' 'unsafe-eval'; connect-src 'self'; worker-src 'self'; object-src 'none'"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWorkerCSPDefaultsStrict(t *testing.T) {
	want := "default-src 'self'; script-src 'self'; connect-src 'none'; worker-src 'self'; object-src 'none'"
	if got := workerCSP(WorkerCSP{}); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWorkerCSPRefiltersSmuggledTokens(t *testing.T) {
	want := "default-src 'self'; script-src 'self'; connect-src 'none'; worker-src 'self'; object-src 'none'"
	got := workerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-inline'", "wasm-unsafe-eval", "https://cdn.example"}, ConnectSources: []string{"https://cdn.example", "*"}})
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWorkerAssetServesNarrowCSP(t *testing.T) {
	srv := NewAssetServer(fstest.MapFS{}, "/__w", nil)
	srv.AddBytes("/__w/depth.js", "text/javascript; charset=utf-8", false, []byte("onmessage=()=>{}"),
		WithWorkerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-eval'"}, ConnectSources: []string{"'self'"}, WASM: true}), WithCache(CachePrivateNoStore))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(rt)
	defer hs.Close()
	resp, _ := httpGetOK(t, hs.URL+"/__w/depth.js")
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "; script-src 'self' 'wasm-unsafe-eval' 'unsafe-eval';") ||
		resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Cross-Origin-Resource-Policy") == "cross-origin" {
		t.Errorf("unexpected worker headers: %v", resp.Header)
	}
}

func TestHostDocumentUntouchedByWorker(t *testing.T) {
	const strictCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types gofastr"
	srv := NewAssetServer(fstest.MapFS{"editor.html": {Data: []byte("<!doctype html><p>frame")}}, "/__p", []AssetSpec{{Name: "editor.html", ContentType: "text/html; charset=utf-8", Framed: true}})
	srv.AddBytes("/__p/app.html", "text/html; charset=utf-8", false, []byte("<!doctype html><p>host"))
	srv.AddBytes("/__p/broker.js", "text/javascript; charset=utf-8", false, []byte("(()=>{})()"))
	srv.AddBytes("/__p/depth.js", "text/javascript; charset=utf-8", false, []byte("onmessage=()=>{}"),
		WithWorkerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-eval'"}, ConnectSources: []string{"'self'"}, WASM: true}), WithCache(CachePrivateNoStore))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(rt))
	defer hs.Close()
	host, _ := httpGetOK(t, hs.URL+"/__p/app.html")
	if host.Header.Get("Content-Security-Policy") != strictCSP {
		t.Errorf("host CSP drifted: %q", host.Header.Get("Content-Security-Policy"))
	}
	broker, _ := httpGetOK(t, hs.URL+"/__p/broker.js")
	if broker.Header.Get("Content-Security-Policy") != strictCSP {
		t.Errorf("broker CSP drifted: %q", broker.Header.Get("Content-Security-Policy"))
	}
	worker, _ := httpGetOK(t, hs.URL+"/__p/depth.js")
	if wcsp := worker.Header.Get("Content-Security-Policy"); !strings.Contains(wcsp, "'unsafe-eval'") || !strings.Contains(wcsp, "connect-src 'self'") ||
		worker.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || worker.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("bad worker headers: %v", worker.Header)
	}
	frame, _ := httpGetOK(t, hs.URL+"/__p/editor.html")
	if fcsp := frame.Header.Get("Content-Security-Policy"); !strings.HasPrefix(fcsp, "sandbox allow-scripts") || strings.Contains(fcsp, "unsafe-eval") {
		t.Errorf("bad frame CSP: %q", fcsp)
	}
}

func TestAddBytesRejectsInvalidWorkerCSP(t *testing.T) {
	fresh := func() *AssetServer { return NewAssetServer(nil, "/__w", nil) }
	mustPanic(t, "allowlist", func() {
		fresh().AddBytes("/__w/a.js", "", false, nil, WithWorkerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-inline'"}}))
	})
	mustPanic(t, "allowlist", func() {
		fresh().AddBytes("/__w/a.js", "", false, nil, WithWorkerCSP(WorkerCSP{ConnectSources: []string{"https://cdn.example"}}))
	})
	mustPanic(t, "framed", func() { fresh().AddBytes("/__w/a.js", "", true, nil, WithWorkerCSP(WorkerCSP{WASM: true})) })
	mustPanic(t, "cache profile", func() { fresh().AddBytes("/__w/a.js", "", false, nil, WithCache(CacheProfile(9))) })
}

func TestCacheProfilesServeExactHeaders(t *testing.T) {
	for _, tc := range []struct {
		opts []AssetOption
		want string
	}{
		{[]AssetOption{WithCache(CacheDefault)}, "no-store, max-age=0"},
		{[]AssetOption{WithCache(CachePublicImmutable)}, "public, max-age=31536000, immutable"},
		{[]AssetOption{WithCache(CachePrivateRevalidate)}, "private, no-cache"},
		{[]AssetOption{WithCache(CachePrivateNoStore)}, "private, no-store"},
		{nil, "no-store, max-age=0"},
	} {
		srv := NewAssetServer(nil, "/__c", nil)
		srv.AddBytes("/__c/a.js", "text/javascript; charset=utf-8", false, []byte("var x=1;"), tc.opts...)
		rt := router.New()
		srv.Register(rt)
		if rec := serveReq(rt, "/__c/a.js", "", ""); rec.Header().Get("Cache-Control") != tc.want {
			t.Errorf("Cache-Control=%q want %q", rec.Header().Get("Cache-Control"), tc.want)
		}
	}
}

func TestRegisterBrokerRoute_Idempotent(t *testing.T) {
	rt := router.New()
	RegisterBrokerRoute(rt)
	RegisterBrokerRoute(rt)
	RegisterBrokerRoute(rt)
	n := 0
	for _, rr := range rt.Routes() {
		if rr.Method == BrokerRouteMethod && rr.Pattern == BrokerScriptURL {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("broker route registered %d times, want 1", n)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()
	resp, body := httpGetOK(t, srv.URL+BrokerScriptURL)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") || resp.Header.Get("X-Content-Type-Options") != "nosniff" || len(body) == 0 {
		t.Errorf("unexpected broker response: CT=%q len=%d", resp.Header.Get("Content-Type"), len(body))
	}
}

func TestAssetServer_NonFramedFSAssetHasNoRelaxation(t *testing.T) {
	rt := router.New()
	NewAssetServer(fstest.MapFS{"adapter.js": {Data: []byte("/* host adapter */")}}, "/__p", []AssetSpec{{Name: "adapter.js", ContentType: "text/javascript; charset=utf-8"}}).Register(rt)
	rec := serveReq(rt, "/__p/adapter.js", "", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != "" || rec.Header().Get("Cross-Origin-Resource-Policy") == "cross-origin" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("bad non-framed headers: %d %v", rec.Code, rec.Header())
	}
}

func TestBrokerRouteIsPlainHostScript(t *testing.T) {
	rt := router.New()
	RegisterBrokerRoute(rt)
	rec := serveReq(rt, BrokerScriptURL, "", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cross-Origin-Resource-Policy") != "" || rec.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("unexpected broker headers: %d %v", rec.Code, rec.Header())
	}
}

func TestMountMarkerDefaults(t *testing.T) {
	got := string(MountMarker(MountConfig{Plugin: "p"}))
	for _, want := range []string{`data-fui-plugin-docid="` + DefaultDocID + `"`, `data-fui-plugin-minheight="` + DefaultMinHeight + `"`} {
		if !strings.Contains(got, want) {
			t.Errorf("marker %q lacks %q", got, want)
		}
	}
}

func TestCheckHostRequirementsNilLoggerWarns(t *testing.T) {
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	CheckHostRequirements(nil, "camera=()", scannerModule(t, "camera"))
	if warnCount(&buf) != 1 {
		t.Fatalf("want 1 warning on slog.Default, got:\n%s", buf.String())
	}
}

func TestFramedAssetDropsUpstreamXFrameOptions(t *testing.T) {
	rt := router.New()
	NewAssetServer(fstest.MapFS{"e.html": {Data: []byte("x")}}, "/p", []AssetSpec{{Name: "e.html", Framed: true}}).Register(rt)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		rt.ServeHTTP(w, r)
	})
	if rec := serveReq(h, "http://h/p/e.html", "", ""); rec.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options=%q on framed asset", rec.Header().Get("X-Frame-Options"))
	}
}

func TestRequestOriginHostRules(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = ""
	if got, ok := requestOrigin(r); !ok || got != "http://localhost" {
		t.Errorf("empty Host: %q %v", got, ok)
	}
	r.Host = strings.Repeat("a", 254)
	if _, ok := requestOrigin(r); ok {
		t.Error("Host over 253 bytes accepted")
	}
}

func TestJoinPathOneSlash(t *testing.T) {
	for _, c := range [][3]string{{"", "a.js", "/a.js"}, {"/p/", "/a.js", "/p/a.js"}, {"/p", "a.js", "/p/a.js"}} {
		if got := joinPath(c[0], c[1]); got != c[2] {
			t.Errorf("joinPath(%q,%q)=%q want %q", c[0], c[1], got, c[2])
		}
	}
}
