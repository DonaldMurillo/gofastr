package static

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

func TestStatic_TraversalBlocked(t *testing.T) {
	files := fstest.MapFS{
		"public/index.html":  {Data: []byte("<h1>public</h1>")},
		"secret/secret.html": {Data: []byte("SECRET")},
	}
	for _, attack := range []struct{ name, url string }{
		{"dotdot", "/static/../secret/secret.html"},
		{"double-encoded", "/static/%252e%252e/secret/secret.html"},
	} {
		t.Run(attack.name, func(t *testing.T) {
			rr := doGet(Handler(Config{FS: files, Prefix: "/static"}), attack.url)
			if rr.Code == http.StatusOK && strings.Contains(rr.Body.String(), "SECRET") {
				t.Errorf("SECURITY: [path_traversal] %s leaked SECRET", attack.url)
			}
		})
	}
}

func TestStatic_AbsolutePathBlocked(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"index.html": {Data: []byte("<h1>ok</h1>")}}, Prefix: "/static"})
	if rr := doGet(h, "/static//etc/passwd"); rr.Code == http.StatusOK && strings.Contains(rr.Body.String(), "root:") {
		t.Errorf("SECURITY: [path_traversal] /static//etc/passwd leaked root:")
	}
}

func TestStatic_MethodEnforced(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"index.html": {Data: []byte("<h1>ok</h1>")}}})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if rr := serveWith(h, method, "/index.html", nil); rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /index.html = %d, want 405", method, rr.Code)
		}
	}
}

func TestStatic_DotfileNotExposed(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{
		".env":        {Data: []byte("SECRET_KEY=abc123")},
		".htpasswd":   {Data: []byte("admin:$2y$10$hash")},
		"public/.git": {Data: []byte("gitdir: ../.git/modules/repo")},
		"index.html":  {Data: []byte("<h1>ok</h1>")},
	}})
	for _, p := range []string{"/.env", "/.htpasswd", "/.git"} {
		if rr := doGet(h, p); rr.Code == http.StatusOK {
			t.Errorf("SECURITY: [dotfile] GET %s returned 200", p)
		}
	}
}

func TestStatic_NoDirectoryListing(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"dir/file1.txt": {Data: []byte("file1")}, "dir/file2.txt": {Data: []byte("file2")}}})
	if rr := doGet(h, "/dir/"); rr.Code == http.StatusOK && strings.Contains(rr.Body.String(), "file1.txt") && strings.Contains(rr.Body.String(), "file2.txt") {
		t.Errorf("SECURITY: [dirlist] GET /dir/ returned directory listing")
	}
}

func TestStatic_ContentSniffingPrevented(t *testing.T) {
	h := Handler(Config{FS: fstest.MapFS{"data.json": {Data: []byte(`{"user":"<script>alert(1)</script>"}`)}}})
	if ct := doGet(h, "/data.json").Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestStatic_ETagNotLeakHashState(t *testing.T) {
	data := []byte("hello world")
	e1, _ := hashETag(bytes.NewReader(data))
	e2, _ := hashETag(bytes.NewReader(data))
	if strings.Contains(e1, "hello world") || e1 != e2 {
		t.Errorf("ETag invalid: %q vs %q", e1, e2)
	}
}

func mustWriteFile(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, dest, link string) {
	t.Helper()
	if err := os.Symlink(dest, link); err != nil {
		t.Fatal(err)
	}
}

func TestStatic_SymlinkEscapeRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows")
	}
	root, outside := t.TempDir(), t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	mustWriteFile(t, secretFile, "OUTSIDE-SECRET", 0o600)
	outsideSub := filepath.Join(outside, "subdir")
	if err := os.MkdirAll(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(outsideSub, "k.txt"), "SUBDIR-SECRET", 0o600)
	mustWriteFile(t, filepath.Join(root, "ok.txt"), "OK", 0o644)
	mustSymlink(t, secretFile, filepath.Join(root, "leak"))
	mustSymlink(t, outside, filepath.Join(root, "dlink"))
	mustSymlink(t, filepath.Join(root, "hop2"), filepath.Join(root, "hop1"))
	mustSymlink(t, outside, filepath.Join(root, "hop2"))

	h := Handler(Config{FS: os.DirFS(root)})
	if rr := doGet(h, "/ok.txt"); rr.Code != http.StatusOK || rr.Body.String() != "OK" {
		t.Fatalf("in-root file = %d %q", rr.Code, rr.Body.String())
	}
	for _, tc := range []struct{ path, want string }{
		{"/leak", "OUTSIDE-SECRET"},
		{"/dlink/subdir/k.txt", "SUBDIR-SECRET"},
		{"/hop1/secret.txt", "OUTSIDE-SECRET"},
	} {
		if rr := doGet(h, tc.path); rr.Code == http.StatusOK || rr.Body.String() == tc.want {
			t.Errorf("SECURITY: [static-symlink] GET %s = %d %q", tc.path, rr.Code, rr.Body.String())
		}
	}
}

