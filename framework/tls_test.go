package framework

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
)

// testCert writes a self-signed loopback certificate with the given
// serial to certFile and keyFile and returns it for a client's pool.
func testCert(t *testing.T, serial int64, certFile, keyFile string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// serveOn starts app on a loopback port and returns the bound address
// and the banner it printed.
func serveOn(t *testing.T, app *App) (string, *bytes.Buffer) {
	t.Helper()
	var banner bytes.Buffer
	app.startupOutput = &banner
	app.Config.DisableSignalHandling = true
	ready := make(chan string, 1)
	app.OnReady(func(addr string) { ready <- addr })
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		<-done
	})
	select {
	case addr := <-ready:
		return addr, &banner
	case err := <-done:
		t.Fatalf("Start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	return "", nil
}

// pinnedClient trusts only roots and speaks HTTP/2 when the server offers it.
func pinnedClient(roots ...*x509.Certificate) *http.Client {
	pool := x509.NewCertPool()
	for _, c := range roots {
		pool.AddCert(c)
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true, DisableKeepAlives: true}
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

func TestTLSServesHTTPS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := testCert(t, 1, certFile, keyFile)
	addr, banner := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))

	resp, err := pinnedClient(cert).Get("https://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET over TLS: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d", resp.StatusCode)
	}
	if resp.ProtoMajor != 2 {
		t.Errorf("proto = %s, want HTTP/2 over TLS", resp.Proto)
	}
	if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
		t.Errorf("TLS state = %+v", resp.TLS)
	}
	if !strings.Contains(banner.String(), "https://"+addr) {
		t.Errorf("banner does not advertise https://%s:\n%s", addr, banner.String())
	}
	if strings.Contains(banner.String(), "http://"+addr) {
		t.Errorf("banner still advertises http://%s", addr)
	}

	plain, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr + "/healthz")
	if err == nil {
		body, _ := io.ReadAll(plain.Body)
		_ = plain.Body.Close()
		if plain.StatusCode == http.StatusOK {
			t.Errorf("plain HTTP served the app: %s", body)
		}
	}
}

func TestTLSRefusesOldVersions(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := testCert(t, 1, certFile, keyFile)
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))

	client := pinnedClient(cert)
	tr := client.Transport.(*http.Transport)
	tr.TLSClientConfig.MaxVersion = tls.VersionTLS11
	tr.TLSClientConfig.MinVersion = tls.VersionTLS10
	if resp, err := client.Get("https://" + addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a TLS 1.1 client completed a handshake")
	}
}

// A Config whose GetConfigForClient hands back a TLS 1.0 config still
// refuses an old client: the callback's config replaces the outer one
// for the handshake, so the minimum has to hold there too.
func TestTLSCallbackConfigKeepsMinimum(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := testCert(t, 1, certFile, keyFile)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	weak := &tls.Config{MinVersion: tls.VersionTLS10, Certificates: []tls.Certificate{pair}}
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{Config: &tls.Config{
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return weak, nil },
	}})))

	client := pinnedClient(cert)
	tr := client.Transport.(*http.Transport)
	tr.TLSClientConfig.MaxVersion = tls.VersionTLS11
	tr.TLSClientConfig.MinVersion = tls.VersionTLS10
	if resp, err := client.Get("https://" + addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a TLS 1.1 client completed a handshake through GetConfigForClient")
	}
	if resp, err := pinnedClient(cert).Get("https://" + addr + "/healthz"); err != nil {
		t.Fatalf("a TLS 1.2+ client was refused: %v", err)
	} else {
		_ = resp.Body.Close()
	}
}

// Every URL the app prints or records for itself names https under TLS:
// a setup link that said http would send its token in the clear.
func TestTLSAppURLsAreHTTPS(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
	t.Setenv(localrun.EnvDir, t.TempDir())
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	testCert(t, 1, certFile, keyFile)
	app := NewApp(
		WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile}),
		WithSetup(&mockSetupRunnerSwappable{incomplete: true}),
	)
	addr, banner := serveOn(t, app)

	if !strings.Contains(banner.String(), "https://"+addr+"/setup") {
		t.Errorf("banner has no https setup link:\n%s", banner)
	}
	recs, err := localrun.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || !strings.HasPrefix(recs[0].URL, "https://") {
		t.Errorf("local run records = %+v, want one https URL", recs)
	}
}

