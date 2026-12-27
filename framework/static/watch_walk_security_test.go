package static

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func hostWithStaticSource(a *coreapp.App, src string, viaFS bool) *uihost.UIHost {
	if viaFS {
		h := uihost.New(a)
		h.SetStaticFS(os.DirFS(src))
		return h
	}
	return uihost.New(a, uihost.WithStaticDir(src))
}

func TestRedirectPageRefusesUnsafeScheme(t *testing.T) {
	for _, href := range []string{"javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,x", "vbscript:x"} {
		page := strings.ToLower(redirectPage(context.Background(), href, ""))
		for _, bad := range []string{"javascript:", "data:", "vbscript:"} {
			if strings.Contains(page, bad) {
				t.Fatalf("redirect page for %q carries %q:\n%s", href, bad, page)
			}
		}
	}
	assertContainsAll(t, "redirectPage", redirectPage(context.Background(), "/new/path", ""), `href="/new/path"`, `url=/new/path"`)
}

func TestWatchNegativeIntervalRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := (&Builder{}).Watch(ctx, nil, -time.Millisecond, nil); err == nil || !strings.Contains(err.Error(), "interval") {
		t.Fatalf("Watch accepted negative interval: %v", err)
	}
}

func TestWatchZeroIntervalKeepsDefault(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Builder{}).Watch(ctx, nil, 0, func(error) {}); err != nil {
		t.Fatalf("zero interval failed: %v", err)
	}
}

