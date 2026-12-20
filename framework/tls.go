package framework

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/localca"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// TLSConfig makes the app serve HTTPS on its listen address. Set exactly
// one source: CertFile and KeyFile, AutoCert, LocalCA, or Config; Start fails
// otherwise. Every source refuses versions below TLS 1.2.
type TLSConfig struct {
	// CertFile and KeyFile are PEM files, read at Start and again on the
	// next handshake after either file changes.
	CertFile string
	KeyFile  string

	// AutoCert obtains and renews certificates over ACME TLS-ALPN-01, so
	// the app must be reachable on :443 at every name in Domains.
	AutoCert *AutoCertConfig

	// LocalCA issues the certificate from a private certificate authority
	// kept on this machine, for an app on a home or office network.
	LocalCA *LocalCAConfig

	// Config is a caller-built configuration that supplies a certificate.
	// A zero MinVersion becomes TLS 1.2; a lower one fails Start.
	Config *tls.Config
}

// AutoCertConfig configures ACME certificates for TLSConfig.AutoCert.
// Setting it accepts the ACME authority's terms of service.
type AutoCertConfig struct {
	// Domains are the only host names certificates are requested for.
	// Required.
	Domains []string
	// CacheDir persists certificates and the account key. Required.
	CacheDir string
	// Email is the contact for expiry notices. Optional.
	Email string
	// DirectoryURL is the ACME directory; empty is Let's Encrypt
	// production.
	DirectoryURL string
}

// LocalCAConfig configures TLSConfig.LocalCA. The certificate always
// covers localhost, the loopback addresses, this machine's name under
// .local and the private addresses of its interfaces, and follows them
// when they change.
type LocalCAConfig struct {
	// Dir holds the authority: ca.pem, its certificate and key
	// (owner-only), and ca.crt, the certificate a device installs. It is
	// created on first use and must outlive the app: a new authority
	// means installing it on every device again. Required.
	Dir string
	// Hosts are more names and addresses to cover, such as the app's
	// mDNS name. Each must be a private, loopback or link-local address or
	// a name under localhost, local, lan, home, home.arpa or internal.
	Hosts []string
}

// WithTLS serves HTTPS. Equivalent to setting AppConfig.TLS.
func WithTLS(cfg TLSConfig) AppOption {
	return func(a *App) { a.Config.TLS = &cfg }
}

func tlsConfigFromEnv() (*TLSConfig, error) {
	names := os.Getenv("GOFASTR_TLS_DOMAINS")
	if names == "" {
		return nil, nil
	}
	ac := &AutoCertConfig{
		Domains:  strings.Split(names, ","),
		CacheDir: os.Getenv("GOFASTR_TLS_CACHE_DIR"),
		Email:    os.Getenv("GOFASTR_TLS_EMAIL"),
	}
	for i, name := range ac.Domains {
		ac.Domains[i] = strings.TrimSpace(name)
	}
	if v := strings.TrimSpace(os.Getenv("GOFASTR_TLS_STAGING")); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("framework: invalid GOFASTR_TLS_STAGING %q (want true or false)", v)
		}
		if on {
			ac.DirectoryURL = "https://acme-staging-v02.api.letsencrypt.org/directory"
			if ac.CacheDir != "" {
				ac.CacheDir = filepath.Join(ac.CacheDir, "staging")
			}
		}
	}
	return &TLSConfig{AutoCert: ac}, nil
}

// WithHTTPProtocols sets the HTTP versions the server speaks.
// Equivalent to setting AppConfig.HTTPProtocols.
func WithHTTPProtocols(p http.Protocols) AppOption {
	return func(a *App) { a.Config.HTTPProtocols = &p }
}

func (a *App) urlScheme() string {
	if a.Config.TLS != nil {
		return "https"
	}
	return "http"
}

func (a *App) serverTLSConfig() (*tls.Config, error) {
	c := a.Config.TLS
	if c == nil {
		return nil, a.tlsEnvErr
	}
	files := c.CertFile != "" || c.KeyFile != ""
	sources := 0
	for _, set := range []bool{files, c.AutoCert != nil, c.Config != nil, c.LocalCA != nil} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		return nil, errors.New("framework: TLS needs exactly one of CertFile and KeyFile, AutoCert, LocalCA, or Config")
	}
	switch {
	case files:
		return a.tlsFromFiles(c.CertFile, c.KeyFile)
	case c.AutoCert != nil:
		return tlsFromAutoCert(c.AutoCert)
	case c.LocalCA != nil:
		return a.tlsFromLocalCA(c.LocalCA)
	default:
		return tlsFromConfig(c.Config)
	}
}

func (a *App) tlsFromFiles(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("framework: TLS needs both CertFile and KeyFile")
	}
	r := &certReloader{certFile: certFile, keyFile: keyFile, logger: a.Logger()}
	if err := r.reload(); err != nil {
		return nil, fmt.Errorf("framework: TLS certificate: %w", err)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: r.get}, nil
}

