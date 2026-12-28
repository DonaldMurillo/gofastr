// Package mdns announces an app on the local network under a .local name
// over multicast DNS (RFC 6762), so other devices open it at
// http://shop.local:8080 instead of an IP address.
package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
)

// Config configures the battery.
type Config struct {
	// Name is the single label the app answers for under .local: "shop"
	// answers shop.local. A trailing ".local" is accepted. Letters,
	// digits and hyphens, up to 63. Required.
	Name string
}

// Battery answers multicast DNS queries for its name while the app runs.
type Battery struct {
	host string

	app    *framework.App
	logger *slog.Logger

	mu      sync.Mutex
	cancel  context.CancelFunc
	started chan struct{}
	resp    *responder
	stopped bool

	// open and addrs are seams for tests.
	open  func() ([]conn, error)
	addrs func(bound netip.Addr) func(ifIndex int) []netip.Addr
}

// New validates cfg and returns the battery. Register it with
// app.RegisterBattery.
func New(cfg Config) (*Battery, error) {
	label := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(cfg.Name), "."), ".local")
	if !validLabel(label) {
		return nil, fmt.Errorf("mdns: Config.Name %q must be one label of letters, digits and hyphens, such as \"shop\"", cfg.Name)
	}
	return &Battery{host: label + ".local", open: openConns, addrs: addrsFor}, nil
}

// Host is the name the battery answers for, such as "shop.local".
func (b *Battery) Host() string { return b.host }

// Name implements framework.Battery.
func (b *Battery) Name() string { return "mdns" }

// Init implements framework.Battery. It adds Host to a TLSConfig.LocalCA
// certificate, and starts answering once the app is listening.
func (b *Battery) Init(app *framework.App) error {
	b.app, b.logger = app, app.Logger()
	if tc := app.Config.TLS; tc != nil && tc.LocalCA != nil && !slices.Contains(tc.LocalCA.Hosts, b.host) {
		lc := *tc.LocalCA
		lc.Hosts = append(slices.Clone(lc.Hosts), b.host)
		t := *tc
		t.LocalCA = &lc
		app.Config.TLS = &t
	}
	app.OnReady(b.ready)
	return nil
}

// OnStart implements framework.BatteryLifecycle.
func (b *Battery) OnStart(context.Context) error { return nil }

// OnStop implements framework.BatteryLifecycle: it gives the name up so
// other devices forget it at once.
func (b *Battery) OnStop(context.Context) error {
	b.mu.Lock()
	b.stopped = true
	cancel, started := b.cancel, b.started
	b.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	<-started
	b.mu.Lock()
	r := b.resp
	b.mu.Unlock()
	if r != nil {
		r.stop()
	}
	return nil
}

func (b *Battery) ready(addr string) {
	bound, port, ok := boundAddr(addr)
	if !ok {
		b.logger.Warn("mdns: the app is not on a TCP address; not announcing", "addr", addr, "name", b.host)
		return
	}
	if bound.IsLoopback() {
		b.logger.Warn("mdns: the app listens on loopback only, so other devices cannot reach it; not announcing. Listen on 0.0.0.0 or a LAN address", "addr", addr, "name", b.host)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	b.mu.Lock()
	if b.stopped {
		// The app began shutting down while it became ready.
		b.mu.Unlock()
		cancel()
		return
	}
	b.cancel, b.started = cancel, started
	b.mu.Unlock()
	go func() {
		defer close(started)
		b.run(ctx, bound, port)
	}()
}

func (b *Battery) run(ctx context.Context, bound netip.Addr, port string) {
	defer func() {
		if v := recover(); v != nil {
			b.logger.Error("mdns: recovered a panic; not announcing", "name", b.host, "panic", textsafe.Recovered(v))
		}
	}()
	conns, err := b.open()
	if len(conns) == 0 {
		b.logger.Error("mdns: cannot listen for multicast DNS; not announcing", "name", b.host, "error", err)
		return
	}
	if err != nil {
		b.logger.Warn("mdns: announcing over one IP version only", "name", b.host, "error", err)
	}
	r := newResponder(b.host+".", conns, b.addrs(bound), b.logger)
	if err := r.start(ctx); err != nil {
		b.logStartFailure(err)
		return
	}
	b.mu.Lock()
	b.resp = r
	b.mu.Unlock()
	scheme := "http"
	if b.app.Config.TLS != nil {
		scheme = "https"
	}
	b.logger.Info("mdns: announcing the app on the local network", "url", scheme+"://"+net.JoinHostPort(b.host, port))
}

func (b *Battery) logStartFailure(err error) {
	switch {
	case errors.Is(err, ErrNameTaken):
		b.logger.Error("mdns: another device already answers for this name; pick another Config.Name", "name", b.host)
	case !errors.Is(err, context.Canceled):
		b.logger.Error("mdns: not announcing", "name", b.host, "error", err)
	}
}

// boundAddr splits a listen address; an unspecified host is returned as
// the zero Addr. The zone of a link-local bind is dropped: a record never
// carries one, so a zoned address would never match the battery's own
// records read back off the wire.
func boundAddr(addr string) (netip.Addr, string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.Addr{}, "", false
	}
	if _, err := strconv.Atoi(port); err != nil {
		return netip.Addr{}, "", false
	}
	if host == "" {
		return netip.Addr{}, port, true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, "", false
	}
	ip = ip.Unmap().WithZone("")
	if ip.IsUnspecified() {
		return netip.Addr{}, port, true
	}
	return ip, port, true
}

// addrsFor answers with the one address the app is bound to, or with the
// addresses of the interface a query came in on (every interface's when
// the platform does not say).
func addrsFor(bound netip.Addr) func(ifIndex int) []netip.Addr {
	if bound.IsValid() {
		return func(int) []netip.Addr { return []netip.Addr{bound} }
	}
	return func(ifIndex int) []netip.Addr {
		var out []netip.Addr
		for _, ifc := range multicastInterfaces() {
			if ifIndex != 0 && ifc.Index != ifIndex {
				continue
			}
			out = append(out, usableAddrs(ifc)...)
		}
		return out
	}
}

func usableAddrs(ifc net.Interface) []netip.Addr {
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		ip := p.Addr().Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}
		out = append(out, ip)
	}
	return out
}

func validLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

var (
	_ framework.Battery          = (*Battery)(nil)
	_ framework.BatteryLifecycle = (*Battery)(nil)
)
