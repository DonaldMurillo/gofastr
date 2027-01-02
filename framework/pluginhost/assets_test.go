//gofastr:test-reads framework/docs/content/runtime-contract.md

package pluginhost

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/jstest"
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

func TestInlineScriptRunsByItsHashAlone(t *testing.T) {
	js := []byte(`parent.postMessage("up", "*")`)
	srv := NewAssetServer(fstest.MapFS{}, "/__p", nil)
	srv.AddBytes("/__p/frame.html", "text/html; charset=utf-8", true, []byte("<!doctype html>"), WithInlineScript(js))
	srv.AddBytes("/__p/other.html", "text/html; charset=utf-8", true, []byte("<!doctype html>"))
	rt := router.New()
	srv.Register(rt)
	const hash = "'sha256-opkaR6oxdMxcSLiuJWiMppC9GDc7wQ4Fl78/ZkC1bNY='"
	if csp := serveReq(rt, "/__p/frame.html", "", "").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src http://example.com "+hash+";") {
		t.Errorf("the script's hash is not in %q", csp)
	}
	if csp := serveReq(rt, "/__p/other.html", "", "").Header().Get("Content-Security-Policy"); strings.Contains(csp, "sha256") {
		t.Errorf("another document got the hash: %q", csp)
	}
	refused := map[string]func(){
		"not framed":      func() { srv.AddBytes("/x.html", "", false, nil, WithInlineScript(js)) },
		"ends the script": func() { WithInlineScript([]byte(`"</Script>"`)) },
		"opens a comment": func() { WithInlineScript([]byte(`"<!--"`)) },
		"a line ending":   func() { WithInlineScript([]byte("a\r\nb")) },
	}
	for name, add := range refused {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was accepted", name)
				}
			}()
			add()
		}()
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

var pluginAttrPattern = regexp.MustCompile(`data-fui-plugin[a-z-]*`)

func tokensIn(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	set := map[string]bool{}
	for _, m := range pluginAttrPattern.FindAllString(string(raw), -1) {
		set[strings.TrimRight(m, "-")] = true
	}
	return set
}

func funcBody(code, marker string) string {
	start := strings.Index(code, marker)
	if start < 0 {
		return ""
	}
	depth := 0
	for i := start; i < len(code); i++ {
		switch code[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return code[start : i+1]
			}
		}
	}
	return code[start:]
}