func TestWatchNoticesChangeDuringFirstBuild(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	if err := os.WriteFile(src, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var attempts atomic.Int32
	err := (&Builder{}).Watch(ctx, []string{dir}, time.Millisecond, func(error) {
		switch attempts.Add(1) {
		case 1:
			stamp := time.Now().Add(time.Hour)
			if err := os.Chtimes(src, stamp, stamp); err != nil {
				t.Error(err)
			}
		case 2:
			cancel()
		}
	})
	if err != nil || attempts.Load() != 2 {
		t.Fatalf("Watch returned %v after %d builds, want 2", err, attempts.Load())
	}
}

func TestWatchTracksExplicitSymlinkDirectory(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(src, link); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	dirs := []string{link}
	state := &mtimeMap{}
	state.files = state.scan(dirs)
	if err := os.WriteFile(filepath.Join(src, "new"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !state.changed(dirs) || state.changed(dirs) {
		t.Fatal("wanted one change notification for file added through watched symlink")
	}
}

func setupWatchPaths(t *testing.T, mode string) (base, watchDir, outDir string) {
	t.Helper()
	base = t.TempDir()
	outDir = filepath.Join(base, "dist")
	watchDir = base
	switch mode {
	case "output-alias":
		if err := os.Mkdir(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "out-link")
		if err := os.Symlink(outDir, link); err != nil {
			t.Skipf("output symlink unavailable: %v", err)
		}
		outDir = link
	case "watch-root-alias":
		watchDir = filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(base, watchDir); err != nil {
			t.Skipf("watch root symlink unavailable: %v", err)
		}
	}
	return base, watchDir, outDir
}

func assertWatchIgnoresOutput(t *testing.T, mode string) {
	t.Helper()
	base, watchDir, outDir := setupWatchPaths(t, mode)
	src := filepath.Join(base, "static")
	writeFiles(t, src, map[string]string{"app.css": "body{}"})
	asset := filepath.Join(src, "app.css")

	app := coreapp.NewApp("Watch Loop")
	app.Register("/home", &homeScreen{}, nil)
	var rebuilds atomic.Int32
	b := &Builder{
		Host:   uihost.New(app, uihost.WithStaticDir(src)),
		OutDir: outDir,
		Logger: func(format string, _ ...any) {
			if strings.HasPrefix(format, "change detected") {
				rebuilds.Add(1)
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- b.Watch(ctx, []string{watchDir}, 20*time.Millisecond, func(err error) { t.Error(err) })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for i := 1; rebuilds.Load() == 0; i++ {
		if time.Now().After(deadline) {
			t.Fatal("no rebuild after editing watched source")
		}
		stamp := time.Now().Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(asset, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
	time.Sleep(500 * time.Millisecond)
	settled := rebuilds.Load()
	time.Sleep(500 * time.Millisecond)
	if n := rebuilds.Load(); n != settled {
		t.Fatalf("rebuilds kept coming (%d -> %d): Watch reading OutDir", settled, n)
	}
}

func TestWatchIgnoresItsOwnOutput(t *testing.T) {
	for _, mode := range []string{"plain", "output-alias", "watch-root-alias"} {
		t.Run(mode, func(t *testing.T) { assertWatchIgnoresOutput(t, mode) })
	}
}

func TestWatchSkipResolvesMissingOutDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "site-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	resolvedReal, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resolvedWatchPath(filepath.Join(link, "_out", "nested")), filepath.Join(resolvedReal, "_out", "nested"); got != want {
		t.Fatalf("resolvedWatchPath = %q, want %q", got, want)
	}
}

type walkPanicScreen struct{}

func (walkPanicScreen) Render() render.HTML { panic("broken page") }

func TestWalkHandsFailuresToFn(t *testing.T) {
	a := coreapp.NewApp("walk")
	a.Register("/a", nfStaticScreen("A"), nil)
	a.Register("/broken", walkPanicScreen{}, nil)
	a.Register("/c", nfStaticScreen("C"), nil)
	host := uihost.New(a)
	var seen, failed []string
	err := Walk(context.Background(), host, nil, func(path, html string, err error) error {
		if err != nil {
			if html != "" {
				t.Errorf("%s failed with html", path)
			}
			failed = append(failed, path)
			return nil
		}
		seen = append(seen, path)
		return nil
	})
	if err != nil || strings.Join(seen, " ") != "/a /c" || strings.Join(failed, " ") != "/broken" {
		t.Fatalf("Walk err=%v seen=%v failed=%v", err, seen, failed)
	}
	stop := errors.New("stop")
	if err := Walk(context.Background(), host, nil, func(_, _ string, err error) error {
		if err != nil {
			return stop
		}
		return nil
	}); !errors.Is(err, stop) {
		t.Errorf("Walk = %v, want stop", err)
	}
}

func TestWalkKeepsNonPortablePages(t *testing.T) {
	a := coreapp.NewApp("walk-portable")
	a.Register("/a:b", nfStaticScreen("colon"), nil)
	a.Register("/x/aux", nfStaticScreen("aux"), nil)
	var seen []string
	err := Walk(context.Background(), uihost.New(a), nil, func(path, _ string, err error) error {
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		seen = append(seen, path)
		return nil
	})
	if err != nil || strings.Join(seen, " ") != "/x/aux /a:b" {
		t.Fatalf("Walk err=%v seen=%v", err, seen)
	}
}

func TestExportSkipsDotfiles(t *testing.T) {
	files := map[string]string{
		".env":                     "SECRET=1", // not-a-secret: fixture body
		".git/config":              "[core]",
		"assets/.htpasswd":         "admin:x",
		"Web.Config":               "<configuration/>",
		".well-known/.hidden":      "hidden",
		".well-known/security.txt": "Contact: mailto:security@example.com",
		".nojekyll":                "",
		"logo.svg":                 "<svg/>",
	}
	dir := t.TempDir()
	writeFiles(t, dir, files)
	mapFS := fstest.MapFS{}
	for name, body := range files {
		mapFS[name] = &fstest.MapFile{Data: []byte(body)}
	}
	newApp := func() *coreapp.App {
		a := coreapp.NewApp("Dotfile Export")
		a.Register("/home", &homeScreen{}, nil)
		return a
	}
	builders := map[string]func(string) *Builder{
		"dir": func(out string) *Builder {
			return &Builder{Host: uihost.New(newApp(), uihost.WithStaticDir(dir)), OutDir: out}
		},
		"fs": func(out string) *Builder {
			h := uihost.New(newApp())
			h.SetStaticFS(mapFS)
			return &Builder{Host: h, OutDir: out}
		},
		"extra": func(out string) *Builder {
			return &Builder{Host: uihost.New(newApp()), OutDir: out, ExtraDirs: map[string]fs.FS{"/": mapFS}}
		},
	}
	for name, build := range builders {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			if _, err := build(out).Build(context.Background()); err != nil {
				t.Fatalf("build: %v", err)
			}
			for _, rel := range []string{".env", ".git/config", "assets/.htpasswd", "Web.Config", ".well-known/.hidden"} {
				if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err == nil {
					t.Errorf("SECURITY: [static] published %s", rel)
				}
			}
			for _, rel := range []string{".well-known/security.txt", ".nojekyll", "logo.svg"} {
				readOut(t, out, rel)
			}
		})
	}
}

func checkSymlinkStaticHost(t *testing.T, makeHost func() *uihost.UIHost) {
	live := makeHost()
	for u, want := range map[string]int{
		"/config.json": http.StatusNotFound, "/abs.json": http.StatusNotFound, "/secrets/prod.json": http.StatusNotFound,
		"/theme.css": http.StatusOK, "/images/logo.svg": http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		live.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != want {
			t.Fatalf("live GET %s = %d, want %d", u, rec.Code, want)
		}
	}
	out := t.TempDir()
	if _, err := (&Builder{Host: makeHost(), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, rel := range []string{"config.json", "abs.json", filepath.Join("secrets", "prod.json")} {
		if b, err := os.ReadFile(filepath.Join(out, rel)); err == nil {
			t.Errorf("SECURITY: [static] published escaping symlink %s (%q)", rel, b)
		}
	}
	if got := readOut(t, out, "theme.css"); got != "body{}" {
		t.Errorf("theme.css = %q", got)
	}
	if fi, err := os.Lstat(filepath.Join(out, "images")); err == nil && !fi.IsDir() {
		t.Errorf("images written as non-dir %v", fi.Mode())
	}
	if got := readOut(t, out, "images/logo.svg"); got != "<svg/>" {
		t.Errorf("images/logo.svg = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(out, "loop")); err == nil {
		t.Errorf("export walked cycle loop -> .")
	}
}

func TestExportRefusesSymlinkOutOfStaticDir(t *testing.T) {
	base := t.TempDir()
	dir, outside := filepath.Join(base, "static"), filepath.Join(base, "private")
	writeFiles(t, outside, map[string]string{"prod.json": `{"db":"postgres://admin:pw@db/prod"}`})
	writeFiles(t, dir, map[string]string{"app.css": "body{}", "img/logo.svg": "<svg/>"})
	for name, target := range map[string]string{
		"config.json": filepath.Join("..", "private", "prod.json"),
		"abs.json":    filepath.Join(outside, "prod.json"),
		"theme.css":   "app.css",
		"images":      "img",
		"secrets":     outside,
		"loop":        ".",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	newApp := func() *coreapp.App {
		a := coreapp.NewApp("Symlink Export")
		a.Register("/home", &homeScreen{}, nil)
		return a
	}
	for _, viaFS := range []bool{false, true} {
		label := "dir"
		if viaFS {
			label = "fs"
		}
		t.Run(label, func(t *testing.T) {
			checkSymlinkStaticHost(t, func() *uihost.UIHost { return hostWithStaticSource(newApp(), dir, viaFS) })
		})
	}
}

func seedExtraSymlinkTree(t *testing.T, extra string) {
	t.Helper()
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"secret.txt": "SECRET", "dir/inner.txt": "INNER"})
	writeFiles(t, extra, map[string]string{"ok.txt": "ok"})
	for link, target := range map[string]string{
		"leak.txt": filepath.Join(outside, "secret.txt"),
		"leakdir":  filepath.Join(outside, "dir"),
		"same.txt": "ok.txt",
	} {
		if err := os.Symlink(target, filepath.Join(extra, link)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
}

func TestExtraDirsRefuseEscapingSymlinks(t *testing.T) {
	extra := t.TempDir()
	seedExtraSymlinkTree(t, extra)
	a := coreapp.NewApp("extra-symlink")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{"/files": os.DirFS(extra)}}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, rel := range []string{"files/leak.txt", "files/leakdir/inner.txt"} {
		if data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel))); err == nil {
			t.Errorf("SECURITY: [static] published escaping symlink %s (%q)", rel, data)
		}
	}
	for _, rel := range []string{"files/ok.txt", "files/same.txt"} {
		if got := readOut(t, out, rel); got != "ok" {
			t.Errorf("%s = %q, want ok", rel, got)
		}
	}
}

func TestExtraDirsSkipLinksInWrappedDirFS(t *testing.T) {
	parent := t.TempDir()
	extra := filepath.Join(parent, "sub")
	if err := os.Mkdir(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	seedExtraSymlinkTree(t, extra)
	wrapped, err := fs.Sub(os.DirFS(parent), "sub")
	if err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("extra-wrapped")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{"/files": wrapped}}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, rel := range []string{"files/leak.txt", "files/leakdir/inner.txt", "files/same.txt"} {
		if data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel))); err == nil {
			t.Errorf("SECURITY: [static] published symlink in wrapped DirFS %s (%q)", rel, data)
		}
	}
	if got := readOut(t, out, "files/ok.txt"); got != "ok" {
		t.Errorf("files/ok.txt = %q", got)
	}
}

func expandRouteWith(ctx context.Context, pattern string, params map[string]string) ([]string, error) {
	return expandParams(ctx, pattern, []map[string]string{params})
}

func checkParamTraversalCase(t *testing.T, out, name, slug string) {
	urls, err := expandRouteWith(context.Background(), "/products/:slug", map[string]string{"slug": slug})
	if name == "happy" {
		if err != nil || len(urls) != 1 || urls[0] != "/products/alpha" {
			t.Fatalf("happy path: urls=%v err=%v", urls, err)
		}
		return
	}
	if err != nil {
		return
	}
	for _, u := range urls {
		dst := filepath.Join(out, pathToFile(u))
		rel, rerr := filepath.Rel(out, dst)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			t.Fatalf("slug %q escapes OutDir: dst=%q rel=%q", slug, dst, rel)
		}
	}
}

