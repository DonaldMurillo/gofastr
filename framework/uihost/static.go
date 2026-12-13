package uihost

import (
	"io"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/rootfs"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework/dev"
)

// StaticDir returns the configured static directory path.
func (ds *UIHost) StaticDir() string {
	return ds.staticDir
}

// SetStaticFS sets the filesystem static files are served from. An
// os.DirFS is re-rooted so a symlink out of it is refused; any other
// fs.FS is used as given and must not follow symlinks.
func (ds *UIHost) SetStaticFS(fsys fs.FS) {
	ds.staticFS = rootfs.ConfineDirFS(fsys)
}

// HasStaticFS reports whether an embedded static FS is configured.
func (ds *UIHost) HasStaticFS() bool {
	return ds.staticFS != nil
}

// StaticFS returns the configured embedded static FS, or nil if none.
func (ds *UIHost) StaticFS() fs.FS {
	return ds.staticFS
}

func (ds *UIHost) staticRootOf() *rootfs.Root {
	ds.staticRootOnce.Do(func() {
		if ds.staticDir == "" {
			return
		}
		root, err := rootfs.Open(ds.staticDir)
		if err != nil {
			return
		}
		ds.staticRoot = root
	})
	return ds.staticRoot
}

func staticRel(urlPath string) string {
	return strings.TrimPrefix(path.Clean("/"+urlPath), "/")
}

func staticServable(fsys fs.FS, rel string) bool {
	if sub, ok := strings.CutPrefix(rel, ".well-known/"); ok {
		wk, err := fs.Sub(fsys, ".well-known")
		return err == nil && !corestatic.RefusesIn(wk, sub)
	}
	return !corestatic.RefusesIn(fsys, rel)
}

func (ds *UIHost) resolvesStaticOrScreen(r *http.Request) bool {
	path := r.URL.Path
	if hasTruncatingControl(path) {
		return false
	}
	if path == "/favicon.ico" {
		return true
	}
	if _, _, ok := ds.staticRootFile(path); ok {
		return true
	}
	if f, _, ok := ds.staticFSFile(path); ok {
		f.Close()
		return true
	}
	if ds.faviconURL != "" && path == ds.faviconURL {
		return true
	}
	return ds.App != nil && ds.resolvesPage(routePath(r))
}

func (ds *UIHost) resolvesPage(path string) bool {
	if _, _, ok := ds.App.Router.Resolve(path); ok {
		return true
	}
	if path != "/" && !strings.HasSuffix(path, "/") {
		if _, _, ok := ds.App.Router.Resolve(path + "/"); ok {
			return true
		}
	}
	_, _, ok := ds.dynamicLLMMD(path)
	return ok
}

// staticRootFile is the regular file under StaticDir that path names.
func (ds *UIHost) staticRootFile(path string) (rel string, info fs.FileInfo, ok bool) {
	root := ds.staticRootOf()
	if path == "/" || root == nil {
		return "", nil, false
	}
	rel = staticRel(path)
	if rel == "" || !staticServable(root.FS(), rel) {
		return "", nil, false
	}
	info, err := root.Stat(filepath.FromSlash(rel))
	if err != nil || info.IsDir() {
		return "", nil, false
	}
	return rel, info, true
}

// staticFSFile opens the non-directory entry of the static fs.FS that path names; the caller closes it.
func (ds *UIHost) staticFSFile(path string) (f fs.File, cleanPath string, ok bool) {
	if path == "/" || ds.staticFS == nil {
		return nil, "", false
	}
	cleanPath = strings.TrimPrefix(path, "/")
	if cleanPath == "" || !staticServable(ds.staticFS, cleanPath) {
		return nil, "", false
	}
	//gofastr:allow(rootread) caller-supplied fs.FS: embed.FS carries no symlinks and os.DirFS is re-rooted through os.OpenRoot at install time; the *os.File branch above already goes through os.Root
	f, err := ds.staticFS.Open(cleanPath)
	if err != nil {
		return nil, "", false
	}
	if fsEntryIsDir(f) {
		_ = f.Close()
		return nil, "", false
	}
	return f, cleanPath, true
}

// dynamicLLMMD is the screen whose llm.md path names, when page docs are on and it has not opted out.
func (ds *UIHost) dynamicLLMMD(path string) (base string, scr *app.Screen, ok bool) {
	if ds.App == nil || !ds.pageDocsOn() || !strings.HasSuffix(path, "/llm.md") {
		return "", nil, false
	}
	base = strings.TrimSuffix(path, "/llm.md")
	if base == "" {
		base = "/"
	}
	scr, _, ok = ds.App.Router.Resolve(base)
	if !ok || scr.NoLLMMD {
		return "", nil, false
	}
	return base, scr, true
}

func devStaticNoStore(w http.ResponseWriter) {
	if dev.Enabled() {
		w.Header().Set("Cache-Control", "no-store")
	}
}

func serveStaticStream(w http.ResponseWriter, r *http.Request, name string, body io.Reader, size int64, mod time.Time) {
	h := w.Header()
	if !mod.IsZero() && !mod.Equal(time.Unix(0, 0)) {
		h.Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	}
	if code := corestatic.PreconditionStatus(r, h.Get("Etag"), mod); code != 0 {
		w.WriteHeader(code)
		return
	}
	h.Set("Content-Type", corestatic.DetectFromName(name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.CopyN(w, body, size)
	}
}

func fsEntryIsDir(f fs.File) bool {
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return false
	}
	_ = f.Close()
	return true
}
