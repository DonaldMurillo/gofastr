package ws

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/internal/wstest"
	"github.com/DonaldMurillo/gofastr/internal/wsframe"
)

type chatProvider func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error)

func (f chatProvider) Name() string { return "fake" }
func (f chatProvider) Chat(ctx context.Context, r *provider.Request) (<-chan provider.StreamEvent, error) {
	return f(ctx, r)
}
func (chatProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (chatProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

func replyProvider(replies ...string) provider.Provider {
	var mu sync.Mutex
	idx := 0
	return chatProvider(func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
		mu.Lock()
		r := replies[idx]
		if idx+1 < len(replies) {
			idx++
		}
		mu.Unlock()
		ch := make(chan provider.StreamEvent, 2)
		ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: r}
		ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
		close(ch)
		return ch, nil
	})
}
func heldProvider() provider.Provider {
	return chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent)
		go func() { <-ctx.Done(); close(ch) }()
		return ch, nil
	})
}

type wsEnv struct {
	host, tok string
	sess      ids.SessionID
	bus       *engine.Bus
	mux       *multiplex.Mux
	enc       *auth.Encoder
	rl        *auth.RevocationList
	h         *Handler
	jti       ids.JTI
}

func newWSEnv(t *testing.T, prov provider.Provider, mut func(*Handler)) *wsEnv {
	t.Helper()
	if prov == nil {
		prov = replyProvider("ws-hello")
	}
	sess, mux := ids.NewSessionID(), multiplex.New()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	mux.RegisterEngine(engine.NewEngine(sess, bus, prov, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, _ := auth.GenerateSecret()
	enc, rl := auth.NewEncoder(secret), auth.NewRevocationList()
	h := &Handler{Mux: mux, Encoder: enc, Revocations: rl}
	if mut != nil {
		mut(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e := &wsEnv{host: strings.TrimPrefix(srv.URL, "http://"), sess: sess, bus: bus, mux: mux, enc: enc, rl: rl, h: h}
	e.tok, e.jti = e.mint(t, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityHuman})
	return e
}
func (e *wsEnv) mint(t *testing.T, c auth.Claims) (string, ids.JTI) {
	t.Helper()
	if c.JTI == "" {
		c.JTI = ids.NewJTI()
	}
	tok, err := e.enc.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	return tok, c.JTI
}
func (e *wsEnv) addSession(t *testing.T, prov provider.Provider) (ids.SessionID, *engine.Bus) {
	t.Helper()
	if prov == nil {
		prov = replyProvider("ws-hello")
	}
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	e.mux.RegisterEngine(engine.NewEngine(sess, bus, prov, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	return sess, bus
}

var maskedFrame = wstest.MaskedTextFrame

func requestUpgrade(t *testing.T, host string, sess ids.SessionID, tok, extra string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "GET /?session=%s&token=%s%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", sess, tok, extra, host); err != nil {
		t.Fatalf("handshake write: %v", err)
	}
	return conn
}
func readHead(conn net.Conn) string {
	buf := make([]byte, 4096)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := conn.Read(buf)
	return string(buf[:n])
}
func dialWS(t *testing.T, host string, sess ids.SessionID, tok string) net.Conn {
	t.Helper()
	conn := requestUpgrade(t, host, sess, tok, "")
	if head := readHead(conn); !strings.HasPrefix(head, "HTTP/1.1 101") {
		t.Fatalf("handshake failed: %q", head)
	}
	return conn
}
func marshalCmdFrame(t *testing.T, cmd control.Command) []byte {
	t.Helper()
	body, err := control.MarshalCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := json.Marshal(frame{Frame: "command", Body: body})
	return f
}
func sendCommandFrame(t *testing.T, conn net.Conn, cmd control.Command) {
	t.Helper()
	if _, err := conn.Write(maskedFrame(marshalCmdFrame(t, cmd))); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}
func sendInput(t *testing.T, conn net.Conn, sess ids.SessionID, text string) {
	sendCommandFrame(t, conn, control.SendInput{SessionID: sess, Content: engine.SimpleInput(text)})
}
func readStream(conn net.Conn, window time.Duration, stopOn string) string {
	var all []byte
	buf := make([]byte, 4096)
	for deadline := time.Now().Add(window); time.Now().Before(deadline); {
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, err := conn.Read(buf)
		if n > 0 {
			all = append(all, buf[:n]...)
			if stopOn != "" && strings.Contains(string(all), stopOn) {
				return string(all)
			}
		}
		if err != nil {
			if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
				continue
			}
			break
		}
	}
	return string(all)
}
func clientFrame(fin bool, op byte, payload []byte) []byte {
	f := maskedFrame(payload)
	f[0] = op
	if fin {
		f[0] |= 0x80
	}
	return f
}
func wsHasMarker(payload, forbidden string, markers []string) bool {
	if payload == "" || (forbidden != "" && strings.Contains(payload, forbidden)) {
		return false
	}
	for _, m := range markers {
		if strings.Contains(payload, m) {
			return true
		}
	}
	return false
}
func assertStrictEnvelopeRefusal(t *testing.T, label string, makeRaw func(body string) string) {
	t.Helper()
	e1 := newWSEnv(t, nil, nil)
	c1 := dialWS(t, e1.host, e1.sess, e1.tok)
	sendInput(t, c1, e1.sess, "hello")
	if got := readStream(c1, 3*time.Second, "TextDelta"); !strings.Contains(got, "ws-hello") {
		t.Fatalf("happy path failed: %.200q", got)
	}
	e2 := newWSEnv(t, nil, nil)
	c2 := dialWS(t, e2.host, e2.sess, e2.tok)
	body, _ := control.MarshalCommand(control.SendInput{SessionID: e2.sess, Content: engine.SimpleInput("attack")})
	_, _ = c2.Write(maskedFrame([]byte(makeRaw(string(body)))))
	if got := readStream(c2, 1500*time.Millisecond, ""); !wsHasMarker(got, "ws-hello", []string{"bad frame", "InvalidCommand", "duplicate", "fold", "reject"}) {
		t.Errorf("SECURITY: %s was accepted (got %.200q)", label, got)
	}
}

func TestWSHandshakeAndCommand(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	conn := dialWS(t, e.host, e.sess, e.tok)
	sendInput(t, conn, e.sess, "hello")
	if got := readStream(conn, 3*time.Second, "TextDelta"); !strings.Contains(got, "ws-hello") {
		t.Errorf("did not see TextDelta:\n%s", got)
	}
}
func TestWSRejectsBadToken(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	if head := readHead(requestUpgrade(t, e.host, e.sess, "invalid", "")); !strings.HasPrefix(head, "HTTP/1.1 401") {
		t.Errorf("expected 401, got: %q", head)
	}
}
func TestWSUpgradeRefusesUnboundSession(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	if head := readHead(requestUpgrade(t, e.host, ids.NewSessionID(), e.tok, "")); !strings.HasPrefix(head, "HTTP/1.1 403") {
		t.Fatalf("got %q, want 403", head)
	}
}
func TestWSIdleSocketClosesOnRevocation(t *testing.T) {
	e := newWSEnv(t, nil, func(h *Handler) { h.recheck = 20 * time.Millisecond })
	conn := dialWS(t, e.host, e.sess, e.tok)
	e.rl.Revoke(e.jti)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for buf := make([]byte, 512); ; {
		if _, err := conn.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("idle socket outlived its revoked token")
			}
			return
		}
	}
}
func TestWSReplaysAfterLastEventID(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	for _, txt := range []string{"evt-one", "evt-two", "evt-three"} {
		_, _ = e.bus.Publish(control.TextDelta{Text: txt}, "")
	}
	got := readStream(requestUpgrade(t, e.host, e.sess, e.tok, "&lastEventId=1"), 1500*time.Millisecond, "")
	two, three := strings.Index(got, "evt-two"), strings.Index(got, "evt-three")
	if !strings.HasPrefix(got, "HTTP/1.1 101") || two < 0 || three < 0 || two > three || strings.Contains(got, "evt-one") {
		t.Fatalf("unexpected replay: %q", got)
	}
}
func TestWSRefusesBadLastEventID(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	if got := readStream(requestUpgrade(t, e.host, e.sess, e.tok, "&lastEventId=-1"), 500*time.Millisecond, ""); !strings.HasPrefix(got, "HTTP/1.1 400") {
		t.Fatalf("got %q, want 400", got)
	}
}

type upgradeHook struct {
	http.ResponseWriter
	onUpgrade func()
}
type upgradeHookConn struct {
	net.Conn
	once      sync.Once
	onUpgrade func()
}

func (h upgradeHook) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	hooked := &upgradeHookConn{Conn: conn, onUpgrade: h.onUpgrade}
	return hooked, bufio.NewReadWriter(rw.Reader, bufio.NewWriter(hooked)), nil
}
func (c *upgradeHookConn) Write(p []byte) (int, error) {
	c.once.Do(c.onUpgrade)
	return c.Conn.Write(p)
}

