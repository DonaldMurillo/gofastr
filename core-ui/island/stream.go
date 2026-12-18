package island

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type ssePayload struct {
	Island string `json:"island"`
	HTML   string `json:"html"`
}

const maxSessionIDLen = 256

// ServeSSE is an http.HandlerFunc that streams island updates to a client.
func (m *Manager) ServeSSE(w http.ResponseWriter, r *http.Request) {
	m.ServeSSEWithPresence(w, r, PresenceIdentity{}, PresenceTopics{})
}

// ServeSSEWithPresence streams island updates AND registers the connection on one or more presence
// topics for the duration of the SSE stream.
func (m *Manager) ServeSSEWithPresence(w http.ResponseWriter, r *http.Request, identity PresenceIdentity, pt PresenceTopics) {
	sessionID := r.URL.Query().Get("session")
	if sessionID == "" {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonSessionMissing)
		return
	}
	if len(sessionID) > maxSessionIDLen {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonSessionTooLong)
		return
	}
	hooks := m.liveHooks.Load()
	client := m.ClientKey(r, identity)
	if !m.liveQueryAllowed(w, r, hooks, client) {
		return
	}

	sse := stream.NewSSEWriter(w)

	topics := m.admitTopics(r.Context(), pt)

	mb, cancel, err := m.connect(sessionID, client)
	if err != nil {
		m.refuseStream(w, r, err)
		return
	}
	defer cancel()
	handle := m.PresenceJoin(sessionID, identity, topics)
	defer handle.Leave()

	if err := sse.WriteComment("connected"); err != nil {
		return
	}

	reqCtx := r.Context()
	s := &sseStream{m: m, sse: sse, mb: mb, reqCtx: reqCtx, topics: topics, tenant: handler.GetTenantID(reqCtx)}
	if hooks != nil && hooks.Admit != nil {
		conn, ready := hooks.Admit(reqCtx, r.URL.Query(), mb)
		if conn != nil {
			defer conn.Close()
			s.conn = conn
		}
		if ready != "" && !s.write(eventFrame{liveEvent, ready}) {
			return
		}
	}

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	go func() {
		<-reqCtx.Done()
		if reqCtx.Err() == context.Canceled {
			streamCancel()
		}
	}()
	s.run(streamCtx)
}

// liveQueryAllowed refuses, before the stream takes a seat, a malformed
// live query with 400 and one past its client's join rate with 429.
func (m *Manager) liveQueryAllowed(w http.ResponseWriter, r *http.Request, hooks *liveseam.Hooks, client string) bool {
	if hooks == nil {
		return true
	}
	q := r.URL.Query()
	if hooks.Check != nil && hooks.Check(q) != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonLiveQuery)
		return false
	}
	if hooks.Limit != nil {
		if err := hooks.Limit(client, q); err != nil {
			m.refuseStream(w, r, err)
			return false
		}
	}
	return true
}

func (m *Manager) refuseStream(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Retry-After", "1")
	i18n.HTTPErrorFor(w, r, http.StatusTooManyRequests, err)
	if err == ErrPeerStreamLimit {
		m.hintUntrustedProxy(r)
	}
}

// liveRecheckEvery is how often a stream reruns the join of every channel
// it holds; each stream draws its own delay within a fifth of it, so the
// streams of one replica spread their checks out. liveRecheckSoon is the
// wait after the join budget put a periodic or reset check off.
const (
	liveRecheckEvery = 60 * time.Second
	liveRecheckSoon  = 5 * time.Second
)

func recheckDelay(base time.Duration) time.Duration {
	return base - base/10 + rand.N(base/5+1)
}

// sseStream writes one connection's mailbox to its SSE response.
type sseStream struct {
	m      *Manager
	sse    *stream.SSEWriter
	mb     *mailbox
	reqCtx context.Context
	topics []string
	tenant string        // the tenant it connected in, part of its ClientKey
	conn   liveseam.Conn // the stream's channel memberships, nil without live data
	seq    uint64
	pace   *time.Timer
	paced  bool
	checks chan checkEnd // a check under way reports here
}

// checkEnd is how a check under way ended.
type checkEnd uint8