type swappingFS struct {
	inner  fs.FS
	onOpen func(name string, f fs.File)
}

func (s swappingFS) Open(name string) (fs.File, error) {
	f, err := s.inner.Open(name)
	if err == nil && s.onOpen != nil {
		s.onOpen(name, f)
	}
	return f, err
}

func TestStatic_SymlinkSwapWindowRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows")
	}
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	mustWriteFile(t, secret, "OUTSIDE-SECRET", 0o600)
	mustWriteFile(t, filepath.Join(root, "ok.txt"), "OK", 0o644)
	mustSymlink(t, secret, filepath.Join(root, "leak"))

	swapped := false
	h := Handler(Config{FS: swappingFS{
		inner: os.DirFS(root),
		onOpen: func(name string, _ fs.File) {
			if name != "leak" || swapped {
				return
			}
			swapped = true
			link := filepath.Join(root, "leak")
			if err := os.Remove(link); err != nil {
				t.Fatalf("swap remove: %v", err)
			}
			mustWriteFile(t, link, "decoy-in-root", 0o644)
		},
	}})
	if rr := doGet(h, "/ok.txt"); rr.Code != http.StatusOK || rr.Body.String() != "OK" {
		t.Fatalf("in-root = %d %q", rr.Code, rr.Body.String())
	}
	if rr := doGet(h, "/leak"); rr.Code == http.StatusOK && rr.Body.String() == "OUTSIDE-SECRET" {
		t.Fatalf("SECURITY: [static-symlink-swap] GET /leak streamed OUTSIDE-SECRET (swap=%v)", swapped)
	}
}

type windowsFS struct{ files fstest.MapFS }

func (w windowsFS) Open(name string) (fs.File, error) {
	segs := strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' })
	for i, s := range segs {
		if j := strings.IndexByte(s, ':'); j >= 0 {
			s = s[:j]
		}
		if s != "." && s != ".." {
			s = strings.TrimRight(s, ". ")
		}
		segs[i] = s
	}
	clean := strings.TrimPrefix(path.Clean("/"+strings.Join(segs, "/")), "/")
	if clean == "" {
		clean = "."
	}
	for k := range w.files {
		if strings.EqualFold(k, clean) {
			return w.files.Open(k)
		}
	}
	return w.files.Open(clean)
}

func assertStatusForPaths(t *testing.T, h http.Handler, want int, paths []string) {
	t.Helper()
	for _, p := range paths {
		if rr := doGet(h, p); rr.Code != want {
			t.Errorf("GET %s = %d (body %q), want %d", p, rr.Code, rr.Body.String(), want)
		}
	}
}

func TestStaticRefusesWindowsPathAliases(t *testing.T) {
	files := fstest.MapFS{
		".env":           {Data: []byte("SECRET_KEY=abc123")},
		".git/config":    {Data: []byte("[remote]")},
		"web.config":     {Data: []byte("<configuration/>")},
		"assets/app.css": {Data: []byte("body{}")},
		"index.html":     {Data: []byte("home")},
	}
	if f, err := (windowsFS{files}).Open(`assets\..\.env`); err != nil {
		t.Fatalf("emulated Windows open: %v", err)
	} else {
		f.Close()
	}
	h := Handler(Config{FS: windowsFS{files}})
	assertStatusForPaths(t, h, http.StatusOK, []string{"/assets/app.css"})
	assertStatusForPaths(t, h, http.StatusNotFound, []string{
		"/assets%5C..%5C.env", "/assets%5C.env", "/x%5C..%5C.git%5Cconfig",
		"/web.config.", "/web.config%20", "/Web.Config::$DATA",
		"/assets%5C..%5Cweb.config", "/assets%5C..%5C..%5C.env",
	})
}