func TestWSSubscribesBeforeItAnswersTheUpgrade(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.h.ServeHTTP(upgradeHook{w, func() { _, _ = e.bus.Publish(control.TextDelta{Text: "sent-with-the-101"}, "") }}, r)
	}))
	t.Cleanup(srv.Close)
	conn := requestUpgrade(t, strings.TrimPrefix(srv.URL, "http://"), e.sess, e.tok, "")
	if got := readStream(conn, 3*time.Second, "sent-with-the-101"); !strings.Contains(got, "sent-with-the-101") {
		t.Fatalf("event published with 101 lost: %q", got)
	}
}
func TestEventPumpLeavesStalledClient(t *testing.T) {
	prev := wsFrameWriteTimeout
	wsFrameWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { wsFrameWriteTimeout = prev })
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	c, ch, done := &Conn{netConn: server, writer: bufio.NewWriter(server)}, make(chan control.EventEnvelope, 1), make(chan struct{})
	ch <- control.EventEnvelope{ID: 1, Kind: "turn"}
	go func() { c.eventPump(context.Background(), ch); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("event pump still blocked on stalled client")
	}
}
func TestWSFragmentedCommandRuns(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	conn := dialWS(t, e.host, e.sess, e.tok)
	cmd := marshalCmdFrame(t, control.SendInput{SessionID: e.sess, Content: engine.SimpleInput("hello")})
	half := len(cmd) / 2
	wire := append(maskedFrame(cmd), clientFrame(false, opcodeText, cmd[:half])...)
	wire = append(wire, clientFrame(true, opcodePing, []byte("p"))...)
	wire = append(wire, clientFrame(true, opcodeContinuation, cmd[half:])...)
	_, _ = conn.Write(wire)
	got := readStream(conn, 3*time.Second, "")
	if second := strings.Count(got, "ws-hello") == 2 || strings.Contains(got, "another client is sending input"); !strings.Contains(got, "ws-hello") || !second || strings.Contains(got, "bad frame") {
		t.Fatalf("fragmented command failed:\n%q", got)
	}
}
func TestWSFragmentErrorsClose(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	cmd := marshalCmdFrame(t, control.SendInput{SessionID: e.sess, Content: engine.SimpleInput("hello")})
	half, big := len(cmd)/2, bytes.Repeat([]byte("a"), gate.MaxCommandBytes*3/4)
	const protocolError, tooBig = "\x88\x02\x03\xea", "\x88\x02\x03\xf1"
	for _, tc := range []struct {
		name   string
		frames [][]byte
		close  string
	}{
		{"continuation opens nothing", [][]byte{clientFrame(true, opcodeContinuation, cmd)}, protocolError},
		{"text inside message", [][]byte{clientFrame(false, opcodeText, cmd[:half]), clientFrame(true, opcodeText, cmd)}, protocolError},
		{"fragmented ping", [][]byte{clientFrame(false, opcodePing, []byte("p"))}, protocolError},
		{"ping over 125", [][]byte{clientFrame(true, opcodePing, bytes.Repeat([]byte("p"), 126))}, protocolError},
		{"unmasked text", [][]byte{append(wsframe.AppendHeader(nil, opcodeText, len(cmd)), cmd...)}, protocolError},
		{"reserved opcode", [][]byte{clientFrame(true, 0x3, []byte("x"))}, protocolError},
		{"message over cap", [][]byte{clientFrame(false, opcodeText, big), clientFrame(true, opcodeContinuation, big[:gate.MaxCommandBytes/2])[:14]}, tooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := dialWS(t, e.host, e.sess, e.tok)
			for _, f := range tc.frames {
				_, _ = conn.Write(f)
			}
			if got := readStream(conn, 2*time.Second, ""); !strings.Contains(got, tc.close) || strings.Contains(got, "ws-hello") || strings.Contains(got, "bad frame") {
				t.Fatalf("want close %q and no dispatch, got %q", tc.close, got)
			}
		})
	}
}
func TestWSRefusesMalformedHandshake(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	for _, tc := range []struct{ name, method, conn, version, key string }{
		{"post", "POST", "Upgrade", "13", key}, {"no connection token", "GET", "keep-alive", "13", key},
		{"old version", "GET", "Upgrade", "8", key}, {"short key", "GET", "Upgrade", "13", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", e.host)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprintf(conn, "%s /?session=%s&token=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: %s\r\nContent-Length: 0\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: %s\r\n\r\n",
				tc.method, e.sess, e.tok, e.host, tc.conn, tc.key, tc.version)
			if head := readHead(conn); !strings.HasPrefix(head, "HTTP/1.1 400") {
				t.Fatalf("want 400, got %q", head)
			}
		})
	}
}
func TestReadFrameRefusesRFC6455ProtocolErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		frame    []byte
		protocol bool
	}{
		{"masked text", []byte{0x81, 0x80 | 2, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}, false},
		{"reserved bit", []byte{0x81 | 0x40, 0x80 | 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"16-bit under 126", []byte{0x81, 0x80 | 126, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"64-bit under 65536", []byte{0x81, 0x80 | 127, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"fragmented ping", []byte{0x09, 0x80, 0, 0, 0, 0}, true},
		{"unmasked text", []byte{0x81, 2, 'h', 'i'}, true},
		{"64-bit top bit set", []byte{0x81, 0x80 | 127, 0x80, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			go client.Write(tc.frame)
			_, _, payload, err := (&Conn{netConn: server, reader: bufio.NewReader(server)}).readFrame(gate.MaxCommandBytes, false)
			if _, protocol := errors.AsType[*wsframe.ProtocolError](err); protocol != tc.protocol || (!tc.protocol && string(payload) != "hi") {
				t.Fatalf("readFrame = (%q, %v) protocol=%v want=%v", payload, err, protocol, tc.protocol)
			}
		})
	}
}
func TestWsFrameRejectsDuplicateKeys(t *testing.T) {
	assertStrictEnvelopeRefusal(t, "duplicate top-level frame key", func(body string) string { return `{"frame":"event","frame":"command","body":` + body + `}` })
}
func TestWsFrameRejectsCaseFoldedKeys(t *testing.T) {
	assertStrictEnvelopeRefusal(t, "case-folded top-level keys", func(body string) string { return `{"FRAME":"command","BODY":` + body + `}` })
}
func TestWSOriginDeniedWhenUnconfigured(t *testing.T) {
	admitted := func(h *Handler, origin string) bool {
		r, rec := httptest.NewRequest("GET", "/v1/ws", nil), httptest.NewRecorder()
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		h.ServeHTTP(rec, r)
		return rec.Code != 403
	}
	if admitted(&Handler{}, "https://evil.example") || !admitted(&Handler{}, "") || !admitted(&Handler{AllowedOrigins: []string{"http://127.0.0.1:9000"}}, "http://127.0.0.1:9000") {
		t.Fatal("WS origin allowlist check failed")
	}
}
func TestWSHostPinnedRejectsRebind(t *testing.T) {
	h := &Handler{AllowedHosts: []string{"127.0.0.1:9000", "localhost:9000"}}
	for _, tc := range []struct {
		host   string
		forbid bool
	}{{"attacker.example:9000", true}, {"127.0.0.1:9000", false}} {
		r, rec := httptest.NewRequest("GET", "/v1/ws", nil), httptest.NewRecorder()
		r.Host = tc.host
		h.ServeHTTP(rec, r)
		if (rec.Code == 403) != tc.forbid {
			t.Fatalf("Host %q: code=%d wantForbid=%v", tc.host, rec.Code, tc.forbid)
		}
	}
}
func TestWSTokenCommandScopeEnforced(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	narrow, _ := e.mint(t, auth.Claims{Sessions: []ids.SessionID{e.sess}, Commands: []string{"SendInput"}, IdentityClass: control.IdentityHuman})
	c1 := dialWS(t, e.host, e.sess, narrow)
	sendInput(t, c1, e.sess, "hello")
	if got := readStream(c1, 3*time.Second, "TextDelta"); !strings.Contains(got, "ws-hello") {
		t.Fatalf("happy SendInput failed: %q", got)
	}
	c2 := dialWS(t, e.host, e.sess, narrow)
	sendCommandFrame(t, c2, control.CancelTurn{SessionID: e.sess})
	if got := readStream(c2, 2*time.Second, `"reason"`); !strings.Contains(got, `"frame"`) || !wsHasMarker(got, "", []string{"InvalidCommand", "not permitted", "forbidden", "scope", "token", "CancelTurn"}) {
		t.Fatalf("SECURITY: Commands=[SendInput] dispatched CancelTurn: %q", got)
	}
}
func TestWSTokenSessionScopeOnCommandBody(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	sessB, busB := e.addSession(t, nil)
	tok, _ := e.mint(t, auth.Claims{Sessions: []ids.SessionID{e.sess}, Commands: []string{"SendInput", "CancelTurn", "AnswerPermission"}, IdentityClass: control.IdentityHuman})
	eventsB := busB.Subscribe(t.Context())
	conn := dialWS(t, e.host, e.sess, tok)
	sendInput(t, conn, sessB, "pwned")
	if got := readStream(conn, 2*time.Second, `"reason"`); !strings.Contains(got, `"frame"`) {
		t.Errorf("SECURITY: no refusal for cross-session SendInput body: %q", got)
	}
	select {
	case env, ok := <-eventsB:
		if ok {
			t.Errorf("SECURITY: session A token drove session B: %q", env.Payload)
		}
	case <-time.After(300 * time.Millisecond):
	}
}
func TestWSAttachOutsideTokenScopeRefused(t *testing.T) {
	e, sessB := newWSEnv(t, nil, nil), ids.NewSessionID()
	for _, cmd := range []control.Command{control.AttachSession{SessionID: sessB}, control.DetachSession{SessionID: sessB}} {
		conn := dialWS(t, e.host, e.sess, e.tok)
		sendCommandFrame(t, conn, cmd)
		if got := readStream(conn, 2*time.Second, `"reason"`); !strings.Contains(got, "not scoped for session") {
			t.Errorf("%s outside scope not refused: %q", cmd.CommandKind(), got)
		}
	}
}
func TestWsSocketStopsOnRevocation(t *testing.T) {
	e1 := newWSEnv(t, nil, nil)
	c1 := dialWS(t, e1.host, e1.sess, e1.tok)
	sendInput(t, c1, e1.sess, "hello")
	if got := readStream(c1, 3*time.Second, "TextDelta"); !strings.Contains(got, "ws-hello") {
		t.Fatalf("happy path failed: %.200q", got)
	}
	e2 := newWSEnv(t, nil, nil)
	c2 := dialWS(t, e2.host, e2.sess, e2.tok)
	e2.rl.Revoke(e2.jti)
	sendInput(t, c2, e2.sess, "after-revoke")
	if got := readStream(c2, 1500*time.Millisecond, ""); strings.Contains(got, "ws-hello") || !strings.Contains(got, "\x88\x02\x03\xf0") {
		t.Errorf("SECURITY: revoked socket response %q", got)
	}
}
func TestWSEventPumpStopsOnRevocation(t *testing.T) {
	e := newWSEnv(t, replyProvider("turn-one-ok", "turn-two-secret"), nil)
	tokLive, _ := e.mint(t, auth.Claims{Sessions: []ids.SessionID{e.sess}, IdentityClass: control.IdentityHuman})
	wsConn, liveConn := dialWS(t, e.host, e.sess, e.tok), dialWS(t, e.host, e.sess, tokLive)
	sendInput(t, liveConn, e.sess, "one")
	if got := readStream(wsConn, 3*time.Second, `"TurnEnded"`); !strings.Contains(got, "turn-one-ok") {
		t.Fatalf("pre-revocation turn missed: %q", got)
	}
	_ = readStream(liveConn, 3*time.Second, `"TurnEnded"`)
	e.rl.Revoke(e.jti)
	sendInput(t, liveConn, e.sess, "two")
	if got := readStream(liveConn, 3*time.Second, `"TurnEnded"`); !strings.Contains(got, "turn-two-secret") {
		t.Fatalf("control turn 2 missed: %q", got)
	}
	if got := readStream(wsConn, 500*time.Millisecond, ""); strings.Contains(got, "turn-two-secret") {
		t.Errorf("revoked WS socket received post-revocation event: %.200q", got)
	}
}
func TestWSTwoSocketsOfOneTokenOnePrincipal(t *testing.T) {
	e := newWSEnv(t, heldProvider(), nil)
	tok, jti := e.mint(t, auth.Claims{Sessions: []ids.SessionID{e.sess}, IdentityClass: control.IdentityAgent})
	first, second := dialWS(t, e.host, e.sess, tok), dialWS(t, e.host, e.sess, tok)
	for _, conn := range []net.Conn{first, second} {
		_, _ = conn.Write(maskedFrame([]byte(`{"frame":"ping"}`)))
		if got := readStream(conn, 2*time.Second, "expected frame=command"); !strings.Contains(got, "expected frame=command") {
			t.Fatalf("socket not attached: %q", got)
		}
	}
	sendInput(t, first, e.sess, "hello")
	defer sendCommandFrame(t, first, control.CancelTurn{SessionID: e.sess})
	if got := readStream(second, 2*time.Second, "TurnStarted"); !strings.Contains(got, "TurnStarted") {
		t.Fatalf("second socket missed TurnStarted: %q", got)
	}
	sendInput(t, second, e.sess, "hello")
	if got := readStream(second, 2*time.Second, "sending input"); !strings.Contains(got, "another client is sending input") || strings.Contains(got, string(jti)) {
		t.Fatalf("second input refusal: %q", got)
	}
	call := ids.NewCallID()
	_, unsub := e.mux.Subscribe(e.sess, call)
	defer unsub()
	ans := control.AnswerPermission{SessionID: e.sess, CallID: call, Decision: control.DecisionAllow}
	sendCommandFrame(t, second, ans)
	if want := multiplex.ErrAgentCannotSelfApprove.Error(); !strings.Contains(readStream(second, 2*time.Second, want), want) {
		t.Error("second socket self-approval not refused")
	}
	otherTok, _ := e.mint(t, auth.Claims{Sessions: []ids.SessionID{e.sess}, IdentityClass: control.IdentityAgent})
	other := dialWS(t, e.host, e.sess, otherTok)
	sendCommandFrame(t, other, ans)
	if want := multiplex.ErrHumanAnswerRequired.Error(); !strings.Contains(readStream(other, 2*time.Second, want), want) {
		t.Error("other agent not refused as needing human")
	}
}

func wsConnAlive(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	n, err := conn.Read(make([]byte, 512))
	if n > 0 || err == nil {
		return true
	}
	nerr, ok := errors.AsType[net.Error](err)
	return ok && nerr.Timeout()
}
func TestWSSocketsRedCappedPerToken(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	const seats, dials = 16, 17
	conns, upgraded := make([]net.Conn, dials), make([]bool, dials)
	for i := range dials {
		conns[i] = requestUpgrade(t, e.host, e.sess, e.tok, "")
		upgraded[i] = strings.HasPrefix(readHead(conns[i]), "HTTP/1.1 101")
	}
	if !upgraded[0] {
		t.Fatal("first same-token socket did not upgrade")
	}
	live := 0
	for i := range conns {
		if upgraded[i] && wsConnAlive(conns[i]) {
			live++
		}
	}
	if live > seats {
		t.Errorf("SECURITY: one token holds %d concurrent WS sockets (bound %d)", live, seats)
	}
}

type headerOnlyConn struct {
	net.Conn
	hdr                  []byte
	served               bool
	entered, closeCh     chan struct{}
	enteredOne, closeOne sync.Once
}

func newHeaderOnlyConn(fin bool, op byte, claimLen uint64) *headerOnlyConn {
	if fin {
		op |= 0x80
	}
	hdr := []byte{op, 0x80 | 0x7F, 0, 0, 0, 0, 0, 0, 0, 0, 1, 2, 3, 4}
	binary.BigEndian.PutUint64(hdr[2:10], claimLen)
	return &headerOnlyConn{hdr: hdr, entered: make(chan struct{}), closeCh: make(chan struct{})}
}
func (c *headerOnlyConn) Read(p []byte) (int, error) {
	if !c.served {
		c.served = true
		return copy(p, c.hdr), nil
	}
	c.enteredOne.Do(func() { close(c.entered) })
	<-c.closeCh
	return 0, io.EOF
}
func (c *headerOnlyConn) Close() error                    { c.closeOne.Do(func() { close(c.closeCh) }); return nil }
func (c *headerOnlyConn) SetReadDeadline(time.Time) error { return nil }

func TestFrameAllocRedTracksDeliveredBytes(t *testing.T) {
	fake := newHeaderOnlyConn(true, opcodeText, gate.MaxCommandBytes)
	conn, done := &Conn{netConn: fake, reader: bufio.NewReader(fake)}, make(chan struct{})
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	go func() { defer close(done); _, _, _, _ = conn.readFrame(gate.MaxCommandBytes, false) }()
	select {
	case <-fake.entered:
	case <-time.After(2 * time.Second):
		_ = fake.Close()
		t.Fatal("readFrame never reached blocked payload read")
	}
	time.Sleep(50 * time.Millisecond)
	runtime.ReadMemStats(&m1)
	if delta := m1.TotalAlloc - m0.TotalAlloc; delta > 1<<20 {
		t.Errorf("SECURITY: readFrame eagerly allocated %d bytes with zero payload delivered", delta)
	}
	_ = fake.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("readFrame goroutine did not return after close")
	}
}
func TestWSBadOpcodeRefusedBeforePayload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		op         byte
		assembling bool
	}{{"bare continuation", opcodeContinuation, false}, {"binary frame", opcodeBinary, false}, {"text inside fragmented message", opcodeText, true}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newHeaderOnlyConn(true, tc.op, 1<<20)
			defer fake.Close()
			conn, errCh := &Conn{netConn: fake, reader: bufio.NewReader(fake)}, make(chan error, 1)
			go func() { _, _, _, err := conn.readFrame(gate.MaxCommandBytes, tc.assembling); errCh <- err }()
			select {
			case err := <-errCh:
				if _, ok := errors.AsType[*wsframe.ProtocolError](err); !ok {
					t.Fatalf("readFrame err = %v, want *wsframe.ProtocolError", err)
				}
			case <-fake.entered:
				t.Fatalf("readFrame entered payload Read for %s", tc.name)
			case <-time.After(2 * time.Second):
				t.Fatalf("readFrame timed out on %s", tc.name)
			}
		})
	}
}

