package island

import (
	"context"
	"encoding/json"
	"log"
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

// Streams jitter liveRecheckEvery by a fifth so a replica's checks spread out.
const (
	liveRecheckEvery = 60 * time.Second
	liveRecheckSoon  = 5 * time.Second
)

func recheckDelay(base time.Duration) time.Duration {
	return base - base/10 + rand.N(base/5+1)
}

type sseStream struct {
	m       *Manager
	sse     *stream.SSEWriter
	mb      *mailbox
	reqCtx  context.Context
	topics  []string
	tenant  string        // the tenant it connected in, part of its ClientKey
	conn    liveseam.Conn // the stream's channel memberships, nil without live data
	seq     uint64
	pace    *time.Timer
	paced   bool
	retryAt time.Time
	checks  chan checkEnd // a check under way reports here
}

type checkEnd uint8

const (
	checkDone   checkEnd = iota // it ran
	checkPutOff                 // the budget ran out or a join gave no answer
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
	periodic := time.NewTimer(recheckDelay(s.m.recheckEvery))
	defer periodic.Stop()
	if s.conn == nil {
		periodic.Stop()
	}
	retry, budget := time.NewTimer(time.Hour), time.NewTimer(time.Hour)
	retry.Stop()
	budget.Stop()
	defer retry.Stop()
	defer budget.Stop()
	// A check outliving the stream reports into the buffer and exits.
	s.checks = make(chan checkEnd, 1)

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
		case <-budget.C:
			s.mb.retryBudget()
		case <-retry.C:
			s.retryDue()
		case end := <-s.checks:
			ok = s.checkEnded(end, periodic, retry, budget)
		}
	}
}

func (s *sseStream) retryDue() {
	s.retryAt = time.Time{}
	s.mb.retryCheck()
}

func (s *sseStream) checkEnded(end checkEnd, periodic, retry, budget *time.Timer) bool {
	if end == checkFailed {
		return false
	}
	wasPeriodic, putOff := s.mb.checked(end == checkDone)
	if wasPeriodic {
		periodic.Reset(recheckDelay(s.m.recheckEvery))
	}
	if putOff == nil {
		return true
	}
	delay := recheckDelay(putOff.retryDelay(s.m.recheckSoon))
	if putOff.tick {
		budget.Reset(delay)
	} else if at := time.Now().Add(delay); s.retryAt.IsZero() || at.Before(s.retryAt) {
		s.retryAt = at
		retry.Reset(time.Until(at))
	}
	return true
}

func (c *liveCheck) retryDelay(base time.Duration) time.Duration {
	if c.backoff == 0 {
		return base
	}
	return min(base<<c.backoff, liveRecheckEvery)
}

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

const liveRecheckBound = 10 * time.Second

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

func (s *sseStream) refresh() (context.Context, bool) {
	fresh, ok := handler.RecheckPrincipal(s.reqCtx)
	if !ok || handler.GetTenantID(fresh) != s.tenant || s.conn != nil && !admittedAs(s.conn, fresh) {
		return nil, false
	}
	return fresh, true
}

func admittedAs(conn liveseam.Conn, fresh context.Context) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("island: live identity check panic: %s\n%s", textsafe.Recovered(r), debug.Stack())
			ok = false
		}
	}()
	return conn.AdmittedAs(fresh)
}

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
	m.proxyHint.Warn("island: the per-client SSE stream cap refused a stream from a private address, so every visitor behind an unlisted proxy shares its budget",
		"peer", ip.String(), "cap", m.caps.perPeer)
}

func (m *Manager) trustedFor(r *http.Request) clientip.Proxies {
	if m.proxiesSet {
		return m.proxies
	}
	return clientip.TrustedFrom(r.Context())
}

// ClientKey is the key a stream request counts under for the per-client cap and the live join rate.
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
