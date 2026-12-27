package stream

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func maskedClientFrame(opcode byte, payload []byte) []byte {
	mask := [4]byte{0xa, 0xb, 0xc, 0xd}
	out := append([]byte{0x80 | opcode, 0x80 | byte(len(payload))}, mask[:]...)
	for i, b := range payload {
		out = append(out, b^mask[i%4])
	}
	return out
}

func readServerFrame(r interface{ Read([]byte) (int, error) }) (byte, error) {
	hdr := make([]byte, 2)
	if _, err := readFull(r, hdr); err != nil {
		return 0, err
	}
	if n := int(hdr[1] & 0x7F); n > 0 {
		if _, err := readFull(r, make([]byte, n)); err != nil {
			return 0, err
		}
	}
	return hdr[0] & 0x0F, nil
}

func readFull(r interface{ Read([]byte) (int, error) }, p []byte) (int, error) {
	total := 0
	for total < len(p) {
		n, err := r.Read(p[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func pongAnsweringPeer(cli net.Conn, answered *int32, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		cli.SetReadDeadline(time.Now().Add(15 * time.Millisecond))
		if opcode, err := readServerFrame(cli); err == nil && opcode == wsopcodePing {
			atomic.AddInt32(answered, 1)
			_, _ = cli.Write([]byte{0x80 | wsopcodePong, 0x80, 0xa, 0xb, 0xc, 0xd})
		}
	}
}

func newReadPumpConn(t *testing.T, cfg WSConfig) (*WebSocketConn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		ln.Close()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv := <-accepted
	if srv == nil {
		cli.Close()
		t.Fatal("accept failed")
	}
	sendBuf := cfg.SendBuffer
	if sendBuf == 0 {
		sendBuf = 32
	}
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, sendBuf),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		readMsgs: make(chan []byte, 8), readDone: make(chan struct{}), config: cfg,
	}
	conn.lastReadActivity.Store(time.Now().UnixNano())
	go conn.writePump()
	conn.startKeepalive()
	conn.startReadPump()
	return conn, cli
}

func newPipePair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

func rawUpgradeHandshake(t *testing.T, cfg WSConfig, extraHdr string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = Upgrade(w, r, cfg)
	}))
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := "GET /ws HTTP/1.1\r\nHost: " + ln.Addr().String() +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n" +
		extraHdr + "\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, _ := c.Read(buf)
	return string(buf[:n])
}

func TestPushOnlyConnSurvivesKeepalive(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 250 * time.Millisecond, PongTimeout: 250 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 300 * time.Millisecond, requireMask: true,
	})
	var answered int32
	stop := make(chan struct{})
	go pongAnsweringPeer(cli, &answered, stop)
	time.Sleep(1500 * time.Millisecond)
	close(stop)
	if connIsClosed(conn) {
		t.Fatal("push-only conn closed despite healthy peer")
	}
	if atomic.LoadInt32(&answered) < 1 {
		t.Fatal("peer never answered a ping")
	}
	conn.Close()
}

func TestDeadPeerStillDetected(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 40 * time.Millisecond, PongTimeout: 40 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 300 * time.Millisecond, requireMask: true,
	})
	go func() { io.Copy(io.Discard, cli) }()
	select {
	case <-conn.Closed():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("dead peer not detected")
	}
}

func TestReadDrainsBufferedThenError(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: -1, PongTimeout: -1,
		WriteTimeout: time.Second, CloseTimeout: time.Second, requireMask: true,
	})
	go func() {
		cli.Write(maskedClientFrame(wsopcodeText, []byte("first")))
		cli.Write(maskedClientFrame(wsopcodeText, []byte("second")))
		cli.Write(maskedClientFrame(wsopcodeClose, []byte{0x03, 0xE8}))
	}()
	for _, want := range []string{"first", "second"} {
		if got, err := conn.Read(); err != nil || string(got) != want {
			t.Fatalf("Read = %q %v, want %q", got, err, want)
		}
	}
	if _, err := conn.Read(); err == nil {
		t.Fatal("third Read returned nil; want terminal error")
	}
}

func TestCloseHandshakeFastWithoutReader(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: -1, PongTimeout: -1,
		WriteTimeout: time.Second, CloseTimeout: 2 * time.Second, requireMask: true,
	})
	go func() {
		cli.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := readServerFrame(cli); err == nil {
			cli.Write(maskedClientFrame(wsopcodeClose, []byte{0x03, 0xE8}))
		}
	}()
	start := time.Now()
	conn.Close()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Close took %v, want <500ms", elapsed)
	}
}

func TestCloseEndsWhenConnDies(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: -1, PongTimeout: -1,
		WriteTimeout: time.Second, CloseTimeout: time.Minute, requireMask: true,
	})
	hooked := make(chan struct{})
	conn.OnClose(func() { close(hooked) })
	go func() {
		cli.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = readServerFrame(cli)
		cli.Close()
	}()
	start := time.Now()
	conn.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close took %v after conn died", elapsed)
	}
	select {
	case <-hooked:
	case <-time.After(time.Second):
		t.Fatal("OnClose hook did not run")
	}
}

func TestUpgradeAppliesWriteTimeoutDefault(t *testing.T) {
	r := httptest.NewRequest("GET", "http://example.com/ws", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	r.Host = "example.com"
	_, _ = Upgrade(httptest.NewRecorder(), r, WSConfig{})
}

func TestWriteTimeoutDefaultStopsBlockedPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		conn := &WebSocketConn{
			conn: &blockingWriter{block: block}, sendBuffer: make(chan wsMessage, 1),
			closed: make(chan struct{}), config: WSConfig{WriteTimeout: 10 * time.Second},
		}
		done := make(chan error, 1)
		go func() { done <- conn.writeFrame(wsopcodeText, []byte("x")) }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected timeout error")
			}
		case <-time.After(12 * time.Second):
			t.Fatal("writeFrame ignored WriteTimeout")
		}
		close(block)
	})
}

