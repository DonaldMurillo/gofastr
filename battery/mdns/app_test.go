package mdns

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

func startApp(t *testing.T, app *framework.App, addr string) string {
	t.Helper()
	app.Config.DisableSignalHandling = true
	ready := make(chan string, 1)
	app.OnReady(func(a string) { ready <- a })
	done := make(chan error, 1)
	go func() { done <- app.Start(addr) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		<-done
	})
	select {
	case a := <-ready:
		return a
	case err := <-done:
		t.Fatalf("Start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("app did not start")
	}
	return ""
}

// Registered beside a LocalCA, the battery adds its name to the
// certificate, so https://shop.local verifies against the local CA.
func TestBatteryNameJoinsTheLocalCACertificate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	b, err := New(Config{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	b.open = func() ([]conn, error) { return []conn{newFakeConn()}, nil }
	app := framework.NewApp(framework.WithTLS(framework.TLSConfig{LocalCA: &framework.LocalCAConfig{Dir: dir}}))
	app.RegisterBattery(b)
	addr := startApp(t, app, "127.0.0.1:0")
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	_, p, _ := net.SplitHostPort(addr)
	resp, err := client.Get("https://shop.local:" + p + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// On a LAN address the battery claims the name once the app is up and
// gives it up when the app shuts down; on loopback it stays silent.
func TestBatteryFollowsTheAppLifecycle(t *testing.T) {
	for _, tc := range []struct {
		addr     string
		announce bool
	}{{"0.0.0.0:0", true}, {"127.0.0.1:0", false}} {
		c := newFakeConn()
		b, err := New(Config{Name: "shop"})
		if err != nil {
			t.Fatal(err)
		}
		b.open = func() ([]conn, error) { return []conn{c}, nil }
		b.addrs = func(netip.Addr) func(int) []netip.Addr { return ourAddrs }
		app := framework.NewApp()
		app.RegisterBattery(b)
		startApp(t, app, tc.addr)
		wait := 5 * time.Second
		if !tc.announce {
			wait = 1500 * time.Millisecond
		}
		claimed := false
		for deadline := time.Now().Add(wait); time.Now().Before(deadline) && !claimed; time.Sleep(20 * time.Millisecond) {
			for _, p := range c.take() {
				claimed = claimed || parse(t, p.b).hdr.Response
			}
		}
		if claimed != tc.announce {
			t.Errorf("%s: announced %v, want %v", tc.addr, claimed, tc.announce)
			continue
		}
		if !tc.announce {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := app.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		goodbye := false
		for _, p := range c.take() {
			m := parse(t, p.b)
			goodbye = goodbye || (m.hdr.Response && len(m.answers) > 0 && m.answers[0].Header.TTL == 0)
		}
		if !goodbye {
			t.Errorf("%s: no goodbye at shutdown", tc.addr)
		}
	}
}
