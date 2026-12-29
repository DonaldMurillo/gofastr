package localca

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Before any later Open could tighten them.
	checkModes(t, dir)
	fps := openRacing(t, filepath.Join(t.TempDir(), "racing"), 8)
	if len(fps) == 0 {
		t.Fatal("no racing opens")
	}
	if runtime.GOOS != "windows" {
		// A ca.pem loosened since is tightened on the next Open.
		if err := os.Chmod(filepath.Join(dir, KeyFile), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if again.Fingerprint() != first.Fingerprint() {
		t.Fatalf("reopen read another CA: %s, want %s", again.Fingerprint(), first.Fingerprint())
	}
	pub, _ := os.ReadFile(filepath.Join(dir, CertFile))
	if strings.Contains(string(pub), "PRIVATE KEY") || string(pub) != string(again.CertPEM()) {
		t.Errorf("%s is not the certificate alone:\n%s", CertFile, pub)
	}
	checkModes(t, dir)
}

func checkModes(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	for name, want := range map[string]os.FileMode{".": 0o700, KeyFile: 0o600, CertFile: 0o644} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", name, fi.Mode().Perm(), want)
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

// The CA's limits make a certificate its key signs for anything but a
// local TLS server fail verification, even when Issue is bypassed: mail,
// client and code-signing certificates included.
func TestStolenCAKeyCannotSignAnythingElse(t *testing.T) {
	ca, _ := openCA(t)
	for name, tc := range map[string]struct {
		forged *x509.Certificate
		usage  x509.ExtKeyUsage
	}{
		"mail":         {&x509.Certificate{EmailAddresses: []string{"ceo@bank.example.com"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection}}, x509.ExtKeyUsageEmailProtection},
		"client":       {&x509.Certificate{URIs: []*url.URL{{Scheme: "https", Host: "bank.example.com"}}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, x509.ExtKeyUsageClientAuth},
		"code signing": {&x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}, x509.ExtKeyUsageCodeSigning},
		// Server certificates, which the CA's EKU allows, still fail on the
		// email and URI constraints alone.
		"server with an email": {&x509.Certificate{DNSNames: []string{"shop.local"}, EmailAddresses: []string{"ceo@bank.example.com"}}, x509.ExtKeyUsageServerAuth},
		"server with a URI":    {&x509.Certificate{DNSNames: []string{"shop.local"}, URIs: []*url.URL{{Scheme: "https", Host: "bank.example.com"}}}, x509.ExtKeyUsageServerAuth},
	} {
		if _, err := forge(t, ca, tc.forged).Verify(x509.VerifyOptions{Roots: pool(ca), KeyUsages: []x509.ExtKeyUsage{tc.usage}}); err == nil {
			t.Errorf("a forged %s certificate verified", name)
		}
	}
	if len(ca.cert.PermittedEmailAddresses) == 0 || len(ca.cert.PermittedURIDomains) == 0 {
		t.Errorf("the CA permits any email address or URI: %v %v", ca.cert.PermittedEmailAddresses, ca.cert.PermittedURIDomains)
	}
}

// The name constraints extension is critical, so a client that does not
// understand it refuses the CA instead of ignoring the limits.
func TestNameConstraintsAreCritical(t *testing.T) {
	ca, _ := openCA(t)
	oid := asn1.ObjectIdentifier{2, 5, 29, 30}
	for _, ext := range ca.cert.Extensions {
		if ext.Id.Equal(oid) {
			if !ext.Critical {
				t.Error("the name constraints extension is not critical")
			}
			return
		}
	}
	t.Error("the CA has no name constraints extension")
}

// A ca.pem that holds a CA without those limits is refused, not used.
func TestOpenRefusesAnUnlimitedCA(t *testing.T) {
	cidr := func(s string) *net.IPNet { _, n, _ := net.ParseCIDR(s); return n }
	for name, widen := range map[string]func(*x509.Certificate){
		"as minted": nil,
		"no constraints": func(c *x509.Certificate) {
			*c = x509.Certificate{SerialNumber: c.SerialNumber, NotBefore: c.NotBefore, NotAfter: c.NotAfter, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		},
		"not critical":          func(c *x509.Certificate) { c.PermittedDNSDomainsCritical = false },
		"no name constraint":    func(c *x509.Certificate) { c.PermittedDNSDomains = nil },
		"no address constraint": func(c *x509.Certificate) { c.PermittedIPRanges = nil },
		"a public domain": func(c *x509.Certificate) {
			c.PermittedDNSDomains = slices.Concat(c.PermittedDNSDomains, []string{"com"})
		},
		"every IPv4 address": func(c *x509.Certificate) {
			c.PermittedIPRanges = append(slices.Clone(c.PermittedIPRanges), cidr("0.0.0.0/0"))
		},
		"a wider IPv6 range": func(c *x509.Certificate) {
			c.PermittedIPRanges = append(slices.Clone(c.PermittedIPRanges), cidr("fc00::/6"))
		},
		"a public subnet": func(c *x509.Certificate) {
			c.PermittedIPRanges = append(slices.Clone(c.PermittedIPRanges), cidr("8.8.8.0/24"))
		},
		"real email": func(c *x509.Certificate) { c.PermittedEmailAddresses = []string{"example.com"} },
		"real URIs":  func(c *x509.Certificate) { c.PermittedURIDomains = []string{"example.com"} },
		"client auth too": func(c *x509.Certificate) {
			c.ExtKeyUsage = append(slices.Clone(c.ExtKeyUsage), x509.ExtKeyUsageClientAuth)
		},
		"an unknown use too": func(c *x509.Certificate) {
			c.UnknownExtKeyUsage = []asn1.ObjectIdentifier{{1, 3, 6, 1, 4, 1, 99999, 1}}
		},
		"no extended use": func(c *x509.Certificate) { c.ExtKeyUsage = nil },
	} {
		dir := filepath.Join(t.TempDir(), "ca")
		tmpl := caTemplate(time.Now())
		if widen != nil {
			widen(tmpl)
		}
		writeCA(t, dir, tmpl)
		_, err := Open(dir)
		if widen == nil {
			if err != nil {
				t.Errorf("%s: Open = %v", name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "not limited") {
			t.Errorf("%s: Open = %v, want refused as not limited", name, err)
		}
	}
}

// writeCA self-signs tmpl and stores it with its key as dir's ca.pem.
func writeCA(t *testing.T, dir string, tmpl *x509.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeyFile), append(pemBlock("CERTIFICATE", der), pemBlock("PRIVATE KEY", keyDER)...), 0o600); err != nil {
		t.Fatal(err)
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
	if tmpl.ExtKeyUsage == nil {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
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
	var scanErr error
	s, err := newServer(ca, []string{"shop.local"}, nil, func() time.Time { return now }, func() ([]string, error) { return addrs, scanErr })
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
	addrs, scanErr = nil, errors.New("interfaces unreadable")
	now = now.Add(time.Minute)
	if c, _ := s.GetCertificate(nil); c != moved {
		t.Error("a failed look at the interfaces dropped the machine's addresses")
	}
	addrs, scanErr = []string{"192.168.1.21"}, nil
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
	for h, want := range map[string]string{"box.example.com": "box.local", "NAS.home.arpa.": "nas.local", "shop.local": "shop.local", "under_score": "", "": ""} {
		if got := localName(h); got != want {
			t.Errorf("localName(%q) = %q, want %q", h, got, want)
		}
	}
}

// A CA past its end issues nothing, rather than a certificate that ended
// before it began.
func TestExpiredCAIssuesNothing(t *testing.T) {
	ca, _ := openCA(t)
	if _, err := ca.Issue([]string{"shop.local"}, ca.cert.NotAfter.Add(-time.Hour)); err != nil {
		t.Errorf("an hour before the CA ends: %v", err)
	}
	if _, err := ca.Issue([]string{"shop.local"}, ca.cert.NotAfter); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("at the CA's end: %v", err)
	}
}

// A CA minted when the lists were shorter refuses a configured host its
// own constraints leave out, which a device would refuse too, and leaves
// out a machine address it cannot cover instead of failing.
func TestCAKeepsTheListsItWasMintedWith(t *testing.T) {
	domains, ranges := PermittedDomains, PermittedRanges
	t.Cleanup(func() { PermittedDomains, PermittedRanges = domains, ranges })
	PermittedDomains, PermittedRanges = []string{"local", "localhost"}, PermittedRanges[:1]
	ca, _ := openCA(t)
	PermittedDomains, PermittedRanges = domains, ranges
	if _, err := ca.Issue([]string{"shop.local", "127.0.0.1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"nas.home.arpa", "192.168.1.20"} {
		if _, err := ca.Issue([]string{"shop.local", h}, time.Now()); err == nil {
			t.Errorf("issued for %s, outside the CA's own constraints", h)
		}
		if _, err := NewServer(ca, []string{h}, nil); err == nil {
			t.Errorf("NewServer took %s", h)
		}
	}
	var log strings.Builder
	s, err := newServer(ca, []string{"shop.local"}, slog.New(slog.NewTextHandler(&log, nil)), time.Now, func() ([]string, error) { return []string{"127.0.0.1", "192.168.1.20"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Hosts(), ","); got != "shop.local,127.0.0.1" {
		t.Errorf("hosts %s", got)
	}
	if !strings.Contains(log.String(), "leaves out") || !strings.Contains(log.String(), "192.168.1.20") {
		t.Errorf("nothing said why 192.168.1.20 is left out: %q", log.String())
	}
	// A failed scan changes nothing: the warning is not repeated after it.
	s.scan = func() ([]string, error) { return []string{"127.0.0.1"}, errors.New("no interfaces") }
	_, _ = s.want()
	s.scan = func() ([]string, error) { return []string{"127.0.0.1", "192.168.1.20"}, nil }
	_, _ = s.want()
	if n := strings.Count(log.String(), "leaves out"); n != 1 {
		t.Errorf("warned %d times about one unchanged address, across a failed scan:\n%s", n, log.String())
	}
}

func freshCAHalves(t *testing.T) (cert, key string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ca")
	writeCA(t, dir, caTemplate(time.Now()))
	b, err := os.ReadFile(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	first, rest := pem.Decode(b)
	if first == nil || first.Type != "CERTIFICATE" {
		t.Fatalf("%s does not start with a certificate", KeyFile)
	}
	return string(pem.EncodeToMemory(first)), string(rest)
}

func TestOpenAndIssueNameWhatIsMissingOrDamaged(t *testing.T) {
	if _, err := Open(""); err == nil || err.Error() != "localca: no directory" {
		t.Errorf("Open with no directory: %v", err)
	}
	certA, keyA := freshCAHalves(t)
	_, keyB := freshCAHalves(t)
	for name, tc := range map[string]struct{ file, want string }{
		"a certificate that does not parse": {string(pemBlock("CERTIFICATE", []byte("junk"))) + keyA, "x509: malformed certificate"},
		"a key that does not parse":         {certA + string(pemBlock("PRIVATE KEY", []byte("junk"))), "asn1: "},
		"another CA's key":                  {certA + keyB, "the key does not match the CA certificate"},
		"only a certificate":                {certA, "no certificate and private key"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, KeyFile), []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "is damaged ("+tc.want) || !strings.Contains(err.Error(), "to mint a new CA") {
			t.Errorf("%s: Open = %v, want damaged with %q", name, err, tc.want)
		}
		if _, err := os.Stat(filepath.Join(dir, CertFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: Open published a certificate for a damaged CA: %v", name, err)
		}
	}
	ca, _ := openCA(t)
	if cert, err := ca.Issue(nil, time.Now()); err == nil || err.Error() != "localca: no hosts to issue for" || cert != nil {
		t.Errorf("Issue for no hosts = %v, %v", cert, err)
	}
	if got := Dedupe([]string{"Dev.LOCAL.", "", "dev.local", "::ffff:10.0.0.7", "10.0.0.7", "."}); !slices.Equal(got, []string{"dev.local", "10.0.0.7"}) {
		t.Errorf("Dedupe = %q", got)
	}
}
