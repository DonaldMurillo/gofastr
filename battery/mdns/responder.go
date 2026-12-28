package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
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
	// readBackoff spaces out reads after a socket error, so a failing
	// socket does not spin.
	readBackoff = 100 * time.Millisecond
)

// ErrNameTaken is the error Start returns when another host answers for
// the name while it is being probed.
var ErrNameTaken = errors.New("mdns: another device on the network already answers for this name")

// errNoProbe is start's error when a round of probing sent nothing.
var errNoProbe = errors.New("mdns: a probe could not be sent, so a device that already holds the name might not be noticed")

// responder answers for one name on a set of multicast sockets.
type responder struct {
	name   string
	conns  []conn
	addrs  func(ifIndex int) []netip.Addr
	logger *slog.Logger

	// interval scales every RFC timing, for tests.
	interval   time.Duration
	hostAddrs  func() []netip.Addr
	hostMu     sync.Mutex
	hostCached []netip.Addr
	hostAt     time.Time

	// held orders claiming, every send that asserts the name, and the
	// goodbye, so nothing that asserts the name goes out after it.
	held    sync.Mutex
	claimed atomic.Bool
	probing atomic.Bool
	// multicastAt is when the responder last multicast its records, in
	// UnixNano.
	multicastAt atomic.Int64
	conflict    chan struct{}
	done        chan struct{}
	once        sync.Once
	wg          sync.WaitGroup
	stopOnce    sync.Once
}

func newResponder(name string, conns []conn, addrs func(int) []netip.Addr, logger *slog.Logger) *responder {
	return &responder{
		name:      name,
		conns:     conns,
		addrs:     addrs,
		hostAddrs: func() []netip.Addr { return addrsFor(netip.Addr{})(0) },
		logger:    logger,
		interval:  probeInterval,
		conflict:  make(chan struct{}),
		done:      make(chan struct{}),
	}
}

// start listens, probes for the name, and announces it. It returns
// ErrNameTaken, after closing the sockets, when another host holds the
// name.
func (r *responder) start(ctx context.Context) error {
	// Warm host addresses before the probe clock starts so slow OS interface
	// queries (e.g. Windows GetAdaptersAddresses) cannot stall serve past the
	// probe window and miss a conflict.
	r.machineAddrs()
	r.probing.Store(true)
	for _, c := range r.conns {
		r.wg.Go(func() { r.serve(c) })
	}
	if err := r.probe(ctx); err != nil {
		r.closeAll()
		return err
	}
	if !r.claim() {
		r.closeAll()
		return ErrNameTaken
	}
	r.whileClaimed(func() { r.announce(hostTTL) })
	r.wg.Go(func() {
		defer r.recoverPanic("announce")
		select {
		case <-r.done:
		case <-time.After(r.interval * (announceGap / probeInterval)):
			r.whileClaimed(func() { r.announce(hostTTL) })
		}
	})
	return nil
}

// claim takes the name once probing is over, unless a conflict came in
// while it ended.
func (r *responder) claim() bool {
	r.held.Lock()
	defer r.held.Unlock()
	r.claimed.Store(true)
	r.probing.Store(false)
	select {
	case <-r.conflict:
		r.claimed.Store(false)
		return false
	default:
		return true
	}
}

// whileClaimed runs send if the name is still claimed, and keeps stop
// and yield from giving it up until send returns.
func (r *responder) whileClaimed(send func()) {
	r.held.Lock()
	defer r.held.Unlock()
	if r.claimed.Load() {
		send()
	}
}

