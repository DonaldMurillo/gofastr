package static

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/sdkdocs"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// A static-source or ExtraDirs file that differs from a page's file only
// in case is the page's file on a case-insensitive filesystem: it is
// refused like an exact match, so the rendered page stays.
func TestCopyRefusesCaseFoldedPage(t *testing.T) {
	src := fstest.MapFS{"about/index.html": {Data: []byte("STATIC")}}
	for name, setup := range map[string]func(*Builder){
		"static source": func(b *Builder) { b.Host.SetStaticFS(src) },
		"extra dir": func(b *Builder) {
			b.ExtraDirs = map[string]fs.FS{"/about": fstest.MapFS{"index.html": {Data: []byte("STATIC")}}}
		},
	} {
		a := coreapp.NewApp("t")
		a.Register("/About", &homeScreen{}, nil)
		out := t.TempDir()
		b := &Builder{Host: uihost.New(a), OutDir: out}
		setup(b)
		res, err := b.Build(context.Background())
		if err != nil {
			t.Fatalf("%s: Build: %v", name, err)
		}
		if slices.Contains(res.Assets, "/about/index.html") {
			t.Errorf("%s: copied about/index.html over the page About/index.html", name)
		}
		if got, _ := os.ReadFile(filepath.Join(out, "About", "index.html")); strings.Contains(string(got), "STATIC") {
			t.Errorf("%s: the page holds the static copy", name)
		}
	}
}

// A static source's _HEADERS is the generated _headers on a
// case-insensitive filesystem; copying it dropped the export's CSP. No
// host reads _HEADERS, so it is refused.
func TestCopyRefusesCaseFoldedHeaders(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	host := uihost.New(a)
	host.SetStaticFS(fstest.MapFS{"_HEADERS": {Data: []byte("/*\n  X-Mine: 1\n")}})
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Assets, "/_HEADERS") {
		t.Error("copied _HEADERS over the generated _headers")
	}
	if got, _ := os.ReadFile(filepath.Join(out, "_headers")); !strings.Contains(string(got), "Content-Security-Policy") {
		t.Errorf("_headers lost the generated policy:\n%s", got)
	}
}

// fileContributor returns one fixed file.
type fileContributor struct{ path string }

func (fileContributor) ExportStart(context.Context) error { return nil }
func (fileContributor) ExportPage(string, string) error   { return nil }
func (c fileContributor) ExportFiles(context.Context) (map[string][]byte, error) {
	return map[string][]byte{c.path: []byte("ASSET")}, nil
}

// A contributor file on a page's file, in any case, is refused: it
// replaced the page.
func TestContributorRefusesPageFile(t *testing.T) {
	for _, p := range []string{"/about/index.html", "/ABOUT/index.html", "/about/./index.html", "/x/../about/index.html"} {
		wantContributorRefused(t, "/about", p, "both export to")
	}
}

// wantContributorRefused builds an app with a page at route and a
// contributor writing p, and wants the build refused with an error
// holding want.
func wantContributorRefused(t *testing.T, route, p, want string) {
	t.Helper()
	a := coreapp.NewApp("t")
	a.Register(route, &homeScreen{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{p}}}
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: Build error = %v, want %q", p, err, want)
	}
}

// Renaming a route by case only rewrites the same file on a
// case-insensitive filesystem; pruning the old spelling deleted the new
// page.
func TestRebuildKeepsCaseRenamedPage(t *testing.T) {
	out := t.TempDir()
	for _, route := range []string{"/About", "/about"} {
		a := coreapp.NewApp("t")
		a.Register(route, &homeScreen{}, nil)
		if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
			t.Fatalf("Build %s: %v", route, err)
		}
	}
	for _, f := range []string{"index.html", "llm.md"} {
		if _, err := os.Stat(filepath.Join(out, "about", f)); err != nil {
			t.Errorf("the rebuilt page's %s is gone: %v", f, err)
		}
	}
	if !dirHas(t, out, "about") {
		t.Error("the rebuilt page's directory is not spelled about")
	}
}

// nfcProducts exports "café" precomposed and with a combining accent.
type nfcProducts struct{ productScreen }

func (*nfcProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "café"}, {"slug": "café"}}
}

// APFS treats the two spellings of "café" as one name, so the second
// page replaced the first: the export refuses them.
func TestExportRefusesNormalizedTwin(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &nfcProducts{}, nil)
	_, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "both export to") {
		t.Fatalf("Build error = %v, want a refusal of the two spellings", err)
	}
}

// An ExtraDirs file never replaces a framework asset the build wrote.
func TestExtraDirKeepsFrameworkAsset(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out,
		ExtraDirs: map[string]fs.FS{"/__gofastr": fstest.MapFS{"runtime.js": {Data: []byte("BAD")}}}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "__gofastr", "runtime.js")); string(got) == "BAD" {
		t.Error("an extra dir replaced the generated runtime.js")
	}
}

// A rail script on a page's file, in any case, or on a redirect's page,
// fails the build instead of replacing the page.
func TestRailScriptRefusesPageFile(t *testing.T) {
	for name, c := range map[string]struct {
		src   string
		setup func(*coreapp.App)
	}{
		"page in another case": {"/INDEX.HTML", func(*coreapp.App) {}},
		"redirect page":        {"/old/index.html", func(a *coreapp.App) { a.Redirect("/old", "/") }},
	} {
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		c.setup(a)
		host := uihost.New(a, uihost.WithExtraScripts(c.src))
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+c.src, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("JS")) })
		_, err := (&Builder{Host: host, OutDir: t.TempDir(), Handler: mux}).Build(context.Background())
		if err == nil || !strings.Contains(err.Error(), "would overwrite") {
			t.Errorf("%s: Build error = %v, want a refusal", name, err)
		}
	}
}

// A contributor file is recorded under the path it is written to, so a
// rebuild that no longer renders the page keeps the contributed file.
func TestContributorRecordsCleanPath(t *testing.T) {
	out := t.TempDir()
	a := coreapp.NewApp("t")
	a.Register("/about", &homeScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	a = coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	res, err := (&Builder{Host: uihost.New(a), OutDir: out, Contributors: []Contributor{fileContributor{"/about/./index.html"}}}).Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Assets, "/about/index.html") {
		t.Errorf("assets %v do not name /about/index.html", res.Assets)
	}
	if got, err := os.ReadFile(filepath.Join(out, "about", "index.html")); err != nil || string(got) != "ASSET" {
		t.Errorf("contributed file = %q, %v; want ASSET", got, err)
	}
}

// A backslash is a separator on Windows, so a contributor path holding
// one could land on a page there: it is refused everywhere.
func TestContributorRefusesBackslash(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/about", &homeScreen{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{`/about\index.html`}}}
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Fatalf("Build error = %v, want a backslash refusal", err)
	}
}

// A rail script whose path differs only in case from a file the build
// wrote is one file on a case-insensitive filesystem, and a second
// spelling on a case-sensitive host: the export refuses it instead of
// skipping it and leaving the page's script URL unwritten.
func TestRailScriptRefusesCaseTwin(t *testing.T) {
	for name, c := range map[string]struct {
		srcs  []string
		setup func(*uihost.UIHost)
	}{
		"static file": {[]string{"/REDUCERS.js"}, func(h *uihost.UIHost) {
			h.SetStaticFS(fstest.MapFS{"reducers.js": {Data: []byte("JS")}})
		}},
		"two scripts": {[]string{"/a.js", "/A.js"}, func(*uihost.UIHost) {}},
	} {
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		host := uihost.New(a, uihost.WithExtraScripts(c.srcs...))
		c.setup(host)
		mux := http.NewServeMux()
		for _, s := range c.srcs {
			mux.HandleFunc("GET "+s, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("JS")) })
		}
		_, err := (&Builder{Host: host, OutDir: t.TempDir(), Handler: mux}).Build(context.Background())
		if err == nil || !strings.Contains(err.Error(), "differ only in case") {
			t.Errorf("%s: Build error = %v, want a case refusal", name, err)
		}
	}
}

// An ExtraDirs file whose path differs only in case from a file the
// build wrote is refused for the same reason.
func TestExtraDirRefusesCaseTwin(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir(),
		ExtraDirs: map[string]fs.FS{"/__gofastr": fstest.MapFS{"RUNTIME.js": {Data: []byte("BAD")}}}}
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("Build error = %v, want a case refusal", err)
	}
}

// fs.FS names may hold a backslash, a separator on Windows: a static
// source or ExtraDirs file named about\index.html landed on the page
// there. Both are refused everywhere.
func TestCopyRefusesBackslash(t *testing.T) {
	src := fstest.MapFS{`about\index.html`: {Data: []byte("ASSET")}}
	for name, setup := range map[string]func(*Builder){
		"static source": func(b *Builder) { b.Host.SetStaticFS(src) },
		"extra dir":     func(b *Builder) { b.ExtraDirs = map[string]fs.FS{"/": src} },
	} {
		a := coreapp.NewApp("t")
		a.Register("/about", &homeScreen{}, nil)
		b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
		setup(b)
		if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "backslash") {
			t.Errorf("%s: Build error = %v, want a backslash refusal", name, err)
		}
	}
}

// A contributor file the build later rewrites in another case kept the
// contributor's spelling on a case-insensitive filesystem: _HEADERS
// left a case-sensitive host with no _headers and no frame-ancestors.
func TestContributorRefusesCaseTwin(t *testing.T) {
	for _, p := range []string{"/__gofastr/RUNTIME.js", "/LLM.md"} {
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		a.Redirect("/old", "/")
		b := &Builder{Host: uihost.New(a), OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{p}}}
		if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "differ only in case") {
			t.Errorf("%s: Build error = %v, want a case refusal", p, err)
		}
	}
}