func TestSSGParamNoTraversal(t *testing.T) {
	out := t.TempDir()
	for _, tc := range []struct{ name, slug string }{
		{"happy", "alpha"},
		{"dotdot", "../../../etc/cron.d/evil"},
		{"embedded_slash", "a/b/c"},
		{"absolute", "/etc/passwd"},
		{"trailing_dotdot", "x/.."},
	} {
		t.Run(tc.name, func(t *testing.T) { checkParamTraversalCase(t, out, tc.name, tc.slug) })
	}
}

func TestStaticExportShipsCSP(t *testing.T) {
	assertContainsAll(t, "staticExportCSP", staticExportCSP, "default-src 'self'", "object-src 'none'", "frame-ancestors 'none'")
	page := applyStaticCSP("<!doctype html>\n<html>\n<head>\n<title>x</title>\n</head>\n<body>hi</body>\n</html>", staticExportCSP)
	assertContainsAll(t, "page", page, `http-equiv="Content-Security-Policy"`)
	metaIdx := strings.Index(page, "Content-Security-Policy")
	for _, tag := range []string{"<script", "<link", "<img", "<body"} {
		if i := strings.Index(page, tag); i >= 0 && i < metaIdx {
			t.Errorf("SECURITY: [xss] %s precedes CSP meta", tag)
		}
	}
	a := coreapp.NewApp("CSPExport")
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: dir}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "_headers", readOut(t, dir, "_headers"),
		"Content-Security-Policy", "/*", "X-Content-Type-Options: nosniff", "Referrer-Policy: strict-origin-when-cross-origin")
}