func TestPluginAttrsAreDocumented(t *testing.T) {
	const archPath = "../docs/content/runtime-contract.md"
	documented := tokensIn(t, archPath)
	used := map[string]bool{}
	for _, p := range []string{"mount.go", "host/pluginhost.js"} {
		for tok := range tokensIn(t, p) {
			used[tok] = true
		}
	}
	var missing []string
	for tok := range used {
		if !documented[tok] {
			missing = append(missing, tok)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("undocumented data-fui-plugin* attrs in %s: %v", archPath, missing)
	}
}

func TestBrokerThemeTokenListMatchesTheme(t *testing.T) {
	js := string(brokerJSBytes)
	start := strings.Index(js, "const THEME_TOKENS = [")
	if start < 0 {
		t.Fatal("THEME_TOKENS missing")
	}
	end := strings.Index(js[start:], "];")
	if end < 0 {
		t.Fatal("THEME_TOKENS unterminated")
	}
	inJS := map[string]bool{}
	for _, m := range regexp.MustCompile(`"--([A-Za-z0-9_-]+)"`).FindAllStringSubmatch(js[start:start+end], -1) {
		inJS[m[1]] = true
	}
	canonical := style.TokenNames()
	if len(canonical) == 0 {
		t.Fatal("style.TokenNames() empty")
	}
	for _, name := range canonical {
		if !inJS[name] {
			t.Errorf("theme token %q missing from broker THEME_TOKENS", name)
		}
		delete(inJS, name)
	}
	for extra := range inJS {
		t.Errorf("extra token %q in broker THEME_TOKENS", extra)
	}
}

func TestBrokerJS_ValidatesMessageSource(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	for _, want := range []string{"contentWindow === event.source", "msg.v !== ENVELOPE_VERSION", `msg.src !== "plugin"`} {
		if !strings.Contains(code, want) {
			t.Errorf("broker missing %q", want)
		}
	}
}

func TestBrokerJS_NeverEmitsAllowSameOrigin(t *testing.T) {
	for line := range strings.SplitSeq(string(brokerJSBytes), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if idx := strings.Index(trimmed, "//"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		if strings.Contains(trimmed, "allow-same-origin") {
			t.Errorf("allow-same-origin in executable code: %q", strings.TrimSpace(line))
		}
	}
}

func caseSlice(code, label string) string {
	idx := strings.Index(code, label)
	if idx < 0 {
		return ""
	}
	s := code[idx:]
	if end := strings.Index(s, "break;"); end >= 0 {
		return s[:end]
	}
	return s
}

func TestBrokerJS_FallbackLifecycle(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	if !strings.Contains(code, `querySelector("[data-fui-plugin-fallback]")`) {
		t.Error("broker must locate fallback node")
	}
	if !strings.Contains(caseSlice(code, `case "bootError":`), "showFallback(st)") {
		t.Error("bootError must showFallback")
	}
	if !strings.Contains(caseSlice(code, `case "ready":`), "showFrame(st)") {
		t.Error("ready must showFrame")
	}
	if !strings.Contains(funcBody(code, "function mountMarker("), "showFallback(st)") {
		t.Error("mountMarker must showFallback")
	}
	if !strings.Contains(funcBody(code, "function cleanup("), "showFallback(st)") {
		t.Error("cleanup must showFallback")
	}
}

func TestBrokerPostsToFrameWithWildcardOrigin(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	if !strings.Contains(code, `frame.contentWindow.postMessage(env, "*")`) {
		t.Fatal(`broker must postMessage(env, "*")`)
	}
	for _, line := range strings.Split(code, "\n") {
		l := strings.TrimSpace(line)
		if strings.Contains(l, "postMessage(") && !strings.Contains(l, `postMessage(env, "*")`) && !strings.Contains(l, `postMessage(fallback, "*")`) {
			t.Errorf("non-wildcard postMessage: %s", l)
		}
	}
	if strings.Contains(code, "event.origin") || !strings.Contains(code, "event.source") {
		t.Error("broker must gate on event.source, never event.origin")
	}
}

func TestChannelPendingMapsArePrototypeFree(t *testing.T) {
	client, broker := jstest.NonCommentJS(string(frameClientJSBytes)), jstest.NonCommentJS(string(brokerJSBytes))
	for _, want := range []string{"pending = Object.create(null)", "pending[msg.id]"} {
		if !strings.Contains(client, want) {
			t.Errorf("frame client missing %q", want)
		}
	}
	for _, want := range []string{"pending: Object.create(null)", "st.pending = Object.create(null)", "st.pending[msg.id]"} {
		if !strings.Contains(broker, want) {
			t.Errorf("broker missing %q", want)
		}
	}
	for name, src := range map[string]string{"client": client, "broker": broker} {
		if strings.Contains(src, "pending = {}") || strings.Contains(src, "pending: {}") {
			t.Errorf("%s declares literal {} pending map", name)
		}
	}
}

func TestBrokerRedInboundSaturation(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	body := funcBody(code, "function handleRequest(")
	if body == "" {
		t.Fatal("handleRequest not found")
	}
	disp := strings.Index(body, "then(run")
	if disp < 0 {
		disp = strings.Index(body, "handler(")
	}
	lower, boundAt := strings.ToLower(body), -1
	for _, m := range []string{"max_inflight", "e_saturated", "saturat", "inflight", "in_flight", "semaphore"} {
		if i := strings.Index(lower, m); i >= 0 && (boundAt < 0 || i < boundAt) {
			boundAt = i
		}
	}
	if boundAt < 0 || (disp >= 0 && boundAt > disp) {
		t.Errorf("handleRequest lacks pre-dispatch saturation bound:\n%s", body)
	}
	if !strings.Contains(body, "reply(") || !(strings.Contains(body, "E_SATURATED") || strings.Contains(lower, "saturat") || strings.Contains(body, "E_BUSY")) {
		t.Errorf("handleRequest lacks saturation reply:\n%s", body)
	}
}

func TestFrameClientJS_ValidatesMessageSource(t *testing.T) {
	code := jstest.NonCommentJS(string(frameClientJSBytes))
	if !strings.Contains(code, "event.source === window.parent") && !strings.Contains(code, "window.parent === event.source") {
		t.Error("onMessage must check event.source === window.parent")
	}
	if !strings.Contains(code, "msg.v !== ENVELOPE_VERSION") || !strings.Contains(code, `msg.src !== "host"`) {
		t.Error("onMessage must check version and src:host")
	}
}

func TestFrameClientJS_PostsWithWildcardTargetOrigin(t *testing.T) {
	if !strings.Contains(string(frameClientJSBytes), `postMessage(env, "*")`) {
		t.Error(`postToHost must use targetOrigin "*"`)
	}
}

func TestFrameClientJS_NoExternalURLs(t *testing.T) {
	for _, line := range jstest.ExternalURLCodeLines(string(frameClientJSBytes)) {
		t.Errorf("external URL in executable code: %q", line)
	}
}

func TestEnvelopeVersionsAgree(t *testing.T) {
	re := regexp.MustCompile(`ENVELOPE_VERSION = (\d+)`)
	b, c := re.FindStringSubmatch(string(brokerJSBytes)), re.FindStringSubmatch(string(frameClientJSBytes))
	if b == nil || c == nil || b[1] != c[1] {
		t.Fatalf("envelope versions disagree: broker=%v client=%v", b, c)
	}
}

func TestChannelContractPins(t *testing.T) {
	broker, client := string(brokerJSBytes), string(frameClientJSBytes)
	for _, s := range []string{"MAX_INFLIGHT = 64", `"E_SATURATED"`, `"E_TEARDOWN"`, `"E_NO_HANDLER"`, `"E_HANDLER"`, `"E_SEND"`} {
		if !strings.Contains(broker, s) || !strings.Contains(client, s) {
			t.Errorf("channel contract literal %s missing from broker or client", s)
		}
	}
	for _, s := range []string{
		"st.requestHandlers[msg.method]", "onRequest: function (method, handler)",
		"pending: Object.create(null)", "st.pending = Object.create(null)",
		"Object.keys(st.pending).length >= MAX_INFLIGHT",
	} {
		if !strings.Contains(broker, s) {
			t.Errorf("broker missing %q", s)
		}
	}
	if !strings.Contains(client, "Object.keys(pending).length >= MAX_INFLIGHT") {
		t.Error("frame client missing saturation check")
	}
	if !strings.Contains(funcBody(broker, "function cleanup("), `"E_TEARDOWN"`) {
		t.Error("broker cleanup must reject with E_TEARDOWN")
	}
}

func TestRegisterFrameClientRoute_Idempotent(t *testing.T) {
	rt := router.New()
	RegisterFrameClientRoute(rt)
	RegisterFrameClientRoute(rt)
	RegisterFrameClientRoute(rt)
	n := 0
	for _, rr := range rt.Routes() {
		if rr.Method == FrameClientRouteMethod && rr.Pattern == FrameClientScriptURL {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("frame client route registered %d times, want 1", n)
	}
}

func TestFrameClientRouteServedFramed(t *testing.T) {
	rt := router.New()
	RegisterFrameClientRoute(rt)
	srv := httptest.NewServer(rt)
	defer srv.Close()
	resp, body := httpGetOK(t, srv.URL+FrameClientScriptURL)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") ||
		resp.Header.Get("Cross-Origin-Resource-Policy") != "cross-origin" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || len(body) == 0 {
		t.Errorf("unexpected frame client headers: %v len=%d", resp.Header, len(body))
	}
}

func captureWarnings() (*slog.Logger, *strings.Builder) {
	var buf strings.Builder
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})), &buf
}

