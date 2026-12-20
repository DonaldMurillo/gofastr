package deploycmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (s *server) sshHostname(ctx context.Context, o *options) (string, error) {
	if _, host, ok := strings.Cut(o.target, "@"); ok {
		if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
			return addr.String(), nil
		}
	}
	return execRunner{}.sshHostname(ctx, o)
}

func (s *server) lookup(_ context.Context, name string) ([]netip.Addr, error) {
	good := netip.MustParseAddr("203.0.113.7")
	switch name {
	case "203.0.113.7", "shop.example.com", "www.example.com", "xn--bcher-kva.example":
		return []netip.Addr{good}, nil
	case "mixed.example.com":
		return []netip.Addr{good, netip.MustParseAddr("2001:db8::2")}, nil
	default:
		return nil, errors.New("no address")
	}
}

func TestDeployChecksEveryDomainBeforeUpload(t *testing.T) {
	for _, bad := range []string{"mixed.example.com", "unknown.example.com"} {
		s := &server{t: t}
		err := Run(io.Discard, []string{"deploy@203.0.113.7", "--name", "shop", "--domain", "shop.example.com", "--domain", bad}, t0, s)
		if err == nil || !strings.Contains(err.Error(), bad) || len(s.calls)+len(s.built) != 0 {
			t.Fatalf("%s: err %v, ssh %v, builds %v", bad, err, s.calls, s.built)
		}
	}
}

