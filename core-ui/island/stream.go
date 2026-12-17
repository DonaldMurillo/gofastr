package island

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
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

	sse := stream.NewSSEWriter(w)

	topics := m.admitTopics(r.Context(), pt)

	mb, cancel, err := m.connect(sessionID, m.ClientKey(r, identity))
	if err != nil {
		m.refuseStream(w, r, err)
		return
	}
	defer cancel()
	handle := m.PresenceJoin(sessionID, identity, topics)
	defer handle.Leave()
	conn, closeConn := m.openConn(UserIDFromContext(r.Context()), mb)
	defer closeConn()

	if err := sse.WriteComment("connected"); err != nil {
		return
	}

	reqCtx := r.Context()
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	go func() {
		<-reqCtx.Done()
		if reqCtx.Err() == context.Canceled {
			streamCancel()
		}
	}()

	s := &sseStream{m: m, sse: sse, mb: mb, reqCtx: reqCtx, topics: topics}
	if conn != nil && !s.hello(conn.id) {
		return
	}
	s.run(streamCtx)
}

func (m *Manager) refuseStream(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Retry-After", "1")
	i18n.HTTPErrorFor(w, r, http.StatusTooManyRequests, err)
	if err == ErrPeerStreamLimit {
		m.hintUntrustedProxy(r)
	}
}

// openConn tells the connection hooks, when installed, that a stream
// opened, and returns the func that tells them it closed.
// The stream's user is read from the request as live data's sync reads
// it, so the two always agree.
func (m *Manager) openConn(userID string, mb *mailbox) (*liveConn, func()) {
	hooks := m.connHooks.Load()
	if hooks == nil {
		return nil, func() {}
	}
	conn := &liveConn{id: newConnID(), userID: userID, mb: mb}
	hooks.open(conn)
	if hooks.close == nil {
		return conn, func() {}
	}
	return conn, func() { hooks.close(conn) }
}

// sseStream writes one connection's mailbox to its SSE response.
type sseStream struct {
	m      *Manager
	sse    *stream.SSEWriter
	mb     *mailbox
	reqCtx context.Context
	topics []string
	seq    uint64
	pace   *time.Timer
	paced  bool
}

func (s *sseStream) run(ctx context.Context) {
	heartbeat := time.NewTicker(s.m.sseHeartbeat)
	defer heartbeat.Stop()
	bound := time.NewTimer(s.m.sseStreamBound)
	defer bound.Stop()
	s.pace = time.NewTimer(time.Hour)
	s.pace.Stop()
	defer s.pace.Stop()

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
		}
	}
}

// woken flushes now, or holds a live mark for the mailbox's window. An
// island frame flushes at once even while a mark waits, cancelling the
// armed timer.
func (s *sseStream) woken() bool {
	d := s.mb.delay()
	if d > 0 {
		if !s.paced {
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

// held reports whether the viewer still holds every topic it joined.
func (s *sseStream) held() bool {
	fresh, ok := handler.RecheckPrincipal(s.reqCtx)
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

func (s *sseStream) hello(connID string) bool {
	hello, _ := json.Marshal(map[string]string{"c": connID})
	return s.write(eventFrame{liveEvent, string(hello)})
}

func (s *sseStream) flush() bool {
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

// ClientKey is the client a stream request counts under for the per-client cap: the signed-in user
// when identity names one, otherwise the caller's address.
func (m *Manager) ClientKey(r *http.Request, identity PresenceIdentity) string {
	if identity.UserID != "" {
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