func buildCSP(t *testing.T, policy string) (string, string, error) {
	t.Helper()
	a := coreapp.NewApp("CSPConfigured")
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: dir, ContentSecurityPolicy: policy}).Build(context.Background()); err != nil {
		return "", "", err
	}
	return readOut(t, dir, "index.html"), readOut(t, dir, "_headers"), nil
}

func TestExportUsesConfiguredCSP(t *testing.T) {
	policy := "default-src 'self'; font-src 'self' https://fonts.gstatic.com; frame-ancestors 'none'; report-uri /csp"
	page, headers, err := buildCSP(t, policy)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "page", page, `content="default-src 'self'; font-src 'self' https://fonts.gstatic.com"`)
	if strings.Contains(page, staticExportCSP) || strings.Contains(page, "frame-ancestors") || strings.Contains(page, "report-uri") {
		t.Errorf("meta carried built-in or ignored directives:\n%s", page)
	}
	assertContainsAll(t, "_headers", headers, "Content-Security-Policy: "+policy+"\n")
}

func TestExportCSPOneMetaPerPolicy(t *testing.T) {
	page, _, err := buildCSP(t, "default-src 'self', script-src 'self' https://cdn.example")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "page", page, `content="default-src 'self'"`, `content="script-src 'self' https://cdn.example"`)
}

func TestExportCSPRefusesUnsafeShapes(t *testing.T) {
	for _, policy := range []string{
		"default-src 'self'; script-src 'self' 'nonce-abc123'",
		"default-src 'self'; script-src 'NONCE-abc123'",
		"default-src 'self'\n/*\n  Access-Control-Allow-Origin: *",
		"default-src 'self'\r\nX-Evil: 1",
		`default-src 'self'; img-src "><script src=/x.js></script>`,
	} {
		if _, _, err := buildCSP(t, policy); err == nil {
			t.Errorf("Build accepted unsafe policy %q", policy)
		}
	}
}