func warnCount(buf *strings.Builder) int { return strings.Count(buf.String(), "level=WARN") }

func scannerModule(t *testing.T, feature string) ClientModule {
	t.Helper()
	m, err := NewClientModule("scanner", Manifest{
		Entry: "/__gofastr/plugin/scanner/scan.html", Sandbox: []string{"allow-scripts"},
		HostRequirements: []string{HostRequirementPrefix + feature},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestValidateRejectsAllowSameOrigin(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{"allow-scripts", "allow-same-origin"}}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-same-origin") {
		t.Fatalf("got %v, want allow-same-origin rejection", err)
	}
}

func TestManifestValidateRequiresAllowScriptsWhenSandboxSpecified(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{}}).Validate(); err != nil {
		t.Fatalf("empty sandbox rejected: %v", err)
	}
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{"allow-forms"}}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-scripts") {
		t.Fatalf("got %v, want allow-scripts error", err)
	}
}

func TestManifestValidateEntryRequired(t *testing.T) {
	if err := (Manifest{Sandbox: []string{"allow-scripts"}}).Validate(); err == nil || !strings.Contains(err.Error(), "entry") {
		t.Fatalf("got %v, want entry error", err)
	}
}

func TestManifestValidateRejectsUnknownIsolation(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Isolation: "same-origin-component"}).Validate(); err == nil || !strings.Contains(err.Error(), "unsupported isolation") {
		t.Fatalf("got %v, want unsupported isolation", err)
	}
}

func TestManifestValidateAcceptsV1Fixpoint(t *testing.T) {
	for _, iso := range []string{IsolationSandboxOpaque, ""} {
		if err := (Manifest{Entry: "/p/editor.html", Isolation: iso, Sandbox: []string{"allow-scripts"}}).Validate(); err != nil {
			t.Fatalf("isolation %q rejected: %v", iso, err)
		}
	}
}

func TestManifestSandboxString(t *testing.T) {
	for _, c := range []struct {
		sandbox []string
		want    string
	}{
		{nil, "allow-scripts"}, {[]string{}, "allow-scripts"},
		{[]string{"allow-scripts"}, "allow-scripts"}, {[]string{"allow-scripts", "allow-popups"}, "allow-scripts allow-popups"},
	} {
		if got := (Manifest{Sandbox: c.sandbox}).SandboxString(); got != c.want {
			t.Errorf("SandboxString(%v)=%q want %q", c.sandbox, got, c.want)
		}
	}
}

func TestManifestSandboxString_StripsSameOriginForcesScripts(t *testing.T) {
	for _, c := range []struct {
		sandbox []string
		want    string
	}{
		{[]string{"allow-scripts", "allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-popups", "allow-same-origin"}, "allow-scripts allow-popups"},
		{[]string{"allow-scripts", "allow-scripts"}, "allow-scripts"},
		{[]string{" allow-scripts ", "allow-same-origin "}, "allow-scripts"},
		{[]string{"allow-forms", "allow-same-origin", "allow-forms"}, "allow-scripts allow-forms"},
		{[]string{"Allow-Same-Origin"}, "allow-scripts"},
		{[]string{"ALLOW-SAME-ORIGIN"}, "allow-scripts"},
		{[]string{"x allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-scripts allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-popups ALLOW-SAME-ORIGIN allow-forms"}, "allow-scripts allow-popups allow-forms"},
	} {
		got := (Manifest{Sandbox: c.sandbox}).SandboxString()
		if got != c.want || strings.Contains(got, "allow-same-origin") || !strings.Contains(got, "allow-scripts") {
			t.Errorf("SandboxString(%v)=%q want %q", c.sandbox, got, c.want)
		}
	}
}