func tlsFromAutoCert(ac *AutoCertConfig) (*tls.Config, error) {
	if len(ac.Domains) == 0 {
		return nil, errors.New("framework: TLS AutoCert needs Domains")
	}
	if slices.Contains(ac.Domains, "") {
		return nil, errors.New("framework: TLS AutoCert has an empty domain")
	}
	if ac.CacheDir == "" {
		return nil, errors.New("framework: TLS AutoCert needs CacheDir")
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(ac.Domains...),
		Cache:      autocert.DirCache(ac.CacheDir),
		Email:      ac.Email,
	}
	if ac.DirectoryURL != "" {
		m.Client = &acme.Client{DirectoryURL: ac.DirectoryURL}
	}
	cfg := m.TLSConfig()
	cfg.MinVersion = tls.VersionTLS12
	return cfg, nil
}

func tlsFromConfig(c *tls.Config) (*tls.Config, error) {
	cfg := c.Clone()
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		return nil, errors.New("framework: TLS Config.MinVersion is below TLS 1.2")
	}
	if len(cfg.Certificates) == 0 && cfg.GetCertificate == nil && cfg.GetConfigForClient == nil {
		return nil, errors.New("framework: TLS Config has no certificate")
	}
	minVer, ciphers := cfg.MinVersion, slices.Clone(cfg.CipherSuites)
	if get := cfg.GetConfigForClient; get != nil {
		cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			cc, err := get(hello)
			if err != nil || cc == nil {
				return cc, err
			}
			return enforceClientTLSConfig(cc, minVer, ciphers), nil
		}
	}
	return cfg, nil
}

func enforceClientTLSConfig(c *tls.Config, minVer uint16, ciphers []uint16) *tls.Config {
	needMin := c.MinVersion < minVer
	needCiphers := len(ciphers) > 0 && len(c.CipherSuites) == 0
	if !needMin && !needCiphers {
		return c
	}
	c = c.Clone()
	if needMin {
		c.MinVersion = minVer
	}
	if needCiphers {
		c.CipherSuites = slices.Clone(ciphers)
	}
	return c
}

// LocalCACertPath serves the local certificate authority's certificate, for
// a device to download and trust, when TLSConfig.LocalCA is set.
const LocalCACertPath = "/__gofastr/local-ca.crt"

func (a *App) tlsFromLocalCA(lc *LocalCAConfig) (*tls.Config, error) {
	if lc.Dir == "" {
		return nil, errors.New("framework: TLS LocalCA needs Dir")
	}
	ca, err := localca.Open(lc.Dir)
	if err != nil {
		return nil, fmt.Errorf("framework: TLS LocalCA: %w", err)
	}
	srv, err := localca.NewServer(ca, lc.Hosts, a.Logger())
	if err != nil {
		return nil, fmt.Errorf("framework: TLS LocalCA: %w", err)
	}
	a.localCAOnce.Do(func() { a.router.HandleAbsolute(http.MethodGet, LocalCACertPath, localCACertHandler(ca.CertPEM())) })
	a.Logger().Info("serving HTTPS from a local certificate authority; install its certificate on each device that opens the app",
		"ca_cert", filepath.Join(lc.Dir, localca.CertFile),
		"download", LocalCACertPath,
		"sha256", ca.Fingerprint(),
		"hosts", strings.Join(srv.Hosts(), " "))
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: srv.GetCertificate}, nil
}

func localCACertHandler(pem []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="gofastr-local-ca.crt"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(pem)
	})
}

type fileStamp struct {
	mod  time.Time
	size int64
}

type certReloader struct {
	certFile, keyFile string
	logger            *slog.Logger

	mu      sync.Mutex
	cert    *tls.Certificate
	loaded  [2]fileStamp
	refused [2]fileStamp
}

func (r *certReloader) stamps() ([2]fileStamp, error) {
	var out [2]fileStamp
	for i, f := range []string{r.certFile, r.keyFile} {
		info, err := os.Stat(f)
		if err != nil {
			return out, err
		}
		out[i] = fileStamp{mod: info.ModTime(), size: info.Size()}
	}
	return out, nil
}

// reload reads the pair. The caller holds mu or owns r exclusively.
func (r *certReloader) reload() error {
	st, err := r.stamps()
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		r.refused = st
		return err
	}
	r.cert, r.loaded = &cert, st
	return nil
}

func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, err := r.stamps()
	if err == nil && !sameStamps(st, r.loaded) && !sameStamps(st, r.refused) {
		if err := r.reload(); err != nil {
			r.logger.Error("framework: TLS certificate changed but did not load; serving the previous one",
				"cert_file", r.certFile, "error", err)
		}
	}
	return r.cert, nil
}

func sameStamps(a, b [2]fileStamp) bool {
	for i := range a {
		if !a[i].mod.Equal(b[i].mod) || a[i].size != b[i].size {
			return false
		}
	}
	return true
}