// An ExtraDirs mount holding a backslash, and a static-dir file named
// with one, are refused like an fs.FS name: on Windows /about\ is
// /about/.
func TestCopyRefusesBackslashMount(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/about", &homeScreen{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir(),
		ExtraDirs: map[string]fs.FS{`/about\`: fstest.MapFS{"index.html": {Data: []byte("ASSET")}}}}
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Errorf("mount: Build error = %v, want a backslash refusal", err)
	}
	if filepath.Separator == '\\' {
		return // no file name holds a backslash there
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, `about\index.html`), []byte("ASSET"), 0o644); err != nil {
		t.Fatal(err)
	}
	b = &Builder{Host: uihost.New(a, uihost.WithStaticDir(dir)), OutDir: t.TempDir()}
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Errorf("static dir: Build error = %v, want a backslash refusal", err)
	}
}

// Two written files whose directories differ only in case share one
// directory on a case-insensitive filesystem, spelled the first way: a
// static OFFLINE/ left the worker's offline/ URL missing on a
// case-sensitive host. A static file in another case than a generated
// PWA file is refused too, rather than taken as the user's copy.
func TestPWARefusesCaseTwin(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"offline dir": {"__gofastr/pwa/OFFLINE/index.html": "X"},
		"manifest":    {"MANIFEST.webmanifest": "{}"},
	} {
		dir := t.TempDir()
		for p, body := range files {
			full := filepath.Join(dir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}), uihost.WithStaticDir(dir))
		if _, err := (&Builder{Host: host, OutDir: t.TempDir()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), "differ only in case") {
			t.Errorf("%s: Build error = %v, want a case refusal", name, err)
		}
	}
}

// A build into an OutDir writes its own spelling of every file and
// directory, whatever an earlier run left: a leftover _HEADERS was
// truncated in place by the build's _headers and kept its name on APFS.
func TestRebuildRespellsLeftovers(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "_HEADERS"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !dirHas(t, out, "_headers") {
		t.Error("the rebuilt export has no entry spelled _headers")
	}
}

// dirHas reports whether dir lists an entry spelled exactly name.
func dirHas(t *testing.T, dir, name string) bool {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() == name {
			return true
		}
	}
	return false
}

// A static file under ABOUT/ beside the page about/index.html shares the
// page's directory on a case-insensitive filesystem, so one of the two
// spellings is lost; the export refuses them.
func TestExportRefusesCaseTwinDir(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/about", &homeScreen{}, nil)
	host := uihost.New(a)
	host.SetStaticFS(fstest.MapFS{"ABOUT/logo.png": {Data: []byte("PNG")}})
	_, err := (&Builder{Host: host, OutDir: t.TempDir()}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("Build error = %v, want a case refusal", err)
	}
}

// A contributor may not write _headers or _redirects in any case: the
// build writes the first over it and removes the second when the app
// has no redirects. The static dir's copy is the way to add rules.
func TestContributorRefusesHostRules(t *testing.T) {
	for _, p := range []string{"/_headers", "/_redirects", "/_HEADERS", "/_Redirects"} {
		wantContributorRefused(t, "/", p, "the export writes")
	}
}

type headerContributor struct {
	fileContributor
	rules []HeaderRule
}

func (c headerContributor) ExportHeaders() []HeaderRule { return c.rules }

func TestContributorHeadersKeepTheRootRules(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	ok := [][2]string{{"Content-Type", "application/json"}}
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out, BasePath: "/docs/", Contributors: []Contributor{
		fileContributor{"/plain.txt"},
		headerContributor{fileContributor{"/card.json"}, []HeaderRule{
			{Path: "/card.json", Headers: [][2]string{
				ok[0],
				{"content-security-policy", "default-src *"},
				{"X-Split", "a\n/*"},
				{"X-Bad\r", "b"},
				{"", "c"},
				{"X-Blank", " "},
			}},
			{Path: "/*", Headers: ok},
			{Path: "relative.json", Headers: ok},
			{Path: "/a\n/*", Headers: ok},
			{Path: "/empty.json"},
		}},
	}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, "_headers"))
	if err != nil {
		t.Fatal(err)
	}
	root, added, _ := strings.Cut(string(got), "\n\n")
	if !strings.HasPrefix(root, "/*\n  Content-Security-Policy: ") {
		t.Errorf("the root rules are not first:\n%s", got)
	}
	if want := "/docs/card.json\n  Content-Type: application/json\n"; added != want {
		t.Errorf("contributed headers = %q, want %q", added, want)
	}
}

// respell renames only an entry that is the build's file under another
// name. On a case-sensitive disk a stale _REDIRECTS is another file and
// stays as it is, and so does anything reached through a symlink.
func TestRespellRenamesOnlyTheSameFile(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "_REDIRECTS"), []byte("/go /old 301\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Stat(filepath.Join(out, "_redirects"))
	insensitive := statErr == nil
	if err := respell(out, []string{"_redirects"}); err != nil {
		t.Fatal(err)
	}
	if insensitive != dirHas(t, out, "_redirects") {
		t.Errorf("case-insensitive disk %v, but _redirects listed %v after respell", insensitive, !insensitive)
	}

	shared := filepath.Join(out, "shared", "DOCS")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("shared", filepath.Join(out, "public")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	// Behind the symlink the stale spelling is refused, not renamed:
	// the export would not serve /public/docs/ on a case-sensitive host.
	err := respell(out, []string{"public/docs/index.html"})
	if insensitive && (err == nil || !strings.Contains(err.Error(), "/public/DOCS")) {
		t.Errorf("a stale spelling behind a symlink passed: %v", err)
	}
	if !insensitive && err != nil {
		t.Errorf("a case-sensitive disk refused a distinct entry: %v", err)
	}
	if !dirHas(t, filepath.Join(out, "shared"), "DOCS") {
		t.Error("respell renamed shared/DOCS through the public symlink")
	}
}

// The worker's tree hash leaves out every file the PWA surface writes,
// in any case, so a rebuild over the same content reproduces the
// worker: a refused build's MANIFEST.webmanifest was hashed once, a
// locale tree's manifest only from the second build on, and a page
// directory left as ABOUT/ under its old name first.
func TestPWARebuildKeepsWorker(t *testing.T) {
	build := func(out string) string {
		t.Helper()
		a := coreapp.NewApp("t")
		a.Register("/", &helloScreen{}, nil)
		a.Register("/about", &helloScreen{}, nil)
		host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
		cat := i18n.NewMapCatalog()
		cat.Set("es", exportHello.Key(), i18n.Message{Text: "Hola"})
		tr := i18n.NewTranslator(cat, "en")
		set, err := i18n.NewPathLocales(tr)
		if err != nil {
			t.Fatal(err)
		}
		host.SetPathLocales(set)
		if _, err := (&Builder{Host: host, OutDir: out}).Build(i18n.WithTranslator(context.Background(), tr)); err != nil {
			t.Fatal(err)
		}
		sw, err := os.ReadFile(filepath.Join(out, "service-worker.js"))
		if err != nil {
			t.Fatal(err)
		}
		return string(sw)
	}
	out := t.TempDir()
	// Leftovers in another case: a refused build's manifest, and the
	// page of a route since renamed from /ABOUT.
	for _, f := range []string{"MANIFEST.webmanifest", "ABOUT/index.html"} {
		full := filepath.Join(out, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, second := build(out), build(out)
	if first != second {
		t.Error("an unchanged rebuild wrote another service worker")
	}
}

// statlessFS serves files whose Stat fails, as some fs.FS adapters do:
// directories list and files read, but a file's own metadata does not.
type statlessFS struct{ fs.FS }

func (s statlessFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if _, isDir := f.(fs.ReadDirFile); isDir {
		return f, nil
	}
	return statlessFile{f}, nil
}

type statlessFile struct{ fs.File }

func (statlessFile) Stat() (fs.FileInfo, error) { return nil, errors.ErrUnsupported }

// A static source whose files cannot be stat'ed read as absent, so the
// PWA surface wrote its own worker over the source's custom one.
func TestStaticWorkerWithoutStatKept(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &helloScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	host.SetStaticFS(statlessFS{fstest.MapFS{"service-worker.js": {Data: []byte("// custom worker")}}})
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sw := readOut(t, out, "service-worker.js"); sw != "// custom worker" {
		t.Errorf("the custom worker was replaced: %.80q", sw)
	}
}

// On a case-sensitive disk MANIFEST.webmanifest is a file of its own,
// served and precachable, yet the worker's tree hash left it out as if
// it were the generated manifest: a change to it kept the old worker,
// so installed clients kept the old bytes.
func TestPWAHashesDistinctCaseFile(t *testing.T) {
	out := t.TempDir()
	upper := filepath.Join(out, "MANIFEST.webmanifest")
	if err := os.WriteFile(upper, []byte(`{"name":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "manifest.webmanifest")); err == nil {
		t.Skip("case-insensitive disk: MANIFEST.webmanifest is the generated file here")
	}
	first := buildPWAWorker(t, out)
	if err := os.WriteFile(upper, []byte(`{"name":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if buildPWAWorker(t, out) == first {
		t.Error("a changed MANIFEST.webmanifest kept the old worker")
	}
}

// An alias of a generated PWA file (a symlink or hard link under any
// name, SERVICE-WORKER.JS on a case-sensitive disk) hashed the previous
// build's worker, so every rebuild over unchanged content wrote another
// worker and installed clients re-downloaded the site.
func TestPWAHashSkipsWorkerAlias(t *testing.T) {
	out := t.TempDir()
	buildPWAWorker(t, out)
	if err := os.Symlink("service-worker.js", filepath.Join(out, "sw-alias.js")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if buildPWAWorker(t, out) != buildPWAWorker(t, out) {
		t.Error("an unchanged rebuild beside a worker alias wrote another worker")
	}
}

// buildPWAWorker builds the hello-screen app with an empty PWA config
// into out and returns the exported service worker.
func buildPWAWorker(t *testing.T, out string) string {
	t.Helper()
	a := coreapp.NewApp("t")
	a.Register("/", &helloScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	return readOut(t, out, "service-worker.js")
}

// A refusal behind a symlink was judged from a listing cached before a
// later path renamed the same directory through its real name, and in
// path order: public/docs was refused although shared/docs, the same
// directory, was about to take the build's spelling.
func TestRespellLinkedAfterRename(t *testing.T) {
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(out, "shared", "DOCS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("shared", filepath.Join(out, "public")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	paths := []string{"public/docs/readme.txt", "public/foo/index.html", "shared/docs/index.html"}
	if err := respell(out, paths); err != nil {
		t.Fatalf("a directory the build respells through its real name was refused: %v", err)
	}
}

// The hash left out every alias of a PWA path, a user's own manifest
// among them: a precached alias of a static manifest kept the old
// worker when the manifest changed.
func TestPWAHashKeepsUserManifestAlias(t *testing.T) {
	out := t.TempDir()
	if err := os.Symlink("manifest.webmanifest", filepath.Join(out, "legacy.json")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	build := func(name string) string {
		t.Helper()
		a := coreapp.NewApp("t")
		a.Register("/", &helloScreen{}, nil)
		host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
		host.SetStaticFS(fstest.MapFS{"manifest.webmanifest": {Data: []byte(`{"name":"` + name + `"}`)}})
		if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return readOut(t, out, "service-worker.js")
	}
	if build("v1") == build("v2") {
		t.Error("a changed static manifest behind an alias kept the old worker")
	}
}

// A symlink whose target the build respelled kept naming the old
// spelling: APFS still resolved it, and a case-sensitive host found
// public dangling.
func TestRespellRefusesStaleLinkTarget(t *testing.T) {
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(out, "shared", "DOCS", "SECTIONS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("shared", "DOCS"), filepath.Join(out, "public")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := os.Stat(filepath.Join(out, "shared", "docs")); err != nil {
		t.Skip("case-sensitive disk: shared/docs is not shared/DOCS here")
	}
	err := respell(out, []string{"public/sections/a/index.html", "shared/docs/sections/b/index.html"})
	if err == nil || !strings.Contains(err.Error(), "/public") {
		t.Errorf("a symlink naming a respelled directory passed: %v", err)
	}
}

var (
	ssgCompStyle  = testCompStyle("ssg-comp")
	pwaCompStyles = []*registry.Style{testCompStyle("pwa-ssg-comp-1"), testCompStyle("pwa-ssg-comp-2")}
	exportHello   = i18n.Define("static_test.export.hello", "Hello")
)

func testCompStyle(name string) *registry.Style {
	return registry.RegisterStyle(name, func(theme style.Theme) string {
		return style.NewComponentSheet(name, theme).Rule(".x").Set("color", "red").End().MustBuild()
	})
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil))) })
	return &buf
}

func attachStaticSourceKind(t *testing.T, a *coreapp.App, b *Builder, kind string, source fstest.MapFS) {
	t.Helper()
	switch kind {
	case "disk":
		dir := t.TempDir()
		if err := os.CopyFS(dir, source); err != nil {
			t.Fatal(err)
		}
		b.Host = uihost.New(a, uihost.WithStaticDir(dir))
	case "embedded":
		b.Host = uihost.New(a)
		b.Host.SetStaticFS(source)
	case "extra":
		b.Host = uihost.New(a)
		b.ExtraDirs = map[string]fs.FS{"/": source}
	}
}

func TestManifestStaysOutOfExportTree(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	parent := t.TempDir()
	out := filepath.Join(parent, "site")
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), "gofastr-pages") {
			t.Errorf("export tree holds prune manifest %s", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "manifest", readOut(t, parent, ".site.gofastr-pages"), "index.html")
}

func TestManifestRefusesRootOutDir(t *testing.T) {
	root := filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
	if _, _, err := (&Builder{OutDir: root}).pageManifest(); err == nil {
		t.Fatalf("pageManifest(%q) succeeded, want error", root)
	}
	dir, name, err := (&Builder{OutDir: filepath.Join(t.TempDir(), "site")}).pageManifest()
	if err != nil || name != ".site.gofastr-pages" || filepath.Base(filepath.Join(dir, "site")) != "site" {
		t.Fatalf("pageManifest = %q, %q, %v", dir, name, err)
	}
}

type stopContributor struct{ started bool }

func (c *stopContributor) ExportStart(context.Context) error {
	c.started = true
	return errors.New("stop")
}
func (c *stopContributor) ExportPage(string, string) error                        { return nil }
func (c *stopContributor) ExportFiles(context.Context) (map[string][]byte, error) { return nil, nil }

func TestRootOutDirFailsBeforeWriting(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	root := filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
	stop := &stopContributor{}
	_, err := (&Builder{Host: uihost.New(a), OutDir: root, Contributors: []Contributor{stop}}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "filesystem root") {
		t.Fatalf("Build(%q) = %v, want filesystem-root refusal", root, err)
	}
	if stop.started {
		t.Error("Build reached contributors before refusing filesystem-root OutDir")
	}
}

func TestRebuildPrunesGatedPage(t *testing.T) {
	gated := false
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/private", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		if gated {
			return coreapp.Decision{Kind: coreapp.DecisionBlock, Status: 403}
		}
		return coreapp.Decision{Kind: coreapp.DecisionAllow}
	})), nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	readOut(t, out, "private/index.html")
	writeFiles(t, out, map[string]string{"private/notes.txt": "mine"})

	gated = true
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "private", "index.html")); err == nil {
		t.Errorf("rebuild kept gated /private")
	}
	readOut(t, out, "index.html")
	readOut(t, out, "private/notes.txt")
}

type shrinkingProducts struct {
	productScreen
	drop *bool
}

func (p *shrinkingProducts) StaticPaths(context.Context) []map[string]string {
	if *p.drop {
		return []map[string]string{{"slug": "alpha"}}
	}
	return []map[string]string{{"slug": "alpha"}, {"slug": "beta"}}
}

func TestRebuildPrunesDroppedPageAndDoc(t *testing.T) {
	drop := false
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &shrinkingProducts{drop: &drop}, nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	readOut(t, out, "products/beta/index.html")
	readOut(t, out, "products/beta/llm.md")

	drop = true
	b.ExtraDirs = map[string]fs.FS{"/products/beta": fstest.MapFS{"index.html": {Data: []byte("ARCHIVED")}}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "products", "beta", "llm.md")); err == nil {
		t.Error("rebuild kept dropped page llm.md")
	}
	if got := readOut(t, out, "products/beta/index.html"); got != "ARCHIVED" {
		t.Errorf("ExtraDirs file = %q, want ARCHIVED", got)
	}
}

type styledScreen struct{ style *registry.Style }

func (s *styledScreen) ScreenTitle(context.Context) string       { return "Styled" }
func (s *styledScreen) ScreenDescription(context.Context) string { return "" }
func (s *styledScreen) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (s *styledScreen) Render() render.HTML {
	return s.style.WrapHTML(render.HTML(`<div class="x">hi</div>`))
}

func TestSSGEmitsCatalogAndPerComponentCSS(t *testing.T) {
	st := ssgCompStyle
	name := st.Name()
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &styledScreen{style: st}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "comp css", readOut(t, out, "__gofastr/comp/"+name+".css"), `[data-cui-comp="`+name+`"] .x`)
	idx := readOut(t, out, "index.html")
	assertContainsAll(t, "index.html", idx, `<script type="application/json" id="gofastr-catalog">`, `"`+name+`"`, "/__gofastr/comp/"+name+".css")
	if strings.Contains(idx, "/__gofastr/comp-bundle.css") {
		t.Error("SSG output referenced comp-bundle.css")
	}
	for _, gone := range []string{"__gofastr/catalog.js", "__gofastr/routes.js"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(gone))); err == nil {
			t.Errorf("SSG should not emit %s", gone)
		}
	}
}

type linksScreen struct{}

func (linksScreen) ScreenTitle(context.Context) string       { return "Links" }
func (linksScreen) ScreenDescription(context.Context) string { return "" }
func (linksScreen) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (linksScreen) Render() render.HTML {
	return render.HTML(`<a href="/">root</a><a href="/about">page</a><a href="/about?tab=2#team">query</a>` +
		`<a href="/about/">slashed</a><a href="/products/alpha">expanded</a><a href="/team">registered slashed</a>` +
		`<a href="/products/gamma">not exported</a><a href="/files/report.pdf">file</a>` +
		`<a href="https://example.com/about">absolute</a><form action="/about" method="get"></form><pre>href=&quot;/about&quot;</pre>`)
}

func checkSlashedLinks(t *testing.T, f, page, base string) {
	t.Helper()
	assertContainsAll(t, f, page,
		`href="`+base+`/"`, `href="`+base+`/about/"`, `href="`+base+`/about/?tab=2#team"`,
		`href="`+base+`/products/alpha/"`, `href="`+base+`/team/"`, `action="`+base+`/about/"`,
		`href="`+base+`/products/gamma"`, `href="`+base+`/files/report.pdf"`,
		`href="https://example.com/about"`, `href=&quot;/about&quot;`)
	clean := strings.ReplaceAll(page, `&quot;/about&quot;`, "")
	for _, bad := range []string{`/about"`, `/about//`, `/products/alpha"`, `/team"`} {
		if strings.Contains(clean, `href="`+base+bad) {
			t.Errorf("%s still links %s", f, base+bad)
		}
	}
}

func TestExportLinksPagesWithSlash(t *testing.T) {
	def := widget.New("ssg-slash-test").Hidden().Slot("body", linksScreen{}).Build()
	widget.Mount(router.New(), &def)
	for _, base := range []string{"", "/gofastr"} {
		t.Run("base="+base, func(t *testing.T) {
			a := coreapp.NewApp("SSGTest")
			a.Register("/", &linksScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			a.Register("/products/:slug", &productScreen{}, nil)
			a.Register("/team/", &homeScreen{}, nil)
			out := t.TempDir()
			if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			for _, f := range []string{"index.html", "core-ui/widget/ssg-slash-test/chrome"} {
				checkSlashedLinks(t, f, readOut(t, out, f), base)
			}
		})
	}
}

func TestExportOfflinePageLinksWithSlash(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{OfflineScreen: linksScreen{}})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if page := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(page, `href="/about/"`) || strings.Contains(page, `href="/about"`) {
		t.Errorf("offline page link wrong: %s", page)
	}
}

type nfStaticFill string

func (f nfStaticFill) Render() render.HTML { return render.HTML("<span>" + string(f) + "</span>") }

type nfStaticScreen string

func (s nfStaticScreen) Render() render.HTML { return render.HTML("<p>" + string(s) + "</p>") }

func TestStaticBuildSkipsNotFoundOutlet(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGNF")
	toc := coreapp.NewOutlet("toc", coreapp.OutletOptions{Fallback: coreapp.FallbackNotFound})
	aside := coreapp.NewOutlet("aside", coreapp.OutletOptions{Default: nfStaticFill("help")})
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{Outlets: []*coreapp.Outlet{toc, aside}}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.Place(toc), l.Primary(), l.Place(aside))
	}))
	a.RegisterScreen(coreapp.NewScreen("/present", nfStaticScreen("PRESENT")).Fill(toc, nfStaticFill("TOC")), nil)
	a.RegisterScreen(coreapp.NewScreen("/missing", nfStaticScreen("MISSING")), nil)

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil || !slices.Equal(res.Pages, []string{"/present"}) {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/missing", "404")
	for _, gone := range []string{"missing/index.html", "missing/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Errorf("%s should not exist", gone)
		}
	}
	readOut(t, out, "present/llm.md")
	assertContainsAll(t, "present/index.html", readOut(t, out, "present/index.html"), "PRESENT")
}

