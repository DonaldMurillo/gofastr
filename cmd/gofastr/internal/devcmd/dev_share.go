package devcmd

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/internal/devpreview"
)

const (
	shareStartupTimeout = 45 * time.Second
	shareLifetime       = time.Hour
)

type devShareOptions struct {
	mode, routes string
	qr, json     bool
	noMCP        bool
}

func (o devShareOptions) validateFlags(seen map[string]bool) error {
	switch o.mode {
	case "lan":
		if !seen["--addr"] {
			return fmt.Errorf("--share=lan needs an explicit --addr, for example --addr=0.0.0.0:8080")
		}
	case "cloudflare":
		if _, err := parsePreviewRoutes(o.routes); err != nil {
			return err
		}
	case "":
		if seen["--share"] || o.qr || o.json {
			return fmt.Errorf("choose --share=lan or --share=cloudflare")
		}
	default:
		return fmt.Errorf("unknown --share mode %q (choose lan or cloudflare)", o.mode)
	}
	if seen["--share-routes"] && o.mode != "cloudflare" {
		return fmt.Errorf("--share-routes requires --share=cloudflare")
	}
	return nil
}

func (o devShareOptions) validateBind(addr string) error {
	if o.mode == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "0" {
		return fmt.Errorf("--share needs a fixed host:port (port 0 is unsupported)")
	}
	ip := net.ParseIP(host)
	if o.mode == "lan" && host != "" && (ip == nil || ip.IsLoopback() || !ip.IsUnspecified() && !usableLANIP(ip)) {
		return fmt.Errorf("--share=lan needs an explicit wildcard or private LAN IP bind")
	}
	if o.mode == "cloudflare" && host != "localhost" && !ip.IsLoopback() {
		return fmt.Errorf("--share=cloudflare needs a loopback --addr")
	}
	return nil
}

type devShare struct {
	opts                  devShareOptions
	addr                  string
	ctx                   context.Context
	cancel                context.CancelFunc
	errs                  chan error
	firstReady            chan []string
	gateway               *previewGateway
	qrencode, cloudflared string

	mu        sync.Mutex
	appCancel context.CancelFunc
	workers   sync.WaitGroup
	appReady  atomic.Bool
}

func newDevShare(parent context.Context, opts devShareOptions, addr string) (*devShare, error) {
	if opts.mode == "" {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(parent)
	s := &devShare{
		opts: opts, addr: addr, ctx: ctx, cancel: cancel,
		errs: make(chan error, 1), firstReady: make(chan []string, 1),
	}
	if opts.qr {
		var err error
		s.qrencode, err = exec.LookPath("qrencode")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("--share-qr needs qrencode installed on PATH (or omit --share-qr)")
		}
	}
	if opts.mode == "cloudflare" {
		var err error
		s.cloudflared, err = findCloudflared(ctx)
		if err != nil {
			cancel()
			return nil, err
		}
		s.gateway = newPreviewGateway(addr, opts.routes, &s.appReady, rand.Text(), rand.Text(), rand.Text())
	}
	s.workers.Go(s.run)
	return s, nil
}

func (s *devShare) failure() <-chan error {
	if s == nil {
		return nil
	}
	return s.errs
}

func (s *devShare) close() {
	if s != nil {
		s.cancel()
		s.workers.Wait()
	}
}

func (s *devShare) childEnv(env []string) []string {
	if s == nil {
		return env
	}
	// exec.Cmd keeps the last value for a duplicate, ignoring case on Windows.
	env = append(env, "GOFASTR_DEV_LIVERELOAD=0", "GOFASTR_DEV_MCP=0", "GOFASTR_DEV_LAYOUT=0")
	if s.gateway != nil {
		return append(env, devpreview.OriginKeyEnv+"="+s.gateway.originKey)
	}
	return append(env, localrun.EnvRuns+"=on")
}

func (s *devShare) pause() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appCancel != nil {
		s.appCancel()
	}
	s.appReady.Store(false)
}

