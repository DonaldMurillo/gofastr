package localca

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func openCA(t *testing.T) (*CA, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ca")
	ca, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ca, dir
}

func pool(ca *CA) *x509.CertPool {
	p := x509.NewCertPool()
	p.AppendCertsFromPEM(ca.CertPEM())
	return p
}

// Open mints the CA once, keeps the key owner-only beside a public copy
// of the certificate, and every later Open (racing or not) reads the
// same CA.
func TestOpenMintsOnceAndKeepsTheKeyPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	fps := openRacing(t, dir, 8)
	again, err := Open(dir)
	if err != nil || again.Fingerprint() != fps[0] {
		t.Fatalf("reopen: %v, %s", err, again.Fingerprint())
	}
	pub, _ := os.ReadFile(filepath.Join(dir, CertFile))
	if strings.Contains(string(pub), "PRIVATE KEY") || string(pub) != string(again.CertPEM()) {
		t.Errorf("%s is not the certificate alone:\n%s", CertFile, pub)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for name, want := range map[string]os.FileMode{".": 0o700, KeyFile: 0o600, CertFile: 0o644} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v mode %v, want %v", name, err, fi.Mode().Perm(), want)
		}
	}
}

// openRacing opens a new dir from n goroutines at once and fails unless
// they all read one CA; it returns the fingerprints.
func openRacing(t *testing.T, dir string, n int) []string {
	t.Helper()
	var wg sync.WaitGroup
	fps := make([]string, n)
	errs := make([]error, n)
	for i := range fps {
		wg.Go(func() {
			ca, err := Open(dir)
			errs[i] = err
			if err == nil {
				fps[i] = ca.Fingerprint()
			}
		})
	}
	wg.Wait()
	for i := range fps {
		if errs[i] != nil || fps[i] != fps[0] {
			t.Fatalf("open %d: %v, fingerprint %s, want %s", i, errs[i], fps[i], fps[0])
		}
	}
	return fps
}

// A damaged or symlinked key file is refused, never replaced: a new CA
// would make every device that trusts the old one refuse the app.
func TestOpenRefusesADamagedOrLinkedKeyFile(t *testing.T) {
	_, dir := openCA(t)
	path := filepath.Join(dir, KeyFile)
	if err := os.WriteFile(path, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("damaged key file: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "not a key" {
		t.Error("Open replaced a damaged key file")
	}
	if runtime.GOOS == "windows" {
		return
	}
	_, other := openCA(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, KeyFile), path); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("Open followed a symlinked key file")
	}
}

// An issued certificate verifies for every name and address it was
// issued for, through the CA alone.
func TestIssuedCertificateVerifies(t *testing.T) {
	ca, _ := openCA(t)
	hosts := []string{"shop.local", "nas.home.arpa", "localhost", "192.168.1.20", "fd00::5"}
	cert, err := ca.Issue(hosts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		if _, err := cert.Leaf.Verify(x509.VerifyOptions{DNSName: h, Roots: pool(ca)}); err != nil {
			t.Errorf("%s: %v", h, err)
		}
	}
	if _, err := cert.Leaf.Verify(x509.VerifyOptions{DNSName: "other.local", Roots: pool(ca)}); err == nil {
		t.Error("certificate verified for a name it was not issued for")
	}
	if got := cert.Leaf.NotAfter.Sub(cert.Leaf.NotBefore); got > leafLifetime+backdate {
		t.Errorf("lifetime %s", got)
	}
}

// The CA refuses to vouch for public names and addresses.
func TestCANeverVouchesForAPublicName(t *testing.T) {
	ca, _ := openCA(t)
	for _, h := range []string{"example.com", "local.example.com", "8.8.8.8", "2001:db8::1", "shop..local", "*.shop.local", "fe80::1%eth0"} {
		if err := CheckHost(h); err == nil {
			t.Errorf("CheckHost(%q) passed", h)
		}
		if _, err := ca.Issue([]string{"shop.local", h}, time.Now()); err == nil {
			t.Errorf("Issue(%q) passed", h)
		}
	}
	for _, h := range []string{"shop.local", "SHOP.LAN.", "localhost", "x.internal", "box.home", "10.1.2.3", "100.100.1.1", "::1"} {
		if err := CheckHost(h); err != nil {
			t.Errorf("CheckHost(%q): %v", h, err)
		}
	}
}

