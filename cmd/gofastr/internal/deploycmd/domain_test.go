package deploycmd

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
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
	case "203.0.113.7", "shop.example.com", "www.example.com":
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

func TestDeployDomainUsesSocketAndReleaseSettings(t *testing.T) {
	s := newServer(t)
	s.socketApp = true
	args := []string{"deploy@203.0.113.7", "--name", "shop", "--domain", "Shop.Example.com", "--domain", "www.example.com", "--email", "ops+shop@example.com", "--staging", "--wait", "4"}
	stub := "#!/bin/bash\necho \"$*\" >> " + s.dir + "/curl.log\necho 200\n"
	if err := os.WriteFile(s.stubs+"/curl", []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	if err := Run(io.Discard, args, t0, s); err != nil {
		t.Fatal(err)
	}
	check := func(file string, wants ...string) {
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
	check("/etc/systemd/system/shop.socket", "ListenStream=443")
	check("/etc/systemd/system/shop.service", "EnvironmentFile="+s.dir+"/opt/shop/current/tls.env")
	check("/opt/shop/current/tls.env", "GOFASTR_TLS_DOMAINS=shop.example.com,www.example.com\n", "GOFASTR_TLS_CACHE_DIR="+s.dir+"/var/lib/shop/certs\n", "GOFASTR_TLS_EMAIL=ops+shop@example.com\n", "GOFASTR_TLS_STAGING=1\n")
	check("/curl.log", "--resolve shop.example.com:443:127.0.0.1", "--resolve www.example.com:443:127.0.0.1", "https://shop.example.com:443/healthz", "--insecure")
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
	check("/curl.log", "--resolve www.example.com:443:127.0.0.1")
	check("/opt/shop/current/tls.env", "GOFASTR_TLS_CACHE_DIR="+s.dir+"/var/lib/shop/certs\n")
}

func TestDeployDomainNeedsFrameworkSupport(t *testing.T) {
	s := newServer(t)
	err := Run(io.Discard, []string{"deploy@203.0.113.7", "--name", "shop", "--domain", "shop.example.com"}, t0, s)
	if err == nil || !strings.Contains(err.Error(), "rebuild") || s.current() != "" {
		t.Fatalf("legacy binary: %v, release %q", err, s.current())
	}
}

func TestDeployDomainAliasAndDefaults(t *testing.T) {
	fakeSSH(t, "echo hostname 203.0.113.7\n")
	var o options
	if err := o.parse("deploy", []string{"prod", "--name", "shop", "--domain", "shop.example.com", "--domain", "SHOP.example.com"}); err != nil {
		t.Fatal(err)
	}
	if o.port != 443 || o.wait != 120 || len(o.domains) != 1 || o.staging {
		t.Fatalf("unexpected defaults: %+v", o)
	}
	if err := o.checkDNS(t.Context(), &server{t: t}); err != nil {
		t.Fatal(err)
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
}
