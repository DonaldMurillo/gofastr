package rtc

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

type wireEnvelope struct {
	Type     string          `json:"type"`
	Sequence uint64          `json:"sequence"`
	Payload  json.RawMessage `json:"payload"`
}

var (
	errClosed              = errors.New("ws client: server closed the connection")
	testReasonNo           = i18n.Define("rtc_test.no", "no")
	testReasonSessionEnded = i18n.Define("rtc_test.session_ended", "session ended")
	testReasonNoSession    = i18n.Define("rtc_test.no_session", "no session")
)

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func mustPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		msg, ok := r.(string)
		mustIf(t, r == nil || !ok || !strings.HasPrefix(msg, "rtc:"),
			"%s: panic = %#v, want an \"rtc:\"-prefixed message", what, r)
	}()
	fn()
}

func expectHTTPStatus(t *testing.T, url string, want int) {
	t.Helper()
	res, err := http.Get(url)
	mustNoErr(t, err)
	res.Body.Close()
	mustIf(t, res.StatusCode != want, "GET %s: got %d, want %d", url, res.StatusCode, want)
}

type wsClient struct {
	closeCode uint16
	t         *testing.T
	conn      net.Conn
	br        *bufio.Reader
	mu        sync.Mutex
}

func wsDial(t *testing.T, url string) *wsClient {
	t.Helper()
	c, err := wsConnect(url)
	mustIf(t, err != nil, "ws dial %s: %v", url, err)
	c.t = t
	return c
}

func wsTryDial(url string) (*wsClient, bool) {
	c, err := wsConnect(url)
	return c, err == nil
}

func readWSResponseHeaders(br *bufio.Reader) error {
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, "101") {
		return fmt.Errorf("expected 101, got %q err %v", status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return fmt.Errorf("headers: %w", err)
		}
		if line == "\r\n" {
			return nil
		}
	}
}

func wsConnect(url string) (*wsClient, error) {
	host, p, ok := strings.Cut(url, "/ws/")
	if !ok {
		return nil, fmt.Errorf("url %s must contain /ws/", url)
	}
	addr := strings.TrimPrefix(host, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*wsClient, error) { conn.Close(); return nil, err }
	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		return fail(fmt.Errorf("key: %w", err))
	}
	req := "GET /ws/" + p + " HTTP/1.1\r\nHost: " + addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " +
		base64.StdEncoding.EncodeToString(keyBytes[:]) + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return fail(fmt.Errorf("write: %w", err))
	}
	c := &wsClient{conn: conn, br: bufio.NewReader(conn)}
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := readWSResponseHeaders(c.br); err != nil {
		return fail(err)
	}
	_ = c.conn.SetReadDeadline(time.Time{})
	return c, nil
}

func (c *wsClient) writeFrame(opcode byte, payload []byte) {
	mustIf(c.t, c.tryWriteFrame(opcode, payload) != nil, "ws write failed")
}

func (c *wsClient) tryWriteFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return fmt.Errorf("mask: %w", err)
	}
	header := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, byte(0x80|n))
	case n <= 0xffff:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(append(header, 0x80|127), ext[:]...)
	}
	header = append(header, mask[:]...)
	masked := make([]byte, n)
	for i := range n {
		masked[i] = payload[i] ^ mask[i%4]
	}
	_, err := c.conn.Write(append(header, masked...))
	return err
}

func (c *wsClient) trySend(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.tryWriteFrame(0x1, data)
}

func (c *wsClient) send(v any) {
	data, err := json.Marshal(v)
	mustIf(c.t, err != nil, "ws send: %v", err)
	c.writeFrame(0x1, data)
}

func (c *wsClient) sendSignal(to, typ string, data any) {
	c.send(map[string]any{"kind": "signal", "to": to, "type": typ, "data": data})
}

func (c *wsClient) sendStatus(data any) {
	c.send(map[string]any{"kind": "status", "data": data})
}

func readFrameLength(br *bufio.Reader, b byte) (int, error) {
	length := int(b & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, err
		}
		return int(binary.BigEndian.Uint16(ext[:])), nil
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, err
		}
		return int(binary.BigEndian.Uint64(ext[:])), nil
	default:
		return length, nil
	}
}

func readFramePayload(br *bufio.Reader, length int, masked bool) ([]byte, error) {
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, nil
}

func (c *wsClient) recv(timeout time.Duration) ([]byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return nil, err
		}
		length, err := readFrameLength(c.br, hdr[1])
		if err != nil {
			return nil, err
		}
		payload, err := readFramePayload(c.br, length, hdr[1]&0x80 != 0)
		if err != nil {
			return nil, err
		}
		switch hdr[0] & 0x0f {
		case 0x1, 0x2:
			return payload, nil
		case 0x8:
			if len(payload) >= 2 {
				c.closeCode = binary.BigEndian.Uint16(payload[:2])
			}
			return nil, errClosed
		case 0x9:
			c.writeFrame(0xA, payload)
		}
	}
}

