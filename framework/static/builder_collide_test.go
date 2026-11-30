package static

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestExportRefusesRedirectStaticFileCollision(t *testing.T) {
	for _, tc := range []struct{ name, from, file string }{
		{"plain", "/robots.txt", "robots.txt"},
		{"escaped", "/caf%C3%A9.txt", "café.txt"},
	} {
		for _, kind := range []string{"disk", "embedded", "extra"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				const body = "static asset"
				source := fstest.MapFS{tc.file: {Data: []byte(body)}}
				a := coreapp.NewApp("t")
				a.Register("/", &homeScreen{}, nil)
				a.Redirect(tc.from, "/")
				b := &Builder{OutDir: t.TempDir()}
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
				if kind != "extra" {
					rec := httptest.NewRecorder()
					b.Host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.from, nil))
					if rec.Code != http.StatusOK || rec.Body.String() != body {
						t.Fatalf("live GET %s: status %d, body %q; want 200 with the static file", tc.from, rec.Code, rec.Body.String())
					}
					t.Logf("live GET %s: %d %q", tc.from, rec.Code, rec.Body.String())
				}
				_, err := b.Build(context.Background())
				want := fmt.Sprintf("redirect source %q conflicts with static file %q", tc.from, "/"+tc.file)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("Build error = %v; want a collision naming the redirect source %q and static file %q", err, tc.from, "/"+tc.file)
				}
				t.Logf("Build error: %v", err)
			})
		}
	}
}

func TestExportRefusesRedirectDirectoryFileCollision(t *testing.T) {
	for _, tc := range []struct {
		name, from, file, source string
	}{
		{"parent disk", "/a/b", "/a", "disk"},
		{"parent embedded", "/a/b", "/a", "embedded"},
		{"ancestor extra", "/a/b/c", "/a", "extra"},
		{"case twin", "/Robots.txt", "/robots.txt", "embedded"},
		{"normalization twin", "/cafe\u0301.txt", "/café.txt", "embedded"},
		{"page", "/index.html", "/index.html", ""},
		{"contributor", "/data.json", "/data.json", "contributor"},
		{"headers", "/_headers", "/_headers", ""},
		{"redirect rules", "/_redirects", "/_redirects", ""},
		{"redirect stub", "/old/index.html", "/old/index.html", "redirect"},
		{"not found page", "/404.html", "/404.html", "404"},
		{"page markdown", "/llm.md", "/llm.md", ""},
		{"markdown index", "/llm-pages.md", "/llm-pages.md", ""},
		{"runtime asset", "/__gofastr/runtime.js", "/__gofastr/runtime.js", ""},
		{"SEO asset", "/robots.txt", "/robots.txt", "seo"},
		{"PWA asset", "/service-worker.js", "/service-worker.js", "pwa"},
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
			source := fstest.MapFS{strings.TrimPrefix(tc.file, "/"): {Data: []byte("asset")}}
			kind := "static"
			switch tc.source {
			case "disk":
				dir := t.TempDir()
				if err := os.CopyFS(dir, source); err != nil {
					t.Fatal(err)
				}
				b.Host = uihost.New(a, uihost.WithStaticDir(dir))
			case "embedded":
				b.Host.SetStaticFS(source)
			case "extra":
				b.ExtraDirs = map[string]fs.FS{"/": source}
			default:
				kind = "generated"
				switch tc.source {
				case "404":
					a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML {
						return l.Primary()
					}))
				case "contributor":
					b.Contributors = []Contributor{fileContributor{tc.file}}
				case "pwa":
					b.Host = uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
				case "redirect":
					a.Redirect("/old", "/")
				case "seo":
					b.Host = uihost.New(a, uihost.WithRobots(uihost.RobotsConfig{}))
				}
			}
			_, err := b.Build(context.Background())
			want := fmt.Sprintf("redirect source %q conflicts with %s file %q", tc.from, kind, tc.file)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Build error = %v; want %s", err, want)
			}
			t.Log(err)
		})
	}
}