// The CA's name constraints make a certificate its key signs for a public
// name or address fail verification, even when Issue is bypassed.
func TestStolenCAKeyCannotImpersonateAPublicSite(t *testing.T) {
	ca, _ := openCA(t)
	for _, forged := range []*x509.Certificate{
		{DNSNames: []string{"bank.example.com"}},
		{IPAddresses: []net.IP{net.ParseIP("8.8.8.8")}},
	} {
		name := "bank.example.com"
		if len(forged.IPAddresses) > 0 {
			name = "8.8.8.8"
		}
		var cerr x509.CertificateInvalidError
		if _, err := forge(t, ca, forged).Verify(x509.VerifyOptions{DNSName: name, Roots: pool(ca)}); !errors.As(err, &cerr) || cerr.Reason != x509.CANotAuthorizedForThisName {
			t.Errorf("forged %s: %v, want CANotAuthorizedForThisName", name, err)
		}
	}
}

// forge signs tmpl with the CA's key directly, skipping Issue's checks.
func forge(t *testing.T, ca *CA, tmpl *x509.Certificate) *x509.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl.SerialNumber = serial()
	tmpl.Subject = pkix.Name{CommonName: "forged"}
	tmpl.NotBefore, tmpl.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// A real HTTPS client that trusts only the CA reaches the app by its
// .local name.
func TestHTTPSClientTrustingTheCA(t *testing.T) {
	ca, _ := openCA(t)
	s, err := NewServer(ca, []string{"shop.local"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	srv.Listener = tls.NewListener(srv.Listener, &tls.Config{GetCertificate: s.GetCertificate, MinVersion: tls.VersionTLS12})
	srv.Start()
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool(ca)},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	for _, url := range []string{"https://shop.local/", "https://localhost/", "https://127.0.0.1/"} {
		resp, err := client.Get(url)
		if err != nil {
			t.Errorf("%s: %v", url, err)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "ok" {
			t.Errorf("%s: %q", url, b)
		}
	}
	if _, err := client.Get("https://other.local/"); err == nil {
		t.Error("a name the certificate does not cover was trusted")
	}
}

// The server reissues when the machine's addresses change (looking at
// most once a minute) and when two thirds of a certificate's life has
// passed, and keeps the same certificate otherwise.
func TestServerRenews(t *testing.T) {
	ca, _ := openCA(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	addrs := []string{"192.168.1.20"}
	s, err := newServer(ca, []string{"shop.local"}, nil, func() time.Time { return now }, func() []string { return addrs })
	if err != nil {
		t.Fatal(err)
	}
	first, _ := s.GetCertificate(nil)
	if got := s.Hosts(); strings.Join(got, ",") != "shop.local,192.168.1.20" {
		t.Fatalf("hosts %v", got)
	}
	addrs = []string{"192.168.1.21"}
	now = now.Add(30 * time.Second)
	if c, _ := s.GetCertificate(nil); c != first {
		t.Error("reissued before a minute passed")
	}
	now = now.Add(time.Minute)
	moved, _ := s.GetCertificate(nil)
	if moved == first || moved.Leaf.IPAddresses[0].String() != "192.168.1.21" {
		t.Errorf("did not follow the new address: %v", moved.Leaf.IPAddresses)
	}
	now = now.Add(leafLifetime / 2)
	if c, _ := s.GetCertificate(nil); c != moved {
		t.Error("reissued at half its life")
	}
	now = now.Add(leafLifetime / 4)
	if c, _ := s.GetCertificate(nil); c == moved || !c.Leaf.NotBefore.Before(now) || !c.Leaf.NotAfter.After(now.Add(leafLifetime/2)) {
		t.Error("did not renew past two thirds of its life")
	}
}

// NewServer refuses a configured host the CA may not vouch for.
func TestNewServerRefusesAPublicHost(t *testing.T) {
	ca, _ := openCA(t)
	if _, err := NewServer(ca, []string{"shop.example.com"}, nil); err == nil {
		t.Error("NewServer accepted a public name")
	}
}

func TestDefaultHostsArePermitted(t *testing.T) {
	hosts := DefaultHosts()
	for _, h := range []string{"localhost", "127.0.0.1", "::1"} {
		if !strings.Contains(","+strings.Join(hosts, ",")+",", ","+h+",") {
			t.Errorf("DefaultHosts %v lacks %s", hosts, h)
		}
	}
	for _, h := range hosts {
		if err := CheckHost(h); err != nil {
			t.Errorf("DefaultHosts gave %s: %v", h, err)
		}
	}
	if got := localName("My-Mac"); got != "my-mac.local" {
		t.Errorf("localName(My-Mac) = %q", got)
	}
	for _, h := range []string{"box.example.com", "under_score", ""} {
		if got := localName(h); got != "" {
			t.Errorf("localName(%q) = %q", h, got)
		}
	}
}