func TestWSConfigNoRequireMaskField(t *testing.T) {
	if _, ok := reflect.TypeFor[WSConfig]().FieldByName("RequireMask"); ok {
		t.Fatal("WSConfig.RequireMask must be unexported")
	}
}

func TestNegativeReadIdleDisablesKeepalive(t *testing.T) {
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		config: WSConfig{ReadIdleTimeout: -1},
	}
	conn.startKeepalive()
	gotPing := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 16)
		if n, err := cli.Read(buf); err == nil && n >= 1 && buf[0]&0x0F == wsopcodePing {
			gotPing <- struct{}{}
		}
	}()
	select {
	case <-gotPing:
		t.Fatal("ReadIdleTimeout=-1 emitted Ping")
	case <-time.After(200 * time.Millisecond):
	}
	conn.Close()
}

func driveCloseEcho(t *testing.T, peerBody []byte) []byte {
	t.Helper()
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		config: WSConfig{CloseTimeout: 500 * time.Millisecond, requireMask: true},
	}
	go conn.writePump()
	go func() { cli.Write(maskedClientFrame(wsopcodeClose, peerBody)) }()
	readDone := make(chan struct{})
	go func() { _, _ = conn.readFrame(); close(readDone) }()
	gotEcho := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 32)
		if n, _ := cli.Read(buf); n > 0 {
			gotEcho <- buf[:n]
		}
	}()
	<-readDone
	conn.Close()
	select {
	case frame := <-gotEcho:
		return frame
	case <-time.After(time.Second):
		t.Fatal("never received echo Close frame")
		return nil
	}
}

var echo1002 = []byte{0x03, 0xEA}

func TestCloseEchoesPeerStatus(t *testing.T) {
	frame := driveCloseEcho(t, []byte{0x03, 0xE9})
	if len(frame) < 4 || frame[0]&0x0F != wsopcodeClose || frame[2] != 0x03 || frame[3] != 0xE9 {
		t.Fatalf("echo = %x, want Close 03 E9", frame)
	}
}

func TestCloseEchoSanitizesReserved(t *testing.T) {
	for _, tc := range []struct {
		name string
		code uint16
	}{
		{"1005 no-status", 1005},
		{"1006 abnormal", 1006},
		{"sub-1000 (999)", 999},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := driveCloseEcho(t, []byte{byte(tc.code >> 8), byte(tc.code)})
			if len(frame) < 4 || frame[0]&0x0F != wsopcodeClose || !bytes.Equal(frame[2:4], echo1002) {
				t.Fatalf("echo = %x, want Close 1002", frame)
			}
		})
	}
}

func TestOneByteCloseBodyEchoes1002(t *testing.T) {
	frame := driveCloseEcho(t, []byte{0x42})
	if len(frame) < 4 || frame[0]&0x0F != wsopcodeClose || !bytes.Equal(frame[2:4], echo1002) {
		t.Fatalf("echo = %x, want Close 1002", frame)
	}
}

func TestBodylessCloseEchoesBodyless(t *testing.T) {
	if frame := driveCloseEcho(t, nil); len(frame) != 2 || frame[0]&0x0F != wsopcodeClose {
		t.Fatalf("echo = %x, want 2-byte bodyless Close", frame)
	}
}

func TestBroadcastSkipsDeadConn(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	conn := &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
		sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		config: WSConfig{ReadLimit: 1 << 20},
	}
	hub.Register(conn)
	waitUntil(t, func() bool { return hub.Count() == 1 })
	conn.Close()
	for range 100 {
		hub.Broadcast([]byte("x"))
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(conn.sendBuffer); got > 0 {
		t.Fatalf("dead conn got %d broadcasts", got)
	}
}

func TestOnCloseRaceFiresOnce(t *testing.T) {
	for trial := range 10 {
		conn := &WebSocketConn{
			conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
			sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
			peerClosed: make(chan struct{}), config: WSConfig{CloseTimeout: time.Millisecond},
		}
		var calls atomic.Int32
		var wg sync.WaitGroup
		wg.Go(func() { conn.OnClose(func() { calls.Add(1) }) })
		wg.Go(func() { conn.Close() })
		wg.Wait()
		time.Sleep(5 * time.Millisecond)
		if got := calls.Load(); got > 1 {
			t.Fatalf("trial %d: OnClose fired %d times", trial, got)
		}
	}
}

func TestErrClosedIsSentinel(t *testing.T) {
	if !errors.Is(errors.Join(ErrClosed, errors.New("ctx")), ErrClosed) || !strings.Contains(ErrClosed.Error(), "closed") {
		t.Fatalf("ErrClosed contract violated: %v", ErrClosed)
	}
}

func TestWSCloseHandshakeWaitsPeer(t *testing.T) {
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		config: WSConfig{WriteTimeout: time.Second, CloseTimeout: 500 * time.Millisecond},
	}
	go conn.writePump()
	gotClose := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 16)
		n, _ := cli.Read(buf)
		gotClose <- buf[:n]
		cli.Write(maskedClientFrame(wsopcodeClose, nil))
	}()
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case frame := <-gotClose:
		if len(frame) < 2 || frame[0]&0x0F != wsopcodeClose {
			t.Fatalf("peer got %x, want Close", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("peer never received close frame")
	}
}

func TestWSCloseHandshakeTimesOut(t *testing.T) {
	srv, cli := newPipePair(t)
	go io.Copy(io.Discard, cli)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		config: WSConfig{WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond},
	}
	go conn.writePump()
	start := time.Now()
	conn.Close()
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("Close took %v, want <600ms", elapsed)
	}
}