func TestExportRefusesSymlinkInOutDir(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	out, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(out, "about")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	_, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if ents, rerr := os.ReadDir(elsewhere); rerr != nil || len(ents) != 0 {
		t.Fatalf("export wrote through symlink: ents=%d rerr=%v buildErr=%v", len(ents), rerr, err)
	}
	if err == nil {
		t.Fatal("Build succeeded with symlink inside OutDir")
	}
}

func assertGatedLLMMDAbsent(t *testing.T, parent, out string, resAssets []string, docs ...string) {
	t.Helper()
	sw, idx := readOut(t, out, "service-worker.js"), readOut(t, out, "llm-pages.md")
	manifest, err := os.ReadFile(filepath.Join(parent, ".site.gofastr-pages"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	assets := strings.Join(resAssets, "\n")
	for _, rel := range docs {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("SECURITY: [static] gated page wrote %s", rel)
		}
		if strings.Contains(assets, "/"+rel) || strings.Contains(sw, "/"+rel) || strings.Contains(string(manifest), rel) || strings.Contains(idx, "/"+rel) {
			t.Errorf("SECURITY: [static] export index/manifest/sw names gated doc %s", rel)
		}
	}
}

func TestExportSkipsGatedLLMMD(t *testing.T) {
	gate := false
	a := coreapp.NewApp("GatedLLMMD")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/alt", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRenderAlt, AltFactory: func() component.Component { return &altLoginComp{} }}
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/private-block", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(403) })), nil)
	a.RegisterScreen(coreapp.NewScreen("/private-redir", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRedirect, URL: "/login"}
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/admin/{id:int}", &gatedStaticComp{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(403) })), nil)
	a.RegisterScreen(coreapp.NewScreen("/was-public", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		if gate {
			return decide.Block(403)
		}
		return coreapp.Decision{Kind: coreapp.DecisionAllow}
	})), nil)

	parent := t.TempDir()
	out := filepath.Join(parent, "site")
	b := &Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	readOut(t, out, "was-public/llm.md")
	gate = true
	res, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("second Build: %v", err)
	}
	readOut(t, out, "llm.md")
	readOut(t, out, "alt/llm.md")
	assertGatedLLMMDAbsent(t, parent, out, res.Assets, "private-block/llm.md", "private-redir/llm.md", "admin/7/llm.md", "was-public/llm.md")
}

func TestExportRouteGraphHidesUnexported(t *testing.T) {
	a := coreapp.NewApp("RouteGraphLeak")
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML { return l.Primary() }))
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	a.RegisterScreen(coreapp.NewScreen("/stealth", &homeScreen{}).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.NotFound() })).
		WithLoading(&coreapp.Loading{Show: coreapp.NewStaticComponent("<i>SECRET-STEALTH-LOADING</i>")}), nil)
	a.RegisterScreen(coreapp.NewScreen("/blocked", &homeScreen{}).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(403) })).
		WithLoading(&coreapp.Loading{Show: coreapp.NewStaticComponent("<i>SECRET-BLOCK-LOADING</i>")}), nil)
	a.Register("/internal", &homeScreen{}, nil)

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/app", ExcludeRoutes: []string{"/internal"}}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, file := range []string{"index.html", "404.html"} {
		m := baseRouteGraph.FindStringSubmatch(readOut(t, out, file))
		if m == nil {
			t.Fatalf("%s missing gofastr-routes script", file)
		}
		assertContainsAll(t, file, m[2], `"/app/"`, `"/app/about"`, `"/app/old"`)
		for _, leak := range []string{"/stealth", "/blocked", "/internal", "SECRET-STEALTH-LOADING", "SECRET-BLOCK-LOADING"} {
			if strings.Contains(m[2], leak) {
				t.Errorf("SECURITY: [static] %s route graph leaks %q", file, leak)
			}
		}
	}
}

func assertExportDirectiveSources(t *testing.T, directive, fieldName, source string, configure func(*Builder)) {
	t.Helper()
	a := coreapp.NewApp("CSP" + fieldName)
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: dir}
	configure(b)
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := directive + " 'self' " + source
	assertContainsAll(t, "index.html", readOut(t, dir, "index.html"), want+"; require-trusted-types-for 'script'")
	assertContainsAll(t, "_headers", readOut(t, dir, "_headers"), want)
	if strings.Contains(staticExportCSP, directive) {
		t.Errorf("built-in CSP names %s", directive)
	}
	conflict := &Builder{Host: uihost.New(a), OutDir: t.TempDir(), ContentSecurityPolicy: "default-src 'self'"}
	configure(conflict)
	if _, err := conflict.Build(context.Background()); err == nil || !strings.Contains(err.Error(), fieldName) {
		t.Errorf("Build accepted %s beside ContentSecurityPolicy: %v", fieldName, err)
	}
}