func (s *devShare) appStarted(pid int) {
	if s == nil {
		return
	}
	s.pause()
	s.mu.Lock()
	ctx, cancel := context.WithTimeout(s.ctx, shareStartupTimeout)
	s.appCancel = cancel
	s.mu.Unlock()
	s.workers.Go(func() {
		defer cancel()
		s.waitForApp(ctx, pid)
	})
}

func (s *devShare) waitForApp(ctx context.Context, pid int) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		urls, ready, err := s.probe(ctx, pid)
		if err != nil {
			if ctx.Err() == nil {
				s.fail(err)
			}
			return
		}
		if ready && s.announceAppReady(ctx, urls) {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded && s.ctx.Err() == nil {
				s.fail(s.appReadinessError())
			}
			return
		}
	}
}

func (s *devShare) announceAppReady(ctx context.Context, urls []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	s.appReady.Store(true)
	select {
	case s.firstReady <- urls:
	default:
	}
	return true
}

func (s *devShare) appReadinessError() error {
	if s.gateway != nil {
		return fmt.Errorf("preview app did not become ready at %s within %s: use a loopback GoFastr HTTP host. If the app is waiting for first-run setup, finish it under plain gofastr dev, then restart with --share", s.addr, shareStartupTimeout)
	}
	return fmt.Errorf("no reachable LAN URL at %s: check the private interface and the app's bind address", s.addr)
}

func (s *devShare) probe(ctx context.Context, pid int) ([]string, bool, error) {
	if s.gateway != nil {
		return nil, s.gateway.originReady(ctx), nil
	}
	urls, err := lanURLs(ctx, s.addr, pid)
	return urls, len(urls) > 0, err
}

func (s *devShare) fail(err error) {
	select {
	case s.errs <- err:
	default:
	}
}

func (s *devShare) run() {
	select {
	case urls := <-s.firstReady:
		switch s.opts.mode {
		case "lan":
			s.report(urls, time.Time{})
			cli.Info("Use the IP URL if .local fails. Check the firewall, Wi-Fi isolation and HTTPS trust. Refresh manually. See gofastr docs local-network.")
		case "cloudflare":
			if err := s.runQuickTunnel(waitForTunnelEdge); err != nil && s.ctx.Err() == nil {
				s.fail(err)
			}
		}
	case <-s.ctx.Done():
	}
}

func (s *devShare) report(urls []string, expires time.Time) {
	type status struct {
		Status    string     `json:"status"`
		Mode      string     `json:"mode"`
		URLs      []string   `json:"urls"`
		ExpiresAt *time.Time `json:"expires_at,omitempty"`
	}
	result := status{Status: "ready", Mode: s.opts.mode, URLs: urls}
	if !expires.IsZero() {
		result.ExpiresAt = &expires
	}
	if s.opts.json {
		if err := emitDevJSON(result); err != nil {
			s.fail(err)
		}
	}
	for _, u := range urls {
		cli.Info("%s preview %s", s.opts.mode, u)
	}
	if s.qrencode != "" {
		s.printQR(urls[0])
	}
}

func (s *devShare) printQR(u string) {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	format := "ANSIUTF8"
	if runtime.GOOS == "windows" {
		format = "UTF8"
	}
	cmd := exec.CommandContext(ctx, s.qrencode, "-t", format, "-o", "-", "--", u)
	cmd.Stdout = os.Stderr
	if err := cmd.Run(); err != nil {
		cli.Warn("QR rendering failed. Open the preview URL directly.")
	}
}

func previewForwardedHeader(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "forwarded", "via", "true-client-ip", "client-ip", "x-real-ip", "x-client-ip",
		"x-cluster-client-ip", "x-envoy-external-address", "fastly-client-ip", "x-proxyuser-ip",
		"x-remote-ip", "x-remote-addr", "x-rewrite-url", "cdn-loop":
		return true
	}
	return strings.HasPrefix(name, "x-forwarded-") || strings.HasPrefix(name, "cf-") ||
		strings.HasPrefix(name, "x-gofastr-preview-") || strings.HasPrefix(name, "x-original-")
}