type nfSetStatusScreen struct{ component.ContextOnly }

func (nfSetStatusScreen) RenderCtx(ctx context.Context) render.HTML {
	coreapp.SetStatus(ctx, http.StatusNotFound)
	return "<p>GONE</p>"
}

type nfDeclaredGone struct{}

func (nfDeclaredGone) Render() render.HTML   { return "<p>GONE FOR GOOD</p>" }
func (nfDeclaredGone) ScreenStatusCode() int { return http.StatusGone }

func TestStaticBuildSkipsSetStatusPage(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGStatus")
	a.RegisterScreen(coreapp.NewScreen("/present", nfStaticScreen("PRESENT")), nil)
	a.RegisterScreen(coreapp.NewScreen("/gone", &nfSetStatusScreen{}), nil)
	a.RegisterScreen(coreapp.NewScreen("/declared", nfDeclaredGone{}), nil)
	a.RegisterScreen(coreapp.NewScreen("/drawn", nfSetStatusScreen{}), nil)

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil || !slices.Equal(res.Pages, []string{"/present"}) {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/gone", "404")
	for _, f := range []string{"gone/index.html", "gone/llm.md", "declared/index.html", "declared/llm.md", "drawn/index.html", "drawn/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); !os.IsNotExist(err) {
			t.Errorf("%s written for 404/410 screen", f)
		}
	}
	readOut(t, out, "present/llm.md")
}