func (c *wsClient) recvEnv(timeout time.Duration) (wireEnvelope, error) {
	var env wireEnvelope
	data, err := c.recv(timeout)
	if err != nil {
		return env, err
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return env, fmt.Errorf("ws recv: %w (%s)", err, data)
	}
	return env, nil
}

func (c *wsClient) expectEnv(t *testing.T, typ string) wireEnvelope {
	t.Helper()
	env, err := c.recvEnv(5 * time.Second)
	mustIf(t, err != nil, "expected %s envelope: %v", typ, err)
	mustIf(t, env.Type != typ, "expected %s envelope, got %s (%s)", typ, env.Type, env.Payload)
	return env
}

func (c *wsClient) expectLeave(t *testing.T, id string) wireEnvelope {
	t.Helper()
	env := c.expectEnv(t, "leave")
	var lp leavePayload
	mustIf(t, json.Unmarshal(env.Payload, &lp) != nil || lp.ID != id, "leave envelope = %s, want %s", env.Payload, id)
	return env
}

func (c *wsClient) expectJoin(t *testing.T, id string) (wireEnvelope, PeerInfo) {
	t.Helper()
	env := c.expectEnv(t, "join")
	var jp PeerInfo
	mustIf(t, json.Unmarshal(env.Payload, &jp) != nil || jp.ID != id, "join envelope = %s, want %s", env.Payload, id)
	return env, jp
}

func (c *wsClient) expectStatus(t *testing.T, id string) statusPayload {
	t.Helper()
	env := c.expectEnv(t, "status")
	var sp statusPayload
	mustIf(t, json.Unmarshal(env.Payload, &sp) != nil || sp.ID != id, "status envelope = %s, want %s", env.Payload, id)
	return sp
}

func (c *wsClient) expectSignal(t *testing.T, from, to, typ string) signalPayload {
	t.Helper()
	env := c.expectEnv(t, "signal")
	var sig signalPayload
	mustIf(t, json.Unmarshal(env.Payload, &sig) != nil || sig.From != from || sig.To != to || sig.Type != typ,
		"signal envelope = %s, want from=%s to=%s type=%s", env.Payload, from, to, typ)
	return sig
}

func (c *wsClient) expectSilence(t *testing.T, d time.Duration) {
	t.Helper()
	env, err := c.recvEnv(d)
	mustIf(t, err == nil, "expected silence, got %s envelope (%s)", env.Type, env.Payload)
	mustIf(t, !isTimeout(err), "expected silence on open socket, but socket died: %v", err)
}

func (c *wsClient) expectClosed(t *testing.T, d time.Duration) {
	t.Helper()
	_, closed := closedWithin(c, d)
	mustIf(t, !closed, "socket never received close frame within %v", d)
}

func (c *wsClient) alive(d time.Duration) bool {
	_, err := c.recv(d)
	return err == nil || isTimeout(err)
}

func (c *wsClient) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.Close()
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func closedWithin(c *wsClient, d time.Duration) (uint16, bool) {
	deadline := time.Now().Add(d)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return 0, false
		}
		_, err := c.recv(left)
		if errors.Is(err, errClosed) {
			return c.closeCode, true
		}
		if err != nil {
			return 0, false
		}
	}
}

func waitSocketClosed(b *wsClient, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := b.recv(time.Until(deadline)); err != nil {
			return errors.Is(err, errClosed) || !isTimeout(err)
		}
	}
	return false
}

func collectEnvs(c *wsClient, d time.Duration) []wireEnvelope {
	var out []wireEnvelope
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		env, err := c.recvEnv(time.Until(deadline))
		if err != nil {
			return out
		}
		out = append(out, env)
	}
	return out
}

func joinLeaveCounts(t *testing.T, envs []wireEnvelope) (joins, leaves map[string]int) {
	t.Helper()
	joins, leaves = map[string]int{}, map[string]int{}
	for _, env := range envs {
		switch env.Type {
		case "join":
			var p PeerInfo
			mustNoErr(t, json.Unmarshal(env.Payload, &p))
			joins[p.ID]++
		case "leave":
			var l leavePayload
			mustNoErr(t, json.Unmarshal(env.Payload, &l))
			leaves[l.ID]++
		}
	}
	return joins, leaves
}