func TestTLSReloadsRenewedCert(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	newCert, newKey := filepath.Join(dir, "new-cert.pem"), filepath.Join(dir, "new-key.pem")
	client := pinnedClient(testCert(t, 1, certFile, keyFile), testCert(t, 2, newCert, newKey))
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})))

	serialOf := func() int64 {
		t.Helper()
		resp, err := client.Get("https://" + addr + "/healthz")
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		_ = resp.Body.Close()
		return resp.TLS.PeerCertificates[0].SerialNumber.Int64()
	}
	if got := serialOf(); got != 1 {
		t.Fatalf("first serial = %d, want 1", got)
	}
	// Renew the way certbot does: new bytes at the same paths.
	later := time.Now().Add(2 * time.Second)
	for from, to := range map[string]string{newCert: certFile, newKey: keyFile} {
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(to, later, later); err != nil {
			t.Fatal(err)
		}
	}
	if got := serialOf(); got != 2 {
		t.Errorf("serial after renewal = %d, want 2", got)
	}
}

// LocalCA serves HTTPS that a client trusting only the authority's ca.crt
// accepts, at the app's address and at its configured name, and serves
// that certificate at LocalCACertPath for devices to install.
func TestTLSLocalCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: dir, Hosts: []string{"shop.local"}}})))
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	client := trustingClient(t, caPEM, addr)
	_, port, _ := net.SplitHostPort(addr)
	for _, host := range []string{"127.0.0.1", "localhost", "shop.local"} {
		resp, err := client.Get("https://" + net.JoinHostPort(host, port) + "/healthz")
		if err != nil {
			t.Errorf("%s: %v", host, err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", host, resp.StatusCode)
		}
	}
	resp, err := client.Get("https://" + addr + LocalCACertPath)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, caPEM) || resp.Header.Get("Content-Type") != "application/x-x509-ca-cert" {
		t.Errorf("%s: status %d, type %q, body:\n%s", LocalCACertPath, resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if strings.Contains(string(body), "PRIVATE") {
		t.Error("the download carries the private key")
	}
}

// LocalCA serves no version below TLS 1.2.
func TestTLSLocalCASetsFloor(t *testing.T) {
	app := NewApp(WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: filepath.Join(t.TempDir(), "ca")}}))
	cfg, err := app.serverTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion = %#x, want TLS 1.2 (%#x)", cfg.MinVersion, tls.VersionTLS12)
	}
}

// trustingClient trusts only caPEM and dials addr whatever the URL's host.
func trustingClient(t *testing.T, caPEM []byte, addr string) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatalf("ca.crt holds no certificate:\n%s", caPEM)
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

// The certificate download stays at LocalCACertPath, the path the startup
// log names, when the app's router carries a prefix.
func TestLocalCACertPathIgnoresTheRouterPrefix(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	addr, _ := serveOn(t, NewApp(WithRouter(router.New().Group("/app")), WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: dir}})))
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := trustingClient(t, caPEM, addr).Get("https://" + addr + LocalCACertPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("%s under a prefixed router: status %d", LocalCACertPath, resp.StatusCode)
	}
}

func TestTLSConfigRefused(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	testCert(t, 1, certFile, keyFile)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	certs := []tls.Certificate{pair}
	// Each case names the refusal it expects, so a case cannot pass on a
	// different check that happens to run first.
	for name, tc := range map[string]struct {
		cfg  TLSConfig
		want string
	}{
		"nothing":               {TLSConfig{}, "exactly one"},
		"cert without key":      {TLSConfig{CertFile: certFile}, "both CertFile and KeyFile"},
		"files and autocert":    {TLSConfig{CertFile: certFile, KeyFile: keyFile, AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: dir}}, "exactly one"},
		"files and config":      {TLSConfig{CertFile: certFile, KeyFile: keyFile, Config: &tls.Config{}}, "exactly one"},
		"autocert no domain":    {TLSConfig{AutoCert: &AutoCertConfig{CacheDir: dir}}, "needs Domains"},
		"autocert empty domain": {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com", ""}, CacheDir: dir}}, "empty domain"},
		"autocert no cache":     {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}}}, "needs CacheDir"},
		"config tls 1.0":        {TLSConfig{Config: &tls.Config{MinVersion: tls.VersionTLS10, Certificates: certs}}, "below TLS 1.2"},
		"config no cert":        {TLSConfig{Config: &tls.Config{}}, "no certificate"},
		"missing cert file":     {TLSConfig{CertFile: filepath.Join(dir, "nope.pem"), KeyFile: keyFile}, "TLS certificate"},
		"files and local ca":    {TLSConfig{CertFile: certFile, KeyFile: keyFile, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"autocert and local ca": {TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: dir}, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"config and local ca":   {TLSConfig{Config: &tls.Config{Certificates: certs}, LocalCA: &LocalCAConfig{Dir: dir}}, "exactly one"},
		"local ca no dir":       {TLSConfig{LocalCA: &LocalCAConfig{}}, "needs Dir"},
		"local ca public host":  {TLSConfig{LocalCA: &LocalCAConfig{Dir: filepath.Join(dir, "ca"), Hosts: []string{"shop.example.com"}}}, "public authority"},
	} {
		t.Run(name, func(t *testing.T) {
			app := NewApp(WithTLS(tc.cfg))
			app.startupOutput = io.Discard
			app.Config.DisableSignalHandling = true
			done := make(chan error, 1)
			go func() { done <- app.Start("127.0.0.1:0") }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("Start = %v, want an error containing %q", err, tc.want)
				}
			case <-time.After(5 * time.Second):
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = app.Shutdown(ctx)
				t.Error("Start served with a bad TLS config")
			}
		})
	}
}