type staticTestRegistry struct{ entities []*entity.Entity }

func (f *staticTestRegistry) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(f.entities))
	for _, e := range f.entities {
		out[e.Config.Name] = e
	}
	return out
}
func (f *staticTestRegistry) AllSorted() []*entity.Entity { return f.entities }
func (f *staticTestRegistry) Get(name string) (*entity.Entity, error) {
	for _, e := range f.entities {
		if e.Config.Name == name {
			return e, nil
		}
	}
	return nil, fmt.Errorf("no entity %q", name)
}

func TestBuildExportsSDKDocsAndExtraDirs(t *testing.T) {
	reg := &staticTestRegistry{entities: []*entity.Entity{
		entity.Define("posts", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}),
	}}
	a := coreapp.NewApp("SDK Export")
	a.Register("/", &homeScreen{}, nil)
	if err := sdkdocs.Mount(a, router.New(), sdkdocs.Config{Registry: reg}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{
		"/docs/api/sdk": fstest.MapFS{
			"go.zip":        {Data: []byte("zip-bytes")},
			"manifest.json": {Data: []byte(`{"schemaVersion":1,"artifacts":{"go":{"file":"sdk-go.zip","sha256":"aa"}}}`)},
		},
	}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	assertContainsAll(t, "docs/api/index.html", readOut(t, out, "docs/api/index.html"), "SDKs")
	assertContainsAll(t, "entity page", readOut(t, out, "docs/api/entities/posts/index.html"), "title")
	if got := readOut(t, out, "docs/api/sdk/go.zip"); got != "zip-bytes" {
		t.Errorf("go.zip = %q", got)
	}
}

func TestBuildExtraDirsNeverClobber(t *testing.T) {
	a := coreapp.NewApp("Clobber")
	a.Register("/", &homeScreen{}, nil)
	staticDir := t.TempDir()
	writeFiles(t, staticDir, map[string]string{"dl/file.txt": "user-owned"})
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithStaticDir(staticDir)), OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"file.txt": {Data: []byte("extra-owned")}}}}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "dl/file.txt"); got != "user-owned" {
		t.Errorf("dl/file.txt = %q, want user-owned", got)
	}
}

func TestExtraDirsRebuildRefreshes(t *testing.T) {
	a := coreapp.NewApp("Rebuild")
	a.Register("/", &homeScreen{}, nil)
	host, out := uihost.New(a), t.TempDir()
	for _, v := range []string{"v1", "v2"} {
		if _, err := (&Builder{Host: host, OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"go.zip": {Data: []byte(v)}}}}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readOut(t, out, "dl/go.zip"); got != v {
			t.Errorf("build %s left dl/go.zip = %q", v, got)
		}
	}
}

func TestExtraDirsKeepRenderedPage(t *testing.T) {
	a := coreapp.NewApp("PageWins")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/dl", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"index.html": {Data: []byte("extra-owned")}}}}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readOut(t, out, "dl/index.html") == "extra-owned" {
		t.Error("extra dir replaced rendered /dl page")
	}
}

func TestBuildWarnsOnDynamicRouteWithoutStaticPaths(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGWarn")
	a.Register("/items/:id", &productScreenWithoutPaths{}, nil)
	res, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background())
	if err != nil || len(res.Pages) != 0 {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/items/:id", "StaticPaths")
}

func TestBuildNoWarnWhenStaticPathsProvided(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGOK")
	a.Register("/products/:slug", &productScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if strings.Contains(buf.String(), "/products/:slug") && strings.Contains(buf.String(), "StaticPaths") {
		t.Errorf("unexpected StaticPaths warning:\n%s", buf.String())
	}
}

type gatedStaticComp struct{ id string }

func (c *gatedStaticComp) SetParams(m map[string]string) { c.id = m["id"] }
func (c *gatedStaticComp) Render() render.HTML           { return render.HTML("<p>secret admin body</p>") }
func (c *gatedStaticComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "7"}}
}

type altLoginComp struct{}

func (*altLoginComp) Render() render.HTML { return render.HTML("<p>Please log in.</p>") }

type badPathsComp struct{ id string }

func (c *badPathsComp) SetParams(m map[string]string) { c.id = m["id"] }
func (c *badPathsComp) Render() render.HTML           { return render.Raw("x") }
func (c *badPathsComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "abc"}}
}

func TestBuildGatedScreenExportsWithheldDoc(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &productScreen{}, nil)
	scr := coreapp.NewScreen("/admin/{id:int}", &gatedStaticComp{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRenderAlt, AltFactory: func() component.Component { return &altLoginComp{} }}
	}))
	scr.Title = "Project NIGHTFALL"
	a.RegisterScreen(scr, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	body := readOut(t, out, "admin/7/llm.md")
	assertContainsAll(t, "llm.md", body, "withheld")
	if strings.Contains(body, "NIGHTFALL") || strings.Contains(body, "secret admin body") {
		t.Errorf("gated llm.md leaked content:\n%s", body)
	}
	if strings.Contains(readOut(t, out, "admin/7/index.html"), "secret admin body") {
		t.Error("gated page leaked content")
	}
}

func checkGatedScreenSkipped(t *testing.T, decision coreapp.Decision, wantSubs []string) {
	buf := captureSlog(t)
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/dashboard", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decision })), nil)
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("gated screen aborted export: %v", err)
	}
	readOut(t, out, "index.html")
	if _, err := os.Stat(filepath.Join(out, "dashboard", "index.html")); !os.IsNotExist(err) {
		t.Errorf("gated page written to OutDir")
	}
	if slices.Contains(res.Pages, "/dashboard") {
		t.Errorf("gated page in res.Pages: %v", res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), append([]string{"/dashboard"}, wantSubs...)...)
}

func TestGatedScreenSkippedNotFatal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision coreapp.Decision
		wantSubs []string
	}{
		{"redirect", coreapp.Decision{Kind: coreapp.DecisionRedirect, URL: "/login"}, []string{"redirect to", "/login"}},
		{"block", coreapp.Decision{Kind: coreapp.DecisionBlock, Status: 403}, []string{"block status 403"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkGatedScreenSkipped(t, tc.decision, tc.wantSubs) })
	}
}

func TestBuildFailsOnUnresolvableStaticPath(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &productScreen{}, nil)
	a.Register("/admin/{id:int}", &badPathsComp{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), "/admin/abc") {
		t.Errorf("expected loud failure naming /admin/abc, got %v", err)
	}
}

type helloScreen struct{ component.ContextOnly }

func (helloScreen) RenderCtx(ctx context.Context) render.HTML {
	return "<p>" + render.Text(exportHello.Text(ctx)) + `</p><a href="/about">about</a>`
}

func TestExportWritesLocaleTrees(t *testing.T) {
	def := widget.New("ssg-locale-test").Hidden().Slot("body", helloScreen{}).Build()
	widget.Mount(router.New(), &def)
	grouped := widget.New("ssg-locale-grouped").Hidden().Slot("body", helloScreen{}).Build()
	widget.Mount(router.New().Group("/v2"), &grouped)
	a := coreapp.NewApp("SSGLocale")
	a.Register("/", &helloScreen{}, nil)
	a.Register("/about", &helloScreen{}, nil)
	host := uihost.New(a)
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out, BasePath: "/site"}).Build(ctx)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `lang="es"`, "Hola", `href="/site/es/about/"`, `"base":"/site"`)
	assertContainsAll(t, "about", readOut(t, out, "about/index.html"), "Hello", `href="/site/about/"`)
	assertContainsAll(t, "es/index", readOut(t, out, "es/index.html"), "Hola")
	assertContainsAll(t, "es grouped widget", readOut(t, out, "es/v2/core-ui/widget/ssg-locale-grouped/chrome"), "Hola")
	assertContainsAll(t, "es widget", readOut(t, out, "es/core-ui/widget/ssg-locale-test/chrome"), "Hola")
	assertContainsAll(t, "en widget", readOut(t, out, "core-ui/widget/ssg-locale-test/chrome"), "Hello")
	if !slices.Contains(res.Pages, "/es/about") {
		t.Errorf("Result.Pages = %v, want /es/about", res.Pages)
	}
}

type fileLinkScreen struct{}

func (fileLinkScreen) Render() render.HTML {
	return `<a href="/files/report.pdf">report</a><a href="/dl/go.zip">sdk</a><a href="/nowhere">gone</a><a href="/about">about</a>`
}

