package deploycmd

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An app that serves HTTPS on its port (framework.WithTLS, LocalCA
// included) passes the health check through curl, and over HTTPS too a
// path that answers 503 or a redirect does not. The server's proxy
// variables point at a dead port and its ~/.curlrc follows redirects, so
// the check passes only if curl ignores both.
func TestHealthCheckOfAnHTTPSApp(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl here")
	}
	s := newServer(t)
	s.tlsApp = true
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte("location\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dead := "http://127.0.0.1:9"
	s.env = []string{"HOME=" + home, "https_proxy=" + dead, "HTTPS_PROXY=" + dead, "all_proxy=" + dead, "ALL_PROXY=" + dead, "no_proxy=", "NO_PROXY="}
	if out, err := s.run(t0, "deploy@example.com", "--name", "shop"); err != nil || s.current() == "" {
		t.Fatalf("an HTTPS app failed its health check: %v\n%s", err, out)
	}
	first := s.current()
	for i, path := range []string{"/sick", "/redirect"} {
		out, err := s.run(t0.Add(time.Duration(i+1)*time.Minute), "deploy@example.com", "--name", "shop", "--health", path)
		if err == nil || !strings.Contains(out+err.Error(), "health check") || s.current() != first {
			t.Errorf("%s over HTTPS passed: %v\n%s", path, err, out)
		}
	}
}

// On a server without curl an HTTPS app cannot be checked: the release
// fails, and the output says once what to install.
func TestHealthCheckOfAnHTTPSAppWithoutCurl(t *testing.T) {
	s := newServer(t)
	s.tlsApp = true
	s.path = pathWithout(t, "curl")
	out, err := s.run(t0, "deploy@example.com", "--name", "shop", "--wait", "5")
	if err == nil {
		t.Fatalf("an HTTPS app passed its health check without curl: %v\n%s", err, out)
	}
	if said := out + err.Error(); strings.Count(said, "install curl") != 1 {
		t.Errorf("want one line that says to install curl:\n%s", said)
	}
}

// pathWithout is this machine's PATH with every directory that holds name
// swapped for one that links all its other commands.
func pathWithout(t *testing.T, name string) string {
	t.Helper()
	var dirs []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(d, name)); err != nil {
			dirs = append(dirs, d)
			continue
		}
		dirs = append(dirs, linkAllBut(t, d, name))
	}
	return strings.Join(dirs, string(filepath.ListSeparator))
}

func linkAllBut(t *testing.T, dir, name string) string {
	t.Helper()
	shadow := t.TempDir()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != name {
			_ = os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(shadow, e.Name()))
		}
	}
	return shadow
}

func TestDeployDomainHealthUsesSNI(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	s := newServer(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "shop.example.com" || r.URL.Path != "/ready" {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode, path, domains string
		ok                  bool
	}{
		{"staging", "/ready", "shop.example.com", true},
		{"staging", "/sick", "shop.example.com", false},
		{"staging", "/ready", "shop.example.com bad.example.com", false},
		{"production", "/ready", "shop.example.com", false},
	} {
		script := plan{name: "shop", root: s.dir}.preamble() + "probe " + port + " " + tc.path + " " + tc.mode + " " + shellQuote(tc.domains) + "\n"
		out, stderr, code, err := s.ssh(t.Context(), nil, asRoot, strings.NewReader(script))
		if err != nil || stderr != "" || (code == 0) != tc.ok {
			t.Errorf("%+v: %v, exit %d, %s%s", tc, err, code, out, stderr)
		}
	}
}
