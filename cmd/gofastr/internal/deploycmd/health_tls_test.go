package deploycmd

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// An app that serves HTTPS on its port (framework.WithTLS, LocalCA
// included) passes the health check through curl, and over HTTPS too a
// path that answers 503 or a redirect does not.
func TestHealthCheckOfAnHTTPSApp(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl here")
	}
	s := newServer(t)
	s.tlsApp = true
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