func TestWSCloseHandshakeIgnoresFalsePositiveBytes(t *testing.T) {
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		config: WSConfig{WriteTimeout: time.Second, CloseTimeout: 250 * time.Millisecond},
	}
	go conn.writePump()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 16)
		_, _ = cli.Read(buf)
		_, _ = cli.Write([]byte{0x18, 0x28, 0x38, 0x48, 0x88, 0x98})
		_ = cli.Close()
	}()
	start := time.Now()
	conn.Close()
	elapsed := time.Since(start)
	<-done
	if elapsed < 200*time.Millisecond {
		t.Fatalf("Close returned in %v on false-positive payload byte", elapsed)
	}
}

func TestWSIdlePingPongCloses(t *testing.T) {
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		config: WSConfig{ReadLimit: 1 << 20, ReadIdleTimeout: 100 * time.Millisecond, PongTimeout: 150 * time.Millisecond, WriteTimeout: time.Second},
	}
	go conn.writePump()
	conn.startKeepalive()
	go func() { io.Copy(io.Discard, cli) }()
	select {
	case <-conn.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("idle ping/pong did not close conn")
	}
}

func TestWSPongKeepsAlive(t *testing.T) {
	srv, cli := newPipePair(t)
	conn := &WebSocketConn{
		conn: srv, sendBuffer: make(chan wsMessage, 4),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		readMsgs: make(chan []byte, 8), readDone: make(chan struct{}),
		config: WSConfig{ReadLimit: 1 << 20, ReadIdleTimeout: 80 * time.Millisecond, PongTimeout: 200 * time.Millisecond, WriteTimeout: time.Second},
	}
	go conn.writePump()
	conn.startKeepalive()
	conn.startReadPump()
	go func() {
		for {
			if _, err := conn.Read(); err != nil {
				return
			}
		}
	}()
	var answered int32
	stop := make(chan struct{})
	go pongAnsweringPeer(cli, &answered, stop)
	select {
	case <-conn.Closed():
		close(stop)
		t.Fatal("conn closed despite pongs")
	case <-time.After(400 * time.Millisecond):
		close(stop)
		conn.Close()
	}
}

func TestWSProtocolFuzz(t *testing.T) {
	oversized := append([]byte{0x81, 0x80 | 127}, make([]byte, 12)...)
	binary.BigEndian.PutUint64(oversized[2:10], 0xFFFFFFFFFFFFFFFF)
	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"incomplete-header", []byte{0x81}},
		{"oversized-64bit-length", oversized},
		{"fin0-control-close", []byte{wsopcodeClose, 0x80, 1, 2, 3, 4}},
		{"rsv-bits-set", []byte{0x80 | 0x70 | wsopcodeText, 0x80, 1, 2, 3, 4}},
		{"truncated-payload", []byte{0x81, 0x80 | 5, 1, 2, 3, 4, 'h', 'i'}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := newFrameReaderConn(tc.frame, WSConfig{requireMask: true}).readFrame(); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestWSSubprotocolEcho(t *testing.T) {
	resp := rawUpgradeHandshake(t, WSConfig{Subprotocols: []string{"bar"}, CheckOrigin: func(*http.Request) bool { return true }}, "Sec-WebSocket-Protocol: foo, bar\r\n")
	if !strings.Contains(resp, "101 Switching Protocols") || !strings.Contains(strings.ToLower(resp), "sec-websocket-protocol: bar") {
		t.Fatalf("unexpected response:\n%s", resp)
	}
}

func TestWSNoSubprotocolNoHeader(t *testing.T) {
	resp := rawUpgradeHandshake(t, WSConfig{Subprotocols: []string{"bar"}, CheckOrigin: func(*http.Request) bool { return true }}, "")
	if strings.Contains(strings.ToLower(resp), "sec-websocket-protocol") {
		t.Fatalf("unexpected subprotocol header:\n%s", resp)
	}
}

func TestWSSubprotocolNoMatch(t *testing.T) {
	resp := rawUpgradeHandshake(t, WSConfig{Subprotocols: []string{"only-supported"}, CheckOrigin: func(*http.Request) bool { return true }}, "Sec-WebSocket-Protocol: nope1, nope2\r\n")
	if strings.Contains(strings.ToLower(resp), "sec-websocket-protocol") {
		t.Fatalf("unexpected subprotocol header:\n%s", resp)
	}
}

func TestWSSubprotocolPickFirst(t *testing.T) {
	r := httptest.NewRequest("GET", "http://x/ws", nil)
	r.Header.Set("Sec-WebSocket-Protocol", "alpha, beta, gamma")
	if got := pickSubprotocol(r, []string{"gamma", "beta"}); got != "gamma" {
		t.Fatalf("pickSubprotocol = %q, want gamma", got)
	}
}

type nopConn struct {
	r io.Reader
	w io.Writer
}

func (n *nopConn) Read(p []byte) (int, error)  { return n.r.Read(p) }
func (n *nopConn) Write(p []byte) (int, error) { return n.w.Write(p) }
func (n *nopConn) Close() error                { return nil }

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type recordConn struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *recordConn) Read([]byte) (int, error) { select {} }
func (r *recordConn) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}
func (r *recordConn) Close() error { return nil }

func (r *recordConn) opcodes(t *testing.T) []byte {
	t.Helper()
	r.mu.Lock()
	b := bytes.Clone(r.buf.Bytes())
	r.mu.Unlock()
	var ops []byte
	for len(b) >= 2 {
		n, hdr := int(b[1]&0x7F), 2
		switch n {
		case 126:
			n, hdr = int(binary.BigEndian.Uint16(b[2:4])), 4
		case 127:
			t.Fatal("unexpected 64-bit frame")
		}
		ops = append(ops, b[0]&0x0F)
		b = b[hdr+n:]
	}
	return ops
}

type blockingWriter struct {
	mu       sync.Mutex
	block    chan struct{}
	deadline time.Time
}

