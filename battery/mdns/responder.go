package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// RFC 6762 section 8 timings.
const (
	probeInterval = 250 * time.Millisecond
	probes        = 3
	announceGap   = time.Second
)

// ErrNameTaken is the error Start returns when another host answers for
// the name while it is being probed.
var ErrNameTaken = errors.New("mdns: another device on the network already answers for this name")

// responder answers for one name on a set of multicast sockets.
type responder struct {
	name   string
	conns  []conn
	addrs  func(ifIndex int) []netip.Addr
	logger *slog.Logger

	// interval scales every RFC timing, for tests.
	interval time.Duration

	claimed  atomic.Bool
	probing  atomic.Bool
	conflict chan struct{}
	done     chan struct{}
	once     sync.Once
	wg       sync.WaitGroup
	stopOnce sync.Once
}

func newResponder(name string, conns []conn, addrs func(int) []netip.Addr, logger *slog.Logger) *responder {
	return &responder{name: name, conns: conns, addrs: addrs, logger: logger, interval: probeInterval, conflict: make(chan struct{}), done: make(chan struct{})}
}

// start listens, probes for the name, and announces it. It returns
// ErrNameTaken, after closing the sockets, when another host holds the
// name.
func (r *responder) start(ctx context.Context) error {
	r.probing.Store(true)
	for _, c := range r.conns {
		r.wg.Go(func() { r.serve(c) })
	}
	if err := r.probe(ctx); err != nil {
		r.closeAll()
		return err
	}
	r.probing.Store(false)
	r.claimed.Store(true)
	r.announce(hostTTL)
	r.wg.Go(func() {
		defer r.recoverPanic("announce")
		select {
		case <-r.done:
		case <-time.After(r.interval * (announceGap / probeInterval)):
			if r.claimed.Load() {
				r.announce(hostTTL)
			}
		}
	})
	return nil
}

func (r *responder) probe(ctx context.Context) error {
	for range probes {
		for _, c := range r.conns {
			for _, ifc := range c.joined() {
				if msg := probe(records{name: r.name, addr: r.addrs(ifc.Index)}); msg != nil {
					_ = c.send(msg, ifc.Index, c.group())
				}
			}
		}
		select {
		case <-r.conflict:
			return ErrNameTaken
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.interval):
		}
	}
	select {
	case <-r.conflict:
		return ErrNameTaken
	default:
		return nil
	}
}

func (r *responder) announce(ttl uint32) {
	for _, c := range r.conns {
		for _, ifc := range c.joined() {
			addrs := r.addrs(ifc.Index)
			if len(addrs) == 0 {
				continue
			}
			if err := c.send(announcement(records{name: r.name, addr: addrs}, ttl), ifc.Index, c.group()); err != nil {
				r.logger.Debug("mdns: announce failed", "interface", ifc.Name, "error", err)
			}
		}
	}
}

func (r *responder) serve(c conn) {
	defer r.recoverPanic("read")
	buf := make([]byte, 9000)
	for {
		n, ifIndex, src, err := c.read(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		r.handleSafe(c, buf[:n], ifIndex, src)
	}
}

// handleSafe is handle with a recover, so one bad packet ends neither the
// read loop nor the app.
func (r *responder) handleSafe(c conn, msg []byte, ifIndex int, src *net.UDPAddr) {
	defer r.recoverPanic("packet")
	r.handle(c, msg, ifIndex, src)
}

func (r *responder) recoverPanic(where string) {
	if v := recover(); v != nil {
		r.logger.Error("mdns: recovered a panic", "in", where, "panic", textsafe.Recovered(v))
	}
}

func (r *responder) handle(c conn, msg []byte, ifIndex int, src *net.UDPAddr) {
	if r.probing.Load() {
		if claims(msg, r.name) {
			r.once.Do(func() { close(r.conflict) })
		}
		return
	}
	if !r.claimed.Load() || src == nil {
		return
	}
	legacy := src.Port != port
	out := reply(msg, legacy, records{name: r.name, addr: r.addrs(ifIndex)})
	if out == nil {
		return
	}
	dst := c.group()
	if legacy {
		dst = src
	}
	if err := c.send(out, ifIndex, dst); err != nil {
		r.logger.Debug("mdns: reply failed", "error", err)
	}
}

// stop gives the name up (TTL 0 announcements) and closes the sockets.
func (r *responder) stop() {
	r.stopOnce.Do(func() {
		close(r.done)
		if r.claimed.Swap(false) {
			r.announce(0)
		}
		r.closeAll()
	})
}

func (r *responder) closeAll() {
	var errs []error
	for _, c := range r.conns {
		if err := c.close(); err != nil {
			errs = append(errs, err)
		}
	}
	r.wg.Wait()
	if len(errs) > 0 {
		r.logger.Debug("mdns: close", "error", fmt.Sprint(errors.Join(errs...)))
	}
}