const (
	checkDone   checkEnd = iota // it ran
	checkPutOff                 // the join budget put it off
	checkFailed                 // it panicked: the stream closes, sending nothing it held
)

func (s *sseStream) run(ctx context.Context) {
	heartbeat := time.NewTicker(s.m.sseHeartbeat)
	defer heartbeat.Stop()
	bound := time.NewTimer(s.m.sseStreamBound)
	defer bound.Stop()
	s.pace = time.NewTimer(time.Hour)
	s.pace.Stop()
	defer s.pace.Stop()
	// periodic is the next periodic check of every address; retry is the
	// short wait after the join budget put a check off. Each moves only
	// when its own check ends, never for a check of other addresses.
	periodic := time.NewTimer(recheckDelay(s.m.recheckEvery))
	defer periodic.Stop()
	if s.conn == nil {
		periodic.Stop()
	}
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	defer retry.Stop()
	s.checks = make(chan checkEnd, 1)
	// A check still running when the stream ends finishes on its own
	// deadline and reports to the buffered channel nobody reads.

	for ok := true; ok; {
		select {
		case <-ctx.Done():
			return
		case <-bound.C:
			return
		case <-s.mb.wake:
			ok = s.woken()
		case <-s.pace.C:
			s.paced = false
			ok = s.flush()
		case <-heartbeat.C:
			ok = s.ping()
		case <-periodic.C:
			s.mb.tickCheck()
		case <-retry.C:
			s.mb.retryCheck()
		case end := <-s.checks:
			ok = s.checkEnded(end, periodic, retry)
		}
	}
}

// checkEnded takes the end of the check under way to the mailbox and
// moves the timer that check's end schedules. False when the check
// failed: the stream then closes without draining what it held.
func (s *sseStream) checkEnded(end checkEnd, periodic, retry *time.Timer) bool {
	if end == checkFailed {
		return false
	}
	wasPeriodic, putOff := s.mb.checked(end == checkDone)
	if wasPeriodic {
		periodic.Reset(recheckDelay(s.m.recheckEvery))
	}
	if putOff {
		retry.Reset(recheckDelay(s.m.recheckSoon))
	}
	return true
}

// woken starts an owed check, then flushes now or holds live work for the
// mailbox's window. An island frame flushes at once even while a bump
// waits, cancelling the armed timer.
func (s *sseStream) woken() bool {
	if !s.startCheck() {
		return false
	}
	d := s.mb.delay()
	if d > 0 {
		if !s.paced && d < time.Hour {
			s.pace.Reset(d)
			s.paced = true
		}
		return true
	}
	if s.paced {
		s.pace.Stop()
		s.paced = false
	}
	return s.flush()
}

// startCheck runs the check the mailbox owes off the writer goroutine,
// as the viewer the principal check last confirmed; work for the
// addresses it covers waits for it. False when the viewer is gone.
func (s *sseStream) startCheck() bool {
	if s.conn == nil {
		return true
	}
	c := s.mb.startCheck()
	if c == nil {
		return true
	}
	fresh, ok := s.refresh()
	if !ok {
		return false
	}
	var addrs []string
	if !c.all {
		addrs = make([]string, 0, len(c.addrs))
		for a := range c.addrs {
			addrs = append(addrs, a)
		}
	}
	conn, tick, checks := s.conn, c.tick, s.checks
	go func() { checks <- runRecheck(fresh, conn, addrs, tick) }()
	return true
}

// liveRecheckBound caps one check: the hub bounds its own joins well
// inside it, so it only stops a Conn that never returns.
const liveRecheckBound = 10 * time.Second

// runRecheck runs one check on a context detached from the request but
// bounded, and reports a panicking check as failed, which loses the
// stream.
func runRecheck(fresh context.Context, conn liveseam.Conn, addrs []string, tick bool) (end checkEnd) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("island: live recheck panic: %s\n%s", textsafe.Recovered(r), debug.Stack())
			end = checkFailed
		}
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(fresh), liveRecheckBound)
	defer cancel()
	if !conn.Recheck(ctx, addrs, tick) {
		return checkPutOff
	}
	return checkDone
}