// probe sends the three probes, failing with errNoProbe when one round
// gets no probe out on any interface.
func (r *responder) probe(ctx context.Context) error {
	for range probes {
		if r.sendProbes() == 0 {
			return errNoProbe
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

// sendProbes sends one probe out of every joined interface and returns
// how many left.
func (r *responder) sendProbes() int {
	sent := 0
	for _, c := range r.conns {
		for _, ifc := range c.joined() {
			if msg := probe(records{name: r.name, addr: r.addrs(ifc.Index)}); msg != nil && r.sendOrWarn(c, msg, ifc) {
				sent++
			}
		}
	}
	return sent
}

// sendOrWarn sends a probe, warning when it cannot: a probe that never
// leaves cannot find a device that already holds the name.
func (r *responder) sendOrWarn(c conn, msg []byte, ifc net.Interface) bool {
	if err := c.send(msg, ifc.Index, c.group()); err != nil {
		r.logger.Warn("mdns: probe failed; a device that already holds the name may not be noticed", "interface", ifc.Name, "error", err)
		return false
	}
	return true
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
				continue
			}
			r.multicastAt.Store(time.Now().UnixNano())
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
			select {
			case <-r.done:
				return
			case <-time.After(readBackoff):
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

// handle ignores a packet from a sender not on the link it came in on
// (ifIndex 0), as RFC 6762 section 11 asks: answering would reflect
// traffic off the network, and a forged conflict could keep the name.
func (r *responder) handle(c conn, msg []byte, ifIndex int, src *net.UDPAddr) {
	if ifIndex == 0 {
		return
	}
	if r.contested(msg, ifIndex) {
		r.yield()
		return
	}
	if r.probing.Load() || !r.claimed.Load() || src == nil {
		return
	}
	legacy := src.Port != port
	out, unicast := reply(msg, legacy, records{name: r.name, addr: r.addrs(ifIndex)})
	if out == nil {
		return
	}
	dst := c.group()
	if legacy || unicast && r.multicastRecently() {
		dst = src
	}
	r.whileClaimed(func() {
		if err := c.send(out, ifIndex, dst); err != nil {
			r.logger.Debug("mdns: reply failed", "error", err)
			return
		}
		if dst == c.group() {
			r.multicastAt.Store(time.Now().UnixNano())
		}
	})
}

// multicastRecently reports whether the records went out by multicast
// within a quarter of their TTL, so a QU question can be answered by
// unicast (RFC 6762 section 5.4).
func (r *responder) multicastRecently() bool {
	return time.Since(time.Unix(0, r.multicastAt.Load())) < hostTTL*time.Second/4
}

// contested reports whether msg shows another device holding the name
// with other addresses (RFC 6762 section 9), or, while this responder
// probes, probing for it with addresses that win the tie-break (section
// 8.2). Records that carry this machine's own addresses, its own packets
// looped back among them, contest nothing.
func (r *responder) contested(msg []byte, ifIndex int) bool {
	h, ok := hear(msg, r.name)
	if !ok {
		return false
	}
	if h.response {
		return !r.allMine(h.claimed)
	}
	return r.probing.Load() && !r.allMine(h.proposed) && rank(r.addrs(ifIndex), h.proposed) < 0
}

// yield gives the name way: a probe in progress fails, and a claimed name
// stops being answered for.
func (r *responder) yield() {
	r.held.Lock()
	defer r.held.Unlock()
	r.once.Do(func() { close(r.conflict) })
	if !r.probing.Load() && r.claimed.Swap(false) {
		r.logger.Error("mdns: another device now answers for the name; this app stopped answering for it. Pick another Config.Name.", "name", r.name)
	}
}

const hostAddrsTTL = 5 * time.Second

func (r *responder) machineAddrs() []netip.Addr {
	r.hostMu.Lock()
	defer r.hostMu.Unlock()
	if !r.hostAt.IsZero() && time.Since(r.hostAt) < hostAddrsTTL {
		return r.hostCached
	}
	fn := r.hostAddrs
	if fn == nil {
		fn = func() []netip.Addr { return addrsFor(netip.Addr{})(0) }
	}
	r.hostCached = fn()
	r.hostAt = time.Now()
	return r.hostCached
}

// allMine reports whether every address is one this machine holds.
func (r *responder) allMine(addrs []netip.Addr) bool {
	own := r.addrs(0)
	if allIn(addrs, own) {
		return true
	}
	return allIn(addrs, slices.Concat(own, r.machineAddrs()))
}

func allIn(addrs, allowed []netip.Addr) bool {
	for _, a := range addrs {
		if !slices.Contains(allowed, a) {
			return false
		}
	}
	return true
}

// stop gives the name up (TTL 0 announcements) and closes the sockets.
func (r *responder) stop() {
	r.stopOnce.Do(func() {
		close(r.done)
		r.held.Lock()
		if r.claimed.Swap(false) {
			r.announce(0)
		}
		r.held.Unlock()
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