func TestWSUpgradeAnswersWhatItCannotServe(t *testing.T) {
	e := newWSEnv(t, nil, func(h *Handler) { h.Seats = control.NewSeatTable() })
	upgrade := func(h *Handler, query string) *httptest.ResponseRecorder {
		r, rec := httptest.NewRequest("GET", "/v1/ws?"+query, nil), httptest.NewRecorder()
		for k, v := range map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"} {
			r.Header.Set(k, v)
		}
		h.ServeHTTP(rec, r)
		return rec
	}
	for _, tc := range []struct {
		name  string
		h     *Handler
		query string
		code  int
	}{
		{"no encoder to verify with", &Handler{Mux: e.mux}, "session=" + string(e.sess) + "&token=" + e.tok, 500},
		{"malformed session id", e.h, "session=nope&token=" + e.tok, 400},
	} {
		if rec := upgrade(tc.h, tc.query); rec.Code != tc.code || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q, want %d", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
	}
	for i := range 20 {
		if rec := upgrade(e.h, "session="+string(e.sess)+"&token="+e.tok); rec.Code != 500 {
			t.Fatalf("upgrade %d on a writer that cannot be hijacked: %d %q, want 500 with its seat given back", i, rec.Code, rec.Body.String())
		}
	}
	conn := dialWS(t, e.host, e.sess, e.tok)
	_, _ = conn.Write(clientFrame(true, opcodeClose, nil))
	if got := readStream(conn, 2*time.Second, "\x88\x00"); got != "\x88\x00" {
		t.Errorf("a close frame was answered with %q, want an empty close", got)
	}
}