func TestRefusesWindowsPathAliases(t *testing.T) {
	for _, p := range []string{`assets\..\.env`, `a\.git\config`, `web.config.`, `web.config `, `Web.Config::$DATA`, `sub\web.config`, `sub/Global.asax...`} {
		if !Refuses(p) {
			t.Errorf("Refuses(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"assets/app.css", "a.b/c.d", "index.html", "web.configs"} {
		if Refuses(p) {
			t.Errorf("Refuses(%q) = true, want false", p)
		}
	}
}

type shortNameFS struct {
	windowsFS
	short map[string]string
}

func (s shortNameFS) Open(name string) (fs.File, error) {
	segs := strings.Split(name, "/")
	for i, seg := range segs {
		for sn, long := range s.short {
			if strings.EqualFold(seg, sn) {
				segs[i] = long
			}
		}
	}
	return s.windowsFS.Open(strings.Join(segs, "/"))
}

func assertRefusesIn(t *testing.T, fsys fs.FS, want bool, paths []string) {
	t.Helper()
	for _, p := range paths {
		if RefusesIn(fsys, p) != want {
			t.Errorf("RefusesIn(%q) = %v, want %v", p, !want, want)
		}
	}
}

func TestStaticRefusesWindowsShortNames(t *testing.T) {
	files := fstest.MapFS{
		".env": {Data: []byte("SECRET_KEY=abc123")}, ".git/config": {Data: []byte("[remote]")},
		"web.config": {Data: []byte("<configuration/>")}, "assets/app.css": {Data: []byte("body{}")},
		"a~b.txt": {Data: []byte("tilde")},
	}
	sfs := shortNameFS{windowsFS{files}, map[string]string{"WEB~1.CON": "web.config", "ENV~1": ".env", "GIT~1": ".git"}}
	if f, err := sfs.Open("ENV~1"); err != nil {
		t.Fatalf("emulated short name: %v", err)
	} else {
		f.Close()
	}
	h := Handler(Config{FS: sfs})
	assertStatusForPaths(t, h, http.StatusNotFound, []string{"/WEB~1.CON", "/web~1.con", "/ENV~1", "/GIT~1/config", "/assets/..%5CWEB~1.CON"})
	assertStatusForPaths(t, h, http.StatusOK, []string{"/assets/app.css", "/a~b.txt"})
	assertRefusesIn(t, sfs, true, []string{`WEB~1.CON`, `sub/ENV~1`, `GIT~12\config`, `x/PROGRA~1`})
	assertRefusesIn(t, sfs, false, []string{"a~b.txt", "notes.txt~", "~/x.css", "v1.2/app.css"})
}

func TestStaticServesRealTildeDigitName(t *testing.T) {
	files := fstest.MapFS{"photo~1.png": {Data: []byte("png")}, "img/v~2/banner.png": {Data: []byte("banner")}}
	h := Handler(Config{FS: files})
	assertStatusForPaths(t, h, http.StatusOK, []string{"/photo~1.png", "/img/v~2/banner.png"})
	assertStatusForPaths(t, h, http.StatusNotFound, []string{"/PHOTO~1.PNG", "/img/V~2/banner.png", "/WEB~1.CON"})
	if RefusesIn(files, "photo~1.png") || !RefusesIn(files, "PHOTO~1.PNG") {
		t.Errorf("RefusesIn case check failed")
	}
}

func TestStaticServesRealTildeDigitNameOnDisk(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "photo~1.png"), "png", 0o600)
	h := Handler(Config{FS: os.DirFS(dir)})
	assertStatusForPaths(t, h, http.StatusOK, []string{"/photo~1.png"})
	assertStatusForPaths(t, h, http.StatusNotFound, []string{"/PHOTO~1.PNG"})
}

