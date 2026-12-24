package framework

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// TestExportStaticUsesAppCSP: ExportStatic hands the builder the policy
// the app configured for its live responses.
func TestExportStaticUsesAppCSP(t *testing.T) {
	site := coreapp.NewApp("export-csp")
	site.Register("/", &exportHomeComp{}, nil)
	policy := "default-src 'self'; font-src https://fonts.gstatic.com"
	fwApp := NewApp(WithoutDefaultMiddleware(), WithSecurityHeaders(middleware.SecurityHeadersConfig{
		ContentSecurityPolicy: policy,
	})).Mount(uihost.New(site))
	dir := t.TempDir()
	if err := fwApp.ExportStatic(context.Background(), dir, ""); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), `content="`+policy+`"`) {
		t.Errorf("the export ignored the app's Content-Security-Policy")
	}
	headers, err := os.ReadFile(filepath.Join(dir, "_headers"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(headers), policy) {
		t.Errorf("_headers ignored the app's Content-Security-Policy:\n%s", headers)
	}
}

// TestExportStaticUsesAppMediaSources: ExportStatic hands the builder the
// media sources the app allows on its live responses.
func TestExportStaticUsesAppMediaSources(t *testing.T) {
	site := coreapp.NewApp("export-media")
	site.Register("/", &exportHomeComp{}, nil)
	const cdn = "https://media.example.com/tracks/"
	fwApp := NewApp(WithoutDefaultMiddleware(), WithSecurityHeaders(middleware.SecurityHeadersConfig{
		MediaSources: []string{cdn},
	})).Mount(uihost.New(site))
	dir := t.TempDir()
	if err := fwApp.ExportStatic(context.Background(), dir, ""); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	headers, err := os.ReadFile(filepath.Join(dir, "_headers"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(headers), "media-src 'self' "+cdn) {
		t.Errorf("_headers ignored the app's MediaSources:\n%s", headers)
	}
}

// TestExportStaticUsesAppConnectSources: ExportStatic forwards ConnectSources
// into both the exported page's CSP meta tag and _headers, and fails if
// ConnectSources is set beside an explicit ContentSecurityPolicy.
func TestExportStaticUsesAppConnectSources(t *testing.T) {
	site := coreapp.NewApp("export-connect")
	site.Register("/", &exportHomeComp{}, nil)
	const api = "https://api.example.com"
	fwApp := NewApp(WithoutDefaultMiddleware(), WithSecurityHeaders(middleware.SecurityHeadersConfig{
		ConnectSources: []string{api},
	})).Mount(uihost.New(site))
	dir := t.TempDir()
	if err := fwApp.ExportStatic(context.Background(), dir, ""); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	want := "connect-src 'self' " + api
	page, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), want) {
		t.Errorf("page meta ignored the app's ConnectSources:\n%s", page)
	}
	headers, err := os.ReadFile(filepath.Join(dir, "_headers"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(headers), want) {
		t.Errorf("_headers ignored the app's ConnectSources:\n%s", headers)
	}

	conflictApp := NewApp(WithoutDefaultMiddleware(), WithSecurityHeaders(middleware.SecurityHeadersConfig{
		ContentSecurityPolicy: "default-src 'self'",
		ConnectSources:        []string{api},
	})).Mount(uihost.New(site))
	if err := conflictApp.ExportStatic(context.Background(), t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "ConnectSources") {
		t.Errorf("ExportStatic accepted ConnectSources beside ContentSecurityPolicy: %v", err)
	}
}

type exportHomeComp struct{}

func (exportHomeComp) Render() render.HTML { return render.HTML("<main>home</main>") }

func TestAppExportStatic_BuildsSiteAndModules(t *testing.T) {
	site := coreapp.NewApp("export-test")
	site.Register("/", &exportHomeComp{}, nil)
	host := uihost.New(site)
	fwApp := NewApp(WithoutDefaultMiddleware()).Mount(host)

	dir := t.TempDir()
	if err := fwApp.ExportStatic(context.Background(), dir, ""); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Errorf("index.html missing: %v", err)
	}
	// The split runtime module that 404'd under the wget crawl must
	// now be on disk. The themeswitch module retired with the theme
	// family's move onto headless-navigation; the navigation module
	// that replaced it is the exported split module now.
	if _, err := os.Stat(filepath.Join(dir, "__gofastr", "runtime", "headless-navigation.js")); err != nil {
		t.Errorf("split runtime module missing: %v", err)
	}
}

