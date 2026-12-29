package framework_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
)

const modRoot = "github.com/DonaldMurillo/gofastr"

func TestInProcessHandlerRefusesCredentials(t *testing.T) {
	application := framework.NewApp()
	called := false
	application.Router().Get("/check", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		called = true
		if !framework.IsInProcessRequest(request) {
			t.Error("missing in-process marker")
		}
		if user, _ := handler.GetUser(request.Context()); user != "trusted" {
			t.Errorf("context user = %v", user)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	for _, credential := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-API-Key", "X-Gofastr-Embed", "x-gofastr-embed", "cookie", "EmptyCookie", "URLUser", "TLS"} {
		t.Run(credential, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/check", nil).WithContext(handler.SetUser(context.Background(), "trusted"))
			switch credential {
			case "URLUser":
				request.URL.User = url.UserPassword("user", "password")
			case "TLS":
				request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
			case "EmptyCookie":
				request.Header["Cookie"] = nil
			default:
				request.Header[credential] = []string{"credential"}
			}
			called = false
			recorder := httptest.NewRecorder()
			application.InProcessHandler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusForbidden || called {
				t.Fatalf("credential accepted: status=%d dispatched=%v", recorder.Code, called)
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, "/check", nil)
	request = request.WithContext(handler.SetUser(request.Context(), "trusted"))
	recorder := httptest.NewRecorder()
	application.InProcessHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || !called {
		t.Fatalf("trusted call: %d, dispatched=%v", recorder.Code, called)
	}
	if framework.IsInProcessRequest(request) {
		t.Fatal("entry point mutated caller's request")
	}
}

func outOfContract(pkg string) bool {
	root := modRoot + "/framework"
	for _, prefix := range []string{root + "/experimental", root + "/testkit", root + "/factory", root + "/isolation"} {
		if pkg == prefix || strings.HasPrefix(pkg, prefix+"/") {
			return true
		}
	}
	return false
}

func assertNoBannedDep(t *testing.T, pattern, banned string, matchSubtree bool, skip func(string) bool, reason string) {
	t.Helper()
	out, err := exec.Command("go", "list", "-f", `{{.ImportPath}}: {{join .Deps " "}}`, pattern).CombinedOutput()
	if err != nil {
		t.Fatalf("go list %s: %v\n%s", pattern, err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		pkg, deps, ok := strings.Cut(line, ": ")
		if !ok || (skip != nil && skip(pkg)) {
			continue
		}
		for dep := range strings.FieldsSeq(deps) {
			if dep == banned || (matchSubtree && strings.HasPrefix(dep, banned+"/")) {
				t.Errorf("%s depends on %s — %s", pkg, dep, reason)
				break
			}
		}
	}
}

func TestFrameworkPkgsDontImportRoot(t *testing.T) {
	root := modRoot + "/framework"
	assertNoBannedDep(t, root+"/...", root, false, func(pkg string) bool { return pkg == root || outOfContract(pkg) },
		"move the shared code into a subpackage both sides can import")
}

func TestUIHostDoesNotLinkFrameworkUI(t *testing.T) {
	const banned = modRoot + "/framework/ui"
	out, err := exec.Command("go", "list", "-deps", modRoot+"/framework/uihost").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps framework/uihost: %v\n%s", err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) == banned {
			t.Errorf("framework/uihost depends on %s — components stay above it", banned)
		}
	}
}

func TestCoreUIDoesNotImportFramework(t *testing.T) {
	assertNoBannedDep(t, modRoot+"/core-ui/...", modRoot+"/framework", true, nil, "core-ui sits below framework")
}

//gofastr:test-reads /core/cache/
func TestStandaloneCacheDependencies(t *testing.T) {
	for _, layer := range []string{"/framework", "/battery", "/core-ui"} {
		assertNoBannedDep(t, modRoot+"/core/cache", modRoot+layer, true, nil, "keep application wiring in battery/cache")
	}
}

func TestContractsDoesNotLinkUIStack(t *testing.T) {
	assertNoBannedDep(t, modRoot+"/framework/contracts/...", modRoot+"/framework/ui", true, nil, "contracts sits at L3, below the UI stack")
}

func withCWD(t *testing.T, dir string) {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })
}

func TestNewApp_DotEnvStartup(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV", "")
	t.Run("malformed", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if err := os.WriteFile(".env", []byte("# comment\nmissing_equals\n"), 0o600); err != nil {
			t.Fatalf("write .env: %v", err)
		}
		defer func() {
			msg, ok := recover().(string)
			if !ok || !strings.Contains(msg, "parse .env:") || !strings.Contains(msg, "line 2:") {
				t.Fatalf("NewApp panic = %v, want dotenv parse error naming .env and line 2", msg)
			}
		}()
		framework.NewApp()
	})
	t.Run("missing", func(t *testing.T) {
		t.Chdir(t.TempDir())
		framework.NewApp()
	})
}

func writeDotEnv(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func unsetForTest(t *testing.T, key string) {
	t.Helper()
	os.Unsetenv(key)
	t.Cleanup(func() { os.Unsetenv(key) })
}

func TestNewApp_AutoLoadsDotEnv(t *testing.T) {
	dir := t.TempDir()
	withCWD(t, dir)
	const k = "GOFASTR_AUTOLOAD_TEST_K"
	unsetForTest(t, k)
	writeDotEnv(t, dir, ".env", k+"=hello\n")
	_ = framework.NewApp()
	if got := os.Getenv(k); got != "hello" {
		t.Fatalf("got %q, want hello", got)
	}
}

func TestNewApp_ExistingEnvWinsOverDotEnv(t *testing.T) {
	dir := t.TempDir()
	withCWD(t, dir)
	const k = "GOFASTR_AUTOLOAD_PRECEDENCE_K"
	t.Setenv(k, "from-env")
	writeDotEnv(t, dir, ".env", k+"=from-file\n")
	_ = framework.NewApp()
	if got := os.Getenv(k); got != "from-env" {
		t.Fatalf("existing env must win; got %q", got)
	}
}

func TestNewApp_GofastrDotEnvOffSkipsLoad(t *testing.T) {
	dir := t.TempDir()
	withCWD(t, dir)
	const k = "GOFASTR_AUTOLOAD_OFF_K"
	unsetForTest(t, k)
	t.Setenv("GOFASTR_DOTENV", "off")
	writeDotEnv(t, dir, ".env", k+"=should-not-load\n")
	_ = framework.NewApp()
	if got := os.Getenv(k); got != "" {
		t.Fatalf("GOFASTR_DOTENV=off must suppress auto-load; got %q", got)
	}
}

func TestNewApp_AppEnvSelectsOverlay(t *testing.T) {
	dir := t.TempDir()
	withCWD(t, dir)
	const k = "GOFASTR_AUTOLOAD_OVERLAY_K"
	unsetForTest(t, k)
	t.Setenv("APP_ENV", "production")
	writeDotEnv(t, dir, ".env", k+"=base\n")
	writeDotEnv(t, dir, ".env.production", k+"=prod\n")
	_ = framework.NewApp()
	if got := os.Getenv(k); got != "prod" {
		t.Fatalf(".env.production must override .env; got %q", got)
	}
}