func TestStaticEmbedSkipsShortNameListing(t *testing.T) {
	if rr := doGet(Handler(Config{FS: testFS}), "/testdata/ab~1c.txt"); rr.Code != http.StatusOK {
		t.Errorf("GET /testdata/ab~1c.txt = %d, want 200", rr.Code)
	}
	if !listsShortNames(fstest.MapFS{}) || listsShortNames(testFS) {
		t.Errorf("listsShortNames mismatch")
	}
}

func TestRefusesWindowsNameEndings(t *testing.T) {
	h := Handler(Config{FS: windowsFS{fstest.MapFS{"assets/app.css": {Data: []byte("body{}")}}}})
	assertStatusForPaths(t, h, http.StatusNotFound, []string{
		"/assets/app.css.", "/assets/app.css%20", "/assets/app.css::$DATA",
		"/assets/app.css:x", "/assets./app.css", "/assets%20/app.css",
	})
	assertStatusForPaths(t, h, http.StatusOK, []string{"/assets/app.css"})
	for _, p := range []string{"notes.txt.", "a ", "a/b:c", "x.png::$DATA", "dir./x"} {
		if !Refuses(p) {
			t.Errorf("Refuses(%q) = false", p)
		}
	}
	for _, p := range []string{"a.b/c.d", "my file.txt", "v1.2/app.css"} {
		if Refuses(p) {
			t.Errorf("Refuses(%q) = true", p)
		}
	}
}

func TestStaticRefusesBackslashDotfileOnDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(dir, ".env"), "SECRET", 0o600)
	if rr := doGet(Handler(Config{FS: os.DirFS(dir)}), "/assets%5C..%5C.env"); rr.Code != http.StatusNotFound {
		t.Errorf("GET /assets%%5C..%%5C.env on %s = %d, want 404", runtime.GOOS, rr.Code)
	}
}

func TestFileInRootFallbacks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	mustWriteFile(t, filepath.Join(root, "in.txt"), "in", 0o600)
	mustWriteFile(t, filepath.Join(outside, "out.txt"), "out", 0o600)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{resolvedRoot: resolvedRoot}

	mf, err := (fstest.MapFS{"a.txt": {Data: []byte("a")}}).Open("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	if !cfg.fileInRoot(mf) {
		t.Fatal("non-os.File handle must pass")
	}
	in, err := os.Open(filepath.Join(root, "in.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if !cfg.fileInRoot(in) {
		t.Fatal("in-root file must pass")
	}
	out, err := os.Open(filepath.Join(outside, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if cfg.fileInRoot(out) || !(Config{}).fileInRoot(out) {
		t.Fatal("outside/unresolved fileInRoot mismatch")
	}
	gone := filepath.Join(root, "gone.txt")
	mustWriteFile(t, gone, "x", 0o600)
	g, err := atomicfile.Open(gone)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if cfg.fileInRoot(g) {
		t.Fatal("vanished handle must be refused")
	}
}

func TestStaticContainsRootCreatedAfterHandler(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows")
	}
	parent, outside := t.TempDir(), t.TempDir()
	root := filepath.Join(parent, "public")
	mustWriteFile(t, filepath.Join(outside, "secret.txt"), "OUTSIDE-SECRET", 0o600)

	h := Handler(Config{FS: os.DirFS(root)})
	if rr := doGet(h, "/ok.txt"); rr.Code != http.StatusNotFound {
		t.Fatalf("missing root = %d, want 404", rr.Code)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "ok.txt"), "OK", 0o600)
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "leak"))
	mustSymlink(t, outside, filepath.Join(root, "dlink"))
	if rr := doGet(h, "/ok.txt"); rr.Code != http.StatusOK || rr.Body.String() != "OK" {
		t.Fatalf("in-root = %d %q", rr.Code, rr.Body.String())
	}
	for _, p := range []string{"/leak", "/dlink/secret.txt"} {
		if rr := doGet(h, p); strings.Contains(rr.Body.String(), "OUTSIDE-SECRET") {
			t.Errorf("GET %s leaked outside file", p)
		}
	}
}

func TestMIME_DetectFromName(t *testing.T) {
	for _, tc := range []struct{ name, filename, want string }{
		{"html", "page.html", "text/html; charset=utf-8"},
		{"js", "app.js", "text/javascript; charset=utf-8"},
		{"css", "style.css", "text/css; charset=utf-8"},
		{"json", "data.json", "application/json"},
		{"svg", "logo.svg", "image/svg+xml"},
		{"png", "img.png", "image/png"},
		{"jpg", "img.jpg", "image/jpeg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectFromName(tc.filename); got != tc.want {
				t.Errorf("DetectFromName(%q) = %q, want %q", tc.filename, got, tc.want)
			}
		})
	}
}