func TestExportCarriesMediaSources(t *testing.T) {
	const cdn = "https://media.example.com/tracks/"
	assertExportDirectiveSources(t, "media-src", "MediaSources", cdn, func(b *Builder) { b.MediaSources = []string{cdn} })
}

func TestExportCarriesConnectSources(t *testing.T) {
	const api = "https://api.example.com"
	assertExportDirectiveSources(t, "connect-src", "ConnectSources", api, func(b *Builder) { b.ConnectSources = []string{api} })
}

func TestExportNormalizesBasePath(t *testing.T) {
	site := coreapp.NewApp("Redirect base path")
	site.Register("/about", &homeScreen{}, nil)
	site.Redirect("/old", "/about")
	for _, tc := range []struct{ name, base, prefix string }{
		{"apex", "", ""}, {"root-slash", "/", ""}, {"subpath-trailing-slash", "/docs/v1/", "/docs/v1"},
		{"subpath", "/docs/v1", "/docs/v1"}, {"dollar-in-segment", "/docs$2026", "/docs$2026"},
		{"unicode-segment", "/café", "/café"}, {"escaped-segment", "/caf%C3%A9", "/caf%C3%A9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			b := &Builder{Host: uihost.New(site), OutDir: out, BasePath: tc.base}
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			if got, want := readOut(t, out, "_redirects"), tc.prefix+"/old "+tc.prefix+"/about/ 308\n"; got != want {
				t.Errorf("_redirects = %q, want %q", got, want)
			}
			assertContainsAll(t, "old/index.html", readOut(t, out, "old/index.html"), `href="`+tc.prefix+`/about/"`)
			assertContainsAll(t, "about/index.html", readOut(t, out, "about/index.html"), `"`+tc.prefix+`/__gofastr/`)
			if b.BasePath != tc.base {
				t.Errorf("Build mutated BasePath to %q", b.BasePath)
			}
		})
	}
}

func TestExportRefusesInvalidBasePath(t *testing.T) {
	site := coreapp.NewApp("Redirect base path")
	site.Register("/about", &homeScreen{}, nil)
	site.Redirect("/old", "/about")
	for _, tc := range []struct{ name, base string }{
		{"relative", "docs"}, {"absolute-url", "https://example.test/docs"}, {"authority", "//docs"},
		{"two-slashes", "//"}, {"empty-interior-segment", "/docs//v1"}, {"extra-trailing-slash", "/docs//"},
		{"dot-segment", "/docs/./v1"}, {"parent-segment", "/docs/../v1"}, {"escaped-dot-segment", "/docs/%2e/v1"},
		{"escaped-parent-segment", "/docs/%2e%2e/v1"}, {"escaped-slash", "/docs%2Fv1"}, {"backslash", `/docs\v1`},
		{"escaped-backslash", "/docs%5cv1"}, {"control", "/docs\x1fv1"}, {"escaped-control", "/docs%7fv1"},
		{"space", "/my docs"}, {"unicode-space", "/my\u00a0docs"}, {"query", "/docs?lang=en"},
		{"fragment", "/docs#start"}, {"attribute-delimiter", `/my"docs`}, {"script-delimiter", "/my'docs"},
		{"srcset-delimiter", "/my,docs"}, {"html-reference", "/docs&amp;more"}, {"redirect-wildcard", "/docs/*"},
		{"redirect-placeholder", "/docs/:section"}, {"bad-escape", "/docs%xy"}, {"invalid-utf8", "/docs%ff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "site")
			_, err := (&Builder{Host: uihost.New(site), OutDir: out, BasePath: tc.base}).Build(context.Background())
			if want := fmt.Sprintf(invalidBasePath, tc.base); err == nil || err.Error() != want {
				t.Fatalf("Build error = %v, want %q", err, want)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("output dir created on invalid BasePath")
			}
		})
	}
}