func TestNewClientModule_ValidatesManifest(t *testing.T) {
	if _, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts", "allow-same-origin"}}, nil); err == nil {
		t.Fatal("accepted allow-same-origin")
	}
	if _, err := NewClientModule("", Manifest{Entry: "/e.html"}, nil); err == nil {
		t.Fatal("accepted empty name")
	}
	if cm, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}}, nil); err != nil || cm.Name != "p" {
		t.Fatalf("valid module: %v %+v", err, cm)
	}
}

func TestBrokerJS_SandboxForIsAuthoritative(t *testing.T) {
	js := string(brokerJSBytes)
	if strings.Contains(js, `manifest.sandbox.join(" ")`) {
		t.Error("sandboxFor must not join manifest.sandbox verbatim")
	}
	for _, want := range []string{"ALLOWED_SANDBOX", `unshift("allow-scripts")`, `.toLowerCase().split(/\s+/)`} {
		if !strings.Contains(js, want) {
			t.Errorf("sandboxFor missing %q", want)
		}
	}
}

func TestManifestValidate_CaseAndWhitespaceSameOrigin(t *testing.T) {
	for _, sb := range [][]string{{"allow-scripts", "Allow-Same-Origin"}, {"allow-scripts", "ALLOW-SAME-ORIGIN"}, {"allow-scripts x allow-same-origin"}} {
		if err := (Manifest{Entry: "/e.html", Sandbox: sb}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-same-origin") {
			t.Errorf("Validate(%v) = %v", sb, err)
		}
	}
}

func TestManifestValidateRejectsBadCSP(t *testing.T) {
	for _, kw := range []string{
		"'unsafe-eval'", "'unsafe-inline'", "https://evil.example", "data:", "*",
		"wasm-unsafe-eval", "'WASM-UNSAFE-EVAL'", "'wasm-unsafe-eval'; connect-src *",
		"'wasm-unsafe-eval' 'unsafe-inline'", "'wasm-unsafe-eval", "wasm-unsafe-eval'", " 'wasm-unsafe-eval' ", "",
	} {
		if err := (Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: []string{kw}}).Validate(); err == nil || !strings.Contains(err.Error(), "csp") {
			t.Errorf("Validate(%q) = %v, want csp error", kw, err)
		}
	}
}

func TestManifestValidateAcceptsWasmKeyword(t *testing.T) {
	for _, csp := range [][]string{{"'wasm-unsafe-eval'"}, {"'wasm-unsafe-eval'", "'wasm-unsafe-eval'"}} {
		if err := (Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: csp}).Validate(); err != nil {
			t.Errorf("Validate(%v) = %v", csp, err)
		}
	}
}

func TestNewClientModuleRejectsBadCSP(t *testing.T) {
	if _, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: []string{"'unsafe-eval'"}}, nil); err == nil || !strings.Contains(err.Error(), "csp") {
		t.Fatalf("got %v, want csp error", err)
	}
}

func TestSandboxDropsEscapeTokens(t *testing.T) {
	for _, c := range []struct {
		name    string
		sandbox []string
		banned  string
	}{
		{"popup escape", []string{"allow-scripts", "allow-popups", "allow-popups-to-escape-sandbox"}, "allow-popups-to-escape-sandbox"},
		{"top navigation", []string{"allow-scripts", "allow-top-navigation"}, "allow-top-navigation"},
		{"top navigation by user", []string{"allow-scripts", "allow-top-navigation-by-user-activation"}, "allow-top-navigation-by-user-activation"},
		{"downloads", []string{"allow-scripts", "allow-downloads"}, "allow-downloads"},
		{"case + whitespace obfuscated", []string{"  Allow-Popups-To-Escape-Sandbox   allow-scripts "}, "allow-popups-to-escape-sandbox"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Manifest{Sandbox: c.sandbox}.SandboxString()
			if strings.Contains(got, c.banned) || !strings.Contains(got, "allow-scripts") {
				t.Errorf("SandboxString=%q banned=%q", got, c.banned)
			}
		})
	}
	got := Manifest{Sandbox: []string{"allow-scripts", "allow-forms", "allow-modals", "allow-pointer-lock", "allow-orientation-lock", "allow-presentation", "allow-popups"}}.SandboxString()
	for _, want := range []string{"allow-forms", "allow-modals", "allow-pointer-lock", "allow-popups"} {
		if !strings.Contains(got, want) {
			t.Errorf("dropped legitimate %q: %q", want, got)
		}
	}
}

func TestManifestRejectsOffOriginEntry(t *testing.T) {
	for _, entry := range []string{
		"https://evil.example/x.html", "http://evil.example/x.html", "//evil.example/x.html",
		"javascript:alert(1)", "data:text/html,<script>alert(1)</script>",
		`\\evil.example\x.html`, `/\evil.example/x.html`, "relative/path.html", "/plugin/x.html\nX-Injected: 1",
	} {
		if err := (Manifest{Entry: entry, Schema: "v1"}).Validate(); err == nil {
			t.Errorf("Validate accepted off-origin entry %q", entry)
		}
	}
}

func TestManifestAcceptsSameOriginAbsolutePath(t *testing.T) {
	for _, entry := range []string{"/__gofastr/plugin/wysiwyg/editor.html", "/__gofastr/plugin/wysiwyg/editor.html?v=2", "/plugins/x/index.html"} {
		if err := (Manifest{Entry: entry, Schema: "v1"}).Validate(); err != nil {
			t.Errorf("Validate rejected %q: %v", entry, err)
		}
	}
}