func (b *blockingWriter) Read([]byte) (int, error) { return 0, io.EOF }
func (b *blockingWriter) Write(p []byte) (int, error) {
	b.mu.Lock()
	dl := b.deadline
	b.mu.Unlock()
	if !dl.IsZero() {
		select {
		case <-b.block:
			return len(p), nil
		case <-time.After(time.Until(dl)):
			return 0, &timeoutErr{}
		}
	}
	select {
	case <-b.block:
		return len(p), nil
	case <-time.After(5 * time.Second):
		return 0, io.ErrUnexpectedEOF
	}
}
func (b *blockingWriter) Close() error { return nil }
func (b *blockingWriter) SetWriteDeadline(t time.Time) error {
	b.mu.Lock()
	b.deadline = t
	b.mu.Unlock()
	return nil
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

type handshakeDeadlineConn struct {
	net.Conn
	deadlines []time.Time
	failAt    int
}

func (c *handshakeDeadlineConn) SetWriteDeadline(d time.Time) error {
	c.deadlines = append(c.deadlines, d)
	if len(c.deadlines) == c.failAt {
		return errors.New("deadline unavailable")
	}
	return c.Conn.SetWriteDeadline(d)
}

type handshakeWriter struct {
	*httptest.ResponseRecorder
	conn   net.Conn
	buffer *bufio.ReadWriter
}

func (w handshakeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.conn, w.buffer, nil }

func newPumpedConn(buf int) (*WebSocketConn, *recordConn) {
	rc := &recordConn{}
	c := &WebSocketConn{
		conn: rc, sendBuffer: make(chan wsMessage, buf),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		config: WSConfig{CloseTimeout: time.Millisecond},
	}
	go c.writePump()
	return c, rc
}

func newFrameReaderConn(frame []byte, cfg WSConfig) *WebSocketConn {
	if cfg.ReadLimit == 0 {
		cfg.ReadLimit = 1 << 20
	}
	return &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(frame), w: io.Discard},
		sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{}), config: cfg,
	}
}

func sendDataFrames(t *testing.T, w io.Writer, n int) {
	t.Helper()
	for i := range n {
		if _, err := w.Write(maskedClientFrame(wsopcodeText, []byte{'m', byte('a' + i%26)})); err != nil {
			t.Fatalf("peer write %d: %v", i, err)
		}
	}
}

type wantFrame struct {
	opcode  byte
	payload []byte
}

func waitFrames(t *testing.T, rc *recordConn, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(recordedFrames(t, rc)) < n {
		if time.Now().After(deadline) {
			t.Fatalf("peer got %d frames, want %d", len(recordedFrames(t, rc)), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func assertFrames(t *testing.T, rc *recordConn, want []wantFrame) {
	t.Helper()
	got := recordedFrames(t, rc)
	if len(got) != len(want)+1 {
		t.Fatalf("peer got %d frames %v, want %d + Close", len(got), got, len(want))
	}
	for i, w := range want {
		if got[i].opcode != w.opcode || !bytes.Equal(got[i].payload, w.payload) {
			t.Fatalf("frame %d = 0x%X %q, want 0x%X %q", i, got[i].opcode, got[i].payload, w.opcode, w.payload)
		}
	}
	if last := got[len(want)]; last.opcode != wsopcodeClose {
		t.Fatalf("last frame 0x%X, want Close", last.opcode)
	}
}

func TestWebSocketConnWriteRead(t *testing.T) {
	buf := &bytes.Buffer{}
	conn := &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: buf},
		sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{}),
		config: WSConfig{ReadLimit: 1 << 20},
	}
	go conn.writePump()
	if err := conn.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := conn.WriteString("world"); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	conn.Close()
	if written := buf.String(); !strings.Contains(written, "hello") || !strings.Contains(written, "world") {
		t.Fatalf("written = %q", written)
	}
}

func TestWebSocketConnClose(t *testing.T) {
	var callbackRan atomic.Int32
	conn := &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
		sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{}),
		onClose: []func(){func() { callbackRan.Store(1) }},
	}
	go conn.writePump()
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	select {
	case <-conn.Closed():
	case <-time.After(time.Second):
		t.Fatal("closed channel not signaled")
	}
	deadline := time.After(2 * time.Second)
	for callbackRan.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("OnClose not called")
		default:
			runtime.Gosched()
		}
	}
}

func TestWebSocketConnClosePanickingHook(t *testing.T) {
	conn := &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
		sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{}),
		onClose: []func(){func() { panic("close hook boom") }},
	}
	go conn.writePump()
	var buf lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-conn.Closed():
	case <-time.After(time.Second):
		t.Fatal("closed channel not signaled")
	}
	deadline := time.After(2 * time.Second)
	for !strings.Contains(buf.String(), "close hook boom") {
		select {
		case <-deadline:
			t.Fatalf("panicking close hook not logged: %q", buf.String())
		default:
			runtime.Gosched()
		}
	}
}

func TestWebSocketConnWriteAfterClose(t *testing.T) {
	conn := newTestConn()
	go conn.writePump()
	conn.Close()
	if err := conn.Write([]byte("x")); err != ErrClosed {
		t.Fatalf("got %v, want ErrClosed", err)
	}
}

func TestWebSocketClosedChannel(t *testing.T) {
	conn := newTestConn()
	if connIsClosed(conn) {
		t.Fatal("should not be closed yet")
	}
	conn.Close()
	if !connIsClosed(conn) {
		t.Fatal("should be closed now")
	}
}

func TestWriteFrameFormatsCorrectly(t *testing.T) {
	buf := &bytes.Buffer{}
	conn := &WebSocketConn{conn: &nopConn{r: bytes.NewReader(nil), w: buf}, sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{})}
	if err := conn.writeFrame(wsopcodeText, []byte("hi")); err != nil {
		t.Fatalf("writeFrame: %v", err)
	}
	data := buf.Bytes()
	if data[0]&0x0F != wsopcodeText || data[0]&0x80 == 0 || data[1] != 2 {
		t.Fatalf("bad frame header: %x", data[:2])
	}
}