func TestLocaleTreeKeepsFileLinks(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"files/report.pdf": "%PDF"})
	a := coreapp.NewApp("SSGLocaleFiles")
	a.Register("/", fileLinkScreen{}, nil)
	a.Register("/about", fileLinkScreen{}, nil)
	a.Register("/files/:slug", &productScreen{}, nil)
	a.Register("/dl/:slug", &productScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(src))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"go.zip": {Data: []byte("zip")}}}}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `href="/files/report.pdf"`, `href="/dl/go.zip"`, `href="/nowhere"`, `href="/es/about/"`)
	readOut(t, out, "files/report.pdf")
	readOut(t, out, "dl/go.zip")
}

func TestExportLoadingSpeaksLocale(t *testing.T) {
	a := coreapp.NewApp("SSGLoading")
	a.RegisterScreen(coreapp.NewScreen("/", &helloScreen{}).WithLoading(&coreapp.Loading{Show: coreapp.NewContextComponent(func(ctx context.Context) render.HTML {
		return "<i>" + render.Text(exportHello.Text(ctx)) + "</i>"
	})}), nil)
	host := uihost.New(a)
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for file, want := range map[string]string{"index.html": `\u003ci\u003eHello`, "es/index.html": `\u003ci\u003eHola`} {
		_, routes, _ := strings.Cut(readOut(t, out, file), `id="gofastr-routes">`)
		routes, _, _ = strings.Cut(routes, "</script>")
		assertContainsAll(t, file, routes, want)
	}
}

type cafeLinkScreen struct{}

func (cafeLinkScreen) Render() render.HTML { return `<a href="/caf%C3%A9">cafe</a>` }

func TestLocaleTreeTargetsFollowLinkRule(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"files/report.pdf": "%PDF"})
	a := coreapp.NewApp("SSGLocaleTargets")
	a.Register("/", cafeLinkScreen{}, nil)
	a.Register("/about", cafeLinkScreen{}, nil)
	a.Register("/café", cafeLinkScreen{}, nil)
	a.Redirect("/download", "/files/report.pdf")
	a.Redirect("/hola", "/es/about")
	a.Redirect("/team", "/about")
	host := uihost.New(a, uihost.WithStaticDir(src))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for from, want := range map[string]string{"es/download/index.html": `url=/files/report.pdf"`, "es/hola/index.html": `url=/es/about/"`, "es/team/index.html": `url=/es/about/"`} {
		assertContainsAll(t, from, readOut(t, out, from), want)
	}
	assertContainsAll(t, "_redirects", readOut(t, out, "_redirects"), "/es/download /files/report.pdf 308\n", "/es/hola /es/about/ 308\n")
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `href="/es/caf%C3%A9`)
}

func checkRedirectStaticFileCollision(t *testing.T, from, file, kind string) {
	const body = "static asset"
	source := fstest.MapFS{file: {Data: []byte(body)}}
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Redirect(from, "/")
	b := &Builder{OutDir: t.TempDir()}
	attachStaticSourceKind(t, a, b, kind, source)
	if kind != "extra" {
		rec := httptest.NewRecorder()
		b.Host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, from, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != body {
			t.Fatalf("live GET %s = %d %q", from, rec.Code, rec.Body.String())
		}
	}
	want := fmt.Sprintf("redirect source %q conflicts with static file %q", from, "/"+file)
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Build error = %v, want %q", err, want)
	}
}

func TestExportRefusesRedirectStaticFileCollision(t *testing.T) {
	for _, tc := range []struct{ name, from, file string }{{"plain", "/robots.txt", "robots.txt"}, {"escaped", "/caf%C3%A9.txt", "café.txt"}} {
		for _, kind := range []string{"disk", "embedded", "extra"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) { checkRedirectStaticFileCollision(t, tc.from, tc.file, kind) })
		}
	}
}

func configureCollisionSource(t *testing.T, a *coreapp.App, b *Builder, file, src string) string {
	t.Helper()
	source := fstest.MapFS{strings.TrimPrefix(file, "/"): {Data: []byte("asset")}}
	if src == "disk" || src == "embedded" || src == "extra" {
		attachStaticSourceKind(t, a, b, src, source)
		return "static"
	}
	switch src {
	case "404":
		a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML { return l.Primary() }))
	case "contributor":
		b.Contributors = []Contributor{fileContributor{file}}
	case "pwa":
		b.Host = uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	case "redirect":
		a.Redirect("/old", "/")
	case "seo":
		b.Host = uihost.New(a, uihost.WithRobots(uihost.RobotsConfig{}))
	}
	return "generated"
}

func TestExportRefusesRedirectDirectoryFileCollision(t *testing.T) {
	for _, tc := range []struct{ name, from, file, source string }{
		{"parent disk", "/a/b", "/a", "disk"}, {"parent embedded", "/a/b", "/a", "embedded"},
		{"ancestor extra", "/a/b/c", "/a", "extra"}, {"case twin", "/Robots.txt", "/robots.txt", "embedded"},
		{"normalization twin", "/cafe\u0301.txt", "/café.txt", "embedded"}, {"page", "/index.html", "/index.html", ""},
		{"contributor", "/data.json", "/data.json", "contributor"}, {"headers", "/_headers", "/_headers", ""},
		{"redirect rules", "/_redirects", "/_redirects", ""}, {"redirect stub", "/old/index.html", "/old/index.html", "redirect"},
		{"not found page", "/404.html", "/404.html", "404"}, {"page markdown", "/llm.md", "/llm.md", ""},
		{"markdown index", "/llm-pages.md", "/llm-pages.md", ""}, {"runtime asset", "/__gofastr/runtime.js", "/__gofastr/runtime.js", ""},
		{"SEO asset", "/robots.txt", "/robots.txt", "seo"}, {"PWA asset", "/service-worker.js", "/service-worker.js", "pwa"},
		{"PWA register script", "/__gofastr/pwa/register.js", "/__gofastr/pwa/register.js", "pwa"},
		{"PWA offline page", "/__gofastr/pwa/offline", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page trailing slash", "/__gofastr/pwa/offline/", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page file", "/__gofastr/pwa/offline/index.html", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page case twin", "/__gofastr/PWA/Offline", "/__gofastr/pwa/offline/index.html", "pwa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := coreapp.NewApp("t")
			a.Register("/", &homeScreen{}, nil)
			a.Redirect(tc.from, "/")
			b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
			kind := configureCollisionSource(t, a, b, tc.file, tc.source)
			want := fmt.Sprintf("redirect source %q conflicts with %s file %q", tc.from, kind, tc.file)
			if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Build error = %v, want %s", err, want)
			}
		})
	}
}

func checkRejectedRedirectReexport(t *testing.T, name, from, file, kind string) {
	ctx := context.Background()
	b := &Builder{OutDir: t.TempDir()}
	var opts []uihost.Option
	switch name {
	case "disk", "directory spelling":
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{strings.TrimPrefix(file, "/"): "static asset"})
		opts = append(opts, uihost.WithStaticDir(dir))
	case "PWA":
		opts = append(opts, uihost.WithPWA(uihost.PWAConfig{}))
	}
	export := func(src string) error {
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		a.Redirect(src, "/")
		b.Host = uihost.New(a, opts...)
		_, err := b.Build(ctx)
		return err
	}
	want := fmt.Sprintf("redirect source %q conflicts with %s file %q", from, kind, file)
	if name == "directory spelling" {
		want = "differ only in case"
	}
	if err := export(from); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("first export: %v, want %s", err, want)
	}
	oldStub := filepath.Join(b.OutDir, strings.TrimPrefix(from, "/"), "index.html")
	for _, p := range []string{oldStub, filepath.Join(b.OutDir, "_redirects")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("after rejection %s exists: %v", p, err)
		}
	}
	if err := export("/moved"); err != nil {
		t.Fatalf("second export: %v", err)
	}
	readOut(t, b.OutDir, "moved/index.html")
	if _, err := os.Stat(oldStub); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("after re-export old stub stat = %v", err)
	}
}

func TestRejectedRedirectDoesNotSurviveReexport(t *testing.T) {
	for _, tc := range []struct{ name, from, file, kind string }{
		{"disk", "/Robots.txt", "/robots.txt", "static"},
		{"markdown", "/llm-pages.md", "/llm-pages.md", "generated"},
		{"PWA", "/service-worker.js", "/service-worker.js", "generated"},
		{"directory spelling", "/About/old", "/about/file.txt", "static"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkRejectedRedirectReexport(t, tc.name, tc.from, tc.file, tc.kind) })
	}
}

func TestStaticSourceKeepsBuiltAssets(t *testing.T) {
	const index, stale = "search/index.json", "stale copy"
	for _, kind := range []string{"disk", "embedded", "extra"} {
		t.Run(kind, func(t *testing.T) {
			source := fstest.MapFS{index: {Data: []byte(stale)}, "llm-pages.md": {Data: []byte(stale)}, "__gofastr/runtime.js": {Data: []byte(stale)}}
			a := coreapp.NewApp("t")
			a.Register("/", &homeScreen{}, nil)
			b := &Builder{OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{"/" + index}}}
			attachStaticSourceKind(t, a, b, kind, source)
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := readOut(t, b.OutDir, index); got != "ASSET" {
				t.Errorf("contributor asset = %q, want ASSET", got)
			}
			for _, rel := range []string{"llm-pages.md", "__gofastr/runtime.js"} {
				if readOut(t, b.OutDir, rel) == stale {
					t.Errorf("%s overwritten by static source", rel)
				}
			}
		})
	}
}

type slashProducts struct{ productScreen }

func (*slashProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "a/b"}}
}

func assertBuildErrContains(t *testing.T, a *coreapp.App, want string) {
	t.Helper()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Build error = %v, want %q", err, want)
	}
}

func TestExportRefusesSharedPageFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &slashProducts{}, nil)
	a.Register("/products/a/b", &homeScreen{}, nil)
	assertBuildErrContains(t, a, "products/a/b/index.html")
}

type caseProducts struct{ productScreen }

func (*caseProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "A"}, {"slug": "a"}}
}

func TestExportRefusesCaseFoldedFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &caseProducts{}, nil)
	assertBuildErrContains(t, a, "both export to")
}