func TestBrokerJSValidatesEntry(t *testing.T) {
	js := string(brokerJSBytes)
	if !strings.Contains(js, "safeEntry") {
		t.Fatal("pluginhost.js missing safeEntry")
	}
	for line := range strings.SplitSeq(js, "\n") {
		if strings.Contains(line, `setAttribute("src"`) && !strings.Contains(line, "entry") {
			t.Errorf("iframe src not from entry: %q", strings.TrimSpace(line))
		}
	}
}

func TestBrokerJSSandboxIsAllowList(t *testing.T) {
	js := string(brokerJSBytes)
	if strings.Contains(js, "SAME_ORIGIN_COLLAPSING") || !strings.Contains(js, "ALLOWED_SANDBOX") {
		t.Fatal("pluginhost.js sandbox must use ALLOWED_SANDBOX")
	}
	for tok := range allowedSandboxTokens {
		if !strings.Contains(js, `"`+tok+`"`) {
			t.Errorf("JS allow-list missing %q", tok)
		}
	}
	for _, tok := range []string{"allow-same-origin", "allow-popups-to-escape-sandbox", "allow-top-navigation", "allow-top-navigation-by-user-activation", "allow-downloads"} {
		if strings.Contains(js, `"`+tok+`": true`) {
			t.Errorf("JS allow-list grants %q", tok)
		}
	}
}