func TestWriteFrameExtendedLength16(t *testing.T) {
	payload := bytes.Repeat([]byte{'A'}, 200)
	buf := &bytes.Buffer{}
	conn := &WebSocketConn{conn: &nopConn{r: bytes.NewReader(nil), w: buf}, sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{})}
	if err := conn.writeFrame(wsopcodeText, payload); err != nil {
		t.Fatalf("writeFrame: %v", err)
	}
	data := buf.Bytes()
	if data[1] != 126 || binary.BigEndian.Uint16(data[2:4]) != 200 {
		t.Fatalf("bad 16-bit header: %x", data[:4])
	}
}

func TestReadFrameSmallMessage(t *testing.T) {
	f, err := newFrameReaderConn(maskedClientFrame(wsopcodeText, []byte("hello")), WSConfig{}).readFrame()
	if err != nil || string(f.payload) != "hello" {
		t.Fatalf("readFrame = %q %v", f.payload, err)
	}
}

func TestReadFrameTooLarge(t *testing.T) {
	frame := append([]byte{0x81, 0x80 | 127}, make([]byte, 12)...)
	binary.BigEndian.PutUint64(frame[2:10], 2<<20)
	if _, err := newFrameReaderConn(frame, WSConfig{ReadLimit: 1 << 20}).readFrame(); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("got %v, want too large", err)
	}
}

func TestCheckUpgradeReadsEveryUpgradeLine(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header["Upgrade"] = []string{"h2c", "websocket"}
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if err := CheckUpgradeRequest(r, func(*http.Request) bool { return true }); err != nil {
		t.Fatalf("refused multi-line Upgrade: %v", err)
	}
}

func TestDisabledPongUsesIdleCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		conn := &WebSocketConn{
			conn: server, sendBuffer: make(chan wsMessage, 1),
			closed: make(chan struct{}), peerClosed: make(chan struct{}),
			config: WSConfig{ReadIdleTimeout: time.Second, PongTimeout: -1, WriteTimeout: time.Second},
		}
		go io.Copy(io.Discard, client)
		go conn.writePump()
		conn.startKeepalive()
		time.Sleep(100 * time.Millisecond)
		conn.lastReadActivity.Store(time.Now().UnixNano())
		time.Sleep(1010 * time.Millisecond)
		if conn.pingSentAt.Load() != 0 {
			t.Error("keepalive pinged between idle cadence boundaries")
		}
		conn.Close()
		client.Close()
	})
}

func TestNegativePongTimeoutDisablesPongExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, cli := net.Pipe()
		conn := &WebSocketConn{
			conn: srv, sendBuffer: make(chan wsMessage, 1),
			closed: make(chan struct{}), peerClosed: make(chan struct{}),
			config: WSConfig{ReadIdleTimeout: 10 * time.Millisecond, PongTimeout: -1, WriteTimeout: time.Second},
		}
		go io.Copy(io.Discard, cli)
		go conn.writePump()
		conn.startKeepalive()
		time.Sleep(11 * time.Second)
		if connIsClosed(conn) {
			t.Fatal("negative PongTimeout expired connection")
		}
		conn.Close()
		cli.Close()
	})
}

func TestPongClockStartsAtPingWrite(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 40 * time.Millisecond, PongTimeout: 40 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	defer conn.Close()
	conn.mu.Lock()
	time.Sleep(200 * time.Millisecond)
	conn.mu.Unlock()
	_ = cli.SetReadDeadline(time.Now().Add(2 * time.Second))
	if op, err := readServerFrame(cli); err != nil || op != wsopcodePing {
		t.Fatalf("first server frame = %v, %v; want Ping", op, err)
	}
	time.Sleep(20 * time.Millisecond)
	if connIsClosed(conn) {
		t.Fatal("closed inside PongTimeout")
	}
	if _, err := cli.Write([]byte{0x80 | wsopcodePong, 0x80, 0xa, 0xb, 0xc, 0xd}); err != nil {
		t.Fatalf("peer pong: %v", err)
	}
}

func controlFrames(opcode byte, n int) []byte {
	var b bytes.Buffer
	mask := [4]byte{0x01, 0x02, 0x03, 0x04}
	for range n {
		b.WriteByte(0x80 | opcode)
		b.WriteByte(0x80)
		b.Write(mask[:])
	}
	b.Write(maskedClientFrame(wsopcodeText, []byte("done")))
	return b.Bytes()
}

func TestControlFramesRateLimited(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opcode byte
		n      int
		refuse bool
	}{
		{"ping burst", wsopcodePing, 8, false},
		{"ping flood", wsopcodePing, 40, true},
		{"pong flood", wsopcodePong, 40, true},
	} {
		conn := newFrameReaderConn(controlFrames(tc.opcode, tc.n), WSConfig{MaxControlFramesPerSecond: 4})
		got, err := conn.readFrame()
		if !tc.refuse {
			if err != nil || string(got.payload) != "done" {
				t.Fatalf("%s: %v, %v", tc.name, got, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: accepted past budget", tc.name)
		}
		own := conn.ownClosePayload.Load()
		if own == nil || len(*own) < 2 || binary.BigEndian.Uint16((*own)[:2]) != 1008 {
			t.Fatalf("%s: close payload %v, want 1008", tc.name, own)
		}
	}
}

func TestUpgradeDefaultsControlRate(t *testing.T) {
	if got := upgradeOnce(t, WSConfig{}).config.MaxControlFramesPerSecond; got != defaultControlFramesPerSecond {
		t.Fatalf("default = %d, want %d", got, defaultControlFramesPerSecond)
	}
	if got := upgradeOnce(t, WSConfig{MaxControlFramesPerSecond: -1}).config.MaxControlFramesPerSecond; got != -1 {
		t.Fatalf("opt-out = %d, want -1", got)
	}
}

func TestUpgradeAlwaysBoundsHandshake(t *testing.T) {
	for _, timeout := range []time.Duration{0, -1} {
		server, client := net.Pipe()
		tracked := &handshakeDeadlineConn{Conn: server}
		go func() { _, _ = io.Copy(io.Discard, client) }()
		conn, err := Upgrade(handshakeWriter{ResponseRecorder: httptest.NewRecorder(), conn: tracked}, validUpgradeReq(), WSConfig{WriteTimeout: timeout, ReadIdleTimeout: -1})
		if err != nil {
			t.Fatal(err)
		}
		if len(tracked.deadlines) != 2 || tracked.deadlines[0].IsZero() || !tracked.deadlines[1].IsZero() {
			t.Errorf("handshake deadlines = %v", tracked.deadlines)
		}
		_ = conn.Close()
		_ = client.Close()
	}
}

func TestUpgradeRefusesDeadlineFailure(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		server, client := net.Pipe()
		tracked := &handshakeDeadlineConn{Conn: server, failAt: failAt}
		go func() { _, _ = io.Copy(io.Discard, client) }()
		if conn, err := Upgrade(handshakeWriter{ResponseRecorder: httptest.NewRecorder(), conn: tracked}, validUpgradeReq(), WSConfig{}); err == nil || conn != nil {
			t.Errorf("deadline failure accepted: %v", err)
		}
		if _, err := server.Write([]byte("closed")); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("hijacked socket not closed: %v", err)
		}
		_ = server.Close()
		_ = client.Close()
	}
}