func TestExportRefusesCaseFoldedRedirect(t *testing.T) {
	for name, setup := range map[string]func(*coreapp.App){
		"page and redirect": func(a *coreapp.App) { a.Register("/About", &homeScreen{}, nil); a.Redirect("/about", "/About") },
		"two redirects": func(a *coreapp.App) {
			a.Register("/next", &homeScreen{}, nil)
			a.Redirect("/old", "/next")
			a.Redirect("/OLD", "/next")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := coreapp.NewApp("t")
			setup(a)
			assertBuildErrContains(t, a, "both export to")
		})
	}
}

// homeScreen renders a fixed HTML body.
type homeScreen struct{}

func (homeScreen) ScreenTitle(ctx context.Context) string       { return "Home" }
func (homeScreen) ScreenDescription(ctx context.Context) string { return "" }
func (homeScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }
func (homeScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text("Home"))
}

// loadingScreen sets a body string from Load(ctx), ensuring Load runs at SSG time.
type loadingScreen struct {
	Body string
}

func (l *loadingScreen) Load(ctx context.Context) error {
	l.Body = "loaded:" + ctx.Value(loadKey{}).(string)
	return nil
}
func (l *loadingScreen) ScreenTitle(ctx context.Context) string       { return "Loaded" }
func (l *loadingScreen) ScreenDescription(ctx context.Context) string { return "" }
func (l *loadingScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }
func (l *loadingScreen) Render() render.HTML                          { return render.HTML("<p>" + l.Body + "</p>") }

type loadKey struct{}

// productScreen has a dynamic :slug param and supplies StaticPaths for SSG.
type productScreen struct {
	slug string
}

func (p *productScreen) SetParams(params map[string]string)           { p.slug = params["slug"] }
func (p *productScreen) ScreenTitle(ctx context.Context) string       { return "Product " + p.slug }
func (p *productScreen) ScreenDescription(ctx context.Context) string { return "" }
func (p *productScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }
func (p *productScreen) Render() render.HTML                          { return render.HTML("<p>product-" + p.slug + "</p>") }
func (p *productScreen) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{
		{"slug": "alpha"},
		{"slug": "beta"},
	}
}

func TestBuildWritesIndexHTMLPerRoute(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(res.Pages) != 2 {
		t.Fatalf("expected 2 pages, got %v", res.Pages)
	}

	// Root → out/index.html ; /about → out/about/index.html.
	for _, rel := range []string{"index.html", "about/index.html"} {
		full := filepath.Join(out, rel)
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
		if !strings.Contains(string(data), "<h1") {
			t.Errorf("%s does not contain rendered body", rel)
		}
		if strings.Contains(string(data), "gofastr-sse") {
			t.Errorf("%s should not include SSE meta tag — SSG pages are session-less", rel)
		}
		if !strings.Contains(string(data), `<script defer src="/__gofastr/runtime.js">`) {
			t.Errorf("%s missing runtime.js script tag", rel)
		}
	}
}

// The build must emit the assets every generated page loads from
// /__gofastr: runtime.js (hydration) and color-scheme.js. Every page loads
// color-scheme.js synchronously at the top of <head> to set data-color-scheme
// before first paint (FOUC prevention); headless-navigation reads the stored
// scheme itself, but only from its own load onward — a missing file means a
// flash on every reload.
func TestBuildEmitsBootAssets(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, name := range []string{"runtime.js", "color-scheme.js"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(out, "__gofastr", name))
			if err != nil {
				t.Fatalf("%s missing: %v", name, err)
			}
			if len(data) == 0 {
				t.Errorf("%s is empty", name)
			}
		})
	}
}

func TestBuildEmitsSplitRuntimeModules(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}

	// runtime.js dynamically injects <script src="/__gofastr/runtime/<name>.js?v=<hash>">
	// for each split module (themeswitch, shortcut, copy, widgets, sse, …). A static host
	// ignores the ?v= query and resolves the file by path, so every module MUST exist on
	// disk, query-free, or the module load 404s and all client interactivity dies. This is
	// the regression the wget crawl had (it baked ?v= into the filename and 404'd).
	names := runtime.ModuleNames()
	if len(names) == 0 {
		t.Fatal("runtime.ModuleNames() returned no modules — test baseline assumption broken")
	}
	for _, name := range names {
		p := filepath.Join(out, "__gofastr", "runtime", name+".js")
		info, err := os.Stat(p)
		if err != nil {
			t.Errorf("split runtime module %q not dumped at %s: %v", name, p, err)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("split runtime module %q is empty", name)
		}
	}
}

func TestBuildPropagatesLoaderContext(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/p", &loadingScreen{}, nil)
	host := uihost.New(a)

	ctx := context.WithValue(context.Background(), loadKey{}, "marker")
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(out, "p", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "loaded:marker") {
		t.Errorf("Load did not run with the caller's context: %s", data)
	}
}

func TestBuildExpandsDynamicRoutesViaStaticPaths(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/products/:slug", &productScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(res.Pages) != 2 {
		t.Fatalf("expected 2 expanded pages, got %v", res.Pages)
	}
	for _, slug := range []string{"alpha", "beta"} {
		full := filepath.Join(out, "products", slug, "index.html")
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("missing %s: %v", full, err)
		}
		if !strings.Contains(string(data), "product-"+slug) {
			t.Errorf("%s missing slug body: %s", full, data)
		}
	}
}

type keyedScreen struct {
	key   string
	paths []map[string]string
}

func (k *keyedScreen) SetParams(params map[string]string) {
	k.key = params["id"] + params["rest"]
}
func (k *keyedScreen) Render() render.HTML                             { return render.HTML("<p>key=" + k.key + "</p>") }
func (k *keyedScreen) StaticPaths(context.Context) []map[string]string { return k.paths }

// A StaticPaths value substituted raw is read back decoded: "a%2Fb"
// rendered key "a/b", so the file for literal key "a%2Fb" held another
// record's page. The file sits where a static host resolves the
// sitemap's escaped URL (/items/a%252Fb decodes to items/a%2Fb).
func TestBuildEscapesStaticPathsValue(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/items/:id", &keyedScreen{paths: []map[string]string{{"id": "a%2Fb"}}}, nil)
	a.Register("/docs/:rest*", &keyedScreen{paths: []map[string]string{{"rest": "x%25y/z"}}}, nil)
	host := uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	// Each page keeps its sitemap entry, at the URL that reaches its file,
	// slashed like its links (slashPageLinks).
	sm, err := os.ReadFile(filepath.Join(out, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, loc := range []string{"/items/a%252Fb/</loc>", "/docs/x%2525y/z/</loc>"} {
		if !strings.Contains(string(sm), loc) {
			t.Errorf("sitemap misses %s:\n%s", loc, sm)
		}
	}
	for file, want := range map[string]string{
		filepath.Join("items", "a%2Fb", "index.html"):     "key=a%2Fb<",
		filepath.Join("docs", "x%25y", "z", "index.html"): "key=x%25y/z<",
	} {
		data, err := os.ReadFile(filepath.Join(out, file))
		if err != nil {
			t.Errorf("missing %s: %v", file, err)
			continue
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("%s does not hold %q", file, want)
		}
	}
}

// A key holding "/" is one routing segment (/items/a%2Fb); a static
// host decodes that URL to items/a/b, so the export writes the page
// there instead of refusing the whole build.
func TestBuildExportsKeyWithSlash(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/items/:id", &keyedScreen{paths: []map[string]string{{"id": "a/b"}}}, nil)
	host := uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm, err := os.ReadFile(filepath.Join(out, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sm), "/items/a%2Fb/</loc>") {
		t.Errorf("sitemap misses the a%%2Fb entry:\n%s", sm)
	}
	data, err := os.ReadFile(filepath.Join(out, "items", "a", "b", "index.html"))
	if err != nil {
		t.Fatalf("page for key a/b not written: %v", err)
	}
	if !strings.Contains(string(data), "key=a/b<") {
		t.Errorf("page does not render key a/b")
	}
}

type productScreenWithoutPaths struct{}

func (productScreenWithoutPaths) Render() render.HTML                          { return render.HTML("ignored") }
func (productScreenWithoutPaths) SetParams(map[string]string)                  {}
func (productScreenWithoutPaths) ScreenTitle(ctx context.Context) string       { return "" }
func (productScreenWithoutPaths) ScreenDescription(ctx context.Context) string { return "" }
func (productScreenWithoutPaths) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }

// ============================================================================
// SSG respects NoLLMMD opt-out
// ============================================================================

type noopScreen struct{}

func (noopScreen) Render() render.HTML                          { return render.HTML("<p>noop</p>") }
func (noopScreen) ScreenTitle(ctx context.Context) string       { return "Noop" }
func (noopScreen) ScreenDescription(ctx context.Context) string { return "" }
func (noopScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }

func TestBuild_NoLLMMD_PerScreen(t *testing.T) {
	a := coreapp.NewApp("NoLLMMDTest")
	a.Register("/public", &noopScreen{}, nil)
	a.Register("/secret", &noopScreen{}, nil)

	// Opt out /secret
	screen, _, _ := a.Router.Resolve("/secret")
	screen.NoLLMMD = true

	host := uihost.New(a)
	out := t.TempDir()
	_, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// /public should have llm.md
	if _, err := os.ReadFile(filepath.Join(out, "public", "llm.md")); err != nil {
		t.Error("expected public/llm.md to exist")
	}
	// /secret should NOT have llm.md
	if _, err := os.ReadFile(filepath.Join(out, "secret", "llm.md")); err == nil {
		t.Error("expected secret/llm.md to NOT exist")
	}
}

// TestBuildExpandsDynamicRoutesForLLMMD asserts that per-page llm.md files
// for dynamic routes are written under the concrete expanded paths (matching
// the HTML SSG structure), not under literal ":param" directories. A literal
// ":slug" directory is invalid on Windows and never URL-reachable elsewhere.
func TestBuildExpandsDynamicRoutesForLLMMD(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/products/:slug", &productScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}

	// One llm.md per concrete slug, mirroring the index.html layout.
	for _, slug := range []string{"alpha", "beta"} {
		full := filepath.Join(out, "products", slug, "llm.md")
		if _, err := os.ReadFile(full); err != nil {
			t.Errorf("missing %s: %v", full, err)
		}
	}

	// The literal ":slug" path must not be written.
	if _, err := os.Stat(filepath.Join(out, "products", ":slug")); err == nil {
		t.Errorf("SSG wrote a literal :slug directory — dynamic routes must be expanded")
	}
}

func TestBuild_NoLLMMD_GlobalApp(t *testing.T) {
	a := coreapp.NewApp("NoLLMMDGlobalTest")
	a.NoLLMMD = true
	a.Register("/home", &noopScreen{}, nil)

	host := uihost.New(a)
	out := t.TempDir()
	_, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// No llm.md should exist for any page
	if _, err := os.ReadFile(filepath.Join(out, "home", "llm.md")); err == nil {
		t.Error("expected home/llm.md to NOT exist with global NoLLMMD")
	}
	// No llm-pages.md index
	if _, err := os.ReadFile(filepath.Join(out, "llm-pages.md")); err == nil {
		t.Error("expected llm-pages.md to NOT exist with global NoLLMMD")
	}
}

func TestBuildMarksPagesStaticAndInjectsNotice(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	rep, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(rep.Pages) == 0 {
		t.Fatal("no pages exported")
	}

	data, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	s := string(data)

	// 1. <html> stamped with the runtime's static-mode switch so
	//    server-backed dispatches (RPC, widget catalog, open) no-op
	//    instead of 404'ing against the serverless host.
	if !strings.Contains(s, "<html data-cui-static") {
		head := s
		if len(head) > 200 {
			head = head[:200]
		}
		t.Errorf("exported page must stamp <html data-cui-static; got head:\n%s", head)
	}
	// 2. The run-locally notice is injected (doctrine: one styling
	//    surface: framework/ui.Banner).
	if !strings.Contains(s, "Static preview") {
		t.Errorf("exported page must carry the run-locally notice")
	}
	_, body, _ := strings.Cut(s, "<body")
	_, body, _ = strings.Cut(body, ">")
	want := string(ui.Banner(ui.BannerConfig{
		Title:       pageStaticTitle.English(),
		Body:        pageStaticBody.English(),
		Variant:     ui.BannerInfo,
		Dismissible: true,
		DismissID:   "gofastr-static-preview",
	}))
	if !strings.HasPrefix(body, want) {
		t.Errorf("<body> opens with\n%.600s\nwant the kit's dismissible banner\n%s", body, want)
	}
}

// TestRenderStaticPageHasNoStaticMarker pins that the marker is
// exporter-only: the host's own SSG-aware render (the input the Builder
// consumes) must NOT carry data-cui-static, so a live server using the
// same render path stays fully interactive.
func TestRenderStaticPageHasNoStaticMarker(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)

	html, err := host.RenderStaticPage(context.Background(), "/")
	if err != nil {
		t.Fatalf("RenderStaticPage: %v", err)
	}
	if strings.Contains(html, "data-cui-static") {
		t.Error("RenderStaticPage must NOT carry the static marker (exporter-only)")
	}
}

