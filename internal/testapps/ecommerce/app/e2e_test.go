//gofastr:generated generator=app kind=scaffold version=dev sum=3630d234ccbb86b1

package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	// The seeded admin's password lives in the generated .env, not in
	// committed source. Load it before the server child inherits the
	// environment: the app refuses to boot on a fresh database when
	// ADMIN_SEED_PASSWORD is missing, whether or not this test logs in.
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	if os.Getenv("ADMIN_SEED_PASSWORD") == "" {
		t.Setenv("ADMIN_SEED_PASSWORD", "e2e-seed-admin-pw")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build: %v", err)
	}
	srv := exec.Command(bin)
	srv.Dir = dir
	srv.Env = append(os.Environ(), "PORT="+e2eAnyPort, "GOFASTR_SEMANTIC_COVERAGE=1")
	srv.Env = append(srv.Env, "DATABASE_URL=file:"+filepath.Join(dir, "e2e.db"))
	e2eCaptureServerLog(t, srv, dir)
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := e2eWaitReady(t, srv)

	if code, body := e2eDo(t, e2eClient, "GET", base+"/", ""); code != http.StatusOK || !strings.Contains(body, "ShopFront") {
		t.Errorf("home page = %d, missing brand? %v", code, !strings.Contains(body, "ShopFront"))
	}

	// Public screens render for anonymous visitors.
	for _, p := range []string{"/", "/products", "/categories", "/orders", "/reviews", "/new-product", "/login"} {
		if code, body := e2eDo(t, e2eClient, "GET", base+p, ""); code != http.StatusOK {
			t.Errorf("public screen %s = %d, want 200", p, code)
		} else if len(body) < 120 {
			t.Errorf("public screen %s body suspiciously short (%d bytes)", p, len(body))
		}
	}
}

func e2eCaptureServerLog(t *testing.T, srv *exec.Cmd, dir string) {
	t.Helper()
	serverLog, err := os.CreateTemp(dir, "server-*.log")
	if err != nil {
		t.Fatal(err)
	}
	srv.Stdout, srv.Stderr = serverLog, serverLog
	t.Cleanup(func() {
		_ = serverLog.Close()
		data, err := os.ReadFile(serverLog.Name())
		if err != nil {
			t.Errorf("read server log: %v", err)
			return
		}
		if t.Failed() {
			t.Logf("server output:\n%s", data)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "component render panic:") {
				t.Errorf("server render failure: %s", line)
			}
		}
	})
}

// e2eClient bounds every probe this suite makes: a generated app that
// accepts the connection but never responds fails the attempt at the
// deadline instead of hanging the suite forever (the bootProbeClient
// shape). e2eWaitReady, the sitemap fetch in axe_test.go, and every
// e2eDo call site share it.
var e2eClient = &http.Client{Timeout: 10 * time.Second}

// e2eAnyPort has the server take a free port itself. A port picked here and
// handed over can go to another process in between.
const e2eAnyPort = "127.0.0.1:0"

// e2eListening is the base URL srv prints below its own PID once it listens,
// or "" before that.
func e2eListening(srv *exec.Cmd) string {
	data, _ := os.ReadFile(srv.Stdout.(*os.File).Name())
	_, own, _ := strings.Cut(string(data), "PID: "+strconv.Itoa(srv.Process.Pid)+"\n")
	_, rest, _ := strings.Cut(own, "Listening: ")
	base, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(base)
}

// e2eWaitReady waits until srv answers and returns its base URL.
func e2eWaitReady(t *testing.T, srv *exec.Cmd) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if base := e2eListening(srv); base != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if r, err := e2eClient.Do(req); err == nil {
				r.Body.Close()
				return base
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("server did not become ready")
	return ""
}

// e2eDo runs one request and returns the status code + body. A non-empty
// body is sent as JSON. Network errors fail the test.
func e2eDo(t *testing.T, client *http.Client, method, u, body string) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer r.Body.Close()
	bb, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(bb)
}