func TestUpgradeBoundsHandshakeWrite(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		t.Run(map[bool]string{false: "response", true: "flush"}[buffered], func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			writer := handshakeWriter{ResponseRecorder: httptest.NewRecorder(), conn: server}
			if buffered {
				writer.buffer = bufio.NewReadWriter(bufio.NewReader(server), bufio.NewWriter(server))
				_, _ = writer.buffer.WriteString("pending")
			}
			done := make(chan error, 1)
			go func() {
				_, err := Upgrade(writer, validUpgradeReq(), WSConfig{WriteTimeout: 30 * time.Millisecond})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("stalled upgrade succeeded")
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("stalled upgrade write had no deadline")
			}
		})
	}
}

func TestUpgradeClearsHandshakeDeadline(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	go func() { _, _ = io.Copy(io.Discard, client) }()
	conn, err := Upgrade(handshakeWriter{ResponseRecorder: httptest.NewRecorder(), conn: server}, validUpgradeReq(), WSConfig{WriteTimeout: 20 * time.Millisecond, ReadIdleTimeout: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(40 * time.Millisecond)
	if _, err := server.Write([]byte("after handshake")); err != nil {
		t.Fatalf("handshake deadline survived: %v", err)
	}
}

type wsHijackRead struct {
	payload []byte
	err     error
}

func readHTTP101(t *testing.T, cli net.Conn) {
	t.Helper()
	_ = cli.SetReadDeadline(time.Now().Add(2 * time.Second))
	var resp []byte
	buf := make([]byte, 512)
	for !strings.Contains(string(resp), "\r\n\r\n") {
		n, err := cli.Read(buf)
		resp = append(resp, buf[:n]...)
		if err != nil {
			t.Fatalf("reading 101: %v", err)
		}
	}
	if !strings.Contains(string(resp), "101 Switching Protocols") {
		t.Fatalf("expected 101, got: %s", resp)
	}
}

func awaitHijackRead(t *testing.T, reads <-chan wsHijackRead, want string) {
	t.Helper()
	select {
	case r := <-reads:
		if r.err != nil || string(r.payload) != want {
			t.Fatalf("frame = %q %v, want %q", r.payload, r.err, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("frame %q never reached Read()", want)
	}
}

func TestWSRedHijackCoalescedFrame(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reads := make(chan wsHijackRead, 4)
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrade(w, r, WSConfig{})
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			p, err := conn.Read()
			reads <- wsHijackRead{p, err}
			if err != nil {
				return
			}
		}
	}))
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	handshake := "GET /ws HTTP/1.1\r\nHost: " + ln.Addr().String() +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := cli.Write(append([]byte(handshake), maskedClientFrame(wsopcodeText, []byte("HELLO-FIRST-FRAME"))...)); err != nil {
		t.Fatal(err)
	}
	readHTTP101(t, cli)
	awaitHijackRead(t, reads, "HELLO-FIRST-FRAME")
	if _, err := cli.Write(maskedClientFrame(wsopcodeText, []byte("HELLO-SECOND-FRAME"))); err != nil {
		t.Fatal(err)
	}
	awaitHijackRead(t, reads, "HELLO-SECOND-FRAME")
}

func TestStalledPushOnlyConnIsReclaimed(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 40 * time.Millisecond, PongTimeout: 40 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	sendDataFrames(t, cli, 12)
	go func() { _, _ = io.Copy(io.Discard, cli) }()
	select {
	case <-conn.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("dead peer behind stalled handoff not reclaimed")
	}
}

func TestStalledReaderIsReclaimed(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 40 * time.Millisecond, PongTimeout: 40 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	go func() { _, _ = io.Copy(io.Discard, cli) }()
	sendDataFrames(t, cli, 12)
	if _, err := conn.Read(); err != nil {
		t.Fatalf("first Read: %v", err)
	}
	select {
	case <-conn.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned reader not reclaimed")
	}
}

func TestSlowReaderSurvivesKeepalive(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 80 * time.Millisecond, PongTimeout: 300 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	sendDataFrames(t, cli, 12)
	var answered int32
	stop := make(chan struct{})
	defer close(stop)
	go pongAnsweringPeer(cli, &answered, stop)
	for i := range 12 {
		time.Sleep(200 * time.Millisecond)
		if connIsClosed(conn) {
			t.Fatalf("slow reader killed after %d messages", i)
		}
		if _, err := conn.Read(); err != nil {
			t.Fatalf("Read %d: %v", i, err)
		}
	}
	if connIsClosed(conn) {
		t.Fatal("slow reader closed")
	}
	conn.Close()
}

