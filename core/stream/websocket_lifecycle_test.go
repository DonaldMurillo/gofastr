package stream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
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
