package devcmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
)

const cloudflaredInstall = "install cloudflared from https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/ and put it on PATH"

var (
	cloudflaredVersion = regexp.MustCompile(`(?m)^cloudflared version 20[0-9]{2}\.[0-9]+\.[0-9]+\b`)
	quickURLLine       = regexp.MustCompile(`(?:^|[|[:space:]])(https://[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.trycloudflare\.com)[[:space:]]*\|?[[:space:]]*$`)
)

func findCloudflared(ctx context.Context) (string, error) {
	bin, err := exec.LookPath("cloudflared")
	if err != nil {
		return "", fmt.Errorf("cloudflared executable unavailable: %s", cloudflaredInstall)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = cloudflaredEnv()
	cmd.WaitDelay = time.Second
	TieToParent(cmd)
	output, err := cmd.Output()
	if err != nil || !cloudflaredVersion.Match(output) {
		return "", fmt.Errorf("cloudflared --version did not report a usable version: %s", cloudflaredInstall)
	}
	return bin, nil
}

func cloudflaredEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR":
			env = append(env, entry)
		}
	}
	return env
}

// quickTunnelOutput accepts the provider's URL banner without logging raw
// output. A failed provisioning response can contain sensitive data.
type quickTunnelOutput struct {
	line      []byte
	truncated bool
	urls      chan string
}

func (o *quickTunnelOutput) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) != 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		if !o.truncated && len(o.line)+len(line) <= 4096 {
			o.line = append(o.line, line...)
		} else {
			o.truncated = true
		}
		if complete {
			o.publish()
			o.line, o.truncated = o.line[:0], false
		}
		p = rest
	}
	return total, nil
}

func (o *quickTunnelOutput) publish() {
	if o.truncated {
		return
	}
	if match := quickURLLine.FindSubmatch(o.line); match != nil {
		select {
		case o.urls <- string(match[1]):
		default:
		}
	}
}

func (s *devShare) runQuickTunnel(checkEdge func(context.Context, string, string, <-chan struct{}) error) error {
	dir, err := os.MkdirTemp("", "gofastr-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	config := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		return err
	}
	codeFile := filepath.Join(dir, "pairing-code")
	if err := os.WriteFile(codeFile, []byte(s.gateway.code+"\n"), 0600); err != nil {
		return err
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen for Cloudflare preview: %w", err)
	}
	srv := &http.Server{
		Handler: s.gateway, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second,
	}
	defer srv.Close()
	defer s.gateway.transport.CloseIdleConnections()
	go func() { _ = srv.Serve(listener) }()

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	output := &quickTunnelOutput{urls: make(chan string, 1)}
	cmd := exec.CommandContext(ctx, s.cloudflared, "tunnel", "--config", config, "--no-autoupdate",
		"--protocol", "http2", "--metrics", "127.0.0.1:0", "--url", "http://"+listener.Addr().String())
	cmd.Dir, cmd.Env = dir, cloudflaredEnv()
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = output, output, time.Second
	TieToParent(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cloudflared: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	defer func() {
		s.gateway.public.Store(nil)
		cancel()
		<-done
	}()

	cli.Info("Starting a Cloudflare Quick Tunnel. Preview traffic passes through Cloudflare.")
	startup, stopStartup := context.WithTimeout(ctx, shareStartupTimeout)
	address, err := s.awaitTunnel(startup, output.urls, done, checkEdge)
	stopStartup()
	if err != nil {
		return err
	}
	p := s.gateway.public.Load()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cli.Info("Read the pairing code from %s and share it privately. Refresh manually.", codeFile)
	s.report([]string{address}, p.expires)

	expiry := time.NewTimer(time.Until(p.expires))
	defer expiry.Stop()
	select {
	case <-done:
		return fmt.Errorf("cloudflared exited and its preview URL is no longer active. Restart gofastr dev to get a new URL")
	case <-expiry.C:
		cli.Info("Cloudflare preview expired and has closed.")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *devShare) awaitTunnel(ctx context.Context, urls <-chan string, done <-chan struct{}, checkEdge func(context.Context, string, string, <-chan struct{}) error) (string, error) {
	select {
	case <-done:
		return "", fmt.Errorf("cloudflared exited before publishing a Quick Tunnel. Check that it is current and can reach Cloudflare")
	case <-ctx.Done():
		return "", tunnelReadinessError(ctx)
	case address := <-urls:
		u, _ := url.Parse(address) // extracted by the Quick Tunnel hostname pattern
		p := &previewPublic{host: u.Host, probe: rand.Text(), expires: time.Now().Add(shareLifetime)}
		s.gateway.public.Store(p)
		if err := checkEdge(ctx, address, p.probe, done); err != nil {
			return "", err
		}
		return address, nil
	}
}

func tunnelReadinessError(ctx context.Context) error {
	return fmt.Errorf("Cloudflare Quick Tunnel not ready: %w (check outbound HTTPS, DNS and TCP port 7844)", ctx.Err())
}

func waitForTunnelEdge(ctx context.Context, address, proof string, done <-chan struct{}) error {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		if tunnelEdgeReady(ctx, client, address, proof) {
			select {
			case <-done:
				return fmt.Errorf("cloudflared exited during readiness check")
			default:
				return nil
			}
		}
		select {
		case <-done:
			return fmt.Errorf("cloudflared exited before the URL became reachable")
		case <-ctx.Done():
			return tunnelReadinessError(ctx)
		case <-tick.C:
		}
	}
}

func tunnelEdgeReady(ctx context.Context, client *http.Client, address, proof string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+previewReadyPath, nil)
	if err != nil {
		return false
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusNoContent && res.Header.Get("X-Gofastr-Preview-Ready") == proof
}