func TestReadDoneStillDrainsLastMessage(t *testing.T) {
	for i := range 200 {
		c := &WebSocketConn{readMsgs: make(chan []byte, 1), readDone: make(chan struct{}), readErr: io.EOF}
		c.readMsgs <- []byte("last")
		close(c.readDone)
		if msg, err := c.Read(); err != nil || string(msg) != "last" {
			t.Fatalf("iter %d: Read = %q %v", i, msg, err)
		}
		if _, err := c.Read(); err != io.EOF {
			t.Fatalf("iter %d: second Read = %v, want EOF", i, err)
		}
	}
}

func TestNoDataFrameAfterClose(t *testing.T) {
	rc := &recordConn{}
	c := &WebSocketConn{
		conn: rc, sendBuffer: make(chan wsMessage, 1),
		closed: make(chan struct{}), peerClosed: make(chan struct{}),
		config: WSConfig{CloseTimeout: 10 * time.Millisecond},
	}
	_ = c.Close()
	if err := c.writeFrame(wsopcodeText, []byte("late")); err == nil {
		t.Error("writeFrame after Close returned nil")
	}
	if ops := rc.opcodes(t); len(ops) != 1 || ops[0] != wsopcodeClose {
		t.Fatalf("opcodes = %v, want [Close]", ops)
	}
}

