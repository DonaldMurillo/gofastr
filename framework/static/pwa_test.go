package static

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/chromedp/chromedp"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func buildPWASite(t *testing.T, basePath string, offline ...component.Component) string {
	t.Helper()
	var offlineScreen component.Component
	if len(offline) > 0 {
		offlineScreen = offline[0]
	}
	staticDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staticDir, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		filepath.Join("icons", "icon-192.png"): "png-192",
		"hero.png":                             "png-hero",
	} {
		if err := os.WriteFile(filepath.Join(staticDir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := coreapp.NewApp("Meridian")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(staticDir), uihost.WithPWA(uihost.PWAConfig{
		ThemeColor:    "#112233",
		Icons:         []uihost.PWAIcon{{Src: "/icons/icon-192.png", Sizes: "192x192", Type: "image/png"}},
		Precache:      []string{"/hero.png"},
		OfflineScreen: offlineScreen,
	}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: basePath}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	return out
}

func readOut(t *testing.T, out, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("expected %s in export: %v", rel, err)
	}
	return string(b)
}

func readJSONMap(t *testing.T, out, rel string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(readOut(t, out, rel)), &m); err != nil {
		t.Fatalf("%s invalid JSON: %v", rel, err)
	}
	return m
}

func TestBuildEmitsPWAAssets(t *testing.T) {
	out := buildPWASite(t, "")
	m := readJSONMap(t, out, "manifest.webmanifest")
	if m["start_url"] != "/" || m["scope"] != "/" {
		t.Errorf("apex manifest = %v / %v, want / / /", m["start_url"], m["scope"])
	}
	if sw := readOut(t, out, "service-worker.js"); !strings.Contains(sw, `"/__gofastr/runtime.js"`) || !strings.Contains(sw, `"/hero.png"`) {
		t.Errorf("sw missing shell/assets:\n%s", sw)
	}
	if reg := readOut(t, out, "__gofastr/pwa/register.js"); !strings.Contains(reg, `var url = "/service-worker.js"`) {
		t.Errorf("register.js wrong target:\n%s", reg)
	}
	if off := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(strings.ToLower(off), "offline") {
		t.Errorf("offline page missing offline content:\n%s", off)
	}
	if page := readOut(t, out, "index.html"); !strings.Contains(page, `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Errorf("exported page missing manifest link:\n%s", page)
	}
}

func TestBuildPWABasePath(t *testing.T) {
	out := buildPWASite(t, "/sub")
	m := readJSONMap(t, out, "manifest.webmanifest")
	if m["start_url"] != "/sub/" || m["scope"] != "/sub/" || m["id"] != "/sub/" {
		t.Errorf("base manifest = %v / %v / %v", m["start_url"], m["scope"], m["id"])
	}
	if icons := m["icons"].([]any); icons[0].(map[string]any)["src"] != "/sub/icons/icon-192.png" {
		t.Errorf("icon src = %v", icons[0])
	}
	sw := readOut(t, out, "service-worker.js")
	for _, want := range []string{`"/sub/__gofastr/runtime.js"`, `"/sub/hero.png"`, `"/sub/__gofastr/pwa/offline"`} {
		if !strings.Contains(sw, want) {
			t.Errorf("sw missing %s:\n%s", want, sw)
		}
	}
	if strings.Contains(sw, `"/__gofastr/runtime.js"`) {
		t.Errorf("sw kept unprefixed shell entry:\n%s", sw)
	}
	if reg := readOut(t, out, "__gofastr/pwa/register.js"); !strings.Contains(reg, `var url = "/sub/service-worker.js"`) || !strings.Contains(reg, `scope: "/sub/"`) {
		t.Errorf("register.js wrong base:\n%s", reg)
	}
	if off := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(off, `href="/sub/__gofastr/app.css"`) {
		t.Errorf("offline page assets not base-prefixed:\n%s", off)
	}
}

type pwaStyledOffline struct{ styles []*registry.Style }

func (c pwaStyledOffline) Render() render.HTML {
	out := render.HTML("<p>offline</p>")
	for _, st := range c.styles {
		out += st.WrapHTML(render.HTML(`<div class="x">x</div>`))
	}
	return out
}

func TestBuildPWAPrecacheEntriesAllResolve(t *testing.T) {
	out := buildPWASite(t, "/sub", pwaStyledOffline{pwaCompStyles})
	sw := readOut(t, out, "service-worker.js")
	_, after, ok := strings.Cut(sw, "var PRECACHE = ")
	if !ok {
		t.Fatalf("no PRECACHE in sw:\n%s", sw)
	}
	var precache []string
	if err := json.Unmarshal([]byte(after[:strings.Index(after, ";\n")]), &precache); err != nil {
		t.Fatalf("PRECACHE not JSON: %v", err)
	}
	for _, u := range precache {
		p := strings.TrimPrefix(u, "/sub")
		if q := strings.IndexAny(p, "?#"); q >= 0 {
			p = p[:q]
		}
		rel := strings.TrimPrefix(p, "/")
		if p == "/__gofastr/pwa/offline" {
			rel = "__gofastr/pwa/offline/index.html"
		}
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
			t.Errorf("precached URL %s missing file %s", u, rel)
		}
	}
}

func TestBuildNoPWAAssetsWithoutOption(t *testing.T) {
	a := coreapp.NewApp("x")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, rel := range []string{"manifest.webmanifest", "service-worker.js", "__gofastr/pwa/register.js", "__gofastr/pwa/offline/index.html"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s should not exist without WithPWA", rel)
		}
	}
}

func checkPWAHashesSuppliedFile(t *testing.T, rel string) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	src := fstest.MapFS{rel: {Data: []byte("original")}}
	host.SetStaticFS(src)
	b := &Builder{Host: host, OutDir: t.TempDir()}
	build := func() string {
		if _, err := b.Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return readOut(t, b.OutDir, "service-worker.js")
	}
	first := build()
	src[rel].Data = []byte("updated")
	second := build()
	if got := readOut(t, b.OutDir, rel); got != "updated" {
		t.Fatalf("supplied file = %q, want updated", got)
	}
	if first == second {
		t.Error("supplied file changed but worker stayed identical")
	}
	if second != build() {
		t.Error("unchanged supplied file produced different worker")
	}
}

func TestPWAHashesSuppliedFiles(t *testing.T) {
	for _, rel := range []string{"__gofastr/pwa/offline/index.html", "__gofastr/pwa/register.js", "manifest.webmanifest", "es/manifest.webmanifest"} {
		t.Run(rel, func(t *testing.T) { checkPWAHashesSuppliedFile(t, rel) })
	}
}

func TestPWAOfflinePageCarriesCSP(t *testing.T) {
	policy := "default-src 'self'; font-src 'self' https://fonts.gstatic.com; frame-ancestors 'none'"
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{ThemeColor: "#112233"})), OutDir: out, ContentSecurityPolicy: policy}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	page := readOut(t, out, "__gofastr/pwa/offline/index.html")
	want := `<meta http-equiv="Content-Security-Policy" content="default-src 'self'; font-src 'self' https://fonts.gstatic.com">`
	if !strings.Contains(page, want) {
		t.Errorf("offline page lacks CSP meta %s:\n%s", want, page)
	}
}

type linkHome struct{}

func (linkHome) Render() render.HTML {
	return `<a href="/items/a%23b">item</a><a href="/items/caf%C3%A9">c</a>`
}

func TestPWAPrecachesEscapedPagePath(t *testing.T) {
	a := coreapp.NewApp("Esc")
	a.Register("/", linkHome{}, nil)
	a.Register("/items/:id", &keyedScreen{paths: []map[string]string{{"id": "a#b"}, {"id": "café"}}}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sw := readOut(t, out, "service-worker.js")
	if !strings.Contains(sw, `"/items/a%23b/"`) || strings.Contains(sw, `"/items/a#b/"`) || !strings.Contains(sw, `"/items/a%23b/llm.md"`) {
		t.Errorf("worker escaped precache wrong:\n%s", sw)
	}
	home := readOut(t, out, "index.html")
	for _, want := range []string{`href="/items/a%23b/"`, `href="/items/caf%C3%A9/"`} {
		if !strings.Contains(home, want) {
			t.Errorf("home lacks %s", want)
		}
	}
	readOut(t, out, "items/a#b/index.html")
}

func TestExportWritesLocaleManifests(t *testing.T) {
	a := coreapp.NewApp("Meridian")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	cat := i18n.NewMapCatalog()
	cat.Set("es", exportHello.Key(), i18n.Message{Text: "Hola"})
	tr := i18n.NewTranslator(cat, "en")
	set, err := i18n.NewPathLocales(tr)
	if err != nil {
		t.Fatal(err)
	}
	host.SetPathLocales(set)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/sub"}).Build(i18n.WithTranslator(context.Background(), tr)); err != nil {
		t.Fatalf("build: %v", err)
	}
	m := readJSONMap(t, out, "es/manifest.webmanifest")
	if m["start_url"] != "/sub/es" || m["scope"] != "/sub/" || m["id"] != "/sub/" {
		t.Errorf("es manifest = %v / %v / %v", m["start_url"], m["scope"], m["id"])
	}
	if root := readJSONMap(t, out, "manifest.webmanifest"); root["start_url"] != "/sub/" {
		t.Errorf("root manifest start_url = %v", root["start_url"])
	}
	if page := readOut(t, out, "es/index.html"); !strings.Contains(page, `<link rel="manifest" href="/sub/es/manifest.webmanifest">`) {
		t.Errorf("es page should link its own manifest:\n%s", page)
	}
	if sw := readOut(t, out, "service-worker.js"); !strings.Contains(sw, `"/sub/es/manifest.webmanifest"`) {
		t.Errorf("worker should precache es manifest:\n%s", sw)
	}
}

func TestPWAStaticChromeE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	execPath := chromedptest.BrowserPath(t)
	a := coreapp.NewApp("Static App")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	srv := &http.Server{Handler: http.FileServer(http.Dir(out))}
	go srv.Serve(ln)

	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(execPath)), chromedptest.Timeout(120*time.Second))
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedptest.Poll(ctx, `!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, 30*time.Second); err != nil {
		t.Fatalf("service worker never took control: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/products/beta"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("offline navigation: %v", err)
	}
	var body, spa string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.body.innerText`, &body)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "product-beta") {
		t.Errorf("offline page = %q, want product-beta", body)
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`fetch('/products/alpha/').then((r) => r.text(), (e) => 'failed: ' + e)`, &spa, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(spa, "product-alpha") {
		t.Errorf("offline SPA fetch missed precache: %.200q", spa)
	}
}