// refresh is the request context as the principal check sees it now,
// false when the viewer is gone, when the tenant is no longer the one
// the stream connected in (its seat and join rate count under that
// tenant's ClientKey), or, on a stream with live data, when the viewer
// is no longer the one admission ran as: its memberships belong to that
// pair, so only a new stream may follow the new one.
func (s *sseStream) refresh() (context.Context, bool) {
	fresh, ok := handler.RecheckPrincipal(s.reqCtx)
	if !ok || handler.GetTenantID(fresh) != s.tenant || s.conn != nil && !admittedAs(s.conn, fresh) {
		return nil, false
	}
	return fresh, true
}

// admittedAs asks conn whether fresh runs as the viewer and tenant it was
// admitted as; a panic, from the app's user type, is a no.
func admittedAs(conn liveseam.Conn, fresh context.Context) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("island: live identity check panic: %s\n%s", textsafe.Recovered(r), debug.Stack())
			ok = false
		}
	}()
	return conn.AdmittedAs(fresh)
}

// held reports whether the viewer still holds every topic it joined.
func (s *sseStream) held() bool {
	fresh, ok := s.refresh()
	if !ok {
		return false
	}
	m := s.m
	return len(m.filterAuthorizedTopics(fresh, s.topics)) == len(s.topics)
}

func (s *sseStream) write(f eventFrame) bool {
	s.seq++
	s.sse.SetID(strconv.FormatUint(s.seq, 10))
	return s.sse.WriteEvent(f.event, f.data) == nil
}

func (s *sseStream) flush() bool {
	if !s.startCheck() {
		return false
	}
	frames := s.mb.drain()
	if len(frames) == 0 {
		return true
	}
	if !s.held() {
		return false
	}
	for _, f := range frames {
		if !s.write(f) {
			return false
		}
	}
	// Work a check held may be ready by now.
	if d := s.mb.delay(); d == 0 {
		s.mb.signal()
	}
	return true
}

func (s *sseStream) ping() bool {
	return s.held() && s.sse.WriteComment("ping") == nil
}

func islandJSON(id, html string) string {
	data, _ := json.Marshal(ssePayload{Island: id, HTML: html})
	return string(data)
}

// ConnectSession establishes one SSE subscriber on the session's stream for the client peer (its
// ClientKey), returning this connection's private update channel, its cancel, and an error when the
// concurrent-stream caps refuse the connect (see WithStreamCaps and WithPeerStreamCap).
func (m *Manager) ConnectSession(sessionID, peer string) (<-chan IslandUpdate, func(), error) {
	return m.subscribeChan(sessionID, peer)
}

func (m *Manager) hintUntrustedProxy(r *http.Request) {
	ip := clientip.ParseHop(r.RemoteAddr)
	if !m.trustedFor(r).Empty() || ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return
	}
	m.proxyHint.Do(func() {
		slog.Default().Warn("island: the per-client SSE stream cap refused a stream from a private address; behind a reverse proxy, list it in AppConfig.TrustedProxies or uihost.WithTrustedProxies or every visitor shares its budget",
			"peer", ip.String(), "cap", m.caps.perPeer)
	})
}

func (m *Manager) trustedFor(r *http.Request) clientip.Proxies {
	if m.proxiesSet {
		return m.proxies
	}
	return clientip.TrustedFrom(r.Context())
}

// ClientKey is the client a stream request counts under for the per-client cap and the live
// admission rate: the signed-in user of the request's tenant when identity names one, otherwise
// the caller's address in every tenant.
func (m *Manager) ClientKey(r *http.Request, identity PresenceIdentity) string {
	if identity.UserID != "" {
		if tnt := handler.GetTenantID(r.Context()); tnt != "" {
			return "user:" + strconv.Quote(tnt) + ":" + identity.UserID
		}
		return "user:" + identity.UserID
	}
	ip := clientip.ParseHop(r.RemoteAddr)
	if proxies := m.trustedFor(r); ip != nil && proxies.Contains(ip) {
		if fwd, ok := clientip.Forwarded(r.Header, proxies); ok {
			ip = fwd
		}
	}
	switch {
	case ip == nil:
		return "peer:" + r.RemoteAddr
	case ip.To4() != nil:
		return "ip:" + ip.String() // a v4-mapped v6 address prints as v4
	default:
		return "ip:" + ip.Mask(net.CIDRMask(64, 128)).String()
	}
}
