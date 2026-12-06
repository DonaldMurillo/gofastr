package devcmd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQuickTunnelStrictURLParsing(t *testing.T) {
	out := &quickTunnelOutput{urls: make(chan string, 1)}
	for _, line := range []string{
		"https://other.example.com\n", "https://preview.trycloudflare.com.evil.example\n",
		"http://preview.trycloudflare.com\n", "https://preview.trycloudflare.com/with-path\n",
		"https://preview.trycloudflare.com?token=value\n", strings.Repeat("x", 4096) + " https://preview.trycloudflare.com\n",
	} {
		_, _ = out.Write([]byte(line))
		select {
		case u := <-out.urls:
			t.Errorf("malformed banner was accepted: %q", u)
		default:
		}
	}
	_, _ = out.Write([]byte("2026-12-06T12:00:00Z INF | https://random-"))
	_, _ = out.Write([]byte("name.trycloudflare.com |\r\n"))
	select {
	case u := <-out.urls:
		if u != "https://random-name.trycloudflare.com" {
			t.Fatalf("got %q", u)
		}
	default:
		t.Fatal("split banner was not parsed")
	}
}

func fakeCloudflared(t *testing.T, code string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake cloudflared uses a POSIX executable script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	bin := filepath.Join(dir, "cloudflared")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+code), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestQuickTunnelDetectsExecutableAndVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := findCloudflared(t.Context()); err == nil || !strings.Contains(err.Error(), "install cloudflared") {
		t.Fatalf("missing executable gave %v", err)
	}
	bin := fakeCloudflared(t, "printf '%s\\n' 'cloudflared version 2026.9.2'\n")
	if got, err := findCloudflared(t.Context()); err != nil || got != bin {
		t.Fatalf("got %s, %v", got, err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'unexpected version\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := findCloudflared(t.Context()); err == nil {
		t.Fatal("accepted a binary with unusable version output")
	}
}

func TestQuickTunnelProcessLifecycle(t *testing.T) {
	bin := fakeCloudflared(t, `
printf '%s\n' 'INF | https://example-preview.trycloudflare.com |' >&2
exec /bin/sleep 60
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 10*time.Second)
	defer timeout()
	s := &devShare{ctx: ctx, cloudflared: bin}
	s.gateway = newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")
	checked := make(chan (<-chan struct{}), 1)
	result := make(chan error, 1)
	go func() {
		result <- s.runQuickTunnel(func(ctx context.Context, address, proof string, done <-chan struct{}) error {
			p := s.gateway.public.Load()
			if address != "https://"+p.host || proof != p.probe {
				return fmt.Errorf("bad readiness URL or proof")
			}
			checked <- done
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	var done <-chan struct{}
	select {
	case done = <-checked:
	case err := <-result:
		t.Fatalf("tunnel exited before readiness: %v", err)
	case <-ctx.Done():
		t.Fatal("fake tunnel never reached readiness")
	}
	select {
	case <-done:
		t.Fatal("tunnel process exited before cancellation")
	default:
	}
	cancel()
	select {
	case err := <-result:
		if err != context.Canceled || s.gateway.public.Load() != nil {
			t.Fatalf("cancellation failed to revoke preview: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel cleanup did not complete")
	}
	select {
	case <-done:
	default:
		t.Fatal("tunnel child was not reaped")
	}
}

func TestQuickTunnelReportsEarlyExit(t *testing.T) {
	bin := fakeCloudflared(t, "exit 7\n")
	s := &devShare{ctx: t.Context(), cloudflared: bin}
	s.gateway = newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")
	err := s.runQuickTunnel(func(context.Context, string, string, <-chan struct{}) error {
		t.Fatal("readiness checked without a URL")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exited before publishing") {
		t.Fatalf("process failure did not surface: %v", err)
	}
}

func TestQuickTunnelReadinessChecksGatewayProof(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	g.public.Store(&previewPublic{host: testPreviewHost, probe: "gateway-proof", expires: time.Now().Add(time.Hour)})
	edge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testPreviewHost
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	if tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "wrong-proof") {
		t.Fatal("accepted readiness from an unrecognized gateway")
	}
	if !tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "gateway-proof") {
		t.Fatal("rejected the gateway readiness response")
	}
}

func TestQuickTunnelReadinessNeedsNoContent(t *testing.T) {
	for _, tc := range []struct {
		status int
		ready  bool
	}{{http.StatusNoContent, true}, {http.StatusOK, false}} {
		edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Gofastr-Preview-Ready", "gateway-proof")
			w.WriteHeader(tc.status)
		}))
		got := tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "gateway-proof")
		edge.Close()
		if got != tc.ready {
			t.Errorf("status %d with the right proof: ready = %v, want %v", tc.status, got, tc.ready)
		}
	}
}

func TestQuickTunnelWaitsForTheGatewayProof(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	g.public.Store(&previewPublic{host: testPreviewHost, probe: "gateway-proof", expires: time.Now().Add(time.Hour)})
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testPreviewHost
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	if err := waitForTunnelEdge(ctx, edge.URL, "wrong-proof", make(chan struct{})); err == nil ||
		!strings.Contains(err.Error(), "not ready") {
		t.Fatalf("an edge with the wrong proof was accepted: %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := waitForTunnelEdge(ctx, edge.URL, "gateway-proof", make(chan struct{})); err != nil {
		t.Fatalf("the gateway's own proof was refused: %v", err)
	}
}