// The runtime's navigation looks a link up in the embedded route graph by
// its pathname. A base-path export rewrote the hrefs and left the graph
// root-relative, so nothing matched and every click was a full page load.
func TestBuildBasePathRewritesRouteGraph(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &renderScreen{Body: `<a href="/about">about</a>`}, nil)
	a.Register("/about", &renderScreen{Body: `<a href="/">home</a>`}, nil)
	host := uihost.New(a)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/gofastr"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	s := string(data)
	start := strings.Index(s, `id="gofastr-routes"`)
	if start < 0 {
		t.Fatalf("no route graph in the page: %s", s)
	}
	graph := s[start:]
	if end := strings.Index(graph, "</script>"); end >= 0 {
		graph = graph[:end]
	}
	for _, want := range []string{`"path":"/gofastr/about"`, `"path":"/gofastr/"`} {
		if !strings.Contains(graph, want) {
			t.Errorf("route graph lacks %s: %s", want, graph)
		}
	}
	if strings.Contains(graph, `"path":"/about"`) {
		t.Errorf("route graph kept a root-relative path the links no longer use: %s", graph)
	}
}

func TestBuildBasePathRewritesURLs(t *testing.T) {
	// Screen carrying a mix of link/asset URLs to prove the rewrite
	// prefixes root-absolute internal URLs and leaves others alone.
	linkScreen := &renderScreen{Body: `<script src="/__gofastr/runtime.js"></script>` +
		`<a href="/about">about</a>` +
		`<a href="/">home</a>` +
		`<a href="https://example.com">ext</a>` +
		`<a href="//cdn.example.com/lib.js">protocol-relative</a>` +
		`<a href="#frag">frag</a>`}
	a := coreapp.NewApp("SSGTest")
	a.Register("/", linkScreen, nil)
	host := uihost.New(a)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/gofastr"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	s := string(data)

	// Prefixed: root-absolute assets and internal nav.
	for _, want := range []string{
		`src="/gofastr/__gofastr/runtime.js"`,
		`href="/gofastr/about"`,
		`href="/gofastr/"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("want %q in HTML (base rewrite); not found", want)
		}
	}
	// Untouched: external, protocol-relative, fragment.
	for _, want := range []string{
		`href="https://example.com"`,
		`href="//cdn.example.com/lib.js"`,
		`href="#frag"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("want %q in HTML UNCHANGED (base rewrite must skip it); not found", want)
		}
	}

	// runtime.js has the base baked into its constructed module URLs.
	rt, err := os.ReadFile(filepath.Join(out, "__gofastr", "runtime.js"))
	if err != nil {
		t.Fatalf("read runtime.js: %v", err)
	}
	if !strings.Contains(string(rt), "/gofastr/__gofastr/runtime/") {
		t.Error("emitted runtime.js must bake BasePath into the split-module URL")
	}
}

func TestRewriteBaseURLsPreservesDollarInBasePath(t *testing.T) {
	b := &Builder{BasePath: "/sub$2026"}
	in := `<a href="/login">Sign in</a><script type="application/json" id="gofastr-routes">[{"path":"/login"}]</script>`
	want := `<a href="/sub$2026/login">Sign in</a><script type="application/json" id="gofastr-routes">[{"path":"/sub$2026/login"}]</script>`
	if got := b.rewriteBaseURLs(in); got != want {
		t.Errorf("rewriteBaseURLs = %s; want %s", got, want)
	}
}

func TestRewriteBaseURLs_PrefixesCatalogJSON(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	// The component catalog seeds inline JSON with stylePath values the
	// runtime lazy-loads. These are quoted root-absolute URLs, not
	// attributes. The regex path misses them, so they need the quoted-
	// value prefix pass.
	in := `<script>{"ui-banner":{"stylePath":"/__gofastr/comp/ui-banner.css","version":"abc"}}</script>` +
		`<a href="/about">x</a>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`"stylePath":"/gofastr/__gofastr/comp/ui-banner.css"`,
		`href="/gofastr/about"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rewriteBaseURLs: want %q; got:\n%s", want, out)
		}
	}
	// Version field untouched (not a /__gofastr/ path).
	if !strings.Contains(out, `"version":"abc"`) {
		t.Errorf("rewriteBaseURLs must not touch non-path JSON values; got:\n%s", out)
	}
}

// data-cui-push-state carries the navigation target a combobox/palette option
// routes to on selection. On a subpath deploy these root-absolute paths must
// be base-prefixed just like href/src. Otherwise selecting a command navigates
// to the apex path and 404s. External and protocol-relative values are left alone.
func TestRewriteBaseURLs_PrefixesPushState(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<li role="option" data-cui-push-state="/docs/">Docs</li>` +
		`<li role="option" data-cui-push-state="/">Home</li>` +
		`<li role="option" data-cui-push-state="/components/">Components</li>` +
		`<li role="option" data-cui-push-state="//cdn.example.com">proto-rel</li>` +
		`<li role="option" data-cui-push-state="https://example.com">ext</li>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`data-cui-push-state="/gofastr/docs/"`,
		`data-cui-push-state="/gofastr/"`,
		`data-cui-push-state="/gofastr/components/"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rewriteBaseURLs: want %q; got:\n%s", want, out)
		}
	}
	for _, want := range []string{
		`data-cui-push-state="//cdn.example.com"`,
		`data-cui-push-state="https://example.com"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rewriteBaseURLs must not touch external/proto-rel push-state; want %q unchanged; got:\n%s", want, out)
		}
	}
}

// data-cui-match-prefix names the section a link owns, which the runtime
// compares with the page path. The href gains the base, so the prefix
// must too, or the section never reads as current on a subpath deploy.
func TestRewriteBaseURLs_PrefixesMatchPrefix(t *testing.T) {
	b := &Builder{BasePath: "/site"}
	in := `<a href="/es/docs" data-cui-match-prefix="/es/docs">Docs</a>` +
		`<a href="/guide" data-cui-match-prefix>Guide</a>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`data-cui-match-prefix="/site/es/docs"`,
		`href="/site/guide" data-cui-match-prefix>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rewriteBaseURLs: want %q; got:\n%s", want, out)
		}
	}
}

// A form's action is where its submit navigates: on a subpath deploy a
// root-absolute one must carry the base, or the search page's GET form
// lands on the apex.
func TestRewriteBaseURLsPrefixesAction(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	out := b.rewriteBaseURLs(`<form action="/search" method="GET"></form><form action="//x.example/s"></form><form data-action="/keep"></form>`)
	for _, want := range []string{`action="/gofastr/search"`, `action="//x.example/s"`, `data-action="/keep"`} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in\n%s", want, out)
		}
	}
}

// renderScreen wraps a raw HTML body in a minimal Screen for tests.
type renderScreen struct{ Body string }

func (r *renderScreen) ScreenTitle(ctx context.Context) string     { return "Links" }
func (*renderScreen) ScreenDescription(ctx context.Context) string { return "" }
func (*renderScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }
func (r *renderScreen) Render() render.HTML                        { return render.HTML(r.Body) }