func TestManifestValidateHostRequirementGrammar(t *testing.T) {
	for _, tok := range []string{"permissions-policy:camera", "permissions-policy:geolocation", "permissions-policy:clipboard-write", "  PERMISSIONS-POLICY:Camera  "} {
		if err := (Manifest{Entry: "/e.html", HostRequirements: []string{tok}}).Validate(); err != nil {
			t.Errorf("Validate(%q) = %v", tok, err)
		}
	}
	for _, c := range []struct{ tok, wantIn string }{
		{"", "unknown grammar"}, {"   ", "unknown grammar"}, {"permissions:camera", "unknown grammar"},
		{"capability:document:read", "unknown grammar"}, {"permissions-policy:", "not a known permissions-policy feature"},
		{"permissions-policy:camrea", `"camrea" is not a known permissions-policy feature`},
		{"permissions-policy:camera; microphone=()", "not a known"}, {"permissions-policy:camera=(self)", "not a known"},
		{"permissions-policy:camera microphone", "not a known"}, {"allow-scripts", "unknown grammar"},
	} {
		if err := (Manifest{Entry: "/e.html", HostRequirements: []string{c.tok}}).Validate(); err == nil || !strings.Contains(err.Error(), c.wantIn) {
			t.Errorf("Validate(%q) = %v want %q", c.tok, err, c.wantIn)
		}
	}
	if err := (Manifest{Entry: "/e.html"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckWarnsOnDeniedFeature(t *testing.T) {
	log, buf := captureWarnings()
	charts, err := NewClientModule("charts", Manifest{Entry: "/c.html", HostRequirements: []string{"permissions-policy:fullscreen"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	CheckHostRequirements(log, "geolocation=(), microphone=(), camera=()", scannerModule(t, "camera"), charts)
	out := buf.String()
	if warnCount(buf) != 1 {
		t.Fatalf("want 1 warning, got %d:\n%s", warnCount(buf), out)
	}
	for _, want := range []string{`plugin=scanner`, `requirement=permissions-policy:camera`, `camera=(self)`} {
		if !strings.Contains(out, want) {
			t.Errorf("warning missing %q:\n%s", want, out)
		}
	}
}

func TestCheckWarnsAcrossParenCommas(t *testing.T) {
	log, buf := captureWarnings()
	CheckHostRequirements(log, "camera=(self, https://a.example), microphone=()", scannerModule(t, "microphone"))
	if warnCount(buf) != 1 || !strings.Contains(buf.String(), "requirement=permissions-policy:microphone") {
		t.Fatalf("unexpected warnings:\n%s", buf.String())
	}
}

func TestCheckSilentWhenGrantedOrUndecidable(t *testing.T) {
	for _, c := range []struct{ name, policy, feat string }{
		{"self grant", "camera=(self)", ""}, {"wildcard grant", "camera=*", ""},
		{"origin-list grant", "camera=(self, https://a.example)", ""}, {"feature absent", "geolocation=(), microphone=()", ""},
		{"granted amid denials", "geolocation=(), camera=(self), microphone=()", ""}, {"bare feature", "camera", ""},
		{"empty policy non-default feat", "", "usb"}, {"comma inside allowlist", "camera=(self, https://a.example), microphone=()", ""},
		{"dup grant first", "camera=(self), camera=()", ""}, {"dup grant second", "camera=(), camera=(self)", ""}, {"padded empty", "camera=( )", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			feat := c.feat
			if feat == "" {
				feat = "camera"
			}
			log, buf := captureWarnings()
			CheckHostRequirements(log, c.policy, scannerModule(t, feat))
			if warnCount(buf) != 0 {
				t.Fatalf("want 0 warnings, got:\n%s", buf.String())
			}
		})
	}
}

func TestCheckNeverPanicsOnHostileInput(t *testing.T) {
	hostile := []string{
		"", "(", "))", "(())", "=()", ";;;", "====", "camera=(", "camera=)", "camera=();;;",
		"ünïcode=()", "camera=(ünïcode, self)", strings.Repeat("(", 64), strings.Repeat("camera=(),", 64), "permissions-policy:camera=()",
	}
	garbage := []ClientModule{{}, {Name: "raw", Manifest: Manifest{HostRequirements: []string{"", "nope:nah", "permissions-policy:camera", "permissions-policy:"}}}}
	log, buf := captureWarnings()
	for _, p := range hostile {
		CheckHostRequirements(log, p, garbage...)
		CheckHostRequirements(log, p)
	}
	CheckHostRequirements(nil, "camera=(self)", garbage...)
	if warnCount(buf) == 0 {
		t.Fatal("expected at least one warning")
	}
}

func TestCheckHostRequirementsEmptyMeansDefault(t *testing.T) {
	rec := httptest.NewRecorder()
	middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	emitted := rec.Header().Get("Permissions-Policy")
	if !strings.Contains(emitted, "camera=()") {
		t.Fatalf("default header=%q", emitted)
	}
	for _, feat := range []string{"camera", "microphone", "geolocation"} {
		le, be := captureWarnings()
		CheckHostRequirements(le, "", scannerModule(t, feat))
		lr, br := captureWarnings()
		CheckHostRequirements(lr, emitted, scannerModule(t, feat))
		if warnCount(be) != 1 || warnCount(br) != 1 {
			t.Errorf("%s: empty=%d real=%d", feat, warnCount(be), warnCount(br))
		}
	}
}

func TestWhitespacePolicyIsNotTheDefault(t *testing.T) {
	log, buf := captureWarnings()
	CheckHostRequirements(log, " ", scannerModule(t, "camera"))
	if warnCount(buf) != 0 {
		t.Errorf("whitespace policy warned: %s", buf.String())
	}
}

func TestDenyRuleRequiresAllDirectivesEmpty(t *testing.T) {
	for _, p := range []string{"camera=()", "camera=(), geolocation=()", "geolocation=(), camera=()", "CAMERA=()", "camera = ()", " geolocation=() , camera=() ", "microphone=(), camera=(), camera=()"} {
		if !policyDeniesFeature(p, "camera") {
			t.Errorf("policyDeniesFeature(%q) = false", p)
		}
	}
	for _, p := range []string{"camera=(self)", "camera=(self), camera=()", "camera=*, camera=()", "camera=(https://a.example), camera=()", "fullscreen=(camera)", "camera=(())", "screen-orientation=()", ""} {
		if policyDeniesFeature(p, "camera") {
			t.Errorf("policyDeniesFeature(%q) = true", p)
		}
	}
	for _, tc := range []struct {
		policy string
		warns  int
	}{{"camera=()", 1}, {"camera=(self), camera=()", 0}, {"camera=(), camera=*", 0}} {
		log, buf := captureWarnings()
		CheckHostRequirements(log, tc.policy, scannerModule(t, "camera"))
		if warnCount(buf) != tc.warns {
			t.Errorf("%q warned %d want %d", tc.policy, warnCount(buf), tc.warns)
		}
	}
}

func TestAllow_NilGrantDeniesEvenUnscopedSession(t *testing.T) {
	for _, c := range []string{"document:write", "upload:images", "theme:read"} {
		if Allow(context.Background(), nil, c) {
			t.Errorf("empty grant allowed %q", c)
		}
	}
}

func TestAllow_GrantedCapabilityPassesUnscopedSession(t *testing.T) {
	ctx := context.Background()
	if !Allow(ctx, []string{"document:write"}, "document:write") || Allow(ctx, []string{"document:write"}, "upload:images") {
		t.Error("unexpected unscoped session Allow result")
	}
}

func TestAllow_WildcardGrant(t *testing.T) {
	if !Allow(context.Background(), []string{"*:*"}, "anything:goes") {
		t.Error("*:* grant denied")
	}
}

func TestAllow_ScopedTokenIntersectsGrant(t *testing.T) {
	ctx := access.WithHeldScopes(context.Background(), []string{"document:write"})
	if !Allow(ctx, []string{"document:write", "upload:images"}, "document:write") || Allow(ctx, []string{"document:write", "upload:images"}, "upload:images") {
		t.Error("scoped token intersection failed")
	}
}

func TestAllow_PluginGrantIsCeiling(t *testing.T) {
	if Allow(access.WithHeldScopes(context.Background(), []string{"*:*"}), []string{"document:read"}, "document:write") {
		t.Error("token exceeded plugin grant ceiling")
	}
}

func TestGuard_BlocksDeniedRunsAllowed(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusOK) })
	rec := httptest.NewRecorder()
	Guard(nil, "document:write", next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if called || rec.Code != http.StatusForbidden || body["error"] != "E_CAPABILITY_DENIED" {
		t.Fatalf("denied: called=%v code=%d body=%v", called, rec.Code, body)
	}
	rec = httptest.NewRecorder()
	Guard([]string{"document:write"}, "document:write", next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("allowed: called=%v code=%d", called, rec.Code)
	}
}

func TestMountMarker_FallbackInsideMarker(t *testing.T) {
	html := string(MountMarker(MountConfig{Plugin: "chart", Fallback: render.HTML(`<svg class="chart"><rect/></svg>`)}))
	if !strings.Contains(html, `<div data-fui-plugin-fallback><svg class="chart"><rect/></svg></div></div>`) || strings.Contains(html, "&lt;svg") {
		t.Fatalf("bad fallback marker:\n%s", html)
	}
}

func TestMountMarker_NoFallbackNoWrapper(t *testing.T) {
	if html := string(MountMarker(MountConfig{Plugin: "chart"})); strings.Contains(html, "data-fui-plugin-fallback") {
		t.Fatalf("unexpected fallback wrapper:\n%s", html)
	}
}

func TestMountMarker_EscapesValues(t *testing.T) {
	p := `"><script>alert(1)</script>`
	html := string(MountMarker(MountConfig{
		Plugin: p, DocID: p, Capabilities: p, Doc: p,
		Attributes: []Attribute{{Name: "data-x", Value: p}}, Fields: []Field{{Name: p, Value: p}},
	}))
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("unescaped payload:\n%s", html)
	}
}

func TestMountMarker_DropsUnsafeAttributeName(t *testing.T) {
	html := string(MountMarker(MountConfig{
		Plugin:     "wysiwyg",
		Attributes: []Attribute{{Name: `x" onload="alert(1)`, Value: "v"}, {Name: "data-fui-plugin-for", Value: "body_html"}},
	}))
	if strings.Contains(html, "onload") || !strings.Contains(html, `data-fui-plugin-for="body_html"`) {
		t.Fatalf("bad attribute filtering:\n%s", html)
	}
}

func TestValidAttributeName(t *testing.T) {
	for _, s := range []string{"data-fui-plugin-for", "data-x", "aria-label", "id", "data:ns", "role"} {
		if !validAttributeName(s) {
			t.Errorf("validAttributeName(%q) = false", s)
		}
	}
	for _, s := range []string{"", "1abc", "data x", `x"y`, "x=y", "x>y", "x/y", "x<y", "-lead", "onclick", "onmouseover", "ONLOAD", "onError"} {
		if validAttributeName(s) {
			t.Errorf("validAttributeName(%q) = true", s)
		}
	}
}

func TestAssetServerPreGzipAndETag(t *testing.T) {
	body := []byte(strings.Repeat("console.log('gofastr plugin asset');\n", 40))
	pngBody := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02, 0x03}, 90)
	rt := router.New()
	htmlBody := []byte(strings.Repeat(`<a href="/pricing">Pricing</a>`, 40))
	srv := NewAssetServer(embeddedHost, "/__p", []AssetSpec{{Name: "host/pluginhost.js"}})
	for name, a := range map[string]struct {
		contentType string
		body        []byte
	}{
		"data.json":   {"application/json", bytes.Repeat([]byte(`{"k":"value"}`), 50)},
		"icon.svg":    {"image/svg+xml", bytes.Repeat([]byte(`<svg><path d="M0 0"/></svg>`), 30)},
		"img.png":     {"image/png", pngBody},
		"editor.html": {"text/html; charset=utf-8", htmlBody},
		"page.xhtml":  {"application/xhtml+xml", htmlBody},
	} {
		srv.AddBytes("/__p/"+name, a.contentType, name == "editor.html", a.body)
	}
	srv.AddBytes("/__p/extra.js", "text/javascript; charset=utf-8", false, body)
	srv.Register(rt)

	for path, want := range map[string][]byte{"/__p/host/pluginhost.js": brokerJSBytes, "/__p/extra.js": body} {
		assertPreGzipAndETag(t, rt, path, want)
		assertGzipETagThroughCompress(t, rt, path)
	}
	assertExtraGzipCases(t, rt, pngBody, htmlBody)
}