func TestWSCommandRefusalsNameTheCause(t *testing.T) {
	e := newWSEnv(t, nil, nil)
	other, _ := e.addSession(t, nil)
	wide, _ := e.mint(t, auth.Claims{IdentityClass: control.IdentityHuman})
	conn := dialWS(t, e.host, e.sess, wide)
	for _, tc := range []struct{ frame, want string }{
		{`{"frame":"command","body":{"kind":"NoSuchCommand"}}`, "decode: "},
		{string(marshalCmdFrame(t, control.CancelTurn{SessionID: other})), fmt.Sprintf("command names session %s but this connection is attached to %s", other, e.sess)},
	} {
		_, _ = conn.Write(maskedFrame([]byte(tc.frame)))
		if got := readStream(conn, 2*time.Second, tc.want); !strings.Contains(got, tc.want) || !strings.Contains(got, `"reason":"InvalidCommand"`) {
			t.Errorf("%s answered %q, want %q", tc.frame, got, tc.want)
		}
	}
	stub := &Conn{}
	if _, open := <-stub.Subscribe(t.Context()); open || stub.Send(t.Context(), control.CancelTurn{}) != nil {
		t.Error("the socket's client stub delivered an event or failed a no-op send")
	}
}

func TestWriteFrameOnAClosedSocketBuffersNothing(t *testing.T) {
	server, client := net.Pipe()
	_ = client.Close()
	_ = server.Close()
	c := &Conn{netConn: server, writer: bufio.NewWriter(server)}
	if err := c.writeFrame(opcodeText, []byte("late")); !errors.Is(err, io.ErrClosedPipe) || c.writer.Buffered() != 0 {
		t.Errorf("writeFrame after close = %v with %d bytes buffered, want the closed-pipe error and nothing queued", err, c.writer.Buffered())
	}
}
