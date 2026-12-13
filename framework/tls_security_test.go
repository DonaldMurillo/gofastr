package framework

import (
	"crypto/tls"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// Property: a TLSConfig.Config carrying GetConfigForClient enforces the base
// config's configured MinVersion (not merely a hardcoded TLS 1.2 floor) and
// inherits its CipherSuites when the callback leaves them unset.
func TestTLSCallbackKeepsVersionAndCiphers(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := testCert(t, 1, certFile, keyFile)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		cbMinVer uint16
	}{
		{"zero-min-in-callback", 0},
		{"lower-min-in-callback", tls.VersionTLS12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cbCfg := &tls.Config{MinVersion: tc.cbMinVer, Certificates: []tls.Certificate{pair}}
			addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{Config: &tls.Config{
				MinVersion: tls.VersionTLS13,
				GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
					return cbCfg, nil
				},
			}})))

			tls12Client := pinnedClient(cert)
			tls12Client.Transport.(*http.Transport).TLSClientConfig.MaxVersion = tls.VersionTLS12
			if resp, err := tls12Client.Get("https://" + addr + "/healthz"); err == nil {
				_ = resp.Body.Close()
				t.Fatalf("SECURITY: [tls-downgrade] TLS 1.2 client completed handshake despite outer MinVersion=TLS1.3 (%s)", tc.name)
			}

			tls13Client := pinnedClient(cert)
			tls13Client.Transport.(*http.Transport).TLSClientConfig.MinVersion = tls.VersionTLS13
			resp, err := tls13Client.Get("https://" + addr + "/healthz")
			if err != nil {
				t.Fatalf("TLS 1.3 client refused: %v", err)
			}
			_ = resp.Body.Close()
		})
	}

	t.Run("cipher-list-inherited-in-callback", func(t *testing.T) {
		const allowedCipher = tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256
		const blockedCipher = tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256
		cbCfg := &tls.Config{Certificates: []tls.Certificate{pair}}
		addr, _ := serveOn(t, NewApp(WithTLS(TLSConfig{Config: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			CipherSuites: []uint16{allowedCipher},
			GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
				return cbCfg, nil
			},
		}})))

		disallowed := pinnedClient(cert)
		tr := disallowed.Transport.(*http.Transport)
		tr.TLSClientConfig.MaxVersion = tls.VersionTLS12
		tr.TLSClientConfig.CipherSuites = []uint16{blockedCipher}
		if resp, err := disallowed.Get("https://" + addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			t.Fatalf("SECURITY: [tls-ciphers] client negotiated disallowed cipher suite %#x through GetConfigForClient", blockedCipher)
		}

		allowed := pinnedClient(cert)
		trOK := allowed.Transport.(*http.Transport)
		trOK.TLSClientConfig.MaxVersion = tls.VersionTLS12
		trOK.TLSClientConfig.CipherSuites = []uint16{allowedCipher}
		resp, err := allowed.Get("https://" + addr + "/healthz")
		if err != nil {
			t.Fatalf("client with allowed cipher refused: %v", err)
		}
		_ = resp.Body.Close()
	})
}

// Property: a TLS listener never accepts cleartext HTTP/2 (h2c), even when
// WithHTTPProtocols enables UnencryptedHTTP2 alongside WithTLS.
func TestTLSRefusesCleartextH2C(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := testCert(t, 1, certFile, keyFile)

	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	protos.SetUnencryptedHTTP2(true)

	addr, _ := serveOn(t, NewApp(
		WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile}),
		WithHTTPProtocols(protos),
	))

	var h2c http.Protocols
	h2c.SetUnencryptedHTTP2(true)
	c := &http.Client{Transport: &http.Transport{Protocols: &h2c}, Timeout: 5 * time.Second}
	if resp, err := c.Get("http://" + addr + "/healthz"); err == nil {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("SECURITY: [tls-h2c] cleartext HTTP/2 succeeded on TLS listener: status=%d proto=%s body=%q", resp.StatusCode, resp.Proto, body)
	}

	resp, err := pinnedClient(cert).Get("https://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS GET status = %d, want 200", resp.StatusCode)
	}
}
