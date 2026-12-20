package siteradio

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"golang.org/x/sync/singleflight"
)

const (
	defaultCacheTTL  = 24 * time.Hour
	maxTrackBytes    = 32 << 20 // 32 MiB cap per downloaded track
	fetchTimeout     = 30 * time.Second
	maxRedirects     = 5
	envRadioBaseURL  = "GOFASTR_RADIO_BASE_URL"
	envRadioCacheDir = "GOFASTR_RADIO_CACHE_DIR"
	envRadioCacheTTL = "GOFASTR_RADIO_CACHE_TTL"
	envRadioToken    = "GOFASTR_RADIO_TOKEN" // not-a-secret: environment variable name, not a credential
)

// CacheConfig configures server-side fetching and disk caching of upstream
// audio tracks (for example, MP3s uploaded to a GitHub Release).
type CacheConfig struct {
	// BaseURL is the upstream prefix where each Catalog() Track.File lives,
	// e.g. "https://github.com/owner/repo/releases/download/radio-v1".
	// When empty, Mount and StaticExport serve the embedded demo tracks.
	BaseURL string

	// Dir is the local directory where fetched MP3s are cached on disk.
	// When empty, NewCache creates a private directory with os.MkdirTemp.
	Dir string

	// TTL controls how long a cached file is treated as fresh before
	// re-fetching. Zero disables expiry (cache until removed). Defaults to
	// 24h when ConfigFromEnv builds the config.
	TTL time.Duration

	// Token is an optional bearer token sent ONLY to BaseURL's host (stripped
	// on cross-host redirects such as GitHub's 302 to S3/Fastly).
	Token string

	// AllowPrivate permits loopback/private upstream hosts (tests only).
	AllowPrivate bool

	// Client optionally overrides the HTTP client (tests only).
	Client *http.Client
}

// ConfigFromEnv reads optional server-side caching configuration from
// GOFASTR_RADIO_BASE_URL, GOFASTR_RADIO_CACHE_DIR, GOFASTR_RADIO_CACHE_TTL,
// and GOFASTR_RADIO_TOKEN.
func ConfigFromEnv() CacheConfig {
	cfg := CacheConfig{
		BaseURL: strings.TrimSpace(os.Getenv(envRadioBaseURL)),
		Dir:     strings.TrimSpace(os.Getenv(envRadioCacheDir)),
		TTL:     defaultCacheTTL,
		Token:   strings.TrimSpace(os.Getenv(envRadioToken)),
	}
	if rawTTL := strings.TrimSpace(os.Getenv(envRadioCacheTTL)); rawTTL != "" {
		if d, err := time.ParseDuration(rawTTL); err == nil && d >= 0 {
			cfg.TTL = d
		}
	}
	return cfg
}

// Cache fetches allowed Catalog() tracks from an upstream base URL and caches
// them atomically inside a symlink-confined os.Root, deduplicating concurrent
// misses with singleflight.
type Cache struct {
	baseURL      string
	initialHost  string
	dir          string
	root         *os.Root
	ttl          time.Duration
	token        string
	allowPrivate bool
	client       *http.Client
	sf           singleflight.Group
}

// NewCache builds a disk-backed upstream track cache. When cfg.BaseURL is
// empty it returns (nil, nil), signalling local embedded-track mode.
func NewCache(cfg CacheConfig) (*Cache, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, nil
	}
	if err := netguard.CheckOutboundURL(base, "siteradio", cfg.AllowPrivate); err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("siteradio: parse base URL: %w", err)
	}
	dir := strings.TrimSpace(cfg.Dir)
	if dir == "" {
		dir, err = os.MkdirTemp("", "gofastr-radio-*")
		if err != nil {
			return nil, fmt.Errorf("siteradio: create temp cache dir: %w", err)
		}
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("siteradio: create cache dir: %w", err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("siteradio: open cache root: %w", err)
	}
	c := &Cache{
		baseURL:      base,
		initialHost:  strings.ToLower(u.Hostname()),
		dir:          dir,
		root:         root,
		ttl:          cfg.TTL,
		token:        cfg.Token,
		allowPrivate: cfg.AllowPrivate,
	}
	if cfg.Client != nil {
		c.client = cfg.Client
	} else {
		c.client = &http.Client{
			Timeout:   fetchTimeout,
			Transport: netguard.GuardedTransport(cfg.AllowPrivate, "siteradio"),
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= maxRedirects {
					return errors.New("siteradio: too many redirects")
				}
				if err := netguard.CheckOutboundURL(req.URL.String(), "siteradio", c.allowPrivate); err != nil {
					return err
				}
				// Never forward bearer credentials across host boundaries
				// (e.g. GitHub Release 302 -> objects.githubusercontent.com).
				if strings.ToLower(req.URL.Hostname()) != c.initialHost {
					req.Header.Del("Authorization")
				}
				return nil
			},
		}
	}
	return c, nil
}