func TestRejectedRedirectDoesNotSurviveReexport(t *testing.T) {
	for _, tc := range []struct{ name, from, file, kind string }{
		{"disk", "/Robots.txt", "/robots.txt", "static"},
		{"markdown", "/llm-pages.md", "/llm-pages.md", "generated"},
		{"PWA", "/service-worker.js", "/service-worker.js", "generated"},
		{"directory spelling", "/About/old", "/about/file.txt", "static"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			b := &Builder{OutDir: t.TempDir()}
			var opts []uihost.Option
			switch tc.name {
			case "disk", "directory spelling":
				dir := t.TempDir()
				file := filepath.Join(dir, strings.TrimPrefix(tc.file, "/"))
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("static asset"), 0o644); err != nil {
					t.Fatal(err)
				}
				opts = append(opts, uihost.WithStaticDir(dir))
			case "PWA":
				opts = append(opts, uihost.WithPWA(uihost.PWAConfig{}))
			}
			export := func(from string) error {
				a := coreapp.NewApp("t")
				a.Register("/", &homeScreen{}, nil)
				a.Redirect(from, "/")
				b.Host = uihost.New(a, opts...)
				_, err := b.Build(ctx)
				return err
			}
			want := fmt.Sprintf("redirect source %q conflicts with %s file %q", tc.from, tc.kind, tc.file)
			if tc.name == "directory spelling" {
				want = "differ only in case"
			}
			if err := export(tc.from); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("first export: %v; want %s", err, want)
			} else {
				t.Logf("first export: %v", err)
			}
			oldStub := filepath.Join(b.OutDir, strings.TrimPrefix(tc.from, "/"), "index.html")
			for _, p := range []string{oldStub, filepath.Join(b.OutDir, "_redirects")} {
				if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("after rejection, %s: stat error = %v; want not exist", p, err)
				}
			}
			if err := export("/moved"); err != nil {
				t.Fatalf("second export: %v", err)
			}
			if _, err := os.Stat(filepath.Join(b.OutDir, "moved", "index.html")); err != nil {
				t.Fatalf("replacement redirect missing: %v", err)
			}
			if _, err := os.Stat(oldStub); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("after re-export, old stub: stat error = %v; want not exist", err)
			}
			t.Log("re-export wrote the replacement redirect and no old stub")
		})
	}
}

func TestStaticSourceKeepsBuiltAssets(t *testing.T) {
	const index = "search/index.json"
	const stale = "stale copy"
	for _, kind := range []string{"disk", "embedded", "extra"} {
		t.Run(kind, func(t *testing.T) {
			source := fstest.MapFS{
				index:                  {Data: []byte(stale)},
				"llm-pages.md":         {Data: []byte(stale)},
				"__gofastr/runtime.js": {Data: []byte(stale)},
			}
			a := coreapp.NewApp("t")
			a.Register("/", &homeScreen{}, nil)
			host := uihost.New(a)
			b := &Builder{Host: host, OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{"/" + index}}}
			switch kind {
			case "disk":
				dir := t.TempDir()
				if err := os.CopyFS(dir, source); err != nil {
					t.Fatal(err)
				}
				host = uihost.New(a, uihost.WithStaticDir(dir))
				b.Host = host
			case "embedded":
				host.SetStaticFS(source)
			case "extra":
				b.ExtraDirs = map[string]fs.FS{"/": source}
			}
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := readOut(t, b.OutDir, index); got != "ASSET" {
				t.Errorf("contributor asset = %q, want ASSET", got)
			}
			for _, rel := range []string{"llm-pages.md", "__gofastr/runtime.js"} {
				if readOut(t, b.OutDir, rel) == stale {
					t.Errorf("%s was overwritten by the source copy", rel)
				}
			}
		})
	}
}

// slashProducts exports one record whose key holds a slash: it links as
// /products/a%2Fb and lands on products/a/b/index.html.
type slashProducts struct{ productScreen }

func (*slashProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "a/b"}}
}

// Two routes whose pages map to one file refuse the export instead of
// the later page silently replacing the earlier one.
func TestExportRefusesSharedPageFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &slashProducts{}, nil)
	a.Register("/products/a/b", &homeScreen{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
	_, err := b.Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "products/a/b/index.html") {
		t.Fatalf("Build error = %v, want a refusal naming products/a/b/index.html", err)
	}
}

// caseProducts exports two records whose keys differ only in case.
type caseProducts struct{ productScreen }

func (*caseProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "A"}, {"slug": "a"}}
}

// Two pages whose files differ only in case are one file on a
// case-insensitive filesystem (APFS, NTFS by default): the later one
// replaced the earlier, so the export refuses them too.
func TestExportRefusesCaseFoldedFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &caseProducts{}, nil)
	b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
	_, err := b.Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "both export to") {
		t.Fatalf("Build error = %v, want a refusal of /products/A beside /products/a", err)
	}
}

// A redirect whose file differs from a page's only in case would replace
// that page on a case-insensitive filesystem, and so would a second
// redirect: the export refuses both.
func TestExportRefusesCaseFoldedRedirect(t *testing.T) {
	for name, setup := range map[string]func(a *coreapp.App){
		"page and redirect": func(a *coreapp.App) {
			a.Register("/About", &homeScreen{}, nil)
			a.Redirect("/about", "/About")
		},
		"two redirects": func(a *coreapp.App) {
			a.Register("/next", &homeScreen{}, nil)
			a.Redirect("/old", "/next")
			a.Redirect("/OLD", "/next")
		},
	} {
		a := coreapp.NewApp("t")
		setup(a)
		b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
		if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), "both export to") {
			t.Errorf("%s: Build error = %v, want a refusal of the case-folded pair", name, err)
		}
	}
}