//go:embed host/pluginhost.js
var embeddedHost embed.FS

// TestAssetsFollowTheirSource changes what was registered: AddBytes keeps the
// bytes it was given, and a filesystem that is not embedded is read again.
func TestAssetsFollowTheirSource(t *testing.T) {
	old, changed := strings.Repeat("a", 1024), strings.Repeat("b", 1024)
	given := []byte(old)
	files := fstest.MapFS{"app.js": {Data: []byte(old)}}
	rt := router.New()
	srv := NewAssetServer(files, "/__p", []AssetSpec{{Name: "app.js"}})
	srv.AddBytes("/__p/extra.js", "text/javascript", false, given)
	srv.Register(rt)
	copy(given, changed)
	files["app.js"] = &fstest.MapFile{Data: []byte(changed)}
	for _, tc := range []struct{ path, accept, want string }{
		{"/__p/extra.js", "", old}, {"/__p/extra.js", "gzip", old}, {"/__p/app.js", "", changed}, {"/__p/app.js", "gzip", changed},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Accept-Encoding", tc.accept)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		body := io.Reader(rec.Body)
		if rec.Header().Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(body)
			if err != nil {
				t.Fatal(err)
			}
			body = zr
		}
		if got, err := io.ReadAll(body); err != nil || string(got) != tc.want {
			t.Errorf("%s with Accept-Encoding %q: got %.4q (%v), want %.4q", tc.path, tc.accept, got, err, tc.want)
		}
	}
}