// Close releases the underlying os.Root handle.
func (c *Cache) Close() error {
	if c == nil || c.root == nil {
		return nil
	}
	return c.root.Close()
}

// FS returns a symlink-confined fs.FS rooted at the cache directory for use
// with http.ServeFileFS.
func (c *Cache) FS() fs.FS {
	return c.root.FS()
}

// Ensure downloads filename (which must match an entry in Catalog()) into the
// cache root if missing or past TTL. Concurrent requests for the same track
// share one upstream fetch with its own bounded timeout so one disconnecting
// listener never cancels the download for other waiters; each caller still
// stops waiting if its own ctx is canceled. If a refresh fails while a stale
// cached copy exists, the stale copy is kept instead of failing the listener.
func (c *Cache) Ensure(ctx context.Context, filename string) error {
	if !isAllowedCatalogFile(filename) {
		return os.ErrNotExist
	}
	if c.isFresh(filename) {
		return nil
	}
	ch := c.sf.DoChan(filename, func() (any, error) {
		if c.isFresh(filename) {
			return nil, nil
		}
		dlCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()
		if err := c.fetchToRoot(dlCtx, filename); err != nil {
			// Fall back to stale cached audio if upstream temporarily blips.
			if info, statErr := c.root.Stat(filename); statErr == nil && !info.IsDir() && info.Size() > 0 {
				return nil, nil
			}
			return nil, err
		}
		return nil, nil
	})
	select {
	case res := <-ch:
		return res.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReadFile ensures filename is cached and returns its contents from the
// symlink-confined cache root.
func (c *Cache) ReadFile(ctx context.Context, filename string) ([]byte, error) {
	if err := c.Ensure(ctx, filename); err != nil {
		return nil, err
	}
	return c.root.ReadFile(filename)
}

func (c *Cache) isFresh(filename string) bool {
	info, err := c.root.Stat(filename)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	if c.ttl <= 0 {
		return true
	}
	return time.Since(info.ModTime()) < c.ttl
}

func randomTempName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return ".radio-" + hex.EncodeToString(b[:]) + ".tmp", nil
}

func (c *Cache) fetchToRoot(ctx context.Context, filename string) error {
	target := c.baseURL + "/" + url.PathEscape(path.Clean("/" + filename)[1:])
	if err := netguard.CheckOutboundURL(target, "siteradio", c.allowPrivate); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("siteradio: build request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("siteradio: fetch %s: %w", filename, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("siteradio: upstream %s returned %d", filename, resp.StatusCode)
	}

	tmpName, err := randomTempName()
	if err != nil {
		return fmt.Errorf("siteradio: mint temp name: %w", err)
	}
	tmp, err := c.root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("siteradio: create temp file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = c.root.Remove(tmpName)
		}
	}()

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxTrackBytes+1))
	if err != nil {
		return fmt.Errorf("siteradio: download %s: %w", filename, err)
	}
	if n == 0 {
		return fmt.Errorf("siteradio: upstream %s was empty", filename)
	}
	if n > maxTrackBytes {
		return fmt.Errorf("siteradio: upstream %s exceeded %d byte cap", filename, maxTrackBytes)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("siteradio: close temp file: %w", err)
	}
	if err := c.root.Rename(tmpName, filename); err != nil {
		return fmt.Errorf("siteradio: commit cache file: %w", err)
	}
	cleanup = false
	return nil
}

func isAllowedCatalogFile(name string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) || !strings.HasSuffix(name, ".mp3") {
		return false
	}
	for _, tr := range Catalog() {
		if tr.File == name {
			return true
		}
	}
	return false
}
