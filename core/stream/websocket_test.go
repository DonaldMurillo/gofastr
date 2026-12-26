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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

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