func TestExportWritesRedirectPages(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("Redirects")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	a.Redirect("/old", "/about")
	a.Redirect("/older", "/old")
	a.Redirect("/api-doc", "/api/v1?x=1&y=2")
	a.Redirect("/products/alpha", "/about")
	a.RedirectPattern("/legacy/:id", "/products/:id")

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/site"}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, from := range []string{"old", "older", "products/alpha"} {
		page := readOut(t, out, from+"/index.html")
		assertContainsAll(t, from, page, `<meta http-equiv="refresh" content="0; url=/site/about/">`,
			`href="/site/about/"`, `http-equiv="Content-Security-Policy"`, `<meta name="robots" content="noindex">`, `<html lang="`, "<title>")
		for _, banned := range []string{"<script", "<style", "style="} {
			if strings.Contains(page, banned) {
				t.Errorf("%s carries banned %s", from, banned)
			}
		}
	}
	assertContainsAll(t, "api-doc", readOut(t, out, "api-doc/index.html"), `url=/site/api/v1?x=1&amp;y=2"`)
	if slices.Contains(res.Pages, "/products/alpha") || slices.Contains(res.Pages, "/old") {
		t.Errorf("Result.Pages lists redirected path: %v", res.Pages)
	}
	if _, err := os.Stat(filepath.Join(out, "products", "alpha", "llm.md")); !os.IsNotExist(err) {
		t.Error("llm.md written for redirected path")
	}
	if strings.Contains(readOut(t, out, "products/beta/index.html"), `http-equiv="refresh"`) {
		t.Error("unshadowed StaticPaths page became redirect")
	}
	assertContainsAll(t, "_redirects", readOut(t, out, "_redirects"),
		"/site/old /site/about/ 308\n", "/site/older /site/about/ 308\n", "/site/products/alpha /site/about/ 308\n")
	if _, err := os.Stat(filepath.Join(out, "legacy")); !os.IsNotExist(err) {
		t.Error("pattern redirect wrote a file")
	}
	assertContainsAll(t, "log", buf.String(), "/legacy/:id")
}

func TestExportWritesEscapedRedirectAtRequestPath(t *testing.T) {
	a := coreapp.NewApp("EscapedRedirect")
	a.Register("/new", &homeScreen{}, nil)
	a.Register("/:id", &keyedScreen{paths: []map[string]string{{"id": "café"}}}, nil)
	a.Redirect("/caf%C3%A9", "/new")
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if slices.Contains(res.Pages, "/café") {
		t.Errorf("Result.Pages lists redirected path: %v", res.Pages)
	}
	assertContainsAll(t, "café/index.html", readOut(t, out, "café/index.html"), `<meta http-equiv="refresh" content="0; url=/new/">`)
	if _, err := os.Stat(filepath.Join(out, "caf%C3%A9")); !os.IsNotExist(err) {
		t.Errorf("stub left at literal escaped name: %v", err)
	}
	if got := readOut(t, out, "_redirects"); got != "/caf%C3%A9 /new/ 308\n" {
		t.Errorf("_redirects = %q", got)
	}
}

func TestExportSkipsRedirectToDecodedUnsafeTarget(t *testing.T) {
	a := coreapp.NewApp("UnsafeRedirect")
	a.Register("/", &homeScreen{}, nil)
	a.RedirectPattern("/out/{rest...}", "/{rest...}")
	a.Redirect("/via-pattern", "/out/%2F%2Fevil.com")
	a.Redirect("/loop", "/loop?x=1")
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := readOut(t, out, "_redirects"); got != "/via-pattern /out/%2F%2Fevil.com 308\n" {
		t.Errorf("SECURITY: [static] _redirects = %q", got)
	}
	if _, err := os.Stat(filepath.Join(out, "loop")); !os.IsNotExist(err) {
		t.Errorf("SECURITY: [static] stub written for loop redirect")
	}
}

func TestExportNoRedirectsNoRulesFile(t *testing.T) {
	a := coreapp.NewApp("NoRedirects")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	writeFiles(t, out, map[string]string{"_redirects": "/ /gone 308\n"})
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "_redirects")); !os.IsNotExist(err) {
		t.Error("_redirects kept for app with no redirects")
	}
}

func checkStaticSourceIndexHTML(t *testing.T, viaFS bool) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{
		"index.html": "user root", "guide/index.html": "user guide",
		"about/index.html": "user about", "guide/deep/index.html": "user deep",
	})
	a := coreapp.NewApp("StaticIndex")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	var lines strings.Builder
	out := t.TempDir()
	b := &Builder{Host: hostWithStaticSource(a, src, viaFS), OutDir: out, Logger: func(f string, args ...any) { fmt.Fprintf(&lines, f+"\n", args...) }}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readOut(t, out, "guide/index.html") != "user guide" || readOut(t, out, "guide/deep/index.html") != "user deep" {
		t.Errorf("static source index.html files not copied")
	}
	for _, rel := range []string{"index.html", "about/index.html"} {
		if strings.HasPrefix(readOut(t, out, rel), "user ") {
			t.Errorf("static source %s replaced rendered page", rel)
		}
	}
	assertContainsAll(t, "log", lines.String(), "/about/index.html (static source copy refused)")
}