func assertExtraGzipCases(t *testing.T, rt *router.Router, pngBody, htmlBody []byte) {
	t.Helper()
	for _, path := range []string{"/__p/data.json", "/__p/icon.svg"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Add("Accept-Encoding", "deflate")
		req.Header.Add("Accept-Encoding", "gzip;q=0.5")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s multi-line gzip: code=%d ce=%q", path, rec.Code, rec.Header().Get("Content-Encoding"))
		}
	}
	for _, tc := range []struct{ header, value, encoding string }{
		{"Accept-Encoding", "gzip;q=bogus", ""},
		{"Accept-Encoding", "br, *;q=0.1", "gzip"},
		{"If-None-Match", `"a,*,b"`, ""},
		{"If-None-Match", "*", "304"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/__p/extra.js", nil)
		req.Header.Set(tc.header, tc.value)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		got := rec.Header().Get("Content-Encoding")
		if rec.Code == http.StatusNotModified {
			got = "304"
		}
		if got != tc.encoding {
			t.Errorf("%s: %s: answered %q, want %q", tc.header, tc.value, got, tc.encoding)
		}
	}
	reqPNG := httptest.NewRequest(http.MethodGet, "/__p/img.png", nil)
	reqPNG.Header.Set("Accept-Encoding", "gzip")
	recPNG := httptest.NewRecorder()
	rt.ServeHTTP(recPNG, reqPNG)
	if recPNG.Code != http.StatusOK || recPNG.Header().Get("Content-Encoding") != "" || !bytes.Equal(recPNG.Body.Bytes(), pngBody) {
		t.Fatalf("png should not be gzipped: code=%d ce=%q", recPNG.Code, recPNG.Header().Get("Content-Encoding"))
	}
	for _, path := range []string{"/__p/editor.html", "/__p/page.xhtml"} {
		reqHTML := httptest.NewRequest(http.MethodGet, path, nil)
		reqHTML.Header.Set("Accept-Encoding", "gzip")
		recHTML := httptest.NewRecorder()
		rt.ServeHTTP(recHTML, reqHTML)
		if recHTML.Code != http.StatusOK || recHTML.Header().Get("Content-Encoding") != "" || !bytes.Equal(recHTML.Body.Bytes(), htmlBody) {
			t.Fatalf("%s should not be pre-gzipped: code=%d ce=%q", path, recHTML.Code, recHTML.Header().Get("Content-Encoding"))
		}
	}
}

func assertGzipETagThroughCompress(t *testing.T, rt *router.Router, path string) {
	t.Helper()
	h := middleware.Compress()(rt)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("%s compress wrap: code=%d ce=%q", path, rec.Code, rec.Header().Get("Content-Encoding"))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.HasSuffix(etag, `-gzip"`) {
		t.Fatalf("%s compress wrap ETag = %q", path, etag)
	}
	req304 := httptest.NewRequest(http.MethodGet, path, nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("%s compress wrap 304: code=%d len=%d etag=%q", path, rec304.Code, rec304.Body.Len(), rec304.Header().Get("ETag"))
	}
}

func assertPreGzipAndETag(t *testing.T, rt *router.Router, path string, body []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("%s gzip: code=%d ce=%q vary=%q", path, rec.Code, rec.Header().Get("Content-Encoding"), rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("%s gzip reader: %v", path, err)
	}
	got, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || string(got) != string(body) {
		t.Fatalf("%s gunzip mismatch: err=%v len=%d", path, err, len(got))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.HasSuffix(etag, `-gzip"`) {
		t.Fatalf("%s gzip ETag = %q, want -gzip suffix", path, etag)
	}
	req304 := httptest.NewRequest(http.MethodGet, path, nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", "W/"+etag)
	rec304 := httptest.NewRecorder()
	rt.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("%s gzip 304: code=%d len=%d", path, rec304.Code, rec304.Body.Len())
	}
	reqCross := httptest.NewRequest(http.MethodGet, path, nil)
	reqCross.Header.Set("If-None-Match", etag)
	recCross := httptest.NewRecorder()
	rt.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusOK || recCross.Header().Get("ETag") == etag {
		t.Fatalf("%s identity request matched gzip ETag: code=%d etag=%q", path, recCross.Code, recCross.Header().Get("ETag"))
	}
	reqNoGz := httptest.NewRequest(http.MethodGet, path, nil)
	reqNoGz.Header.Set("Accept-Encoding", "gzip;q=0")
	recNoGz := httptest.NewRecorder()
	rt.ServeHTTP(recNoGz, reqNoGz)
	if recNoGz.Code != http.StatusOK || recNoGz.Header().Get("Content-Encoding") != "" || recNoGz.Body.String() != string(body) {
		t.Fatalf("%s gzip;q=0: code=%d ce=%q", path, recNoGz.Code, recNoGz.Header().Get("Content-Encoding"))
	}
}

func BenchmarkAssetServerEmbedded(b *testing.B) {
	rt := router.New()
	NewAssetServer(embeddedHost, "/__p", []AssetSpec{{Name: "host/pluginhost.js"}}).Register(rt)
	req := httptest.NewRequest(http.MethodGet, "/__p/host/pluginhost.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("code=%d", rec.Code)
		}
	}
}