// Hidden click-to-open widgets (command palette, section-menu drawers) are
// not SSR-inlined; the runtime fetches their chrome on open. The export must
// dump the catalog JSON + each widget's chrome HTML + CSS as query-free files
// so those overlays resolve against the static tree instead of 404'ing.
func TestBuildDumpsWidgetCatalogAndChrome(t *testing.T) {
	a := coreapp.NewApp("SSGWidgetTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)
	def := widget.New("ssg-dump-test").
		Hidden().
		Slot("body", homeScreen{}).
		Build()
	live := router.New()
	widget.Mount(live, &def)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	cat, err := os.ReadFile(filepath.Join(out, "__gofastr", "widgets.json"))
	if err != nil {
		t.Fatalf("widgets.json missing: %v", err)
	}
	if !strings.Contains(string(cat), `"name":"ssg-dump-test"`) {
		t.Errorf("widgets.json missing the widget entry:\n%s", cat)
	}
	for _, rel := range []string{
		"core-ui/widget/ssg-dump-test/chrome",
		"core-ui/widget/ssg-dump-test/style.css",
	} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Errorf("missing widget asset %s: %v", rel, err)
		}
	}
	// The exported sheet is the bytes the live endpoint serves, minified
	// outside dev, not the commented source.
	exported, err := os.ReadFile(filepath.Join(out, "core-ui/widget/ssg-dump-test/style.css"))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	live.ServeHTTP(rec, httptest.NewRequest("GET", def.StylePath, nil))
	if string(exported) != rec.Body.String() {
		t.Errorf("exported widget CSS (%d bytes) differs from the live endpoint's (%d bytes)", len(exported), rec.Body.Len())
	}
}

type textScreen struct{ Text string }

func (s *textScreen) ScreenTitle(ctx context.Context) string       { return "T" }
func (s *textScreen) ScreenDescription(ctx context.Context) string { return "" }
func (s *textScreen) ScreenType() coreapp.ScreenType               { return coreapp.ScreenPage }
func (s *textScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text(s.Text))
}

// A static export is a closed page set: the emitted service worker must
// precache every exported page and asset so the installed PWA serves the
// whole site offline, and a content-only redeploy must change the worker
// bytes (or browsers would never rotate the stale cache).
func TestBuildStaticWorkerPrecachesExportedSite(t *testing.T) {
	build := func(text string) (Result, string) {
		a := coreapp.NewApp("SSGPWA")
		a.Register("/", &textScreen{Text: text}, nil)
		a.Register("/products/:slug", &productScreen{}, nil)
		host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
		out := t.TempDir()
		res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		sw, err := os.ReadFile(filepath.Join(out, "service-worker.js"))
		if err != nil {
			t.Fatalf("service-worker.js: %v", err)
		}
		return res, string(sw)
	}
	res, sw := build("one")
	if len(res.Pages) != 3 {
		t.Fatalf("expected 3 pages, got %v", res.Pages)
	}
	// Keyed by the slashed URL the export's links name (slashLinks).
	for _, p := range res.Pages {
		if !strings.Contains(sw, `"`+slashed(p)+`"`) {
			t.Errorf("exported page %s missing from worker precache:\n%s", slashed(p), sw)
		}
	}
	for _, a := range []string{"/__gofastr/runtime.js", "/__gofastr/color-scheme.js"} {
		if !strings.Contains(sw, `"`+a+`"`) {
			t.Errorf("exported asset %s missing from worker precache", a)
		}
	}
	_, sw2 := build("two")
	if sw == sw2 {
		t.Error("content-only change must alter the worker bytes so the SW update cycle fires")
	}
}

// Review-driven builder contracts: widget assets and llm.md reach the
// precache, a reused OutDir stays deterministic, and a user-supplied
// manifest wins over the generated one.
func TestBuildStaticWorkerReviewContracts(t *testing.T) {
	a := coreapp.NewApp("SSGPWA2")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sw1, err := os.ReadFile(filepath.Join(out, "service-worker.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"/llm.md"`, `"/llm-pages.md"`, `.css?v=`} {
		if !strings.Contains(string(sw1), want) {
			t.Errorf("worker precache missing %s", want)
		}
	}
	// Rebuild into the SAME OutDir with identical content: the worker must
	// be byte-identical (a hash that eats the previous build's PWA output
	// would rotate the cache on every no-op deploy).
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	sw2, err := os.ReadFile(filepath.Join(out, "service-worker.js"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sw1) != string(sw2) {
		t.Error("no-op rebuild into a reused OutDir must reproduce identical worker bytes")
	}
}

func TestBuildKeepsUserSuppliedManifest(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "manifest.webmanifest"), []byte(`{"name":"user-owned"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("SSGPWA3")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}), uihost.WithStaticDir(staticDir))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(out, "manifest.webmanifest"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "user-owned") {
		t.Errorf("generated manifest clobbered the user-supplied one: %s", b)
	}
}

func TestExportHelpersRefuseWhatTheyCannotPlace(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"index.html": true, "COMA.txt": true, "COM10": true, "LPT": true,
		"COM1.txt": false, "com¹": false, "lpt9.html": false, "aux.css": false, "trailing.": false, "a?b": false,
	} {
		if got := portableFilename(name); got != want {
			t.Errorf("portableFilename(%q) = %v, want %v", name, got, want)
		}
	}
	out := filepath.Join(t.TempDir(), "out")
	for dst, want := range map[string]string{
		filepath.Join(out, "..", "elsewhere"): "escapes",
		filepath.Dir(out):                     "escapes",
		"relative/path":                       "under",
	} {
		if _, err := relUnder(out, dst); err == nil || !strings.Contains(err.Error(), "static: refusing to write outside OutDir") || !strings.Contains(err.Error(), want) {
			t.Errorf("relUnder(%q) error = %v, want one saying it %s", dst, err, want)
		}
	}
	if rel, err := relUnder(out, filepath.Join(out, "a", "b.html")); err != nil || rel != filepath.Join("a", "b.html") {
		t.Errorf("relUnder inside OutDir = %q, %v", rel, err)
	}
	for in, want := range map[string]string{
		"/docs/__gofastr/runtime.js": "/docs/__gofastr/runtime.js", "/guide": "/docs/guide",
		"//cdn.example/x.js": "//cdn.example/x.js", "guide": "guide",
	} {
		if got := prefixRoot(in, "/docs"); got != want {
			t.Errorf("prefixRoot(%q) = %q, want %q", in, got, want)
		}
	}
	if got := prefixRouteGraph(`[{"path":"/a"},`, "/docs"); got != `[{"path":"/docs/a"},` {
		t.Errorf("an unparsable route graph was prefixed as %q", got)
	}
}

func TestRouteGraphAndCatalogFiltersLeaveBrokenEntriesAlone(t *testing.T) {
	t.Parallel()
	b := &Builder{BasePath: "/docs"}
	exported, pages := map[string]bool{"/guide": true}, map[string]bool{"/guide": true}
	for raw, want := range map[string]bool{
		`{"path":"/docs/guide"}`: true, `{"path":"/guide"}`: false, `{"path":"/docs/other"}`: false, `{"path":7}`: false,
	} {
		if got := b.routeEntryExported(json.RawMessage(raw), exported); got != want {
			t.Errorf("routeEntryExported(%s) = %v, want %v", raw, got, want)
		}
	}
	for raw, want := range map[string]string{
		`{"path":"/docs/old","redirect":"/docs/guide"}`:   `{"path":"/docs/old","redirect":"/docs/guide/"}`,
		`{"path":"/docs/old","redirect":"/docs/guide/"}`:  `{"path":"/docs/old","redirect":"/docs/guide/"}`,
		`{"path":"/docs/old","redirect":"/docs/absent"}`:  `{"path":"/docs/old","redirect":"/docs/absent"}`,
		`{"path":"/docs/old","redirect":["/docs/guide"]}`: `{"path":"/docs/old","redirect":["/docs/guide"]}`,
		`{"path":"/docs/old","redirect":""}`:              `{"path":"/docs/old","redirect":""}`,
		`{"path":"/docs/plain"}`:                          `{"path":"/docs/plain"}`,
		`["not an entry"]`:                                `["not an entry"]`,
	} {
		if got := string(b.slashRouteEntryRedirect(json.RawMessage(raw), pages)); got != want {
			t.Errorf("slashRouteEntryRedirect(%s) = %s, want %s", raw, got, want)
		}
	}
	if got := string(b.slashRouteEntryRedirect(json.RawMessage(`{"redirect":"/docs/guide"}`), nil)); got != `{"redirect":"/docs/guide"}` {
		t.Errorf("with no exported pages the redirect became %s", got)
	}
	kept, err := filterWidgetCatalog([]byte(`[{"cfg":{"name":"cart"},"html":"<b>"},{"cfg":{"name":"chat"}}]`), map[string]bool{"cart": true})
	if err != nil || string(kept) != `[{"cfg":{"name":"cart"},"html":"<b>"}]`+"\n" {
		t.Errorf("filterWidgetCatalog kept %q, %v", kept, err)
	}
	for _, raw := range []string{`{"cfg":{}}`, `[{"cfg":{"name":"cart"}},"loose"]`} {
		if out, err := filterWidgetCatalog([]byte(raw), map[string]bool{"cart": true}); err == nil {
			t.Errorf("filterWidgetCatalog(%s) = %q, want an error", raw, out)
		}
	}
}

func TestStaticExportLazyWithBasePath(t *testing.T) {
	a := coreapp.NewApp("lazy-static")
	a.Register("/", &renderScreen{Body: `<main><button data-cui-signal-inc="n">+</button></main>`}, nil, coreapp.LazyJS(coreapp.LazyInteraction))
	host := uihost.New(a)
	out := t.TempDir()
	b := &Builder{Host: host, OutDir: out, BasePath: "/demo"}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "__gofastr", "lazy.js")); err != nil {
		t.Fatalf("missing exported __gofastr/lazy.js: %v", err)
	}
	html, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	want := `src="/demo/__gofastr/lazy.js" data-cui-lazy="interaction" data-cui-lazy-scripts="/demo/__gofastr/runtime.js"`
	if !strings.Contains(string(html), want) {
		t.Errorf("exported HTML missing %q:\n%s", want, string(html))
	}
	if got := b.rewriteBaseURLs(`<script defer src="/__gofastr/lazy.js" data-cui-lazy="interaction" data-cui-lazy-scripts="/__gofastr/runtime.js /__gofastr/actions.js"></script>`); !strings.Contains(got, `data-cui-lazy-scripts="/demo/__gofastr/runtime.js /demo/__gofastr/actions.js"`) {
		t.Errorf("rewriteBaseURLs multi-script = %q", got)
	}
}