func TestMIME_HTMLNotServedAsImage(t *testing.T) {
	if DetectFromName("evil.png.html") == "image/png" {
		t.Errorf("SECURITY: [mime] .png.html detected as image/png")
	}
}

func TestHiddenFilesStayPrivate(t *testing.T) {
	for _, name := range []string{".env", ".private/secret.txt", "public/.token"} {
		h := Handler(Config{FS: fstest.MapFS{name: {Data: []byte("private")}}})
		if rr := doGet(h, "/"+name); rr.Code != http.StatusNotFound {
			t.Errorf("GET /%s = %d, want 404", name, rr.Code)
		}
	}
}

type invalidFS struct{ fstest.MapFS }

func (v invalidFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return v.MapFS.Open(name)
}

func TestSweepInvalidPathIsAMiss(t *testing.T) {
	fsys := invalidFS{fstest.MapFS{"index.html": {Data: []byte("shell")}}}
	for _, tc := range []struct {
		spa  bool
		want int
	}{{false, http.StatusNotFound}, {true, http.StatusOK}} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = "/\xff"
		rec := httptest.NewRecorder()
		Handler(Config{FS: fsys, SPA: tc.spa}).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("SPA=%v: /\\xff = %d, want %d", tc.spa, rec.Code, tc.want)
		}
	}
}

func TestSweepFallbackOpenRefusesSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	mustWriteFile(t, filepath.Join(outside, "secret.txt"), "secret", 0o600)
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "leak.txt")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{FS: os.DirFS(root), resolvedRoot: resolved, digests: newDigestCache()}.defaults()
	rec := httptest.NewRecorder()
	if !serveFile(rec, httptest.NewRequest(http.MethodGet, "/leak.txt", nil), cfg, "leak.txt") || rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("fallback open = %d %q", rec.Code, rec.Body.String())
	}
}

type panicFS struct{ fs.FS }
type panicFile struct{ fs.File }
type closePanicFile struct{ fs.File }

func (panicFile) Read([]byte) (int, error) { panic("read") }
func (closePanicFile) Close() error        { panic("close") }
func (p panicFS) Open(name string) (fs.File, error) {
	if name == "big.bin" {
		if f, err := p.FS.Open(name); err == nil {
			return panicFile{f}, nil
		}
	}
	return p.FS.Open(name)
}

func waitUntil(deadline time.Time, cond func() bool) bool {
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

func TestSweepBackgroundHashPanicCostsOnlyTheETag(t *testing.T) {
	c := newDigestCache()
	base := fstest.MapFS{"big.bin": {Data: bytes.Repeat([]byte("x"), 8)}}
	st, err := fs.Stat(base, "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	key, closeKey := keyOf("big.bin", st), digestKey{name: "close"}
	c.hashInBackground(key, func() (fs.File, error) { return panicFS{base}.Open("big.bin") })
	c.hashInBackground(digestKey{name: "boom"}, func() (fs.File, error) { panic("open") })
	c.hashInBackground(closeKey, func() (fs.File, error) {
		f, err := base.Open("big.bin")
		return closePanicFile{f}, err
	})
	deadline := time.Now().Add(2 * time.Second)
	if !waitUntil(deadline, func() bool { return len(c.slots) == 0 }) {
		t.Fatal("a panicking hash kept its slot")
	}
	if _, ok := c.done.Load(key); ok {
		t.Fatal("a panicking read stored a digest")
	}
	for _, k := range []digestKey{key, closeKey} {
		if !waitUntil(deadline, func() bool { _, running := c.inflight.Load(k); return !running }) {
			t.Fatalf("inflight key %q leaked", k.name)
		}
	}
	c.hashInBackground(key, func() (fs.File, error) { return base.Open("big.bin") })
	if !waitUntil(deadline, func() bool { _, ok := c.done.Load(key); return ok }) {
		t.Fatal("revision could not be hashed after panic")
	}
}