func TestStaticSourceIndexHTMLCopied(t *testing.T) {
	for _, viaFS := range []bool{false, true} {
		label := "dir"
		if viaFS {
			label = "fs"
		}
		t.Run(label, func(t *testing.T) { checkStaticSourceIndexHTML(t, viaFS) })
	}
}

func TestExtraDirsKeepGeneratedHostRules(t *testing.T) {
	a := coreapp.NewApp("HostRules")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{
		"/": fstest.MapFS{"_headers": {Data: []byte("/*\n  X-Extra: 1\n")}, "_redirects": {Data: []byte("/x /y 301\n")}},
	}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "_headers", readOut(t, out, "_headers"), "Content-Security-Policy:")
	assertContainsAll(t, "_redirects", readOut(t, out, "_redirects"), "/old /about/ 308")
}

func checkStaticSourceHostRulesAppend(t *testing.T, viaFS bool) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{
		"_headers":   "/assets/*\n  Cache-Control: max-age=31536000\n",
		"_redirects": "/legacy /about 301\n",
	})
	a := coreapp.NewApp("HostRulesStatic")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	out := t.TempDir()
	res, err := (&Builder{Host: hostWithStaticSource(a, src, viaFS), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	headers := readOut(t, out, "_headers")
	if csp, cache := strings.Index(headers, "Content-Security-Policy:"), strings.Index(headers, "Cache-Control: max-age=31536000"); csp < 0 || cache < csp {
		t.Errorf("_headers order wrong:\n%s", headers)
	}
	redirects := readOut(t, out, "_redirects")
	if old, legacy := strings.Index(redirects, "/old /about/ 308"), strings.Index(redirects, "/legacy /about 301"); old < 0 || legacy < old {
		t.Errorf("_redirects order wrong:\n%s", redirects)
	}
	if slices.Contains(res.Assets, "/_headers") || slices.Contains(res.Assets, "/_redirects") {
		t.Errorf("host rule file listed as precached asset: %v", res.Assets)
	}
}

func TestStaticSourceHostRulesAppend(t *testing.T) {
	for _, viaFS := range []bool{false, true} {
		label := "dir"
		if viaFS {
			label = "fs"
		}
		t.Run(label, func(t *testing.T) { checkStaticSourceHostRulesAppend(t, viaFS) })
	}
}

func TestStaticRedirectsWithoutAppRedirects(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"_redirects": "/legacy / 301\n"})
	a := coreapp.NewApp("HostRulesPlain")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithStaticDir(src)), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := readOut(t, out, "_redirects"); got != "/legacy / 301\n" {
		t.Errorf("_redirects = %q", got)
	}
}

func TestExportRouteGraphNormalizesRedirectTargets(t *testing.T) {
	for _, base := range []string{"", "/docs"} {
		t.Run("base="+base, func(t *testing.T) {
			a := coreapp.NewApp("RedirectGraph")
			a.Register("/", &homeScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			a.Redirect("/old", "/about")
			a.Redirect("/old-qs", "/about?tab=2#team")
			a.Redirect("/older", "/old")
			a.Redirect("/api-doc", "/api/v1?x=1")

			out := t.TempDir()
			if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			got := readRouteGraphRedirects(t, readOut(t, out, "index.html"))
			want := map[string]string{
				base + "/old":     base + "/about/",
				base + "/old-qs":  base + "/about/?tab=2#team",
				base + "/older":   base + "/old",
				base + "/api-doc": base + "/api/v1?x=1",
			}
			for k, w := range want {
				if got[k] != w {
					t.Errorf("route %q redirect = %q, want %q (all=%v)", k, got[k], w, got)
				}
			}
		})
	}
}

func readRouteGraphRedirects(t *testing.T, page string) map[string]string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `<script type="application/json" id="gofastr-routes">`)
	if !ok {
		t.Fatalf("page missing gofastr-routes block")
	}
	rawJSON, _, _ := strings.Cut(rest, `</script>`)
	var entries []struct {
		Path     string `json:"path"`
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &entries); err != nil {
		t.Fatalf("unmarshal gofastr-routes: %v\n%s", err, rawJSON)
	}
	got := map[string]string{}
	for _, e := range entries {
		if e.Redirect != "" {
			got[e.Path] = e.Redirect
		}
	}
	return got
}