func TestHTTPProtocolsServesH2C(t *testing.T) {
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	addr, _ := serveOn(t, NewApp(WithHTTPProtocols(protos)))

	var client http.Protocols
	client.SetUnencryptedHTTP2(true)
	c := &http.Client{Transport: &http.Transport{Protocols: &client}, Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("h2c GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Errorf("proto = %s, want HTTP/2 with prior knowledge", resp.Proto)
	}
}

func TestDefaultServerIsHTTP1Only(t *testing.T) {
	addr, _ := serveOn(t, NewApp())
	var client http.Protocols
	client.SetUnencryptedHTTP2(true)
	c := &http.Client{Transport: &http.Transport{Protocols: &client}, Timeout: 5 * time.Second}
	if resp, err := c.Get("http://" + addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		if resp.ProtoMajor == 2 {
			t.Error("the default server spoke h2c")
		}
	}
}

func TestTLSAutoCertFromDeploy(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com,www.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", cache)
	t.Setenv("GOFASTR_TLS_EMAIL", "ops@example.com")
	t.Setenv("GOFASTR_TLS_STAGING", "1")
	app := NewApp()
	if app.Config.TLS == nil || app.Config.TLS.AutoCert == nil {
		t.Fatal("no AutoCert from the deploy environment")
	}
	ac := app.Config.TLS.AutoCert
	if strings.Join(ac.Domains, ",") != "shop.example.com,www.example.com" || ac.Email != "ops@example.com" || ac.CacheDir != filepath.Join(cache, "staging") || ac.DirectoryURL != "https://acme-staging-v02.api.letsencrypt.org/directory" {
		t.Fatalf("staging config = %+v", ac)
	}
	if _, err := app.serverTLSConfig(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFASTR_TLS_STAGING", "")
	prod := NewApp().Config.TLS.AutoCert
	if prod.CacheDir != cache || prod.DirectoryURL != "" {
		t.Fatalf("production config = %+v", prod)
	}
	if cfg := NewApp(WithTLS(TLSConfig{CertFile: "cert", KeyFile: "key"})).Config.TLS; cfg.CertFile != "cert" || cfg.AutoCert != nil {
		t.Errorf("deploy settings replaced WithTLS: %+v", cfg)
	}
	t.Setenv("GOFASTR_TLS_CACHE_DIR", "")
	if _, err := NewApp().serverTLSConfig(); err == nil || !strings.Contains(err.Error(), "CacheDir") {
		t.Errorf("missing certificate cache: %v", err)
	}
}

func TestTLSAutoCertFromDeployStagingValuesAndDiscardWarning(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", cache)
	for _, off := range []string{"", " ", "0", "false", "FALSE"} {
		t.Setenv("GOFASTR_TLS_STAGING", off)
		prod := NewApp().Config.TLS.AutoCert
		if prod.CacheDir != cache || prod.DirectoryURL != "" {
			t.Fatalf("GOFASTR_TLS_STAGING=%q: config = %+v", off, prod)
		}
	}
	t.Setenv("GOFASTR_TLS_STAGING", "yes")
	if _, err := NewApp().serverTLSConfig(); err == nil || !strings.Contains(err.Error(), "GOFASTR_TLS_STAGING") {
		t.Errorf("invalid GOFASTR_TLS_STAGING: %v", err)
	}
	t.Setenv("GOFASTR_TLS_STAGING", "")
	buf, logger := warnBuffer()
	NewApp(WithLogger(logger), WithTLS(TLSConfig{CertFile: "cert", KeyFile: "key"}), WithConfig(AppConfig{Name: "shop"}))
	if !strings.Contains(buf.String(), "TLS") {
		t.Errorf("WithConfig discarding WithTLS must warn even when GOFASTR_TLS_DOMAINS is set: %q", buf.String())
	}
}

func TestTLSDeployShapeRefusesAutoCertFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_TLS_DOMAINS", "shop.example.com")
	t.Setenv("GOFASTR_TLS_CACHE_DIR", t.TempDir())
	for _, shape := range []DeployShape{{Replicas: 2}, {Disk: DiskEphemeral}} {
		app := NewApp(WithDeployShape(shape))
		if err := app.checkDeployShape(t.Context(), true); err == nil || !strings.Contains(err.Error(), "AutoCert") {
			t.Errorf("shape %+v: %v, want AutoCert refusal", shape, err)
		}
	}
}