func nextLeave(t *testing.T, c *wsClient) string {
	t.Helper()
	for {
		env, err := c.recvEnv(3 * time.Second)
		if err != nil {
			return ""
		}
		if _, leaves := joinLeaveCounts(t, []wireEnvelope{env}); len(leaves) > 0 {
			return slices.Sorted(maps.Keys(leaves))[0]
		}
	}
}

func decodeSnapshot(t *testing.T, env wireEnvelope) roomSnapshot {
	t.Helper()
	var view roomSnapshot
	mustNoErr(t, json.Unmarshal(env.Payload, &view))
	return view
}

func serveJoin(s *Signaler, w http.ResponseWriter, r *http.Request) {
	room, _ := strings.CutPrefix(r.URL.Path, "/ws/")
	q := r.URL.Query()
	s.Serve(w, r, Join{
		Room: room, PeerID: q.Get("peer"), Role: q.Get("role"),
		User: q.Get("user"), DisplayName: q.Get("name"),
	})
}

func startSignaler(t *testing.T, s *Signaler) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveJoin(s, w, r) }))
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	return srv.URL
}

func startRawSignaler(t *testing.T, s *Signaler) string {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	return srv.URL
}

func newTestSignaler(t *testing.T, cfg Config) *Signaler {
	t.Helper()
	if cfg.Authorize == nil {
		cfg.Authorize = func(*http.Request) (Join, error) { return Join{Room: "room1"}, nil }
	}
	if cfg.AnonymousSeats == AnonymousRefused {
		cfg.AnonymousSeats = AnonymousPerSocket
	}
	return New(cfg)
}

func newBusSignaler(t *testing.T, cfg Config, beat, ttl time.Duration) (*Signaler, string, fanout.Fanout) {
	t.Helper()
	bus := fanout.NewInProcess()
	s := newTestSignaler(t, cfg)
	s.heartbeatEvery, s.remoteTTL = beat, ttl
	_, err := s.SetFanout(bus)
	mustNoErr(t, err)
	return s, startSignaler(t, s), bus
}

func twoReplicas(t *testing.T, cfg func() Config) (string, string, *Signaler, *Signaler) {
	t.Helper()
	return twoReplicasTTL(t, cfg, 300*time.Millisecond)
}

func twoReplicasTTL(t *testing.T, cfg func() Config, ttl time.Duration) (string, string, *Signaler, *Signaler) {
	t.Helper()
	return twoReplicasSchedule(t, cfg, 60*time.Millisecond, ttl)
}

func twoReplicasSchedule(t *testing.T, cfg func() Config, beat, ttl time.Duration) (string, string, *Signaler, *Signaler) {
	t.Helper()
	f := fanout.NewInProcess()
	s1, s2 := newTestSignaler(t, cfg()), newTestSignaler(t, cfg())
	for _, s := range []*Signaler{s1, s2} {
		s.heartbeatEvery, s.remoteTTL = beat, ttl
		_, err := s.SetFanout(f)
		mustNoErr(t, err)
	}
	return startSignaler(t, s1), startSignaler(t, s2), s1, s2
}

func join(t *testing.T, base, room, peer string) (*wsClient, wireEnvelope) {
	t.Helper()
	c := wsDial(t, base+"/ws/"+room+"?peer="+peer)
	return c, c.expectEnv(t, "snapshot")
}

func joinAs(t *testing.T, base, room, peer, user string) (*wsClient, wireEnvelope) {
	t.Helper()
	c := wsDial(t, base+"/ws/"+room+"?peer="+peer+"&user="+user)
	return c, c.expectEnv(t, "snapshot")
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func hasPeer(s *Signaler, room, id string) bool {
	return slices.ContainsFunc(s.Peers(room), func(p PeerInfo) bool { return p.ID == id })
}

func (s *Signaler) remoteHasPeer(room, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remoteHasPeerLocked(room, id)
}

func fakeReplica(t *testing.T, bus fanout.Fanout, node string, msg fanoutMsg) {
	t.Helper()
	msg.Node = node
	body, err := json.Marshal(msg)
	mustNoErr(t, err)
	mustNoErr(t, bus.Publish(context.Background(), rtcFanoutTopic, fanout.Wrap(node, body)))
}

func forgedBeat(t *testing.T, f fanout.Fanout, room string, members []PeerInfo) {
	t.Helper()
	fakeReplica(t, f, fanout.NewNodeID(), fanoutMsg{Kind: evRoster, Room: room, Members: members})
}

func beatAs(bus fanout.Fanout, node string, members []PeerInfo) error {
	body, err := json.Marshal(fanoutMsg{Node: node, Kind: evRoster, Room: "room1", Members: members})
	if err != nil {
		return err
	}
	return bus.Publish(context.Background(), rtcFanoutTopic, fanout.Wrap(node, body))
}