func TestPongClockRestartsAfterStall(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 200 * time.Millisecond, PongTimeout: 100 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	_ = cli.SetReadDeadline(time.Now().Add(2 * time.Second))
	if op, err := readServerFrame(cli); err != nil || op != wsopcodePing {
		t.Fatalf("first frame = %v %v, want Ping", op, err)
	}
	_ = cli.SetReadDeadline(time.Time{})
	go func() { _, _ = io.Copy(io.Discard, cli) }()
	sendDataFrames(t, cli, 9)
	time.Sleep(160 * time.Millisecond)
	if _, err := conn.Read(); err != nil {
		t.Fatalf("Read: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if connIsClosed(conn) {
		t.Fatal("closed before pump read Pong")
	}
	if _, err := cli.Write([]byte{0x80 | wsopcodePong, 0x80, 0xa, 0xb, 0xc, 0xd}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if connIsClosed(conn) {
		t.Fatal("closed after Pong arrived")
	}
	conn.Close()
}

func TestWSRejectsCrossOrigin(t *testing.T) {
	r := httptest.NewRequest("GET", "http://example.com/ws", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	r.Header.Set("Origin", "https://evil.example")
	r.Host = "example.com"
	if _, err := Upgrade(httptest.NewRecorder(), r, WSConfig{}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "origin") {
		t.Fatalf("expected origin error, got %v", err)
	}
}

func TestWSCheckOriginOverride(t *testing.T) {
	r := httptest.NewRequest("GET", "http://example.com/ws", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	r.Header.Set("Origin", "https://allowed.example")
	r.Host = "example.com"
	called := false
	_, err := Upgrade(httptest.NewRecorder(), r, WSConfig{CheckOrigin: func(*http.Request) bool { called = true; return true }})
	if !called || (err != nil && strings.Contains(strings.ToLower(err.Error()), "origin")) {
		t.Fatalf("called=%v err=%v", called, err)
	}
}

func TestWSSlowWriterReturns(t *testing.T) {
	bw := &blockingWriter{block: make(chan struct{})}
	conn := &WebSocketConn{
		conn: bw, sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		config: WSConfig{WriteTimeout: 100 * time.Millisecond, ReadLimit: 1 << 20},
	}
	pumpDone := make(chan struct{})
	go func() { conn.writePump(); close(pumpDone) }()
	_ = conn.Write([]byte("blocked"))
	select {
	case <-pumpDone:
	case <-time.After(2 * time.Second):
		close(bw.block)
		t.Fatal("writePump never returned despite write deadline")
	}
	close(bw.block)
}

func TestWSPingFloodNoStackOverflow(t *testing.T) {
	got, err := newFrameReaderConn(controlFrames(wsopcodePing, 5000), WSConfig{}).readFrame()
	if err != nil || string(got.payload) != "done" {
		t.Fatalf("readFrame after ping flood: %q %v", got.payload, err)
	}
}

func TestWSHugeLengthRejected(t *testing.T) {
	frame := append([]byte{0x80 | wsopcodeText, 0x80 | 127}, make([]byte, 12)...)
	binary.BigEndian.PutUint64(frame[2:10], 0xFFFFFFFFFFFFFFFF)
	if _, err := newFrameReaderConn(frame, WSConfig{}).readFrame(); err == nil || !strings.Contains(err.Error(), "most significant bit") {
		t.Fatalf("got %v, want MSB error", err)
	}
}

func TestWSOversizeControlFrameRejected(t *testing.T) {
	var frame bytes.Buffer
	frame.Write([]byte{0x80 | wsopcodePing, 0x80 | 126, 0x00, 0x7E, 1, 2, 3, 4})
	frame.Write(make([]byte, 126))
	if _, err := newFrameReaderConn(frame.Bytes(), WSConfig{}).readFrame(); err == nil {
		t.Fatal("expected error for oversized control frame")
	}
}

func TestWSUnmaskedClientFrameRejected(t *testing.T) {
	frame := append([]byte{0x80 | wsopcodeText, 5}, []byte("hello")...)
	if _, err := newFrameReaderConn(frame, WSConfig{requireMask: true}).readFrame(); err == nil {
		t.Fatal("expected error for unmasked client frame")
	}
}

func TestWriteRefusesInvalidUTF8(t *testing.T) {
	c, rc := newPumpedConn(8)
	for name, err := range map[string]error{
		"Write lone 0xFF":              c.Write([]byte("bad\xff")),
		"Write truncated sequence":     c.Write([]byte("caf\xc3")),
		"Write surrogate half":         c.Write([]byte("\xed\xa0\x80")),
		"WriteString overlong":         c.WriteString("\xc0\af"),
		"WriteString continuation":     c.WriteString("\x80abc"),
		"Write invalid after valid 4B": c.Write([]byte("🎉\xfe")),
	} {
		if !errors.Is(err, ErrInvalidUTF8) {
			t.Errorf("%s = %v, want ErrInvalidUTF8", name, err)
		}
	}
	valid := "héllo, 世界 🎉"
	if err := c.WriteString(valid); err != nil {
		t.Fatalf("WriteString(valid) = %v", err)
	}
	c.Close()
	assertFrames(t, rc, []wantFrame{{wsopcodeText, []byte(valid)}})
}

func TestWriteBinaryArrivesAsOpcode2(t *testing.T) {
	c, rc := newPumpedConn(8)
	payload := []byte{0xff, 0x00, 0xfe, 0x80, 0xc3, 'x'}
	if err := c.WriteBinary(payload); err != nil {
		t.Fatalf("WriteBinary = %v", err)
	}
	waitFrames(t, rc, 1)
	c.Close()
	if err := c.WriteBinary([]byte{1}); err != ErrClosed {
		t.Fatalf("WriteBinary after Close = %v", err)
	}
	assertFrames(t, rc, []wantFrame{{wsopcodeBinary, payload}})
}

func mixedMessages(t *testing.T, c *WebSocketConn, n int) []wantFrame {
	t.Helper()
	var want []wantFrame
	for i := range n {
		if i%2 == 0 {
			text := []byte{'t', byte('a' + i)}
			if err := c.Write(text); err != nil {
				t.Fatalf("Write %d: %v", i, err)
			}
			want = append(want, wantFrame{wsopcodeText, text})
		} else {
			bin := []byte{0xff, byte(i)}
			if err := c.WriteBinary(bin); err != nil {
				t.Fatalf("WriteBinary %d: %v", i, err)
			}
			want = append(want, wantFrame{wsopcodeBinary, bin})
		}
	}
	return want
}

func TestTextAndBinaryKeepWriteOrder(t *testing.T) {
	t.Run("write pump", func(t *testing.T) {
		c, rc := newPumpedConn(16)
		want := mixedMessages(t, c, 12)
		waitFrames(t, rc, len(want))
		c.Close()
		assertFrames(t, rc, want)
	})
	t.Run("close drain", func(t *testing.T) {
		rc := &recordConn{}
		c := &WebSocketConn{
			conn: rc, sendBuffer: make(chan wsMessage, 16),
			closed: make(chan struct{}), peerClosed: make(chan struct{}),
			config: WSConfig{CloseTimeout: time.Millisecond},
		}
		want := mixedMessages(t, c, 12)
		c.Close()
		assertFrames(t, rc, want)
	})
}

func TestHubBroadcastRefusesInvalidUTF8(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	c, rc := newPumpedConn(8)
	hub.Register(c)
	if err := hub.BroadcastWait([]byte("x\xff")); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("BroadcastWait = %v", err)
	}
	if err := hub.Broadcast([]byte("\xc3")); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("Broadcast = %v", err)
	}
	bin := []byte{0x00, 0xff, 0xfe}
	if err := hub.BroadcastWait([]byte("t1 ✓")); err != nil {
		t.Fatal(err)
	}
	hub.BroadcastBinaryWait(bin)
	if err := hub.BroadcastWait([]byte("t2")); err != nil {
		t.Fatal(err)
	}
	hub.BroadcastBinary([]byte{0x80})
	waitFrames(t, rc, 4)
	c.Close()
	assertFrames(t, rc, []wantFrame{
		{wsopcodeText, []byte("t1 ✓")},
		{wsopcodeBinary, bin},
		{wsopcodeText, []byte("t2")},
		{wsopcodeBinary, []byte{0x80}},
	})
}

type rawSource struct{ snap json.RawMessage }

func (s *rawSource) SnapshotFor(string) (json.RawMessage, uint64)         { return s.snap, 1 }
func (s *rawSource) FilterEvent(_ string, ev json.RawMessage) (any, bool) { return ev, true }

func startRawChannel(t *testing.T, src *rawSource) *StateChannel[string, json.RawMessage, json.RawMessage] {
	t.Helper()
	c := NewStateChannel[string, json.RawMessage, json.RawMessage](src)
	go c.Run()
	t.Cleanup(func() { c.Stop(); time.Sleep(2 * time.Second) })
	return c
}

func checkStateChannelUTF8Snapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startRawChannel(t, &rawSource{snap: json.RawMessage("\"\xff\"")})
		conn := newChannelConn(4)
		c.Connect("r", conn)
		select {
		case <-conn.Closed():
		case <-time.After(5 * time.Second):
			t.Fatal("non-UTF-8 snapshot conn not closed")
		}
		if n := len(conn.sendBuffer); n != 0 {
			t.Fatalf("%d messages queued", n)
		}
		time.Sleep(2 * time.Second)
	})
}

func checkStateChannelUTF8Event(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startRawChannel(t, &rawSource{snap: json.RawMessage(`"ok"`)})
		conn := newChannelConn(4)
		c.Connect("r", conn)
		if env := recvEnvelope(t, conn); env.Type != SnapshotEnvelopeType {
			t.Fatalf("first envelope = %q", env.Type)
		}
		c.Publish("bad", json.RawMessage("\"\xfe\""))
		c.Publish("good", json.RawMessage(`"fine"`))
		raw := recvRaw(t, conn)
		if !utf8.Valid(raw) {
			t.Fatalf("queued non-UTF-8: %q", raw)
		}
		var env SequencedEnvelope[json.RawMessage]
		if err := json.Unmarshal(raw, &env); err != nil || env.Type != "good" {
			t.Fatalf("env=%q err=%v", env.Type, err)
		}
	})
}

func TestStateChannelRefusesInvalidUTF8(t *testing.T) {
	t.Run("snapshot", checkStateChannelUTF8Snapshot)
	t.Run("event", checkStateChannelUTF8Event)
}