func (s *server) checkFile(t *testing.T, file string, wants ...string) {
	t.Helper()
	data, err := os.ReadFile(s.dir + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wants {
		if !strings.Contains(string(data), want) {
			t.Errorf("%s missing %q: %s", file, want, data)
		}
	}
}

func (s *server) readTLSEnv(t *testing.T) string {
	t.Helper()
	if !s.serving() {
		t.Fatal("app did not start serving")
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(s.port) + "/tls-env")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDeployDomainUsesSocketAndReleaseSettings(t *testing.T) {
	s := newServer(t)
	s.socketApp = true
	envFile := filepath.Join(t.TempDir(), "prod.env")
	if err := os.WriteFile(envFile, []byte("SECRET=from-env\nGOFASTR_TLS_DOMAINS=wrong.example.com\nGOFASTR_TLS_STAGING=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"deploy@203.0.113.7", "--name", "shop", "--env-file", envFile, "--domain", "Shop.Example.com", "--domain", "www.example.com", "--email", "ops+shop@example.com", "--staging", "--wait", "4"}
	stub := "#!/bin/bash\necho \"$*\" >> " + s.dir + "/curl.log\necho 200\n"
	if err := os.WriteFile(s.stubs+"/curl", []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	if err := Run(io.Discard, args, t0, s); err != nil {
		t.Fatal(err)
	}
	wantTLSEnv := "shop.example.com,www.example.com|ops+shop@example.com|" + s.dir + "/var/lib/shop/certs|1"
	s.checkFile(t, "/etc/systemd/system/shop.socket", "ListenStream=443")
	s.checkFile(t, "/etc/systemd/system/shop.service", "EnvironmentFile="+s.dir+"/opt/shop/current/tls.env")
	s.checkFile(t, "/opt/shop/current/tls.env", "GOFASTR_TLS_DOMAINS=shop.example.com,www.example.com\n", "GOFASTR_TLS_CACHE_DIR="+s.dir+"/var/lib/shop/certs\n", "GOFASTR_TLS_EMAIL=ops+shop@example.com\n", "GOFASTR_TLS_STAGING=1\n")
	s.checkFile(t, "/curl.log", "--resolve shop.example.com:443:127.0.0.1", "--resolve www.example.com:443:127.0.0.1", "https://shop.example.com:443/healthz", "--insecure")
	if got := s.readTLSEnv(t); got != wantTLSEnv {
		t.Fatalf("process TLS env = %q, want %q", got, wantTLSEnv)
	}
	s.checkDomainStatusAndRollback(t, wantTLSEnv)
}

func (s *server) checkDomainStatusAndRollback(t *testing.T, wantTLSEnv string) {
	t.Helper()
	if err := os.Remove(s.dir + "/curl.log"); err != nil {
		t.Fatal(err)
	}
	var statusOut bytes.Buffer
	if err := Run(&statusOut, []string{"status", "deploy@203.0.113.7", "--name", "shop"}, t0, s); err != nil {
		t.Fatalf("status: %v\n%s", err, statusOut.String())
	}
	if !strings.Contains(statusOut.String(), "health: ok") {
		t.Fatalf("status output missing health: ok:\n%s", statusOut.String())
	}
	s.checkFile(t, "/curl.log", "--resolve shop.example.com:443:127.0.0.1", "--resolve www.example.com:443:127.0.0.1")
	first := s.current()
	if _, err := s.run(t0.Add(time.Minute), "prod", "--name", "shop"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.dir + "/curl.log"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.run(t0, "rollback", "prod", "--name", "shop"); err != nil || s.current() != first {
		t.Fatalf("rollback: %v, current %q", err, s.current())
	}
	s.checkFile(t, "/curl.log", "--resolve www.example.com:443:127.0.0.1")
	s.checkFile(t, "/opt/shop/current/tls.env", "GOFASTR_TLS_CACHE_DIR="+s.dir+"/var/lib/shop/certs\n")
	if got := s.readTLSEnv(t); got != wantTLSEnv {
		t.Fatalf("process TLS env after rollback = %q, want %q", got, wantTLSEnv)
	}
}

func TestDeployDomainNeedsFrameworkSupport(t *testing.T) {
	for _, tc := range []struct {
		name       string
		socketApp  bool
		noTLSEnv   bool
		tlsEnvOnly bool
	}{
		{"neither marker", false, false, false},
		{"socket marker without TLS env", true, true, false},
		{"TLS env without socket marker", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			s.socketApp = tc.socketApp
			s.noTLSEnv = tc.noTLSEnv
			s.tlsEnvOnly = tc.tlsEnvOnly
			err := Run(io.Discard, []string{"deploy@203.0.113.7", "--name", "shop", "--domain", "shop.example.com"}, t0, s)
			if err == nil || !strings.Contains(err.Error(), "rebuild") || s.current() != "" {
				t.Fatalf("%s: %v, release %q", tc.name, err, s.current())
			}
		})
	}
}

func TestDeployDomainAliasAndDefaults(t *testing.T) {
	fakeSSH(t, "echo hostname 203.0.113.7\n")
	var o options
	if err := o.parse("deploy", []string{"prod", "--name", "shop", "--domain", "shop.example.com", "--domain", "SHOP.example.com", "--domain", "xn--bcher-kva.example"}); err != nil {
		t.Fatal(err)
	}
	if o.port != 443 || o.wait != 120 || len(o.domains) != 2 || o.staging {
		t.Fatalf("unexpected defaults: %+v", o)
	}
	if err := o.checkDNS(t.Context(), &server{t: t}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"ab--shop.example.com", "xn--invalid-.example.com", "xn--a.example.com"} {
		var invalid options
		err := invalid.parse("deploy", []string{"prod", "--name", "shop", "--domain", bad})
		if !errors.Is(err, errUsage) {
			t.Errorf("domain %q: err = %v, want errUsage", bad, err)
		}
	}
}

func TestExecRunnerSSHHostnameHonorsOverrideForIPLiteral(t *testing.T) {
	fakeSSH(t, "printf 'hostname 203.0.113.8\\r\\n'\n")
	host, err := (execRunner{}).sshHostname(t.Context(), &options{target: "deploy@203.0.113.7"})
	if err != nil {
		t.Fatal(err)
	}
	if host != "203.0.113.8" {
		t.Fatalf("sshHostname = %q, want %q", host, "203.0.113.8")
	}
	fakeSSH(t, "echo 'bad ssh config option' >&2; exit 255\n")
	if _, err := (execRunner{}).sshHostname(t.Context(), &options{target: "deploy@203.0.113.7"}); err == nil || !strings.Contains(err.Error(), "bad ssh config option") {
		t.Fatalf("ssh -G failure = %v, want stderr message", err)
	}
}

func TestDeployDomainFailureRecoversLegacySocketRelease(t *testing.T) {
	s := newServer(t)
	s.socketApp = true
	p := plan{root: s.dir, name: "shop", socket: true, port: s.port}
	app := filepath.Join(s.dir, "opt/shop")
	release := filepath.Join(app, "releases", rel0)
	keptUnits := filepath.Join(release, "units")
	activeUnits := filepath.Join(s.dir, "etc/systemd/system")
	for _, dir := range []string{keptUnits, activeUnits} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{keptUnits, activeUnits} {
		if err := os.WriteFile(filepath.Join(dir, "shop.service"), []byte(p.unit()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "shop.socket"), []byte(p.socketUnit()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.build(context.Background(), ".", "amd64", filepath.Join(release, "shop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("releases/"+rel0, filepath.Join(app, "current")); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code, err := s.ssh(context.Background(), nil, asRoot, strings.NewReader("systemctl enable --now shop.socket && systemctl restart shop\n")); err != nil || code != 0 || !s.serving() {
		t.Fatalf("start legacy socket release: %v (exit %d)\n%s", err, code, out+stderr)
	}
	s.broken = true
	var out bytes.Buffer
	err := Run(&out, []string{"deploy@203.0.113.7", "--name", "shop", "--domain", "shop.example.com", "--staging", "--wait", "3"}, t0, s)
	if err == nil || !strings.Contains(err.Error(), "back on release "+rel0) || s.current() != rel0 || !s.serving() {
		t.Fatalf("expected rollback to legacy socket release %s: err=%v, current=%q, serving=%v\n%s", rel0, err, s.current(), s.serving(), out.String())
	}
}