func TestAppExportStatic_NoHostErrors(t *testing.T) {
	fwApp := NewApp(WithoutDefaultMiddleware())
	err := fwApp.ExportStatic(context.Background(), t.TempDir(), "")
	if err == nil {
		t.Error("expected error when no uihost.UIHost is mounted")
	}
}

func TestAppExportStaticBasePath(t *testing.T) {
	site := coreapp.NewApp("export-base-test")
	site.Register("/about", &exportHomeComp{}, nil)
	site.Redirect("/old", "/about")
	fwApp := NewApp(WithoutDefaultMiddleware()).Mount(uihost.New(site))

	t.Run("root", func(t *testing.T) {
		dir := t.TempDir()
		if err := fwApp.ExportStatic(context.Background(), dir, "/"); err != nil {
			t.Fatal(err)
		}
		rules, err := os.ReadFile(filepath.Join(dir, "_redirects"))
		if err != nil {
			t.Fatal(err)
		}
		if want := "/old /about/ 308\n"; string(rules) != want {
			t.Errorf("_redirects = %q, want %q", rules, want)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "site")
		err := fwApp.ExportStatic(context.Background(), dir, "docs")
		want := `static: invalid base path "docs": use a clean absolute URL path such as /docs, or / for the root`
		if err == nil || err.Error() != want {
			t.Fatalf("ExportStatic error = %v, want %q", err, want)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("output directory must not be created: stat returned %v", err)
		}
	})
}

// TestStartExportsWhenAsked: with GOFASTR_EXPORT set, Start writes the
// export and returns instead of serving (`gofastr export` runs the app
// this way).
func TestStartExportsWhenAsked(t *testing.T) {
	site := coreapp.NewApp("export-env-test")
	site.Register("/", &exportHomeComp{}, nil)
	fwApp := NewApp(WithoutDefaultMiddleware()).Mount(uihost.New(site))
	dir := t.TempDir()
	t.Setenv("GOFASTR_EXPORT", dir)
	t.Setenv("GOFASTR_EXPORT_BASE", "/sub")

	done := make(chan error, 1)
	go func() { done <- fwApp.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(30 * time.Second):
		_ = fwApp.Shutdown(context.Background())
		t.Fatal("Start served instead of exporting")
	}
	page, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatalf("index.html missing: %v", err)
	}
	if !strings.Contains(string(page), `"/sub/__gofastr/`) {
		t.Error("the export ignored GOFASTR_EXPORT_BASE")
	}
}

// TestStartWritesExportReceipt: with GOFASTR_EXPORT_RUN set, Start writes
// a receipt naming that run beside the export, so `gofastr export` can
// tell a finished export from a main that exited 0 without exporting
// (and left an empty or stale directory behind).
func TestStartWritesExportReceipt(t *testing.T) {
	site := coreapp.NewApp("export-receipt-test")
	site.Register("/", &exportHomeComp{}, nil)
	fwApp := NewApp(WithoutDefaultMiddleware()).Mount(uihost.New(site))
	dir := t.TempDir()
	t.Setenv("GOFASTR_EXPORT", dir)
	t.Setenv("GOFASTR_EXPORT_BASE", "")
	t.Setenv("GOFASTR_EXPORT_RUN", "run-abc123")

	done := make(chan error, 1)
	go func() { done <- fwApp.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(30 * time.Second):
		_ = fwApp.Shutdown(context.Background())
		t.Fatal("Start served instead of exporting")
	}
	body, err := os.ReadFile(filepath.Join(dir, ExportReceiptFile))
	if err != nil {
		t.Fatalf("receipt missing: %v", err)
	}
	var got struct {
		Run   string `json:"run"`
		Pages int    `json:"pages"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("receipt %s: %v", body, err)
	}
	if got.Run != "run-abc123" || got.Pages < 1 {
		t.Errorf("receipt = %+v, want run-abc123 and at least one page", got)
	}
}
